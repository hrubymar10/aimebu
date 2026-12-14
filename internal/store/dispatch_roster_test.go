package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

func TestDispatchContextTracksRoomRoster(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one handle this"}); err != nil {
		t.Fatal(err)
	}
	readContext := func() struct {
		YouAre         map[string]any   `json:"you_are"`
		TeamRoster     []map[string]any `json:"team_roster"`
		TeamRosterMore string           `json:"team_roster_more"`
	} {
		t.Helper()
		delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
		if err != nil || !ready {
			t.Fatalf("prepare ready=%t err=%v", ready, err)
		}
		var data struct {
			YouAre         map[string]any   `json:"you_are"`
			TeamRoster     []map[string]any `json:"team_roster"`
			TeamRosterMore string           `json:"team_roster_more"`
		}
		if err := json.Unmarshal(delivery.Context, &data); err != nil {
			t.Fatal(err)
		}
		if err := s.CancelPreparedDispatch(ctx, delivery.TurnID); err != nil {
			t.Fatal(err)
		}
		return data
	}
	first := readContext()
	if first.YouAre["id"] != one.ID || first.YouAre["name"] != one.Slug || first.YouAre["role"] != "worker" || first.YouAre["harness"] != "fake" || first.YouAre["model"] != "test" {
		t.Fatalf("self identity=%v", first.YouAre)
	}
	if len(first.TeamRoster) != 2 || first.TeamRosterMore != "" || first.TeamRoster[0]["id"] != one.ID || first.TeamRoster[1]["id"] != lead.ID || first.TeamRoster[1]["role"] != "lead" {
		t.Fatalf("initial roster=%v", first.TeamRoster)
	}
	if err := s.RemoveMember(ctx, room.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	second := readContext()
	if len(second.TeamRoster) != 1 || second.TeamRoster[0]["id"] != one.ID || second.YouAre["id"] != one.ID {
		t.Fatalf("updated roster=%v self=%v", second.TeamRoster, second.YouAre)
	}
}

func TestDispatchRosterIncludesOtherOpenRoomsOnce(t *testing.T) {
	s, project, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	other, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "second task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := s.CreateAgent(ctx, Agent{Slug: "otherpeer", ProjectID: project.ID, RoleID: one.RoleID,
		Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: one.MachineID,
		CheckoutID: one.CheckoutID, KeyHash: "otherkey", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{other.ID, one.ID}, {other.ID, peer.ID}, {room.ID, peer.ID}} {
		if err := s.AddMember(ctx, pair[0], "agent", pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one handle this"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch ready=%t err=%v", ready, err)
	}
	var data struct {
		TeamRoster []map[string]any `json:"team_roster"`
	}
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, item := range data.TeamRoster {
		if item["id"] == peer.ID {
			count++
			if item["observed"] != "idle" {
				t.Fatalf("peer state: %v", item)
			}
		}
	}
	if count != 1 {
		t.Fatalf("other-room peer appears %d times: %v", count, data.TeamRoster)
	}
}

