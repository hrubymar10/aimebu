package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestCloseRoomToolRefusesWorkerBusyElsewhereUnlessForced(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "closinglead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "busyworker")
	resp := f.toolPost(t, "/api/agent/rooms", leadKey, "create-closing-busy", map[string]string{"title": "closing busy"})
	var closing store.Room
	err := json.NewDecoder(resp.Body).Decode(&closing)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("create closing room status=%d room=%+v err=%v", resp.StatusCode, closing, err)
	}
	resp = f.toolPost(t, "/api/agent/rooms", leadKey, "create-destination-busy", map[string]string{"title": "destination busy"})
	var dest store.Room
	err = json.NewDecoder(resp.Body).Decode(&dest)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("create destination room status=%d room=%+v err=%v", resp.StatusCode, dest, err)
	}
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		if err := tx.AddMember(closing.ID, "agent", worker.ID); err != nil {
			return err
		}
		if err := tx.AddMember(dest.ID, "agent", worker.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE agent SET home_room_id=?,desired='active',observed='in_turn' WHERE id=?`, closing.ID, worker.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_busy_worker',?,0,'fresh_with_history','2026-10-13T00:00:00.000000000Z')`, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES ('trn_busy_worker',?,'ses_busy_worker',0,?,1,'normal','running','2026-10-13T00:00:00.000000000Z')`, worker.ID, dest.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+closing.ID+"/close", leadKey, "close-busy-worker", map[string]any{"lifecycle_rev": 0})
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("close status=%d body=%s, want 409 room_agents_busy", resp.StatusCode, body)
	}
	var refused struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Workers []struct {
			AgentID string `json:"agent_id"`
			RoomID  string `json:"room_id"`
			Kind    string `json:"kind"`
		} `json:"workers"`
	}
	if err := json.Unmarshal(body, &refused); err != nil {
		t.Fatalf("decode refusal: %v body=%s", err, body)
	}
	if refused.Error != "room_agents_busy" {
		t.Fatalf("error=%q body=%s, want room_agents_busy", refused.Error, body)
	}
	if !strings.Contains(refused.Message, "wait") || !strings.Contains(refused.Message, "force: true") {
		t.Fatalf("message does not say to wait or use force: true: %q", refused.Message)
	}
	if len(refused.Workers) != 1 || refused.Workers[0].AgentID != worker.ID || refused.Workers[0].RoomID != dest.ID || refused.Workers[0].Kind != "turn" {
		t.Fatalf("workers=%+v, want one turn of %s in %s", refused.Workers, worker.ID, dest.ID)
	}
	room, err := f.db.RoomByID(context.Background(), closing.ID)
	if err != nil || room.Lifecycle != "open" || room.LifecycleRev != 0 {
		t.Fatalf("refused close changed room: %+v err=%v", room, err)
	}
	card, err := f.db.AgentCardByID(context.Background(), worker.ID)
	if err != nil || card.Desired != "active" {
		t.Fatalf("refused close changed worker: %+v err=%v", card, err)
	}
	var events int
	if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM event WHERE room_id=? AND kind IN ('room_closing','room_close_agent_paused')`, closing.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("refused close wrote %d closing events", events)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+closing.ID+"/close", leadKey, "close-busy-worker-force", map[string]any{"lifecycle_rev": 0, "force": true})
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("forced close status=%d body=%s", resp.StatusCode, body)
	}
	room, err = f.db.RoomByID(context.Background(), closing.ID)
	if err != nil || room.Lifecycle != "closing" {
		t.Fatalf("forced close room=%+v err=%v, want closing", room, err)
	}
	card, err = f.db.AgentCardByID(context.Background(), worker.ID)
	if err != nil || card.Desired != "not_accepting" {
		t.Fatalf("forced close worker=%+v err=%v, want not_accepting", card, err)
	}
}
