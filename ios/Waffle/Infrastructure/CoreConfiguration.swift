import Foundation

/// Build-time configuration passed to the Go core and enforced fail-closed by
/// the app where the core cannot know the deployment's group host.
enum CoreConfiguration {
    /// Info.plist key populated from the `WAFFLE_GROUP_HOST` build setting.
    static let groupHostInfoKey = "WaffleGroupHost"

    /// The configured atgrp group host origin, or nil when absent/unexpanded.
    /// Absence is a real state, not an error: atgrp operations must fail closed
    /// rather than silently falling back to a user-owned simple space.
    static func groupHost(bundle: Bundle = .main) -> String? {
        guard let raw = bundle.object(forInfoDictionaryKey: groupHostInfoKey) as? String else {
            return nil
        }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, !trimmed.contains("$(") else { return nil }
        return trimmed
    }
}
