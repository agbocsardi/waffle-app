import AVFoundation
import Foundation
import Observation

// TEMPORARY. This file is the whole of the sample data and the day rules from
// `design/ui-build.md`, and the only place either lives on iOS. They move to the
// core (`core/waffle`, "due today", rounds, new, your turn) once it exposes
// conversations; nothing here may grow into a second implementation of
// protocol, encryption or record rules.

/// Somebody in a conversation.
struct Person: Identifiable, Hashable, Sendable {
    let id: String
    var name: String
    var handle: String
    /// IANA identifier, e.g. `Asia/Hong_Kong`.
    var timeZoneID: String
    /// The avatar colour used until the profile has a photo.
    var colorHex: UInt32
}

struct Conversation: Identifiable, Hashable, Sendable {
    enum Kind: Hashable, Sendable {
        case direct
        case group
    }

    let id: String
    var kind: Kind
    /// Everybody in the conversation except me.
    var members: [Person]
    /// The peer's name, or the group's name.
    var title: String
    /// The weekdays it meets, as `Calendar` weekdays (1 = Sunday).
    var days: Set<Int>
}

struct Waffle: Identifiable, Hashable, Sendable {
    let id: UUID
    var author: Person
    var conversationID: Conversation.ID
    var recordedAt: Date
    var duration: TimeInterval
    var fileURL: URL
    var seen: Bool
}

/// One due day of a conversation: the waffles sent on it, oldest first.
struct Round: Identifiable, Hashable, Sendable {
    let start: Date
    var waffles: [Waffle]
    var id: Date { start }
}

/// The day the next waffles are due.
struct NextDue: Equatable, Sendable {
    var date: Date
    var conversations: [Conversation]
}

@Observable
@MainActor
final class SampleStore {
    /// Rounds the conversation screen and "Last week" reach back through.
    static let roundCount = 4

    /// The bundled demo clips, in the order they are handed out.
    static let demoClips = ["anna", "leo", "mia", "mum"]

    let me: Person
    let preferences: Preferences

    private(set) var conversations: [Conversation] = []
    private(set) var waffles: [Waffle] = []

    init(preferences: Preferences) {
        self.preferences = preferences
        me = Person(
            id: "robin",
            name: "Robin",
            handle: "robin.bsky.social",
            timeZoneID: "Europe/London",
            colorHex: 0xD2A24C
        )
        seedConversations()
        seedWaffles()
    }

    // MARK: - The rules (move to the core)

    /// My time zone, which every rule below is expressed in.
    var myTimeZone: TimeZone { preferences.effectiveTimeZone }

    /// Waffles by others in a current round I have not seen, newest first.
    var newWaffles: [Waffle] {
        waffles
            .filter { !isMine($0) && !$0.seen && $0.recordedAt >= currentRoundStart(for: $0.conversationID) }
            .sorted { $0.recordedAt > $1.recordedAt }
    }

    /// Conversations due today with no waffle from me in the current round.
    var yourTurn: [Conversation] {
        conversations.filter { isDueToday($0) && !hasSent(in: $0) }
    }

    /// No new waffles and nobody waiting on me.
    var isQuietDay: Bool {
        newWaffles.isEmpty && yourTurn.isEmpty
    }

    /// The next due day, and who meets on it.
    var nextDue: NextDue? {
        let today = calendar.startOfDay(for: .now)
        for offset in 1...7 {
            guard let day = calendar.date(byAdding: .day, value: offset, to: today) else { continue }
            let weekday = calendar.component(.weekday, from: day)
            let due = conversations.filter { $0.days.contains(weekday) }
            if !due.isEmpty {
                return NextDue(date: day, conversations: due)
            }
        }
        return nil
    }

    /// A conversation's rounds, newest first. The current round is included even
    /// when nobody has sent yet, so it can show the waiting tiles.
    func rounds(for conversation: Conversation) -> [Round] {
        let starts = roundStarts(for: conversation.days, count: Self.roundCount)
        return starts.enumerated().map { index, start in
            let end = index == 0 ? Date.distantFuture : starts[index - 1]
            let waffles = self.waffles
                .filter {
                    $0.conversationID == conversation.id
                        && $0.recordedAt >= start
                        && $0.recordedAt < end
                }
                .sorted { $0.recordedAt < $1.recordedAt }
            return Round(start: start, waffles: waffles)
        }
    }

