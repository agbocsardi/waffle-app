import Foundation

// The screens' data, copied from the core client's views (`spec/core-api.md`,
// "Views"). Nothing here is a rule: the day state, the rounds and the titles
// all come from `WaffleCore`. These are plain values so they can leave the
// core's actor and be held by SwiftUI.

/// A person as the app shows them.
struct Person: Identifiable, Hashable, Sendable {
    /// The DID, which is how the core names a person everywhere.
    let id: String
    var name: String
    var handle: String
    /// IANA identifier, kept verbatim: a profile's zone may not parse.
    var timeZoneID: String
    /// The avatar colour used until the profile has a photo.
    var colorHex: UInt32
    /// Optional public avatar CID or Bluesky URL from profile hydration.
    var avatarCID: String = ""
    var avatarURL: String = ""
}

extension Person {
    /// The zone the app shows this person's times in. A zone that does not parse
    /// is UTC (`spec/core-api.md`, "Views").
    var zone: TimeZone { TimeZone(identifier: timeZoneID) ?? .gmt }

    /// The place the zone names, e.g. "Hong Kong".
    var placeName: String { zone.wafflePlaceName }
}

/// A conversation as the app shows it.
struct Conversation: Identifiable, Hashable, Sendable {
    enum Kind: String, Hashable, Sendable {
        case direct
        case group
    }

    let id: String
    var kind: Kind
    /// The name the screens show: the peer's for a 1:1, the group's otherwise.
    var title: String
    /// Everybody in the conversation except me.
    var members: [Person]
    /// The schedule as bits, bit 0 Sunday through bit 6 Saturday.
    var daysMask: Int64
    /// When the conversation started.
    var since: Date
    /// The newest waffle by a current member, if any.
    var latest: Waffle?
}

/// One video as the app shows and plays it.
struct Waffle: Identifiable, Hashable, Sendable {
    enum MediaKind: String, Hashable, Sendable {
        case local
        case encrypted
        case plain
        case unknown
    }

    let id: String
    var conversationID: String
    var author: Person
    var recordedAt: Date
    var duration: TimeInterval
    var fileURL: URL
    var seen: Bool
    var mediaKind: MediaKind = .local
    var aspectWidth: Int = 0
    var aspectHeight: Int = 0

    /// True when playback must fetch and decrypt from the network via
    /// `OpenRemoteMedia` rather than opening a local file URL.
    var isRemoteEncrypted: Bool {
        mediaKind == .encrypted && fileURL.path(percentEncoded: false) == "/dev/null"
    }
}

/// Truthful state of one resumable encrypted background upload job from `core/uploads`.
struct UploadItem: Identifiable, Hashable, Sendable {
    enum State: String, Hashable, Sendable {
        case pending
        case uploading
        case publishing
        case done
        case failed
    }

    let id: String
    var conversationID: String
    var state: State
    var completedSteps: Int
    var totalSteps: Int
    var createdAt: Date
    var lastError: String

    var progressFraction: Double {
        guard totalSteps > 0 else { return 0 }
        return min(1, max(0, Double(completedSteps) / Double(totalSteps)))
    }

    var statusLine: String {
        switch state {
        case .pending:
            return lastError.isEmpty ? "Queued for upload…" : "Waiting to retry…"
        case .uploading:
            return "Uploading \(completedSteps) of \(totalSteps)…"
        case .publishing:
            return "Publishing…"
        case .done:
            return "Sent"
        case .failed:
            return lastError.isEmpty ? "Upload failed." : lastError
        }
    }
}

/// Outcome of tapping Send on Review.
enum SendOutcome: Equatable, Sendable {
    /// Demo/local-only mode: saved into the local cache only (not network delivery).
    case savedLocally
    /// Live mode: segmented, sealed, persisted to `UploadManager`, and handed
    /// to `URLSession` background transfer.
    case queuedForUpload(uploadID: String)
    /// Failed before queueing (e.g. segmentation or recipient-key fetch failed).
    case failed(String)
}

/// One due day of a conversation: the waffles sent on it.
struct Round: Identifiable, Hashable, Sendable {
    let start: Date
    /// The round now falls in.
    var current: Bool
    /// Newest first.
    var waffles: [Waffle]
    /// The conversation is due today and I have not posted in this round.
    var myTurnPending: Bool

    var id: Date { start }
}

