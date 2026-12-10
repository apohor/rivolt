// Package adminconfig is the admin site's registry of runtime settings: the
// operator flags that change behaviour without a deploy. Each entry says what
// the setting is, who it affects, how risky a change is, and how a new value
// is checked. The admin API lists the registry with current values and edits
// the entries marked editable through one audited, version-checked route, so
// a flag that used to be flipped over psql gets a form by adding an entry
// here.
//
// Deploy-time configuration (environment, Helm values) is not here: it stays
// in Git.
package adminconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/flags"
)

// Risk is how carefully a change must be confirmed.
type Risk string

const (
	// RiskNormal changes are confirmed by reviewing the before and after.
	RiskNormal Risk = "normal"
	// RiskHigh changes (they delete data, stop service or cost money) also
	// need the setting's name typed as confirmation.
	RiskHigh Risk = "high"
)

// Shape names the value's form, so the admin UI can pick an editor.
type Shape string

const (
	ShapeAudience      Shape = "audience"       // {"all": bool, "users": [uuid]}
	ShapeVehicleSet    Shape = "vehicle_set"    // {"all": bool, "vehicles": [id], "except": [id]}
	ShapeWakeSafety    Shape = "wake_safety"    // three vehicle sets and two durations
	ShapeInactivePurge Shape = "inactive_purge" // {"dry_run": bool, "all": bool, "users": [uuid]}
	ShapeKillSwitch    Shape = "kill_switch"    // {"paused": bool, "reason": string}
	ShapeSwitch        Shape = "switch"         // {"enabled": bool}
	ShapeLimit         Shape = "limit"          // {"<field>": int}; the field is the entry's LimitField
	ShapeOther         Shape = "other"          // listed only; edited on its own page
)

// Entry is one registered setting.
type Entry struct {
	Name        string `json:"name"` // flags.name
	Label       string `json:"label"`
	Group       string `json:"group"`
	Description string `json:"description"`
	Affects     string `json:"affects"` // users, vehicles, everyone
	Risk        Risk   `json:"risk"`
	Shape       Shape  `json:"shape"`
	// Editable: changed through the registry's route. False: listed with its
	// value, and edited on the page that already owns it (EditedAt).
	Editable bool   `json:"editable"`
	EditedAt string `json:"edited_at,omitempty"`
	// LimitField names the one number of a ShapeLimit value ("limit", "daily_limit"); Min is its smallest allowed value.
	LimitField string `json:"limit_field,omitempty"`
	LimitMin   *int   `json:"limit_min,omitempty"`
	// AuditAs: the name this setting's changes are audited under ("flag.<AuditAs>", target id AuditAs), when it
	// differs from Name. Settings that had their own page keep the name that page audited under, so the audit
	// filters and "Changed by" find every change, old and new.
	AuditAs string `json:"-"`

	validate func(raw json.RawMessage) (any, error)
	summary  func(v any) map[string]any
}

// AuditName is the name this setting's changes are audited under: AuditAs, or else Name.
func (e Entry) AuditName() string {
	if e.AuditAs != "" {
		return e.AuditAs
	}
	return e.Name
}

