import Foundation
import StoreKit
import UIKit

/// A purchase started on the App Store product page (a promoted in-app purchase). StoreKit 2 delivers it as a `PurchaseIntent` once the app
/// is running, and the app must act on it: tapping "Get" on the App Store and landing in an app that does nothing is a rejection.
struct PromotedIntent: Equatable {
    let productID: String
}

/// Where the intents come from; a test supplies its own.
protocol PromotedIntentSource {
    func intents() -> AsyncStream<PromotedIntent>
}

/// The real source: `PurchaseIntent.intents` (iOS 17.4 and later; the app's floor).
struct StoreKitIntentSource: PromotedIntentSource {
    func intents() -> AsyncStream<PromotedIntent> {
        AsyncStream { continuation in
            let task = Task {
                for await intent in PurchaseIntent.intents { continuation.yield(PromotedIntent(productID: intent.product.id)) }
                continuation.finish()
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }
}

/// What the app knows about the account when an intent is acted on.
struct PromotedFacts: Equatable {
    var billingEnabled: Bool?
    var iapAvailable: Bool
    var paidViaStripe: Bool?
    var plan: PlanState
    /// The account owes acceptance of updated Terms: the server refuses to record a purchase until then, so none is started.
    var termsRequired: Bool = false
}

enum PromotedAction: Equatable {
    case buy
    case say(String)
}

enum PromotedLogic {
    static let alreadyPro = "You already have Pro."
    static let unavailable = "Purchases aren't available on this server."
    static let termsFirst = "Accept the updated Terms first, then try again. Nothing was charged."
    static let demo = "Purchases aren't available in the demo. Sign in to your account to subscribe."
    static let couldNotCheck = "We couldn't check your account just now. Nothing was charged. Open Rivolt Pro in Settings to subscribe."

    /// Pro is on for this plan, whoever pays for it (App Store, Stripe, a grant): a second subscription is never started.
    static func hasPro(_ plan: PlanState) -> Bool {
        switch plan {
        case .pro, .cancelled, .paymentFailed: return true
        // A trial or its grace is not a subscription: buying in the app is offered then (Apple charges at once; the paywall says so).
        case .off, .free, .lapsed, .trial, .grace, .paused: return false
        }
    }

    static func decide(_ f: PromotedFacts) -> PromotedAction {
        if hasPro(f.plan) || f.paidViaStripe == true { return .say(alreadyPro) }
        if f.termsRequired { return .say(termsFirst) }
        guard StoreLogic.mayOffer(billingEnabled: f.billingEnabled, iapAvailable: f.iapAvailable, paidViaStripe: f.paidViaStripe) else { return .say(unavailable) }
        return .buy
    }
}

enum PromotedPhase { case waiting, demo, signedIn }

/// Receives the intents from launch on. Not signed in yet (or the session still being restored): holds the latest one and carries on from
/// `resume()` when the sign-in lands. Everything else (the account's facts, the purchase, the words) is handed in, so each branch is testable.
@MainActor
final class PromotedPurchaseHandler {
    var phase: () -> PromotedPhase
    var facts: () async -> PromotedFacts?
    var buy: (String) async throws -> Void
    var say: (String) -> Void
    private(set) var held: PromotedIntent?

    init(phase: @escaping () -> PromotedPhase, facts: @escaping () async -> PromotedFacts?,
         buy: @escaping (String) async throws -> Void, say: @escaping (String) -> Void) {
        self.phase = phase; self.facts = facts; self.buy = buy; self.say = say
    }

    /// Starts reading `source`; the task lives as long as the app.
    func start(_ source: PromotedIntentSource) -> Task<Void, Never> {
        Task { [weak self] in
            for await intent in source.intents() { await self?.receive(intent) }
        }
    }

    func receive(_ intent: PromotedIntent) async {
        switch phase() {
        case .waiting: held = intent
        case .demo: say(PromotedLogic.demo)
        case .signedIn: await act(intent)
        }
    }

    /// After a sign-in: the intent that was held, if any.
    func resume() async {
        guard let intent = held, phase() == .signedIn else { return }
        held = nil
        await act(intent)
    }

    private func act(_ intent: PromotedIntent) async {
        guard let facts = await facts() else { say(PromotedLogic.couldNotCheck); return }
        switch PromotedLogic.decide(facts) {
        case .say(let words): say(words)
        case .buy:
            do {
                try await buy(intent.productID)
                say(ProCopy.purchased)
            } catch {
                // A cancel says nothing: the person chose it.
                if let words = ProCopy.purchaseMessage(error) { say(words) }
            }
        }
    }
}

enum PromotedLaunch {
    /// The real source; in debug builds `-uitest-promoted-intent PRODUCT_ID` supplies one intent instead, for the simulator checks (the App Store
    /// itself cannot be tapped there).
    static func source(arguments: [String] = ProcessInfo.processInfo.arguments) -> PromotedIntentSource {
        #if DEBUG
        if let i = arguments.firstIndex(of: "-uitest-promoted-intent"), i + 1 < arguments.count {
            return FixedIntentSource(intent: PromotedIntent(productID: arguments[i + 1]))
        }
        #endif
        return StoreKitIntentSource()
    }
}

#if DEBUG
struct FixedIntentSource: PromotedIntentSource {
    let intent: PromotedIntent
    func intents() -> AsyncStream<PromotedIntent> { AsyncStream { $0.yield(intent); $0.finish() } }
}
#endif

/// The answer to a promoted purchase, on top of whatever is open: a SwiftUI alert on the root view is not shown while a sheet (Settings, the Pro
/// paywall) is up, and the person has just come from the App Store and needs to see it.
@MainActor
enum PromotedNoticePresenter {
    static func show(_ words: String) {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first { $0.activationState == .foregroundActive }
            ?? UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        guard var top = scene?.windows.first(where: \.isKeyWindow)?.rootViewController ?? scene?.windows.first?.rootViewController else { return }
        while let next = top.presentedViewController { top = next }
        let alert = UIAlertController(title: "Rivolt Pro", message: words, preferredStyle: .alert)
        alert.addAction(UIAlertAction(title: "OK", style: .cancel))
        top.present(alert, animated: true)
    }
}
