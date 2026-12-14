import SwiftUI

/// Where an account stands on Pro, from the plan fields on `GET /api/auth/me`. MOCKED until the billing API merges; the web's twin is
/// `lib/plan.ts`. With no plan on the account (billing off, a self-hosted server) every screen here stays away.
enum PlanState: Equatable {
    case off
    case free
    case pro(source: String, periodEnd: Date?)
    /// A paid subscription set to not renew: Pro stays on until `until`.
    case cancelled(source: String, until: Date?)
    /// A renewal payment failed: Pro stays on until `until` (the 7-day grace) while the payment is retried.
    case paymentFailed(source: String, until: Date?)
    case lapsed(endedOn: Date?, source: String?)
    // The Pro-only model (docs/PRO_ONLY_MODEL.md), only where the server sends `plan_phase`. A grandfathered free account stays `.free`.
    /// The 30-day trial: `endsOn` is the instant (nil: not started, it starts when the first truck is connected), `endsDay` its UTC calendar
    /// date ("YYYY-MM-DD"), which is what is shown and counted down, as on the web.
    case trial(endsOn: Date?, endsDay: String?)
    /// The trial (or the founding year, a grant or a subscription) has ended and Pro stays on until `endsDay` (UTC date); then recording
    /// pauses. `from` is "trial", "founding", "grant" or "paid" (a stripe or apple subscription ended).
    case grace(endsDay: String?, from: String)
    /// Recording is paused: nothing is recorded and the account's own data is not shown until it subscribes. Nothing is deleted.
    case paused(endedOn: Date?)
}

/// The free plan's history window as the server reports it (`history_days` and `history_from` on /api/auth/me): the first day it shows moves on
/// the first of each month, so the app never carries a length of its own. Nothing known (the answer not read yet, an older server) says so in words.
struct FreeWindow: Equatable {
    var days: Int? = nil
    /// The first day shown, "YYYY-MM-DD" (UTC).
    var from: String? = nil

    static let unknown = FreeWindow()

    init(days: Int? = nil, from: String? = nil) { self.days = days; self.from = from }
    init(_ me: AuthUser?) { self.init(days: me?.historyDays, from: me?.historyFrom) }

    private var fromText: String? { from.flatMap(PlanLogic.calendarDate).flatMap { PlanLogic.date($0) } }

    /// After "free:" in the list of what Pro adds.
    var short: String {
        if let d = fromText { return "since \(d)" }
        if let n = days { return "the last \(n) days" }
        return "recent history only"
    }

    /// As the thing the free plan shows: "history since November 1, 2025".
    var history: String {
        if let d = fromText { return "history since \(d)" }
        if let n = days { return "the last \(n) days" }
        return "recent history"
    }

    /// The reason a row is hidden.
    var olderThan: String {
        if let d = fromText { return "This is from before \(d), as far back as the free tier shows." }
        if let n = days { return "This is older than the last \(n) days that the free tier shows." }
        return "This is older than the history the free tier shows."
    }
}

enum PlanLogic {
    /// The date to show for one billing instant (B8). With the "utc_date" basis it is the server's UTC calendar date, as a `Date` that formats to that
    /// same calendar date in the device's own zone (local noon of it), so no zone conversion can move it; otherwise the instant itself.
    static func shown(_ me: AuthUser, instant: Date?, date: String?) -> Date? {
        guard me.planDateBasis == "utc_date", let date, let d = calendarDate(date) else { return instant }
        return d
    }

    /// True for an account the server holds to one vehicle: the plan is free or lapsed (not Pro), not the demo or a billing-off server's
    /// stand-in. This is NOT `state(me) != .off`: the iPhone gets `billing_enabled: false` while its billing is off, so `state` reads
    /// `.off` for every account, and using it here would put the Pro screen, prices and "See Pro" on a build that sells nothing.
    static func primaryVehicleLimited(_ me: AuthUser?) -> Bool {
        guard let me, let plan = me.plan else { return false }
        if me.planSource == "demo" || me.planSource == "billing_off" { return false }
        return plan != "pro"
    }

    /// Local noon of the calendar date "YYYY-MM-DD" (nil for anything else).
    static func calendarDate(_ s: String) -> Date? {
        let p = s.split(separator: "-").compactMap { Int($0) }
        guard p.count == 3 else { return nil }
        return Calendar.current.date(from: DateComponents(year: p[0], month: p[1], day: p[2], hour: 12))
    }

