import UIKit
import XCTest
@testable import Rivolt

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

    @MainActor
    func testReduceMotionChangesAtOnceAndLeavesNoOverlay() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        var changed = 0
        ThemeReveal.run(on: window, origin: .zero, reduceMotion: true) { changed += 1 }
        XCTAssertEqual(changed, 1)
        XCTAssertTrue(window.subviews.isEmpty)
    }

    @MainActor
    func testNoWindowStillChanges() {
        var changed = 0
        ThemeReveal.run(on: nil, origin: .zero, reduceMotion: false) { changed += 1 }
        XCTAssertEqual(changed, 1)
    }

    /// Switching again mid-animation: the first overlay goes at once and the change still happens, once per call.
    @MainActor
    func testASecondChangeRemovesTheFirstOverlay() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        window.isHidden = false
        var changed = 0
        ThemeReveal.run(on: window, origin: CGPoint(x: 10, y: 10), reduceMotion: false) { changed += 1 }
        ThemeReveal.run(on: window, origin: CGPoint(x: 90, y: 90), reduceMotion: false) { changed += 1 }
        XCTAssertEqual(changed, 2)
        XCTAssertLessThanOrEqual(window.subviews.count, 1, "at most the newest overlay")
        ThemeReveal.run(on: window, origin: .zero, reduceMotion: true) { changed += 1 }
        XCTAssertTrue(window.subviews.isEmpty, "an instant switch clears any overlay")
    }

    @MainActor
    func testTheTouchOriginIsTheLastRecentTouchElseTheTopMiddle() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 200, height: 400))
        let t = TouchOrigin()
        XCTAssertEqual(t.origin(in: window), CGPoint(x: 100, y: 0))
    }
}
