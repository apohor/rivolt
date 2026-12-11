import XCTest

/// Settings and Units at accessibility text sizes (fixtures answer every call, Rivolt/App/UITestFixtures.swift): each row's name wraps whole words
/// inside the card's text inset and nothing clips ("Signed-in devices" once read "Signed- / evices"), and the Units choices are not the
/// small-text segmented controls. The row checks are proven to fail on the iPhone 17e simulator with the old `Label`; on another simulator the old
/// layout may not wrap "Signed-in devices", so a regression there is caught by the single-word and shared-left-edge checks only where a name wraps.
final class SettingsLayoutUITests: XCTestCase {
    private func launch(size: String) -> XCUIApplication {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let ios = here.deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path, ios.appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchArguments += ["-UIPreferredContentSizeCategoryName", size]
        // The app is dark until a person picks another look, so a light run says so (TEST_RUNNER_AX_APPEARANCE=light|dark).
        if let look = ProcessInfo.processInfo.environment["AX_APPEARANCE"] { app.launchArguments += ["-rivolt.appearance", look] }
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
    @discardableResult
    private func assertRowReads(_ app: XCUIApplication, _ title: String, file: StaticString = #filePath, line: UInt = #line) -> CGFloat {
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
        heights[title] = f.height
        return f.minX
    }
    private var heights: [String: CGFloat] = [:]

    /// Every row's name starts at the same left edge. (The broken layout wrapped a long name back under its icon, so its text began left of the others.)
    private func assertRows(_ app: XCUIApplication) {
        let edges = ["Signed-in devices", "Connection details", "Vehicle profile", "Home location", "Units", "Appearance", "Acknowledgements"].map { assertRowReads(app, $0) }
        XCTAssertLessThan((edges.max() ?? 0) - (edges.min() ?? 0), 2, "all rows' names share one left edge: \(edges)")
        // A single word stays on one line: a break inside it would make the frame about twice as tall as a one-line name.
        let one = heights["Units"] ?? 0
        for word in ["Appearance", "Acknowledgements"] {
            XCTAssertLessThan(heights[word] ?? 0, one * 1.5, "\(word) is one line, not broken inside the word")
        }
    }

    func testRowsWrapWholeWordsInsideTheInsetAtAX5() {
        let app = launch(size: "UICTContentSizeCategoryAccessibilityXXXL")
        assertRows(app)
        shoot(app, "settings-ax5")
    }

    func testRowsWrapWholeWordsInsideTheInsetAtAX3() {
        let app = launch(size: "UICTContentSizeCategoryAccessibilityXL")
        assertRows(app)
        shoot(app, "settings-ax3")
    }

    func testUnitsChoicesAreStackedAtAX3AX5AndSegmentedAtDefault() {
        for (size, large) in [("UICTContentSizeCategoryAccessibilityXXXL", true), ("UICTContentSizeCategoryAccessibilityXL", true), ("UICTContentSizeCategoryL", false)] {
            let app = launch(size: size)
            let units = app.staticTexts["Units"].firstMatch
            var tries = 0
            while !(units.exists && units.isHittable) && tries < 12 { app.swipeUp(); tries += 1 }
            units.tap()
            XCTAssertTrue(app.descendants(matching: .any)[large ? "units-distance-0" : "units-distance"].waitForExistence(timeout: 10))
            if large {
                XCTAssertEqual(app.segmentedControls.count, 0, "no small-text segmented controls at accessibility sizes")
                for id in ["units-distance-0", "units-distance-1", "units-temperature-0", "units-temperature-1", "units-temperature-2"] {
                    XCTAssertTrue(app.buttons[id].exists, "\(id) is a stacked choice")
                }
                let miles = app.buttons["units-distance-0"], km = app.buttons["units-distance-1"]
                XCTAssertLessThanOrEqual(miles.frame.maxY, km.frame.minY + 1, "the choices are stacked, not side by side")
                XCTAssertFalse(km.isSelected, "Miles is in force at first")
                km.tap()
                XCTAssertTrue(km.isSelected, "tapping Kilometres selects it")
                XCTAssertFalse(miles.isSelected)
            } else {
                XCTAssertEqual(app.segmentedControls.count, 2, "two segmented controls at normal sizes")
            }
            shoot(app, large ? "units-\(size.hasSuffix("XXXL") ? "ax5" : "ax3")" : "units-default")
            app.terminate()
        }
    }
}

extension SettingsLayoutUITests {
    /// Default text: the whole Settings list in screenshots (top to bottom), to compare the row layout against main's by eye.
    func testSettingsAtDefaultTextSizeScreenshots() {
        let app = launch(size: "UICTContentSizeCategoryL")
        shoot(app, "settings-default-0")
        for page in 1...6 { app.swipeUp(); shoot(app, "settings-default-\(page)") }
    }
}
