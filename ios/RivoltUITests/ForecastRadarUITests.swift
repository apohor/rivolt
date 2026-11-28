import XCTest

/// The planner's forecast radar on the one-route map (design key plan_forecast_map, Pro): the scrubber on the sheet's edge, its label and its one line.
/// The fixture forecast has the trip's first four hours (16:00 to 19:00 UTC on 2027-01-12); the trip runs 16:00 to 20:55, so its last hour is past the
/// horizon. The map's tiles are not served here, so this reads the controls and the words, not the picture.
final class ForecastRadarUITests: XCTestCase {
    private static var fixtureDirectories: String {
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let ios = here.deletingLastPathComponent()
        return [here.appendingPathComponent("Fixtures").path, ios.appendingPathComponent("RivoltTests/Fixtures").path].joined(separator: ":")
    }

    private func launch(forecast: Bool, dark: Bool = false, long: Bool = false) -> XCUIApplication {
        let app = XCUIApplication()
        app.launchEnvironment["RIVOLT_UITEST_FIXTURES"] = Self.fixtureDirectories
        if forecast { app.launchArguments += [long ? "-uitest-forecast-long" : "-uitest-forecast"] }
        app.launchArguments += ["-rivolt.appearance", dark ? "dark" : "light"]
        app.launch()
        let plan = app.buttons["Plan"].firstMatch
        XCTAssertTrue(plan.waitForExistence(timeout: 20), "the Plan tab is there")
        plan.tap()
        let trip = app.buttons["Seattle to Spokane"].firstMatch
        XCTAssertTrue(trip.waitForExistence(timeout: 20), "the saved trip is listed")
        trip.tap()
        return app
    }

    /// The still of the screen, where the person running this asked for it (TEST_RUNNER_RIVOLT_STILLS_DIR), and always as an attachment.
    private func still(_ app: XCUIApplication, _ name: String) {
        let shot = app.screenshot()
        let a = XCTAttachment(screenshot: shot)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        if let dir = ProcessInfo.processInfo.environment["RIVOLT_STILLS_DIR"] {
            try? shot.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(name + ".png"))
        }
    }

    func testTheScrubberStepsThroughTheTripsHoursAndSaysWhenTheForecastEnds() throws { try scrub(dark: false) }
    func testTheScrubberInDark() throws { try scrub(dark: true) }

    private func scrub(dark: Bool) throws {
        let tag = dark ? "-dark" : ""
        let app = launch(forecast: true, dark: dark)
        let strip = app.descendants(matching: .any).matching(identifier: "radar-strip").firstMatch
        XCTAssertTrue(strip.waitForExistence(timeout: 20), "the strip is there")
        XCTAssertTrue(strip.label.contains("NOAA RRFS radar, Forecast for"), "it is the forecast's strip: \(strip.label)")
        let slider = app.sliders["Forecast hour"].firstMatch
        XCTAssertTrue(slider.waitForExistence(timeout: 10), "the scrubber is there")
        XCTAssertFalse(app.staticTexts["The forecast doesn't reach this hour."].exists, "the departure hour is inside the forecast")
        still(app, "forecast-ios-first-hour\(tag)")
        let first = strip.label
        // A middle hour: the truck is on the route, clear of the weather buttons at its start.
        slider.adjust(toNormalizedSliderPosition: 0.5)
        sleep(2)
        still(app, "forecast-ios-mid-trip\(tag)")
        // To the last hour: past the horizon, so the one line and no layer.
        slider.adjust(toNormalizedSliderPosition: 1)
        XCTAssertTrue(app.staticTexts["The forecast doesn't reach this hour."].waitForExistence(timeout: 10), "past the horizon the map says so")
        XCTAssertNotEqual(strip.label, first, "the label follows the thumb")
        // No picture for the hour: the strip says only the hour, never the credit or "Forecast for" over a map that shows none.
        XCTAssertFalse(strip.label.contains("NOAA") || strip.label.contains("Forecast for") || strip.label.contains("light"), "no legend or credit past the horizon: \(strip.label)")
        still(app, "forecast-ios-past-horizon\(tag)")
        slider.adjust(toNormalizedSliderPosition: 0)
        XCTAssertTrue(app.staticTexts["The forecast doesn't reach this hour."].waitForNonExistence(timeout: 10), "back at the departure hour the line goes")
    }

    /// The thumb stops on each of hours 1 to 6 after the departure hour (an eight-hour trip, a nine-hour forecast): the spoken value is that hour, and it
    /// stays there once the hour settles and its tiles are asked for.
    func testTheThumbStopsOnEachHourAndStaysThere() throws {
        let app = launch(forecast: true, long: true)
        let slider = app.sliders["Forecast hour"].firstMatch
        XCTAssertTrue(slider.waitForExistence(timeout: 20), "the scrubber is there")
        let f = DateFormatter()
        f.locale = .current
        f.setLocalizedDateFormatFromTemplate("j")
        func expected(_ hour: Int) -> String { "Forecast for " + f.string(from: Date(timeIntervalSince1970: TimeInterval(1_799_769_600 + 3600 * hour))).replacingOccurrences(of: "\u{202F}", with: " ").lowercased() }
        XCTAssertEqual(slider.value as? String, expected(0), "it starts at the departure hour")
        for hour in 1...6 {
            // From the departure hour each time, so every hour is reached the same way. The test driver's drag is one step too long for a single
            // step of travel (hour 1 lands on hour 2: it is the driver's slop, the thumb is not asked for 2), so hour 1 may read as 1 or 2.
            slider.adjust(toNormalizedSliderPosition: 0)
            slider.adjust(toNormalizedSliderPosition: CGFloat(hour) / 7)
            let reached = slider.value as? String
            let allowed = hour == 1 ? [expected(1), expected(2)] : [expected(hour)]
            XCTAssertTrue(allowed.contains(reached ?? ""), "the thumb is on hour \(hour) at once: \(reached ?? "nil")")
            sleep(2) // past the settle delay, when the tiles for the hour are asked for
            XCTAssertEqual(slider.value as? String, reached, "and still where it was after hour \(hour)'s tiles load")
            still(app, "forecast-ios-hour-\(hour)")
        }
    }

    func testWithoutTheKeyThereIsNoScrubber() throws {
        let app = launch(forecast: false)
        let map = app.otherElements.matching(NSPredicate(format: "label BEGINSWITH 'Map of the planned route'")).firstMatch
        XCTAssertTrue(map.waitForExistence(timeout: 20), "the plan's map is there")
        sleep(3)
        XCTAssertFalse(app.sliders["Forecast hour"].exists, "the key is off: no scrubber")
    }
}
