package store

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/goccy/go-json"
)

func TestRecentSystemEventsFiltersKindsAndAccess(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		for _, kind := range []string{"provider_limit_detected", "reaction_changed", "room_member_joined", "note_queued"} {
			if _, err := tx.AppendEvent(Event{Kind: kind, ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: f.agent.ID, PayloadJSON: "{}"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	events, err := s.RecentSystemEvents(ctx, owner, 50)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, event := range events {
		kinds = append(kinds, event.Kind)
	}
	if len(events) < 2 || events[0].Kind != "room_member_joined" || events[1].Kind != "provider_limit_detected" {
		t.Fatalf("newest first and operational kinds only: %v", kinds)
	}
	for _, kind := range kinds {
		if kind == "reaction_changed" || kind == "note_queued" {
			t.Fatalf("chatty kind leaked: %v", kinds)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_outsider','outsider','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if outsider, err := s.RecentSystemEvents(ctx, "usr_outsider", 50); err != nil || len(outsider) != 0 {
		t.Fatalf("a user outside the project must see nothing: %+v %v", outsider, err)
	}
	if limited, err := s.RecentSystemEvents(ctx, owner, 1); err != nil || len(limited) != 1 {
		t.Fatalf("limit: %+v %v", limited, err)
	}
	if _, err := s.RecentSystemEvents(ctx, owner, 0); err == nil {
		t.Fatal("accepted a zero limit")
	}
}

// The loop guard is an event a person wants to see in the feed (the panel then decides how much of it to show).
func TestLoopGuardIsASystemEventKind(t *testing.T) {
	t.Parallel()
	if !IsSystemEventKind("loop_guard") {
		t.Fatal("loop_guard is not in the system events feed")
	}
}

func TestCompactionLoopKindsAreSystemEvents(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"agent_compaction_loop", "agent_compaction_loop_reset"} {
		if !IsSystemEventKind(kind) {
			t.Fatalf("%s is not in the system events feed", kind)
		}
	}
	if !IsNotableSystemEvent("agent_compaction_loop", "{}") {
		t.Fatal("agent_compaction_loop should be notable")
	}
	if IsNotableSystemEvent("agent_compaction_loop_reset", "{}") {
		t.Fatal("agent_compaction_loop_reset is routine and must not ring the bell")
	}
}

func TestMessageDebugShowsAddressingNotesTurnsAndReceipts(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at) VALUES ('rcv_debug',?,0,'d','{"result":"held","held_reason":"invalid"}',?)`, f.turn.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	debug, err := s.MessageDebug(ctx, f.message.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	if debug.Message["id"] != f.message.ID || debug.Message["room_id"] != f.room.ID {
		t.Fatalf("message row: %+v", debug.Message)
	}
	if len(debug.Notes) != 1 || debug.Notes[0].AgentID != f.agent.ID || debug.Notes[0].AgentName != "worker" ||
		debug.Notes[0].WakeReason != "human_message" || len(debug.Notes[0].Turns) != 1 || debug.Notes[0].Turns[0].ID != f.turn.ID {
		t.Fatalf("notes: %+v", debug.Notes)
	}
	if receipts := debug.Notes[0].Turns[0].Receipts; len(receipts) != 1 || string(receipts[0]) == "" {
		t.Fatalf("receipts: %+v", receipts)
	}
	if _, err := s.MessageDebug(ctx, "msg_missing", owner); err == nil {
		t.Fatal("missing message must error")
	}
}

func TestProjectlessEventsAreOwnerOnlyInHistoryAndStream(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		for _, kind := range []string{"user_created", "machine_created", "agent_revoked", "auth_session_revoked"} {
			if _, err := tx.AppendEvent(Event{Kind: kind, AgentID: f.agent.ID, PayloadJSON: "{}"}); err != nil {
				return err
			}
		}
		_, err := tx.AppendEvent(Event{Kind: "room_member_joined", ProjectID: f.project.ID, RoomID: f.room.ID, PayloadJSON: "{}"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var owner, other string
	for _, id := range []string{"usr_test", "usr_recovery"} {
		isOwner, err := s.IsGlobalOwner(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if isOwner {
			owner = id
		} else {
			other = id
		}
	}
	if owner == "" || other == "" {
		t.Fatalf("fixture needs one owner and one other member: owner=%q other=%q", owner, other)
	}
	count := func(events []Event, kind string) int {
		n := 0
		for _, event := range events {
			if event.Kind == kind {
				n++
			}
		}
		return n
	}
	for _, who := range []struct {
		user    string
		allowed bool
	}{{owner, true}, {other, false}} {
		history, err := s.RecentSystemEvents(ctx, who.user, 100)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := s.EventsAfter(ctx, who.user, 0, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		batch, err := s.EventsBatchAfter(ctx, who.user, 0, 1<<40, 5000)
		if err != nil {
			t.Fatal(err)
		}
		for name, events := range map[string][]Event{"history": history, "stream": stream, "batch": batch} {
			for _, kind := range []string{"user_created", "machine_created", "agent_revoked"} {
				if got := count(events, kind); who.allowed && got != 1 || !who.allowed && got != 0 {
					t.Errorf("%s: %s sees %d %s events, allowed=%t", name, who.user, got, kind, who.allowed)
				}
			}
			if count(events, "auth_session_revoked") != 0 {
				t.Errorf("%s: session bookkeeping must never be streamed or listed", name)
			}
			if member := who.user == "usr_recovery"; member && count(events, "room_member_joined") < 1 {
				t.Errorf("%s: the project member must still see the project event", name)
			}
		}
	}
}

func TestMessageDebugCapsBodyOnARuneBoundaryAndScopesEvents(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	body := strings.Repeat("界", debugTextMax) // 3 bytes each, far over the cap
	if _, err := s.db.Exec(`UPDATE message SET body=? WHERE id=?`, body, f.message.ID); err != nil {
		t.Fatal(err)
	}
	debug, err := s.MessageDebug(ctx, f.message.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	capped, _ := debug.Message["body"].(string)
	if len(capped) > debugTextMax+len("… (truncated)") || !utf8.ValidString(capped) || !strings.HasSuffix(capped, "… (truncated)") {
		t.Fatalf("body must be capped on a rune boundary: %d bytes valid=%t", len(capped), utf8.ValidString(capped))
	}
	elsewhere, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "elsewhere", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO event(id,seq,kind,project_id,room_id,payload_json,created_at) VALUES ('evt_other',(SELECT MAX(seq)+1 FROM event),'message_created',?,?,?,?)`, f.project.ID, elsewhere.ID, `{"message_id":"`+f.message.ID+`"}`, timestamp()); err != nil {
		t.Fatal(err)
	}
	debug, err = s.MessageDebug(ctx, f.message.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range debug.Events {
		if event.ID == "evt_other" {
			t.Fatal("an event from another room must not be attributed to this message")
		}
	}
}

func TestNameEventsResolvesAgentsAndUsers(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	events := []Event{
		{Kind: "provider_limit_detected", AgentID: f.agent.ID, PayloadJSON: "{}"},
		{Kind: "user_invite_redeemed", PayloadJSON: `{"user_id":"` + owner + `","by":"usr_unknown"}`},
		{Kind: "room_member_joined", AgentID: "agt_unknown", PayloadJSON: "not json but has _id\""},
		{Kind: "agent_control_requested", AgentID: f.agent.ID, PayloadJSON: `{"desired":"stopped","actor_kind":"user","actor_id":"` + owner + `"}`},
		{Kind: "agent_control_requested", AgentID: f.agent.ID, PayloadJSON: `{"desired":"active","actor":"` + owner + `"}`}, // what a recovery decision writes
	}
	if err := s.NameEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	agentName := events[0].Names[f.agent.ID]
	if agentName == "" || !strings.Contains(agentName, "@") {
		t.Fatalf("an agent is named slug@project: %q", agentName)
	}
	if events[1].Names[owner] != "owner" {
		t.Fatalf("a user is named by login: %+v", events[1].Names)
	}
	if _, ok := events[1].Names["usr_unknown"]; ok {
		t.Fatalf("an unknown id gets no name: %+v", events[1].Names)
	}
	if events[3].Names[owner] != "owner" {
		t.Fatalf("who started, stopped or paused an agent is named: %+v", events[3].Names)
	}
	if events[4].Names[owner] != "owner" {
		t.Fatalf("so is the actor of a recovery decision: %+v", events[4].Names)
	}
	if len(events[2].Names) != 0 {
		t.Fatalf("unknown agent and bad payload: %+v", events[2].Names)
	}
}

func TestRestrictedRoomEventsStayWithRoomMembers(t *testing.T) {
	t.Parallel()
	s, project, _, _, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_event_viewer','event_viewer','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_event_viewer','viewer')`, project.ID); err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "restricted", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET restricted=1 WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "room_renamed", ProjectID: project.ID, RoomID: room.ID, PayloadJSON: `{"title":"secret"}`})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	events, err := s.EventsAfter(ctx, "usr_event_viewer", 0, 1<<60)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.RoomID == room.ID {
			t.Fatalf("restricted room event leaked: %+v", event)
		}
	}
}

// A message in a chat between agents of two projects carries a wake note (and
// through its turns, receipts) for each project's agent. The debug view must
// give a caller the turns and receipts of the projects it operates only; the
// other agents' notes still say that they were woken, and why.
func TestMessageDebugFiltersForeignTurnsAndReceipts(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	// A second project with its own worker. A cross-project wake pair only exists in a chat between
	// agents, so the two notes live on one message in an agent DM room.
	if _, err := s.db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_other','other','/tmp/other',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_other','prj_other','mch_test','/tmp/other/checkout')`); err != nil {
		t.Fatal(err)
	}
	peer, err := s.CreateAgent(ctx, Agent{Slug: "peer", ProjectID: "prj_other", RoleID: "role_test", Tool: "codex",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test",
		CheckoutID: "chk_other", KeyHash: "hash2", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	chat, err := s.CreateRoom(ctx, Room{ProjectID: AgentDMProjectID, Kind: "dm", DMKey: "agents:debugpeer:worker", Title: "chat", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	message, err := s.InsertMessage(ctx, Message{RoomID: chat.ID, AuthorKind: "user", AuthorID: owner, Body: "debug across projects"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_other',?,0,'fresh_with_history','now')`, peer.ID); err != nil {
		t.Fatal(err)
	}
	ownNote, err := s.InsertNote(ctx, Note{AgentID: f.agent.ID, MessageID: message.ID, RoomID: chat.ID, WakeReason: "human_message"})
	if err != nil {
		t.Fatal(err)
	}
	ownTurn, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: chat.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, ownTurn.ID, ownNote.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at) VALUES ('rcv_own',?,0,'d','{"result":"held","candidate_raw":"OWN PROJECT RAW"}',?)`, ownTurn.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	peerNote, err := s.InsertNote(ctx, Note{AgentID: peer.ID, MessageID: message.ID, RoomID: chat.ID, WakeReason: "human_message"})
	if err != nil {
		t.Fatal(err)
	}
	peerTurn, err := s.RecordTurn(ctx, Turn{AgentID: peer.ID, SessionID: "ses_other", Generation: 0, RoomID: chat.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, peerTurn.ID, peerNote.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at) VALUES ('rcv_other',?,0,'d','{"result":"done","candidate_raw":"OTHER PROJECT RAW"}',?)`, peerTurn.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	// An operator of the first project only.
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_operator','operator','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_operator','operator')`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	byAgent := func(debug MessageDebug, agentID string) MessageDebugNote {
		for _, note := range debug.Notes {
			if note.AgentID == agentID {
				return note
			}
		}
		t.Fatalf("no note for %s: %+v", agentID, debug.Notes)
		return MessageDebugNote{}
	}
	debug, err := s.MessageDebug(ctx, message.ID, "usr_operator")
	if err != nil {
		t.Fatal(err)
	}
	if own := byAgent(debug, f.agent.ID); len(own.Turns) != 1 || len(own.Turns[0].Receipts) != 1 {
		t.Fatalf("same-project turns must survive: %+v", own)
	}
	if foreign := byAgent(debug, peer.ID); len(foreign.Turns) != 0 {
		t.Fatalf("the other project's turns leaked: %+v", foreign)
	}
	encoded, _ := json.Marshal(debug)
	if strings.Contains(string(encoded), "OTHER PROJECT RAW") {
		t.Fatal("the other project's receipt body leaked through the debug view")
	}
	// The instance owner still sees both sides, and a project-less user neither.
	for _, tc := range []struct {
		user, who    string
		turns        int
		foreignTurns int
	}{
		{owner, "the instance owner", 1, 1},
		{"usr_nobody", "a project-less user", 0, 0},
	} {
		debug, err := s.MessageDebug(ctx, message.ID, tc.user)
		if err != nil {
			t.Fatal(err)
		}
		if own := byAgent(debug, f.agent.ID); len(own.Turns) != tc.turns {
			t.Fatalf("%s sees the same-project turns=%d, want %d: %+v", tc.who, len(own.Turns), tc.turns, own)
		}
		if foreign := byAgent(debug, peer.ID); len(foreign.Turns) != tc.foreignTurns {
			t.Fatalf("%s sees the other project's turns=%d, want %d", tc.who, len(foreign.Turns), tc.foreignTurns)
		}
	}
}