    /// The "Your turn" subtitle: who has sent, and when it is there.
    func subtitle(for conversation: Conversation) -> String {
        let round = waffles(in: conversation, since: currentRoundStart(for: conversation))
        let sent = Set(round.map(\.author.id))

        let base: String
        switch conversation.kind {
        case .direct:
            base = round.contains { !isMine($0) } ? "Already sent" : "Nobody yet today"
        case .group:
            base = "\(sent.count) of \(conversation.members.count + 1) in"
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
        let zone = TimeZone(identifier: person.timeZoneID) ?? myTimeZone
        guard zone.identifier != myTimeZone.identifier else { return nil }
        return Formats.time(.now, in: zone)
    }

    /// When a waffle was recorded where its sender lives, e.g. "8:10 am their
    /// time". Nothing when it is my own, or their zone is mine: one clock is
    /// enough (`design/ui-build.md`, screen 10).
    func recordedTimeText(for waffle: Waffle) -> String? {
        guard waffle.author.id != me.id else { return nil }
        let zone = TimeZone(identifier: waffle.author.timeZoneID) ?? myTimeZone
        guard zone.identifier != myTimeZone.identifier else { return nil }
        return "\(Formats.time(waffle.recordedAt, in: zone)) their time"
    }

    /// The place a person's time zone names, e.g. "Hong Kong".
    func placeName(for person: Person) -> String {
        (TimeZone(identifier: person.timeZoneID) ?? myTimeZone).wafflePlaceName
    }

    // MARK: - Queries the screens ask for

    func conversation(id: Conversation.ID) -> Conversation? {
        conversations.first { $0.id == id }
    }

    func isDueToday(_ conversation: Conversation) -> Bool {
        conversation.days.contains(calendar.component(.weekday, from: .now))
    }

    func currentRoundStart(for conversation: Conversation) -> Date {
        roundStarts(for: conversation.days, count: 1).first ?? calendar.startOfDay(for: .now)
    }

    func waffles(in conversation: Conversation, since start: Date) -> [Waffle] {
        waffles
            .filter { $0.conversationID == conversation.id && $0.recordedAt >= start }
            .sorted { $0.recordedAt < $1.recordedAt }
    }

    func latestWaffle(in conversation: Conversation) -> Waffle? {
        waffles
            .filter { $0.conversationID == conversation.id }
            .max { $0.recordedAt < $1.recordedAt }
    }

    /// Finished rounds' waffles, newest first: the quiet day's "Last week" strip.
    func recentWaffles(limit: Int = 8) -> [Waffle] {
        let roundStarts = Dictionary(
            uniqueKeysWithValues: conversations.map { ($0.id, currentRoundStart(for: $0)) }
        )
        return Array(
            waffles
                .filter { $0.recordedAt < roundStarts[$0.conversationID, default: .distantPast] }
                .sorted { $0.recordedAt > $1.recordedAt }
                .prefix(limit)
        )
    }

    /// The Friends row: "Wednesdays · 48 weeks" or "Wed & Sun · 5 people".
    func archiveSubtitle(for conversation: Conversation) -> String {
        let schedule = Self.scheduleShort(for: conversation.days)
        if conversation.kind == .group {
            return "\(schedule) · \(conversation.members.count + 1) people"
        }
        let weeks = rounds(for: conversation).filter { !$0.waffles.isEmpty }.count
        return "\(schedule) · \(weeks) week\(weeks == 1 ? "" : "s")"
    }

    /// A conversation's days spelled out: "Wednesday" or "Wednesday and Sunday".
    func scheduleName(for conversation: Conversation) -> String {
        let names = conversation.days.sorted { Self.weekdayOrder($0) < Self.weekdayOrder($1) }
            .map { Self.weekdayName($0, short: false) }
        switch names.count {
        case 0:
            return "day"
        case 1:
            return names[0]
        default:
            return names.dropLast().joined(separator: ", ") + " and " + (names.last ?? "")
        }
    }

    /// "Wednesdays" for one day, "Wed & Sun" for two, Monday first.
    static func scheduleShort(for days: Set<Int>) -> String {
        let ordered = days.sorted { weekdayOrder($0) < weekdayOrder($1) }
        switch ordered.count {
        case 0:
            return "No days"
        case 1:
            return "\(weekdayName(ordered[0], short: false))s"
        default:
            return ordered.map { weekdayName($0, short: true) }.joined(separator: " & ")
        }
    }

    // MARK: - Changes

    /// Adds a recording as my waffle in `conversation`, now. Temporary: the real
    /// flow records, transcodes, uploads and publishes through the core.
    func addMyWaffle(to conversationID: Conversation.ID, fileURL: URL) async {
        let duration = await Self.duration(of: fileURL)
        waffles.append(
            Waffle(
                id: UUID(),
                author: me,
                conversationID: conversationID,
                recordedAt: .now,
                duration: duration,
                fileURL: fileURL,
                seen: true
            )
        )
    }

    /// A waffle is seen once it has played to the end or the viewer moved past it.
    func markSeen(_ seen: [Waffle]) {
        let ids = Set(seen.map(\.id))
        for index in waffles.indices where ids.contains(waffles[index].id) {
            waffles[index].seen = true
        }
    }

    /// The bundled demo clip, e.g. "demo/anna.mp4" (`ios/project.yml` bundles the
    /// folder as-is).
    static func demoClipURL(_ name: String) -> URL {
        Bundle.main.url(forResource: name, withExtension: "mp4", subdirectory: "demo")
            ?? Bundle.main.bundleURL.appending(path: "demo/\(name).mp4")
    }

    // MARK: - Calendar

    private var calendar: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = myTimeZone
        return calendar
    }

