package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// seedInsightsBench builds a temp database holding a million usage rows and a hundred thousand turns, spread over spanDays days, and
// answers the store, the project's id and the fixture's now. It writes only under t.TempDir() and never touches the real data root.
func seedInsightsBench(t *testing.T, spanDays int) (*Store, string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(context.Background(), filepath.Join(dir, "bench.sqlite"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	project, room, message := fixture(t, s)
	_ = message
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead) VALUES ('role_lead','leader','Leader','body','leader',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_test','worker','Worker','body','worker')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_bench','host','hash',1,1,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_bench',?,'mch_bench','/tmp/bench')`, project.ID); err != nil {
		t.Fatal(err)
	}
	// Three agents on two harnesses, so the role, harness and model breakdowns have something to group.
	agents := []struct{ id, slug, role, tool string }{
		{"agt_b1", "one", "role_lead", "codex"},
		{"agt_b2", "two", "role_test", "codex"},
		{"agt_b3", "three", "role_test", "pi"},
	}
	for _, agent := range agents {
		if _, err := s.db.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
			VALUES (?,?,?,?,?,'native','gpt-6-sol','hosted','mch_bench','chk_bench','hash','bench',?)`,
			agent.id, agent.slug, project.ID, agent.role, agent.tool, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	const rows = 1_000_000
	const turns = 100_000
	span := spanDays * 24 * 60
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	turnStmt, err := tx.Prepare(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle,started_at,ended_at)
		VALUES (?,?,?,?,?,1,'normal','exited','completed','settled',?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer turnStmt.Close()
	sessionStmt, err := tx.Prepare(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,?,'fresh_with_history',?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer sessionStmt.Close()
	usageStmt, err := tx.Prepare(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,tokens_cache_read,tokens_cache_write,cost_est,model,partial,source,created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,0,'measured',?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer usageStmt.Close()
	models := []string{"gpt-6-sol", "gpt-6-luna", "unlisted-model"}
	for index := 0; index < turns; index++ {
		agent := agents[index%len(agents)]
		session := fmt.Sprintf("ses_%d", index)
		// A session is unique per agent and generation, so each agent's sessions count up rather than all sharing generation 0.
		generation := index / len(agents)
		started := now.Add(-time.Duration(index%span) * time.Minute)
		if _, err := sessionStmt.Exec(session, agent.id, generation, started.Format(timestampLayout)); err != nil {
			t.Fatal(err)
		}
		if _, err := turnStmt.Exec(fmt.Sprintf("trn_%d", index), agent.id, session, generation, room.ID,
			started.Format(timestampLayout), started.Add(3*time.Minute).Format(timestampLayout)); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < rows; index++ {
		agent := agents[index%len(agents)]
		turn := index % turns
		at := now.Add(-time.Duration(index%span) * time.Minute).Add(time.Duration(index%60) * time.Second)
		var in, out, read any
		var cost any
		if index%10 != 0 {
			in, out, read = 100+index%50, 10+index%20, 900+index%100
		}
		if index%7 != 0 {
			cost = 0.001 * float64(index%1000)
		}
		if _, err := usageStmt.Exec(fmt.Sprintf("use_%d", index), fmt.Sprintf("evt_%d", index), fmt.Sprintf("trn_%d", turn), agent.id, room.ID, project.ID,
			in, out, read, nil, cost, models[index%len(models)], at.Format(timestampLayout)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return s, project.ID, now
}

// insightsBenchRead times one Insights read of a range on a seeded store.
func insightsBenchRead(t *testing.T, s *Store, projectID string, now time.Time, rng string) (UsageInsights, time.Duration) {
	t.Helper()
	start := time.Now()
	out, err := s.UsageInsights(context.Background(), UsageInsightsOptions{Range: rng, TZ: "Europe/Prague", ProjectIDs: []string{projectID}, Accounts: true, Now: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return out, time.Since(start)
}

// TestUsageInsightsMillionRows measures the read a million usage rows cost: a year of data read for 30 and for 90 days, which is the
// density a database that size really has (about 82 000 responses in a 30-day window), and then every row inside the 30-day window, which
// is the worst case the same table can present. It is skipped unless AIMEBU_INSIGHTS_BENCH=1, so the suite stays fast.
func TestUsageInsightsMillionRows(t *testing.T) {
	if os.Getenv("AIMEBU_INSIGHTS_BENCH") != "1" {
		t.Skip("set AIMEBU_INSIGHTS_BENCH=1 to seed a million usage rows and measure the read")
	}
	ctx := context.Background()
	s, projectID, now := seedInsightsBench(t, 365)

	// The phase timings, so a slow read names what costs the seconds rather than the whole endpoint.
	if os.Getenv("AIMEBU_INSIGHTS_PROFILE") == "1" {
		loc, err := time.LoadLocation("Europe/Prague")
		if err != nil {
			t.Fatal(err)
		}
		until := now.Add(time.Hour)
		since := until.AddDate(0, 0, -UsageInsightsRanges["30d"])
		filter := usageInsightsFilter("u", since, until, []string{projectID})
		bucket := insightsBucketFor(since, until, loc)
		for _, phase := range []struct {
			name string
			run  func(*UsageInsights) error
		}{
			{"usage-record pass", func(o *UsageInsights) error { return s.insightsUsagePass(ctx, loc, bucket, filter, nil, o) }},
			{"session pass", func(o *UsageInsights) error { return s.insightsSessionPass(ctx, filter, []string{projectID}, o) }},
			{"turn pass", func(o *UsageInsights) error {
				return s.insightsConcurrency(ctx, []string{projectID}, since, until, &o.KPI.AgentsAtOnce)
			}},
			{"event pass", func(o *UsageInsights) error {
				return s.insightsSwitches(ctx, loc, []string{projectID}, since, until, o)
			}},
			{"quota pass", func(o *UsageInsights) error { return s.insightsQuota(ctx, since, until, o) }},
		} {
			target := UsageInsights{}
			for hour := 0; hour < 24; hour++ {
				target.TimeOfDay.Hours = append(target.TimeOfDay.Hours, UsageInsightsHour{Hour: hour})
			}
			start := time.Now()
			if err := phase.run(&target); err != nil {
				t.Fatal(err)
			}
			t.Logf("phase %s: %s", phase.name, time.Since(start))
		}
	}

	// A warm read of each range first, so the numbers below are not the first touch of the file.
	insightsBenchRead(t, s, projectID, now, "7d")
	insightsBenchRead(t, s, projectID, now, "30d")
	out, elapsed := insightsBenchRead(t, s, projectID, now, "30d")
	t.Logf("30d over %d responses of a year of data: %s (days %d, hours %d)", out.KPI.Responses, elapsed, len(out.DailyByModel), len(out.TimeOfDay.Hours))
	if out.KPI.Responses <= 0 || out.KPI.Responses >= 1_000_000 {
		t.Fatalf("the 30-day window saw %d responses, which is not a window of a year of data", out.KPI.Responses)
	}
	_, elapsed90 := insightsBenchRead(t, s, projectID, now, "90d")
	t.Logf("90d over the same database: %s", elapsed90)

	// The worst case: every row inside the 30-day window.
	dense, denseProject, denseNow := seedInsightsBench(t, 30)
	denseOut, denseElapsed := insightsBenchRead(t, dense, denseProject, denseNow, "30d")
	t.Logf("30d with all %d responses inside the window: %s (days %d)", denseOut.KPI.Responses, denseElapsed, len(denseOut.DailyByModel))
}
