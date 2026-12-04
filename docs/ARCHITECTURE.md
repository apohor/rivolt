# Rivolt architecture

**Status**: design doc. Target scale: **1000+ vehicles, single region**.
**Staged path**: (1) right decisions now → (2) self-hosted k8s → (3) managed cloud.

This document captures the architectural decisions that are expensive
to retrofit and therefore have to be right the first time. It is
deliberately narrow: decisions that shape the code and the schema,
not decisions that can be flipped via config.

Decisions marked **now** must be in place before Rivolt accepts a
second user. Decisions marked **self-host** are needed before the
service runs on a k8s cluster with more than one replica. Decisions
marked **cloud** are for the hosted-SaaS graduation and can wait.

---

## Scale target

The design target is **1000 vehicles, single region**, not "10k users
someday". Designing for 1000 concurrent Rivian websocket subscriptions
already forces most of the decisions that would matter at 10k; going
further adds cost without lessons.

Order-of-magnitude resource budget at 1000 vehicles:

| Resource                               | Steady state | Peak        | Notes                                      |
| -------------------------------------- | ------------ | ----------- | ------------------------------------------ |
| WS connections to Rivian               | ~1000        | ~1000       | One per vehicle; long-lived                |
| Goroutines for subs + reconnect        | ~3000        | ~6000       | ReadLoop + writer + reconnect timer each   |
| Outbound REST to Rivian                | 0.5 req/s    | 8 req/s     | Adaptive refresh; spikes during commute    |
| Inbound API req/s                      | ~3 req/s     | ~30 req/s   | Live panel viewers + periodic polling      |
| Sample rows written per day            | ~2M          | ~4M         | Partition by month from day one            |
| AI token spend / month                 | ~8M tokens   | ~12M tokens | Weekly digest + ad-hoc; ~$30/mo at mini    |
| Postgres steady CPU                    | <15%         | <50%        | `db.t4g.medium` headroom                   |

**The bottleneck is not your CPU or Postgres. It is the Rivian upstream
and your relationship with it.**

---

## Decision 1 — Monorepo, single binary, single container

**Status**: now.

- One git repo (`rivolt/`) contains server (`cmd/`, `internal/`), web
  (`web/`), iOS (`ios/`), Helm chart (`deploy/helm/rivolt/`), and
  docs.
- One Go binary serves the API **and** embeds the built web SPA via
  `embed.FS`. No separate web container.
- One container image per release: `ghcr.io/apohor/rivolt:vX.Y.Z`.

**Why not split?** Splitting server / web / iOS into separate repos or
containers pays off with multiple teams or a published public API.
Neither applies. The costs (CORS, version skew between web and API,
doubled CI, doubled observability, doubled YAML) start immediately
and are permanent; the benefits are zero at current scale. `git
subtree split` makes future extraction cheap; merging is painful —
so asymmetry favors staying together.

**The only future split worth planning for** is extracting the Helm
chart to its own release flow *if* Rivolt becomes something third
parties self-host at scale. That is a v1.x concern.

---

## Decision 2 — Multi-tenant from day one, enforced at the database

**Status**: now.

### Data model: one user owns many vehicles

The ownership graph is `user → vehicles → {drives, charges, samples,
subscriptions}`. Users always have 1+ vehicles; multi-vehicle
households are a first-class case from day one, not a post-MVP
upgrade:

- R1T + R1S in the same garage is the canonical Rivian-household
  configuration. Designing for it now costs nothing.
- Rivian's `GetVehicles` query returns an array; anything that
  treats it as a single-vehicle fetch is already wrong.
- The database schema already reflects this:
  `vehicles.user_id → users.id`, and every drive/charge/sample row
  references `vehicles.id` (not `user_id` directly) so a car
  transferring between accounts would rewire cleanly.

**Invariants**:

- Every user-scoped API route resolves `user_id` from the session
  and filters. Every vehicle-scoped route additionally verifies
  the target `vehicle_id` belongs to that `user_id` before doing
  anything else — otherwise `/api/state/:id` with a guessed UUID
  reads another tenant's car.
- The UI never assumes "the vehicle" is singular. There is always
  a vehicle picker (even if it collapses to a single tile when the
  user has one car). The iOS `HomeView` today picks `vehicles.first`
  as a stopgap; adding the picker is on the v0.9 checklist before
  shipping to anyone other than the operator.

### Row-level enforcement

