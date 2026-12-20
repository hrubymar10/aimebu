package server

import (
	"database/sql"
	"net/http"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestAgentToolAddsExistingAgentToTaskRoomOnceWithoutWake(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgentNamed(t, "role_leader_default", "joinlead")
	target, _ := f.createToolAgentNamed(t, "role_worker_default", "joinworker")
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "review", CreatedBy: lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/agent/rooms/" + room.ID + "/agents"
	for i, wantJoined := range []bool{true, false} {
		resp := f.toolPost(t, path, key, "join-once", map[string]string{"agent_id": target.ID})
		var result struct {
			Agent  store.AgentCard `json:"agent"`
			Joined bool            `json:"joined"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || result.Agent.ID != target.ID || result.Joined != wantJoined {
			t.Fatalf("call %d: status %d result %+v", i, resp.StatusCode, result)
		}
	}
	messages, err := f.db.ListMessagesLatest(t.Context(), room.ID, 10)
	if err != nil || len(messages) != 1 || messages[0].AuthorKind != "system" || messages[0].Body != "joinlead added joinworker to this task room." {
		t.Fatalf("notice: %+v, %v", messages, err)
	}
	if _, err := f.db.NoteForAgentMessage(t.Context(), target.ID, messages[0].ID); err != sql.ErrNoRows {
		t.Fatalf("join notice woke target: %v", err)
	}
	dispatcher, dispatcherKey := f.createToolAgentNamed(t, "role_dispatcher_default", "joindispatcher")
	secondTarget, _ := f.createToolAgentNamed(t, "role_reviewer_default", "joinreviewer")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET created_by=?,assigner_agent_id=? WHERE id=?`, dispatcher.ID, dispatcher.ID, secondTarget.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	secondRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "second review", CreatedBy: dispatcher.ID})
	if err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/rooms/"+secondRoom.ID+"/agents", dispatcherKey, "join-dispatcher", map[string]string{"agent_id": secondTarget.ID})
	defer resp.Body.Close()
	var result struct {
		Joined bool `json:"joined"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !result.Joined {
		t.Fatalf("dispatcher join: status %d result %+v", resp.StatusCode, result)
	}
}

func TestAgentToolJoinMakesExistingAutoMembershipOrdinary(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgentNamed(t, "role_leader_default", "joinlead")
	target, _ := f.createToolAgentNamed(t, "role_worker_default", "joinworker")
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "review", CreatedBy: lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if err := tx.AddMember(room.ID, "agent", target.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE room_member SET auto=1 WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, room.ID, target.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/rooms/"+room.ID+"/agents", key, "join-auto", map[string]string{"agent_id": target.ID})
	defer resp.Body.Close()
	var result struct {
		Agent  store.AgentCard `json:"agent"`
		Joined bool            `json:"joined"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || result.Agent.ID != target.ID || result.Joined {
		t.Fatalf("auto member join: status %d result %+v", resp.StatusCode, result)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var auto int
		rows, err := tx.QueryContextRows(`SELECT auto FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, room.ID, target.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("existing membership missing")
		}
		if err := rows.Scan(&auto); err != nil {
			return err
		}
		if auto != 0 {
			t.Errorf("existing membership remains automatic: auto=%d", auto)
		}
		eventRows, err := tx.QueryContextRows(`SELECT COUNT(*) FROM event WHERE room_id=? AND kind='room_member_joined'`, room.ID)
		if err != nil {
			return err
		}
		defer eventRows.Close()
		if !eventRows.Next() {
			t.Fatal("member-join event count missing")
		}
		var events int
		if err := eventRows.Scan(&events); err != nil {
			return err
		}
		if events != 1 {
			t.Errorf("promotion emitted another member-join event: count=%d", events)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	messages, err := f.db.ListMessagesLatest(t.Context(), room.ID, 10)
	if err != nil || len(messages) != 0 {
		t.Fatalf("promotion added notice: %+v, %v", messages, err)
	}
}

func TestAgentToolJoinRefusesInvalidCallerRoomAndTarget(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "joinlead")
	_, workerKey := f.createToolAgentNamed(t, "role_worker_default", "joinworker")
	_, reviewerKey := f.createToolAgentNamed(t, "role_reviewer_default", "joinreviewer")
	target, _ := f.createToolAgentNamed(t, "role_worker_default", "jointarget")
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "review", CreatedBy: lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/agent/rooms/" + room.ID + "/agents"
	check := func(path, key, agentID string, status int, code string) {
		t.Helper()
		resp := f.toolPost(t, path, key, "join-refuse", map[string]string{"agent_id": agentID})
		var result struct {
			Error string `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != status || result.Error != code {
			t.Fatalf("%s %s: status %d code %q, want %d %q", path, agentID, resp.StatusCode, result.Error, status, code)
		}
	}
	check(path, workerKey, target.ID, 403, "forbidden")
	check(path, reviewerKey, target.ID, 403, "forbidden")
	check("/api/agent/rooms/room_missing/agents", leadKey, target.ID, 404, "room_not_found")
	check(path, leadKey, "agt_missing", 404, "agent_not_found")
	foreign, err := f.db.CreateProject(t.Context(), store.Project{Name: "foreign", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	foreignRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: foreign.ID, Kind: "task", Title: "foreign", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var foreignAgent store.Agent
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_join_foreign',?,?,'/tmp/join-foreign')`, foreign.ID, f.machineID); err != nil {
			return err
		}
		var err error
		foreignAgent, err = tx.CreateAgent(store.Agent{Slug: "foreignworker", ProjectID: foreign.ID, RoleID: "role_worker_default", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_join_foreign", KeyHash: "placeholder", CreatedBy: "test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("/api/agent/rooms/"+foreignRoom.ID+"/agents", leadKey, target.ID, 404, "room_not_found")
	check(path, leadKey, foreignAgent.ID, 404, "agent_not_found")
	var dm store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		dm, _, err = tx.OpenAgentDM(lead.ID, target.ID, lead.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("/api/agent/rooms/"+dm.ID+"/agents", leadKey, target.ID, 409, "invalid_kind")
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rooms {
		if r.Kind == "home" {
			check("/api/agent/rooms/"+r.ID+"/agents", leadKey, target.ID, 409, "invalid_kind")
			break
		}
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(path, leadKey, target.ID, 409, "room_closed")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='open' WHERE id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, target.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(path, leadKey, target.ID, 409, "agent_stopped")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='active',revoked_at='2026-01-01T00:00:00Z' WHERE id=?`, target.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(path, leadKey, target.ID, 409, "agent_stopped")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET revoked_at=NULL WHERE id=?`, target.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE room SET team_flow_room_key='routing' WHERE id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(path, leadKey, target.ID, 409, "team_flow_rule")
	messages, err := f.db.ListMessagesLatest(t.Context(), room.ID, 10)
	if err != nil || len(messages) != 0 {
		t.Fatalf("refusal changed room history: %+v, %v", messages, err)
	}
	cards, err := f.db.AgentCardsForRoom(t.Context(), room.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, card := range cards {
		if card.ID == target.ID {
			t.Fatalf("refusal joined target: %+v", card)
		}
	}
}