func TestDispatchRosterExcludesOtherProjectAgentInSharedDM(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	otherProject, err := s.CreateProject(ctx, Project{Name: "second project", Folder: "/tmp/wake-other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_other_roster',?,'mch_wake','/tmp/wake-other')`, otherProject.ID); err != nil {
		t.Fatal(err)
	}
	foreign, err := s.CreateAgent(ctx, Agent{Slug: "foreignpeer", ProjectID: otherProject.ID, RoleID: one.RoleID,
		Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: one.MachineID,
		CheckoutID: "chk_other_roster", KeyHash: "foreignkey", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	chat, err := s.CreateRoom(ctx, Room{ProjectID: AgentDMProjectID, Kind: "dm", Title: "shared chat", CreatedBy: "system"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{one.ID, foreign.ID} {
		if err := s.AddMember(ctx, chat.ID, "agent", id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one report"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch ready=%t err=%v", ready, err)
	}
	var data struct {
		TeamRoster []map[string]any `json:"team_roster"`
	}
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	for _, agent := range data.TeamRoster {
		if agent["id"] == foreign.ID {
			t.Fatalf("other project's agent leaked into roster: %v", data.TeamRoster)
		}
	}
	if len(data.TeamRoster) != 2 || data.TeamRoster[0]["id"] != one.ID {
		t.Fatalf("recipient's project roster: %v", data.TeamRoster)
	}
}

func TestDispatchRosterCapsCompactEntriesSeparately(t *testing.T) {
	s, _, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		for i := 0; i < 205; i++ {
			slug := fmt.Sprintf("compact%03d", i)
			agent, err := tx.CreateAgent(Agent{Slug: slug, ProjectID: one.ProjectID, RoleID: one.RoleID,
				Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: one.MachineID,
				CheckoutID: one.CheckoutID, KeyHash: slug, CreatedBy: "owner"})
			if err != nil {
				return err
			}
			if err := tx.AddMember(room.ID, "agent", agent.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one report"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch ready=%t err=%v", ready, err)
	}
	var data struct {
		TeamRoster     []map[string]any `json:"team_roster"`
		TeamRosterMore string           `json:"team_roster_more"`
	}
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.TeamRoster) != 202 || data.TeamRosterMore != "5 more" || data.TeamRoster[0]["id"] != one.ID || data.TeamRoster[1]["id"] != lead.ID {
		t.Fatalf("roster length=%d more=%q first=%v", len(data.TeamRoster), data.TeamRosterMore, data.TeamRoster[:2])
	}
	for _, entry := range data.TeamRoster[2:] {
		if entry["observed"] != "idle" {
			t.Fatalf("noncompact entry: %v", entry)
		}
		// A compact entry is identity only: no harness, model or context.
		for _, field := range []string{"harness", "model", "context_used", "context_window"} {
			if value, present := entry[field]; present {
				t.Fatalf("compact entry carries %s: %v", field, value)
			}
		}
	}
}

func TestDispatchContextListsRestrictedMembershipAndRoutingInstructions(t *testing.T) {
	s, project, room, _, leader := wakeFixture(t)
	ctx := context.Background()
	routing, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "routing", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, routing.ID, "agent", leader.ID); err != nil {
		t.Fatal(err)
	}
	closed, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "closed task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, closed.ID, "agent", leader.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, closed.ID); err != nil {
		t.Fatal(err)
	}
	// The test asserts the reviewer staffing clause in the leader's delivery: reviewers are kept enabled here.
	if _, err := s.db.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`UPDATE agent SET role_id='role_leader_default' WHERE id='` + leader.ID + `'`,
		`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id='` + project.ID + `'`,
		`UPDATE room SET team_flow_room_key='routing',restricted=1 WHERE id='` + routing.ID + `'`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@lead please plan"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, leader.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch: %+v ready=%t err=%v", delivery, ready, err)
	}
	var contextData struct {
		RoleBody string              `json:"role_body"`
		Rooms    []map[string]string `json:"rooms"`
	}
	if err := json.Unmarshal(delivery.Context, &contextData); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range contextData.Rooms {
		if item["room_id"] == closed.ID {
			t.Fatalf("closed room in dispatch context: %+v", contextData.Rooms)
		}
		if item["room_id"] == routing.ID && item["title"] == "routing" && item["kind"] == "task" {
			found = true
		}
	}
	if !found || !strings.Contains(contextData.RoleBody, "routing ("+routing.ID+")") || !strings.Contains(contextData.RoleBody, "whether a reviewer is needed") {
		t.Fatalf("routing absent from context: %+v", contextData)
	}
}

