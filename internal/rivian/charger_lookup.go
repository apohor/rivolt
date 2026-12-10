package rivian

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Which charger a session is on, read the way Rivian's own app reads it: GetChargingSessionStatusByVehicleId on the
// gateway names the charging location of the vehicle's session, and ChargerDetails names that charger's network. The
// result says whether the charger is Rivian's (the Adventure Network, a Waypoints charger) and which network it belongs
// to, for the recorder (the Rivian-billed network name, network detection's strongest signal) and the live panel's "free
// at a Rivian charger".
//
// Volume: at most one status read per charging session, and one ChargerDetails read when the status names a location. No
// read while the truck is at the user's saved home (a home charge has no charging-network session). No polling and no
// retry: a refused or empty answer sets nothing for the session.
//
// Data: the status document is the app's own; it carries only ids. The ChargerDetails document selects only the
// charger's id, network, network id and rivianOnly. The app's document also asks for the address, photos, ratings and
// sends the user's position ($userLocation); none of that is selected or sent here.

const qChargingSessionStatus = `query GetChargingSessionStatusByVehicleId($vehicleId: ID!) { getSessionStatusByVehicleId(vehicleId: $vehicleId) { status locationId evseId location { evses { evseId } siteLocation { id } } } }`

const qChargerDetails = `query ChargerDetails($ids: [String!]!, $vehicleId: String) { chargerByIds(ids: $ids, vehicleId: $vehicleId) { id chargingStation { network networkId } rivianOnly } }`

// ChargingSessionStatus is the charging location of the vehicle's current session, as the gateway reports it.
type ChargingSessionStatus struct {
	Status     string
	LocationID string
	EvseID     string
	SiteID     string
}

// chargerID is the id ChargerDetails is asked for: the site the location belongs to, else the location itself.
func (s *ChargingSessionStatus) chargerID() string {
	if s == nil {
		return ""
	}
	if s.SiteID != "" {
		return s.SiteID
	}
	return s.LocationID
}

type chargingSessionStatusData struct {
	GetSessionStatusByVehicleID *struct {
		Status     *string `json:"status"`
		LocationID *string `json:"locationId"`
		EvseID     *string `json:"evseId"`
		Location   *struct {
			SiteLocation *struct {
				ID *string `json:"id"`
			} `json:"siteLocation"`
		} `json:"location"`
	} `json:"getSessionStatusByVehicleId"`
}

