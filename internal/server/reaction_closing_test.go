package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/auth"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestReactionAcceptedWhileRoomClosing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_reviewer_default")
	// The agent's home room is another open room, so closing f.room neither
	// pauses nor stops it: the pause and stop gates are their own contract, and
	// this test covers only the room lifecycle check.
	otherRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID,
		Kind: "task", Title: "Other task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE agent SET home_room_id=? WHERE id=?`, otherRoom.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	message, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID,
		AuthorKind: "system", AuthorID: "system", Body: "closing room target"})
	if err != nil {
		t.Fatal(err)
	}
	userReact := func(method, emoji string) *http.Response {
		t.Helper()
		return f.request(method, "/api/messages/"+message.ID+"/reactions/"+url.PathEscape(emoji), nil, true)
	}
	agentReact := func(method, emoji string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, f.http.URL+"/api/agent/messages/"+message.ID+"/reactions/"+url.PathEscape(emoji), nil)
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
	reactions := func() []map[string]string {
		t.Helper()
		items, err := f.db.ReactionsForMessage(t.Context(), message.ID)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	expectNoContent("user seed reaction", userReact(http.MethodPut, "👍"))
	expectNoContent("agent seed reaction", agentReact(http.MethodPut, "👍"))
	if got, want := reactionKinds(reactions()), map[string]int{"👍/user": 1, "👍/agent": 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("seeded reactions=%v, want %v", got, want)
	}
	closeResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/close", map[string]any{"lifecycle_rev": f.room.LifecycleRev}, true)
	closeResp.Body.Close()
	if closeResp.StatusCode != http.StatusAccepted {
		t.Fatalf("close room status=%d", closeResp.StatusCode)
	}
	if room, err := f.db.RoomByID(t.Context(), f.room.ID); err != nil || room.Lifecycle != "closing" {
		t.Fatalf("room lifecycle=%q err=%v, want closing", room.Lifecycle, err)
	}
	// A reaction is only an acknowledgement, so a closing room still accepts it on both routes.
	expectNoContent("user PUT while closing", userReact(http.MethodPut, "🔥"))
	expectNoContent("agent PUT while closing", agentReact(http.MethodPut, "🚀"))
	expectNoContent("user DELETE while closing", userReact(http.MethodDelete, "👍"))
	expectNoContent("agent DELETE while closing", agentReact(http.MethodDelete, "👍"))
	if got, want := reactionKinds(reactions()), map[string]int{"🔥/user": 1, "🚀/agent": 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reactions while closing=%v, want %v", got, want)
	}
	// The message post keeps refusing a closing room, and the text is per
	// caller: the project owner may reopen (after the close finishes).
	var refused map[string]string
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]any{"body": "too late"}, true)
	if err := json.NewDecoder(resp.Body).Decode(&refused); err != nil {
		t.Fatalf("decode message post refusal: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || refused["error"] != "room_closing" || refused["message"] != "room is closing; wait for the close to finish, then reopen it to post" {
		t.Fatalf("message post while closing status=%d body=%v, want 409 room_closing \"room is closing; wait for the close to finish, then reopen it to post\"", resp.StatusCode, refused)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance room closures: failures=%v err=%v", failures, err)
	}
	if room, err := f.db.RoomByID(t.Context(), f.room.ID); err != nil || room.Lifecycle != "closed" {
		t.Fatalf("room lifecycle=%q err=%v, want closed", room.Lifecycle, err)
	}
	beforeReactions := reactions()
	expectClosedReaction := func(label string, resp *http.Response) {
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
	expectClosedReaction("user PUT in closed room", userReact(http.MethodPut, "🔥"))
	expectClosedReaction("user DELETE in closed room", userReact(http.MethodDelete, "🔥"))
	expectClosedReaction("agent PUT in closed room", agentReact(http.MethodPut, "🚀"))
	expectClosedReaction("agent DELETE in closed room", agentReact(http.MethodDelete, "🚀"))
	if got := reactions(); !reflect.DeepEqual(got, beforeReactions) {
		t.Fatalf("refused reaction writes changed reactions: got=%v want=%v", got, beforeReactions)
	}
	// The message post texts are per caller: a member with the close
	// permission reads the reopen action; one without it reads to ask whoever
	// may reopen it.
	expectPost := func(label string, post func() *http.Response, wantCode int, wantError, wantMessage string) {
		t.Helper()
		resp := post()
		defer resp.Body.Close()
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("%s: decode refusal: %v", label, err)
		}
		if resp.StatusCode != wantCode || body["error"] != wantError || body["message"] != wantMessage {
			t.Fatalf("%s status=%d body=%v, want %d %s %q", label, resp.StatusCode, body, wantCode, wantError, wantMessage)
		}
	}
	// The fixture user owns the project, so a closed task room names the reopen.
	expectPost("owner post in closed task room", func() *http.Response {
		return f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]any{"body": "too late"}, true)
	}, http.StatusConflict, "room_closed", "room is closed; reopen it to post")

	// A people DM between the owner and a project operator: the owner may
	// reopen it and reads the reopen action. The route refuses a caller who
	// is not a chat member before the lifecycle check (UserRoomAccess admits
	// only chat members for kind dm), so only the reopen-allowed texts are
	// reachable over HTTP on a people DM; the close-permission check that
	// drives the may-not-reopen wording is asserted below with a non-member
	// operator, and its texts are covered in
	// TestRequireOpenRoomRefusalTextsPerCaller.
	hash, params, err := auth.HashPassword("dm-operator password", f.srv.Auth.Policy)
	if err != nil {
		t.Fatal(err)
	}
	var operator store.User
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		operator, err = tx.CreateUser(store.User{Login: "dm-operator", PWHash: hash, PWParams: params})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, operator.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	// A second operator who never joined the chat: the close-permission
	// predicate behind the may-not-reopen wording refuses them.
	hashB, paramsB, err := auth.HashPassword("dm-bystander password", f.srv.Auth.Policy)
	if err != nil {
		t.Fatal(err)
	}
	var bystander store.User
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		bystander, err = tx.CreateUser(store.User{Login: "dm-bystander", PWHash: hashB, PWParams: paramsB})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, bystander.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	ownerUser, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	dm, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "dm",
		DMKey: "users:" + ownerUser.ID + ":" + operator.ID, Title: "owner, dm-operator", CreatedBy: ownerUser.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), dm.ID, "user", ownerUser.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), dm.ID, "user", operator.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: dm.ID, AuthorKind: "user", AuthorID: ownerUser.ID, Body: "dm target"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.BeginRoomClose(t.Context(), dm.ID, ownerUser.ID, dm.LifecycleRev, false); err != nil {
		t.Fatal(err)
	}
	// While the DM closes, the owner (who may reopen it) is told to wait for
	// the close to finish.
	expectPost("owner post in closing people dm", func() *http.Response {
		return f.request(http.MethodPost, "/api/rooms/"+dm.ID+"/messages", map[string]any{"body": "too late"}, true)
	}, http.StatusConflict, "room_closing", "room is closing; wait for the close to finish, then reopen it to post")
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance dm closure: failures=%v err=%v", failures, err)
	}
	expectPost("owner post in closed people dm", func() *http.Response {
		return f.request(http.MethodPost, "/api/rooms/"+dm.ID+"/messages", map[string]any{"body": "too late"}, true)
	}, http.StatusConflict, "room_closed", "room is closed; reopen it to post")
	// The close-permission check that drives the may-not-reopen wording: a
	// project operator who is not a member of the chat is no peer, so the
	// check refuses them; the owner and the operator-as-member (a peer) pass.
	allowed, err := f.db.RoomClosePermissionAllowed(t.Context(), dm.ID, bystander.ID)
	if err != nil || allowed {
		t.Fatalf("RoomClosePermissionAllowed for non-peer operator=%v err=%v, want false", allowed, err)
	}
	allowed, err = f.db.RoomClosePermissionAllowed(t.Context(), dm.ID, ownerUser.ID)
	if err != nil || !allowed {
		t.Fatalf("RoomClosePermissionAllowed for owner=%v err=%v, want true", allowed, err)
	}
	allowed, err = f.db.RoomClosePermissionAllowed(t.Context(), dm.ID, operator.ID)
	if err != nil || !allowed {
		t.Fatalf("RoomClosePermissionAllowed for peer operator=%v err=%v, want true", allowed, err)
	}
}

