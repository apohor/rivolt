// Command rivolt is the single-binary server for the Rivolt Rivian companion.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	// Embed the IANA time zone database so TZ=America/New_York etc. work
	// even on distroless images that don't ship /usr/share/zoneinfo.
	_ "time/tzdata"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/adminaudit"
	"github.com/apohor/rivolt/internal/adminhealth"
	"github.com/apohor/rivolt/internal/adminonly"
	"github.com/apohor/rivolt/internal/ai"
	"github.com/apohor/rivolt/internal/aitaste"
	"github.com/apohor/rivolt/internal/api"
	"github.com/apohor/rivolt/internal/appauth"
	"github.com/apohor/rivolt/internal/applebill"
	"github.com/apohor/rivolt/internal/appleid"
	"github.com/apohor/rivolt/internal/appsettings"
	"github.com/apohor/rivolt/internal/archive"
	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/backfill"
	"github.com/apohor/rivolt/internal/bg"
	"github.com/apohor/rivolt/internal/cfaccess"
	"github.com/apohor/rivolt/internal/changelog"
	"github.com/apohor/rivolt/internal/chargers"
	"github.com/apohor/rivolt/internal/charges"
	"github.com/apohor/rivolt/internal/chargewatch"
	rivoltcrypto "github.com/apohor/rivolt/internal/crypto"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/demo"
	"github.com/apohor/rivolt/internal/drain"
	"github.com/apohor/rivolt/internal/drives"
	"github.com/apohor/rivolt/internal/drivewatch"
	"github.com/apohor/rivolt/internal/elevation"
	"github.com/apohor/rivolt/internal/email"
	"github.com/apohor/rivolt/internal/engage"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/firstscreen"
	"github.com/apohor/rivolt/internal/flags"
	"github.com/apohor/rivolt/internal/fleetbucket"
	"github.com/apohor/rivolt/internal/geocoding"
	"github.com/apohor/rivolt/internal/histwin"
	"github.com/apohor/rivolt/internal/hydra"
	"github.com/apohor/rivolt/internal/identity"
	"github.com/apohor/rivolt/internal/idp"
	"github.com/apohor/rivolt/internal/kratos"
	"github.com/apohor/rivolt/internal/launch"
	"github.com/apohor/rivolt/internal/leaseguard"
	"github.com/apohor/rivolt/internal/leases"
	"github.com/apohor/rivolt/internal/leftopen"
	"github.com/apohor/rivolt/internal/livekeys"
	"github.com/apohor/rivolt/internal/logging"
	"github.com/apohor/rivolt/internal/maps"
	"github.com/apohor/rivolt/internal/metrics"
	"github.com/apohor/rivolt/internal/milestones"
	"github.com/apohor/rivolt/internal/oidc"
	"github.com/apohor/rivolt/internal/onboardmail"
	"github.com/apohor/rivolt/internal/otadetails"
	"github.com/apohor/rivolt/internal/outbox"
	"github.com/apohor/rivolt/internal/packhealth"
	"github.com/apohor/rivolt/internal/passkeys"
	"github.com/apohor/rivolt/internal/planleg"
	"github.com/apohor/rivolt/internal/plugreminder"
	"github.com/apohor/rivolt/internal/push"
	"github.com/apohor/rivolt/internal/r2arrival"
	"github.com/apohor/rivolt/internal/radar"
	"github.com/apohor/rivolt/internal/ratelimit"
	"github.com/apohor/rivolt/internal/receipts"
	"github.com/apohor/rivolt/internal/recordgate"
	"github.com/apohor/rivolt/internal/retention"
	"github.com/apohor/rivolt/internal/rivian"
	"github.com/apohor/rivolt/internal/rivianexpiry"
	"github.com/apohor/rivolt/internal/samples"
	"github.com/apohor/rivolt/internal/secrets"
	"github.com/apohor/rivolt/internal/sessions"
	"github.com/apohor/rivolt/internal/settings"
	"github.com/apohor/rivolt/internal/signupgate"
	"github.com/apohor/rivolt/internal/signuprequests"
	"github.com/apohor/rivolt/internal/signupsource"
	"github.com/apohor/rivolt/internal/singleton"
	"github.com/apohor/rivolt/internal/statement"
	"github.com/apohor/rivolt/internal/stripebill"
	"github.com/apohor/rivolt/internal/syntheticplan"
	"github.com/apohor/rivolt/internal/tirelow"
	"github.com/apohor/rivolt/internal/tracing"
	"github.com/apohor/rivolt/internal/trips"
	"github.com/apohor/rivolt/internal/vehiclediscovery"
	"github.com/apohor/rivolt/internal/weather"
	"github.com/apohor/rivolt/internal/web"
	"github.com/apohor/rivolt/internal/webcarry"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/redis/go-redis/v9"
)

// version is stamped by the Docker build via -ldflags. The default
// "dev" is overridden per build; releases are cut by tagging a
// commit that already has a successful build (see the tag-validate
// gate in .github/workflows/build.yml).
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--help", "-h", "help":
			printUsage()
			return
		case "prestop":
			os.Exit(runPrestop(os.Args[2:], os.Stderr))
		case "migrate":
			os.Exit(runMigrate(os.Args[2:]))
		case "reprice":
			exitRepair(runReprice(os.Args[2:]))
		case "repair-charge-fragments":
			exitRepair(runRepairChargeFragments(os.Args[2:]))
		case "repair-charge-energy":
			exitRepair(runRepairChargeEnergy(os.Args[2:]))
		case "repair-phantom-charges":
			exitRepair(runRepairPhantoms(os.Args[2:]))
		case "repair-charge-blips":
			exitRepair(runRepairBlips(os.Args[2:]))
		case "repair-charge-close-stale":
			exitRepair(runRepairCloseStale(os.Args[2:]))
		case "repair-shared-vehicle-copy":
			exitRepair(runRepairSharedCopy(os.Args[2:]))
		case "repair-charge-stretched":
			exitRepair(runRepairStretched(os.Args[2:]))
		case "repair-r2-history":
			exitRepair(runRepairR2History(os.Args[2:]))
		case "repair-route-gaps":
			exitRepair(runRepairRouteGaps(os.Args[2:]))
		case "repair-route-points":
			exitRepair(runRepairRoutePoints(os.Args[2:]))
		case "announce":
			os.Exit(runAnnounce(os.Args[2:]))
		case "entitlements-founding":
			os.Exit(runEntitlementsFounding(os.Args[2:]))
		case "grant-pro":
			os.Exit(runGrantPro(os.Args[2:]))
		case "launch-notice":
			os.Exit(runLaunchNotice(os.Args[2:]))
		case "launch-preflight":
			os.Exit(runLaunchPreflight(os.Args[2:]))
		case "archive":
			os.Exit(runArchive(os.Args[2:]))
		case "ai-eval":
			os.Exit(runAIEval(os.Args[2:], os.Stdout, os.Stderr))
		case "open-charges":
			os.Exit(runOpenCharges(os.Args[2:], os.Stdout, os.Stderr))
		default:
			// Anything that is not a flag is a subcommand this binary does not have. Starting the
			// server for it would boot a second Rivolt in a pod whose chart execs a subcommand the
			// image predates (new chart, old image).
			if isUnknownSubcommand(os.Args[1]) {
				fmt.Fprintf(os.Stderr, "rivolt: unknown command %q\n", os.Args[1])
				os.Exit(2)
			}
		}
	}
	runServer()
}

// isUnknownSubcommand reports whether the first argument is a word rather than a flag.
func isUnknownSubcommand(arg string) bool { return arg != "" && !strings.HasPrefix(arg, "-") }

func printUsage() {
	fmt.Fprintf(os.Stderr, `rivolt — self-hosted Rivian companion

Usage:
  rivolt          Start the HTTP server (default)
  rivolt --help   Show this help
  rivolt repair-charge-fragments [--apply] [--user NAME] [--since T] [--until T]
                  [--max-gap 200s] [--backup FILE]
                  Merge back-to-back pieces of one charging session that
                  carry a running energy total into one row. Dry run
                  unless --apply; --apply needs --user/--since/--until
                  and writes a CSV backup first.
  rivolt ai-eval [--budget USD] [--inputs N]
                  Run the recap, efficiency and advice prompts on the candidate Claude models over demo inputs
                  and print the answers side by side (reads ANTHROPIC_API_KEY; no database, no server).
  rivolt open-charges snapshot [--out FILE | --configmap NAME [--namespace NS]] [--roll-hash H] | verify --snapshot FILE [--roll-from EPOCH] [--roll-hash H]
                  The release roll's open-charge check (reads RIVOLT_VERIFY_DATABASE_URL, a read-only role): snapshot the open charges
                  before the roll, verify after it that each is still one row (exit 1: split, vanished, stalled).
  rivolt migrate [--check]    apply pending database migrations (or list them); for deployments that migrate in a job
  rivolt reprice [--user NAME] [--ids FILE] [--detect [--min-confidence X]] [--apply --backup FILE] | --restore-csv FILE
                  Classify legacy charge prices and re-price DC fast
                  charges stored at the home rate (dry run unless --apply)
  rivolt repair-charge-close-stale [--ids-out FILE]                       (dry run: counts and the sha256; closes open-state rows of dormant accounts)
  rivolt repair-charge-close-stale --apply --expect-count N --expect-sha SHA --backup CSV
  rivolt repair-charge-close-stale --restore BATCH [--apply]
  rivolt repair-shared-vehicle-copy --from VEHICLE --to VEHICLE --since T --until T   (dry run: counts and the sha256; copies a shared vehicle's gap)
  rivolt repair-shared-vehicle-copy ... --apply --expect-count N --expect-sha SHA --backup CSV | --to VEHICLE --undo BATCH [--apply --expect-sha SHA]
  rivolt repair-charge-stretched [--ids-out FILE] [--flagged-out FILE]    (dry run: counts and the sha256 of the capped ids)
  rivolt repair-charge-stretched --apply --expect-count N --expect-sha SHA --backup CSV
  rivolt repair-charge-stretched --restore BATCH [--apply]
  rivolt repair-charge-energy [--since DATE] [--ids-out FILE]            (dry run: counts per model)
  rivolt repair-charge-energy --apply --ids FILE --user NAME --backup FILE
  rivolt repair-charge-energy --restore-json FILE [--apply]
  rivolt repair-route-gaps [--since T] [--until T] [--min-gap-m N]        (dry run: counts and the id-list sha256)
  rivolt repair-route-gaps --apply --expect-count N --expect-sha SHA --backup CSV [--valhalla-url URL]
  rivolt repair-route-gaps --restore-csv FILE [--apply]
  rivolt repair-route-points [--since T] [--until T]                      (dry run = the audit: counts and the id-list sha256, no positions)
  rivolt repair-route-points --apply --expect-count N --expect-sha SHA --backup CSV
  rivolt repair-route-points --restore-csv FILE [--apply]
                  Stored drive routes holding a point off the globe: drop it, keep the rest
  rivolt repair-r2-history --vehicle ID --since T --until T [--apply --backup CSV]
  rivolt repair-r2-history --vehicle ID --restore-csv FILE [--apply]
                  Rebuild a vehicle's drives and charges in a window
                  from its samples (R2s recorded before park/sleep came
                  from Parallax). Dry run unless --apply; CSV backup
                  first; one transaction; never migrates.
  rivolt launch-notice --launch-date YYYY-MM-DD [--apply] [--test-to USER_ID]
                  [--exclude-user ID|NAME ...] [--rate 2]
                  The Rivolt Pro launch notice: an in-app notice for every
                  account and a service email to every verified address,
                  once each. Dry run prints counts only; --apply refuses
                  after the launch date and states the same dates on a
                  retry; --test-to emails one account and writes nothing.
  rivolt announce --subject S --body-file FILE [--apply] [--sent-log FILE]
                  [--test-to USER_ID] [--exclude-user ID|NAME ...] [--rate 2]
                  One-time service email to active users through the
                  configured mailer, one message each. Dry run lists
                  user id prefixes only; --apply sends and records each
                  user id in --sent-log so a re-run resumes; --test-to
                  sends to one user. Never migrates; never prints emails.
  rivolt entitlements-founding --launch T [--apply --expect-count N --expect-sha SHA]
                  Rivolt Pro: Pro free for one year from launch to every
                  account that exists at launch (the demo excluded). Dry
                  run lists user id prefixes and an ids hash; --apply
                  needs that count and hash, grants in one transaction,
                  checks founding rows = accounts - demo, and is
                  idempotent. Never migrates; never prints emails.
  rivolt grant-pro --email ADDR --until YYYY-MM-DD --reason TEXT [--dry-run] | --revoke --email ADDR --reason TEXT [--dry-run]
                  Pro at no charge for ONE account, found by its sign-in
                  email, until a date (after today, at most 400 days).
                  Refused when the account already has Pro that ends later.
                  One transaction with its admin audit row; --dry-run writes
                  nothing; --revoke ends a grant early. Prints the email masked.
  rivolt launch-preflight [--launch T] [--offline] [--no-db]
                  Read-only report before the Rivolt Pro flip: the launch
                  list, the founding dry-run counts, the Terms and notice
                  pages, billing settings (names, never values), the Stripe
                  webhook, the app's Redis TIME permission and the Stripe
                  account. Writes nothing; exit 1 when something stops the
                  flip. The report holds prod figures: share it privately.
  rivolt repair-phantom-charges --ids FILE [--apply --backup CSV]
  rivolt repair-phantom-charges --restore BATCH | --restore-csv FILE [--apply]
  rivolt repair-charge-blips [--ids-out FILE]                              (dry run: counts and the id-list sha256)
  rivolt repair-charge-blips --apply --expect-count N --expect-sha SHA --backup CSV
  rivolt repair-charge-blips --restore BATCH | --restore-csv FILE [--apply]
                  Delete audited phantom live charges (dry run unless
                  --apply; --user required; CSV backup first; never
                  migrates the database; --restore/--restore-csv undo)

Environment:
  RIVOLT_OIDC_TRUST_UNVERIFIED_EMAIL=true
                                 let an email the IdP did not verify be an
                                 account key (unsafe with permissive IdPs).
                                 Default false.
  RIVOLT_TRUST_FIRST_PARTY_EMAILS=false
                                 count Rivolt's own Kratos/Hydra emails as
                                 verified only if Kratos verified them (for
                                 open-registration Kratos). Default true.
  RIVOLT_SIGNUP_DISABLED=true    close sign-up: no /signup page or API, no
                                 access requests, and a first sign-in by an
                                 unknown OIDC/Kratos identity is refused.
                                 Existing and admin-created users, the
                                 RIVOLT_BOOTSTRAP_ADMIN_EMAIL address and the
                                 first user of an empty install still work.
                                 Default false.
  ADDR, DATA_DIR, VAPID_SUBJECT, OPENAI_API_KEY, ANTHROPIC_API_KEY, GEMINI_API_KEY
  RIVIAN_CLIENT=stub|live|mock|replay   (default: stub)
  RIVOLT_REPLAY_SOURCE=sample    replay: use the generated sample truck
                                 (cmd/sampletruck) instead of a recorded
                                 vehicle. Off unless set.
  RIVOLT_REPLAY_SOURCE_VEHICLE   replay: Rivian id of the vehicle whose
                                 recorded history demo vehicles replay.
  RIVOLT_REPLAY_FROM/_TO         replay: optional corpus bounds (RFC 3339
                                 or YYYY-MM-DD).
  RIVOLT_REPLAY_BACKFILL         replay: history recorded on first connect
                                 (Go duration, default 720h).
  RIVOLT_REPLAY_VEHICLE_IMAGES   replay (preview only): JSON list of plain https Rivian
                                 image URLs for the replay vehicles
  RIVOLT_REPLAY_ALLOWED_USERS    replay: comma-separated usernames allowed a
                                 demo vehicle; "*" for everyone (default:
                                 nobody).
  RIVOLT_RIVIAN_LIVE_FORBIDDEN=true  Refuse to boot with a live Rivian
                                 client (preview: replay/mock/stub only).
  RIVOLT_RIVIAN_PERMIT=observe|enforce  Count (observe) or also refuse (enforce)
                                 requests to Rivian that carry neither the
                                 owner's fence token nor a holder marker.
                                 Default: off.
  RIVOLT_FORWARD_REPLAY_TEST=1   Test switch: the owner forwarder also applies
                                 to the replay client. Refused unless
                                 RIVOLT_RIVIAN_LIVE_FORBIDDEN=true and
                                 RIVIAN_CLIENT=replay.
  RIVOLT_OUTBOX_SHADOW=1         Also record each drive and charge close as an
                                 outbox row (nothing reads it yet; the direct
                                 hooks are unchanged). Default: off.
  RIVOLT_DEMO_TILES_PER_CLIENT_PER_MIN / _GLOBAL_PER_MIN
                                 demo: anonymous map-tile budgets per
                                 client and per install, requests/min
                                 (default 1200 / 12000).
  RIVOLT_RESET_DATA=1            Wipe drives/charges/vehicle_state for the
                                 legacy "local" user on boot, then continue.
                                 Vehicles/settings/push are preserved.
`)
}

// replayRedisPrefixOK reports whether replay mode may use the shared
// Redis live-state store under prefix. Replay frames must never land in
// prod's keyspace: an unset prefix defaults to "rivolt", prod's, so
// replay requires an explicit, different one.
func replayRedisPrefixOK(prefix string) bool {
	p := strings.TrimSpace(prefix)
	return p != "" && p != "rivolt"
}

