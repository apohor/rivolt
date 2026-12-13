import XCTest
@testable import Rivolt

@MainActor
final class RatingPromptTriggerTests: XCTestCase {
    private final class SpyRequester: ReviewRequester {
        private(set) var count = 0
        /// Whether a request counts as dispatched (false mimics no active window scene).
        var dispatches = true
        @discardableResult
        func requestReview() -> Bool { count += 1; return dispatches }
    }

    private var suite: String!
    private var defaults: UserDefaults!

    override func setUp() {
        super.setUp()
        suite = "rating.trigger.\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        super.tearDown()
    }

    /// A rating store already past the separate-days threshold.
    private func readyStore() -> RatingPromptStore {
        var cal = Calendar(identifier: .gregorian); cal.timeZone = TimeZone(identifier: "UTC")!
        let f = ISO8601DateFormatter()
        for d in ["2026-12-11", "2026-12-12", "2026-12-13"] {
            let clock = f.date(from: "\(d)T08:00:00Z")!
            RatingPromptStore(defaults: defaults, calendar: cal, now: { clock }).recordOpenDayToday()
        }
        return RatingPromptStore(defaults: defaults, calendar: cal, now: { f.date(from: "2026-12-13T09:00:00Z")! })
    }

    private func makeState(_ spy: SpyRequester, store: RatingPromptStore) -> AppState {
        let stateDefaults = UserDefaults(suiteName: "rating.state.\(UUID().uuidString)")!
        return AppState(tokens: InMemoryTokens(), defaults: stateDefaults, ratingStore: store, reviewRequester: spy)
    }

    func testFiresOnceWhenEligible() {
        let spy = SpyRequester()
        let state = makeState(spy, store: readyStore())
        state.setSignedInForTesting()
        state.maybeRequestReview(hasVehicle: true, hasRecordedActivity: true)
        XCTAssertEqual(spy.count, 1)
        // Already prompted this version: a second call does nothing.
        state.maybeRequestReview(hasVehicle: true, hasRecordedActivity: true)
        XCTAssertEqual(spy.count, 1)
    }

    func testBudgetNotSpentWhenRequestNotDispatched() {
        let spy = SpyRequester(); spy.dispatches = false
        let state = makeState(spy, store: readyStore())
        state.setSignedInForTesting()
        // No active scene: the request is attempted but not dispatched, so the once-per-version budget is kept.
        state.maybeRequestReview(hasVehicle: true, hasRecordedActivity: true)
        XCTAssertEqual(spy.count, 1)
        // Now it can dispatch: still eligible, so it fires again (budget was not spent before).
        spy.dispatches = true
        state.maybeRequestReview(hasVehicle: true, hasRecordedActivity: true)
        XCTAssertEqual(spy.count, 2)
    }

    func testDoesNotFireWithoutRecordedActivity() {
        let spy = SpyRequester()
        let state = makeState(spy, store: readyStore())
        state.setSignedInForTesting()
        state.maybeRequestReview(hasVehicle: true, hasRecordedActivity: false)
        XCTAssertEqual(spy.count, 0)
    }

    func testDoesNotFireBeforeThreshold() {
        var cal = Calendar(identifier: .gregorian); cal.timeZone = TimeZone(identifier: "UTC")!
        let f = ISO8601DateFormatter()
        let oneDay = RatingPromptStore(defaults: defaults, calendar: cal, now: { f.date(from: "2026-12-13T08:00:00Z")! })
        oneDay.recordOpenDayToday()
        let spy = SpyRequester()
        let state = makeState(spy, store: oneDay)
        state.setSignedInForTesting()
        state.maybeRequestReview(hasVehicle: true, hasRecordedActivity: true)
        XCTAssertEqual(spy.count, 0)
    }

    func testDoesNotFireWhenSignedOut() {
        let spy = SpyRequester()
        let state = makeState(spy, store: readyStore())
        // No setSignedInForTesting: phase stays bootstrapping/logged out.
        state.maybeRequestReview(hasVehicle: true, hasRecordedActivity: true)
        XCTAssertEqual(spy.count, 0)
    }
}

/// A token store that never touches the Keychain (no stored session).
private struct InMemoryTokens: TokenStore {
    func token(for server: URL) throws -> String? { nil }
    func setToken(_ token: String, for server: URL) throws {}
    func deleteToken(for server: URL) throws {}
}
