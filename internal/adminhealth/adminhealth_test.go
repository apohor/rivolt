package adminhealth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func promBody(rows ...string) string {
	return `{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(rows, ",") + `]}}`
}

func row(labels, v string) string {
	return `{"metric":{` + labels + `},"value":[1792349302.6,"` + v + `"]}`
}

// backupTS is what the fake Prometheus reports as the newest backup's timestamp
// from the CNPG collector; pluginTS from the barman-cloud plugin ("" = no series).
var backupTS, pluginTS atomic.Value

// nowDown names the one "now" (15m) Rivian query that fails: "results", "ratelimit" or "breaker" ("" none).
var nowDown atomic.Value

func TestSummary(t *testing.T) {
	var (
		qmu     sync.Mutex
		queries []string
	)
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		qmu.Lock()
		queries = append(queries, q)
		qmu.Unlock()
		down, _ := nowDown.Load().(string)
		fail := func(which string) bool {
			if down == which {
				http.Error(w, "boom", 503)
				return true
			}
			return false
		}
		// Every query must be held to this release's namespace: one Prometheus scrapes prod, preview, demo and the
		// admin sites. An unscoped one, or one scoped to the default "rivolt", gets an error, so its section would
		// read unavailable. The namespace is not the default so a hardcoded "rivolt" cannot pass.
		const sel = `{namespace="rivolt-preview"}`
		switch {
		case !strings.Contains(q, `namespace="rivolt-preview"`):
			http.Error(w, "query not scoped to the namespace", 500)
		case strings.Contains(q, "rivolt_rivian_results_total"+sel+"[15m]"):
			if !fail("results") {
				_, _ = w.Write([]byte(promBody(row(`"class":"success"`, "3"), row(`"class":"outage"`, "9"))))
			}
		case strings.Contains(q, "rivolt_rivian_ratelimit_blocked_total"+sel+"[15m]"):
			if !fail("ratelimit") {
				_, _ = w.Write([]byte(promBody(row(`"class":"poll"`, "2"))))
			}
		case strings.Contains(q, "max by (pod) (rivolt_rivian_breaker_state"+sel+") > 0"):
			if !fail("breaker") {
				_, _ = w.Write([]byte(promBody(row(`"pod":"rivolt-api-b"`, "1"), row(`"pod":"rivolt-api-c"`, "2"), row(`"pod":"rivolt-api-a"`, "2"))))
			}
		case strings.Contains(q, "rivolt_rivian_results_total"+sel+"[24h]"):
			_, _ = w.Write([]byte(promBody(row(`"class":"success"`, "90"), row(`"class":"outage"`, "6"), row(`"class":"rate_limited"`, "4"))))
		case strings.Contains(q, "max(rivolt_rivian_breaker_state"+sel+")"):
			_, _ = w.Write([]byte(promBody(row("", "2"))))
		case strings.Contains(q, "rivolt_rivian_breaker_trips_total"+sel+"[24h]"):
			_, _ = w.Write([]byte(promBody(row(`"reason":"outage"`, "3"))))
		case strings.Contains(q, "rivolt_rivian_ratelimit_blocked_total"+sel+"[24h]"):
			_, _ = w.Write([]byte(promBody(row(`"class":"poll"`, "7"))))
		case strings.Contains(q, "kubelet_volume_stats"):
			_, _ = w.Write([]byte(promBody(row("", "61.5"))))
		case strings.Contains(q, "cnpg_collector_last_available_backup_timestamp"):
			_, _ = w.Write([]byte(promBody(row("", backupTS.Load().(string)))))
		case strings.Contains(q, "barman_cloud_cloudnative_pg_io_last_available_backup_timestamp"):
			if v, _ := pluginTS.Load().(string); v != "" {
				_, _ = w.Write([]byte(promBody(row("", v))))
			} else {
				_, _ = w.Write([]byte(promBody()))
			}
		default:
			http.Error(w, "unexpected", 500)
		}
	}))
	defer prom.Close()
	am := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/alerts" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[
		 {"labels":{"alertname":"Watchdog","severity":"none"},"startsAt":"2026-10-01T00:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"RivoltPgDiskFilling","severity":"warning","secret":"x"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"RivoltDown","severity":"critical"},"startsAt":"2026-10-18T11:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"Suppressed","severity":"critical"},"startsAt":"2026-10-18T11:00:00Z","status":{"state":"suppressed"}}]`))
	}))
	defer am.Close()

	s := New(Config{Version: "v1.2.3", AlertmanagerURL: am.URL + "/", PrometheusURL: prom.URL, Namespace: "rivolt-preview"})
	now := time.Date(2026, 10, 18, 20, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	backupTS.Store(strconv.FormatInt(now.Add(-58592*time.Second).Unix(), 10))
	sum := s.Summary(t.Context())
	qmu.Lock()
	firstQueries := append([]string(nil), queries...)
	qmu.Unlock()

	if sum.Version != "v1.2.3" {
		t.Errorf("version = %q", sum.Version)
	}
	// Alerts: Watchdog and non-active dropped, critical first, names/severity/since only.
	if sum.Alerts.Status != OK || len(sum.Alerts.Items) != 2 || sum.Alerts.Items[0].Name != "RivoltDown" || sum.Alerts.Items[1].Name != "RivoltPgDiskFilling" {
		t.Errorf("alerts = %+v", sum.Alerts)
	}
	raw, _ := json.Marshal(sum.Alerts)
	if strings.Contains(string(raw), "secret") {
		t.Errorf("alert labels leaked: %s", raw)
	}
	r := sum.Rivian
	if r.Status != OK || r.Results["success"] != 90 || r.ErrorRate == nil || *r.ErrorRate < 0.0999 || *r.ErrorRate > 0.1001 ||
		r.BreakerState == nil || *r.BreakerState != 2 || r.BreakerTrips["outage"] != 3 || r.RateLimited["poll"] != 7 {
		t.Errorf("rivian = %+v", r)
	}
	// The last 15 minutes: their own counts (an outage the 24 h totals dilute), and the pods whose breaker is not
	// closed, open ones first, then by name.
	if n := r.Now; n == nil || n.Window != "15m" || n.Results["outage"] != 9 || n.ErrorRate == nil || *n.ErrorRate != 0.75 || n.RateLimited["poll"] != 2 ||
		len(n.Breakers) != 3 || n.Breakers[0] != (PodBreaker{"rivolt-api-a", 2}) || n.Breakers[1] != (PodBreaker{"rivolt-api-c", 2}) || n.Breakers[2] != (PodBreaker{"rivolt-api-b", 1}) {
		t.Errorf("rivian now = %+v", r.Now)
	}
	// Any failed "now" query leaves the whole part out (never a partial now that reads healthy, such as no breaker
	// open because the breaker query failed); the 24 h part still shows.
	for _, which := range []string{"results", "ratelimit", "breaker"} {
		nowDown.Store(which)
		s.cached = nil
		if r := s.Summary(t.Context()).Rivian; r.Status != OK || r.Now != nil || r.Results["success"] != 90 || r.BreakerState == nil {
			t.Errorf("now %s query down: rivian = %+v", which, r)
		}
	}
	nowDown.Store("")
	// A panic in the 15 min part, which runs in its own goroutine outside compute's per-section recover, leaves
	// that part out and the rest of the Rivian section (and the page) as it was.
	s.nowPart = func(context.Context) *RivianNow { panic("boom") }
	s.cached = nil
	if r := s.Summary(t.Context()).Rivian; r.Status != OK || r.Now != nil || r.Results["success"] != 90 {
		t.Errorf("now part panicked: rivian = %+v", r)
	}
	s.nowPart = s.rivianNow
	if sum.Disk.Status != OK || sum.Disk.UsedPct == nil || *sum.Disk.UsedPct != 61.5 {
		t.Errorf("disk = %+v", sum.Disk)
	}
	if sum.Backup.Status != OK || sum.Backup.AgeSeconds == nil || *sum.Backup.AgeSeconds != 58592 {
		t.Errorf("backup = %+v", sum.Backup)
	}
	// A cluster that never took a backup reports a zero timestamp: that is
	// "no backup recorded", never an age since 1970.
	backupTS.Store("0")
	s.cached = nil
	if b := s.Summary(t.Context()).Backup; b.Status != Unavailable || b.AgeSeconds != nil || b.Reason != "no backup recorded" {
		t.Errorf("zero backup timestamp = %+v, want unavailable, \"no backup recorded\", no age", b)
	}
	backupTS.Store(strconv.FormatInt(now.Add(time.Hour).Unix(), 10)) // a future timestamp: clock skew, age 0
	s.cached = nil
	if b := s.Summary(t.Context()).Backup; b.Status != OK || b.AgeSeconds == nil || *b.AgeSeconds != 0 {
		t.Errorf("future backup timestamp = %+v, want ok with age 0", b)
	}
	// Moved to the barman-cloud plugin: the collector's series is stuck days
	// back and the plugin's is fresh. The newer one counts.
	backupTS.Store(strconv.FormatInt(now.Add(-8*24*time.Hour).Unix(), 10))
	pluginTS.Store(strconv.FormatInt(now.Add(-2*time.Hour).Unix(), 10))
	s.cached = nil
	if b := s.Summary(t.Context()).Backup; b.Status != OK || b.AgeSeconds == nil || *b.AgeSeconds != 7200 {
		t.Errorf("plugin backup newer = %+v, want ok with age 7200", b)
	}
	// Only the plugin reports (the collector series gone): still read.
	backupTS.Store("0")
	s.cached = nil
	if b := s.Summary(t.Context()).Backup; b.Status != OK || b.AgeSeconds == nil || *b.AgeSeconds != 7200 {
		t.Errorf("plugin only = %+v, want ok with age 7200", b)
	}
	pluginTS.Store("")
	// Without a database and flags store those sections are unavailable, not errors.
	if sum.Vehicles.Status != Unavailable || sum.KillSwitch.Status != Unavailable {
		t.Errorf("vehicles %+v, kill switch %+v want unavailable", sum.Vehicles, sum.KillSwitch)
	}
	// The queries are scoped to the configured namespace.
	var scoped int
	for _, q := range firstQueries {
		if strings.Contains(q, `namespace="rivolt-preview"`) {
			scoped++
		}
	}
	if scoped != 10 {
		t.Errorf("namespace-scoped queries = %d, want 10 (4 Rivian 24 h, 3 Rivian 15 min, disk, backup from the collector and the plugin)", scoped)
	}
}

