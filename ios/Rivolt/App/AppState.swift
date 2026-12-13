import Foundation
import Observation
import UIKit
import WidgetKit

/// Global app state. Owns the `APIClient` (so every view talks to the same
/// server with the same token store) and the current authenticated user.
///
/// The three legal UI phases are represented by `Phase` rather than a pair of
/// optional booleans: that makes the root view a single `switch` and prevents
/// the "not-yet-loaded vs. logged-out" ambiguity.
@MainActor
@Observable
final class AppState {
    enum Phase: Equatable {
        /// Haven't asked the server yet whether the stored token is still
        /// valid. A splash instead of the sign-in screen avoids a flash of it
        /// on every cold launch.
        case bootstrapping
        case loggedOut
        case loggedIn(username: String)
        /// The demo truck: the sample account, read only, held in memory (no sign-in, no token). See `DemoMode`.
        case demo
    }

    /// What the server said about signing in from the app, so the sign-in button
    /// can say it can't work before it is tapped. `unknown` (not asked yet, or no
    /// answer) leaves the button enabled: tapping it checks again and says why.
    enum SignInStatus: Equatable {
        case unknown
        case available
        case unavailable(SignInError)

        var unavailableReason: SignInError? {
            if case .unavailable(let e) = self { return e }
            return nil
        }

        /// From the server's `/api/app/config` answer (or the lack of one).
        static func from(_ result: Result<AppConfig, Error>, appBuild: Int) -> SignInStatus {
            switch result {
            case .success(let config):
                switch config.verdict(appBuild: appBuild) {
                case .ready: return .available
                case .noAppSignIn: return .unavailable(.notOnThisServer)
                case .notRivolt: return .unavailable(.notRivolt)
                case .appTooOld: return .unavailable(.updateApp)
                }
            case .failure(let error):
                switch error {
                case APIError.server(404, _, _): return .unavailable(.notOnThisServer)
                case APIError.decoding: return .unavailable(.notRivolt)
                default: return .unknown
                }
            }
        }
    }

    private(set) var phase: Phase = .bootstrapping {
        didSet {
            if case .loggedIn = phase {} else { termsRequired = false }
            DisplayUnits.demo = phase == .demo
        }
    }
    /// A line the sign-in screen shows once, after the session ended in a way the person should be told about (the account deleted on the web).
    private(set) var signInNotice: String?
    /// Set when the person was sent to the web to delete the account: the next time the app is in front, it checks whether they did.
    private var awaitingDeletion = false
    /// True while the server says the current Terms must be accepted before it answers data routes (accepted in the app, TermsUpdatedView).
    private(set) var termsRequired = false
    /// The version of the Terms to accept (a date, like "2026-10-23"), when the server said.
    private(set) var termsVersion: String?
    /// The version this account accepted before, while a newer one must be accepted (nil for a new account): "updated" wording.
    private(set) var termsAcceptedBefore: String?
    /// The account the demo was opened from, when it was opened from one (see `enterDemoFromAccount`).
    private var resumeAfterDemo: String?
    /// What the Connection details screen shows: the last two reads' outcomes and the newest frame, in memory only.
    let connection = ConnectionDiagnostics()
    private(set) var signInStatus: SignInStatus = .unknown
    /// The server this app signs in to: rivolt.dev unless the user chose
    /// another under "Other server". Persisted across launches.
    private(set) var serverURL: URL
    /// The client the screens read through: the signed-in one, or the demo's while the demo truck is open.
    private(set) var client: APIClient
    private let session: URLSession?
    /// The planner's Radar button for this session and server (what the server advertises, whether it is on, the newest frame).
    let radar = RadarModel()
    /// The planner's forecast radar (design key plan_forecast_map, Pro): what the server offers and where the scrubber is.
    let forecast = ForecastRadarModel()
    private let signedInClient: APIClient
    let tokens: TokenStore
    /// Notifications on this iPhone (the Apple token, permission, the switches).
    let notifications: NotificationManager
    /// The charging Live Activity (started by the app while charging, with the person's switch on).
    let liveActivity: LiveActivityManager
    /// The Activity map's drives and charges (coordinates, in memory only): dropped on sign-out and on another server.
    let activityMap = ActivityMapModel()
    /// Activity → Efficiency's figures (aggregates, in memory only): dropped with the Activity map.
    let efficiency = EfficiencyModel()
    /// What this phone remembers for the App Store rating prompt (open days, last prompted version).
    private let ratingStore: RatingPromptStore
    /// The seam that asks the system for a review; a StoreKit one in the app, a spy in tests.
    var reviewRequester: ReviewRequester