// Entries is the registry, in display order.
var Entries = []Entry{
	{Name: flags.KillSwitchName, Label: "Rivian kill switch", Group: "Service", Affects: "everyone", Risk: RiskHigh, Shape: ShapeKillSwitch, Editable: true, AuditAs: "kill_switch",
		Description: "Pauses every call to Rivian for every user. A value that doesn't decode keeps each pod on the last value it read.",
		validate:    killSwitch, summary: killSwitchSummary},
	{Name: flags.TripPlannerEnabledName, Label: "Trip planner", Group: "Features", Affects: "everyone", Risk: RiskNormal, Shape: ShapeSwitch, Editable: true, AuditAs: "trip_planner",
		Description: "Shows the trip planner and serves its endpoints.",
		validate:    tripPlanner, summary: switchSummary},
	{Name: flags.SignupCapName, Label: "Signup cap", Group: "Accounts", Affects: "everyone", Risk: RiskNormal, Shape: ShapeLimit, Editable: true,
		LimitField: "limit", LimitMin: intp(0),
		Description: "How many accounts may exist. Zero blocks every new signup.",
		validate:    signupCap, summary: limitSummary("limit")},
	{Name: flags.AICallCapName, Label: "AI daily call cap", Group: "Cost", Affects: "users", Risk: RiskNormal, Shape: ShapeLimit, Editable: true,
		LimitField: "daily_limit", LimitMin: intp(0),
		Description: "AI calls one user may make per day. Zero means no cap.",
		validate:    aiCallCap, summary: limitSummary("daily_limit")},
	{Name: flags.StatementEmailName, Label: "Monthly statement email", Group: "Features", Affects: "users", Risk: RiskNormal, Shape: ShapeAudience, Editable: true, AuditAs: "statement_email",
		Description: "Who can be sent the monthly statement. Each user must also opt in.",
		validate:    audience, summary: audienceSummary},
	{Name: flags.LiveDestinationName, Label: "Live destination", Group: "Features", Affects: "users", Risk: RiskNormal, Shape: ShapeAudience, Editable: true,
		Description: "Users whose car's navigation destination is decoded and shown on the Now screen.",
		validate:    audience, summary: audienceSummary},

	{Name: flags.DCFCAutoNetworkName, Label: "DC fast charge network detection", Group: "Features", Affects: "users", Risk: RiskNormal, Shape: ShapeAudience, Editable: true,
		Description: "Detects the network of a DC fast charge and asks the user to confirm it.",
		validate:    audience, summary: audienceSummary},
	{Name: flags.RivianReceiptsName, Label: "Rivian charging receipts", Group: "Features", Affects: "users", Risk: RiskNormal, Shape: ShapeAudience, Editable: true,
		Description: "Syncs what Rivian billed per charge. Adds upstream calls for each user it covers.",
		validate:    audience, summary: audienceSummary},
	{Name: flags.SleepSafeName, Label: "Sleep-safe vehicles", Group: "Vehicles", Affects: "vehicles", Risk: RiskNormal, Shape: ShapeVehicleSet, Editable: true,
		Description: "Parks non-essential Rivian subscriptions while the car reports it is asleep.",
		validate:    vehicleSet, summary: vehicleSetSummary("")},
	{Name: flags.WakeSafetyName, Label: "Wake safety (battery drain experiment)", Group: "Vehicles", Affects: "vehicles", Risk: RiskNormal, Shape: ShapeWakeSafety, Editable: true,
		Description: "Experiment switches: drop capture topics, skip REST polls while asleep, hold the subscription while asleep.",
		validate:    wakeSafety, summary: wakeSafetySummary},
	{Name: flags.InactiveAccountPurgeName, Label: "Inactive account purge", Group: "Accounts", Affects: "users", Risk: RiskHigh, Shape: ShapeInactivePurge, Editable: true,
		Description: "Warns at day 90 and deletes at day 120 accounts that never connected a vehicle. Dry run only counts.",
		validate:    inactivePurge, summary: inactivePurgeSummary},
}

// Find returns the entry for name.
func Find(name string) (Entry, bool) {
	for _, e := range Entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// Names lists every registered flag name.
func Names() []string {
	out := make([]string, len(Entries))
	for i, e := range Entries {
		out[i] = e.Name
	}
	return out
}

// ErrInvalid wraps every validation failure (a 400).
var ErrInvalid = errors.New("invalid value")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Validate checks a new value for an editable entry and returns it in its
// canonical form (sorted, de-duplicated lists; empty fields left out).
func (e Entry) Validate(raw json.RawMessage) (json.RawMessage, error) {
	if !e.Editable || e.validate == nil {
		return nil, invalid("%s is not edited here", e.Name)
	}
	v, err := e.validate(raw)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", e.Name, err)
	}
	return out, nil
}

