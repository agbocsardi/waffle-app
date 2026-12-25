import Foundation
import Observation

/// Settings and per-account profile state that survive a launch.
/// Values live in `UserDefaults`, with profile fields scoped by account DID so
/// switching accounts never leaks display name, photo or import state.
@Observable
final class Preferences {
    private enum Key {
        static let reminderOn = "preferences.reminder.on"
        static let reminderMinutes = "preferences.reminder.minutes"
        static let newWafflesOn = "preferences.newWaffles.on"
        static let pauseWhileTyping = "preferences.pauseWhileTyping"
        static let autoTimeZone = "preferences.timeZone.automatic"
        static let timeZoneID = "preferences.timeZone.id"
    }

    private let defaults: UserDefaults
    /// Empty string for unscoped/demo; SHA-256 hash of DID for a signed-in account.
    private var accountScope = ""
    private var isRestoringScope = false

    /// "Waffle day reminder".
    var reminderOn: Bool { didSet { defaults.set(reminderOn, forKey: Key.reminderOn) } }
    /// "Remind me at", as minutes from midnight.
    var reminderMinutes: Int { didSet { defaults.set(reminderMinutes, forKey: Key.reminderMinutes) } }
    /// "New waffles". Stored only: there are no remote push notifications.
    var newWafflesOn: Bool { didSet { defaults.set(newWafflesOn, forKey: Key.newWafflesOn) } }
    /// "Pause while I type". Off by default.
    var pauseWhileTyping: Bool { didSet { defaults.set(pauseWhileTyping, forKey: Key.pauseWhileTyping) } }

    var displayName: String {
        didSet {
            guard !isRestoringScope else { return }
            defaults.set(displayName, forKey: profileKey("displayName"))
        }
    }
    /// The picked photo, as the photo picker handed it over.
    var photoData: Data? {
        didSet {
            guard !isRestoringScope else { return }
            defaults.set(photoData, forKey: profileKey("photo"))
        }
    }
    /// The remote avatar CID the cached `photoData` was hydrated from or saved
    /// as, so a changed remote avatar is never silently overwritten by stale
    /// local bytes.
    var photoCID: String {
        didSet {
            guard !isRestoringScope else { return }
            defaults.set(photoCID, forKey: profileKey("photoCID"))
        }
    }

    /// On: the device's zone. Off: `timeZoneID`.
    var autoTimeZone: Bool { didSet { defaults.set(autoTimeZone, forKey: Key.autoTimeZone) } }
    var timeZoneID: String { didSet { defaults.set(timeZoneID, forKey: Key.timeZoneID) } }

    /// The Bluesky-profile offer has been answered (either way) for the active account.
    var blueskyImportDismissed: Bool {
        didSet {
            guard !isRestoringScope else { return }
            defaults.set(blueskyImportDismissed, forKey: profileKey("blueskyImportDismissed"))
        }
    }

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        defaults.register(defaults: [
            Key.reminderOn: true,
            Key.reminderMinutes: 9 * 60,
            Key.newWafflesOn: true,
            Key.pauseWhileTyping: false,
            Key.autoTimeZone: true,
        ])
        reminderOn = defaults.bool(forKey: Key.reminderOn)
        reminderMinutes = defaults.integer(forKey: Key.reminderMinutes)
        newWafflesOn = defaults.bool(forKey: Key.newWafflesOn)
        pauseWhileTyping = defaults.bool(forKey: Key.pauseWhileTyping)
        displayName = ""
        photoData = nil
        photoCID = ""
        autoTimeZone = defaults.bool(forKey: Key.autoTimeZone)
        timeZoneID = defaults.string(forKey: Key.timeZoneID) ?? TimeZone.current.identifier
        blueskyImportDismissed = false
    }

    /// Switches the active profile preference namespace to `did` (or `"demo"` for
    /// explicit demo mode). Passing `nil` clears in-memory profile values.
    func setAccount(did: String?, isDemo: Bool = false) {
        let nextScope: String
        if isDemo {
            nextScope = "demo"
        } else if let did, !did.isEmpty {
            nextScope = AccountStorage.accountHash(forDID: did)
        } else {
            nextScope = ""
        }
        accountScope = nextScope
        isRestoringScope = true
        defer { isRestoringScope = false }

        if nextScope.isEmpty {
            displayName = ""
            photoData = nil
            photoCID = ""
            blueskyImportDismissed = false
            return
        }
        let defaultName = isDemo ? "Robin" : ""
        displayName = defaults.string(forKey: profileKey("displayName")) ?? defaultName
        photoData = defaults.data(forKey: profileKey("photo"))
        photoCID = defaults.string(forKey: profileKey("photoCID")) ?? ""
        blueskyImportDismissed = defaults.bool(forKey: profileKey("blueskyImportDismissed"))
    }

    /// Removes stored profile preferences for `did` (used on sign-out).
    func clearAccount(did: String) {
        let scope = AccountStorage.accountHash(forDID: did)
        defaults.removeObject(forKey: "preferences.profile.\(scope).displayName")
        defaults.removeObject(forKey: "preferences.profile.\(scope).photo")
        defaults.removeObject(forKey: "preferences.profile.\(scope).photoCID")
        defaults.removeObject(forKey: "preferences.profile.\(scope).blueskyImportDismissed")
        if accountScope == scope {
            setAccount(did: nil)
        }
    }

    private func profileKey(_ field: String) -> String {
        accountScope.isEmpty ? "preferences.profile.\(field)" : "preferences.profile.\(accountScope).\(field)"
    }

    /// The zone "me" is in: the device's when automatic, the chosen one otherwise.
    var effectiveTimeZone: TimeZone {
        autoTimeZone ? .current : TimeZone(identifier: timeZoneID) ?? .current
    }

    /// The reminder time as the picker wants it.
    var reminderTime: Date {
        get {
            Calendar.current.date(
                from: DateComponents(hour: reminderMinutes / 60, minute: reminderMinutes % 60)
            ) ?? .now
        }
        set {
            let parts = Calendar.current.dateComponents([.hour, .minute], from: newValue)
            reminderMinutes = (parts.hour ?? 9) * 60 + (parts.minute ?? 0)
        }
    }
}
