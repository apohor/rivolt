import XCTest
@testable import Rivolt

final class ReviewPromptTests: XCTestCase {
    private var defaults: UserDefaults!
    private var cal = Calendar(identifier: .gregorian)
    private var prompt: ReviewPrompt!

    override func setUp() {
        defaults = UserDefaults(suiteName: "rivolt-review-test-\(UUID().uuidString)")!
        cal.timeZone = TimeZone(identifier: "UTC")!
        prompt = ReviewPrompt(defaults: defaults, calendar: cal)
    }

    private func day(_ d: Int) -> Date { cal.date(from: DateComponents(year: 2026, month: 12, day: d, hour: 12))! }

    func testNotEligibleBeforeThreeDays() {
        prompt.recordOpen(now: day(1)); prompt.recordOpen(now: day(2))
        XCTAssertFalse(prompt.isEligible(isDemo: false, version: "1.4.5"))
    }

    func testSameDayOpensCountOnce() {
        for _ in 0..<5 { prompt.recordOpen(now: day(1)) }
        XCTAssertEqual(prompt.daysOpened.count, 1)
    }

    func testEligibleOnThirdDay() {
        for d in 1...3 { prompt.recordOpen(now: day(d)) }
        XCTAssertTrue(prompt.isEligible(isDemo: false, version: "1.4.5"))
    }

    func testNeverInDemo() {
        for d in 1...3 { prompt.recordOpen(now: day(d)) }
        XCTAssertFalse(prompt.isEligible(isDemo: true, version: "1.4.5"))
        XCTAssertFalse(prompt.claim(isDemo: true, version: "1.4.5"))
        XCTAssertNil(defaults.string(forKey: ReviewPrompt.versionKey))
    }

    func testOncePerVersion() {
        for d in 1...3 { prompt.recordOpen(now: day(d)) }
        XCTAssertTrue(prompt.claim(isDemo: false, version: "1.4.5"))
        XCTAssertFalse(prompt.claim(isDemo: false, version: "1.4.5"))
        XCTAssertTrue(prompt.claim(isDemo: false, version: "1.5.0"))
    }

    func testInactiveAppDoesNotSpendTheAsk() {
        for d in 1...3 { prompt.recordOpen(now: day(d)) }
        XCTAssertFalse(prompt.claim(isDemo: false, version: "1.4.5", isActive: false))
        XCTAssertNil(defaults.string(forKey: ReviewPrompt.versionKey))
        XCTAssertTrue(prompt.claim(isDemo: false, version: "1.4.5", isActive: true))
    }

    func testEmptyVersionNeverAsks() {
        for d in 1...3 { prompt.recordOpen(now: day(d)) }
        XCTAssertFalse(prompt.isEligible(isDemo: false, version: ""))
    }

    func testDayListStaysBounded() {
        for d in 1...25 { prompt.recordOpen(now: day(d)) }
        XCTAssertEqual(prompt.daysOpened.count, 10)
    }

    func testDebugLaunchArgumentMeetsTheRuleAndClearsAsked() {
        prompt.markAsked(version: "1.4.5")
        ReviewPrompt.applyDebugLaunch(defaults: defaults, arguments: ["-rivolt-review-ready"], calendar: cal, now: day(10))
        XCTAssertTrue(prompt.isEligible(isDemo: false, version: "1.4.5"))
        XCTAssertFalse(prompt.isEligible(isDemo: true, version: "1.4.5"))
    }

    func testDebugLaunchWithoutArgumentDoesNothing() {
        ReviewPrompt.applyDebugLaunch(defaults: defaults, arguments: [], calendar: cal, now: day(10))
        XCTAssertTrue(prompt.daysOpened.isEmpty)
    }

    func testLiveChargeIsNotFinished() {
        let now = day(5)
        XCTAssertFalse(ReviewPrompt.isFinished(endedAt: now, now: now))
        XCTAssertFalse(ReviewPrompt.isFinished(endedAt: now.addingTimeInterval(-9 * 60), now: now))
        XCTAssertTrue(ReviewPrompt.isFinished(endedAt: now.addingTimeInterval(-10 * 60), now: now))
        XCTAssertTrue(ReviewPrompt.isFinished(endedAt: now.addingTimeInterval(-3 * 3600), now: now))
    }

