package rivian

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Fixtures below are written from the query documents' shape, not captured from Rivian.

func TestParseChargingSessionStatus(t *testing.T) {
	var d chargingSessionStatusData
	if err := json.Unmarshal([]byte(`{"getSessionStatusByVehicleId":{"status":"ACTIVE","locationId":"loc-1","evseId":"evse-9",
		"location":{"evses":[{"evseId":"evse-9"}],"siteLocation":{"id":"site-7"}}}}`), &d); err != nil {
		t.Fatal(err)
	}
	st := parseChargingSessionStatus(d)
	if st == nil || st.Status != "ACTIVE" || st.LocationID != "loc-1" || st.EvseID != "evse-9" || st.SiteID != "site-7" || st.chargerID() != "site-7" {
		t.Fatalf("status = %+v", st)
	}
	// No site: the location id is asked for.
	d = chargingSessionStatusData{}
	_ = json.Unmarshal([]byte(`{"getSessionStatusByVehicleId":{"status":"ACTIVE","locationId":"loc-1","evseId":null,"location":null}}`), &d)
	if st := parseChargingSessionStatus(d); st == nil || st.chargerID() != "loc-1" {
		t.Fatalf("no site: %+v", st)
	}
	// A home charge: no session, or a session with no location.
	for _, body := range []string{`{"getSessionStatusByVehicleId":null}`, `{"getSessionStatusByVehicleId":{"status":"ACTIVE","locationId":null,"evseId":null,"location":null}}`} {
		d = chargingSessionStatusData{}
		_ = json.Unmarshal([]byte(body), &d)
		if st := parseChargingSessionStatus(d); st != nil {
			t.Errorf("%s: want nil, got %+v", body, st)
		}
	}
}

func TestParseChargerDetails(t *testing.T) {
	var d chargerDetailsData
	_ = json.Unmarshal([]byte(`{"chargerByIds":[
		{"id":"other","chargingStation":{"network":"Tesla","networkId":"TESLA"},"rivianOnly":false},
		{"id":"site-7","chargingStation":{"network":"Rivian Adventure Network","networkId":"RIVIAN_ADVENTURE"},"rivianOnly":false}]}`), &d)
	ci := parseChargerDetails(d, "site-7")
	if ci == nil || ci.ID != "site-7" || ci.NetworkID != "RIVIAN_ADVENTURE" {
		t.Fatalf("picked %+v", ci)
	}
	d = chargerDetailsData{}
	_ = json.Unmarshal([]byte(`{"chargerByIds":[]}`), &d)
	if parseChargerDetails(d, "x") != nil {
		t.Error("no charger: want nil")
	}
	d = chargerDetailsData{}
	_ = json.Unmarshal([]byte(`{"chargerByIds":[{"id":"x","chargingStation":null,"rivianOnly":null}]}`), &d)
	if parseChargerDetails(d, "x") != nil {
		t.Error("a charger with no network says nothing: want nil")
	}
}

func TestChargerInfoNetwork(t *testing.T) {
	tru, fls := true, false
	for _, c := range []struct {
		ci            ChargerInfo
		rivian, known bool
		name          string
	}{
		{ChargerInfo{NetworkID: "RIVIAN_ADVENTURE"}, true, true, NetworkRivianAdventure},
		{ChargerInfo{Network: "Rivian Adventure Network", NetworkID: "ran"}, true, true, NetworkRivianAdventure},
		{ChargerInfo{NetworkID: "RIVIAN_WAYPOINT"}, true, true, NetworkRivianWaypoints},
		{ChargerInfo{NetworkID: "ELECTRIFY_AMERICA", RivianOnly: &fls}, false, true, "Electrify America"},
		{ChargerInfo{Network: "ChargePoint", NetworkID: "CHARGEPOINT"}, false, true, "ChargePoint"},
		{ChargerInfo{RivianOnly: &fls}, false, false, ""},
		// Rivian's, naming neither network: no name (the recorder's DC rule decides; AC is never shown as the RAN).
		{ChargerInfo{Network: "Rivian", NetworkID: "RIVIAN_NETWORK"}, true, true, ""},
		{ChargerInfo{NetworkID: "X", RivianOnly: &tru}, true, true, ""},
	} {
		r, k := c.ci.RivianCharger()
		if r != c.rivian || k != c.known || c.ci.DisplayNetwork() != c.name {
			t.Errorf("%+v: got (%v,%v,%q), want (%v,%v,%q)", c.ci, r, k, c.ci.DisplayNetwork(), c.rivian, c.known, c.name)
		}
	}
	var nilCI *ChargerInfo
	if r, k := nilCI.RivianCharger(); r || k || nilCI.DisplayNetwork() != "" {
		t.Error("nil info must say nothing")
	}
}

