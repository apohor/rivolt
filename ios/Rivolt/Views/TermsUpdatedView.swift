import SafariServices
import SwiftUI

/// What a signed-in account sees while the server wants the current Terms accepted: one screen in place of cards that would all
/// fail. The person reads the Terms and the Privacy Policy in the app, ticks the box and taps Continue; the app records the
/// acceptance with the same call the web's "I agree" makes (POST /api/terms/accept). A new account sees "One more step"; an
/// account that accepted an older version sees "We updated our terms". The words mirror the web's TermsGate.
enum TermsUpdated {
    static let newTitle = "One more step"
    static let updatedTitle = "We updated our terms"
    static let newExplanation = "Before you use Rivolt, please read how it works and what it records, in the Terms of Service and the Privacy Policy."
    static let updatedExplanation = "Please review the updated Terms of Service and Privacy Policy before you continue."
    static let agree = "I agree to the Terms of Service and Privacy Policy"
    static let saveFailed = "Couldn't save that. Check your connection and try again."

    static func title(acceptedBefore: String?) -> String { acceptedBefore == nil ? newTitle : updatedTitle }
    static func explanation(acceptedBefore: String?) -> String { acceptedBefore == nil ? newExplanation : updatedExplanation }
    static func updatedOn(_ version: String?) -> String? { version.flatMap { $0.isEmpty ? nil : "Terms updated \($0)" } }
    static let dataLine = "Export or delete your data"
    /// For a server that does not take the app's acceptance (an older self-hosted one): the web, as before.
    static let webFallback = "Accept on the web instead"

    /// Export and deleting the account stay open to an account that has not accepted: Settings, Data, on the web.
    static func dataURL(_ server: URL) -> URL {
        var c = URLComponents(url: server.appending(path: "settings"), resolvingAgainstBaseURL: false)
        c?.queryItems = [URLQueryItem(name: "tab", value: "data")]
        return c?.url ?? server
    }

    static func termsURL(_ server: URL) -> URL { server.appending(path: "terms") }
    static func privacyURL(_ server: URL) -> URL { server.appending(path: "privacy") }
}

struct TermsUpdatedView: View {
    @Environment(AppState.self) private var state
    @State private var agreed = false
    @State private var saving = false
    @State private var failed = false
    @State private var reading: ReadPage?

    var body: some View {
        ScrollView {
            TermsUpdatedContent(
                server: state.serverURL, version: state.termsVersion, acceptedBefore: state.termsAcceptedBefore,
                agreed: $agreed, saving: saving, failed: failed,
                onRead: { reading = ReadPage(url: $0) },
                onContinue: {
                    Task {
                        saving = true
                        failed = false
                        let shown = state.termsVersion
                        do { try await state.acceptTerms() } catch { failed = true }
                        // Still required with another version (it moved on while this was open): ask again, unticked.
                        if state.termsRequired, state.termsVersion != shown { agreed = false }
                        saving = false
                    }
                })
        }
        .themePage()
        .safeAreaInset(edge: .top, spacing: 0) { ThemeTopBar { AccountMenu() } }
        .sheet(item: $reading) { page in SafariSheet(url: page.url).ignoresSafeArea() }
    }
}

struct TermsUpdatedContent: View {
    var server: URL
    var version: String? = nil
    /// The version accepted before, while a newer one is required (nil: a new account).
    var acceptedBefore: String? = nil
    @Binding var agreed: Bool
    var saving = false
    var failed = false
    var onRead: (URL) -> Void
    var onContinue: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 4 * Theme.unit) {
            Text(TermsUpdated.title(acceptedBefore: acceptedBefore)).font(Theme.sans(20, .semibold, relativeTo: .title3)).foregroundStyle(Theme.textPrimary)
                .accessibilityAddTraits(.isHeader)
            if acceptedBefore != nil, let line = TermsUpdated.updatedOn(version) { Text(line).themeText(.subline, color: Theme.textSecondary) }
            Text(TermsUpdated.explanation(acceptedBefore: acceptedBefore)).themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
            // The pages open over the app; closing them comes back here with the box as it was.
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 4 * Theme.unit) { readLinks }
                VStack(alignment: .leading, spacing: 2 * Theme.unit) { readLinks }
            }
            Toggle(isOn: $agreed) {
                Text(TermsUpdated.agree).themeText(.value, color: Theme.textPrimary).fixedSize(horizontal: false, vertical: true)
            }
            .toggleStyle(TermsCheckboxStyle())
            .accessibilityIdentifier("terms.agree")
            if failed {
                Text(TermsUpdated.saveFailed).themeText(.subline, color: Theme.estimate).fixedSize(horizontal: false, vertical: true)
            }
            Button(action: onContinue) {
                Text(saving ? "Saving…" : "Continue").frame(maxWidth: .infinity)
            }
            .buttonStyle(ThemeButtonStyle())
            .disabled(!agreed || saving)
            .accessibilityIdentifier("terms.continue")
            if failed {
                Link(TermsUpdated.webFallback, destination: server).font(Theme.sans(ThemeTokens.typeSubline, .medium)).tint(Theme.accent)
            }
            Link(TermsUpdated.dataLine, destination: TermsUpdated.dataURL(server)).font(Theme.sans(ThemeTokens.typeSubline, .medium)).tint(Theme.accent)
        }
        .padding(6 * Theme.unit)
        .frame(maxWidth: .infinity, alignment: .leading)
        .themeCard(padding: 0)
        .padding(4 * Theme.unit)
    }

    @ViewBuilder private var readLinks: some View {
        Button("Terms of Service") { onRead(TermsUpdated.termsURL(server)) }
            .accessibilityIdentifier("terms.read.terms")
        Button("Privacy Policy") { onRead(TermsUpdated.privacyURL(server)) }
            .accessibilityIdentifier("terms.read.privacy")
    }
}

/// A box that is ticked or not, with its label beside it: the web's checkbox. The whole row is the tap target, and VoiceOver
/// reads it as a switch with its value.
struct TermsCheckboxStyle: ToggleStyle {
    func makeBody(configuration: Configuration) -> some View {
        Button { configuration.isOn.toggle() } label: {
            HStack(alignment: .firstTextBaseline, spacing: 3 * Theme.unit) {
                Image(systemName: configuration.isOn ? "checkmark.square.fill" : "square")
                    .font(Theme.sans(ThemeTokens.typeValue, .regular, relativeTo: .body))
                    .foregroundStyle(configuration.isOn ? Theme.accent : Theme.textSecondary)
                configuration.label
                Spacer(minLength: 0)
            }
            .padding(3 * Theme.unit)
            .contentShape(Rectangle())
            .overlay(RoundedRectangle(cornerRadius: Theme.radiusInner, style: .continuous)
                .strokeBorder(configuration.isOn ? Theme.accent : Theme.borderStrong, lineWidth: 1))
        }
        .buttonStyle(.plain)
        .accessibilityRepresentation { Toggle(isOn: configuration.$isOn) { configuration.label } }
    }
}

/// A web page over the app (SFSafariViewController): reading the Terms without leaving it.
struct SafariSheet: UIViewControllerRepresentable {
    let url: URL
    func makeUIViewController(context: Context) -> SFSafariViewController { SFSafariViewController(url: url) }
    func updateUIViewController(_ controller: SFSafariViewController, context: Context) {}
}

/// A page to read over the app (the sheet's item).
struct ReadPage: Identifiable {
    let url: URL
    var id: String { url.absoluteString }
}
