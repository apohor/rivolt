import UIKit
import XCTest
@testable import Rivolt

@MainActor
final class ThemeRevealTests: XCTestCase {
    func testTheRadiusReachesTheFarthestCorner() {
        let size = CGSize(width: 300, height: 400)
        XCTAssertEqual(ThemeReveal.radius(from: .zero, in: size), 500, accuracy: 0.001)
        XCTAssertEqual(ThemeReveal.radius(from: CGPoint(x: 300, y: 400), in: size), 500, accuracy: 0.001)
        XCTAssertEqual(ThemeReveal.radius(from: CGPoint(x: 150, y: 200), in: size), 250, accuracy: 0.001)
    }

    func testReduceMotionOrNoWindowMeansNoAnimation() {
        XCTAssertFalse(ThemeReveal.shouldAnimate(reduceMotion: true, hasWindow: true, sizeIsEmpty: false))
        XCTAssertFalse(ThemeReveal.shouldAnimate(reduceMotion: false, hasWindow: false, sizeIsEmpty: false))
        XCTAssertFalse(ThemeReveal.shouldAnimate(reduceMotion: false, hasWindow: true, sizeIsEmpty: true))
        XCTAssertTrue(ThemeReveal.shouldAnimate(reduceMotion: false, hasWindow: true, sizeIsEmpty: false))
    }

    func testTheHoleIsACircleCutOutOfTheWindowRect() {
        let bounds = CGRect(x: 0, y: 0, width: 100, height: 200)
        let path = ThemeReveal.holePath(bounds: bounds, origin: CGPoint(x: 50, y: 100), radius: 20)
        XCTAssertTrue(path.contains(CGPoint(x: 5, y: 5), using: .evenOdd), "outside the circle stays the old look")
        XCTAssertFalse(path.contains(CGPoint(x: 50, y: 100), using: .evenOdd), "inside the circle shows the new look")
    }

    func testReduceMotionChangesAtOnceAndLeavesNoOverlay() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        var changed = 0
        ThemeReveal.run(on: window, origin: .zero, reduceMotion: true) { changed += 1 }
        XCTAssertEqual(changed, 1)
        XCTAssertTrue(window.subviews.isEmpty)
    }

    func testNoWindowStillChanges() {
        var changed = 0
        ThemeReveal.run(on: nil, origin: .zero, reduceMotion: false) { changed += 1 }
        XCTAssertEqual(changed, 1)
    }

    override func setUp() {
        super.setUp()
        ThemeReveal.makeSnapshot = { _ in UIView() }  // an off-screen test window has nothing to snapshot
    }

    override func tearDown() {
        ThemeReveal.makeSnapshot = { $0.snapshotView(afterScreenUpdates: false) }
        super.tearDown()
    }

    func testTheRevealPlaysOnTheAppsWindowNotASystemOneAboveIt() {
        let app = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        let menu = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        menu.windowLevel = .alert
        XCTAssertTrue(ThemeReveal.revealWindow(in: [menu, app]) === app)
        XCTAssertTrue(ThemeReveal.revealWindow(in: [menu]) === menu, "nothing else: use what there is")
        XCTAssertNil(ThemeReveal.revealWindow(in: []))
    }

    func testNothingToSnapshotMeansAnInstantChange() {
        ThemeReveal.makeSnapshot = { _ in nil }
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        var changed = 0
        ThemeReveal.run(on: window, origin: .zero, reduceMotion: false) { changed += 1 }
        XCTAssertEqual(changed, 1)
        XCTAssertTrue(overlays(window).isEmpty)
    }

    private func overlays(_ w: UIWindow) -> [UIView] { w.subviews.filter { $0.tag != 0 } }

    /// Switching again mid-animation: the first overlay goes at once, exactly one (the newest) is left, and the change happens once per call.
    func testASecondChangeReplacesTheFirstOverlay() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        window.rootViewController = UIViewController()
        window.isHidden = false
        var changed = 0
        ThemeReveal.run(on: window, origin: CGPoint(x: 10, y: 10), reduceMotion: false) { changed += 1 }
        let first = overlays(window)
        XCTAssertEqual(first.count, 1, "the reveal's overlay is on the window")
        ThemeReveal.run(on: window, origin: CGPoint(x: 90, y: 90), reduceMotion: false) { changed += 1 }
        let second = overlays(window)
        XCTAssertEqual(changed, 2)
        XCTAssertEqual(second.count, 1)
        XCTAssertFalse(second[0] === first[0], "the first overlay was replaced")
        XCTAssertNil(first[0].superview)
        ThemeReveal.run(on: window, origin: .zero, reduceMotion: true) { changed += 1 }
        XCTAssertTrue(overlays(window).isEmpty, "an instant switch clears any overlay")
    }

    /// Several open views that follow the appearance report the same change: the repeat must not replace the playing reveal.
    func testARepeatOfTheSameChoiceKeepsTheFirstOverlay() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        window.rootViewController = UIViewController()
        window.isHidden = false
        AppearanceWindows.apply(.dark, to: [window])
        AppearanceWindows.apply(.light, animated: true, in: [window])
        let first = overlays(window)
        XCTAssertEqual(first.count, 1)
        AppearanceWindows.apply(.light, animated: true, in: [window])
        XCTAssertEqual(overlays(window).count, 1)
        XCTAssertTrue(overlays(window)[0] === first[0], "the repeat did not replace the playing reveal")
    }

    func testTheRecogniserNeverDelaysOrCancelsTouchesAndIsInstalledOnce() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 200, height: 400))
        let t = TouchOrigin()
        t.install(on: window)
        t.install(on: window)
        let rs = t.recorders(on: window)
        XCTAssertEqual(rs.count, 1)
        XCTAssertFalse(rs[0].cancelsTouchesInView)
        XCTAssertFalse(rs[0].delaysTouchesBegan)
        XCTAssertFalse(rs[0].delaysTouchesEnded)
    }

    func testTheTouchOriginIsTheLastRecentTouchElseTheTopMiddle() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 200, height: 400))
        let t = TouchOrigin()
        let now = Date()
        XCTAssertEqual(t.origin(in: window, now: now), CGPoint(x: 100, y: 0), "no touch yet")
        t.record(CGPoint(x: 30, y: 40), at: now)
        XCTAssertEqual(t.origin(in: window, now: now.addingTimeInterval(5)), CGPoint(x: 30, y: 40))
        XCTAssertEqual(t.origin(in: window, now: now.addingTimeInterval(11)), CGPoint(x: 100, y: 0), "an old touch is not the origin")
        t.record(CGPoint(x: 500, y: 40), at: now)
        XCTAssertEqual(t.origin(in: window, now: now), CGPoint(x: 100, y: 0), "outside the window")
    }
}
