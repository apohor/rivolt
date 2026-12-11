import SwiftUI
import UIKit
import XCTest
@testable import Rivolt

final class AppearanceChoiceTests: XCTestCase {
    func testEachChoiceMapsToItsScheme() {
        XCTAssertNil(AppearanceChoice.system.scheme)
        XCTAssertEqual(AppearanceChoice.light.scheme, .light)
        XCTAssertEqual(AppearanceChoice.dark.scheme, .dark)
    }

    func testTheDefaultIsDark() {
        XCTAssertEqual(AppearanceChoice.defaultChoice, .dark)
        XCTAssertEqual(AppearanceChoice.defaultChoice.scheme, .dark)
    }

    func testTheSavedValueRoundTripsAndAnUnknownOneIsNotAChoice() {
        for c in AppearanceChoice.allCases { XCTAssertEqual(AppearanceChoice(rawValue: c.rawValue), c) }
        XCTAssertNil(AppearanceChoice(rawValue: "sepia"))
        XCTAssertEqual(AppearanceChoice.allCases.map(\.title), ["System", "Light", "Dark"])
    }

    func testTheAutoNameIsOnlyForTheThemeSwitch() {
        XCTAssertEqual(AppearanceChoice.allCases.map { $0.title(themeSwitch: true) }, ["Auto", "Light", "Dark"])
        XCTAssertEqual(AppearanceChoice.allCases.map { $0.title(themeSwitch: false) }, ["System", "Light", "Dark"])
    }

    func testDesignPreviewKeysDecodeAndAnythingElseMeansNone() throws {
        func keys(_ json: String) throws -> [String]? { try JSON.decoder().decode(MapsConfig.self, from: Data(json.utf8)).features?.designPreview }
        XCTAssertEqual(try keys(#"{"features":{"design_preview":["theme_switch","now_v2"]}}"#), ["theme_switch", "now_v2"])
        XCTAssertEqual(try keys(#"{"features":{"design_preview":[]}}"#), [])
        XCTAssertNil(try keys(#"{"features":{}}"#), "an older server omits it")
        XCTAssertNil(try keys(#"{"features":{"design_preview":"theme_switch"}}"#), "not a list")
        XCTAssertNil(try keys(#"{"tiles":{}}"#))
    }

    func testEachChoiceMapsToItsWindowOverride() {
        XCTAssertEqual(AppearanceChoice.system.interfaceStyle, .unspecified)
        XCTAssertEqual(AppearanceChoice.light.interfaceStyle, .light)
        XCTAssertEqual(AppearanceChoice.dark.interfaceStyle, .dark)
    }

    /// The Dec 11 bug's shape: a forced appearance, then Auto. Every window must go back to .unspecified (follow the phone), not keep the
    /// forced one.
    @MainActor
    func testAutoAfterAForcedChoiceHandsTheWindowsBackToThePhone() {
        let windows = [UIWindow(frame: .zero), UIWindow(frame: .zero)]
        for forced in [AppearanceChoice.light, .dark] {
            AppearanceWindows.apply(forced, to: windows)
            XCTAssertEqual(windows.map(\.overrideUserInterfaceStyle), [forced.interfaceStyle, forced.interfaceStyle])
            AppearanceWindows.apply(.system, to: windows)
            XCTAssertEqual(windows.map(\.overrideUserInterfaceStyle), [.unspecified, .unspecified])
        }
    }
}
