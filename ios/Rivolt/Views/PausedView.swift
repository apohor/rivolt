import SwiftUI

/// The account's live public trip links on the paused view: each can be turned off here, in every phase (like export and deletion). Logic
/// without view code, for the tests.
enum SharedLinksLogic {
    static let title = "Shared links"
    static let caption = "These public links to your trips are still on. Turn off any you no longer want to share."
    static let turnOff = "Turn off"
    static let failed = "Couldn't turn that link off. Try again, or turn it off on the web."
    static let onTheWeb = "Turn off on the web"

    /// Where the web shows the same list with a Turn off on each link (its paused view, on the home page): offered only after a turn-off failed.
    static func url(server: URL) -> URL? { URL(string: "/", relativeTo: server)?.absoluteURL }

    /// The list after turning `id` off: the server's own list when it could be read again, otherwise the old one without that link.
    static func after(turningOff id: String, old: [TripShareLink]?, reread: [TripShareLink]?) -> [TripShareLink]? {
        reread ?? old?.filter { $0.id != id }
    }

    /// What a row says: the trip's name, or "Trip" when it has none.
    static func label(_ link: TripShareLink) -> String {
        let t = link.title?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return t.isEmpty ? "Trip" : t
    }
}

/// Shown in place of the account's data screens while its recording is paused (the Pro-only model, docs/PRO_ONLY_MODEL.md sections 3 and 5; the
/// web's PausedView): the trial and its grace are over and nothing is paid, so the server answers the account's own data routes with 402. Never
/// blank and never an error: what happened, that nothing is deleted, and the ways forward (subscribe, the demo, the export). Settings stays one
/// tap away in the top bar.
struct PausedView: View {
    @Environment(AppState.self) private var state
    @Environment(\.scenePhase) private var scenePhase
    @State private var plan: PlanState = .off
    @State private var showPro = false
    @State private var showExport = false
    /// nil: not read yet, or this server has no trip links (404); the section shows only with at least one link.
    @State private var links: [TripShareLink]?
    @State private var turningOff: String?
    @State private var problem: String?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 4 * Theme.unit) {
                Text(ProCopy.pausedTitle).font(Theme.sans(ThemeTokens.typeHeadline, .semibold, relativeTo: .title3)).foregroundStyle(Theme.textPrimary)
                    .accessibilityAddTraits(.isHeader)
                Text(ProCopy.pausedBody).themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("paused.text")
                Text(ProCopy.pausedNotBackfilled).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
                // Subscribe only where this build sells Pro (the plan is not `.off`); the paywall says the rest.
                if plan != .off {
                    Button { showPro = true } label: { Text("Subscribe").frame(maxWidth: .infinity) }
                        .buttonStyle(ThemeButtonStyle())
                        .accessibilityIdentifier("paused.subscribe")
                }
                Button { state.enterDemoFromAccount() } label: { Text("See the demo").frame(maxWidth: .infinity) }
                    .buttonStyle(ThemeSecondaryButtonStyle())
                    .accessibilityIdentifier("paused.demo")
                Button { showExport = true } label: { Text("Export your data").frame(maxWidth: .infinity) }
                    .buttonStyle(ThemeSecondaryButtonStyle())
                    .accessibilityIdentifier("paused.export")
                if let links, !links.isEmpty { sharedLinks(links) }
            }
            .padding(6 * Theme.unit)
            .frame(maxWidth: .infinity, alignment: .leading)
            .themeCard(padding: 0)
            .padding(4 * Theme.unit)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("paused.view")
        }
        .refreshable { await load() }
        .task { await load() }
        // Back from the web or the App Store's subscription screen: read `me` again, so an account that has just subscribed leaves this view.
        .onChange(of: scenePhase) { _, new in if new == .active { Task { await load() } } }
        // The paywall reads `me` itself after a purchase (which lifts this view at once); closing it reads again, in case the server was a step behind.
        .sheet(isPresented: $showPro, onDismiss: { Task { await load() } }) { ProPaywallView(plan: plan).followsAppearance() }
        .sheet(isPresented: $showExport) { ExportDataView().followsAppearance() }
        .themePage()
        .safeAreaInset(edge: .top, spacing: 0) { ThemeTopBar { AccountMenu() } }
    }

    private func sharedLinks(_ links: [TripShareLink]) -> some View {
        VStack(alignment: .leading, spacing: 2 * Theme.unit) {
            Divider().overlay(Theme.border).padding(.vertical, Theme.unit)
            Text(SharedLinksLogic.title).themeText(.label, color: Theme.textTertiary).accessibilityAddTraits(.isHeader)
            Text(SharedLinksLogic.caption).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
            ForEach(links) { link in
                HStack(spacing: 2 * Theme.unit) {
                    Text(SharedLinksLogic.label(link)).themeText(.value, color: Theme.textBody).lineLimit(2)
                        .accessibilityIdentifier("paused.share.\(link.id)")
                    Spacer(minLength: 0)
                    Button(SharedLinksLogic.turnOff) { Task { await turnOff(link) } }
                        .buttonStyle(ThemeSecondaryButtonStyle())
                        .fixedSize()
                        .disabled(turningOff != nil)
                        .accessibilityLabel("\(SharedLinksLogic.turnOff), \(SharedLinksLogic.label(link))")
                        .accessibilityIdentifier("paused.share.off.\(link.id)")
                }
            }
            // Only after a turn-off failed: the same list on the web, where each link can be turned off too.
            if let problem {
                Text(problem).themeText(.subline, color: Theme.estimate).fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("paused.shares.problem")
                    .onAppear { UIAccessibility.post(notification: .announcement, argument: problem) }
                if let url = SharedLinksLogic.url(server: state.serverURL) {
                    Link(destination: url) { Text(SharedLinksLogic.onTheWeb).frame(maxWidth: .infinity) }
                        .buttonStyle(ThemeSecondaryButtonStyle())
                        .accessibilityIdentifier("paused.shares.web")
                }
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("paused.shared-links")
    }

    private func load() async {
        // Reading `me` also lifts the paused view once the account has subscribed (AppState.readMe).
        if let me = try? await state.readMe() { plan = PlanLogic.state(me) }
        // A failed read keeps what was shown; a 404 (no trip links on this server) shows none.
        if let found = try? await state.client.liveTripShares() { links = found }
    }

    /// Turns one link off, then reads the list again (the server's answer is what shows; if that read fails, the link is dropped from the old one).
    private func turnOff(_ link: TripShareLink) async {
        turningOff = link.id
        problem = nil
        defer { turningOff = nil }
        do {
            try await state.client.revokeTripShare(id: link.id)
        } catch APIError.server(404, _, _) {
            // Already off (or turned off elsewhere): the re-read below shows the list as it is.
        } catch {
            problem = SharedLinksLogic.failed
            return
        }
        let reread = try? await state.client.liveTripShares()
        links = SharedLinksLogic.after(turningOff: link.id, old: links, reread: reread)
    }
}
