import SwiftUI
import StoreKit
import UIKit

/// What follows the tiles on a charge's detail, as the web's charge page: the charging curve, the session's numbers
/// and what the charge cost. One read of the charge's samples feeds the first two; the third is the charge's own row.
struct ChargeDetailSections: View {
    let charge: ActivityCharge
    /// The charge's row once the screen has read it (shared with the map).
    let row: ChargeRow?
    var calendar: Calendar = .current

    @Environment(AppState.self) private var state
    @Environment(\.requestReview) private var requestReview
    @State private var model = ChargeCurveModel()

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            ChargeCurveCard(phase: model.phase, charge: charge, calendar: calendar)
            ChargeSessionCard(charge: charge, insights: ChargeInsights.compute(charge, samples: model.samples, row: row))
            ChargePricingCard(charge: charge, serverURL: state.serverURL)
        }
        .task(id: charge.id) { await model.load(source: state.client, charge: charge) }
        // The one place Rivolt asks for an App Store rating: a finished charge's detail, after the person has had a few seconds to look.
        // Apple's own sheet, no screen of ours first; nothing is sent or logged. The rule is `ReviewPrompt`.
        .task(id: charge.id) {
            try? await Task.sleep(nanoseconds: 4_000_000_000)
            guard !Task.isCancelled else { return }
            guard ReviewPrompt.isFinished(endedAt: charge.endedAt) else { return }
            if ReviewPrompt(defaults: .standard).claim(isDemo: state.isDemo, version: ReviewPrompt.appVersion, isActive: UIApplication.shared.applicationState == .active) { askForRating() }
        }
    }

    /// Apple's sheet, asked with the foreground window scene. SwiftUI's `requestReview` environment action logged "Could not get scene to
    /// request a review" from this view on the simulator (iOS 26.2 and 27.2, one active scene, one key window) and drew nothing; the UIKit-scene form draws
    /// the sheet in a development build. The environment action stays as the fallback when no scene is in front. (A TestFlight build never shows the sheet.)
    private func askForRating() {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first { $0.activationState == .foregroundActive }
        guard let scene else { requestReview(); return }
        if #available(iOS 18.0, *) { AppStore.requestReview(in: scene) } else { SKStoreReviewController.requestReview(in: scene) }
    }
}