func runServer() {
	// Build the slog handler:
	//   RIVOLT_LOG_LEVEL = debug|info|warn|error  (default: info)
	//   RIVOLT_LOG_FORMAT = json|text             (default: json)
	// ContextHandler wraps whatever inner handler we pick so every
	// log line emitted while serving a request automatically gets
	// request_id / user_id / vehicle_id / trace_id from context —
	// no callsite changes needed in internal/* packages.
	level := parseLogLevel(os.Getenv("RIVOLT_LOG_LEVEL"))
	var inner slog.Handler
	switch strings.ToLower(os.Getenv("RIVOLT_LOG_FORMAT")) {
	case "text":
		inner = slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level})
	default:
		inner = slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})
	}
	logger := slog.New(logging.NewContextHandler(inner))
	slog.SetDefault(logger)

	// Settings that no longer exist are refused, not ignored (header sign-in, N48).
	if err := removedSettingError(os.Getenv); err != nil {
		logger.Error("refusing to start: " + err.Error())
		os.Exit(1)
	}

	// The free tier's history window: RIVOLT_FREE_HISTORY_MONTHS is its length (12 when unset); a length below 12 applies only to accounts
	// created at or after RIVOLT_FREE_HISTORY_CUTOFF (existing accounts keep 12), and nothing shorter than 12 applies while that is unset.
	if err := histwin.Configure(os.Getenv(histwin.MonthsEnv)); err != nil {
		logger.Error("refusing to start: " + err.Error())
		os.Exit(1)
	}
	if err := histwin.ConfigureCutoff(os.Getenv(histwin.CutoffEnv)); err != nil {
		logger.Error("refusing to start: " + err.Error())
		os.Exit(1)
	}

	// Standalone public demo (RIVOLT_DEMO_ONLY): refuse a half-configured
	// install, then make sure no sign-in, mail, push or AI subsystem can
	// come up from stray environment, before any flag default reads it.
	if demo.StrayOnly() {
		logger.Warn("RIVOLT_DEMO_ONLY is set but RIVOLT_DEMO is not: IGNORING it; this is not a demo install. Remove the variable.")
	}
	if demo.MisconfiguredOnly() {
		logger.Error("RIVOLT_DEMO_ONLY needs the replay sample demo (RIVOLT_DEMO=true, RIVIAN_CLIENT=replay, RIVOLT_REPLAY_SOURCE=sample, no RIVOLT_REPLAY_SOURCE_VEHICLE)")
		os.Exit(1)
	}
	if demo.OnlyEnabled() {
		demoOnlyScrubEnv(logger)
	}

	// Admin deployment (RIVOLT_ADMIN_ONLY): same image, admin surface only,
	// behind Cloudflare Access, no background work. Refuse a half-configured
	// install, and build the Access verifier now so a bad team domain or an
	// empty allowlist stops the boot.
	adminOnlyMode := adminonly.Enabled(os.Getenv)
	var accessVerifier *cfaccess.Verifier
	if adminOnlyMode {
		if problems := adminonly.Problems(os.Getenv); len(problems) > 0 {
			for _, p := range problems {
				logger.Error("RIVOLT_ADMIN_ONLY: " + p)
			}
			os.Exit(1)
		}
		v, err := cfaccess.New(cfaccess.Config{
			TeamDomain: os.Getenv("RIVOLT_ACCESS_TEAM_DOMAIN"),
			Aud:        os.Getenv("RIVOLT_ACCESS_AUD"),
			Emails:     cfaccess.ParseEmails(os.Getenv("RIVOLT_ADMIN_EMAILS")),
			// Optional, for automation (QA on preview). Never set on prod.
			ServiceTokens: cfaccess.ParseList(os.Getenv("RIVOLT_ACCESS_SERVICE_TOKENS")),
		}, logger)
		if err != nil {
			logger.Error("RIVOLT_ADMIN_ONLY: cloudflare access config", "err", err.Error())
			os.Exit(1)
		}
		accessVerifier = v
		if strings.TrimSpace(os.Getenv("RIVOLT_PUBLIC_BASE_URL")) == "" {
			logger.Warn("admin-only: RIVOLT_PUBLIC_BASE_URL is unset; signup links in approval emails will point at this admin host, which users can't open",
				"base_url", os.Getenv("RIVOLT_BASE_URL"))
		}
		if st := cfaccess.ParseList(os.Getenv("RIVOLT_ACCESS_SERVICE_TOKENS")); len(st) > 0 {
			logger.Warn("admin-only: Access service tokens are accepted at the outer door (automation); prod must not set this", "tokens", len(st))
		}
		logger.Info("admin-only: serving the admin surface behind Cloudflare Access; background work is off")
	}

	// User-facing links the server composes (the signup link in approval
	// emails) use the public site's origin. RIVOLT_BASE_URL is this host's
	// own origin (OIDC callbacks); on the admin deployment the two differ,
	// so RIVOLT_PUBLIC_BASE_URL names the public site there.
	publicBaseURL := firstNonEmpty(os.Getenv("RIVOLT_PUBLIC_BASE_URL"), os.Getenv("RIVOLT_BASE_URL"))

	// The process role (RIVOLT_ROLE, zero-downtime design §2.6): which subsystems this process starts. all, the default, is every one.
	role, err := parseRolePlan(os.Getenv)
	if err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}
	role.AdminOnly, role.DemoOnly, role.Demo = adminOnlyMode, demo.OnlyEnabled(), demo.Enabled()
	var outboxStore *outbox.Store // built once, where the close hooks are wired or where the sender is
	logger.Info("process role", "role", string(role.Role))

	addr := flag.String("addr", envOr("ADDR", ":8080"), "HTTP listen address")
	dataDir := flag.String("data-dir", envOr("DATA_DIR", "./data"), "directory for the SQLite database and caches")
	vapidSubject := flag.String("vapid-subject", envOr("VAPID_SUBJECT", "mailto:rivolt@invalid"),
		"VAPID JWT subject. Must be a real mailto: or https: URL for iPhone — Apple's push service rejects @example addresses.")
	vapidPub := flag.String("vapid-public-key", os.Getenv("VAPID_PUBLIC_KEY"), "VAPID public key (optional; generated on first run if unset)")
	vapidPriv := flag.String("vapid-private-key", os.Getenv("VAPID_PRIVATE_KEY"), "VAPID private key (optional; generated on first run if unset)")
	openAIKey := flag.String("openai-api-key", os.Getenv("OPENAI_API_KEY"), "OpenAI API key (or OPENAI_API_KEY env)")
	anthropicKey := flag.String("anthropic-api-key", os.Getenv("ANTHROPIC_API_KEY"), "Anthropic API key (or ANTHROPIC_API_KEY env)")
	geminiKey := flag.String("gemini-api-key", firstNonEmpty(os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY")), "Google Gemini API key (or GEMINI_API_KEY / GOOGLE_API_KEY env)")
	flag.Parse()
	// Keys from env or a mounted secret often end in a newline;
	// a whitespace-only key counts as unset.
	*openAIKey, *anthropicKey, *geminiKey = strings.TrimSpace(*openAIKey), strings.TrimSpace(*anthropicKey), strings.TrimSpace(*geminiKey)
	// AI provider keys are install-wide ("operator pays the bill"
	// for all users on this rivolt). They are persisted in the
	// app_settings table (envelope-encrypted via crypto.Sealer)
	// and managed through /api/admin/settings/ai. The CLI flags /
	// env vars remain accepted as a one-time seed for first boot
	// — once a value is in app_settings, the stored row wins,
	// so rotating a key from the admin UI takes effect even if
	// the helm chart still has the old one in env. See
	// internal/settings.NewManager + internal/appsettings.

	memLimit := applyMemoryLimit()
	logger.Info("rivolt starting",
		"version", api.RunningVersion(version),
		"addr", *addr,
		"data_dir", *dataDir,
		"tz", time.Now().Location().String(),
		"go_memory_limit", memLimit,
	)

	// sigCtx ends at SIGINT/SIGTERM and starts the shutdown. ctx, which every background loop, the monitors and the forwarder run under,
	// outlives it: a draining pod keeps the groups it holds recording, and keeps the account sync, flags poll, token release and the rest
	// running, while it waits for their drives (P2b). The drain cancels ctx once the wait is over, which is what SIGTERM did before.
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, workCancel := context.WithCancel(context.Background())
	defer workCancel()
	// SIGUSR1 from `rivolt prestop` (the chart's exec preStop hook) starts the drain. Registered
	// first thing: an unhandled SIGUSR1 would end the process.
	drainSigs := notifyDrain()

	// Bring up OTel before anything that might want to record a
	// span (DB pings, Rivian token refresh on boot). Init returns
	// a no-op shutdown when RIVOLT_OTEL_ENABLED is unset, so the
	// docker-compose / single-binary path stays untouched.
	tracingShutdown, err := tracing.Init(ctx, version)
	if err != nil {
		logger.Error("tracing init failed", "err", err.Error())
		os.Exit(1)
	}
	defer func() {
		// Bounded shutdown — Tempo or its OTLP receiver being
		// unreachable should not stall pod termination.
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tracingShutdown(sctx); err != nil {
			logger.Warn("tracing shutdown error", "err", err.Error())
		}
	}()

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		logger.Error("cannot create data dir", "path", *dataDir, "err", err.Error())
		os.Exit(1)
	}

	// Postgres is the only backend as of v0.4.2. The data dir still
	// holds auto-generated secrets (cookie_secret, VAPID keys) so
	// the volume mount stays.
	var pgPool *sql.DB
	{
		dsn := postgresDSN()
		if dsn == "" {
			logger.Error("DATABASE_URL (or DB_HOST/DB_USER/DB_PASSWORD/DB_NAME) is required")
			os.Exit(1)
		}
		// 5 minutes covers the worst-case migration we ship
		// (0007's partition swap on an already-populated
		// vehicle_state heap). Ping itself is sub-second; only
		// migrations can legitimately take this long, and they
		// run exactly once per upgrade.
		// OpenWithRetry first waits up to 60 s for Postgres to be
		// reachable (a fresh pod can lack a route for a moment), and
		// the listener below is not up until it returns, so readiness
		// stays false meanwhile.
		pctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		p, err := db.OpenWithRetry(pctx, dsn, 60*time.Second, logger)
		cancel()
		if err != nil {
			logger.Error("postgres open failed", "err", err.Error())
			os.Exit(1)
		}
		pgPool = p
		logger.Info("postgres connected")
		// What this process runs with, for the admin site's Deploy config page (no secret values; see internal/deployconfig).
		writeDeployConfig(ctx, role, pgPool, deployConfigReport(os.Getenv, os.Environ(), os.Hostname, role, version), logger)
		// Read-only reporting role (Grafana's Postgres datasource):
		// SELECT on an allowlist of non-secret tables. The role is
		// created by CNPG on its own schedule, so re-apply after boot
		// too; grants are idempotent and cheap. See internal/db/readonly.go.
		// The request role (row-level security, stage 1): its grants only. Nothing
		// connects as it yet; stage 2 gives request handling a pool of its own.
		// Re-applied like the reporting role's, since CNPG creates it on its own
		// schedule and a later migration's table needs the narrowing. See
		// internal/db/app_role.go.
		if appRole := os.Getenv("RIVOLT_APP_ROLE"); appRole != "" && !adminOnlyMode {
			role.start("db_app_grants", func() {
				t := time.NewTicker(6 * time.Hour)
				defer t.Stop()
				for {
					gctx, gcancel := context.WithTimeout(ctx, 30*time.Second)
					db.EnsureAppGrants(gctx, pgPool, appRole, logger)
					gcancel()
					select {
					case <-ctx.Done():
						return
					case <-t.C:
					}
				}
			})
		}
		// The repair role (M4-4): the repair CLIs' audited operator path. The server applies its grants like the others', when the role is
		// there; off unless RIVOLT_REPAIR_ROLE=1 (the role is created by the infra repo, not on every install).
		if os.Getenv("RIVOLT_REPAIR_ROLE") == "1" && !adminOnlyMode {
			role.start("db_repair_grants", func() {
				t := time.NewTicker(6 * time.Hour)
				defer t.Stop()
				for {
					gctx, gcancel := context.WithTimeout(ctx, 30*time.Second)
					db.EnsureRepairGrants(gctx, pgPool, logger)
					gcancel()
					select {
					case <-ctx.Done():
						return
					case <-t.C:
					}
				}
			})
		}
		if readonlyRole := os.Getenv("RIVOLT_READONLY_ROLE"); readonlyRole != "" && !adminOnlyMode {
			role.start("db_readonly_grants", func() {
				t := time.NewTicker(6 * time.Hour)
				defer t.Stop()
				for {
					gctx, gcancel := context.WithTimeout(ctx, 30*time.Second)
					db.EnsureReadonlyGrants(gctx, pgPool, readonlyRole, logger)
					gcancel()
					select {
					case <-ctx.Done():
						return
					case <-t.C:
					}
				}
			})
		}
	}

	// appMetrics owns the Prometheus registry. Built before the request pool (its no-user counter), the rivian client
	// (the breaker observer) and the lease coordinator (the leases gauge), so each can wire in at construction.
	// The strict /api/ready check (internal/api/ready.go): its own one-connection pool, opened lazily, never used by requests.
	readyCfg, readySite, err := readyConfig(os.Getenv, postgresDSN())
	if err != nil {
		logger.Error("readiness", "err", err.Error())
		os.Exit(1)
	}
	if readyCfg.DB != nil {
		defer readyCfg.DB.Close()
	}
	logReadyConfig(logger, readyCfg, readySite)
	readyCheck := api.NewReadyCheck(readyCfg)
	appMetrics := metrics.New()
	// The HA lease guard (RIVOLT_LEASE_GUARD, off by default: nil guard, nothing wired). A mode that is on but unusable stops the boot.
	leaseGuard, err := buildLeaseGuard(os.Getenv, func(client, result string) { appMetrics.OutboundWhileFenced.WithLabelValues(client, result).Inc() })
	if err != nil {
		logger.Error("lease guard", "err", err.Error())
		os.Exit(1)
	}
	edgeGuard, err := buildEdgeGuard(os.Getenv, leaseGuard, logger)
	if err != nil {
		logger.Error("edge guard", "err", err.Error())
		os.Exit(1)
	}
	leaseFirstRead(sigCtx, leaseGuard)
	if leaseGuard != nil {
		role.start("lease_guard", func() { leaseGuard.Run(sigCtx) })
		logger.Info("lease guard on", "mode", string(leaseGuard.Mode()))
	}
	api.SetNavRoutePrecisionObserver(func(result string) { appMetrics.NavRoutePrecisionTotal.WithLabelValues(result).Inc() })
	// The design-key list (features.design_preview): read from RIVOLT_LIVE_KEYS_FILE (the chart's mounted ConfigMap) every 10 s, so a key change needs no restart.
	// RIVOLT_DESIGN_PREVIEW is the fallback for a pod that starts without a good file (the migration release); a bad value there is fatal, never dropped.
	liveKeys, err := livekeys.New(os.Getenv("RIVOLT_LIVE_KEYS_FILE"), os.Getenv("RIVOLT_DESIGN_PREVIEW"), logger)
	if err != nil {
		logger.Error("design keys", "err", err.Error())
		os.Exit(1)
	}
	appMetrics.Registry().MustRegister(liveKeys.Collectors()...)
	role.start("live_keys_poll", func() { liveKeys.Run(ctx.Done(), livekeys.PollInterval) })
	api.SetDesignKeysReady(liveKeys.Ready) // a pod with no good design-key list is not ready (see internal/livekeys)
	logger.Info("design keys loaded", "keys", strings.Join(liveKeys.Keys(), ","), "sha", liveKeys.SHA(), "source", liveKeys.Source())
	// The chart's image tag, projected by the chart (the file /api/health reads); empty off-cluster, then the stamp stands in.
	podTag, _ := os.ReadFile("/etc/podinfo/image-tag")
	appMetrics.SetBuildInfo(strings.TrimSpace(string(podTag)), version)
	rivian.SetCloseHookObserver(func(typ string) { appMetrics.CloseHooksFiredTotal.WithLabelValues(typ).Inc() })
	registerProcessRole(appMetrics.Registry(), role.Role)
	secrets.SetSessionDecryptObserver(func(site string) {
		if !slices.Contains(metrics.SessionDecryptSites, site) {
			site = "other"
		}
		appMetrics.SessionDecrypts.WithLabelValues(site).Inc()
	})
	registerMigrateMetrics(appMetrics)
	var planElevation api.ElevationBlocking // the recorder's DEM resolver when ELEVATION_ENABLED=1: the plan reads the climb along each leg from it
	planRadar, rerr := newPlanRadar(os.Getenv, appMetrics)
	if rerr != nil {
		logger.Error("radar", "err", rerr.Error())
	}
	weatherClient, werr := newWeatherClient(os.Getenv, appMetrics)
	if werr != nil {
		logger.Error("weather", "err", werr.Error())
		os.Exit(1)
	}
	db.SetPinObserver(func(job string) { appMetrics.DBPinGateFullTotal.WithLabelValues(job).Inc() })
	for _, job := range []string{"archive", "samples_thin", "samples_retention", "drain_leader"} {
		appMetrics.DBPinGateFullTotal.WithLabelValues(job)
	}
	singleton.SetObserver(func(job, outcome string) { appMetrics.SingletonRunsTotal.WithLabelValues(job, outcome).Inc() })
	appMetrics.RegisterDBPool("system", pgPool)
	if pgPool != nil {
		n, why := db.SystemPoolSize(os.Getenv)
		logger.Info("system database pool", "max_conns", n, "because", why)
	}

	// The Pro plan (internal/entitlements). RIVOLT_BILLING is off by default: every account is Pro, nothing is read, nothing is sold
	// (self-hosted installs). Billing on reads the entitlements table, the demo account always being Pro. Built here so the push service
	// (Live Activities are Pro) and the API share one.
	plannerProFrom, err := entitlements.ParsePlannerProFrom(os.Getenv(entitlements.PlannerProFromEnv))
	if err != nil {
		logger.Error("refusing to start: " + err.Error())
		os.Exit(1)
	}
	proOnly, err := entitlements.ParsePolicy(os.Getenv(entitlements.ProOnlyFromEnv), os.Getenv(entitlements.TrialDaysEnv), os.Getenv(entitlements.TrialGraceDaysEnv))
	if err != nil {
		logger.Error("refusing to start: " + err.Error())
		os.Exit(1)
	}
	// The Pro-only model's pause (docs/PRO_ONLY_MODEL.md section 4): with billing on and RIVOLT_PRO_ONLY_FROM set, a paused account's session is
	// not used. One condition, read by every query that picks sessions or vehicles to stream. Unset: no gate, every query as it was.
	if proOnly.On() && rivian.ParseBoolEnv(os.Getenv("RIVOLT_BILLING")) {
		recordgate.Set(entitlements.RecordingAllowedSQL(proOnly, "now()", demo.UserID(), recordgate.Alias))
		logger.Info("pro-only model on: a paused account is not recorded", "from", proOnly.From, "trial_days", int(proOnly.Trial.Hours()/24), "grace_days", int(proOnly.Grace.Hours()/24))
	}
	entitlementsSvc := entitlements.New(pgPool, entitlements.Config{PlannerProFrom: plannerProFrom, Policy: proOnly, Billing: rivian.ParseBoolEnv(os.Getenv("RIVOLT_BILLING")), Demo: demo.UserID(), Log: logger, StripeManage: stripePortalConfigured(os.Getenv, publicBaseURL),
		OnLookupError: func() { appMetrics.EntitlementsLookupErrors.Inc() }})
	// Stripe's webhook (Pro 7): only when the signing secret is configured; without it the route does not exist. A subscription change
	// drops the account's cached plan on this pod (the others see it within the cache's TTL).
	var stripeWebhook http.Handler
	var stripeBilling *stripebill.Service
	// Account deletion cancels the account's Stripe subscriptions first, or queues the cancel for this retrier (Pro 8). Built whenever there
	// is a database, with or without a Stripe key: a server with no key queues every cancel until one is configured, never skips one.
	var stripeClosure *stripebill.AccountClosure
	if pgPool != nil {
		var sc *stripebill.Client
		if key := strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_SECRET_KEY")); key != "" {
			sc = &stripebill.Client{SecretKey: key, Lease: leaseCheck(leaseGuard, "stripe")}
		}
		stripeClosure = &stripebill.AccountClosure{DB: pgPool, Client: sc, Log: logger, CapPriceID: strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_PRICE_YEARLY")), Report: func(pending int, oldest time.Duration) {
			appMetrics.StripeCancelPending.Set(float64(pending))
			appMetrics.StripeCancelOldestSeconds.Set(oldest.Seconds())
		}}
		role.start("stripe_cancel_retrier", func() { stripeClosure.RunRetrier(ctx, 5*time.Minute) })
	}
	// The fallback outcomes of /api/vehicles exist at 0 from boot, so the first one is an increase.
	for _, outcome := range []string{"stored", "empty", "error", "skipped", "unsynced"} {
		appMetrics.VehiclesFallbackTotal.WithLabelValues(outcome).Add(0)
	}
	// The open live charge rows now, by what the vehicle's latest frame says (#1670). Every replica exports the same figures, so the series
	// does not drop out when one pod does.
	if pgPool != nil {
		appMetrics.OpenCharges.WithLabelValues("charging").Set(0)
		appMetrics.OpenCharges.WithLabelValues("not_charging").Set(0)
		appMetrics.OpenCharges.WithLabelValues("no_frame").Set(0)
		appMetrics.OpenChargesOldestSeconds.WithLabelValues("charging").Set(0)
		appMetrics.OpenChargesOldestSeconds.WithLabelValues("not_charging").Set(0)
		appMetrics.OpenChargesOldestSeconds.WithLabelValues("no_frame").Set(0)
		role.start("chargewatch", func() {
			chargewatch.Run(ctx, pgPool, 5*time.Minute, time.Now, func(s chargewatch.Summary) {
				appMetrics.ChargewatchLastSuccess.Set(float64(time.Now().Unix()))
				appMetrics.OpenCharges.WithLabelValues("charging").Set(float64(s.Charging))
				appMetrics.OpenCharges.WithLabelValues("not_charging").Set(float64(s.NotCharging))
				appMetrics.OpenCharges.WithLabelValues("no_frame").Set(float64(s.NoFrame))
				appMetrics.OpenChargesOldestSeconds.WithLabelValues("charging").Set(s.OldestChargingSec)
				appMetrics.OpenChargesOldestSeconds.WithLabelValues("not_charging").Set(s.OldestNotChargingSec)
				appMetrics.OpenChargesOldestSeconds.WithLabelValues("no_frame").Set(s.OldestNoFrameSec)
			}, func(err error) {
				logger.Warn("open-charge watch: measuring failed; the rivolt_open_charges gauges keep their last values", "err", err.Error())
			})
		})
	}
	// Miles driven that no drive row covers, and miles moved with gear or power state empty, per vehicle over the last 3 hours (the Dec 2026
	// R2 misses: frames kept arriving, drives did not). Every replica exports the same figures, like chargewatch.
	if pgPool != nil {
		dwExport := &drivewatch.Exporter{Miles: appMetrics.DrivewatchMiles, Moved: appMetrics.DrivewatchMoved}
		role.start("drivewatch", func() {
			drivewatch.Run(ctx, pgPool, 5*time.Minute, time.Now, func(s drivewatch.Summary) {
				dwExport.Report(s)
				appMetrics.DrivewatchLastSuccess.Set(float64(time.Now().Unix()))
				for _, v := range s.Vehicles {
					if v.Unrecorded >= 1 {
						logger.Warn("drive-capture watch: miles with no drive recorded", "vehicle", drivewatch.Label(v.ID),
							"unrecorded_mi", fmt.Sprintf("%.1f", v.Unrecorded), "blind_mi", fmt.Sprintf("%.1f", v.Blind), "window", drivewatch.Window.String())
					}
				}
			}, func(err error) {
				logger.Warn("drive-capture watch: measuring failed; the rivolt_drivewatch gauges keep their last values", "err", err.Error())
			})
		})
	}
	// The launch dashboard's counts (entitlement rows by source and status, accounts), no user labels, refreshed every five minutes.
	if rivian.ParseBoolEnv(os.Getenv("RIVOLT_BILLING")) {
		appMetrics.BillingEnabled.Set(1)
	}
	if pgPool != nil {
		role.start("entitlement_stats", func() {
			entitlements.RunStats(ctx, pgPool, demo.UserID(), 5*time.Minute, func(st entitlements.Stats) {
				appMetrics.Entitlements.Reset()
				for k, n := range st.ByKind {
					appMetrics.Entitlements.WithLabelValues(k[0], k[1]).Set(float64(n))
				}
				appMetrics.Accounts.Set(float64(st.Accounts))
				appMetrics.PayingTwice.Set(float64(st.PayingTwice))
			})
		})
		// The engagement dashboard's active users (sessions seen in 1/7/30 days, app vs web), no user labels, every five minutes.
		role.start("active_users", func() {
			db.RunActiveUsers(ctx, pgPool, demo.UserID(), 5*time.Minute, func(a db.ActiveUsers) {
				for k, n := range a {
					appMetrics.ActiveUsers.WithLabelValues(k[0], k[1]).Set(float64(n))
				}
			})
		})
	}
	if secret := strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_WEBHOOK_SECRET")); secret != "" && pgPool != nil {
		wh := &stripebill.Handler{DB: pgPool, Secret: secret, Invalidate: entitlementsSvc.Invalidate, Log: logger, Lease: leaseCheck(leaseGuard, "stripe"),
			// The US-only guard: a billing address outside the US is counted and logged (country code only); the account keeps Pro.
			OnNonUS: func(string) { appMetrics.BillingNonUSTotal.Inc() },
			// The launch dashboard's counts: deliveries by type and outcome, the lag, and payment failures.
			Observe: func(typ, outcome string) {
				appMetrics.StripeWebhookEvents.WithLabelValues(stripebill.MetricType(typ), outcome).Inc()
			},
			ObserveLag: func(d time.Duration) { appMetrics.StripeWebhookLag.Observe(d.Seconds()) },
			OnBilling:  func(kind string) { appMetrics.BillingEvents.WithLabelValues(kind).Inc() }}
		if key := strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_SECRET_KEY")); key != "" {
			sc := &stripebill.Client{SecretKey: key, Lease: leaseCheck(leaseGuard, "stripe")}
			wh.Countries = sc
			wh.Canceller = sc // a full refund also ends the subscription (stripe_cancel_retrier repeats it when Stripe is down)
		}
		stripeWebhook = wh
	}
	// Hosted Checkout and the Customer Portal (Pro 7b): only with a secret key and both prices; otherwise the routes do not exist.
	if key := strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_SECRET_KEY")); key != "" && pgPool != nil {
		prices := map[string]string{
			"month": strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_PRICE_MONTHLY")),
			"year":  strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_PRICE_YEARLY")),
		}
		if !stripePortalConfigured(os.Getenv, publicBaseURL) {
			logger.Error("RIVOLT_STRIPE_SECRET_KEY is set but RIVOLT_STRIPE_PRICE_MONTHLY, RIVOLT_STRIPE_PRICE_YEARLY or the public base URL is not; Stripe Checkout stays off")
		} else {
			stripeBilling = &stripebill.Service{
				Client: &stripebill.Client{SecretKey: key, Lease: leaseCheck(leaseGuard, "stripe")}, DB: pgPool, Plans: entitlementsSvc,
				Prices: prices, BaseURL: strings.TrimRight(publicBaseURL, "/"),
				AutomaticTax: rivian.ParseBoolEnv(os.Getenv("RIVOLT_STRIPE_AUTOMATIC_TAX")),
				// The payment method configuration every Checkout session uses (cards, Link, Apple Pay, Google Pay). Unset: Checkout refuses.
				PaymentMethodConfig: strings.TrimSpace(os.Getenv("RIVOLT_STRIPE_PAYMENT_METHOD_CONFIG")),
				Invalidate:          entitlementsSvc.Invalidate,
			}
		}
	}

	// StoreKit (Pro 5): only when RIVOLT_APPLE_IAP_BUNDLE_ID is set; without it the routes do not exist. With billing on, the product list is required.
	// A half-configured deployment stops here rather than accepting any product under the bundle.
	appleIAP, appleErr := applebill.ConfigFromEnv(os.Getenv, rivian.ParseBoolEnv(os.Getenv("RIVOLT_BILLING")))
	if appleErr != nil {
		logger.Error("StoreKit is misconfigured; refusing to start", "err", appleErr.Error())
		os.Exit(1)
	}
	var appleNotifications http.Handler
	var appleTransaction *applebill.Transaction
	if appleIAP != nil && pgPool != nil {
		verifier, verr := applebill.NewVerifier()
		if verr != nil {
			logger.Error("StoreKit: Apple's root certificate could not be loaded; refusing to start", "err", verr.Error())
			os.Exit(1)
		}
		appleNotifications = &applebill.Handler{DB: pgPool, Verifier: verifier, Config: appleIAP, Invalidate: entitlementsSvc.Invalidate, Log: logger,
			Observe: func(outcome string) { appMetrics.AppleNotificationsTotal.WithLabelValues(outcome).Inc() }}
		appleTransaction = &applebill.Transaction{DB: pgPool, Verifier: verifier, Config: appleIAP, Invalidate: entitlementsSvc.Invalidate, Log: logger,
			SandboxRefused: func() { appMetrics.AppleSandboxRefusedTotal.Inc() }}
		if appleIAP.AcceptSandbox {
			appMetrics.AppleSandboxAccepting.Set(1)
		} else {
			// The flag is on only while a version is in review: when it goes off, what the review account bought ends with it.
			if n, err := applebill.EndSandbox(ctx, pgPool); err != nil {
				logger.Warn("StoreKit: could not end Sandbox entitlements", "err", err.Error())
			} else if n > 0 {
				logger.Info("StoreKit: ended Sandbox entitlements", "count", n)
			}
		}
		logger.Info("StoreKit enabled", "environment", appleIAP.Environment, "accept_sandbox", appleIAP.AcceptSandbox)
	}

	// Row-level security, stage 2: the pool request handling uses. Unset (the default) it is pgPool itself; see requestpool.go.
	// pgPool stays the system pool: the monitor and recorder, background jobs, admin and pre-auth paths.
	requestDB, closeRequestDB, rerr := openRequestSide(ctx, os.Getenv, pgPool, func(c context.Context) {
		appMetrics.RequestAcquiresWithoutUser.WithLabelValues(api.RoutePatternFromContext(c)).Inc()
	}, logger)
	if rerr != nil {
		logger.Error("request pool", "err", rerr.Error())
		os.Exit(1)
	}
	defer closeRequestDB()

	// Per-user data-plane factories. Each handler/recorder
	// resolves f.For(uid) on demand so writes always land under
	// the correct user_id. Factories are cheap; *Store
	// instances are cached internally.
	resolverFactory := db.NewVehicleResolverFactory(pgPool)
	drivesFactory := drives.NewFactory(pgPool, resolverFactory)
	chargesFactory := charges.NewFactory(pgPool, resolverFactory)
	samplesFactory := samples.NewFactory(pgPool, resolverFactory)
	settingsFactory := settings.NewFactory(pgPool)
	pushFactory := push.NewFactory(pgPool)
	// Envelope-encrypted secret store. Backs the rivian.Session
	// blob (previously plaintext in settings_kv) and, later, AI
	// keys + per-user VAPID private keys.
	//
	// RIVOLT_KEK is required in production (32-byte AES-256 key,
	// base64-encoded, prefixed with "<kekID>:"). Absence is
	// tolerated only when RIVOLT_ALLOW_NOOP_SEALER=1 — strictly
	// for the local dev workstation; the env-var name is
	// deliberately long and ugly so it never ends up in a helm
	// chart or compose file.
	var secretsStore *secrets.Store // system pool (the monitor, auth, admin); the request-side one is in reqStores
	var sealer rivoltcrypto.Sealer
	if pgPool != nil {
		s, serr := buildSealer(logger)
		if serr != nil {
			logger.Error("sealer setup failed — refusing to start", "err", serr.Error())
			os.Exit(1)
		}
		sealer = s
		secretsStore = secrets.New(pgPool, sealer)
		logger.Info("secret store ready", "kek_id", sealer.KEKID())
	}

	// The stores request handling uses, on the request pool (the same *sql.DB as pgPool when RIVOLT_REQUEST_DATABASE_URL is unset).
	// The monitor, recorder and jobs keep the system-pool ones above. The pool-on integration tests build theirs the same way.
	reqStores := api.NewRequestStores(requestDB, pgPool, sealer)

	// Operational flag store backs the Rivian upstream kill
	// switch (ARCHITECTURE decision 6). Non-critical: when open
	// fails we log and carry on — the hot path treats a nil
	// store as "gate always open", matching the legacy
	// pre-kill-switch behavior.
	// The preview's simulated drive and charge buttons exist on the admin site only, and only when asked for and when a live Rivian client is
	// forbidden outright (admin-preview sets both); prod's admin site sets neither, so the routes are not there.
	var replaySim api.SimRunner
	var sampleHistory api.SampleHistoryRunner
	if adminOnlyMode && pgPool != nil && rivian.SimControlsEnabled(os.Getenv) {
		replaySim = rivian.NewSimControl(rivian.NewFlagsSimStore(pgPool))
		sampleHistory = &demo.SampleHistoryWriter{DB: pgPool, Drives: drivesFactory, Charges: chargesFactory, Getenv: os.Getenv}
	}
	flagsStore, err := flags.OpenStore(ctx, pgPool, logger)
	if err != nil {
		logger.Warn("flags store unavailable", "err", err.Error())
	}
	if flagsStore != nil {
		role.start("flags_poll", func() { flagsStore.Start(ctx) })
	}

	// VAPID is server-wide (push_vapid is a single-row table).
	// Subscriptions are per-user via pushFactory; the Service
	// only needs the keypair to sign outbound notifications, so
	// it's wired against a server-scoped store that can read/write
	// VAPID without binding to a user. Per-user fan-out
	// (digest sender) constructs its own service per request.
	var pushSvc *push.Service
	if pgPool != nil && !demo.OnlyEnabled() {
		serverPushStore := push.NewServerStore(pgPool)
		vapid, verr := push.LoadOrGenerateVAPID(ctx, serverPushStore, *vapidPub, *vapidPriv, *vapidSubject)
		if verr != nil {
			logger.Warn("VAPID setup failed", "err", verr.Error())
		} else {
			// Every series starts at 0 so increase() sees the first failure after a pod start.
			for _, o := range push.PushOutcomes {
				for _, svc := range push.PushWebServices {
					appMetrics.PushSendsTotal.WithLabelValues("web", svc, o)
				}
				appMetrics.PushSendsTotal.WithLabelValues("apns", "apple", o)
			}
			pushSvc = push.NewService(serverPushStore, vapid, logger).
				ObserveSends(func(channel, service, outcome string) {
					appMetrics.PushSendsTotal.WithLabelValues(channel, service, outcome).Inc()
				}).
				WithLease(leaseCheck(leaseGuard, "webpush"))
			if cerr := push.CheckVAPIDSubject(vapid.Subject); cerr != nil {
				logger.Warn("VAPID_SUBJECT will be refused by Apple web push; set a real mailto: or https: contact", "err", cerr.Error())
			}
			// The iPhone app's push (Apple Push Notification service). Off unless
			// all four RIVOLT_APNS_* values are set; an incomplete or unusable
			// key is logged and leaves it off rather than stopping the server.
			apnsCfg := push.APNsConfig{
				KeyID: os.Getenv("RIVOLT_APNS_KEY_ID"), TeamID: os.Getenv("RIVOLT_APNS_TEAM_ID"),
				KeyPEM: os.Getenv("RIVOLT_APNS_KEY"), Topic: os.Getenv("RIVOLT_APNS_TOPIC"),
			}
			if apnsCfg.Enabled() {
				if a, aerr := push.NewAPNs(apnsCfg); aerr != nil {
					logger.Warn("APNs disabled", "err", aerr.Error())
				} else {
					pushSvc.WithAPNs(a.WithLease(leaseCheck(leaseGuard, "apns")))
					logger.Info("APNs enabled", "topic", a.Topic())
					// The charging Live Activity: off unless RIVOLT_APNS_LIVE is set.
					if live := strings.EqualFold(os.Getenv("RIVOLT_APNS_LIVE"), "true") || os.Getenv("RIVOLT_APNS_LIVE") == "1"; live {
						pushSvc.WithLive(true)
						logger.Info("APNs live activities enabled")
					}
				}
			}
			// Notification text is kept 24 hours for the app to fetch; sweep it hourly.
			role.start("push_notifications_sweep", func() {
				t := time.NewTicker(time.Hour)
				defer t.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-t.C:
						pctx, pcancel := context.WithTimeout(ctx, time.Minute)
						if n, perr := push.PurgeNotifications(pctx, pgPool); perr != nil {
							logger.Warn("push notifications sweep failed", "err", perr.Error())
						} else if n > 0 {
							logger.Info("push notifications sweep", "deleted", n)
						}
						if n, perr := push.PurgeActivities(pctx, pgPool); perr != nil {
							logger.Warn("push activities sweep failed", "err", perr.Error())
						} else if n > 0 {
							logger.Info("push activities sweep", "deleted", n)
						}
						pcancel()
					}
				}
			})
		}
	}

	var rivianClient rivian.Client
	var accountRegistry rivian.AccountRegistry
	// monitorRegistry holds one *StateMonitor per user with a live
	// session, each wired to that user's per-user data-plane stores.
	// Built unconditionally; live mode populates it from the boot
	// hydrate sweep below, and Login/Logout drive the runtime
	// lifecycle. Nil in stub mode.
	var monitorRegistry *rivian.MonitorRegistry
	// sharedRedis is the Redis client (when configured) used by the
	// rate limiter and the live-session persistence layer. Hoisted to
	// the function scope so the post-switch monitorRegistry wiring
	// can install a LiveStateStore factory against the same client.
	var sharedRedis *redis.Client
	// redisUp is true once sharedRedis has answered: at boot, or later when the
	// retrying limiter connects. The live-state store is gated on it, so it can be
	// installed before Redis is reachable and start working when it is.
	var redisUp atomic.Bool
	// settingsMgr is constructed further below (after sealer + auth
	// setup) but the recorder's drive-close hook factory needs to
	// reference it before the boot hydrate sweep starts new monitors.
	// Declared here so the closure captures the variable; the late
	// assignment populates it before any drive actually closes.
	var settingsMgr *settings.Manager
	// appMetrics owns the Prometheus registry. Built before the
	// rivian client so the breaker observer (which writes to the
	// breaker gauge/counter) and the lease coordinator (which
	// writes to the leases gauge) can both wire in at construction.
	db.ServerEventObserver = func(event, outcome string) { appMetrics.ServerEventsTotal.WithLabelValues(event, outcome).Inc() }
	// Every new account from a signup (OIDC callback or token sign-up): the funnel's signup_created and rivolt_signups_total by client and
	// source (internal/signupsource).
	db.SignupObserver = func(ctx context.Context, uid uuid.UUID, info signupsource.Info) {
		api.RecordSignup(ctx, appMetrics, uid, info)
	}
	rivian.RecorderWriteFailureObserver = func(kind string) { appMetrics.RecorderWriteFailuresTotal.WithLabelValues(kind).Inc() }
	// Every kind the recorder reports starts at 0, so a missing series means a broken scrape, not "no failures".
	for _, kind := range []string{"drive_upsert", "charge_upsert", "stale_drive", "stale_charge"} {
		appMetrics.RecorderWriteFailuresTotal.WithLabelValues(kind)
	}
	rivian.WSFrameDropObserver = appMetrics.WSFramesDroppedTotal.Inc
	// /metrics is served only on its own listener, never on the public
	// router: the Ingress routes every path to the main port, so a
	// /metrics route there is public (counts, route names, rate-limit
	// state). RIVOLT_METRICS_ADDR sets the address (default :9090); "off"
	// disables the listener.
	metricsAddr := strings.TrimSpace(os.Getenv("RIVOLT_METRICS_ADDR"))
	if metricsAddr == "" {
		metricsAddr = ":9090"
	}
	if strings.EqualFold(metricsAddr, "off") {
		metricsAddr = ""
		if !role.PublicRoutes {
			logger.Warn("RIVOLT_METRICS_ADDR=off on a role with no public routes: this pod has no other way to be seen", "role", string(role.Role))
		}
	}
	// Transactional email client. RIVOLT_MAIL_PROVIDER picks the backend
	// (resend, the default, or cloudflare); the matching provider's
	// credentials plus RIVOLT_EMAIL_FROM must be set for the client to
	// actually send, otherwise the approve handler still returns the
	// magic-link in the response so the admin can forward it manually.
	// Built here (ahead of the rivian client) so the per-user reauth
	// sink can capture it and email a user whose Rivian session died.
	mailCfg := mailConfigFromEnv()
	mailCfg.Counter = emailMetricsAdapter{m: appMetrics}
	// Optional: operator notices go here instead of the From address
	// (preview sets a test sink so its sign-ups never mail the operator).
	mailCfg.OperatorNoticeTo = os.Getenv("RIVOLT_EMAIL_OPERATOR_NOTICE_TO")
	mailer := email.New(mailCfg).WithLease(leaseCheck(leaseGuard, mailCfg.Provider))
	if mailer != nil {
		logger.Info("email sender enabled", "provider", mailCfg.Provider, "from", mailCfg.From)
	}
	// Install-wide Redis key prefix. Defaults to "rivolt"; the preview
	// environment sets "rivolt-preview" so preview and prod can share
	// one Redis without colliding on the rate-limiter token buckets
	// (per-user livestate keys are already disjoint by user_id, but
	// the limiter classes are install-wide constants). Hoisted out
	// of the rivian-client switch so the livestate factory below
	// can read the same value.
	// RIVOLT_REPLICA_DIVISOR is how many replicas may run at once (replicas plus the rolling-update
	// surge; the chart sets it). While Redis cannot answer, the Rivian call budget and the planner
	// quota each fall back to 1/this of the shared limit per pod, so the pods together stay inside it.
	replicaDivisor := replicaDivisorFromEnv(os.Getenv)
	logger.Info("redis fallback limits", "replica_divisor", replicaDivisor)
	redisKeyPrefix := strings.TrimSpace(os.Getenv("RIVOLT_REDIS_KEY_PREFIX"))
	if redisKeyPrefix == "" {
		redisKeyPrefix = "rivolt"
	}
	// purgeUserCaches deletes what this install holds of a deleted user in Redis (the live-state
	// snapshots, which carry coordinates, for up to two hours): after an account deletion here, and
	// when this pod learns of one made on another pod. Best effort; no Redis, nothing to do.
	purgeUserCaches := func(uid uuid.UUID) {
		if sharedRedis == nil {
			return
		}
		(&rivian.LiveStatePurger{Rdb: sharedRedis, Prefix: redisKeyPrefix, Log: logger}).Purge(ctx, uid.String())
	}
	// Fail closed on installs that must never talk to Rivian (preview:
	// a second live subscriber on a VIN prod also streams kicks both
	// off and split-brains the recorder). Anything but the network-free
	// modes is the live client, so refuse to boot rather than rely on
	// the kill switch or a dead session to keep it quiet.
	if rivian.ParseBoolEnv(os.Getenv("RIVOLT_RIVIAN_LIVE_FORBIDDEN")) {
		switch os.Getenv("RIVIAN_CLIENT") {
		case "replay", "mock", "stub":
		default:
			logger.Error("RIVOLT_RIVIAN_LIVE_FORBIDDEN is set; RIVIAN_CLIENT must be replay, mock or stub",
				"rivian_client", os.Getenv("RIVIAN_CLIENT"))
			os.Exit(1)
		}
	}
	// Single-owner M4-5: with RIVOLT_NO_STANDING_TOKENS=1 a pod keeps Rivian session tokens only for the groups it holds. It depends on the rest of the
	// single-owner settings, and a pod without them would lose service quietly, so it does not start.
	if err := noStandingTokensError(os.Getenv); err != nil {
		logger.Error(err.Error() + "; refusing to start")
		os.Exit(1)
	}
	// Single-owner M4-1b: the call permit. off (default) checks nothing; observe counts requests to Rivian that carry neither a fence token nor
	// a holder marker (rivolt_rivian_unpermitted_total); enforce also refuses them.
	// Single-owner M4-3: a needs_reauth raise is the group owner's alone. Off by default; on, a raise from a pod that does not hold the user's group is refused
	// (counted in rivolt_reauth_raise_refused_total). With a token the raise always carries the epoch, flag or not.
	if os.Getenv("RIVOLT_SINGLE_OWNER") == "1" {
		db.SetReauthRequiresOwner(true)
		logger.Info("RIVOLT_SINGLE_OWNER is on: needs_reauth is raised by the group's owner only")
	}
	rivian.SetWSReconnectObserver(func(reason string) { appMetrics.RivianWSReconnects.WithLabelValues(reason).Inc() })
	rivian.SetWSPingObserver(func() { appMetrics.RivianWSPings.Inc() })
	rivian.SetBadTimestampObserver(func(topic, model string) { appMetrics.RivianBadTimestamp.WithLabelValues(topic, model).Inc() })
	if err := permitEnforceEnvError(os.Getenv); err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}
	if mode := rivian.ParsePermitMode(os.Getenv("RIVOLT_RIVIAN_PERMIT")); mode != rivian.PermitOff {
		rivian.SetPermitMode(mode)
		rivian.SetUnpermittedObserver(func(op string) { appMetrics.RivianUnpermitted.WithLabelValues(rivian.PermitOp(op)).Inc() })
		logger.Info("rivian call permit is on", "mode", mode.String())
	}
	// Single-owner M3 test switch: forward the replay client's calls too (preview only; refused anywhere that could reach Rivian).
	forwardReplayTestOn, ferr := forwardReplayTest(os.Getenv)
	if ferr != nil {
		logger.Error(ferr.Error() + "; refusing to start")
		os.Exit(1)
	}
	if forwardReplayTestOn {
		logger.Info("RIVOLT_FORWARD_REPLAY_TEST is on: the forwarder applies to the replay client (test install, no Rivian reachable)")
	}
	// The replay client's trip planner: stored plans first, then a synthetic
	// plan from Valhalla and the charger archive (both wired further down,
	// before serving, when they are configured).
	// The demo is a replay install too and gets this planner, but nothing
	// reaches it there: /api/trips/plan* is not in the demo allowlist (and the
	// demo has no Valhalla), so "the demo plans from stored plans only" holds
	// by that gating, not by construction. Keep it out of the allowlist.
	var tripSynth *syntheticplan.Planner
	switch clientMode := os.Getenv("RIVIAN_CLIENT"); clientMode {
	case "replay":
		// Demo vehicles: every signed-in user who "connects Rivian"
		// (any credentials) gets one vehicle that replays a recorded
		// vehicle's history, time-shifted to now, through the real
		// recorder. No LiveClient is ever built in this mode.
		backfill := 30 * 24 * time.Hour
		if v := strings.TrimSpace(os.Getenv("RIVOLT_REPLAY_BACKFILL")); v != "" {
			var err error
			if backfill, err = time.ParseDuration(v); err != nil {
				logger.Error("bad RIVOLT_REPLAY_BACKFILL", "err", err.Error())
				os.Exit(1)
			}
		}
		var feed *rivian.ReplayFeed
		src := strings.TrimSpace(os.Getenv("RIVOLT_REPLAY_SOURCE_VEHICLE"))
		if strings.TrimSpace(os.Getenv("RIVOLT_REPLAY_SOURCE")) == "sample" {
			// The generated sample truck (cmd/sampletruck): no recorded
			// vehicle and no real person's data behind it.
			feed = rivian.NewSampleReplayFeed(pgPool, backfill, logger)
			src = "sample"
		} else {
			if pgPool == nil || src == "" {
				logger.Error("RIVIAN_CLIENT=replay needs DATABASE_URL and RIVOLT_REPLAY_SOURCE_VEHICLE (or RIVOLT_REPLAY_SOURCE=sample)")
				os.Exit(1)
			}
			from, err := parseReplayBound(os.Getenv("RIVOLT_REPLAY_FROM"))
			if err != nil {
				logger.Error("bad RIVOLT_REPLAY_FROM", "err", err.Error())
				os.Exit(1)
			}
			to, err := parseReplayBound(os.Getenv("RIVOLT_REPLAY_TO"))
			if err != nil {
				logger.Error("bad RIVOLT_REPLAY_TO", "err", err.Error())
				os.Exit(1)
			}
			feed, err = rivian.NewDBReplayFeed(ctx, pgPool, src, from, to, backfill, logger)
			if err != nil {
				logger.Error("replay feed", "err", err.Error())
				os.Exit(1)
			}
		}
		// A db-backed corpus is a real vehicle's history; the generated
		// "sample" corpus is synthetic. The allowlist guards both: demo
		// vehicles go only to listed usernames (preview has its own sign-in
		// accounts, so the list names test accounts only).
		// Fails closed: unset means nobody; "*" opts everyone in.
		if v := strings.TrimSpace(os.Getenv("RIVOLT_REPLAY_ALLOWED_USERS")); v != "*" {
			allowed := map[uuid.UUID]bool{}
			for _, u := range strings.Split(v, ",") {
				if u = strings.TrimSpace(u); u != "" {
					allowed[db.UserIDFor(u)] = true
				}
			}
			if len(allowed) == 0 {
				logger.Warn("RIVOLT_REPLAY_ALLOWED_USERS is empty; no user can connect a demo vehicle")
			}
			// The public demo account (RIVOLT_DEMO, preview only) is
			// always allowed its replay vehicle.
			if demo.Enabled() {
				allowed[demo.UserID()] = true
			}
			// Users who sign in with no vehicle on the account (below) are allowed to sign in.
			for _, u := range strings.Split(os.Getenv("RIVOLT_REPLAY_EMPTY_USERS"), ",") {
				if u = strings.TrimSpace(u); u != "" {
					allowed[db.UserIDFor(u)] = true
				}
			}
			feed.SetAllowedUsers(func(uid uuid.UUID) bool { return allowed[uid] })
		}
		// The preview's simulated drive and charge (admin site, /api/admin/sim): only the generated sample truck plays them, and only where a
		// live Rivian client is forbidden outright.
		if src == "sample" && pgPool != nil && rivian.ParseBoolEnv(os.Getenv("RIVOLT_RIVIAN_LIVE_FORBIDDEN")) {
			feed.SetSimStore(rivian.NewFlagsSimStore(pgPool))
		}
		// Rivian pictures for the replay vehicles (any source), the public demo account's included. Never set on a live (prod) deployment.
		if v := strings.TrimSpace(os.Getenv("RIVOLT_REPLAY_VEHICLE_IMAGES")); v != "" {
			imgs, err := rivian.ParseReplayImages(v)
			if err != nil {
				logger.Error("bad RIVOLT_REPLAY_VEHICLE_IMAGES", "err", err.Error())
				os.Exit(1)
			}
			feed.SetImages(imgs)
		}
		// Preview only: usernames whose replay sign-in works but whose account lists no vehicle, so the no-vehicle states can be seen.
		if v := strings.TrimSpace(os.Getenv("RIVOLT_REPLAY_EMPTY_USERS")); v != "" {
			emptyUsers := map[uuid.UUID]bool{}
			for _, u := range strings.Split(v, ",") {
				if u = strings.TrimSpace(u); u != "" {
					emptyUsers[db.UserIDFor(u)] = true
				}
			}
			feed.SetEmptyUsers(func(uid uuid.UUID) bool { return emptyUsers[uid] })
		}
		fixtures, ferr := demo.PlanFixtures()
		if ferr != nil {
			logger.Warn("replay: no stored trip plans", "err", ferr.Error())
		}
		tripSynth = &syntheticplan.Planner{Vehicle: syntheticplan.SampleVehicle(), Now: time.Now}
		accountRegistry = rivian.NewReplayAccountRegistry(feed, rivian.FirstPlanner{rivian.NewFixturePlanner(fixtures, nil), tripSynth})
		// The sign-in-again flag comes from the users row here as it does on a live install (no syncer is attached in replay).
		if pgPool != nil {
			if rr, ok := accountRegistry.(interface {
				SetStateSource(rivian.AccountStateSource)
			}); ok {
				rr.SetStateSource(secrets.NewRivianAccountSource(pgPool, secretsStore))
			}
		}
		// Preview is a replay install: it runs the same gate as live so the flag's code paths are exercised there (no real token exists).
		installNoStandingTokens(ctx, role, accountRegistry, logger, nil)
		rivianClient = rivian.NewStub()
		logger.Info("rivian client: replay (no network)", "source_vehicle", src)
		// Share live state across replicas as live mode does, so a pod
		// that doesn't own the replay vehicle serves the owner's published
		// /api/state rather than a one-off fetch of its own. Redis only
		// for that (and the accumulator persistence the same store
		// carries): replay makes no Rivian calls, so no rate limiter.
		if addr := strings.TrimSpace(os.Getenv("RIVOLT_REDIS_ADDR")); addr != "" && !replayRedisPrefixOK(redisKeyPrefix) {
			logger.Warn("replay: live state store DISABLED: RIVOLT_REDIS_KEY_PREFIX is empty or the default \"rivolt\", which is prod's keyspace; set a replay-only prefix (e.g. rivolt-preview)",
				"addr", addr, "prefix", redisKeyPrefix)
		} else if addr != "" {
			ropts := redisOptions(addr, os.Getenv)
			logger.Info("redis: client", append([]any{"addr", addr}, redisAuthAttrs(ropts)...)...)
			rdb := redis.NewClient(ropts)
			// Wired whether or not Redis answers yet: the store is gated on redisUp, which
			// pingRedisUntilUp sets once Redis answers (a new pod's first dial can be refused
			// for a moment), so a slow first ping no longer turns the store off for the
			// life of the process.
			sharedRedis = rdb
			if pingRedisUntilUp(ctx, rdb, 10*time.Second, 30*time.Second, logger, "replay: live state store") {
				redisUp.Store(true)
			} else {
				role.start("replay_redis_retry", func() {
					if pingRedisUntilUp(ctx, rdb, 0, 30*time.Second, logger, "replay: live state store") {
						redisUp.Store(true)
					}
				})
			}
		}
	case "mock":
		// Mock starts logged-out; the UI sign-in panel drives Login()
		// just like the live client. Per-user instances so two test
		// users in the same dev session don't share authentication
		// state.
		accountRegistry = rivian.NewMockAccountRegistry(func(_ uuid.UUID) *rivian.MockClient {
			return rivian.NewMock()
		})
		// Stub-shaped fallback for the global rivian.Client field.
		// Live read paths (Vehicles/State) for mock users are
		// resolved per-request via clientFor(d, uid) → registry.
		rivianClient = rivian.NewStub()
		if secretsStore == nil {
			logger.Info("rivian client: mock (no secrets store; login state will not persist)")
		} else {
			logger.Info("rivian client: mock (awaiting login)")
		}
	case "stub":
		rivianClient = rivian.NewStub()
		accountRegistry = rivian.NewNopAccountRegistry()
		logger.Info("rivian client: stub (no network)")
	default:
		// Live is the default. Auth happens later via Settings; the
		// server comes up fine without credentials, and Vehicles/State
		// just return a 'not authenticated' error until the user logs
		// in.
		//
		// Per-user *LiveClient via AccountRegistry: each For(uid)
		// constructs a fresh client wired with the same shared
		// breaker / rate-limit / kill-switch / version stamp the
		// pre-multi-user singleton received. Reauth-sink persistence
		// is keyed by the user the closure was built for, so two
		// concurrent users' needs_reauth flags can't clobber each
		// other.
		breaker := rivian.NewBreaker(rivian.DefaultBreakerConfig(), &breakerMetrics{m: appMetrics})
		var sharedLimiter *ratelimit.Retrying
		if addr := strings.TrimSpace(os.Getenv("RIVOLT_REDIS_ADDR")); addr != "" {
			ropts := redisOptions(addr, os.Getenv)
			logger.Info("redis: client", append([]any{"addr", addr}, redisAuthAttrs(ropts)...)...)
			rdb := redis.NewClient(ropts)
			rlCfg := ratelimit.DefaultConfig()
			rlCfg.KeyPrefix = redisKeyPrefix + ":rl"
			rlCfg.FallbackDivisor = replicaDivisor
			rlCfg.OnFallback = func(class ratelimit.Class) { appMetrics.RivianBudgetFallbackTotal.WithLabelValues(string(class)).Inc() }
			// Redis may refuse a new pod's first dial for a moment (network policy not yet
			// programmed for the pod) or be down at boot: the limiter retries on a short step
			// for up to 10 s before the monitors start, then keeps retrying in the background
			// instead of staying off until the next restart.
			sharedLimiter = ratelimit.NewRetrying(ctx, rdb, rlCfg, logger, 5*time.Second, 30*time.Second, 10*time.Second, func() { redisUp.Store(true) })
			// The other Redis users (live state, plan legs) are wired once, below, over
			// this client whether or not Redis answered yet: the plan-leg cache bounds
			// and backs off its own calls, and the live-state store is gated on redisUp.
			sharedRedis = rdb
			if sharedLimiter.Ready() {
				redisUp.Store(true)
				logger.Info("ratelimit: enabled", "addr", addr, "key_prefix", rlCfg.KeyPrefix)
			}
		}

		// Set once the registry exists (below); read by each client's reauth guard.
		var accountSyncer atomic.Pointer[rivian.AccountSyncer]
		// The Rivian gateway URL override exists only in a binary built with -tags e2e_forward (loopback hosts only); the default build returns "".
		rivianOverride, gwErr := rivianEndpointOverride()
		if gwErr != nil {
			logger.Error("rivian endpoint override", "err", gwErr.Error())
			os.Exit(1)
		}
		buildLiveClient := func(uid uuid.UUID, restore bool) *rivian.LiveClient {
			lc := rivian.NewLive().WithRivoltVersion(version)
			if rivianOverride != nil {
				lc = rivianOverride(lc)
			}
			if flagsStore != nil || leaseGuard != nil {
				// Gate every outbound Rivian call on the kill switch, then on the HA lease.
				// Cheap atomic load; returns ErrUpstreamPaused when
				// the operator has flipped the flag.
				rivianLease := leaseCheck(leaseGuard, "rivian")
				lc.WithUpstreamGate(func(ctx context.Context) error {
					if flagsStore != nil {
						if ks := flagsStore.KillSwitch(); ks.Paused {
							return rivian.ErrUpstreamPaused
						}
					}
					if rivianLease != nil {
						return rivianLease(ctx)
					}
					return nil
				})
			}
			if leaseGuard != nil && leaseGuard.Mode() == leaseguard.Enforce {
				lc.WithStreamLease(leaseGuard.Held)
			}
			lc.WithBreaker(breaker)
			lc.WithResultObserver(&rivianResultMetrics{m: appMetrics})
			if sharedLimiter != nil {
				lc.WithRateLimit(&rateLimitMetrics{l: sharedLimiter, m: appMetrics})
			}
			// Persist needs_reauth transitions to Postgres so the
			// flag survives restarts. Closure captures uid so each
			// per-user client persists to its own row. The write is
			// transition-gated (false->true), so even with two
			// replicas classifying the same user at once, exactly one
			// sees transitioned=true and sends the one-shot re-auth
			// email — the user's drives have silently stopped, and
			// they won't see the in-app banner unless they sign in.
			boundUID := uid
			// A rejection of a session that another pod has since replaced says nothing
			// about the user's real session: do not raise needs_reauth for it.
			lc.WithReauthGuard(func(gctx context.Context, used string) bool {
				if s := accountSyncer.Load(); s != nil {
					return s.Superseded(gctx, boundUID, used)
				}
				return false
			})
			// A paused account (Pro-only model) sends nothing to Rivian from this client; off unless the model is on.
			lc.WithRecordingGate(recordgate.Cached(pgPool, boundUID, 20*time.Second))
			lc.WithReauthSink(newReauthSink(reauthSinkDeps{
				pool:    pgPool,
				fencer:  &liveFence,
				metrics: appMetrics,
				logger:  logger,
				synced:  func() bool { return accountSyncer.Load() != nil },
				onRaised: func(reason string) {
					//rivolt:transient one re-auth email per raise, after its grace; the raise is the owner's
					bg.Go(func() {
						sendReauthEmailAfterGrace(ctx, reauthEmailGrace,
							func(c context.Context) (time.Time, bool, error) { return db.ReauthRaisedAt(c, pgPool, boundUID) },
							func(c context.Context) {
								sendReauthEmail(c, mailer, pgPool, logger, boundUID, reason, os.Getenv("RIVOLT_BASE_URL"))
							}, logger, boundUID)
					})
				},
			}, boundUID))
			// Prime the in-memory mirror from Postgres so a crash
			// loop with stale creds doesn't briefly allow requests
			// until the first classification lands.
			if needs, reason, err := db.GetNeedsReauth(ctx, pgPool, boundUID); err != nil {
				logger.Warn("load needs_reauth", "user_id", boundUID.String(), "err", err.Error())
			} else if needs {
				lc.SetNeedsReauth(true, reason)
				logger.Info("rivian client: needs re-auth (from Postgres)",
					"user_id", boundUID.String(), "reason", reason)
			}
			// Lazy-restore any persisted Rivian session from Postgres.
			// Without this, a user who signs in to Rivian on Pod A
			// stays "not connected" on Pod B until the next restart —
			// the boot hydrate sweep only fires once, and per-user
			// LiveClients constructed on-demand after boot would
			// otherwise start unauthenticated. Both code paths now
			// converge on the same Restore() so /api/settings/rivian
			// answers identically from any replica.
			if secretsStore != nil && restore {
				if sess, err := secrets.LoadRivianSession(secrets.WithSite(ctx, "lazy_restore"), secretsStore, boundUID); err != nil {
					logger.Warn("rivian session load (lazy)",
						"user_id", boundUID.String(), "err", err.Error())
				} else if sess.UserSessionToken != "" {
					lc.Restore(sess)
				}
			}
			return lc
		}
		buildLive := func(uid uuid.UUID) *rivian.LiveClient { return buildLiveClient(uid, true) }
		accountRegistry = rivian.NewLiveAccountRegistry(buildLive)
		// ForLogin's client restores nothing: it is buildLive without the lazy restore.
		installNoStandingTokens(ctx, role, accountRegistry, logger, func(uid uuid.UUID) *rivian.LiveClient { return buildLiveClient(uid, false) })
		// Keep every pod's copy of each user's Rivian account in line with the database:
		// a sign-in, sign-out or needs_reauth change made on one pod reaches the others
		// within seconds (see rivian.AccountSyncer). Without a database or a secrets store
		// there is nothing shared to follow.
		if att, ok := accountRegistry.(interface {
			AttachSyncer(*rivian.AccountSyncer)
			Raw(uuid.UUID) rivian.Account
		}); ok && pgPool != nil && secretsStore != nil {
			syncer := rivian.NewAccountSyncer(secrets.NewRivianAccountSource(pgPool, secretsStore), att.Raw, logger)
			accountSyncer.Store(syncer)
			syncer.OnChange(func(uid uuid.UUID, change rivian.SyncChange) {
				// A monitor already running here holds the old tokens (or none): stop it,
				// and on a new session start it again on the new ones.
				mr := monitorRegistry
				if mr != nil && mr.For(uid) != nil {
					mr.Stop(uid)
					if change == rivian.SyncSessionReplaced {
						//rivolt:transient a per-user monitor; it streams only for groups this pod holds (the fence, RequireFence)
						mr.Start(ctx, uid)
					}
				}
				// An account deleted on another pod: after the monitor is stopped (or it writes
				// again), delete what this install holds of the user in Redis.
				if change == rivian.SyncUserRemoved {
					purgeUserCaches(uid)
				}
			})
			syncer.OnReconcile(func(r rivian.Reconcile) {
				if r.ReadFailed {
					appMetrics.RivianAccountSyncErrorsTotal.Inc()
					return // keep the last mismatch counts: nothing was compared
				}
				appMetrics.RivianAccountMismatch.WithLabelValues("session").Set(float64(r.SessionMismatch))
				appMetrics.RivianAccountMismatch.WithLabelValues("flag").Set(float64(r.FlagMismatch))
			})
			att.AttachSyncer(syncer)
			role.start("account_sync", func() { syncer.Run(ctx, 5*time.Second, accountRegistry.Loaded) })
			logger.Info("rivian account sync: enabled")
		}
		// Stub fallback for the unauthenticated stub-of-last-resort
		// path. Per-user resolution at the handler layer always
		// picks up the registry first (see clientFor in api).
		rivianClient = rivian.NewStub()
	}

	// Server-side chargers PMTiles reader. Pulls the entire ~10 MB
	// chargers.pmtiles into memory on first request (or any restart),
	// then answers /api/maps/chargers-along queries fully in-process.
	// Replaces the SPA's per-tile fan-out, which was producing
	// hundreds of HTTP range requests per planner re-render. Lazy
	// load: the first /api/maps/chargers-along call drives Reload.
	var chargersArchive *chargers.Archive
	if base := strings.TrimSpace(os.Getenv("RIVOLT_TILES_BASE_URL")); base != "" {
		url := strings.TrimRight(base, "/") + "/chargers.pmtiles"
		chargersArchive = chargers.New(url)
		// Warm at startup, best-effort. A failed warm doesn't block
		// boot — the endpoint will retry on demand.
		role.start("chargers_warm", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := chargersArchive.Reload(ctx); err != nil {
				logger.Warn("chargers archive warm-load failed (will retry on first request)", "err", err.Error())
				return
			}
			logger.Info("chargers archive loaded", "url", url, "loaded_at", chargersArchive.LoadedAt())
		})
		// The archive is rebuilt out of band (a monthly job rewrites the file on
		// the tiles volume), so look for a new one every few hours: a conditional
		// GET, which costs nothing while the file is unchanged.
		role.start("chargers_reload", func() {
			t := time.NewTicker(6 * time.Hour)
			defer t.Stop()
			for range t.C {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				changed, err := chargersArchive.Refresh(ctx)
				cancel()
				switch {
				case err != nil:
					logger.Warn("chargers archive refresh failed (keeping the loaded copy)", "err", err.Error())
				case changed:
					logger.Info("chargers archive refreshed", "url", url, "loaded_at", chargersArchive.LoadedAt())
				}
			}
		})
	}
	// The replay planner's route and charger sources. A long multi-stop route
	// takes Valhalla longer than the recorder's gap-fill budget, hence its own
	// client; without Valhalla the synthetic planner reports it cannot route.
	if tripSynth != nil {
		if pv := maps.NewValhalla(os.Getenv("RIVOLT_VALHALLA_BASE_URL")); pv != nil {
			pv.HTTP = &http.Client{Timeout: 30 * time.Second}
			tripSynth.Router = pv
		}
		if chargersArchive != nil {
			tripSynth.Chargers = syntheticplan.LazyArchive{A: chargersArchive}
		}
	}

	// Build the monitor registry. In live/mock modes the registry
	// is the only thing that owns *StateMonitor instances. Stub
	// mode skips it (no recorder, no WS).
	// Not on the admin deployment: no monitors means no recorder, leases,
	// receipts or OTA sync (all hang off the registry).
	// The receipts and OTA syncs, when built below, get the lease store's fence once the lease
	// coordinator exists (single-owner: only the owner of a user's group syncs it, in lead mode).
	var receiptSyncer *receipts.Syncer
	var otaSyncer *otadetails.Syncer
	// Lead mode: until the lease store is installed in liveFence (below, after the boot hydrate sweep), the Live Activity source,
	// the left-open job and the OTA and receipts syncers read Lost, not Off, so none of them acts for a group this pod may not hold.
	liveFence.Require(os.Getenv("RIVOLT_GROUP_LEAD") == "1")
	if accountRegistry != nil && os.Getenv("RIVIAN_CLIENT") != "stub" && !adminOnlyMode {
		monitorRegistry = rivian.NewMonitorRegistry(
			pgPool, accountRegistry,
			drivesFactory, chargesFactory, samplesFactory, settingsFactory,
			logger,
		)
		monitorRegistry.SetParent(ctx)
		// Takeover pacing (zero-impact deploys, G7): the first dial of a session, the capability probe and the REST seed of a start take a slot
		// from a per-process bucket and a fleet-wide per-second budget in Redis, active vehicles first. Off unless RIVOLT_TAKEOVER_LIMIT=1.
		if os.Getenv("RIVOLT_TAKEOVER_LIMIT") == "1" {
			monitorRegistry.SetTakeoverLimiter(fleetbucket.New(fleetbucket.Config{
				LocalRPS: envInt("RIVOLT_TAKEOVER_LOCAL_RPS", 0), FleetRPS: envInt("RIVOLT_TAKEOVER_FLEET_RPS", 0),
				Redis: takeoverRedis(sharedRedis), Prefix: redisKeyPrefix,
				Observe: func(class string, active bool, r fleetbucket.Result) {
					prio := "idle"
					if active {
						prio = "active"
					}
					if !r.Shared {
						appMetrics.TakeoverWaitSeconds.WithLabelValues(class, prio).Observe(r.Waited.Seconds())
					}
					if r.Starved {
						appMetrics.TakeoverStarvedTotal.WithLabelValues(class, prio).Inc()
					}
					if r.Local {
						appMetrics.TakeoverLocalOnlyTotal.WithLabelValues(class).Inc()
					}
				},
			}))
			logger.Info("takeover pacing enabled")
		}
		// Lead mode: until the lease store is installed as the fence (SetFence, after the boot hydrate sweep below), every group
		// reads as Lost, not Off, so a monitor the sweep started cannot write or call Rivian unfenced in that window.
		monitorRegistry.RequireFence(os.Getenv("RIVOLT_GROUP_LEAD") == "1")
		// Sleep gate: vehicles listed in the sleep_safe_vehicles flag
		// have their non-vehicleState subscriptions parked while asleep;
		// every vehicle's sleeps are timed into the sleeps metric.
		if flagsStore != nil {
			// Live destination: navigation frames are decoded (memory only) for the users
			// the live_destination flag names, and only counted for everyone else.
			monitorRegistry.SetNavDecodeGateFactory(func(uid uuid.UUID) func() bool {
				return func() bool { return flagsStore.LiveDestination().Enabled(uid.String()) }
			})
			monitorRegistry.SetSleepSafe(func(vehicleID string) bool {
				return flagsStore.SleepSafe().Covers(vehicleID)
			})
			// Wake-safety switches (drain experiment D2), all off unless
			// the wake_safety flag selects the vehicle.
			monitorRegistry.SetWakeSafety(func(vehicleID string) rivian.WakeSafety {
				w := flagsStore.WakeSafety()
				return rivian.WakeSafety{
					CaptureOff:     w.CaptureOff.Covers(vehicleID),
					RestQuiet:      w.RestQuiet.Covers(vehicleID),
					HoldAsleep:     w.HoldAsleep.Covers(vehicleID),
					HoldCheckEvery: w.CheckEvery(),
					HoldMax:        w.MaxHold(),
				}
			})
		}
		monitorRegistry.SetSleepObserver(&sleepMetrics{m: appMetrics})
		// Price DC fast charges Rivian didn't bill at the rate of the
		// station's network (nearest NREL DCFC within dcfcMatchRadiusM),
		// honouring the user's memberships; unmatched → the table's
		// "Unknown DCFC" rate. Without it they'd land on the home rate.
		monitorRegistry.SetDCFCPriceLookupFactory(func(uid uuid.UUID) rivian.DCFCPriceLookup {
			return newDCFCPricer(chargersArchive, settingsFactory.For(uid))
		})
		// Where dcfc_auto_network covers the user, detect the network
		// with a confidence and a verify state instead (contract
		// dcfc-auto-network v1); elsewhere the pricer above stands.
		monitorRegistry.SetDCFCDetectorFactory(func(uid uuid.UUID) rivian.DCFCDetector {
			return newDCFCDetector(chargersArchive, settingsFactory.For(uid), chargesFactory.For(uid), func() bool {
				return flagsStore != nil && flagsStore.DCFCAutoNetwork().Enabled(uid.String())
			})
		})
		// A fast charge the user has no rate for is priced at a typical
		// public price while it is recorded (cost_source observed_estimate);
		// `rivolt reprice` never installs this.
		monitorRegistry.SetDCFCEstimatorFactory(func(uid uuid.UUID) rivian.DCFCEstimator {
			return newDCFCEstimator(chargersArchive, settingsFactory.For(uid))
		})
		// Live-session persistence: when Redis is wired, install a
		// per-user LiveStateStore factory so each StateMonitor can
		// rehydrate its in-flight drive/charge accumulators across
		// pod restarts and lease handoffs. Without this, a deploy or
		// a peer pod taking over a lease mid-drive fragments the
		// trip into a fresh drive row at the handover (see incident
		// on 2026-05-07).
		if sharedRedis != nil {
			monitorRegistry.SetLiveStateStoreFactory(func(uid uuid.UUID) rivian.LiveStateStore {
				return rivian.NewGatedLiveStateStore(rivian.NewRedisLiveStateStore(sharedRedis, uid.String(), redisKeyPrefix), redisUp.Load)
			})
			logger.Info("live state store: enabled (redis)")
		}
		// Cross-pod session rehydrate: when the lease coordinator hands
		// this pod a vehicle whose owner signed in on a peer pod, the
		// cached client here predates their session and the monitor
		// would wait on AuthReady forever (recording nothing). Load the
		// persisted session from user_secrets and Restore it into the
		// shared per-user client so the monitor can subscribe without a
		// pod restart.
		if secretsStore != nil && accountRegistry != nil {
			monitorRegistry.SetSessionRehydrator(func(ctx context.Context, uid uuid.UUID) bool {
				sess, err := secrets.LoadRivianSession(secrets.WithSite(ctx, "rehydrate"), secretsStore, uid)
				if err != nil || sess.UserSessionToken == "" {
					return false
				}
				a := accountRegistry.For(uid)
				if a == nil {
					return false
				}
				a.Restore(sess)
				return a.Authenticated()
			})
		}
		// Drive-close enrichment: when a drive closes (D→P), spawn a
		// goroutine that fetches Open-Meteo weather for the start
		// hour + the per-cadence series, gated on the operator's
		// recap.weather_enabled toggle. Without this, weather only
		// landed when the user clicked "Backfill" in the SPA, so
		// recently recorded drives showed up without weather data.
		if pgPool != nil {
			weatherCache := weather.NewCache(pgPool)
			monitorRegistry.SetDriveCloseHookFactory(func(uid uuid.UUID) rivian.DriveCloseHook {
				return func(ctx context.Context, drv drives.Drive) {
					if settingsMgr == nil || !settingsMgr.RecapWeatherEnabled() {
						return
					}
					if _, err := weather.FetchAndCache(
						ctx, weatherCache, uid, drv.ID,
						drv.StartedAt, drv.EndedAt,
						drv.StartLat, drv.StartLon,
						drv.EndLat, drv.EndLon,
						weatherClient,
					); err != nil {
						logger.Debug("auto weather fetch failed",
							"user_id", uid.String(),
							"drive_id", drv.ID,
							"err", err.Error())
					}
				}
			})
			logger.Info("drive close hook: weather auto-fetch enabled")
		}
		// ChargeCloseHook: deliver per-user "charging complete" push
		// notifications. Gated on pushSvc being constructed (a missing
		// VAPID keypair leaves pushSvc nil, in which case the factory
		// returns nil and the hook is never installed).
		if pushSvc != nil && pushFactory != nil {
			var confirmClaims engage.Store
			if pgPool != nil {
				confirmClaims = engage.NewStore(pgPool)
			}
			monitorRegistry.SetChargeCloseHookFactory(func(uid uuid.UUID) rivian.ChargeCloseHook {
				userStore := pushFactory.For(uid)
				if userStore == nil {
					return nil
				}
				return func(_ context.Context, c charges.Charge) {
					// Skip rows the recorder considers no-ops (very
					// short / zero-delta charges). The recorder's
					// phantom guard already filters before the hook
					// fires, but checking here too costs nothing.
					if !c.EndedAt.After(c.StartedAt) {
						return
					}
					// A DC fast charge auto-priced under dcfc_auto_network
					// gets the confirm-or-change prompt instead of the
					// generic "charging complete" push (one push per
					// charge; rate limited per user).
					if flagsStore != nil && flagsStore.DCFCAutoNetwork().Enabled(uid.String()) {
						if e, ok := networkConfirmFor(c); ok {
							pending := 0
							if cs := chargesFactory.For(uid); cs != nil {
								pctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
								pending, _, _ = cs.NetworkToConfirm(pctx)
								cancel()
							}
							cctx, ccancel := context.WithTimeout(context.Background(), 3*time.Second)
							send, mark := claimNetworkConfirm(cctx, confirmClaims, uid, c.ID, time.Now())
							if send {
								pushSvc.NotifyNetworkConfirm(userStore, uid.String(), e, pending)
								mark("sent")
							}
							ccancel()
							return
						}
					}
					summary := fmt.Sprintf(
						"Ended at %d%% · %.1f kWh added",
						int(c.EndSoCPct), c.EnergyAddedKWh,
					)
					pushSvc.NotifyChargingDone(userStore, c.ID, summary)
				}
			})
			logger.Info("charge close hook: charging-done notifications enabled")
		}
		// The charging Live Activity (RIVOLT_APNS_LIVE): while a truck with a running
		// activity charges, send its figures every few minutes; when the charge
		// closes, send the end. Does nothing until an iPhone has turned the switch
		// on and started an activity.
		if pushSvc != nil && pushSvc.LiveEnabled() && pushFactory != nil && pgPool != nil {
			liveSrc := push.LiveSourceFunc(func(uid uuid.UUID, rivianVehicleID string) (float64, float64, float64, bool) {
				if !mayPushFor(&liveFence, rivianVehicleID) {
					return 0, 0, 0, false
				}
				m := monitorRegistry.For(uid)
				if m == nil {
					return 0, 0, 0, false
				}
				st, at := m.Latest(rivianVehicleID)
				if st == nil || time.Since(at) > 10*time.Minute || !rivian.IsChargingState(st.ChargerState) {
					return 0, 0, 0, false
				}
				// The truck's own time left when it is valid, else ours (the same rule as Now; see rivian.PickChargeETA).
				mins, _ := rivian.ChargeETAFromState(st)
				return st.BatteryLevelPct, st.ChargerPowerKW, mins, true
			})
			role.start("push_live", func() { pushSvc.RunLive(ctx, pgPool, pushFactory, liveSrc, push.LiveInterval) })
			monitorRegistry.AddChargeCloseHookFactory(func(uid uuid.UUID) rivian.ChargeCloseHook {
				return func(hctx context.Context, c charges.Charge) {
					ectx, cancel := context.WithTimeout(context.WithoutCancel(hctx), 30*time.Second)
					defer cancel()
					pushSvc.EndLiveForCharge(ectx, pushFactory, uid, c.VehicleID, c.EndSoCPct)
				}
			})
			logger.Info("live activities: charging updates enabled")
		}
		// Write-through: whenever Rivian's vehicleState.batteryCapacity
		// changes for a vehicle, mirror the new kWh into vehicles.pack_kwh
		// so the percentage-of-nameplate display and the SoC × pack
		// derivation pick up the truck's self-report instead of the
		// trim-table guess. Runs off the recorder goroutine on a
		// short timeout so DB hiccups can't stall the WS path.
		if pgPool != nil {
			monitorRegistry.SetBatteryCapacityHookFactory(func(uid uuid.UUID) func(context.Context, string, float64) {
				return func(hctx context.Context, vehicleID string, kwh float64) {
					//rivolt:transient one write per monitor report, under the monitor's fence token
					bg.Go(func() {
						// WithoutCancel keeps the fence token the monitor put in hctx.
						ctx, cancel := context.WithTimeout(context.WithoutCancel(hctx), 5*time.Second)
						defer cancel()
						if err := db.SetVehiclePackKWh(ctx, pgPool, uid, vehicleID, kwh); err != nil {
							logger.Warn("persist battery capacity",
								"user_id", uid.String(),
								"vehicle_id", vehicleID,
								"kwh", kwh,
								"err", err.Error())
						}
					})
				}
			})
			logger.Info("battery capacity persistence hook enabled")
		}
		// Persist vehicle metadata (trim, hero image) from the monitor's own
		// RefreshVehicleInfo, which already fetched it: the vehicles.trim and
		// image_url columns were empty for every vehicle but the one whose
		// owner had opened /api/vehicles. COALESCE in the upsert means a
		// blank never overwrites a stored value.
		if pgPool != nil {
			// OTA release details (version, release-notes link): once a day
			// per vehicle and when a monitor connects (after the rows above
			// exist), stored in vehicles.metadata and served by /api/vehicles.
			otaSyncer = otadetails.New(pgPool, accountRegistry,
				func(ctx context.Context) ([]uuid.UUID, error) { return db.ListUsersWithRivianSession(ctx, pgPool) }, logger)
			if pushSvc != nil && pushFactory != nil {
				otaSyncer.SetNotifier(func(u otadetails.Update) {
					pushSvc.NotifySoftwareUpdate(pushFactory.For(u.UserID), u.Vehicle, u.Version, u.Installed)
				})
			}
			otaSyncer.SetFence(&liveFence) // before Run and before the first OnConnect; it reads the lease store once installed
			role.start("ota_sync", func() { otaSyncer.Run(ctx) })
			// What every monitor starts from: the vehicle info stored in Postgres (columns and vehicle_info), read without a Rivian call.
			// The owner's pack size for its first frame comes from here, and so does the cache of a pod that only reads (single-owner M3-6).
			monitorRegistry.SetVehicleInfoLoaderFactory(func(uid uuid.UUID) func(context.Context) ([]rivian.Vehicle, error) {
				return func(ctx context.Context) ([]rivian.Vehicle, error) {
					rows, err := db.ListUserVehiclesForAPI(ctx, pgPool, uid)
					if err != nil {
						return nil, err
					}
					out := make([]rivian.Vehicle, 0, len(rows))
					for _, r := range rows {
						v := rivian.Vehicle{ID: r.RivianVehicleID, VIN: r.VIN, Name: r.DisplayName, Model: r.Model, ModelYear: r.ModelYear,
							TrimID: r.Trim, PackKWh: r.PackKWh, ImageURL: r.ImageURL}
						v.ApplyStoredInfo(r.Info)
						out = append(out, v)
					}
					return out, nil
				}
			})
			monitorRegistry.SetVehicleInfoHookFactory(func(uid uuid.UUID) func(context.Context, []rivian.Vehicle) {
				return func(hctx context.Context, vs []rivian.Vehicle) {
					//rivolt:transient one write per monitor report, under the monitor's fence token
					bg.Go(func() {
						// WithoutCancel keeps the fence token the monitor put in hctx.
						ctx, cancel := context.WithTimeout(context.WithoutCancel(hctx), 10*time.Second)
						defer cancel()
						for _, v := range vs {
							if v.ID == "" {
								continue
							}
							if err := db.UpsertVehicleFromSync(ctx, pgPool, uid, db.VehicleSync{
								RivianID: v.ID, VIN: v.VIN, Name: v.Name, Model: v.Model, ModelYear: v.ModelYear,
								Trim: v.TrimID, PackKWh: v.PackKWh, ImageURL: v.ImageURL, Info: v.StoredInfo(),
							}); err != nil {
								logger.Warn("persist vehicle info", "user_id", uid.String(), "rivian_vehicle_id", v.ID, "err", err.Error())
							}
						}
						otaSyncer.OnConnect(uid)
					})
				}
			})
		}
		// Rivian charging receipts: what Rivian billed per session, stored
		// next to our estimate (charges.receipt_*). Gated per user by the
		// rivian_receipts flag; one summaries call per user a day plus one
		// after a charge closes, details paced (internal/receipts).
		if pgPool != nil && flagsStore != nil {
			receiptSyncer = receipts.NewSyncer(
				receipts.NewStore(pgPool), accountRegistry,
				// Operator flag AND the user's own opt-in (off by default).
				func(uid uuid.UUID) bool {
					return flagsStore.RivianReceipts().Enabled(uid.String()) &&
						settingsFactory.RivianReceiptsOptIn(context.Background(), uid)
				},
				func(ctx context.Context) ([]uuid.UUID, error) { return db.ListUsersWithRivianSession(ctx, pgPool) },
				logger,
			)
			monitorRegistry.AddChargeCloseHookFactory(func(uid uuid.UUID) rivian.ChargeCloseHook {
				return func(_ context.Context, _ charges.Charge) { receiptSyncer.OnChargeClose(uid) }
			})
			// Receipt-sourced energy (#1885): observe counts only; apply writes the receipt's energy to a closed
			// charge that passes the check. Flipping to apply is its own reviewed change.
			energyMode := strings.ToLower(strings.TrimSpace(envOr("RIVOLT_RECEIPT_ENERGY", receipts.EnergyObserve)))
			if energyMode != receipts.EnergyApply && energyMode != receipts.EnergyOff && energyMode != receipts.EnergyObserve {
				logger.Warn("RIVOLT_RECEIPT_ENERGY unknown value, acting as observe", "value", energyMode)
				energyMode = receipts.EnergyObserve
			}
			for _, o := range []string{receipts.OutcomeApplied, receipts.OutcomeWouldApply, receipts.OutcomeHome, receipts.OutcomeNoDetail,
				receipts.OutcomeNoEnergy, receipts.OutcomeOpen, receipts.OutcomeBelow, receipts.OutcomeAbove} {
				appMetrics.ReceiptEnergyTotal.WithLabelValues(o)
			}
			receiptSyncer.SetEnergy(energyMode, func(outcome string, deltaPct float64) {
				appMetrics.ReceiptEnergyTotal.WithLabelValues(outcome).Inc()
				switch outcome {
				case receipts.OutcomeApplied, receipts.OutcomeWouldApply, receipts.OutcomeBelow, receipts.OutcomeAbove:
					appMetrics.ReceiptEnergyDeltaPct.Observe(deltaPct)
				}
			})
			logger.Info("rivian receipt energy", "mode", energyMode)
			for _, tr := range receipts.Triggers {
				for _, o := range receipts.Outcomes {
					appMetrics.ReceiptsSyncTotal.WithLabelValues(tr, o)
				}
			}
			receiptSyncer.SetObserve(func(trigger, outcome string) { appMetrics.ReceiptsSyncTotal.WithLabelValues(trigger, outcome).Inc() })
			receiptSyncer.SetObserveEnabled(func(n int) { appMetrics.ReceiptsEnabledUsers.Set(float64(n)) })
			receiptSyncer.SetFence(&liveFence) // before Run and before the first charge close; it reads the lease store once installed
			role.start("receipt_sync", func() { receiptSyncer.Run(ctx) })
			logger.Info("rivian receipts sync enabled (per-user flag rivian_receipts)")
		}
		// Milestones (internal/milestones): after a drive or charge closes, notice a
		// round number passed (1,000 mi, 1 MWh at home, 100 charges, lease halfway, a
		// personal-best efficiency). A card always; a push only to devices that turned
		// milestones on, through engage and only while two budget slots stay free for
		// the weekly recap. Nothing is announced until the one-off backfill has marked
		// the milestones already passed.
		if pgPool != nil && !adminOnlyMode && !demo.OnlyEnabled() {
			msStore := milestones.NewStore(pgPool)
			msEngage := &engage.Engage{Store: engage.NewStore(pgPool), Observe: func(kind, outcome string) {
				appMetrics.EngagementSendsTotal.WithLabelValues(kind, outcome).Inc()
			}}
			checker := &milestones.Checker{
				Store: msStore, Input: api.MilestoneLedgerInput(pgPool, settingsFactory), Lease: api.MilestoneLease(pgPool), Logger: logger,
			}
			if pushSvc != nil && pushFactory != nil {
				checker.Push = func(ctx context.Context, uid, vehicle uuid.UUID, r milestones.Row) {
					store := pushFactory.For(uid)
					if store == nil {
						return
					}
					used, err := msEngage.Store.BudgetUsed(ctx, uid, time.Now().Add(-engage.BudgetWindow))
					if err != nil || !milestones.PushAllowed(used) {
						appMetrics.EngagementSendsTotal.WithLabelValues("milestone", "skipped_reserve").Inc()
						return
					}
					title, body := milestones.Text(r.Kind, r.Detail)
					_, _ = msEngage.Send(ctx, engage.Msg{
						User: uid, Kind: "milestone", Key: "milestone:" + r.Key + ":" + vehicle.String(), Channel: engage.Push,
						Toggle: func(ctx context.Context) (bool, error) {
							subs, err := store.List(ctx)
							for _, sub := range subs {
								if sub.OnMilestones {
									return true, err
								}
							}
							return false, err
						},
					}, func(ctx context.Context) error {
						_, err := pushSvc.DeliverMilestone(ctx, store, title, body)
						return err
					})
				}
			}
			monitorRegistry.AddDriveCloseHookFactory(func(uid uuid.UUID) rivian.DriveCloseHook {
				return func(ctx context.Context, d drives.Drive) {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
					defer cancel()
					checker.Check(ctx, uid, d.VehicleID, d.ID)
				}
			})
			monitorRegistry.AddChargeCloseHookFactory(func(uid uuid.UUID) rivian.ChargeCloseHook {
				return func(ctx context.Context, c charges.Charge) {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
					defer cancel()
					checker.Check(ctx, uid, c.VehicleID, "")
				}
			})
			role.start("milestones", func() { checker.Run(ctx) })
			// Trip recap (internal/api/trip_recap.go): after a drive closes, a push to the user who
			// turned "Trip recap" on, when the drive finished a saved trip. Off by default, through engage.
			if pushSvc != nil && pushFactory != nil {
				recap := api.NewTripRecap(pgPool, trips.NewFactory(pgPool), settingsFactory, msEngage,
					func(ctx context.Context, uid uuid.UUID, p push.Payload) error {
						store := pushFactory.For(uid)
						if store == nil {
							return errors.New("push: no store")
						}
						_, err := pushSvc.DeliverTripRecap(ctx, store, p)
						return err
					}, logger)
				monitorRegistry.AddDriveCloseHookFactory(func(uid uuid.UUID) rivian.DriveCloseHook {
					return func(ctx context.Context, _ drives.Drive) {
						ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
						defer cancel()
						recap.OnDriveClose(ctx, uid)
					}
				})
			}
		}
		// Outbox shadow writes (S19 8 slice 2), registered after every direct close hook: off unless RIVOLT_OUTBOX_SHADOW=1. The store is shared
		// with the sender and janitor below (one set of metrics).
		if pgPool != nil && !adminOnlyMode {
			outboxStore = outbox.NewStore(pgPool, appMetrics.Registry())
			if outboxShadowOn() && !role.DemoOnly {
				newOutboxShadow(pgPool, outboxStore, resolverFactory, logger, appMetrics.Registry()).register(monitorRegistry)
				logger.Info("outbox shadow writes on")
			}
		}
		// Elevation lookup is opt-in: a self-hosted instance never
		// phones an off-LAN tile server unless the operator says so.
		// ELEVATION_ENABLED=1 turns it on; ELEVATION_TILES_URL points
		// at a self-hosted Terrarium mirror (defaults to Mapzen's AWS
		// Open Data endpoint, which is convenient but leaks per-tile
		// coordinates off-LAN — see ROADMAP "Self-hosted elevation").
		// ELEVATION_CACHE_DIR persists fetched PNGs to disk so a
		// pod restart doesn't re-fetch every tile, and so the operator
		// can rsync a pre-built Terrarium dump there for fully-offline
		// runs (point ELEVATION_TILES_URL at a blackholed/in-cluster
		// upstream and let the disk cache do the work).
		// Recorder writes NULL altitude_m when disabled or on cache
		// misses; the frontend hides the chart when no samples carry it.
		if os.Getenv("ELEVATION_ENABLED") == "1" {
			tileURL := os.Getenv("ELEVATION_TILES_URL")
			cacheDir := os.Getenv("ELEVATION_CACHE_DIR")
			source := "self-hosted"
			if tileURL == "" {
				source = "mapzen-terrarium (off-LAN)"
			}
			elevResolver := elevation.New(elevation.Config{
				TileURL:  tileURL,
				CacheDir: cacheDir,
				Logger:   logger.With("component", "elevation"),
			})
			monitorRegistry.SetElevationLookup(elevResolver)
			// The plan reads terrain along routes anywhere in North America, where the mirror has z0-10 (z=12 is Texas only, for the recorder):
			// its own resolver at zoom 10 (about 100 m a pixel), sharing the tile URL and the on-disk cache directory.
			planElevation = elevation.New(elevation.Config{
				TileURL:  tileURL,
				CacheDir: cacheDir,
				Zoom:     planElevationZoom,
				Logger:   logger.With("component", "elevation-plan"),
			})
			logger.Info("elevation lookup enabled",
				"source", source,
				"cache_dir", cacheDir,
			)
		} else {
			logger.Info("elevation lookup disabled", "reason", "ELEVATION_ENABLED!=1 (opt-in)")
		}
	}

	// Route points kept out of a stored drive route (not on the globe), counted by where; wired whether or not route-fill is on.
	rivian.SetRoutePointObserver(func(where string) { appMetrics.RoutePointRefusedTotal.WithLabelValues(where).Inc() })

	// Backend-side Valhalla client. Used by the live recorder to
	// route-fill GPS-lag gaps in the live drive polyline so a dropped
	// fix sequence doesn't leave a straight-line shortcut across the
	// actual drive. Installed before the boot hydrate sweep below: a
	// monitor copies it when it is built, so one built earlier never has it.
	if valhallaClient := maps.NewValhalla(os.Getenv("RIVOLT_VALHALLA_BASE_URL")); valhallaClient != nil && monitorRegistry != nil {
		monitorRegistry.SetRouteFiller(valhallaClient)
		logger.Info("recorder route-fill enabled", "backend", "valhalla")
	}

	// Public demo (RIVOLT_DEMO=true on a replay install; preview only):
	// seed the demo user, settings, replay session and older charges
	// before the hydrate sweep below connects it. Idempotent.
	if demo.Enabled() && pgPool != nil && secretsStore != nil {
		if err := demo.Seed(ctx, demo.Deps{
			DB: pgPool, Settings: settingsFactory, Charges: chargesFactory, Drives: drivesFactory, Secrets: secretsStore,
		}); err != nil {
			logger.Error("demo seed failed", "err", err.Error())
		} else {
			logger.Info("demo account seeded", "vehicle", demo.VehicleID())
		}
		// The replay backfill records sessions after boot, so the
		// hand-priced hotel L2 gets its user price on a timer.
		role.start("demo_pricing", func() {
			demo.RunPricing(ctx, pgPool, chargesFactory.For(demo.UserID()), 15*time.Minute, func(msg string, args ...any) { logger.Info(msg, args...) })
		})
		// Sample weather for the demo drives, so cold-range has stored temperatures.
		role.start("demo_weather", func() {
			demo.RunWeather(ctx, pgPool, 15*time.Minute, func(msg string, args ...any) { logger.Info(msg, args...) })
		})
		// The sample owner's saved Las Vegas plans follow the replay onto
		// each loop's trip, for the demo's Plan vs Actual.
		role.start("demo_plans", func() {
			demo.RunPlans(ctx, pgPool, settingsFactory, 15*time.Minute, func(msg string, args ...any) { logger.Info(msg, args...) })
		})
	}

	// Boot-time multi-user hydrate sweep (live mode only). Every
	// user with a persisted rivian.session blob in user_secrets
	// gets their own *LiveClient pre-built and Restore()'d, then
	// a StateMonitor started for them — before the HTTP server
	// accepts traffic. A pod restart is therefore invisible to
	// the data plane: AuthReady fires during boot, the WS
	// subscriber proceeds straight into Subscribe, no UI traffic
	// is required to "wake up" recording.
	//
	// Pre-warm to avoid the missed-drive class of bug: a shared
	// LiveClient that lazy-hydrates via rivianHydrateMW silently
	// disables telemetry across pod restarts until someone opens
	// the SPA. Eagerly subscribing here keeps the data plane
	// running regardless of UI traffic.
	if os.Getenv("RIVIAN_CLIENT") != "stub" && os.Getenv("RIVIAN_CLIENT") != "mock" {
		if secretsStore == nil {
			logger.Info("rivian client: live (no secrets store; login state will not persist)")
		} else if os.Getenv("RIVOLT_NO_STANDING_TOKENS") == "1" {
			// Single-owner M4-5: no pod loads every user's session at boot. A group's owner loads its users' sessions when it acquires the
			// group (the monitor start and the session rehydrator).
			logger.Info("rivian boot hydrate skipped: RIVOLT_NO_STANDING_TOKENS is on")
		} else {
			uids, err := db.ListUsersWithRivianSession(ctx, pgPool)
			if err != nil {
				logger.Warn("rivian boot hydrate: list users failed", "err", err.Error())
			}
			restored := 0
			for _, uid := range uids {
				sess, err := secrets.LoadRivianSession(secrets.WithSite(ctx, "boot_sweep"), secretsStore, uid)
				if err != nil {
					logger.Warn("rivian boot hydrate failed",
						"user_id", uid.String(), "err", err.Error())
					continue
				}
				if sess.UserSessionToken == "" {
					continue
				}
				acct := accountRegistry.For(uid)
				acct.Restore(sess)
				// A replay account ignores sessions it didn't issue (e.g.
				// a real Rivian session from before the switch); skip it.
				if _, live := acct.(*rivian.LiveClient); !live && !acct.Authenticated() {
					continue
				}
				if monitorRegistry != nil {
					//rivolt:transient a per-user monitor; it streams only for groups this pod holds (the fence, RequireFence)
					monitorRegistry.Start(ctx, uid)
				}
				restored++
				logger.Info("rivian session restored",
					"user_id", uid.String())
			}
			logger.Info("rivian sessions hydrated", "mode", os.Getenv("RIVIAN_CLIENT"), "users_hydrated", restored)
		}
	}

	// leaseCoordinator runs the multi-replica subscription
	// reconciliation loop. nil when pgPool is nil (single-binary
	// path) — the eager-subscribe fallback covers that case.
	var leaseCoordinator *leases.Coordinator
	// Single-owner M3: the requester side for handlers (nil unless RIVOLT_FORWARD=1 and leases are on) and the vehicle->group lookup.
	var stateForward api.StateForwarder
	var ownerDiscoveryUsers func(context.Context) ([]vehiclediscovery.OwnedUser, error) // the users of the groups this pod holds (RIVOLT_OWNER_DISCOVERY)
	var groupOfVehicle func(string) (string, bool)
	var signInNudgeFn func(context.Context, uuid.UUID)          // owner discovery's sign-in nudge (RIVOLT_OWNER_DISCOVERY)
	var refreshNudgeFn func(context.Context, uuid.UUID, func()) // the same nudge for a "Check again" tap, reporting a nudge that reached no owner
	var receiptsSignedIn func(context.Context, uuid.UUID)       // completed sign-in hook (RIVOLT_FIRST_SCREEN)
	var receiptsSyncNow func(uuid.UUID)                         // opt-in handler's receipts_sync sender (RIVOLT_FIRST_SCREEN)

	// Keep `vehicle_state` monthly partitions rolling. Without
	// this a pod that runs past the last partition created at
	// migration time would start rejecting live-recorder writes
	// with "no partition of relation … found for row". Fire-
	// and-forget goroutine; ctx cancellation stops it on
	// SIGTERM.
	if pgPool != nil && !adminOnlyMode {
		partitionJanitor := samples.NewPartitionJanitor(pgPool)
		role.start("partition_janitor", func() { partitionJanitor.Run(ctx) })
	}

	// Fleet parked-drain gauges (D1): computed from vehicle_state on a
	// ticker, served from a snapshot on scrape. Reads only our own
	// database, never Rivian, so it can't wake a car.
	// RIVOLT_DRAIN_METRICS_INTERVAL=off disables it.
	if pgPool != nil && !adminOnlyMode {
		iv, on, ierr := drain.ParseInterval(os.Getenv("RIVOLT_DRAIN_METRICS_INTERVAL"))
		if ierr != nil {
			logger.Warn("drain metrics: bad RIVOLT_DRAIN_METRICS_INTERVAL, using default", "err", ierr.Error())
		}
		if on {
			dc := drain.NewCollector()
			appMetrics.Registry().MustRegister(dc)
			role.start("drain_metrics", func() { dc.Run(ctx, pgPool, iv, logger) })
			logger.Info("drain metrics enabled", "interval", iv.String())
		}
	}

	// Derive pack-health samples from existing charges on a slow
	// ticker so the "Pack health" UI has data without a per-charge
	// recorder hook. Idempotent (Upsert replaces on conflict);
	// startup run primes the table, hourly run picks up new
	// charges. Skips entirely when no DB is wired (dev mode).
	if pgPool != nil && !adminOnlyMode {
		ph := packhealth.NewStore(pgPool)
		role.start("packhealth_backfill", func() {
			run := func() {
				bctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				defer cancel()
				n, err := ph.BackfillAll(bctx)
				if err != nil {
					logger.Warn("packhealth backfill failed", "err", err.Error())
					return
				}
				if n > 0 {
					logger.Info("packhealth backfill", "samples", n)
				}
			}
			run()
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					run()
				}
			}
		})
	}

	// Engagement email sweep. Two re-engagement loops that would
	// otherwise each need their own ticker share one slow tick:
	//
	//   - Re-nudge users stuck needing Rivian re-auth. The reauth sink
	//     emails once on the rising edge, but users who flipped before
	//     that feature shipped never got one and a single email is easy
	//     to miss. Re-sends to anyone still stuck, throttled per-user by
	//     needs_reauth_notified_at.
	//   - Finish-setup nudge: users who never connected a Rivian account
	//     get up to two emails (a day after signup, then a week later)
	//     pointing them back to the connect step.
	//
	// Both read a bounded "who is due?" set and Claim-gate each send, so
	// every replica can run this without double-emailing.
	//
	// RIVOLT_ENGAGEMENT_EMAILS=false opts an install out entirely -
	// meant for staging/preview environments that share a mailer and a
	// copy of real user data, where a nudge pointing at the wrong
	// domain (or a duplicate of prod's) is worse than none.
	// onboardSigner is set once the cookie secret is known (below); the
	// onboarding emails are not sent until then.
	var onboardSigner atomic.Pointer[statement.Signer]
	if pgPool != nil && mailer != nil && !adminOnlyMode && os.Getenv("RIVOLT_ENGAGEMENT_EMAILS") != "false" {
		nudgeBaseURL := os.Getenv("RIVOLT_BASE_URL")
		const reauthNudgeCooldown = 7 * 24 * time.Hour
		role.start("reauth_nudge", func() {
			runReauth := func(sctx context.Context) {
				due, err := db.ListUsersDueForReauthNudge(sctx, pgPool, reauthNudgeCooldown)
				if err != nil {
					logger.Warn("reauth nudge sweep: list failed", "err", err.Error())
					return
				}
				sent := 0
				for _, n := range due {
					claimed, cerr := db.ClaimReauthNudge(sctx, pgPool, n.UserID, reauthNudgeCooldown)
					if cerr != nil {
						logger.Warn("reauth nudge sweep: claim failed",
							"user_id", n.UserID.String(), "err", cerr.Error())
						continue
					}
					if !claimed {
						continue // another replica took this one
					}
					sendReauthEmail(sctx, mailer, pgPool, logger, n.UserID, n.Reason, nudgeBaseURL)
					sent++
				}
				if sent > 0 {
					logger.Info("reauth nudge sweep", "nudged", sent)
				}
			}
			// Welcome email and setup reminders (internal/onboardmail): at
			// most three per user, verified addresses only, one-click
			// unsubscribe. Needs the signer (no way to opt out, no mail).
			onboard := &onboardmail.Job{
				DB: pgPool, Mail: mailer, Signer: onboardSigner.Load, BaseURL: nudgeBaseURL, Logger: logger,
				OnSent: func(kind string, attempt int, uid uuid.UUID) {
					appMetrics.FunnelEventsTotal.WithLabelValues(kind + "_sent").Inc()
					logger.Info("funnel", "event", kind+"_sent", "user_id", uid.String(), "attempt", attempt)
				},
			}
			runSetup := func(sctx context.Context) {
				if w, n := onboard.Sweep(sctx); w+n > 0 {
					logger.Info("onboarding email sweep", "welcome", w, "setup_nudges", n)
				}
			}
			run := func() {
				sctx, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				runReauth(sctx)
				runSetup(sctx)
			}
			// Brief startup delay so the sweep doesn't race boot hydrate
			// / DB warmup, then a slow tick.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Minute):
			}
			run()
			t := time.NewTicker(6 * time.Hour)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					run()
				}
			}
		})
	}

	// Rivian session expiry (internal/rivianexpiry): Rivian ends a session 180 days after
	// sign-in and offers no way to extend it, so count the sessions near their end every hour
	// (metrics) and email each user once at 7 days and once at 1 day left. Every replica may
	// run it: the notices are claimed in engagement_sends. RIVOLT_ENGAGEMENT_EMAILS=false
	// (preview) keeps the counts and sends nothing.
	rivian.ConfiguredSessionLifetime = rivian.SessionLifetimeFromEnv(os.Getenv)
	rivianExpiryEmails := false
	if pgPool != nil && secretsStore != nil && !adminOnlyMode {
		expiry := &rivianexpiry.Job{
			Sessions: secrets.NewRivianSessionLister(pgPool, secretsStore).WithLog(logger),
			Claims:   engage.NewStore(pgPool),
			Email:    func(c context.Context, uid uuid.UUID) (string, error) { return db.LookupUserEmail(c, pgPool, uid) },
			BaseURL:  os.Getenv("RIVOLT_BASE_URL"),
			Signer:   onboardSigner.Load,
			// A paused account (Pro-only model) is not asked to sign in again: nothing is recorded for it until it subscribes.
			Skip: func(uid uuid.UUID) bool {
				return (demo.Enabled() && uid == demo.UserID()) || !recordgate.Allowed(context.Background(), pgPool, uid)
			},
			Lifetime: rivian.ConfiguredSessionLifetime,
			Log:      logger,
			OnCounts: func(c rivianexpiry.Counts) {
				appMetrics.RivianSessionsExpiring.WithLabelValues("14d").Set(float64(c.Within14))
				appMetrics.RivianSessionsExpiring.WithLabelValues("7d").Set(float64(c.Within7))
				appMetrics.RivianSessionsExpiring.WithLabelValues("1d").Set(float64(c.Within1))
				appMetrics.RivianSessionsExpired.Set(float64(c.Expired))
			},
			OnNotice: func(days int, outcome string) {
				appMetrics.RivianExpiryNoticesTotal.WithLabelValues(strconv.Itoa(days), outcome).Inc()
			},
		}
		// The emails are off unless RIVOLT_RIVIAN_EXPIRY_EMAILS=true (the wording is the owner's to
		// approve, N49): without it the sweep still counts and the status fields and banners work,
		// but nothing is claimed or sent. RIVOLT_ENGAGEMENT_EMAILS=false (preview) also keeps it off.
		if mailer != nil && os.Getenv("RIVOLT_RIVIAN_EXPIRY_EMAILS") == "true" && os.Getenv("RIVOLT_ENGAGEMENT_EMAILS") != "false" {
			expiry.Mail = mailer
		}
		rivianExpiryEmails = expiry.Mail != nil
		logger.Info("rivian expiry emails", "enabled", rivianExpiryEmails)
		role.start("rivian_expiry", func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Minute):
			}
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for {
				sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				expiry.Sweep(sctx)
				cancel()
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}

	// The R2 arrival-month email (internal/r2arrival): a user who told us the month they expect an R2 gets one email on its
	// first weekday with the connect steps. Every replica may run it: each send is claimed in engagement_sends under the
	// month. Needs a mailer; RIVOLT_ENGAGEMENT_EMAILS=false (preview) keeps it off.
	if pgPool != nil && mailer != nil && !adminOnlyMode && os.Getenv("RIVOLT_ENGAGEMENT_EMAILS") != "false" {
		r2job := &r2arrival.Job{
			Source: r2ArrivalSource{pgPool},
			Engage: &engage.Engage{Store: engage.NewStore(pgPool), Observe: func(kind, outcome string) {
				appMetrics.EngagementSendsTotal.WithLabelValues(kind, outcome).Inc()
			}},
			Mail:      mailer,
			BaseURL:   os.Getenv("RIVOLT_BASE_URL"),
			Signer:    onboardSigner.Load,
			Skip:      func(uid uuid.UUID) bool { return demo.Enabled() && uid == demo.UserID() },
			Log:       logger,
			OnOutcome: func(o string) { appMetrics.EngagementSendsTotal.WithLabelValues(r2arrival.Kind, o).Inc() },
		}
		role.start("r2_arrival", func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(4 * time.Minute):
			}
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for {
				sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				r2job.Sweep(sctx)
				cancel()
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}

	// Subscription leases gate which vehicles THIS pod owns.
	// Multi-replica steady state requires exactly one pod per
	// vehicle; the leases.Coordinator polls Postgres every 30s,
	// claims unowned vehicles, drops ones it loses, and fires
	// EnsureSubscribed/Unsubscribe to keep the WS subscription
	// set in sync. The monitor registry routes by
	// rivian_vehicle_id → owner uid → that user's monitor.
	//
	// pod_id source: RIVOLT_POD_ID env (set via the k8s downward
	// API in the Helm chart). Falls back to hostname so the
	// docker-compose path works without extra config.
	drainWatched := false
	if monitorRegistry != nil && pgPool != nil {
		podID := os.Getenv("RIVOLT_POD_ID")
		if podID == "" {
			if h, err := os.Hostname(); err == nil && h != "" {
				podID = h
			} else {
				logger.Error("cannot derive pod id; set RIVOLT_POD_ID")
				os.Exit(1)
			}
		}
		// Single-owner M4-2b: a linked account with no vehicle yet is a group of one, so it has an owner and the owner looks its vehicles up.
		// Before any lease pass runs (the SQL that defines the groups is chosen here).
		if os.Getenv("RIVOLT_OWNER_DISCOVERY") == "1" {
			if err := ownerDiscoveryEnvError(os.Getenv); err != nil {
				logger.Error(err.Error())
				os.Exit(1)
			}
			leases.SetUserLevelGroups(true)
		}
		leaseStore, err := leases.NewStore(pgPool, podID)
		if err != nil {
			logger.Error("lease store", "err", err.Error())
			os.Exit(1)
		}
		ownerDiscoveryUsers = func(ctx context.Context) ([]vehiclediscovery.OwnedUser, error) {
			start := time.Now()
			hs, err := leaseStore.HeldGroupUsers(ctx)
			appMetrics.HeldGroupUsersSeconds.Observe(time.Since(start).Seconds())
			out := make([]vehiclediscovery.OwnedUser, len(hs))
			for i, h := range hs {
				out[i] = vehiclediscovery.OwnedUser{UID: h.User, Token: h.Token}
			}
			return out, err
		}
		// Single-owner M2: the group lease decides ownership and the pods spread the groups.
		// On: TTL 30 s, ticks every 5 s +-1 s. Off by default, in every environment, until the chart's
		// prestop hook and 45 s grace period are live: without draining a rollout moves groups twice.
		leaseStore.SetGroupLead(os.Getenv("RIVOLT_GROUP_LEAD") == "1")
		liveFence.Set(leaseStore)
		startTokensLoadedUnheld(ctx, role, accountRegistry, &liveFence, appMetrics.TokensLoadedUnheld, logger)
		monitorRegistry.SetRolloutObserver(func(event, kind, source string) {
			switch event {
			case rivian.RolloutRehydrate:
				appMetrics.SessionRehydrateTotal.WithLabelValues(kind, source).Inc()
			case rivian.RolloutSplit:
				appMetrics.SessionSplitTotal.WithLabelValues(kind).Inc()
			case rivian.RolloutGhost:
				appMetrics.SessionGhostTotal.WithLabelValues(kind, source).Inc()
			}
		})
		monitorRegistry.SetScheduleObserver(func(outcome string) { appMetrics.RivianScheduleReadTotal.WithLabelValues(outcome).Inc() })
		monitorRegistry.SetVehicleInfoDeferredObserver(func() { appMetrics.VehicleInfoDeferredTotal.Inc() })
		// Owner-side writes carry the group lease (lead mode only; Off otherwise). A refused write
		// counts, and asks the coordinator (when this role has one) to look at its groups now.
		var coord *leases.Coordinator
		fenced := func(kind string) {
			if site, refused := strings.CutPrefix(kind, rivian.CallRefusedPrefix); refused {
				appMetrics.RivianCallRefused.WithLabelValues(site).Inc() // a Rivian call not made: its own counter
			} else {
				appMetrics.LeaseFenced.WithLabelValues(kind).Inc()
			}
			if coord != nil {
				coord.TriggerReconcile()
			}
		}
		if !role.Leases {
			// A role that holds no leases (api, jobs): no coordinator, so this pod writes no lease row. The store above holds no group,
			// so with lead mode (required for these roles) the fence reads every group Lost and no monitor here writes or calls Rivian.
			monitorRegistry.SetFence(leaseStore, fenced)
			role.start("group_map_follow", func() {
				leaseStore.FollowVehicleGroups(ctx, func(err error) { logger.Warn("group map read failed", "err", err.Error()) })
			})
		} else {
			vehicleSource := leases.NewVehicleSource(
				func() []string {
					infos := monitorRegistry.AllVehicleInfo()
					out := make([]string, 0, len(infos))
					for _, v := range infos {
						if v.ID != "" {
							out = append(out, v.ID)
						}
					}
					return out
				},
				logger,
				func(qctx context.Context) ([]string, error) {
					// Skip the legacy electrafi-<hash> synthetic vehicle
					// rows left over from earlier importers. They aren't
					// real Rivian VINs, so leasing them only burns
					// subscription slots on dead WS streams.
					return leases.QueryStringColumn(qctx, pgPool,
						`SELECT DISTINCT v.rivian_vehicle_id FROM vehicles v`+recordgate.Join("v.user_id")+`
						   WHERE v.rivian_vehicle_id <> ''
						     AND v.rivian_vehicle_id NOT LIKE 'electrafi-%'`+recordgate.And())
				},
				func(qctx context.Context) ([]string, error) {
					return leases.QueryStringColumn(qctx, pgPool,
						`SELECT DISTINCT vehicle_id FROM subscription_leases
						   WHERE vehicle_id <> ''
						     AND vehicle_id NOT LIKE 'electrafi-%'`)
				},
			)
			coord = leases.NewCoordinator(
				leaseStore,
				vehicleSource,
				monitorRegistry.EnsureSubscribed,
				monitorRegistry.Unsubscribe,
				logger,
			)
			// A pod that gives groups up bumps a Redis counter its peers read every second, so they take them now instead of at their next tick (zero-impact deploys, G1a).
			// The tick stays the fallback; RIVOLT_RELEASE_SIGNAL=0 turns the signal off.
			if sharedRedis != nil && os.Getenv("RIVOLT_RELEASE_SIGNAL") != "0" {
				coord.SetReleaseSignal(leases.NewRedisSignal(sharedRedis, redisKeyPrefix))
			}
			// Lead mode asked for but the store would not lead: refuse to start rather than run the old mode while believing otherwise.
			if err := coord.CheckLeadMode(os.Getenv("RIVOLT_GROUP_LEAD") == "1"); err != nil {
				logger.Error("lease coordinator", "err", err.Error())
				os.Exit(1)
			}
			coord.SetLeadPassObserver(func(d time.Duration) { appMetrics.LeaseLeadPassSeconds.Observe(d.Seconds()) })
			coord.SetReconcileObserver(func(trigger string) { appMetrics.LeaseReconcileTotal.WithLabelValues(trigger).Inc() })
			coord.SetCountObserver(func(n int) {
				appMetrics.SubscriptionLeases.Set(float64(n))
			})
			// Heal a lease held without a subscription (an exited run, a
			// monitor that never started): reconcile re-subscribes it and
			// counts the episode.
			coord.SetGroupObserver(
				func(n int) { appMetrics.LeaseGroupsOwned.Set(float64(n)) },
				func(source string, n int) {
					appMetrics.LeaseFenceWouldReject.WithLabelValues(source).Add(float64(n))
				},
			)
			coord.SetStreamingCheck(monitorRegistry.Streaming)
			// Lead mode: a shed never takes a group with an open drive or charge and prefers a sleeping
			// one; a vehicle mid-session follows its group when a shared vehicle re-keys it (design 4.7).
			coord.SetActivityCheck(func(vid string) leases.Activity {
				switch open, asleep := monitorRegistry.SessionActivity(vid); {
				case open:
					return leases.ActivityBusy
				case asleep:
					return leases.ActivityIdle
				}
				return leases.ActivityAwake
			}, func(choice string) { appMetrics.LeaseShed.WithLabelValues(choice).Inc() })
			coord.SetQuietShedObserver(appMetrics.LeaseQuietShed.Inc)
			// The idle-first drain (P2b): a draining pod hands its groups over a few a pass, asleep first, and a drive waits for its end or
			// the cap. The cap is 0 (a drive is moved by shutdown, as before) until the ingest chart's grace period is raised with it.
			coord.SetDrain(envInt("RIVOLT_DRAIN_GROUPS_PER_PASS", leases.DefaultDrainPerPass), ingestDriveWaitCap(), func(reason string) { appMetrics.IngestMoves.WithLabelValues(reason).Inc() })
			coord.SetSelfFenceObserver(func() { appMetrics.LeaseSelfFence.Inc() })
			coord.SetRenewObserver(func(scope, outcome string) { appMetrics.LeaseRenew.WithLabelValues(scope, outcome).Inc() })
			if monitorRegistry != nil {
				monitorRegistry.SetFence(leaseStore, fenced)
				monitorRegistry.SetAccessMarker(leaseStore)
			}
			coord.SetFrameObserver(monitorRegistry.FirstFrameAt, func(seconds float64, active bool) {
				state := "idle"
				if active {
					state = "active"
				}
				appMetrics.LeaseAcquireToFrame.WithLabelValues(state).Observe(seconds)
			})
			coord.SetHandoffObserver(monitorRegistry.SessionKind,
				func(reason string, wait time.Duration, hasWait bool) {
					appMetrics.RolloutHandoffsTotal.WithLabelValues(reason).Inc()
					if hasWait {
						appMetrics.HandoffWaitSeconds.Observe(wait.Seconds())
					}
				},
				func(seconds float64, state string) {
					appMetrics.HandoffGapSeconds.WithLabelValues(state).Observe(seconds)
				})
			coord.SetStopObserver(appMetrics.HandoffStopSeconds.Observe)
			coord.SetUnstreamedObserver(func(string) { appMetrics.LeaseUnstreamed.Inc() })
			coord.SetUnstreamedGauge(func(n int) { appMetrics.LeaseUnstreamedVehicles.Set(float64(n)) })
			// Authoritative set for lease ownership: vehicles whose owner has
			// a stored Rivian session. A lease outside this set is reaped and
			// unsubscribed. This covers both account deletion (vehicles row
			// gone, and subscription_leases has no FK to cascade it) and
			// disconnect (logout deletes the session row) - in the latter
			// case every replica drops the lease within one reconcile instead
			// of the lease-owning pod streaming on from memory until its next
			// restart. Gated on the same 'rivian.session' predicate as the
			// boot hydrate so what gets a monitor and what stays leased agree.
			coord.SetAuthoritative(func(qctx context.Context) ([]string, error) {
				return db.ListSubscribableVehicleIDs(qctx, pgPool)
			})
			// Shared vehicles: every account that holds a vehicle this pod streams records it too, from the one subscription.
			role.start("shared_vehicle_feeds", func() {
				monitorRegistry.RunSharedFeeds(ctx, func(st rivian.SharedFeedStates) {
					for _, k := range []string{"fed", "checking", "unlisted", "no_monitor", "handoff"} {
						appMetrics.SharedVehicleFollowers.WithLabelValues(k).Set(float64(st[k]))
					}
				})
			})
			role.start("lease_coordinator", func() {
				if err := coord.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
					logger.Warn("lease coordinator exited", "err", err.Error())
				}
			})
			// The vehicle info no longer comes from a Rivian call on every pod at boot (every pod, for every loaded user, whether or not it
			// owns any of their vehicles). Each monitor hydrates it from Postgres, and the owner refreshes from Rivian when its subscription
			// starts and daily after (single-owner M3-6). Here the coordinator is only poked to reconcile.
			role.start("lease_reconcile_trigger", func() {
				coord.TriggerReconcile()
			})
			leaseCoordinator = coord
		}
		// Single-owner M3: the forwarder's owner loop (RIVOLT_FORWARD=1 only; the metrics exist at 0 either way).
		fwdRT := startForward(ctx, logger, appMetrics, pgPool, leaseStore, accountRegistry, monitorRegistry, secretsStore, receiptSyncer, redisKeyPrefix, role)
		if fwdRT.forwarder != nil {
			stateForward, groupOfVehicle = fwdRT.forwarder, leaseStore.GroupOfVehicle
		}
		if os.Getenv("RIVOLT_OWNER_DISCOVERY") == "1" {
			sn := newSignInNudge(role, leaseStore, groupHold(&liveFence), fwdRT.forwarder, logger)
			signInNudgeFn, refreshNudgeFn = sn.Nudge, sn.NudgeNotify
		}
		// First screen: the receipts_sync sender (opt-in handler, and a completed sign-in by an already opted-in user). Off without the flag: nothing is sent.
		if os.Getenv("RIVOLT_FIRST_SCREEN") == "1" && receiptSyncer != nil {
			snd := newReceiptsSyncSender(role, leaseStore, groupHold(&liveFence), fwdRT.forwarder, receiptSyncer,
				func(uid uuid.UUID) bool { return settingsFactory.RivianReceiptsOptIn(context.Background(), uid) },
				receipts.SendOnce(sharedRedis, redisKeyPrefix), logger)
			receiptsSyncNow = snd.Request
			receiptsSignedIn = snd.SignedIn
		}
		var markDraining func(context.Context)
		if coord != nil {
			markDraining = coord.MarkDraining
		}
		role.start("drain_watch", func() { watchDrain(drainSigs, drainFunc(api.StartDrain, markDraining, fwdRT.setDraining, logger)) })
		drainWatched = true
	}
	// A role without leases drains too when the block above did not run (no monitors on this install): /readyz fails on SIGUSR1.
	if !drainWatched && !role.Leases {
		role.start("drain_watch_leaseless", func() { watchDrain(drainSigs, drainFunc(api.StartDrain, nil, func() {}, logger)) })
	}

	webFS := web.Assets()
	if webFS == nil {
		logger.Warn("embedded web bundle missing; SPA routes will 404 until `make web` is run")
	}
	// The assets of other builds, so a roll does not 404 the chunks of the version a browser started on (scripts/web-carry.sh fills it).
	webFS = installWebCarry(webFS, envOr("RIVOLT_WEB_CARRY_DIR", webcarry.DefaultCarryDir), appMetrics, logger)

	// Auth wiring. Rivolt has three issuers: OIDC sign-in (the
	// default for any real deployment), a trusted-upstream-proxy
	// header (oauth2-proxy / Authelia in front), and a debug
	// bypass that hard-injects a user without any credential
	// check. With none of them configured the API stays open —
	// the legacy single-tenant docker-compose UX.
	//
	// RIVOLT_COOKIE_SECRET should be a hex string of at least 64 chars
	// (32 bytes). If empty, a random key is generated on boot and
	// every restart invalidates all sessions — fine for first-run,
	// wrong for anyone who doesn't like being logged out twice a
	// week.
	//
	// RIVOLT_SECURE_COOKIE defaults to true; set to "false" for pure
	// http:// deployments where the browser would otherwise refuse
	// to store the session cookie.
	//
	// RIVOLT_AUTH_BYPASS_USER, when set, makes every unauthenticated
	// request resolve to the named user. Local-dev only — it's the
	// equivalent of disabling auth, gated by an explicit opt-in env
	// so production never lights it up by accident.
	cookieSecret, err := decodeHexSecret(os.Getenv("RIVOLT_COOKIE_SECRET"))
	if err != nil {
		logger.Error("bad RIVOLT_COOKIE_SECRET", "err", err.Error())
		os.Exit(1)
	}
	// When the operator hasn't pinned a secret via env, persist a
	// generated one under DATA_DIR so sessions survive restarts.
	// The file lives inside the same volume the operator is
	// already backing up; anyone who can read it also has the full
	// SQLite database, so the threat model is unchanged. Rotating
	// the secret is `rm ${DATA_DIR}/cookie_secret` on the host.
	var cookieSecretSource string
	switch {
	case len(cookieSecret) > 0:
		cookieSecretSource = "env"
	default:
		secretPath := filepath.Join(*dataDir, "cookie_secret")
		cookieSecret, err = loadOrCreateCookieSecret(secretPath)
		if err != nil {
			logger.Error("cookie secret", "path", secretPath, "err", err.Error())
			os.Exit(1)
		}
		cookieSecretSource = "file:" + secretPath
	}
	secureCookie := true
	if v := os.Getenv("RIVOLT_SECURE_COOKIE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			logger.Error("bad RIVOLT_SECURE_COOKIE", "value", v, "err", err.Error())
			os.Exit(1)
		}
		secureCookie = b
	}

	// Debug bypass: when RIVOLT_AUTH_BYPASS_USER is set, every
	// unauthenticated request resolves to that user. We refuse to
	// enable it when SecureCookie is true (i.e. probably-prod) so
	// a typo in env config can't silently turn off auth on the
	// public internet.
	var bypassUserID uuid.UUID
	if bypassUser := strings.TrimSpace(os.Getenv("RIVOLT_AUTH_BYPASS_USER")); bypassUser != "" {
		if secureCookie {
			logger.Error("RIVOLT_AUTH_BYPASS_USER refused while RIVOLT_SECURE_COOKIE!=false; this is a debug-only knob")
			os.Exit(1)
		}
		if pgPool != nil {
			if _, err := db.EnsureUser(ctx, pgPool, bypassUser); err != nil {
				logger.Error("bypass user ensure", "user_hash", logging.IDHash(bypassUser), "err", logging.ScrubErr(err))
				os.Exit(1)
			}
		}
		bypassUserID = db.UserIDFor(bypassUser)
		logger.Warn("AUTH BYPASS ENABLED — every request resolves to this user. DO NOT USE IN PRODUCTION.",
			"username", bypassUser,
			"user_id", bypassUserID.String(),
		)
	}

	// Kratos client — initialised early so the auth Service's
	// KratosResolver closure can capture it. Disabled when
	// KRATOS_ADMIN_URL is unset; the resolver then becomes a
	// no-op and only the cookie / header / OIDC issuers run.
	kratosClient, err := kratos.NewFromEnv()
	if err != nil {
		logger.Error("kratos init", "err", err.Error())
		os.Exit(1)
	}

	if err := checkKratosCookieConfig(os.Getenv); err != nil {
		logger.Error("kratos cookie config", "err", err.Error())
		os.Exit(1)
	}

	authSvc, err := auth.New(auth.Config{
		// A parent-domain Kratos cookie reaches sibling hosts (preview,
		// demo). RIVOLT_KRATOS_COOKIE_HOST names the one host where Kratos
		// cookies are legitimately issued (rivolt.dev on prod AND preview:
		// not each install's own host, or preview would accept prod's
		// cookie). Unset leaves the guard off.
		KratosHost:   os.Getenv("RIVOLT_KRATOS_COOKIE_HOST"),
		CookieSecret: cookieSecret,
		SecureCookie: secureCookie,
		OnAuth:       func(method string) { appMetrics.AuthRequestsTotal.WithLabelValues(method).Inc() },
		UserIDFor:    db.UserIDFor,
		UsernameFor: func(ctx context.Context, uid uuid.UUID) (string, error) {
			if pgPool == nil {
				return "", nil
			}
			return db.LookupUsername(ctx, pgPool, uid)
		},
		RoleFor: func(ctx context.Context, uid uuid.UUID) (string, error) {
			if pgPool == nil {
				return "", nil
			}
			return db.RoleFor(ctx, pgPool, uid)
		},
		DisabledFor: func(ctx context.Context, uid uuid.UUID) (bool, error) {
			if pgPool == nil {
				return false, nil
			}
			return db.IsDisabled(ctx, pgPool, uid)
		},
		BypassUserID: bypassUserID,
		// Kratos session issuer — only invoked when the inbound
		// request actually carries the ory_kratos_session cookie,
		// so the per-request Whoami round-trip is paid only by
		// Hydra/Kratos-authenticated users. Resolver returns
		// (uid, true, nil) on hit, (zero, false, nil) on no
		// session, (zero, false, err) on transient infra error
		// (which middleware treats as no session).
		//
		// OFF unless RIVOLT_ACCEPT_KRATOS_COOKIE=true. Nothing in the app starts a Kratos browser flow, so no legitimate user holds this
		// cookie; its only effect was that anyone with a password could mint one through the public Kratos route and be signed in for
		// 30 days with no Rivolt session (found Oct 25, ended on logout in #1117). A request carrying only the cookie is anonymous.
		KratosResolver: kratosCookieResolver(os.Getenv, func(ctx context.Context, cookieHeader string) (uuid.UUID, bool, error) {
			if kratosClient == nil || !kratosClient.Enabled() {
				return uuid.Nil, false, nil
			}
			id, err := kratosClient.Whoami(ctx, cookieHeader)
			if err != nil {
				if errors.Is(err, kratos.ErrNoSession) {
					return uuid.Nil, false, nil
				}
				return uuid.Nil, false, err
			}
			email := strings.ToLower(strings.TrimSpace(id.Traits.Email))
			if email == "" {
				return uuid.Nil, false, nil
			}
			// EnsureUserFull guarantees a row exists with the
			// same UUIDv5(email) the cookie / OIDC paths use,
			// so a user who first appeared via Kratos resolves
			// to the same identity downstream.
			// One switch for every first-party path (the Hydra consent
			// claim uses the same one): first-party emails count as
			// verified unless RIVOLT_TRUST_FIRST_PARTY_EMAILS=false,
			// in which case Kratos's own verification state decides.
			firstPartyVerified := identity.FirstPartyEmailVerified(*id)
			if pgPool != nil {
				// RIVOLT_SIGNUP_DISABLED: a Kratos session for an
				// identity with no Rivolt account doesn't create one.
				if signupgate.Disabled() {
					ok, err := signupgate.Allow(ctx, pgPool, email, email, firstPartyVerified, id.Traits.DisplayName)
					if err != nil {
						return uuid.Nil, false, err
					}
					if !ok {
						return uuid.Nil, false, auth.ErrSignupClosed
					}
				}
				uid, err := db.EnsureUserVerified(db.WithSignupMethod(ctx, "email"), pgPool, email, email, id.Traits.DisplayName, firstPartyVerified)
				if err != nil {
					return uuid.Nil, false, err
				}
				return uid, true, nil
			}
			return db.UserIDFor(email), true, nil
		}),
	})
	if err != nil {
		logger.Error("auth init", "err", err.Error())
		os.Exit(1)
	}
	// Wire the opaque-session store when Postgres is present.
	// Without a DB we fall back to auth's legacy HMAC-signed
	// cookie path so the in-memory / no-DB dev mode still
	// boots. The same cookieSecret doubles as the sessions
	// pepper — in production both sinks need the value to be
	// stable (rotating either invalidates cookies, which is
	// fine on a credentials bump but catastrophic otherwise).
	var sessionStore *sessions.Store
	if pgPool != nil {
		sStore, serr := sessions.New(pgPool, cookieSecret)
		if serr != nil {
			logger.Error("sessions init", "err", serr.Error())
			os.Exit(1)
		}
		sessionStore = sStore
		authSvc.WithSessionStore(sessions.NewAuthAdapter(sStore))
		// The iPhone app's bearer tokens, everywhere but the admin
		// deployment (admin is a browser session behind Access).
		authSvc.AcceptBearer(!adminOnlyMode)
		logger.Info("sessions store ready — cookies are opaque, revocable")
	}

	// OIDC: second issuer alongside static creds. Disabled when RIVOLT_OIDC_PROVIDERS is empty so a
	// fresh install ships zero behaviour change. When enabled it
	// requires pgPool (we need EnsureUserFull and a sessions
	// store) — emit a clear error rather than silently dropping.
	var oidcSvc *oidc.Service
	var appleNotifier http.Handler    // an interface, so it stays nil unless the Apple provider is set up
	var appleLinkAccounts interface { // whether an account is linked to Apple, and unlinking it; nil without the OIDC service
		Linked(ctx context.Context, uid uuid.UUID) (bool, error)
		Unlink(ctx context.Context, uid uuid.UUID) error
	}
	var appleLinkStore interface { // sign-out drops the Apple link requests of its session; nil without the OIDC service
		DropSessionLinkIntents(ctx context.Context, sessionHash []byte) error
	}
	// Passkeys (WebAuthn) for the email accounts: only with RIVOLT_WEBAUTHN_RP_ID and _ORIGINS set, a database, and not on the
	// admin or demo-only deployments. The pointer stays nil otherwise, so no passkey route exists.
	var passkeySvc *passkeys.Service
	// The passkey tables on the system pool, built whenever there is a database, WebAuthn configured or not: "Secure my account"
	// and support's reset delete credentials through it. A deployment with passkeys off (the admin site, prod before the enable)
	// can still hold rows, and must not skip their deletion.
	var passkeyStore passkeys.Store
	if pgPool != nil {
		passkeyStore = passkeys.NewPGStore(pgPool)
	}
	if cfg := passkeys.ConfigFromEnv(os.Getenv); cfg.Enabled() && pgPool != nil && !adminOnlyMode && !demo.OnlyEnabled() {
		svc, perr := passkeys.New(cfg, passkeyStore)
		if perr != nil {
			logger.Error("passkeys init", "err", perr.Error())
			os.Exit(1)
		}
		passkeySvc = svc
		logger.Info("passkeys enabled", "rp_id", cfg.RPID, "origins", len(cfg.Origins))
	}
	if provs, perr := oidc.ParseProvidersFromEnv(os.Getenv, os.Getenv("RIVOLT_BASE_URL")); perr != nil {
		logger.Error("oidc env parse", "err", perr.Error())
		os.Exit(1)
	} else if len(provs) > 0 {
		if pgPool == nil {
			logger.Error("oidc requires DATABASE_URL (sessions + users tables)")
			os.Exit(1)
		}
		svc, oerr := oidc.New(ctx, oidc.Config{
			IssueSession: authSvc.IssueSession,
			UserExists: func(ctx context.Context, username string) (bool, error) {
				return db.UserExistsByUsername(ctx, pgPool, username)
			},
			EnsureUser: func(ctx context.Context, username, email, displayName string, emailVerified bool) (uuid.UUID, error) {
				uid, err := db.EnsureUserVerified(db.WithSignupMethod(ctx, "oidc"), pgPool, username, email, displayName, emailVerified)
				if err != nil {
					return uuid.Nil, err
				}
				// Refuse to mint a session for an admin-
				// disabled row. The Middleware path catches
				// this on every subsequent request too, but
				// blocking here keeps the UX honest: the user
				// gets an immediate 403 from the IdP
				// callback, not a redirect-loop into /login.
				disabled, derr := db.IsDisabled(ctx, pgPool, uid)
				if derr != nil {
					return uuid.Nil, derr
				}
				if disabled {
					return uuid.Nil, oidc.ErrUserForbidden
				}
				return uid, nil
			},
			UserIDFor:    db.UserIDFor,
			PostLoginURL: "/",
			SecureCookie: secureCookie,
			Logger:       logger,
			Providers:    provs,
			CapGuard:     signupgate.NewCapGuard(pgPool, func() int { return flagsStore.SignupCap().Limit }),
			AppleLinks:   appleLinks{appleid.New(pgPool, secretsStore)},
			// Link Apple to my account: the request store, the check that the starting session is still signed in, the metric.
			AppleLinkIntents: appleLinkIntents{appleid.New(pgPool, nil)},
			SessionLive: func(ctx context.Context, uid uuid.UUID, sessionHash []byte) (bool, error) {
				if sessionStore == nil {
					return false, nil
				}
				return sessionStore.LiveByIDHash(ctx, uid, sessionHash)
			},
			LinkObserve: func(outcome string) { appMetrics.AppleLinkTotal.WithLabelValues(outcome).Inc() },
		})
		if oerr != nil {
			logger.Error("oidc init", "err", oerr.Error())
			os.Exit(1)
		}
		oidcSvc = svc
		appleLinkStore = appleid.New(pgPool, nil)
		appleLinkAccounts = appleid.New(pgPool, secretsStore)
		// Apple's server-to-server notifications, when the Apple provider is configured.
		for _, p := range provs {
			if p.Kind == "apple" && sessionStore != nil {
				issuer := p.IssuerURL
				if issuer == "" {
					issuer = "https://appleid.apple.com"
				}
				appleNotifier = &appleid.Notifier{
					ClientID:     p.ClientID,
					AppAudiences: appleid.AppBundleIDs(os.Getenv),
					Verify:       appleid.NewVerifier(ctx, issuer),
					Store:        appleid.New(pgPool, secretsStore),
					Sessions:     sessionStore,
					Mail:         mailer,
					Logger:       logger,
				}
			}
		}
		names := make([]string, 0, len(provs))
		for _, p := range provs {
			names = append(names, p.Name)
		}
		logger.Info("oidc enabled", "providers", names)
	}

	// The iPhone app's sign-in (iOS design §2): only with OIDC and the
	// sessions store, never on the admin or demo-only deployment, and only
	// when RIVOLT_APP_CALLBACK_URL names the app's fixed callback. There is
	// no default: rivolt.dev must use its https Universal Link (with the
	// published apple-app-site-association), never the rivolt:// scheme,
	// which any app on the phone can claim (DA on #769); a self-hosted
	// server opts in with rivolt://auth.
	// The iPhone app's associated domain: RIVOLT_IOS_APP_IDS, comma-separated
	// "TEAMID.bundle.id" (rivolt.dev: CK383X39S5.dev.rivolt.app), publishes
	// /.well-known/apple-app-site-association and the /app/callback fallback.
	// Unset: neither is served. Set it together with the https
	// RIVOLT_APP_CALLBACK_URL once the app-login enable gate is met.
	var iosAppIDs []string
	for _, id := range strings.Split(os.Getenv("RIVOLT_IOS_APP_IDS"), ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !api.ValidAppID(id) {
			logger.Error("bad RIVOLT_IOS_APP_IDS entry: want TEAMID.bundle.id", "value", id)
			os.Exit(1)
		}
		iosAppIDs = append(iosAppIDs, id)
	}

	var appAuth *api.AppAuth
	callback := strings.TrimSpace(os.Getenv("RIVOLT_APP_CALLBACK_URL"))
	if callback != "" && oidcSvc != nil && sessionStore != nil && !adminOnlyMode && !demo.OnlyEnabled() {
		if u, err := url.Parse(callback); err != nil || (u.Scheme != "rivolt" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
			logger.Error("bad RIVOLT_APP_CALLBACK_URL: want rivolt://… or https://… with no query", "value", callback)
			os.Exit(1)
		}
		minBuild := 0
		if v := strings.TrimSpace(os.Getenv("RIVOLT_IOS_MIN_BUILD")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				logger.Error("bad RIVOLT_IOS_MIN_BUILD", "value", v)
				os.Exit(1)
			}
			minBuild = n
		}
		aStore, err := appauth.New(pgPool, cookieSecret)
		if err != nil {
			logger.Error("app sign-in init", "err", err.Error())
			os.Exit(1)
		}
		ss := sessionStore
		appAuth = &api.AppAuth{
			Store:        aStore,
			CallbackURL:  callback,
			SecureCookie: secureCookie,
			MinIOSBuild:  minBuild,
			NewSession: func(ctx context.Context, uid uuid.UUID, r *http.Request, label string) (string, time.Time, error) {
				sess, raw, err := ss.Create(ctx, uid, api.AppSessionTTL, sessions.CreateOpts{
					UserAgent:   r.UserAgent(),
					IPAddress:   hostOnly(r.RemoteAddr), // the real client (clientip.Middleware)
					DeviceLabel: label,
					Kind:        sessions.KindApp,
				})
				return raw, sess.ExpiresAt, err
			},
		}
		logger.Info("app sign-in enabled", "callback", callback, "min_ios_build", minBuild)
	}

	if signupgate.Disabled() {
		logger.Info("signups disabled (RIVOLT_SIGNUP_DISABLED): /signup, access requests and first sign-in of unknown identities are closed; existing and admin-created users are unaffected")
	}
	authEnforced := oidcSvc != nil || bypassUserID != uuid.Nil
	if authEnforced {
		logger.Info("auth enforced",
			"oidc", oidcSvc != nil,
			"bypass", bypassUserID != uuid.Nil,
			"secure_cookie", secureCookie,
			"cookie_secret", cookieSecretSource,
		)
	} else if role.PublicRoutes {
		logger.Warn("auth not enforced — API is open. Configure RIVOLT_OIDC_PROVIDERS or RIVOLT_AUTH_BYPASS_USER to enable.")
	}

	// RIVOLT_IMPERSONATION_DISABLED is the admin "View as user" kill
	// switch: when true the impersonation middleware ignores
	// X-Rivolt-Impersonate outright (even from a confirmed admin)
	// and /api/config tells the SPA to hide the "View as" control.
	// Defaults to enabled (false) — an operator opts out, not in.
	var impersonationDisabled bool
	if v := os.Getenv("RIVOLT_IMPERSONATION_DISABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			logger.Error("bad RIVOLT_IMPERSONATION_DISABLED", "value", v, "err", err.Error())
			os.Exit(1)
		}
		impersonationDisabled = b
	}
	// RIVOLT_ADMIN_DISABLED: this deployment serves no admin surface
	// (/admin*, /api/admin* answer 404; impersonation off; /me hides the
	// admin role). RIVOLT_ADMIN_DEBUG_PROBES: mount the raw Rivian probes
	// under /api/admin. Both default to false.
	parseFlag := func(name string) bool {
		v := os.Getenv(name)
		if v == "" {
			return false
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			logger.Error("bad "+name, "value", v, "err", err.Error())
			os.Exit(1)
		}
		return b
	}
	adminDisabled := parseFlag("RIVOLT_ADMIN_DISABLED")
	adminDebugProbes := parseFlag("RIVOLT_ADMIN_DEBUG_PROBES")
	if adminDisabled {
		logger.Info("admin surface disabled on this deployment (RIVOLT_ADMIN_DISABLED)")
	}

	// Install-wide settings manager (AI provider keys + models).
	// Backed by the app_settings table, sealed with the same KEK
	// the rest of the secrets pipeline uses. Env-seeded on first
	// boot so a freshly deployed install with OPENAI_API_KEY in
	// helm values comes up already configured; once a row is in
	// app_settings, the stored value wins (the admin can rotate
	// from the UI without re-deploying). Variable was declared
	// near the registry hoists above so the recorder's drive-close
	// hook factory can capture it before the boot hydrate sweep.
	if pgPool != nil && sealer != nil {
		appKV, err := appsettings.New(pgPool, sealer)
		if err != nil {
			logger.Error("appsettings init", "err", err.Error())
			os.Exit(1)
		}
		// RIVOLT_AI_OPERATOR_KEY=1 turns the environment's Anthropic key into the
		// operator's key: it is not seeded as the install's own key (so it is never
		// stored), and it is used only while the install has no key of its own,
		// behind the per-user budget. Off (the default) it seeds as it always did.
		seedAnthropic, operatorKey := *anthropicKey, ""
		if os.Getenv("RIVOLT_AI_OPERATOR_KEY") == "1" {
			seedAnthropic, operatorKey = "", *anthropicKey
		}
		mgr, err := settings.NewManager(ctx, appKV, settings.AIConfig{
			OpenAIKey:    *openAIKey,
			AnthropicKey: seedAnthropic,
			GeminiKey:    *geminiKey,
		})
		if err != nil {
			logger.Error("settings manager init", "err", err.Error())
			os.Exit(1)
		}
		mgr.SetOperator(operatorKey, func(u ai.OperatorUsage) {
			for dir, n := range map[string]int64{"input": u.Input, "output": u.Output, "cache_read": u.CacheRead, "cache_write": u.CacheWrite} {
				if n > 0 {
					appMetrics.AIOperatorTokensTotal.WithLabelValues(string(u.Route), u.Model, dir).Add(float64(n))
				}
			}
		})
		if operatorKey != "" {
			logger.Info("ai operator key enabled (RIVOLT_AI_OPERATOR_KEY=1)")
		}
		settingsMgr = mgr
		// Follow settings changed on another replica (recap weather, AI keys, GPS
		// thresholds), so an operator's change reaches every pod within seconds, not
		// at each pod's next restart.
		role.start("settings_sync", func() { mgr.Sync(ctx, 5*time.Second) })
	}

	// Identity provider — provisioning of users on
	// POST /api/admin/users and POST /api/signup.
	//
	// Kratos is the only backend; when KRATOS_ADMIN_URL is unset the
	// provider is disabled (every mutating call returns an error) and
	// the rivolt admin endpoint only creates the rivolt DB row.
	//
	// Note: kratosClient is initialised earlier (before auth.New)
	// so the auth Service's KratosResolver closure can capture it.
	// Hydra admin client — drives the custom login + consent UI
	// mounted at /api/auth/hydra. Disabled when HYDRA_ADMIN_URL is
	// unset; without it the OIDC bridge is absent and Rivolt only
	// serves its own SPA without a federated sign-in path.
	hydraClient, err := hydra.NewFromEnv()
	if err != nil {
		logger.Error("hydra init", "err", err.Error())
		os.Exit(1)
	}
	if hydraClient.Enabled() && kratosClient.Enabled() {
		logger.Info("hydra OIDC bridge enabled",
			"admin", os.Getenv("HYDRA_ADMIN_URL"),
			"kratos_public", os.Getenv("KRATOS_PUBLIC_URL"))
	} else if hydraClient.Enabled() {
		logger.Warn("hydra is configured but kratos public URL is missing — /auth/hydra/* will be disabled",
			"hint", "set KRATOS_PUBLIC_URL alongside KRATOS_ADMIN_URL")
	}
	// How long Hydra should remember a user's login + consent
	// before re-prompting. Drives the RememberFor field on
	// AcceptLoginRequest / AcceptConsentRequest. Zero defers to
	// Hydra's own login_session lifespan; a positive duration
	// caps the silent-refresh window from the RP's perspective.
	hydraRememberFor := 24 * time.Hour
	if v := strings.TrimSpace(os.Getenv("RIVOLT_OIDC_HYDRA_REMEMBER_FOR")); v != "" {
		parsed, perr := time.ParseDuration(v)
		if perr != nil {
			logger.Error("invalid RIVOLT_OIDC_HYDRA_REMEMBER_FOR", "value", v, "err", perr.Error())
			os.Exit(1)
		}
		if parsed < 0 {
			logger.Error("RIVOLT_OIDC_HYDRA_REMEMBER_FOR must be >= 0", "value", v)
			os.Exit(1)
		}
		hydraRememberFor = parsed
	}
	if hydraClient.Enabled() {
		logger.Info("hydra remember_for configured", "duration", hydraRememberFor.String())
	}
	var userProvider idp.UserProvider
	if kratosClient.Enabled() {
		userProvider = idp.FromKratos(kratosClient)
		logger.Info("idp provisioning enabled", "backend", "kratos")
	} else {
		userProvider = idp.Disabled()
	}

	// Valhalla same-origin proxy. RIVOLT_VALHALLA_BASE_URL points
	// at the cluster Service serving the routing API (e.g.
	// http://valhalla.valhalla.svc.cluster.local). When set,
	// /api/maps/valhalla/* forwards to this URL and /api/config
	// advertises the path so the SPA uses it for /trace_route and
	// /route. Empty disables snap entirely — the SPA renders the
	// raw GPS chord.
	valhallaProxy, err := maps.NewProxy(os.Getenv("RIVOLT_VALHALLA_BASE_URL"))
	if err != nil {
		logger.Error("valhalla proxy init", "err", err.Error())
		os.Exit(1)
	}
	if valhallaProxy != nil {
		logger.Info("valhalla same-origin proxy enabled", "upstream", os.Getenv("RIVOLT_VALHALLA_BASE_URL"))
	}

	// Tiles same-origin proxy. RIVOLT_TILES_BASE_URL points at the
	// cluster Service serving the .pmtiles bundle (nginx in front
	// of an NFS PVC, typically). Empty disables the feature; the
	// SPA falls back to CARTO's public dark raster basemap.
	tilesProxy, err := maps.NewProxy(os.Getenv("RIVOLT_TILES_BASE_URL"))
	if err != nil {
		logger.Error("tiles proxy init", "err", err.Error())
		os.Exit(1)
	}
	if tilesProxy != nil {
		logger.Info("tiles same-origin proxy enabled", "upstream", os.Getenv("RIVOLT_TILES_BASE_URL"))
	}

	// Terrain tiles (Terrarium PNG) for the web map's hillshade: RIVOLT_DEM_BASE_URL points at the in-cluster elevation mirror
	// (http://elevation.elevation.svc.cluster.local). Empty disables the route, and the map draws no terrain.
	demProxy, err := maps.NewProxy(os.Getenv("RIVOLT_DEM_BASE_URL"))
	if err != nil {
		logger.Error("dem proxy init", "err", err.Error())
		os.Exit(1)
	}
	if demProxy != nil {
		logger.Info("terrain tile same-origin proxy enabled", "upstream", os.Getenv("RIVOLT_DEM_BASE_URL"))
	}

	// Live weather radar (RIVOLT_RADAR=1, off by default): NOAA/NWS MRMS base reflectivity, fetched and cached by this server so no browser or phone
	// calls NOAA. RIVOLT_RADAR_UPSTREAM overrides the GeoServer (default https://opengeo.ncep.noaa.gov/geoserver).
	var radarHandler, demoRadarHandler http.Handler
	if os.Getenv("RIVOLT_RADAR") == "1" {
		rcfg := radar.Config{BaseURL: strings.TrimSpace(os.Getenv("RIVOLT_RADAR_UPSTREAM")), Prefix: redisKeyPrefix,
			SmoothFn: func() bool { return liveKeys.Has(radar.SmoothKey) }}
		if sharedRedis != nil {
			rcfg.Redis = sharedRedis
		}
		radarSvc := radar.New(rcfg)
		radarHandler = radarSvc.Handler()
		logger.Info("radar tile proxy enabled", "upstream", firstNonEmpty(rcfg.BaseURL, radar.DefaultBaseURL))
		// The signed-out demo's radar: a fixed tile set over the sample trips, warmed here and served from the cache only.
		if demo.Enabled() && !adminOnlyMode {
			if dr := newDemoRadar(radarSvc, appMetrics, logger); dr != nil {
				demoRadarHandler = dr.Handler()
				role.start("demo_radar_warm", func() { dr.Run(ctx) })
			}
		}
	}

	// Photon geocoder. RIVOLT_PHOTON_BASE_URL points at the
	// in-cluster Service (e.g. http://photon.photon.svc.cluster.local).
	// Empty disables; /api/geocode then falls through to Open-Meteo
	// for city-level results without street-address support.
	photonClient := geocoding.NewPhotonClient(os.Getenv("RIVOLT_PHOTON_BASE_URL"))
	if photonClient.Enabled() {
		logger.Info("photon geocoder enabled", "upstream", photonClient.BaseURL)
	}

	// Signup-request store backs the public POST /api/signup/request
	// + admin approval flow. nil-safe in api.Deps — when there is
	// no DB the entire signup surface stays unmounted.
	var signupRequestStore *signuprequests.Store
	if pgPool != nil {
		signupRequestStore = signuprequests.New(pgPool)
	}

	// Retry identity-provider deletions that failed during account
	// deletion (recorded in idp_delete_failures), with per-row backoff.
	role.start("idp_delete_retrier", func() { api.RunIdPDeleteRetrier(ctx, pgPool, userProvider, logger, 5*time.Minute) })

	// Sign in with Apple: every account deletion revokes the account's Apple
	// token first, or queues the revoke (sealed) for this retrier.
	var appleRevocation *api.AppleRevocation
	if pgPool != nil {
		appleRevocation = &api.AppleRevocation{
			DB:     pgPool,
			Token:  appleid.New(pgPool, secretsStore).RefreshToken,
			Sealer: sealer,
			Log:    logger,
		}
		if oidcSvc != nil {
			appleRevocation.Revoke = oidcSvc.AppleRevoke
		}
		role.start("apple_revoke_retrier", func() { api.RunAppleRevokeRetrier(ctx, appleRevocation, 5*time.Minute) })
	}

	// Inactive-account purge: accounts that never connected a vehicle are
	// warned at day 90 and deleted at day 120. Off unless the
	// inactive_account_purge flag says so ({"dry_run":true} counts only); the
	// same RIVOLT_ENGAGEMENT_EMAILS=false opt-out as the nudge sweeps keeps a
	// preview that shares a copy of real users from mailing or deleting them.
	if pgPool != nil && flagsStore != nil && !adminOnlyMode && os.Getenv("RIVOLT_ENGAGEMENT_EMAILS") != "false" {
		purge := api.NewInactivePurge(pgPool, flagsStore.InactiveAccountPurge, mailer, userProvider, os.Getenv("RIVOLT_BASE_URL"), logger).
			WithAppleRevocation(appleRevocation).WithStripeClosure(stripeClosure)
		role.start("inactive_purge", func() { purge.Run(ctx) })
	}

	// Sample thinning: RIVOLT_SAMPLE_THIN_AFTER_DAYS (0 or unset: never;
	// at least 30) reduces old vehicle_state months to a coarser copy;
	// RIVOLT_SAMPLE_THIN_DRY_RUN=1 only logs what it would keep. A bad value
	// stops startup rather than guessing.
	sampleThinAfterDays, err := samples.ParseThinAfterDays(os.Getenv("RIVOLT_SAMPLE_THIN_AFTER_DAYS"))
	if err != nil {
		logger.Error("sample thinning", "err", err.Error())
		os.Exit(1)
	}
	// Daily retention sweeps: expired sessions (IP and User-Agent) 30 days
	// after expiry, and waitlist requests (never approved: 90 days;
	// approved: until the account exists).
	// Raw telemetry: RIVOLT_SAMPLE_RETENTION_MONTHS (0 or unset keeps it
	// forever); a bad value stops startup rather than guessing.
	sampleRetentionMonths, err := samples.ParseRetentionMonths(os.Getenv("RIVOLT_SAMPLE_RETENTION_MONTHS"))
	if err != nil {
		logger.Error("sample retention", "err", err.Error())
		os.Exit(1)
	}
	// Telemetry archive (N19): on only when RIVOLT_ARCHIVE_ENV is set; then a
	// bad config or a missing KEK stops startup rather than skipping it. Read only on the roles that use it (archiveConfig).
	archiveCfg, archiveOn, err := archiveConfig(role, os.Getenv)
	archiveCfg.Lease = leaseCheck(leaseGuard, "s3")
	if err != nil {
		logger.Error("telemetry archive", "err", err.Error())
		os.Exit(1)
	}
	if pgPool != nil && !adminOnlyMode {
		jobs := []retention.Job{
			{Name: "admin_audit", Run: adminaudit.New(pgPool).Purge},
			{Name: "sessions", Run: func(ctx context.Context) (int64, error) {
				if sessionStore == nil {
					return 0, nil
				}
				return sessionStore.PurgeExpired(ctx, 30*24*time.Hour)
			}},
		}
		// Stripe webhook event ids (the replay guard): Stripe retries for about three days, so a month is kept.
		jobs = append(jobs, retention.Job{Name: "stripe_events", Run: func(ctx context.Context) (int64, error) { return stripebill.PurgeEvents(ctx, pgPool) }})
		// App Store notification ids (the replay guard): Apple retries for days, so a month is kept.
		jobs = append(jobs, retention.Job{Name: "apple_events", Run: func(ctx context.Context) (int64, error) { return applebill.PurgeEvents(ctx, pgPool) }})
		// Passkey ceremonies that were begun and never finished (a challenge lives five minutes).
		if passkeySvc != nil {
			jobs = append(jobs, retention.Job{Name: "webauthn_ceremonies", Run: func(ctx context.Context) (int64, error) {
				return passkeySvc.Store().PurgeCeremonies(ctx, time.Now())
			}})
		}
		// Apple notification replay guard (hashes only; the freshness window is an hour).
		jobs = append(jobs, retention.Job{Name: "apple_notification_seen", Run: appleid.New(pgPool, nil).PurgeSeen})
		// Apple link requests (hashes only; each lives ten minutes).
		jobs = append(jobs, retention.Job{Name: "apple_link_intents", Run: appleid.New(pgPool, nil).PurgeLinkIntents})
		// Expired iPhone-app sign-in attempts (minutes-long; kept a day).
		if appAuth != nil {
			jobs = append(jobs, retention.Job{Name: "app_auth_requests", Run: appAuth.Store.Purge})
		}
		// Backstop for the receipts opt-out: delete the receipts of any user
		// who is not opted in, in case a sync pass saved rows after they
		// opted out.
		jobs = append(jobs, retention.Job{Name: "rivian_receipts_not_opted_in", Run: receipts.NewStore(pgPool).PurgeNotOptedIn})
		// The send log of non-transactional messages (internal/engage): rows
		// past 400 days go, and claims stuck in 'sending' are reported.
		engageMaint := &engage.Engage{Store: engage.NewStore(pgPool)}
		jobs = append(jobs, retention.Job{Name: "engagement_sends", Run: func(ctx context.Context) (int64, error) {
			purged, stuck, err := engageMaint.Maintain(ctx)
			if err == nil {
				appMetrics.EngagementStuckSending.Set(float64(stuck))
			}
			return purged, err
		}})
		if signupRequestStore != nil {
			jobs = append(jobs, retention.Job{Name: "signup_requests", Run: signupRequestStore.PurgeStale})
		}
		// The telemetry archive runs before the sample jobs: thinning and
		// retention only touch months it has verified.
		if archiveOn {
			arch, err := archive.NewArchiver(pgPool, archiveCfg, sealer)
			if err != nil {
				logger.Error("telemetry archive", "err", err.Error())
				os.Exit(1)
			}
			logger.Info("telemetry archive on", "env", archiveCfg.Env, "endpoint", archiveCfg.Endpoint, "bucket", archiveCfg.Bucket)
			arch.Report = func(r archive.Report) {
				if r.Done {
					logger.Info("telemetry archive", "month", r.Month, "objects", r.Objects, "failed", r.Failed)
					return
				}
				if r.Err != nil {
					appMetrics.ArchiveObjectsTotal.WithLabelValues("failed").Inc()
					logger.Warn("telemetry archive: object failed", "month", r.Month, "vehicle_id", r.VehicleID.String(), "err", r.Err.Error())
					return
				}
				appMetrics.ArchiveObjectsTotal.WithLabelValues("verified").Inc()
				appMetrics.ArchiveBytesTotal.Add(float64(r.Bytes))
				logger.Info("telemetry archive: object verified", "month", r.Month, "vehicle_id", r.VehicleID.String(), "rows", r.Rows, "bytes", r.Bytes)
			}
			jobs = append(jobs, retention.Job{Name: "telemetry_archive", Run: arch.Run})
			// Queued deletions (account deletion, history reset) run hourly, so
			// objects are gone well within the 24-hour promise.
			del, err := archive.NewDeleter(pgPool, archiveCfg)
			if err != nil {
				logger.Error("telemetry archive deletions", "err", err.Error())
				os.Exit(1)
			}
			del.Report = func(r archive.DeleteReport) {
				appMetrics.ArchiveObjectsDeletedTotal.Add(float64(r.Objects))
				appMetrics.ArchiveDeletionsOverdue.Set(float64(r.Overdue))
				appMetrics.ArchiveDeletionsLastRun.SetToCurrentTime()
				if r.Requests > 0 || r.Failed > 0 || r.Overdue > 0 {
					logger.Info("telemetry archive deletions", "requests", r.Requests, "objects", r.Objects, "failed", r.Failed, "overdue", r.Overdue)
				}
			}
			// The stamp starts at this pod's boot only where the job runs: a role that doesn't run it exports 0, not a stale boot time.
			role.start("archive_deletions", func() {
				appMetrics.ArchiveDeletionsLastRun.SetToCurrentTime()
				archive.Every(ctx, time.Hour, "archive_deletions", logger, del.Run)
			})
		}
		// vehicle_state past the retention period: whole monthly partitions are
		// dropped ("deleted" counts partitions). Drives, charges and their totals
		// are other tables and stay.
		if sweep := samples.NewRetention(pgPool, sampleRetentionMonths); sweep != nil {
			logger.Info("sample retention on", "months", sampleRetentionMonths)
			sweep.Dropped = func(name string, estRows int64) {
				logger.Info("sample retention: dropped partition", "partition", name, "rows_est", estRows)
				appMetrics.SamplePartitionsDropped.Inc()
			}
			jobs = append(jobs, retention.Job{Name: "vehicle_state_partitions", Run: sweep.Run})
		}
		// One old vehicle_state month a day thinned ("deleted" counts months);
		// its full copy is kept detached for 7 days for undo.
		if thinner := samples.NewThinner(pgPool, sampleThinAfterDays); thinner != nil {
			thinner.DryRun = os.Getenv("RIVOLT_SAMPLE_THIN_DRY_RUN") == "1"
			logger.Info("sample thinning on", "after_days", sampleThinAfterDays, "dry_run", thinner.DryRun)
			thinner.Report = func(r samples.ThinReport) {
				logger.Info("sample thinning", "partition", r.Partition, "dry_run", r.DryRun,
					"rows_before", r.RowsBefore, "rows_after", r.RowsAfter, "bytes_before", r.BytesBefore, "bytes_after", r.BytesAfter)
			}
			thinner.OnRethin = func(partition string, uid, vid uuid.UUID, deleted int64) {
				logger.Info("sample thinning: restored month thinned again", "partition", partition,
					"user_id", uid.String(), "vehicle_id", vid.String(), "rows_deleted", deleted)
			}
			thinner.OnRepair = func(partition string, flagged int64) {
				appMetrics.ArchiveRepairsTotal.Add(float64(flagged))
				logger.Warn("sample thinning: rows the archive lacks; flagged for re-archiving", "partition", partition, "objects", flagged)
			}
			jobs = append(jobs, retention.Job{Name: "vehicle_state_thinning", Run: thinner.Run})
		}
		role.start("retention", func() { retention.Run(ctx, logger, jobs) })
	}
	// Transactional outbox (S19 8, slices 2-3): the sender claims intents and runs the handler for their kind; today no handler is registered, so it
	// claims nothing. The janitor purges sent, failed and never-consumed rows in limited batches under a singleton lock.
	if pgPool != nil && !adminOnlyMode {
		if outboxStore == nil {
			outboxStore = outbox.NewStore(pgPool, appMetrics.Registry())
		}
		outboxSender := outbox.NewSender(outboxStore, appMetrics.Registry())
		outboxSender.Held = leaseEnforcedHeld(leaseGuard)
		outboxJanitor := outbox.NewJanitor(pgPool, outboxStore, appMetrics.Registry())
		role.start("outbox_sender", func() { outboxSender.Run(ctx) })
		role.start("outbox_purge", func() { outboxJanitor.Run(ctx) })
	}
	// Background backfills (zero-impact deploys, G6b): data that moves after a schema change, in short batches on one pod at a time, resumable.
	// On by default, with an empty registry today. RIVOLT_BACKFILL=0 stops them all; one job is paused by its flags row backfill.<job>.paused
	// ({"paused": true}) without a deploy; progress is kept either way.
	if pgPool != nil && !adminOnlyMode && os.Getenv("RIVOLT_BACKFILL") != "0" { // pgPool is the system pool: never the RLS request pool
		bm := backfill.NewMetrics()
		for _, c := range bm.Collectors() {
			appMetrics.Registry().MustRegister(c)
		}
		role.start("backfill", func() { (&backfill.Runner{DB: pgPool, Jobs: backfillJobs, Log: logger, Metrics: bm}).Run(ctx) })
		logger.Info("backfills on", "jobs", len(backfillJobs))
	}

	// The plug-in reminder (internal/plugreminder): an opt-in push, once a day,
	// when the truck is parked at the saved home place, unplugged and below the
	// user's level. Every replica sweeps; the engage claim makes it once. Never
	// in admin-only or demo-only mode, and never for the demo account.
	if pgPool != nil && pushSvc != nil && !adminOnlyMode && !demo.OnlyEnabled() {
		reminder := &plugreminder.Job{
			Source: plugreminder.NewSource(pgPool, func(ctx context.Context, uid uuid.UUID) (float64, float64, bool, error) {
				h, err := settings.GetHomeLocation(ctx, settingsFactory.For(uid))
				return h.Latitude, h.Longitude, h.Set, err
			}, demo.UserID()),
			Engage: &engage.Engage{Store: engage.NewStore(pgPool), Observe: func(kind, outcome string) {
				appMetrics.EngagementSendsTotal.WithLabelValues(kind, outcome).Inc()
			}},
			Logger: logger,
			On: func(ctx context.Context, uid uuid.UUID) (bool, error) {
				store := pushFactory.For(uid)
				if store == nil {
					return false, nil
				}
				subs, err := store.List(ctx)
				for _, sub := range subs {
					if sub.OnPlugInReminder {
						return true, err
					}
				}
				return false, err
			},
			Deliver: func(ctx context.Context, uid uuid.UUID, soc, threshold int) error {
				_, err := pushSvc.DeliverPlugInReminder(ctx, pushFactory.For(uid), soc, threshold)
				return err
			},
		}
		role.start("plug_reminder", func() { reminder.Run(ctx) })
	}

	// The left-open alert (internal/leftopen): an opt-in push when a door, the frunk, the liftgate, the tailgate or
	// the tonneau stays open after the truck is parked and left. A timer reads the monitor's latest state (a truck that
	// sleeps with the frunk open sends no frames); nothing here calls Rivian. A pod that does not run a vehicle's
	// monitor sees no state for it. Never in admin-only or demo-only mode, and never for the demo account.
	if pgPool != nil && pushSvc != nil && monitorRegistry != nil && !adminOnlyMode && !demo.OnlyEnabled() {
		leftOpen := &leftopen.Job{
			Source: leftopen.NewSource(pgPool, func(uid uuid.UUID, rivianID string) (*rivian.State, time.Time) {
				m := monitorRegistry.For(uid)
				if m == nil {
					return nil, time.Time{}
				}
				return m.Latest(rivianID)
			}, demo.UserID()),
			Deliver: func(ctx context.Context, uid uuid.UUID, model string, kinds []string, minutes int) error {
				_, err := pushSvc.DeliverLeftOpen(ctx, pushFactory.For(uid), model, kinds, minutes)
				return err
			},
			// Single-owner: alert only while this pod holds the vehicle's group (Off with lead mode off).
			Fence:  liveFence.Fence,
			Logger: logger,
		}
		role.start("left_open", func() { leftOpen.Run(ctx) })
	}

	// The tire-low alert (internal/tirelow): an opt-in push when the truck itself reports a tire low, in P, for 30
	// minutes; the push stays off (RIVOLT_TIRE_LOW_PUSH, a dry run counting would-be pushes) until DA clears it. The same shape as the left-open job above: a timer reads the monitor's latest state, nothing here calls
	// Rivian, and it never runs in admin-only or demo-only mode or for the demo account.
	if pgPool != nil && pushSvc != nil && monitorRegistry != nil && !adminOnlyMode && !demo.OnlyEnabled() {
		tireLow := &tirelow.Job{
			Source: tirelow.NewSource(pgPool, func(uid uuid.UUID, rivianID string) (*rivian.State, time.Time) {
				m := monitorRegistry.For(uid)
				if m == nil {
					return nil, time.Time{}
				}
				return m.Latest(rivianID)
			}, demo.UserID()),
			Deliver: func(ctx context.Context, uid uuid.UUID, model string, low, puncture []string) error {
				_, err := pushSvc.DeliverTireLow(ctx, pushFactory.For(uid), model, low, puncture)
				return err
			},
			// Off until DA clears it after the 14-day dry run: until then the job counts what it would send and sends nothing.
			Live:      os.Getenv("RIVOLT_TIRE_LOW_PUSH") == "1",
			WouldSend: func(class string) { appMetrics.TireLowWouldSendTotal.WithLabelValues(class).Inc() },
			Logger:    logger,
		}
		for _, w := range rivian.TireLowWords() {
			appMetrics.TireLowWouldSendTotal.WithLabelValues(w).Add(0) // from boot at 0, so the first would-be push is an increase
		}
		role.start("tire_low", func() { tireLow.Run(ctx) })
	}

	// Signs the monthly statement email's one-click unsubscribe links.
	var statementSigner, weeklySigner *statement.Signer
	if len(cookieSecret) > 0 {
		weeklySigner = statement.NewScopedSigner(cookieSecret, "weekly")
		statementSigner = statement.NewSigner(cookieSecret)
		onboardSigner.Store(statementSigner)
	}
	// The backup download reads thinned months back from the telemetry
	// archive. A typed nil would make a non-nil interface, so set it only
	// when there is a reader.
	var archiveRows samples.ArchiveRows
	var archiveRestorer api.ArchiveRestorer
	if archiveOn && pgPool != nil {
		// Request pool: the backup reads the archive as the signed-in user, so row-level security backstops a query that drops its
		// user filter. A request that lost its user fails the backup (samples.ErrBackupUnavailable) rather than returning no archive.
		rd, err := archive.NewReader(requestDB, archiveCfg, sealer)
		if err != nil {
			logger.Error("telemetry archive reader", "err", err.Error())
			os.Exit(1)
		}
		rd.OnCorrupt = func(uid, vid uuid.UUID, month time.Time, err error) {
			appMetrics.ArchiveReadCorruptTotal.Inc()
			logger.Error("telemetry archive: object failed to read back", "user_id", uid.String(), "vehicle_id", vid.String(),
				"month", archive.MonthString(month), "err", err.Error())
		}
		archiveRows = rd
		rs, err := archive.NewRestorer(pgPool, archiveCfg, sealer)
		if err != nil {
			logger.Error("telemetry archive restorer", "err", err.Error())
			os.Exit(1)
		}
		archiveRestorer = rs
	}
	// What the identity provider remembers about a user (Hydra's remembered logins, Kratos' sessions): revoking sessions must forget it
	// too, or the browser signs straight back in. Shared by sign-out-others, sign-out, the password routes and support's secure-account.
	rememberedRevoker := &api.IdentityRevoker{
		Hydra: hydraClient, Kratos: kratosClient,
		Username: func(ctx context.Context, uid uuid.UUID) (string, error) { return db.RawUsernameByID(ctx, pgPool, uid) }, // system pool
	}
	var sessionRevoker interface {
		RevokeAll(ctx context.Context, userID uuid.UUID) (int64, error)
	}
	var adminSessionRevoker interface {
		RevokeOwned(ctx context.Context, userID, id uuid.UUID) (bool, error)
	}
	if sessionStore != nil {
		sessionRevoker = sessionStore // a nil *Store in the interface would not be nil
		adminSessionRevoker = sessionStore
	}
	var sessionsAPI *api.SessionsAPI
	if sessionStore != nil {
		sessionsAPI = &api.SessionsAPI{
			Store: sessionStore,
			Current: func(r *http.Request) (uuid.UUID, bool) {
				ref, ok := auth.SessionFromContext(r.Context())
				return ref.ID, ok
			},
			Remembered: rememberedRevoker,
			Observe:    api.NewForgetObserver(appMetrics),
		}
	}
	// Rivolt Pro's billing may not be switched on while any launch-readiness item is pending (internal/launch): selling Pro with half
	// of it missing sells a promise the server does not keep.
	if pending := launch.Gate(rivian.ParseBoolEnv(os.Getenv("RIVOLT_BILLING"))); len(pending) > 0 {
		logger.Error("RIVOLT_BILLING is on but the Pro launch-readiness list has pending items; refusing to start (see internal/launch)", "pending", strings.Join(pending, ","))
		os.Exit(1)
	}
	// Single-owner M3-6: linked users with no vehicle row have no group, so no lease and no owner. One pod (a Postgres advisory lock) looks them up
	// every 30 minutes and primes their rows.
	ownerDiscovery := os.Getenv("RIVOLT_OWNER_DISCOVERY") == "1" && ownerDiscoveryUsers != nil
	if pgPool != nil && accountRegistry != nil {
		job := &vehiclediscovery.Job{
			DB:      pgPool,
			Lookup:  discoveryLookup(accountRegistry, secretsStore),
			Backoff: vehiclediscovery.NewRedisBackoff(sharedRedis, redisKeyPrefix, api.FailLimiterKey(cookieSecret)),
		}
		if ownerDiscovery {
			// M4-2b: every pod looks up the vehicles of the linked users in the groups it owns (no advisory lock; the answers are kept in Postgres).
			job.OwnerMode(ownerDiscoveryUsers)
			ownerDiscoveryJob.Store(job)
		}
		startVehicleDiscovery(ctx, role, logger, appMetrics, job)
	}
	// RIVOLT_FIRST_SCREEN (first-screen design): GET /api/first-screen, Postgres reads only. Off (the default): no route. Goes on only after
	// the release that carries the receipts_sync receiver is on every pod.
	var firstScreen api.FirstScreenSource
	if os.Getenv("RIVOLT_FIRST_SCREEN") == "1" && pgPool != nil {
		firstScreen = firstscreen.New(pgPool)
		logger.Info("first screen: GET /api/first-screen is on")
	}
	appBuild := api.NewAppBuildCounter()
	appMetrics.Registry().MustRegister(appBuild.Collector())
	demoVisits := api.NewDemoVisitCounter()
	appMetrics.Registry().MustRegister(demoVisits.Collector())
	handler := api.New(api.Deps{
		AppBuild:              appBuild,
		DemoVisits:            demoVisits,
		FirstScreen:           firstScreen,
		HistoryImport:         os.Getenv("RIVOLT_HISTORY_IMPORT") == "1" && pgPool != nil,
		DesignKeys:            liveKeys.Keys,
		StateForward:          stateForward,
		OwnerDiscovery:        ownerDiscovery,
		SignInNudge:           signInNudgeFn,
		RefreshNudge:          refreshNudgeFn,
		ReceiptsSyncNow:       receiptsSyncNow,
		ReceiptsSignedIn:      receiptsSignedIn,
		GroupOfVehicle:        groupOfVehicle,
		ForwardReplayTest:     forwardReplayTestOn,
		AuditKey:              deriveKey(cookieSecret, "rivolt/audit/v1"),
		Sessions:              sessionsAPI,
		SampleRetentionMonths: sampleRetentionMonths,
		ArchiveRows:           archiveRows,
		ArchiveRestorer:       archiveRestorer,
		StatementSigner:       statementSigner,
		WeeklySigner:          weeklySigner,
		Rivian:                rivianClient,
		Accounts:              accountRegistry,
		PushService:           pushSvc,
		Drives:                reqStores.Drives,
		Charges:               reqStores.Charges,
		Samples:               reqStores.Samples,
		Settings:              reqStores.Settings,
		SystemSettings:        settingsFactory, // the sweeps started in api.New (statement and weekly emails) run with no user in context
		Push:                  reqStores.Push,
		Trips:                 reqStores.Trips,
		TripShare:             os.Getenv("RIVOLT_TRIP_SHARE") == "1",
		PackHealth:            reqStores.PackHealth, // request pool: per-vehicle samples reached through the vehicle's owner (the monitor's own store stays on the system pool)
		Monitors:              monitorRegistry,
		SettingsMgr:           settingsMgr,
		Auth:                  authSvc,
		AuthEnforced:          authEnforced,
		ImpersonationDisabled: impersonationDisabled,
		AdminDisabled:         adminDisabled,
		AdminURL:              os.Getenv("RIVOLT_ADMIN_URL"),
		AdminOnly:             adminOnlyMode,
		ReplaySim:             replaySim,
		SampleHistory:         sampleHistory,
		ProbesOnly:            !role.PublicRoutes,
		Ready:                 readyCheck,
		Site:                  readySite,
		PlanLegs:              newPlanLegs(sharedRedis, redisKeyPrefix, logger, appMetrics, replicaDivisor),
		Redis:                 sharedRedis,
		RedisPrefix:           redisKeyPrefix,
		RivianExpiryEmails:    rivianExpiryEmails,
		// The Pro plan (internal/entitlements). RIVOLT_BILLING is off by default: every account is Pro, nothing is read, nothing is sold
		// (self-hosted installs). Billing on reads the entitlements table, the demo account always being Pro.
		Entitlements:    entitlementsSvc,
		BillingIOS:      rivian.ParseBoolEnv(os.Getenv("RIVOLT_BILLING_IOS")),
		FailLimiterKey:  api.FailLimiterKey(cookieSecret),
		PurgeUserCaches: func(_ context.Context, uid uuid.UUID) { purgeUserCaches(uid) },
		AdminHealth: adminhealth.New(adminhealth.Config{
			DB: pgPool, Flags: flagsStore, Version: version,
			AlertmanagerURL: os.Getenv("RIVOLT_ALERTMANAGER_URL"),
			PrometheusURL:   os.Getenv("RIVOLT_PROMETHEUS_URL"),
			Namespace:       os.Getenv("RIVOLT_HEALTH_NAMESPACE"),
		}),
		Access:                accessVerifier,
		AdminDebugProbes:      adminDebugProbes,
		OIDC:                  oidcSvc,
		AppleNotifications:    appleNotifier,
		AppleLinkIntents:      appleLinkStore,
		AppleLinkAccounts:     appleLinkAccounts,
		StripeWebhook:         stripeWebhook,
		StripeBilling:         stripeBilling,
		StripeClosure:         stripeClosure,
		AppleIAPNotifications: appleNotifications,
		AppleIAPTransaction:   appleTransaction,
		AppAuth:               appAuth,
		IOSAppIDs:             iosAppIDs,
		WebFS:                 webFS,
		Version:               version,
		LeaseHeld:             leaseHeldFunc(leaseGuard),
		EdgeGuard:             edgeGuard,
		DB:                    requestDB,           // request handling (the request pool when RIVOLT_REQUEST_DATABASE_URL is set)
		SystemDB:              pgPool,              // login, admin and the other system paths (S2-3 moves them here one by one)
		LoginForgetter:        rememberedRevoker,   // plain sign-out also forgets Hydra's remembered login (shared computers)
		SessionRevoker:        sessionRevoker,      // support's "secure this account" revokes every session and app token
		AdminSessionRevoker:   adminSessionRevoker, // the admin user page revokes one session
		RememberedRevoker:     rememberedRevoker,
		RequestPoolOn:         requestDB != pgPool,
		Logger:                logger,
		Flags:                 flagsStore,
		AIBudget:              reqStores.AIBudget, // request pool: one (user_id, day) row per caller
		AITaste:               reqStores.AITaste,  // request pool: one (user_id, month) row per free account
		AITasteSpend:          aitaste.NewSpend(pgPool, aiTasteCeilingUSD(logger)),
		Secrets:               reqStores.Secrets, // request pool: the Rivian sign-in surface reads and writes the caller's own session
		SystemSecrets:         secretsStore,      // admin refresh of another user's Rivian session
		Metrics:               appMetrics,
		Users:                 userProvider,
		AppleRevocation:       appleRevocation,
		SignupRequests:        signupRequestStore,
		Email:                 mailer,
		BaseURL:               publicBaseURL,
		// Release notes for /changelog and /changelog.atom, from the public
		// GitHub Releases (fixed URL, cached). RIVOLT_CHANGELOG=false turns
		// them off; the admin deployment never serves them.
		Changelog:        changelogSource(adminOnlyMode),
		ValhallaProxy:    valhallaProxy,
		Valhalla:         maps.NewValhalla(os.Getenv("RIVOLT_VALHALLA_BASE_URL")), // the server calls it itself (overnight search); nil without the URL
		TilesProxy:       tilesProxy,
		DEMProxy:         demProxy,
		Radar:            radarHandler,
		DemoRadar:        demoRadarHandler,
		ChargersArchive:  chargersArchive,
		Photon:           photonClient,
		GeocodeOpenMeteo: rivian.ParseBoolEnv(os.Getenv("RIVOLT_GEOCODE_OPEN_METEO")),
		PlanElevation:    planElevation,
		PlanRadar:        planRadar,
		WeatherClient:    weatherClient,
		WeatherCache:     weather.NewMemCache(15*time.Minute, 1024),
		Hydra:            hydraClient,
		Kratos:           kratosClient,
		Passkeys:         passkeySvc,
		PasskeyStore:     passkeyStore,
		HydraRememberFor: hydraRememberFor,
	})

	// Wrap the chi router with otelhttp at the very outside. Span
	// is created here per request; the otelTraceRoute middleware
	// inside the chi chain renames it once the route pattern is
	// known. /api/health is excluded so the readiness/liveness
	// probes don't blow trace volume up — same reasoning as the
	// access-log skip.
	tracedHandler := otelhttp.NewHandler(handler, "http.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/api/health" && r.URL.Path != "/api/ready" && r.URL.Path != "/metrics"
		}),
	)

	srv := &http.Server{
		Addr:    *addr,
		Handler: tracedHandler,
		// ReadHeaderTimeout guards against slow-loris clients that
		// open a TCP connection and dribble headers indefinitely.
		ReadHeaderTimeout: 10 * time.Second,
		// ReadTimeout bounds the full request (headers + body). Most
		// endpoints have JSON bodies under 1 KB; the ElectraFi CSV
		// import is the outlier — multipart, capped at 1 GiB in the
		// handler, and big files happen at LAN speed, so 5 min is
		// generous without being abusable.
		ReadTimeout: 5 * time.Minute,
		// WriteTimeout bounds how long we hold a response open. AI
		// trip-analysis takes up to ~30 s; live WebSocket connections
		// use their own write deadlines internally. 5 min covers the
		// worst regular HTTP path with margin.
		WriteTimeout: 5 * time.Minute,
		// IdleTimeout closes idle keep-alive sockets so a misbehaving
		// client can't accumulate fds. Browsers reconnect cheaply.
		IdleTimeout: 90 * time.Second,
	}

	if metricsAddr != "" {
		mux := http.NewServeMux()
		mux.Handle("/metrics", appMetrics.Handler())
		msrv := &http.Server{Addr: metricsAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		role.start("metrics_server", func() {
			logger.Info("metrics listening", "addr", metricsAddr)
			if err := msrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("metrics server error", "err", err.Error())
			}
		})
		defer func() { _ = msrv.Close() }()
	}

	errCh := make(chan error, 1)
	role.start("http_server", func() {
		logger.Info("http listening", "addr", *addr)
		errCh <- srv.ListenAndServe()
	})
	logStarters(logger, role, &bootStarts) // every boot-time start site is behind us

	select {
	case <-sigCtx.Done():
		logger.Info("shutdown requested")
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "err", err.Error())
		}
	}

	// Hand the signals back, then treat a second one as "now": the first started a
	// graceful stop, and the NotifyContext above would otherwise swallow every
	// later SIGTERM until we return.
	stop()
	second := make(chan os.Signal, 1)
	signal.Notify(second, syscall.SIGINT, syscall.SIGTERM)
	role.start("second_signal", func() { exitOnSecondSignal(second, os.Exit, logger) })

	api.StartDrain() // /readyz fails from here (the preStop hook did it already when it ran)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), httpDrainTimeout)
	defer cancel()
	// The HTTP server stops listening and drains its in-flight requests (up to httpDrainTimeout, so a 30 s trip plan finishes) alongside
	// the lease release below, not after it: the vehicles are handed to a peer while we are still answering the requests already in hand.
	// ReleaseAll uses a short bounded context;
	// a Postgres blip just delays acquisition until the TTL.
	httpDone := make(chan error, 1)
	role.start("http_shutdown", func() { httpDone <- srv.Shutdown(shutdownCtx) })
	// Idle groups go first and a drive finishes where it is, for at most the cap (0: no wait, shutdown hands everything over at once).
	// The monitors keep recording through the wait; they stop (workCancel) once it ends, as they used to at SIGTERM.
	var dw drainWaiter // a nil *Coordinator in the interface would not be nil
	if leaseCoordinator != nil {
		dw = leaseCoordinator
	}
	drainThenStop(dw, workCancel)
	// Write the drives and charges the 10 s throttle left behind first, so the
	// peer that takes the vehicles over finds current rows.
	if monitorRegistry != nil {
		// One deadline for the whole drain flush: the per-vehicle hand-off flushes
		// that follow (Unsubscribe) share it instead of taking their own.
		deadline := time.Now().Add(drainFlushTimeout)
		rivian.BeginDrain(deadline)
		fctx, fcancel := context.WithDeadline(context.Background(), deadline)
		if n := monitorRegistry.FlushPending(fctx); n > 0 {
			logger.Info("flushed in-progress sessions at shutdown", "sessions", n)
		}
		fcancel()
	}
	if leaseCoordinator != nil {
		lctx, lcancel := context.WithTimeout(context.Background(), leaseReleaseTimeout)
		leaseCoordinator.Shutdown(lctx)
		lcancel()
	}
	if err := <-httpDone; err != nil {
		logger.Warn("shutdown error", "err", err.Error())
	}
	// Let the detached work (re-auth email, close hooks, vehicle-info writes) finish
	// before the database goes away. Bounded: 6 s leases + 10 s HTTP + 8 s here fits
	// the 45 s grace period.
	if !bg.Default.Wait(bgShutdownWait) {
		logger.Warn("background work still running at shutdown; closing anyway", "waited", bgShutdownWait.String())
	}
	if pgPool != nil {
		_ = pgPool.Close()
	}
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// parseLogLevel turns RIVOLT_LOG_LEVEL into a slog.Level. Defaults to
// Info on empty or unrecognised input — we'd rather log too much on a
// typo than silently log nothing.
func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// decodeHexSecret parses RIVOLT_COOKIE_SECRET. We require hex-
// encoding (rather than accepting a raw string) so operators can
// paste the output of `openssl rand -hex 32` without worrying about
// shell quoting of special characters, and so the length check in
// auth.New — which wants ≥32 bytes of entropy — is meaningful
// (a 32-char ASCII password decodes to 32 bytes of high-entropy
// key material; a 32-char hex string is only 16 bytes).
func decodeHexSecret(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("expected hex (e.g. openssl rand -hex 32): %w", err)
	}
	return b, nil
}

