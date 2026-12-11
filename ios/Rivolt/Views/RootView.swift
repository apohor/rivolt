import SwiftUI

/// Top-level router. Single switch on `AppState.phase` so there's
/// exactly one place that decides which screen is on-screen — adding
/// a new phase (e.g. `.locked` for biometric re-auth) becomes a
/// one-line change here plus a new case.
struct RootView: View {
    @Environment(AppState.self) private var state

    var body: some View {
        screen.alert("Rivolt Pro", isPresented: Binding(get: { state.promotedNotice != nil }, set: { if !$0 { state.promotedNotice = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(state.promotedNotice ?? "")
        }
    }

    @ViewBuilder private var screen: some View {
        switch state.phase {
        case .bootstrapping:
            SplashView()
        case .loggedOut:
            LoginView()
        case .loggedIn:
            // The units shown are read again when they change.
            SignedInGate().id(state.unitsRevision)
        case .demo:
            AppShell().environment(\.isDemo, true)
        }
    }
}

private struct SplashView: View {
    @Environment(AppState.self) private var state

    var body: some View {
        VStack(spacing: 16) {
            Image(systemName: "bolt.car.fill")
                .font(.system(size: 56, weight: .semibold))
                .foregroundStyle(.tint)
            ProgressView()
            // A cold launch that could not reach the server (a switchover's maintenance window, no signal) keeps the session and
            // asks again; the way out is there for a server that is gone for good.
            if let text = state.reconnecting {
                Text(text)
                    .font(.subheadline)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .accessibilityIdentifier("splash.reconnecting")
                Button("Go to sign-in") { state.leaveReconnecting() }
                    .font(.subheadline)
                    .accessibilityIdentifier("splash.leave")
            }
        }
        .padding(.horizontal, 32)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Color(.systemBackground))
    }
}
