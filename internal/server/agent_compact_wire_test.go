package server

import (
	"net/http"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// TestQueuedCompactRequestCrossesTheWire pins the deliver frame carrying the queued manual compaction request: the store
// attaches it to the next turn's delivery and the server must send it, or the supervisor never compacts and the request
// stays queued while every turn runs uncompacted.
func TestQueuedCompactRequestCrossesTheWire(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "compactwirelead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "compactwireworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='pi' WHERE id=?`, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,native_session_id,native_session_started_at,start_mode,started_at)
			VALUES ('ses_compact_wire',?,0,'compact-wire-session',?,'native_resume',?)`, worker.ID, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: f.machineID, keyHash: machine.KeyHash, supportsCompactRequest: true,
		sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{worker.ID: 0}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		f.srv.machineMu.Lock()
		delete(f.srv.machines, f.machineID)
		f.srv.machineMu.Unlock()
	})
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/compact", leadKey, "compact-wire", map[string]int{"rev": 0})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("queue status=%d", resp.StatusCode)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: f.ownerUserID(t),
		Body: "@" + worker.ID + " next task"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := f.db.PrepareDispatch(t.Context(), worker.ID, "")
	if err != nil || !ready || delivery.CompactRequestID == "" {
		t.Fatalf("next turn: ready=%t request=%q err=%v", ready, delivery.CompactRequestID, err)
	}
	if err := f.srv.Dispatch(t.Context(), delivery); err != nil {
		t.Fatal(err)
	}
	select {
	case sent := <-conn.sendQueue:
		if sent.Type != protocol.Deliver {
			t.Fatalf("frame type=%s", sent.Type)
		}
		if got := sent.Delivery().CompactRequestID; got != delivery.CompactRequestID {
			t.Fatalf("delivered frame carries request=%q, want %q", got, delivery.CompactRequestID)
		}
	default:
		t.Fatal("turn was not delivered")
	}
}
