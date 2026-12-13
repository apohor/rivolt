import Foundation
import StoreKit
import UIKit

/// When to ask for an App Store rating with Apple's own sheet (`requestReview`). The rule lives here so it can be tested.
/// Everything is kept on this phone in UserDefaults: the days the app was opened and the last version that asked.
/// Nothing is sent anywhere: no analytics event, no server call. The system limits how often the sheet really shows;
/// on top of that Rivolt asks at most once per app version, only after real use (opened on 3 different days), only at one
/// good moment (see `Moment`), never while the truck is driving or charging, and never in the demo truck. All moments share the one
/// once-per-version key, so a version asks at most once however many moments the person passes.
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

    /// The positive moments that may ask. Each has its own readiness rule (below); eligibility and the once-per-version key are shared.
    enum Moment: String, CaseIterable {
        /// A finished charge's detail, after a few seconds of looking.
        case chargeDetail
        /// A trip plan finished building and is shown.
        case tripPlan
        /// A completed drive's summary.
        case driveSummary
        /// A month's charging cost total on Money.
        case monthlyCost
    }

    /// A drive counts as completed on the same 10-minute rule as a charge (the Activity list can show a drive that is still open).
    static func driveIsComplete(endedAt: Date, now: Date = .now) -> Bool { isFinished(endedAt: endedAt, now: now) }

    /// A plan is ready to be proud of when a best route exists (not while planning, failed or empty).
    static func tripPlanIsReady(hasBestPlan: Bool) -> Bool { hasBestPlan }

    /// A monthly total is a positive moment only when there is a real cost to show.
    static func monthlyCostIsReady(total: Double?) -> Bool { (total ?? 0) > 0 }

    /// True while the truck is driving or charging (kept by the Now screen). Nothing asks then: someone mid-trip is not at a calm moment.
    @MainActor static var vehicleBusy = false

    /// How long a screen is looked at before the moment counts.
    static let dwellNanoseconds: UInt64 = 4_000_000_000

    /// Like `claim`, for a named moment: the same eligibility and the same once-per-version key, plus no ask while the truck is busy.
    func claim(_ moment: Moment, ready: Bool, isDemo: Bool, version: String, isActive: Bool = true, isBusy: Bool = false) -> Bool {
        guard ready, !isBusy else { return false }
        return claim(isDemo: isDemo, version: version, isActive: isActive)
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

    /// Waits `dwellNanoseconds`, then (when `ready`) asks through Apple's sheet in the foreground scene. No scene in front: no ask, and
    /// the version's ask is not spent. Safe to call from a `.task(id:)`: a cancelled task (the person left) asks nothing.
    @MainActor static func ask(_ moment: Moment, ready: @autoclosure () -> Bool, isDemo: Bool) async {
        try? await Task.sleep(nanoseconds: dwellNanoseconds)
        guard !Task.isCancelled, ready() else { return }
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first { $0.activationState == .foregroundActive }
        guard let scene else { return }
        if ReviewPrompt(defaults: .standard).claim(moment, ready: true, isDemo: isDemo, version: appVersion,
                                                   isActive: UIApplication.shared.applicationState == .active, isBusy: vehicleBusy) {
            AppStore.requestReview(in: scene)
        }
    }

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
