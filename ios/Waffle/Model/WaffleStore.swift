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
    /// Valid only after a live open or explicit demo seed succeeds; late
    /// requests from another account must not read or mutate the active client.
    private var activeViewerDID = ""
    /// People the current snapshot has been asked about, so one screen does not
    /// ask the core for the same author twice.
    private var people: [String: Person] = [:]

    init(rootCacheDir: URL = AccountStorage.defaultRootDirectory()) {
        self.rootCacheDir = rootCacheDir
    }

    /// Closes any active core client and clears in-memory state.
    func close() {
        client?.close()
        client = nil
        listener = nil
        activeViewerDID = ""
        people.removeAll()
        mode = .closed
    }

    /// Opens a signed-in live `MobileWaffleClient` with the account's isolated
    /// cache directory, DPoP signer, callbacks, and persisted PQ keyring.
    /// Returns whatever cached snapshot already exists on disk (empty on first
    /// launch; never sample data).
    func openLive(
        session: StoredSession,
        signer: KeychainSigner,
        keyring: KeyringHandle,
        listener: CoreListenerBridge,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> (me: Person?, snapshot: Snapshot) {
        await CoreSetup.ready()
        close()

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
        guard case .live = mode, let client else {
            throw CoreError.unavailable("sync")
        }
        try await runCoreBlocking(UncheckedBox {
            try client.sync()
        })
        try requireViewer(viewerDID)
        people.removeAll()
        let me = person(viewerDID)
        let snap = try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
        return (me, snap)
    }

    /// Opens an encrypted remote waffle from the network via `OpenRemoteMedia`.
    func openRemoteMedia(viewerDID: String, waffleID: String) async throws -> MediaSourceHandle {
        try requireViewer(viewerDID)
        guard case .live = mode, let client else {
            throw CoreError.unavailable("remote playback")
        }
        return try await runCoreBlocking(UncheckedBox {
            MediaSourceHandle(raw: try client.openRemoteMedia(waffleID))
        })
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

    /// Every conversation for Friends, or a failure: no conversations at all is
    /// an answer, not the same thing as the core not answering.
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

    /// Other members' unseen waffles of the current round, in play order.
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

    /// Everything the app keeps on screen, read in one turn of the actor, so a
    /// change and the screens it makes stale come back together and the main
    /// actor is touched once. Nil means that read failed.
    struct Snapshot: Sendable {
        /// Increases with every read, in the order the actor ran them, so the
        /// store can drop an answer that arrives after a newer one.
        let sequence: Int
        /// The temporal context of cached unseen results, not a round rule.
        let readAt: Date
        let timeZoneID: String
        var today: TodayData?
        /// Each New conversation's unseen waffles, in play order.
        var unseen: [String: [Waffle]]
        var conversations: [Conversation]?
        /// The conversation screens the store asked to keep fresh.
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

    /// Marks waffles seen locally, and when signed in pushes `readState` via
    /// `MarkSeenAndSync`. Local state is always saved first; any remote push
    /// error is returned alongside the refreshed snapshot.
    func markSeen(
        viewerDID: String,
        ids: [String],
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> (snapshot: Snapshot, syncError: Error?) {
        try requireViewer(viewerDID)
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
                // MarkSeenAndSync commits locally before pushing remote readState;
                // keep the local update and report the remote push error.
                syncError = error
            }
        case .demo:
            try client.markSeen(list)
        case .closed:
            throw CoreError.unavailable("the current account")
        }
        try requireViewer(viewerDID)
        let snap = try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
        return (snap, syncError)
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

    /// One conversation's screen, with the sequence it was read at.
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
            // The core names it (a 1:1 after the peer, a group after its title);
            // the screens show that name as given (`spec/conversations.md`).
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

    /// A stable avatar colour per person, from the DID, so the same face keeps
    /// the same colour across launches.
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

    private(set) var me = Person(id: "", name: "", handle: "", timeZoneID: "", colorHex: 0xD2A24C)
    private(set) var today: TodayData?
    private(set) var conversations: [Conversation] = [] {
        didSet { conversationsByID = Dictionary(conversations.map { ($0.id, $0) }) { first, _ in first } }
    }
    /// Tiles look their conversation up on every render.
    @ObservationIgnored private var conversationsByID: [Conversation.ID: Conversation] = [:]

    /// Conversation screens already read, so opening one again draws at once;
    /// the screen still refreshes it.
    private(set) var details: [Conversation.ID: ConversationDetailData] = [:]

    /// Active and failed background uploads for the current signed-in account.
    private(set) var pendingUploads: [UploadItem] = []

    /// Each New conversation's unseen waffles in play order, read with Today,
    /// so tapping a New tile opens the player without asking the core first.
    @ObservationIgnored private var unseenByConversation: [Conversation.ID: [Waffle]] = [:]
    @ObservationIgnored private var unseenReadAt: Date?
    @ObservationIgnored private var unseenZone: String?

    /// Why Today has nothing to show: the core could not open the cache or read
    /// the day.
    private(set) var todayError: String?

    /// Why Friends may be short of rows: the core could not read the
    /// conversations.
    private(set) var friendsError: String?

    /// Explicit demo viewer constants (used only by `startDemo`).
    static let demoViewerDID = "did:demo:robin"
    static let demoViewerHandle = "robin.bsky.social"

    @ObservationIgnored private var appliedSequence = 0
    @ObservationIgnored private var detailSequence: [Conversation.ID: Int] = [:]
    @ObservationIgnored private var requestedViewerDID = ""
    @ObservationIgnored private var activeSession: StoredSession?
    @ObservationIgnored private var onSessionRotated: (@MainActor (StoredSession) -> Void)?
    @ObservationIgnored private var onReauthRequired: (@MainActor (String) async -> Void)?
    @ObservationIgnored private var uploadCoordinator: UploadCoordinator?
    @ObservationIgnored private var reminderScheduler: ReminderScheduler?

    private var viewerDID = ""
    private var viewerHandle = ""
    private var loadedDay: Date?
    private var loadedZone: String?

    init(
        preferences: Preferences,
        rootCacheDir: URL = AccountStorage.defaultRootDirectory()
    ) {
        self.preferences = preferences
        self.rootCacheDir = rootCacheDir
        self.core = WaffleCore(rootCacheDir: rootCacheDir)
    }

    /// My time zone, which every rule is asked for in.
    private var zone: TimeZone { preferences.effectiveTimeZone }

    /// Starts the store for a signed-in live account using `NewWaffleClient`,
    /// its Keychain DPoP signer, and persisted PQ keyring. Never seeds sample data.
    func startLive(
        session: StoredSession,
        onSessionRotated: @escaping @MainActor (StoredSession) -> Void,
        onReauthRequired: @escaping @MainActor (String) async -> Void
    ) async {
        self.onSessionRotated = onSessionRotated
        self.onReauthRequired = onReauthRequired

        if session.did == requestedViewerDID, !isDemoMode, activeSession != nil {
            activeSession = session
            return
        }

        await resetAccountState(forDID: session.did, handle: "", isDemo: false)
        requestedViewerDID = session.did
        activeSession = session

        let signer: KeychainSigner
        do {
            guard let loaded = try KeychainSigner.load(keyID: session.dpopKeyID) else {
                todayError = AuthError.keyUnavailable.localizedDescription
                await onReauthRequired(AuthError.keyUnavailable.localizedDescription)
                return
            }
            signer = loaded
        } catch {
            todayError = error.localizedDescription
            return
        }

        let keyring: KeyringHandle
        do {
            keyring = KeyringHandle(raw: try KeyringStore.loadOrCreate(forDID: session.did))
        } catch {
            todayError = "Couldn't unlock your encryption keys: \(error.localizedDescription)"
            return
        }

        let did = session.did
        let listener = CoreListenerBridge(
            dpopKeyID: session.dpopKeyID,
            onSessionChanged: { [weak self] rotated in
                Task { @MainActor [weak self] in
                    guard let self, self.viewerDID == rotated.did else { return }
                    self.activeSession = rotated
                    self.onSessionRotated?(rotated)
                }
            },
            onDataChanged: { [weak self] scope in
                Task { @MainActor [weak self] in
                    guard let self, self.viewerDID == did else { return }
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
            guard did == viewerDID else { return }
            loadedDay = dayStart(now)
            loadedZone = tz
            if let fetchedMe = opened.me {
                me = fetchedMe
                syncPreferencesFromMe(fetchedMe)
            }
            apply(opened.snapshot, for: did)

            let accountCacheDir = AccountStorage.cacheDirectory(forDID: did, under: rootCacheDir)
            let coordinator = UploadCoordinator(
                session: session,
                signer: signer,
                keyring: keyring,
                cacheDir: accountCacheDir,
                listener: listener,
                onJobsChanged: { [weak self] items in
                    Task { @MainActor [weak self] in
                        guard let self, self.viewerDID == did else { return }
                        self.pendingUploads = items
                    }
                },
                onUploadCompleted: { [weak self] in
                    Task { @MainActor [weak self] in
                        guard let self, self.viewerDID == did else { return }
                        await self.sync()
                    }
                },
                onReauthRequired: { [weak self] in
                    Task { @MainActor [weak self] in
                        guard let self, self.viewerDID == did else { return }
                        await self.onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                    }
                }
            )
            self.uploadCoordinator = coordinator
            await coordinator.start()

            await sync()
        } catch {
            guard did == viewerDID else { return }
            todayError = "Couldn't open your account: \(error.localizedDescription)"
        }
    }

    /// Explicit demo mode for previews and tests only. Never called for an
    /// ordinary signed-in account.
    func startDemo(
        viewerDID did: String = demoViewerDID,
        viewerHandle handle: String = demoViewerHandle
    ) async {
        guard !(isDemoMode && did == requestedViewerDID) else { return }
        await resetAccountState(forDID: did, handle: handle, isDemo: true)
        requestedViewerDID = did
        await seedDemo(viewerDID: did, viewerHandle: handle)
    }

    /// Stops any live client and clears all in-memory account state (used on sign-out).
    func stop() async {
        let previousDID = viewerDID
        requestedViewerDID = ""
        activeSession = nil
        if let coordinator = uploadCoordinator {
            await coordinator.close()
            uploadCoordinator = nil
        }
        await core.close()
        if !previousDID.isEmpty, !isDemoMode {
            preferences.clearAccount(did: previousDID)
        }
        preferences.setAccount(did: nil)
        clearInMemoryState(viewerDID: "", handle: "", isDemo: false)
    }

    /// Syncs the signed-in live account with PDSes and bookmarked conversation
    /// spaces. No-op in demo mode.
    func sync() async {
        guard !isDemoMode, !viewerDID.isEmpty else { return }
        guard !isSyncing else { return }
        let did = viewerDID
        isSyncing = true
        defer { isSyncing = false }

        let now = Date.now
        let tz = zone.identifier
        do {
            let result = try await core.sync(
                viewerDID: did,
                now: now,
                tz: tz,
                detailIDs: Array(details.keys)
            )
            guard did == viewerDID else { return }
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
        } catch {
            guard did == viewerDID else { return }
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
        }
    }

    /// Returning to the foreground: in live mode, triggers foreground sync,
    /// resumes any pending background uploads, and refreshes day state if the
    /// date or time zone changed. In demo mode, re-seeds if the day changed.
    func handleForeground() async {
        guard !viewerDID.isEmpty else { return }
        if isDemoMode {
            guard let loadedDay, let loadedZone else { return }
            guard dayStart(.now) != loadedDay || zone.identifier != loadedZone else { return }
            await seedDemo(viewerDID: viewerDID, viewerHandle: viewerHandle)
            return
        }
        if let loadedDay, let loadedZone,
           dayStart(.now) != loadedDay || zone.identifier != loadedZone {
            await reload()
        }
        await uploadCoordinator?.resumePendingUploads()
        await sync()
    }

    /// Today's Retry: syncs live data when signed in, or re-seeds in demo mode.
    func retry() async {
        guard !viewerDID.isEmpty else { return }
        if isDemoMode {
            await seedDemo(viewerDID: viewerDID, viewerHandle: viewerHandle)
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
        try await core.openRemoteMedia(viewerDID: viewerDID, waffleID: waffleID)
    }

    /// Schedules local due-day reminders via `NextReminders` when enabled.
    func scheduleRemindersIfEnabled() async {
        guard !viewerDID.isEmpty else { return }
        if reminderScheduler == nil {
            reminderScheduler = ReminderScheduler()
        }
        guard let scheduler = reminderScheduler else { return }
        guard preferences.reminderOn else {
            await scheduler.clearPending()
            return
        }
        guard let dates = try? await core.nextReminders(
            viewerDID: viewerDID,
            now: .now,
            tz: zone.identifier,
            count: 14
        ) else { return }
        await scheduler.schedule(
            dueDayMidnights: dates,
            minutesFromMidnight: preferences.reminderMinutes,
            timeZone: zone
        )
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
        preferences.setAccount(did: did, isDemo: isDemo)
        clearInMemoryState(viewerDID: did, handle: handle, isDemo: isDemo)
    }

    private func clearInMemoryState(viewerDID did: String, handle: String, isDemo: Bool) {
        isDemoMode = isDemo
        isSyncing = false
        syncError = nil
        lastSyncedAt = nil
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

    /// Re-reads the screens the app keeps up to date: Today, Friends and the
    /// conversations already opened.
    private func reload() async {
        let viewer = viewerDID
        guard !viewer.isEmpty,
              let snapshot = try? await core.snapshot(
                  viewerDID: viewer, now: .now, tz: zone.identifier, detailIDs: Array(details.keys)
              ) else { return }
        apply(snapshot, for: viewer)
    }

    /// Publishes a snapshot, all at once. A failed read leaves that screen's
    /// last good rows in place and sets its error, so an empty list keeps
    /// meaning "nothing here".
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

    /// Starts on the frames Today and Friends are about to draw (local files only).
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

    /// Reads one conversation's rounds into `details`. False when the core
    /// could not answer, which leaves what was there.
    @discardableResult
    func refreshDetail(_ id: Conversation.ID) async -> Bool {
        let viewer = viewerDID
        let read = await core.detail(viewerDID: viewer, id: id, now: .now, tz: zone.identifier)
        guard let detail = read.detail else { return false }
        guard viewer == viewerDID else { return false }
        if read.sequence > detailSequence[id] ?? 0 {
            details[id] = detail
            detailSequence[id] = read.sequence
        }
        return true
    }

    /// A Friends row came on screen: read its conversation ahead of the tap.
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

    /// The conversation's unseen waffles, in play order: what a New tile opens.
    /// Nil when the core could not answer, which is not the same as none left.
    func unseen(in conversationID: Conversation.ID) async -> [Waffle]? {
        if let ready = readyUnseen(in: conversationID) {
            return ready
        }
        let viewer = viewerDID
        let result = try? await core.unseen(viewerDID: viewer, conversationID: conversationID, now: .now, tz: zone.identifier)
        return viewer == viewerDID ? result : nil
    }

    /// The same, when it was already read with Today: no wait at all.
    func readyUnseen(in conversationID: Conversation.ID) -> [Waffle]? {
        guard unseenZone == zone.identifier, let unseenReadAt,
              dayStart(unseenReadAt) == dayStart(.now),
              let ready = unseenByConversation[conversationID], !ready.isEmpty else { return nil }
        return ready
    }

    // MARK: - Changes

    /// Marks waffles as watched locally and, when signed in, pushes readState
    /// through `MarkSeenAndSync`.
    func markSeen(_ ids: [Waffle.ID]) {
        guard !ids.isEmpty else { return }
        let seen = Set(ids)
        unseenByConversation = unseenByConversation.mapValues { $0.filter { !seen.contains($0.id) } }
        let viewer = viewerDID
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
                apply(result.snapshot, for: viewer)
                if let syncError = result.syncError {
                    let nsError = syncError as NSError
                    if MobileIsReauthRequired(nsError) {
                        await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                    } else {
                        print("waffle: readState sync failed (local state saved): \(syncError)")
                    }
                }
            } catch {
                print("waffle: mark seen failed: \(error)")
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
        guard !viewer.isEmpty else { return .failed("Not signed in.") }

        if isDemoMode {
            let media = await LocalClip.inspect(fileURL)
            guard viewer == viewerDID else { return .failed("Account changed.") }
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
            guard viewer == viewerDID else { return .failed("Account changed.") }
            let uploadID = try await coordinator.enqueue(
                conversationID: conversationID,
                stagingDir: stagingDir,
                aspectWidth: staged.aspectWidth,
                aspectHeight: staged.aspectHeight
            )
            // The source recording is now sealed and staged inside UploadManager;
            // remove the raw recording copy.
            try? FileManager.default.removeItem(at: fileURL)
            return .queuedForUpload(uploadID: uploadID)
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

    /// "Already sent" or "Nobody yet today" for a 1:1, "N of M in" for a group.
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

    /// A friend's current local time, or nil when it is the same as mine.
    func localTimeText(for person: Person) -> String? {
        guard person.zone.identifier != zone.identifier else { return nil }
        return Formats.time(.now, in: person.zone)
    }

    /// When a waffle was recorded where its sender lives, e.g. "8:10 am their
    /// time". Nothing when it is my own, or their zone is mine: one clock is
    /// enough (`design/ui-build.md`, screen 10).
    func recordedTimeText(for waffle: Waffle) -> String? {
        guard waffle.author.id != me.id else { return nil }
        guard waffle.author.zone.identifier != zone.identifier else { return nil }
        return "\(Formats.time(waffle.recordedAt, in: waffle.author.zone)) their time"
    }

    /// The Friends row: "Wednesdays · 48 weeks" or "Wed & Sun · 5 people".
    func archiveSubtitle(for conversation: Conversation) -> String {
        let schedule = Schedule.short(conversation.daysMask)
        if conversation.kind == .group {
            return "\(schedule) · \(conversation.members.count + 1) people"
        }
        let weeks = Schedule.weeks(since: conversation.since)
        return "\(schedule) · \(weeks) week\(weeks == 1 ? "" : "s")"
    }

    /// A conversation's days spelled out: "Wednesday and Sunday".
    func scheduleName(for conversation: Conversation) -> String {
        Schedule.name(conversation.daysMask)
    }

    /// The place a person's zone names, e.g. "Hong Kong".
    func placeName(for person: Person) -> String {
        person.placeName
    }

    // MARK: - Calendar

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
