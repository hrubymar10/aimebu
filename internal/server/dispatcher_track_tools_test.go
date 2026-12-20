package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestAgentCreateRoomRefusesRoutingTitles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.reassignAgent(t, "role_leader_default", "createroomlead")
	for i, title := range []string{"routing", "routing-alpha", " Routing-Beta "} {
		resp := f.toolPost(t, "/api/agent/rooms", leadKey, "routing-title-refusal-"+string(rune('a'+i)), map[string]any{"title": title})
		body := string(mustBody(t, resp))
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `"invalid_request"`) {
			t.Fatalf("create_room title %q = %d %s; want 400 invalid_request", title, resp.StatusCode, body)
		}
	}
	resp := f.toolPost(t, "/api/agent/rooms", leadKey, "ordinary-title-allowed", map[string]any{"title": "ordinary task"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("ordinary create_room = %d %s; want 201", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()
}

// TestOpenDispatcherTrackToolLifecycleAndReplay drives open_dispatcher_track
// through the HTTP route: it creates the dispatcher and its routing room in one
// transaction, returns the card with routing_room_id and track, replays the
// same request key after the room exists, and refuses non-leads, duplicates
// (open or closing), omitted tracks when routing is taken, and bad track names.
func TestOpenDispatcherTrackToolLifecycleAndReplay(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := t.Context()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "openlead")
	_, dispKey := f.createToolAgentNamed(t, "role_dispatcher_default", "notlead")
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply flow: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()
	seedFakePool(t, f, "dispatcher")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: leadKey})
	open := func(key, track string) (string, bool) {
		args := map[string]any{"request_key": key, "reason": "a second dispatcher track"}
		if track != "" {
			args["track"] = track
		}
		return mcpToolCall(t, f, leadKey, "open_dispatcher_track", args)
	}
	text, failed := open("open-beta", "Beta")
	if failed {
		t.Fatalf("open_dispatcher_track failed: %s", text)
	}
	var card store.AgentCard
	if err := json.Unmarshal([]byte(text), &card); err != nil {
		t.Fatalf("open answer %s: %v", text, err)
	}
	if card.ID == "" || card.RoutingRoomID == "" || card.Track != "routing-beta" || card.RoomID != card.RoutingRoomID || card.RoleKey != "dispatcher" {
		t.Fatalf("open answer card = %+v", card)
	}
	room, err := f.db.RoomByID(ctx, card.RoutingRoomID)
	if err != nil {
		t.Fatal(err)
	}
	if room.Title != "routing-beta" || room.TeamFlowRoomKey != "routing-beta" || room.Purpose != store.RoomPurposeGeneral || !room.Restricted || room.AssignerAgentID != card.ID {
		t.Fatalf("opened routing room = %+v; want owned routing-beta", room)
	}
	// Replay after the room exists: same card, no second room or agent.
	text2, failed := open("open-beta", "Beta")
	if failed {
		t.Fatalf("open replay failed: %s", text2)
	}
	var replay store.AgentCard
	if err := json.Unmarshal([]byte(text2), &replay); err != nil {
		t.Fatal(err)
	}
	if replay.ID != card.ID || replay.RoutingRoomID != card.RoutingRoomID || replay.Track != card.Track {
		t.Fatalf("replay card = %+v; want %+v", replay, card)
	}
	readCount := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := f.db.Tx(ctx, func(tx *store.Tx) error {
			rows, err := tx.QueryContextRows(query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			if !rows.Next() {
				return rows.Err()
			}
			return rows.Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	roomCount := readCount(`SELECT COUNT(*) FROM room WHERE project_id=? AND team_flow_room_key='routing-beta'`, f.project.ID)
	agentCount := readCount(`SELECT COUNT(*) FROM agent WHERE project_id=? AND slug=? AND revoked_at IS NULL`, f.project.ID, card.Slug)
	if roomCount != 1 || agentCount != 1 {
		t.Fatalf("replay left rooms=%d agents=%d; want 1/1", roomCount, agentCount)
	}
	// A dispatcher is not a lead: 403.
	if body, failed := mcpToolCall(t, f, dispKey, "open_dispatcher_track", map[string]any{"track": "gamma", "request_key": "not-lead"}); !failed || !strings.Contains(body, "forbidden") {
		t.Fatalf("non-lead open = failed=%v %s; want forbidden", failed, body)
	}
	// Duplicate open, then duplicate while the room is closing: both 409 routing_room_exists.
	for _, key := range []string{"dup-open", "dup-closing"} {
		if key == "dup-closing" {
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, card.RoutingRoomID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if body, failed := open(key, "routing-beta"); !failed || !strings.Contains(body, "routing_room_exists") {
			t.Fatalf("%s = failed=%v %s; want routing_room_exists", key, failed, body)
		}
	}
	// Omitted track while routing exists: 400 track_required.
	if body, failed := open("omitted-taken", ""); !failed || !strings.Contains(body, "track_required") {
		t.Fatalf("omitted track when routing exists = failed=%v %s; want track_required", failed, body)
	}
	// Invalid track name: 400 invalid_request.
	if body, failed := open("bad-track", "routing-"); !failed || !strings.Contains(body, "invalid_request") {
		t.Fatalf("bad track = failed=%v %s; want invalid_request", failed, body)
	}
}

func TestOpenDispatcherTrackRefusesProjectWithoutDispatcherFlow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "noflowlead")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: leadKey})
	resp := f.toolPost(t, "/api/agent/dispatcher-tracks", leadKey, "no-flow-open", map[string]any{"track": "beta"})
	body := string(mustBody(t, resp))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"team_flow_rule"`) {
		t.Fatalf("open without dispatcher flow = %d %s; want 409 team_flow_rule", resp.StatusCode, body)
	}
}
