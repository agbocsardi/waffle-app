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

    /// Schedules reminders under a schedule-specific identifier prefix. Only
    /// stale tokens older than this one are cleaned up at start, and a superseded
    /// schedule removes only its own added identifiers — never a newer account's
    /// reminders or a concurrently added schedule.
    func clearPending() async {
        operationToken &+= 1
        let clearedThrough = operationToken
        let ids = await center.pendingIdentifiers()
        let removable = ids.filter { identifier in
            guard identifier.hasPrefix(Self.identifierPrefix) else { return false }
            guard let token = Self.scheduleToken(of: identifier) else { return false }
            return token <= clearedThrough
        }
        await center.removePending(identifiers: removable)
    }

    func schedule(
        dueDayMidnights: [Date],
        minutesFromMidnight: Int,
        timeZone: TimeZone,
        now: Date = .now
    ) async {
        operationToken &+= 1
        let myToken = operationToken
        let myPrefix = Self.prefix(forToken: myToken)

        // Clean only stale schedules from earlier tokens (or legacy identifiers).
        // A newer schedule created while this awaits has a higher token and is
        // never touched.
        let existing = await center.pendingIdentifiers()
        let stale = existing.filter { identifier in
            guard identifier.hasPrefix(Self.identifierPrefix) else { return false }
            guard let token = Self.scheduleToken(of: identifier) else { return false }
            return token < myToken
        }
        if !stale.isEmpty {
            await center.removePending(identifiers: stale)
        }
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
        var addedIdentifiers: [String] = []

        for (index, midnight) in dueDayMidnights.enumerated() {
            guard myToken == operationToken else {
                await removeOwn(addedIdentifiers)
                return
            }
            var components = calendar.dateComponents([.year, .month, .day], from: midnight)
            components.hour = hour
            components.minute = minute
            components.timeZone = timeZone

            guard let fireDate = calendar.date(from: components), fireDate > now else {
                continue
            }

            let identifier = "\(myPrefix)\(index)"
            do {
                try await center.addCalendarReminder(
                    identifier: identifier,
                    title: "Check-in day",
                    body: "Record a short video for your friends.",
                    dateMatching: components
                )
                addedIdentifiers.append(identifier)
            } catch {
                // Adding one reminder failing must not leave partially added
                // reminders behind if this schedule was superseded meanwhile.
            }
            guard myToken == operationToken else {
                await removeOwn(addedIdentifiers)
                return
            }
        }
    }

    private func removeOwn(_ identifiers: [String]) async {
        guard !identifiers.isEmpty else { return }
        await center.removePending(identifiers: identifiers)
    }

    private static func prefix(forToken token: UInt64) -> String {
        "\(identifierPrefix)\(token)."
    }

    /// Parses the schedule token from identifiers this version wrote. Legacy
    /// identifiers (`app.waffle.reminder.<index>`) are treated as token 0 so
    /// they are cleaned up as stale. Unknown shapes are ignored safely.
    static func scheduleToken(of identifier: String) -> UInt64? {
        guard identifier.hasPrefix(identifierPrefix) else { return nil }
        let rest = identifier.dropFirst(identifierPrefix.count)
        guard !rest.isEmpty else { return nil }
        if let dot = rest.firstIndex(of: ".") {
            let tokenPart = rest[..<dot]
            let indexPart = rest[rest.index(after: dot)...]
            guard !tokenPart.isEmpty,
                  tokenPart.allSatisfy({ $0.isASCII && $0.isNumber }),
                  !indexPart.isEmpty,
                  indexPart.allSatisfy({ $0.isASCII && $0.isNumber }),
                  let token = UInt64(tokenPart) else {
                return nil
            }
            return token
        }
        guard rest.allSatisfy({ $0.isASCII && $0.isNumber }) else { return nil }
        return 0 // legacy format: <index>
    }
}
