import SwiftUI

/// The demo's "Pro" marks: one small outline pill (a star and "Pro", the web demo's twin) on every feature that is part of Rivolt Pro, so a
/// visitor sees what is free and what is Pro. Demo only: nothing is drawn outside the demo, whatever the plan. It is a mark, not a button:
/// no price, no buy or upgrade control, no sheet.
enum ProTagLogic {
    static let label = "Pro"
    /// The line under a Pro feature that opens. Facts only.
    static let partOfPro = "Part of Pro"
    static let history = "Full history is part of Pro; the free tier shows a recent window."
    static let planning = "Trip planning is part of Pro."
    static let multiday = "Multi-day plans with overnights are part of Pro."

    /// Whether a tag is drawn: in the demo only.
    static func shows(isDemo: Bool) -> Bool { isDemo }
}

struct ProTag: View {
    @Environment(\.isDemo) private var isDemo

    var body: some View {
        if ProTagLogic.shows(isDemo: isDemo) {
            Text(ProTagLogic.label)
                .font(Theme.sans(ThemeTokens.typeCaption, .semibold, relativeTo: .caption))
                .foregroundStyle(Theme.onAccentPill)
                .lineLimit(1)
                .fixedSize()
                .padding(.horizontal, 2 * Theme.unit).padding(.vertical, 0.5 * Theme.unit)
                .background(Theme.accent, in: Capsule())
                .accessibilityIdentifier("pro-tag")
                .accessibilityElement(children: .ignore)
                .accessibilityLabel("Pro feature")
        }
    }
}

/// "Part of Pro" under a feature that opens (demo only): the tag and one short line.
struct ProNote: View {
    @Environment(\.isDemo) private var isDemo
    var text: String = ProTagLogic.partOfPro
    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        if ProTagLogic.shows(isDemo: isDemo) {
            let layout = typeSize.isAccessibilitySize ? AnyLayout(VStackLayout(alignment: .leading, spacing: Theme.unit)) : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 2 * Theme.unit))
            layout {
                ProTag()
                Text(text).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("pro-note")
        }
    }
}