    // MARK: moments

    private func openThreeDays() { for d in 1...3 { prompt.recordOpen(now: day(d)) } }

    func testEveryMomentAsksWhenReadyAndEligible() {
        openThreeDays()
        for m in ReviewPrompt.Moment.allCases {
            let fresh = UserDefaults(suiteName: "rivolt-review-test-\(UUID().uuidString)")!
            let p = ReviewPrompt(defaults: fresh, calendar: cal)
            for d in 1...3 { p.recordOpen(now: day(d)) }
            XCTAssertTrue(p.claim(m, ready: true, isDemo: false, version: "1.5.24"), "\(m)")
            XCTAssertEqual(fresh.string(forKey: ReviewPrompt.versionKey), "1.5.24")
        }
    }

    func testNoMomentAsksBeforeThreeDaysOrOnFirstLaunch() {
        prompt.recordOpen(now: day(1))
        for m in ReviewPrompt.Moment.allCases {
            XCTAssertFalse(prompt.claim(m, ready: true, isDemo: false, version: "1.5.24"), "\(m)")
        }
        XCTAssertNil(defaults.string(forKey: ReviewPrompt.versionKey))
    }

    func testNoMomentAsksInDemoOrWhenNotReady() {
        openThreeDays()
        for m in ReviewPrompt.Moment.allCases {
            XCTAssertFalse(prompt.claim(m, ready: true, isDemo: true, version: "1.5.24"), "\(m)")
            XCTAssertFalse(prompt.claim(m, ready: false, isDemo: false, version: "1.5.24"), "\(m)")
        }
        XCTAssertNil(defaults.string(forKey: ReviewPrompt.versionKey))
    }

    func testNoMomentAsksWhileDrivingOrChargingAndTheAskIsNotSpent() {
        openThreeDays()
        for m in ReviewPrompt.Moment.allCases {
            XCTAssertFalse(prompt.claim(m, ready: true, isDemo: false, version: "1.5.24", isBusy: true), "\(m)")
        }
        XCTAssertNil(defaults.string(forKey: ReviewPrompt.versionKey))
        XCTAssertTrue(prompt.claim(.tripPlan, ready: true, isDemo: false, version: "1.5.24", isBusy: false))
    }

    func testMomentsShareOneAskPerVersion() {
        openThreeDays()
        XCTAssertTrue(prompt.claim(.tripPlan, ready: true, isDemo: false, version: "1.5.24"))
        XCTAssertFalse(prompt.claim(.driveSummary, ready: true, isDemo: false, version: "1.5.24"))
        XCTAssertFalse(prompt.claim(.monthlyCost, ready: true, isDemo: false, version: "1.5.24"))
        XCTAssertFalse(prompt.claim(.chargeDetail, ready: true, isDemo: false, version: "1.5.24"))
        XCTAssertTrue(prompt.claim(.monthlyCost, ready: true, isDemo: false, version: "1.5.25"))
    }

    func testTripPlanReadiness() {
        XCTAssertTrue(ReviewPrompt.tripPlanIsReady(hasBestPlan: true))
        XCTAssertFalse(ReviewPrompt.tripPlanIsReady(hasBestPlan: false))
    }

    func testDriveSummaryOnlyAfterTheDriveIsComplete() {
        let now = day(5)
        XCTAssertFalse(ReviewPrompt.driveIsComplete(endedAt: now, now: now))
        XCTAssertFalse(ReviewPrompt.driveIsComplete(endedAt: now.addingTimeInterval(-9 * 60), now: now))
        XCTAssertTrue(ReviewPrompt.driveIsComplete(endedAt: now.addingTimeInterval(-10 * 60), now: now))
    }

    func testMonthlyCostNeedsARealTotal() {
        XCTAssertFalse(ReviewPrompt.monthlyCostIsReady(total: nil))
        XCTAssertFalse(ReviewPrompt.monthlyCostIsReady(total: 0))
        XCTAssertTrue(ReviewPrompt.monthlyCostIsReady(total: 42.5))
    }
}
