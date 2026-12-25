import Foundation
import UserNotifications

/// Schedules local check-in reminder notifications from the core's
/// `NextReminders` due-day midnights (`spec/core-api.md` § Wave 2b).
actor ReminderScheduler {
    static let identifierPrefix = "app.waffle.reminder."

    private let center: UNUserNotificationCenter

    init(center: UNUserNotificationCenter = .current()) {
        self.center = center
    }

    func clearPending() async {
        let requests = await center.pendingNotificationRequests()
        let ids = requests
            .map(\.identifier)
            .filter { $0.hasPrefix(Self.identifierPrefix) }
        if !ids.isEmpty {
            center.removePendingNotificationRequests(withIdentifiers: ids)
        }
    }

    func schedule(
        dueDayMidnights: [Date],
        minutesFromMidnight: Int,
        timeZone: TimeZone
    ) async {
        let settings = await center.notificationSettings()
        switch settings.authorizationStatus {
        case .authorized, .provisional, .ephemeral:
            break
        case .notDetermined:
            let granted = (try? await center.requestAuthorization(options: [.alert, .sound])) ?? false
            guard granted else { return }
        default:
            return
        }

        await clearPending()

        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let hour = max(0, min(23, minutesFromMidnight / 60))
        let minute = max(0, min(59, minutesFromMidnight % 60))
        let now = Date.now

        for (index, midnight) in dueDayMidnights.enumerated() {
            var components = calendar.dateComponents([.year, .month, .day], from: midnight)
            components.hour = hour
            components.minute = minute
            components.timeZone = timeZone

            guard let fireDate = calendar.date(from: components), fireDate > now else {
                continue
            }

            let content = UNMutableNotificationContent()
            content.title = "Check-in day"
            content.body = "Record a short video for your friends."
            content.sound = .default

            let trigger = UNCalendarNotificationTrigger(dateMatching: components, repeats: false)
            let request = UNNotificationRequest(
                identifier: "\(Self.identifierPrefix)\(index)",
                content: content,
                trigger: trigger
            )
            try? await center.add(request)
        }
    }
}
