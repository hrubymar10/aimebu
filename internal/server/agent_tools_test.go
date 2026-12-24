package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

func (f *fixture) createToolAgent(t *testing.T, roleID string) (store.Agent, string) {
	return f.createToolAgentNamed(t, roleID, "toolagent")
}

func (f *fixture) createToolAgentNamed(t *testing.T, roleID, slug string, createdBy ...string) (store.Agent, string) {
	t.Helper()
	creator := "test"
	if len(createdBy) > 0 && createdBy[0] != "" {
		creator = createdBy[0]
	}
	var agent store.Agent
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_tools',?,?,'/tmp/toolbox')`, f.project.ID, f.machineID); err != nil {
			return err
		}
		var err error
		agent, err = tx.CreateAgent(store.Agent{Slug: slug, ProjectID: f.project.ID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_tools", KeyHash: "placeholder", CreatedBy: creator})
		if err != nil {
			return err
		}
		return tx.AddMember(f.room.ID, "agent", agent.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	key, err := f.srv.Auth.IssueAgentKey(context.Background(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.srv.Auth.VerifyAgentKey(t.Context(), agent.ID, key); err != nil {
		t.Fatalf("new agent key is invalid: %v", err)
	}
	if _, err := f.db.AgentToolIdentityByKeyHash(t.Context(), fmt.Sprintf("%x", sha256.Sum256([]byte(key)))); err != nil {
		t.Fatalf("new agent key lookup failed: %v", err)
	}
	return agent, key
}

func (f *fixture) toolRequest(t *testing.T, path, key string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.http.URL+path, nil)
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

func (f *fixture) toolPost(t *testing.T, path, key, requestKey string, body any) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.http.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", requestKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestResumeAgentToolKeepsIdentityAndRefusesAPersonClosedRoom(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "resumelead")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "resumeworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, filepath.Join(f.project.Folder, "resume"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.Kind == "home" {
			if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
				if err := tx.AddMember(room.ID, "agent", lead.ID); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, room.ID, lead.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	path := "/api/agent/agents/" + worker.ID + "/resume"
	resp := f.toolPost(t, path, workerKey, "worker-resume", map[string]string{})
	var workerRefusal map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&workerRefusal); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || workerRefusal["message"] != "only an active lead or the flow coordinator can resume agents; ask one of them" {
		t.Fatalf("worker resume status=%d body=%v", resp.StatusCode, workerRefusal)
	}
	stop := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/stop", leadKey, "resume-stop-1", map[string]any{"rev": 0})
	stop.Body.Close()
	if stop.StatusCode != http.StatusOK {
		t.Fatalf("stop status=%d", stop.StatusCode)
	}
	resp = f.toolPost(t, path, leadKey, "resume-1", map[string]string{"reason": "continue task"})
	var card store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || card.ID != worker.ID || card.Desired != "active" || card.RoomID != f.room.ID {
		t.Fatalf("resume status=%d card=%+v", resp.StatusCode, card)
	}
	resp = f.toolPost(t, path, leadKey, "resume-1", map[string]string{"reason": "continue task"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume replay status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, path, leadKey, "resume-1", map[string]string{"reason": "different"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("resume key conflict status=%d", resp.StatusCode)
	}
	if lead.ID == worker.ID {
		t.Fatal("lead and worker identities collided")
	}
	stop = f.toolPost(t, "/api/agent/agents/"+worker.ID+"/stop", leadKey, "resume-stop-2", map[string]any{"rev": card.DesiredRev})
	stop.Body.Close()
	if stop.StatusCode != http.StatusOK {
		t.Fatalf("second stop status=%d", stop.StatusCode)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path='/outside/resume' WHERE id='chk_tools'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, path, leadKey, "resume-pending", map[string]string{})
	var pending struct {
		Status     string `json:"status"`
		ApprovalID string `json:"approval_id"`
		Desired    string `json:"desired"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pending); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || pending.Status != "pending_approval" || pending.ApprovalID == "" || pending.Desired != "stopped" {
		t.Fatalf("pending resume status=%d body=%+v", resp.StatusCode, pending)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.BeginRoomClose(t.Context(), f.room.ID, owner.ID, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("close failed: %v failures=%v", err, failures)
	}
	resp = f.toolPost(t, path, leadKey, "resume-person-closed", map[string]string{})
	defer resp.Body.Close()
	var failure map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusConflict || failure["error"] != "room_closing_by_person" || failure["message"] != "a person closed this room; ask them in your home room to reopen it, or spawn a new worker" {
		t.Fatalf("closed room resume status=%d body=%v", resp.StatusCode, failure)
	}
	room, err := f.db.RoomByID(t.Context(), f.room.ID)
	if err != nil || room.Lifecycle != "closed" {
		t.Fatalf("person-closed room changed: %+v err=%v", room, err)
	}
}

func TestResumeAgentToolRefusesPersonStartedClosure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "personcloselead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "personcloseworker")
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.Kind == "home" {
			if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
				if err := tx.AddMember(room.ID, "agent", lead.ID); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, room.ID, lead.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET home_room_id=?,desired='stopped',observed='stopped' WHERE id=?`, f.room.ID, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.BeginRoomClose(t.Context(), f.room.ID, owner.ID, 0, false); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/resume", leadKey, "person-close-resume", map[string]string{})
	defer resp.Body.Close()
	var failure map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusConflict || failure["error"] != "room_closing_by_person" || failure["message"] != "a person closed this room; ask them in your home room to reopen it, or spawn a new worker" {
		t.Fatalf("resume status=%d failure=%v", resp.StatusCode, failure)
	}
	room, err := f.db.RoomByID(t.Context(), f.room.ID)
	if err != nil || room.Lifecycle != "closing" {
		t.Fatalf("person closure changed: %+v err=%v", room, err)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("close failed: %v failures=%v", err, failures)
	}
	resp = f.toolPost(t, "/api/agent/agents/"+worker.ID+"/resume", leadKey, "person-closed-resume", map[string]string{})
	var closedFailure map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&closedFailure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || closedFailure["error"] != "room_closing_by_person" || closedFailure["message"] != "a person closed this room; ask them in your home room to reopen it, or spawn a new worker" {
		t.Fatalf("closed resume status=%d failure=%v", resp.StatusCode, closedFailure)
	}
	if room, err := f.db.RoomByID(t.Context(), f.room.ID); err != nil || room.Lifecycle != "closed" {
		t.Fatalf("person-closed room changed: %+v err=%v", room, err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM event WHERE room_id=? AND kind='room_closing'`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	checkUnknownActor := func(t *testing.T, key string) {
		t.Helper()
		resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/resume", leadKey, key, map[string]string{})
		defer resp.Body.Close()
		var failure map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusConflict || failure["error"] != "room_closing_actor_unknown" || failure["message"] != "room closure has no recorded actor; ask a person to reopen the room" {
			t.Fatalf("unknown actor status=%d failure=%v", resp.StatusCode, failure)
		}
		room, err := f.db.RoomByID(t.Context(), f.room.ID)
		if err != nil || room.Lifecycle != "closed" {
			t.Fatalf("unknown actor changed closure: %+v err=%v", room, err)
		}
	}
	t.Run("missing closing event", func(t *testing.T) { checkUnknownActor(t, "missing-close-event") })
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.AppendEvent(store.Event{Kind: "room_closing", ProjectID: f.project.ID, RoomID: f.room.ID, PayloadJSON: "{}"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Run("missing actor field", func(t *testing.T) { checkUnknownActor(t, "missing-close-actor") })
}

func TestAgentReactUsesRoomMembershipAndReactionEvent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_reviewer_default")
	message, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID,
		AuthorKind: "system", AuthorID: "system", Body: "review ready"})
	if err != nil {
		t.Fatal(err)
	}
	otherRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID,
		Kind: "task", Title: "Other task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	otherMessage, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: otherRoom.ID,
		AuthorKind: "system", AuthorID: "system", Body: "private task"})
	if err != nil {
		t.Fatal(err)
	}
	react := func(method, messageID, emoji string) int {
		t.Helper()
		path := "/api/agent/messages/" + messageID + "/reactions/" + url.PathEscape(emoji)
		req, err := http.NewRequest(method, f.http.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if got := react(http.MethodPut, message.ID, "👍"); got != 204 {
		t.Fatalf("add status=%d", got)
	}
	items, err := f.db.ReactionsForMessage(t.Context(), message.ID)
	if err != nil || len(items) != 1 || items[0]["member_id"] != agent.ID || items[0]["member_kind"] != "agent" {
		t.Fatalf("agent reaction=%v err=%v", items, err)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.db.EventsAfter(t.Context(), owner.ID, 0, 1<<62)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Kind == "reaction_changed" && event.RoomID == f.room.ID && strings.Contains(event.PayloadJSON, agent.ID) {
			found = true
		}
	}
	if !found {
		t.Fatal("agent reaction did not emit the room reaction event")
	}
	if got := react(http.MethodDelete, message.ID, "👍"); got != 204 {
		t.Fatalf("remove status=%d", got)
	}
	items, err = f.db.ReactionsForMessage(t.Context(), message.ID)
	if err != nil || len(items) != 0 {
		t.Fatalf("reaction after removal=%v err=%v", items, err)
	}
	if got := react(http.MethodPut, otherMessage.ID, "👍"); got != 403 {
		t.Fatalf("non-member status=%d", got)
	}
	if got := react(http.MethodPut, message.ID, "abc"); got != 400 {
		t.Fatalf("invalid emoji status=%d", got)
	}
	if got := react(http.MethodPut, message.ID, "👍\ufe0f\ufe0f"); got != 400 {
		t.Fatalf("redundant selector agent status=%d", got)
	}
	if got := react(http.MethodPut, message.ID, "👍\ufe0f"); got != 204 {
		t.Fatalf("single selector status=%d", got)
	}
	if got := react(http.MethodDelete, message.ID, "👍\ufe0f"); got != 204 {
		t.Fatalf("single selector remove status=%d", got)
	}
	if got := react(http.MethodPut, message.ID, "👩‍💻"); got != 204 {
		t.Fatalf("joined emoji status=%d", got)
	}
	longEmoji := "👩🏻‍❤️‍💋‍👨🏼"
	if len(longEmoji) <= 32 {
		t.Fatalf("test emoji has only %d bytes", len(longEmoji))
	}
	if got := react(http.MethodPut, message.ID, longEmoji); got != 204 {
		t.Fatalf("long emoji add status=%d", got)
	}
	_, beforeDuplicate, err := f.db.EventBounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := react(http.MethodPut, message.ID, longEmoji); got != 204 {
		t.Fatalf("duplicate emoji add status=%d", got)
	}
	_, afterDuplicate, err := f.db.EventBounds(t.Context())
	if err != nil || afterDuplicate != beforeDuplicate {
		t.Fatalf("duplicate PUT emitted event: before=%d after=%d err=%v", beforeDuplicate, afterDuplicate, err)
	}
	if got := react(http.MethodDelete, message.ID, longEmoji); got != 204 {
		t.Fatalf("long emoji remove status=%d", got)
	}
	longUserPath := "/api/messages/" + message.ID + "/reactions/" + url.PathEscape(longEmoji)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		resp := f.request(method, longUserPath, nil, true)
		if resp.StatusCode != 204 {
			t.Fatalf("long user emoji %s status=%d", method, resp.StatusCode)
		}
		resp.Body.Close()
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if err := tx.SetReaction(message.ID, "agent", agent.ID, "legacy-text", true); err != nil {
			return err
		}
		return tx.SetReaction(message.ID, "user", owner.ID, "legacy-text", true)
	}); err != nil {
		t.Fatal(err)
	}
	if got := react(http.MethodDelete, message.ID, "legacy-text"); got != 204 {
		t.Fatalf("remove old agent reaction status=%d", got)
	}
	_, beforeNoop, err := f.db.EventBounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := react(http.MethodDelete, message.ID, "legacy-text"); got != 204 {
		t.Fatalf("remove absent reaction status=%d", got)
	}
	_, afterNoop, err := f.db.EventBounds(t.Context())
	if err != nil || afterNoop != beforeNoop {
		t.Fatalf("absent DELETE emitted event: before=%d after=%d err=%v", beforeNoop, afterNoop, err)
	}
	if got := react(http.MethodDelete, message.ID, strings.Repeat("x", 129)); got != 400 {
		t.Fatalf("oversized agent DELETE status=%d", got)
	}
	legacyUserPath := "/api/messages/" + message.ID + "/reactions/legacy-text"
	removed := f.request(http.MethodDelete, legacyUserPath, nil, true)
	if removed.StatusCode != 204 {
		t.Fatalf("remove old user reaction status=%d", removed.StatusCode)
	}
	removed.Body.Close()
	tooLong := f.request(http.MethodDelete, "/api/messages/"+message.ID+"/reactions/"+strings.Repeat("x", 129), nil, true)
	if tooLong.StatusCode != 400 {
		t.Fatalf("oversized user DELETE status=%d", tooLong.StatusCode)
	}
	tooLong.Body.Close()
	userPath := "/api/messages/" + message.ID + "/reactions/abc"
	resp := f.request(http.MethodPut, userPath, nil, true)
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("user and agent validation differ: %d", resp.StatusCode)
	}
	redundant := f.request(http.MethodPut, "/api/messages/"+message.ID+"/reactions/"+url.PathEscape("👍\ufe0f\ufe0f"), nil, true)
	redundant.Body.Close()
	if redundant.StatusCode != 400 {
		t.Fatalf("redundant selector user status=%d", redundant.StatusCode)
	}
	compound := f.request(http.MethodPut, "/api/messages/"+message.ID+"/reactions/"+url.PathEscape("👩🏻‍❤️‍💋‍👨🏼"), nil, true)
	compound.Body.Close()
	if compound.StatusCode != 204 {
		t.Fatalf("compound user status=%d", compound.StatusCode)
	}
	removedCompound := f.request(http.MethodDelete, "/api/messages/"+message.ID+"/reactions/"+url.PathEscape("👩🏻‍❤️‍💋‍👨🏼"), nil, true)
	removedCompound.Body.Close()
	if removedCompound.StatusCode != 204 {
		t.Fatalf("compound user remove status=%d", removedCompound.StatusCode)
	}
}

func TestAgentToolRoomsAreKeyAuthenticatedAndProjectScoped(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_leader_default")
	privateDM, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "dm", DMKey: "private-test", Title: "Private DM", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: privateDM.ID, AuthorKind: "system", AuthorID: "system", Body: "private-dm-secret"}); err != nil {
		t.Fatal(err)
	}
	joinedArchived, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Joined archive", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), joinedArchived.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	leftRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Left room", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), leftRoom.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: joinedArchived.ID, AuthorKind: "system", AuthorID: "system", Body: "joined-archive-secret"}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, joinedArchived.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE room_member SET left_at='now' WHERE room_id=? AND member_kind='agent' AND member_id=?`, leftRoom.ID, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	secondResp := f.request(http.MethodPost, "/api/projects", map[string]string{"name": "other", "folder": f.t.TempDir()}, true)
	if secondResp.StatusCode != http.StatusCreated {
		t.Fatalf("second project status=%d", secondResp.StatusCode)
	}
	var second store.Project
	if err := json.NewDecoder(secondResp.Body).Decode(&second); err != nil {
		t.Fatal(err)
	}
	secondResp.Body.Close()
	secondResp = f.request(http.MethodPost, "/api/projects/"+second.ID+"/rooms", map[string]string{"title": "other task"}, true)
	var otherRoom store.Room
	if err := json.NewDecoder(secondResp.Body).Decode(&otherRoom); err != nil {
		t.Fatal(err)
	}
	secondResp.Body.Close()
	if secondResp.StatusCode != http.StatusCreated {
		t.Fatalf("second room status=%d", secondResp.StatusCode)
	}
	resp := f.toolRequest(t, "/api/agent/rooms", "aak_wrong")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong key status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolRequest(t, "/api/agent/rooms", key)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Rooms []store.Room `json:"rooms"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	// The lead is in every open room of its project (home, the fixture's task room, general), plus the archive it was added to; not the room it left, not the private chat.
	if resp.StatusCode != http.StatusOK || len(result.Rooms) != 4 {
		t.Fatalf("rooms status=%d result=%+v", resp.StatusCode, result)
	}
	if strings.Contains(string(body), "last_message_body") || strings.Contains(string(body), "private-dm-secret") || strings.Contains(string(body), "joined-archive-secret") {
		t.Fatalf("agent room inventory leaked message preview: %s", body)
	}
	seenArchived := false
	for _, room := range result.Rooms {
		if room.ProjectID != f.project.ID {
			t.Fatalf("cross-project room=%+v", room)
		}
		if room.ID == privateDM.ID {
			t.Fatalf("unjoined DM visible: %+v", room)
		}
		if room.ID == leftRoom.ID {
			t.Fatalf("former membership visible: %+v", room)
		}
		if room.ID == joinedArchived.ID {
			seenArchived = room.Lifecycle == "closed"
		}
	}
	if !seenArchived {
		t.Fatal("joined archived room missing")
	}
	for _, roomID := range []string{privateDM.ID, otherRoom.ID} {
		history := f.toolRequest(t, "/api/agent/rooms/"+roomID+"/history", key)
		if history.StatusCode != http.StatusForbidden {
			t.Fatalf("inaccessible history room=%s status=%d", roomID, history.StatusCode)
		}
		history.Body.Close()
	}
	resp = f.toolPost(t, "/api/agent/agents", key, "cross-project", map[string]string{
		"room_id": otherRoom.ID, "role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-project spawn status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	// Closing another project's room is refused the same way, even for its home room or a flow room, which tell nothing before the permission check.
	resp = f.toolPost(t, "/api/agent/rooms/"+otherRoom.ID+"/close", key, "cross-project-close", map[string]any{"lifecycle_rev": otherRoom.LifecycleRev})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-project close status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	if err := f.db.RevokeAgent(t.Context(), agent.ID); err != nil {
		t.Fatal(err)
	}
	resp = f.toolRequest(t, "/api/agent/rooms", key)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked key status=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestSpawnWithoutVariantNamesTheMissingField(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/agents", key, "no-variant", map[string]string{
		"room_id": f.room.ID, "role_key": "reviewer", "tool": "fake", "model": "test",
	})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "add variant (e.g. docker)") {
		t.Fatalf("spawn without variant: %d %s", resp.StatusCode, body)
	}
}

func TestWorkerToolCannotSpawnOrStop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	resp := f.toolPost(t, "/api/agent/agents", key, "worker-spawn", map[string]string{
		"room_id": f.room.ID, "role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("worker spawn status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/agt_missing/stop", key, "worker-stop", map[string]int{"rev": 0})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("worker stop status=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAgentInventoryHistoryAndRoleAssignment(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "leadtools")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "workertools")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET writer_state='reserved',writer_agent_id=? WHERE id='chk_tools'`, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolRequest(t, "/api/agent/agents", workerKey)
	var inventory struct {
		Agents []store.ProjectAgent `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&inventory); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(inventory.Agents) != 2 {
		t.Fatalf("inventory: status=%d agents=%+v", resp.StatusCode, inventory.Agents)
	}
	first, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "second"})
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/agent/rooms/%s/history?limit=1", f.room.ID)
	resp = f.toolRequest(t, path, workerKey)
	var history struct {
		Messages []store.AgentMessage `json:"messages"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(history.Messages) != 1 || history.Messages[0].No != second.No {
		t.Fatalf("latest history: status=%d messages=%+v", resp.StatusCode, history.Messages)
	}
	resp = f.toolRequest(t, fmt.Sprintf("%s&before_no=%d", path, second.No), workerKey)
	if err := json.NewDecoder(resp.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(history.Messages) != 1 || history.Messages[0].No != first.No {
		t.Fatalf("older history: status=%d messages=%+v", resp.StatusCode, history.Messages)
	}
	resp = f.toolPost(t, "/api/agent/agents/"+worker.ID+"/role", workerKey, "worker-role", map[string]any{"role_key": "reviewer", "rev": 0})
	if resp.StatusCode != 403 {
		t.Fatalf("worker set role status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+lead.ID+"/role", leadKey, "lead-role", map[string]any{"role_key": "reviewer", "rev": 0})
	if resp.StatusCode != 403 {
		t.Fatalf("lead reassignment status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+worker.ID+"/role", leadKey, "assign-reviewer", map[string]any{"role_key": "reviewer", "rev": 0})
	var changed store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&changed); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || changed.RoleKey != "reviewer" || changed.DesiredRev != 1 {
		t.Fatalf("role assignment status=%d card=%+v", resp.StatusCode, changed)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.db.EventsAfter(t.Context(), owner.ID, 0, 1<<62)
	if err != nil {
		t.Fatal(err)
	}
	roleEvent := false
	for _, event := range events {
		roleEvent = roleEvent || event.Kind == "agent_role_changed" && event.AgentID == worker.ID && event.RoomID == f.room.ID &&
			strings.Contains(event.PayloadJSON, `"old_role":"worker"`) && strings.Contains(event.PayloadJSON, `"role":"reviewer"`)
	}
	if !roleEvent {
		t.Fatal("role change did not emit a visible event")
	}
	messages, err := f.db.ListMessagesAfter(t.Context(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	roleMessage := false
	for _, message := range messages {
		roleMessage = roleMessage || message.AuthorKind == "system" && strings.Contains(message.Body, "changed") && strings.Contains(message.Body, "reviewer")
	}
	if !roleMessage {
		t.Fatal("role change did not leave a room message")
	}
	resp = f.toolPost(t, "/api/agent/agents/"+worker.ID+"/role", leadKey, "assign-reviewer", map[string]any{"role_key": "reviewer", "rev": 0})
	if resp.StatusCode != 200 {
		t.Fatalf("role replay status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+worker.ID+"/role", leadKey, "stale-role", map[string]any{"role_key": "worker", "rev": 0})
	if resp.StatusCode != 409 {
		t.Fatalf("stale role status=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAgentHistoryPageKeepsCursorWithinResponseBudget(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	for i := 0; i < 100; i++ {
		if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID,
			AuthorKind: "system", AuthorID: "system", Body: fmt.Sprintf("%03d ", i) + strings.Repeat("界", 20000)}); err != nil {
			t.Fatal(err)
		}
	}
	path := fmt.Sprintf("/api/agent/rooms/%s/history?limit=100", f.room.ID)
	resp := f.toolRequest(t, path, key)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var page store.AgentHistoryPage
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || len(data) > 256<<10 || len(page.Messages) == 0 || !page.HasMore || page.NextBefore != page.Messages[0].No {
		t.Fatalf("history page status=%d bytes=%d count=%d cursor=%d more=%v", resp.StatusCode, len(data), len(page.Messages), page.NextBefore, page.HasMore)
	}
	for _, message := range page.Messages {
		if len(message.Body) > 6010 {
			t.Fatalf("message excerpt too large: %d bytes", len(message.Body))
		}
	}
	older := f.toolRequest(t, fmt.Sprintf("%s&before_no=%d", path, page.NextBefore), key)
	defer older.Body.Close()
	var next store.AgentHistoryPage
	if err := json.NewDecoder(older.Body).Decode(&next); err != nil {
		t.Fatal(err)
	}
	if older.StatusCode != 200 || len(next.Messages) == 0 || next.Messages[len(next.Messages)-1].No >= page.NextBefore {
		t.Fatalf("older page status=%d messages=%+v", older.StatusCode, next.Messages)
	}
}

func TestAgentRoleSafetyBranches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	lead, _ := f.createToolAgentNamed(t, "role_leader_default", "rolelead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "roleworker")
	other, _ := f.createToolAgentNamed(t, "role_reviewer_default", "roleother")
	change := func(id, role string, rev int64) (store.AgentCard, error) {
		var card store.AgentCard
		err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			var err error
			card, err = tx.SetAgentRoleAsTool(id, lead.ID, role, rev)
			return err
		})
		return card, err
	}
	card, err := change(worker.ID, "reviewer", 0)
	if err != nil || card.DesiredRev != 1 {
		t.Fatalf("change role: card=%+v err=%v", card, err)
	}
	card, err = change(worker.ID, "worker", 1)
	if err != nil || card.DesiredRev != 2 {
		t.Fatalf("restore worker with shared folder: card=%+v err=%v", card, err)
	}
	card, err = change(worker.ID, "worker", 2)
	if err != nil || card.DesiredRev != 2 {
		t.Fatalf("same role should be a no-op: card=%+v err=%v", card, err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO role(id,key,label,body,role_key,cardinality) VALUES ('role_tool_sole','tool-sole','Tool sole','','tool-sole','singleton')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := change(other.ID, "tool-sole", 0); err != nil {
		t.Fatalf("occupy singleton: %v", err)
	}
	if _, err := change(worker.ID, "tool-sole", 2); !errors.Is(err, store.ErrRoleOccupied) {
		t.Fatalf("occupied singleton: %v", err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := change(worker.ID, "reviewer", 2); !errors.Is(err, store.ErrInvalidTransition) {
		t.Fatalf("busy target: %v", err)
	}
	foreign, err := f.db.CreateProject(t.Context(), store.Project{Name: "foreign", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var foreignAgent store.Agent
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_foreign_tool',?,?,'/tmp/foreign-tool')`, foreign.ID, f.machineID); err != nil {
			return err
		}
		var err error
		foreignAgent, err = tx.CreateAgent(store.Agent{Slug: "foreignworker", ProjectID: foreign.ID, RoleID: "role_reviewer_default",
			Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID,
			CheckoutID: "chk_foreign_tool", KeyHash: "foreign-placeholder", CreatedBy: "test"})
		if err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := change(foreignAgent.ID, "worker", 0); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("cross-project lead: %v", err)
	}
}

func TestLeadWithoutSpawnCapabilityCanStop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn)
			VALUES ('role_stop_only','stop-only','Stop only','','stop-only',1,0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lead, key := f.createToolAgent(t, "role_stop_only")
	target, _ := f.createToolAgentNamed(t, "role_reviewer_default", "targetagent")
	spawnErr := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.SpawnAgent(store.SpawnInput{RoomID: f.room.ID, ActorKind: "agent", ActorID: lead.ID,
			MachineID: f.machineID, Path: "/tmp/toolbox", RoleKey: "reviewer", Tool: "fake", Variant: "test", Model: "test"})
		return err
	})
	if !errors.Is(spawnErr, store.ErrForbidden) {
		t.Fatalf("stop-only lead spawned: err=%v", spawnErr)
	}
	resp := f.toolPost(t, "/api/agent/agents/"+target.ID+"/stop", key, "stop-only-stop", map[string]int{"rev": 0})
	var stopped store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&stopped); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || stopped.Desired != "stopped" {
		t.Fatalf("stop-only lead could not stop: status=%d card=%+v", resp.StatusCode, stopped)
	}
}

func TestAgentToolUsageLeftIncludesProviderSnapshot(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_leader_default")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET tool='codex',provider='openai' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	snapshot := usages.Response{Providers: []usages.Provider{{ProviderName: "codex", Profiles: []usages.Profile{{ProfileName: "local", Active: true, Status: "ok", Windows: []usages.Window{
		{Key: "session", PercentUsed: 75, ResetAt: &reset}, {Key: "weekly", PercentUsed: 40, ResetAt: &reset},
	}}}}}}
	dir := t.TempDir()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	f.srv.Usages, err = newIsolatedUsages(dir)
	if err != nil {
		t.Fatal(err)
	}
	resp := f.toolRequest(t, "/api/agent/usage-left", key)
	defer resp.Body.Close()
	var result struct {
		Provider struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Stale   bool   `json:"stale"`
			Session struct {
				PercentLeft float64   `json:"percent_left"`
				ResetAt     time.Time `json:"reset_at"`
			} `json:"session"`
			Weekly struct {
				PercentLeft float64 `json:"percent_left"`
			} `json:"weekly"`
		} `json:"provider"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || result.Provider.Name != "codex" || result.Provider.Status != "stale" || !result.Provider.Stale || result.Provider.Session.PercentLeft != 25 || result.Provider.Weekly.PercentLeft != 60 || !result.Provider.Session.ResetAt.Equal(reset) {
		t.Fatalf("quota status=%d result=%+v", resp.StatusCode, result)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET tool='claude',provider='anthropic' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	snapshot.Providers = append(snapshot.Providers, usages.Provider{ProviderName: "claude-code", Profiles: snapshot.Providers[0].Profiles})
	data, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	f.srv.Usages, err = newIsolatedUsages(dir)
	if err != nil {
		t.Fatal(err)
	}
	resp = f.toolRequest(t, "/api/agent/usage-left", key)
	var claudeResult struct {
		Provider struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Session struct {
				PercentLeft float64 `json:"percent_left"`
			} `json:"session"`
		} `json:"provider"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&claudeResult); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || claudeResult.Provider.Name != "claude-code" || claudeResult.Provider.Status != "stale" || claudeResult.Provider.Session.PercentLeft != 25 {
		t.Fatalf("claude quota status=%d result=%+v", resp.StatusCode, claudeResult)
	}
}

func TestLeadToolCannotEscalateOrActAfterStop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// The spawns use explicit reviewer/leader choices: the model gate must not preempt the behavior under test, and the reviewer
	// role needs the project's switch on (the new project default is off).
	seedFakePool(t, f, "reviewer")
	seedFakePool(t, f, "leader")
	f.enableReviewers("reviewer")
	lead, key := f.createToolAgent(t, "role_leader_default")

	other, _ := f.createToolAgentNamed(t, "role_leader_default", "otherlead")
	journal, err := supervisor.OpenJournal(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, adapter.NewFake())
	if err := client.SetAgentKey(lead.ID, key); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	waitFor(t, func() bool { _, err := f.srv.machineForID(f.machineID); return err == nil })
	spawnBody := map[string]string{"room_id": f.room.ID, "role_key": "leader", "tool": "fake", "variant": "test", "model": "test"}
	resp := f.toolPost(t, "/api/agent/agents", key, "escalate", spawnBody)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("spawn lead status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+other.ID+"/stop", key, "stop-peer-lead", map[string]int{"rev": 0})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stop another lead status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+lead.ID+"/stop", key, "self-stop", map[string]int{"rev": 0})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("self stop status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents", key, "after-stop", map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stopped lead spawn status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+other.ID+"/stop", key, "after-stop-control", map[string]int{"rev": 0})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stopped lead stop status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	for _, path := range []string{"/api/agent/rooms", "/api/agent/usage-left"} {
		resp = f.toolRequest(t, path, key)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("stopped agent read %s: status=%d", path, resp.StatusCode)
		}
		resp.Body.Close()
	}
	cancel()
	select {
	case <-done:
	case <-time.After(waitGuard):
		timedOut(t, "the supervisor stopping", waitGuard)
	}
}

func TestNotAcceptingLeadCannotAct(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='not_accepting' WHERE id=?`, lead.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/agents", key, "paused-spawn", map[string]string{
		"room_id": f.room.ID, "role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("not-accepting lead spawn status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+lead.ID+"/stop", key, "paused-stop", map[string]int{"rev": 0})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("not-accepting lead stop status=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestNotAcceptingAgentToolWritesRefusedAtScopeGuard(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	enable := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if enable.StatusCode != http.StatusOK {
		t.Fatalf("enable memory status=%d", enable.StatusCode)
	}
	enable.Body.Close()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='not_accepting' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := f.toolRequest(t, "/api/agent/rooms", key)
	if read.StatusCode != http.StatusOK {
		t.Fatalf("read status=%d", read.StatusCode)
	}
	read.Body.Close()
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/agent/memory"},
		{http.MethodPut, "/api/agent/memory/missing?scope=project"},
		{http.MethodDelete, "/api/agent/memory/missing?scope=project"},
		{http.MethodPut, "/api/agent/messages/missing/reactions/%F0%9F%91%8D"},
		{http.MethodPost, "/api/agent/rooms/" + f.room.ID + "/attachments"},
		{http.MethodPost, "/api/agent/commands"},
	} {
		req, err := http.NewRequest(tc.method, f.http.URL+tc.path, strings.NewReader(`{"scope":"project","body":"must not persist"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || body["error"] != "forbidden" || body["message"] != "agent is not accepting toolbox writes" {
			t.Fatalf("%s %s: status=%d body=%v", tc.method, tc.path, resp.StatusCode, body)
		}
	}
}

func TestPausedRunningAgentCanFinishToolWrites(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	enable := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if enable.StatusCode != http.StatusOK {
		t.Fatalf("enable memory status=%d", enable.StatusCode)
	}
	enable.Body.Close()
	conn := f.dialCommandMachine(t, nil, nil)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`,
			"ses_paused_write", agent.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at)
			VALUES ('trn_paused_write',?, 'ses_paused_write',0,?,1,'normal','running',?)`,
			agent.ID, f.room.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET desired='not_accepting',observed='in_turn' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	firstMemory := f.toolPost(t, "/api/agent/memory", key, "paused-running-first-memory", map[string]string{"scope": "project", "body": "paused turn can write"})
	firstBody, _ := io.ReadAll(firstMemory.Body)
	firstMemory.Body.Close()
	if firstMemory.StatusCode != http.StatusCreated {
		t.Fatalf("paused running memory status=%d body=%s", firstMemory.StatusCode, firstBody)
	}

	answer, run := f.startCommandCall(t, conn, key, "paused-running-command")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != http.StatusCreated {
		t.Fatalf("paused running command status=%d body=%s", call.status, call.body)
	}
	writeCommandFrame(t, conn, commandEndedFrame(run, 0, 0))
	waitCommandAck(t, conn, run.JobID)

	var upload bytes.Buffer
	form := multipart.NewWriter(&upload)
	file, err := form.CreateFormFile("file", "paused.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("turn output")); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	uploadReq, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/rooms/"+f.room.ID+"/attachments", &upload)
	if err != nil {
		t.Fatal(err)
	}
	uploadReq.Header.Set("Authorization", "Bearer "+key)
	uploadReq.Header.Set("Content-Type", form.FormDataContentType())
	uploadResp, err := http.DefaultClient.Do(uploadReq)
	if err != nil {
		t.Fatal(err)
	}
	uploadBody, _ := io.ReadAll(uploadResp.Body)
	uploadResp.Body.Close()
	if uploadResp.StatusCode != http.StatusCreated {
		t.Fatalf("paused running attachment status=%d body=%s", uploadResp.StatusCode, uploadBody)
	}

	memory := func(body string) (int, string) {
		t.Helper()
		resp := f.toolPost(t, "/api/agent/memory", key, "memory-"+body, map[string]string{"scope": "project", "body": body})
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	if status, body := memory("paused running"); status != http.StatusCreated {
		t.Fatalf("paused running memory status=%d body=%s", status, body)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE turn SET exec='exited',settle='settled' WHERE id='trn_paused_write'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if status, body := memory("paused idle"); status != http.StatusForbidden {
		t.Fatalf("paused idle memory status=%d body=%s", status, body)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if status, body := memory("stopped"); status != http.StatusForbidden {
		t.Fatalf("stopped memory status=%d body=%s", status, body)
	}
}

func TestAgentToolKeySourceLogsOnlyOnSourceChange(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")

	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)

	handler := f.srv.requireAgentTool(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct{ remote, credential string }{
		{"198.51.100.10:3000", key},
		{"198.51.100.10:3001", key},
		{"203.0.113.20:3002", key},
		{"192.0.2.30:3003", "aak_" + strings.Repeat("x", 43)},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/agent/rooms", nil)
		req.RemoteAddr = tc.remote
		req.Header.Set("Authorization", "Bearer "+tc.credential)
		req.Header.Set("X-Forwarded-For", "192.0.2.99")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		want := http.StatusNoContent
		if tc.credential != key {
			want = http.StatusUnauthorized
		}
		if resp.Code != want {
			t.Fatalf("remote %s status=%d, want %d", tc.remote, resp.Code, want)
		}
	}
	logs := output.String()
	if strings.Count(logs, "agent toolbox key source:") != 2 ||
		!strings.Contains(logs, "agent="+agent.ID+" source=198.51.100.10") ||
		!strings.Contains(logs, "agent="+agent.ID+" source=203.0.113.20") ||
		strings.Contains(logs, key) || strings.Contains(logs, "192.0.2.99") || strings.Contains(logs, "192.0.2.30") {
		t.Fatalf("unexpected source log: %q", logs)
	}
}

func TestLeadToolSpawnStopAndUsageHeadroom(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// The spawns use explicit reviewer/leader choices: the model gate must not preempt the behavior under test, and the reviewer
	// role needs the project's switch on (the new project default is off).
	seedFakePool(t, f, "reviewer")
	seedFakePool(t, f, "leader")
	f.enableReviewers("reviewer")
	lead, key := f.createToolAgent(t, "role_leader_default")
	journal, err := supervisor.OpenJournal(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	fake := adapter.NewFake()
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake)
	if err := client.SetAgentKey(lead.ID, key); err != nil {
		t.Fatal(err)
	}
	client.OnReady = func() {}
	before, err := f.db.ProjectToolHeadroom(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	// The machine's hello needs the ready handshake before the spawn's model is listed on it; machineWaitGuard bounds it like the other
	// supervisor connections.
	waitForGuard(t, machineWaitGuard, func() bool {
		c, err := f.srv.machineForID(f.machineID)
		return err == nil && c.helloAcked.Load()
	})
	spawnBody := map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test"}
	resp := f.toolPost(t, "/api/agent/agents", key, "lead-spawn-1", spawnBody)
	var spawned store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&spawned); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 || spawned.ID == "" || spawned.ProjectID != lead.ProjectID {
		t.Fatalf("spawn status=%d card=%+v", resp.StatusCode, spawned)
	}
	resp = f.toolPost(t, "/api/agent/agents", key, "lead-spawn-1", spawnBody)
	var replay store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&replay); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 || replay.ID != spawned.ID {
		t.Fatalf("spawn replay status=%d card=%+v", resp.StatusCode, replay)
	}
	resp = f.toolRequest(t, "/api/agent/usage-left", key)
	var usage struct {
		Project  store.ProjectToolHeadroom `json:"project"`
		Provider struct {
			Status string `json:"status"`
		} `json:"provider"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&usage); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || usage.Project.LiveAgents != 1 || usage.Project.LiveSlotsLeft != 9 || usage.Project.SpawnsInWindow != before.SpawnsInWindow+1 || usage.Provider.Status != "unknown" {
		t.Fatalf("usage status=%d body=%+v", resp.StatusCode, usage)
	}
	resp = f.toolPost(t, "/api/agent/agents/"+spawned.ID+"/stop", key, "lead-stop-1", map[string]any{"rev": spawned.DesiredRev})
	var stopped store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&stopped); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || stopped.Desired != "stopped" || stopped.Slug != spawned.Slug || stopped.RoleKey != "reviewer" {
		t.Fatalf("stop status=%d card=%+v", resp.StatusCode, stopped)
	}
	resp = f.toolPost(t, "/api/agent/agents/"+spawned.ID+"/stop", key, "lead-stop-1", map[string]any{"rev": spawned.DesiredRev})
	var stoppedReplay store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&stoppedReplay); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || stoppedReplay.Desired != "stopped" {
		t.Fatalf("stop replay status=%d card=%+v", resp.StatusCode, stoppedReplay)
	}
	resp.Body.Close()
	resp = f.request(http.MethodPost, "/api/agents/"+spawned.ID+"/control", map[string]any{"desired": "active", "rev": stopped.DesiredRev}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reactivate status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/agents/"+spawned.ID+"/stop", key, "lead-stop-1", map[string]any{"rev": spawned.DesiredRev})
	if err := json.NewDecoder(resp.Body).Decode(&stoppedReplay); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || stoppedReplay.Desired != "stopped" || stoppedReplay.DesiredRev != stopped.DesiredRev {
		t.Fatalf("stop replay after reactivation changed result: status=%d card=%+v", resp.StatusCode, stoppedReplay)
	}
	messages, err := f.db.ListMessagesAfter(t.Context(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	spawnNotices, stopNotices := 0, 0
	for _, message := range messages {
		if message.AuthorKind != "system" {
			continue
		}
		// The read path translates the stored @agt_<id> tokens to display names; the roles stay plain text. A spawn from the pool carries
		// the pool notice ("spawned per role default: …") beside the spawn line, and a spawn the lead named itself only the spawn line.
		body := message.Body
		if strings.HasPrefix(body, "@"+lead.Slug+" spawned @"+spawned.Slug+" (reviewer)") {
			spawnNotices++
			continue
		}
		if body == "@"+lead.Slug+" (leader) stopped @"+spawned.Slug+" (reviewer)" {
			stopNotices++
		}
	}
	if spawnNotices != 1 || stopNotices != 1 {
		t.Fatalf("system notices spawn=%d stop=%d", spawnNotices, stopNotices)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(waitGuard):
		timedOut(t, "the supervisor stopping", waitGuard)
	}
}

func TestRoomMentionUsersListsAddressableHumans(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	read := func() []string {
		response := f.request("GET", "/api/rooms/"+f.room.ID+"/mention-users", nil, false)
		defer response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("mention-users %d", response.StatusCode)
		}
		var body struct {
			Logins []string `json:"logins"`
		}
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body.Logins
	}
	// The project's humans are addressable in an ordinary room even without
	// a room_member row.
	if got := read(); len(got) != 1 || got[0] != "owner" {
		t.Fatalf("project humans missing from ordinary room: %v", got)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), f.room.ID, "user", owner.ID); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 || got[0] != "owner" {
		t.Fatalf("explicit member listed twice or dropped: %v", got)
	}
	if response := f.request("GET", "/api/rooms/missing/mention-users", nil, false); response.StatusCode == 200 {
		t.Fatal("unknown room served")
	}
}

// A message in a room the agent has not joined and a message that does not exist answer the same, in status and in body, so reacting is not
// a way to find out which message ids exist elsewhere.
func TestAgentReactAnswersTheSameForAMessageItMayNotSeeAndOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_reviewer_default")
	otherRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Other task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: otherRoom.ID, AuthorKind: "system", AuthorID: "system", Body: "private task"})
	if err != nil {
		t.Fatal(err)
	}
	react := func(messageID string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPut, f.http.URL+"/api/agent/messages/"+messageID+"/reactions/"+url.PathEscape("👍"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	hiddenStatus, hiddenBody := react(hidden.ID)
	missingStatus, missingBody := react("msg_does_not_exist")
	if hiddenStatus != missingStatus || hiddenBody != missingBody {
		t.Fatalf("a hidden message answers %d %q but a missing one %d %q", hiddenStatus, hiddenBody, missingStatus, missingBody)
	}
	if hiddenStatus != http.StatusForbidden {
		t.Fatalf("status=%d", hiddenStatus)
	}
}

// Starting, pausing or stopping an agent is refused for a person who may not, and for an id that is no agent, before anything is done: both
// answer the same, so the control endpoint does not reveal which agent ids exist.
func TestAgentControlRefusesAStrangerBeforeDoingAnyWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	f.connectFakeSupervisor(t)
	_, card, _ := f.spawnRequest(t, "control", "worker")
	cookie, csrf := f.projectMember(t, "lookeronly", f.project.ID, "viewer")
	control := func(id string) (int, string) {
		resp := f.requestAs(t, cookie, csrf, "POST", "/api/agents/"+id+"/control", map[string]any{"desired": "active", "rev": card.DesiredRev})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	realStatus, realBody := control(card.ID)
	missingStatus, missingBody := control("agt_does_not_exist")
	if realStatus != http.StatusForbidden || realStatus != missingStatus || realBody != missingBody {
		t.Fatalf("an agent a viewer may not control answers %d %q but a missing one %d %q", realStatus, realBody, missingStatus, missingBody)
	}
}

// An agent other than the project's active lead that stops a worker hands the lead the end of the worker's last turn, like a person's stop
// does; the lead stopping its own worker stays silent (it did the stopping, a note would tell it only itself).
func TestAgentToolStopNoticesTheLeadUnlessTheLeadStopped(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "stoplead")
	dispatcher, dispatcherKey := f.createToolAgentNamed(t, "role_dispatcher_default", "stopdispatcher")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	worker := func(slug string) store.Agent {
		t.Helper()
		agent, _ := f.createToolAgentNamed(t, "role_worker_default", slug)
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`,
				"ses_"+agent.ID, agent.ID, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES (?,?,?,0,?,1,'normal','running',?)`,
				"trn_"+agent.ID, agent.ID, "ses_"+agent.ID, f.room.ID, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	stoppedNotes := func() int {
		t.Helper()
		var n int
		if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='worker_stopped'`, lead.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	one := worker("stopworker")
	// A worker the dispatcher owns (a person-created worker now keeps no durable
	// owner, so its stops belong to the lead): the dispatcher may stop it.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, dispatcher.ID, one.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := stoppedNotes(); got != 0 {
		t.Fatalf("a stop nobody made yet left %d notes", got)
	}
	resp := f.toolPost(t, "/api/agent/agents/"+one.ID+"/stop", dispatcherKey, "stop-by-dispatcher", map[string]any{"rev": 0})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher stop status=%d", resp.StatusCode)
	}
	if got := stoppedNotes(); got != 1 {
		t.Fatalf("the dispatcher's stop left %d worker_stopped notes for the lead, want 1", got)
	}
	two := worker("stopworker2")
	// This worker belongs to the lead from before the flow switch (its
	// durable owner is the lead), so the lead retains authority to stop it.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, lead.ID, two.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/agents/"+two.ID+"/stop", leadKey, "stop-by-lead", map[string]any{"rev": 0})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lead stop status=%d", resp.StatusCode)
	}
	if got := stoppedNotes(); got != 1 {
		t.Fatalf("the lead's own stop left %d worker_stopped notes, want none new", got)
	}
}

// seatLeadInHome moves a lead's home room to the project home, so a close of
// the task room does not pause the lead itself before its workers.
func seatLeadInHome(t *testing.T, f *fixture, leadID string) {
	t.Helper()
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.Kind == "home" {
			if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, room.ID, leadID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("no home room")
}

func TestResumeAgentToolReopensAClosedRoom(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "reopenlead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "reopenworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, filepath.Join(f.project.Folder, "reopen"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seatLeadInHome(t, f, lead.ID)
	if _, _, err := f.db.BeginRoomClose(t.Context(), f.room.ID, lead.ID, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("close failed: %v failures=%v", err, failures)
	}
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/resume", leadKey, "reopen-resume", map[string]string{"reason": "continue the task"})
	defer resp.Body.Close()
	var card store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || card.ID != worker.ID || card.Desired != "active" || card.RoomID != f.room.ID {
		t.Fatalf("resume status=%d card=%+v", resp.StatusCode, card)
	}
	room, err := f.db.RoomByID(t.Context(), f.room.ID)
	if err != nil || room.Lifecycle != "open" || room.ClosedAt != "" {
		t.Fatalf("room after resume=%+v err=%v", room, err)
	}
}

func TestResumeAgentToolRefusesARemovedRoomAndWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "goneroomlead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "goneroomworker")
	// A worker with no home room cannot rejoin anything.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET home_room_id=NULL,desired='stopped',observed='stopped' WHERE id=?`, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/resume", leadKey, "gone-room-resume", map[string]string{})
	var failure map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || failure["error"] != "invalid_transition" {
		t.Fatalf("no home room resume status=%d failure=%v", resp.StatusCode, failure)
	}

	f2 := newFixture(t)
	f2.seed()
	lead2, leadKey2 := f2.createToolAgentNamed(t, "role_leader_default", "gonetrelead")
	worker2, _ := f2.createToolAgentNamed(t, "role_worker_default", "gonetreworker")
	if err := f2.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, filepath.Join(f2.project.Folder, "gonetree"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seatLeadInHome(t, f2, lead2.ID)
	if _, _, err := f2.db.BeginRoomClose(t.Context(), f2.room.ID, lead2.ID, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f2.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("close failed: %v failures=%v", err, failures)
	}
	if err := f2.db.Tx(t.Context(), func(tx *store.Tx) error {
		// The worker sits in the room's worktree, which was removed.
		if _, err := tx.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,'abc123def456abc123def456abc123def456abc1','gone-branch','gone','removed',datetime('now'),datetime('now'))`, f2.room.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			SELECT ?,(SELECT machine_id FROM agent WHERE id=?),(SELECT canonical_path FROM checkout WHERE id='chk_tools'),'removed',datetime('now')`, f2.room.ID, worker2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f2.toolPost(t, "/api/agent/agents/"+worker2.ID+"/resume", leadKey2, "gone-tree-resume", map[string]string{})
	var treeFailure map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&treeFailure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || treeFailure["error"] != "room_worktree_removed" || treeFailure["message"] != "the room's worktree was removed, so the worker has no checkout to return to; spawn a new worker" {
		t.Fatalf("removed worktree resume status=%d failure=%v", resp.StatusCode, treeFailure)
	}
	if room, err := f2.db.RoomByID(t.Context(), f2.room.ID); err != nil || room.Lifecycle != "closed" {
		t.Fatalf("refused resume changed the room: %+v err=%v", room, err)
	}
}

// A role change only replaces the role: promoting a worker to dispatcher keeps its task-room home until it is seated in the routing
// room, and a demotion keeps whatever home it has; there is no refusal when the project has no open routing room.
func TestSetRolePromotionKeepsHome(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "rolepromoter")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "rolepromoted")
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/role", leadKey, "promote-disp", map[string]any{"role_key": "dispatcher", "rev": 0})
	var card store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || card.RoleKey != "dispatcher" {
		t.Fatalf("promotion without a routing room status=%d card=%+v", resp.StatusCode, card)
	}
	var home string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COALESCE(home_room_id,'') FROM agent WHERE id=?`, worker.ID).Scan(&home); err != nil || home != f.room.ID {
		t.Fatalf("promoted dispatcher home=%q err=%v, want the task room %q", home, err, f.room.ID)
	}
	var rev int64
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT desired_rev FROM agent WHERE id=?`, worker.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/agents/"+worker.ID+"/role", leadKey, "demote-worker", map[string]any{"role_key": "worker", "rev": rev})
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || card.RoleKey != "worker" {
		t.Fatalf("demotion status=%d card=%+v", resp.StatusCode, card)
	}
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COALESCE(home_room_id,'') FROM agent WHERE id=?`, worker.ID).Scan(&home); err != nil || home != f.room.ID {
		t.Fatalf("demoted worker home=%q err=%v, want the task room %q", home, err, f.room.ID)
	}
	_ = lead
}

// Stopping an agent that does not exist is refused as a missing agent (404
// not_found): the stop route's flow refusal never names "role or room does not
// exist", the wording the shared spawnError fallback gave the raw
// sql.ErrNoRows the store's authorization query returned.
func TestAgentToolStopOfAnUnknownAgentIsNotFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/agents/agt_missing/stop", key, "unknown-stop", map[string]int{"rev": 0})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "not_found") || strings.Contains(string(body), "role or room does not exist") {
		t.Fatalf("stop of an unknown agent: %d %s", resp.StatusCode, body)
	}
}

// The set_role route has two sql.ErrNoRows sources in the store: the target
// agent's row and the new role's row. A missing agent is 404 not_found ("agent
// not found"); a missing role keeps the shared fallback's wording, which is
// what that case means.
func TestAgentToolSetRoleOfAnUnknownAgentIsNotFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/agents/agt_missing/role", key, "unknown-role", map[string]any{"role_key": "reviewer", "rev": 0})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "not_found") || strings.Contains(string(body), "role or room does not exist") {
		t.Fatalf("set role of an unknown agent: %d %s", resp.StatusCode, body)
	}
}
