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
    /// One shared refresh authority/DPoP prover per live account, shared by the
    /// WaffleClient, UploadManager and coordinated Profile save.
    private var coordinator: CoordinatorHandle?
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
        coordinator?.close()
        coordinator = nil
        listener = nil
        activeViewerDID = ""
        people.removeAll()
        mode = .closed
    }

    /// Attaches (or detaches) a restored/rotated keyring on the active live
    /// client only when the requested DID is still the live viewer, so a stale
    /// async restore can never attach an old account's keys to a new one.
    func attachKeyring(_ keyring: KeyringHandle?, forDID did: String) {
        guard case .live = mode, activeViewerDID == did else { return }
        client?.attach(keyring?.raw)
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
        keyring: KeyringHandle?,
        listener: CoreListenerBridge,
        now: Date,
        tz: String,
        detailIDs: [String],
        groupHost: String? = nil
    ) async throws -> (me: Person?, snapshot: Snapshot, coordinator: CoordinatorHandle) {
        close()
        let myGen = openGeneration

        await CoreSetup.ready()
        guard myGen == openGeneration else { throw CancellationError() }

        let accountDir = AccountStorage.cacheDirectory(forDID: session.did, under: rootCacheDir)
        try AccountStorage.ensureDirectory(accountDir)

        let coreSession = session.coreSession()
        let path = accountDir.path(percentEncoded: false)
        let coord = try await runCoreBlocking(UncheckedBox {
            var error: NSError?
            guard let coord = MobileNewSessionCoordinator(coreSession, signer, listener, &error) else {
                throw error ?? CoreError.unavailable("your account")
            }
            return CoordinatorHandle(raw: coord, dpopKeyID: session.dpopKeyID)
        })
        let created: MobileWaffleClient
        do {
            created = try await runCoreBlocking(UncheckedBox {
                var error: NSError?
                guard let client = MobileNewWaffleClientWithCoordinator(
                    coord.raw,
                    path,
                    listener,
                    &error
                ) else {
                    throw error ?? CoreError.unavailable("your account")
                }
                if let groupHost, !groupHost.isEmpty {
                    do {
                        try client.setGroupHost(groupHost)
                    } catch {
                        client.close()
                        throw error
                    }
                }
                if let keyring {
                    client.attach(keyring.raw)
                }
                return client
            })
        } catch {
            coord.close()
            throw error
        }

        guard myGen == openGeneration else {
            created.close()
            coord.close()
            throw CancellationError()
        }

        client = created
        coordinator = coord
        self.listener = listener
        mode = .live(did: session.did)
        activeViewerDID = session.did
        people.removeAll()

        let me = person(session.did)
        let snap = try snapshot(viewerDID: session.did, now: now, tz: tz, detailIDs: detailIDs)
        return (me, snap, coord)
    }

    /// Key-backup lookup/publish calls over the active coordinated client.
    func fetchKeyBackup(viewerDID: String) async throws -> Data {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        let client = try requireClient()
        let data = try await runCoreBlocking(UncheckedBox {
            try client.fetchKeyBackup()
        })
        guard myGen == openGeneration else { throw CancellationError() }
        return data
    }

    func publishDeclaration(viewerDID: String) async throws {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        let client = try requireClient()
        try await runCoreBlocking(UncheckedBox {
            try client.publishDeclaration()
        })
        guard myGen == openGeneration else { throw CancellationError() }
    }

    func publishKeyBackup(viewerDID: String, backupJSON: Data) async throws {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        let client = try requireClient()
        try await runCoreBlocking(UncheckedBox {
            try client.publishKeyBackup(backupJSON)
        })
        guard myGen == openGeneration else { throw CancellationError() }
    }

    func publishMemberKey(viewerDID: String, conversationID: String) async throws {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        let client = try requireClient()
        try await runCoreBlocking(UncheckedBox {
            try client.publishMemberKey(conversationID)
        })
        guard myGen == openGeneration else { throw CancellationError() }
    }

    /// Starts or reuses the single 1:1 conversation through the core's
    /// authoritative `StartDirect` deduplication and returns its view plus a
    /// fresh cache snapshot.
    func startDirect(
        viewerDID: String,
        handleOrDID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        guard case .live = mode, let client else {
            throw CoreError.unavailable("a direct conversation")
        }
        let raw = try await runCoreBlocking(UncheckedBox {
            try client.startDirect(handleOrDID)
        })
        guard myGen == openGeneration else { throw CancellationError() }
        try requireViewer(viewerDID)
        let conversation = conversation(raw, client)
        let snap = try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
        return ConversationInvitationResult(conversation: conversation, snapshot: snap)
    }

    /// Accepts an out-of-band conversation invitation through the core's
    /// `Accept` (which verifies real space access before bookmarking it).
    func accept(
        viewerDID: String,
        conversationID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult {
        try requireViewer(viewerDID)
        let myGen = openGeneration
        guard case .live = mode, let client else {
            throw CoreError.unavailable("the invitation")
        }
        let raw = try await runCoreBlocking(UncheckedBox {
            try client.accept(conversationID)
        })
        guard myGen == openGeneration else { throw CancellationError() }
        try requireViewer(viewerDID)
        let conversation = conversation(raw, client)
        let snap = try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
        return ConversationInvitationResult(conversation: conversation, snapshot: snap)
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

/// Thread-safe reference to the live coordinator captured by the Go listener
/// so its synchronous rotation callback can validate freshness before the
/// Keychain critical section writes.
private final class RotationCoordinatorReference: @unchecked Sendable {
    private let lock = NSLock()
    private var coordinator: CoordinatorHandle?

    func set(_ coordinator: CoordinatorHandle?) {
        lock.lock()
        self.coordinator = coordinator
        lock.unlock()
    }

    func current() -> CoordinatorHandle? {
        lock.lock()
        defer { lock.unlock() }
        return coordinator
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
    private let groupHost: String?
    private let errorClassifier: CoreErrorClassifier
    private let keyBackendFactory: @Sendable (String, WaffleCore) -> any AccountKeyBackend
    private let conversationBackend: any ConversationInvitationBackend

    private(set) var isDemoMode = false
    private(set) var isSyncing = false
    private(set) var syncError: String?
    private(set) var lastSyncedAt: Date?
    /// True when the local keyring for the signed-in account could not be unlocked
    /// (corrupt/partial) or a remote backup exists and needs explicit restore.
    private(set) var keyringNeedsRestore = false
    private(set) var keyringRestoreMessage: String?
    private(set) var keyringSetupError: String?
    private(set) var keyPublicationError: String?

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
    @ObservationIgnored private var sessionCoordinator: CoordinatorHandle?
    @ObservationIgnored private let rotationCoordinator = RotationCoordinatorReference()
    @ObservationIgnored private var keyManager: KeyMaterialManager?
    @ObservationIgnored private var keyringHandle: KeyringHandle?
    @ObservationIgnored private var reminderScheduler: ReminderScheduler?

    private var viewerDID = ""
    private var viewerHandle = ""
    private var loadedDay: Date?
    private var loadedZone: String?

    var activeAccountDID: String { viewerDID }
    func activeSessionCoordinator() -> CoordinatorHandle? { sessionCoordinator }

    init(
        preferences: Preferences,
        rootCacheDir: URL = AccountStorage.defaultRootDirectory(),
        reminderScheduler: ReminderScheduler? = nil,
        groupHost: String? = CoreConfiguration.groupHost(),
        errorClassifier: CoreErrorClassifier = .live,
        keyBackendFactory: @escaping @Sendable (String, WaffleCore) -> any AccountKeyBackend = { did, core in
            CoreAccountKeyBackend(core: core, viewerDID: did)
        },
        conversationBackend: (any ConversationInvitationBackend)? = nil
    ) {
        self.preferences = preferences
        self.rootCacheDir = rootCacheDir
        let core = WaffleCore(rootCacheDir: rootCacheDir)
        self.core = core
        self.reminderScheduler = reminderScheduler
        self.groupHost = groupHost
        self.errorClassifier = errorClassifier
        self.keyBackendFactory = keyBackendFactory
        self.conversationBackend = conversationBackend ?? CoreConversationInvitationBackend(core: core)
    }

    private var zone: TimeZone { preferences.effectiveTimeZone }

    /// Starts the store for a signed-in live account using one shared
    /// `MobileSessionCoordinator` for the WaffleClient, UploadManager and
    /// coordinated Profile saves. Never seeds sample data and never silently
    /// creates a new keyring when a remote backup exists or local state is bad.
    func startLive(
        session: StoredSession,
        sessionGeneration: UInt64 = 0,
        persistRotation: @escaping @Sendable (
            StoredSession,
            UInt64,
            @escaping @Sendable (StoredSession) -> Bool
        ) throws -> Bool = { rotated, expectedGeneration, isCurrent in
            try SessionAuthority.shared.persistRotation(
                rotated,
                expectedGeneration: expectedGeneration,
                isCurrent: isCurrent
            )
        },
        onSessionRotated: @escaping @MainActor (StoredSession, UInt64) async -> Void,
        onReauthRequired: @escaping @MainActor (String) async -> Void
    ) async {
        self.onSessionRotated = onSessionRotated
        self.onReauthRequired = onReauthRequired

        // Only skip reopen when this account is already cleanly open.
        if isLiveOpen, !isDemoMode, session.did == viewerDID {
            activeSession = session
            activeSessionGeneration = sessionGeneration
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

        // Load only. A missing/corrupt local keyring is resolved by
        // KeyMaterialManager after the client is open (remote backup discovery).
        let loadedKeyring: KeyringHandle?
        if let local = try? KeyringStore.load(forDID: session.did) {
            loadedKeyring = KeyringHandle(raw: local)
        } else {
            loadedKeyring = nil
        }

        let did = session.did
        let capturedSessionGen = sessionGeneration
        let rotationRef = rotationCoordinator
        let listener = CoreListenerBridge(
            dpopKeyID: session.dpopKeyID,
            onSessionChanged: { [weak self] rotated in
                guard rotated.did == did else { return }
                // Persist synchronously on the Go callback thread before the
                // coordinator continues: a single-use refresh token must reach
                // Keychain atomically or a crash could leave the spent one.
                var persistenceError: Error?
                do {
                    let persisted = try persistRotation(rotated, capturedSessionGen) { candidate in
                        guard let current = rotationRef.current()?.currentSession() else {
                            return false
                        }
                        return current.did == candidate.did
                            && current.refreshToken == candidate.refreshToken
                            && current.accessToken == candidate.accessToken
                    }
                    guard persisted else { return }
                } catch {
                    persistenceError = error
                }
                Task { @MainActor [weak self] in
                    guard let self,
                          self.lifecycleGeneration == myGen,
                          self.viewerDID == rotated.did else { return }
                    // The coordinator is the single refresh authority. Drop a
                    // superseded notification if it has already moved on.
                    guard let coord = self.sessionCoordinator,
                          let current = coord.currentSession(),
                          current.refreshToken == rotated.refreshToken,
                          current.accessToken == rotated.accessToken else { return }
                    guard rotated != self.activeSession else { return }
                    self.activeSession = rotated
                    if let persistenceError {
                        self.syncError = "Couldn't save the refreshed sign-in; you may need to sign in again after restarting."
                    }
                    await self.onSessionRotated?(rotated, capturedSessionGen)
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
                keyring: loadedKeyring,
                listener: listener,
                now: now,
                tz: tz,
                detailIDs: Array(details.keys),
                groupHost: groupHost
            )
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
            sessionCoordinator = opened.coordinator
            rotationRef.set(opened.coordinator)

            let manager = KeyMaterialManager(
                did: did,
                backend: keyBackendFactory(did, core),
                classifier: errorClassifier
            )
            self.keyManager = manager
            let keyOutcome = await manager.bootstrap()
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
            await applyKeyOutcome(keyOutcome, manager: manager, did: did, generation: myGen)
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
                coordinator: opened.coordinator,
                keyring: keyringHandle,
                cacheDir: accountCacheDir,
                listener: listener,
                groupHost: groupHost,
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
            // blocked by a slow/offline PDS; run the initial network sync and
            // pending key-material publication asynchronously.
            Task { @MainActor [weak self] in
                guard let self, self.lifecycleGeneration == myGen, self.viewerDID == did else { return }
                await self.sync()
                guard self.lifecycleGeneration == myGen, self.viewerDID == did, self.isLiveOpen else { return }
                await self.publishKeyMaterialIfNeeded()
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

    private func applyKeyOutcome(
        _ outcome: KeyMaterialManager.BootstrapOutcome,
        manager: KeyMaterialManager,
        did: String,
        generation: UInt64
    ) async {
        guard lifecycleGeneration == generation, viewerDID == did else { return }
        switch outcome {
        case .ready:
            let current = await manager.currentKeyring()
            guard lifecycleGeneration == generation, viewerDID == did else { return }
            guard let handle = current else {
                keyringHandle = nil
                keyringNeedsRestore = true
                keyringRestoreMessage = "Your encryption keys are unavailable."
                return
            }
            keyringHandle = handle
            keyringNeedsRestore = false
            keyringRestoreMessage = nil
            keyringSetupError = nil
            await core.attachKeyring(handle, forDID: did)
            guard lifecycleGeneration == generation, viewerDID == did else { return }
            await uploadCoordinator?.updateKeyring(handle)
        case .restoreRequired(let reason):
            keyringHandle = nil
            keyringNeedsRestore = true
            keyringRestoreMessage = reason
            keyringSetupError = nil
            await core.attachKeyring(nil, forDID: did)
        case .failed(let message):
            keyringHandle = nil
            keyringNeedsRestore = false
            keyringRestoreMessage = nil
            keyringSetupError = message
            await core.attachKeyring(nil, forDID: did)
        }
    }

    /// Applies a rotated session produced outside the coordinator (for example
    /// a legacy caller) only through the coordinator's CAS `UpdateSession` API.
    func notifyExternalSessionRotation(_ rotated: StoredSession, sessionGeneration: UInt64) async {
        guard isLiveOpen,
              viewerDID == rotated.did,
              activeSessionGeneration == sessionGeneration,
              let coord = sessionCoordinator,
              let current = coord.currentSession() else { return }
        if rotated == current {
            activeSession = rotated
            return
        }
        do {
            let adopted = try coord.updateSessionCAS(
                expectedRefreshToken: current.refreshToken,
                next: rotated
            )
            guard adopted else { return }
            activeSession = rotated
        } catch {
            return
        }
    }

    /// Re-attaches a freshly restored keyring to the live client, upload
    /// manager, and profile path, then publishes any pending public key records
    /// and syncs so previously undecryptable items become playable. Every await
    /// rechecks the account generation so a switch cannot attach old keys or
    /// publish/sync against the new account.
    func applyRestoredKeyring(_ keyring: MobileKeyring, forDID did: String) async {
        guard !did.isEmpty, viewerDID == did else { return }
        let myGen = lifecycleGeneration
        let handle = KeyringHandle(raw: keyring)
        if let manager = keyManager {
            await manager.adoptRestored(handle)
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
        }
        keyringHandle = handle
        keyringNeedsRestore = false
        keyringRestoreMessage = nil
        keyringSetupError = nil
        if isLiveOpen {
            await core.attachKeyring(handle, forDID: did)
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
            let coordinator = uploadCoordinator
            await coordinator?.updateKeyring(handle)
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
            await publishKeyMaterialIfNeeded()
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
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

    /// Restores the account's remote key backup with a passphrase. Rechecks
    /// the lifecycle generation after every await so a stale continuation can
    /// never attach old keys or publish/sync for a different account.
    func restoreKeyringFromRemote(passphrase: String) async -> KeyringRestoreOutcome {
        guard !isDemoMode, isLiveOpen, !viewerDID.isEmpty else {
            return .failed("Sign in to restore your encryption keys.")
        }
        guard let manager = keyManager else {
            return .failed("Encryption key service is not ready yet.")
        }
        let did = viewerDID
        let myGen = lifecycleGeneration
        do {
            let handle = try await manager.restoreRemote(passphrase: passphrase)
            guard myGen == lifecycleGeneration, did == viewerDID else { return .cancelled }
            keyringHandle = handle
            keyringNeedsRestore = false
            keyringRestoreMessage = nil
            keyringSetupError = nil
            await core.attachKeyring(handle, forDID: did)
            guard myGen == lifecycleGeneration, did == viewerDID else { return .cancelled }
            let coordinator = uploadCoordinator
            await coordinator?.updateKeyring(handle)
            guard myGen == lifecycleGeneration, did == viewerDID else { return .cancelled }
            await publishKeyMaterialIfNeeded()
            guard myGen == lifecycleGeneration, did == viewerDID else { return .cancelled }
            await sync()
            guard myGen == lifecycleGeneration, did == viewerDID else { return .cancelled }
            return .restored
        } catch is CancellationError {
            return .cancelled
        } catch {
            guard myGen == lifecycleGeneration, did == viewerDID else { return .cancelled }
            if errorClassifier.isReauthRequired(error) {
                await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
            }
            return .failed("Couldn't restore encryption keys: \(error.localizedDescription)")
        }
    }

    /// Publishes a user-created passphrase-protected backup record to the
    /// account's personal space. Returns nil on success or an inline message.
    func publishPassphraseBackup(_ backupJSON: Data) async -> String? {
        guard isLiveOpen, let manager = keyManager, keyringHandle != nil else {
            return "Unlock your encryption keys before backing them up."
        }
        let did = viewerDID
        let myGen = lifecycleGeneration
        do {
            try await manager.publishPassphraseBackup(backupJSON)
            guard myGen == lifecycleGeneration, did == viewerDID else {
                return "Account changed while publishing the backup."
            }
            return nil
        } catch {
            guard myGen == lifecycleGeneration, did == viewerDID else {
                return "Account changed while publishing the backup."
            }
            if errorClassifier.isReauthRequired(error) {
                await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
            }
            return "Couldn't publish the encrypted backup: \(error.localizedDescription)"
        }
    }

    /// Ensures pending declaration/backup/memberKey records are published for
    /// the current keyring and cached conversations. Transient failures stay
    /// pending for the next sync/foreground attempt.
    func publishKeyMaterialIfNeeded() async {
        guard isLiveOpen, !isDemoMode, let manager = keyManager, keyringHandle != nil else { return }
        let did = viewerDID
        let myGen = lifecycleGeneration
        let conversationIDs = conversations.map(\.id)
        if let error = await manager.publishPending(conversationIDs: conversationIDs) {
            guard myGen == lifecycleGeneration, did == viewerDID else { return }
            if errorClassifier.isReauthRequired(error) {
                await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
            } else {
                keyPublicationError = error.localizedDescription
            }
        } else if myGen == lifecycleGeneration, did == viewerDID {
            keyPublicationError = nil
        }
    }

    /// Retries a transient key-setup failure (keys stay unusable until this
    /// succeeds or the user restores from a backup).
    func retryKeyringSetup() async {
        guard isLiveOpen, !isDemoMode, keyringHandle == nil, !keyringNeedsRestore,
              let manager = keyManager else { return }
        let did = viewerDID
        let myGen = lifecycleGeneration
        let outcome = await manager.bootstrap()
        guard myGen == lifecycleGeneration, did == viewerDID else { return }
        await applyKeyOutcome(outcome, manager: manager, did: did, generation: myGen)
        guard myGen == lifecycleGeneration, did == viewerDID else { return }
        if keyringHandle != nil {
            await publishKeyMaterialIfNeeded()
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
        rotationCoordinator.set(nil)
        sessionCoordinator = nil
        keyManager = nil
        keyringHandle = nil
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
                guard myGen == lifecycleGeneration, did == viewerDID else { return }
                await publishKeyMaterialIfNeeded()
            } catch is CancellationError {
                return
            } catch {
                guard myGen == lifecycleGeneration, did == viewerDID else { return }
                if errorClassifier.isReauthRequired(error) {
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
        await retryKeyringSetup()
        await uploadCoordinator?.resumePendingUploads()
        await sync()
        await publishKeyMaterialIfNeeded()
    }

    /// Today's Retry: retries failed live open/key setup, syncs live data when
    /// open, or re-seeds in demo mode.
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
            await retryKeyringSetup()
            await sync()
            await publishKeyMaterialIfNeeded()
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

    // MARK: - Starting and accepting conversations

    /// Starts or opens the single 1:1 conversation for `handleOrDID` through
    /// the core's `StartDirect`, then reflects the core snapshot and returns the
    /// conversation it opened. The app never creates a parallel conversation
    /// entry, so a repeat start reopens the core's existing 1:1.
    func startDirect(handleOrDID: String) async -> ConversationOpenOutcome {
        guard let handle = ConversationInviteInput.handleOrDID(handleOrDID) else {
            return .failed(ConversationInviteInput.handleHint)
        }
        guard !isDemoMode, isLiveOpen, !viewerDID.isEmpty else {
            return .failed("Sign in to start a conversation.")
        }
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        let now = Date.now
        let tz = zone.identifier
        let detailIDs = Array(details.keys)
        do {
            let result = try await conversationBackend.startDirect(
                viewerDID: viewer,
                handleOrDID: handle,
                now: now,
                tz: tz,
                detailIDs: detailIDs
            )
            guard myGen == lifecycleGeneration, viewer == viewerDID else {
                return .failed("Account changed while starting the conversation.")
            }
            apply(result.snapshot, for: viewer)
            return .opened(result.conversation)
        } catch is CancellationError {
            return .failed("Starting the conversation was cancelled.")
        } catch {
            guard myGen == lifecycleGeneration, viewer == viewerDID else {
                return .failed("Account changed while starting the conversation.")
            }
            if errorClassifier.isReauthRequired(error) {
                await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                return .failed(AuthError.reauthRequired.localizedDescription)
            }
            return .failed(error.localizedDescription)
        }
    }

    /// Accepts an out-of-band conversation invitation through the core's
    /// `Accept`, then reflects the core snapshot and returns the conversation.
    /// Errors (including permission denied) are shown verbatim.
    func acceptInvitation(_ raw: String) async -> ConversationOpenOutcome {
        guard let conversationID = ConversationInviteInput.conversationURI(raw) else {
            return .failed(ConversationInviteInput.linkHint)
        }
        guard !isDemoMode, isLiveOpen, !viewerDID.isEmpty else {
            return .failed("Sign in to accept an invitation.")
        }
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        let now = Date.now
        let tz = zone.identifier
        let detailIDs = Array(details.keys)
        do {
            let result = try await conversationBackend.accept(
                viewerDID: viewer,
                conversationID: conversationID,
                now: now,
                tz: tz,
                detailIDs: detailIDs
            )
            guard myGen == lifecycleGeneration, viewer == viewerDID else {
                return .failed("Account changed while accepting the invitation.")
            }
            apply(result.snapshot, for: viewer)
            return .opened(result.conversation)
        } catch is CancellationError {
            return .failed("Accepting the invitation was cancelled.")
        } catch {
            guard myGen == lifecycleGeneration, viewer == viewerDID else {
                return .failed("Account changed while accepting the invitation.")
            }
            if errorClassifier.isReauthRequired(error) {
                await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                return .failed(AuthError.reauthRequired.localizedDescription)
            }
            return .failed(error.localizedDescription)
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
    }

    /// Saves the public profile through the shared account SessionCoordinator,
    /// so profile saves never rotate refresh tokens independently of sync/upload.
    func saveProfile(
        displayName: String,
        timeZone: String,
        avatarBytes: Data?,
        avatarMime: String,
        removeAvatar: Bool
    ) async throws -> ProfileSnapshot {
        guard isLiveOpen, !isDemoMode, let coordinator = sessionCoordinator else {
            throw CoreError.unavailable("profile saving")
        }
        return try await ProfileService.shared.saveProfile(
            coordinator: coordinator,
            displayName: displayName,
            timeZone: timeZone,
            avatarBytes: avatarBytes,
            avatarMime: avatarMime,
            removeAvatar: removeAvatar
        )
    }

    /// Opens an encrypted remote waffle through `OpenRemoteMedia` for playback.
    func openRemoteMedia(waffleID: String) async throws -> MediaSourceHandle {
        let context = currentRemotePlaybackContext()
        do {
            let viewer = context?.viewerDID ?? viewerDID
            return try await core.openRemoteMedia(viewerDID: viewer, waffleID: waffleID)
        } catch {
            if let context {
                await handleRemotePlaybackError(error, context: context)
            }
            throw error
        }
    }

    func currentRemotePlaybackContext() -> RemotePlaybackContext? {
        guard !isDemoMode, !viewerDID.isEmpty else { return nil }
        return RemotePlaybackContext(
            viewerDID: viewerDID,
            lifecycleGeneration: lifecycleGeneration,
            sessionGeneration: activeSessionGeneration
        )
    }

    /// Classifies a remote playback error (open or on-demand segment fetch) and
    /// triggers the sign-out/reauth flow only when it still belongs to the
    /// active account lifecycle. A stale error from a previous account can never
    /// sign out the newly signed-in account.
    func handleRemotePlaybackError(
        _ error: Error,
        context: RemotePlaybackContext,
        isReauthRequired: Bool? = nil
    ) async {
        guard context.matches(
            viewerDID: viewerDID,
            lifecycleGeneration: lifecycleGeneration,
            sessionGeneration: activeSessionGeneration
        ) else {
            return
        }
        let rejected = isReauthRequired ?? errorClassifier.isReauthRequired(error)
        if rejected {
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
        let viewer = viewerDID
        let myGen = lifecycleGeneration
        let items = await coordinator.pendingItems()
        guard myGen == lifecycleGeneration,
              viewer == viewerDID,
              uploadCoordinator === coordinator else { return }
        pendingUploads = items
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
        rotationCoordinator.set(nil)
        sessionCoordinator = nil
        keyManager = nil
        keyringHandle = nil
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
        keyringRestoreMessage = nil
        keyringSetupError = nil
        keyPublicationError = nil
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
                    if errorClassifier.isReauthRequired(syncError) {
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

        guard keyringHandle != nil else {
            return .failed(
                keyringNeedsRestore
                    ? "Restore your encryption keys before sending."
                    : "Encryption keys aren’t ready yet."
            )
        }
        if conversation(id: conversationID)?.kind == .group {
            guard let groupHost, !groupHost.isEmpty else {
                return .failed("Group conversations need a configured group host.")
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
            if myGen != lifecycleGeneration || viewer != viewerDID {
                return .failed("Account changed.")
            }
            return .failed("Upload cancelled.")
        } catch {
            if errorClassifier.isReauthRequired(error) {
                await onReauthRequired?(AuthError.reauthRequired.localizedDescription)
                return .failed(AuthError.reauthRequired.localizedDescription)
            }
            if errorClassifier.isGroupHostRequired(error) {
                return .failed("This group's host isn't configured or couldn't be resolved.")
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
