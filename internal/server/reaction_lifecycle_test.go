package server

import (
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestClosedRoomRefusesReactionWrites(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_reviewer_default")
	closedMessage, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID,
		AuthorKind: "system", AuthorID: "system", Body: "closed room target"})
	if err != nil {
		t.Fatal(err)
	}
	openRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID,
		Kind: "task", Title: "Open task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), openRoom.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE agent SET home_room_id=? WHERE id=?`, openRoom.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	openMessage, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: openRoom.ID,
		AuthorKind: "system", AuthorID: "system", Body: "open room target"})
	if err != nil {
		t.Fatal(err)
	}
	userReact := func(method, messageID, emoji string) *http.Response {
		t.Helper()
		return f.request(method, "/api/messages/"+messageID+"/reactions/"+url.PathEscape(emoji), nil, true)
	}
	agentReact := func(method, messageID, emoji string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, f.http.URL+"/api/agent/messages/"+messageID+"/reactions/"+url.PathEscape(emoji), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	expectNoContent := func(label string, resp *http.Response) {
		t.Helper()
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			var body map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&body)
			t.Fatalf("%s status=%d body=%v, want 204", label, resp.StatusCode, body)
		}
	}
	expectClosed := func(label string, resp *http.Response) {
		t.Helper()
		defer resp.Body.Close()
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Errorf("%s: decode refusal: %v", label, err)
			return
		}
		if resp.StatusCode != http.StatusConflict || body["error"] != "room_closed" || body["message"] != "room is closed; no acknowledgement is needed" {
			t.Errorf("%s status=%d body=%v, want 409 room_closed \"room is closed; no acknowledgement is needed\"", label, resp.StatusCode, body)
		}
	}
	reactions := func(messageID string) []map[string]string {
		t.Helper()
		items, err := f.db.ReactionsForMessage(t.Context(), messageID)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	usage := func() []string {
		t.Helper()
		resp := f.request(http.MethodGet, "/api/me/emoji-usage", nil, false)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("usage status=%d", resp.StatusCode)
		}
		var out struct {
			Emoji []string `json:"emoji"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Emoji
	}
	expectNoContent("user seed reaction", userReact(http.MethodPut, closedMessage.ID, "👍"))
	expectNoContent("agent seed reaction", agentReact(http.MethodPut, closedMessage.ID, "👍"))
	if got := usage(); !reflect.DeepEqual(got, []string{"👍"}) {
		t.Fatalf("usage after seed=%v, want [👍]", got)
	}
	closeResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/close", map[string]any{"lifecycle_rev": f.room.LifecycleRev}, true)
	closeResp.Body.Close()
	if closeResp.StatusCode != http.StatusAccepted {
		t.Fatalf("close room status=%d", closeResp.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance room closures: failures=%v err=%v", failures, err)
	}
	if room, err := f.db.RoomByID(t.Context(), f.room.ID); err != nil || room.Lifecycle != "closed" {
		t.Fatalf("room lifecycle=%q err=%v, want closed", room.Lifecycle, err)
	}
	beforeReactions := reactions(closedMessage.ID)
	if len(beforeReactions) != 2 {
		t.Fatalf("seeded closed room reactions=%v, want 2", beforeReactions)
	}
	beforeUsage := usage()
	_, beforeEvents, err := f.db.EventBounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	expectClosed("user PUT in closed room", userReact(http.MethodPut, closedMessage.ID, "🔥"))
	expectClosed("user DELETE in closed room", userReact(http.MethodDelete, closedMessage.ID, "👍"))
	expectClosed("agent PUT in closed room", agentReact(http.MethodPut, closedMessage.ID, "🚀"))
	expectClosed("agent DELETE in closed room", agentReact(http.MethodDelete, closedMessage.ID, "👍"))
	_, afterEvents, err := f.db.EventBounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if afterEvents != beforeEvents {
		t.Fatalf("refused reaction writes emitted events: before=%d after=%d", beforeEvents, afterEvents)
	}
	if got := reactions(closedMessage.ID); !reflect.DeepEqual(got, beforeReactions) {
		t.Fatalf("refused reaction writes changed reactions: got=%v want=%v", got, beforeReactions)
	}
	if got := usage(); !reflect.DeepEqual(got, beforeUsage) {
		t.Fatalf("refused reaction writes changed usage: got=%v want=%v", got, beforeUsage)
	}
	expectNoContent("user PUT in open room", userReact(http.MethodPut, openMessage.ID, "✅"))
	if got := reactions(openMessage.ID); len(got) != 1 || got[0]["emoji"] != "✅" || got[0]["member_kind"] != "user" {
		t.Fatalf("open room user PUT reactions=%v", got)
	}
	expectNoContent("user DELETE in open room", userReact(http.MethodDelete, openMessage.ID, "✅"))
	if got := reactions(openMessage.ID); len(got) != 0 {
		t.Fatalf("open room user DELETE reactions=%v", got)
	}
	expectNoContent("agent PUT in open room", agentReact(http.MethodPut, openMessage.ID, "✅"))
	if got := reactions(openMessage.ID); len(got) != 1 || got[0]["emoji"] != "✅" || got[0]["member_kind"] != "agent" {
		t.Fatalf("open room agent PUT reactions=%v", got)
	}
	expectNoContent("agent DELETE in open room", agentReact(http.MethodDelete, openMessage.ID, "✅"))
	if got := reactions(openMessage.ID); len(got) != 0 {
		t.Fatalf("open room agent DELETE reactions=%v", got)
	}
}
