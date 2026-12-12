import AVFoundation
import Foundation
import Observation
import WaffleCore

/// The core client, off the main actor.
///
/// Every call reads the cache and returns plain values, so no Go object ever
/// reaches the UI. The client is created lazily on the actor, so opening the
/// cache does not touch the main actor either.
actor WaffleCore {
    private let cacheDir: URL
    private var client: MobileWaffleClient?
    /// Valid only after a seed succeeds; late requests from another account
    /// must not read or mutate the account now held by this shared client.
    private var activeViewerDID = ""
    /// People the current snapshot has been asked about, so one screen does not
    /// ask the core for the same author twice.
    private var people: [String: Person] = [:]

    init(cacheDir: URL) {
        self.cacheDir = cacheDir
    }

    private func opened() throws -> MobileWaffleClient {
        if let client {
            return client
        }
        var error: NSError?
        guard let created = MobileOpenWaffleClient(cacheDir.path(percentEncoded: false), &error) else {
            throw error ?? CoreError.unavailable("the cache")
        }
        client = created
        return created
    }

    func loadSample(viewerDID: String, viewerHandle: String, now: Date, tz: String) throws {
        let client = try opened()
        people.removeAll()
        _ = try client.loadSample(viewerDID, viewerHandle: viewerHandle, nowMs: ms(now), tz: tz)
    }

    func today(now: Date, tz: String) throws -> TodayData {
        let client = try opened()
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
        let client = try opened()
        guard let list = client.conversations() else {
            throw CoreError.unavailable("your friends")
        }
        return (0..<list.len()).compactMap { index in
            list.get(index).map { conversation($0, client) }
        }
    }

    func conversation(id: String, now: Date, tz: String) throws -> ConversationDetailData {
        let client = try opened()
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
        let client = try opened()
        let list = try client.unseen(conversationID, nowMs: ms(now), tz: tz)
        return waffles(list, client)
    }

    func markSeen(ids: [String]) throws {
        let client = try opened()
        let list = MobileNewStringList()
        for id in ids {
            list?.add(id)
        }
        _ = try client.markSeen(list)
    }

    func addLocalWaffle(
        conversationID: String,
        localPath: String,
        now: Date,
        durationMs: Int64,
        aspectWidth: Int64,
        aspectHeight: Int64
    ) throws -> Waffle? {
        let client = try opened()
        let added = try client.addLocalWaffle(
            conversationID,
            localPath: localPath,
            createdAtMs: ms(now),
            durationMs: durationMs,
            aspectWidth: aspectWidth,
            aspectHeight: aspectHeight
        )
        return waffle(added, client)
    }

    func person(_ did: String) -> Person? {
        guard let client = try? opened(), let raw = client.person(did) else { return nil }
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

    /// Seeds the demo data, then reads the viewer and the screens.
    func seed(
        viewerDID: String,
        viewerHandle: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) throws -> (me: Person?, snapshot: Snapshot) {
        activeViewerDID = ""
        try loadSample(viewerDID: viewerDID, viewerHandle: viewerHandle, now: now, tz: tz)
        activeViewerDID = viewerDID
        let me = person(viewerDID)
        return (me, try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs))
    }

    func markSeen(viewerDID: String, ids: [String], now: Date, tz: String, detailIDs: [String]) throws -> Snapshot {
        try requireViewer(viewerDID)
        try markSeen(ids: ids)
        return try snapshot(viewerDID: viewerDID, now: now, tz: tz, detailIDs: detailIDs)
    }

    func addLocalWaffle(
        viewerDID: String,
        conversationID: String,
        localPath: String,
        now: Date,
        tz: String,
        media: LocalClip.Media,
        detailIDs: [String]
    ) throws -> Snapshot {
        try requireViewer(viewerDID)
        _ = try addLocalWaffle(
            conversationID: conversationID,
            localPath: localPath,
            now: now,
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
            name: raw.displayName.isEmpty ? raw.handle : raw.displayName,
            handle: raw.handle,
            timeZoneID: raw.timeZone,
            colorHex: color(for: raw.did)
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
            seen: raw.seen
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

    var errorDescription: String? {
        switch self {
        case let .unavailable(what):
            "The core could not answer \(what)."
        }
    }
}

/// The app's view of the core's cache: the screens' data, kept off the main
/// actor, plus the wording built from it.
///
/// It holds no rules. Due today, rounds, new, your turn and seen all come from
/// `WaffleCore`; this class only seeds the demo data and republishes the answers
/// after something changes.
@Observable
@MainActor
final class WaffleStore {
    let preferences: Preferences
    private let core: WaffleCore

    private(set) var me = Person(id: "", name: "", handle: "", timeZoneID: "", colorHex: 0xD2A24C)
    private(set) var today: TodayData?
    private(set) var conversations: [Conversation] = [] {
        didSet { conversationsByID = Dictionary(conversations.map { ($0.id, $0) }) { first, _ in first } }
    }
    /// Tiles look their conversation up on every render.
    @ObservationIgnored private var conversationsByID: [Conversation.ID: Conversation] = [:]

    /// Conversation screens already read, so opening one again (or one whose
    /// Friends row was on screen) draws at once; the screen still refreshes it.
    private(set) var details: [Conversation.ID: ConversationDetailData] = [:]

    /// Each New conversation's unseen waffles in play order, read with Today,
    /// so tapping a New tile opens the player without asking the core first.
    @ObservationIgnored private var unseenByConversation: [Conversation.ID: [Waffle]] = [:]
    @ObservationIgnored private var unseenReadAt: Date?
    @ObservationIgnored private var unseenZone: String?

    /// Why Today has nothing to show: the core could not open the cache or read
    /// the day. It is not the same as `today == nil`, which means the first read
    /// has not come back yet, or as an empty day, which is still a read.
    private(set) var todayError: String?

    /// Why Friends may be short of rows: the core could not read the
    /// conversations. The rows already on screen stay; this only says so.
    private(set) var friendsError: String?

    /// The viewer when no session has been signed in yet.
    private static let demoViewerDID = "did:demo:robin"
    private static let demoViewerHandle = "robin.bsky.social"

    /// The newest snapshot published. Seeding, sending and marking seen each
    /// run as one turn of the core actor, so they never interleave; this keeps
    /// an answer that reaches the main actor late from replacing a newer one.
    @ObservationIgnored private var appliedSequence = 0
    /// The sequence each conversation screen was last read at, for the same.
    @ObservationIgnored private var detailSequence: [Conversation.ID: Int] = [:]
    /// The viewer `start` was last asked for, set before any wait, so two
    /// starts for one account never seed twice.
    @ObservationIgnored private var requestedViewerDID = ""

    private var viewerDID = ""
    private var viewerHandle = ""
    private var seededDay: Date?
    private var seededZone: String?

    init(preferences: Preferences) {
        self.preferences = preferences
        let cacheDir = URL.applicationSupportDirectory.appending(
            path: "waffle-cache",
            directoryHint: .isDirectory
        )
        try? FileManager.default.createDirectory(at: cacheDir, withIntermediateDirectories: true)
        core = WaffleCore(cacheDir: cacheDir)
    }

    /// My time zone, which every rule is asked for in.
    private var zone: TimeZone { preferences.effectiveTimeZone }

    /// Loads the cache and seeds the demo data for the signed-in account, or for
    /// the demo one when nobody is signed in.
    func start(viewerDID: String?, viewerHandle: String?) async {
        let did = viewerDID ?? Self.demoViewerDID
        guard did != requestedViewerDID else { return }
        requestedViewerDID = did
        let handle = viewerHandle ?? (viewerDID == nil ? Self.demoViewerHandle : "")
        await seed(viewerDID: did, viewerHandle: handle)
    }

    /// Returning to the foreground: the demo data is built from the current day
    /// in my zone, so a new day or a changed zone needs a re-seed. Seen state
    /// survives because the demo's waffle IDs are deterministic.
    func refreshDayIfNeeded() async {
        guard let seededDay, let seededZone, !viewerDID.isEmpty else { return }
        guard dayStart(.now) != seededDay || zone.identifier != seededZone else { return }
        await seed(viewerDID: viewerDID, viewerHandle: viewerHandle)
    }

    /// Today's Retry: the same load again, for the same viewer.
    func retry() async {
        guard !viewerDID.isEmpty else { return }
        await seed(viewerDID: viewerDID, viewerHandle: viewerHandle)
    }

    /// Friends' Retry: the same read again, without re-seeding the day, so the
    /// rows already on screen are never replaced by a fresh seed.
    func retryFriends() async {
        await reload()
    }

    private func seed(viewerDID did: String, viewerHandle handle: String) async {
        let now = Date.now
        let tz = zone.identifier
        // Rows belong to one account: a different viewer never sees the last
        // one's, even when this seed or the read after it fails.
        if did != viewerDID {
            me = Person(id: did, name: "", handle: handle, timeZoneID: tz, colorHex: 0xD2A24C)
            today = nil
            conversations = []
            details = [:]
            detailSequence = [:]
            unseenByConversation = [:]
            todayError = nil
            friendsError = nil
            seededDay = nil
            seededZone = nil
        }
        // The viewer is remembered before the attempt, so Retry can ask again.
        viewerDID = did
        viewerHandle = handle
        do {
            let seeded = try await core.seed(
                viewerDID: did,
                viewerHandle: handle,
                now: now,
                tz: tz,
                detailIDs: Array(details.keys)
            )
            // Another account was started while this one seeded.
            guard did == viewerDID, seeded.snapshot.sequence > appliedSequence else { return }
            seededDay = dayStart(now)
            seededZone = tz
            me = seeded.me
                ?? Person(id: did, name: "", handle: handle, timeZoneID: tz, colorHex: 0xD2A24C)
            apply(seeded.snapshot, for: did)
        } catch {
            guard did == viewerDID else { return }
            todayError = "Couldn't open your waffles."
        }
    }

    /// Re-reads the screens the app keeps up to date: Today, Friends and the
    /// conversations already opened.
    private func reload() async {
        let viewer = viewerDID
        guard let snapshot = try? await core.snapshot(
            viewerDID: viewer, now: .now, tz: zone.identifier, detailIDs: Array(details.keys)
        ) else { return }
        apply(snapshot, for: viewer)
    }

    /// Publishes a snapshot, all at once. A failed read leaves that screen's
    /// last good rows in place and sets its error, so an empty list keeps
    /// meaning "nothing here".
    private func apply(_ snapshot: WaffleCore.Snapshot, for viewer: String) {
        // Asked for another account, or overtaken by a newer answer.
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

    /// Starts on the frames Today and Friends are about to draw.
    private func prefetchThumbnails() {
        var urls = conversations.compactMap { $0.latest?.fileURL }
        if let today {
            urls += today.newWaffles.map(\.fileURL) + today.recent.map(\.fileURL)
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
        // An account switch while the core answered: the rows are not ours.
        // A newer snapshot already holds a fresher copy.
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
        // The first few rounds are visible on entry, not just the latest clip
        // shown in Friends. Older rounds still load lazily as they scroll in.
        guard let detail = details[id] else { return }
        ThumbnailCache.shared.prefetch(detail.rounds.prefix(3).flatMap { $0.waffles.map(\.fileURL) })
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
        // A foreground app can cross midnight, and settings can change its
        // zone. Re-query the core rather than reusing a previous round's list.
        guard unseenZone == zone.identifier, let unseenReadAt,
              dayStart(unseenReadAt) == dayStart(.now),
              let ready = unseenByConversation[conversationID], !ready.isEmpty else { return nil }
        return ready
    }

    // MARK: - Changes

    /// A waffle is seen once it has played to the end or the viewer moved past
    /// it. The Today screen follows as soon as the core has recorded it. A
    /// failure is only logged: seen state is cosmetic, nothing is lost, and the
    /// player is already gone by the time it could be read.
    func markSeen(_ ids: [Waffle.ID]) {
        guard !ids.isEmpty else { return }
        // At once, so a tile tapped before the reload below never replays them.
        let seen = Set(ids)
        unseenByConversation = unseenByConversation.mapValues { $0.filter { !seen.contains($0.id) } }
        let viewer = viewerDID
        let now = Date.now
        let tz = zone.identifier
        let detailIDs = Array(details.keys)
        Task {
            do {
                let snapshot = try await core.markSeen(viewerDID: viewer, ids: ids, now: now, tz: tz, detailIDs: detailIDs)
                apply(snapshot, for: viewer)
            } catch {
                print("waffle: mark seen failed: \(error)")
            }
        }
    }

    /// Adds a recording as my waffle now, so the conversation leaves Your turn.
    /// Returns false when the core rejected it, leaving the clip on Review.
    func send(to conversationID: Conversation.ID, fileURL: URL) async -> Bool {
        let viewer = viewerDID
        let media = await LocalClip.inspect(fileURL)
        guard viewer == viewerDID else { return false }
        do {
            let snapshot = try await core.addLocalWaffle(
                viewerDID: viewer,
                conversationID: conversationID,
                localPath: fileURL.path(percentEncoded: false),
                now: .now,
                tz: zone.identifier,
                media: media,
                detailIDs: Array(details.keys)
            )
            apply(snapshot, for: viewer)
            return true
        } catch {
            return false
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