func trimPtr(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// ChargingSessionStatus reads the vehicle's charging session status; nil when Rivian reports no session.
func (c *LiveClient) ChargingSessionStatus(ctx context.Context, vehicleID string) (*ChargingSessionStatus, error) {
	if vehicleID == "" {
		return nil, errors.New("rivian: vehicleID is required")
	}
	headers, err := c.sessionHeaders()
	if err != nil {
		return nil, err
	}
	data, err := doGraphQLDetached[chargingSessionStatusData](ctx, c, graphQLRequest{
		OperationName: "GetChargingSessionStatusByVehicleId",
		Query:         qChargingSessionStatus,
		Variables:     map[string]any{"vehicleId": vehicleID},
	}, headers)
	if err != nil {
		return nil, fmt.Errorf("GetChargingSessionStatusByVehicleId: %w", err)
	}
	return parseChargingSessionStatus(data), nil
}

func parseChargingSessionStatus(data chargingSessionStatusData) *ChargingSessionStatus {
	d := data.GetSessionStatusByVehicleID
	if d == nil {
		return nil
	}
	out := &ChargingSessionStatus{Status: trimPtr(d.Status), LocationID: trimPtr(d.LocationID), EvseID: trimPtr(d.EvseID)}
	if d.Location != nil && d.Location.SiteLocation != nil {
		out.SiteID = trimPtr(d.Location.SiteLocation.ID)
	}
	if out.LocationID == "" && out.SiteID == "" {
		return nil
	}
	return out
}

// ChargerInfo is what ChargerDetails says about one charger.
type ChargerInfo struct {
	ID        string
	Network   string
	NetworkID string
	// RivianOnly is the charger's rivianOnly; nil when not reported.
	RivianOnly *bool
}

type chargerDetailsData struct {
	ChargerByIDs []struct {
		ID              *string `json:"id"`
		ChargingStation *struct {
			Network   *string `json:"network"`
			NetworkID *string `json:"networkId"`
		} `json:"chargingStation"`
		RivianOnly *bool `json:"rivianOnly"`
	} `json:"chargerByIds"`
}

// ChargerDetails reads one charger's network; nil when Rivian returns no charger for the id.
func (c *LiveClient) ChargerDetails(ctx context.Context, chargerID, vehicleID string) (*ChargerInfo, error) {
	if strings.TrimSpace(chargerID) == "" {
		return nil, errors.New("rivian: charger id is required")
	}
	headers, err := c.sessionHeaders()
	if err != nil {
		return nil, err
	}
	vars := map[string]any{"ids": []string{chargerID}}
	if vehicleID != "" {
		vars["vehicleId"] = vehicleID
	}
	data, err := doGraphQLDetached[chargerDetailsData](ctx, c, graphQLRequest{
		OperationName: "ChargerDetails",
		Query:         qChargerDetails,
		Variables:     vars,
	}, headers)
	if err != nil {
		return nil, fmt.Errorf("ChargerDetails: %w", err)
	}
	return parseChargerDetails(data, chargerID), nil
}

// parseChargerDetails picks the charger asked for (the first one when none carries its id) and returns nil when the
// answer names no network at all.
func parseChargerDetails(data chargerDetailsData, chargerID string) *ChargerInfo {
	var pick *ChargerInfo
	for i, r := range data.ChargerByIDs {
		ci := &ChargerInfo{ID: trimPtr(r.ID), RivianOnly: r.RivianOnly}
		if r.ChargingStation != nil {
			ci.Network, ci.NetworkID = trimPtr(r.ChargingStation.Network), trimPtr(r.ChargingStation.NetworkID)
		}
		if ci.ID == chargerID || (i == 0 && pick == nil) {
			pick = ci
		}
		if ci.ID == chargerID {
			break
		}
	}
	if pick == nil || (pick.Network == "" && pick.NetworkID == "" && pick.RivianOnly == nil) {
		return nil
	}
	return pick
}

// NetworkRivianWaypoints is the display name for Rivian's destination (AC) chargers.
const NetworkRivianWaypoints = "Rivian Waypoints"

// RivianCharger says whether the charger is Rivian's own (the Adventure Network or a Waypoints charger), and whether the
// answer said enough to tell. A charger of another network is (false, true).
func (ci *ChargerInfo) RivianCharger() (isRivian, known bool) {
	if ci == nil {
		return false, false
	}
	if ci.RivianOnly != nil && *ci.RivianOnly {
		return true, true
	}
	for _, s := range []string{ci.NetworkID, ci.Network} {
		if strings.Contains(strings.ToUpper(s), "RIVIAN") {
			return true, true
		}
	}
	return false, ci.Network != "" || ci.NetworkID != ""
}

// DisplayNetwork is the network's name as the ledger and the charge map show it: Rivian's two networks by their names,
// another network by the name Rivian gives it, and an enum-style id ("ELECTRIFY_AMERICA") turned into words.
func (ci *ChargerInfo) DisplayNetwork() string {
	if ci == nil {
		return ""
	}
	for _, s := range []string{ci.NetworkID, ci.Network} {
		u := strings.ToUpper(s)
		switch {
		case strings.Contains(u, "RIVIAN") && strings.Contains(u, "ADVENTURE"):
			return NetworkRivianAdventure
		case strings.Contains(u, "RIVIAN") && strings.Contains(u, "WAYPOINT"):
			return NetworkRivianWaypoints
		}
	}
	// Rivian's, but naming neither network: no name, so the recorder's own rule (a Rivian DC charger is the Adventure
	// Network) decides, and an AC charge is never shown as the Adventure Network.
	if isRivian, _ := ci.RivianCharger(); isRivian {
		return ""
	}
	name := ci.Network
	if name == "" {
		name = ci.NetworkID
	}
	if name != "" && name == strings.ToUpper(name) && !strings.Contains(name, " ") {
		words := strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '-' })
		for i, w := range words {
			words[i] = w[:1] + strings.ToLower(w[1:])
		}
		name = strings.Join(words, " ")
	}
	return name
}

// chargerLookupSettle is how long a session stays charging_active before the status is read, so the read finds the
// session on Rivian's side instead of racing the charger's handshake.
const chargerLookupSettle = 30 * time.Second

// chargerLookup is the two reads, injectable for tests.
type chargerLookup struct {
	status  func(ctx context.Context, vehicleID string) (*ChargingSessionStatus, error)
	details func(ctx context.Context, chargerID, vehicleID string) (*ChargerInfo, error)
}

func (m *StateMonitor) chargerLookupFetcher(ctx context.Context, vehicleID string) {
	if m.client == nil {
		return
	}
	m.chargerLookupLoop(ctx, vehicleID, 5*time.Second, chargerLookupSettle, chargerLookup{status: m.client.ChargingSessionStatus, details: m.client.ChargerDetails})
}

