import XCTest
@testable import Rivolt

private final class RoadsFake: RouteSnapSource, @unchecked Sendable {
    var shape: String?
    private(set) var routeRequests: [ValhallaRouteRequest] = []
    func valhallaTrace(_ body: ValhallaTraceRequest) async throws -> ValhallaTraceResponse { throw APIError.server(status: 500, message: "") }
    func valhallaRoute(_ body: ValhallaRouteRequest) async throws -> ValhallaRouteResponse {
        routeRequests.append(body)
        guard let shape else { throw APIError.server(status: 500, message: "") }
        return try JSON.decoder().decode(ValhallaRouteResponse.self, from: Data(#"{"trip":{"legs":[{"shape":"\#(shape)"}]}}"#.utf8))
    }
}

final class TripPlanMapTests: XCTestCase {
    // Three points: 47.6,-122.3 then 47.0,-120.0 then 47.66,-117.43, in Valhalla's precision-6 encoding.
    private let shape = "_wgxyA~drghF~zrc@_ekkC_ahg@_pz{C"

    private func route(polyline: String? = nil) throws -> TripRoute {
        let stored = polyline.map { #""route_polyline":"\#($0)","# } ?? ""
        let json = """
        {\(stored)"DestinationReached":true,"Waypoints":[
        {"WaypointType":"origin","Latitude":47.6,"Longitude":-122.3},
        {"WaypointType":"charger","Name":"Sample Fast Charge","Latitude":47.0,"Longitude":-120.0,"ChargeDurationSec":1500,"ArrivalSoC":31,"DepartureSoC":72},
        {"WaypointType":"destination","Latitude":47.66,"Longitude":-117.43}]}
        """
        return try JSON.decoder().decode(TripRoute.self, from: Data(json.utf8))
    }

    func testAStopsPinSaysWhatToChargeToAndForHowLong() throws {
        let stop = try XCTUnwrap(try route().chargingStops.first)
        XCTAssertEqual(PlanRouteLogic.stopLabel(stop), "to 72% · 25 min")
        XCTAssertEqual(PlanRouteLogic.stopLabel(TripWaypoint.bare), "")
    }

    func testTheRoadRouteHoldsTheStartAndEndAndPassesThroughChargers() async throws {
        let roads = RoadsFake()
        roads.shape = shape
        let r = try route()
        let line = await PlanRouteLogic.line(route: r, source: roads)
        XCTAssertEqual(line.count, 3)
        XCTAssertEqual(line.first?.lat ?? 0, 47.6, accuracy: 1e-5)
        XCTAssertEqual(roads.routeRequests.first?.locations.map(\.type), ["break", "through", "break"])
    }

    func testAStoredShapeIsDrawnWithoutAskingTheRoads() async throws {
        let roads = RoadsFake()
        let line = await PlanRouteLogic.line(route: try route(polyline: shape), source: roads)
        XCTAssertEqual(line.count, 3)
        XCTAssertTrue(roads.routeRequests.isEmpty)
    }

    func testWhenTheRoadsFailTheLineIsStraightLegsBetweenThePlaces() async throws {
        let line = await PlanRouteLogic.line(route: try route(), source: RoadsFake())
        XCTAssertEqual(line.map(\.lat), [47.6, 47.0, 47.66])
    }

    func testTheDrawingHasALinePinsAtTheEndsAndOneLabelledPinPerStop() throws {
        let r = try route()
        let d = try XCTUnwrap(PlanRouteLogic.drawing(route: r, line: PlanRouteLogic.places(r)))
        XCTAssertEqual(d.start?.lat, 47.6)
        XCTAssertEqual(d.end?.lon, -117.43)
        XCTAssertEqual(d.stops.map(\.label), ["to 72% · 25 min"])
        XCTAssertFalse(d.hasSpeed)
        XCTAssertNil(PlanRouteLogic.drawing(route: r, line: []), "nothing to draw without a line")
    }
}

extension TripPlanMapTests {
    func testTwoDaysAreOneDrawingWithAPinForTheNight() throws {
        let trip = try Fixture.decode(TripMultiday.self, "trip_plan_multiday")
        let lines = trip.days.map { _ in [RouteSnap.Coord(lat: 45.5, lon: -122.6), RouteSnap.Coord(lat: 45.9, lon: -121.0)] }
        let d = try XCTUnwrap(PlanRouteLogic.drawing(days: trip.days, lines: lines))
        XCTAssertEqual(d.pieces.count, trip.days.count)
        let nights = d.stops.filter { $0.label.hasPrefix("Night") }
        XCTAssertEqual(nights.count, trip.days.filter { $0.overnight != nil }.count)
        XCTAssertNil(PlanRouteLogic.drawing(days: trip.days, lines: []), "nothing to draw without a line")
    }

    func testALayerPinOnATwoDayTripComesAfterTheDaysPinsAndKeepsItsKind() throws {
        let trip = try Fixture.decode(TripMultiday.self, "trip_plan_multiday")
        let lines = trip.days.map { _ in [RouteSnap.Coord(lat: 45.5, lon: -122.6), RouteSnap.Coord(lat: 45.9, lon: -121.0)] }
        let d = try XCTUnwrap(PlanRouteLogic.drawing(days: trip.days, lines: lines))
        XCTAssertEqual(PlanRouteLogic.pinCount(days: trip.days), d.stops.count, "the model numbers the layer pins after the pins the map draws")
        let pins = [AlongCharger(lat: 45.6, lon: -122.0, kind: "dcfc"), AlongCharger(lat: 45.7, lon: -121.5, kind: "hotel"),
                    AlongCharger(lat: 45.8, lon: -121.2, kind: "camp"), AlongCharger(lat: 45.8, lon: -121.1, kind: "l2")]
        XCTAssertEqual(PlanRouteLogic.alongStops(pins).map(\.kind), [0, 1, 2, 3])
    }

    func testTheTwoDayMapHoldsTheLayerPinsOfEveryKindForTheWholeTripAndForOneDay() throws {
        let trip = try Fixture.decode(TripMultiday.self, "trip_plan_multiday")
        let lines = [[RouteSnap.Coord(lat: 45.5, lon: -122.6), RouteSnap.Coord(lat: 45.9, lon: -121.0)],
                     [RouteSnap.Coord(lat: 45.9, lon: -121.0), RouteSnap.Coord(lat: 46.4, lon: -119.5)]]
        let base = try XCTUnwrap(PlanRouteLogic.drawing(days: trip.days, lines: lines))
        let pins = [AlongCharger(lat: 45.6, lon: -122.0, kind: "dcfc"), AlongCharger(lat: 45.7, lon: -121.5, kind: "hotel"),
                    AlongCharger(lat: 46.0, lon: -120.8, kind: "camp"), AlongCharger(lat: 46.2, lon: -120.0, kind: "l2", preferred: true)]
        for day in [nil, 1, 2] as [Int?] {
            let d = PlanRouteLogic.daysShown(base, focus: nil, along: pins, lines: lines, day: day)
            XCTAssertEqual(d.along.map(\.kind), [0, 1, 2, 3], "day \(day.map(String.init) ?? "whole trip"): a pin of each kind")
            XCTAssertEqual(d.along.map(\.emphasis), [false, false, false, true])
            XCTAssertEqual(d.stops.count, base.stops.count, "the days' own pins stay")
        }
        XCTAssertEqual(PlanRouteLogic.daysShown(base, focus: nil, along: pins, lines: lines, day: 1).fitTo, lines[0])
        XCTAssertNil(PlanRouteLogic.daysShown(base, focus: nil, along: pins, lines: lines, day: nil).fitTo)
        XCTAssertEqual(PlanRouteLogic.layerLine(lines: lines, day: nil), lines.flatMap { $0 }, "the whole trip is searched along both days")
        XCTAssertEqual(PlanRouteLogic.layerLine(lines: lines, day: 2), lines[1], "one day, that day's line")
        XCTAssertEqual(PlanRouteLogic.layerLine(lines: lines, day: 9), lines.flatMap { $0 }, "a day that is not there falls back to the whole trip")
    }

    func testTheMapSaysHowManyPlacesAreDrawnAlongTheRoute() {
        XCTAssertEqual(PlanRouteLogic.alongPinsSpoken(0), "")
        XCTAssertEqual(PlanRouteLogic.alongPinsSpoken(1), "1 place along the route")
        XCTAssertEqual(PlanRouteLogic.alongPinsSpoken(557), "557 places along the route")
    }

    func testTheNightPinNamesTheStayOrJustSaysNight() {
        XCTAssertEqual(PlanRouteLogic.nightLabel(nil, place: nil), "Night")
        let o = try! JSON.decoder().decode(TripMultiday.Overnight.self, from: Data(#"{"name":"Sample Inn"}"#.utf8))
        XCTAssertEqual(PlanRouteLogic.nightLabel(o, place: nil), "Night: Sample Inn")
    }
}

extension TripPlanMapTests {
    /// The plan as Rivian sends it: upper-case waypoint types, "DC_CHARGE_STATION" for a charging stop, an "OTHER" via. (Synthetic
    /// values; the structure is the web's `isChargingWaypoint` input.)
    private func rivianPlan() throws -> TripPlan { try Fixture.decode(TripPlan.self, "trip_plan_rivian_shape") }

    func testARealPlansChargersAreFoundWhateverTheCaseOrTheStationWord() throws {
        let route = try XCTUnwrap(try rivianPlan().best)
        XCTAssertEqual(route.chargingStops.map(\.name), ["Sample Fast Charge A", "Sample Fast Charge B", "Sample Fast Charge C"],
                       "ORIGIN, DESTINATION and OTHER are not stops; DC_CHARGE_STATION is")
        XCTAssertEqual(TripPlanLogic.stopsTitle(route), "3 charging stops")
    }

    func testARealPlansMapHasAPinPerStopAndTheListHasTheSameStops() throws {
        let route = try XCTUnwrap(try rivianPlan().best)
        let drawing = try XCTUnwrap(PlanRouteLogic.drawing(route: route, line: PlanRouteLogic.places(route)))
        XCTAssertEqual(drawing.stops.count, route.chargingStops.count)
        XCTAssertEqual(drawing.stops.map(\.label), ["to 78% · 40 min", "to 81% · 46 min", "to 75% · 52 min"])
    }

    func testAPlanThatChargesNeverSaysNoChargingIsNeeded() throws {
        var route = try XCTUnwrap(try rivianPlan().best)
        route.waypoints = route.waypoints.filter { !$0.isCharger }
        XCTAssertTrue(route.chargingStops.isEmpty)
        XCTAssertEqual(TripPlanLogic.stopsTitle(route), "Charging")
        XCTAssertEqual(TripPlanLogic.noStopsLine(route), "This plan charges for about 2 h 18 min, but its stops aren't listed here. Open it on the web to see them.")
        route.totalChargingDurationSec = 0
        XCTAssertEqual(TripPlanLogic.stopsTitle(route), "No charging stop needed")
    }

    func testTheSleepSearchRunsAlongTheRoadLineWhenThereIsOne() throws {
        let route = try XCTUnwrap(try rivianPlan().best)
        let road = (0..<5000).map { RouteSnap.Coord(lat: 45.5 - Double($0) * 0.001, lon: -122.6) }
        let along = TripPlanLogic.overnightRequest(route, roadLine: road)
        XCTAssertEqual(along.path.count, 600, "thinned")
        XCTAssertEqual(along.path.first, [45.5, -122.6])
        XCTAssertEqual(along.path.last?.first ?? 0, 45.5 - 4999 * 0.001, accuracy: 1e-9, "both ends kept")
        XCTAssertEqual(TripPlanLogic.overnightRequest(route).path.count, route.waypoints.count, "no road line: the plan's waypoints, as the web does")
    }
}

extension TripPlanMapTests {
    func testEachStopsLegIsTheDistanceSinceTheLastStopAndTheLastLegRunsToTheDestination() throws {
        let route = try XCTUnwrap(try Fixture.decode(TripPlan.self, "trip_plan_rivian_shape").best)
        let legs = TripPlanLogic.legs(route)
        XCTAssertEqual(legs.stops, [290_000, 400_000, 310_000], "290 000, then 690 000 and 1 000 000 m from the start; the OTHER via is not a stop")
        XCTAssertEqual(legs.last, 530_000)
        XCTAssertEqual(TripPlanLogic.legLine(legs.stops[0], first: true, metric: false), "180 mi from the start")
        XCTAssertEqual(TripPlanLogic.legLine(legs.stops[1], first: false, metric: false), "250 mi from the last stop")
        XCTAssertNil(TripPlanLogic.legLine(nil, first: false, metric: false))
    }

    func testAStopsPriceIsAnEstimateOrSaysThePriceIsAtTheCharger() throws {
        let plan = try Fixture.decode(TripPlan.self, "trip_plan")
        let cost = plan.costs?.first
        XCTAssertEqual(TripPlanLogic.stopCostLine(cost, index: 0), "About $11.50 to $14.00 (estimate)")
        XCTAssertNil(TripPlanLogic.stopCostLine(cost, index: 3), "no such stop")
        XCTAssertNil(TripPlanLogic.stopCostLine(nil, index: 0))
        var unpriced = try XCTUnwrap(cost)
        unpriced.breakdown = [.init(networkName: nil, chargerName: "x", energyKwh: 40, costLow: nil, costHigh: nil)]
        XCTAssertEqual(TripPlanLogic.stopCostLine(unpriced, index: 0), "Price shown at the charger.")
    }

    func testEachDaysPinsStartWhereTheDaysBeforeEndedSoARowAndAPinMeetOnOneNumber() throws {
        let trip = try Fixture.decode(TripMultiday.self, "trip_plan_multiday")
        let offsets = PlanRouteLogic.pinOffsets(trip.days)
        XCTAssertEqual(offsets.count, trip.days.count)
        XCTAssertEqual(offsets[0], 0)
        let first = PlanRouteLogic.dayPins(trip.days[0])
        XCTAssertEqual(offsets[1], first.stops.count + (first.night ? 1 : 0), "stops then the night")
        let lines = trip.days.map { _ in [RouteSnap.Coord(lat: 45.5, lon: -122.6), RouteSnap.Coord(lat: 45.9, lon: -121.0)] }
        let drawing = try XCTUnwrap(PlanRouteLogic.drawing(days: trip.days, lines: lines))
        let total = trip.days.map { PlanRouteLogic.dayPins($0) }.reduce(0) { $0 + $1.stops.count + ($1.night ? 1 : 0) }
        XCTAssertEqual(drawing.stops.count, total, "the drawing numbers its pins the way the rows do")
        XCTAssertTrue(drawing.stops[first.stops.count].label.hasPrefix("Night"), "the night follows the day's stops")
    }

    func testPickingAStopOnlyMovesTheRingNotTheDrawing() throws {
        let route = try XCTUnwrap(try Fixture.decode(TripPlan.self, "trip_plan_rivian_shape").best)
        var d = try XCTUnwrap(PlanRouteLogic.drawing(route: route, line: PlanRouteLogic.places(route)))
        XCTAssertNil(d.focus)
        var picked = d
        picked.focus = 1
        XCTAssertNotEqual(d, picked)
        d.focus = 1
        XCTAssertEqual(d, picked)
    }
}

private final class AlongFake: ChargersAlongSource, @unchecked Sendable {
    var answer = ChargersAlong()
    var failure: Error?
    private(set) var requests: [ChargersAlongRequest] = []
    func chargersAlong(_ body: ChargersAlongRequest) async throws -> ChargersAlong {
        requests.append(body)
        if let failure { throw failure }
        return answer
    }
}

extension TripPlanMapTests {
    /// A model showing the real-shaped plan, as a reopened saved trip does.
    @MainActor
    private func plannedModel() throws -> TripPlanModel {
        let m = TripPlanModel()
        let from = PlaceMatch(name: "Example Origin", latitude: 45.52, longitude: -122.68, admin1: nil, country: nil)
        let to = PlaceMatch(name: "Example Destination", latitude: 38.58, longitude: -121.49, admin1: nil, country: nil)
        m.open(SavedTripLogic.Restored(origin: from, destination: to, plan: try Fixture.decode(TripPlan.self, "trip_plan_rivian_shape"), multiday: nil, stay: nil))
        return m
    }

    private func charger(_ name: String, _ kw: Double) -> AlongCharger { AlongCharger(lat: 44.0, lon: -121.0, name: name, isDCFC: true, maxPowerKW: kw, evNetwork: "Example Network") }

    func testTheChargersAlongRequestFollowsTheRoadAndAsksForFastOnes() throws {
        let route = try XCTUnwrap(try Fixture.decode(TripPlan.self, "trip_plan_rivian_shape").best)
        let road = (0..<5000).map { RouteSnap.Coord(lat: 45.5 - Double($0) * 0.001, lon: -122.6) }
        let req = TripPlanLogic.alongRequest(route, roadLine: road)
        XCTAssertEqual(req.path.count, 1500)
        XCTAssertEqual(req.filter, "dcfc")
        XCTAssertEqual(req.minPowerKw, 100)
        XCTAssertEqual(TripPlanLogic.alongRequest(route, roadLine: []).path.count, route.waypoints.count, "no road line: the plan's waypoints")
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        XCTAssertTrue(String(decoding: try encoder.encode(req), as: UTF8.self).contains(#""min_power_kw":100"#))
    }

    func testAChargerPickedOnTheMapIsDescribed() {
        XCTAssertEqual(TripPlanLogic.alongLine(charger("Sample Fast Charge", 250)), "Sample Fast Charge · Fast · station up to 250 kW · Example Network")
        XCTAssertTrue(TripPlanLogic.alongCount(12).hasPrefix("12 fast chargers of 100 kW or more near the route."))
        XCTAssertTrue(TripPlanLogic.alongCount(1).hasPrefix("1 fast charger of"))
        XCTAssertEqual(TripPlanLogic.alongCount(0), "No fast chargers of 100 kW or more are listed near this route.")
    }

    func testTheAnswerDecodesFromTheServersOwnKeys() throws {
        let json = #"{"chargers":[{"lat":44.0,"lon":-121.0,"name":"Sample","isDCFC":true,"isL2":false,"maxPowerKW":250,"evNetwork":"Example Network","entityID":"e1"}],"count":1}"#
        let a = try JSON.decoder().decode(ChargersAlong.self, from: Data(json.utf8))
        XCTAssertEqual(a.chargers.first?.maxPowerKW, 250)
        XCTAssertEqual(a.chargers.first?.isDCFC, true)
    }

    @MainActor
    func testAskingForChargersAlongShowsThemAndTurningOffClearsThem() async throws {
        let m = try plannedModel()
        let src = AlongFake()
        src.answer = ChargersAlong(chargers: [charger("A", 250), charger("B", 150)])
        await m.toggleAlong(on: true, source: src)
        XCTAssertEqual(m.chargers.count, 2)
        XCTAssertEqual(src.requests.count, 1)
        // Past the three stop pins, the chargers are numbered 3, 4.
        m.focusedStop = 4
        XCTAssertEqual(m.pickedCharger?.name, "B")
        m.focusedStop = 1
        XCTAssertNil(m.pickedCharger, "a stop is not a charger")
        m.focusedStop = 4
        await m.toggleAlong(on: false, source: src)
        XCTAssertTrue(m.chargers.isEmpty)
        XCTAssertNil(m.focusedStop, "the picked charger is gone with them")
    }

    @MainActor
    func testNoListingHidesTheControlAndAFailureIsSaid() async throws {
        let m = try plannedModel()
        let src = AlongFake()
        src.failure = APIError.server(status: 404, message: "chargers archive disabled")
        await m.toggleAlong(on: true, source: src)
        XCTAssertEqual(m.along, .unavailable)
        let m2 = try plannedModel()
        src.failure = APIError.server(status: 500, message: "boom")
        await m2.toggleAlong(on: true, source: src)
        XCTAssertEqual(m2.along, .failed("The planner isn't answering right now. Try again in a minute."))
    }
}

private extension TripWaypoint {
    static var bare: TripWaypoint { try! JSON.decoder().decode(TripWaypoint.self, from: Data("{}".utf8)) }
}

extension TripPlanMapTests {
    private func weatherDays(day2: Bool = true) throws -> [TripMultiday.Day] {
        var days = try Fixture.decode(TripMultiday.self, "trip_plan_multiday").days
        let json = #"{"profile_multiplier":1,"legs":[{"multiplier":1.14,"temp_c":3,"air_temp_c":5,"headwind_kph":40,"precip_mm":2,"climb_m":579,"descent_m":100},{"multiplier":1.0,"temp_c":10}]}"#
        let adj = try JSON.decoder().decode(TripWeatherAdjustment.self, from: Data(json.utf8))
        days[0].weatherAdjustment = adj
        if day2 { days[1].weatherAdjustment = adj }
        return days
    }

    func testTheTwoDayMapLabelsEachDaysLegsOnThatDaysLineAndOnlyWhileWeatherIsOn() throws {
        let days = try weatherDays()
        let lines = [[RouteSnap.Coord(lat: 45.5, lon: -122.6), RouteSnap.Coord(lat: 45.9, lon: -121.0)],
                     [RouteSnap.Coord(lat: 45.9, lon: -121.0), RouteSnap.Coord(lat: 46.4, lon: -119.5)]]
        let base = try XCTUnwrap(PlanRouteLogic.drawing(days: days, lines: lines))
        let on = PlanRouteLogic.daysShown(base, focus: nil, along: [], lines: lines, day: nil, days: days, weatherOn: true)
        XCTAssertEqual(on.legTags.count, 4, "two legs on each of two days")
        XCTAssertEqual(on.legTags.map(\.title), ["Example Origin to Example Fast Charge", "Example Fast Charge to Example Destination",
                                                 "Example Origin to Example Fast Charge", "Example Fast Charge to Example Destination"])
        let off = PlanRouteLogic.daysShown(base, focus: nil, along: [], lines: lines, day: nil, days: days, weatherOn: false)
        XCTAssertTrue(off.legTags.isEmpty, "the Weather button off: no labels")
        XCTAssertTrue(PlanRouteLogic.hasWeather(plan: nil, night: .planned(try Fixture.decode(TripMultiday.self, "trip_plan_multiday").with(days: days))))
    }

    func testALegsDetailIsTheWebsLinesInItsOrder() throws {
        let days = try weatherDays(day2: false)
        let route = try XCTUnwrap(days[0].plan.best)
        let w = try XCTUnwrap(PlanRouteLogic.Weather(day: days[0], celsius: false, metric: false))
        let tag = try XCTUnwrap(PlanRouteLogic.legTags(route: route, weather: w, line: []).first)
        XCTAssertEqual(tag.lines, ["41 °F · 25 mph headwind · rain", "Feels like 37 °F", "Weather: +14% (estimate)",
                                   "Climb +1,900 ft · descent −328 ft", LegWeather.terrainCredit])
        let plain = try XCTUnwrap(PlanRouteLogic.legTags(route: route, weather: w, line: []).last)
        XCTAssertEqual(plain.lines, ["50 °F"], "no feels-like, no estimate under 1 %, no climb: no credit")
    }

    func testADayWithoutWeatherHasNoLabelsAndTheOthersKeepTheirs() throws {
        let days = try weatherDays(day2: false)
        let lines = days.map { _ in [RouteSnap.Coord(lat: 45.5, lon: -122.6), RouteSnap.Coord(lat: 45.9, lon: -121.0)] }
        XCTAssertEqual(PlanRouteLogic.legTags(days: days, lines: lines).count, 2)
        XCTAssertTrue(PlanRouteLogic.legTags(days: days, lines: []).isEmpty, "no line yet: nowhere to put them")
    }

    func testADaysWeatherIsReadBesideItsPlanWhereTheServerPutsItAndInsideForOlderTrips() throws {
        var data = try JSONSerialization.jsonObject(with: Fixture.data("trip_plan_multiday")) as! [String: Any]
        var days = data["days"] as! [[String: Any]]
        days[0]["weather_adjustment"] = ["legs": [["multiplier": 1.1, "temp_c": 3]]]
        data["days"] = days
        let trip = try JSON.decoder().decode(TripMultiday.self, from: JSONSerialization.data(withJSONObject: data))
        XCTAssertEqual(PlanRouteLogic.Weather(day: trip.days[0])?.legs.count, 1, "the server's shape: beside the plan")
        XCTAssertNil(PlanRouteLogic.Weather(day: trip.days[1]))
        XCTAssertTrue(PlanRouteLogic.hasWeather(plan: nil, night: .planned(trip)))
        var older = try weatherDays(day2: false)
        older[0].plan.weatherAdjustment = older[0].weatherAdjustment
        older[0].weatherAdjustment = nil
        XCTAssertNotNil(PlanRouteLogic.Weather(day: older[0]), "a trip saved with the weather in the plan keeps its labels")
    }
}

private extension TripMultiday {
    func with(days: [Day]) -> TripMultiday { var t = self; t.days = days; return t }
}

extension TripPlanMapTests {
    /// A polyline at precision 6 (the test's own encoder: the app only reads them).
    private func polyline6(_ points: [RouteSnap.Coord]) -> String {
        var out = "", lastLat = 0, lastLon = 0
        func put(_ v: Int) {
            var n = v < 0 ? ~(v << 1) : v << 1
            while n >= 0x20 { out.append(Character(UnicodeScalar(UInt8((0x20 | (n & 0x1f)) + 63)))); n >>= 5 }
            out.append(Character(UnicodeScalar(UInt8(n + 63))))
        }
        for p in points {
            let la = Int((p.lat * 1e6).rounded()), lo = Int((p.lon * 1e6).rounded())
            put(la - lastLat); put(lo - lastLon)
            lastLat = la; lastLon = lo
        }
        return out
    }

    func testTwoLegsOfRoadsJoinWithTheSharedPointOnceAndNoLegsIsNoLine() throws {
        let a = polyline6([RouteSnap.Coord(lat: 0, lon: 0), RouteSnap.Coord(lat: 0.1, lon: 0.1)])
        let b = polyline6([RouteSnap.Coord(lat: 0.1, lon: 0.1), RouteSnap.Coord(lat: 0.2, lon: 0.2)])
        let body = try JSONSerialization.data(withJSONObject: ["trip": ["legs": [["shape": a], ["shape": b]]]])
        let line = try XCTUnwrap(PlanRouteLogic.roadLine(try JSONDecoder().decode(ValhallaRouteResponse.self, from: body)))
        XCTAssertEqual(line.count, 3, "the point the legs share is there once")
        XCTAssertEqual(line[2].lat, 0.2, accuracy: 1e-6)
        XCTAssertNil(PlanRouteLogic.roadLine(try JSONDecoder().decode(ValhallaRouteResponse.self, from: Data(#"{"trip":{"legs":[]}}"#.utf8))))
    }

    /// The UI tests' road line (ios/RivoltUITests/Fixtures/valhalla_route.json, Valhalla's answer, not the server's) reads at Valhalla's precision: from the
    /// trip's start, through the point only the roads reach, to its end (a precision slip would put it ten times off).
    func testTheUITestRoadLineIsPolyline6ThroughTheRoadOnlyPoint() throws {
        let file = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("RivoltUITests/Fixtures/valhalla_route.json")
        let line = try XCTUnwrap(PlanRouteLogic.roadLine(try JSONDecoder().decode(ValhallaRouteResponse.self, from: Data(contentsOf: file))))
        XCTAssertEqual(line.count, 4)
        XCTAssertEqual(line[0].lat, 47.6205, accuracy: 1e-6); XCTAssertEqual(line[0].lon, -122.3493, accuracy: 1e-6)
        XCTAssertEqual(line[1].lat, FixtureURLProtocol.roadOnlyPoint.lat, accuracy: 1e-6); XCTAssertEqual(line[1].lon, FixtureURLProtocol.roadOnlyPoint.lon, accuracy: 1e-6)
        XCTAssertEqual(line[3].lat, 47.6588, accuracy: 1e-6); XCTAssertEqual(line[3].lon, -117.426, accuracy: 1e-6)
    }

    func testBothMapsLayTheSameThingsOverTheDrawing() {
        let line = [RouteSnap.Coord(lat: 45.5, lon: -122.6), RouteSnap.Coord(lat: 45.9, lon: -121.0)]
        let base = RouteSnap.Drawing(pieces: [RouteSnap.Piece(coords: line, speed: nil)], routedGaps: [], gaps: [], start: line.first, end: line.last, hasSpeed: false)
        let tag = RouteSnap.Drawing.LegTag(coord: line[0], text: "41°")
        let d = PlanRouteLogic.overlaid(base, focus: 2, along: [AlongCharger(lat: 45.6, lon: -122.0, kind: "hotel")], legTags: [tag])
        XCTAssertEqual(d.focus, 2)
        XCTAssertEqual(d.along.map(\.kind), [1])
        XCTAssertEqual(d.legTags, [tag])
        XCTAssertEqual(d.pieces, base.pieces, "the line itself is not touched")
    }

    /// #2582: a pin's label ("Night: <hotel>") is hung from the pin's side when its text would pass the map's edge.
    func testStopLabelAnchorKeepsTheTextInsideTheMap() {
        let a: (CGFloat, CGFloat, Int) -> String = { RouteMapView.Coordinator.stopLabelAnchor(x: $0, width: $1, chars: $2) }
        XCTAssertEqual(a(200, 393, 22), "bottom")
        XCTAssertEqual(a(360, 393, 22), "bottom-right")
        XCTAssertEqual(a(20, 393, 22), "bottom-left")
        XCTAssertEqual(a(200, 393, 4), "bottom")
        // A long label wraps at 10 ems (110 pt), so it is 110 pt wide: at 50 pt from either edge it still passes it.
        XCTAssertEqual(a(50, 393, 30), "bottom-left")
        XCTAssertEqual(a(393 - 50, 393, 30), "bottom-right")
        XCTAssertEqual(a(50, 393, 17), "bottom-left")
        XCTAssertEqual(a(200, 393, 30), "bottom")
    }

    /// The QA shot (two-day whole trip): Day 1's night label sat under the chargers status line. The overlays are obstacles: the label goes below its pin.
    func testStopLabelGoesBelowThePinWhenTheRoomAboveIsUnderAnOverlay() {
        let place: (CGFloat, CGFloat, CGFloat, Int, [CGRect]) -> (anchor: String, below: Bool) = { RouteMapView.Coordinator.stopLabelPlace(x: $0, y: $1, width: $2, chars: $3, obstacles: $4) }
        for width in [375.0, 393.0] {   // 17e and 17
            let w = CGFloat(width)
            // The chips row and the status line over the map's top, as measured (padded), the Weather toggle and the Radar button under them.
            let chips = CGRect(x: 8, y: 56, width: w - 16, height: 80)
            let radar = CGRect(x: 8, y: 144, width: 56, height: 56)
            let night = place(w - 70, 142, w, 26, [chips, radar])
            XCTAssertTrue(night.below, "the label under the pill goes below its pin")
            XCTAssertEqual(night.anchor, "top")
            // Clear of every overlay: above the pin, as before.
            XCTAssertEqual(place(w / 2, 400, w, 12, [chips, radar]).anchor, "bottom")
            XCTAssertFalse(place(w / 2, 400, w, 12, [chips, radar]).below)
            // The room below under an overlay too: it stays above (it was drawn there already).
            let both = place(100, 190, w, 12, [CGRect(x: 0, y: 150, width: w, height: 30), CGRect(x: 0, y: 190, width: w, height: 40)])
            XCTAssertFalse(both.below)
        }
        // Edge anchoring still applies below the pin.
        XCTAssertEqual(place(20, 134, 393, 22, [CGRect(x: 0, y: 90, width: 393, height: 40)]).anchor, "top-left")
    }
}
