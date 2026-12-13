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
    func requestReview()
}

/// The real seam: asks StoreKit to request a review in the active window scene. It logs each request so the eligible path
/// can be observed on the simulator (the system dialog itself may not appear there, which is expected).
@MainActor
struct StoreKitReviewRequester: ReviewRequester {
    private let log = Logger(subsystem: "dev.rivolt.app", category: "rating")

    func requestReview() {
        log.info("rating: requesting App Store review")
        #if canImport(StoreKit) && canImport(UIKit)
        guard let scene = UIApplication.shared.connectedScenes
            .first(where: { $0.activationState == .foregroundActive }) as? UIWindowScene else {
            log.info("rating: no active window scene; review not requested")
            return
        }
        AppStore.requestReview(in: scene)
        #endif
    }
}
