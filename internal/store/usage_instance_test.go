package store

import (
	"context"
	"math"
	"testing"
	"time"
)

// The instance totals sum every project's usage the way a project's totals sum one project's: each turn once, the same cost coverage, and
// the breakdowns across the projects, with the recent uncached input read out of the same rows.
func TestUsageInstanceTotalsSumAcrossProjects(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	record := func(turn Turn, agentID, id string, fields map[string]any) {
		t.Helper()
		if err := s.RecordTurnEvent(ctx, turn.ID, agentID, id, "usage", "", usageFrame(fields)); err != nil {
			t.Fatal(err)
		}
	}
	// Turn one reports twice (as pi does, once per model call): its figures are summed, and it is one turn.
	record(f.turn, f.agent.ID, "a1", map[string]any{"tokens_in": 10, "tokens_out": 2, "cost_estimate": 0.01, "model": "m1"})
	record(f.turn, f.agent.ID, "a2", map[string]any{"tokens_in": 5, "tokens_out": 1, "cost_estimate": 0.005, "model": "m1"})
	// A second project with its own room, agent (another harness) and turn.
	second, err := s.CreateProject(ctx, Project{Name: "Second", Folder: "/tmp/second"})
	if err != nil {
		t.Fatal(err)
	}
	secondRoom, err := s.CreateRoom(ctx, Room{ProjectID: second.ID, Kind: "task", Title: "Second", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_second',?, 'mch_test','/tmp/second/checkout')`, second.ID); err != nil {
		t.Fatal(err)
	}
	secondAgent, err := s.CreateAgent(ctx, Agent{
		Slug: "helper", ProjectID: second.ID, RoleID: "role_test", Tool: "claude",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test",
		CheckoutID: "chk_second", KeyHash: "hash", CreatedBy: "usr_test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_second',?,0,'fresh_with_history','now')`, secondAgent.ID); err != nil {
		t.Fatal(err)
	}
	secondTurn, err := s.RecordTurn(ctx, Turn{AgentID: secondAgent.ID, SessionID: "ses_second", Generation: 0, RoomID: secondRoom.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	record(secondTurn, secondAgent.ID, "b1", map[string]any{"tokens_in": 100, "tokens_out": 20, "cost_estimate": 1.0, "model": "m2"})
	// A third turn in the first project ended twenty minutes ago: inside the 60-minute window, outside the 15-minute one, and without a cost.
	three := nextTurn(t, s, f, "ses_test", 0)
	record(three, f.agent.ID, "c1", map[string]any{"tokens_in": 500, "tokens_out": 50, "model": "m3", "partial": true})
	old := time.Now().UTC().Add(-20 * time.Minute).Format(timestampLayout)
	if _, err := s.db.Exec(`UPDATE usage_record SET created_at=? WHERE source_event_id='c1'`, old); err != nil {
		t.Fatal(err)
	}

	near := func(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-9 }
	week, err := s.UsageInstanceTotals(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if week.Scope != "instance" || week.Turns != 3 || week.TurnsWithCost != 2 || week.CostCoverage != "partial" || !week.Partial {
		t.Fatalf("7d totals: %+v", week)
	}
	if week.TokensIn == nil || *week.TokensIn != 615 || week.TokensOut == nil || *week.TokensOut != 73 || !near(week.Cost, 1.015) {
		t.Fatalf("7d figures: %+v", week)
	}
	if len(week.ByProject) != 2 || week.ByProject[0].Label != "Second" || !near(week.ByProject[0].Cost, 1.0) || week.ByProject[1].Label != f.project.Name || !near(week.ByProject[1].Cost, 0.015) {
		t.Fatalf("by project: %+v (want %q first)", week.ByProject, f.project.Name)
	}
	if len(week.ByRole) != 1 || week.ByRole[0].Label != "worker" || week.ByRole[0].Agents != 2 || week.ByRole[0].Turns != 3 {
		t.Fatalf("by role: %+v", week.ByRole)
	}
	if len(week.ByModel) != 3 || week.ByModel[0].Key != "m2" || !near(week.ByModel[0].Cost, 1.0) || week.ByModel[1].Key != "m1" || !near(week.ByModel[1].Cost, 0.015) || week.ByModel[2].Key != "m3" || week.ByModel[2].Cost != nil {
		t.Fatalf("by model: %+v", week.ByModel)
	}
	if len(week.ByHarness) != 2 || week.ByHarness[0].Label != "claude" || !near(week.ByHarness[0].Cost, 1.0) || week.ByHarness[0].Turns != 1 || week.ByHarness[1].Label != "codex" || !near(week.ByHarness[1].Cost, 0.015) || week.ByHarness[1].Turns != 2 {
		t.Fatalf("by harness: %+v", week.ByHarness)
	}
	if len(week.TopAgents) != 2 || week.TopAgents[0].Label != "helper@Second" || !near(week.TopAgents[0].Cost, 1.0) || week.TopAgents[1].Label != "worker@"+f.project.Name || !near(week.TopAgents[1].Cost, 0.015) {
		t.Fatalf("top agents: %+v", week.TopAgents)
	}
	// The recent windows: the 20-minute-old turn is outside the 15-minute one and inside the 60-minute one, and the cost column stays out.
	if len(week.RecentInput) != 2 || week.RecentInput[0].Minutes != 15 || week.RecentInput[1].Minutes != 60 {
		t.Fatalf("recent windows: %+v", week.RecentInput)
	}
	fifteen := week.RecentInput[0].Models
	if len(fifteen) != 2 || fifteen[0].Label != "m2" || fifteen[0].TokensIn == nil || *fifteen[0].TokensIn != 100 || fifteen[1].Label != "m1" || fifteen[1].TokensIn == nil || *fifteen[1].TokensIn != 15 {
		t.Fatalf("15-minute models: %+v", fifteen)
	}
	if fifteen[0].Cost != nil || fifteen[0].TokensOut != nil {
		t.Fatalf("the recent windows carry no cost or output: %+v", fifteen[0])
	}
	sixty := week.RecentInput[1].Models
	if len(sixty) != 3 || sixty[0].Label != "m3" || sixty[0].TokensIn == nil || *sixty[0].TokensIn != 500 || sixty[1].Label != "m2" || sixty[2].Label != "m1" {
		t.Fatalf("60-minute models: %+v", sixty)
	}
	// The same rows read by range. `today` starts at local midnight, so the twenty-minute-old fixture can fall before it;
	// anchor the rows at today's start instead and read the range from that same instant, retrying if the day rolls over.
	var today UsageInstanceTotals
	var start time.Time
	for {
		start, _, _ = localUsageDay(time.Now())
		anchor := start.Add(time.Minute).UTC().Format(timestampLayout)
		if _, err := s.db.Exec(`UPDATE usage_record SET created_at=? WHERE source_event_id IN ('a1','a2','b1','c1')`, anchor); err != nil {
			t.Fatal(err)
		}
		today, err = s.UsageInstanceTotals(ctx, "today")
		if err != nil {
			t.Fatal(err)
		}
		after, _, _ := localUsageDay(time.Now())
		if after.Equal(start) {
			break
		}
	}
	if today.Turns != 3 || today.Since != start.UTC().Format(timestampLayout) {
		t.Fatalf("today: %+v", today)
	}
	all, err := s.UsageInstanceTotals(ctx, "all")
	if err != nil || all.Turns != 3 || all.Since != "" {
		t.Fatalf("all: %+v %v", all, err)
	}
	if _, err := s.UsageInstanceTotals(ctx, "year"); err == nil {
		t.Fatal("an unknown range was accepted")
	}
}

// An instance with nothing recorded: zero turns, unknown cost, empty lists (never null), and no recent window holds a model.
func TestUsageInstanceTotalsEmpty(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	out, err := s.UsageInstanceTotals(context.Background(), "all")
	if err != nil {
		t.Fatal(err)
	}
	if out.Turns != 0 || out.CostCoverage != "unknown" || out.Cost != nil || out.TokensIn != nil || out.Partial {
		t.Fatalf("empty totals: %+v", out)
	}
	for name, list := range map[string][]UsageGroup{"by_project": out.ByProject, "by_role": out.ByRole, "by_model": out.ByModel, "by_harness": out.ByHarness, "top_agents": out.TopAgents} {
		if list == nil || len(list) != 0 {
			t.Fatalf("%s: %+v", name, list)
		}
	}
	if len(out.RecentInput) != 2 || out.RecentInput[0].Minutes != 15 || out.RecentInput[1].Minutes != 60 || len(out.RecentInput[0].Models) != 0 || len(out.RecentInput[1].Models) != 0 {
		t.Fatalf("recent windows: %+v", out.RecentInput)
	}
}

// A model whose rows reported no input stays out of the recent windows, though the range's own by_model keeps it.
func TestUsageInstanceTotalsRecentInputOmitsUnreported(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "only-out", "usage", "", usageFrame(map[string]any{"tokens_out": 5, "model": "m9"})); err != nil {
		t.Fatal(err)
	}
	out, err := s.UsageInstanceTotals(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.ByModel) != 1 || out.ByModel[0].Key != "m9" || out.ByModel[0].TokensIn != nil {
		t.Fatalf("by model: %+v", out.ByModel)
	}
	for _, window := range out.RecentInput {
		if len(window.Models) != 0 {
			t.Fatalf("%d-minute models: %+v", window.Minutes, window.Models)
		}
	}
}
