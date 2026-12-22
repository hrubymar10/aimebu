package store

import (
	"context"
	"testing"
	"time"
)

// A finished switch's card line lasts two minutes from the completion time the completion pass records: a fresh one shows, one past
// the window is gone from the card (so a reload does not bring it back), and a failed switch keeps its line however old it is.
func TestStartedSwitchCardLineExpires(t *testing.T) {
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	at := time.Now().UTC()
	writeHandoff := func(status string, completedAt time.Time) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,completed_at) VALUES (?,?,?,?,?,?)`,
			agent.ID, room.ID, status, at.Format(timestampLayout), at.Add(15*time.Minute).Format(timestampLayout), completedAt.Format(timestampLayout)); err != nil {
			t.Fatal(err)
		}
	}
	// The card of the room's agent list, which an open agents page re-reads, as well as the agent's own card.
	roomSwitch := func() *AgentSwitch {
		t.Helper()
		states, err := s.AgentRoomStates(ctx, room.ID, "usr_switch_cont", time.Now(), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		for _, state := range states.Agents {
			if state.Card.ID == agent.ID {
				return state.Card.Switch
			}
		}
		t.Fatalf("the agent is not in its room's list")
		return nil
	}

	writeHandoff("started", at)
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || card.Switch == nil || card.Switch.State != "started" {
		t.Fatalf("a switch that just completed: %+v %v", card.Switch, err)
	}
	if listed := roomSwitch(); listed == nil || listed.State != "started" {
		t.Fatalf("the room list of a switch that just completed: %+v", listed)
	}

	writeHandoff("started", at.Add(-(2*time.Minute + time.Second)))
	if card, err := s.AgentCardByID(ctx, agent.ID); err != nil || card.Switch != nil {
		t.Fatalf("a switch that completed past the window still shows: %+v %v", card.Switch, err)
	}
	if listed := roomSwitch(); listed != nil {
		t.Fatalf("the room list still shows a switch that completed past the window: %+v", listed)
	}

	// A failed switch is not a finished one: its line stays until the next switch or a retry.
	if _, err := s.db.Exec(`DELETE FROM switch_handoff WHERE agent_id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO agent_switch(agent_id,room_id,tool,variant,launcher_id,model,provider,state,error,requested_at) VALUES (?,?,?,?,?,?,?,'failed',?,?)`,
		agent.ID, room.ID, "claude", "native", nil, "haiku", "fake", "Supervisor rejected the new adapter.", at.Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
	if card, err := s.AgentCardByID(ctx, agent.ID); err != nil || card.Switch == nil || card.Switch.State != "failed" {
		t.Fatalf("a failed switch: %+v %v", card.Switch, err)
	}
}

// A kept switch's confirmed cutover (kept_started) shows the same started card line an ordinary cutover does. These pin
// the two builders the switch advance's own read path does not cover: the room's agent list, and a transaction that reads
// the card back after the agent_switch row is gone (the control card the advance returns and the dispatcher sends to the
// room).
func TestKeptStartedShowsOnTheRoomAgentsList(t *testing.T) {
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	at := time.Now().UTC()
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,completed_at) VALUES (?,?,?,?,?,?)`,
		agent.ID, room.ID, "kept_started", at.Format(timestampLayout), at.Add(15*time.Minute).Format(timestampLayout), at.Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM agent_switch WHERE agent_id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	states, err := s.AgentRoomStates(ctx, room.ID, "usr_switch_cont", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID != agent.ID {
			continue
		}
		if state.Card.Switch == nil || state.Card.Switch.State != "started" || state.Card.Switch.HandoffStatus != "kept_started" || state.Card.Switch.CompletedAt == "" {
			t.Fatalf("the room's agent list must show the kept switch's card line: %+v", state.Card.Switch)
		}
		return
	}
	t.Fatalf("the agent is not in its room's list")
}

func TestKeptStartedShowsOnTheTransactionalCard(t *testing.T) {
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	at := time.Now().UTC()
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,completed_at) VALUES (?,?,?,?,?,?)`,
		agent.ID, room.ID, "kept_started", at.Format(timestampLayout), at.Add(15*time.Minute).Format(timestampLayout), at.Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM agent_switch WHERE agent_id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	err := s.Tx(ctx, func(tx *Tx) error {
		card, err := tx.agentCardByID(agent.ID)
		if err != nil {
			return err
		}
		if card.Switch == nil || card.Switch.State != "started" || card.Switch.HandoffStatus != "kept_started" || card.Switch.CompletedAt == "" {
			t.Errorf("a transaction card read after the switch row is gone must still show the kept switch's line: %+v", card.Switch)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
