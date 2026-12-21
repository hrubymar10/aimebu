package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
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

// TestOpenDispatcherTrackReplayAfterLauncherDisabled: a keyed retry of
// open_dispatcher_track returns the stored dispatcher card even after the
// launcher it used was disabled; only a fresh request is refused. The open
// names the pool entry's model beside the launcher: a launcher pins its
// model to the request, so a launcher without one is refused before the
// pool is consulted.
func TestOpenDispatcherTrackReplayAfterLauncherDisabled(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "replayopenlead")
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply flow: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()
	seedFakePool(t, f, "dispatcher")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: leadKey})
	args := map[string]any{"request_key": "open-disabled-replay", "track": "replay-beta", "launcher_id": "lnch_fake", "model": "test", "reason": "a dispatcher track"}
	text, failed := mcpToolCall(t, f, leadKey, "open_dispatcher_track", args)
	if failed {
		t.Fatalf("open_dispatcher_track failed: %s", text)
	}
	var card store.AgentCard
	if err := json.Unmarshal([]byte(text), &card); err != nil || card.ID == "" || card.RoutingRoomID == "" {
		t.Fatalf("open answer %s: %v", text, err)
	}
	if _, err := f.exec(`UPDATE machine_launcher SET enabled=0 WHERE id='lnch_fake'`); err != nil {
		t.Fatal(err)
	}
	replayText, failed := mcpToolCall(t, f, leadKey, "open_dispatcher_track", args)
	if failed {
		t.Fatalf("replay after launcher disabled failed: %s", replayText)
	}
	var replay store.AgentCard
	if err := json.Unmarshal([]byte(replayText), &replay); err != nil || replay.ID != card.ID || replay.RoutingRoomID != card.RoutingRoomID || replay.Track != card.Track {
		t.Fatalf("replay after launcher disabled = %s; want card %+v", replayText, card)
	}
	fresh := map[string]any{"request_key": "open-disabled-fresh", "track": "replay-fresh", "launcher_id": "lnch_fake", "reason": "another dispatcher track"}
	if body, failed := mcpToolCall(t, f, leadKey, "open_dispatcher_track", fresh); !failed || !strings.Contains(body, "launcher_unavailable") {
		t.Fatalf("fresh open after launcher disabled = failed=%v %s; want launcher_unavailable", failed, body)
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

func createManualTracker(t *testing.T, f *fixture, slug, key string) (store.Agent, string, store.Room) {
	t.Helper()
	agent, agentKey := f.createToolAgentNamed(t, "role_dispatcher_default", slug)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, agent.ID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var room store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		room, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: key, Purpose: store.RoomPurposeGeneral, TeamFlowRoomKey: key, AssignerAgentID: agent.ID, CreatedBy: agent.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return agent, agentKey, room
}

func installControlStub(t *testing.T, f *fixture) *machineConn {
	t.Helper()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	return machine
}

func TestCloseDispatcherTrackToolLifecycleControlAndReplay(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := t.Context()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "closetracklead")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, lead.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	dispA, dispAKey, routeA := createManualTracker(t, f, "closetracka", "routing-a")
	dispB, _, routeB := createManualTracker(t, f, "closetrackb", "routing-b")
	stoppedLead, stoppedLeadKey := f.createToolAgentNamed(t, "role_leader_default", "stoppedcloselead")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, stoppedLead.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := installControlStub(t, f)
	// Non-leads (dispatcher, worker, stopped lead) are refused 403.
	_, workerKey := f.createToolAgentNamed(t, "role_worker_default", "closetrackworker")
	for _, caller := range []struct{ key, keyName string }{{dispAKey, "dispatcher"}, {workerKey, "worker"}} {
		body, failed := mcpToolCall(t, f, caller.key, "close_dispatcher_track", map[string]any{"track": "routing-a", "target": "routing-b", "request_key": "not-lead-" + caller.keyName})
		if !failed || !strings.Contains(body, "HTTP 403") || !strings.Contains(body, "forbidden") {
			t.Fatalf("%s close = failed=%v %s; want 403 forbidden", caller.keyName, failed, body)
		}
		resp := f.toolPost(t, "/api/agent/dispatcher-tracks", caller.key, "not-lead-open-"+caller.keyName, map[string]any{"track": "gamma"})
		raw := string(mustBody(t, resp))
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(raw, "forbidden") {
			t.Fatalf("%s open = %d %s; want 403 forbidden", caller.keyName, resp.StatusCode, raw)
		}
	}
	resp := f.toolPost(t, "/api/agent/dispatcher-tracks/close", stoppedLeadKey, "not-lead-stopped-lead", map[string]any{"track": "routing-a", "target": "routing-b"})
	raw := string(mustBody(t, resp))
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(raw, "forbidden") {
		t.Fatalf("stopped lead close = %d %s; want 403 forbidden", resp.StatusCode, raw)
	}
	// Open run_command jobs refuse the close until cancel_commands is set.
	seedOpenCommands(t, f, dispA.ID)
	body, failed := mcpToolCall(t, f, leadKey, "close_dispatcher_track", map[string]any{"track": "routing-a", "target": "routing-b", "request_key": "close-guarded"})
	if !failed || !strings.Contains(body, "agent_has_running_commands") || !strings.Contains(body, "j_running") {
		t.Fatalf("guarded close = failed=%v %s; want agent_has_running_commands", failed, body)
	}
	if desired := agentDesired(t, f, dispA.ID); desired != "active" {
		t.Fatalf("refused close changed dispatcher desired=%s", desired)
	}
	if room, err := f.db.RoomByID(ctx, routeA.ID); err != nil || room.Lifecycle != "open" {
		t.Fatalf("refused close changed room lifecycle=%q err=%v", room.Lifecycle, err)
	}
	if len(machine.sendQueue) != 0 {
		t.Fatalf("refused close sent %d control frames", len(machine.sendQueue))
	}
	args := map[string]any{"track": "routing-a", "target": "routing-b", "cancel_commands": true, "request_key": "close-track-1"}
	text, failed := mcpToolCall(t, f, leadKey, "close_dispatcher_track", args)
	if failed {
		t.Fatalf("close_dispatcher_track failed: %s", text)
	}
	var answer store.DispatcherTrackClose
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		t.Fatalf("close answer %s: %v", text, err)
	}
	if answer.DispatcherID != dispA.ID || answer.RoutingRoomID != routeA.ID || answer.TargetDispatcherID != dispB.ID || answer.TargetRoutingRoomID != routeB.ID {
		t.Fatalf("close answer = %+v", answer)
	}
	if answer.MovedRoomIDs == nil || answer.MovedAgentIDs == nil || answer.MovedItemIDs == nil || answer.MovedRoundIDs == nil || answer.SupersededRoundIDs == nil {
		t.Fatalf("close answer has nil lists: %+v", answer)
	}
	if desired := agentDesired(t, f, dispA.ID); desired != "stopped" {
		t.Fatalf("dispatcher desired = %s; want stopped", desired)
	}
	if room, err := f.db.RoomByID(ctx, routeA.ID); err != nil || room.Lifecycle != "closed" {
		t.Fatalf("closed routing room = %+v err=%v", room, err)
	}
	if room, err := f.db.RoomByID(ctx, routeB.ID); err != nil || room.Lifecycle != "open" {
		t.Fatalf("target routing room = %+v err=%v; want open", room, err)
	}
	if state := jobState(t, f, "j_queued"); state != "cancelled" {
		t.Fatalf("closed track queued job state = %s", state)
	}
	if len(machine.sendQueue) != 1 {
		t.Fatalf("close sent %d controls; want 1 stop control", len(machine.sendQueue))
	}
	control := <-machine.sendQueue
	if control.Type != protocol.Control || control.AgentID != dispA.ID || control.DesiredState != "stopped" {
		t.Fatalf("close control frame = %+v; want stop of %s", control, dispA.ID)
	}
	// Replay with the same key returns the same answer and sends no control.
	replayText, failed := mcpToolCall(t, f, leadKey, "close_dispatcher_track", args)
	if failed {
		t.Fatalf("close replay failed: %s", replayText)
	}
	var replay store.DispatcherTrackClose
	if err := json.Unmarshal([]byte(replayText), &replay); err != nil {
		t.Fatal(err)
	}
	if replay.DispatcherID != answer.DispatcherID || replay.RoutingRoomID != answer.RoutingRoomID || replay.TargetDispatcherID != answer.TargetDispatcherID {
		t.Fatalf("replay answer = %+v; want %+v", replay, answer)
	}
	if len(machine.sendQueue) != 0 {
		t.Fatalf("close replay sent %d controls; want 0", len(machine.sendQueue))
	}
}

