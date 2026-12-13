import XCTest

/// The first-run setup sheet on a signed-in account with no home and no home rate (every call answered from fixtures, Rivolt/App/UITestFixtures.swift,
/// `-uitest-setup`): home from the truck with the place shown first, the state average as an estimate, then notifications; each step can be skipped.
final class SetupSheetUITests: XCTestCase {
    private func launch(extra: [String] = []) -> XCUIApplication {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path,
                                                          here.deletingLastPathComponent().appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchEnvironment["RIVOLT_UITEST_TRACE"] = NSTemporaryDirectory() + "setup-trace.txt"
        // The sheet remembers it was closed in the standard defaults, which a simulator keeps between launches: each launch starts with it not closed.
        app.launchArguments += ["-uitest-setup", "-rivolt.setup.dismissed", "NO", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryL"] + extra
        if let look = ProcessInfo.processInfo.environment["AX_APPEARANCE"] { app.launchArguments += ["-rivolt.appearance", look] }
        app.launch()
        return app
    }

    private func shoot(_ app: XCUIApplication, _ name: String) {
        let shot = XCTAttachment(screenshot: app.screenshot())
        shot.name = name
        shot.lifetime = .keepAlways
        add(shot)
    }

    func testThreeStepsHomeFromTheTruckThenTheStateAverageThenNotifications() {
        let app = launch()
        XCTAssertTrue(app.otherElements["setup.sheet"].waitForExistence(timeout: 30) || app.buttons["setup.home.set"].waitForExistence(timeout: 30))
        let place = app.staticTexts["setup.home.place"]
        XCTAssertTrue(place.waitForExistence(timeout: 10))
        XCTAssertTrue(NSPredicate(format: "label == %@", "Main St, Texas").evaluate(with: place) || place.label.contains("Main St"), "the place shows before anything is saved: \(place.label)")
        XCTAssertTrue(app.staticTexts["setup.progress"].label.hasPrefix("Step 1 of 3"))
        shoot(app, "setup-1-home")
        app.buttons["setup.home.set"].tap()

        let offer = app.staticTexts["setup.price.offer"]
        XCTAssertTrue(offer.waitForExistence(timeout: 10), "the state average is offered for a US home")
        XCTAssertTrue(app.staticTexts["setup.progress"].label.hasPrefix("Step 2 of 3"))
        XCTAssertTrue(app.staticTexts["estimated"].exists)
        shoot(app, "setup-2-price")
        app.buttons["setup.price.use"].tap()

        XCTAssertTrue(app.buttons["setup.notify.skip"].waitForExistence(timeout: 10))
        XCTAssertTrue(app.staticTexts["setup.progress"].label.hasPrefix("Step 3 of 3"))
        shoot(app, "setup-3-notify")
        app.buttons["setup.notify.skip"].tap()
        XCTAssertTrue(app.buttons["setup.notify.skip"].waitForNonExistence(timeout: 10), "the sheet is gone after the last step")
    }

    func testEveryStepCanBeSkippedAndCloseLeavesTheSheetForGood() {
        let app = launch()
        XCTAssertTrue(app.buttons["setup.home.skip"].waitForExistence(timeout: 30))
        app.buttons["setup.home.skip"].tap()
        XCTAssertTrue(app.buttons["setup.price.skip"].waitForExistence(timeout: 10) || app.buttons["setup.price.own"].waitForExistence(timeout: 10))
        XCTAssertFalse(app.buttons["setup.price.use"].exists, "no home saved, so no state average to offer")
        let field = app.textFields["setup.price.field"]
        XCTAssertTrue(field.exists)
        shoot(app, "setup-2-price-own")
        app.buttons["setup.price.skip"].tap()
        XCTAssertTrue(app.buttons["setup.notify.skip"].waitForExistence(timeout: 10))
        app.buttons["setup.close"].tap()
        XCTAssertTrue(app.buttons["setup.notify.skip"].waitForNonExistence(timeout: 10))
    }
}
