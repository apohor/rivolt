import XCTest

/// A new account's first minutes in the app (owner, Dec 11, for 1.5.22): the Terms are accepted in the app, with no trip to the browser, and the
/// next screen is the guided connect step with the reassurance and the demo truck. Every call is answered from fixtures (Rivolt/App/UITestFixtures.swift,
/// RIVOLT_UITEST_TERMS and RIVOLT_UITEST_NO_TRUCK=unlinked).
final class TermsAndConnectUITests: XCTestCase {
    private func launch(terms: String?, noTruck: String = "unlinked") -> XCUIApplication {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path,
                                                          here.deletingLastPathComponent().appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchEnvironment["RIVOLT_UITEST_NO_TRUCK"] = noTruck
        if let terms { app.launchEnvironment["RIVOLT_UITEST_TERMS"] = terms }
        app.launch()
        return app
    }

    private func text(_ s: String, in app: XCUIApplication) -> XCUIElement { app.staticTexts[s].firstMatch }

    func testANewAccountAcceptsInTheAppAndLandsOnTheGuidedConnectStep() {
        let app = launch(terms: "new")
        XCTAssertTrue(text("One more step", in: app).waitForExistence(timeout: 20))
        XCTAssertFalse(app.links["Open Rivolt on the web"].exists, "no trip to the browser to accept")
        let cont = app.buttons["terms.continue"]
        XCTAssertTrue(cont.exists)
        XCTAssertFalse(cont.isEnabled, "Continue waits for the box")
        app.switches["terms.agree"].firstMatch.tap()
        XCTAssertTrue(cont.isEnabled)
        cont.tap()
        XCTAssertTrue(text("Connect your Rivian", in: app).waitForExistence(timeout: 20))
        XCTAssertTrue(app.otherElements["connect.reassurance"].exists || text("Read-only.", in: app).exists)
        XCTAssertTrue(app.links["connect.open"].exists || app.buttons["connect.open"].exists, "the existing Rivian sign-in is one tap away")
        XCTAssertTrue(app.buttons["Try the demo truck first"].exists)
    }

    func testAnAccountOwingNewerTermsSeesTheUpdatedWords() {
        let app = launch(terms: "updated")
        XCTAssertTrue(text("We updated our terms", in: app).waitForExistence(timeout: 20))
        XCTAssertTrue(text("Terms updated 2026-10-23", in: app).exists)
        XCTAssertTrue(app.buttons["terms.read.terms"].exists)
        XCTAssertTrue(app.buttons["terms.read.privacy"].exists)
    }

    func testTheDemoTruckFirstOpensTheDemo() {
        let app = launch(terms: nil)
        let demo = app.buttons["Try the demo truck first"]
        XCTAssertTrue(demo.waitForExistence(timeout: 20))
        demo.tap()
        let pill = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "Demo.")).firstMatch
        XCTAssertTrue(pill.waitForExistence(timeout: 20), "the demo's DEMO pill shows")
        XCTAssertFalse(text("Connect your Rivian", in: app).exists, "the demo replaced the connect step")
    }
}
