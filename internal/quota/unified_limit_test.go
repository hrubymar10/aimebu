package quota

import (
	"context"
	"testing"
	"time"
)

func TestUnifiedLimitDecision(t *testing.T) {
	a := okObs("a", 80, 20)
	b := okObs("b", 10, 10)
	for _, tc := range []struct {
		name                  string
		enabled               bool
		backup                Obs
		session, weekly       float64
		wantGuard, wantAction string
	}{
		{"switch on", true, b, 80, 80, GuardLimitReached, ActionSwitch},
		{"switch off", false, b, 80, 80, GuardLimitReached, ActionIdle},
		{"no usable backup", true, okObs("b", 90, 90), 80, 80, GuardLimitReached, ActionStay},
		{"zero means unlimited", false, b, 0, 0, GuardOK, ActionIdle},
		{"session only", false, b, 80, 0, GuardLimitReached, ActionIdle},
		{"weekly only", false, b, 0, 20, GuardLimitReached, ActionIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit := Limit{Name: "a", SessionMax: tc.session, WeeklyMax: tc.weekly}
			if result := EvaluateLimit(a, limit); result.State != tc.wantGuard {
				t.Fatalf("guard = %+v, want %s", result, tc.wantGuard)
			}
			cfg := Config{Enabled: tc.enabled, Profiles: []Limit{limit, {Name: "b", SessionMax: 80, WeeklyMax: 80}}}
			result := Decide(Input{Tool: ToolClaude, Config: cfg, Profiles: []Obs{a, tc.backup}, Active: "a", Migrated: true, Now: time.Now()})
			if result.Decision.Action != tc.wantAction {
				t.Fatalf("action=%s reason=%s", result.Decision.Action, result.Decision.Reason)
			}
		})
	}
	if err := (Config{Profiles: []Limit{{Name: "a", SessionMax: 99, WeeklyMax: 99}}, NewProfileLimit: 100}).Validate([]string{"a"}); err != nil {
		t.Fatalf("equal values and 100: %v", err)
	}
	if err := (Config{Profiles: []Limit{{Name: "a", SessionMax: 101, WeeklyMax: 0}}, NewProfileLimit: 100}).Validate([]string{"a"}); err == nil {
		t.Fatal("a bound above 100 was accepted")
	}
	missingWeekly := Obs{Name: "b", Status: "ok", Session: ptr(10), HasCredentials: true}
	if !usable(missingWeekly, Limit{Name: "b", SessionMax: 0, WeeklyMax: 0}, 0) {
		t.Fatal("a nil window with no limit made the profile unusable")
	}
}

func TestMigratedDefaultWithoutSavedOrderUsesCurrentProfiles(t *testing.T) {
	store := newMemStore()
	store.config[ToolClaude] = `{"new_profile_limit":77}`
	src := &fakeSource{obs: map[string]Observation{}, names: map[string][]string{ToolClaude: {"first", "later"}}}
	runner := NewRunner(store, src, nil, nil)
	cfg, saved, err := runner.ConfigForGuard(context.Background(), ToolClaude)
	if err != nil || saved || cfg.NewProfileLimit != 77 || len(cfg.Profiles) != 2 {
		t.Fatalf("template cfg=%+v saved=%t err=%v", cfg, saved, err)
	}
}

func TestAfterResetOrderUsesTheSingleAccountLimit(t *testing.T) {
	cfg := Config{NewProfileLimit: 75, Profiles: []Limit{{Name: "a", SessionMax: 90, WeeklyMax: 90}},
		AfterReset: &AfterReset{Profiles: []Limit{{Name: "a", SessionMax: 80, WeeklyMax: 80}, {Name: "b", SessionMax: 70, WeeklyMax: 70}}}}
	cfg.syncAfterResetLimits()
	if got := cfg.AfterReset.Profiles[0].SessionMax; got != 90 {
		t.Fatalf("after-reset kept a second editor value: %v", got)
	}
	if got := cfg.AccountLimit("b").SessionMax; got != 70 {
		t.Fatalf("after-reset-only account lost its limit: %v", got)
	}
}

func TestUnifiedLimitBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name        string
		session     float64
		observed    float64
		weeklyLimit float64
		weeklySeen  float64
		want        string
	}{
		{"zero unrestricted even at 100", 0, 100, 0, 100, GuardOK},
		{"99 under 100", 100, 99, 100, 99, GuardOK},
		{"at 100 exhausted", 100, 100, 100, 99, GuardLimitReached},
		{"99 reached at 99", 99, 99, 100, 99, GuardLimitReached},
		{"98 under 99", 99, 98, 100, 99, GuardOK},
		{"weekly at 100 exhausted", 100, 0, 100, 100, GuardLimitReached},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := Obs{Name: "a", Status: "ok", Session: ptr(tc.observed), Weekly: ptr(tc.weeklySeen), HasCredentials: true}
			got := EvaluateLimit(obs, Limit{Name: "a", SessionMax: tc.session, WeeklyMax: tc.weeklyLimit})
			if got.State != tc.want {
				t.Fatalf("limit (%v,%v) seen (%v,%v): guard=%+v want %s", tc.session, tc.weeklyLimit, tc.observed, tc.weeklySeen, got, tc.want)
			}
		})
	}
}