    /// The start of each of the most recent `count` due days, newest first.
    private func roundStarts(for days: Set<Int>, count: Int) -> [Date] {
        guard !days.isEmpty else { return [] }
        let today = calendar.startOfDay(for: .now)
        var starts: [Date] = []
        var offset = 0
        while starts.count < count, offset <= count * 8 {
            guard let day = calendar.date(byAdding: .day, value: -offset, to: today) else { break }
            if days.contains(calendar.component(.weekday, from: day)) {
                starts.append(day)
            }
            offset += 1
        }
        return starts
    }

    private func isMine(_ waffle: Waffle) -> Bool {
        waffle.author.id == me.id
    }

    private func currentRoundStart(for conversationID: Conversation.ID) -> Date {
        conversation(id: conversationID).map(currentRoundStart(for:)) ?? .distantPast
    }

    private func hasSent(in conversation: Conversation) -> Bool {
        waffles.contains {
            $0.conversationID == conversation.id
                && isMine($0)
                && $0.recordedAt >= currentRoundStart(for: conversation)
        }
    }

    private static func weekdayOrder(_ weekday: Int) -> Int {
        (weekday + 5) % 7
    }

    private static func weekdayName(_ weekday: Int, short: Bool) -> String {
        let formatter = DateFormatter()
        let symbols = short ? formatter.shortWeekdaySymbols : formatter.weekdaySymbols
        guard let symbols, symbols.indices.contains(weekday - 1) else { return "?" }
        return symbols[weekday - 1]
    }

    private static func duration(of url: URL) async -> TimeInterval {
        guard let duration = try? await AVURLAsset(url: url).load(.duration) else { return 0 }
        let seconds = CMTimeGetSeconds(duration)
        return seconds.isFinite ? seconds : 0
    }

    // MARK: - Seed data

    private static let anna = Person(
        id: "anna", name: "Anna", handle: "anna.bsky.social",
        timeZoneID: "Asia/Hong_Kong", colorHex: 0xC97B63
    )
    private static let leo = Person(
        id: "leo", name: "Leo", handle: "leo.bsky.social",
        timeZoneID: "Europe/London", colorHex: 0x6E8BB0
    )
    private static let sam = Person(
        id: "sam", name: "Sam", handle: "sam.bsky.social",
        timeZoneID: "Europe/London", colorHex: 0xB08BB5
    )
    private static let kat = Person(
        id: "kat", name: "Kat", handle: "kat.bsky.social",
        timeZoneID: "Europe/London", colorHex: 0x8A9A74
    )
    private static let jo = Person(
        id: "jo", name: "Jo", handle: "jo.bsky.social",
        timeZoneID: "Europe/Berlin", colorHex: 0x7E9AB0
    )
    private static let mia = Person(
        id: "mia", name: "Mia", handle: "mia.bsky.social",
        timeZoneID: "Europe/Lisbon", colorHex: 0x7C9A7E
    )
    private static let mum = Person(
        id: "mum", name: "Mum", handle: "mum.bsky.social",
        timeZoneID: "Europe/London", colorHex: 0x9A8574
    )
    private static let dad = Person(
        id: "dad", name: "Dad", handle: "dad.bsky.social",
        timeZoneID: "Europe/London", colorHex: 0xCFC8BD
    )