// postgresDSN returns the Postgres connection string, either from
// DATABASE_URL (takes precedence, for advanced DSN knobs) or
// assembled from discrete DB_HOST/DB_PORT/DB_USER/DB_PASSWORD/
// DB_NAME/DB_SSLMODE so compose files don't have to embed the
// password twice. Returns "" when neither form is configured.
func postgresDSN() string {
	if dsn := strings.TrimSpace(os.Getenv("DATABASE_URL")); dsn != "" {
		return dsn
	}
	host := strings.TrimSpace(os.Getenv("DB_HOST"))
	user := strings.TrimSpace(os.Getenv("DB_USER"))
	pass := os.Getenv("DB_PASSWORD")
	name := strings.TrimSpace(os.Getenv("DB_NAME"))
	if host == "" || user == "" || name == "" {
		return ""
	}
	port := strings.TrimSpace(os.Getenv("DB_PORT"))
	if port == "" {
		port = "5432"
	}
	sslmode := strings.TrimSpace(os.Getenv("DB_SSLMODE"))
	if sslmode == "" {
		sslmode = "disable"
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, pass),
		Host:     host + ":" + port,
		Path:     "/" + name,
		RawQuery: "sslmode=" + url.QueryEscape(sslmode),
	}
	return u.String()
}

// loadOrCreateCookieSecret returns the 32-byte cookie-signing key
// stored at path, creating it on first call. The file is written
// 0o600 so only the rivolt user can read it; anyone with access to
// this file can forge session cookies (but they already have the
// whole database they'd be forging cookies to reach, so the blast
// radius is the same either way).
//
// Short files are rejected rather than silently padded — if the
// file got truncated by a botched copy we want to fail loud, not
// quietly downgrade security.
func loadOrCreateCookieSecret(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		if len(b) < 32 {
			return nil, fmt.Errorf("%s is %d bytes, expected ≥32; delete it to regenerate", path, len(b))
		}
		return b, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("generate secret: %w", err)
	}
	// WriteFile truncates+creates atomically enough for our use —
	// the only caller is single-threaded boot. If two replicas race
	// on a shared volume they'll each generate a secret and the
	// loser's gets overwritten; sessions issued between the two
	// boots stay valid under whichever key ultimately wins. A
	// proper HA story would use a config map / secret backend.
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		return nil, fmt.Errorf("persist secret: %w", err)
	}
	return buf, nil
}

