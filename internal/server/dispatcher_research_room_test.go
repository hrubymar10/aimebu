package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// TestDispatcherTrackResearchRoomToolRoutes drives the three tool routes over
// HTTP the way a freshly opened track's dispatcher works: it creates a
// research task room, spawns a researcher into it, adds an existing agent and
// closes the room — all allowed once the room belongs to its creating
// dispatcher — while another track's dispatcher gets the typed room-ownership
// refusal on all three, and a lead-created research room stays unowned.
func TestDispatcherTrackResearchRoomToolRoutes(t *testing.T) {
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
	seedFakePool(t, f, "researcher")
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
	gunn := openTrack(leadKey, "open-ux", "ux")
	gunnKey, err := f.srv.Auth.IssueAgentKey(ctx, gunn.ID)
	if err != nil {
		t.Fatal(err)
	}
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

	// The track's dispatcher creates a research task room and owns it.
	resp = f.toolPost(t, "/api/agent/rooms", gunnKey, "ux-research", map[string]string{"title": "ux research", "purpose": "research"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("dispatcher create research room: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	var room store.Room
	decodeInto(t, resp, &room)
	if room.ID == "" {
		t.Fatalf("created research room = %+v", room)
	}
	var owner string
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, room.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&owner)
	}); err != nil {
		t.Fatal(err)
	}
	if owner != gunn.ID {
		t.Fatalf("research room owner = %q; want the creating dispatcher %q", owner, gunn.ID)
	}

	// A lead-created research room stays unowned (NULL falls to the lead).
	resp = f.toolPost(t, "/api/agent/rooms", leadKey, "lead-research", map[string]string{"title": "lead research", "purpose": "research"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("lead create research room: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	var leadRoom store.Room
	decodeInto(t, resp, &leadRoom)
	resp.Body.Close()
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, leadRoom.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&owner)
	}); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		t.Fatalf("lead-created research room owner = %q; want unowned", owner)
	}

	// The track spawns a researcher into its research room; the stored owner
	// is the dispatcher (the spawn answer card carries no ownership fields).
	resp = f.toolPost(t, "/api/agent/agents", gunnKey, "ux-spawn", map[string]string{"room_id": room.ID, "role_key": "researcher"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("dispatcher spawn into research room: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	var spawned store.AgentCard
	decodeInto(t, resp, &spawned)
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, spawned.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&owner)
	}); err != nil {
		t.Fatal(err)
	}
	if owner != gunn.ID {
		t.Fatalf("spawned researcher owner = %q; want %q", owner, gunn.ID)
	}

	// An existing researcher the track owns joins its own research room.
	var joiner store.Agent
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		joiner, err = tx.CreateAgent(store.Agent{Slug: "uxlex", ProjectID: f.project.ID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_tools", KeyHash: "hash_uxlex", CreatedBy: gunn.ID})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, joiner.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/agents", gunnKey, "ux-add", map[string]string{"agent_id": joiner.ID})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher add own researcher: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()

	rev := func(roomID string) int64 {
		t.Helper()
		stored, err := f.db.RoomByID(ctx, roomID)
		if err != nil {
			t.Fatal(err)
		}
		return stored.LifecycleRev
	}
	// Another track's dispatcher is refused on all three routes with the
	// typed room-ownership refusal while the ux room is still open.
	other := openTrack(leadKey, "open-alpha", "alpha")
	otherKey, err := f.srv.Auth.IssueAgentKey(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	var otherRoom store.Room
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		otherRoom, err = tx.CreateTaskRoomAsTool(other.ID, f.project.ID, "", "alpha research", store.RoomPurposeResearch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/agents", otherKey, "alpha-spawn", map[string]string{"room_id": room.ID, "role_key": "researcher"})
	spawnBody := string(mustBody(t, resp))
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(spawnBody, `"room_not_owned"`) {
		t.Fatalf("other track spawn: %d %s; want 403 room_not_owned", resp.StatusCode, spawnBody)
	}
	if !strings.Contains(spawnBody, "this room is owned by another coordinator; spawn into a room your track owns, or ask the project leader to reassign it to your track") {
		t.Fatalf("other track spawn body does not carry the approved spawn refusal text: %s", spawnBody)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/agents", otherKey, "alpha-add", map[string]string{"agent_id": joiner.ID})
	addBody := string(mustBody(t, resp))
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(addBody, `"room_not_owned"`) {
		t.Fatalf("other track add: %d %s; want 403 room_not_owned", resp.StatusCode, addBody)
	}
	if !strings.Contains(addBody, "this room is owned by another coordinator; add agents in a room your track owns, or ask the project leader to reassign it to your track") {
		t.Fatalf("other track add body does not carry the approved add refusal text: %s", addBody)
	}
	// gunn closing alpha's room hits the same ownership gate.
	resp = f.toolPost(t, "/api/agent/rooms/"+otherRoom.ID+"/close", gunnKey, "cross-close", map[string]any{"lifecycle_rev": rev(otherRoom.ID)})
	closeBody := string(mustBody(t, resp))
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(closeBody, `"room_not_owned"`) {
		t.Fatalf("other track close: %d %s; want 403 room_not_owned", resp.StatusCode, closeBody)
	}
	if !strings.Contains(closeBody, "this room is owned by another coordinator; ask the project leader to close it or reassign it to your track") {
		t.Fatalf("other track close body does not carry the approved close refusal text: %s", closeBody)
	}

	// The track closes its own research room last, so every refusal above
	// ran against an open room.
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", gunnKey, "ux-close", map[string]any{"lifecycle_rev": rev(room.ID)})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("dispatcher close research room: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()
}