    /// Billing off (a self-hosted server, `billingEnabled` false or absent), the demo account, or no plan fields at all mean no plan screen.
    static func state(_ me: AuthUser?) -> PlanState {
        guard let me, let plan = me.plan, me.billingEnabled == true else { return .off }
        if me.planSource == "demo" || me.planSource == "billing_off" { return .off }
        // The Pro-only model, when the server runs it (the web's planState): the phase names the state. Without `plan_phase` nothing below changes.
        switch me.planPhase {
        case "trial":
            return .trial(endsOn: me.planTrialEnds, endsDay: utcDay(me.planTrialEnds))
        case "grace":
            let s = me.planSource ?? ""
            return .grace(endsDay: utcDay(me.planTrialGraceEnds), from: s == "founding" || s == "grant" ? s : s == "stripe" || s == "apple" ? "paid" : "trial")
        default:
            if isPaused(me) { return .paused(endedOn: shown(me, instant: me.planEndedAt, date: me.planEndedDate)) }
        }
        if plan == "pro" {
            // No account gets a trial any more (owner decision); an old trial row still stored reads as Pro granted to the account.
            let known = ["apple", "stripe", "founding", "grant"]
            let source = known.contains(me.planSource ?? "") ? (me.planSource ?? "grant") : "grant"
            // A failed payment first (it needs the person), then a cancellation: a cancelled plan must never say it renews.
            if source == "stripe", let g = shown(me, instant: me.planGraceEnds, date: me.planGraceEndsDate) { return .paymentFailed(source: source, until: g) }
            if source == "stripe" || source == "apple", let c = shown(me, instant: me.planCancelsAt, date: me.planCancelsDate) { return .cancelled(source: source, until: c) }
            return .pro(source: source, periodEnd: shown(me, instant: me.planPeriodEnd, date: me.planPeriodEndDate))
        }
        if let ended = shown(me, instant: me.planEndedAt, date: me.planEndedDate) ?? me.planEndedAt { return .lapsed(endedOn: ended, source: me.planEndedSource) }
        return .free
    }

    static func date(_ d: Date?) -> String? {
        d?.formatted(.dateTime.year().month(.wide).day())
    }

    /// True while the account's recording is paused (Pro-only model): `plan_phase` "paused" or `recording_paused`. Unlike `state`, this does not
    /// depend on the build selling anything: a paused account's data routes answer 402 either way, so the app shows the paused view either way.
    static func isPaused(_ me: AuthUser?) -> Bool {
        guard let me, me.planSource != "demo" else { return false }
        return me.planPhase == "paused" || me.recordingPaused == true
    }

    private static let utcCalendar: Calendar = {
        var c = Calendar(identifier: .gregorian)
        c.timeZone = TimeZone(identifier: "UTC")!
        return c
    }()

    /// The UTC calendar date ("YYYY-MM-DD") of an instant, as the server and the web show plan dates: a reader west of UTC must not see the day before.
    static func utcDay(_ d: Date?) -> String? {
        guard let d else { return nil }
        let c = utcCalendar.dateComponents([.year, .month, .day], from: d)
        guard let y = c.year, let m = c.month, let day = c.day else { return nil }
        return String(format: "%04d-%02d-%02d", y, m, day)
    }

    /// A UTC calendar date ("YYYY-MM-DD") for showing: the same date in any zone (see `calendarDate`).
    static func dayText(_ day: String?) -> String? { day.flatMap(calendarDate).flatMap { date($0) } }

    /// Calendar days (UTC dates, as shown) from `now` to the trial's last day: 0 on the day it ends, never negative; nil when it has not started.
    /// By date, so the countdown agrees with the date shown (the web's trialDays).
    static func trialDaysLeft(endsOn: Date?, endsDay: String?, now: Date = .now) -> Int? {
        guard let endsDay = endsDay ?? utcDay(endsOn), let today = utcDay(now) else { return nil }
        let f: (String) -> Date? = { s in
            let p = s.split(separator: "-").compactMap { Int($0) }
            guard p.count == 3 else { return nil }
            return utcCalendar.date(from: DateComponents(year: p[0], month: p[1], day: p[2]))
        }
        guard let end = f(endsDay), let start = f(today), let n = utcCalendar.dateComponents([.day], from: start, to: end).day else { return nil }
        return max(0, n)
    }

    /// Whole days until `d`, never negative.
    static func daysLeft(_ d: Date?, now: Date = .now) -> Int? {
        d.map { max(0, Int(ceil($0.timeIntervalSince(now) / 86_400))) }
    }

    /// True when this plan shows only the server's free window and the month ("YYYY-MM") starts before it: its CSV is part of Pro. Pro, billing
    /// off and the demo (`.off`) see everything, and so does a window not read yet (the server holds the line either way).
    static func csvIsPro(_ plan: PlanState, month: String, window: FreeWindow) -> Bool {
        guard let from = window.from, from.count >= 7 else { return false }
        switch plan {
        case .free, .lapsed: return month < String(from.prefix(7))
        default: return false
        }
    }

    /// The App Store's own page for managing or cancelling a subscription (Apple 3.1.2, A6).
    static let manageSubscriptionsURL = URL(string: "https://apps.apple.com/account/subscriptions")!
}

