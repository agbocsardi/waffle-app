import Foundation

/// Outcome of starting or accepting a conversation from the invite sheet.
enum ConversationOpenOutcome: Equatable, Sendable {
    /// The conversation the core opened or created; the screen navigates to it.
    case opened(Conversation)
    /// A real failure, shown inline verbatim.
    case failed(String)
}

/// Trims and lightly validates what someone types or pastes into the invite
/// sheet. It never replaces core validation: handles still resolve in the core
/// and conversation URIs still go through `StartDirect`/`Accept`.
enum ConversationInviteInput {
    static let handleHint = "Enter a handle or DID."
    static let linkHint = "Paste a conversation invite link."

    /// A handle or DID without the UI's decorative `@`, surrounding whitespace,
    /// or embedded whitespace.
    static func handleOrDID(_ raw: String) -> String? {
        var value = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        while value.hasPrefix("@") {
            value.removeFirst()
            value = value.trimmingCharacters(in: .whitespacesAndNewlines)
        }
        guard !value.isEmpty else { return nil }
        guard !value.contains(where: \.isWhitespace) else { return nil }
        return value
    }

    /// Extracts the first `at://` token from a pasted invitation (plain URI or
    /// shared text around it). The token is passed to the core unchanged so the
    /// core still validates the owner, space type, and key.
    static func conversationURI(_ raw: String) -> String? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              let start = trimmed.range(of: "at://")?.lowerBound else { return nil }
        let tail = trimmed[start...]
        let terminators = CharacterSet.whitespacesAndNewlines.union(
            CharacterSet(charactersIn: "\"'<>()[]{}")
        )
        let end = tail.firstIndex { character in
            character.unicodeScalars.contains { terminators.contains($0) }
        } ?? tail.endIndex
        var candidate = String(tail[..<end])
        while let last = candidate.last, ".,;:!?".contains(last) {
            candidate.removeLast()
        }
        guard candidate.hasPrefix("at://"), candidate.count > "at://".count else { return nil }
        return candidate
    }
}

/// The conversation returned by the core plus a fresh cache snapshot.
struct ConversationInvitationResult: Sendable {
    let conversation: Conversation
    let snapshot: WaffleCore.Snapshot
}

/// Seam over the core's `StartDirect` and `Accept` flows so tests can drive
/// WaffleStore's async/lifecycle/error handling without network access.
protocol ConversationInvitationBackend: Sendable {
    func startDirect(
        viewerDID: String,
        handleOrDID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult

    func accept(
        viewerDID: String,
        conversationID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult
}

struct CoreConversationInvitationBackend: ConversationInvitationBackend {
    let core: WaffleCore

    func startDirect(
        viewerDID: String,
        handleOrDID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult {
        try await core.startDirect(
            viewerDID: viewerDID,
            handleOrDID: handleOrDID,
            now: now,
            tz: tz,
            detailIDs: detailIDs
        )
    }

    func accept(
        viewerDID: String,
        conversationID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult {
        try await core.accept(
            viewerDID: viewerDID,
            conversationID: conversationID,
            now: now,
            tz: tz,
            detailIDs: detailIDs
        )
    }
}