// buildSealer resolves the envelope-encryption KEK source from the
// environment. In production the operator sets RIVOLT_KEK to
// "<kekID>:<base64-32-bytes>" and optionally RIVOLT_KEK_ROTATION as
// a comma-separated list of retained old keys in the same format.
//
// The no-op path (RIVOLT_ALLOW_NOOP_SEALER=1) is a developer
// convenience only — it stores "ciphertext" that is plaintext with a
// magic header. Gated behind a deliberately long env var so it
// never accidentally ships; also logged at WARN so a mis-configured
// production instance is obvious in the very first log line.
func buildSealer(logger *slog.Logger) (rivoltcrypto.Sealer, error) {
	if os.Getenv("RIVOLT_ALLOW_NOOP_SEALER") == "1" {
		logger.Warn("RIVOLT_ALLOW_NOOP_SEALER=1 — secrets will NOT be encrypted at rest. Dev only.")
		return rivoltcrypto.NoopSealer{}, nil
	}
	// RIVOLT_KEK_ROTATION holds the retired KEKs' VALUES ("<id>:<base64>",
	// comma-separated), not names of other variables; a malformed entry refuses
	// to boot rather than leave rows sealed under that key unreadable.
	var retired []string
	for _, v := range strings.Split(os.Getenv("RIVOLT_KEK_ROTATION"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			retired = append(retired, v)
		}
	}
	sealer, err := rivoltcrypto.NewEnvSealerWithRotation(os.Getenv("RIVOLT_KEK"), retired)
	if err != nil {
		return nil, err
	}
	primary, kept := sealer.KEKIDs()
	logger.Info("KEKs loaded", "primary", primary, "retired", kept)
	return sealer, nil
}