func TestDispatcherFlowRoleGuidance(t *testing.T) {
	s, project, room, worker, dispatcher := wakeFixture(t)
	ctx := context.Background()
	// The dispatcher guidance carries the reviewer clause: reviewers are kept enabled here.
	if _, err := s.db.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id='` + project.ID + `'`,
		`UPDATE agent SET role_id='role_dispatcher_default' WHERE id='` + dispatcher.ID + `'`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one and @lead, review the task"}); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		agent Agent
		want  string
	}{{worker, "report to the agent who briefed you (normally the dispatcher) and @mention them; a handoff reaches the dispatcher."}, {dispatcher, "Add a reviewer only when the specification or leader asks"}} {
		delivery, ready, err := s.PrepareDispatch(ctx, item.agent.ID, "")
		if err != nil || !ready {
			t.Fatalf("dispatch %s: ready=%t err=%v", item.agent.ID, ready, err)
		}
		var contextData struct {
			RoleBody string `json:"role_body"`
		}
		if err := json.Unmarshal(delivery.Context, &contextData); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(contextData.RoleBody, item.want) {
			t.Fatalf("role body for %s: %q", item.agent.ID, contextData.RoleBody)
		}
	}
}

func TestDispatchContextCapsLargeRoomRoster(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO role(id,key,label,body,role_key) VALUES ('role_helper','helper','Helper','help','helper')`); err != nil {
		t.Fatal(err)
	}
	var assigningAgent, mentionedAgent, namedWorker Agent
	for i := 0; i < 23; i++ {
		slug := fmt.Sprintf("peer%02d", i)
		roleID := "role_helper"
		if i == 20 {
			slug = "worker"
			roleID = one.RoleID
		}
		agent, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: one.ProjectID, RoleID: roleID,
			Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: one.MachineID,
			CheckoutID: one.CheckoutID, KeyHash: "key", CreatedBy: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
		if i == 21 {
			assigningAgent = agent
		}
		if i == 22 {
			mentionedAgent = agent
		}
		if i == 20 {
			namedWorker = agent
		}
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: assigningAgent.ID,
		Body:              "@one coordinate with @peer22@wake, @worker, and @helper",
		AppendixPagesJSON: `[{"title":"Notes","body":"@peer19 appears only in the appendix"}]`}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
	if err != nil || !ready {
		t.Fatalf("prepare ready=%t err=%v", ready, err)
	}
	var data struct {
		YouAre         map[string]any   `json:"you_are"`
		TeamRoster     []map[string]any `json:"team_roster"`
		TeamRosterMore string           `json:"team_roster_more"`
	}
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.TeamRoster) != 25 || data.TeamRosterMore != "" || data.YouAre["id"] != one.ID {
		t.Fatalf("roster length=%d more=%q self=%v", len(data.TeamRoster), data.TeamRosterMore, data.YouAre)
	}
	want := []string{one.ID, lead.ID, assigningAgent.ID, mentionedAgent.ID, namedWorker.ID}
	for i, id := range want {
		if data.TeamRoster[i]["id"] != id {
			t.Fatalf("priority roster=%v", data.TeamRoster[:len(want)])
		}
	}
	for i := len(want); i < len(data.TeamRoster); i++ {
		if got := fmt.Sprint(data.TeamRoster[i]["name"]); got != fmt.Sprintf("peer%02d", i-len(want)) {
			t.Fatalf("remaining roster order at %d: %q", i, got)
		}
		if data.TeamRoster[i]["observed"] != "idle" {
			t.Fatalf("roster state at %d: %v", i, data.TeamRoster[i])
		}
		if i >= maxDispatchRoster {
			for _, field := range []string{"harness", "model", "context_used", "context_window"} {
				if value, present := data.TeamRoster[i][field]; present {
					t.Fatalf("compact roster entry at %d carries %s: %v", i, field, value)
				}
			}
		}
	}
	if data.TeamRoster[4]["id"] != namedWorker.ID || data.TeamRoster[4]["observed"] != "idle" {
		t.Fatalf("idle worker missing from roster: %v", data.TeamRoster)
	}
}

