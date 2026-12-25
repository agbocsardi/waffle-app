import Foundation

enum ProfileAvatarSelection: Equatable, Sendable {
    case unchanged
    case replaced
    case removed
}

enum ProfileAvatarHydrationDecision: Equatable, Sendable {
    case clear
    case keep
    case download
}

struct ProfileAvatarSavePlan: Equatable, Sendable {
    let avatarBytes: Data?
    let avatarMime: String
    let removeAvatar: Bool
}

/// Pure profile-avatar semantics shared with the view and regression tests.
/// An unchanged avatar never uploads cached bytes (the core preserves the
/// published remote avatar); a stale local cache whose CID no longer matches
/// the remote CID must be refreshed before display.
enum ProfileAvatarPolicy {
    static func hydrationDecision(
        remoteCID: String,
        cachedCID: String,
        cachedData: Data?,
        computedCID: (Data) -> String?
    ) -> ProfileAvatarHydrationDecision {
        guard !remoteCID.isEmpty else { return .clear }
        guard let cachedData, !cachedData.isEmpty else { return .download }
        if cachedCID == remoteCID { return .keep }
        if computedCID(cachedData) == remoteCID { return .keep }
        return .download
    }

    static func savePlan(
        selection: ProfileAvatarSelection,
        photoData: Data?,
        avatarMime: String
    ) -> ProfileAvatarSavePlan? {
        switch selection {
        case .unchanged:
            return ProfileAvatarSavePlan(avatarBytes: nil, avatarMime: "", removeAvatar: false)
        case .removed:
            return ProfileAvatarSavePlan(avatarBytes: nil, avatarMime: "", removeAvatar: true)
        case .replaced:
            guard let photoData, !photoData.isEmpty else { return nil }
            return ProfileAvatarSavePlan(
                avatarBytes: photoData,
                avatarMime: avatarMime.isEmpty ? "image/jpeg" : avatarMime,
                removeAvatar: false
            )
        }
    }
}