    private static let serverDefaultsKey = "rivolt.server_url"
    /// The time scope Now, Activity and Truck share (the web's picker: Day, Week, Month or Custom, with This year and All time inside
    /// Custom), remembered on this phone. Money keeps its own month.
    private(set) var period: Period
    /// Whether this phone has a saved choice (a first visit has none: Activity then opens on the last 30 days, the others on this month).
    private(set) var hasSavedPeriod: Bool
    private let periodDefaults: UserDefaults
    private static let periodDefaultsKey = "rivolt.period"

    /// What Activity shows: the saved choice, else the rolling last 30 days (the feed wants what is recent; on the 1st "this month" is empty).
    var activityPeriod: Period { hasSavedPeriod ? period : Period.last30(now: .now, calendar: .current) }

    func setPeriod(_ p: Period) {
        period = p
        hasSavedPeriod = true
        if let data = try? JSONEncoder().encode(p.stored(now: .now, calendar: .current)) {
            periodDefaults.set(data, forKey: Self.periodDefaultsKey)
        }
    }

    /// The scaffold's old key (a hard-coded self-hosted host); dropped.
    private static let legacyServerDefaultsKey = "rivolt.api_base_url"

    init(tokens: TokenStore = KeychainTokenStore(), defaults: UserDefaults = .standard, notifications: NotificationManager? = nil, liveActivity: LiveActivityManager? = nil,
         session: URLSession? = nil, ratingStore: RatingPromptStore? = nil, reviewRequester: ReviewRequester? = nil) {
        self.ratingStore = ratingStore ?? RatingPromptStore(defaults: defaults)
        self.reviewRequester = reviewRequester ?? StoreKitReviewRequester()
        defaults.removeObject(forKey: Self.legacyServerDefaultsKey)
        #if DEBUG && QA_SIGNIN
        QASignIn.apply(tokens: tokens, defaults: defaults, serverKey: Self.serverDefaultsKey)
        #endif
        let stored = defaults.string(forKey: Self.serverDefaultsKey).flatMap { try? ServerURL.normalize($0) }
        let server = stored ?? ServerURL.default
        self.serverURL = server
        self.periodDefaults = defaults
        self.hasSavedPeriod = defaults.data(forKey: Self.periodDefaultsKey).flatMap { try? JSONDecoder().decode(Period.Stored.self, from: $0) } != nil
        self.period = defaults.data(forKey: Self.periodDefaultsKey).flatMap { try? JSONDecoder().decode(Period.Stored.self, from: $0) }
            .map { Period($0, now: .now, calendar: .current) } ?? Period(containing: .now, calendar: .current)
        self.tokens = tokens
        self.notifications = notifications ?? NotificationManager.shared
        self.liveActivity = liveActivity ?? LiveActivityManager.shared
        self.session = session
        let signedIn = APIClient(baseURL: server, tokens: tokens, session: session)
        self.client = signedIn
        self.signedInClient = signedIn
        // A data route's 403 raises the gate at once, then `me` says which version and whether one was accepted before (the screen's words and its
        // Continue need them).
        Task { await signedIn.setTermsRequiredHandler { [weak self] in Task { @MainActor in self?.termsRequired = true; await self?.recheckTerms() } } }
    }

    var isDemo: Bool { phase == .demo }

    /// The server the maps draw their tiles from, and the token they send: the signed-in server and its token, or, in the demo, the
    /// demo server's open tile archive with no token (the signed-in server would refuse the demo's anonymous tile requests).
    var mapServer: URL { isDemo ? DemoMode.baseURL : serverURL }
    var mapToken: String? { isDemo ? nil : (try? tokens.token(for: serverURL)) ?? nil }

