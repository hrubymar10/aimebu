package store

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func TestDailyUsageLimitWarnsPausesAndContinuesOnce(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_owner','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AddProjectOwner(f.project.ID, "usr_owner") }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, timestamp(), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	cap := 10.0
	err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.UpdateUsageLimit(f.project.ID, "usr_owner", UsageLimitInput{CostMode: "custom", Cost: &cap, TurnMode: "none"}, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	addCost := func(id string, amount float64) {
		t.Helper()
		frame, _ := json.Marshal(map[string]any{"usage": map[string]any{"cost_estimate": amount}})
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, id, "usage", "", frame); err != nil {
			t.Fatal(err)
		}
	}
	addCost("use_8", 8)
	items, err := s.InboxForUser(ctx, "usr_owner")
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" {
		t.Fatalf("warning items=%+v err=%v", items, err)
	}
	addCost("use_2", 2)
	items, err = s.InboxForUser(ctx, "usr_owner")
	if err != nil || len(items) != 1 || items[0].Kind != "usage_limit" || len(items[0].Options) != 2 {
		t.Fatalf("limit items=%+v err=%v", items, err)
	}
	limit, err := s.UsageLimit(ctx, f.project.ID)
	if err != nil || limit.DailyCost != 10 || limit.DailyTurns != 1 || limit.CostCoverage != "known" || limit.EffectiveState != "paused" || limit.DayStart == "" || limit.TZ == "" {
		t.Fatalf("limit=%+v err=%v", limit, err)
	}
	control, err := s.ScopeControl(ctx, "project", f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.ControlScope("project", f.project.ID, "resume", "usr_owner", control.Rev)
		return err
	}); err != ErrInvalidTransition {
		t.Fatalf("manual Resume bypassed budget gate: %v", err)
	}
	decision, reused, err := s.DecideUsageLimit(ctx, items[0].ID, "usr_owner", "continue-1", "continue", int(items[0].Rev))
	if err != nil || reused || decision.Choice != "continue" {
		t.Fatalf("continue=%+v reused=%t err=%v", decision, reused, err)
	}
	_, reused, err = s.DecideUsageLimit(ctx, items[0].ID, "usr_owner", "continue-1", "continue", int(items[0].Rev))
	if err != nil || !reused {
		t.Fatalf("replay reused=%t err=%v", reused, err)
	}
	limit, err = s.UsageLimit(ctx, f.project.ID)
	if err != nil || limit.DailyCostCap == nil || *limit.DailyCostCap != 20 || limit.EffectiveState != "active" {
		t.Fatalf("raised limit=%+v err=%v", limit, err)
	}
	addCost("use_10", 10)
	items, err = s.InboxForUser(ctx, "usr_owner")
	if err != nil || len(items) != 1 || items[0].Kind != "usage_limit" || len(items[0].Options) != 1 {
		t.Fatalf("second limit items=%+v err=%v", items, err)
	}
	if _, _, err := s.DecideUsageLimit(ctx, items[0].ID, "usr_owner", "continue-2", "continue", int(items[0].Rev)); err == nil {
		t.Fatal("second Continue succeeded")
	}
	if _, _, err := s.DecideUsageLimit(ctx, items[0].ID, "usr_owner", "abandon-1", "abandon", int(items[0].Rev)); err != nil {
		t.Fatal(err)
	}
	control, err = s.ScopeControl(ctx, "project", f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.ControlScope("project", f.project.ID, "pause", "usr_owner", control.Rev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	previous := time.Now().In(time.Local).AddDate(0, 0, -1)
	oldStart, _, _ := localUsageDay(previous)
	currentStart, _, _ := localUsageDay(time.Now())
	if _, err := s.db.Exec(`UPDATE usage_limit_day SET day_start=? WHERE scope_kind='project' AND scope_id=? AND day_start=?`,
		oldStart.UTC().Format(timestampLayout), f.project.ID, currentStart.UTC().Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceUsageDays(ctx); err != nil {
		t.Fatal(err)
	}
	var gate string
	if err := s.db.QueryRow(`SELECT gate FROM project WHERE id=?`, f.project.ID).Scan(&gate); err != nil || gate != "paused" {
		t.Fatalf("rollover gate=%q err=%v", gate, err)
	}
}

func TestUnknownCostCountsTurnsAndUsesServerLocalDay(t *testing.T) {
	location, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	oldLocal := time.Local
	time.Local = location
	t.Cleanup(func() { time.Local = oldLocal })
	start, end, tz := localUsageDay(time.Date(2026, time.October, 25, 2, 30, 0, 0, time.UTC))
	if tz != "Europe/Berlin" || start.Format(time.RFC3339) != "2026-10-25T00:00:00+02:00" || end.Sub(start) != 25*time.Hour {
		t.Fatalf("local day=%s to %s tz=%s", start, end, tz)
	}
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_owner','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AddProjectOwner(f.project.ID, "usr_owner") }); err != nil {
		t.Fatal(err)
	}
	turnCap := int64(1)
	err = s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.UpdateUsageLimit(f.project.ID, "usr_owner", UsageLimitInput{CostMode: "none", TurnMode: "custom", Turns: &turnCap}, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: f.turn.ID, AgentID: f.agent.ID,
		MachineID: f.agent.MachineID, Generation: 0, DesiredRev: 0}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, f.turn.ID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	limit, err := s.UsageLimit(ctx, f.project.ID)
	if err != nil || limit.DailyTurns != 1 || limit.DailyCost != 0 || limit.CostCoverage != "unknown" || limit.EffectiveState != "paused" {
		t.Fatalf("unknown-cost limit=%+v err=%v", limit, err)
	}
}