func TestSourcesDownDegradeNeverFail(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 503) }))
	garbage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer down.Close()
	defer garbage.Close()
	for name, s := range map[string]*Service{
		"not configured": New(Config{}),
		"503":            New(Config{AlertmanagerURL: down.URL, PrometheusURL: down.URL}),
		"garbage":        New(Config{AlertmanagerURL: garbage.URL, PrometheusURL: garbage.URL}),
		"refused":        New(Config{AlertmanagerURL: "http://127.0.0.1:1", PrometheusURL: "http://127.0.0.1:1"}),
		"nil service":    nil,
	} {
		sum := s.Summary(t.Context())
		for sec, st := range map[string]string{"alerts": sum.Alerts.Status, "rivian": sum.Rivian.Status, "disk": sum.Disk.Status, "backup": sum.Backup.Status} {
			if st != Unavailable {
				t.Errorf("%s: %s = %q, want unavailable", name, sec, st)
			}
		}
		if sum.Alerts.Items == nil && s != nil {
			t.Errorf("%s: alerts.items is null, want []", name)
		}
	}
}

func TestSlowSourceIsBoundedAndCached(t *testing.T) {
	var hits atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-time.After(10 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	s := New(Config{PrometheusURL: slow.URL})
	start := time.Now()
	sum := s.Summary(t.Context())
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("a hung Prometheus held the summary for %v, want about the 3 s section timeout", d)
	}
	if sum.Rivian.Status != Unavailable {
		t.Errorf("rivian = %+v", sum.Rivian)
	}
	n := hits.Load()
	_ = s.Summary(t.Context()) // inside the cache window: no new upstream calls
	if hits.Load() != n {
		t.Errorf("second summary re-queried the source (%d -> %d), want cached", n, hits.Load())
	}
}

