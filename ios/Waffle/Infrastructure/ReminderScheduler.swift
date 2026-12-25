import Foundation
import UserNotifications

/// Minimal abstraction over `UNUserNotificationCenter` so reminder scheduling,
/// same-day fire instants, sign-out clearing and denied-authorization clearing
/// can be verified directly in unit tests.
protocol ReminderNotificationCenter: Sendable {
    func authorizationStatus() async -> UNAuthorizationStatus
    func requestAuthorization() async -> Bool
    func pendingIdentifiers() async -> [String]
    func removePending(identifiers: [String]) async
    func addCalendarReminder(identifier: String, title: String, body: String, dateMatching: DateComponents) async throws
}

private final class SystemReminderCenter: ReminderNotificationCenter, @unchecked Sendable {
    private let center: UNUserNotificationCenter

    init(center: UNUserNotificationCenter = .current()) {
        self.center = center
    }

    func authorizationStatus() async -> UNAuthorizationStatus {
        await center.notificationSettings().authorizationStatus
    }

    func requestAuthorization() async -> Bool {
        (try? await center.requestAuthorization(options: [.alert, .sound])) ?? false
    }

    func pendingIdentifiers() async -> [String] {
        await center.pendingNotificationRequests().map(\.identifier)
    }

    func removePending(identifiers: [String]) async {
        guard !identifiers.isEmpty else { return }
        center.removePendingNotificationRequests(withIdentifiers: identifiers)
    }

    func addCalendarReminder(identifier: String, title: String, body: String, dateMatching: DateComponents) async throws {
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        content.sound = .default
        let trigger = UNCalendarNotificationTrigger(dateMatching: dateMatching, repeats: false)
        let request = UNNotificationRequest(identifier: identifier, content: content, trigger: trigger)
        try await center.add(request)
    }
}

/// Schedules local check-in reminder notifications from the core's
/// `NextReminders` due-day midnights (`spec/core-api.md` § Wave 2b).
actor ReminderScheduler {
    static let identifierPrefix = "app.waffle.reminder."

    private let center: ReminderNotificationCenter
    /// Monotonic token incremented on every `clearPending` and `schedule` so
    /// reentrant awaits can never let a superseded schedule overwrite a newer
    /// schedule or re-add reminders after sign-out.
    private var operationToken: UInt64 = 0

    init(center: ReminderNotificationCenter? = nil) {
        self.center = center ?? SystemReminderCenter()
    }

    func clearPending() async {
        operationToken &+= 1
        await removeExistingReminders()
    }

    private func removeExistingReminders() async {
        let ids = await center.pendingIdentifiers()
            .filter { $0.hasPrefix(Self.identifierPrefix) }
        await center.removePending(identifiers: ids)
    }

    func schedule(
        dueDayMidnights: [Date],
        minutesFromMidnight: Int,
        timeZone: TimeZone,
        now: Date = .now
    ) async {
        operationToken &+= 1
        let myToken = operationToken

        // Always clear stale pending reminders first — even if authorization
        // was subsequently denied or revoked.
        await removeExistingReminders()
        guard myToken == operationToken else { return }

        let status = await center.authorizationStatus()
        guard myToken == operationToken else { return }
        switch status {
        case .authorized, .provisional, .ephemeral:
            break
        case .notDetermined:
            let granted = await center.requestAuthorization()
            guard myToken == operationToken, granted else { return }
        default:
            return
        }

        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let hour = max(0, min(23, minutesFromMidnight / 60))
        let minute = max(0, min(59, minutesFromMidnight % 60))

        for (index, midnight) in dueDayMidnights.enumerated() {
            guard myToken == operationToken else { return }
            var components = calendar.dateComponents([.year, .month, .day], from: midnight)
            components.hour = hour
            components.minute = minute
            components.timeZone = timeZone

            guard let fireDate = calendar.date(from: components), fireDate > now else {
                continue
            }

            try? await center.addCalendarReminder(
                identifier: "\(Self.identifierPrefix)\(index)",
                title: "Check-in day",
                body: "Record a short video for your friends.",
                dateMatching: components
            )
            guard myToken == operationToken else {
                await removeExistingReminders()
                return
            }
        }
    }
}
