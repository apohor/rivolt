package adminconfig

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/flags"
)

func entry(t *testing.T, name string) Entry {
	t.Helper()
	e, ok := Find(name)
	if !ok {
		t.Fatalf("%s not registered", name)
	}
	return e
}

func TestRegistry_NamesAreUniqueAndEditableEntriesValidate(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Entries {
		if seen[e.Name] {
			t.Fatalf("%s registered twice", e.Name)
		}
		seen[e.Name] = true
		if e.Editable && (e.validate == nil || e.summary == nil) {
			t.Fatalf("%s is editable but has no check or summary", e.Name)
		}
		if e.Editable {
			if _, err := flags.Decode(e.Name, nil); err != nil {
				t.Fatalf("%s is editable but flags.Decode doesn't read it, so its effective state can't be shown: %v", e.Name, err)
			}
		}
		if !e.Editable && e.EditedAt == "" {
			t.Fatalf("%s is listed only, so it must say where it is edited", e.Name)
		}
		if e.Risk != RiskNormal && e.Risk != RiskHigh {
			t.Fatalf("%s: risk %q", e.Name, e.Risk)
		}
	}
	// Every flag the running code reads is in the registry.
	for _, n := range flags.Tracked {
		if !seen[n] {
			t.Fatalf("%s missing from the registry", n)
		}
	}
	if entry(t, flags.InactiveAccountPurgeName).Risk != RiskHigh {
		t.Fatal("the purge deletes accounts: high risk")
	}
}

const u1 = "11111111-1111-1111-1111-111111111111"
const u2 = "22222222-2222-2222-2222-222222222222"

func TestValidate_Canonical(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{flags.RivianReceiptsName, `{"users":[" ` + u2 + `","` + u1 + `","` + u2 + `"]}`, `{"users":["` + u1 + `","` + u2 + `"]}`},
		{flags.RivianReceiptsName, `{"all":true}`, `{"all":true}`},
		{flags.RivianReceiptsName, `{}`, `{}`},
		{flags.DCFCAutoNetworkName, `{"all":false,"users":[]}`, `{}`},
		{flags.SleepSafeName, `{"all":true,"except":["01-2","01-1"]}`, `{"all":true,"except":["01-1","01-2"]}`},
		{flags.SleepSafeName, `{"vehicles":["01-000000001"]}`, `{"vehicles":["01-000000001"]}`},
		{flags.WakeSafetyName, `{"capture_off":{"all":true},"hold_check_every":"5m","hold_max":""}`,
			`{"capture_off":{"all":true},"rest_quiet":{},"hold_asleep":{},"hold_check_every":"5m0s"}`},
		{flags.InactiveAccountPurgeName, `{"dry_run":true}`, `{"dry_run":true}`},
		{flags.InactiveAccountPurgeName, `{"users":["` + u1 + `"]}`, `{"users":["` + u1 + `"]}`},
	}
	for _, c := range cases {
		got, err := entry(t, c.name).Validate(json.RawMessage(c.in))
		if err != nil {
			t.Fatalf("%s %s: %v", c.name, c.in, err)
		}
		if string(got) != c.want {
			t.Fatalf("%s %s:\n got %s\nwant %s", c.name, c.in, got, c.want)
		}
	}
}

func TestValidate_Refuses(t *testing.T) {
	cases := []struct{ name, in string }{
		{flags.RivianReceiptsName, `{"user":["` + u1 + `"]}`},             // typo: unknown field
		{flags.RivianReceiptsName, `{"users":["bob"]}`},                   // not a uuid
		{flags.RivianReceiptsName, `{"all":true,"users":["` + u1 + `"]}`}, // both
		{flags.RivianReceiptsName, `[]`},
		{flags.RivianReceiptsName, `{} {}`},
		{flags.SleepSafeName, `{"all":true,"vehicles":["01-1"]}`},
		{flags.SleepSafeName, `{"vehicles":["01 1"]}`},
		{flags.WakeSafetyName, `{"hold_check_every":"30s"}`}, // under the 1m floor
		{flags.WakeSafetyName, `{"hold_max":"3h"}`},          // over the 2h cap
		{flags.WakeSafetyName, `{"hold_max":"soon"}`},
		{flags.WakeSafetyName, `{"capture_off":{"everyone":true}}`},
		{flags.InactiveAccountPurgeName, `{"dryrun":true}`},
		{flags.KillSwitchName, `{"paused":true,"actor":5}`}, // actor is accepted only as the old route wrote it, a string
	}
	for _, c := range cases {
		if _, err := entry(t, c.name).Validate(json.RawMessage(c.in)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s %s: want ErrInvalid, got %v", c.name, c.in, err)
		}
	}
}

