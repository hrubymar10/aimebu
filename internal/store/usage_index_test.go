package store

import (
	"strings"
	"testing"
)

// Every read of usage_record, and the turn count beside it, must be an index search: with no index each limit check, agent card and
// profile read the whole table (pi adds a row per model call), and the history only grows. A plan step "SCAN <table>" is that read.
func TestUsageQueriesNeverScanATable(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	queries := map[string]string{
		"room turns":    usageLimitTurnsSQL("t.room_id=?"),
		"project turns": usageLimitTurnsSQL("r.project_id=?"),
		"room cost":     usageLimitCostSQL("room_id=?"),
		"project cost":  usageLimitCostSQL("project_id=?"),
		"latest usage":  latestUsageSQL,
		"agent cost":    agentCostSQL,
		"agent profile": agentTodaySQL,
	}
	for name, query := range queries {
		args := make([]any, strings.Count(query, "?"))
		for i := range args {
			args[i] = "x"
		}
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		for _, step := range plan {
			if strings.HasPrefix(step, "SCAN ") {
				t.Errorf("%s reads a whole table: %q\nplan: %q", name, step, plan)
			}
		}
		if name == "latest usage" {
			for _, step := range plan {
				if strings.Contains(step, "TEMP B-TREE") {
					t.Errorf("latest usage sorts the agent's whole history: %q", plan)
				}
			}
		}
	}
}

// The list_agents tool reads each agent's latest usage record through the same join the agent card uses, so the record must come
// from usage_record_agent_time (migrations.go, migration 75): "SEARCH u2 USING INDEX usage_record_agent_time (agent_id=?)". A scan
// here would be per agent, over a history that only grows. The plan's one TEMP B-TREE sorts the project's own agents for the list's
// ORDER BY a.created_at,a.id, which is not a usage read and is left alone.
func TestAgentListToolReadsEachAgentsLatestUsageByIndex(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+projectAgentsSQL, "prj_x")
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, step := range plan {
		// u, u2 and ut are the usage_record and turn reads of the latest-record lookup.
		if strings.HasPrefix(step, "SCAN u") {
			t.Errorf("the agent list reads a whole usage table: %q\nplan: %q", step, plan)
		}
	}
	t.Logf("agent list plan: %q", plan)
}
