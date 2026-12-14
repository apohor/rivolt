# Pro-only model: plan

Status: plan, for review. Nothing here is built yet. Decisions below are the owner's of Dec 14, 2026; the rest are recommendations marked **Recommend** that the review should confirm or change.

## 1. The rules

1. **Free forever is the demo only.** An account with no entitlement has no truck connection.
2. **New accounts get a 30-day trial of Pro** on their own truck: no card, server-side, the same on web and iPhone. No App Store auto-renewing trial.
3. **After the trial everything is Pro** ($3.99/month or $34.99/year, unchanged). A 7-day grace period with a clear banner, then recording pauses. Data is never deleted; subscribing resumes recording and shows all history.
4. **Accounts on the free tier at the switch are grandfathered** on today's free tier. Nothing is taken from anyone.
5. **Founding accounts keep Pro until their founding end (2027-11-17), then follow the new rules.** The founding-end notice text must say so, without promising a free tier.

Trial length (30 days) and grace length (7 days) are config.

## 2. Who is in which group (one pure function)

Everything below hangs on one function of data that already exists plus three settings, so there is no stored state to backfill and no job that can fall behind.

Settings (read at start, same shape as `RIVOLT_FREE_HISTORY_CUTOFF` in `internal/histwin` and `RIVOLT_PLANNER_PRO_FROM` in `internal/entitlements`):

| Setting | Meaning | Default |
|---|---|---|
| `RIVOLT_PRO_ONLY_FROM` | RFC 3339 switch instant. Unset: today's behaviour everywhere. | unset |
| `RIVOLT_TRIAL_DAYS` | trial length | 30 |
| `RIVOLT_TRIAL_GRACE_DAYS` | grace after the trial (and after a founding end) | 7 |

A bad value refuses to start, like the other cutoffs. Lengths are whole days, 1 to 90.

Groups, from `users.created_at`, the account's `entitlements` rows and the switch instant (S):