/// How far into its current round a conversation is.
struct Turn: Identifiable, Hashable, Sendable {
    var conversation: Conversation
    /// The peer of a 1:1 sent in the current round.
    var peerSent: Bool
    /// How many members sent in the current round.
    var sentCount: Int
    /// Every member, me included.
    var total: Int

    var id: Conversation.ID { conversation.id }
}

/// The day the next waffles are due.
struct NextDue: Equatable, Sendable {
    var date: Date
    var conversations: [Conversation]
}

/// The Today screen at one moment.
struct TodayData: Sendable {
    /// Unseen waffles by others in their current round, newest first.
    var newWaffles: [Waffle]
    /// Conversations due today with no waffle from me in the current round.
    var yourTurn: [Turn]
    var quiet: Bool
    var nextDue: NextDue?
    /// The quiet day's rewatch row: newest waffles from others, up to eight.
    var recent: [Waffle]
}

/// One conversation's screen: the conversation and its rounds, newest first.
struct ConversationDetailData: Sendable {
    var conversation: Conversation
    var rounds: [Round]
}

/// Where a waffle's media lives. The core hands over the app's path, and demo
/// waffles hand over a clip name instead (`spec/core-api.md`, "Wave 3a").
enum MediaClip {
    /// The URL for a `LocalPath`: a bundled clip for `demo:<name>`, a file path
    /// otherwise.
    static func url(for localPath: String) -> URL {
        if localPath.hasPrefix("demo:") {
            return demoClip(named: String(localPath.dropFirst("demo:".count)))
        }
        guard !localPath.isEmpty else { return URL(filePath: "/dev/null") }
        return URL(filePath: localPath)
    }

    /// The bundled demo clip, e.g. "demo/anna.mp4". `ios/project.yml` bundles the
    /// folder as-is.
    static func demoClip(named name: String) -> URL {
        let clip = name.hasSuffix(".mp4") ? String(name.dropLast(".mp4".count)) : name
        return Bundle.main.url(forResource: clip, withExtension: "mp4", subdirectory: "demo")
            ?? Bundle.main.bundleURL.appending(path: "demo/\(clip).mp4")
    }
}

/// The schedule wording the screens put around the core's `DaysMask`.
enum Schedule {
    /// "Wednesday", or "Wednesday and Sunday".
    static func name(_ mask: Int64) -> String {
        let names = weekdays(mask).map { symbol($0, short: false) }
        switch names.count {
        case 0:
            return "day"
        case 1:
            return names[0]
        default:
            return names.dropLast().joined(separator: ", ") + " and " + (names.last ?? "")
        }
    }

    /// "Wednesdays" for one day, "Wed & Sun" for two.
    static func short(_ mask: Int64) -> String {
        let ordered = weekdays(mask)
        switch ordered.count {
        case 0:
            return "No days"
        case 1:
            return "\(symbol(ordered[0], short: false))s"
        default:
            return ordered.map { symbol($0, short: true) }.joined(separator: " & ")
        }
    }

    /// Whole weeks since the conversation started, for the Friends row.
    static func weeks(since date: Date, now: Date = .now) -> Int {
        max(0, Int(now.timeIntervalSince(date) / (7 * 24 * 3600)))
    }

    /// The mask's weekdays as `Calendar` weekdays (1 = Sunday), Monday first.
    static func weekdays(_ mask: Int64) -> [Int] {
        [2, 3, 4, 5, 6, 7, 1].filter { mask & (1 << bit($0)) != 0 }
    }

    /// The mask bit of a `Calendar` weekday: 0 is Sunday, 6 Saturday.
    private static func bit(_ weekday: Int) -> Int {
        (weekday + 6) % 7
    }

    private static func symbol(_ weekday: Int, short: Bool) -> String {
        let symbols = short ? shortSymbols : longSymbols
        guard symbols.indices.contains(weekday - 1) else { return "?" }
        return symbols[weekday - 1]
    }

    /// Read once: every Friends row asks for them on every render.
    private static let longSymbols = DateFormatter().weekdaySymbols ?? []
    private static let shortSymbols = DateFormatter().shortWeekdaySymbols ?? []
}

extension TimeZone {
    /// "Hong Kong" from "Asia/Hong_Kong".
    var wafflePlaceName: String {
        identifier.split(separator: "/").last.map { $0.replacingOccurrences(of: "_", with: " ") }
            ?? identifier
    }
}