// sendReauthEmail notifies a user that their stored Rivian session was
// rejected and recording has stopped. Fired exactly once per episode
// from the reauth sink's rising edge (the DB transition gate dedupes
// across replicas). Best-effort: a missing email/mailer or a Resend
// blip is logged, never retried — the in-app banner and admin badge
// remain the durable signals.
func sendReauthEmail(ctx context.Context, mailer *email.Client, pool *sql.DB, logger *slog.Logger, uid uuid.UUID, reason, baseURL string) {
	if mailer == nil || pool == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	to, err := db.LookupUserEmail(ctx, pool, uid)
	if err != nil {
		logger.Warn("reauth email: lookup email", "user_id", uid.String(), "err", err.Error())
		return
	}
	if to == "" {
		return
	}
	link := strings.TrimRight(baseURL, "/") + "/settings#rivian"
	if baseURL == "" {
		link = "your Rivolt settings"
	}
	body := "Rivolt lost access to your Rivian account, so your drives and\n" +
		"charging sessions have stopped recording.\n\n" +
		"This usually means Rivian expired the stored session. To fix it,\n" +
		"sign in to Rivian again here:\n\n" +
		"  " + link + "\n\n" +
		"Your historical data is safe — reconnecting resumes recording from\n" +
		"where it left off.\n"
	if err := mailer.Send(ctx, email.Message{
		To:      to,
		Subject: "Action needed: reconnect your Rivian account to Rivolt",
		Text:    body,
	}); err != nil {
		logger.Warn("reauth email: send", "user_id", uid.String(), "err", err.Error())
		return
	}
	logger.Info("reauth email sent", "user_id", uid.String(), "reason", reason)
}

