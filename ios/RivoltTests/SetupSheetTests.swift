import XCTest
@testable import Rivolt

private final class FakeSetup: SetupSource, @unchecked Sendable {
    var home = HomeLocation()
    var rates = ChargingRates(homePricePerKwh: 0, homeCurrency: "USD")
    var position = TruckPosition(latitude: 45.52, longitude: -122.68)
    var place: HomePlace? = HomePlace(name: "Main St", countryCode: "US", admin1: "Oregon")
    var price: StatePrice? = StatePrice(state: "OR", name: "Oregon", pricePerKwh: 0.1325, currency: "USD",
                                         source: .init(name: "EIA", url: "https://www.eia.gov/", period: "2026 Jan-Aug", released: "2026-11-24"))
    var failWrites: Error?
    private(set) var homePuts: [HomeLocationBody] = []
    private(set) var ratePatches: [ChargingRatesPatch] = []
    private(set) var placeAsks = 0

    func homeLocation() async throws -> HomeLocation { home }
    func setHomeLocation(_ body: HomeLocationBody) async throws -> HomeLocation {
        homePuts.append(body)
        if let failWrites { throw failWrites }
        home = HomeLocation(set: true, latitude: body.latitude ?? 0, longitude: body.longitude ?? 0, label: body.label, address: body.address, source: body.source)
        return home
    }
    func truckPosition(id: String) async throws -> TruckPosition { position }
    func homePlace(latitude: Double, longitude: Double) async throws -> HomePlace {
        placeAsks += 1
        guard let place else { throw APIError.server(status: 404, message: "x") }
        return place
    }
    func statePrice(country: String, state: String) async throws -> StatePrice {
        guard let price else { throw APIError.server(status: 404, message: "x") }
        return price
    }
    func chargingRates() async throws -> ChargingRates { rates }
    func setChargingRates(_ patch: ChargingRatesPatch) async throws -> ChargingRates {
        ratePatches.append(patch)
        if let failWrites { throw failWrites }
        rates = ChargingRates(homePricePerKwh: patch.homePricePerKwh ?? 0, homeCurrency: "USD", homePriceSource: patch.homePriceSource ?? "user")
        return rates
    }
}

@MainActor
final class SetupSheetTests: XCTestCase {
    private func defaults() -> UserDefaults {
        let d = UserDefaults(suiteName: "setup-sheet-tests")!
        d.removePersistentDomain(forName: "setup-sheet-tests")
        return d
    }

    func testAnAccountWithHomeAndRateSetNeverSeesTheSheet() async {
        let src = FakeSetup()
        src.home = HomeLocation(set: true, latitude: 1, longitude: 2)
        src.rates = ChargingRates(homePricePerKwh: 0.15, homeCurrency: "USD")
        let m = SetupModel(defaults: defaults())
        await m.start(source: src, vehicleID: "v")
        XCTAssertEqual(m.needed, false)
        XCTAssertEqual(src.placeAsks, 0, "nothing is looked up for an account with nothing to set")
    }

    func testAMissingHomeOrRateNeedsIt() {
        XCTAssertTrue(SetupLogic.needed(home: HomeLocation(set: false), rates: ChargingRates(homePricePerKwh: 0.15, homeCurrency: "USD")))
        XCTAssertTrue(SetupLogic.needed(home: HomeLocation(set: true), rates: ChargingRates(homePricePerKwh: 0, homeCurrency: "USD")))
    }

    func testAClosedSheetIsNotShownAgain() async {
        let d = defaults()
        let m = SetupModel(defaults: d)
        m.finish()
        let again = SetupModel(defaults: d)
        await again.start(source: FakeSetup(), vehicleID: "v")
        XCTAssertNil(again.needed)
    }

    func testSettingHomeSavesTheTruckPinAsSourceTruckAndMovesOn() async {
        let src = FakeSetup()
        let m = SetupModel(defaults: defaults())
        await m.start(source: src, vehicleID: "v")
        XCTAssertEqual(m.place?.line, "Main St, Oregon")
        XCTAssertTrue(src.homePuts.isEmpty, "nothing is saved until the button")
        await m.saveHome(source: src)
        XCTAssertEqual(src.homePuts.first?.source, "truck")
        XCTAssertEqual(src.homePuts.first?.label, "Home")
        XCTAssertEqual(src.homePuts.first?.latitude, 45.52)
        XCTAssertEqual(m.step, .price)
    }

