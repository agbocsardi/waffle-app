import Foundation

/// What a screen presents over itself: watching, or recording back.
enum MediaPresentation: Identifiable {
    case player([Waffle])
    case record(Conversation)

    var id: String {
        switch self {
        case .player(let waffles):
            "player-\(waffles.map(\.id.uuidString).joined(separator: ","))"
        case .record(let conversation):
            "record-\(conversation.id)"
        }
    }
}