/// Pro screen wording, from growth's docs/PRO_LAUNCH_COPY.md section 10 (PR #1366; DA's copy check is part of that PR, so re-verify
/// this against the merged text before billing is on: LAUNCH-BLOCKING). The prices are the plan's. The web's twin is `lib/proCopy.ts`.
enum ProCopy {
    static let primaryVehicleIntro = "The free tier shows one vehicle. The others keep recording and alerting, stay in your export, and Pro shows them all. Nothing is deleted."
    static func primaryVehicleSaved(_ name: String) -> String { "Done. The free tier now shows \(name)." }
    static let title = "Rivolt Pro"
    static let subtitle = "Full history, trip planning and more widgets, from $3.99 a month."
    static func included(_ window: FreeWindow = .unknown) -> [String] { [
        "Unlimited history and trends (free tier: \(window.short))",
        "Range near a temperature",
        "Trip planning, including multi-day plans and overnight stops",
        "Rain or snow likely at your stops on arrival (contiguous US, NOAA RRFS forecast radar)",
        "Re-plan from where the truck is, and plan-vs-actual after the trip",
        "Every vehicle shown (free: 1)",
        "iPhone: every widget except the small Now widget (the charging Live Activity is free)",
        "Always free, on every plan: recording, every alert, imports, share cards, trip share links, the charging Live Activity, the small Now widget, the full export, deletion",
    ] }
    /// The Pro-only model (trial, grace, paused): recording itself is Pro, so the sheet says so and never calls recording free. A grandfathered
    /// free account keeps the list above.
    static let subtitleProOnly = "Keep recording your truck, with full history and trip planning, from $3.99 a month."
    static let includedProOnly = [
        "Recording your truck: every drive and charge, and every alert",
        "Unlimited history and trends",
        "Range near a temperature",
        "Trip planning, including multi-day plans and overnight stops",
        "Rain or snow likely at your stops on arrival (contiguous US, NOAA RRFS forecast radar)",
        "Re-plan from where the truck is, and plan-vs-actual after the trip",
        "Every vehicle shown",
        "iPhone: every widget and the charging Live Activity",
        "Always free: the demo truck, the full export of what was recorded, and deletion",
    ]
    /// On the paywall during the trial (docs/PRO_ONLY_MODEL.md section 6): an in-app purchase is charged at once and there is no App Store trial.
    static let trialAppleCharge = "Apple charges you today; your trial days are not added on."
    static let yearly = (label: "Yearly", price: "$34.99", unit: "a year", extra: "about $2.92 a month")
    static let monthly = (label: "Monthly", price: "$3.99", unit: "a month", extra: "")

    /// The renewal terms shown on the paywall before the button (Apple 3.1.2): the prices, that it renews automatically, how long before
    /// the end to cancel and where, and who is charged. No trial (owner decision): there is no introductory offer.
    static let terms = "$34.99 a year (or $3.99 a month). Renews automatically until cancelled. Cancel at least 24 hours before the end of any period in Settings → Apple ID → Subscriptions. Payment is charged to your Apple ID."
    static let underButton = "Payment is charged to your Apple ID. Stop paying and nothing is deleted."
    static let restore = "Restore purchases"
    static let restoreHelp = "Bought Pro on this Apple ID before? Restore it here."
    static let manage = "Manage subscription"
    static let manageHelp = "Opens your Apple subscriptions, where you change or cancel the plan. Cancelling keeps Pro until the paid period ends."
    /// A plan billed through Stripe: facts only here (D7: no "on rivolt.dev", no link, no price), no purchase and no button (Apple's page cannot cancel it).
    static let stripeBilled = "Billed through Stripe. Cancelling keeps Pro until the paid period ends."
    /// An Apple subscription on an account that Stripe also bills: say so, so the person can stop one.
    static let alsoStripe = "This account is also billed through Stripe, so Pro is paid for twice."
    static let notAffiliated = "Not affiliated with Rivian."
    static let unavailable = "Purchases aren't available yet. Nothing was charged."
    static let purchased = "Thanks, Pro is on."
    static let restored = "Restored. Pro is on."
    static let pending = "Waiting for approval. Pro turns on once the purchase goes through."
    static let nothingToRestore = "There is nothing to restore on this Apple ID."
    static let notConfirmed = "We couldn't confirm the purchase just now. If you were charged, tap Restore purchases in a minute."

    /// What a failed or unfinished purchase says. A cancel says nothing (the person chose it).
    static func purchaseMessage(_ error: Error) -> String? {
        switch error {
        case StoreError.cancelled: return nil
        case StoreError.pending: return pending
        case StoreError.nothingToRestore: return nothingToRestore
        case StoreError.notConfirmed: return notConfirmed
        default: return unavailable
        }
    }
    static let deletionNote = "If you subscribed through the App Store, cancel in Settings → your name → Subscriptions first: deleting your Rivolt account doesn't cancel it."

