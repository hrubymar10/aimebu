package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// ?notable=1 is what the bell reads: the notable events only, marked, as the newest `limit` of those; the plain history keeps everything.
func TestSystemEventsNotableOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		for _, event := range []store.Event{
			{Kind: "agent_spawn_failed", ProjectID: f.project.ID, RoomID: f.room.ID, PayloadJSON: `{"error":"x"}`},
			{Kind: "turn_process_exit", ProjectID: f.project.ID, RoomID: f.room.ID, PayloadJSON: `{"exit_code":"0"}`},
			{Kind: "turn_process_exit", ProjectID: f.project.ID, RoomID: f.room.ID, PayloadJSON: `{"exit_code":"1"}`},
			{Kind: "room_renamed", ProjectID: f.project.ID, RoomID: f.room.ID, PayloadJSON: `{}`},
		} {
			if _, err := tx.AppendEvent(event); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	read := func(query string) (kinds []string, marked []bool) {
		resp := f.request(http.MethodGet, "/api/system-events"+query, nil, false)
		defer resp.Body.Close()
		var body struct {
			Events []struct {
				Kind    string `json:"kind"`
				Notable bool   `json:"notable"`
			} `json:"events"`
		}
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&body) != nil {
			t.Fatalf("system events %s: %d", query, resp.StatusCode)
		}
		for _, event := range body.Events {
			kinds = append(kinds, event.Kind)
			marked = append(marked, event.Notable)
		}
		return kinds, marked
	}
	kinds, marked := read("?notable=1")
	if len(kinds) != 2 || kinds[0] != "turn_process_exit" || kinds[1] != "agent_spawn_failed" || !marked[0] || !marked[1] {
		t.Fatalf("the notable feed: %v %v", kinds, marked)
	}
	if one, _ := read("?notable=1&limit=1"); len(one) != 1 || one[0] != "turn_process_exit" {
		t.Fatalf("a page is the newest notable events: %v", one)
	}
	if all, _ := read(""); len(all) < 4 {
		t.Fatalf("the plain history has everything: %v", all)
	}
}