func TestUsageInboxRespectsDMMemberAndOwnerVisibility(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	for _, user := range []struct{ id, role string }{{"usr_peer", "owner"}, {"usr_other", "operator"}, {"usr_viewer", "viewer"}} {
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,?,'hash','{}',?)`, user.id, user.id, timestamp()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, user.id, user.role); err != nil {
			t.Fatal(err)
		}
	}
	dm, err := s.OpenDM(ctx, "usr_peer", f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ id, room string }{{"inb_project_usage", f.room.ID}, {"inb_dm_usage", dm.ID}} {
		if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,requester_kind,requester_id,kind,options_json,created_at)
			VALUES (?,?,?,'system','test','usage_limit','{"Text":"limit"}',?)`, item.id, f.project.ID, item.room, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	for _, check := range []struct {
		user string
		want int
	}{{"usr_peer", 2}, {"usr_other", 1}, {"usr_viewer", 0}} {
		items, err := s.InboxForUser(ctx, check.user)
		if err != nil || len(items) != check.want {
			t.Fatalf("%s inbox=%+v err=%v", check.user, items, err)
		}
	}
}

func TestLocalUsageDayAcrossSkippedMidnight(t *testing.T) {
	if os.Getenv("AIMEBU_LOCAL_USAGE_DAY_CHILD") == "1" {
		location, err := time.LoadLocation(os.Getenv("TZ"))
		if err != nil {
			t.Fatal(err)
		}
		if time.Local.String() != location.String() {
			t.Fatalf("time.Local=%q want %q", time.Local.String(), location.String())
		}
		now := time.Date(2026, time.March, 29, 0, 30, 0, 0, location)
		wantStart, wantEnd := "2026-03-29T00:00:00+01:00", "2026-03-30T00:00:00+02:00"
		if location.String() == "America/Havana" {
			now = time.Date(2026, time.March, 8, 1, 0, 0, 0, location)
			wantStart, wantEnd = "2026-03-08T01:00:00-04:00", "2026-03-09T00:00:00-04:00"
		}
		start, end, tz := localUsageDay(now)
		if tz != location.String() || start.Format(time.RFC3339) != wantStart || end.Format(time.RFC3339) != wantEnd {
			t.Fatalf("local day=%s to %s tz=%s, want %s to %s tz=%s", start.Format(time.RFC3339), end.Format(time.RFC3339), tz, wantStart, wantEnd, location.String())
		}
		return
	}
	for _, zone := range []string{"America/Havana", "Europe/Prague"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLocalUsageDayAcrossSkippedMidnight$")
		cmd.Env = append(os.Environ(), "TZ="+zone, "AIMEBU_LOCAL_USAGE_DAY_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", zone, err, out)
		}
	}
}

