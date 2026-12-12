import StoreKit
import StoreKitTest
import XCTest
@testable import Rivolt

private final class Calls: @unchecked Sendable {
    var bought: [String] = []
    var said: [String] = []
}

@MainActor
final class PromotedPurchaseTests: XCTestCase {
    private func facts(billing: Bool? = true, iap: Bool = true, stripe: Bool? = false, plan: PlanState = .free) -> PromotedFacts {
        PromotedFacts(billingEnabled: billing, iapAvailable: iap, paidViaStripe: stripe, plan: plan)
    }

    private func handler(_ calls: Calls, phase: @escaping () -> PromotedPhase, facts: PromotedFacts?, buyError: Error? = nil) -> PromotedPurchaseHandler {
        PromotedPurchaseHandler(phase: phase, facts: { facts },
                                buy: { id in calls.bought.append(id); if let buyError { throw buyError } },
                                say: { calls.said.append($0) })
    }

    private let monthly = PromotedIntent(productID: "dev.rivolt.app.pro.monthly")
    private let yearly = PromotedIntent(productID: "dev.rivolt.app.pro.yearly")

    func testSignedInFreeAccountBuysTheNamedProduct() async {
        let c = Calls()
        let h = handler(c, phase: { .signedIn }, facts: facts())
        await h.receive(yearly)
        XCTAssertEqual(c.bought, ["dev.rivolt.app.pro.yearly"])
        XCTAssertEqual(c.said, [ProCopy.purchased])
    }

    func testALapsedAccountMayBuyAgain() async {
        let c = Calls()
        await handler(c, phase: { .signedIn }, facts: facts(plan: .lapsed(endedOn: nil, source: "apple"))).receive(monthly)
        XCTAssertEqual(c.bought, ["dev.rivolt.app.pro.monthly"])
    }

    func testNotSignedInHoldsThenContinuesAfterSignIn() async {
        let c = Calls()
        var signedIn = false
        let h = handler(c, phase: { signedIn ? .signedIn : .waiting }, facts: facts())
        await h.receive(monthly)
        XCTAssertEqual(c.bought, [])
        XCTAssertEqual(c.said, [])
        XCTAssertEqual(h.held, monthly)
        await h.resume()   // still signed out: nothing happens, and it is still held
        XCTAssertEqual(h.held, monthly)
        signedIn = true
        await h.resume()
        XCTAssertEqual(c.bought, ["dev.rivolt.app.pro.monthly"])
        XCTAssertNil(h.held)
        await h.resume()   // nothing held any more: never a second purchase
        XCTAssertEqual(c.bought.count, 1)
    }

    func testAnAccountThatAlreadyHasProIsNeverCharged() async {
        for plan in [PlanState.pro(source: "apple", periodEnd: nil), .pro(source: "founding", periodEnd: nil), .cancelled(source: "apple", until: nil), .paymentFailed(source: "stripe", until: nil)] {
            let c = Calls()
            await handler(c, phase: { .signedIn }, facts: facts(plan: plan)).receive(yearly)
            XCTAssertEqual(c.bought, [], "\(plan)")
            XCTAssertEqual(c.said, [PromotedLogic.alreadyPro], "\(plan)")
        }
    }

    func testPaidViaStripeIsNeverCharged() async {
        let c = Calls()
        await handler(c, phase: { .signedIn }, facts: facts(stripe: true)).receive(yearly)
        XCTAssertEqual(c.bought, [])
        XCTAssertEqual(c.said, [PromotedLogic.alreadyPro])
    }

    func testBillingOffOrNoStoreKitOnTheServerSaysSo() async {
        for f in [facts(billing: false, plan: .off), facts(billing: nil, plan: .off), facts(iap: false)] {
            let c = Calls()
            await handler(c, phase: { .signedIn }, facts: f).receive(monthly)
            XCTAssertEqual(c.bought, [])
            XCTAssertEqual(c.said, [PromotedLogic.unavailable])
        }
    }

    func testTheDemoNeverBuys() async {
        let c = Calls()
        let h = handler(c, phase: { .demo }, facts: facts())
        await h.receive(yearly)
        XCTAssertEqual(c.bought, [])
        XCTAssertEqual(c.said, [PromotedLogic.demo])
        XCTAssertNil(h.held)
    }

    func testAnAccountThatOwesTheTermsIsNotChargedAndIsToldWhy() async {
        let c = Calls()
        var f = facts(); f.termsRequired = true
        await handler(c, phase: { .signedIn }, facts: f).receive(yearly)
        XCTAssertEqual(c.bought, [])
        XCTAssertEqual(c.said, [PromotedLogic.termsFirst])
        // Pro already on says so first: nothing about Terms.
        var pro = facts(plan: .pro(source: "apple", periodEnd: nil)); pro.termsRequired = true
        let d = Calls()
        await handler(d, phase: { .signedIn }, facts: pro).receive(yearly)
        XCTAssertEqual(d.said, [PromotedLogic.alreadyPro])
    }