// Effective is the stored value as the running code reads it (flags.Decode:
// unknown keys ignored, durations clamped), so the admin site never shows a
// flag off that the code treats as on. malformed: the value doesn't decode at
// all, and the code reads the flag as off (the zero state is returned).
func (e Entry) Effective(raw json.RawMessage) (state any, malformed bool) {
	if e.validate == nil {
		return nil, false
	}
	v, err := flags.Decode(e.Name, raw)
	if v == nil {
		return nil, false
	}
	if ws, ok := v.(flags.WakeSafetyState); ok {
		ws.HoldCheckEvery, ws.HoldMax = ws.CheckEvery().String(), ws.MaxHold().String()
		v = ws
	}
	return v, err != nil
}

// Warnings are what the strict check (Validate) finds wrong with a stored
// value that the running code still reads: an unknown key, a duration out of
// bounds (clamped), all combined with a list. Empty when the value is clean
// or nothing is stored.
func (e Entry) Warnings(raw json.RawMessage) []string {
	if e.validate == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if _, err := e.validate(raw); err != nil {
		return []string{strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")}
	}
	return nil
}

// Summary is what the audit log keeps of a value: switches and counts, never
// the user or vehicle lists themselves. It describes the value as the running
// code reads it (Effective); one that doesn't decode at all reads as off and
// summarizes as {"malformed": true}.
func (e Entry) Summary(raw json.RawMessage) map[string]any {
	if e.summary == nil {
		return nil
	}
	v, malformed := e.Effective(raw)
	if v == nil {
		return nil
	}
	if malformed {
		return map[string]any{"malformed": true}
	}
	return e.summary(v)
}

// strict decodes raw into dst, refusing unknown fields and trailing data, so a
// typo is an error here instead of a silently-off flag.
func strict(raw json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return invalid("%v", err)
	}
	if dec.More() {
		return invalid("trailing data after the value")
	}
	return nil
}

const maxList = 500

