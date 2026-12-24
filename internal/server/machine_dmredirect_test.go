package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A turn woken in a person's private chat may post into a task room the person's waking message names with a live #room_<id> reference
// (the person is a member); without a reference in the waking message the reply into that room is held with the redirect refusal.
func TestMachineAnswerFromPersonDMFollowsLiveRoomReference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	ctx := context.Background()
	owner, err := f.db.UserByLogin(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	dm, err := f.db.OpenDM(ctx, owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.db.CreateRoom(ctx, store.Room{ProjectID: f.project.ID, Kind: "task", Title: "redirect", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(ctx, task.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(ctx, task.ID, "user", owner.ID); err != nil {
		t.Fatal(err)
	}
	answer := func(turn store.Turn, candidate string) protocol.Frame {
		t.Helper()
		conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
		defer conn.Close(websocket.StatusNormalClosure, "")
		sum := sha256.Sum256([]byte(candidate))
		raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Answer, AgentID: agent.ID,
			Generation: 0, TurnID: turn.ID, AnswerRev: 0, Digest: hex.EncodeToString(sum[:]), Candidate: candidate})
		ioCtx, cancel := context.WithTimeout(ctx, waitGuard)
		defer cancel()
		if err := conn.Write(ioCtx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
		_, raw, err = readWithin(t, conn, "answer receipt")
		if err != nil {
			t.Fatal(err)
		}
		var response protocol.Frame
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	wake := func(body string) store.Turn {
		t.Helper()
		// One active turn per agent (turn_one_active_per_agent): the fixture's task-room turn is never answered, so it is settled before each DM turn.
		if err := f.db.Tx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=? AND exec IN ('pending','running')`, agent.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		waking, err := f.db.InsertMessage(ctx, store.Message{RoomID: dm.ID, AuthorKind: "user", AuthorID: owner.ID, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		note, err := f.db.NoteForAgentMessage(ctx, agent.ID, waking.ID)
		if err != nil {
			t.Fatal(err)
		}
		turn, err := f.db.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: "ses_t6", Generation: 0, RoomID: dm.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.Tx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return turn
	}
	referencing := wake("report in #" + task.ID + " please")
	candidate := `{"messages":[{"room":"` + task.ID + `","body":"reporting as asked"}]}`
	if response := answer(referencing, candidate); response.Type != protocol.Receipt || response.Result != "committed" {
		t.Fatalf("receipt with a live reference=%+v", response)
	}
	resp := f.request(http.MethodGet, "/api/rooms/"+task.ID+"/messages", nil, false)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("messages status=%d", resp.StatusCode)
	}
	var messages []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&messages); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		if message["body"] == "reporting as asked" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the referenced room never received the reply: %+v", messages)
	}
	plain := wake("no pointer in here")
	if response := answer(plain, candidate); response.Type != protocol.Receipt || response.Result != "held" {
		t.Fatalf("receipt without a reference=%+v", response)
	}
}