    func testAnAccountThatCannotBeReadIsNotCharged() async {
        let c = Calls()
        await handler(c, phase: { .signedIn }, facts: nil).receive(yearly)
        XCTAssertEqual(c.bought, [])
        XCTAssertEqual(c.said, [PromotedLogic.couldNotCheck])
    }

    func testACancelSaysNothingAndAFailureSaysSo() async {
        let c = Calls()
        await handler(c, phase: { .signedIn }, facts: facts(), buyError: StoreError.cancelled).receive(yearly)
        XCTAssertEqual(c.said, [])
        await handler(c, phase: { .signedIn }, facts: facts(), buyError: StoreError.pending).receive(yearly)
        XCTAssertEqual(c.said, [ProCopy.pending])
    }

    func testTheSourceFeedsTheHandlerFromLaunch() async {
        let c = Calls()
        struct Two: PromotedIntentSource {
            let a: PromotedIntent, b: PromotedIntent
            func intents() -> AsyncStream<PromotedIntent> { AsyncStream { $0.yield(a); $0.yield(b); $0.finish() } }
        }
        let h = handler(c, phase: { .signedIn }, facts: facts())
        await h.start(Two(a: monthly, b: yearly)).value
        XCTAssertEqual(c.bought, ["dev.rivolt.app.pro.monthly", "dev.rivolt.app.pro.yearly"])
    }

    // MARK: The same flow as an in-app purchase, with the real products of the StoreKit configuration

    private struct Recorder { var reported: [String] = [] }

    private final class Race: @unchecked Sendable {
        private let lock = NSLock()
        private var done = false
        func first(_ body: () -> Void) { lock.lock(); defer { lock.unlock() }; if !done { done = true; body() } }
    }

    /// True when the purchase finished (a failed purchase throws), false when it had not answered after `seconds`. The hung purchase is not cancelled (an await inside StoreKit may not honour that); it is left behind.
    private static func purchaseOrTimeOut(_ purchasing: StorePurchasing, _ id: String, seconds: Double) async throws -> Bool {
        try await withCheckedThrowingContinuation { (c: CheckedContinuation<Bool, Error>) in
            let race = Race()
            Task { do { try await purchasing.purchase(productID: id); race.first { c.resume(returning: true) } } catch { race.first { c.resume(throwing: error) } } }
            Task { try? await Task.sleep(nanoseconds: UInt64(seconds * 1_000_000_000)); race.first { c.resume(returning: false) } }
        }
    }

    func testIntentsForBothProductsBuyThroughTheStoreKitTestEnvironment() async throws {
        let url = try XCTUnwrap(Bundle(for: PromotedPurchaseTests.self).url(forResource: "Rivolt", withExtension: "storekit"))
        for id in ["dev.rivolt.app.pro.monthly", "dev.rivolt.app.pro.yearly"] {
            let session = try SKTestSession(contentsOf: url)
            session.resetToDefaultState()
            session.disableDialogs = true
            session.clearTransactions()
            final class Box: @unchecked Sendable { var reported: [String] = [] }
            let box = Box()
            let token = UUID()
            let purchasing = StorePurchasing(gateway: StoreKit2Gateway(), productIDs: ["dev.rivolt.app.pro.monthly", "dev.rivolt.app.pro.yearly"],
                                             accountToken: token, report: { box.reported.append($0) })
            // The first purchase on a freshly created simulator can hang inside StoreKit's test daemon (CI: 43 minutes, then the job's
            // limit; the same test passes in under a second on the second run). Bound it and skip, so one stuck purchase cannot hold the suite.
            let finished = try await Self.purchaseOrTimeOut(purchasing, id, seconds: 30)
            try XCTSkipUnless(finished, "the StoreKit test session did not answer within 30 s (cold simulator)")
            XCTAssertEqual(box.reported.count, 1, id)
            XCTAssertEqual(session.allTransactions().filter { $0.productIdentifier == id }.count, 1, id)
            // The purchase carries the account's token, as the server requires.
            guard case .verified(let t)? = await Transaction.latest(for: id) else { return XCTFail("no verified transaction for \(id)") }
            XCTAssertEqual(t.appAccountToken, token, id)
        }
    }

    func testAnIntentForAProductTheServerDoesNotSellBuysNothing() async throws {
        let url = try XCTUnwrap(Bundle(for: PromotedPurchaseTests.self).url(forResource: "Rivolt", withExtension: "storekit"))
        let session = try SKTestSession(contentsOf: url)
        session.resetToDefaultState(); session.disableDialogs = true; session.clearTransactions()
        let purchasing = StorePurchasing(gateway: StoreKit2Gateway(), productIDs: ["dev.rivolt.app.pro.monthly"], accountToken: UUID(), report: { _ in })
        do {
            let finished = try await Self.purchaseOrTimeOut(purchasing, "dev.rivolt.app.pro.yearly", seconds: 30)
            try XCTSkipUnless(finished, "the StoreKit test session did not answer within 30 s (cold simulator)")
            XCTFail("bought")
        } catch let skip as XCTSkip { throw skip } catch { XCTAssertEqual(error as? StoreError, .productMissing) }
    }
}