// TestBackupReadsTheNewerOfTwoMetrics drives backup() against a fake
// Prometheus whose answer per metric is set by the case: a timestamp offset,
// a zero timestamp, no series, or a 500.
func TestBackupReadsTheNewerOfTwoMetrics(t *testing.T) {
	type answer struct {
		ago  time.Duration // the backup's age; used when kind is "ts"
		kind string        // "ts", "zero", "none" (no series) or "fail" (500)
	}
	ts := func(d time.Duration) answer { return answer{ago: d, kind: "ts"} }
	zero, none, fail := answer{kind: "zero"}, answer{kind: "none"}, answer{kind: "fail"}
	now := time.Date(2026, 10, 18, 20, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		old, plugin answer
		wantStatus  string
		wantAge     float64 // checked when wantStatus is OK
		wantReason  string  // checked otherwise
	}{
		{"old metric newer", ts(time.Hour), ts(8 * 24 * time.Hour), OK, 3600, ""},
		{"plugin newer", ts(8 * 24 * time.Hour), ts(2 * time.Hour), OK, 7200, ""},
		{"both zero", zero, zero, Unavailable, 0, "no backup recorded"},
		{"plugin zero, old fresh", ts(time.Hour), zero, OK, 3600, ""},
		{"neither has a series", none, none, Unavailable, 0, "no backup metrics"},
		{"plugin fails, old fresh", ts(time.Hour), fail, OK, 3600, ""},
		{"old fails, plugin fresh", fail, ts(2 * time.Hour), OK, 7200, ""},
		{"both fail", fail, fail, Unavailable, 0, "prometheus unreachable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reply := func(w http.ResponseWriter, a answer) {
				switch a.kind {
				case "ts":
					_, _ = w.Write([]byte(promBody(row("", strconv.FormatInt(now.Add(-a.ago).Unix(), 10)))))
				case "zero":
					_, _ = w.Write([]byte(promBody(row("", "0"))))
				case "none":
					_, _ = w.Write([]byte(promBody()))
				default:
					http.Error(w, "boom", 500)
				}
			}
			prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query().Get("query")
				switch {
				case strings.Contains(q, "cnpg_collector_last_available_backup_timestamp"):
					reply(w, c.old)
				case strings.Contains(q, "barman_cloud_cloudnative_pg_io_last_available_backup_timestamp"):
					reply(w, c.plugin)
				default:
					http.Error(w, "unexpected", 500)
				}
			}))
			defer prom.Close()
			s := New(Config{PrometheusURL: prom.URL, Namespace: "rivolt"})
			s.now = func() time.Time { return now }
			b := s.backup(t.Context())
			if b.Status != c.wantStatus {
				t.Fatalf("status = %v (%+v), want %v", b.Status, b, c.wantStatus)
			}
			if c.wantStatus == OK {
				if b.AgeSeconds == nil || *b.AgeSeconds != c.wantAge {
					t.Errorf("age = %v, want %v", b.AgeSeconds, c.wantAge)
				}
			} else if b.Reason != c.wantReason || b.AgeSeconds != nil {
				t.Errorf("got %+v, want reason %q and no age", b, c.wantReason)
			}
		})
	}
}