// breakerMetrics adapts rivian.BreakerObserver onto the Prometheus
// gauge + counter on appMetrics. Kept in main.go (not the metrics
// package) so the metrics package stays import-free of rivian; the
// dependency direction is rivian → main → metrics, never the other
// way.
// sleepMetrics adapts rivian.SleepObserver onto appMetrics, for the
// same dependency-direction reason as breakerMetrics below.
type sleepMetrics struct{ m *metrics.Metrics }

func (s *sleepMetrics) OnSleepEnded(_ string, _ time.Duration, failed bool) {
	if s == nil || s.m == nil {
		return
	}
	outcome := "lasted"
	if failed {
		outcome = "failed"
	}
	s.m.VehicleSleepsTotal.WithLabelValues(outcome).Inc()
}

// OnChargeEnergyFloor implements rivian.ChargeEnergyObserver.
func (s *sleepMetrics) OnChargeEnergyFloor() {
	if s == nil || s.m == nil {
		return
	}
	s.m.ChargeEnergyFloorTotal.Inc()
}

// OnDriveLocationUnavailable implements rivian.DriveLocationObserver.
func (s *sleepMetrics) OnDriveLocationUnavailable() {
	if s == nil || s.m == nil {
		return
	}
	s.m.DrivesLocationUnavailableTotal.Inc()
}

