import AVFoundation
import Foundation
import Observation
import WaffleCore

/// Dedicated queue for blocking Go core network calls so a slow PDS never pins
/// Swift's cooperative thread pool.
private let waffleCoreQueue = DispatchQueue(
    label: "app.waffle.waffle-core",
    qos: .userInitiated,
    attributes: .concurrent
)

private struct UncheckedBox<T>: @unchecked Sendable {
    let value: T
}

private func runCoreBlocking<T>(_ work: UncheckedBox<() throws -> T>) async throws -> T {
    let result: UncheckedBox<T> = try await withCheckedThrowingContinuation { continuation in
        waffleCoreQueue.async {
            continuation.resume(with: Result { UncheckedBox(value: try work.value()) })
        }
    }
    return result.value
}

/// Bridges Go `MobileListener` callbacks (invoked on arbitrary goroutines) to
/// Sendable Swift closures carrying plain value types.
final class CoreListenerBridge: NSObject, MobileListenerProtocol, @unchecked Sendable {
    private let dpopKeyID: String
    private let onSessionChanged: @Sendable (StoredSession) -> Void
    private let onDataChanged: @Sendable (String) -> Void

    init(
        dpopKeyID: String,
        onSessionChanged: @escaping @Sendable (StoredSession) -> Void,
        onDataChanged: @escaping @Sendable (String) -> Void
    ) {
        self.dpopKeyID = dpopKeyID
        self.onSessionChanged = onSessionChanged
        self.onDataChanged = onDataChanged
    }

    func sessionChanged(_ session: MobileSession?) {
        guard let session else { return }
        let stored = StoredSession(session: session, dpopKeyID: dpopKeyID)
        onSessionChanged(stored)
    }

    func dataChanged(_ scope: String?) {
        onDataChanged(scope ?? "")
    }
}

