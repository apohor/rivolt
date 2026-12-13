import Foundation
import os
#if canImport(StoreKit)
import StoreKit
#endif
#if canImport(UIKit)
import UIKit
#endif

/// The one call that asks the system for a review, behind a seam so the decision (`RatingPromptGate`) can be tested and
/// observed without touching StoreKit. The gate decides whether to call `requestReview()`; what the call does is Apple's.
@MainActor
protocol ReviewRequester {
    /// Asks the system for a review. Returns whether the request was actually dispatched to StoreKit, so the caller can
    /// spend its once-per-version budget only when a request really went out (not, say, when the app was backgrounded).
    /// Dispatched does not mean the dialog appeared: Apple may still show nothing.
    @discardableResult
    func requestReview() -> Bool
}

/// The real seam: asks StoreKit to request a review in the active window scene. It logs each request so the eligible path
/// can be observed on the simulator (the system dialog itself may not appear there, which is expected).
@MainActor
struct StoreKitReviewRequester: ReviewRequester {
    private let log = Logger(subsystem: "dev.rivolt.app", category: "rating")

    @discardableResult
    func requestReview() -> Bool {
        #if canImport(StoreKit) && canImport(UIKit)
        guard let scene = UIApplication.shared.connectedScenes
            .first(where: { $0.activationState == .foregroundActive }) as? UIWindowScene else {
            log.info("rating: no active window scene; review not requested")
            return false
        }
        log.info("rating: requesting App Store review")
        AppStore.requestReview(in: scene)
        return true
        #else
        return false
        #endif
    }
}