// reactionKinds counts the reactions by "emoji/kind" so the assertions do not depend on row order or ids.
func reactionKinds(items []map[string]string) map[string]int {
	out := map[string]int{}
	for _, item := range items {
		out[item["emoji"]+"/"+item["member_kind"]]++
	}
	return out
}

// TestRequireOpenRoomRefusalTextsPerCaller covers the two may-not-reopen
// message-post texts and the people-DM route reality. No person caller
// reaches them over HTTP: on a task room every caller past roomWriteAccess is
// an owner or operator (a viewer is refused 403 there) and both pass
// roomClosePermission; on a people DM UserRoomAccess admits only chat
// members, all of whom are the owner or a peer. So the may-not-reopen texts
// are asserted directly through requireOpenRoom with a caller the
// close-permission check denies — a project viewer on the task room and the
// operator who never joined the chat on the people DM — while the same
// operator's HTTP post shows the route refusing them 403 at roomAccess
// before the lifecycle check.
func TestRequireOpenRoomRefusalTextsPerCaller(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	if f.room.Restricted {
		t.Fatalf("seeded task room restricted=%v, want an unrestricted room", f.room.Restricted)
	}
	ownerUser, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	expectPost := func(label string, resp *http.Response, wantCode int, wantError, wantMessage string) {
		t.Helper()
		defer resp.Body.Close()
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("%s: decode refusal: %v", label, err)
		}
		if resp.StatusCode != wantCode || body["error"] != wantError || body["message"] != wantMessage {
			t.Fatalf("%s status=%d body=%v, want %d %s %q", label, resp.StatusCode, body, wantCode, wantError, wantMessage)
		}
	}
	// The may-not-reopen texts through requireOpenRoom directly. A project
	// viewer on the task room passes roomAccess (the room is unrestricted)
	// but is refused by roomWriteAccess over HTTP; requireOpenRoom itself
	// only reads the close permission, so the direct call with the viewer as
	// the request's user exercises the denied branch in both states.
	viewerCookie, viewerCSRF := registerSecondUser(t, f, "task-viewer")
	viewerUser, err := f.db.UserByLogin(t.Context(), "task-viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, viewerUser.ID, "viewer"); err != nil {
		t.Fatal(err)
	}
	// The viewer's HTTP post on the open task room shows where the route
	// refuses them, before any lifecycle wording.
	expectPost("viewer post in open task room", f.requestAs(t, viewerCookie, viewerCSRF, http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]any{"body": "hello"}),
		http.StatusForbidden, "forbidden", "project owner or operator required")
	if _, _, err := f.db.BeginRoomClose(t.Context(), f.room.ID, ownerUser.ID, f.room.LifecycleRev, false); err != nil {
		t.Fatal(err)
	}
	expectRequire := func(label, actorID, roomID string, wantCode int, wantError, wantMessage string) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+roomID+"/messages", nil).
			WithContext(auth.ContextWithUserID(context.Background(), actorID))
		if f.srv.requireOpenRoom(rec, req, roomID) {
			t.Fatalf("%s: requireOpenRoom accepted the write, want a refusal", label)
		}
		var body map[string]string
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("%s: decode requireOpenRoom refusal: %v", label, err)
		}
		if rec.Code != wantCode || body["error"] != wantError || body["message"] != wantMessage {
			t.Fatalf("%s status=%d body=%v, want %d %s %q", label, rec.Code, body, wantCode, wantError, wantMessage)
		}
	}
	expectRequire("viewer requireOpenRoom in closing task room", viewerUser.ID, f.room.ID,
		http.StatusConflict, "room_closing", "room is closing; ask whoever may reopen it once it has closed")
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance room closure: failures=%v err=%v", failures, err)
	}
	expectRequire("viewer requireOpenRoom in closed task room", viewerUser.ID, f.room.ID,
		http.StatusConflict, "room_closed", "room is closed; ask its owner or a peer to reopen it")

	// The operator-non-peer people DM: the bystander operator is a project
	// operator but not a chat member, so the route refuses the post before
	// the lifecycle check can answer with the may-not-reopen wording.
	bystanderCookie, bystanderCSRF := registerSecondUser(t, f, "dm-bystander")
	bystander, err := f.db.UserByLogin(t.Context(), "dm-bystander")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, bystander.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	hash, params, err := auth.HashPassword("dm-operator password", f.srv.Auth.Policy)
	if err != nil {
		t.Fatal(err)
	}
	var operator store.User
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		operator, err = tx.CreateUser(store.User{Login: "dm-operator", PWHash: hash, PWParams: params})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, operator.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	dm, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "dm",
		DMKey: "users:" + ownerUser.ID + ":" + operator.ID, Title: "owner, dm-operator", CreatedBy: ownerUser.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), dm.ID, "user", ownerUser.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), dm.ID, "user", operator.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: dm.ID, AuthorKind: "user", AuthorID: ownerUser.ID, Body: "dm target"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.BeginRoomClose(t.Context(), dm.ID, ownerUser.ID, dm.LifecycleRev, false); err != nil {
		t.Fatal(err)
	}
	expectPost("non-peer operator post in closing people dm", f.requestAs(t, bystanderCookie, bystanderCSRF, http.MethodPost, "/api/rooms/"+dm.ID+"/messages", map[string]any{"body": "too late"}),
		http.StatusForbidden, "forbidden", "forbidden")
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance dm closure: failures=%v err=%v", failures, err)
	}
	expectPost("non-peer operator post in closed people dm", f.requestAs(t, bystanderCookie, bystanderCSRF, http.MethodPost, "/api/rooms/"+dm.ID+"/messages", map[string]any{"body": "too late"}),
		http.StatusForbidden, "forbidden", "forbidden")
	// The closed operator-non-peer people-DM text belongs to requireOpenRoom,
	// not to the route's refusal: call it directly with the bystander as the
	// request's user.
	expectRequire("bystander requireOpenRoom in closed people dm", bystander.ID, dm.ID,
		http.StatusConflict, "room_closed", "room is closed; ask its owner or a peer to reopen it")
}
