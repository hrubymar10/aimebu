package store

import (
	"context"
	"strings"
	"testing"
)

func compactGenerationFixture(t *testing.T) (*Store, Room, Agent) {
	t.Helper()
	s, _, room, agent := switchReviewFixture(t)
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude',variant='native',model='haiku',provider='',observed='idle' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='compact-session',native_session_started_at=? WHERE agent_id=?`, timestamp(), agent.ID); err != nil {
		t.Fatal(err)
	}
	return s, room, agent
}

func requestCompactForGeneration(t *testing.T, s *Store, agentID string) string {
	t.Helper()
	ctx := context.Background()
	card, err := s.AgentCardByID(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestPersonAgentCompact(agentID, "usr_switch", card.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.db.QueryRow(`SELECT id FROM agent_context_compact WHERE agent_id=?`, agentID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func requireFailedCompactAfterGenerationChange(t *testing.T, s *Store, roomID, agentID, requestID string) {
	t.Helper()
	ctx := context.Background()
	states, err := s.AgentCompactStatesForRoom(ctx, roomID, "usr_switch")
	if err != nil || states[agentID].State == nil || states[agentID].State.Status != "failed" {
		t.Fatalf("compact state=%+v err=%v, want failed", states[agentID], err)
	}
	if states[agentID].State.Error == "" {
		t.Fatal("failed compact has no reason")
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_context_compact WHERE id=?`, requestID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale compact rows=%d err=%v", count, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='agent_compact_failed' AND json_extract(payload_json,'$.request_id')=?`, requestID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failure events=%d err=%v", count, err)
	}
}

func TestQueuedCompactFailsWhenStoppedAgentReactivates(t *testing.T) {
	s, room, agent := compactGenerationFixture(t)
	ctx := context.Background()
	requestID := requestCompactForGeneration(t, s, agent.ID)
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, "usr_switch", "stopped", card.DesiredRev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	card, err = s.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, "usr_switch", "active", card.DesiredRev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireFailedCompactAfterGenerationChange(t, s, room.ID, agent.ID, requestID)
	requestCompactForGeneration(t, s, agent.ID)
}

func TestQueuedCompactFailsWhenSwitchSkipsHandoff(t *testing.T) {
	s, room, agent := compactGenerationFixture(t)
	ctx := context.Background()
	requestID := requestCompactForGeneration(t, s, agent.ID)
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "pi", "native", "test", "test", nil, card.DesiredRev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].Generation != 1 {
		t.Fatalf("switch controls=%+v err=%v", controls, err)
	}
	requireFailedCompactAfterGenerationChange(t, s, room.ID, agent.ID, requestID)
	if err := s.ConfirmSpawn(ctx, agent.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='next-compact-session',native_session_started_at=? WHERE agent_id=? AND generation=1`, timestamp(), agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	requestCompactForGeneration(t, s, agent.ID)
	states, err := s.AgentCompactStatesForRoom(ctx, room.ID, "usr_switch")
	if err != nil || states[agent.ID].State == nil || !strings.EqualFold(states[agent.ID].State.Status, "pending") {
		t.Fatalf("new compact state=%+v err=%v", states[agent.ID], err)
	}
}