func archivedUsageLimitFixture(t *testing.T) (*Store, executionFixture, string) {
	t.Helper()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_owner','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AddProjectOwner(f.project.ID, "usr_owner") }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, timestamp(), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	cap := 1.0
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.UpdateUsageLimit(f.project.ID, "usr_owner", UsageLimitInput{CostMode: "custom", Cost: &cap, TurnMode: "none"}, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	frame, _ := json.Marshal(map[string]any{"usage": map[string]any{"cost_estimate": 1.0}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "use_full", "usage", "", frame); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ArchiveProject(ctx, f.project.ID, "usr_owner"); err != nil {
		t.Fatal(err)
	}
	return s, f, "usr_owner"
}

func usageLimitCounts(t *testing.T, s *Store, projectID string) (messages, events, items int) {
	t.Helper()
	queries := []struct {
		query string
		dst   *int
	}{
		{`SELECT COUNT(*) FROM message m JOIN room r ON r.id=m.room_id WHERE r.project_id=?`, &messages},
		{`SELECT COUNT(*) FROM event WHERE project_id=?`, &events},
		{`SELECT COUNT(*) FROM inbox_item WHERE project_id=? AND kind IN ('usage_info','usage_limit')`, &items},
	}
	for _, q := range queries {
		if err := s.db.QueryRow(q.query, projectID).Scan(q.dst); err != nil {
			t.Fatal(err)
		}
	}
	return messages, events, items
}

func TestArchivedProjectSkipsUsageLimitRolloverAndReconcile(t *testing.T) {
	t.Parallel()
	s, f, actor := archivedUsageLimitFixture(t)
	ctx := context.Background()
	gate := func() string {
		t.Helper()
		var gate string
		if err := s.db.QueryRow(`SELECT gate FROM project WHERE id=?`, f.project.ID).Scan(&gate); err != nil {
			t.Fatal(err)
		}
		return gate
	}
	if gate() != "paused" {
		t.Fatalf("archive gate=%q", gate())
	}
	raised := 5.0
	var rev int64
	if err := s.db.QueryRow(`SELECT rev FROM usage_limit WHERE scope_kind='project' AND scope_id=?`, f.project.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.UpdateUsageLimit(f.project.ID, actor, UsageLimitInput{CostMode: "custom", Cost: &raised, TurnMode: "none"}, rev)
		return err
	})
	if !errors.Is(err, ErrProjectArchived) {
		t.Fatalf("UpdateUsageLimit on archived project: %v", err)
	}
	messages, events, items := usageLimitCounts(t, s, f.project.ID)
	current, _, _ := localUsageDay(time.Now())
	previous, _, _ := localUsageDay(time.Now().AddDate(0, 0, -1))
	currentKey, previousKey := current.UTC().Format(timestampLayout), previous.UTC().Format(timestampLayout)
	if _, err := s.db.Exec(`UPDATE usage_limit_day SET day_start=? WHERE scope_kind='project' AND scope_id=? AND day_start=?`,
		previousKey, f.project.ID, currentKey); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceUsageDays(ctx); err != nil {
		t.Fatal(err)
	}
	if gate() != "paused" {
		t.Fatalf("rollover reopened archived gate: %q", gate())
	}
	var paused, rolled int
	if err := s.db.QueryRow(`SELECT paused,rolled_over FROM usage_limit_day WHERE scope_kind='project' AND scope_id=? AND day_start=?`,
		f.project.ID, previousKey).Scan(&paused, &rolled); err != nil {
		t.Fatal(err)
	}
	if paused != 1 || rolled != 0 {
		t.Fatalf("rollover changed archived day: paused=%d rolled_over=%d", paused, rolled)
	}
	if m, e, i := usageLimitCounts(t, s, f.project.ID); m != messages || e != events || i != items {
		t.Fatalf("rollover changed archived project: messages %d->%d events %d->%d items %d->%d", messages, m, events, e, items, i)
	}
	if _, err := s.db.Exec(`UPDATE usage_limit SET daily_cost_cap=? WHERE scope_kind='project' AND scope_id=?`, raised, f.project.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.reconcileUsageLimit("project", f.project.ID, actor) }); err != nil {
		t.Fatal(err)
	}
	if gate() != "paused" {
		t.Fatalf("reconcile reopened archived gate: %q", gate())
	}
	var days int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM usage_limit_day WHERE scope_kind='project' AND scope_id=?`, f.project.ID).Scan(&days); err != nil || days != 1 {
		t.Fatalf("reconcile changed archived day rows=%d err=%v", days, err)
	}
	if m, e, i := usageLimitCounts(t, s, f.project.ID); m != messages || e != events || i != items {
		t.Fatalf("reconcile changed archived project: messages %d->%d events %d->%d items %d->%d", messages, m, events, e, items, i)
	}
}

func TestArchivedProjectSkipsUsageLimitEvaluation(t *testing.T) {
	t.Parallel()
	s, f, _ := archivedUsageLimitFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`DELETE FROM usage_limit_day WHERE scope_kind='project' AND scope_id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	messages, events, items := usageLimitCounts(t, s, f.project.ID)
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.evaluateUsageLimit("project", f.project.ID, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	var days int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM usage_limit_day WHERE scope_kind='project' AND scope_id=?`, f.project.ID).Scan(&days); err != nil || days != 0 {
		t.Fatalf("evaluate created archived day rows=%d err=%v", days, err)
	}
	if m, e, i := usageLimitCounts(t, s, f.project.ID); m != messages || e != events || i != items {
		t.Fatalf("evaluate changed archived project: messages %d->%d events %d->%d items %d->%d", messages, m, events, e, items, i)
	}
}

func TestArchivedProjectRefusesUsageLimitDecision(t *testing.T) {
	t.Parallel()
	s, f, actor := archivedUsageLimitFixture(t)
	ctx := context.Background()
	var itemID string
	var rev int
	if err := s.db.QueryRow(`SELECT id,rev FROM inbox_item WHERE project_id=? AND kind='usage_limit' ORDER BY created_at DESC LIMIT 1`, f.project.ID).Scan(&itemID, &rev); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE inbox_item SET state='open',rev=rev+1,resolved_by=NULL,resolved_at=NULL WHERE id=?`, itemID); err != nil {
		t.Fatal(err)
	}
	var currentRev int
	if err := s.db.QueryRow(`SELECT rev FROM inbox_item WHERE id=?`, itemID).Scan(&currentRev); err != nil {
		t.Fatal(err)
	}
	for _, choice := range []string{"continue", "abandon"} {
		if _, _, err := s.DecideUsageLimit(ctx, itemID, actor, "archived-"+choice, choice, currentRev); !errors.Is(err, ErrProjectArchived) {
			t.Fatalf("%s on archived project: %v", choice, err)
		}
	}
	var gate, state string
	if err := s.db.QueryRow(`SELECT gate FROM project WHERE id=?`, f.project.ID).Scan(&gate); err != nil || gate != "paused" {
		t.Fatalf("decision changed archived gate=%q err=%v", gate, err)
	}
	if err := s.db.QueryRow(`SELECT state FROM inbox_item WHERE id=?`, itemID).Scan(&state); err != nil || state != "open" {
		t.Fatalf("decision changed archived item state=%q err=%v", state, err)
	}
}