// OnOTAStatus implements rivian.OTAObserver. class is from a fixed list or "other" (bounded cardinality).
func (s *sleepMetrics) OnOTAStatus(class string) {
	if s == nil || s.m == nil {
		return
	}
	s.m.OTAStatusFramesTotal.WithLabelValues(class).Inc()
}

// OnTireStatus implements rivian.TireObserver. class is one of low, not_low, other, missing (bounded cardinality).
func (s *sleepMetrics) OnTireStatus(class string) {
	if s == nil || s.m == nil {
		return
	}
	s.m.TireStatusTotal.WithLabelValues(class).Inc()
}

// OnParallaxReplayIgnored implements rivian.ParallaxReplayObserver.
// topic is one of a few fixed Parallax RVM names (bounded cardinality).
func (s *sleepMetrics) OnParallaxReplayIgnored(topic string) {
	if s == nil || s.m == nil {
		return
	}
	s.m.ParallaxReplaysIgnoredTotal.WithLabelValues(topic).Inc()
}

// OnParallaxProbePending implements rivian.ParallaxProbeObserver.
func (s *sleepMetrics) OnParallaxProbePending(delta int) {
	if s == nil || s.m == nil {
		return
	}
	s.m.ParallaxProbePending.Add(float64(delta))
}

// OnAccessRefused implements rivian.AccessRefusedObserver.
func (s *sleepMetrics) OnAccessRefused(delta int) {
	if s == nil || s.m == nil {
		return
	}
	s.m.AccessRefused.Add(float64(delta))
}

