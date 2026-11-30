package leaseguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

type vec struct {
	Name       string   `json:"name"`
	Answers    []*Agent `json:"answers"`
	Held       bool     `json:"held"`
	BreakGlass bool     `json:"breakglass"`
	BoundMS    int64    `json:"bound_ms"`
}

func TestLabVerdict_Vectors(t *testing.T) {
	b, err := os.ReadFile("testdata/lab_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vs []vec
	if err := json.Unmarshal(b, &vs); err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		got := LabVerdict(v.Answers)
		if got.Held != v.Held || got.BreakGlass != v.BreakGlass || (v.Held && got.Bound != time.Duration(v.BoundMS)*time.Millisecond) {
			t.Errorf("%s: got %+v, want held=%v bg=%v bound=%dms", v.Name, got, v.Held, v.BreakGlass, v.BoundMS)
		}
	}
}

func TestCloudVerdict_RealFields(t *testing.T) {
	// the arbiter's /state: {holder, epoch, expires_in_ms, auto, cloud_fenced}; expires_in_ms stays 0 for a cloud holder and is not used
	cases := []struct {
		name string
		js   string
		held bool
		err  bool
	}{
		{"cloud, not fenced", `{"holder":"cloud","epoch":3,"expires_in_ms":0,"auto":false,"cloud_fenced":false}`, true, false},
		{"cloud, fenced", `{"holder":"cloud","epoch":3,"expires_in_ms":0,"auto":false,"cloud_fenced":true}`, false, false},
		{"lab", `{"holder":"lab","epoch":2,"expires_in_ms":30000,"auto":false,"cloud_fenced":false}`, false, false},
		{"handover", `{"holder":"handover","epoch":2,"expires_in_ms":0,"auto":false,"cloud_fenced":false}`, false, false},
		{"missing cloud_fenced", `{"holder":"cloud","epoch":3}`, false, true},
		{"missing holder", `{"cloud_fenced":false}`, false, true},
	}
	for _, c := range cases {
		var st State
		if err := json.Unmarshal([]byte(c.js), &st); err != nil {
			t.Fatal(err)
		}
		v, err := CloudVerdict(st)
		if (err != nil) != c.err || v.Held != c.held || (c.held && v.Bound != CloudBound) {
			t.Errorf("%s: %+v %v", c.name, v, err)
		}
	}
}

// fake clock and a scripted source
type fakeClock struct {
	mono time.Duration
	wall time.Time
}

func (c *fakeClock) now() Instant            { return Instant{Mono: c.mono, Wall: c.wall} }
func (c *fakeClock) advance(d time.Duration) { c.mono += d; c.wall = c.wall.Add(d) }

type scripted struct {
	v   Verdict
	err error
}

func (s *scripted) Fetch(context.Context) (Verdict, error) { return s.v, s.err }

func newG(t *testing.T, mode Mode, src Source, count func(string, string)) (*Guard, *fakeClock) {
	t.Helper()
	fc := &fakeClock{wall: time.Unix(1_800_000_000, 0)}
	g, err := New(Options{Mode: mode, Source: src, Clock: fc.now, Count: count})
	if err != nil {
		t.Fatal(err)
	}
	return g, fc
}

func TestGuard_StartsNotHeld(t *testing.T) {
	g, _ := newG(t, Enforce, &scripted{}, nil)
	if g.Held() {
		t.Fatal("held before the first answer")
	}
}

func TestGuard_FailedRefreshHeldUntilDeadlineMinusOneMs(t *testing.T) {
	src := &scripted{v: Verdict{Held: true, Bound: 30 * time.Second}}
	g, fc := newG(t, Enforce, src, nil)
	g.Refresh(context.Background())
	if !g.Held() {
		t.Fatal("not held after a good answer")
	}
	src.err = errors.New("blip")
	fc.advance(30*time.Second - time.Millisecond)
	g.Refresh(context.Background())
	if !g.Held() {
		t.Fatal("a failed refresh must keep the last good answer until the deadline minus 1 ms")
	}
	fc.advance(time.Millisecond)
	if g.Held() {
		t.Fatal("held at the deadline")
	}
}

func TestGuard_FencedAnswerReplacesAtOnce(t *testing.T) {
	src := &scripted{v: Verdict{Held: true, Bound: 30 * time.Second}}
	g, _ := newG(t, Enforce, src, nil)
	g.Refresh(context.Background())
	src.v = Verdict{}
	g.Refresh(context.Background())
	if g.Held() {
		t.Fatal("a decodable not-held answer must not wait for the cache")
	}
}

