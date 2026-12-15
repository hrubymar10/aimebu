package store

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

// TestCompactCardResultLineExpires pins the card result line: done and failed stay for the same two-minute window as the
// switch started line, and go as soon as a newer turn of the same agent is dispatched after the result event.
func TestCompactCardResultLineExpires(t *testing.T) {
	s, project, room, makeAgent := selfCompactFixture(t)
	ctx := context.Background()
	done := makeAgent("compactdone", "role_worker")
	failed := makeAgent("compactfailed", "role_worker")
	agents := []Agent{done, failed}
	for _, agent := range agents {
		if _, err := s.db.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		// The dispatch of the turn that carries the request is recorded before the compaction result: it is not a newer turn and
		// must not hide the result line.
		turn, err := s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: "ses_" + agent.Slug, Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.AppendEvent(Event{Kind: "turn_dispatch_requested", ProjectID: project.ID, RoomID: room.ID, AgentID: agent.ID, TurnID: turn.ID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		card, err := s.AgentCardByID(ctx, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.RequestPersonAgentCompact(agent.ID, "owner", card.DesiredRev, true)
			return err
		}); err != nil {
			t.Fatalf("queue %s: %v", agent.Slug, err)
		}
		var requestID string
		if err := s.db.QueryRow(`SELECT id FROM agent_context_compact WHERE agent_id=?`, agent.ID).Scan(&requestID); err != nil {
			t.Fatal(err)
		}
		status, reason := "done", ""
		if agent.ID == failed.ID {
			status, reason = "failed", "compact failed"
		}
		if err := s.SettleAgentCompact(ctx, requestID, agent.ID, status, reason); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	wantResultAt := base.Format(timestampLayout)
	for agentID, kind := range map[string]string{done.ID: "agent_compact_done", failed.ID: "agent_compact_failed"} {
		result, err := s.db.Exec(`UPDATE event SET created_at=? WHERE agent_id=? AND kind=?`, wantResultAt, agentID, kind)
		if err != nil {
			t.Fatal(err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			t.Fatalf("result rows for %s=%d err=%v", kind, changed, err)
		}
	}
	// The store's existing injectable UTC clock drives the window in the card read.
	now := base.Add(30 * time.Second)
	s.resourceRetryNow = func() time.Time { return now }
	states := func() map[string]AgentCompactCardInfo {
		t.Helper()
		got, err := s.AgentCompactStatesForRoom(ctx, room.ID, "owner")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	wantExpires := (switchStartedVisibleWindow - 30*time.Second).Milliseconds()
	doneInside := states()[done.ID]
	if doneInside.State == nil || doneInside.State.Status != "done" || doneInside.State.ExpiresInMS == nil || *doneInside.State.ExpiresInMS != wantExpires {
		t.Fatalf("done inside the window=%+v, want expires_in_ms %d", doneInside.State, wantExpires)
	}
	failedInside := states()[failed.ID]
	if failedInside.State == nil || failedInside.State.Status != "failed" || failedInside.State.Error != "compact failed" || failedInside.State.ExpiresInMS == nil || *failedInside.State.ExpiresInMS != wantExpires {
		t.Fatalf("failed inside the window=%+v, want expires_in_ms %d", failedInside.State, wantExpires)
	}
	wantJSON := `"expires_in_ms":` + strconv.Itoa(int(wantExpires))
	for label, state := range map[string]*AgentCompactState{"done": doneInside.State, "failed": failedInside.State} {
		raw, err := json.Marshal(state)
		if err != nil || !strings.Contains(string(raw), wantJSON) {
			t.Fatalf("%s JSON=%s err=%v, want %s", label, raw, err, wantJSON)
		}
	}
	now = base.Add(switchStartedVisibleWindow - time.Second)
	if got := states()[done.ID]; got.State == nil || got.State.ExpiresInMS == nil || *got.State.ExpiresInMS != 1000 {
		t.Fatalf("done one second before the window edge=%+v, want expires_in_ms 1000", got.State)
	}
	now = base.Add(switchStartedVisibleWindow)
	for label, info := range map[string]AgentCompactCardInfo{"done": states()[done.ID], "failed": states()[failed.ID]} {
		if info.State == nil || info.State.ExpiresInMS == nil || *info.State.ExpiresInMS != 0 {
			t.Fatalf("%s at the window edge=%+v, want expires_in_ms 0", label, info.State)
		}
		raw, err := json.Marshal(info.State)
		if err != nil || !strings.Contains(string(raw), `"expires_in_ms":0`) {
			t.Fatalf("%s edge JSON=%s err=%v, want expires_in_ms 0", label, raw, err)
		}
	}
	now = base.Add(switchStartedVisibleWindow + time.Second)
	if got := states(); got[done.ID].State != nil || got[failed.ID].State != nil {
		t.Errorf("past the window done=%+v failed=%+v, want both gone", got[done.ID].State, got[failed.ID].State)
	}
	// A newer turn dispatched after both results hides done and failed even inside the window.
	now = base.Add(30 * time.Second)
	for _, agent := range agents {
		if _, err := s.db.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		turn, err := s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: "ses_" + agent.Slug, Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.AppendEvent(Event{Kind: "turn_dispatch_requested", ProjectID: project.ID, RoomID: room.ID, AgentID: agent.ID, TurnID: turn.ID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := states(); got[done.ID].State != nil || got[failed.ID].State != nil {
		t.Errorf("after a newer dispatched turn done=%+v failed=%+v, want both gone", got[done.ID].State, got[failed.ID].State)
	}
}
