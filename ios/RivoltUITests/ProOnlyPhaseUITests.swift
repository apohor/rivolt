import XCTest

/// The Pro-only model on the iPhone (docs/PRO_ONLY_MODEL.md sections 5 and 6): the trial banner in its last week, the grace banner, and the paused
/// view in place of the data screens. Every call is answered from fixtures (Rivolt/App/UITestFixtures.swift, RIVOLT_UITEST_PLAN_PHASE).
final class ProOnlyPhaseUITests: XCTestCase {
    private func launch(phase: String) -> XCUIApplication {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path,
                                                          here.deletingLastPathComponent().appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchEnvironment["RIVOLT_UITEST_PLAN_PHASE"] = phase
        app.launch()
        return app
    }

    private func shot(_ app: XCUIApplication, _ name: String) {
        let a = XCTAttachment(screenshot: app.screenshot())
        a.name = name
        a.lifetime = .keepAlways
        add(a)
    }

    func testAPausedAccountSeesThePausedViewNeverAnError() {
        let app = launch(phase: "paused")
        XCTAssertTrue(app.otherElements["paused.view"].waitForExistence(timeout: 20))
        XCTAssertEqual(app.staticTexts["paused.text"].label, "Recording is paused. Your history is kept; subscribe and recording resumes and everything shows again.")
        XCTAssertTrue(app.buttons["paused.subscribe"].exists)
        XCTAssertTrue(app.buttons["paused.demo"].exists)
        XCTAssertTrue(app.buttons["paused.export"].exists)
        XCTAssertTrue(app.buttons["settings-button"].exists, "Settings stays one tap away")
        XCTAssertFalse(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "402")).firstMatch.exists)
        XCTAssertTrue(app.staticTexts["paused.share.00000000-0000-4000-8000-0000000000a1"].waitForExistence(timeout: 10), "the live trip links are listed")
        XCTAssertTrue(app.descendants(matching: .any)["paused.shares.web"].exists, "turning links off is one tap to the web")
        shot(app, "paused")
    }

    func testTheTrialBannerShowsInTheLastWeek() {
        let app = launch(phase: "trial")
        let banner = app.otherElements["plan-notice.trial"]
        XCTAssertTrue(banner.waitForExistence(timeout: 30))
        XCTAssertEqual(app.staticTexts["plan-notice.text"].label, "Your Pro trial ends in 5 days. Subscribe to keep recording your truck.")
        shot(app, "trial-banner")
    }

    func testTheGraceBannerIsNotDismissible() {
        let app = launch(phase: "grace")
        let banner = app.otherElements["plan-notice.grace"]
        XCTAssertTrue(banner.waitForExistence(timeout: 30))
        XCTAssertTrue(app.staticTexts["plan-notice.text"].label.hasPrefix("Your trial has ended. Recording stops on "))
        XCTAssertFalse(app.buttons["Dismiss"].exists)
        XCTAssertTrue(app.buttons["plan-notice.subscribe"].exists)
        shot(app, "grace-banner")
    }
}