    /// Opens the demo truck from the sign-in screen. Nothing is stored and nothing is registered: no token, no notification permission,
    /// no widget or Live Activity.
    func enterDemo() {
        guard phase == .loggedOut else { return }
        resumeAfterDemo = nil
        client = APIClient.demo(session: session)
        // The demo reads its own radar: what a signed-in session learned of the signed-in one (a probe answers once) is dropped.
        radar.reset(); forecast.reset()
        phase = .demo
        // The demo server's design keys, not the ones the last server gave: the demo shows what prod's iPhone shows.
        Task { await refreshDesignPreview() }
    }

    /// The sample truck for someone signed in who has no truck yet. The account stays signed in underneath (nothing of it is used
    /// while the demo is open); leaving the demo returns to it.
    func enterDemoFromAccount() {
        guard case .loggedIn(let username) = phase else { return }
        resumeAfterDemo = username
        client = APIClient.demo(session: session)
        // The demo reads its own radar: what a signed-in session learned of the signed-in one (a probe answers once) is dropped.
        radar.reset(); forecast.reset()
        phase = .demo
        // The demo server's design keys, not the ones the last server gave: the demo shows what prod's iPhone shows.
        Task { await refreshDesignPreview() }
    }

    /// True while the demo was opened from a signed-in account: its way out leads back there, not to the sign-in screen.
    var demoResumesAccount: Bool { resumeAfterDemo != nil }

    /// Leaves the demo, forgetting everything it held in memory: back to the account it was opened from, or to the sign-in screen.
    func leaveDemo() {
        guard phase == .demo else { return }
        client = signedInClient
        Task { await refreshDesignPreview() }
        MapNetwork.reset()
        radar.reset(); forecast.reset()
        activityMap.clear()
        efficiency.clear()
        if let username = resumeAfterDemo {
            resumeAfterDemo = nil
            phase = .loggedIn(username: username)
            Task { _ = try? await readMe() }
        } else {
            phase = .loggedOut
        }
    }

    // MARK: In-App Purchase (Pro 6)

    private var storeUpdates: Task<Void, Never>?

    /// What the paywall buys with: StoreKit when this server has purchases set up and the account id is known, otherwise nothing (the paywall
    /// says purchases aren't available). Never in the demo.
    func makePurchasing() async -> ProPurchasing {
        #if DEBUG
        // UI tests (`-uitest-fake-purchase`): a purchase that succeeds at once and marks the account as having bought Pro (see UITestFixtures.boughtPro).
        if ProcessInfo.processInfo.arguments.contains("-uitest-fake-purchase") { return UITestFakePurchasing() }
        #endif
        guard !isDemo, case .loggedIn = phase,
              let config = try? await client.appConfig(), let products = config.iap?.products,
              let me = try? await readMe(), StoreLogic.mayOffer(billingEnabled: me.billingEnabled, iapAvailable: config.purchasesAvailable, paidViaStripe: me.paidViaStripe),
              let token = StoreLogic.accountToken(me.userId) else { return UnavailablePurchasing() }
        let client = self.client
        return StorePurchasing(gateway: StoreKit2Gateway(), productIDs: products, accountToken: token, report: { try await client.reportAppleTransaction(signed: $0) })
    }

    /// Listens for transactions that arrive outside a purchase (renewals, Ask to Buy approved, another device) and reports them. Started
    /// once per sign-in; stopped on sign-out.
    func startStoreUpdates() async {
        storeUpdates?.cancel()
        storeUpdates = nil
        guard !isDemo, case .loggedIn = phase,
              let config = try? await client.appConfig(), config.purchasesAvailable, let products = config.iap?.products,
              let me = try? await readMe(), let token = StoreLogic.accountToken(me.userId) else { return }
        let client = self.client
        let purchasing = StorePurchasing(gateway: StoreKit2Gateway(), productIDs: products, accountToken: token, report: { try await client.reportAppleTransaction(signed: $0) })
        storeUpdates = StoreKit2Gateway.listen(purchasing: purchasing)
    }