// gatewayRecorder is a stub Rivian that records every request's path, operation name, query and variables.
type gatewayRecorder struct {
	mu   sync.Mutex
	reqs []graphQLRequestSeen
	srv  *httptest.Server
	resp map[string]string // operation -> data JSON
}

type graphQLRequestSeen struct {
	Path      string
	Op        string
	Query     string
	Variables map[string]any
}

func newGatewayRecorder(t *testing.T, resp map[string]string) *gatewayRecorder {
	g := &gatewayRecorder{resp: resp}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			OperationName string         `json:"operationName"`
			Query         string         `json:"query"`
			Variables     map[string]any `json:"variables"`
		}
		_ = json.Unmarshal(b, &req)
		g.mu.Lock()
		g.reqs = append(g.reqs, graphQLRequestSeen{Path: r.URL.Path, Op: req.OperationName, Query: req.Query, Variables: req.Variables})
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		data, ok := g.resp[req.OperationName]
		if !ok {
			data = "null"
		}
		_, _ = io.WriteString(w, `{"data":`+data+`}`)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gatewayRecorder) seen() []graphQLRequestSeen {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]graphQLRequestSeen(nil), g.reqs...)
}

func signedIn(endpoint string) *LiveClient {
	c := NewLive().WithEndpoint(endpoint)
	c.Restore(Session{CSRFToken: "c", AppSessionToken: "a", UserSessionToken: "u", AuthenticatedAt: time.Now()})
	return c
}

// The two reads go to the consumer gateway with the app's operation names; the status document is the app's own, and
// ChargerDetails sends neither the user's position nor asks for the address.
func TestChargerLookupRequestShape(t *testing.T) {
	g := newGatewayRecorder(t, map[string]string{
		"GetChargingSessionStatusByVehicleId": `{"getSessionStatusByVehicleId":{"status":"ACTIVE","locationId":"loc-1","evseId":"e","location":{"evses":[],"siteLocation":{"id":"site-7"}}}}`,
		"ChargerDetails":                      `{"chargerByIds":[{"id":"site-7","chargingStation":{"network":"Rivian Adventure Network","networkId":"RIVIAN_ADVENTURE"},"rivianOnly":false}]}`,
	})
	c := signedIn(g.srv.URL + "/api/gql/gateway/graphql")
	ctx := context.Background()
	st, err := c.ChargingSessionStatus(ctx, "veh")
	if err != nil || st.chargerID() != "site-7" {
		t.Fatalf("status %+v, err %v", st, err)
	}
	ci, err := c.ChargerDetails(ctx, st.chargerID(), "veh")
	if err != nil || ci == nil || ci.DisplayNetwork() != NetworkRivianAdventure {
		t.Fatalf("details %+v, err %v", ci, err)
	}
	reqs := g.seen()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	for _, r := range reqs {
		if r.Path != "/api/gql/gateway/graphql" {
			t.Errorf("%s went to %s, want the gateway", r.Op, r.Path)
		}
	}
	if reqs[0].Op != "GetChargingSessionStatusByVehicleId" || reqs[0].Query != qChargingSessionStatus || reqs[0].Variables["vehicleId"] != "veh" {
		t.Errorf("status request = %+v", reqs[0])
	}
	if reqs[1].Op != "ChargerDetails" || reqs[1].Variables["vehicleId"] != "veh" {
		t.Errorf("details request = %+v", reqs[1])
	}
	if _, ok := reqs[1].Variables["userLocation"]; ok || strings.Contains(reqs[1].Query, "userLocation") || strings.Contains(reqs[1].Query, "address") {
		t.Errorf("details must not send the position or ask for the address: %+v", reqs[1])
	}
	if ids, _ := reqs[1].Variables["ids"].([]any); len(ids) != 1 || ids[0] != "site-7" {
		t.Errorf("ids = %v", reqs[1].Variables["ids"])
	}
}

