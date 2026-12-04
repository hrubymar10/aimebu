package quota

import (
	"context"
	"testing"
)

type unifiedNoticeStore struct {
	fakeSettings
	seen map[string]bool
}

func (s *unifiedNoticeStore) ReachQuotaLimit(_ context.Context, tool, profile string) (bool, error) {
	key := tool + "/" + profile
	if s.seen[key] {
		return false, nil
	}
	s.seen[key] = true
	return true, nil
}
func (s *unifiedNoticeStore) ClearQuotaLimit(_ context.Context, tool, profile string) error {
	delete(s.seen, tool+"/"+profile)
	return nil
}

func TestUnifiedGuardNoticeSurvivesRestartAndRearms(t *testing.T) {
	store := &unifiedNoticeStore{fakeSettings: fakeSettings{m: map[string]string{}}, seen: map[string]bool{}}
	src := &fakeSource{obs: map[string]Observation{}, names: map[string][]string{ToolClaude: {"a"}}}
	config := Config{NewProfileLimit: 75, Profiles: []Limit{{Name: "a", SessionMax: 80, WeeklyMax: 80}}}
	events := &fakeEvents{}
	hold := &fakeHold{held: map[string]string{}}
	start := func() *Guard {
		g := NewGuard(store, src, hold, events)
		g.SetLimits(func(context.Context, string) (Config, error) { return config, nil })
		return g
	}
	g := start()
	observe := func(o Observation) { src.set(ToolClaude, o); g.Evaluate(context.Background()) }
	observe(Observation{Active: "a", Profiles: []Obs{okObs("a", 80, 10)}, Ready: true})
	if len(events.events) != 1 || events.events[0]["kind"] != "limit_guard_reached" || hold.held[ToolClaude] == "" {
		t.Fatalf("first edge: events=%v hold=%v", events.events, hold.held)
	}
	observe(Observation{Active: "a", Profiles: []Obs{okObs("a", 90, 10)}, Ready: true})
	g = start() // the marker in the store survives the guard process
	observe(Observation{Active: "a", Profiles: []Obs{okObs("a", 90, 10)}, Ready: true})
	if len(events.events) != 1 {
		t.Fatalf("repeated after restart: %v", events.events)
	}
	observe(Observation{Active: "a", Profiles: []Obs{okObs("a", 10, 10)}, Ready: true})
	if hold.held[ToolClaude] != "" {
		t.Fatalf("below limit remains held: %v", hold.held)
	}
	observe(Observation{Active: "a", Profiles: []Obs{okObs("a", 80, 10)}, Ready: true})
	if len(events.events) != 2 {
		t.Fatalf("new window cycle did not notify: %v", events.events)
	}
	config.Profiles[0].SessionMax = 95 // raising the limit clears the reached episode
	observe(Observation{Active: "a", Profiles: []Obs{okObs("a", 80, 10)}, Ready: true})
	if hold.held[ToolClaude] != "" {
		t.Fatalf("raised limit remains held: %v", hold.held)
	}
	observe(Observation{Active: "a", Profiles: []Obs{okObs("a", 95, 10)}, Ready: true})
	if len(events.events) != 3 {
		t.Fatalf("raised limit did not re-arm notice: %v", events.events)
	}
	// An implicit profile has no switcher row; the new-account default applies.
	observe(Observation{Solo: &Obs{Name: "local", Status: "ok", Session: ptr(75), Weekly: ptr(1)}, Ready: true})
	if len(events.events) != 4 || events.events[3]["profile"] != "local" {
		t.Fatalf("solo default: %v", events.events)
	}
}
