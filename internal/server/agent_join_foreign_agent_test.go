package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// TestDispatcherAddAgentToRoomNamesForeignAgent drives the add-agent route
// over HTTP the way a track's dispatcher hits the own-both rule: it adds an
// existing agent another track's dispatcher owns to a task room its own track
// owns. The 403 keeps the forbidden code and names the target agent, its
// owning coordinator and the next step, so the caller can act on the refusal.
func TestDispatcherAddAgentToRoomNamesForeignAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := t.Context()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "uxlead")
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply flow: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()
	seedFakePool(t, f, "dispatcher")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: leadKey})

	openTrack := func(key, requestKey, track string) store.AgentCard {
		t.Helper()
		text, failed := mcpToolCall(t, f, key, "open_dispatcher_track", map[string]any{"request_key": requestKey, "track": track})
		if failed {
			t.Fatalf("open_dispatcher_track %s failed: %s", track, text)
		}
		var card store.AgentCard
		if err := json.Unmarshal([]byte(text), &card); err != nil {
			t.Fatalf("open answer %s: %v", text, err)
		}
		return card
	}
	ux := openTrack(leadKey, "open-ux", "ux")
	uxKey, err := f.srv.Auth.IssueAgentKey(ctx, ux.ID)
	if err != nil {
		t.Fatal(err)
	}
	alpha := openTrack(leadKey, "open-alpha", "alpha")

	// The ux track's dispatcher creates an ordinary task room and owns it.
	resp = f.toolPost(t, "/api/agent/rooms", uxKey, "ux-room", map[string]string{"title": "ux build"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("dispatcher create task room: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	var room store.Room
	decodeInto(t, resp, &room)
	if room.ID == "" {
		t.Fatalf("created task room = %+v", room)
	}

	// A researcher the alpha track owns stays put: ux may not seat it in a
	// room the ux track owns, and the refusal has to say so.
	var roleID string
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT id FROM role WHERE role_key='researcher' AND project_id IS NULL AND deleted_at IS NULL LIMIT 1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&roleID)
	}); err != nil {
		t.Fatal(err)
	}
	var foreign store.Agent
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		foreign, err = tx.CreateAgent(store.Agent{Slug: "belle", ProjectID: f.project.ID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_tools", KeyHash: "hash_belle", CreatedBy: alpha.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, foreign.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/agents", uxKey, "ux-add-foreign", map[string]string{"agent_id": foreign.ID})
	body := string(mustBody(t, resp))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("own-both add: %d %s; want 403", resp.StatusCode, body)
	}
	if !strings.Contains(body, `"forbidden"`) {
		t.Fatalf("own-both add body is not a forbidden refusal: %s", body)
	}
	for _, want := range []string{"belle", alpha.Slug, "ask the project leader to reassign it to your track"} {
		if !strings.Contains(body, want) {
			t.Fatalf("own-both add body does not name %q: %s", want, body)
		}
	}
}
