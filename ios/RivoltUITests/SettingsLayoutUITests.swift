import XCTest

/// Settings and Units at accessibility text sizes (fixtures answer every call, Rivolt/App/UITestFixtures.swift): each row's name wraps whole words
/// inside the card's text inset and nothing clips ("Signed-in devices" once read "Signed- / evices"), and the Units choices are not the
/// small-text segmented controls.
final class SettingsLayoutUITests: XCTestCase {
    private func launch(size: String) -> XCUIApplication {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let ios = here.deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path, ios.appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchArguments += ["-UIPreferredContentSizeCategoryName", size]
        app.launch()
        let button = app.buttons["settings-button"].firstMatch
        XCTAssertTrue(button.waitForExistence(timeout: 20))
        button.tap()
        XCTAssertTrue(app.navigationBars["Settings"].waitForExistence(timeout: 10))
        return app
    }

    private func shoot(_ app: XCUIApplication, _ name: String) {
        let shot = XCTAttachment(screenshot: app.screenshot())
        shot.name = name
        shot.lifetime = .keepAlways
        add(shot)
    }

    /// Scrolls the Settings list until the row's name is on screen, and checks it sits inside its row, indented, whole.
    private func assertRowReads(_ app: XCUIApplication, _ title: String, file: StaticString = #filePath, line: UInt = #line) {
        let text = app.staticTexts[title].firstMatch
        var tries = 0
        while !(text.exists && text.isHittable) && tries < 12 { app.swipeUp(); tries += 1 }
        XCTAssertTrue(text.exists, "\(title) is in the list", file: file, line: line)
        let cell = app.cells.containing(.staticText, identifier: title).firstMatch
        XCTAssertTrue(cell.exists, file: file, line: line)
        let f = text.frame, c = cell.frame
        XCTAssertGreaterThanOrEqual(f.minX, c.minX + 12, "\(title) starts inside the card's text inset: \(f) in \(c)", file: file, line: line)
        XCTAssertLessThanOrEqual(f.maxX, c.maxX, "\(title) does not run out of its row: \(f) in \(c)", file: file, line: line)
        XCTAssertGreaterThanOrEqual(f.minY, c.minY - 1, "\(title) is not clipped at the top of its row", file: file, line: line)
        XCTAssertLessThanOrEqual(f.maxY, c.maxY + 1, "\(title) is not clipped at the bottom of its row", file: file, line: line)
    }

    func testRowsWrapWholeWordsInsideTheInsetAtAX5() {
        let app = launch(size: "UICTContentSizeCategoryAccessibilityXXXL")
        for title in ["Signed-in devices", "Connection details", "Vehicle profile", "Home location", "Units"] { assertRowReads(app, title) }
        shoot(app, "settings-ax5")
    }

    func testRowsWrapWholeWordsInsideTheInsetAtAX3() {
        let app = launch(size: "UICTContentSizeCategoryAccessibilityXL")
        for title in ["Signed-in devices", "Connection details", "Vehicle profile", "Home location", "Units"] { assertRowReads(app, title) }
        shoot(app, "settings-ax3")
    }

    func testUnitsChoicesAreScaledTextAtAX5AndSegmentedAtDefault() {
        for (size, large) in [("UICTContentSizeCategoryAccessibilityXXXL", true), ("UICTContentSizeCategoryL", false)] {
            let app = launch(size: size)
            let units = app.staticTexts["Units"].firstMatch
            var tries = 0
            while !(units.exists && units.isHittable) && tries < 12 { app.swipeUp(); tries += 1 }
            units.tap()
            XCTAssertTrue(app.descendants(matching: .any)["units-distance"].waitForExistence(timeout: 10))
            if large {
                XCTAssertEqual(app.segmentedControls.count, 0, "no small-text segmented controls at accessibility sizes")
                XCTAssertTrue(app.buttons["units-distance"].exists && app.buttons["units-temperature"].exists, "the choices are menus")
            } else {
                XCTAssertEqual(app.segmentedControls.count, 2, "two segmented controls at normal sizes")
            }
            shoot(app, large ? "units-ax5" : "units-default")
            app.terminate()
        }
    }
}