// The receipts calls go to the gateway, where the app sends them; only the admin probes still use chrg/user.
func TestReceiptsUseTheGateway(t *testing.T) {
	g := newGatewayRecorder(t, map[string]string{"GetCompletedSessionSummaries": `{"getCompletedSessionSummaries":[]}`})
	c := signedIn(g.srv.URL + "/gateway")
	if _, err := c.CompletedSessionSummaries(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := g.seen(); len(r) != 1 || r[0].Path != "/gateway" {
		t.Fatalf("summaries request = %+v, want one to the gateway", r)
	}
	if d := NewLive(); d.receiptsEndpoint() != DefaultEndpoint || d.chargingProbeEndpoint() != DefaultChargingEndpoint {
		t.Errorf("defaults: receipts %s, probes %s", d.receiptsEndpoint(), d.chargingProbeEndpoint())
	}
}

type lookupCounter struct {
	status, details atomic.Int32
	statusErr       error
	statusOut       *ChargingSessionStatus
	info            *ChargerInfo
}

func (l *lookupCounter) lookup() chargerLookup {
	return chargerLookup{
		status: func(context.Context, string) (*ChargingSessionStatus, error) {
			l.status.Add(1)
			return l.statusOut, l.statusErr
		},
		details: func(context.Context, string, string) (*ChargerInfo, error) {
			l.details.Add(1)
			return l.info, nil
		},
	}
}

func setCharging(m *StateMonitor, vehicleID, cs string, lat, lon float64) {
	m.mu.Lock()
	m.cache[vehicleID] = &State{VehicleID: vehicleID, ChargerState: cs, Latitude: lat, Longitude: lon}
	m.mu.Unlock()
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// seedSession stands for the streams' first push of a session: the lookup only ever updates a session that exists.
func seedSession(m *StateMonitor, vehicleID string) {
	m.mu.Lock()
	if m.lastSession[vehicleID] == nil {
		m.lastSession[vehicleID] = &LiveSession{VehicleID: vehicleID, Active: true}
	}
	m.mu.Unlock()
}

func runLookup(m *StateMonitor, l *lookupCounter) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	go m.chargerLookupLoop(ctx, "v", 2*time.Millisecond, 10*time.Millisecond, l.lookup())
	return cancel
}

// One charging session makes at most one status read and one details read, however long it lasts, and sets the charger.
// The next session clears it and reads once more.
func TestChargerLookupOncePerSession(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	l := &lookupCounter{statusOut: &ChargingSessionStatus{LocationID: "loc", SiteID: "site"}, info: &ChargerInfo{ID: "site", NetworkID: "RIVIAN_ADVENTURE"}}
	cancel := runLookup(m, l)
	defer cancel()

	seedSession(m, "v")
	setCharging(m, "v", "charging_active", 1, 1)
	waitUntil(t, "the first lookup", func() bool { return l.details.Load() == 1 })
	time.Sleep(60 * time.Millisecond) // ~30 ticks
	if s, d := l.status.Load(), l.details.Load(); s != 1 || d != 1 {
		t.Fatalf("one session: status %d, details %d; want 1, 1", s, d)
	}
	if s := m.LatestLiveSession("v"); s == nil || !s.IsRivianCharger || !s.RivianChargerKnown || s.Network != NetworkRivianAdventure {
		t.Fatalf("charger not set: %+v", s)
	}
	// A pause (charging_ready, still plugged in) is the same session: no new read.
	setCharging(m, "v", "charging_ready", 1, 1)
	time.Sleep(20 * time.Millisecond)
	setCharging(m, "v", "charging_active", 1, 1)
	time.Sleep(40 * time.Millisecond)
	if s := l.status.Load(); s != 1 {
		t.Fatalf("a pause read the status again: %d", s)
	}

	// Unplugged, then a new session at another network's charger: cleared, then read once more.
	l.info = &ChargerInfo{ID: "site", NetworkID: "ELECTRIFY_AMERICA"}
	setCharging(m, "v", "charger_disconnected", 1, 1)
	time.Sleep(20 * time.Millisecond)
	if s := m.LatestLiveSession("v"); s.IsRivianCharger || s.RivianChargerKnown || s.Network != "" {
		t.Fatalf("charging stopped with no open charge: the charger must be cleared: %+v", s)
	}
	setCharging(m, "v", "charging_active", 1, 1)
	waitUntil(t, "the second lookup", func() bool { return l.details.Load() == 2 })
	time.Sleep(40 * time.Millisecond)
	if s, d := l.status.Load(), l.details.Load(); s != 2 || d != 2 {
		t.Fatalf("two sessions: status %d, details %d; want 2, 2", s, d)
	}
	if s := m.LatestLiveSession("v"); s.IsRivianCharger || !s.RivianChargerKnown || s.Network != "Electrify America" {
		t.Fatalf("second session's charger: %+v", s)
	}
}

// A refused status read sets nothing (the previous session's Rivian charger is cleared, not kept), reads no details, and
// logs one line with the error's classification only.
func TestChargerLookupRefusedSetsNothingLogsOnce(t *testing.T) {
	var buf syncBuffer
	m := NewStateMonitor(nil, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	m.mu.Lock()
	m.lastSession["v"] = &LiveSession{IsRivianCharger: true, RivianChargerKnown: true, Network: NetworkRivianAdventure, TotalChargedEnergyKWh: 30}
	m.mu.Unlock()
	l := &lookupCounter{statusErr: &UpstreamError{Class: ClassUserAction, Op: "GetChargingSessionStatusByVehicleId", HTTPStatus: 403,
		ExtCode: "FORBIDDEN", Reason: "forbidden", Cause: errors.New("SECRET-RESPONSE-TEXT")}}
	cancel := runLookup(m, l)
	defer cancel()

	setCharging(m, "v", "charging_active", 1, 1)
	waitUntil(t, "the status read", func() bool { return l.status.Load() == 1 })
	time.Sleep(60 * time.Millisecond)
	if s, d := l.status.Load(), l.details.Load(); s != 1 || d != 0 {
		t.Fatalf("status %d, details %d; want 1, 0", s, d)
	}
	s := m.LatestLiveSession("v")
	if s.IsRivianCharger || s.RivianChargerKnown || s.Network != "" {
		t.Fatalf("a refused read must leave the charger unknown: %+v", s)
	}
	if s.TotalChargedEnergyKWh != 30 {
		t.Fatalf("clearing the charger must not touch the session's counts: %+v", s)
	}
	out := buf.String()
	if n := strings.Count(out, "charger lookup"); n != 1 {
		t.Fatalf("log lines = %d, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "session status not read") || strings.Contains(out, "SECRET-RESPONSE-TEXT") {
		t.Fatalf("log must carry the classification, not the response:\n%s", out)
	}
	// A refusal never marks the account for a new sign-in.
	if marksReauth("GetChargingSessionStatusByVehicleId", "forbidden") || marksReauth("ChargerDetails", "forbidden") {
		t.Fatal("a forbidden charger lookup must not mark needs_reauth")
	}
}

// At the saved home there is no charging-network session to read: no call at all.
func TestChargerLookupSkipsHome(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	m.SetHomeLookup(func() (float64, float64, bool) { return 40.0, -105.0, true })
	l := &lookupCounter{}
	cancel := runLookup(m, l)
	defer cancel()
	setCharging(m, "v", "charging_active", 40.0, -105.0)
	time.Sleep(80 * time.Millisecond)
	if s := l.status.Load(); s != 0 {
		t.Fatalf("status reads at home = %d, want 0", s)
	}
}

// The streams' pushes keep the looked-up charger, and the charger fields never re-bond a session to the open charge.
func TestChargerInfoSurvivesPushesAndKeepsBond(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	ctx := context.Background()
	m.bondCharge("v", "charge-old")
	m.applyLiveSession(ctx, "v", &LiveSession{Active: true, TotalChargedEnergyKWh: 30})
	m.bondCharge("v", "charge-new")
	setCharging(m, "v", "charging_active", 1, 1)
	m.applyChargerInfo(ctx, "v", &ChargerInfo{NetworkID: "RIVIAN_ADVENTURE"})
	m.mu.RLock()
	bonded := m.lastSessionFor["v"]
	m.mu.RUnlock()
	if bonded != "charge-old" {
		t.Fatalf("the charger lookup re-bonded the old session to %q", bonded)
	}
	m.applyLiveSession(ctx, "v", &LiveSession{Active: true, PowerKW: 150})
	if s := m.LatestLiveSession("v"); !s.IsRivianCharger || !s.RivianChargerKnown || s.Network != NetworkRivianAdventure {
		t.Fatalf("a push dropped the charger: %+v", s)
	}
}

// A lookup that returns after the recorder closed the charge (and dropped the session), or after charging stopped, is
// dropped: it never creates a session for the next charge's first push to inherit.
func TestChargerLookupLateResultDropped(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	ctx := context.Background()
	ci := &ChargerInfo{NetworkID: "RIVIAN_ADVENTURE"}

	setCharging(m, "v", "charging_active", 1, 1)
	m.applyChargerInfo(ctx, "v", ci) // the recorder already dropped the session
	if s := m.LatestLiveSession("v"); s != nil {
		t.Fatalf("a late lookup created a session: %+v", s)
	}
	seedSession(m, "v")
	setCharging(m, "v", "charger_disconnected", 1, 1)
	m.applyChargerInfo(ctx, "v", ci) // charging stopped before the answer came back
	if s := m.LatestLiveSession("v"); s.IsRivianCharger || s.RivianChargerKnown {
		t.Fatalf("a lookup after charging stopped was applied: %+v", s)
	}
	// The next charge's first push then bonds without the old charger.
	m.bondCharge("v", "charge-next")
	m.applyLiveSession(ctx, "v", &LiveSession{Active: true, PowerKW: 7})
	if s := m.LatestLiveSession("v"); s.IsRivianCharger || s.RivianChargerKnown || s.Network != "" {
		t.Fatalf("the next charge inherited a charger: %+v", s)
	}
}

// Charging stops while a charge is still open: the charger stays for the recorder's close, which drops the session itself.
func TestChargerKeptForOpenChargeClose(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	ctx := context.Background()
	seedSession(m, "v")
	setCharging(m, "v", "charging_active", 1, 1)
	m.applyChargerInfo(ctx, "v", &ChargerInfo{NetworkID: "RIVIAN_ADVENTURE"})
	m.bondCharge("v", "open-charge")
	m.clearChargerAfterSession("v")
	if s := m.LatestLiveSession("v"); !s.IsRivianCharger || s.Network != NetworkRivianAdventure {
		t.Fatalf("the open charge lost its charger before close: %+v", s)
	}
}