    // MARK: Promoted purchase (App Store product page)

    /// A short answer to a purchase the App Store started, shown once (an alert on the root view).
    var promotedNotice: String?  // shown by `PromotedNoticePresenter` on top of whatever is open

    /// Acts on the purchases the App Store starts: held until sign-in, never a second subscription (see `PromotedLogic`).
    @ObservationIgnored lazy var promoted = PromotedPurchaseHandler(
        phase: { [unowned self] in
            if isDemo { return .demo }
            if case .loggedIn = phase { return .signedIn }
            return .waiting
        },
        facts: { [unowned self] in
            guard let config = try? await client.appConfig(), let me = try? await readMe() else { return nil }
            return PromotedFacts(billingEnabled: me.billingEnabled, iapAvailable: config.purchasesAvailable, paidViaStripe: me.paidViaStripe, plan: PlanLogic.state(me),
                                  termsRequired: me.terms?.isRequired ?? false)
        },
        buy: { [unowned self] id in
            #if DEBUG
            if ProcessInfo.processInfo.arguments.contains("-uitest-fake-purchase") { try await UITestFakePurchasing().purchase(yearly: id.hasSuffix("yearly")); _ = try? await readMe(); return }
            #endif
            let client = self.client
            guard let config = try? await client.appConfig(), let products = config.iap?.products,
                  let me = try? await readMe(), let token = StoreLogic.accountToken(me.userId) else { throw StoreError.notConfigured }
            let purchasing = StorePurchasing(gateway: StoreKit2Gateway(), productIDs: products, accountToken: token, report: { try await client.reportAppleTransaction(signed: $0) })
            try await purchasing.purchase(productID: id)
            // The plan now includes Pro: the widgets and screens read it again.
            _ = try? await readMe()
        },
        say: { [unowned self] in promotedNotice = $0 })

    @ObservationIgnored private var promotedTask: Task<Void, Never>?

    /// Starts listening for promoted purchases at app launch (once), before anyone has signed in.
    func startPromotedPurchases(source: PromotedIntentSource = StoreKitIntentSource()) {
        guard promotedTask == nil else { return }
        promotedTask = promoted.start(source)
    }

    func stopStoreUpdates() {
        storeUpdates?.cancel()
        storeUpdates = nil
    }

    // MARK: App Store rating prompt

    /// This build's marketing version (CFBundleShortVersionString), for the once-per-version self-limit.
    static var appVersion: String {
        (Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String) ?? ""
    }

    /// Records that the app was opened today while signed in (not the demo), so the prompt can wait for several separate
    /// days. Called on cold launch and when the app returns to the foreground.
    func recordAppOpenedDay() {
        guard case .loggedIn = phase, !isDemo else { return }
        ratingStore.recordOpenDayToday()
    }

    /// Asks the system for an App Store review if this is a genuine positive moment and the self-limits allow it. Called
    /// from the Activity feed once it has loaded the person's own real drives and charges — never on launch, never after
    /// a failure. The decision is `RatingPromptGate`; the call itself is the injected seam. Marks this version as
    /// prompted even if Apple shows nothing, so we don't ask again on the same version.
    func maybeRequestReview(hasVehicle: Bool, hasRecordedActivity: Bool) {
        let signedIn: Bool = { if case .loggedIn = phase { return true } else { return false } }()
        let inputs = RatingPromptGate.Inputs(
            isDemo: isDemo,
            isSignedIn: signedIn,
            hasVehicle: hasVehicle,
            hasRecordedActivity: hasRecordedActivity,
            recentFailureOrReauth: termsRequired,
            distinctOpenDays: ratingStore.distinctOpenDayCount,
            lastPromptedVersion: ratingStore.lastPromptedVersion,
            currentVersion: Self.appVersion)
        guard RatingPromptGate.shouldRequestReview(inputs) else { return }
        // Spend the once-per-version budget only if a request actually went out to StoreKit (e.g. not while backgrounded
        // with no active scene). Apple may still show nothing; that counts as asked.
        if reviewRequester.requestReview() {
            ratingStore.markPrompted(version: Self.appVersion)
        }
    }

