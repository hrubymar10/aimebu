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

func TestClearContextSettlesQueuedManualCompact(t *testing.T) {
	const reason = "agent context cleared before compaction ran"
	for _, requester := range []string{"person", "agent"} {
		t.Run(requester, func(t *testing.T) {
			s, room, agent := compactGenerationFixture(t)
			ctx := context.Background()
			var requestID string
			if requester == "person" {
				requestID = requestCompactForGeneration(t, s, agent.ID)
			} else {
				card, err := s.AgentCardByID(ctx, agent.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.RequestAgentCompact(agent.ID, agent.ID, card.DesiredRev, true)
					return err
				}); err != nil {
					t.Fatalf("queue agent compact: %v", err)
				}
				if err := s.db.QueryRow(`SELECT id FROM agent_context_compact WHERE agent_id=?`, agent.ID).Scan(&requestID); err != nil {
					t.Fatal(err)
				}
			}
			card, err := s.AgentCardByID(ctx, agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.RequestAgentContextClear(agent.ID, "usr_switch", card.DesiredRev)
				return err
			}); err != nil {
				t.Fatalf("request clear: %v", err)
			}
			changed, err := s.AdvanceAgentContextClears(ctx)
			if err != nil || len(changed) != 1 || changed[0].Generation != 1 {
				t.Fatalf("advance clear=%+v err=%v", changed, err)
			}
			var cleared, rows int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='agent_context_cleared' AND agent_id=?`, agent.ID).Scan(&cleared); err != nil || cleared != 1 {
				t.Fatalf("clear events=%d err=%v", cleared, err)
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_context_compact WHERE id=?`, requestID).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("compact rows=%d err=%v", rows, err)
			}
			if requester == "person" {
				requireFailedCompactAfterGenerationChange(t, s, room.ID, agent.ID, requestID)
			}
			kind := "agent_context_compact_result"
			wantByKind, wantByID := "agent", agent.ID
			if requester == "person" {
				kind = "agent_compact_failed"
				wantByKind, wantByID = "user", "usr_switch"
			}
			var status, gotReason, byKind, byID string
			if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.status'),json_extract(payload_json,'$.error'),json_extract(payload_json,'$.requested_by_kind'),json_extract(payload_json,'$.requested_by_id') FROM event WHERE kind=? AND json_extract(payload_json,'$.request_id')=? AND agent_id=?`, kind, requestID, agent.ID).Scan(&status, &gotReason, &byKind, &byID); err != nil {
				t.Fatalf("result event kind=%s: %v", kind, err)
			}
			if status != "failed" || gotReason != reason || byKind != wantByKind || byID != wantByID {
				t.Fatalf("result status=%q reason=%q by=%s/%s, want failed %q %s/%s", status, gotReason, byKind, byID, reason, wantByKind, wantByID)
			}
			notice := "Compaction of @" + agent.ID + " failed: " + reason
			var notices int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body=? AND author_kind='system'`, room.ID, notice).Scan(&notices); err != nil || notices != 1 {
				t.Fatalf("failure notice count=%d err=%v", notices, err)
			}
		})
	}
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

func TestStaleQueuedCompactSettlesBeforeNewRequest(t *testing.T) {
	const reason = "agent generation changed before compaction ran"
	for _, requester := range []string{"person", "agent"} {
		t.Run(requester, func(t *testing.T) {
			s, room, agent := compactGenerationFixture(t)
			ctx := context.Background()
			var staleID string
			if requester == "person" {
				staleID = requestCompactForGeneration(t, s, agent.ID)
			} else {
				card, err := s.AgentCardByID(ctx, agent.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.RequestAgentCompact(agent.ID, agent.ID, card.DesiredRev, true)
					return err
				}); err != nil {
					t.Fatalf("queue agent compact: %v", err)
				}
				if err := s.db.QueryRow(`SELECT id FROM agent_context_compact WHERE agent_id=?`, agent.ID).Scan(&staleID); err != nil {
					t.Fatal(err)
				}
			}
			// State the stale generation directly: bump the agent and give it a
			// session ready for the new generation, leaving the old queued row in place.
			if _, err := s.db.Exec(`UPDATE session SET generation=1,native_session_id='next-compact-session',native_session_started_at=? WHERE agent_id=? AND generation=0`, timestamp(), agent.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE agent SET generation=1 WHERE id=?`, agent.ID); err != nil {
				t.Fatal(err)
			}
			card, err := s.AgentCardByID(ctx, agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			if requester == "person" {
				if err := s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.RequestPersonAgentCompact(agent.ID, "usr_switch", card.DesiredRev, true)
					return err
				}); err != nil {
					t.Fatalf("queue new person compact: %v", err)
				}
			} else {
				if err := s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.RequestAgentCompact(agent.ID, agent.ID, card.DesiredRev, true)
					return err
				}); err != nil {
					t.Fatalf("queue new agent compact: %v", err)
				}
			}
			var newID string
			if err := s.db.QueryRow(`SELECT id FROM agent_context_compact WHERE agent_id=?`, agent.ID).Scan(&newID); err != nil {
				t.Fatal(err)
			}
			if newID == staleID {
				t.Fatalf("new request reused stale id %s", staleID)
			}
			var staleRows int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_context_compact WHERE id=?`, staleID).Scan(&staleRows); err != nil || staleRows != 0 {
				t.Fatalf("stale compact rows=%d err=%v", staleRows, err)
			}
			var newGen int
			if err := s.db.QueryRow(`SELECT generation FROM agent_context_compact WHERE id=?`, newID).Scan(&newGen); err != nil || newGen != 1 {
				t.Fatalf("new compact generation=%d err=%v, want 1", newGen, err)
			}
			kind := "agent_context_compact_result"
			wantByKind, wantByID := "agent", agent.ID
			if requester == "person" {
				kind = "agent_compact_failed"
				wantByKind, wantByID = "user", "usr_switch"
			}
			var status, gotReason, byKind, byID string
			if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.status'),json_extract(payload_json,'$.error'),json_extract(payload_json,'$.requested_by_kind'),json_extract(payload_json,'$.requested_by_id') FROM event WHERE kind=? AND json_extract(payload_json,'$.request_id')=? AND agent_id=?`, kind, staleID, agent.ID).Scan(&status, &gotReason, &byKind, &byID); err != nil {
				t.Fatalf("stale result event kind=%s: %v", kind, err)
			}
			if status != "failed" || gotReason != reason || byKind != wantByKind || byID != wantByID {
				t.Fatalf("stale result status=%q reason=%q by=%s/%s, want failed %q %s/%s", status, gotReason, byKind, byID, reason, wantByKind, wantByID)
			}
			notice := "Compaction of @" + agent.ID + " failed: " + reason
			var notices int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body=? AND author_kind='system'`, room.ID, notice).Scan(&notices); err != nil || notices != 1 {
				t.Fatalf("failure notice count=%d err=%v", notices, err)
			}
		})
	}
}
