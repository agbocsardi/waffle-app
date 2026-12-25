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
    /// Monotonic operation counter invalidated by every schedule/clear so an
    /// await continuation from a superseded call can never mutate state or
    /// remove a newer schedule's reminders.
    private var operationToken: UInt64 = 0
    /// Opaque schedule identity embedded in this run's reminder identifiers.
    /// It is random rather than a process-local counter so identifiers left by
    /// a previous process are recognizably stale after relaunch.
    private var currentScheduleToken: UInt64?
    private var previousScheduleToken: UInt64 = 0

    init(center: ReminderNotificationCenter? = nil) {
        self.center = center ?? SystemReminderCenter()
    }

    /// Removes all reminders from superseded/previous-process schedules without
    /// touching a schedule that started concurrently after this clear began.
    func clearPending() async {
        operationToken &+= 1
        currentScheduleToken = nil
        let existing = await center.pendingIdentifiers()
        let protectedToken = currentScheduleToken
        let removable = existing.filter { identifier in
            guard identifier.hasPrefix(Self.identifierPrefix) else { return false }
            if let protectedToken,
               Self.scheduleID(of: identifier) == String(protectedToken) {
                return false
            }
            return true
        }
        if !removable.isEmpty {
            await center.removePending(identifiers: removable)
        }
    }

    /// Schedules reminders under a fresh schedule-specific identifier prefix.
    /// Existing reminders from previous processes or older schedules are stale
    /// regardless of their old token value; concurrent newer schedules are
    /// protected by the operation token and remove only their own identifiers
    /// when superseded.
    func schedule(
        dueDayMidnights: [Date],
        minutesFromMidnight: Int,
        timeZone: TimeZone,
        now: Date = .now
    ) async {
        operationToken &+= 1
        let myOperation = operationToken
        let myToken = nextScheduleToken()
        currentScheduleToken = myToken
        let myPrefix = Self.prefix(forToken: myToken)

        let existing = await center.pendingIdentifiers()
        guard myOperation == operationToken, currentScheduleToken == myToken else { return }
        let stale = existing.filter { identifier in
            guard identifier.hasPrefix(Self.identifierPrefix) else { return false }
            return Self.scheduleID(of: identifier) != String(myToken)
        }
        if !stale.isEmpty {
            await center.removePending(identifiers: stale)
        }
        guard myOperation == operationToken, currentScheduleToken == myToken else { return }

        let status = await center.authorizationStatus()
        guard myOperation == operationToken, currentScheduleToken == myToken else { return }
        switch status {
        case .authorized, .provisional, .ephemeral:
            break
        case .notDetermined:
            let granted = await center.requestAuthorization()
            guard myOperation == operationToken,
                  currentScheduleToken == myToken,
                  granted else { return }
        default:
            return
        }

        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let hour = max(0, min(23, minutesFromMidnight / 60))
        let minute = max(0, min(59, minutesFromMidnight % 60))
        var addedIdentifiers: [String] = []

        for (index, midnight) in dueDayMidnights.enumerated() {
            guard myOperation == operationToken, currentScheduleToken == myToken else {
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
            guard myOperation == operationToken, currentScheduleToken == myToken else {
                await removeOwn(addedIdentifiers)
                return
            }
        }
    }

    private func removeOwn(_ identifiers: [String]) async {
        guard !identifiers.isEmpty else { return }
        await center.removePending(identifiers: identifiers)
    }

    private func nextScheduleToken() -> UInt64 {
        var token = UInt64.random(in: 1...UInt64.max)
        while token == previousScheduleToken {
            token = UInt64.random(in: 1...UInt64.max)
        }
        previousScheduleToken = token
        return token
    }

    private static func prefix(forToken token: UInt64) -> String {
        "\(identifierPrefix)\(token)."
    }

    private static func scheduleID(of identifier: String) -> String? {
        guard identifier.hasPrefix(identifierPrefix) else { return nil }
        let rest = identifier.dropFirst(identifierPrefix.count)
        guard let dot = rest.firstIndex(of: ".") else { return nil }
        let tokenPart = rest[..<dot]
        let indexPart = rest[rest.index(after: dot)...]
        guard !tokenPart.isEmpty,
              tokenPart.allSatisfy({ $0.isASCII && $0.isNumber }),
              !indexPart.isEmpty,
              indexPart.allSatisfy({ $0.isASCII && $0.isNumber }) else {
            return nil
        }
        return String(tokenPart)
    }

    /// Parses the schedule token from identifiers this version wrote. Legacy
    /// identifiers (`app.waffle.reminder.<index>`) are treated as token 0 so
    /// they are cleaned up as stale. Unknown shapes are ignored safely.
    static func scheduleToken(of identifier: String) -> UInt64? {
        if let token = scheduleID(of: identifier) {
            return UInt64(token)
        }
        guard identifier.hasPrefix(identifierPrefix) else { return nil }
        let rest = identifier.dropFirst(identifierPrefix.count)
        guard !rest.isEmpty, rest.allSatisfy({ $0.isASCII && $0.isNumber }) else {
            return nil
        }
        return 0
    }
}
