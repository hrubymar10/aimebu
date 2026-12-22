package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

// insightsSeedTurn inserts one finished turn of an agent, so the concurrency and session figures have a window to read.
func insightsSeedTurn(t *testing.T, s *Store, id, agentID, sessionID, roomID string, started, ended time.Time) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle,started_at,ended_at)
		VALUES (?,?,?,0,?,1,'normal','exited','completed','settled',?,?)`, id, agentID, sessionID, roomID,
		started.UTC().Format(timestampLayout), ended.UTC().Format(timestampLayout)); err != nil {
		t.Fatalf("seed turn %s: %v", id, err)
	}
}

// insightsSeedOpenTurn inserts one turn that never ended, so the concurrency figures have an open turn to read.
func insightsSeedOpenTurn(t *testing.T, s *Store, id, agentID, sessionID, roomID string, started time.Time) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle,started_at,ended_at)
		VALUES (?,?,?,0,?,1,'normal','running','none','pending',?,NULL)`, id, agentID, sessionID, roomID,
		started.UTC().Format(timestampLayout)); err != nil {
		t.Fatalf("seed open turn %s: %v", id, err)
	}
}

// insightsSeedSession inserts one session started at a known instant.
func insightsSeedSession(t *testing.T, s *Store, id, agentID string, started time.Time) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`,
		id, agentID, started.UTC().Format(timestampLayout)); err != nil {
		t.Fatalf("seed session %s: %v", id, err)
	}
}

// insightsSeedAgent inserts an agent with a checkout of its own project, under an existing machine.
func insightsSeedAgent(t *testing.T, s *Store, id, slug, projectID, roleID, tool, provider string) {
	t.Helper()
	checkout := "chk_" + slug
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`, checkout, projectID, "mch_test", "/tmp/insights-"+slug); err != nil {
		t.Fatalf("seed checkout %s: %v", checkout, err)
	}
	if _, err := s.db.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		VALUES (?,?,?,?,?,'test','test',?,'mch_test',?,'hash','test',?)`, id, slug, projectID, roleID, tool, provider, checkout, timestamp()); err != nil {
		t.Fatalf("seed agent %s: %v", id, err)
	}
}

// insightUsageRow is one usage_record to seed: a count nobody reported stays nil, never 0.
type insightUsageRow struct {
	id, agentID, roomID, turnID, model string
	at                                 time.Time
	in, out, read, write               *int64
	cost                               *float64
	source                             string
}

func insightsSeedUsage(t *testing.T, s *Store, projectID string, row insightUsageRow) {
	t.Helper()
	source := row.source
	if source == "" {
		source = "measured"
	}
	id := row.id
	if _, err := s.db.Exec(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,tokens_cache_read,tokens_cache_write,cost_est,model,partial,source,created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,0,?,?)`, id, "evt_"+id, row.turnID, row.agentID, row.roomID, projectID,
		row.in, row.out, row.read, row.write, row.cost, row.model, source, row.at.UTC().Format(timestampLayout)); err != nil {
		t.Fatalf("seed usage %s: %v", id, err)
	}
}

func insightsInt(value int64) *int64       { return &value }
func insightsFloat(value float64) *float64 { return &value }

// insightsFixture seeds two projects: the caller's, whose figures every section reads, and another project whose usage must never appear.
type insightsFixture struct {
	s         *Store
	project   Project
	room      Room
	other     Project
	otherRoom Room
	now       time.Time
}

