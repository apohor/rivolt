import Foundation

/// What this phone remembers for the rating prompt: the separate calendar days the app was opened (signed in), and the
/// app version a prompt was last made for. Backed by `UserDefaults`; the calendar and the clock are injected so the
/// day-rollover logic is testable.
struct RatingPromptStore {
    private let defaults: UserDefaults
    private let calendar: Calendar
    private let now: () -> Date

    /// Separate days we keep; a window large enough to cross the threshold without growing without bound.
    private static let maxDaysKept = 30

    private static let openDaysKey = "rivolt.rating_open_days"
    private static let lastVersionKey = "rivolt.rating_last_version"

    init(defaults: UserDefaults = .standard, calendar: Calendar = .current, now: @escaping () -> Date = { Date() }) {
        self.defaults = defaults
        self.calendar = calendar
        self.now = now
    }

    private func dayKey(_ date: Date) -> String {
        let c = calendar.dateComponents([.year, .month, .day], from: date)
        return String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0)
    }

    private var openDays: [String] {
        defaults.stringArray(forKey: Self.openDaysKey) ?? []
    }

    /// Records today as an open day (no-op if already recorded today). Keeps at most the most recent `maxDaysKept`.
    func recordOpenDayToday() {
        let today = dayKey(now())
        var days = openDays
        guard !days.contains(today) else { return }
        days.append(today)
        if days.count > Self.maxDaysKept { days.removeFirst(days.count - Self.maxDaysKept) }
        defaults.set(days, forKey: Self.openDaysKey)
    }

    /// How many separate calendar days the app has been opened (signed in).
    var distinctOpenDayCount: Int { Set(openDays).count }

    /// The app version a prompt was last made for, or nil if never.
    var lastPromptedVersion: String? {
        defaults.string(forKey: Self.lastVersionKey)
    }

    /// Remembers that a prompt was made for this version, so we don't ask again on the same version.
    func markPrompted(version: String) {
        defaults.set(version, forKey: Self.lastVersionKey)
    }
}