// One Alertmanager serves prod (rivolt) and preview (rivolt-preview): each admin page shows its own namespace's alerts and the ones with no
// Rivolt namespace (cluster, node, operator), and hides the other release's.
func TestAlertsFilteredByNamespace(t *testing.T) {
	am := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
		 {"labels":{"alertname":"ProdOnly","severity":"warning","namespace":"rivolt"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"PreviewOnly","severity":"warning","namespace":"rivolt-preview"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"DemoOnly","severity":"warning","namespace":"rivolt-demo"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"ProdValkey","severity":"warning","namespace":"redis"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"PreviewValkey","severity":"warning","namespace":"redis-preview"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"PreviewAuth","severity":"warning","namespace":"ory-preview"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"EdgePodNotReady","severity":"warning","namespace":"rivolt-public-edge"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"NodeDiskFull","severity":"critical"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}},
		 {"labels":{"alertname":"OperatorDown","severity":"warning","namespace":"monitoring"},"startsAt":"2026-10-18T10:00:00Z","status":{"state":"active"}}]`))
	}))
	defer am.Close()
	for ns, want := range map[string][]string{
		"rivolt":         {"EdgePodNotReady", "NodeDiskFull", "OperatorDown", "ProdOnly", "ProdValkey"},
		"rivolt-preview": {"EdgePodNotReady", "NodeDiskFull", "OperatorDown", "PreviewAuth", "PreviewOnly", "PreviewValkey"},
	} {
		s := New(Config{AlertmanagerURL: am.URL, Namespace: ns})
		var got []string
		for _, a := range s.alerts(t.Context()).Items {
			got = append(got, a.Name)
		}
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("namespace %s: alerts = %v, want %v", ns, got, want)
		}
	}
}
