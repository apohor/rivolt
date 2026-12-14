import XCTest
@testable import Rivolt

/// The Pro-only model on the iPhone (docs/PRO_ONLY_MODEL.md sections 5 and 6): the phase fields of /api/auth/me, the plan states, the banners and
/// the paused view's pieces, against the same fixtures the Go test decodes into the server's own type (internal/api/now_ios_fixture_test.go).
final class ProOnlyModelTests: XCTestCase {
    private func d(_ s: String) -> Date { JSON.parseDate(s)! }
    private func cal(_ s: String) -> Date { PlanLogic.calendarDate(s)! }
    private func me(_ name: String) throws -> AuthUser { try Fixture.decode(AuthUser.self, name) }
    private func user(_ json: String) throws -> AuthUser { try JSON.decoder().decode(AuthUser.self, from: Data(json.utf8)) }

    /// Every fixture the app had before the model: none carries a phase, and nothing about them changes.
    private let olderFixtures = ["me", "me_plan_free", "me_plan_free_planner_pro", "me_plan_trial", "me_plan_founding", "me_plan_subscriber", "me_plan_apple",
                                 "me_plan_apple_and_stripe", "me_plan_lapsed", "me_plan_cancelled", "me_plan_grace", "me_plan_billing_off_manage",
                                 "me_plan_free_bearer_billing_off"]

    // MARK: Decoding

    func testThePhaseFieldsDecodeAndAreAbsentOnAnOlderServer() throws {
        let trial = try me("me_plan_phase_trial")
        XCTAssertEqual(trial.planPhase, "trial")
        XCTAssertEqual(trial.planTrialEnds, d("2027-01-05T18:00:00Z"))
        XCTAssertNil(trial.planTrialGraceEnds)
        XCTAssertNil(trial.recordingPaused)
        let grace = try me("me_plan_phase_grace")
        XCTAssertEqual(grace.planPhase, "grace")
        XCTAssertEqual(grace.planTrialGraceEnds, d("2026-12-18T18:00:00Z"))
        let paused = try me("me_plan_phase_paused")
        XCTAssertEqual(paused.planPhase, "paused")
        XCTAssertEqual(paused.recordingPaused, true)
        for name in olderFixtures {
            let m = try me(name)
            XCTAssertNil(m.planPhase, name)
            XCTAssertNil(m.planTrialGraceEnds, name)
            XCTAssertNil(m.recordingPaused, name)
        }
    }

    // MARK: States

