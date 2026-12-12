import UIKit

/// The circular reveal when the appearance changes: the old look stays on top as a snapshot with a growing round hole that starts at
/// the control that was used, and the new look shows through it. Reduce Motion, no windows, or an animation off switch means an
/// instant change. A second change while one plays ends the first at once (its overlay is removed, the new look is already there), so
/// nothing is left half-done.
@MainActor
enum ThemeReveal {
    static let duration: TimeInterval = 0.45

    /// The radius that reaches the farthest corner of `size` from `origin`.
    static func radius(from origin: CGPoint, in size: CGSize) -> CGFloat {
        hypot(max(origin.x, size.width - origin.x), max(origin.y, size.height - origin.y))
    }

    /// Whether to animate at all.
    static func shouldAnimate(reduceMotion: Bool, hasWindow: Bool, sizeIsEmpty: Bool) -> Bool {
        !reduceMotion && hasWindow && !sizeIsEmpty
    }

    /// The overlay's mask: everything except a circle (even-odd fill), so the circle is the hole.
    static func holePath(bounds: CGRect, origin: CGPoint, radius: CGFloat) -> CGPath {
        let path = CGMutablePath()
        path.addRect(bounds)
        path.addEllipse(in: CGRect(x: origin.x - radius, y: origin.y - radius, width: radius * 2, height: radius * 2))
        return path
    }

    /// The picture of the old look. A window that is not on screen gives none (then the change is instant); tests put their own.
    static var makeSnapshot: (UIWindow) -> UIView? = { $0.snapshotView(afterScreenUpdates: false) }

    private static let overlayTag = 0x7448_656D // "tHem"

    /// The window the reveal plays on: the app's own (normal-level) key window, else its first normal-level window. A system menu or
    /// alert window sits above normal level and can be key while its item's change fires; the snapshot would then miss the app.
    static func revealWindow(in windows: [UIWindow]) -> UIWindow? {
        let app = windows.filter { $0.windowLevel == .normal }
        return app.first(where: \.isKeyWindow) ?? app.first ?? windows.first
    }

    /// Removes an overlay still playing on `window`.
    static func finish(_ window: UIWindow) {
        window.subviews.first(where: { $0.tag == overlayTag })?.removeFromSuperview()
    }

    /// Runs `change` (which switches the windows' appearance) under a reveal from `origin` (window coordinates).
    static func run(on window: UIWindow?, origin: CGPoint, reduceMotion: Bool = UIAccessibility.isReduceMotionEnabled, change: () -> Void) {
        guard let window, shouldAnimate(reduceMotion: reduceMotion, hasWindow: true, sizeIsEmpty: window.bounds.isEmpty) else {
            if let window { finish(window) }
            change()
            return
        }
        finish(window)
        guard let old = makeSnapshot(window) else {
            change()
            return
        }
        old.tag = overlayTag
        old.isUserInteractionEnabled = false
        old.frame = window.bounds
        window.addSubview(old)
        change()

        let end = radius(from: origin, in: window.bounds.size)
        let mask = CAShapeLayer()
        mask.fillRule = .evenOdd
        mask.frame = window.bounds
        mask.path = holePath(bounds: window.bounds, origin: origin, radius: end)
        old.layer.mask = mask

        let grow = CABasicAnimation(keyPath: "path")
        grow.fromValue = holePath(bounds: window.bounds, origin: origin, radius: 0)
        grow.toValue = holePath(bounds: window.bounds, origin: origin, radius: end)
        grow.duration = duration
        grow.timingFunction = CAMediaTimingFunction(controlPoints: 0.22, 1, 0.36, 1)
        CATransaction.begin()
        CATransaction.setCompletionBlock { [weak old] in old?.removeFromSuperview() }
        mask.add(grow, forKey: "reveal")
        CATransaction.commit()
    }
}

/// Remembers where the last touch landed in the app's windows, so a change made from any control (segmented picker, menu, row,
/// toggle button) can start its circle there. A passive recogniser: it never delays or cancels a touch.
@MainActor
final class TouchOrigin: NSObject, UIGestureRecognizerDelegate {
    static let shared = TouchOrigin()
    private(set) var last: (point: CGPoint, at: Date)?

    final class Recorder: UIGestureRecognizer {
        var onTouch: ((CGPoint) -> Void)?
        override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
            if let t = touches.first, let v = view { onTouch?(t.location(in: v)) }
            state = .failed
        }
    }

    func recorders(on window: UIWindow) -> [UIGestureRecognizer] { (window.gestureRecognizers ?? []).filter { $0 is Recorder } }

    func record(_ point: CGPoint, at date: Date = Date()) { last = (point, date) }

    func install(on window: UIWindow) {
        if window.gestureRecognizers?.contains(where: { $0 is Recorder }) == true { return }
        let r = Recorder(target: nil, action: nil)
        r.cancelsTouchesInView = false
        r.delaysTouchesBegan = false
        r.delaysTouchesEnded = false
        r.delegate = self
        r.onTouch = { [weak self] p in self?.record(p) }
        window.addGestureRecognizer(r)
    }

    nonisolated func gestureRecognizer(_ g: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool { true }

    /// The origin for a change now: the last touch if it was recent, else the middle of the top edge.
    func origin(in window: UIWindow, now: Date = Date()) -> CGPoint {
        if let last, now.timeIntervalSince(last.at) < 10, window.bounds.insetBy(dx: -1, dy: -1).contains(last.point) { return last.point }
        return CGPoint(x: window.bounds.midX, y: window.bounds.minY)
    }
}