// OnNavFrame implements rivian.NavObserver. topic is the RVM name; the label
// is its last segment, one of two fixed values. Size and count only.
func (s *sleepMetrics) OnNavFrame(topic string, payloadBytes int) {
	if s == nil || s.m == nil {
		return
	}
	label := "trip_progress"
	if strings.HasSuffix(topic, "trip_info") {
		label = "trip_info"
	}
	s.m.NavFramesTotal.WithLabelValues(label).Inc()
	s.m.NavFrameBytesTotal.WithLabelValues(label).Add(float64(payloadBytes))
}

// OnNavDecode implements rivian.NavObserver. topic and result come from fixed sets.
func (s *sleepMetrics) OnNavDecode(topic, result string) {
	if s == nil || s.m == nil {
		return
	}
	s.m.NavDecodeTotal.WithLabelValues(topic, result).Inc()
}

// OnNavRange implements rivian.NavRangeObserver. topic and field come from fixed sets.
func (s *sleepMetrics) OnNavRange(topic, field string) {
	if s == nil || s.m == nil {
		return
	}
	s.m.NavRangeTotal.WithLabelValues(topic, field).Inc()
}

// OnNavCleared implements rivian.NavObserver.
func (s *sleepMetrics) OnNavCleared(reason string) {
	if s == nil || s.m == nil {
		return
	}
	s.m.NavClearedTotal.WithLabelValues(reason).Inc()
}

// OnNavRejected implements rivian.NavObserver: the server refused the navigation topics and they were latched off.
func (s *sleepMetrics) OnNavRejected() {
	if s == nil || s.m == nil {
		return
	}
	s.m.NavRejectedTotal.Inc()
}

// rivianResultMetrics counts each Rivian call's outcome by operation and
// class (rivolt_rivian_results_total); same dependency direction as
// breakerMetrics.
type rivianResultMetrics struct{ m *metrics.Metrics }

func (r *rivianResultMetrics) OnResult(op, class string) {
	if r == nil || r.m == nil {
		return
	}
	r.m.RivianResultsTotal.WithLabelValues(op, class).Inc()
}

// OnDuration is rivian.DurationObserver: rivolt_rivian_request_seconds{op}. An operation outside the fixed set is "other", so the label set stays closed.
func (r *rivianResultMetrics) OnDuration(op string, d time.Duration) {
	if r == nil || r.m == nil {
		return
	}
	r.m.RivianRequestSeconds.WithLabelValues(rivian.PermitOp(op)).Observe(d.Seconds())
}

type breakerMetrics struct{ m *metrics.Metrics }

func (b *breakerMetrics) OnStateChange(_, to rivian.BreakerState) {
	if b == nil || b.m == nil {
		return
	}
	switch to {
	case rivian.BreakerClosed:
		b.m.RivianBreakerState.Set(0)
	case rivian.BreakerHalfOpen:
		b.m.RivianBreakerState.Set(1)
	case rivian.BreakerOpen:
		b.m.RivianBreakerState.Set(2)
	}
}

func (b *breakerMetrics) OnTrip(reason string) {
	if b == nil || b.m == nil {
		return
	}
	b.m.RivianBreakerTrips.WithLabelValues(reason).Inc()
}

// rateLimitMetrics wraps a *ratelimit.Limiter so we can observe
// every rejection without coupling the limiter package to
// internal/metrics. Kept here for the same dependency-direction
// reason as breakerMetrics.
type rateLimitMetrics struct {
	l interface {
		Allow(ctx context.Context, class ratelimit.Class) (bool, time.Duration)
	}
	m *metrics.Metrics
}

func (r *rateLimitMetrics) Allow(ctx context.Context, class string) (bool, time.Duration) {
	ok, retry := r.l.Allow(ctx, ratelimit.Class(class))
	if !ok && r.m != nil {
		r.m.RivianRateLimitBlocked.WithLabelValues(class).Inc()
	}
	return ok, retry
}

// emailMetricsAdapter forwards email.Client send outcomes into the
// appMetrics counter. Same dependency-inversion shape as the other
// adapters above: internal/email defines the Counter interface so it
// stays import-free; main owns the actual metric.
type emailMetricsAdapter struct{ m *metrics.Metrics }

// mailConfigFromEnv builds the provider-selecting email.Config shared by
// the server and the announce / launch-notice CLIs. RIVOLT_MAIL_PROVIDER
// chooses the backend (resend, the default, or cloudflare); the server
// adds Counter and OperatorNoticeTo after this.
func mailConfigFromEnv() email.Config {
	provider := strings.ToLower(strings.TrimSpace(os.Getenv("RIVOLT_MAIL_PROVIDER")))
	if provider == "" {
		provider = email.ProviderResend
	}
	return email.Config{
		Provider:    provider,
		APIKey:      os.Getenv("RIVOLT_RESEND_API_KEY"),
		CFAccountID: os.Getenv("RIVOLT_CF_EMAIL_ACCOUNT_ID"),
		CFAPIToken:  os.Getenv("RIVOLT_CF_EMAIL_API_TOKEN"),
		From:        os.Getenv("RIVOLT_EMAIL_FROM"),
	}
}

func (a emailMetricsAdapter) IncEmailSend(provider, status string) {
	if a.m == nil {
		return
	}
	a.m.EmailSendTotal.WithLabelValues(provider, status).Inc()
}

// parseReplayBound reads an optional RIVOLT_REPLAY_FROM/_TO value:
// RFC 3339 or a bare YYYY-MM-DD (UTC midnight). Empty means unbounded.
func parseReplayBound(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02", v)
}

// changelogSource is the release-notes source, or nil when they are off.
func changelogSource(adminOnly bool) *changelog.Source {
	if adminOnly || strings.EqualFold(strings.TrimSpace(os.Getenv("RIVOLT_CHANGELOG")), "false") {
		return nil
	}
	return changelog.New("")
}

// hostOnly strips the port from an "ip:port" address (the sessions store
// records the bare IP).
func hostOnly(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// deriveKey is a key for one purpose, derived from the server's secret (HMAC-SHA256 of the purpose label); nil when the
// secret is empty.
func deriveKey(secret []byte, purpose string) []byte {
	if len(secret) == 0 {
		return nil
	}
	m := hmac.New(sha256.New, secret)
	_, _ = m.Write([]byte(purpose))
	return m.Sum(nil)
}

// appleLinks adapts appleid.Store to oidc.AppleLinks (the oidc package doesn't import the store).
type appleLinks struct{ *appleid.Store }

func (a appleLinks) Link(ctx context.Context, uid uuid.UUID, sub, refreshToken string) error {
	err := a.Store.Link(ctx, uid, sub, refreshToken)
	if errors.Is(err, appleid.ErrSubInUse) {
		return oidc.ErrAppleLinkConflict
	}
	return err
}

// appleLinkIntents adapts appleid.Store to oidc.AppleLinkIntents.
type appleLinkIntents struct{ *appleid.Store }

func (a appleLinkIntents) Create(ctx context.Context, uid uuid.UUID, stateHash, sessionHash []byte, now time.Time) error {
	return a.Store.CreateLinkIntent(ctx, uid, stateHash, sessionHash, now)
}

func (a appleLinkIntents) Consume(ctx context.Context, stateHash []byte, now time.Time) (oidc.AppleLinkIntent, bool, error) {
	in, ok, err := a.Store.ConsumeLinkIntent(ctx, stateHash, now)
	return oidc.AppleLinkIntent{UserID: in.UserID, SessionHash: in.SessionHash}, ok, err
}

// newPlanLegs builds the planner cache and quota. Without Redis (or while it is down) the
// quota is counted in the process, and each such check is counted.
func newPlanLegs(rdb *redis.Client, prefix string, logger *slog.Logger, m *metrics.Metrics, divisor float64) *planleg.Cache {
	c := planleg.New(rdb, prefix, logger)
	c.FallbackDivisor = divisor
	if m != nil {
		c.OnFallback = m.PlanQuotaFallbackTotal.Inc
	}
	return c
}

// replicaDivisorFromEnv reads RIVOLT_REPLICA_DIVISOR (1 to 100); anything else is 3, the number
// of pods we run with a surge pod.
func replicaDivisorFromEnv(getenv func(string) string) float64 {
	if n, err := strconv.Atoi(strings.TrimSpace(getenv("RIVOLT_REPLICA_DIVISOR"))); err == nil && n >= 1 && n <= 100 {
		return float64(n)
	}
	return 3
}

// r2ArrivalSource is the R2 arrival-month job's database side.
type r2ArrivalSource struct{ db *sql.DB }

func (s r2ArrivalSource) Due(ctx context.Context, from, to time.Time) ([]db.R2ArrivalDue, error) {
	return db.ListR2ArrivalDue(ctx, s.db, from, to)
}

func (s r2ArrivalSource) Clear(ctx context.Context, uid uuid.UUID, month time.Time) error {
	return db.ClearR2ArrivalMonthFor(ctx, s.db, uid, month)
}

func (s r2ArrivalSource) ClearEnded(ctx context.Context, now time.Time) (int64, error) {
	return db.ClearEndedR2ArrivalMonths(ctx, s.db, now)
}

func (s r2ArrivalSource) StillWanted(ctx context.Context, uid uuid.UUID, month time.Time) (bool, error) {
	return db.R2ArrivalStillWanted(ctx, s.db, uid, month)
}

// aiTasteCeilingUSD is the install-wide daily ceiling on what free accounts' AI taste may cost the operator
// (RIVOLT_AI_TASTE_DAILY_USD, default 5), on top of the Console spend limit. A value that is not a number above zero keeps the
// default; set it low to shut the taste off.
func aiTasteCeilingUSD(logger *slog.Logger) float64 {
	v := os.Getenv("RIVOLT_AI_TASTE_DAILY_USD")
	if v == "" {
		return aitaste.DefaultDailyCeilingUSD
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		logger.Warn("RIVOLT_AI_TASTE_DAILY_USD is not a positive number; using the default", "default", aitaste.DefaultDailyCeilingUSD)
		return aitaste.DefaultDailyCeilingUSD
	}
	return f
}