    func testEachPhaseIsItsOwnState() throws {
        XCTAssertEqual(PlanLogic.state(try me("me_plan_phase_trial")), .trial(endsOn: d("2027-01-05T18:00:00Z"), endsDay: "2027-01-05"))
        XCTAssertEqual(PlanLogic.state(try me("me_plan_phase_trial_unstarted")), .trial(endsOn: nil, endsDay: nil))
        XCTAssertEqual(PlanLogic.state(try me("me_plan_phase_grace")), .grace(endsDay: "2026-12-18", from: "trial"))
        XCTAssertEqual(PlanLogic.state(try me("me_plan_phase_grace_founding")), .grace(endsDay: "2027-11-24", from: "founding"))
        XCTAssertEqual(PlanLogic.state(try me("me_plan_phase_paused")), .paused(endedOn: cal("2026-12-04")))
        // recording_paused alone (no phase) is paused too, as on the web.
        XCTAssertEqual(PlanLogic.state(try user(#"{"username":"a","plan":"free","billing_enabled":true,"recording_paused":true}"#)), .paused(endedOn: nil))
    }

    func testAGrandfatheredFreeAccountAndEveryOlderAnswerLookExactlyAsBefore() throws {
        let free = try me("me_plan_free")
        let phaseFree = try me("me_plan_phase_free")
        XCTAssertEqual(PlanLogic.state(phaseFree), PlanLogic.state(free))
        XCTAssertEqual(PlanLogic.state(phaseFree), .free)
        XCTAssertEqual(ProCopy.card(PlanLogic.state(phaseFree))?.line, ProCopy.card(PlanLogic.state(free))?.line)
        XCTAssertFalse(PlanLogic.isPaused(phaseFree))
        // A "pro" phase is plain Pro.
        let pro = try user(#"{"username":"a","plan":"pro","plan_source":"stripe","billing_enabled":true,"plan_phase":"pro"}"#)
        XCTAssertEqual(PlanLogic.state(pro), .pro(source: "stripe", periodEnd: nil))
        for name in olderFixtures {
            let state = PlanLogic.state(try me(name))
            XCTAssertNil(ProCopy.trialBanner(state), name)
            XCTAssertNil(ProCopy.trialGraceBanner(state), name)
            XCTAssertFalse(PlanLogic.isPaused(try me(name)), name)
            switch state {
            case .trial, .grace, .paused: XCTFail("\(name) read as a Pro-only phase")
            default: break
            }
        }
    }

    func testBillingOffShowsNoPlanButAPausedAccountIsStillPaused() throws {
        // As on the web, a build that sells nothing shows no plan screen; the paused view still stands in for the data screens, whose routes answer 402.
        let paused = try user(#"{"username":"a","plan":"free","billing_enabled":false,"plan_phase":"paused","recording_paused":true}"#)
        XCTAssertEqual(PlanLogic.state(paused), .off)
        XCTAssertTrue(PlanLogic.isPaused(paused))
        let trial = try user(#"{"username":"a","plan":"pro","plan_source":"trial","billing_enabled":false,"plan_phase":"trial"}"#)
        XCTAssertEqual(PlanLogic.state(trial), .off)
        XCTAssertFalse(PlanLogic.isPaused(trial))
        XCTAssertFalse(PlanLogic.isPaused(nil))
        XCTAssertFalse(PlanLogic.isPaused(try user(#"{"username":"a","plan":"pro","plan_source":"demo","billing_enabled":true,"plan_phase":"paused"}"#)))
    }

    // MARK: The trial countdown, by UTC calendar day

    func testTheTrialCountsDownByUTCDateLikeTheWeb() {
        let end = d("2027-01-05T18:00:00Z")
        XCTAssertEqual(PlanLogic.trialDaysLeft(endsOn: end, endsDay: "2027-01-05", now: d("2026-12-31T23:30:00Z")), 5)
        // Late on the 4th in UTC is still one day, early on the 5th is the last day, whatever the device's zone.
        XCTAssertEqual(PlanLogic.trialDaysLeft(endsOn: end, endsDay: "2027-01-05", now: d("2027-01-04T23:59:00Z")), 1)
        XCTAssertEqual(PlanLogic.trialDaysLeft(endsOn: end, endsDay: "2027-01-05", now: d("2027-01-05T00:01:00Z")), 0)
        XCTAssertEqual(PlanLogic.trialDaysLeft(endsOn: end, endsDay: "2027-01-05", now: d("2027-01-06T12:00:00Z")), 0, "never negative")
        XCTAssertEqual(PlanLogic.trialDaysLeft(endsOn: end, endsDay: nil, now: d("2026-12-31T23:30:00Z")), 5, "the UTC day of the instant when no day is given")
        XCTAssertNil(PlanLogic.trialDaysLeft(endsOn: nil, endsDay: nil))
        XCTAssertEqual(PlanLogic.utcDay(d("2027-01-05T00:30:00+02:00")), "2027-01-04")
    }

    func testTheTrialBannerShowsOnlyInTheLastSevenDays() throws {
        let state = PlanLogic.state(try me("me_plan_phase_trial"))
        XCTAssertNil(ProCopy.trialBanner(state, now: d("2026-12-28T12:00:00Z")), "8 days left: card only")
        XCTAssertEqual(ProCopy.trialBanner(state, now: d("2026-12-29T12:00:00Z")), "Your Pro trial ends in 7 days. Subscribe to keep recording your truck.")
        XCTAssertEqual(ProCopy.trialBanner(state, now: d("2027-01-04T08:00:00Z")), "Your Pro trial ends in 1 day. Subscribe to keep recording your truck.")
        XCTAssertEqual(ProCopy.trialBanner(state, now: d("2027-01-05T08:00:00Z")), "Your Pro trial ends today. Subscribe to keep recording your truck.")
        XCTAssertNil(ProCopy.trialBanner(PlanLogic.state(try me("me_plan_phase_trial_unstarted"))), "not started: no countdown")
        XCTAssertNil(ProCopy.trialGraceBanner(state))
    }

    func testTheTrialCard() throws {
        let state = PlanLogic.state(try me("me_plan_phase_trial"))
        let far = try XCTUnwrap(ProCopy.card(state, now: d("2026-12-14T12:00:00Z")))
        XCTAssertEqual(far.title, "Rivolt Pro trial: 22 days left")
        XCTAssertEqual(far.line, "No card needed; nothing is charged. The trial ends January 5, 2027.")
        XCTAssertEqual(ProCopy.card(state, now: d("2027-01-04T12:00:00Z"))?.title, "Rivolt Pro trial: 1 day left")
        XCTAssertEqual(ProCopy.card(state, now: d("2027-01-05T12:00:00Z"))?.title, "Rivolt Pro trial: ends today")
        let unstarted = try XCTUnwrap(ProCopy.card(PlanLogic.state(try me("me_plan_phase_trial_unstarted"))))
        XCTAssertEqual(unstarted.title, "Rivolt Pro trial")
        XCTAssertEqual(unstarted.line, "Your 30 days start when you connect your Rivian vehicle. No card is needed and nothing is charged.")
        // No word about buying anywhere else (App Store rules): the iPhone card never mentions the web or a link.
        for t in [far.title, far.line, unstarted.line, ProCopy.trialAppleCharge] {
            XCTAssertFalse(t.lowercased().contains("web"), t)
            XCTAssertFalse(t.contains("rivolt.dev"), t)
            XCTAssertFalse(t.contains("http"), t)
        }
        XCTAssertEqual(ProCopy.trialAppleCharge, "Apple charges you today; your trial days are not added on.")
    }

    func testTheGraceBannerAndCard() throws {
        let grace = PlanLogic.state(try me("me_plan_phase_grace"))
        XCTAssertEqual(ProCopy.trialGraceBanner(grace), "Your trial has ended. Recording stops on December 18, 2026 unless you subscribe. Nothing is deleted.")
        XCTAssertEqual(ProCopy.card(grace)?.title, "Your trial has ended")
        XCTAssertEqual(ProCopy.card(grace)?.line, "Recording stops on December 18, 2026 unless you subscribe. Nothing is deleted either way.")
        let founding = PlanLogic.state(try me("me_plan_phase_grace_founding"))
        XCTAssertEqual(ProCopy.trialGraceBanner(founding), "Your free year has ended. Recording stops on November 24, 2027 unless you subscribe. Nothing is deleted.")
        XCTAssertEqual(ProCopy.trialGraceBanner(.grace(endsDay: nil, from: "grant")), "Your Pro has ended. Recording stops at the end of the week unless you subscribe. Nothing is deleted.")
        XCTAssertNil(ProCopy.trialBanner(grace))
        // After a subscription ends (stripe or apple), the account gets the same grace, and the words say the subscription ended.
        for source in ["stripe", "apple"] {
            let paid = PlanLogic.state(try user(#"{"username":"a","plan":"pro","plan_source":"\#(source)","billing_enabled":true,"plan_phase":"grace","plan_trial_grace_ends":"2026-12-18T18:00:00Z"}"#))
            XCTAssertEqual(paid, .grace(endsDay: "2026-12-18", from: "paid"), source)
            XCTAssertEqual(ProCopy.trialGraceBanner(paid), "Your subscription has ended. Recording stops on December 18, 2026 unless you subscribe. Nothing is deleted.", source)
            XCTAssertEqual(ProCopy.card(paid)?.title, "Your subscription has ended", source)
        }
    }

    func testThePausedWords() throws {
        let paused = PlanLogic.state(try me("me_plan_phase_paused"))
        XCTAssertEqual(ProCopy.pausedLine, "Recording is paused. Your history is kept; subscribe and recording resumes and everything shows again.")
        // The paused view's body sits under the "Recording is paused" title: it does not say it again.
        XCTAssertEqual(ProCopy.pausedBody, "Your history is kept. Subscribe and recording resumes and everything shows again.")
        XCTAssertFalse(ProCopy.pausedBody.contains(ProCopy.pausedTitle))
        let card = try XCTUnwrap(ProCopy.card(paused))
        XCTAssertEqual(card.title, "Recording is paused")
        XCTAssertTrue(card.line.contains("Your history is kept."))
        XCTAssertTrue(card.line.contains("Export and deletion stay free"))
        XCTAssertNil(ProCopy.trialBanner(paused))
        XCTAssertNil(ProCopy.trialGraceBanner(paused))
        // The Pro sheet in these phases never calls recording free.
        XCTAssertFalse(ProCopy.includedProOnly.joined(separator: " ").lowercased().contains("free, on every plan: recording"))
        XCTAssertTrue(ProCopy.includedProOnly.first?.hasPrefix("Recording your truck") == true)
        XCTAssertTrue(ProCopy.includedProOnly.last?.contains("demo truck") == true)
    }

    // MARK: What the other plan readers make of the phases

    func testWidgetsLockOnlyWhenPausedAndATrialCanBuy() throws {
        XCTAssertEqual(WidgetGate.lockedBy(try me("me_plan_phase_paused")), true)
        XCTAssertEqual(WidgetGate.lockedBy(try me("me_plan_phase_trial")), false)
        XCTAssertEqual(WidgetGate.lockedBy(try me("me_plan_phase_grace")), false)
        XCTAssertEqual(WidgetGate.lockedBy(try me("me_plan_phase_free")), WidgetGate.lockedBy(try me("me_plan_free")))
        XCTAssertFalse(PromotedLogic.hasPro(.trial(endsOn: nil, endsDay: nil)), "a trial is not a subscription: the App Store purchase goes ahead")
        XCTAssertFalse(PromotedLogic.hasPro(.grace(endsDay: nil, from: "trial")))
        XCTAssertFalse(PromotedLogic.hasPro(.paused(endedOn: nil)))
    }

    func testA402IsSubscribeWordingNeverAnErrorNumber() {
        let paused = APIError.server(status: 402, message: "pro_required")
        XCTAssertEqual(UserFacingError.words(paused), ProLimit.proRequired.text())
        XCTAssertFalse(UserFacingError.words(paused).contains("402"))
        XCTAssertEqual(ProLimit.of(paused), .proRequired)
        XCTAssertEqual(VehicleDiscoveryState.notice(forRefresh: paused), ProCopy.connectNeedsPro)
        XCTAssertEqual(VehicleDiscoveryState.notice(forRefresh: APIError.server(status: 429, message: "x")), VehicleDiscoveryState.limitedNotice)
    }

    func testSharedLinkRows() throws {
        struct Answer: Decodable { let links: [TripShareLink] }
        let links = try Fixture.decode(Answer.self, "trip_shares_live").links
        XCTAssertEqual(links.count, 2)
        XCTAssertEqual(SharedLinksLogic.label(links[0]), "Sample weekend trip")
        XCTAssertEqual(SharedLinksLogic.label(links[1]), "Trip", "a link with no title")
        XCTAssertNil(links[0].expiresAt)
        XCTAssertEqual(SharedLinksLogic.url(server: URL(string: "https://rivolt.test")!)?.absoluteString, "https://rivolt.test/")
        // After a turn-off the server's list shows; if it could not be read again, the old list without that link.
        let after = try Fixture.decode(Answer.self, "trip_shares_live_after_off").links
        XCTAssertEqual(SharedLinksLogic.after(turningOff: links[0].id, old: links, reread: after), after)
        XCTAssertEqual(SharedLinksLogic.after(turningOff: links[0].id, old: links, reread: nil)?.map(\.id), [links[1].id])
        XCTAssertNil(SharedLinksLogic.after(turningOff: "x", old: nil, reread: nil))
    }
}

// MARK: The client: the 402 handler and the trip-link calls

private final class PausedStub: URLProtocol {
    nonisolated(unsafe) static var answers: [String: (Int, String)] = [:]
    nonisolated(unsafe) static var seen: [String] = []
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        let key = "\(request.httpMethod ?? "GET") \(request.url!.path)"
        Self.seen.append(key)
        let (status, file) = Self.answers[key] ?? (404, "")
        let body = file.isEmpty ? Data(#"{"error":"not found"}"#.utf8) : ((try? Fixture.data(file)) ?? Data())
        let resp = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!
        client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: status == 204 ? Data() : body)
        client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}

private struct PausedToken: TokenStore {
    func token(for server: URL) throws -> String? { "tok" }
    func setToken(_ token: String, for server: URL) throws {}
    func deleteToken(for server: URL) throws {}
}

private final class Flag: @unchecked Sendable { var hits = 0 }

final class ProOnlyClientTests: XCTestCase {
    private func client() -> APIClient {
        let c = URLSessionConfiguration.ephemeral
        c.protocolClasses = [PausedStub.self]
        return APIClient(baseURL: URL(string: "https://rivolt.test")!, tokens: PausedToken(), session: URLSession(configuration: c))
    }

    override func setUp() { PausedStub.answers = [:]; PausedStub.seen = [] }

    func testAPausedRefusalCallsTheHandlerAndAnyOther402DoesNot() async throws {
        let api = client()
        let flag = Flag()
        await api.setRecordingPausedHandler { flag.hits += 1 }
        PausedStub.answers["GET /api/vehicles"] = (402, "err_pro_required_paused")
        do { _ = try await api.vehicles(); XCTFail("a 402 is an error") } catch APIError.server(402, "pro_required", _) {} catch { XCTFail("\(error)") }
        XCTAssertEqual(flag.hits, 1)
        // A free-tier limit (no reason) and a connect refusal keep today's handling: no paused view.
        PausedStub.answers["GET /api/vehicles"] = (402, "err_pro_required")
        _ = try? await api.vehicles()
        PausedStub.answers["GET /api/vehicles"] = (402, "err_pro_required_connect")
        _ = try? await api.vehicles()
        XCTAssertEqual(flag.hits, 1)
    }

    func testTheLiveLinksAreRead() async throws {
        let api = client()
        PausedStub.answers["GET /api/trips/shares"] = (200, "trip_shares_live")
        let links = try await api.liveTripShares()
        XCTAssertEqual(links?.map(\.id), ["00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2"])
        // Where the server has no trip links: nothing to show, not an error.
        PausedStub.answers["GET /api/trips/shares"] = (404, "")
        let none = try await api.liveTripShares()
        XCTAssertNil(none)
    }

    func testALinkIsTurnedOffByItsID() async throws {
        let api = client()
        let id = "00000000-0000-4000-8000-0000000000a1"
        PausedStub.answers["DELETE /api/trips/shares/\(id)"] = (204, "")
        try await api.revokeTripShare(id: id)
        XCTAssertEqual(PausedStub.seen.last, "DELETE /api/trips/shares/\(id)")
        // Already off, or not this account's: a 404, which the paused view treats as done and reads the list again.
        do { try await api.revokeTripShare(id: "00000000-0000-4000-8000-0000000000ff"); XCTFail("a 404 is an error here") } catch APIError.server(404, _, _) {}
    }
}

/// Reading `me` sets and lifts the paused view; an answer without plan fields leaves it as it was.
@MainActor
final class ProOnlyStateTests: XCTestCase {
    func testReadingMeSetsAndLiftsPaused() async throws {
        let c = URLSessionConfiguration.ephemeral
        c.protocolClasses = [PausedStub.self]
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "pro-only-\(UUID().uuidString)"))
        let s = AppState(tokens: PausedToken(), defaults: defaults, session: URLSession(configuration: c))
        XCTAssertFalse(s.recordingPaused)
        PausedStub.answers = ["GET /api/auth/me": (200, "me_plan_phase_paused")]
        _ = try await s.readMe()
        XCTAssertTrue(s.recordingPaused)
        XCTAssertEqual(s.lastMe?.planPhase, "paused", "the Home banner reads the plan from here")
        PausedStub.answers = [:]
        _ = try? await s.readMe()
        XCTAssertTrue(s.recordingPaused, "a failed read changes nothing")
        PausedStub.answers = ["GET /api/auth/me": (200, "me_plan_subscriber")]
        _ = try await s.readMe()
        XCTAssertFalse(s.recordingPaused, "subscribed: the data screens are back")
        PausedStub.answers = ["GET /api/auth/me": (200, "me_plan_phase_grace")]
        _ = try await s.readMe()
        XCTAssertFalse(s.recordingPaused)
    }
}