func TestCloseRoomRoutingPathSendsStopControlOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		person bool
	}{
		{name: "agent_close_room"},
		{name: "person_close_room", person: true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.seed()
			ctx := t.Context()
			_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "closeroomlead"+tc.name)
			dispA, _, routeA := createManualTracker(t, f, "closerooma"+tc.name, "routing-a")
			_, _, routeB := createManualTracker(t, f, "closeroomb"+tc.name, "routing-b")
			_ = routeB
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE role_id=(SELECT id FROM role WHERE role_key='leader' AND deleted_at IS NULL) AND project_id=?`, f.project.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			machine := installControlStub(t, f)
			room, err := f.db.RoomByID(ctx, routeA.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.person {
				resp := f.request(http.MethodPost, "/api/rooms/"+routeA.ID+"/close", map[string]any{"lifecycle_rev": room.LifecycleRev}, true)
				body := string(mustBody(t, resp))
				if resp.StatusCode != http.StatusAccepted {
					t.Fatalf("person close routing room = %d %s; want 202", resp.StatusCode, body)
				}
			} else {
				args := map[string]any{"room_id": routeA.ID, "lifecycle_rev": room.LifecycleRev, "request_key": "close-routing-room"}
				if text, failed := mcpToolCall(t, f, leadKey, "close_room", args); failed {
					t.Fatalf("close_room routing failed: %s", text)
				}
				if len(machine.sendQueue) != 1 {
					t.Fatalf("close_room sent %d controls; want 1 stop control", len(machine.sendQueue))
				}
				control := <-machine.sendQueue
				if control.Type != protocol.Control || control.AgentID != dispA.ID || control.DesiredState != "stopped" {
					t.Fatalf("close_room control = %+v; want stop of %s", control, dispA.ID)
				}
				if text, failed := mcpToolCall(t, f, leadKey, "close_room", args); failed {
					t.Fatalf("close_room replay failed: %s", text)
				}
				if len(machine.sendQueue) != 0 {
					t.Fatalf("close_room replay sent %d controls; want 0", len(machine.sendQueue))
				}
			}
			if tc.person {
				if len(machine.sendQueue) != 1 {
					t.Fatalf("person close sent %d controls; want 1 stop control", len(machine.sendQueue))
				}
				control := <-machine.sendQueue
				if control.Type != protocol.Control || control.AgentID != dispA.ID || control.DesiredState != "stopped" {
					t.Fatalf("person close control = %+v; want stop of %s", control, dispA.ID)
				}
			}
			if desired := agentDesired(t, f, dispA.ID); desired != "stopped" {
				t.Fatalf("dispatcher desired = %s; want stopped", desired)
			}
			if closed, err := f.db.RoomByID(ctx, routeA.ID); err != nil || closed.Lifecycle != "closed" {
				t.Fatalf("routing room = %+v err=%v; want closed", closed, err)
			}
		})
	}
}

// TestOpenDispatcherTrackPinSkipsTheCursorEntry: a pinned open_dispatcher_track
// is the pool entry the pin names even when the in-turn cursor sits on another
// entry, and it owes no reason: resolveSpawnChoice fills the pinned choice and
// carries it onto the spawn (pinFilled), so spawnAgentRequest does not re-walk
// the pool unpinned and treat the pinned spawn as an explicit deviation
// (400 reason_required).
func TestOpenDispatcherTrackPinSkipsTheCursorEntry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "pinopenlead")
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply flow: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()
	seedFakePool(t, f, "dispatcher")
	if _, err := f.exec(`UPDATE project_role_spawn_default SET items_json=?,pick_mode='in_turn'
		WHERE project_id=? AND role_id=(SELECT id FROM role WHERE role_key='dispatcher')`,
		`[{"launcher_id":"lnch_fake","model":"test"},{"launcher_id":"lnch_fake","model":"model-b"}]`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO role_spawn_cursor(project_id,role_id,next_position) VALUES(?,(SELECT id FROM role WHERE role_key='dispatcher'),1)
		ON CONFLICT(project_id,role_id) DO UPDATE SET next_position=1`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	connectFakeSupervisor(t, f, map[string]string{lead.ID: leadKey})
	text, failed := mcpToolCall(t, f, leadKey, "open_dispatcher_track",
		map[string]any{"request_key": "pin-skip-cursor", "track": "pin-skip", "model": "test"})
	if failed {
		t.Fatalf("a pinned open_dispatcher_track must not need a reason: %s", text)
	}
	var card store.AgentCard
	if err := json.Unmarshal([]byte(text), &card); err != nil {
		t.Fatal(err)
	}
	if card.ID == "" || card.RoutingRoomID == "" || !card.DefaultUsed || card.Tool != "fake" || card.Model != "test" ||
		card.DefaultSelection == nil || card.DefaultSelection.Model != "test" {
		t.Fatalf("pinned open must be the pool entry the pin names: %+v %s", card, text)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "dispatcher")
	if err != nil || defaults.NextPosition != 1 {
		t.Fatalf("cursor must stay on the unpinned entry: %+v %v", defaults, err)
	}
}
