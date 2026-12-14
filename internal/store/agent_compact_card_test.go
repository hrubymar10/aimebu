package store

import (
	"context"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// TestAutomaticCompactionSettlesQueuedRequest pins the settle rule: when the harness compacts on its own while a manual
// request is queued, the request is settled as done by that compaction instead of hanging on the card and on the queue.
func TestAutomaticCompactionSettlesQueuedRequest(t *testing.T) {
	t.Parallel()
	s, _, room, makeAgent := selfCompactFixture(t)
	ctx := context.Background()
	lead := makeAgent("autocompactlead", "role_lead")
	if _, err := s.db.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	card, err := s.AgentCardByID(ctx, lead.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestPersonAgentCompact(lead.ID, "owner", card.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatalf("queue: %v", err)
	}
	turn, err := s.RecordTurn(ctx, Turn{AgentID: lead.ID, SessionID: "ses_" + lead.Slug, Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(map[string]any{"compaction": adapter.Compaction{PreTokens: 467700, PostTokens: 28900}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, turn.ID, lead.ID, turn.ID+":compact", "compaction", "compacted", frame); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_context_compact WHERE agent_id=?`, lead.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("pending after the automatic compaction=%d err=%v", queued, err)
	}
	var status, requester string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.status'),json_extract(payload_json,'$.requested_by_kind') FROM event WHERE kind='agent_compact_done' AND agent_id=?`, lead.ID).Scan(&status, &requester); err != nil || status != "done" || requester != "user" {
		t.Fatalf("result status=%q requester=%q err=%v", status, requester, err)
	}
}

// TestCardHidesQueuedLineBehindADispatchedTurn pins the card rule: a turn that was dispatched after the request was queued
// must not show "Compaction queued for the next turn" next to a turn that is already on its way; a request queued while an
// earlier turn is still running keeps the line, because the next turn really is the one that will carry it.
func TestCardHidesQueuedLineBehindADispatchedTurn(t *testing.T) {
	t.Parallel()
	s, project, room, makeAgent := selfCompactFixture(t)
	ctx := context.Background()
	lead := makeAgent("cardlead", "role_lead")
	if _, err := s.db.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	// An earlier turn of the same agent is dispatched before the request is queued and is still running.
	earlier, err := s.RecordTurn(ctx, Turn{AgentID: lead.ID, SessionID: "ses_" + lead.Slug, Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "turn_dispatch_requested", ProjectID: project.ID, RoomID: room.ID, AgentID: lead.ID, TurnID: earlier.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	card, err := s.AgentCardByID(ctx, lead.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestPersonAgentCompact(lead.ID, "owner", card.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatalf("queue: %v", err)
	}
	states, err := s.AgentCompactStatesForRoom(ctx, room.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if info := states[lead.ID]; info.State == nil || info.State.Status != "pending" {
		t.Fatalf("a request queued during a running turn must stay pending: %+v", info.State)
	}
	// A later turn is dispatched after the request: the queued line must go away while that turn is on its way.
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited' WHERE id=?`, earlier.ID); err != nil {
		t.Fatal(err)
	}
	later, err := s.RecordTurn(ctx, Turn{AgentID: lead.ID, SessionID: "ses_" + lead.Slug, Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "turn_dispatch_requested", ProjectID: project.ID, RoomID: room.ID, AgentID: lead.ID, TurnID: later.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	states, err = s.AgentCompactStatesForRoom(ctx, room.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if info := states[lead.ID]; info.State != nil && strings.TrimSpace(info.State.Status) != "" {
		t.Fatalf("a turn dispatched after the request must not show the queued line: %+v", info.State)
	}
}