    /// Lengths of `fixtures/videos/demo`, so a seed waffle shows its real length
    /// without loading four assets at launch.
    private static let clipDurations: [String: TimeInterval] = [
        "anna": 8,
        "leo": 11,
        "mia": 7,
        "mum": 9,
    ]

    /// Days come from the real current date, so the demo always opens on a due day.
    private func seedConversations() {
        let today = calendar.component(.weekday, from: .now)
        conversations = [
            Conversation(
                id: "anna", kind: .direct, members: [Self.anna],
                title: Self.anna.name, days: [today]
            ),
            Conversation(
                id: "climbing", kind: .group,
                members: [Self.leo, Self.sam, Self.kat, Self.jo],
                title: "Climbing crew", days: [today]
            ),
            Conversation(
                id: "mia", kind: .direct, members: [Self.mia],
                title: Self.mia.name,
                // Today, plus Sunday (or Wednesday when today is Sunday).
                days: [today, today == 1 ? 4 : 1]
            ),
            Conversation(
                id: "mum-and-dad", kind: .group, members: [Self.mum, Self.dad],
                title: "Mum & Dad", days: [today]
            ),
        ]
    }

    private func seedWaffles() {
        var seeded: [Waffle] = []
        var clipIndex = 0

        func nextClip() -> URL {
            let name = Self.demoClips[clipIndex % Self.demoClips.count]
            clipIndex += 1
            return Self.demoClipURL(name)
        }

        func recorded(_ author: Person, in conversation: Conversation, at date: Date, seen: Bool) {
            let cycled = nextClip()
            // My own seed waffles use mum.mp4 (brief), and still take their turn
            // in the cycle so the other clips stay varied.
            let url = author.id == me.id ? Self.demoClipURL("mum") : cycled
            let length = Self.clipDurations[url.deletingPathExtension().lastPathComponent] ?? 8
            seeded.append(
                Waffle(
                    id: UUID(), author: author, conversationID: conversation.id,
                    recordedAt: date, duration: length, fileURL: url, seen: seen
                )
            )
        }

        let byID = Dictionary(uniqueKeysWithValues: conversations.map { ($0.id, $0) })

        if let anna = byID["anna"] {
            // Anna sent today at 08:10 Hong Kong time; I have not sent.
            recorded(Self.anna, in: anna, at: today(8, 10, in: Self.anna.timeZoneID), seen: false)
        }

        if let crew = byID["climbing"] {
            let start = currentRoundStart(for: crew)
            // Leo 2 h ago, unseen; Sam 5 h ago, seen. Both stay inside the round
            // even when the app is first opened just after midnight.
            recorded(Self.leo, in: crew, at: withinRound(.now.addingTimeInterval(-2 * 3600), start, inset: 1800), seen: false)
            recorded(Self.sam, in: crew, at: withinRound(.now.addingTimeInterval(-5 * 3600), start, inset: 1200), seen: true)
        }

        // Mia: nobody has sent this round.

        if let parents = byID["mum-and-dad"] {
            // I sent at 08:02, Mum sent today and I have seen it: done.
            recorded(me, in: parents, at: today(8, 2, in: myTimeZone.identifier), seen: true)
            recorded(Self.mum, in: parents, at: today(9, 0, in: Self.mum.timeZoneID), seen: true)
        }

        // Every conversation: three earlier rounds where everyone sent.
        for conversation in conversations {
            let starts = roundStarts(for: conversation.days, count: Self.roundCount)
            for start in starts.dropFirst() {
                var offset: TimeInterval = 8 * 3600
                for author in [me] + conversation.members {
                    recorded(author, in: conversation, at: start.addingTimeInterval(offset), seen: true)
                    offset += 25 * 60
                }
            }
        }

        waffles = seeded
    }

    /// The moment it was `hour:minute` today in `timeZoneID`.
    private func today(_ hour: Int, _ minute: Int, in timeZoneID: String) -> Date {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: timeZoneID) ?? myTimeZone
        var components = calendar.dateComponents([.year, .month, .day], from: .now)
        components.hour = hour
        components.minute = minute
        return calendar.date(from: components) ?? .now
    }

    /// `date`, but never before `inset` seconds into the round.
    private func withinRound(_ date: Date, _ roundStart: Date, inset: TimeInterval) -> Date {
        max(date, roundStart.addingTimeInterval(inset))
    }
}

extension TimeZone {
    /// "Hong Kong" from "Asia/Hong_Kong".
    var wafflePlaceName: String {
        identifier.split(separator: "/").last.map { $0.replacingOccurrences(of: "_", with: " ") } ?? identifier
    }
}
