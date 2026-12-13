import XCTest
@testable import Rivolt

final class RatingPromptGateTests: XCTestCase {
    /// The one case where we may ask: signed in, real truck with real recorded data, no recent failure, enough separate
    /// days, not yet prompted on this version.
    private func eligible() -> RatingPromptGate.Inputs {
        RatingPromptGate.Inputs(
            isDemo: false,
            isSignedIn: true,
            hasVehicle: true,
            hasRecordedActivity: true,
            recentFailureOrReauth: false,
            distinctOpenDays: RatingPromptGate.minDistinctOpenDays,
            lastPromptedVersion: nil,
            currentVersion: "1.5.23")
    }

    func testEligibleCasePrompts() {
        XCTAssertTrue(RatingPromptGate.shouldRequestReview(eligible()))
    }

    func testDemoTruckNeverPrompts() {
        var i = eligible(); i.isDemo = true
        XCTAssertFalse(RatingPromptGate.shouldRequestReview(i))
    }

    func testSignedOutNeverPrompts() {
        var i = eligible(); i.isSignedIn = false
        XCTAssertFalse(RatingPromptGate.shouldRequestReview(i))
    }

    func testNoVehicleNeverPrompts() {
        var i = eligible(); i.hasVehicle = false
        XCTAssertFalse(RatingPromptGate.shouldRequestReview(i))
    }

    func testNoRecordedActivityNeverPrompts() {
        var i = eligible(); i.hasRecordedActivity = false
        XCTAssertFalse(RatingPromptGate.shouldRequestReview(i))
    }

    func testAfterFailureOrReauthNeverPrompts() {
        var i = eligible(); i.recentFailureOrReauth = true
        XCTAssertFalse(RatingPromptGate.shouldRequestReview(i))
    }

    func testTooSoonAfterInstallDoesNotPrompt() {
        var i = eligible(); i.distinctOpenDays = RatingPromptGate.minDistinctOpenDays - 1
        XCTAssertFalse(RatingPromptGate.shouldRequestReview(i))
    }

    func testAlreadyPromptedThisVersionDoesNotPrompt() {
        var i = eligible(); i.lastPromptedVersion = i.currentVersion
        XCTAssertFalse(RatingPromptGate.shouldRequestReview(i))
    }

    func testPromptsAgainOnANewVersion() {
        var i = eligible(); i.lastPromptedVersion = "1.5.22"; i.currentVersion = "1.5.23"
        XCTAssertTrue(RatingPromptGate.shouldRequestReview(i))
    }

    func testExactThresholdPrompts() {
        var i = eligible(); i.distinctOpenDays = RatingPromptGate.minDistinctOpenDays
        XCTAssertTrue(RatingPromptGate.shouldRequestReview(i))
    }
}