    /// This build's number, compared with the server's `min_ios_build`.
    static var appBuild: Int {
        (Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String).flatMap(Int.init) ?? 0
    }

    #if DEBUG
    /// Tests only: put the app in the signed-in phase without a server round-trip.
    func setSignedInForTesting(username: String = "tester") { phase = .loggedIn(username: username) }
    #endif

    /// On cold launch: with a stored token for this server, ask who we are. A 200 lands on the home screen. A 401 (the session has
    /// ended), and any other answer that says the server will not have us, lands on sign-in with no error shown: an expired token is
    /// the expected case. A failure that will pass (no network, a timeout, a 5xx such as the maintenance page's 503 during a
    /// switchover, a 429) is not a sign-out: the splash says it is reconnecting and asks again, so a launch during a ~40 s switch
    /// lands on the home screen once it is over, with the same session.
    /// `wait` is for tests.
    func bootstrap(wait: @escaping @MainActor (Duration) async -> Void = { try? await Task.sleep(for: $0) }) async {
        let stored: String? = (try? tokens.token(for: serverURL)) ?? nil
        guard stored != nil else {
            phase = .loggedOut
            return
        }
        var attempt = 0
        while true {
            do {
                let me = try await readMe()
                // The person may have gone to sign-in from the reconnecting splash meanwhile; that choice stands.
                guard phase == .bootstrapping else { reconnecting = nil; return }
                reconnecting = nil
                phase = .loggedIn(username: me.username)
                recordAppOpenedDay()
                await refreshUnits(known: me.units)
                Task { await refreshDesignPreview() }
                await notifications.signedIn(server: client)
                liveActivity.attach(server: client)
                await startStoreUpdates()
                await promoted.resume()
                return
            } catch where APIError.isTransient(error) {
                guard phase == .bootstrapping, !Task.isCancelled else { reconnecting = nil; return }
                reconnecting = Self.reconnectingText(for: error)
                attempt += 1
                await wait(Self.bootstrapRetryDelay(for: error, attempt: attempt))
                guard phase == .bootstrapping, !Task.isCancelled else { reconnecting = nil; return }
            } catch {
                reconnecting = nil
                if phase == .bootstrapping { phase = .loggedOut }
                return
            }
        }
    }

    /// Set while a cold launch could not reach the server and is asking again: the splash shows it. nil otherwise.
    private(set) var reconnecting: String?

    /// From the reconnecting splash: stop waiting and show the sign-in screen (to switch server, say). The stored token is kept.
    func leaveReconnecting() {
        guard phase == .bootstrapping else { return }
        reconnecting = nil
        phase = .loggedOut
    }

    /// What the reconnecting splash says.
    nonisolated static func reconnectingText(for error: Error) -> String {
        if case APIError.server(503, "maintenance", _) = error { return "Rivolt is under maintenance. Reconnecting…" }
        return "Can't reach Rivolt. Reconnecting…"
    }

    /// How long to wait before asking again: the answer's Retry-After when it sent one, else 2, 4, 8, then 15 s. Never longer
    /// than 15 s: the maintenance page's Retry-After (120 s) is for a browser page, and a planned switch is over in about 40 s.
    nonisolated static func bootstrapRetryDelay(for error: Error, attempt: Int) -> Duration {
        let cap = 15
        if case APIError.server(_, _, let after?) = error { return .seconds(min(max(after, 1), cap)) }
        return .seconds(min(1 << min(max(attempt, 1), 4), cap))
    }

    #if DEBUG
    /// Screenshot previews keep their fixed sign-in state: nothing is asked of a server.
    private var previewLocked = false
    func setPreviewSignIn(_ status: SignInStatus) {
        signInStatus = status
        phase = .loggedOut
        previewLocked = true
    }
    #endif

