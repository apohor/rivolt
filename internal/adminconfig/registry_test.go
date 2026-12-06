package adminconfig

import (
	"encoding/json"
	"errors"
	"testing"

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
		if !e.Editable && e.EditedAt == "" {
			t.Fatalf("%s is listed only, so it must say where it is edited", e.Name)
		}
		if e.Risk != RiskNormal && e.Risk != RiskHigh {
			t.Fatalf("%s: risk %q", e.Name, e.Risk)
		}
	}
	// Every flag the running code reads is in the registry.
	for _, n := range []string{flags.KillSwitchName, flags.TripPlannerEnabledName, flags.SignupCapName, flags.AICallCapName, flags.SleepSafeName,
		flags.WakeSafetyName, flags.StatementEmailName, flags.DCFCAutoNetworkName, flags.RivianReceiptsName, flags.LiveDestinationName, flags.InactiveAccountPurgeName} {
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
		{flags.KillSwitchName, `{"paused":true}`}, // not edited here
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
	if s := entry(t, flags.InactiveAccountPurgeName).Summary(json.RawMessage(`{"bogus":1}`)); s["malformed"] != true {
		t.Fatalf("malformed summary %v", s)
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