    // What each free-plan limit says (the web's `proFeatureText`): why, what stays free, and that nothing is lost.
    /// A single-day plan refused with 402: only an account for which all trip planning is Pro (made after the planner cutoff) is refused one.
    /// Facts only (iPhone Pro wording D7): no price, no way to buy.
    static let plannerAllPro = "Trip planning is part of the Pro tier."
    static let plannerSavedTrips = "Trips you saved earlier stay saved: you can open and delete them."
    /// The gated Plan card's text: the tier fact, and the saved-trips line only when the account has saved trips.
    static func plannerGated(hasSavedTrips: Bool) -> String { hasSavedTrips ? "\(plannerAllPro) \(plannerSavedTrips)" : plannerAllPro }
    static let plannerLimit = "Multi-day plans, overnights and re-plan from here are part of Rivolt Pro. A single-day plan stays free."
    static let planVsActualLimit = "Plan vs actual is part of Rivolt Pro. Your saved trips and drives are kept either way."
    static func savedTripsLimit(_ n: Int = 3) -> String {
        "The free tier keeps \(n) saved trips. Your other trips stay saved: you can open them, and Pro lets you edit and add more."
    }
    static let vehicleLimit = "This vehicle's history is part of Rivolt Pro. It keeps recording and alerting, and everything stays in your export. The free tier shows your primary vehicle."
    static let primaryVehicleHelp = "The free tier shows one vehicle. The others keep recording and alerting, stay in your export, and Pro shows them all. Nothing is deleted."

    static func choiceLabel(_ yearly: Bool) -> String { yearly ? "Subscribe: $34.99 a year, renews yearly" : "Subscribe: $3.99 a month, renews monthly" }

    /// The Settings plan card, one state at a time (the web's `planCardCopy`).
    static func card(_ state: PlanState, window: FreeWindow = .unknown, now: Date = .now) -> (title: String, line: String)? {
        switch state {
        case .off:
            return nil
        case .free:
            return ("Free tier", "Recording, alerts, \(window.history) and the full export, always.")
        case .pro(let source, let end):
            let renews = PlanLogic.date(end).map { ", renews \($0)" } ?? ""
            switch source {
            case "apple": return ("Rivolt Pro\(renews)", "Billed through Apple.")
            case "stripe": return ("Rivolt Pro\(renews)", "Billed through Stripe.")
            case "founding":
                return ("Rivolt Pro, free until \(PlanLogic.date(end) ?? "the end of the year")", "Yours at no charge for the first year; no card, nothing is charged. We'll email you 30 days before it ends.")
            default: return ("Rivolt Pro", "Granted to this account.")
            }
        case .cancelled(_, let until):
            return ("Rivolt Pro", "Won't renew; ends \(PlanLogic.date(until) ?? "at the end of the period"). Nothing is deleted after.")
        case .paymentFailed(_, let until):
            return ("Rivolt Pro, payment failed", "Update your card from the payment email we sent, by \(PlanLogic.date(until) ?? "the end of the week"), to keep Pro. Nothing is deleted either way.")
        case .lapsed(let on, _):
            return ("Your Pro ended\(PlanLogic.date(on).map { " on \($0)" } ?? "")", "Showing \(window.history). Nothing is deleted; older history stays stored and is in your export any time (Settings → Data).")
        case .trial(let endsOn, let endsDay):
            guard endsOn != nil || endsDay != nil else { return (trialTitle, trialNotStarted) }
            let n = PlanLogic.trialDaysLeft(endsOn: endsOn, endsDay: endsDay, now: now) ?? 0
            let left = n == 0 ? "ends today" : n == 1 ? "1 day left" : "\(n) days left"
            return ("\(trialTitle): \(left)", "No card needed; nothing is charged. The trial ends \(PlanLogic.dayText(endsDay) ?? PlanLogic.date(endsOn) ?? "soon").")
        case .grace(let endsDay, let from):
            return (graceTitle(from), "Recording stops on \(PlanLogic.dayText(endsDay) ?? "the end of the week") unless you subscribe. Nothing is deleted either way.")
        case .paused:
            return (pausedTitle, "Your history is kept. Subscribe and recording resumes and everything shows again. Time while paused is not backfilled. Export and deletion stay free (Settings → Data).")
        }
    }

    // The Pro-only model's words (docs/PRO_ONLY_MODEL.md section 5), the same as the web's lib/proCopy.ts.
    static let trialTitle = "Rivolt Pro trial"
    static let trialNotStarted = "Your 30 days start when you connect your Rivian vehicle. No card is needed and nothing is charged."
    static let pausedTitle = "Recording is paused"
    static let pausedLine = "Recording is paused. Your history is kept; subscribe and recording resumes and everything shows again."
    /// The paused view's body, under its "Recording is paused" title (so the title is not said twice).
    static let pausedBody = "Your history is kept. Subscribe and recording resumes and everything shows again."
    static let pausedNotBackfilled = "Time while recording was paused is not backfilled. Your export and account deletion stay free any time."
    /// A 402 on connecting a truck (`reason: connect`): a paused account connects again once it subscribes.
    static let connectNeedsPro = "Connecting a truck is part of Rivolt Pro. Subscribe and Rivolt records it again; nothing you recorded was deleted."