func TestSystemEventsAndMessageDebugEndpoints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	otherCookie, otherCSRF := registerSecondUser(t, f, "second")
	resp := f.request(http.MethodGet, "/api/system-events?limit=0", nil, false)
	if resp.StatusCode != 400 {
		t.Fatalf("zero limit: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request(http.MethodGet, "/api/system-events", nil, false)
	var events struct {
		Events []map[string]any `json:"events"`
		Kinds  []string         `json:"kinds"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&events) != nil || events.Events == nil || len(events.Kinds) == 0 {
		t.Fatalf("system events: %d %+v", resp.StatusCode, events)
	}
	resp.Body.Close()
	message, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "debug me `@owner` and @nobody"})
	if err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodGet, "/api/messages/"+message.ID+"/debug", nil, false)
	var debug struct {
		Message    map[string]any `json:"message"`
		Addressed  []string       `json:"addressed_to"`
		Notes      []any          `json:"notes"`
		Events     []any          `json:"events"`
		Addressing struct {
			Mentions []struct {
				Token   string `json:"token"`
				Outcome string `json:"outcome"`
			} `json:"mentions"`
		} `json:"addressing"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&debug) != nil || debug.Message["body"] != "debug me `@owner` and @nobody" || debug.Notes == nil || len(debug.Events) == 0 {
		t.Fatalf("debug: %d %+v", resp.StatusCode, debug)
	}
	outcomes := map[string]string{}
	for _, mention := range debug.Addressing.Mentions {
		outcomes[mention.Token] = mention.Outcome
	}
	if outcomes["owner"] != "ignored" || outcomes["nobody"] != "no_match" {
		t.Fatalf("the trace must say why a backticked mention missed: %+v", debug.Addressing.Mentions)
	}
	resp.Body.Close()
	resp = f.requestAs(t, otherCookie, otherCSRF, http.MethodGet, "/api/messages/"+message.ID+"/debug", nil)
	if resp.StatusCode != 403 && resp.StatusCode != 404 {
		t.Fatalf("a user outside the project must not inspect: %d", resp.StatusCode)
	}
	resp.Body.Close()
	other, err := f.db.UserByLogin(t.Context(), "second")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'viewer')`, f.project.ID, other.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.requestAs(t, otherCookie, otherCSRF, http.MethodGet, "/api/messages/"+message.ID+"/debug", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("viewer inspected delivery debug: %d", resp.StatusCode)
	}
	resp.Body.Close()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE membership SET role='operator' WHERE project_id=? AND user_id=?`, f.project.ID, other.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.requestAs(t, otherCookie, otherCSRF, http.MethodGet, "/api/messages/"+message.ID+"/debug", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("operator could not inspect delivery debug: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request(http.MethodGet, "/api/messages/msg_missing/debug", nil, false)
	if resp.StatusCode != 404 {
		t.Fatalf("missing: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// In a chat between agents of two projects an operator of one project may open the debug view, but it
// must show the turns and receipts of the projects it operates only; the other project's raw turn
// output must not cross over. The instance owner still sees both sides.
func TestMessageDebugInAnAgentChatShowsTheCallerProjectsTurnsOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	own, _ := f.createToolAgentNamed(t, "role_worker_default", "worker")
	_, peer := f.otherProjectAgent(t)
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	var roomID, messageID string
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		room, err := tx.CreateRoom(store.Room{ProjectID: store.AgentDMProjectID, Kind: "dm", DMKey: "agents:debugfilter", Title: "chat", CreatedBy: "test"})
		if err != nil {
			return err
		}
		roomID = room.ID
		for _, agent := range []store.Agent{own, peer} {
			if err := tx.AddMember(room.ID, "agent", agent.ID); err != nil {
				return err
			}
		}
		if err := tx.AddMember(room.ID, "user", owner.ID); err != nil {
			return err
		}
		message, err := tx.InsertMessage(store.Message{RoomID: room.ID, AuthorKind: "user", AuthorID: owner.ID, Body: "debug across projects"})
		if err != nil {
			return err
		}
		messageID = message.ID
		// The message insert already queued a wake note for each agent in the chat; give each one a
		// session, a turn carrying its note, and a receipt whose body names its project.
		for i, agent := range []store.Agent{own, peer} {
			if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, "ses_debug_"+string(rune('a'+i)), agent.ID, "2026-01-01T00:00:00.000Z"); err != nil {
				return err
			}
			turn, err := tx.RecordTurn(store.Turn{AgentID: agent.ID, SessionID: "ses_debug_" + string(rune('a'+i)), Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) SELECT ?,id FROM note WHERE agent_id=? AND message_id=?`, turn.ID, agent.ID, message.ID); err != nil {
				return err
			}
			raw := "OWN PROJECT RAW"
			if i == 1 {
				raw = "OTHER PROJECT RAW"
			}
			if _, err := tx.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at) VALUES (?, ?,0,'d',?,?)`,
				"rcv_debug_"+string(rune('a'+i)), turn.ID, `{"result":"done","candidate_raw":"`+raw+`"}`, "2026-01-01T00:00:00.000Z"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	otherCookie, otherCSRF := registerSecondUser(t, f, "third")
	third, err := f.db.UserByLogin(t.Context(), "third")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'operator')`, f.project.ID, third.ID); err != nil {
			return err
		}
		// A person reads an agent chat's debug view as a member of the chat with agent-chat write permission.
		return tx.AddMember(roomID, "user", third.ID)
	}); err != nil {
		t.Fatal(err)
	}
	read := func(cookie *http.Cookie, csrf string) (int, []struct {
		AgentID string `json:"agent_id"`
		Turns   []any  `json:"turns"`
	}, string) {
		resp := f.requestAs(t, cookie, csrf, http.MethodGet, "/api/messages/"+messageID+"/debug", nil)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var debug struct {
			Notes []struct {
				AgentID string `json:"agent_id"`
				Turns   []any  `json:"turns"`
			} `json:"notes"`
		}
		if resp.StatusCode == 200 {
			if err := json.Unmarshal(body, &debug); err != nil {
				t.Fatalf("debug body: %v", err)
			}
		}
		return resp.StatusCode, debug.Notes, string(body)
	}
	byAgent := func(notes []struct {
		AgentID string `json:"agent_id"`
		Turns   []any  `json:"turns"`
	}, agentID string) int {
		for _, note := range notes {
			if note.AgentID == agentID {
				return len(note.Turns)
			}
		}
		t.Fatalf("no note for %s: %+v", agentID, notes)
		return 0
	}
	// The second user was made an operator of the first project only, so the peer's turns stay hidden.
	status, notes, body := read(otherCookie, otherCSRF)
	if status != 200 {
		t.Fatalf("an operator of a project in the chat must still inspect: %d", status)
	}
	if turns := byAgent(notes, own.ID); turns != 1 {
		t.Fatalf("same-project debug lost its turns: %d", turns)
	}
	if turns := byAgent(notes, peer.ID); turns != 0 {
		t.Fatalf("the other project's turns leaked: %d", turns)
	}
	if strings.Contains(body, "OTHER PROJECT RAW") {
		t.Fatal("the other project's receipt body leaked through the debug endpoint")
	}
	// The instance owner sees both sides.
	status, notes, _ = read(f.cookie, f.csrf)
	if status != 200 || byAgent(notes, own.ID) != 1 || byAgent(notes, peer.ID) != 1 {
		t.Fatalf("the instance owner must see both sides: %d %+v", status, notes)
	}
}