    func testAFailedHomeSaveStaysOnTheStepWithPlainWords() async {
        let src = FakeSetup()
        src.failWrites = APIError.server(status: 429, message: "x")
        let m = SetupModel(defaults: defaults())
        await m.start(source: src, vehicleID: "v")
        await m.saveHome(source: src)
        XCTAssertEqual(m.step, .home)
        XCTAssertNotNil(m.error)
    }

    func testTheStateAverageIsOfferedForAUSHomeAndSavedAsAnEstimate() async {
        let src = FakeSetup()
        let m = SetupModel(defaults: defaults())
        await m.start(source: src, vehicleID: "v")
        await m.saveHome(source: src)
        await m.loadOffer(source: src)
        XCTAssertEqual(m.offer?.pricePerKwh, 0.1325)
        XCTAssertEqual(src.placeAsks, 1, "the truck's place is reused for the saved home")
        await m.useStateAverage(source: src)
        XCTAssertEqual(src.ratePatches.first?.homePricePerKwh, 0.1325)
        XCTAssertEqual(src.ratePatches.first?.homePriceSource, "state_average")
        XCTAssertEqual(m.step, .notify)
    }

    func testNoOfferOutsideTheUSAndTypingOwnLeavesTheSourceOut() async {
        let src = FakeSetup()
        src.place = HomePlace(name: "Rue", countryCode: "DE", admin1: "Bayern")
        let m = SetupModel(defaults: defaults())
        await m.start(source: src, vehicleID: "v")
        await m.saveHome(source: src)
        await m.loadOffer(source: src)
        XCTAssertNil(m.offer)
        await m.saveOwn("0,31", source: src)
        XCTAssertEqual(src.ratePatches.first?.homePricePerKwh, 0.31)
        XCTAssertNil(src.ratePatches.first?.homePriceSource, "a typed rate is the person's own")
    }

    func testABadRateIsRefusedWithoutASave() async {
        let src = FakeSetup()
        let m = SetupModel(defaults: defaults())
        await m.start(source: src, vehicleID: "v")
        await m.saveOwn("abc", source: src)
        await m.saveOwn("0", source: src)
        XCTAssertTrue(src.ratePatches.isEmpty)
        XCTAssertNotNil(m.error)
    }

    func testATruckWithoutAFixOffersNoPinAndSavesNothing() async {
        let src = FakeSetup()
        src.position = TruckPosition(latitude: 0, longitude: 0)
        let m = SetupModel(defaults: defaults())
        await m.start(source: src, vehicleID: "v")
        XCTAssertNil(m.truck)
        await m.saveHome(source: src)
        XCTAssertTrue(src.homePuts.isEmpty)
    }

    func testTheRateWordsAndCitation() {
        XCTAssertEqual(SetupLogic.rateText(0.33, currency: "USD"), "$0.33/kWh")
        XCTAssertEqual(SetupLogic.rateText(0.133, currency: "USD"), "$0.133/kWh")
        let p = StatePrice(state: "OR", name: "Oregon", pricePerKwh: 0.13, currency: "USD", source: .init(name: "EIA", url: "u", period: "2026 Jan-Aug", released: "2026-11-24"))
        XCTAssertEqual(SetupLogic.citation(p), "2026 Jan-Aug average, residential (EIA, released 2026-11-24)")
    }

    func testThePatchSendsTheSourceInSnakeCase() throws {
        let data = try JSON.requestEncoder().encode(ChargingRatesPatch(homePricePerKwh: 0.13, homePriceSource: "state_average"))
        let json = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        XCTAssertEqual(json["home_price_source"] as? String, "state_average")
        XCTAssertEqual(json["home_price_per_kwh"] as? Double, 0.13)
    }

    func testThePlaceAndPriceDecode() throws {
        let place = try JSON.decoder().decode(HomePlace.self, from: Data(#"{"name":"Main St","country_code":"US","admin1":"Oregon"}"#.utf8))
        XCTAssertEqual(place.countryCode, "US")
        let price = try JSON.decoder().decode(StatePrice.self, from: Data(#"{"state":"OR","name":"Oregon","price_per_kwh":0.13,"currency":"USD","source":{"name":"EIA","url":"https://www.eia.gov/","period":"2026 Jan-Aug","released":"2026-11-24","checked":"2026-12-01"}}"#.utf8))
        XCTAssertEqual(price.pricePerKwh, 0.13)
    }
}
