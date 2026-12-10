import Foundation
import Observation

/// Settings and profile, the only state that survives a launch
/// (`design/ui-build.md`, "Sample data"). Values live in `UserDefaults`, one key
/// each, and every change is written immediately.
@Observable
final class Preferences {
    private enum Key {
        static let reminderOn = "preferences.reminder.on"
        static let reminderMinutes = "preferences.reminder.minutes"
        static let newWafflesOn = "preferences.newWaffles.on"
        static let pauseWhileTyping = "preferences.pauseWhileTyping"
        static let displayName = "preferences.profile.displayName"
        static let photoData = "preferences.profile.photo"
        static let autoTimeZone = "preferences.timeZone.automatic"
        static let timeZoneID = "preferences.timeZone.id"
        static let blueskyImportDismissed = "preferences.profile.blueskyImportDismissed"
    }

    private let defaults: UserDefaults

    /// "Waffle day reminder".
    var reminderOn: Bool { didSet { defaults.set(reminderOn, forKey: Key.reminderOn) } }
    /// "Remind me at", as minutes from midnight.
    var reminderMinutes: Int { didSet { defaults.set(reminderMinutes, forKey: Key.reminderMinutes) } }
    /// "New waffles". Stored only: there are no notifications yet.
    var newWafflesOn: Bool { didSet { defaults.set(newWafflesOn, forKey: Key.newWafflesOn) } }
    /// "Pause while I type". Off by default.
    var pauseWhileTyping: Bool { didSet { defaults.set(pauseWhileTyping, forKey: Key.pauseWhileTyping) } }

    var displayName: String { didSet { defaults.set(displayName, forKey: Key.displayName) } }
    /// The picked photo, as the photo picker handed it over.
    var photoData: Data? { didSet { defaults.set(photoData, forKey: Key.photoData) } }

    /// On: the device's zone. Off: `timeZoneID`.
    var autoTimeZone: Bool { didSet { defaults.set(autoTimeZone, forKey: Key.autoTimeZone) } }
    var timeZoneID: String { didSet { defaults.set(timeZoneID, forKey: Key.timeZoneID) } }

    /// The Bluesky-profile offer has been answered (either way).
    var blueskyImportDismissed: Bool { didSet { defaults.set(blueskyImportDismissed, forKey: Key.blueskyImportDismissed) } }

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        defaults.register(defaults: [
            Key.reminderOn: true,
            Key.reminderMinutes: 9 * 60,
            Key.newWafflesOn: true,
            Key.pauseWhileTyping: false,
            Key.displayName: "Robin",
            Key.autoTimeZone: true,
            Key.blueskyImportDismissed: false,
        ])
        reminderOn = defaults.bool(forKey: Key.reminderOn)
        reminderMinutes = defaults.integer(forKey: Key.reminderMinutes)
        newWafflesOn = defaults.bool(forKey: Key.newWafflesOn)
        pauseWhileTyping = defaults.bool(forKey: Key.pauseWhileTyping)
        displayName = defaults.string(forKey: Key.displayName) ?? ""
        photoData = defaults.data(forKey: Key.photoData)
        autoTimeZone = defaults.bool(forKey: Key.autoTimeZone)
        timeZoneID = defaults.string(forKey: Key.timeZoneID) ?? TimeZone.current.identifier
        blueskyImportDismissed = defaults.bool(forKey: Key.blueskyImportDismissed)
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