Every row in every user-scoped table carries a `user_id UUID NOT NULL`.
Every store method takes a `userID` and filters by it. There are no
"global" caches, no background workers that operate on "all users"
without tenant awareness.

The `user_id` column is present on **every** table — not just on
`vehicles`. `drives.user_id` is denormalized from
`vehicles.user_id`, kept consistent by a trigger, because the
alternative (join through `vehicles` on every query) makes RLS
policies slower and more fragile. The denormalization is the price
of making tenant isolation cheap at query time.

As a safety net below application code, every user-scoped table has
**Postgres row-level security** enabled:

```sql
ALTER TABLE vehicles ENABLE ROW LEVEL SECURITY;
CREATE POLICY vehicles_tenant ON vehicles
    USING (user_id = current_setting('app.user_id')::uuid);
```

On every request, the Postgres session sets `app.user_id` from the
authenticated context. A missing filter in Go code cannot leak
another tenant's data — RLS is the last line of defence.

Introducing a `tenant_id` (distinct from `user_id`) today is not
necessary. The rename path is a find-and-replace; the hard part is
that every row already has a column to rename. So:

- **Today**: `user_id` everywhere. `tenant_id` is an alias if anything.
- **If/when organizations become a tier**: add a `tenants` table, a
  `user_tenants` join, and `tenant_id` joins `user_id` in the RLS
  policies. The schema migration is mechanical because the column
  already exists on every row.

**Anti-patterns to refuse in code review**:

- Any `SELECT ... FROM <tenant-scoped table>` without a `user_id = $1`
  predicate.
- Any goroutine launched in `main()` or `init()` that iterates over
  all users / vehicles / sessions.
- Any cache keyed by something other than `(user_id, ...)`.
- Any settings singleton. All settings live in a table keyed by user.

---

## Decision 3 — Credential envelope encryption with a pluggable sealer

**Status**: implemented (phase 1). `rivian.Session` is sealed today;
AI keys + per-user VAPID private keys are next in line.

Every third-party credential stored by Rivolt — Rivian tokens, OAuth
refresh tokens, AI provider API keys, web-push subscription secrets —
is encrypted at rest with envelope encryption.

```go
// internal/crypto/sealer.go
type Sealer interface {
    // Seal encrypts plaintext with a fresh per-blob DEK, wraps the
    // DEK with the KEK, and returns an opaque blob. userID is bound
    // as AES-GCM additional data on BOTH the DEK-wrap and the
    // payload, so a cross-user ciphertext swap fails to open.
    Seal(ctx context.Context, userID uuid.UUID, plaintext []byte) ([]byte, error)
    Open(ctx context.Context, userID uuid.UUID, blob []byte) ([]byte, error)
    KEKID() string
}
```

The on-wire blob layout is:

```
RVL\x01 | len(kekID) u8 | kekID | len(wrapNonce) u8 | wrapNonce |
len(wrappedDEK) u16 | wrappedDEK | len(payloadNonce) u8 | payloadNonce |
len(payloadCT) u32 | payloadCT
```

- Per-blob 256-bit **DEK**, generated fresh on every `Seal`, used to
  encrypt the plaintext with AES-256-GCM.
- A **KEK** wraps the DEK with AES-256-GCM. The wrapped DEK is
  length-prefixed and embedded in the same blob as the ciphertext.
- `kekID` is stamped in the blob header *and* mirrored to
  `user_secrets.kek_id` so a rotation job can find every row that
  still uses an old KEK via a single indexed query.

Rotation model: `NewEnvSealerFromEnv("RIVOLT_KEK", "RIVOLT_KEK_ROTATION"...)`
accepts a primary key (used for every new `Seal`) plus a list of
retained old keys (consulted only on `Open`, by matching `kekID` in
the blob header). Cutover is overlap-then-sweep — deploy with both
keys, run a background re-seal job, then drop the old key.

The threat model is database-at-rest: a DB dump, an offsite backup,
a compromised replica. Plaintext in process memory is **out of
scope** — a root-on-the-host attacker wins regardless.

Implementations:

- **phase 1**: `EnvSealer` — KEK read from `RIVOLT_KEK` env var
  (format `<kekID>:<base64-of-32-bytes>`). A `RIVOLT_ALLOW_NOOP_SEALER=1`
  escape hatch exists for local dev; the env var is deliberately
  ugly so it can never slip into a helm chart or compose file.
