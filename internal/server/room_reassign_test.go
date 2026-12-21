package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (f *fixture) personReassign(t *testing.T, cookie *http.Cookie, csrf, key, roomID string, body any) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+roomID+"/reassign", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func mustBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func (f *fixture) reassignAgent(t *testing.T, roleID, slug string) (store.Agent, string) {
	t.Helper()
	ctx := t.Context()
	var agent store.Agent
	err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_reassign',?,?,'/tmp/reassign')`, f.project.ID, f.machineID); err != nil {
			return err
		}
		var err error
		agent, err = tx.CreateAgent(store.Agent{Slug: slug, ProjectID: f.project.ID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_reassign", KeyHash: "placeholder-" + slug, CreatedBy: "test"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	key, err := f.srv.Auth.IssueAgentKey(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	return agent, key
}

func latestSystemBody(t *testing.T, f *fixture, ctx context.Context, roomID string) string {
	t.Helper()
	messages, err := f.db.ListMessagesAfter(ctx, roomID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].AuthorKind == "system" {
			return messages[i].Body
		}
	}
	return ""
}

func TestPersonReassignTaskRoomOwnershipAndAuthentication(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := t.Context()
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("apply flow: %d", statusOf(resp))
	}
	resp.Body.Close()
	var routing store.Room
	var generalID string
	rooms, err := f.db.RoomsForProject(ctx, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.TeamFlowRoomKey == "routing" {
			routing = room
		}
		if room.TeamFlowRoomKey == "general" {
			generalID = room.ID
		}
	}
	dispA, dispAKey := f.flowAgent(t, "role_dispatcher_default", "dispa", "", routing)
	dispB, _ := f.reassignAgent(t, "role_dispatcher_default", "dispb")
	_, leadKey := f.reassignAgent(t, "role_leader_default", "lead")

	var task store.Room
	resp = f.toolPost(t, "/api/agent/rooms", dispAKey, "reassign-task-room", map[string]any{"title": "move me"})
	if resp.StatusCode != 201 {
		t.Fatalf("create task room: %d", statusOf(resp))
	}
	decodeInto(t, resp, &task)
	worker, _ := f.flowAgent(t, "role_worker_default", "taskworker", dispA.ID, task)
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
			VALUES ('inb_reassign_answer',?,?,?,'agent',?,'question','{}','open',?,?)`,
			f.project.ID, task.ID, worker.ID, worker.ID, dispA.ID, "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A viewer gets 403, and an agent key is not a person session: 401.
	viewerCookie, viewerCSRF := f.projectMember(t, "reassignviewer", f.project.ID, "viewer")
	resp = f.personReassign(t, viewerCookie, viewerCSRF, "viewer-reassign", task.ID, map[string]string{"dispatcher": dispB.ID})
	if resp.StatusCode != 403 {
		t.Fatalf("viewer reassign: %d", statusOf(resp))
	}
	resp.Body.Close()
	agentReq, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+task.ID+"/reassign", strings.NewReader(`{"dispatcher":"`+dispB.ID+`"}`))
	agentReq.Header.Set("Authorization", "Bearer "+leadKey)
	agentReq.Header.Set("Idempotency-Key", "agent-on-person-route")
	agentReq.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(agentReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 401 {
		t.Fatalf("agent key on person reassign: %d", statusOf(resp))
	}
	resp.Body.Close()

	// The project owner moves the room and its worker to dispB; the notice names the person.
	resp = f.personReassign(t, f.cookie, f.csrf, "owner-reassign", task.ID, map[string]string{"dispatcher": dispB.ID})
	if resp.StatusCode != 200 {
		t.Fatalf("owner reassign: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	var answer struct {
		RoomID        string   `json:"room_id"`
		Moved         int      `json:"moved"`
		MovedRoomIDs  []string `json:"moved_room_ids"`
		MovedAgentIDs []string `json:"moved_agent_ids"`
		MovedItemIDs  []string `json:"moved_item_ids"`
	}
	decodeInto(t, resp, &answer)
	if answer.Moved != 1 {
		t.Fatalf("owner reassign moved=%d; want 1", answer.Moved)
	}
	if answer.RoomID != task.ID || !slices.Equal(answer.MovedRoomIDs, []string{task.ID}) || !slices.Equal(answer.MovedAgentIDs, []string{worker.ID}) || !slices.Equal(answer.MovedItemIDs, []string{"inb_reassign_answer"}) {
		t.Fatalf("owner reassign answer = %+v; want room %s, rooms [%s], agents [%s], items [inb_reassign_answer]", answer, task.ID, task.ID, worker.ID)
	}
	card, err := f.db.AgentCardByID(ctx, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if card.AssignerAgentID != dispB.ID || card.AssignerSlug != "dispb" {
		t.Fatalf("worker owner after person reassign = %q/%q; want %s/dispb", card.AssignerAgentID, card.AssignerSlug, dispB.ID)
	}
	notice := latestSystemBody(t, f, ctx, task.ID)
	if !strings.Contains(notice, "Person owner") || !strings.Contains(notice, "dispatcher dispb") {
		t.Fatalf("reassign notice = %q; want person and target dispatcher", notice)
	}

	// The agent route works for an active lead, and a non-lead is refused with 403.
	resp = f.toolPost(t, "/api/agent/rooms/"+task.ID+"/reassign", leadKey, "lead-reassign-back", map[string]string{"dispatcher": dispA.ID})
	if resp.StatusCode != 200 {
		t.Fatalf("lead reassign: %d %s", resp.StatusCode, mustBody(t, resp))
	}
	decodeInto(t, resp, &answer)
	if answer.Moved != 1 {
		t.Fatalf("lead reassign moved=%d; want 1", answer.Moved)
	}
	if answer.RoomID != task.ID || !slices.Equal(answer.MovedRoomIDs, []string{task.ID}) || !slices.Equal(answer.MovedAgentIDs, []string{worker.ID}) || !slices.Equal(answer.MovedItemIDs, []string{"inb_reassign_answer"}) {
		t.Fatalf("lead reassign answer = %+v; want room %s, rooms [%s], agents [%s], items [inb_reassign_answer]", answer, task.ID, task.ID, worker.ID)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+task.ID+"/reassign", dispAKey, "dispatcher-not-lead", map[string]string{"dispatcher": dispB.ID})
	if resp.StatusCode != 403 {
		t.Fatalf("dispatcher reassign: %d", statusOf(resp))
	}
	resp.Body.Close()
	notice = latestSystemBody(t, f, ctx, task.ID)
	if !strings.Contains(notice, "Lead lead") || !strings.Contains(notice, "dispatcher dispa") {
		t.Fatalf("lead reassign notice = %q; want lead and target dispatcher", notice)
	}
	// The room detail exposes its owner and the live healthy dispatchers of a flow with a dispatcher.
	resp = f.request(http.MethodGet, "/api/rooms/"+task.ID, nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("room detail: %d", statusOf(resp))
	}
	var detail struct {
		AssignerAgentID string                  `json:"assigner_agent_id"`
		AssignerSlug    string                  `json:"assigner_slug"`
		HasDispatcher   bool                    `json:"has_dispatcher"`
		Dispatchers     []store.TrackDispatcher `json:"dispatchers"`
	}
	decodeInto(t, resp, &detail)
	if detail.AssignerAgentID != dispA.ID || detail.AssignerSlug != "dispa" || !detail.HasDispatcher {
		t.Fatalf("room detail owner/has_dispatcher = %q/%q/%v; want %s/dispa/true", detail.AssignerAgentID, detail.AssignerSlug, detail.HasDispatcher, dispA.ID)
	}
	if len(detail.Dispatchers) != 2 || detail.Dispatchers[0].Slug != "dispa" || detail.Dispatchers[0].Track != "routing" || detail.Dispatchers[1].Slug != "dispb" || detail.Dispatchers[1].Track != "" {
		t.Fatalf("room detail dispatchers = %+v; want dispa on routing and dispb with no track", detail.Dispatchers)
	}

	// A flow room is refused with 409 flow_room and a closed room with 409 invalid_transition.
	resp = f.personReassign(t, f.cookie, f.csrf, "flow-room-reassign", generalID, map[string]string{"dispatcher": dispB.ID})
	if resp.StatusCode != 409 || !strings.Contains(string(mustBody(t, resp)), `"flow_room"`) {
		t.Fatalf("flow room reassign: %d", resp.StatusCode)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, task.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.personReassign(t, f.cookie, f.csrf, "closed-room-reassign", task.ID, map[string]string{"dispatcher": dispB.ID})
	if resp.StatusCode != 409 || !strings.Contains(string(mustBody(t, resp)), `"invalid_transition"`) {
		t.Fatalf("closed room reassign: %d", resp.StatusCode)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='open' WHERE id=?`, task.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// dispB already holds one worker; moving the task room's worker would take it over the quota of 1.
	f.flowAgent(t, "role_worker_default", "dispbworker", dispB.ID, f.room)
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET dispatcher_worker_quota=1 WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.personReassign(t, f.cookie, f.csrf, "quota-reassign", task.ID, map[string]string{"dispatcher": dispB.ID})
	body := string(mustBody(t, resp))
	if resp.StatusCode != 429 || !strings.Contains(body, `"spawn_limit"`) || !strings.Contains(body, "worker quota") {
		t.Fatalf("quota reassign: %d %s", resp.StatusCode, body)
	}
}

func TestAgentReassignTaskRoomRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := t.Context()
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("apply flow: %d", statusOf(resp))
	}
	resp.Body.Close()
	var routing store.Room
	var generalID string
	rooms, err := f.db.RoomsForProject(ctx, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.TeamFlowRoomKey == "routing" {
			routing = room
		}
		if room.TeamFlowRoomKey == "general" {
			generalID = room.ID
		}
	}
	dispA, dispAKey := f.flowAgent(t, "role_dispatcher_default", "dispa", "", routing)
	dispB, _ := f.reassignAgent(t, "role_dispatcher_default", "dispb")
	_, leadKey := f.reassignAgent(t, "role_leader_default", "lead")

	var task store.Room
	resp = f.toolPost(t, "/api/agent/rooms", dispAKey, "agent-refusal-task-room", map[string]any{"title": "refusal task"})
	if resp.StatusCode != 201 {
		t.Fatalf("create task room: %d", statusOf(resp))
	}
	decodeInto(t, resp, &task)
	f.flowAgent(t, "role_worker_default", "taskworker", dispA.ID, task)

	// dispB already holds one worker; moving the task room's worker would take it over the quota of 1.
	f.flowAgent(t, "role_worker_default", "dispbworker", dispB.ID, f.room)
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET dispatcher_worker_quota=1 WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+task.ID+"/reassign", leadKey, "agent-quota-reassign", map[string]string{"dispatcher": dispB.ID})
	body := string(mustBody(t, resp))
	if resp.StatusCode != 429 || !strings.Contains(body, `"spawn_limit"`) || !strings.Contains(body, "worker quota") {
		t.Fatalf("agent quota reassign: %d %s", resp.StatusCode, body)
	}

	// The agent route also maps a flow room to 409 flow_room and an unknown target to 409 team_flow_rule.
	resp = f.toolPost(t, "/api/agent/rooms/"+generalID+"/reassign", leadKey, "agent-flow-room", map[string]string{"dispatcher": dispB.ID})
	if body := string(mustBody(t, resp)); resp.StatusCode != 409 || !strings.Contains(body, `"flow_room"`) {
		t.Fatalf("agent flow room reassign: %d %s", resp.StatusCode, body)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+task.ID+"/reassign", leadKey, "agent-unknown-target", map[string]string{"dispatcher": "agt_missing"})
	if body := string(mustBody(t, resp)); resp.StatusCode != 409 || !strings.Contains(body, `"team_flow_rule"`) {
		t.Fatalf("agent unknown target reassign: %d %s", resp.StatusCode, body)
	}
}
