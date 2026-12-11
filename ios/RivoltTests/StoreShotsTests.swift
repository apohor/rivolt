import XCTest
@testable import Rivolt

/// Which sample trip and which charge the App Store screenshots open.
final class StoreShotsTests: XCTestCase {
    private func charge(_ id: String, kwh: Double, cost: Double, source: String?, derived: Bool? = nil) -> ActivityCharge {
        ActivityCharge(id: id, vehicleId: "v", startedAt: JSON.parseDate("2026-09-01T10:00:00Z")!, endedAt: JSON.parseDate("2026-09-01T12:00:00Z")!,
                       energyAddedKwh: kwh, startSocPct: 40, endSocPct: 60, maxPowerKw: 7, cost: cost, currency: "USD",
                       costSourceEffective: source, costSourceDerived: derived, estimatedCost: nil, estimatedCurrency: nil,
                       kind: "ac", place: "home", network: nil)
    }

    func testThePlanShotOpensSeattleToPortlandWhereTheRadarHasRainThenFallsBackToAChargingStop() throws {
        let presets = try Fixture.decode(DemoTrips.self, "demo_trips").trips
        XCTAssertEqual(StoreShots.planTrip(presets)?.id, "seattle-portland")
        let others = presets.filter { $0.id != "seattle-portland" }
        let pick = try XCTUnwrap(StoreShots.planTrip(others))
        XCTAssertGreaterThan(pick.summary?.chargeStops ?? 0, 0)
        XCTAssertEqual(pick.id, others.first { ($0.summary?.chargeStops ?? 0) > 0 }?.id)
        let noStops = others.filter { ($0.summary?.chargeStops ?? 0) == 0 }
        XCTAssertEqual(StoreShots.planTrip(noStops)?.id, noStops.first?.id)
        XCTAssertNil(StoreShots.planTrip([]))
    }

    /// The charge shot never shows a home-rate charge ("your rate") while the month has one billed by Rivian or a labelled estimate.
    func testTheChargeShotPrefersBilledByRivianThenALabelledEstimate() {
        let home = charge("home", kwh: 90, cost: 13.98, source: "home_rate")
        let network = charge("network", kwh: 50, cost: 25.61, source: "network_estimate")
        let rivian = charge("rivian", kwh: 30, cost: 12.00, source: "rivian")
        let unpriced = charge("unpriced", kwh: 120, cost: 0, source: "unknown")
        XCTAssertEqual(StoreShots.charge([home, network, rivian, unpriced])?.id, "rivian")
        XCTAssertEqual(StoreShots.charge([home, network, unpriced])?.id, "network")
        XCTAssertEqual(StoreShots.charge([home, unpriced])?.id, "home")
        XCTAssertEqual(StoreShots.charge([unpriced])?.id, "unpriced")
        // A Rivian source worked out from the home rate is an estimate, not a bill: it ranks with the estimates, by size.
        let derived = charge("derived", kwh: 60, cost: 9, source: "rivian", derived: true)
        XCTAssertEqual(StoreShots.charge([home, network, derived])?.id, "derived")
        XCTAssertNil(StoreShots.charge([]))
    }
}