    static func graceTitle(_ from: String) -> String {
        from == "founding" ? "Your free year has ended" : from == "grant" ? "Your Pro has ended" : from == "paid" ? "Your subscription has ended" : "Your trial has ended"
    }

    /// The trial banner: only in the last 7 days (by UTC date), "ends today" on the last one. nil: no banner.
    static func trialBanner(_ state: PlanState, now: Date = .now) -> String? {
        guard case .trial(let endsOn, let endsDay) = state, endsOn != nil || endsDay != nil,
              let n = PlanLogic.trialDaysLeft(endsOn: endsOn, endsDay: endsDay, now: now), n <= 7 else { return nil }
        return "Your Pro trial ends \(n == 0 ? "today" : n == 1 ? "in 1 day" : "in \(n) days"). Subscribe to keep recording your truck."
    }

    /// The grace banner (not dismissible): when recording stops, and that nothing is deleted.
    static func trialGraceBanner(_ state: PlanState) -> String? {
        guard case .grace(let endsDay, let from) = state else { return nil }
        let when = PlanLogic.dayText(endsDay).map { " on \($0)" } ?? " at the end of the week"
        return "\(graceTitle(from)). Recording stops\(when) unless you subscribe. Nothing is deleted."
    }
}

/// "See it in the demo": plain links to the demo pages that show a Pro feature, for someone who has not subscribed. The sample truck is
/// public and read-only, so a link carries nothing about the person: no parameters. They open in the browser.
enum DemoLinks {
    struct Item: Equatable { let label: String; let url: URL }

    static let planner = Item(label: "See the trip planner in the demo", url: URL(string: "https://demo.rivolt.dev/demo/trips/plan")!)
    static let history = Item(label: "See full history in the demo", url: URL(string: "https://demo.rivolt.dev/demo/activity")!)
    static let trends = Item(label: "See trends in the demo", url: URL(string: "https://demo.rivolt.dev/demo/truck")!)

    /// What the Pro sheet shows.
    static let all = [planner, history, trends]

    /// What fits a limit note: the planner's for a planner, plan-vs-actual or saved-trips limit; history and trends for data outside the
    /// free window. None for the others.
    static func forNote(limit: ProLimit, message: String?) -> [Item] {
        if message == ProCopy.plannerLimit || message == ProCopy.planVsActualLimit || message == ProCopy.savedTripsLimit() { return [planner] }
        if message == nil, limit == .outsideFreeWindow { return [history, trends] }
        return []
    }
}

struct DemoLinksView: View {
    let items: [DemoLinks.Item]

    var body: some View {
        if !items.isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                ForEach(items, id: \.url) { Link($0.label, destination: $0.url).font(Theme.sans(ThemeTokens.typeSubline, .medium)).tint(Theme.accent) }
            }
            .accessibilityIdentifier("demo-links")
        }
    }
}

/// "Delete older history" is web only (an irreversible bulk delete is not something an app token may do): the app opens the web page in the
/// browser, where the confirmation and the web sign-in are. Free on every plan.
enum DeleteHistoryLink {
    /// Names the server the app is signed in to, so a self-hosted install does not say rivolt.dev.
    static func caption(_ server: URL) -> String { "Opens \(server.host() ?? "the web page"), where you confirm. You may need to sign in." }
    static let title = "Delete older history"

    static func url(_ server: URL) -> URL {
        var c = URLComponents(url: server.appending(path: "settings"), resolvingAgainstBaseURL: false)
        c?.fragment = "delete-history"
        return c?.url ?? server
    }
}

/// A free account's limits answer HTTP 402 with a code (never 403, which the app reads as signed-out or terms-required): act on the code.
/// Bodies: Fixtures/err_outside_free_window.json and err_pro_required.json. The client surfaces them as `.server(status: 402, message: code)`.
enum ProLimit: Equatable {
    case outsideFreeWindow
    case proRequired

    static func of(_ error: Error) -> ProLimit? {
        guard case APIError.server(let status, let message, _) = error, status == 402 else { return nil }
        switch message {
        case "outside_free_window": return .outsideFreeWindow
        case "pro_required": return .proRequired
        default: return nil
        }
    }

    func text(window: FreeWindow = .unknown) -> String {
        switch self {
        case .outsideFreeWindow: return "\(window.olderThan) It is kept, and it is in your export; Pro shows all of it."
        case .proRequired: return "This is part of Rivolt Pro. Everything you recorded is kept either way."
        }
    }
}

