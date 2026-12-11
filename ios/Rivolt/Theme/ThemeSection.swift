import SwiftUI

/// The web's titled card: a header row with the title, a hairline, then the content. The same card surface as
/// `themeCard()`, with no outer padding of its own.
struct ThemeSection<Content: View>: View {
    let title: String
    /// A Pro feature: the public demo marks the title with a small "Pro" tag (nothing elsewhere).
    var pro = false
    @ViewBuilder var content: Content
    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            let row = typeSize.isAccessibilitySize ? AnyLayout(VStackLayout(alignment: .leading, spacing: Theme.unit)) : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 2 * Theme.unit))
            row {
                Text(title)
                    .font(Theme.sans(ThemeTokens.typeValue, .medium, relativeTo: .body))
                    .foregroundStyle(Theme.textBody)
                    .accessibilityAddTraits(.isHeader)
                if pro { ProTag() }
            }
                .padding(.horizontal, 4 * Theme.unit).padding(.vertical, 2.5 * Theme.unit)
                .frame(maxWidth: .infinity, alignment: .leading)
            Rectangle().fill(Theme.border).frame(height: 1)
            VStack(alignment: .leading, spacing: 8) { content }
                .padding(4 * Theme.unit)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .themeCard(padding: 0)
    }
}