func userList(field string, in []string) ([]string, error) {
	if len(in) > maxList {
		return nil, invalid("%s: at most %d entries", field, maxList)
	}
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		u, err := uuid.Parse(strings.TrimSpace(s))
		if err != nil {
			return nil, invalid("%s: %q is not a user id", field, s)
		}
		k := u.String()
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Rivian vehicle ids look like "01-000000001". Kept loose on purpose: the
// admin API also checks that each id is a vehicle Rivolt knows (References).
var vehicleIDRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z-]{2,40}$`)

func vehicleList(field string, in []string) ([]string, error) {
	if len(in) > maxList {
		return nil, invalid("%s: at most %d entries", field, maxList)
	}
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if !vehicleIDRe.MatchString(s) {
			return nil, invalid("%s: %q is not a Rivian vehicle id", field, s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Refs are the user ids and vehicle ids a value names, for the caller to
// check against the database before it is saved.
type Refs struct {
	Users    []string
	Vehicles []string
}

// References lists the ids a canonical value (from Validate) names.
func (e Entry) References(canonical json.RawMessage) Refs {
	var r Refs
	if e.validate == nil {
		return r
	}
	v, err := e.validate(canonical)
	if err != nil {
		return r
	}
	switch st := v.(type) {
	case flags.AudienceState:
		r.Users = st.Users
	case flags.InactivePurgeState:
		r.Users = st.Users
	case flags.SleepSafeState:
		r.Vehicles = append(append(r.Vehicles, st.Vehicles...), st.Except...)
	case flags.WakeSafetyState:
		for _, vs := range []flags.VehicleSet{st.CaptureOff, st.RestQuiet, st.HoldAsleep} {
			r.Vehicles = append(append(r.Vehicles, vs.Vehicles...), vs.Except...)
		}
	}
	return r
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func audience(raw json.RawMessage) (any, error) {
	var st flags.AudienceState
	if err := strict(raw, &st); err != nil {
		return nil, err
	}
	users, err := userList("users", st.Users)
	if err != nil {
		return nil, err
	}
	if st.All && len(users) > 0 {
		return nil, invalid("all and users cannot be combined")
	}
	return flags.AudienceState{All: st.All, Users: nilIfEmpty(users)}, nil
}

func audienceSummary(v any) map[string]any {
	st := v.(flags.AudienceState)
	return map[string]any{"all": st.All, "users_count": len(st.Users)}
}

func cleanVehicleSet(prefix string, in flags.VehicleSet) (flags.VehicleSet, error) {
	vs, err := vehicleList(prefix+"vehicles", in.Vehicles)
	if err != nil {
		return flags.VehicleSet{}, err
	}
	ex, err := vehicleList(prefix+"except", in.Except)
	if err != nil {
		return flags.VehicleSet{}, err
	}
	if in.All && len(vs) > 0 {
		return flags.VehicleSet{}, invalid("%sall and %svehicles cannot be combined (use except)", prefix, prefix)
	}
	return flags.VehicleSet{All: in.All, Vehicles: nilIfEmpty(vs), Except: nilIfEmpty(ex)}, nil
}

func vehicleSet(raw json.RawMessage) (any, error) {
	var st flags.SleepSafeState
	if err := strict(raw, &st); err != nil {
		return nil, err
	}
	out, err := cleanVehicleSet("", flags.VehicleSet(st))
	if err != nil {
		return nil, err
	}
	return flags.SleepSafeState(out), nil
}

func setSummary(prefix string, v flags.VehicleSet) map[string]any {
	return map[string]any{prefix + "all": v.All, prefix + "vehicles_count": len(v.Vehicles), prefix + "except_count": len(v.Except)}
}

func vehicleSetSummary(prefix string) func(any) map[string]any {
	return func(v any) map[string]any { return setSummary(prefix, flags.VehicleSet(v.(flags.SleepSafeState))) }
}

// Duration bounds, as flags.WakeSafetyState clamps them.
var holdBounds = map[string][2]time.Duration{
	"hold_check_every": {time.Minute, 15 * time.Minute},
	"hold_max":         {5 * time.Minute, 2 * time.Hour},
}

func duration(field, s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil // the default
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return "", invalid("%s: %q is not a duration like 5m", field, s)
	}
	b := holdBounds[field]
	if d < b[0] || d > b[1] {
		return "", invalid("%s: must be between %s and %s", field, b[0], b[1])
	}
	return d.String(), nil
}

func wakeSafety(raw json.RawMessage) (any, error) {
	var st flags.WakeSafetyState
	if err := strict(raw, &st); err != nil {
		return nil, err
	}
	var err error
	out := flags.WakeSafetyState{}
	if out.CaptureOff, err = cleanVehicleSet("capture_off.", st.CaptureOff); err != nil {
		return nil, err
	}
	if out.RestQuiet, err = cleanVehicleSet("rest_quiet.", st.RestQuiet); err != nil {
		return nil, err
	}
	if out.HoldAsleep, err = cleanVehicleSet("hold_asleep.", st.HoldAsleep); err != nil {
		return nil, err
	}
	if out.HoldCheckEvery, err = duration("hold_check_every", st.HoldCheckEvery); err != nil {
		return nil, err
	}
	if out.HoldMax, err = duration("hold_max", st.HoldMax); err != nil {
		return nil, err
	}
	return out, nil
}

// Always 8 keys: the audit log keeps 20 per row, and a row holds the
// before and the after.
func wakeSafetySummary(v any) map[string]any {
	st := v.(flags.WakeSafetyState)
	m := map[string]any{}
	for name, vs := range map[string]flags.VehicleSet{"capture_off": st.CaptureOff, "rest_quiet": st.RestQuiet, "hold_asleep": st.HoldAsleep} {
		m[name+"_all"] = vs.All
		m[name+"_count"] = len(vs.Vehicles)
	}
	// The durations as the code applies them (defaults filled in, clamped).
	m["hold_check_every"] = st.CheckEvery().String()
	m["hold_max"] = st.MaxHold().String()
	return m
}

func inactivePurge(raw json.RawMessage) (any, error) {
	var st flags.InactivePurgeState
	if err := strict(raw, &st); err != nil {
		return nil, err
	}
	users, err := userList("users", st.Users)
	if err != nil {
		return nil, err
	}
	if st.All && len(users) > 0 {
		return nil, invalid("all and users cannot be combined")
	}
	return flags.InactivePurgeState{DryRun: st.DryRun, All: st.All, Users: nilIfEmpty(users)}, nil
}

func inactivePurgeSummary(v any) map[string]any {
	st := v.(flags.InactivePurgeState)
	return map[string]any{"dry_run": st.DryRun, "all": st.All, "users_count": len(st.Users)}
}

func intp(n int) *int { return &n }

// maxReason bounds the kill switch's reason, which the admin site shows and the audit log keeps.
const maxReason = 200

func killSwitch(raw json.RawMessage) (any, error) {
	var st struct {
		Paused *bool  `json:"paused"`
		Reason string `json:"reason"`
		Actor  string `json:"actor"` // written by the old per-flag route; accepted and dropped (updated_by keeps who)
	}
	if err := strict(raw, &st); err != nil {
		return nil, err
	}
	if st.Paused == nil {
		return nil, invalid("paused is required (true or false)")
	}
	reason := strings.TrimSpace(st.Reason)
	if len([]rune(reason)) > maxReason {
		return nil, invalid("reason is longer than %d characters", maxReason)
	}
	return flags.KillSwitchState{Paused: *st.Paused, Reason: reason}, nil
}

func killSwitchSummary(v any) map[string]any {
	st := v.(flags.KillSwitchState)
	return map[string]any{"paused": st.Paused}
}

func tripPlanner(raw json.RawMessage) (any, error) {
	var st struct {
		Enabled *bool  `json:"enabled"`
		Actor   string `json:"actor"` // as for the kill switch
	}
	if err := strict(raw, &st); err != nil {
		return nil, err
	}
	if st.Enabled == nil {
		return nil, invalid("enabled is required (true or false)")
	}
	return flags.TripPlannerState{Enabled: *st.Enabled}, nil
}

func switchSummary(v any) map[string]any {
	return map[string]any{"enabled": v.(flags.TripPlannerState).Enabled}
}

// maxLimit keeps a typo (an extra zero or three) from reading as a deliberate number.
const maxLimit = 1_000_000

func limit(raw json.RawMessage, field string, min int) (int, error) {
	var m map[string]json.RawMessage
	if err := strict(raw, &m); err != nil {
		return 0, err
	}
	for k := range m {
		if k != field && k != "actor" { // actor: as for the kill switch
			return 0, invalid("unknown field %q (the value is {%q: number})", k, field)
		}
	}
	v, ok := m[field]
	if !ok {
		return 0, invalid("%s is required", field)
	}
	var n int
	// null would unmarshal as 0, which blocks every signup (signup cap) or lifts the cap (AI cap): never a default.
	if string(bytes.TrimSpace(v)) == "null" {
		return 0, invalid("%s must be a whole number, not null", field)
	}
	if err := json.Unmarshal(v, &n); err != nil {
		return 0, invalid("%s must be a whole number", field)
	}
	if n < min || n > maxLimit {
		return 0, invalid("%s must be between %d and %d", field, min, maxLimit)
	}
	return n, nil
}

func signupCap(raw json.RawMessage) (any, error) {
	n, err := limit(raw, "limit", 0)
	if err != nil {
		return nil, err
	}
	return flags.SignupCapState{Limit: n}, nil
}

func aiCallCap(raw json.RawMessage) (any, error) {
	n, err := limit(raw, "daily_limit", 0)
	if err != nil {
		return nil, err
	}
	return flags.AICallCapState{DailyLimit: n}, nil
}

func limitSummary(field string) func(any) map[string]any {
	return func(v any) map[string]any {
		switch st := v.(type) {
		case flags.SignupCapState:
			return map[string]any{field: st.Limit}
		case flags.AICallCapState:
			return map[string]any{field: st.DailyLimit}
		}
		return nil
	}
}