/// What a screen shows in place of an error when the server answers a free account's limit (HTTP 402): why, that nothing is lost, and,
/// where the server bills, the way to Pro.
struct ProLimitNote: View {
    @Environment(AppState.self) private var state
    let limit: ProLimit
    /// Overrides what the note reads from the server itself.
    var window: FreeWindow?
    /// A sentence for the feature that was hit, in place of the generic one.
    var message: String?
    @State private var plan: PlanState = .off
    @State private var freeWindow: FreeWindow = .unknown
    @State private var showing = false

    /// The notes about data the free plan hides (older than the window, or another vehicle's) point to deleting it; the planner's do not.
    var offersDelete: Bool { limit == .outsideFreeWindow || message == ProCopy.vehicleLimit }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            // A paused account (Pro-only model) is told that, not the free tier's limit.
            Text(state.recordingPaused ? ProCopy.pausedLine : message ?? limit.text(window: window ?? freeWindow)).themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
            if offersDelete {
                VStack(alignment: .leading, spacing: 2) {
                    Link(DeleteHistoryLink.title, destination: DeleteHistoryLink.url(state.serverURL))
                        .accessibilityIdentifier("delete-history-link")
                    Text(DeleteHistoryLink.caption(state.serverURL)).themeText(.subline, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
                }
            }
            if plan != .off && !state.isDemo { DemoLinksView(items: DemoLinks.forNote(limit: limit, message: message)) }
            if plan != .off {
                Button("See Pro") { showing = true }.buttonStyle(ThemeSecondaryButtonStyle())
            }
        }
        .padding(4 * Theme.unit)
        .frame(maxWidth: .infinity, alignment: .leading)
        .themeCard(padding: 0)
        .accessibilityElement(children: .contain)
        .task {
            guard !state.isDemo else { return }
            let me = try? await state.readMe()
            plan = PlanLogic.state(me)
            freeWindow = FreeWindow(me)
        }
        .sheet(isPresented: $showing) { ProPaywallView(plan: plan, window: window ?? freeWindow).followsAppearance() }
    }
}

/// What buying and restoring do. The App Store (StoreKit 2) implementation is Pro 6; until then nothing can be bought and the
/// screen says so.
protocol ProPurchasing {
    func purchase(yearly: Bool) async throws
    func restore() async throws
}

struct UnavailablePurchasing: ProPurchasing {
    struct Unavailable: Error {}
    func purchase(yearly: Bool) async throws { throw Unavailable() }
    func restore() async throws { throw Unavailable() }
}

/// The paywall (A2 to A6): the title, the period and price of each choice (nothing pre-selected) and what is included before the button;
/// the price and the renewal terms on the same screen; Terms and Privacy under the button; Restore purchases;
/// Manage subscription.
struct ProPaywallView: View {
    @Environment(AppState.self) private var state
    @Environment(\.openURL) private var openURL
    @Environment(\.dynamicTypeSize) private var typeSize
    let plan: PlanState
    /// The plan read again from the server (when the sheet opens, after a purchase or a restore); the `plan` given is the screen's earlier read.
    @State private var fresh: PlanState?
    private var current: PlanState { fresh ?? plan }
    /// The free window the server reports, for the words that name it.
    var window: FreeWindow = .unknown
    /// A Stripe subscription still grants Pro on this account (`paid_via_stripe`); read again from the server when the sheet opens.
    var paidViaStripe: Bool = false
    @State private var readStripe: Bool?
    var purchasing: ProPurchasing = UnavailablePurchasing()
    /// What the server sets up, found when the sheet opens; `purchasing` stands until then, and always when it was given.
    @State private var live: ProPurchasing?
    private var buyer: ProPurchasing { live ?? purchasing }
    /// Only the content, without the scroll view and navigation around it: a snapshot test renders this (`ImageRenderer` cannot draw those).
    var snapshotOnly = false

    @State private var yearly: Bool?
    @State private var busy = false
    @State private var message: String?

    private var billedOnStripe: Bool { paidViaStripe || readStripe == true }

    /// The plan's own source: only an Apple plan has an Apple page to manage it on.
    private var planSource: String? {
        switch current {
        case .pro(let source, _), .cancelled(let source, _), .paymentFailed(let source, _): return source
        default: return nil
        }
    }

    /// Trial, grace or paused (the Pro-only model): recording itself is Pro, so the sheet does not list it as free.
    private var proOnly: Bool {
        switch current {
        case .trial, .grace, .paused: return true
        default: return false
        }
    }

    private var subscribed: Bool {
        switch current {
        case .pro(let source, _), .cancelled(let source, _), .paymentFailed(let source, _): return source == "apple" || source == "stripe"
        default: return false
        }
    }