func seedInsights(t *testing.T) insightsFixture {
	t.Helper()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	project, room := f.project, f.room
	for _, statement := range []string{
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead) VALUES ('role_lead','leader','Leader','body','leader',1)`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_rev','reviewer','Reviewer','body','reviewer')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	other, err := s.CreateProject(context.Background(), Project{Name: "second", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	otherRoom, err := s.CreateRoom(context.Background(), Room{ProjectID: other.ID, Kind: "home", Title: "Second", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	return insightsFixture{s: s, project: project, room: room, other: other, otherRoom: otherRoom,
		// 22:00 in Prague, so the Monday evening row below is inside the window.
		now: time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC)}
}

func (f insightsFixture) seedWork(t *testing.T) {
	t.Helper()
	s := f.s
	day := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	// agent1 leads, agent2 works (both Codex), agent3 works on pi, agent4 reviews without spending.
	insightsSeedAgent(t, s, "agt_lead", "lead", f.project.ID, "role_lead", "codex", "hosted")
	insightsSeedAgent(t, s, "agt_work", "work", f.project.ID, "role_test", "codex", "hosted")
	insightsSeedAgent(t, s, "agt_pi", "pibot", f.project.ID, "role_test", "pi", "local")
	insightsSeedAgent(t, s, "agt_rev", "rev", f.project.ID, "role_rev", "claude", "hosted")
	insightsSeedAgent(t, s, "agt_other", "elsewhere", f.other.ID, "role_test", "claude", "hosted")
	for _, session := range []struct {
		id      string
		agentID string
		at      time.Time
	}{
		{"ses_lead", "agt_lead", day.Add(7*time.Hour + 55*time.Minute)},
		{"ses_work", "agt_work", day.Add(8*time.Hour + 5*time.Minute)},
		{"ses_pi", "agt_pi", time.Date(2026, 6, 13, 9, 55, 0, 0, time.UTC)},
		{"ses_rev", "agt_rev", time.Date(2026, 6, 14, 9, 0, 0, 0, time.UTC)},
		{"ses_other", "agt_other", day.Add(9 * time.Hour)},
	} {
		insightsSeedSession(t, s, session.id, session.agentID, session.at)
	}
	insightsSeedTurn(t, s, "trn_lead", "agt_lead", "ses_lead", f.room.ID, day.Add(8*time.Hour), day.Add(8*time.Hour+20*time.Minute))
	insightsSeedTurn(t, s, "trn_work", "agt_work", "ses_work", f.room.ID, day.Add(8*time.Hour+10*time.Minute), day.Add(8*time.Hour+30*time.Minute))
	insightsSeedTurn(t, s, "trn_pi", "agt_pi", "ses_pi", f.room.ID, time.Date(2026, 6, 13, 10, 0, 0, 0, time.UTC), time.Date(2026, 6, 13, 10, 10, 0, 0, time.UTC))
	insightsSeedTurn(t, s, "trn_other", "agt_other", "ses_other", f.otherRoom.ID, day.Add(10*time.Hour), day.Add(10*time.Hour+10*time.Minute))
	// row1: Monday morning in Prague, measured and priced.
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_lead", agentID: "agt_lead", roomID: f.room.ID, turnID: "trn_lead", model: "gpt-6-sol",
		at: day.Add(8*time.Hour + 30*time.Minute), in: insightsInt(100), out: insightsInt(10), read: insightsInt(900), cost: insightsFloat(1.5)})
	// row2: Monday evening in Prague, with no token count at all.
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_work", agentID: "agt_work", roomID: f.room.ID, turnID: "trn_work", model: "gpt-6-sol",
		at: day.Add(18*time.Hour + 15*time.Minute), cost: insightsFloat(0.5)})
	// row3: Saturday noon in Prague, a model without a price, no cost.
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_pi", agentID: "agt_pi", roomID: f.room.ID, turnID: "trn_pi", model: "unlisted-model",
		at: time.Date(2026, 6, 13, 10, 0, 0, 0, time.UTC), in: insightsInt(5), out: insightsInt(1)})
	// The other project's spend, which this caller must never see.
	insightsSeedUsage(t, s, f.other.ID, insightUsageRow{id: "use_other", agentID: "agt_other", roomID: f.otherRoom.ID, turnID: "trn_other", model: "gpt-6-sol",
		at: day.Add(10 * time.Hour), in: insightsInt(1000), out: insightsInt(100), cost: insightsFloat(9)})
	if _, err := s.db.Exec(`INSERT INTO event(id,seq,kind,project_id,room_id,payload_json,created_at) VALUES
		('evt_limit',900001,'provider_limit_detected',?,?,'{}',?),
		('evt_limit_other',900002,'provider_limit_detected',?,?,'{}',?),
		('evt_switch',900003,'quota_switch',NULL,NULL,'{}',?)`,
		f.project.ID, f.room.ID, day.Add(9*time.Hour).Format(timestampLayout),
		f.other.ID, f.otherRoom.ID, day.Add(9*time.Hour+30*time.Minute).Format(timestampLayout),
		day.Add(9*time.Hour+5*time.Minute).Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO quota_switcher_decision(tool,at,decision_json) VALUES ('claude','2026-06-15T09:05:00Z',?)`,
		`{"at":"2026-06-15T09:05:00Z","tool":"claude","action":"switch","profiles":{"alpha":{"status":"ok","session":92,"weekly":45},"beta":{"status":"ok","session":20,"weekly":91}}}`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO quota_switcher_decision(tool,at,decision_json) VALUES ('claude','2026-01-02T09:05:00Z',?)`,
		`{"at":"2026-01-02T09:05:00Z","tool":"claude","action":"switch","profiles":{"alpha":{"status":"ok","session":99,"weekly":99}}}`); err != nil {
		t.Fatal(err)
	}
}

func (f insightsFixture) read(t *testing.T, opts UsageInsightsOptions) UsageInsights {
	t.Helper()
	opts.ProjectIDs = []string{f.project.ID}
	opts.Now = f.now
	if opts.TZ == "" {
		opts.TZ = "Europe/Prague"
	}
	if opts.Range == "" {
		opts.Range = "30d"
	}
	out, err := f.s.UsageInsights(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Every section reads its own seeded rows, only the caller's project's, with the null figures kept null and the days and hours in the zone
// asked for.
func TestUsageInsightsReadsEverySection(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	f.seedWork(t)
	out := f.read(t, UsageInsightsOptions{Accounts: true})
	if out.Range != "30d" || out.TZ != "Europe/Prague" || out.Since != "2026-05-16T20:00:00.000000000Z" || out.Until != "2026-06-15T20:00:00.000000000Z" {
		t.Fatalf("window: %+v", out)
	}
	// Section 1: the tiles. The other project's 9.0 is absent.
	if out.KPI.Cost == nil || *out.KPI.Cost != 2.0 || out.KPI.Turns != 3 || out.KPI.Responses != 3 {
		t.Fatalf("kpi sums: %+v", out.KPI)
	}
	if out.KPI.CostCoverage != "partial" || out.KPI.Sessions.Worker != 2 || out.KPI.Sessions.Reviewer != 1 {
		t.Fatalf("kpi coverage and sessions: %+v", out.KPI)
	}
	if out.KPI.Switches.Automatic != 1 || out.KPI.Switches.LimitStops != 1 || out.KPI.Switches.Manual != nil {
		t.Fatalf("kpi switches: %+v", out.KPI.Switches)
	}
	atOnce := out.KPI.AgentsAtOnce
	if atOnce.SlotMinutes != 10 || atOnce.Peak != 2 || atOnce.Typical != 1 || atOnce.ActiveSlots != 4 {
		t.Fatalf("concurrency: %+v", atOnce)
	}
	if atOnce.Leaders.Peak != 1 || atOnce.Workers.Peak != 1 || atOnce.Workers.Typical != 1 {
		t.Fatalf("concurrency by role: %+v", atOnce)
	}
	// Section 2: the daily series and the model table. A count nobody reported is null, never 0.
	if len(out.DailyByModel) != 2 {
		t.Fatalf("daily by model: %+v", out.DailyByModel)
	}
	first := out.DailyByModel[0]
	if first.Day != "2026-06-13" || first.Model != "unlisted-model" || first.Responses != 1 || first.Cost != nil || first.TokensIn == nil || *first.TokensIn != 5 {
		t.Fatalf("saturday line: %+v", first)
	}
	monday := out.DailyByModel[1]
	if monday.Day != "2026-06-15" || monday.Responses != 2 || monday.TokensIn == nil || *monday.TokensIn != 100 ||
		monday.CacheRead == nil || *monday.CacheRead != 900 || monday.TokensOut == nil || *monday.TokensOut != 10 || monday.CacheWrite != nil {
		t.Fatalf("monday line: %+v", monday)
	}
	if monday.Cost == nil || *monday.Cost != 2.0 {
		t.Fatalf("monday cost: %+v", monday)
	}
	if len(out.ByModel) != 2 || out.ByModel[0].Model != "gpt-6-sol" || out.ByModel[0].Turns != 2 || out.ByModel[0].Responses != 2 {
		t.Fatalf("model table: %+v", out.ByModel)
	}
	if out.ByModel[0].CacheReadPart == nil || *out.ByModel[0].CacheReadPart != 0.9 {
		t.Fatalf("cache read share: %+v", out.ByModel[0])
	}
	if out.ByModel[1].Model != "unlisted-model" || out.ByModel[1].Cost != nil || out.ByModel[1].Turns != 1 {
		t.Fatalf("unpriced model: %+v", out.ByModel[1])
	}
	// Section 3: the hours and the splits, in Prague's summer time.
	if len(out.TimeOfDay.Hours) != 24 || out.TimeOfDay.Hours[10].Cost == nil || *out.TimeOfDay.Hours[10].Cost != 1.5 ||
		out.TimeOfDay.Hours[20].Cost == nil || *out.TimeOfDay.Hours[20].Cost != 0.5 {
		t.Fatalf("hours: %+v", out.TimeOfDay.Hours)
	}
	if out.TimeOfDay.Hours[12].Cost != nil || out.TimeOfDay.Hours[12].Responses != 1 {
		t.Fatalf("saturday noon is not a weekday hour: %+v", out.TimeOfDay.Hours[12])
	}
	if out.TimeOfDay.Weekends.Responses != 1 || out.TimeOfDay.Weekends.Cost != nil ||
		out.TimeOfDay.WeekdayWorking.Cost == nil || *out.TimeOfDay.WeekdayWorking.Cost != 1.5 ||
		out.TimeOfDay.WeekdayEveningsNights.Cost == nil || *out.TimeOfDay.WeekdayEveningsNights.Cost != 0.5 {
		t.Fatalf("time of day splits: %+v", out.TimeOfDay)
	}
	if out.TimeOfDay.WeekdayWorking.Share == nil || *out.TimeOfDay.WeekdayWorking.Share != 0.75 {
		t.Fatalf("working hours share: %+v", out.TimeOfDay.WeekdayWorking)
	}
	// Section 4: the switches of the day, the limit stop of the caller's project only.
	if len(out.SwitchesByDay) != 1 || out.SwitchesByDay[0].Day != "2026-06-15" || out.SwitchesByDay[0].Automatic != 1 ||
		out.SwitchesByDay[0].LimitStops != 1 || out.SwitchesByDay[0].Manual != nil {
		t.Fatalf("switches by day: %+v", out.SwitchesByDay)
	}
	if len(out.CostByAccount) != 0 {
		t.Fatalf("cost by account cannot be known: %+v", out.CostByAccount)
	}
	// Section 5: the work.
	if len(out.ByWork.ByProject) != 1 || out.ByWork.ByProject[0].Label != "test" || out.ByWork.ByProject[0].Cost == nil || *out.ByWork.ByProject[0].Cost != 2.0 {
		t.Fatalf("by project: %+v", out.ByWork.ByProject)
	}
	if len(out.ByWork.TopRooms) != 1 || out.ByWork.TopRooms[0].ID != f.room.ID || out.ByWork.TopRooms[0].Responses != 3 {
		t.Fatalf("top rooms: %+v", out.ByWork.TopRooms)
	}
	if len(out.ByWork.ByRole) != 2 || out.ByWork.ByRole[0].Role != "leader" || out.ByWork.ByRole[0].Share == nil ||
		*out.ByWork.ByRole[0].Share != 0.75 || out.ByWork.ByRole[0].Sessions != 1 {
		t.Fatalf("by role: %+v", out.ByWork.ByRole)
	}
	if len(out.ByWork.SessionsByRoleHarness) != 4 {
		t.Fatalf("sessions by role and harness: %+v", out.ByWork.SessionsByRoleHarness)
	}
	leaderRow := out.ByWork.Table[0]
	// Two codex workers belong to the project: the fixture's own worker and the one this test seeded.
	if leaderRow.Role != "leader" || leaderRow.Harness != "codex" || leaderRow.Sessions != 1 || leaderRow.Workers == nil || *leaderRow.Workers != 2 {
		t.Fatalf("work table: %+v", out.ByWork.Table)
	}
	for _, row := range out.ByWork.Table {
		if row.Role != "leader" && row.Workers != nil {
			t.Fatalf("only a leader row holds workers: %+v", row)
		}
	}
	// Section 6: the five-hour windows and the weekly peaks of each account.
	if !out.Quota.Available || out.Quota.Samples != 1 || len(out.Quota.Windows) != 2 {
		t.Fatalf("quota: %+v", out.Quota)
	}
	if out.Quota.Windows[0].Account != "alpha" || out.Quota.Windows[0].SessionPeak == nil || *out.Quota.Windows[0].SessionPeak != 92 ||
		!out.Quota.Windows[0].OverNinetyPct || out.Quota.WindowsAtOrAbove90 != 1 {
		t.Fatalf("quota window: %+v", out.Quota.Windows[0])
	}
	if len(out.Quota.WeeklyPeak) != 2 || out.Quota.WeeklyPeak[1].Account != "beta" || out.Quota.WeeklyPeak[1].Percent != 91 {
		t.Fatalf("weekly peaks: %+v", out.Quota.WeeklyPeak)
	}
	if len(out.KPI.PeakWeekly) != 2 || out.KPI.AccountsSeen == nil || *out.KPI.AccountsSeen != 2 {
		t.Fatalf("kpi quota peaks: %+v", out.KPI)
	}
	// Section 7: the per-harness tables.
	if len(out.ByHarness.Codex) != 1 || out.ByHarness.Codex[0].Model != "gpt-6-sol" || out.ByHarness.Codex[0].Sessions != 2 ||
		out.ByHarness.Codex[0].Responses != 2 || out.ByHarness.Codex[0].Accounts != nil || out.ByHarness.Codex[0].TokensIn == nil || *out.ByHarness.Codex[0].TokensIn != 100 {
		t.Fatalf("codex table: %+v", out.ByHarness.Codex)
	}
	if len(out.ByHarness.PiOpencode) != 1 || out.ByHarness.PiOpencode[0].Harness != "pi" || out.ByHarness.PiOpencode[0].Provider != "local" ||
		out.ByHarness.PiOpencode[0].Sessions != 1 || out.ByHarness.PiOpencode[0].ShareTurnsWithoutTokens == nil || *out.ByHarness.PiOpencode[0].ShareTurnsWithoutTokens != 0 {
		t.Fatalf("pi table: %+v", out.ByHarness.PiOpencode)
	}
	// Section 8: the gaps found.
	gaps := map[string]*int64{}
	for _, gap := range out.Gaps {
		gaps[gap.Key] = gap.Count
	}
	for key, want := range map[string]int64{"turns_without_tokens": 1, "responses_without_tokens": 1, "responses_without_cost": 1, "models_without_price": 1, "quota_readings_sparse": 1} {
		if gaps[key] == nil || *gaps[key] != want {
			t.Fatalf("gap %s = %v, want %d", key, gaps[key], want)
		}
	}
	if _, ok := gaps["responses_without_account"]; !ok {
		t.Fatalf("the missing login is not reported: %+v", out.Gaps)
	}
	// Nothing of the other project appears anywhere.
	for _, group := range out.ByWork.ByProject {
		if group.ID == f.other.ID {
			t.Fatalf("the other project leaked: %+v", out.ByWork.ByProject)
		}
	}
	for _, day := range out.DailyByModel {
		if day.Responses > 2 {
			t.Fatalf("the other project's responses leaked: %+v", day)
		}
	}
}

// A member who is not an admin reads the projects' figures without the instance's accounts or quota readings.
func TestUsageInsightsHidesAccountsFromMembers(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	f.seedWork(t)
	out := f.read(t, UsageInsightsOptions{Accounts: false})
	if out.Quota.Available || len(out.Quota.Windows) != 0 || len(out.KPI.PeakWeekly) != 0 || out.KPI.Switches.Automatic != 0 {
		t.Fatalf("a member saw the instance's accounts: %+v", out.Quota)
	}
	if out.KPI.Cost == nil || *out.KPI.Cost != 2.0 {
		t.Fatalf("a member's own figures: %+v", out.KPI)
	}
	restricted := false
	for _, gap := range out.Gaps {
		restricted = restricted || gap.Key == "accounts_restricted"
	}
	if !restricted {
		t.Fatalf("a member is not told the accounts are hidden: %+v", out.Gaps)
	}
}

// Days and hours are the caller's zone's, through a day with a daylight-saving change and through a zone a half hour off.
func TestUsageInsightsBucketsInTheCallersZone(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	project, room := f.project, f.room
	insightsSeedAgent(t, s, "agt_tz", "tzone", project.ID, "role_test", "codex", "hosted")
	insightsSeedSession(t, s, "ses_tz", "agt_tz", time.Date(2026, 10, 24, 22, 0, 0, 0, time.UTC))
	seedAt := func(id string, at time.Time) {
		insightsSeedUsage(t, s, project.ID, insightUsageRow{id: id, agentID: "agt_tz", roomID: room.ID, turnID: f.turn.ID, model: "gpt-6-sol", at: at, cost: insightsFloat(0.1)})
	}
	// Prague leaves summer time at 01:00 UTC on 25 October: 00:30Z is 02:30 local, 01:30Z is 02:30 local again an hour later.
	seedAt("use_a", time.Date(2026, 10, 24, 22, 30, 0, 0, time.UTC))
	seedAt("use_b", time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC))
	seedAt("use_c", time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC))
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	out, err := s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "30d", TZ: "Europe/Prague", ProjectIDs: []string{project.ID}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.DailyByModel) != 1 || out.DailyByModel[0].Day != "2026-10-25" || out.DailyByModel[0].Responses != 3 {
		t.Fatalf("the dst day: %+v", out.DailyByModel)
	}
	if out.TimeOfDay.Hours[0].Responses != 1 || out.TimeOfDay.Hours[2].Responses != 2 {
		t.Fatalf("the repeated hour and the hour before it: 0=%+v 2=%+v", out.TimeOfDay.Hours[0], out.TimeOfDay.Hours[2])
	}
	// Kolkata is five and a half hours ahead: 22:30Z is 04:00 local the next day, 00:30Z is 06:00 and 01:30Z is 07:00.
	out, err = s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "30d", TZ: "Asia/Kolkata", ProjectIDs: []string{project.ID}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	var halfHour []string
	for _, day := range out.DailyByModel {
		halfHour = append(halfHour, day.Day)
	}
	if len(halfHour) != 1 || halfHour[0] != "2026-10-25" {
		t.Fatalf("the half-hour zone's day: %+v", halfHour)
	}
	if out.TimeOfDay.Hours[4].Responses != 1 || out.TimeOfDay.Hours[6].Responses != 1 || out.TimeOfDay.Hours[7].Responses != 1 {
		t.Fatalf("the half-hour zone's hours: 4=%+v 6=%+v 7=%+v", out.TimeOfDay.Hours[4], out.TimeOfDay.Hours[6], out.TimeOfDay.Hours[7])
	}
}

// The bucket granularity is the coarsest one still exact for the zone: whole hours for Prague, minutes for a zone a half hour off.
func TestUsageInsightsBucketGranularity(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)
	until := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	prague, err := time.LoadLocation("Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	if !insightsBucketFor(since, until, prague).hour {
		t.Fatal("a whole-hour zone is bucketed by the minute")
	}
	if insightsBucketFor(since, until, kolkata).hour {
		t.Fatal("a half-hour zone is bucketed by the hour, which would put a response in the wrong hour")
	}
	if _, ok := insightsBucketTime("2026-06-15T08:30"); !ok {
		t.Fatal("a minute key does not parse")
	}
	if _, ok := insightsBucketTime("2026-06-15T08"); !ok {
		t.Fatal("an hour key does not parse")
	}
}

// A caller with no projects gets empty lists and an unknown cost, and an unknown range or zone is refused.
func TestUsageInsightsEmptyAndInvalid(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	f.seedWork(t)
	out, err := f.s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "7d", TZ: "UTC", Now: f.now})
	if err != nil {
		t.Fatal(err)
	}
	if out.KPI.Turns != 0 || out.KPI.Cost != nil || out.KPI.CostCoverage != "unknown" || out.KPI.ProjectsCount != 0 {
		t.Fatalf("no projects: %+v", out.KPI)
	}
	if out.ByWork.ByProject == nil || out.ByModel == nil || out.DailyByModel == nil || out.Gaps == nil || out.TimeOfDay.Hours == nil || len(out.TimeOfDay.Hours) != 24 {
		t.Fatalf("empty lists must be empty, not null: %+v", out)
	}
	if _, err := f.s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "1d", ProjectIDs: []string{f.project.ID}, Now: f.now}); err == nil {
		t.Fatal("an unknown range was accepted")
	}
	if _, err := f.s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "30d", TZ: "Not/AZone", ProjectIDs: []string{f.project.ID}, Now: f.now}); err == nil {
		t.Fatal("an unknown zone was accepted")
	}
}

// A usage row whose project, room or agent row is gone is still folded under the id it names, and its label says the row is deleted
// rather than coming back empty; a deleted agent's usage falls back to the role and tool a missing join used to give it.
func TestUsageInsightsLabelsMissingRows(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	f.seedWork(t)
	if _, err := f.s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil { // the rows below name providers, rooms and agents that do not exist
		t.Fatal(err)
	}
	at := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	insightsSeedUsage(t, f.s, f.project.ID, insightUsageRow{id: "use_gone_room", agentID: "agt_lead", roomID: "room_gone", model: "gpt-6-sol",
		at: at, in: insightsInt(10), out: insightsInt(5), cost: insightsFloat(0.5)})
	insightsSeedUsage(t, f.s, f.project.ID, insightUsageRow{id: "use_gone_agent", agentID: "agt_gone", roomID: f.room.ID, model: "gpt-6-sol",
		at: at.Add(time.Minute), in: insightsInt(10), out: insightsInt(5), cost: insightsFloat(0.25)})
	insightsSeedUsage(t, f.s, "prj_gone", insightUsageRow{id: "use_gone_project", agentID: "agt_gone", roomID: "room_gone_in_gone", model: "gpt-6-sol",
		at: at.Add(2 * time.Minute), in: insightsInt(10), out: insightsInt(5), cost: insightsFloat(0.75)})
	out, err := f.s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "30d", TZ: "Europe/Prague",
		ProjectIDs: []string{f.project.ID, "prj_gone"}, Now: f.now})
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	for _, group := range out.ByWork.ByProject {
		labels[group.ID] = group.Label
	}
	if labels["prj_gone"] != "deleted project" {
		t.Fatalf("a deleted project's label = %q, want %q", labels["prj_gone"], "deleted project")
	}
	roomLabels := map[string]string{}
	for _, group := range out.ByWork.TopRooms {
		roomLabels[group.ID] = group.Label
	}
	if roomLabels["room_gone"] != "deleted room" {
		t.Fatalf("a deleted room's label = %q, want %q", roomLabels["room_gone"], "deleted room")
	}
	roles := map[string]int{}
	for _, row := range out.ByWork.ByRole {
		roles[row.Role] = row.Responses
	}
	if roles["no role"] < 2 {
		t.Fatalf("usage by a deleted agent counts as role %q with %d responses, want at least 2 under %q", "no role", roles["no role"], "no role")
	}
	for _, row := range out.ByHarness.PiOpencode {
		if row.Harness == "unknown" {
			t.Fatalf("the harness table lists a harness for an agent that is gone: %+v", row)
		}
	}
}

// One tokenless turn that spans two hour buckets is one turn in the gap, not one per bucket, and the count does not move with the zone.
func TestUsageInsightsCountsATokenlessTurnOnce(t *testing.T) {
	t.Parallel()
	for _, zone := range []string{"UTC", "Asia/Kolkata"} {
		s, _ := testStore(t, Options{})
		f := seedExecution(t, s)
		for _, row := range []insightUsageRow{
			{id: "use_gap_a", turnID: f.turn.ID, agentID: f.agent.ID, roomID: f.room.ID, model: "gpt-6-sol", at: time.Date(2026, 10, 24, 10, 10, 0, 0, time.UTC), cost: insightsFloat(0.1)},
			{id: "use_gap_b", turnID: f.turn.ID, agentID: f.agent.ID, roomID: f.room.ID, model: "gpt-6-sol", at: time.Date(2026, 10, 24, 11, 10, 0, 0, time.UTC), cost: insightsFloat(0.1)},
		} {
			insightsSeedUsage(t, s, f.project.ID, row)
		}
		out, err := s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "30d", TZ: zone, ProjectIDs: []string{f.project.ID}, Now: time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)})
		if err != nil {
			t.Fatal(err)
		}
		var count *int64
		for _, gap := range out.Gaps {
			if gap.Key == "turns_without_tokens" {
				count = gap.Count
			}
		}
		if count == nil || *count != 1 {
			t.Fatalf("zone %s: turns_without_tokens = %v, want 1 (gaps %+v)", zone, count, out.Gaps)
		}
	}
}

// A quota reading sampled at the insights range end belongs to the next range: only the reading at the range start counts.
func TestUsageInsightsQuotaRangeExcludesTheEndInstant(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	for _, sample := range []struct {
		at     string
		weekly int
	}{
		{"2026-05-16T20:00:00Z", 40},
		{"2026-06-15T20:00:00Z", 91},
	} {
		document := fmt.Sprintf(`{"at":%q,"tool":"claude","action":"switch","profiles":{"beta":{"status":"ok","session":20,"weekly":%d}}}`, sample.at, sample.weekly)
		if _, err := s.db.Exec(`INSERT INTO quota_switcher_decision(tool,at,decision_json) VALUES ('claude',?,?)`, sample.at, document); err != nil {
			t.Fatal(err)
		}
	}
	out, err := s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "30d", TZ: "UTC", Accounts: true, Now: time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if out.Quota.Samples != 1 {
		t.Fatalf("quota samples: %d, want 1 (only the reading at the range start, not one at the range end)", out.Quota.Samples)
	}
	if len(out.Quota.Windows) != 1 || out.Quota.Windows[0].Start != "2026-05-16T19:00:00.000000000Z" {
		t.Fatalf("quota windows: %+v, want one holding the range-start reading", out.Quota.Windows)
	}
	if len(out.Quota.WeeklyPeak) != 1 || out.Quota.WeeklyPeak[0].Percent != 40 || out.Quota.WeeklyPeak[0].Observed != "2026-05-16T20:00:00.000000000Z" {
		t.Fatalf("weekly peaks: %+v, want the reading at the range start", out.Quota.WeeklyPeak)
	}
}

// quotaInsightsAt reads the Insights quota section over one switch decision journaled at sampled, in the given zone.
func quotaInsightsAt(t *testing.T, tz string, sampled string, weekly float64) UsageInsights {
	t.Helper()
	s, _ := testStore(t, Options{})
	document := fmt.Sprintf(`{"at":%q,"tool":"claude","action":"switch","profiles":{"beta":{"status":"ok","session":20,"weekly":%v}}}`, sampled, weekly)
	if _, err := s.db.Exec(`INSERT INTO quota_switcher_decision(tool,at,decision_json) VALUES ('claude',?,?)`, sampled, document); err != nil {
		t.Fatal(err)
	}
	out, err := s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "30d", TZ: tz, Accounts: true, Now: time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Quota.Windows) != 1 {
		t.Fatalf("quota windows for %s: %+v", tz, out.Quota.Windows)
	}
	return out
}

// A five-hour window starts on the Unix epoch's grid, not on Go's zero time (which sits three hours off it): 09:05Z falls in 09:00Z..14:00Z.
func TestUsageInsightsQuotaWindowsAreEpochAligned(t *testing.T) {
	t.Parallel()
	out := quotaInsightsAt(t, "UTC", "2026-06-15T09:05:00Z", 91)
	if got := out.Quota.Windows[0].Start; got != "2026-06-15T09:00:00.000000000Z" {
		t.Fatalf("window start = %s, want the epoch-aligned 09:00Z", got)
	}
	if got := out.Quota.Windows[0].End; got != "2026-06-15T14:00:00.000000000Z" {
		t.Fatalf("window end = %s, want 14:00Z", got)
	}
}

// The window bounds are the same instant in every zone: a zone changes how a time is read, not which time it is, so the Z label must be true.
func TestUsageInsightsQuotaWindowTimesDoNotMoveWithTheZone(t *testing.T) {
	t.Parallel()
	utc := quotaInsightsAt(t, "UTC", "2026-06-15T09:05:00Z", 91).Quota.Windows[0]
	prague := quotaInsightsAt(t, "Europe/Prague", "2026-06-15T09:05:00Z", 91).Quota.Windows[0]
	if utc.Start != prague.Start || utc.End != prague.End {
		t.Fatalf("the window moved with the zone: UTC %s..%s, Prague %s..%s", utc.Start, utc.End, prague.Start, prague.End)
	}
}

// An open turn (ended_at NULL) is counted only up to its last usage record — or only to the end of the slot it started in when it never
// reported one — never until the end of the range, which would let one turn that never closed inflate the median and the peak across the
// whole window.
func TestUsageInsightsCapsAnOpenTurnAtItsLastUsageRecord(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	s := f.s
	day := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	insightsSeedAgent(t, s, "agt_open", "open", f.project.ID, "role_test", "codex", "hosted")
	insightsSeedAgent(t, s, "agt_orphan", "orphan", f.project.ID, "role_test", "claude", "hosted")
	insightsSeedAgent(t, s, "agt_late", "late", f.project.ID, "role_test", "codex", "hosted")
	insightsSeedSession(t, s, "ses_open", "agt_open", day.Add(7*time.Hour))
	insightsSeedSession(t, s, "ses_orphan", "agt_orphan", day.Add(9*time.Hour))
	insightsSeedSession(t, s, "ses_late", "agt_late", day.Add(11*time.Hour))
	insightsSeedOpenTurn(t, s, "trn_open", "agt_open", "ses_open", f.room.ID, day.Add(8*time.Hour))
	insightsSeedOpenTurn(t, s, "trn_orphan", "agt_orphan", "ses_orphan", f.room.ID, day.Add(10*time.Hour))
	// An unaligned start: five minutes into the ten-minute slot that begins at 11:00, and no usage record at all.
	insightsSeedOpenTurn(t, s, "trn_late", "agt_late", "ses_late", f.room.ID, day.Add(11*time.Hour+5*time.Minute))
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_open_1", agentID: "agt_open", roomID: f.room.ID, turnID: "trn_open", model: "gpt-6-sol",
		at: day.Add(8*time.Hour + 5*time.Minute), in: insightsInt(10), out: insightsInt(1)})
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_open_2", agentID: "agt_open", roomID: f.room.ID, turnID: "trn_open", model: "gpt-6-sol",
		at: day.Add(8*time.Hour + 25*time.Minute), in: insightsInt(10), out: insightsInt(1)})
	out := f.read(t, UsageInsightsOptions{})
	atOnce := out.KPI.AgentsAtOnce
	// trn_open runs 08:00 to its last usage record 08:25 — three ten-minute slots; trn_orphan has no usage record, so only its start
	// slot; trn_late starts 11:05 with no usage record and also counts in exactly one slot, the one it started in.
	if atOnce.ActiveSlots != 5 || atOnce.Peak != 1 || atOnce.Typical != 1 {
		t.Fatalf("concurrency: %+v", atOnce)
	}
	if atOnce.Leaders.Peak != 0 || atOnce.Workers.Peak != 1 || atOnce.Workers.Typical != 1 {
		t.Fatalf("concurrency by role: %+v", atOnce)
	}
}

// An open turn that began before the range and never reported usage has no evidence inside the range, so it counts in no slot; the
// truncating slot arithmetic once put it in slot 0.
func TestUsageInsightsOpenTurnBeforeTheRangeWithoutUsageCountsNowhere(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	probe := f.read(t, UsageInsightsOptions{})
	since, err := time.Parse(timestampLayout, probe.Since)
	if err != nil {
		t.Fatalf("since %q: %v", probe.Since, err)
	}
	insightsSeedAgent(t, f.s, "agt_before", "before", f.project.ID, "role_test", "codex", "hosted")
	insightsSeedSession(t, f.s, "ses_before", "agt_before", since.Add(-time.Hour))
	insightsSeedOpenTurn(t, f.s, "trn_before", "agt_before", "ses_before", f.room.ID, since.Add(-5*time.Minute))
	if got := f.read(t, UsageInsightsOptions{}).KPI.AgentsAtOnce; got.ActiveSlots != 0 || got.Peak != 0 {
		t.Fatalf("a no-usage open turn from before the range counted: %+v", got)
	}
}

// A weekly peak is observed when it was sampled, not at the end of the range.
func TestUsageInsightsWeeklyPeakObservedAtItsSample(t *testing.T) {
	t.Parallel()
	out := quotaInsightsAt(t, "UTC", "2026-06-15T09:05:00Z", 91)
	if len(out.Quota.WeeklyPeak) != 1 {
		t.Fatalf("weekly peaks: %+v", out.Quota.WeeklyPeak)
	}
	if got := out.Quota.WeeklyPeak[0].Observed; got != "2026-06-15T09:05:00.000000000Z" {
		t.Fatalf("observed = %s, want the sample time 09:05Z, not the range end", got)
	}
}

// Every per-series figure carries the four metrics side by side: tokens are the reported input plus output (null while no turn reported
// any, a real zero when one did), the cached reads ride beside them, and agent seconds are the closed turns' durations. The fixture's own
// rows: use_lead (100 in, 10 out, 900 cached, 1.50, trn_lead 08:00-08:20Z), use_work (no token count, 0.50, trn_work 08:10-08:30Z),
// use_pi (5 in, 1 out, no cost, trn_pi 10:00-10:10Z on the Saturday).
func TestUsageInsightsCarriesAllFourMetrics(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	f.seedWork(t)
	out := f.read(t, UsageInsightsOptions{Accounts: true})
	if out.KPI.Tokens == nil || *out.KPI.Tokens != 116 || out.KPI.CacheRead == nil || *out.KPI.CacheRead != 900 || out.KPI.CacheWrite != nil {
		t.Fatalf("kpi tokens: %+v", out.KPI)
	}
	if out.KPI.AgentSeconds == nil || *out.KPI.AgentSeconds != 3000 {
		t.Fatalf("kpi agent seconds: %+v", out.KPI)
	}
	monday := out.DailyByModel[1]
	if monday.Tokens == nil || *monday.Tokens != 110 || monday.Turns != 2 || monday.AgentSeconds == nil || *monday.AgentSeconds != 2400 {
		t.Fatalf("monday metrics: %+v", monday)
	}
	saturday := out.DailyByModel[0]
	if saturday.Tokens == nil || *saturday.Tokens != 6 || saturday.Turns != 1 || saturday.AgentSeconds == nil || *saturday.AgentSeconds != 600 {
		t.Fatalf("saturday metrics: %+v", saturday)
	}
	if out.TimeOfDay.Hours[10].Tokens == nil || *out.TimeOfDay.Hours[10].Tokens != 110 ||
		out.TimeOfDay.Hours[10].AgentSeconds == nil || *out.TimeOfDay.Hours[10].AgentSeconds != 1200 ||
		out.TimeOfDay.Hours[12].Turns != 1 || out.TimeOfDay.Hours[12].AgentSeconds == nil || *out.TimeOfDay.Hours[12].AgentSeconds != 600 {
		t.Fatalf("hour metrics: %+v", out.TimeOfDay.Hours[10])
	}
	if out.TimeOfDay.Hours[11].Tokens != nil || out.TimeOfDay.Hours[11].AgentSeconds != nil {
		t.Fatalf("an hour without usage is null, not zero: %+v", out.TimeOfDay.Hours[11])
	}
	if out.TimeOfDay.Weekends.Tokens == nil || *out.TimeOfDay.Weekends.Tokens != 6 ||
		out.TimeOfDay.Weekends.AgentSeconds == nil || *out.TimeOfDay.Weekends.AgentSeconds != 600 ||
		out.TimeOfDay.WeekdayWorking.Tokens == nil || *out.TimeOfDay.WeekdayWorking.Tokens != 110 {
		t.Fatalf("split metrics: %+v", out.TimeOfDay.Weekends)
	}
	if out.ByModel[0].Tokens == nil || *out.ByModel[0].Tokens != 110 || out.ByModel[0].AgentSeconds == nil || *out.ByModel[0].AgentSeconds != 2400 {
		t.Fatalf("model table metrics: %+v", out.ByModel[0])
	}
	group := out.ByWork.ByProject[0]
	if group.Tokens == nil || *group.Tokens != 116 || group.Turns != 3 || group.AgentSeconds == nil || *group.AgentSeconds != 3000 {
		t.Fatalf("project metrics: %+v", group)
	}
	room := out.ByWork.TopRooms[0]
	if room.Tokens == nil || *room.Tokens != 116 || room.AgentSeconds == nil || *room.AgentSeconds != 3000 {
		t.Fatalf("room metrics: %+v", room)
	}
	leader := out.ByWork.ByRole[0]
	if leader.Role != "leader" || leader.Tokens == nil || *leader.Tokens != 110 || leader.Turns != 1 ||
		leader.AgentSeconds == nil || *leader.AgentSeconds != 1200 {
		t.Fatalf("leader metrics: %+v", leader)
	}
	row := out.ByWork.Table[0]
	if row.Role != "leader" || row.Tokens == nil || *row.Tokens != 110 || row.Turns != 1 ||
		row.AgentSeconds == nil || *row.AgentSeconds != 1200 {
		t.Fatalf("work table leader metrics: %+v", row)
	}
	// The tokenless turn's row keeps tokens null while its agent seconds are known.
	codexWorker := out.ByWork.Table[2]
	if codexWorker.Harness != "codex" || codexWorker.Tokens != nil || codexWorker.AgentSeconds == nil || *codexWorker.AgentSeconds != 1200 {
		t.Fatalf("the tokenless turn's row: %+v", codexWorker)
	}
	piWorker := out.ByWork.Table[3]
	if piWorker.Harness != "pi" || piWorker.Tokens == nil || *piWorker.Tokens != 6 ||
		piWorker.AgentSeconds == nil || *piWorker.AgentSeconds != 600 {
		t.Fatalf("the pi row: %+v", piWorker)
	}
}

// A turn that reported a real zero in and out is a real zero in tokens, never null; a turn without an end adds nothing to agent seconds
// (the open-turn rule: an open turn is never a duration), and a tokenless turn leaves tokens null on its series.
func TestUsageInsightsZeroTokensAndOpenTurns(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	s := f.s
	day := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	insightsSeedAgent(t, s, "agt_zero", "zero", f.project.ID, "role_test", "codex", "hosted")
	insightsSeedAgent(t, s, "agt_nul", "nul", f.project.ID, "role_test", "codex", "hosted")
	insightsSeedSession(t, s, "ses_zero", "agt_zero", day.Add(7*time.Hour))
	insightsSeedSession(t, s, "ses_nul", "agt_nul", day.Add(7*time.Hour))
	insightsSeedTurn(t, s, "trn_zero", "agt_zero", "ses_zero", f.room.ID, day.Add(8*time.Hour), day.Add(8*time.Hour+5*time.Minute))
	insightsSeedOpenTurn(t, s, "trn_nul", "agt_nul", "ses_nul", f.room.ID, day.Add(9*time.Hour))
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_zero", agentID: "agt_zero", roomID: f.room.ID, turnID: "trn_zero", model: "gpt-6-sol",
		at: day.Add(8*time.Hour + 1*time.Minute), in: insightsInt(0), out: insightsInt(0), cost: insightsFloat(0)})
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_nul", agentID: "agt_nul", roomID: f.room.ID, turnID: "trn_nul", model: "gpt-6-sol",
		at: day.Add(9*time.Hour + 1*time.Minute), cost: insightsFloat(0.25)})
	out := f.read(t, UsageInsightsOptions{})
	if out.KPI.Tokens == nil || *out.KPI.Tokens != 0 {
		t.Fatalf("a reported zero is a zero: %+v", out.KPI.Tokens)
	}
	if out.KPI.AgentSeconds == nil || *out.KPI.AgentSeconds != 300 {
		t.Fatalf("the open turn adds no agent time: %+v", out.KPI.AgentSeconds)
	}
	if out.KPI.Turns != 2 {
		t.Fatalf("both turns count: %+v", out.KPI.Turns)
	}
	var zero, nul *UsageInsightsDayModel
	for index, dayModel := range out.DailyByModel {
		if dayModel.Day != "2026-06-15" {
			t.Fatalf("day: %+v", dayModel)
		}
		if dayModel.Model == "gpt-6-sol" {
			zero = &out.DailyByModel[index]
		}
	}
	// Both turns share the day-and-model cell: the closed zero turn makes tokens a real zero and the agent seconds 300, the open
	// tokenless one leaves its own marks out (no tokens of its own to add, no duration to add) while its cost still counts.
	if zero == nil || zero.Tokens == nil || *zero.Tokens != 0 || zero.Cost == nil || *zero.Cost != 0.25 || zero.AgentSeconds == nil || *zero.AgentSeconds != 300 || zero.Turns != 2 {
		t.Fatalf("the shared day cell: %+v", zero)
	}
	if nul != nil {
		t.Fatalf("no second cell was expected: %+v", nul)
	}
}

func TestUsageInsightsKpiCountsAndRestrictions(t *testing.T) {
	t.Parallel()
	decode := func(s *Store, opts UsageInsightsOptions) map[string]any {
		t.Helper()
		out, err := s.UsageInsights(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(encoded, &document); err != nil {
			t.Fatal(err)
		}
		return document
	}
	f := seedInsights(t)
	f.seedWork(t)
	empty, err := f.s.CreateProject(context.Background(), Project{Name: "quiet", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	member := decode(f.s, UsageInsightsOptions{Range: "30d", TZ: "Europe/Prague", ProjectIDs: []string{f.project.ID, empty.ID}, Now: f.now})
	memberKPI := member["kpi"].(map[string]any)
	if memberKPI["accounts_seen"] != nil {
		t.Fatalf("a caller without account access reads accounts_seen %v, want null", memberKPI["accounts_seen"])
	}
	if memberKPI["projects"] != float64(1) {
		t.Fatalf("projects with usage = %v, want 1 (the quiet project has no usage rows)", memberKPI["projects"])
	}
	codex := member["by_harness"].(map[string]any)["codex"].([]any)[0].(map[string]any)
	if codex["responses"] != float64(2) {
		t.Fatalf("codex responses = %v, want 2", codex["responses"])
	}
	admin := decode(f.s, UsageInsightsOptions{Range: "30d", TZ: "Europe/Prague", Accounts: true, ProjectIDs: []string{f.project.ID}, Now: f.now})
	adminKPI := admin["kpi"].(map[string]any)
	if adminKPI["accounts_seen"] != float64(2) {
		t.Fatalf("account admin with two weekly readings reads accounts_seen %v, want 2", adminKPI["accounts_seen"])
	}
	quiet := seedInsights(t)
	quietAdmin := decode(quiet.s, UsageInsightsOptions{Range: "30d", TZ: "Europe/Prague", Accounts: true, ProjectIDs: []string{quiet.project.ID}, Now: quiet.now})
	quietKPI := quietAdmin["kpi"].(map[string]any)
	if quietKPI["accounts_seen"] != float64(0) {
		t.Fatalf("account admin with no readings reads accounts_seen %v, want a real 0", quietKPI["accounts_seen"])
	}
	if quietKPI["projects"] != float64(0) {
		t.Fatalf("projects with usage = %v, want a real 0 when the range has no usage rows", quietKPI["projects"])
	}
}

// first_record is the time of the earliest usage record in the projects the caller can read, whatever range the read
// asks for; a record in a project the caller is not in does not move it, and with no record at all it is the empty
// string.
func TestUsageInsightsFirstRecord(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	f.seedWork(t)
	// A record long before the asked range is still the start: the field answers for the projects, not the window.
	insightsSeedUsage(t, f.s, f.project.ID, insightUsageRow{id: "use_oldest", agentID: "agt_lead", roomID: f.room.ID, turnID: "trn_lead", model: "gpt-6-sol",
		at: time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC), in: insightsInt(1), out: insightsInt(1)})
	// A record in a project the caller is not in is even earlier and must not move the value.
	insightsSeedUsage(t, f.s, f.other.ID, insightUsageRow{id: "use_foreign_early", agentID: "agt_other", roomID: f.otherRoom.ID, turnID: "trn_other", model: "gpt-6-sol",
		at: time.Date(2026, 5, 1, 7, 0, 0, 0, time.UTC), in: insightsInt(1), out: insightsInt(1)})
	out := f.read(t, UsageInsightsOptions{Range: "7d"})
	if out.FirstRecord != "2026-05-01T08:00:00.000000000Z" {
		t.Fatalf("first record: %q", out.FirstRecord)
	}
	both, err := f.s.UsageInsights(context.Background(), UsageInsightsOptions{Range: "7d", TZ: "Europe/Prague", ProjectIDs: []string{f.project.ID, f.other.ID}, Now: f.now})
	if err != nil {
		t.Fatal(err)
	}
	if both.FirstRecord != "2026-05-01T07:00:00.000000000Z" {
		t.Fatalf("first record with both projects: %q", both.FirstRecord)
	}
}

func TestUsageInsightsFirstRecordWithoutRecords(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	out := f.read(t, UsageInsightsOptions{})
	if out.FirstRecord != "" {
		t.Fatalf("first record without any usage: %q", out.FirstRecord)
	}
}

// A closed turn that started before the range and ended inside it is timed across its whole wall-clock span; an open turn
// adds nothing, and a closed turn wholly inside the range still counts.
func TestUsageInsightsCountsClosedTurnsOverlappingTheRange(t *testing.T) {
	t.Parallel()
	f := seedInsights(t)
	s := f.s
	day := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	since := time.Date(2026, 5, 16, 20, 0, 0, 0, time.UTC)
	for _, agent := range []struct{ id, slug string }{{"agt_overlap", "overlap"}, {"agt_open_range", "openrange"}, {"agt_inside", "inside"}} {
		insightsSeedAgent(t, s, agent.id, agent.slug, f.project.ID, "role_test", "codex", "hosted")
	}
	insightsSeedSession(t, s, "ses_overlap", "agt_overlap", since.Add(-time.Hour))
	insightsSeedSession(t, s, "ses_open_range", "agt_open_range", day.Add(7*time.Hour))
	insightsSeedSession(t, s, "ses_inside", "agt_inside", day.Add(7*time.Hour))
	// Closed, started ten minutes before the range and ended five minutes into it: 900 seconds.
	insightsSeedTurn(t, s, "trn_overlap", "agt_overlap", "ses_overlap", f.room.ID, since.Add(-10*time.Minute), since.Add(5*time.Minute))
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_overlap", agentID: "agt_overlap", roomID: f.room.ID, turnID: "trn_overlap", model: "gpt-6-sol",
		at: since.Add(time.Minute), in: insightsInt(10), out: insightsInt(1)})
	// Open, started inside the range: adds no duration.
	insightsSeedOpenTurn(t, s, "trn_open_range", "agt_open_range", "ses_open_range", f.room.ID, day.Add(8*time.Hour))
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_open_range", agentID: "agt_open_range", roomID: f.room.ID, turnID: "trn_open_range", model: "gpt-6-sol",
		at: day.Add(8*time.Hour + time.Minute), in: insightsInt(10), out: insightsInt(1)})
	// Closed, wholly inside the range: 300 seconds.
	insightsSeedTurn(t, s, "trn_inside", "agt_inside", "ses_inside", f.room.ID, day.Add(9*time.Hour), day.Add(9*time.Hour+5*time.Minute))
	insightsSeedUsage(t, s, f.project.ID, insightUsageRow{id: "use_inside", agentID: "agt_inside", roomID: f.room.ID, turnID: "trn_inside", model: "gpt-6-sol",
		at: day.Add(9*time.Hour + time.Minute), in: insightsInt(10), out: insightsInt(1)})
	out := f.read(t, UsageInsightsOptions{})
	if out.KPI.Turns != 3 {
		t.Fatalf("turns: %d, want 3", out.KPI.Turns)
	}
	if out.KPI.AgentSeconds == nil || *out.KPI.AgentSeconds != 1200 {
		t.Fatalf("agent seconds: %+v, want 1200 (900 for the overlapping closed turn plus 300 inside; the open turn adds nothing)", out.KPI.AgentSeconds)
	}
}
