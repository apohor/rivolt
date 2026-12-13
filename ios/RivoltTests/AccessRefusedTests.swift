import XCTest
@testable import Rivolt

final class AccessRefusedTests: XCTestCase {
    func testTheRefusedFixtureDecodesAndIsRefused() throws {
        let n = try Fixture.decode(NowSnapshot.self, "now_v1_refused")
        XCTAssertEqual(n.access, "refused")
        XCTAssertEqual(n.connection, .live)
        XCTAssertTrue(AccessRefusedLogic.isRefused(n))
    }

    func testNoOtherSnapshotIsRefused() throws {
        XCTAssertFalse(AccessRefusedLogic.isRefused(try Fixture.decode(NowSnapshot.self, "now_v1")))
        let minimal = try Fixture.decode(NowSnapshot.self, "now_v1_minimal")
        XCTAssertNil(minimal.access, "an older server sends no field")
        XCTAssertFalse(AccessRefusedLogic.isRefused(minimal))
        XCTAssertFalse(AccessRefusedLogic.isRefused(nil))
    }

    /// A word this app does not know must not fail the read: the card keeps working and the notice stays off.
    func testAnUnknownAccessWordDoesNotBreakTheRead() throws {
        let json = #"{"version":1,"at":null,"location_fix_at":null,"connection":"live","access":"something_new","state":"parked","state_since":null,"soc_at_state_start":null,"tire_pressure_min_bar":null,"failed_sleeps_6h":0,"vehicle_state_frame_at":null,"charge":null}"#
        let n = try JSON.decoder().decode(NowSnapshot.self, from: Data(json.utf8))
        XCTAssertFalse(AccessRefusedLogic.isRefused(n))
    }

    func testTheWordsAreCalmAndNameTheWayOut() {
        let t = AccessRefusedLogic.text
        XCTAssertTrue(t.hasPrefix("Rivian isn't giving Rivolt access to this truck right now"))
        XCTAssertTrue(t.contains("new drives and charges aren't being recorded"))
        XCTAssertTrue(t.contains("sign out of Rivian in Rivolt Settings and sign back in"))
        XCTAssertEqual(AccessRefusedLogic.settingsPath, "/settings?tab=account")
    }
}