    var body: some View {
        Group {
            if snapshotOnly {
                content
            } else {
                SettingsStack {
                    ScrollView { content }
                    .themePage()
                    .navigationTitle(ProCopy.title)
                    .navigationBarTitleDisplayMode(.inline)
                    .toolbarBackground(Theme.bar, for: .navigationBar)
                    .toolbarBackground(.visible, for: .navigationBar)
                    .toolbar { ToolbarItem(placement: .confirmationAction) { SheetDoneButton() } }
                }
            }
        }
        .task {
            // Where the server has purchases set up the sheet buys through StoreKit; elsewhere it says they aren't available.
            guard !snapshotOnly else { return }
            live = await state.makePurchasing()
            if let me = try? await state.readMe() { readStripe = me.paidViaStripe == true; fresh = PlanLogic.state(me) }
        }
    }

    private var content: some View {
                VStack(alignment: .leading, spacing: 4 * Theme.unit) {
                    Text(ProCopy.title).font(Theme.sans(ThemeTokens.typeHeadline, .semibold, relativeTo: .title3)).foregroundStyle(Theme.textPrimary)
                        .accessibilityAddTraits(.isHeader)
                    Text(proOnly ? ProCopy.subtitleProOnly : ProCopy.subtitle).themeText(.value, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
                    status
                    VStack(alignment: .leading, spacing: 6) {
                        Text("What's included").themeText(.label, color: Theme.textTertiary).accessibilityAddTraits(.isHeader)
                        ForEach(proOnly ? ProCopy.includedProOnly : ProCopy.included(window), id: \.self) {
                            // The bullet is for the eye; VoiceOver reads the sentence.
                            Text("• \($0)").themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true).accessibilityLabel($0)
                        }
                    }
                    if !subscribed && !state.isDemo { DemoLinksView(items: DemoLinks.all) }
                    if !subscribed && !billedOnStripe {
                        // Side by side, or one above the other at accessibility text sizes, where two columns would squeeze the price.
                        let choices = Group {
                            choice(ProCopy.yearly.label, ProCopy.yearly.price, ProCopy.yearly.unit, ProCopy.yearly.extra, selected: yearly == true) { yearly = true }
                            choice(ProCopy.monthly.label, ProCopy.monthly.price, ProCopy.monthly.unit, ProCopy.monthly.extra, selected: yearly == false) { yearly = false }
                        }
                        if typeSize.isAccessibilitySize { VStack(spacing: 8) { choices } } else { HStack(spacing: 8) { choices } }
                        Text(ProCopy.terms).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
                        if case .trial = current {
                            Text(ProCopy.trialAppleCharge).themeText(.subline, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
                                .accessibilityIdentifier("paywall.trial-charge")
                        }
                        Button { Task { await buy() } } label: { Text(yearly.map(ProCopy.choiceLabel) ?? "Choose a plan").frame(maxWidth: .infinity) }
                            .buttonStyle(ThemeButtonStyle()).disabled(busy || yearly == nil)
                        HStack(spacing: 8) {
                            Link("Terms", destination: state.serverURL.appending(path: "terms"))
                            Text("·").foregroundStyle(Theme.textTertiary).accessibilityHidden(true)
                            Link("Privacy", destination: state.serverURL.appending(path: "privacy"))
                        }
                        .themeText(.subline, color: Theme.accent)
                        Text(ProCopy.underButton).themeText(.subline, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
                    }
                    Button { Task { await restore() } } label: { Text(ProCopy.restore).frame(maxWidth: .infinity) }
                        .buttonStyle(ThemeSecondaryButtonStyle()).disabled(busy)
                    Text(ProCopy.restoreHelp).themeText(.subline, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
                    if planSource == "apple" {
                        Button { openURL(PlanLogic.manageSubscriptionsURL) } label: { Text(ProCopy.manage).frame(maxWidth: .infinity) }
                            .buttonStyle(ThemeSecondaryButtonStyle())
                        Text(ProCopy.manageHelp).themeText(.subline, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
                    }
                    if planSource == "stripe" || billedOnStripe {
                        Text(planSource == "apple" ? ProCopy.alsoStripe : ProCopy.stripeBilled)
                            .themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("billed-on-stripe")
                    }
                    if let message {
                        Text(message).themeText(.subline, color: Theme.estimate).accessibilityAddTraits(.updatesFrequently)
                            // A result that appears below the button is said aloud, not left for a screen reader to find.
                            .onAppear { UIAccessibility.post(notification: .announcement, argument: message) }
                    }
                    if subscribed || billedOnStripe {
                        HStack(spacing: 8) {
                            Link("Terms", destination: state.serverURL.appending(path: "terms"))
                            Text("·").foregroundStyle(Theme.textTertiary).accessibilityHidden(true)
                            Link("Privacy", destination: state.serverURL.appending(path: "privacy"))
                        }
                        .themeText(.subline, color: Theme.accent)
                    }
                    Text(ProCopy.notAffiliated).themeText(.caption, color: Theme.textTertiary)
                }
                .padding(4 * Theme.unit)
    }

    @ViewBuilder private var status: some View {
        if let card = ProCopy.card(current, window: window) {
            VStack(alignment: .leading, spacing: 2) {
                Text(card.title).themeText(.value, color: Theme.textPrimary).fontWeight(.semibold)
                Text(card.line).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private func choice(_ label: String, _ price: String, _ unit: String, _ extra: String, selected: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            VStack(alignment: .leading, spacing: 2) {
                Text(label).themeText(.subline, color: Theme.textSecondary)
                Text("\(price) \(unit)").themeText(.value, color: Theme.textPrimary).fontWeight(.semibold)
                if !extra.isEmpty { Text(extra).themeText(.caption, color: Theme.textTertiary) }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .padding(3 * Theme.unit)
            .overlay(RoundedRectangle(cornerRadius: Theme.radiusInner, style: .continuous).strokeBorder(selected ? Theme.accent : Theme.border, lineWidth: selected ? 2 : 1))
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityLabel("\(label), \(price) \(unit)")
    }

    private func buy() async {
        guard let yearly else { return }
        busy = true
        message = nil
        defer { busy = false }
        do {
            try await buyer.purchase(yearly: yearly)
            message = ProCopy.purchased
            // The plan now includes Pro: this sheet turns into the status view and the screens that gate on it (Plan) follow at once.
            if let me = try? await state.readMe() { fresh = PlanLogic.state(me); readStripe = me.paidViaStripe == true }
        } catch { message = ProCopy.purchaseMessage(error) }
    }

    private func restore() async {
        busy = true
        message = nil
        defer { busy = false }
        do {
            try await buyer.restore()
            message = ProCopy.restored
            if let me = try? await state.readMe() { fresh = PlanLogic.state(me); readStripe = me.paidViaStripe == true }
        } catch { message = ProCopy.purchaseMessage(error) }
    }
}

/// The lapse banner at the top of Now: Pro ended, the free window applies, nothing is deleted, the export stays free. Only for a lapsed
/// account on a server that bills; one dismissal per lapse.
struct PlanNoticeView: View {
    @Environment(AppState.self) private var state
    @AppStorage("rivolt.planNotice.dismissed") private var dismissedOn = ""
    @State private var showing = false

    // From the last `me` the app read (the signed-in gate reads it before Home shows; a purchase reads it again). Not a `.task` here: with no
    // banner the view is empty and an empty view's task never runs, so the banner could never appear.
    private var me: AuthUser? { state.isDemo ? nil : state.lastMe }
    private var plan: PlanState { PlanLogic.state(me) }
    private var window: FreeWindow { FreeWindow(me) }

    private var lapseID: String? {
        if case .lapsed(let on, _) = plan { return on.map { ISO8601DateFormatter().string(from: $0) } ?? "lapsed" }
        return nil
    }

    /// The Pro-only model's banner: the last 7 days of the trial, or the grace after it (not dismissible). nil: none.
    private var modelBanner: String? { ProCopy.trialGraceBanner(plan) ?? ProCopy.trialBanner(plan) }

    var body: some View {
        Group {
            if let words = modelBanner {
                let trial: Bool = { if case .trial = plan { return true } else { return false } }()
                VStack(alignment: .leading, spacing: 8) {
                    Text(words).themeText(.subline, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("plan-notice.text")
                    Button(trial ? "See Pro" : "Subscribe") { showing = true }.buttonStyle(ThemeButtonStyle())
                        .accessibilityIdentifier("plan-notice.subscribe")
                }
                .padding(4 * Theme.unit)
                .frame(maxWidth: .infinity, alignment: .leading)
                .themeCard(padding: 0)
                .accessibilityElement(children: .contain)
                .accessibilityIdentifier(trial ? "plan-notice.trial" : "plan-notice.grace")
                .sheet(isPresented: $showing) { ProPaywallView(plan: plan, window: window).followsAppearance() }
            } else if let id = lapseID, dismissedOn != id, let card = ProCopy.card(plan, window: window) {
                VStack(alignment: .leading, spacing: 8) {
                    Text("\(card.title). \(card.line)")
                        .themeText(.subline, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
                    // Side by side where they fit, stacked at large text sizes.
                    ViewThatFits(in: .horizontal) {
                        HStack(spacing: 12) {
                            Button("See Pro") { showing = true }.buttonStyle(ThemeButtonStyle())
                            Button("Dismiss") { dismissedOn = id }.buttonStyle(ThemeSecondaryButtonStyle())
                        }
                        VStack(spacing: 8) {
                            Button("See Pro") { showing = true }.buttonStyle(ThemeButtonStyle())
                            Button("Dismiss") { dismissedOn = id }.buttonStyle(ThemeSecondaryButtonStyle())
                        }
                    }
                }
                .padding(4 * Theme.unit)
                .frame(maxWidth: .infinity, alignment: .leading)
                .themeCard(padding: 0)
                .accessibilityElement(children: .contain)
                .sheet(isPresented: $showing) { ProPaywallView(plan: plan, window: window).followsAppearance() }
            }
        }
    }
}