- **Grandfathered**: created before S and never had a `founding` row. Behaves exactly as today (free tier, recording on, windows, gates). A subscriber who later cancels returns to the free tier, as Terms section 5 says today.
- **Trial**: created at or after S. The trial runs `created_at + TrialDays`. It is a synthetic `trial` row added by `Service.load` when the account has no real `trial` row, so `Compute`, `ActiveTrialEnd` (Stripe's `trial_end` at checkout) and `/api/auth/me` need no change. Nothing is written at sign-up, so every sign-up path (email, Apple, Google, GitHub, the iPhone app) is covered, and a pod that starts late or with old config cannot leave an account without a trial.
- **Founding**: has a `founding` row. Pro until its end (2027-11-17 or the redated end). After that it follows the new rules but gets no second trial: grace for `TrialGraceDays` from the founding end, then paused. **Confirm:** that "follow the new rules" means grace then pause rather than a fresh 30-day trial. Recommend grace then pause; the founding year was the trial.
- **Paid** (Stripe or Apple row granting), **grant** (operator grant) and billing-off installs: Pro as today, unaffected. A grant ends into the group the account belongs to (grandfathered if it was created before S, otherwise grace then paused).

Phases for a non-grandfathered account: `pro` (any granting row, trial included), `grace` (the trial or founding row has ended, now < end + grace, no other grant), `paused` (after that). `grandfathered` and `billing_off` keep today's states. `entitlements.Service` gets `Access(ctx, uid) Access{Phase, TrialEnds, GraceEnds}`; `State.Pro` is unchanged, so every existing gate keeps working.

**Recommend:** during grace the account stays fully Pro (as a paid past-due subscription does today) and sees the banner; recording and every Pro feature stop together at the end of grace. This avoids a third, half-Pro view.

Changing `TrialDays` while trials run moves their end. Do not change it after S without an owner decision; the release notes say so.

## 3. Where "free = demo only" is enforced

Server (all fail open on a lookup error, like every gate in `internal/api/pro_gates.go`: a failed read never pauses anyone):

- **Connect**: `POST /api/settings/rivian/login` and `/mfa` answer 402 `{"error":"pro_required","reason":"connect"}` for a `paused` account. A trial or grace account can connect. Existing sessions of a paused account are kept (no logout, no secret deleted) so subscribing resumes without a new sign-in.
- **Own data reads** (drives, charges, Now, Activity, Money, Truck, planner, trips, statements): the existing history-window gate answers a zero-length window for `paused`, so reads answer 402 `outside_free_window`/`pro_required` through the paths clients already handle. Export, deletion, settings, Plan, support and sign-out stay open for every phase (Terms: export and deletion are free, always).
- **Demo**: the demo account and demo mode already exist and are Pro by definition; a paused account is shown the same demo views.

Clients: web `PlanCard` and the layout read the new phase fields and route a paused account to the demo layout plus the paywall; the iPhone app does the same from `Models.swift` (`planTrialEnds` is already decoded). The paused view must never be a blank or an error: an old iPhone build (1.5.24, already in review) sees 402s it already treats as "Pro required", and QA runs that build against a paused preview account.

## 4. How recording pauses

Principle: a paused account makes **zero** Rivian calls, and a trial or grace account makes exactly the calls it makes today. Rivian traffic can only fall.

One choke point carries the decision, so there is no per-pod flag to drift. The lease coordinator already reconciles every few seconds and already reaps vehicles outside an "authoritative" set: `db.ListSubscribableVehicleIDs` (`internal/db/vehicles.go`), wired in `cmd/rivolt/main.go` through `coord.SetAuthoritative`. A vehicle outside that set is released and unsubscribed on every pod within one reconcile, which is how a logout takes effect today.

- `ListSubscribableVehicleIDs` and the DB vehicle source feeding `leases.NewVehicleSource` gain one more predicate: the user has a `rivian.session` **and** `recording_allowed(user)`. `recording_allowed` is the section 2 logic as SQL over `users`, `entitlements` and the three settings passed as parameters, plus an `EXISTS` for billing-off and the demo account. It is one indexed query per reconcile, not per user in Go.
- **Shared trucks**: the set is `DISTINCT rivian_vehicle_id` over every member with a session, so one member who is allowed (trial, grace, Pro, grandfathered) keeps the truck recorded; the truck leaves the set only when no member is allowed. `RunSharedFeeds` fans a feed out to every member that holds the vehicle; it skips a paused follower (no rows written for a paused account), which costs no Rivian call either way. **Confirm** this skip: the alternative, recording a paused follower for free from a feed that exists anyway, is cheaper to build but contradicts "recording pauses".
- **Resume**: subscribing writes an entitlement row (Stripe webhook, Apple receipt) and calls `Invalidate`; the next reconcile on any pod puts the vehicle back in the set and the existing lease and `EnsureSubscribed` path acquires it. One reconcile, no new mechanism. The paused period leaves a gap in drives and charges; a drive that began during the gap is not reconstructed (the existing gap and backfill rules apply as for any outage).
- **Other Rivian callers** for a paused user, found by reading call sites in the first code PR and each given the same predicate: vehicle discovery's candidate query (`internal/vehiclediscovery`), `POST /api/settings/rivian/refresh-vehicles`, the vehicle prime that `/api/vehicles` runs, session refresh, receipts sync, and the expiry email job. Each gets a test that a paused user causes no Rivian call (the existing `CallRefused` counter shows refusals in prod).
- **Replica safety (design for N replicas)**: no in-memory state decides anything. The decision is a function of Postgres rows, the clock and settings that are identical on every pod (chart values). Pods whose clocks differ by seconds may disagree for one reconcile at a boundary; the lease fence already serialises ownership, so the worst case is one extra or one missing reconcile of streaming, never two owners. The entitlements cache TTL is the only delay for the API; the coordinator reads the table directly.

## 5. Banners and copy

Phase fields on `/api/auth/me` (additive, so old clients ignore them): `plan_phase` (`trial|grace|paused|pro|free`), `plan_trial_ends` (exists), `plan_trial_grace_ends`, `recording_paused` (bool). Notice and email wording is written once in Go (`internal/launchnotice`, `internal/billingmail`) and in `web/src/lib/proCopy.ts`, and the iPhone strings come from the same words.

| State | Where | Text (draft) |
|---|---|---|
| Trial, more than 7 days left | Plan card only, no banner | "Rivolt Pro trial: N days left. No card needed." |
| Trial, 7 days or fewer | Banner, web and iPhone | "Your Pro trial ends in N days. Subscribe to keep recording your truck." |
| Grace | Banner, not dismissible | "Your trial has ended. Recording stops on DATE unless you subscribe. Nothing is deleted." |
| Paused | Demo view with paywall, banner | "Recording is paused. Your history is kept; subscribe and recording resumes and everything shows again." |
| Founding, after founding end | Same banners as trial end, from the founding end | as above, naming the founding year |

If cheap: a **first-month summary** at trial end (drives, miles, charges, kWh from the account's own first 30 days) on the grace banner and in the one trial-end email. It reads data that exists; it is the last item of the build, and dropped if it needs a new query path.

Emails: one trial-ending email (7 days before) and one paused email, both service notices through the existing notice and outbox path with a claim row so replicas send once. **No notice or email goes to existing accounts** unless the lead approves it from this plan (grandfathered and founding accounts get no new mail from the switch itself; the founding-end notice, sent by the existing job at least 30 days before the end, carries the new text).

## 6. Paywall states

Web (`PlanCard`, settings Plan, the banner, the demo layout) and iPhone (`PlanView`, the banner, the demo view): `trial`, `grace`, `paused`, `pro`, `grandfathered free`. Stripe checkout during a trial already starts billing at the trial's end (`ActiveTrialEnd`), so subscribing early costs nothing extra. In-app purchase cannot do that: Apple charges at once and there is no App Store trial. The iPhone paywall during a trial says so in one line ("Apple charges you today; your trial days are not added on"). The app adds no link to web checkout (App Store rules). iPhone app changes ship with a later iOS release; the server fields are additive, so 1.5.24 keeps working.

## 7. Documents and copy that change

- **Terms** (`web/src/content/terms.md`, section 5 and the paying-for-Pro list): new "Last updated" date (policy page date rule); new frozen copy of today's text under its date, served at its dated URL, with its hash added to `terms-frozen.test.ts`; text matches the code and is never stricter than it. Wording: the free tier for accounts created before S stays as written; accounts created at or after S get a 30-day Pro trial with no card, then Pro is required to keep a truck connected and recording (a 7-day grace period after the trial); the demo is free; nothing is deleted; export and deletion stay free. Section 11 notice rules apply to existing accounts: nothing is taken from them, so no new notice is due. **The Terms must be live on prod before S.** Owner decides the text before the Terms PR merges.
- **Support** (`support.md` and `#free-and-pro`), **landing** (`LandingPage.tsx` including the sign-up line "Free to start; ..." which becomes "30 days of Pro on your truck, no card; then Rivolt Pro is $3.99 a month or $34.99 a year. The demo is free."), **sign-up copy** (`web/e2e/signup-v2-copy.pw.ts`, `internal/onboardmail/copy.go`), **README** and `docs/PRO_LAUNCH_COPY.md` (its "no trial" lines are superseded).
- **`internal/launchnotice/dated.go` `foundingBody`** and `RenderFoundingInApp`: today they say the account goes to the free tier's history window. New text: on that date the 30-day trial rules apply without a second trial: a 7-day grace period, then recording pauses until you subscribe; nothing is deleted; export stays free; subscribe from the Plan card. No free tier is promised. The subscribed branch is unchanged.
- **`ios/store/listing.md`** and `subscriptions.md`: edited in the repo, but shipped to App Store Connect only with a later iOS release; this goal never touches App Store Connect.

## 8. Tests

- `entitlements`: table tests for every group x phase x clock (before/after S, trial edge, grace edge, founding end, lapsed subscriber, grant end, redated founding, unset S = today's behaviour, billing off, demo, failed lookup fails open).
- Parity: an integration test runs the same cases through `Compute`/`Access` and through the SQL `recording_allowed`, so the two cannot drift.
- Coordinator integration: a vehicle leaves the set when its only member pauses and returns within one reconcile after a subscription row; a shared truck stays while one member is allowed; with N pods (the existing multi-pod harness) exactly one holds it in each state.
- A paused user causes no Rivian call at each call site in section 4 (mock client counts calls); a trial or grace user causes the same calls as a grandfathered one.
- API: connect refused for paused, open for trial and grace; data reads 402 for paused; export and delete open; `/api/auth/me` fields; old-client shape unchanged.
- Web: vitest for banners and `PlanCard` per phase; Playwright for sign-up copy, banner states and the paused demo view at 393 and 1440 px, light and dark. iOS: unit tests for the models and the banner states (simulator capture, no App Store Connect).
- Terms: frozen-hash test for the new dated copy; policy-date check; `noBeta` and `placeholders` tests stay green.

## 9. Order of work (each its own PR with its own reviewer)

1. This plan.
2. Settings and `Access`/synthetic trial (off unless `RIVOLT_PRO_ONLY_FROM` is set), `/api/auth/me` fields, parity test. No behaviour change with the setting unset.
3. Recording gate (coordinator sets, shared feeds, other Rivian callers) and connect/data gates.
4. Web banners, paywall states, landing, support, sign-up line; README.
5. Terms (new frozen copy and date) and the founding notice text. Merges and ships live on prod before S.
6. Mail (trial-ending, paused) and the first-month summary, if cheap.
7. iPhone banner and paywall states, listing text: ships with a later iOS release the owner tags.

Release: web and server through the normal flow (rc, QA gate with a real trial account and a real paused account on preview, final). S is set in the chart values only after the Terms are live, in its own infra PR. Verification on prod is by config read and counts (accounts by phase, vehicles leased against vehicles with an allowed member, Rivian call rate unchanged or lower), never by reading a user's data.

## 10. Open questions for the owner (answers change the plan)

1. Founding accounts at their end: grace then pause (recommended), or one fresh 30-day trial?
2. Grace keeps full Pro (recommended) or drops to a reduced view?
3. A pre-S subscriber who cancels after S returns to today's free tier (recommended, matches the Terms today), or counts as new?
4. A paused account that shares a truck with a paying member: skip recording its rows (recommended) or record from the shared feed?
5. Terms wording (owner decides text) and the switch instant S.