// chargerLookupLoop watches the cached charger state. A new session (any charging state after none) clears the previous
// session's charger; once the session has been charging_active for settle, the status is read once and, when it names a
// location, that charger's details once. Nothing is read again until charging ends.
func (m *StateMonitor) chargerLookupLoop(ctx context.Context, vehicleID string, every, settle time.Duration, look chargerLookup) {
	t := time.NewTicker(every)
	defer t.Stop()
	var (
		inSession   bool
		done        bool
		activeSince time.Time
	)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.mu.RLock()
		st := m.cache[vehicleID]
		home := m.homeLookup
		m.mu.RUnlock()
		if st == nil {
			continue
		}
		if !isChargingCS(st.ChargerState) {
			if inSession {
				m.clearChargerAfterSession(vehicleID)
			}
			inSession, done, activeSince = false, false, time.Time{}
			continue
		}
		if !inSession {
			inSession = true
			// What described the last session's charger must not describe this one.
			m.applyChargerInfo(ctx, vehicleID, nil)
		}
		if done {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(st.ChargerState), "charging_active") {
			activeSince = time.Time{}
			continue
		}
		now := time.Now()
		if activeSince.IsZero() {
			activeSince = now
		}
		if now.Sub(activeSince) < settle {
			continue
		}
		done = true
		if home != nil && (st.Latitude != 0 || st.Longitude != 0) && PlaceOf(st.Latitude, st.Longitude, home) == PlaceHome {
			continue // a home charge has no charging-network session: nothing to read
		}
		m.lookupCharger(ctx, vehicleID, look)
	}
}

// lookupCharger is the one status read and, when it names a location, the one details read. Any error or empty answer
// sets nothing and logs one line with the error's classification (Describe), never response text.
func (m *StateMonitor) lookupCharger(ctx context.Context, vehicleID string, look chargerLookup) {
	lctx, cancel, ok := m.rivianCtx(ctx, vehicleID, CallSiteLiveSession)
	if !ok {
		return
	}
	st, err := look.status(lctx, vehicleID)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Info("charger lookup: session status not read; charger left unknown for this session", "vehicle", shortVehicle(vehicleID), "err", Describe(err))
		}
		return
	}
	id := st.chargerID()
	if id == "" {
		m.logger.Info("charger lookup: no charging location for this session; charger left unknown", "vehicle", shortVehicle(vehicleID))
		return
	}
	dctx, dcancel, ok := m.rivianCtx(ctx, vehicleID, CallSiteLiveSession)
	if !ok {
		return
	}
	ci, err := look.details(dctx, id, vehicleID)
	dcancel()
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Info("charger lookup: charger details not read; charger left unknown for this session", "vehicle", shortVehicle(vehicleID), "err", Describe(err))
		}
		return
	}
	if ci == nil {
		m.logger.Info("charger lookup: no network for the charging location; charger left unknown", "vehicle", shortVehicle(vehicleID))
		return
	}
	isRivian, known := ci.RivianCharger()
	m.logger.Info("charger lookup", "vehicle", shortVehicle(vehicleID), "rivian_charger", isRivian, "known", known, "network", ci.DisplayNetwork())
	m.applyChargerInfo(ctx, vehicleID, ci)
}

// applyChargerInfo sets the cached session's charger to ci, replacing what it said before; nil clears it. Only the
// charger fields change, in place: the session's counts and its bond to a charge are left as they are, so this can never
// credit a previous session's totals to the open charge (a push through applyLiveSession would re-bond the whole merged
// session to whichever charge is open). The streams' later pushes keep these fields (applyLiveSession carries them over),
// and the recorder uses them only once a push of this charge's own session has bonded it.
//
// It never creates a session: a lookup that returns after the recorder closed the charge (and dropped the session) or
// after charging stopped is dropped, so it cannot leave a charger for the next session's first push to pick up.
func (m *StateMonitor) applyChargerInfo(_ context.Context, vehicleID string, ci *ChargerInfo) {
	var isRivian, known bool
	var network string
	if ci != nil {
		isRivian, known = ci.RivianCharger()
		network = ci.DisplayNetwork()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.lastSession[vehicleID]
	if prev == nil {
		return
	}
	if ci != nil {
		if st := m.cache[vehicleID]; st == nil || !isChargingCS(st.ChargerState) {
			return
		}
	}
	cp := *prev
	cp.IsRivianCharger, cp.RivianChargerKnown, cp.Network = isRivian, known, network
	m.lastSession[vehicleID] = &cp
}

// clearChargerAfterSession clears the charger once charging has stopped, unless a charge is still open: the recorder
// reads the charger when it closes that charge and then drops the whole session itself.
func (m *StateMonitor) clearChargerAfterSession(vehicleID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.lastSession[vehicleID]
	if prev == nil || m.chargeBond[vehicleID] != "" {
		return
	}
	cp := *prev
	cp.IsRivianCharger, cp.RivianChargerKnown, cp.Network = false, false, ""
	m.lastSession[vehicleID] = &cp
}