func TestSummary_CountsNotLists(t *testing.T) {
	s := entry(t, flags.RivianReceiptsName).Summary(json.RawMessage(`{"users":["` + u1 + `","` + u2 + `"]}`))
	if s["all"] != false || s["users_count"] != 2 || len(s) != 2 {
		t.Fatalf("audience summary %v", s)
	}
	s = entry(t, flags.SleepSafeName).Summary(nil) // no row stored
	if s["all"] != false || s["vehicles_count"] != 0 {
		t.Fatalf("empty vehicle set summary %v", s)
	}
	s = entry(t, flags.WakeSafetyName).Summary(json.RawMessage(`{"hold_asleep":{"vehicles":["01-1","01-2"]},"hold_max":"1h"}`))
	if s["hold_asleep_count"] != 2 || s["hold_max"] != "1h0m0s" || len(s) > 8 {
		t.Fatalf("wake summary %v", s)
	}
	// An unknown key is ignored by the running code, so the summary is the
	// value as read, not "malformed".
	if s := entry(t, flags.InactiveAccountPurgeName).Summary(json.RawMessage(`{"bogus":1}`)); s["malformed"] != nil || s["all"] != false || s["dry_run"] != false {
		t.Fatalf("unknown-key summary %v", s)
	}
	// Only a value that doesn't decode at all (the code reads it as off) is malformed.
	for _, in := range []string{`{"all":"yes"}`, `[1]`, `not json`} {
		if s := entry(t, flags.InactiveAccountPurgeName).Summary(json.RawMessage(in)); s["malformed"] != true || len(s) != 1 {
			t.Fatalf("malformed summary of %s: %v", in, s)
		}
	}
}

// What the admin site shows must match what the code does: the lenient read
// (flags.Decode) decides on or off, and the strict check only warns.
func TestEffective_MatchesTheRunningCode(t *testing.T) {
	cases := []struct {
		name, in  string
		on        func(v any) bool // the effective state, as the code would act on it
		warn      string           // a substring of the one warning; "" for none
		malformed bool
	}{
		{flags.RivianReceiptsName, `{"all":true,"note":"x"}`, func(v any) bool { return v.(flags.AudienceState).Enabled(u1) }, `"note"`, false},
		{flags.DCFCAutoNetworkName, `{"users":["` + u1 + `"],"extra":[1]}`, func(v any) bool { return v.(flags.AudienceState).Enabled(u1) }, `"extra"`, false},
		{flags.InactiveAccountPurgeName, `{"all":true,"note":"x"}`, func(v any) bool { return v.(flags.InactivePurgeState).Enabled(u1) }, `"note"`, false},
		{flags.InactiveAccountPurgeName, `{"all":true,"dry_run":true}`, func(v any) bool { return v.(flags.InactivePurgeState).Enabled(u1) }, "", false},
		{flags.SleepSafeName, `{"all":true,"vehicles":["01-000000001"]}`, func(v any) bool { return v.(flags.SleepSafeState).Covers("01-000000002") }, "cannot be combined", false},
		{flags.WakeSafetyName, `{"hold_asleep":{"all":true},"hold_max":"3h"}`, func(v any) bool {
			w := v.(flags.WakeSafetyState)
			return w.HoldAsleep.Covers("01-000000001") && w.MaxHold() == 2*time.Hour
		}, "hold_max", false},
		{flags.RivianReceiptsName, `{"all":"yes"}`, func(v any) bool { return v.(flags.AudienceState).Enabled(u1) }, "", true},
	}
	for _, c := range cases {
		e := entry(t, c.name)
		v, malformed := e.Effective(json.RawMessage(c.in))
		if malformed != c.malformed {
			t.Errorf("%s %s: malformed = %v, want %v", c.name, c.in, malformed, c.malformed)
		}
		// The code's own read of the same bytes.
		code, _ := flags.Decode(c.name, []byte(c.in))
		if want := !c.malformed && c.on(code); c.on(v) != want {
			t.Errorf("%s %s: shown on = %v, code reads on = %v", c.name, c.in, c.on(v), want)
		}
		w := e.Warnings(json.RawMessage(c.in))
		if c.warn == "" && !c.malformed && len(w) != 0 {
			t.Errorf("%s %s: warnings %v, want none", c.name, c.in, w)
		}
		if c.warn != "" && (len(w) != 1 || !strings.Contains(w[0], c.warn)) {
			t.Errorf("%s %s: warnings %v, want one naming %s", c.name, c.in, w, c.warn)
		}
	}
	if s := entry(t, flags.WakeSafetyName).Summary(json.RawMessage(`{"hold_max":"3h"}`)); s["hold_max"] != "2h0m0s" {
		t.Errorf("clamped duration summarizes as %v, want 2h0m0s (what the code applies)", s["hold_max"])
	}
}

