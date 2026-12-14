package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/entitlements"
)

// The Pro-only model's phase fields: absent with the model off (an older client sees the same body), set per phase otherwise.
func TestPlanFromStatePhase(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	grace := now.Add(3 * 24 * time.Hour)
	body := func(st entitlements.State) map[string]any {
		raw, _ := json.Marshal(planFromState(st, true, now, now))
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	m := body(entitlements.State{})
	for _, k := range []string{"plan_phase", "plan_trial_grace_ends", "recording_paused"} {
		if _, ok := m[k]; ok {
			t.Errorf("model off: %s is in the body", k)
		}
	}
	m = body(entitlements.State{Pro: true, Source: entitlements.SourceTrial, PeriodEnd: &grace, Phase: entitlements.PhaseGrace, TrialGraceEnds: &grace})
	if m["plan"] != "pro" || m["plan_phase"] != "grace" || m["plan_trial_grace_ends"] == nil || m["recording_paused"] != nil {
		t.Errorf("grace: %v", m)
	}
	m = body(entitlements.State{Phase: entitlements.PhasePaused})
	if m["plan"] != "free" || m["plan_phase"] != "paused" || m["recording_paused"] != true {
		t.Errorf("paused: %v", m)
	}
}
