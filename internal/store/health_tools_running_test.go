package store

import (
	"context"
	"testing"
	"time"
)

// A silent turn with a tool running is not stuck: the newest normalized activity row says how many tools are in flight, and a finish
// restores the stuck flag if the turn stays silent past the threshold.
func TestHealthIgnoresStuckWhileAToolRuns(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	old := time.Now().Add(-11 * time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := s.db.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, old, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE turn_id=?`, old, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	insertActivity := func(seq int, at, payload string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO event(seq,kind,project_id,room_id,agent_id,turn_id,payload_json,created_at)
			VALUES (?,'supervisor_activity',?,?,?,?,?,?)`, seq, f.project.ID, f.room.ID, f.agent.ID, f.turn.ID, payload, at); err != nil {
			t.Fatal(err)
		}
	}
	stuckFlags := func() (int, int, int) {
		t.Helper()
		one, err := s.AgentHealth(ctx, f.agent.ID, time.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		all, err := s.HealthForUser(ctx, owner, time.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		states, err := s.AgentRoomStates(ctx, f.room.ID, owner, time.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		count := func(flags []HealthFlag) int {
			n := 0
			for _, flag := range flags {
				if flag.Code == "stuck" {
					n++
				}
			}
			return n
		}
		if len(all) != 1 || len(states.Agents) != 1 {
			t.Fatalf("health=%+v states=%+v", all, states)
		}
		return count(one), count(all[0].Flags), count(states.Agents[0].Flags)
	}
	insertActivity(99001, old, `{"tools_running":1,"running_tool_ids":["probe:turn"]}`)
	if a, b, c := stuckFlags(); a != 0 || b != 0 || c != 0 {
		t.Fatalf("running tool counted stuck: AgentHealth=%d HealthForUser=%d AgentRoomStates=%d", a, b, c)
	}
	insertActivity(99002, old, `{"tools_running":0}`)
	if a, b, c := stuckFlags(); a != 1 || b != 1 || c != 1 {
		t.Fatalf("finished tool flags AgentHealth=%d HealthForUser=%d AgentRoomStates=%d, want stuck in all", a, b, c)
	}
	insertActivity(99003, old, `{"tools_done":1}`)
	if a, b, c := stuckFlags(); a != 1 || b != 1 || c != 1 {
		t.Fatalf("old supervisor activity flags AgentHealth=%d HealthForUser=%d AgentRoomStates=%d, want stuck in all", a, b, c)
	}
}
