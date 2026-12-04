package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// Strict readiness (rivolt-infra docs/switchover-health-traffic.md, Appendix B section 1). GET /api/ready is the load balancer's steering
// check: it answers 200 only while this site can take writes and sign users in:
//
//	R1  this site's Postgres is the writable primary: one query on a dedicated readiness connection (OpenReadinessPool), never the
//	    request or system pool, so an overloaded site is not paged on every pod at once;
//	R2  Kratos answers 200 on its health endpoint;
//	R3  Hydra answers 200 on its health endpoint.
//
// Each check has a 1 s timeout (connect included) and they run in parallel; a check that is false, fails or is slow, or an answer not
// ready within the 3 s budget, gives 503. One result per pod is reused for 1 s, and concurrent probes share the check in flight
// (singleflight), so the load is about one round of checks per pod per second whatever the probe rate. The kubelet probes (/healthz,
// /readyz) and /api/health are unchanged: kube readiness stays lenient, or a replica site's pods would never be Ready.
//
// This supersedes the Dec 2 rule that /api/ready makes no database call.

// R1Query is the only statement /api/ready sends: no write, no other query.
const R1Query = "SELECT NOT pg_is_in_recovery() AND current_setting('transaction_read_only') = 'off'"

const (
	readyCheckTimeout = time.Second
	readyBudget       = 3 * time.Second
	readyMemo         = time.Second
)

// ReadyConfig wires the strict readiness check.
type ReadyConfig struct {
	// DB is the dedicated readiness pool (db.OpenReadinessPool). Nil skips R1: only an install with no database at all.
	DB *sql.DB
	// KratosURL and HydraURL are the full health URLs (".../health/ready"). Empty skips that check: an install without Ory.
	KratosURL string
	HydraURL  string
	// Client sends R2 and R3 (nil: a client of its own).
	Client *http.Client
}

// ReadyCheck computes the readiness answer, memoized per pod.
type ReadyCheck struct {
	cfg          ReadyConfig
	checkTimeout time.Duration
	budget       time.Duration
	memo         time.Duration
	now          func() time.Time

	group singleflight.Group
	mu    sync.Mutex
	at    time.Time
	last  readyResult
	have  bool
}

type readyResult struct {
	ok     bool
	reason string // the first failing check, for the 503 body
}

// NewReadyCheck builds the check. Call it once per process; it opens no connection.
func NewReadyCheck(cfg ReadyConfig) *ReadyCheck {
	if cfg.Client == nil {
		cfg.Client = &http.Client{
			Transport: &http.Transport{
				MaxIdleConnsPerHost: 2,
				IdleConnTimeout:     90 * time.Second,
			},
			// A health endpoint that redirects is not answering 200.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &ReadyCheck{cfg: cfg, checkTimeout: readyCheckTimeout, budget: readyBudget, memo: readyMemo, now: time.Now}
}

// result answers from the memo while it is fresh, else joins (or starts) the one check in flight. ctx bounds only the wait: the check
// itself runs under its own budget, so a probe that disconnects cannot cancel the answer other probes share.
func (c *ReadyCheck) result(ctx context.Context) readyResult {
	c.mu.Lock()
	if c.have && c.now().Sub(c.at) < c.memo {
		r := c.last
		c.mu.Unlock()
		return r
	}
	c.mu.Unlock()
	ch := c.group.DoChan("ready", func() (any, error) {
		r := c.run()
		c.mu.Lock()
		c.last, c.at, c.have = r, c.now(), true
		c.mu.Unlock()
		return r, nil
	})
	wait, cancel := context.WithTimeout(ctx, c.budget)
	defer cancel()
	select {
	case res := <-ch:
		return res.Val.(readyResult)
	case <-wait.Done():
		return readyResult{reason: "readiness checks over the " + c.budget.String() + " budget"}
	}
}

// run performs R1, R2 and R3 in parallel, each under its own timeout, and the whole under the budget.
func (c *ReadyCheck) run() readyResult {
	ctx, cancel := context.WithTimeout(context.Background(), c.budget)
	defer cancel()
	type named struct {
		name string
		fn   func(context.Context) error
	}
	var checks []named
	if c.cfg.DB != nil {
		checks = append(checks, named{"database", c.writablePrimary})
	}
	if c.cfg.KratosURL != "" {
		checks = append(checks, named{"kratos", func(ctx context.Context) error { return c.httpOK(ctx, c.cfg.KratosURL) }})
	}
	if c.cfg.HydraURL != "" {
		checks = append(checks, named{"hydra", func(ctx context.Context) error { return c.httpOK(ctx, c.cfg.HydraURL) }})
	}
	errs := make([]error, len(checks))
	var wg sync.WaitGroup
	for i, ch := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, ccancel := context.WithTimeout(ctx, c.checkTimeout)
			defer ccancel()
			if err := ch.fn(cctx); err != nil {
				errs[i] = fmt.Errorf("%s: %w", ch.name, err)
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return readyResult{reason: err.Error()}
		}
	}
	return readyResult{ok: true}
}

var errNotWritablePrimary = errors.New("not the writable primary (in recovery or read-only)")

// writablePrimary is R1. Its connection is pinned for the one query; when the answer is not a definite "writable primary" the
// connection is discarded, so the next check dials the -rw Service again instead of asking a demoted instance forever.
func (c *ReadyCheck) writablePrimary(ctx context.Context) error {
	conn, err := c.cfg.DB.Conn(ctx)
	if err != nil {
		return err
	}
	var ok bool
	err = conn.QueryRowContext(ctx, R1Query).Scan(&ok)
	if err == nil && !ok {
		err = errNotWritablePrimary
	}
	if err != nil {
		// Returning driver.ErrBadConn from Raw makes database/sql close the connection instead of pooling it.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return err
	}
	return conn.Close()
}

func (c *ReadyCheck) httpOK(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health answered %d", resp.StatusCode)
	}
	return nil
}

// SiteHeader names the site that served /api/ready (lab or cloud), so a check from outside can tell which site the load balancer chose.
// Only /api/ready carries it.
const SiteHeader = "X-Rivolt-Site"

// handleReady is GET /api/ready. A nil check (no database and no Ory wired: a bare install or a test) answers 200 while the process
// answers. No auth, never cached by Cloudflare or a browser.
func handleReady(c *ReadyCheck, site string) http.HandlerFunc {
	site = strings.TrimSpace(site)
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		if site != "" {
			h.Set(SiteHeader, site)
		}
		if c != nil {
			if res := c.result(r.Context()); !res.ok {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("not ready: " + res.reason + "\n"))
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}
}