    /// Asks the current server whether the app can sign in to it (the sign-in
    /// screen calls this when it appears and after switching server).
    func refreshSignInStatus() async {
        #if DEBUG
        if previewLocked { return }
        #endif
        let server = serverURL
        let result: Result<AppConfig, Error>
        do { result = .success(try await client.appConfig()) } catch { result = .failure(error) }
        guard server == serverURL else { return }
        signInStatus = SignInStatus.from(result, appBuild: Self.appBuild)
    }

    /// Checks an address typed under "Other server" and, if it's a Rivolt
    /// server this app can sign in to, switches to it.
    func useServer(_ raw: String) async throws -> AppConfig.Verdict {
        let url = try ServerURL.normalize(raw)
        let probe = APIClient(baseURL: url, tokens: tokens)
        let verdict: AppConfig.Verdict
        do {
            verdict = try await probe.appConfig().verdict(appBuild: Self.appBuild)
        } catch APIError.server(404, _, _) {
            verdict = .noAppSignIn
        } catch APIError.decoding {
            verdict = .notRivolt
        }
        if verdict == .ready || verdict == .noAppSignIn {
            // Another server: the widgets must not keep the old one's truck or numbers, nor the map its tiles.
            WidgetStore().clear()
            DisplayUnits.reset()
            WidgetCenter.shared.reloadAllTimelines()
            MapNetwork.reset()
            radar.reset(); forecast.reset()
            activityMap.clear()
            efficiency.clear()
            serverURL = url
            UserDefaults.standard.set(url.absoluteString, forKey: Self.serverDefaultsKey)
            await client.updateBaseURL(url)
            signInStatus = .unknown
            await refreshSignInStatus()
        }
        return verdict
    }

    /// Signs in to `serverURL` through the server's web sign-in (design §2):
    /// checks the server, then runs the browser step with `authenticator`. A
    /// cancel in the browser returns quietly; everything else that stops
    /// sign-in throws a `SignInError` for the sign-in screen.
    func signIn(with authenticator: WebAuthenticator) async throws {
        let config: AppConfig
        do {
            config = try await client.appConfig()
        } catch APIError.server(404, _, _) {
            throw SignInError.notOnThisServer
        }
        switch config.verdict(appBuild: Self.appBuild) {
        case .notRivolt: throw SignInError.notRivolt
        case .appTooOld: throw SignInError.updateApp
        case .noAppSignIn: throw SignInError.notOnThisServer
        case .ready: break
        }
        let server = serverURL
        let flow = SignInFlow(
            server: server,
            client: APIClient(baseURL: server, tokens: tokens),
            tokens: tokens,
            authenticator: authenticator,
            deviceName: UIDevice.current.name
        )
        let username: String
        do {
            username = try await flow.run()
        } catch SignInError.cancelled {
            return
        }
        // The token is stored for the server the sign-in started on; if the
        // setting changed meanwhile, stay signed out of the new one.
        guard serverURL == server else { return }
        phase = .loggedIn(username: username)
        await refreshUnits()
        Task { await refreshDesignPreview() }
        // The widgets were showing "sign in"; they can fetch now, and they need the plan to know which of them are free.
        _ = try? await readMe()
        WidgetCenter.shared.reloadAllTimelines()
        await notifications.signedIn(server: client)
        liveActivity.attach(server: client)
        await startStoreUpdates()
        await promoted.resume()
    }

    /// The person is being sent to the web page that deletes the account (Apple's 5.1.1(v) asks for a way to delete it from the app).
    /// The app never deletes anything itself: its token can't. Coming back to the app, `recheckAfterDeletion` looks.
    func accountDeletionStarted() { awaitingDeletion = true }

    /// After the web deletion page was opened, and the app is in front again: if the server no longer knows this session (deleting an
    /// account ends every session), the app signs out here, forgetting what it held, and the sign-in screen says why. Any other answer
    /// (still signed in, or the server unreachable) leaves things as they were and asks again next time.
    func recheckAfterDeletion() async {
        guard awaitingDeletion, case .loggedIn = phase else { return }
        do {
            _ = try await readMe()
        } catch APIError.server(let status, _, _) where status == 401 {
            awaitingDeletion = false
            await forgetSession(notice: "Signed out. If you deleted your account, it is gone.")
        } catch {
            return
        }
    }

