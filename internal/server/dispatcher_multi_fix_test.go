package server

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The routing predicate is the stored flow key only: a task room titled
// routing-<name> without that key is an ordinary task room and closes normally,
// leaving its dispatcher untouched.
func TestKeylessRoutingTitledTaskRoomClosesNormally(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	dispA, _ := f.createToolAgentNamed(t, "role_dispatcher_default", "dispa")
	f.createToolAgentNamed(t, "role_dispatcher_default", "dispb")
	if _, err := f.exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	var legacy store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		legacy, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: "legacy desk", Purpose: store.RoomPurposeTask, CreatedBy: "usr_test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE room SET title='routing-legacy', team_flow_room_key='', restricted=0, purpose='task', assigner_agent_id=? WHERE id=?`, dispA.ID, legacy.ID); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+legacy.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	var closed struct {
		ID      string `json:"id"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&closed); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || closed.Error != "" || closed.ID != legacy.ID {
		t.Fatalf("keyless routing-<name> task room close = %d %+v; want 202 for %s", resp.StatusCode, closed, legacy.ID)
	}
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var desired string
	if err := reader.QueryRow(`SELECT desired FROM agent WHERE id=?`, dispA.ID).Scan(&desired); err != nil {
		t.Fatal(err)
	}
	if desired != "active" {
		t.Fatalf("dispatcher desired after closing an ordinary routing-<name> titled room = %q, want active (pair close ran on a keyless room)", desired)
	}
}

func TestOrdinaryRoutingTitledTaskRoomCloseAndDelete(t *testing.T) {
	t.Parallel()
	t.Run("close", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.seed()
		var room store.Room
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			var err error
			room, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: "routing", Purpose: store.RoomPurposeTask, CreatedBy: "usr_test"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if room.TeamFlowRoomKey != "" {
			t.Fatalf("ordinary task room titled routing key = %q; want empty", room.TeamFlowRoomKey)
		}
		resp := f.request(http.MethodPost, "/api/rooms/"+room.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
		var closed struct {
			ID    string `json:"id"`
			Error string `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&closed); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted || closed.Error != "" || closed.ID != room.ID {
			t.Fatalf("ordinary task room titled routing close = %d %+v; want 202", resp.StatusCode, closed)
		}
	})
	t.Run("delete", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.seed()
		var room store.Room
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			var err error
			room, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: "routing", Purpose: store.RoomPurposeTask, CreatedBy: "usr_test"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.exec(`UPDATE room SET lifecycle='closed', closed_at='2026-01-01T00:00:00Z' WHERE id=?`, room.ID); err != nil {
			t.Fatal(err)
		}
		resp := f.request(http.MethodDelete, "/api/rooms/"+room.ID, nil, true)
		body := make([]byte, 4096)
		n, _ := resp.Body.Read(body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("ordinary task room titled routing delete = %d %s; want 204", resp.StatusCode, strings.TrimSpace(string(body[:n])))
		}
	})
}