/// The core client, off the main actor.
///
/// Every call reads or updates the core client and returns plain values, so no
/// Go object reaches the UI. Live accounts use `MobileNewWaffleClient` with an
/// account-isolated cache directory and attached PQ keyring; explicit demo mode
/// uses `MobileOpenWaffleClient` + `loadSample` in a separate demo directory.
actor WaffleCore {
    enum Mode: Equatable {
        case closed
        case demo(did: String)
        case live(did: String)
    }

    private let rootCacheDir: URL
    private var mode: Mode = .closed
    private var client: MobileWaffleClient?
    /// Retained while the live Go client is open so listener callbacks remain alive.
    private var listener: CoreListenerBridge?
    /// Monotonic generation incremented on every `openLive`, `seedDemo`, and `close`.
    /// Prevents a superseded async `openLive` from installing a stale client.
    private var openGeneration: UInt64 = 0
    /// Valid only after a live open or explicit demo seed succeeds; late
    /// requests from another account must not read or mutate the active client.
    private var activeViewerDID = ""
    /// People the current snapshot has been asked about, so one screen does not
    /// ask the core for the same author twice.
    private var people: [String: Person] = [:]
    /// Serializes `markSeenAndSync` calls so concurrent read-state pushes never
    /// race out of order to the PDS.
    private var markSeenBusy = false
    private var markSeenWaiters: [CheckedContinuation<Void, Never>] = []

    init(rootCacheDir: URL = AccountStorage.defaultRootDirectory()) {
        self.rootCacheDir = rootCacheDir
    }

    /// Closes any active core client and invalidates any in-flight `openLive`.
    func close() {
        openGeneration &+= 1
        client?.close()
        client = nil
        listener = nil
        activeViewerDID = ""
        people.removeAll()
        mode = .closed
    }

    /// Attaches a restored/rotated keyring to the active live client.
    func attachKeyring(_ keyring: KeyringHandle) {
        guard case .live = mode else { return }
        client?.attach(keyring.raw)
    }

    /// Opens a signed-in live `MobileWaffleClient` with the account's isolated
    /// cache directory, DPoP signer, callbacks, and persisted PQ keyring.
    /// Returns whatever cached snapshot already exists on disk (empty on first
    /// launch; never sample data). If superseded by another open or `close()`
    /// while awaiting Go initialization, closes the stale client and throws
    /// `CancellationError`.
    func openLive(
        session: StoredSession,
        signer: KeychainSigner,
        keyring: KeyringHandle,
        listener: CoreListenerBridge,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> (me: Person?, snapshot: Snapshot) {
        close()
        let myGen = openGeneration

        await CoreSetup.ready()
        guard myGen == openGeneration else { throw CancellationError() }

        let accountDir = AccountStorage.cacheDirectory(forDID: session.did, under: rootCacheDir)
        try AccountStorage.ensureDirectory(accountDir)

        let coreSession = session.coreSession()
        let path = accountDir.path(percentEncoded: false)
        let created = try await runCoreBlocking(UncheckedBox {
            var error: NSError?
            guard let client = MobileNewWaffleClient(coreSession, signer, path, listener, &error) else {
                throw error ?? CoreError.unavailable("your account")
            }
            client.attach(keyring.raw)
            return client
        })

        guard myGen == openGeneration else {
            created.close()
            throw CancellationError()
        }

        client = created
        self.listener = listener
        mode = .live(did: session.did)
        activeViewerDID = session.did
        people.removeAll()

        let me = person(session.did)
        let snap = try snapshot(viewerDID: session.did, now: now, tz: tz, detailIDs: detailIDs)
        return (me, snap)
    }

    /// Syncs the active live account with its PDS and bookmarked conversation
    /// spaces, then reads a fresh snapshot.
    func sync(
        viewerDID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> (me: Person?, snapshot: Snapshot) {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        guard case .live = mode, let client else {
            throw CoreError.unavailable("sync")
        }
        try await runCoreBlocking(UncheckedBox {
            try client.sync()
        })
        guard myGen == openGeneration else { throw CancellationError() }
        try requireViewer(viewerDID)
        people.removeAll()
        let me = person(viewerDID)
        let snap = try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
        return (me, snap)
    }

    /// Opens an encrypted remote waffle from the network via `OpenRemoteMedia`.
    func openRemoteMedia(viewerDID: String, waffleID: String) async throws -> MediaSourceHandle {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        guard case .live = mode, let client else {
            throw CoreError.unavailable("remote playback")
        }
        let handle = try await runCoreBlocking(UncheckedBox {
            MediaSourceHandle(raw: try client.openRemoteMedia(waffleID))
        })
        guard myGen == openGeneration else { throw CancellationError() }
        return handle
    }

    /// Upcoming due-day local midnights from `NextReminders`.
    func nextReminders(viewerDID: String, now: Date, tz: String, count: Int) throws -> [Date] {
        try requireViewer(viewerDID)
        let client = try requireClient()
        let list = try client.nextReminders(ms(now), tz: tz, count: count)
        return (0..<list.len()).map { date(list.get($0)) }
    }

    /// Explicit demo mode only (previews and tests). Never called for ordinary
    /// signed-in accounts.
    func seedDemo(
        viewerDID: String,
        viewerHandle: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) throws -> (me: Person?, snapshot: Snapshot) {
        close()
        let demoDir = AccountStorage.demoCacheDirectory(under: rootCacheDir)
        try AccountStorage.ensureDirectory(demoDir)

        var error: NSError?
        guard let created = MobileOpenWaffleClient(demoDir.path(percentEncoded: false), &error) else {
            throw error ?? CoreError.unavailable("the demo cache")
        }
        try created.loadSample(viewerDID, viewerHandle: viewerHandle, nowMs: ms(now), tz: tz)

        client = created
        mode = .demo(did: viewerDID)
        activeViewerDID = viewerDID
        people.removeAll()
        let me = person(viewerDID)
        return (me, try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs))
    }

    private func requireClient() throws -> MobileWaffleClient {
        guard let client else {
            throw CoreError.unavailable("the cache")
        }
        return client
    }

    func today(now: Date, tz: String) throws -> TodayData {
        let client = try requireClient()
        let view = try client.today(ms(now), tz: tz)

        var turns: [Turn] = []
        if let list = view.yourTurn {
            for index in 0..<list.len() {
                guard let turn = list.get(index), let raw = turn.conversation else { continue }
                turns.append(
                    Turn(
                        conversation: conversation(raw, client),
                        peerSent: turn.peerSent,
                        sentCount: Int(turn.sentCount),
                        total: Int(turn.total)
                    )
                )
            }
        }

        var nextDue: NextDue?
        if view.nextDueMs > 0 {
            var due: [Conversation] = []
            if let list = view.nextDue {
                for index in 0..<list.len() {
                    guard let raw = list.get(index) else { continue }
                    due.append(conversation(raw, client))
                }
            }
            nextDue = NextDue(date: date(view.nextDueMs), conversations: due)
        }

        return TodayData(
            newWaffles: waffles(view.new, client),
            yourTurn: turns,
            quiet: view.quiet,
            nextDue: nextDue,
            recent: waffles(view.recent, client)
        )
    }

    func conversations() throws -> [Conversation] {
        let client = try requireClient()
        guard let list = client.conversations() else {
            throw CoreError.unavailable("your friends")
        }
        return (0..<list.len()).compactMap { index in
            list.get(index).map { conversation($0, client) }
        }
    }

    func conversation(id: String, now: Date, tz: String) throws -> ConversationDetailData {
        let client = try requireClient()
        let detail = try client.conversation(id, nowMs: ms(now), tz: tz)
        guard let raw = detail.conversation else {
            throw CoreError.unavailable("conversation \(id)")
        }
        var rounds: [Round] = []
        if let list = detail.rounds {
            for index in 0..<list.len() {
                guard let round = list.get(index) else { continue }
                rounds.append(
                    Round(
                        start: date(round.startMs),
                        current: round.current,
                        waffles: waffles(round.waffles, client),
                        myTurnPending: round.myTurnPending
                    )
                )
            }
        }
        return ConversationDetailData(conversation: conversation(raw, client), rounds: rounds)
    }

    func unseen(conversationID: String, now: Date, tz: String) throws -> [Waffle] {
        let client = try requireClient()
        let list = try client.unseen(conversationID, nowMs: ms(now), tz: tz)
        return waffles(list, client)
    }

    func person(_ did: String) -> Person? {
        guard let client, let raw = client.person(did) else { return nil }
        let mapped = Self.person(raw)
        people[did] = mapped
        return mapped
    }

    // MARK: - Whole operations

    struct Snapshot: Sendable {
        let sequence: Int
        let readAt: Date
        let timeZoneID: String
        var today: TodayData?
        var unseen: [String: [Waffle]]
        var conversations: [Conversation]?
        var details: [String: ConversationDetailData]
    }

    private var sequence = 0

    private func nextSequence() -> Int {
        sequence += 1
        return sequence
    }

    func snapshot(viewerDID: String, now: Date, tz: String, detailIDs: [String]) throws -> Snapshot {
        try requireViewer(viewerDID)
        let sequence = nextSequence()
        let day = try? today(now: now, tz: tz)
        var unseen: [String: [Waffle]] = [:]
        for id in Set(day?.newWaffles.map(\.conversationID) ?? []) {
            unseen[id] = try? self.unseen(conversationID: id, now: now, tz: tz)
        }
        var details: [String: ConversationDetailData] = [:]
        for id in detailIDs {
            details[id] = try? conversation(id: id, now: now, tz: tz)
        }
        return Snapshot(
            sequence: sequence,
            readAt: now,
            timeZoneID: tz,
            today: day,
            unseen: unseen,
            conversations: try? conversations(),
            details: details
        )
    }

    /// Marks waffles seen locally and, when signed in, pushes `readState` via
    /// `MarkSeenAndSync`. Serialized behind a FIFO gate so concurrent `markSeen`
    /// calls never push older readState cursors out of order to the PDS.
    func markSeen(
        viewerDID: String,
        ids: [String],
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> (snapshot: Snapshot, syncError: Error?) {
        await acquireMarkSeenGate()
        defer { releaseMarkSeenGate() }

        try requireViewer(viewerDID)
        let myGen = openGeneration
        let client = try requireClient()
        let list = MobileNewStringList()
        for id in ids {
            list?.add(id)
        }
        var syncError: Error?
        switch mode {
        case .live:
            do {
                try await runCoreBlocking(UncheckedBox {
                    try client.markSeenAndSync(list)
                })
            } catch {
                syncError = error
            }
        case .demo:
            try client.markSeen(list)
        case .closed:
            throw CoreError.unavailable("the current account")
        }
        guard myGen == openGeneration else { throw CancellationError() }
        try requireViewer(viewerDID)
        let snap = try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
        return (snap, syncError)
    }

    private func acquireMarkSeenGate() async {
        if !markSeenBusy {
            markSeenBusy = true
            return
        }
        await withCheckedContinuation { continuation in
            markSeenWaiters.append(continuation)
        }
    }

    private func releaseMarkSeenGate() {
        if markSeenWaiters.isEmpty {
            markSeenBusy = false
        } else {
            let next = markSeenWaiters.removeFirst()
            next.resume()
        }
    }

    /// Demo-only local waffle insertion. Rejected in live mode so a signed-in
    /// account can never record fake local success as network delivery.
    func addDemoLocalWaffle(
        viewerDID: String,
        conversationID: String,
        localPath: String,
        now: Date,
        tz: String,
        media: LocalClip.Media,
        detailIDs: [String]
    ) throws -> Snapshot {
        try requireViewer(viewerDID)
        guard case .demo = mode else {
            throw CoreError.demoOnlyOperation
        }
        let client = try requireClient()
        _ = try client.addLocalWaffle(
            conversationID,
            localPath: localPath,
            createdAtMs: ms(now),
            durationMs: media.durationMs,
            aspectWidth: media.width,
            aspectHeight: media.height
        )
        return try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
    }

    private func requireViewer(_ did: String) throws {
        guard !did.isEmpty, did == activeViewerDID else {
            throw CoreError.unavailable("the current account")
        }
    }

    func unseen(viewerDID: String, conversationID: String, now: Date, tz: String) throws -> [Waffle] {
        try requireViewer(viewerDID)
        return try unseen(conversationID: conversationID, now: now, tz: tz)
    }

    func detail(viewerDID: String, id: String, now: Date, tz: String) -> (sequence: Int, detail: ConversationDetailData?) {
        guard viewerDID == activeViewerDID else { return (nextSequence(), nil) }
        return (nextSequence(), try? conversation(id: id, now: now, tz: tz))
    }

    // MARK: - Mapping

    private func person(_ did: String, _ client: MobileWaffleClient) -> Person {
        if let cached = people[did] {
            return cached
        }
        let mapped = client.person(did).map(Self.person)
            ?? Person(id: did, name: did, handle: "", timeZoneID: "", colorHex: Self.color(for: did))
        people[did] = mapped
        return mapped
    }

    private static func person(_ raw: MobilePerson) -> Person {
        Person(
            id: raw.did,
            name: raw.displayName.isEmpty ? (raw.handle.isEmpty ? raw.did : raw.handle) : raw.displayName,
            handle: raw.handle,
            timeZoneID: raw.timeZone,
            colorHex: color(for: raw.did),
            avatarCID: raw.avatarCID,
            avatarURL: raw.avatarURL
        )
    }

    private func conversation(_ raw: MobileConversation, _ client: MobileWaffleClient) -> Conversation {
        var members: [Person] = []
        if let list = raw.members {
            for index in 0..<list.len() {
                guard let member = list.get(index) else { continue }
                members.append(person(member.did, client))
            }
        }
        let kind = Conversation.Kind(rawValue: raw.kind) ?? .group
        return Conversation(
            id: raw.id_,
            kind: kind,
            title: raw.displayName,
            members: members,
            daysMask: raw.daysMask,
            since: date(raw.sinceMs),
            latest: raw.latest.map { waffle($0, client) }
        )
    }

    private func waffle(_ raw: MobileWaffle, _ client: MobileWaffleClient) -> Waffle {
        Waffle(
            id: raw.id_,
            conversationID: raw.conversationID,
            author: person(raw.authorDID, client),
            recordedAt: date(raw.createdAtMs),
            duration: TimeInterval(raw.durationMs) / 1000,
            fileURL: MediaClip.url(for: raw.localPath),
            seen: raw.seen,
            mediaKind: Waffle.MediaKind(rawValue: raw.mediaKind) ?? .unknown,
            aspectWidth: Int(raw.aspectWidth),
            aspectHeight: Int(raw.aspectHeight)
        )
    }

    private func waffles(_ list: MobileWaffleList?, _ client: MobileWaffleClient) -> [Waffle] {
        guard let list else { return [] }
        return (0..<list.len()).compactMap { index in
            list.get(index).map { waffle($0, client) }
        }
    }

    private func ms(_ date: Date) -> Int64 {
        Int64((date.timeIntervalSince1970 * 1000).rounded())
    }

    private func date(_ milliseconds: Int64) -> Date {
        Date(timeIntervalSince1970: TimeInterval(milliseconds) / 1000)
    }

    private static func color(for did: String) -> UInt32 {
        let palette: [UInt32] = [
            0xC97B63, 0x6E8BB0, 0xB08BB5, 0x8A9A74,
            0x7E9AB0, 0x7C9A7E, 0x9A8574, 0xCFC8BD, 0xD2A24C,
        ]
        var hash: UInt64 = 5381
        for byte in did.utf8 {
            hash = hash &* 33 &+ UInt64(byte)
        }
        return palette[Int(hash % UInt64(palette.count))]
    }
}

enum CoreError: Error, LocalizedError {
    case unavailable(String)
    case demoOnlyOperation

    var errorDescription: String? {
        switch self {
        case let .unavailable(what):
            "The core could not answer \(what)."
        case .demoOnlyOperation:
            "Local-only waffle insertion is only available in demo mode."
        }
    }
}

/// The app's view of the core client: live synced data for signed-in accounts,
/// or explicit demo data for previews and tests.
@Observable
@MainActor
final class WaffleStore {
    let preferences: Preferences
    private let core: WaffleCore
    private let rootCacheDir: URL

    private(set) var isDemoMode = false
    private(set) var isSyncing = false
    private(set) var syncError: String?
    private(set) var lastSyncedAt: Date?
    /// True when the local keyring for the signed-in account could not be unlocked
    /// (corrupt/partial) and needs explicit passphrase restore.
    private(set) var keyringNeedsRestore = false

    private(set) var me = Person(id: "", name: "", handle: "", timeZoneID: "", colorHex: 0xD2A24C)
    private(set) var today: TodayData?
    private(set) var conversations: [Conversation] = [] {
        didSet { conversationsByID = Dictionary(conversations.map { ($0.id, $0) }) { first, _ in first } }
    }
    @ObservationIgnored private var conversationsByID: [Conversation.ID: Conversation] = [:]
    private(set) var details: [Conversation.ID: ConversationDetailData] = [:]
    private(set) var pendingUploads: [UploadItem] = []

    @ObservationIgnored private var unseenByConversation: [Conversation.ID: [Waffle]] = [:]
    @ObservationIgnored private var unseenReadAt: Date?
    @ObservationIgnored private var unseenZone: String?

    private(set) var todayError: String?
    private(set) var friendsError: String?

    static let demoViewerDID = "did:demo:robin"
    static let demoViewerHandle = "robin.bsky.social"

    @ObservationIgnored private var appliedSequence = 0
    @ObservationIgnored private var detailSequence: [Conversation.ID: Int] = [:]
    @ObservationIgnored private var lifecycleGeneration: UInt64 = 0
    @ObservationIgnored private var reminderGeneration: UInt64 = 0
    @ObservationIgnored private var isLiveOpen = false
    @ObservationIgnored private var needsResync = false
    @ObservationIgnored private var activeSession: StoredSession?
    @ObservationIgnored private var activeSessionGeneration: UInt64 = 0
    @ObservationIgnored private var onSessionRotated: (@MainActor (StoredSession, UInt64) async -> Void)?
    @ObservationIgnored private var onReauthRequired: (@MainActor (String) async -> Void)?
    @ObservationIgnored private var uploadCoordinator: UploadCoordinator?
    @ObservationIgnored private var reminderScheduler: ReminderScheduler?

    private var viewerDID = ""
    private var viewerHandle = ""
    private var loadedDay: Date?
    private var loadedZone: String?

    var activeAccountDID: String { viewerDID }

    init(
        preferences: Preferences,
        rootCacheDir: URL = AccountStorage.defaultRootDirectory(),
        reminderScheduler: ReminderScheduler? = nil
    ) {
        self.preferences = preferences
        self.rootCacheDir = rootCacheDir
        self.core = WaffleCore(rootCacheDir: rootCacheDir)
        self.reminderScheduler = reminderScheduler
    }

    private var zone: TimeZone { preferences.effectiveTimeZone }

    /// Starts the store for a signed-in live account using `NewWaffleClient`,
    /// its Keychain DPoP signer, and persisted PQ keyring. Never seeds sample
    /// data. If an earlier open attempt failed, calling `startLive` or `retry()`
    /// retries cleanly.
    func startLive(
        session: StoredSession,
        sessionGeneration: UInt64 = 0,
        onSessionRotated: @escaping @MainActor (StoredSession, UInt64) async -> Void,
        onReauthRequired: @escaping @MainActor (String) async -> Void
    ) async {
        self.onSessionRotated = onSessionRotated
        self.onReauthRequired = onReauthRequired

        // Only skip reopen when this account is already cleanly open.
        if isLiveOpen, !isDemoMode, session.did == viewerDID {
            activeSession = session
            activeSessionGeneration = sessionGeneration
            await uploadCoordinator?.updateSession(session)
            return
        }

        lifecycleGeneration &+= 1
        let myGen = lifecycleGeneration
        isLiveOpen = false

        await resetAccountState(forDID: session.did, handle: "", isDemo: false)
        guard myGen == lifecycleGeneration else { return }
        activeSession = session
        activeSessionGeneration = sessionGeneration

        let signer: KeychainSigner
        do {
            guard let loaded = try KeychainSigner.load(keyID: session.dpopKeyID) else {
                BackgroundUploadRegistry.shared.detachAndInvalidate(
                    identifier: BackgroundUploadRegistry.sessionIdentifier(forDID: session.did)
                )
                todayError = AuthError.keyUnavailable.localizedDescription
                await onReauthRequired(AuthError.keyUnavailable.localizedDescription)
                return
            }
            signer = loaded
        } catch {
            BackgroundUploadRegistry.shared.detachAndInvalidate(
                identifier: BackgroundUploadRegistry.sessionIdentifier(forDID: session.did)
            )
            todayError = error.localizedDescription
            return
        }

        let keyring: KeyringHandle
        do {
            keyring = KeyringHandle(raw: try KeyringStore.loadOrCreate(forDID: session.did))
            keyringNeedsRestore = false
        } catch {
            BackgroundUploadRegistry.shared.detachAndInvalidate(
                identifier: BackgroundUploadRegistry.sessionIdentifier(forDID: session.did)
            )
            keyringNeedsRestore = true
            todayError = "Couldn't unlock your encryption keys: \(error.localizedDescription)"
            return
        }

        let did = session.did
        let capturedSessionGen = sessionGeneration
        let listener = CoreListenerBridge(
            dpopKeyID: session.dpopKeyID,
            onSessionChanged: { [weak self] rotated in
                Task { @MainActor [weak self] in
                    guard let self,
                          self.lifecycleGeneration == myGen,
                          self.viewerDID == rotated.did else { return }
                    self.activeSession = rotated
                    await self.onSessionRotated?(rotated, capturedSessionGen)
                    await self.uploadCoordinator?.updateSession(rotated)
                }
            },
            onDataChanged: { [weak self] scope in
                Task { @MainActor [weak self] in
                    guard let self,
                          self.lifecycleGeneration == myGen,
                          self.viewerDID == did else { return }
                    if scope == "uploads" {
                        await self.refreshPendingUploads()
                    } else {
                        await self.reload()
                    }
                }
            }
        )

        do {
            let now = Date.now
            let tz = zone.identifier
            let opened = try await core.openLive(
                session: session,
                signer: signer,
                keyring: keyring,
                listener: listener,
                now: now,
                tz: tz,
                detailIDs: Array(details.keys)
            )
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
            isLiveOpen = true
            loadedDay = dayStart(now)
            loadedZone = tz
            if let fetchedMe = opened.me {
                me = fetchedMe
                syncPreferencesFromMe(fetchedMe)
            }
            apply(opened.snapshot, for: did)

            // Update reminders from cached data right away so offline launches
            // still keep reminders accurate.
            await scheduleRemindersIfEnabled()
            guard myGen == lifecycleGeneration, did == viewerDID else { return }

            let accountCacheDir = AccountStorage.cacheDirectory(forDID: did, under: rootCacheDir)
            let coordinator = UploadCoordinator(
                session: session,
                signer: signer,
                keyring: keyring,
                cacheDir: accountCacheDir,
                listener: listener,
                onJobsChanged: { [weak self] items in
                    Task { @MainActor [weak self] in
                        guard let self,
                              self.lifecycleGeneration == myGen,
                              self.viewerDID == did else { return }
                        self.pendingUploads = items
                    }
                },
                onUploadCompleted: { [weak self] in
                    Task { @MainActor [weak self] in
                        guard let self,
                              self.lifecycleGeneration == myGen,
                              self.viewerDID == did else { return }
                        await self.sync()
                    }
                },
                onReauthRequired: { [weak self] in
                    Task { @MainActor [weak self] in
                        guard let self,
                              self.lifecycleGeneration == myGen,
                              self.viewerDID == did else { return }
                        await self.onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                    }
                }
            )
            self.uploadCoordinator = coordinator
            await coordinator.start()
            guard myGen == lifecycleGeneration, did == viewerDID else { return }

            // Return immediately with the cached snapshot so launch is never
            // blocked by a slow/offline PDS; run the initial network sync asynchronously.
            Task { @MainActor [weak self] in
                guard let self, self.lifecycleGeneration == myGen, self.viewerDID == did else { return }
                await self.sync()
            }
        } catch is CancellationError {
            return
        } catch {
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
            isLiveOpen = false
            BackgroundUploadRegistry.shared.detachAndInvalidate(
                identifier: BackgroundUploadRegistry.sessionIdentifier(forDID: did)
            )
            todayError = "Couldn't open your account: \(error.localizedDescription)"
        }
    }

    /// Propagates a token refresh performed outside `WaffleClient` (e.g.
    /// `ProfileView` calling `AuthModel.freshSessionForRequest`) to peer live
    /// clients so they do not hold a stale single-use refresh token.
    func notifyExternalSessionRotation(_ rotated: StoredSession, sessionGeneration: UInt64) async {
        guard isLiveOpen,
              viewerDID == rotated.did,
              activeSessionGeneration == sessionGeneration else { return }
        activeSession = rotated
        await uploadCoordinator?.updateSession(rotated)
    }

    /// Re-attaches a freshly restored keyring to the live client and upload
    /// coordinator (only if `did` is still the active account) and triggers a
    /// sync so previously undecryptable items become playable immediately.
    func applyRestoredKeyring(_ keyring: MobileKeyring, forDID did: String) async {
        guard !did.isEmpty, viewerDID == did else { return }
        keyringNeedsRestore = false
        let handle = KeyringHandle(raw: keyring)
        if isLiveOpen {
            await core.attachKeyring(handle)
            await uploadCoordinator?.updateKeyring(handle)
            await sync()
        } else if let session = activeSession,
                  session.did == did,
                  let onSessionRotated,
                  let onReauthRequired {
            await startLive(
                session: session,
                sessionGeneration: activeSessionGeneration,
                onSessionRotated: onSessionRotated,
                onReauthRequired: onReauthRequired
            )
        }
    }

    /// Explicit demo mode for previews and tests only. Never called for an
    /// ordinary signed-in account.
    func startDemo(
        viewerDID did: String = demoViewerDID,
        viewerHandle handle: String = demoViewerHandle
    ) async {
        guard !(isDemoMode && did == viewerDID) else { return }
        lifecycleGeneration &+= 1
        isLiveOpen = false
        await resetAccountState(forDID: did, handle: handle, isDemo: true)
        await seedDemo(viewerDID: did, viewerHandle: handle)
    }

    /// Stops any live client, background uploads and pending notifications, and
    /// clears all in-memory account state. Idempotent so duplicate sign-out /
    /// view-lifecycle calls cannot clobber a newly started account.
    func stop() async {
        // Release any launch-created background URLSession entries that never
        // attached a coordinator (e.g. launch-time reauth or signed-out launch).
        BackgroundUploadRegistry.shared.detachAllOrphans()
        guard !viewerDID.isEmpty || isLiveOpen || isDemoMode || uploadCoordinator != nil else {
            return
        }
        lifecycleGeneration &+= 1
        let myGen = lifecycleGeneration
        isLiveOpen = false
        needsResync = false
        let previousDID = viewerDID
        let wasDemo = isDemoMode
        let coordinator = uploadCoordinator
        uploadCoordinator = nil
        activeSession = nil
        activeSessionGeneration = 0
        clearInMemoryState(viewerDID: "", handle: "", isDemo: false)

        if let coordinator {
            await coordinator.close()
        }
        await core.close()
        await clearReminders()
        guard myGen == lifecycleGeneration else { return }
        if !previousDID.isEmpty, !wasDemo {
            preferences.clearAccount(did: previousDID)
        }
        preferences.setAccount(did: nil)
    }

    /// Syncs the signed-in live account with PDSes and bookmarked conversation
    /// spaces. Coalesces concurrent requests so an upload completion during an
    /// active sync always triggers a follow-up sync.
    func sync() async {
        guard !isDemoMode, isLiveOpen, !viewerDID.isEmpty else { return }
        if isSyncing {
            needsResync = true
            return
        }
        let did = viewerDID
        let myGen = lifecycleGeneration
        isSyncing = true
        defer {
            if self.lifecycleGeneration == myGen {
                self.isSyncing = false
            }
        }

        repeat {
            needsResync = false
            let now = Date.now
            let tz = zone.identifier
            do {
                let result = try await core.sync(
                    viewerDID: did,
                    now: now,
                    tz: tz,
                    detailIDs: Array(details.keys)
                )
                guard myGen == lifecycleGeneration, did == viewerDID else { return }
                loadedDay = dayStart(now)
                loadedZone = tz
                syncError = nil
                lastSyncedAt = .now
                if let syncedMe = result.me {
                    me = syncedMe
                    syncPreferencesFromMe(syncedMe)
                }
                apply(result.snapshot, for: did)
                await scheduleRemindersIfEnabled()
            } catch is CancellationError {
                return
            } catch {
                guard myGen == lifecycleGeneration, did == viewerDID else { return }
                let nsError = error as NSError
                if MobileIsReauthRequired(nsError) {
                    syncError = AuthError.reauthRequired.localizedDescription
                    await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                    return
                }
                syncError = "Couldn't sync: \(error.localizedDescription)"
                if today == nil {
                    todayError = syncError
                }
                return
            }
        } while needsResync && !isDemoMode && isLiveOpen && myGen == lifecycleGeneration && did == viewerDID
    }

    /// Returning to the foreground: in live mode, retries failed open or triggers
    /// foreground sync, resumes pending background uploads, and refreshes day state.
    func handleForeground() async {
        guard !viewerDID.isEmpty else { return }
        if isDemoMode {
            guard let loadedDay, let loadedZone else { return }
            guard dayStart(.now) != loadedDay || zone.identifier != loadedZone else { return }
            await seedDemo(viewerDID: viewerDID, viewerHandle: viewerHandle)
            return
        }
        if !isLiveOpen, let session = activeSession, let onSessionRotated, let onReauthRequired {
            await startLive(
                session: session,
                sessionGeneration: activeSessionGeneration,
                onSessionRotated: onSessionRotated,
                onReauthRequired: onReauthRequired
            )
            return
        }
        if let loadedDay, let loadedZone,
           dayStart(.now) != loadedDay || zone.identifier != loadedZone {
            await reload()
            await scheduleRemindersIfEnabled()
        }
        await uploadCoordinator?.resumePendingUploads()
        await sync()
    }

    /// Today's Retry: retries failed live open, syncs live data when open, or
    /// re-seeds in demo mode.
    func retry() async {
        guard !viewerDID.isEmpty else { return }
        if isDemoMode {
            await seedDemo(viewerDID: viewerDID, viewerHandle: viewerHandle)
        } else if !isLiveOpen, let session = activeSession, let onSessionRotated, let onReauthRequired {
            await startLive(
                session: session,
                sessionGeneration: activeSessionGeneration,
                onSessionRotated: onSessionRotated,
                onReauthRequired: onReauthRequired
            )
        } else {
            await sync()
        }
    }

    /// Friends' Retry: reloads or syncs without wiping existing rows.
    func retryFriends() async {
        if isDemoMode {
            await reload()
        } else {
            await sync()
        }
    }

    /// Updates local `me` metadata after a real `ProfileClient.saveProfile` or
    /// `fetchProfile` call succeeds.
    func applyProfile(_ profile: ProfileSnapshot) {
        guard !viewerDID.isEmpty, profile.did == viewerDID else { return }
        me = Person(
            id: profile.did,
            name: profile.displayName.isEmpty ? (profile.handle.isEmpty ? profile.did : profile.handle) : profile.displayName,
            handle: profile.handle.isEmpty ? me.handle : profile.handle,
            timeZoneID: profile.timeZone.isEmpty ? me.timeZoneID : profile.timeZone,
            colorHex: me.colorHex,
            avatarCID: profile.avatarCID,
            avatarURL: profile.avatarURL
        )
        if !profile.displayName.isEmpty {
            preferences.displayName = profile.displayName
        }
    }

    /// Opens an encrypted remote waffle through `OpenRemoteMedia` for playback.
    func openRemoteMedia(waffleID: String) async throws -> MediaSourceHandle {
        do {
            return try await core.openRemoteMedia(viewerDID: viewerDID, waffleID: waffleID)
        } catch {
            await handleRemotePlaybackError(error)
            throw error
        }
    }

    /// Classifies a remote playback error (open or on-demand segment fetch) and
    /// triggers the sign-out/reauth flow if the session was definitively rejected.
    func handleRemotePlaybackError(_ error: Error) async {
        let nsError = error as NSError
        if MobileIsReauthRequired(nsError) {
            await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
        }
    }

    /// Schedules local due-day reminders via `NextReminders` when enabled.
    /// Queries from just before today's local midnight so today's due-day
    /// reminder is included whenever `todayMidnight + reminderMinutes > now`.
    func scheduleRemindersIfEnabled() async {
        guard !viewerDID.isEmpty else { return }
        let did = viewerDID
        let myGen = lifecycleGeneration
        reminderGeneration &+= 1
        let myReminderGen = reminderGeneration
        let scheduler = resolvedReminderScheduler()
        guard preferences.reminderOn else {
            await scheduler.clearPending()
            return
        }
        let queryOrigin = dayStart(.now).addingTimeInterval(-0.001)
        let currentZone = zone
        let minutes = preferences.reminderMinutes
        guard let dates = try? await core.nextReminders(
            viewerDID: did,
            now: queryOrigin,
            tz: currentZone.identifier,
            count: 15
        ) else { return }
        guard myGen == lifecycleGeneration,
              myReminderGen == reminderGeneration,
              did == viewerDID,
              preferences.reminderOn,
              preferences.reminderMinutes == minutes,
              zone.identifier == currentZone.identifier else { return }
        await scheduler.schedule(
            dueDayMidnights: dates,
            minutesFromMidnight: minutes,
            timeZone: currentZone
        )
    }

    private func clearReminders() async {
        reminderGeneration &+= 1
        let scheduler = resolvedReminderScheduler()
        await scheduler.clearPending()
    }

    private func resolvedReminderScheduler() -> ReminderScheduler {
        if let reminderScheduler {
            return reminderScheduler
        }
        let created = ReminderScheduler()
        reminderScheduler = created
        return created
    }

    // MARK: - Uploads

    func refreshPendingUploads() async {
        guard let coordinator = uploadCoordinator else {
            pendingUploads = []
            return
        }
        pendingUploads = await coordinator.pendingItems()
    }

    func retryUpload(_ uploadID: String) async {
        await uploadCoordinator?.retryUpload(uploadID)
    }

    func cancelUpload(_ uploadID: String) async {
        await uploadCoordinator?.cancelUpload(uploadID)
    }

    // MARK: - Internal state transitions

    private func resetAccountState(forDID did: String, handle: String, isDemo: Bool) async {
        if let coordinator = uploadCoordinator {
            await coordinator.close()
            uploadCoordinator = nil
        }
        await core.close()
        await clearReminders()
        preferences.setAccount(did: did, isDemo: isDemo)
        clearInMemoryState(viewerDID: did, handle: handle, isDemo: isDemo)
    }

    private func clearInMemoryState(viewerDID did: String, handle: String, isDemo: Bool) {
        isDemoMode = isDemo
        isSyncing = false
        syncError = nil
        lastSyncedAt = nil
        keyringNeedsRestore = false
        viewerDID = did
        viewerHandle = handle
        me = Person(id: did, name: "", handle: handle, timeZoneID: zone.identifier, colorHex: 0xD2A24C)
        today = nil
        conversations = []
        details = [:]
        pendingUploads = []
        detailSequence = [:]
        unseenByConversation = [:]
        unseenReadAt = nil
        unseenZone = nil
        todayError = nil
        friendsError = nil
        loadedDay = nil
        loadedZone = nil
    }

    private func seedDemo(viewerDID did: String, viewerHandle handle: String) async {
        let now = Date.now
        let tz = zone.identifier
        do {
            let seeded = try await core.seedDemo(
                viewerDID: did,
                viewerHandle: handle,
                now: now,
                tz: tz,
                detailIDs: Array(details.keys)
            )
            guard did == viewerDID, seeded.snapshot.sequence > appliedSequence else { return }
            loadedDay = dayStart(now)
            loadedZone = tz
            me = seeded.me
                ?? Person(id: did, name: "", handle: handle, timeZoneID: tz, colorHex: 0xD2A24C)
            apply(seeded.snapshot, for: did)
        } catch {
            guard did == viewerDID else { return }
            todayError = "Couldn't open demo waffles."
        }
    }

    private func syncPreferencesFromMe(_ person: Person) {
        if preferences.displayName.isEmpty, !person.name.isEmpty, person.name != person.id {
            preferences.displayName = person.name
        }
    }

    private func reload() async {
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        guard !viewer.isEmpty,
              let snapshot = try? await core.snapshot(
                  viewerDID: viewer, now: .now, tz: zone.identifier, detailIDs: Array(details.keys)
              ) else { return }
        guard myGen == lifecycleGeneration, viewer == viewerDID else { return }
        apply(snapshot, for: viewer)
    }

    private func apply(_ snapshot: WaffleCore.Snapshot, for viewer: String) {
        guard viewer == viewerDID, snapshot.sequence > appliedSequence else { return }
        appliedSequence = snapshot.sequence
        if let day = snapshot.today {
            today = day
            todayError = nil
            unseenByConversation = snapshot.unseen
            unseenReadAt = snapshot.readAt
            unseenZone = snapshot.timeZoneID
        } else {
            todayError = "Couldn't load today."
        }
        if let list = snapshot.conversations {
            conversations = list
            friendsError = nil
        } else {
            friendsError = conversations.isEmpty
                ? "Couldn't load your friends."
                : "Couldn't refresh. Showing what we had."
        }
        for (id, detail) in snapshot.details where snapshot.sequence > detailSequence[id] ?? 0 {
            details[id] = detail
            detailSequence[id] = snapshot.sequence
        }
        prefetchThumbnails()
    }

    private func prefetchThumbnails() {
        var urls = conversations.compactMap { $0.latest }.filter { !$0.isRemoteEncrypted }.map(\.fileURL)
        if let today {
            urls += today.newWaffles.filter { !$0.isRemoteEncrypted }.map(\.fileURL)
            urls += today.recent.filter { !$0.isRemoteEncrypted }.map(\.fileURL)
        }
        ThumbnailCache.shared.prefetch(urls)
    }

    // MARK: - Screens

    func conversation(id: Conversation.ID) -> Conversation? {
        conversationsByID[id]
    }

    @discardableResult
    func refreshDetail(_ id: Conversation.ID) async -> Bool {
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        let read = await core.detail(viewerDID: viewer, id: id, now: .now, tz: zone.identifier)
        guard let detail = read.detail else { return false }
        guard myGen == lifecycleGeneration, viewer == viewerDID else { return false }
        if read.sequence > detailSequence[id] ?? 0 {
            details[id] = detail
            detailSequence[id] = read.sequence
        }
        return true
    }

    func prefetchDetail(_ id: Conversation.ID) async {
        if details[id] == nil {
            await refreshDetail(id)
        }
        guard let detail = details[id] else { return }
        let localURLs = detail.rounds.prefix(3)
            .flatMap(\.waffles)
            .filter { !$0.isRemoteEncrypted }
            .map(\.fileURL)
        ThumbnailCache.shared.prefetch(localURLs)
    }

    func unseen(in conversationID: Conversation.ID) async -> [Waffle]? {
        if let ready = readyUnseen(in: conversationID) {
            return ready
        }
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        let result = try? await core.unseen(viewerDID: viewer, conversationID: conversationID, now: .now, tz: zone.identifier)
        return (myGen == lifecycleGeneration && viewer == viewerDID) ? result : nil
    }

    func readyUnseen(in conversationID: Conversation.ID) -> [Waffle]? {
        guard unseenZone == zone.identifier, let unseenReadAt,
              dayStart(unseenReadAt) == dayStart(.now),
              let ready = unseenByConversation[conversationID], !ready.isEmpty else { return nil }
        return ready
    }

    // MARK: - Changes

    func markSeen(_ ids: [Waffle.ID]) {
        guard !ids.isEmpty else { return }
        let seen = Set(ids)
        unseenByConversation = unseenByConversation.mapValues { $0.filter { !seen.contains($0.id) } }
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        let now = Date.now
        let tz = zone.identifier
        let detailIDs = Array(details.keys)
        Task {
            do {
                let result = try await core.markSeen(
                    viewerDID: viewer,
                    ids: ids,
                    now: now,
                    tz: tz,
                    detailIDs: detailIDs
                )
                guard myGen == lifecycleGeneration, viewer == viewerDID else { return }
                apply(result.snapshot, for: viewer)
                if let syncError = result.syncError {
                    let nsError = syncError as NSError
                    if MobileIsReauthRequired(nsError) {
                        await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                    } else {
                        print("waffle: readState sync failed (local state saved): \(syncError)")
                    }
                }
            } catch is CancellationError {
                return
            } catch {
                print("waffle: mark seen failed: \(error)")
                if myGen == lifecycleGeneration, viewer == viewerDID {
                    await reload()
                }
            }
        }
    }

    /// Sends a recorded clip:
    /// - In live mode: segments to HEVC+AAC fMP4 (<=720p/30fps, 2.5 Mbps cap),
    ///   prepares sealed blobs in `UploadManager`, and starts background upload.
    ///   Never calls `AddLocalWaffle` or reports local-only save as sent.
    /// - In explicit demo mode: inserts into the demo cache via `AddLocalWaffle`.
    func send(to conversationID: Conversation.ID, fileURL: URL) async -> SendOutcome {
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        guard !viewer.isEmpty else { return .failed("Not signed in.") }

        if isDemoMode {
            let media = await LocalClip.inspect(fileURL)
            guard myGen == lifecycleGeneration, viewer == viewerDID else { return .failed("Account changed.") }
            do {
                let snapshot = try await core.addDemoLocalWaffle(
                    viewerDID: viewer,
                    conversationID: conversationID,
                    localPath: fileURL.path(percentEncoded: false),
                    now: .now,
                    tz: zone.identifier,
                    media: media,
                    detailIDs: Array(details.keys)
                )
                apply(snapshot, for: viewer)
                return .savedLocally
            } catch {
                return .failed("Couldn't save demo clip.")
            }
        }

        guard let coordinator = uploadCoordinator else {
            return .failed("Upload queue is not ready.")
        }

        let stagingDir = FileManager.default.temporaryDirectory
            .appending(path: "waffle-stage-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: stagingDir) }

        do {
            let staged = try await MediaSegmenter.segment(inputURL: fileURL, outputDirectory: stagingDir)
            guard myGen == lifecycleGeneration, viewer == viewerDID else {
                return .failed("Account changed.")
            }
            let uploadID = try await coordinator.enqueue(
                conversationID: conversationID,
                stagingDir: stagingDir,
                aspectWidth: staged.aspectWidth,
                aspectHeight: staged.aspectHeight
            )
            guard myGen == lifecycleGeneration, viewer == viewerDID else {
                await coordinator.cancelUpload(uploadID)
                return .failed("Account changed.")
            }
            try? FileManager.default.removeItem(at: fileURL)
            return .queuedForUpload(uploadID: uploadID)
        } catch is CancellationError {
            return .failed("Upload cancelled.")
        } catch {
            let nsError = error as NSError
            if MobileIsReauthRequired(nsError) {
                await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                return .failed(AuthError.reauthRequired.localizedDescription)
            }
            return .failed(error.localizedDescription)
        }
    }

    // MARK: - Wording built from the core's fields

    func subtitle(for turn: Turn) -> String {
        let conversation = turn.conversation
        let base: String
        switch conversation.kind {
        case .direct:
            base = turn.peerSent ? "Already sent" : "Nobody yet today"
        case .group:
            base = "\(turn.sentCount) of \(turn.total) in"
        }

        if conversation.kind == .direct,
           let peer = conversation.members.first,
           let time = localTimeText(for: peer) {
            return "\(base) · \(time) there"
        }
        return base
    }

    func localTimeText(for person: Person) -> String? {
        guard person.zone.identifier != zone.identifier else { return nil }
        return Formats.time(.now, in: person.zone)
    }

    func recordedTimeText(for waffle: Waffle) -> String? {
        guard waffle.author.id != me.id else { return nil }
        guard waffle.author.zone.identifier != zone.identifier else { return nil }
        return "\(Formats.time(waffle.recordedAt, in: waffle.author.zone)) their time"
    }

    func archiveSubtitle(for conversation: Conversation) -> String {
        let schedule = Schedule.short(conversation.daysMask)
        if conversation.kind == .group {
            return "\(schedule) · \(conversation.members.count + 1) people"
        }
        let weeks = Schedule.weeks(since: conversation.since)
        return "\(schedule) · \(weeks) week\(weeks == 1 ? "" : "s")"
    }

    func scheduleName(for conversation: Conversation) -> String {
        Schedule.name(conversation.daysMask)
    }

    func placeName(for person: Person) -> String {
        person.placeName
    }

    private func dayStart(_ date: Date) -> Date {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = zone
        return calendar.startOfDay(for: date)
    }
}

/// The length and shape of a clip the app just recorded, for the core's
/// cosmetic fields. Zero when the file cannot say.
enum LocalClip {
    struct Media: Sendable {
        var durationMs: Int64 = 0
        var width: Int64 = 0
        var height: Int64 = 0
    }

    static func inspect(_ url: URL) async -> Media {
        let asset = AVURLAsset(url: url)
        var media = Media()
        if let duration = try? await asset.load(.duration) {
            let seconds = CMTimeGetSeconds(duration)
            if seconds.isFinite, seconds > 0 {
                media.durationMs = Int64((seconds * 1000).rounded())
            }
        }
        guard let track = try? await asset.loadTracks(withMediaType: .video).first,
              let size = try? await track.load(.naturalSize),
              let transform = try? await track.load(.preferredTransform) else {
            return media
        }
        let shown = size.applying(transform)
        media.width = Int64(abs(shown.width).rounded())
        media.height = Int64(abs(shown.height).rounded())
        return media
    }
}