    /// Ends this phone's session without asking the server (it has already ended it): the token, the notification registration
    /// and the widgets' and map's data all go, and the sign-in screen is shown with `notice`.
    private func forgetSession(notice: String) async {
        stopStoreUpdates()
        await liveActivity.stop()
        liveActivity.attach(server: nil)
        try? tokens.deleteToken(for: serverURL)
        WidgetStore().clear()
        DisplayUnits.reset()
        MapNetwork.reset()
        radar.reset(); forecast.reset()
        activityMap.clear()
        efficiency.clear()
        WidgetCenter.shared.reloadAllTimelines()
        signInNotice = notice
        phase = .loggedOut
    }

    func clearSignInNotice() { signInNotice = nil }

    /// The preview-only designs this server shows (`/api/config` features.design_preview); empty on prod, on a server that predates the
    /// field, and when the call fails.
    private(set) var designPreview: Set<String> = []

    /// Reads the keys again. A failed call leaves the keys the screens already have (it never blanks them); `retries` waits
    /// 2 s, then 6 s, and tries again, so one dropped call at launch doesn't leave the session on the classic screens.
    func refreshDesignPreview(retries: Bool = true) async {
        for wait in retries ? [0, 2, 6] : [0] {
            if wait > 0 { try? await Task.sleep(for: .seconds(wait)) }
            if let cfg = try? await client.mapsConfig() {
                designPreview = Set(cfg.features?.designPreview ?? [])
                return
            }
        }
    }

    /// Bumped when the units shown change, so the screens read them again.
    private(set) var unitsRevision = 0
    /// Whether all trip planning is Pro for this account, from the last read of /me (planner_pro_only); nil until it is read. Every read goes
    /// through `readMe`, so a purchase or a restore that reads /me flips it and the Plan tab follows at once.
    private(set) var plannerProOnly: Bool?

    /// The account's units become the phone's. An account that has none yet is seeded once from the phone's region (a server that
    /// has no such setting leaves the phone's region in charge).
    func refreshUnits(known: AccountUnits? = nil) async {
        guard case .loggedIn = phase else { return }
        var units = known
        if units == nil { units = try? await client.accountUnits() }
        guard var u = units else { return }
        if u.isUnset, let seeded = try? await client.setUnits(UnitsPatch(distanceUnit: DisplayUnits.regionIsMetric ? "km" : "mi", temperatureUnit: nil, seed: true)) { u = seeded }
        applyUnits(u, deferRevision: false)
    }

    /// A pick on the Units screen: saved to the account, then shown. False when the server refused or could not be reached.
    func setUnits(distance: String? = nil, temperature: String? = nil) async -> Bool {
        guard case .loggedIn = phase, let u = try? await client.setUnits(UnitsPatch(distanceUnit: distance, temperatureUnit: temperature, seed: nil)) else { return false }
        applyUnits(u, deferRevision: true)
        return true
    }

    /// The units were picked on the Units screen, which stays open while the screens behind it are rebuilt when it closes.
    private var unitsChangePending = false

    func unitsScreenClosed() {
        guard unitsChangePending else { return }
        unitsChangePending = false
        unitsRevision += 1
    }

    private func applyUnits(_ u: AccountUnits, deferRevision: Bool) {
        let before = (DisplayUnits.distanceMetric, DisplayUnits.celsius)
        DisplayUnits.apply(distance: u.distanceUnit, temperature: u.temperatureForDisplay)
        guard before != (DisplayUnits.distanceMetric, DisplayUnits.celsius) else { return }
        if deferRevision { unitsChangePending = true } else { unitsRevision += 1 }
    }

