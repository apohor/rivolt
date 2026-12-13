import XCTest

/// Now with `/now` saying access "refused" (ios/RivoltTests/Fixtures/now_v1_refused.json, every call answered from fixtures):
/// the calm notice and its Settings button show; the ordinary Now launch shows neither.
final class AccessRefusedUITests: XCTestCase {
    private func launch(_ arguments: [String], dark: Bool = false) -> XCUIApplication {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let ios = here.deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path, ios.appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchArguments += ["-rivolt.appearance", dark ? "dark" : "light"]
        app.launchArguments += arguments
        app.launch()
        return app
    }

    private func shot(_ app: XCUIApplication, _ name: String) {
        let screenshot = app.screenshot()
        let a = XCTAttachment(screenshot: screenshot)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        try? FileManager.default.createDirectory(atPath: "/tmp/rivolt-ui-shots", withIntermediateDirectories: true)
        try? screenshot.pngRepresentation.write(to: URL(fileURLWithPath: "/tmp/rivolt-ui-shots/\(name).png"))
    }

    private func notice(_ app: XCUIApplication) -> XCUIElement { app.descendants(matching: .any)["access-refused"].firstMatch }

    func testARefusedTruckShowsTheNoticeAndTheSettingsButton() {
        let app = launch(["-uitest-now-v2", "-uitest-refused"])
        XCTAssertTrue(notice(app).waitForExistence(timeout: 30), "the notice appears once /now is read")
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "Rivian isn't giving Rivolt access to this truck right now")).firstMatch.exists)
        XCTAssertTrue(app.descendants(matching: .any)["access-refused-settings"].firstMatch.exists, "the button to Settings")
        shot(app, "access-refused-light")
    }

    func testARefusedTruckInDarkMode() {
        let app = launch(["-uitest-now-v2", "-uitest-refused"], dark: true)
        XCTAssertTrue(notice(app).waitForExistence(timeout: 30))
        shot(app, "access-refused-dark")
    }

    func testAnOrdinaryTruckShowsNoNotice() {
        let app = launch(["-uitest-now-v2"])
        XCTAssertTrue(app.descendants(matching: .any)["now-month"].firstMatch.waitForExistence(timeout: 30), "Now loaded")
        XCTAssertFalse(notice(app).exists)
    }
}
