import XCTest

/// The Pro-only model on the iPhone (docs/PRO_ONLY_MODEL.md sections 5 and 6): the trial banner in its last week, the grace banner, and the paused
/// view in place of the data screens. Every call is answered from fixtures (Rivolt/App/UITestFixtures.swift, RIVOLT_UITEST_PLAN_PHASE).
final class ProOnlyPhaseUITests: XCTestCase {
    private func launch(phase: String, bought: String? = nil) -> XCUIApplication {
        let app = XCUIApplication()
        if let bought { app.launchEnvironment["RIVOLT_UITEST_BOUGHT_PRO_FILE"] = bought }
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path,
                                                          here.deletingLastPathComponent().appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchEnvironment["RIVOLT_UITEST_PLAN_PHASE"] = phase
        // Captures in the other appearance: run with TEST_RUNNER_RIVOLT_SHOT_APPEARANCE=light (the account menu's saved choice, set for this launch).
        if let look = ProcessInfo.processInfo.environment["RIVOLT_SHOT_APPEARANCE"] { app.launchArguments += ["-rivolt.appearance", look] }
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
        XCTAssertEqual(app.staticTexts["paused.text"].label, "Your history is kept. Subscribe and recording resumes and everything shows again.")
        XCTAssertTrue(app.buttons["paused.subscribe"].exists)
        XCTAssertTrue(app.buttons["paused.demo"].exists)
        XCTAssertTrue(app.buttons["paused.export"].exists)
        XCTAssertTrue(app.buttons["settings-button"].exists, "Settings stays one tap away")
        XCTAssertFalse(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "402")).firstMatch.exists)
        let off = app.buttons["paused.share.off.00000000-0000-4000-8000-0000000000a1"]
        XCTAssertTrue(off.waitForExistence(timeout: 10), "the live trip links are listed, each with Turn off")
        XCTAssertTrue(app.buttons["paused.share.off.00000000-0000-4000-8000-0000000000a2"].exists)
        XCTAssertFalse(app.descendants(matching: .any)["paused.shares.web"].exists, "no web fallback unless a turn-off failed")
        shot(app, "paused")
        off.tap()
        XCTAssertTrue(off.waitForNonExistence(timeout: 10), "turned off: the list read again no longer has it")
        XCTAssertTrue(app.buttons["paused.share.off.00000000-0000-4000-8000-0000000000a2"].exists, "the other link stays")
    }

    func testAFailedTurnOffSaysSoAndOffersTheWeb() {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path,
                                                          here.deletingLastPathComponent().appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchEnvironment["RIVOLT_UITEST_PLAN_PHASE"] = "paused"
        app.launchEnvironment["RIVOLT_UITEST_SHARE_OFF_FAILS"] = "1"
        app.launch()
        let off = app.buttons["paused.share.off.00000000-0000-4000-8000-0000000000a1"]
        XCTAssertTrue(off.waitForExistence(timeout: 20))
        off.tap()
        XCTAssertTrue(app.staticTexts["paused.shares.problem"].waitForExistence(timeout: 10), "the failure is said")
        XCTAssertTrue(app.descendants(matching: .any)["paused.shares.web"].exists, "and the web is offered")
        XCTAssertTrue(off.exists, "the link is still listed: it is still on")
    }

    /// Subscribed elsewhere (the web, or the App Store's own screen) while the app was in the background: coming back reads `me` again and the
    /// data screens return.
    func testSubscribingElsewhereLiftsThePausedViewOnReturn() {
        let bought = NSTemporaryDirectory() + "rivolt-uitest-bought-pro-\(UUID().uuidString)"
        defer { try? FileManager.default.removeItem(atPath: bought) }
        let app = launch(phase: "paused", bought: bought)
        let paused = app.otherElements["paused.view"]
        XCTAssertTrue(paused.waitForExistence(timeout: 20))
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(FileManager.default.createFile(atPath: bought, contents: Data()))
        app.activate()
        XCTAssertTrue(paused.waitForNonExistence(timeout: 20), "subscribed: the paused view goes")
        XCTAssertTrue(app.buttons["Now"].firstMatch.waitForExistence(timeout: 20), "and the app is back")
    }

    /// The paywall was opened from the paused view and the account subscribed: closing the paywall reads `me` again.
    func testClosingThePaywallAfterSubscribingLiftsThePausedView() {
        let bought = NSTemporaryDirectory() + "rivolt-uitest-bought-pro-\(UUID().uuidString)"
        defer { try? FileManager.default.removeItem(atPath: bought) }
        let app = launch(phase: "paused", bought: bought)
        let paused = app.otherElements["paused.view"]
        XCTAssertTrue(paused.waitForExistence(timeout: 20))
        app.buttons["paused.subscribe"].tap()
        let done = app.buttons["Done"].firstMatch
        XCTAssertTrue(done.waitForExistence(timeout: 10), "the paywall is open")
        XCTAssertTrue(FileManager.default.createFile(atPath: bought, contents: Data()))
        done.tap()
        XCTAssertTrue(paused.waitForNonExistence(timeout: 20), "subscribed: the paused view goes")
        XCTAssertTrue(app.buttons["Now"].firstMatch.waitForExistence(timeout: 20))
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
