import XCTest
@testable import Rivolt

/// The drive graph's top-speed label is never drawn over the speed or battery line (it sat on the battery line in the Now card while driving).
final class NowGraphLabelPlacementTests: XCTestCase {
    private let w: CGFloat = 340
    private let base: CGFloat = 124

    /// The shape that overlapped: the battery falls across the top-left of the plot, the speed peaks early, just under it.
    private func lines() -> (speed: [CGPoint], soc: [CGPoint]) {
        let soc = stride(from: 0, through: 36, by: 1).map { i -> CGPoint in
            let t = CGFloat(i) / 36
            return CGPoint(x: 6 + t * (w - 16), y: 35 + t * (base - 35 - 8))
        }
        let speed = stride(from: 0, through: 36, by: 1).map { i -> CGPoint in
            let t = CGFloat(i) / 36
            let y = t < 0.2 ? base - t / 0.2 * (base - 40) : 40 + (t - 0.2) * 60
            return CGPoint(x: 6 + t * (w - 16), y: y)
        }
        return (speed, soc)
    }

    func testTheOldSpotWasOnTheBatteryLineAndTheNewOneIsClearOfBothLines() {
        let l = lines()
        let top = l.speed[7]
        let now = CGPoint(x: w - 10, y: l.speed.last!.y)
        let size = NowGraphLabelPlacement.size(of: "63 mph")
        let old = CGPoint(x: min(max(top.x, 30), now.x - 40), y: max(top.y - 8, 12))
        XCTAssertTrue(NowGraphLabelPlacement.hits(NowGraphLabelPlacement.box(old, size), lines: [l.speed, l.soc]), "the fixture reproduces the overlap")
        let spot = NowDriveGraph.topLabelCenter(top: top, label: "63 mph", speed: l.speed, soc: l.soc, now: now, w: w, base: base)
        let box = NowGraphLabelPlacement.box(spot, size)
        XCTAssertFalse(NowGraphLabelPlacement.hits(box, lines: [l.speed, l.soc]), "the label's box meets neither line: \(box)")
        XCTAssertTrue(CGRect(x: 0, y: 0, width: w, height: base).contains(box), "and stays inside the plot")
    }

    func testAFreeSpotStaysWhereItWas() {
        let speed = [CGPoint(x: 6, y: 120), CGPoint(x: 100, y: 80), CGPoint(x: 330, y: 100)]
        let top = speed[1]
        let size = NowGraphLabelPlacement.size(of: "62 mph")
        let spot = NowDriveGraph.topLabelCenter(top: top, label: "62 mph", speed: speed, soc: [], now: speed[2], w: w, base: base)
        XCTAssertEqual(spot, CGPoint(x: 100, y: 68))
        XCTAssertFalse(NowGraphLabelPlacement.hits(NowGraphLabelPlacement.box(spot, size), lines: [speed]))
    }
}