func TestGuard_ExpiresOnEitherClock(t *testing.T) {
	src := &scripted{v: Verdict{Held: true, Bound: 30 * time.Second}}
	g, fc := newG(t, Enforce, src, nil)
	g.Refresh(context.Background())
	// VM suspend: Mono stops, Wall jumps forward
	fc.wall = fc.wall.Add(31 * time.Second)
	if g.Held() {
		t.Fatal("wall-clock jump forward must expire the entry")
	}
	g.Refresh(context.Background())
	if !g.Held() {
		t.Fatal("fresh answer")
	}
	// wall jumps backward: Mono still counts
	fc.wall = fc.wall.Add(-time.Hour)
	fc.mono += 31 * time.Second
	if g.Held() {
		t.Fatal("a wall-clock jump backward must not extend the entry")
	}
}

func TestGuard_NonPositiveBoundIsNotHeld(t *testing.T) {
	g, _ := newG(t, Enforce, &scripted{v: Verdict{Held: true, Bound: 0}}, nil)
	g.Refresh(context.Background())
	if g.Held() {
		t.Fatal("held with no bound")
	}
}

func TestCheck_ModesAndCounts(t *testing.T) {
	var got []string
	count := func(c, r string) { got = append(got, c+":"+r) }
	for _, tc := range []struct {
		mode Mode
		held Verdict
		err  error
		want []string
	}{
		{Enforce, Verdict{}, ErrNotHeld, []string{"rivian:refused"}},
		{Log, Verdict{}, nil, []string{"rivian:would_refuse"}},
		{Enforce, Verdict{Held: true, Bound: time.Minute}, nil, nil},
		{Log, Verdict{Held: true, Bound: time.Minute}, nil, nil},
		{Enforce, Verdict{Held: true, BreakGlass: true, Bound: time.Minute}, nil, []string{"rivian:allowed_breakglass"}},
	} {
		got = nil
		g, _ := newG(t, tc.mode, &scripted{v: tc.held}, count)
		g.Refresh(context.Background())
		if err := g.Check(context.Background(), "rivian"); !errors.Is(err, tc.err) {
			t.Errorf("%s %+v: err %v", tc.mode, tc.held, err)
		}
		if len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
			t.Errorf("%s %+v: counted %v want %v", tc.mode, tc.held, got, tc.want)
		}
	}
}

func TestOff_IsNilAndChangesNothing(t *testing.T) {
	g, err := New(Options{Mode: Off})
	if err != nil || g != nil {
		t.Fatalf("off must be a nil guard: %v %v", g, err)
	}
	if !g.Held() || g.Check(context.Background(), "stripe") != nil || g.Mode() != Off {
		t.Fatal("a nil guard must let everything through")
	}
	g.Refresh(context.Background())
	g.Run(context.Background()) // returns at once, starts nothing
}

func TestNew_ModeWithoutSourceIsAnError(t *testing.T) {
	for _, m := range []Mode{Log, Enforce} {
		if _, err := New(Options{Mode: m}); err == nil {
			t.Errorf("%s without a source must not start", m)
		}
	}
	if _, err := ParseMode("enfroce"); err == nil {
		t.Error("a typo must be an error, not off")
	}
}

func TestLabSource_OneDeadAgentDoesNotUnhold_AllDeadKeepsLastGood(t *testing.T) {
	young := `{"age_ms":5000,"holder":"lab","reply_age_ms":5000,"breakglass":false,"fenced":false}`
	var down atomic.Bool
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			http.Error(w, "x", 500)
			return
		}
		_, _ = w.Write([]byte(young))
	}))
	defer ok.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", 500) }))
	defer dead.Close()
	src := &LabSource{URLs: []string{ok.URL, dead.URL, "http://127.0.0.1:1/age"}}
	g, fc := newG(t, Enforce, src, nil)
	g.Refresh(context.Background())
	if !g.Held() {
		t.Fatal("one answering NUC with a young record must hold")
	}
	down.Store(true) // now nobody answers: a failed refresh, the last good answer stays until its bound (35 s)
	fc.advance(10 * time.Second)
	g.Refresh(context.Background())
	if !g.Held() {
		t.Fatal("no answers is a failed refresh, not a fence")
	}
	fc.advance(25 * time.Second)
	if g.Held() {
		t.Fatal("must end at the bound")
	}
}

func TestCloudSource_SendsTokenAndReadsState(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"holder":"cloud","epoch":4,"expires_in_ms":0,"auto":false,"cloud_fenced":false}`))
	}))
	defer srv.Close()
	v, err := (&CloudSource{URL: srv.URL, Token: "t5"}).Fetch(context.Background())
	if err != nil || !v.Held || auth != "Bearer t5" {
		t.Fatalf("%+v %v %q", v, err, auth)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`not json`)) }))
	defer bad.Close()
	if _, err := (&CloudSource{URL: bad.URL}).Fetch(context.Background()); err == nil {
		t.Fatal("an undecodable body is a failed refresh")
	}
}