- **phase 2 (k8s)**: same `EnvSealer`, KEK delivered via
  SealedSecrets so the plaintext KEK lives only in the pod env.
- **phase 3 (cloud)**: `KMSSealer` — KEK lives in AWS KMS / GCP KMS
  / Vault Transit. `Seal`/`Open` hit the KMS API to wrap/unwrap the
  tiny (32-byte) DEK; ciphertext still lives in Postgres.
  One-line swap — no caller changes.

Plaintext credentials only exist in memory at the edge of request
handling. They are never logged, never written to disk, never sent
to observability vendors. A separate `user_secrets` table (rather
than sealed columns on `users`) keeps the hot row small, enables a
future replica-role split that can read `users` but not
`user_secrets`, and lets GDPR-delete cascade through a single
foreign key.

Inspired in part by Rivian Roamer's published credential policy
("passwords never stored; tokens stored encrypted; 6-month forced
re-link") — except Rivolt documents the mechanism, not just the
policy.

---

## Decision 4 — Server-side opaque sessions, not JWTs

**Status**: implemented. `internal/sessions` + migration 0006 +
`auth.Service.WithSessionStore` adapter.

Session cookies carry an **opaque random 32-byte token**, not
signed claims. The server stores `HMAC-SHA256(pepper, token)` —
never the token itself — so a DB dump alone can't forge sessions
without also owning the host-local pepper (reuses the existing
`RIVOLT_COOKIE_SECRET` env var).

```sql
CREATE TABLE sessions (
    id              UUID PRIMARY KEY,
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash      BYTEA NOT NULL,     -- HMAC(pepper, raw_token)
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    revoked_at      TIMESTAMPTZ,        -- soft-delete; janitor hard-deletes after grace
    user_agent      TEXT,
    ip_address      INET,
    device_label    TEXT
);
CREATE UNIQUE INDEX sessions_token_hash_idx ON sessions(token_hash);
CREATE INDEX sessions_user_id_idx ON sessions(user_id);
CREATE INDEX sessions_expires_at_idx ON sessions(expires_at);
```

Consequences:

- Revocation is `UPDATE sessions SET revoked_at = now()`. Instant,
  forensic-friendly (support can see a revoked row for a grace
  window before the janitor hard-deletes it).
- "Sign out all other devices" is `RevokeAllExcept(userID, keepID)`.
  Table-stakes for any multi-user product.
- `last_seen_at` writes are throttled to once per minute per
  session — avoids a DB write storm from live-reload tabs while
  keeping hijack-detection accurate to the minute.
- Session hijack detection: compare `ip_address` / `user_agent` on
  each request and flag drift. Not automated enforcement day one —
  just emit a metric, learn what normal looks like.
- Privilege-sensitive actions (password change, credential reset)
  should rotate the session ID.
- Proxy-header auth (`X-Forwarded-User` from oauth2-proxy etc.) was
  removed (N48): the server refuses to start while
  `RIVOLT_TRUSTED_PROXY_CIDR` is set. Sign in with OIDC.
- `ErrInvalidToken` is a single opaque sentinel covering
  bad-format / not-found / revoked / expired. Prevents side-channel
  on state.

**Why not JWT?** Stateless revocation is unsolved. Every "JWT with a
revocation list" design degenerates into a server-side session
lookup on every request, at which point JWT is paying complexity
costs for no benefit. The only JWT wins are in stateless-server
architectures, which Rivolt is not.

**Why HMAC+pepper and not bcrypt/argon2?** Session tokens are 32
bytes of cryptographic randomness, not passwords. Offline attack
resistance is dominated by entropy (256 bits) rather than work
factor. HMAC-SHA256 is cheap (no login latency cost), constant
time, and defeats the only realistic attack — a DB reader who
doesn't also own the host env.

---

## Decision 5 — Subscription ownership is sharded, leased, and reconciled

**Status**: self-host (becomes critical when N > 1 pods).

The central correctness challenge at 1000 vehicles: each Rivian
websocket subscription must be owned by **exactly one** pod at a
time. Not zero (no state updates), not two (duplicate upstream
load, duplicate writes, Rivian notices and throttles).

Design: **consistent hashing with Postgres-backed leases.** The lease
unit is the **vehicle**, not the user, because one user with two
cars can (and should) have those subscriptions on different pods:

- Sharding by `vehicle_id` spreads load evenly across pods when
  vehicle count per user is uneven (one household has 4 cars, most
  have 1).
- WS subscriptions are per-vehicle at the Rivian API level; there
  is no natural reason to colocate a user's two cars.
- The reconciliation math is simpler: the pod set and the vehicle
  set are independent inputs to the hash ring.

```sql
CREATE TABLE subscription_leases (
    vehicle_id      UUID PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    pod_id          TEXT NOT NULL,
    acquired_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL
);
CREATE INDEX ON subscription_leases (pod_id);
CREATE INDEX ON subscription_leases (expires_at);
```

`user_id` is denormalized onto the lease row (it's also on the
parent `vehicles` row) so the reconciliation loop can apply the
per-user `needs_reauth` kill switch (decision 8) without a join.

Every pod runs a **reconciliation loop** every ~30s:

1. Read the current pod set from k8s (via the downward API + a
   Service that publishes pod IPs, or via the k8s API with minimal
   RBAC). Sort deterministically; this is the hash ring.
2. For each vehicle this pod *should* own (per consistent hash),
   acquire or renew its lease:
   - `INSERT ... ON CONFLICT (vehicle_id) DO UPDATE SET pod_id = $me,
     expires_at = now() + interval '2 minutes' WHERE
     subscription_leases.pod_id = $me OR subscription_leases.expires_at < now()`
   - On success, ensure a WS subscription goroutine is running.
3. For each lease this pod *no longer* should own, release it
   (`DELETE ... WHERE pod_id = $me AND vehicle_id = $v`) and stop
   the goroutine.
4. On SIGTERM, release all leases synchronously before exit.

Properties:

- Pod death → leases expire in ≤2 min → another pod reconciles and
  takes over. During that window the vehicle has no live WS; REST
  fallback covers it.
- Rolling deploys → graceful shutdown releases leases, other pods
  pick them up within one reconciliation cycle (~30s).
- Hash-ring changes don't require coordination: every pod recomputes
  the ring independently from the (authoritative) pod set, and the
  leases serialize the result.

**Anti-patterns to refuse**:

- Every pod subscribing to every vehicle. Doubles upstream load per
  replica; Rivian will rate-limit you.
- Leader election via `k8s.io/client-go/tools/leaderelection` to make
  exactly one pod do subscriptions. Single point of failure for all
  vehicles, doesn't scale past one pod's memory.
- Lease TTLs shorter than the reconciliation interval (thrashing) or
  longer than 5 min (slow failover).

---

## Decision 6 — Reconnect storms are managed, not prevented

**Status**: self-host.

When a pod restarts, a Rivian endpoint blips, or a network partition
heals, naïve reconnect behaviour produces a thundering herd against
Rivian — exactly the traffic pattern that gets third-party clients
banned.

Controls:

- **Jittered exponential backoff** on every subscription, per-connection:
  `delay = min(base × 2^attempts, cap) × (0.5 + rand())`.
  `base=1s`, `cap=5min`. The `rand()` de-synchronizes the herd
  across vehicles; pure exponential alone doesn't.
- **Startup stagger**: when a pod boots and acquires N leases,
  spread initial WS connections over `N × 50ms` so 333 vehicles
  don't all hit Rivian in the first 100ms.
- **Circuit breaker on the upstream as a whole**: if Rivian returns
  5xx or 429 for > 10 requests in a 60s window, trip the breaker
  for 30s. Every subscription backs off; new subscriptions don't
  attempt at all. Emit a loud metric and structured log.
- **Kill switch**: a feature flag (row in a `flags` table or
  `config` table, read every ~10s) that stops all outbound Rivian
  traffic immediately. Togglable without a deploy. First thing to
  reach for if Rivian contacts you about traffic patterns.

---

## Decision 7 — Global upstream rate limit in Redis

**Status**: self-host.

Per-vehicle adaptive refresh is fine at small scale. At 1000 vehicles
with 200 simultaneously in `go` state during evening commute, the
outbound REST rate to Rivian can spike past 100 req/s. That's too
much.

Design: a **global token bucket** in Redis.

```
KEY rivolt:rivian:rest            → { tokens, last_refill_at }
KEY rivolt:rivian:rest:priority   → { tokens, last_refill_at }
```

- Main bucket: capacity 60, refill 30 tokens/s (tuned below safe
  ceiling, determined empirically).
- Priority bucket: capacity 20, refill 10 tokens/s. Reserved for
  user-initiated requests (live panel actively open, explicit
  refresh button).
- Check-and-decrement via a Lua script so the test-and-take is atomic
  across pods.

Why not Postgres? Row-level contention on a single bucket row is
poor across many pods; Redis' single-threaded nature gives you the
atomicity naturally. This is the one coordination primitive that
earns Redis a place in the stack.

Redis is **only used for transient coordination state**: token
buckets, ephemeral rate-limit counters, soft locks. Any Redis data
loss is survivable without user impact. Therefore: no Redis
persistence, no Redis clustering, a `cache.t4g.micro` survives
1000 vehicles with headroom.

---

## Decision 8 — Rivian errors are classified, not propagated

**Status**: now (the wrapper), self-host (the lifecycle automation).

Every Rivian API call goes through a single wrapper that classifies
errors into a closed set:

```go
type UpstreamErrorClass int

const (
    // Transient — retry with backoff.
    ErrClassTransient UpstreamErrorClass = iota
    // Upstream outage — circuit-break and retry later.
    ErrClassOutage
    // User action required — invalid token, expired password, MFA
    // reset. Stop calling Rivian for this user. Mark credentials
    // as "needs re-auth". Notify via push / email. Resume on
    // successful re-auth.
    ErrClassUserAction
    // Rate limited by Rivian. Back off globally.
    ErrClassRateLimited
    // Unknown — treat as transient but log loudly.
    ErrClassUnknown
)
```

The credential-failure workflow for `ErrClassUserAction` is the
single biggest determinant of your support load at 1000 vehicles.
Without it, one user with a revoked token causes thousands of
failed requests per day on your shared Rivian IP, which gets
*everyone* throttled.

Application code never sees raw HTTP errors from the Rivian client —
only the classified enum. Classification rules are centralized and
unit-tested against canned responses.

---

## Decision 9 — Time-series data is partitioned from day one

**Status**: now.

`samples` is the big table: ~2M rows/day at 1000 vehicles, ~700M
rows/year. Two options:

**Option A — Native Postgres partitioning** (picked):

```sql
CREATE TABLE samples (
    vehicle_id UUID NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    user_id    UUID NOT NULL,
    at         TIMESTAMPTZ NOT NULL,
    -- ... payload columns
    PRIMARY KEY (vehicle_id, at)
) PARTITION BY RANGE (at);

CREATE TABLE samples_2026_04 PARTITION OF samples
    FOR VALUES FROM ('2026-04-01') TO ('2026-05-01');
```

A monthly cron (or `pg_partman` extension) creates next month's
partition before month-end. Dropping old data:
`DROP TABLE samples_2025_01` — instant, no lock on live partitions.

**Retention, as built** (`internal/samples/retention.go`): the table is
`vehicle_state`, partitioned by month (`vehicle_state_yYYYY_MM`, UTC). With
`RIVOLT_SAMPLE_RETENTION_MONTHS=N` (unset or `0` keeps everything; less than 3
is refused at startup), a daily sweep drops every partition wholly older than
N months: `DETACH PARTITION … CONCURRENTLY` (the recorder keeps writing), then
`DROP TABLE`, one replica at a time (advisory lock), `lock_timeout 5s`, and an
interrupted detach is finished on the next run; each dropped partition is
logged and counted (`rivolt_sample_partitions_dropped_total`). Samples live at least N months
and less than N+1. Drives, charges and everything derived from them are
separate tables and stay; what goes is the per-sample detail behind old drive
and charge pages (charts, and the drive page's map, which is drawn from samples
today; `drives.route_polyline` is the fallback for an old drive's map). A
restore skips samples older than the cutoff and reports how many.

**Archive, as built** (N19, `internal/archive`): nothing is deleted. With
`RIVOLT_ARCHIVE_ENV` set (`prod`, `preview`; plus `RIVOLT_ARCHIVE_S3_ACCESS_KEY`
and `…_SECRET_KEY`; endpoint, bucket and region default to the in-cluster MinIO
and `rivolt-telemetry-archive`), a daily job takes the oldest month wholly older
than 90 days (`ArchiveAfterDays`) that has a (user, vehicle) without a verified
object. For each, it writes `<env>/v1/u=<user>/v=<vehicle>/YYYY-MM.csv.gz.enc`:
the rows as Postgres `COPY` CSV (all columns, ordered by `at`, UTC
timestamps) from one `REPEATABLE READ` snapshot, gzipped and encrypted in 64 KiB
AES-256-GCM chunks (STREAM) with the user's data key from `archive_keys`
(random, sealed with the KEK; deleting the user deletes it, which makes every
copy unreadable), plus a `.manifest.json` with counts, times and hashes. The
object is then read back to the end, decrypted, and must match the rows,
first/last `at` and hashes before `archive_months.verified_at` is set. It shares
the sample-maintenance advisory lock with thinning and retention, and runs
before them. Rows restored or imported into an archived month set
`needs_rearchive`; those are merged later, never rewritten from a thinned
partition. Logged per object; `rivolt_archive_objects_total{outcome}` and
`rivolt_archive_bytes_total`. Thinning and the retention drop pass the same
gate (`archive.MonthArchived`, else `ErrNotArchived`): every (user, vehicle)
with rows in the partition has a verified object that isn't waiting to be
re-archived or held back after an admin restore. Thinning checks it again under
its partition lock.
Deletion: account deletion and "delete your history" remove the user's data key
in their transaction (every copy of their objects is unreadable from then on),
queue the prefix in `archive_deletions`, and clear the user's rows from
thinning's detached `_full` copies; an hourly job deletes the queued objects
written before the request, so they are gone within 24 hours
(`rivolt_archive_deletions_overdue` counts any that aren't).
The backup download (`/api/data/backup`) reads a thinned month's samples back
from the user's objects in full detail, plus any of the month's database rows
an object lacks; a thinned month a vehicle has no readable object for falls
back to the reduced rows and is listed in the file's `samples_reduced_months`.
An object that turns out corrupt partway fails the download rather than
ending it short.
Rows written into an archived month (restore, import, replay: every
`samples.Store` insert path) flag it `needs_rearchive` in the same transaction.
The next archive run rewrites the object: from the database if the month wasn't
thinned, otherwise merged with the existing object in Postgres (the object's
rows win), written to `<key>.new`, verified, then to the key and verified
again. A flag the run's snapshot didn't see (a writer uncommitted then, or
later) survives it: writers bump `rearchive_gen`, and the run clears the flag
only if the counter is what its snapshot read.
An admin can put one archived vehicle-month back in full detail
(`POST /api/admin/archive/restore` on the admin site, or `rivolt archive
restore`, both audited, a dry run first): the object is read back whole and its
rows inserted, keeping any already there. A thinned month is then held at full
detail for a week (`rethin_after`), after which thinning reduces that vehicle
again, on its own. That re-thin deletes the vehicle's extra rows in place,
without the 7-day `…_full` undo copy a month's thinning keeps: it runs only
after the vehicle's rows matched its verified object exactly, so the object is
the undo (restore again). When thinning finds a month whose rows no longer match an
object (a write during the month's first archive), it flags that object for
re-archiving, so the next archive run heals it.

**Option B — TimescaleDB**:

Adopt when the first of these is true:
- Storage cost of vanilla Postgres samples > $50/mo.
- Query latency on multi-month aggregations > 500ms.
- Team is comfortable with a non-vanilla Postgres extension.

At 1000 vehicles, option A is enough. Option B becomes attractive
at ~10× that scale because of columnar compression (~10× size
reduction on samples-style data).

**Same treatment** for `drive_samples`, `charge_samples` — anything
with sample-row cardinality. `drives` and `charges` (one row per
session) stay unpartitioned; they're orders of magnitude smaller.

---

## Decision 10 — Observability is vendored, not self-hosted

**Status**: self-host (stub now, real in self-host phase).

- **Logs**: structured JSON (`slog`), with `user_id`, `vehicle_id`,
  `request_id`, `trace_id` injected from context. Shipped to a
  vendor (Grafana Loki, Datadog, Honeycomb — pick one, don't run
  your own).
- **Metrics**: Prometheus `/metrics` endpoint. Histogram buckets for
  request latency, counters for Rivian API results per class,
  gauges for subscription lease counts per pod, AI token spend per
  user. Scraped by the vendor's collector.
- **Traces**: OpenTelemetry SDK with the OTLP exporter. Spans for
  every HTTP handler, every Rivian upstream call, every AI
  provider call. Vendor-neutral at the SDK layer; switching
  vendors is config.

Self-hosting Prometheus + Grafana + Loki for a user-facing service
is a full-time job. Grafana Cloud's free tier (10k series, 50GB
logs/mo) handles 1000 vehicles with headroom. Pay-as-you-go beyond.

**What gets a metric**: every outbound Rivian call (classified),
every AI completion (provider + token spend), every subscription
lease acquire / release, every session created / revoked, every
authentication failure.

---

## Decision 11 — Secrets via the operator, not the repo

**Status**: self-host.

No secret ever lives in git, not even encrypted. `values.yaml` has
only non-secret configuration. Secrets arrive at runtime via:

- **self-host**: `kubernetes.io/tls` Secrets + `kubernetes.io/generic`
  Secrets, managed by the operator out-of-band (`kubectl create
  secret` or SealedSecrets for GitOps).
- **cloud**: **External Secrets Operator** (ESO) pulls from AWS
  Secrets Manager / GCP Secret Manager / Vault. Secret names
  referenced in Helm values; actual values fetched at pod start.

The KEK (decision 3) is itself a secret delivered by this path.

---

## Decision 12 — Identity moves to OIDC before cloud

**Status**: self-host (username/password still works; OIDC as the
recommended path). cloud (OIDC is the only path; password is
off).

Username/password is fine for a single self-hosted operator. It is
not fine for a hosted SaaS with 1000 users:

- Password reset flows are a support burden.
- Breach response (rotate every password) is operationally nasty.
- MFA bolt-on is more code than it should be.

Path: add **OIDC login** alongside username/password in self-host
phase. Users sign in with Google or GitHub. The OIDC client stores
only the `sub` claim mapped to a `users.id`. Password login stays
working so self-hosters don't need an IdP.

In cloud phase: password login is disabled by default. Self-hosters
flip a flag to re-enable it; hosted deployment runs OIDC-only.

---

## Decision 13 — Process memory is a cache of the database, correct for any number of replicas

**Status**: now. Reason it for N replicas (say 20), never for "both servers".

Any replica can serve any request, and replicas come and go. So state
held in one process is a copy, and a copy that nothing refreshes is a
bug waiting for the second replica. The Oct 2026 Rivian re-login
incident was exactly this: each pod loaded a user's Rivian session and
"needs re-auth" flag once and never looked again, so a sign-in on one
pod left the others on the dead session.

**The rule.** A PR that adds per-user or install-wide state held in
process memory (a map keyed by user, a `sync.Map`, a cached config or
client) must, **in the same PR**:

1. **Keep the source of truth in Postgres** (or Redis for coordination
   counters). Memory is only a cache of it.
2. **Give it an invalidation path that reaches every replica:** a
   versioned read (record the `updated_at` or version the copy was
   loaded from, re-check it on use at most every few seconds, and
   sweep everything loaded on a short timer), optionally sped up with
   `LISTEN/NOTIFY`. NOTIFY is never the only path, since a listener
   reconnect can drop notifications, and its payload carries a topic
   and key only, never values: any database role can `LISTEN`. Never
   pod-to-pod calls.
3. **Make writes that depend on the copy conditional on its version,**
   so a stale replica can't overwrite a newer decision (for example,
   flag "needs re-auth" only `WHERE` the session version is the one
   it used).
4. **Drop the copy when the user is deleted or disconnects,** on every
   replica: nothing per user outlives account deletion in memory.
5. **Add a multi-instance integration test:** at least three app
   instances on one database. Change the state through one instance
   and assert that every instance agrees within the bound. The test
   must fail without the fix.

**Exempt:** read caches derived from the database or public data
with a short TTL (minutes), that nothing writes back from. Say so in
the PR and in the type's comment.

**The same reasoning for anything that counts or runs:**

- **Rate limits** that bound abuse or cost (login and passkey
  failures, signup, upstream budgets) are shared, in Redis or
  Postgres, not per process; otherwise N replicas allow N times the
  limit. If the shared store is unreachable they fall back to a
  per-process limit, and they never fail open. A per-process limit
  is only for a guard on that process's own CPU, and says so.
- **Scheduled jobs and emails** run once cluster-wide: a per-row
  claim (`ON CONFLICT`, `FOR UPDATE SKIP LOCKED`, a conditional
  `UPDATE`) for anything that sends, and `pg_try_advisory_lock` for
  whole-table sweeps.
- **Connection pools** are sized from the replica count:
  (replicas + 1 surge pod) × per-pod pool, plus everything else,
  stays under `max_connections`. The system pool is 20 per pod while
  the request pool is off (it then serves requests too) and 10 once the
  request pool is on (`RIVOLT_DB_MAX_CONNS`, 1 to 100, overrides either);
  the request pool is 10 (`RIVOLT_REQUEST_DB_MAX_CONNS`); each pod also has a one-connection
  readiness pool that only the strict `GET /api/ready` uses (the chart counts it in
  `dbConnections`); `rivolt_db_pool_wait_total` rising
  steadily means a pool is too small for the load. Past that, use a session-mode
  pooler, never transaction mode (row-level security sets a
  per-connection setting).

---

## Web UI

The web app (`web/`, React + Vite + Tailwind, served by the Go binary) is a
five-tab shell: **Now · Activity · Money · Plan · Truck**
(`web/src/layout/tabs.ts`). Activity groups drives and charges behind a
Feed | Table | Map switcher (`?view=`); Plan appears when the trip planner
is enabled; the public demo at `demo.rivolt.dev` serves the same tabs under
`/demo` against the sample truck, read-only. Routes are unchanged underneath
(`/drives/:id`, `/charges/:id`, ...), so deep links keep working.

- **One look, no flags.** The old UI, its `ui_theme_next` flag and the
  per-user `money_tab_enabled` gate are gone (Oct 2026): every signed-in user
  gets the tab shell and the Money, Activity, Truck and Plan vs actual
  routes. `GET /api/ledger/enabled` still answers
  `{"enabled": true, "ui_theme_next": true}` for tabs running an older
  bundle. The look's CSS still hangs off `html[data-ui='next']`, set by every
  shell (`useApplyUiNext` in `web/src/lib/uiNext.ts`).
- **Styles** are split per area under `web/src/styles/`: `next-type.css` (the
  shared 11/12/14/24/36 type scale), `next-plan.css` (planner), `next-activity.css`
  (Activity tables); the rest is in `index.css`.
- **The planner** (`web/src/plan/`) is plumbing that `TripPlanPage` composes:
  `PlanTabs` (`?tab=`), `selection` (`PlanSelectionProvider`/`useSelectedStop`,
  one selected stop shared by map, list and sheet), `BottomSheet` (peek, half
  and full on phones, inline from 1024 px; a WAI-ARIA button handle with drag
  and keys), `RouteBar` and `routeBar.ts` (From/To, swap, departure, starting
  SoC, collapsed More options, one state object), and `reveal.ts` (scrolls an
  expanded stop card into view).
- **Version check.** `VersionBar` polls `GET /api/health` every minute while the
  tab is visible and on focus. A different version shows a "new version" bar on
  prod; preview reloads itself once the tab is hidden.
- **Service worker** (`web/public/sw.js`): an offline app shell plus Web Push
  handling. It never caches `/api/*`; hashed assets are cached lazily. Bump
  `CACHE_NAME` to invalidate. Because a controlling worker bypasses
  Playwright's request routing on WebKit, the e2e stub disables registration
  (`web/e2e/stub.ts`), so worker behaviour is checked by hand on preview.

---

## What we are explicitly *not* doing

To keep the design honest, the following are non-goals and will be
pushed back on if they come up in code review or planning:

- **Microservices.** One binary, one image, at every scale target
  here. A "subscription worker" split *might* make sense at 100k
  vehicles; it is net-negative at 1k.
- **Frontend/backend container split.** No CDN bill to cut, no
  separate team, no SSR requirement. All cost, no benefit.
- **Separate repos per app.** Monorepo wins on atomic cross-cuts,
  single docs surface, single CI story.
- **Multi-region.** 1000 vehicles fit in one region. Latency to
  Rivian upstream dominates; co-locate with them.
- **Read replicas.** Vanilla Postgres on a `db.t4g.medium` handles
  the write/read mix at this scale. Add replicas when
  `pg_stat_statements` shows read contention.
- **Kafka / NATS / any event bus.** `LISTEN/NOTIFY` + periodic
  reconciliation covers every distribution need here.
- **General-purpose caching (Redis) for data.** Redis is scoped to
  coordination primitives (rate limit buckets). Data caching is
  in-process LRU where it's worth anything at all.
- **Self-hosted Postgres in k8s** for cloud phase. Managed
  service, always. In self-host phase a k8s-native operator
  (CloudNativePG) is acceptable.
- **JWTs**. See decision 4.

---
## Change control

This doc is authoritative. Changes to it require a PR with a
rationale; "code says X, doc says Y" should always be resolved by
updating the doc or updating the code, not by ignoring the
mismatch.
