import CoreGraphics

/// Where a quiet label on a Now graph goes so it is not drawn over a line: the preferred spot first, then the nearest free spots above, beside and below it.
/// Pure geometry (plot points in, a centre out) so a test can check the label's box against the lines.
enum NowGraphLabelPlacement {
    /// A label's box: caption text, about 6.5 pt a character, 14 pt tall, with a little air.
    static func size(of text: String) -> CGSize { CGSize(width: CGFloat(text.count) * 6.5 + 6, height: 16) }

    /// The box of a label centred at `c`.
    static func box(_ c: CGPoint, _ size: CGSize) -> CGRect { CGRect(x: c.x - size.width / 2, y: c.y - size.height / 2, width: size.width, height: size.height) }

    /// Whether any line (a polyline through `lines`' points) passes through `rect`.
    static func hits(_ rect: CGRect, lines: [[CGPoint]]) -> Bool {
        for pts in lines {
            guard var prev = pts.first else { continue }
            if rect.contains(prev) { return true }
            for p in pts.dropFirst() {
                let steps = max(Int((hypot(p.x - prev.x, p.y - prev.y) / 2).rounded(.up)), 1)
                for i in 1...steps {
                    let t = CGFloat(i) / CGFloat(steps)
                    if rect.contains(CGPoint(x: prev.x + (p.x - prev.x) * t, y: prev.y + (p.y - prev.y) * t)) { return true }
                }
                prev = p
            }
        }
        return false
    }

    /// The centre for a label of `size`: `preferred` when its box is clear of every line, else the nearest clear spot (tried above, then beside, then below, nearer first)
    /// inside `bounds` and within `maxDx`/`maxDy` of `preferred` (a label that names a point stays by that point); `preferred` again when nothing is clear.
    static func place(preferred: CGPoint, size: CGSize, lines: [[CGPoint]], bounds: CGRect, maxDx: CGFloat = 90, maxDy: CGFloat = 60) -> CGPoint {
        var tried: [CGPoint] = [preferred]
        for dy in stride(from: CGFloat(0), through: maxDy, by: 6) {
            for dx in [CGFloat(0), -1, 1].flatMap({ s in stride(from: CGFloat(0), through: maxDx, by: 10).map { $0 * s } }) {
                for sign in [CGFloat(-1), 1] where !(dy == 0 && sign > 0) {
                    tried.append(CGPoint(x: preferred.x + dx, y: preferred.y + sign * dy))
                }
            }
        }
        for c in tried {
            let r = box(c, size)
            guard bounds.contains(r) else { continue }
            if !hits(r.insetBy(dx: -1.5, dy: -1.5), lines: lines) { return c }
        }
        return preferred
    }
}
