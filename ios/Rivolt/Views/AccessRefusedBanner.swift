import SwiftUI

/// The notice on Now while Rivian is not giving this account access to the truck: both live feeds were refused and no frame has come since
/// (the server's `/now` says `access: "refused"`). Calm and plain: what is happening, what it costs, one thing to check, one thing to try.
/// Never for a rate limit, an outage or any other error; the server sends the word for that one case only.
enum AccessRefusedLogic {
    static let text = "Rivian isn't giving Rivolt access to this truck right now, so new drives and charges aren't being recorded. "
        + "Check the truck still shows in your Rivian app. If it does, sign out of Rivian in Rivolt Settings and sign back in."

    /// Where the button goes: the web's Rivian account settings, where the Rivian sign-in is done.
    static let settingsPath = RivianExpiryLogic.reconnectPath

    static func isRefused(_ now: NowSnapshot?) -> Bool { now?.access == "refused" }
}

struct AccessRefusedBanner: View {
    let serverURL: URL

    var body: some View {
        VStack(alignment: .leading, spacing: 2 * Theme.unit) {
            Text(AccessRefusedLogic.text).themeText(.value, color: Theme.estimate).frame(maxWidth: .infinity, alignment: .leading)
            if let url = URL(string: AccessRefusedLogic.settingsPath, relativeTo: serverURL)?.absoluteURL {
                Link("Open Settings", destination: url)
                    .font(Theme.sans(ThemeTokens.typeValue, .medium)).foregroundStyle(Theme.accent)
                    .accessibilityIdentifier("access-refused-settings")
            }
        }
        .padding(.horizontal, 4 * Theme.unit).padding(.vertical, 3 * Theme.unit)
        .background(Theme.estimateFill.opacity(0.08), in: RoundedRectangle(cornerRadius: Theme.radiusInner, style: .continuous))
        .overlay(RoundedRectangle(cornerRadius: Theme.radiusInner, style: .continuous).strokeBorder(Theme.estimateFill.opacity(0.5), lineWidth: 1))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("access-refused")
    }
}