    /// Every read of /me goes through here: the widgets lock their non-free families by plan and read the answer from the App Group, so the
    /// plan is written whenever it is read (sign-in, a purchase, a restore, the Settings and Money screens), not only at launch.
    func readMe() async throws -> AuthUser {
        let me = try await client.me()
        plannerProOnly = me.plannerProOnly == true
        if !isDemo, WidgetGate.record(me) { reloadWidgets() }
        return me
    }

    /// What happens when the plan the widgets read changes; tests replace it.
    var reloadWidgets: () -> Void = { WidgetCenter.shared.reloadAllTimelines() }

    /// Asks the server whether the Terms still have to be accepted. An unreachable server leaves the answer as it was.
    func recheckTerms() async {
        guard case .loggedIn = phase else { return }
        if let me = try? await readMe() {
            termsRequired = me.terms?.isRequired ?? false
            termsVersion = termsRequired ? me.terms?.current : nil
            termsAcceptedBefore = termsRequired ? me.terms?.accepted : nil
        }
    }

    enum TermsAcceptError: Error { case versionUnknown }

    /// Accepts the Terms version the person was shown, in the app (no trip to the web), then reads `me` again so the gate
    /// follows the server. A 409 (the version moved on while the screen was open) is not an error here: the re-read shows the
    /// new version and the screen asks again. Other failures are thrown for the screen to say.
    func acceptTerms() async throws {
        guard case .loggedIn = phase else { return }
        // The gate can be up with no version known (a data route's 403 before `me` answered): ask `me` first, and say so if it still does not.
        if termsVersion == nil { await recheckTerms() }
        guard termsRequired else { return }
        guard let version = termsVersion else { throw TermsAcceptError.versionUnknown }
        do {
            let r = try await client.acceptTerms(version: version)
            if let t = r.terms {
                termsRequired = t.isRequired
                termsVersion = t.isRequired ? t.current : nil
                termsAcceptedBefore = t.isRequired ? t.accepted : nil
            }
        } catch APIError.server(status: 409, _, _) {
            await recheckTerms()
            return
        }
        await recheckTerms()
    }

    func logout() async {
        plannerProOnly = nil
        // The demo has no session to end: "Sign in" there just leaves it.
        if isDemo { leaveDemo(); return }
        // Best effort on the server; locally the token always goes, so the UI
        // reflects the user's intent even offline.
        // The phone is forgotten for notifications first, while the token still works.
        await liveActivity.stop()
        liveActivity.attach(server: nil)
        await notifications.signedOut()
        try? await client.logout()
        try? tokens.deleteToken(for: serverURL)
        // The widgets forget the truck and its last numbers with the session; the map forgets its token and cached tiles.
        WidgetStore().clear()
        DisplayUnits.reset()
        MapNetwork.reset()
        radar.reset(); forecast.reset()
        activityMap.clear()
        efficiency.clear()
        WidgetCenter.shared.reloadAllTimelines()
        phase = .loggedOut
    }
}

enum SignInError: LocalizedError, Equatable {
    case notRivolt, notOnThisServer, updateApp
    /// Closed in the browser: not an error, nothing is shown.
    case cancelled
    /// Cancel on the server's "Sign in to the Rivolt iPhone app?" page.
    case denied
    /// The one-time code expired or was already used.
    case expired
    /// The sign-in didn't come back as expected.
    case failed
    /// iOS closed the sign-in window before anyone could (see
    /// SystemWebAuthenticator.fastestHumanCancel).
    case couldNotOpen
    /// Any other ASWebAuthenticationSession error, with its code for support.
    case browser(code: Int)

    var errorDescription: String? {
        switch self {
        case .notRivolt: return "That address isn't a Rivolt server."
        case .notOnThisServer: return "This server doesn't support signing in from the app yet."
        case .updateApp: return "This server needs a newer version of the app."
        case .cancelled: return nil
        case .denied: return "Sign-in was cancelled."
        case .expired: return "That sign-in expired. Try again."
        case .failed: return "Sign-in didn't finish. Try again."
        case .couldNotOpen: return "Sign-in couldn't open on this phone. Delete and reinstall Rivolt, then try again."
        case .browser(let code): return "Sign-in couldn't start (error \(code)). Try again."
        }
    }
}
