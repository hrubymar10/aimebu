package store

import (
	"strings"
	"testing"
)

// The dedupe the idle sweep runs once a minute per watched agent filters events by agent and kind, then by the payload's turn id:
// `WHERE agent_id=? AND kind=? AND json_extract(payload_json,'$.turn_id')=?`. EXPLAIN QUERY PLAN on the first version showed the
// only matching index was event_agent_created, narrowing on agent_id alone: every check then walked the agent's whole event
// history to filter the kind. Migration 162 adds event_agent_kind (agent_id, kind) for exactly this read. This test pins the plan
// on the exact query: it must ride event_agent_kind with both columns matched, never an unindexed scan or an agent-only index.
// It runs on a scratch store this test owns, never on a real database.
func TestIdleNoticeDedupeUsesAnAgentKindIndex(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN SELECT EXISTS(SELECT 1 FROM event WHERE agent_id='agt_x' AND kind='worker_idle_notice' AND json_extract(payload_json,'$.turn_id')='trn_x')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, " | ")
	if !strings.Contains(joined, "event_agent_kind (agent_id=? AND kind=?)") {
		t.Fatalf("the dedupe query must search event_agent_kind on both columns; plan = %q", plan)
	}
	if isBareEventScan(joined) {
		t.Fatalf("the dedupe query scans the event table without an index; plan = %q", plan)
	}
}

// isBareEventScan says whether an EXPLAIN QUERY PLAN plan contains an unindexed scan of the event table, as opposed to steps riding
// indexes ("SCAN event USING INDEX ..." is indexed; a bare "SCAN event" is not; other tables are not this test's subject).
func isBareEventScan(plan string) bool {
	for {
		i := strings.Index(plan, "SCAN event")
		if i < 0 {
			return false
		}
		rest := plan[i+len("SCAN event"):]
		if strings.HasPrefix(rest, " USING INDEX") || strings.HasPrefix(rest, " USING COVERING INDEX") {
			return false
		}
		return true
	}
}
