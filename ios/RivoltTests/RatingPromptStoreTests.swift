import XCTest
@testable import Rivolt

final class RatingPromptStoreTests: XCTestCase {
    private var defaults: UserDefaults!
    private var suite: String!

    override func setUp() {
        super.setUp()
        suite = "rating.test.\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        super.tearDown()
    }

    private func store(now: @escaping () -> Date) -> RatingPromptStore {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(identifier: "UTC")!
        return RatingPromptStore(defaults: defaults, calendar: cal, now: now)
    }

    private func day(_ iso: String) -> Date {
        let f = ISO8601DateFormatter()
        return f.date(from: iso)!
    }

    func testStartsAtZero() {
        XCTAssertEqual(store(now: { self.day("2026-12-13T10:00:00Z") }).distinctOpenDayCount, 0)
    }

    func testSameDayRecordedOnceIsOneDay() {
        var clock = day("2026-12-13T08:00:00Z")
        let s = store(now: { clock })
        s.recordOpenDayToday()
        clock = day("2026-12-13T22:00:00Z")
        s.recordOpenDayToday()
        XCTAssertEqual(s.distinctOpenDayCount, 1)
    }

    func testSeparateDaysCountSeparately() {
        var clock = day("2026-12-11T08:00:00Z")
        let s = store(now: { clock })
        s.recordOpenDayToday()
        clock = day("2026-12-12T08:00:00Z")
        s.recordOpenDayToday()
        clock = day("2026-12-13T08:00:00Z")
        s.recordOpenDayToday()
        XCTAssertEqual(s.distinctOpenDayCount, 3)
    }

    func testCountPersistsAcrossStoreInstances() {
        var clock = day("2026-12-11T08:00:00Z")
        store(now: { clock }).recordOpenDayToday()
        clock = day("2026-12-12T08:00:00Z")
        store(now: { clock }).recordOpenDayToday()
        XCTAssertEqual(store(now: { self.day("2026-12-12T09:00:00Z") }).distinctOpenDayCount, 2)
    }

    func testMarkPromptedRemembersVersion() {
        let s = store(now: { self.day("2026-12-13T08:00:00Z") })
        XCTAssertNil(s.lastPromptedVersion)
        s.markPrompted(version: "1.5.23")
        XCTAssertEqual(store(now: { self.day("2026-12-13T08:00:00Z") }).lastPromptedVersion, "1.5.23")
    }
}