func TestReferences(t *testing.T) {
	e := entry(t, flags.WakeSafetyName)
	v, err := e.Validate(json.RawMessage(`{"capture_off":{"all":true,"except":["01-9"]},"hold_asleep":{"vehicles":["01-1"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	r := e.References(v)
	if len(r.Users) != 0 || len(r.Vehicles) != 2 {
		t.Fatalf("refs %+v", r)
	}
	r = entry(t, flags.DCFCAutoNetworkName).References(json.RawMessage(`{"users":["` + u1 + `"]}`))
	if len(r.Users) != 1 || r.Users[0] != u1 {
		t.Fatalf("refs %+v", r)
	}
}

// The six flags that had their own admin routes are registry settings now: each takes the value its old route wrote,
// minus the actor (updated_by keeps who), and refuses what the old route would have stored wrong.
func TestFormerlyOwnPageFlags(t *testing.T) {
	ok := []struct{ name, in, want string }{
		{flags.KillSwitchName, `{"paused":true,"reason":"  Rivian is blocking us "}`, `{"paused":true,"reason":"Rivian is blocking us"}`},
		{flags.KillSwitchName, `{"paused":false,"actor":"` + u1 + `"}`, `{"paused":false}`},
		{flags.TripPlannerEnabledName, `{"enabled":true,"actor":"admin"}`, `{"enabled":true}`},
		{flags.SignupCapName, `{"limit":150}`, `{"limit":150}`},
		{flags.SignupCapName, `{"limit":0,"actor":"admin"}`, `{"limit":0}`},
		{flags.AICallCapName, `{"daily_limit":200}`, `{"daily_limit":200}`},
		{flags.StatementEmailName, `{"users":["` + u1 + `"],"actor":"admin"}`, `{"users":["` + u1 + `"]}`},
		{flags.LiveDestinationName, `{"all":true}`, `{"all":true}`},
	}
	for _, c := range ok {
		e := entry(t, c.name)
		if !e.Editable || e.EditedAt != "" {
			t.Fatalf("%s: editable here, with no other page", c.name)
		}
		got, err := e.Validate(json.RawMessage(c.in))
		if err != nil {
			t.Fatalf("%s %s: %v", c.name, c.in, err)
		}
		if string(got) != c.want {
			t.Fatalf("%s %s:\n got %s\nwant %s", c.name, c.in, got, c.want)
		}
		// What it stores decodes to the same state the running code reads.
		if _, err := flags.Decode(c.name, got); err != nil {
			t.Fatalf("%s: stored value doesn't decode: %v", c.name, err)
		}
		if w := e.Warnings(json.RawMessage(c.in)); len(w) != 0 {
			t.Fatalf("%s %s: a value the old route wrote must not warn: %v", c.name, c.in, w)
		}
	}
	bad := []struct{ name, in, msg string }{
		{flags.KillSwitchName, `{}`, "paused is required"},
		{flags.KillSwitchName, `{"paused":"yes"}`, "cannot unmarshal"},
		{flags.KillSwitchName, `{"paused":true,"reason":"` + strings.Repeat("x", 201) + `"}`, "longer than 200"},
		{flags.KillSwitchName, `{"paused":true,"until":"5m"}`, "unknown field"},
		{flags.TripPlannerEnabledName, `{}`, "enabled is required"},
		{flags.SignupCapName, `{"limit":-1}`, "between 0 and"},
		{flags.SignupCapName, `{"limit":1.5}`, "whole number"},
		{flags.SignupCapName, `{"limit":null}`, "not null"},
		{flags.AICallCapName, `{"daily_limit":null}`, "not null"},
		{flags.SignupCapName, `{"limit":10000000}`, "between 0 and"},
		{flags.SignupCapName, `{"cap":5}`, "unknown field"},
		{flags.AICallCapName, `{}`, "daily_limit is required"},
		{flags.StatementEmailName, `{"all":true,"users":["` + u1 + `"]}`, "cannot be combined"},
	}
	for _, c := range bad {
		_, err := entry(t, c.name).Validate(json.RawMessage(c.in))
		if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.msg) {
			t.Fatalf("%s %s: want %q, got %v", c.name, c.in, c.msg, err)
		}
	}
	// The audit log keeps switches and numbers, never the reason text or the user list.
	if got := entry(t, flags.KillSwitchName).Summary(json.RawMessage(`{"paused":true,"reason":"secret"}`)); len(got) != 1 || got["paused"] != true {
		t.Fatalf("kill switch summary: %v", got)
	}
	if got := entry(t, flags.SignupCapName).Summary(json.RawMessage(`{"limit":150}`)); got["limit"] != 150 {
		t.Fatalf("signup cap summary: %v", got)
	}
	if got := entry(t, flags.AICallCapName).Summary(json.RawMessage(`{"daily_limit":200}`)); got["daily_limit"] != 200 {
		t.Fatalf("ai cap summary: %v", got)
	}
}
