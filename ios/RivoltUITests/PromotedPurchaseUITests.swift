import XCTest

/// A purchase started on the App Store product page reaches the app at launch (`-uitest-promoted-intent PRODUCT`, Debug only: the App Store cannot be
/// tapped in a simulator). It waits for the sign-in to finish, then either buys through the same flow as the Pro sheet (`-uitest-fake-purchase`) or says
/// why it did not. Every call is answered from fixtures (Rivolt/App/UITestFixtures.swift).
final class PromotedPurchaseUITests: XCTestCase {
    private func launch(product: String, alreadyPro: Bool, extra: [String] = []) -> (XCUIApplication, String) {
        let app = XCUIApplication()
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let ios = here.deletingLastPathComponent()
        let bought = NSTemporaryDirectory() + "rivolt-uitest-bought-pro-\(UUID().uuidString)"
        if alreadyPro { FileManager.default.createFile(atPath: bought, contents: Data()) }
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = [here.appendingPathComponent("Fixtures").path, ios.appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
        app.launchEnvironment["RIVOLT_UITEST_BOUGHT_PRO_FILE"] = bought
        app.launchArguments += ["-uitest-planner-gated", "-uitest-fake-purchase", "-uitest-promoted-intent", product] + extra
        app.launch()
        return (app, bought)
    }

    private func shot(_ name: String) {
        let a = XCTAttachment(screenshot: XCUIScreen.main.screenshot()); a.name = name; a.lifetime = .keepAlways; add(a)
    }

    private func checkBuys(product: String, extra: [String] = [], name: String) {
        let (app, bought) = launch(product: product, alreadyPro: false, extra: extra)
        defer { try? FileManager.default.removeItem(atPath: bought) }
        let alert = app.alerts["Rivolt Pro"]
        XCTAssertTrue(alert.waitForExistence(timeout: 30), "the answer is shown")
        XCTAssertTrue(alert.staticTexts["Thanks, Pro is on."].exists)
        XCTAssertTrue(FileManager.default.fileExists(atPath: bought), "the purchase went through the buy flow")
        shot(name)
        alert.buttons["OK"].tap()
        XCTAssertFalse(alert.exists)
    }

    func testYearlyIntentBuysAfterSignIn() { checkBuys(product: "dev.rivolt.app.pro.yearly", extra: ["-rivolt.appearance", "light", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryL"], name: "promoted-yearly-light") }
    func testMonthlyIntentBuysAfterSignInDark() { checkBuys(product: "dev.rivolt.app.pro.monthly", extra: ["-rivolt.appearance", "dark", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryL"], name: "promoted-monthly-dark") }
    func testIntentAtLargestText() {
        checkBuys(product: "dev.rivolt.app.pro.yearly", extra: ["-rivolt.appearance", "light", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryAccessibilityXXXL"], name: "promoted-ax3-light")
    }

    func testAnAccountThatAlreadyHasProIsNotChargedAgain() throws {
        let (app, bought) = launch(product: "dev.rivolt.app.pro.yearly", alreadyPro: true, extra: ["-rivolt.appearance", "dark", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryAccessibilityXXXL"])
        defer { try? FileManager.default.removeItem(atPath: bought) }
        let alert = app.alerts["Rivolt Pro"]
        XCTAssertTrue(alert.waitForExistence(timeout: 30))
        XCTAssertTrue(alert.staticTexts["You already have Pro."].exists)
        shot("promoted-already-pro-dark-ax3")
    }
}