func TestDispatchContextListsOpenAsksAndCards(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one handle this"}); err != nil {
		t.Fatal(err)
	}
	// An explicit ask and an attention card of the agent's own; a card message carries a number, so give the asks one too.
	askMsg, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "Which region?"})
	if err != nil {
		t.Fatal(err)
	}
	cardMsg, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "Pick a color", NeedsAttention: true, ProposedAnswersJSON: `["red","blue"]`})
	if err != nil {
		t.Fatal(err)
	}
	options, _ := json.Marshal(map[string]any{"text": "Which region?"})
	cardOptions, _ := json.Marshal(map[string]any{"text": "Pick a color", "attention": true})
	for _, seed := range []struct{ id, messageID, kind, options string }{
		{"inb_ctxask", askMsg.ID, "question", string(options)},
		{"inb_ctxcard", cardMsg.ID, "question", string(cardOptions)},
	} {
		if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
			VALUES (?,?,?,?,?,'agent',?,?,?,?)`, seed.id, one.ProjectID, room.ID, seed.messageID, one.ID, one.ID, seed.kind, seed.options, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
	if err != nil || !ready {
		t.Fatalf("prepare ready=%t err=%v", ready, err)
	}
	defer s.CancelPreparedDispatch(ctx, delivery.TurnID)
	var data struct {
		OpenAsks []struct {
			No   int64  `json:"no"`
			Room string `json:"room"`
			Kind string `json:"kind"`
			Age  string `json:"age"`
			Text string `json:"text"`
		} `json:"open_asks"`
	}
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.OpenAsks) != 2 {
		t.Fatalf("open_asks=%+v", data.OpenAsks)
	}
	// Newest first: the card precedes the ask.
	if data.OpenAsks[0].No != cardMsg.No || data.OpenAsks[0].Text != "Pick a color" || data.OpenAsks[0].Room != room.ID || data.OpenAsks[0].Kind != "attention card" {
		t.Fatalf("card entry=%+v", data.OpenAsks[0])
	}
	if data.OpenAsks[1].No != askMsg.No || data.OpenAsks[1].Text != "Which region?" || data.OpenAsks[1].Kind != "attention card" {
		t.Fatalf("ask entry=%+v", data.OpenAsks[1])
	}
	if data.OpenAsks[0].Age == "" || data.OpenAsks[0].Kind == "" {
		t.Fatalf("age/kind missing: %+v", data.OpenAsks[0])
	}
}

// The turn context carries, per detailed roster entry, the context of that agent's latest complete usage report: context_used and
// context_window in tokens, null when the agent has no complete report in its current generation. It is the same record the agent
// card and list_agents read (latestUsageJoin), so a recipient reads how close a peer is to its next compaction from the roster
// alone. A compact overflow entry stays identity only, which is what bounds the turn payload.
func TestDispatchContextCarriesEachAgentsLatestContext(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	const stamp = "2026-01-01T00:00:00.000000000Z"
	// The usage record is read through the turn's generation, so it belongs to the lead's own generation-0 session: reuse the one the
	// fixture already opened for it, and open one only when there is none (session.agent_id+generation is unique).
	sessionID := "ses_roster_ctx"
	var existing string
	switch err := s.db.QueryRow(`SELECT id FROM session WHERE agent_id=? AND generation=0`, lead.ID).Scan(&existing); {
	case err == nil:
		sessionID = existing
	case errors.Is(err, sql.ErrNoRows):
		if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, sessionID, lead.ID, stamp); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at)
		VALUES ('trn_roster_ctx',?,?,0,?,1,'normal','exited',?)`, lead.ID, sessionID, room.ID, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,context_used,context_window,compaction_threshold,source,partial,created_at)
		VALUES ('use_roster_ctx','evt_roster_ctx','trn_roster_ctx',?,?,?,120000,200000,160000,'measured',0,?)`, lead.ID, room.ID, project.ID, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one handle this"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
	if err != nil || !ready {
		t.Fatalf("prepare ready=%t err=%v", ready, err)
	}
	var data struct {
		YouAre     map[string]any   `json:"you_are"`
		TeamRoster []map[string]any `json:"team_roster"`
	}
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	// token reads a context field: nil when the entry says null, fatal when the field is missing from a detailed entry.
	token := func(entry map[string]any, field string) *float64 {
		t.Helper()
		raw, present := entry[field]
		if !present {
			t.Fatalf("%s is missing from %v", field, entry)
		}
		if raw == nil {
			return nil
		}
		value, ok := raw.(float64)
		if !ok {
			t.Fatalf("%s is %T (%v), want a number or null", field, raw, raw)
		}
		return &value
	}
	var leadEntry, selfEntry map[string]any
	for _, entry := range data.TeamRoster {
		switch entry["id"] {
		case lead.ID:
			leadEntry = entry
		case one.ID:
			selfEntry = entry
		}
	}
	if leadEntry == nil || selfEntry == nil {
		t.Fatalf("roster is missing an entry: %v", data.TeamRoster)
	}
	if got := token(leadEntry, "context_used"); got == nil || *got != 120000 {
		t.Fatalf("peer context_used=%v", got)
	}
	if got := token(leadEntry, "context_window"); got == nil || *got != 200000 {
		t.Fatalf("peer context_window=%v", got)
	}
	// The recipient has no usage report of its own: unknown, which the roster says with null rather than 0.
	if got := token(selfEntry, "context_used"); got != nil {
		t.Fatalf("self context_used=%v", *got)
	}
	if got := token(data.YouAre, "context_window"); got != nil {
		t.Fatalf("you_are context_window=%v", *got)
	}
}
