import Foundation

/// When to ask for an App Store rating with Apple's own sheet (`requestReview`). The rule lives here so it can be tested.
/// Everything is kept on this phone in UserDefaults: the days the app was opened and the last version that asked.
/// Nothing is sent anywhere: no analytics event, no server call. The system limits how often the sheet really shows;
/// on top of that Rivolt asks at most once per app version, only after real use (opened on 3 different days), only at one
/// good moment (a finished charge's detail), and never in the demo truck.
struct ReviewPrompt {
    static let minimumDays = 3
    static let daysKey = "rivolt.review.days"
    static let versionKey = "rivolt.review.askedVersion"
    /// Days kept, oldest dropped, so the list stays small.
    private static let keep = 10

    let defaults: UserDefaults
    var calendar: Calendar = .current

    fileprivate func dayStamp(_ date: Date) -> String {
        let c = calendar.dateComponents([.year, .month, .day], from: date)
        return String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0)
    }

    var daysOpened: [String] { defaults.stringArray(forKey: Self.daysKey) ?? [] }

    /// Call when the app opens or comes to the front.
    func recordOpen(now: Date = .now) {
        var days = daysOpened
        let today = dayStamp(now)
        guard !days.contains(today) else { return }
        days.append(today)
        defaults.set(Array(days.suffix(Self.keep)), forKey: Self.daysKey)
    }

    /// True when the sheet may be requested now. `version` is the app's marketing version.
    func isEligible(isDemo: Bool, version: String) -> Bool {
        if isDemo || version.isEmpty { return false }
        if defaults.string(forKey: Self.versionKey) == version { return false }
        return daysOpened.count >= Self.minimumDays
    }

    /// Call right after requesting: no second request in this version.
    func markAsked(version: String) {
        defaults.set(version, forKey: Self.versionKey)
    }

    /// A charge counts as finished once its end time is 10 minutes old. An open charge also has an end time (the server moves it on
    /// every frame) and the Activity list can show it, so a set `endedAt` alone does not mean the charge is over.
    static let finishedAfter: TimeInterval = 10 * 60

    static func isFinished(endedAt: Date, now: Date = .now) -> Bool { now.timeIntervalSince(endedAt) >= finishedAfter }

    /// Eligible now? When so, marks the version as asked and returns true: the caller then calls `requestReview()`.
    /// `isActive` is whether the app is in front right now: the system shows no sheet to an app that is not (StoreKit logs "Could not get
    /// scene to request a review"), and the once-per-version ask must not be spent on a request that cannot be shown.
    func claim(isDemo: Bool, version: String, isActive: Bool = true) -> Bool {
        guard isActive, isEligible(isDemo: isDemo, version: version) else { return false }
        markAsked(version: version)
        return true
    }

    static var appVersion: String { Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "" }

    #if DEBUG
    /// QA only, Debug builds (compiled out of Release): the launch argument `-rivolt-review-ready` meets the use rule (3 days) and clears
    /// "asked in this version", so the sheet can be seen on a simulator by opening a finished charge's detail.
    static func applyDebugLaunch(defaults: UserDefaults, arguments: [String] = ProcessInfo.processInfo.arguments, calendar: Calendar = .current, now: Date = .now) {
        guard arguments.contains("-rivolt-review-ready") else { return }
        let p = ReviewPrompt(defaults: defaults, calendar: calendar)
        defaults.set((0..<minimumDays).compactMap { calendar.date(byAdding: .day, value: -$0, to: now) }.map { p.dayStamp($0) }, forKey: daysKey)
        defaults.removeObject(forKey: versionKey)
    }
    #endif
}
