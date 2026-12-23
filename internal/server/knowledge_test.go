package server

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (f *fixture) startMemoryTurn(t *testing.T, agent store.Agent) {
	t.Helper()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_memory_fixture',?,0,'fresh_with_history','now')`, agent.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES ('trn_memory_fixture',?,'ses_memory_fixture',0,?,1,'normal','running','now')`, agent.ID, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAgentMemoryListDisabledProject(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")

	// Project memory starts disabled; a read-only list must still answer.
	resp := f.toolRequest(t, "/api/agent/memory?scope=project", key)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 for a project list while memory is disabled, got %d", resp.StatusCode)
	}
	var result struct {
		Records              []store.KnowledgeRecord `json:"records"`
		ProjectMemoryEnabled bool                    `json:"project_memory_enabled"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Records) != 0 {
		t.Fatalf("expected no records, got %+v", result.Records)
	}
	if result.ProjectMemoryEnabled {
		t.Fatal("expected project_memory_enabled false")
	}
}

func TestAgentMemoryScopeKey(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	// Global scopes list only in a memory-enabled project, as before this change.
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// The shared notes scope is global for every project: an omitted scope_key means global.
	resp = f.toolRequest(t, "/api/agent/memory?scope=agent_shared_notes", key)
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 for agent_shared_notes without scope_key, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolRequest(t, "/api/agent/memory?scope=agent_shared_notes&scope_key=global", key)
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 for agent_shared_notes with scope_key=global, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// A profile names its person: without the usr_ id the refusal says so.
	resp = f.toolRequest(t, "/api/agent/memory?scope=user_profile", key)
	if resp.StatusCode != 409 {
		t.Fatalf("expected 409 for user_profile without scope_key, got %d", resp.StatusCode)
	}
	var failure map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if failure["error"] != "invalid_scope" || !strings.Contains(failure["message"], "usr_") {
		t.Fatalf("expected invalid_scope naming the person's usr_ id, got %+v", failure)
	}
}

func TestAgentMemoryListForeignProject(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// A scope_key naming another project must never be answered with the caller's own project.
	resp = f.toolRequest(t, "/api/agent/memory?scope=project&scope_key=prj_otherproject", key)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 for a foreign project scope_key, got %d", resp.StatusCode)
	}
	var failure map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if failure["error"] != "forbidden" {
		t.Fatalf("expected forbidden, got %+v", failure)
	}
}

func TestKnowledgeAPIAndAgentToolScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	f.startMemoryTurn(t, agent)
	projectPath := "/api/projects/" + f.project.ID + "/memory"
	resp := f.request("GET", projectPath, nil, false)
	var listing struct {
		Enabled bool                    `json:"enabled"`
		Records []store.KnowledgeRecord `json:"records"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || listing.Enabled || len(listing.Records) != 0 {
		t.Fatalf("default listing: %d %+v", resp.StatusCode, listing)
	}
	resp = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "project", "body": "durable fact"})
	if resp.StatusCode != 409 {
		t.Fatalf("agent memory while off: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "project", "body": "durable fact"})
	if resp.StatusCode != 201 {
		t.Fatalf("agent project fact: %d", resp.StatusCode)
	}
	var fact store.KnowledgeRecord
	if err := json.NewDecoder(resp.Body).Decode(&fact); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if fact.AuthorID != agent.ID || fact.Rev != 1 {
		t.Fatalf("fact: %+v", fact)
	}
	resp = f.request("PUT", projectPath+"/"+fact.ID, map[string]any{"body": "revised fact", "rev": 1}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("update fact: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request("PUT", projectPath+"/"+fact.ID, map[string]any{"body": "stale", "rev": 1}, true)
	if resp.StatusCode != 409 {
		t.Fatalf("stale fact: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "task", "room_id": f.room.ID, "body": "task detail"})
	if resp.StatusCode != 201 {
		t.Fatalf("agent task note: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolRequest(t, "/api/agent/recall?query=task%20detail", key)
	if resp.StatusCode != 200 {
		t.Fatalf("agent recall: %d", resp.StatusCode)
	}
	var recall struct {
		Results []store.KnowledgeHit `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&recall); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(recall.Results) != 1 || recall.Results[0].Source != "task_note" {
		t.Fatalf("recall: %+v", recall.Results)
	}
	resp = f.request("DELETE", projectPath+"/"+fact.ID+"?rev=2", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("delete fact: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestMemoryRemoveResponse(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	f.startMemoryTurn(t, agent)
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "project", "body": "fact to delete"})
	if resp.StatusCode != 201 {
		t.Fatalf("add fact: %d", resp.StatusCode)
	}
	var fact store.KnowledgeRecord
	if err := json.NewDecoder(resp.Body).Decode(&fact); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	req, err := http.NewRequest(http.MethodDelete, f.http.URL+"/api/agent/memory/"+fact.ID+"?scope=project&rev=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("remove fact: %d", resp.StatusCode)
	}
	// The answer is the record itself, flat, marked inactive and deleted: no wrapper key, so callers reading the record fields keep working.
	var answer map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	if answer["id"] != fact.ID {
		t.Fatalf("expected the record flat with id %s, got %+v", fact.ID, answer["id"])
	}
	if body, _ := answer["body"].(string); body != "fact to delete" {
		t.Fatalf("expected the record body flat, got %+v", answer["body"])
	}
	if active, ok := answer["active"].(bool); !ok || active {
		t.Fatalf("expected active false, got %+v", answer["active"])
	}
	if deleted, ok := answer["deleted"].(bool); !ok || !deleted {
		t.Fatalf("expected deleted true, got %+v", answer["deleted"])
	}
	if _, wrapped := answer["record"]; wrapped {
		t.Fatalf("expected no record wrapper, got key record in %+v", answer)
	}
}

func TestAgentMemoryRecordScopesStayOnBase(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	f.startMemoryTurn(t, agent)
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "project", "body": "fact for the write routes"})
	if resp.StatusCode != 201 {
		t.Fatalf("add fact: %d", resp.StatusCode)
	}
	var fact store.KnowledgeRecord
	if err := json.NewDecoder(resp.Body).Decode(&fact); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// The write routes keep the base scope rules: a project scope_key is ignored and the caller's own project is acted on.
	req, err := http.NewRequest(http.MethodPut, f.http.URL+"/api/agent/memory/"+fact.ID+"?scope=project&scope_key=prj_anotherproject", bytes.NewReader([]byte(`{"body":"revised regardless of the scope_key","rev":1}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 for a PUT with a foreign project scope_key, got %d", resp.StatusCode)
	}
	var revised store.KnowledgeRecord
	if err := json.NewDecoder(resp.Body).Decode(&revised); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if revised.Body != "revised regardless of the scope_key" || revised.Rev != 2 || revised.ScopeID != f.project.ID {
		t.Fatalf("expected the caller's own project record revised, got %+v", revised)
	}

	req, err = http.NewRequest(http.MethodDelete, f.http.URL+"/api/agent/memory/"+fact.ID+"?scope=project&scope_key=prj_anotherproject&rev=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 for a DELETE with a foreign project scope_key, got %d", resp.StatusCode)
	}
	var removed map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&removed); err != nil {
		t.Fatal(err)
	}
	if removed["id"] != fact.ID || removed["active"] != false || removed["deleted"] != true {
		t.Fatalf("expected the caller's own project record removed, got %+v", removed)
	}

	// A profile write without its person's usr_ id keeps the base refusal, wording included.
	req, err = http.NewRequest(http.MethodPut, f.http.URL+"/api/agent/memory/knw_x?scope=user_profile", bytes.NewReader([]byte(`{"body":"x","rev":1}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var failure map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure["error"] != "invalid_scope" || failure["message"] != "knowledge scope must be a project or task room" {
		t.Fatalf("expected the base 409 invalid_scope refusal, got %d %+v", resp.StatusCode, failure)
	}

	// A shared-notes write without a scope_key keeps the base refusal too; no default applies on a write.
	req, err = http.NewRequest(http.MethodDelete, f.http.URL+"/api/agent/memory/knw_y?scope=agent_shared_notes&rev=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure["error"] != "invalid_scope" || failure["message"] != "knowledge scope must be a project or task room" {
		t.Fatalf("expected the base 409 invalid_scope refusal, got %d %+v", resp.StatusCode, failure)
	}
}

func TestKnowledgeAgentCannotWriteUnjoinedTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	f.startMemoryTurn(t, agent)
	resp := f.request("POST", "/api/projects/"+f.project.ID+"/rooms", map[string]string{"title": "private task"}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("create room: %d", resp.StatusCode)
	}
	var other store.Room
	if err := json.NewDecoder(resp.Body).Decode(&other); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	data, _ := json.Marshal(map[string]string{"scope": "task", "room_id": other.ID, "body": "unjoined"})
	req, _ := http.NewRequest("POST", f.http.URL+"/api/agent/memory", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("unjoined task write: %d", resp.StatusCode)
	}
}

func TestAgentMemoryCurationAndRoomOverrideAPI(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	f.startMemoryTurn(t, agent)
	resp := f.toolRequest(t, "/api/agent/recall?query=fact", key)
	if resp.StatusCode != 409 {
		t.Fatalf("disabled recall: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("enable: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "project", "body": "durable fact"})
	if resp.StatusCode != 201 {
		t.Fatalf("add: %d", resp.StatusCode)
	}
	var fact store.KnowledgeRecord
	if err := json.NewDecoder(resp.Body).Decode(&fact); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp = f.toolRequest(t, "/api/agent/memory?scope=project", key)
	var listing struct {
		Records []store.KnowledgeRecord `json:"records"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(listing.Records) != 1 {
		t.Fatalf("list: %d %+v", resp.StatusCode, listing)
	}
	call := func(method, path string, body any) *http.Response {
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		req, err := http.NewRequest(method, f.http.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		out, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	path := "/api/agent/memory/" + fact.ID + "?scope=project"
	resp = call("PUT", path, map[string]any{"body": "revised fact", "rev": 1})
	if resp.StatusCode != 200 {
		t.Fatalf("update: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = call("PUT", path, map[string]any{"body": "stale", "rev": 1})
	var stale struct {
		Error   string                `json:"error"`
		Current store.KnowledgeRecord `json:"current"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stale); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || stale.Error != "stale_rev" || stale.Current.Rev != 2 {
		t.Fatalf("stale: %d %+v", resp.StatusCode, stale)
	}
	resp = call("DELETE", path+"&rev=2", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("remove: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request("PUT", "/api/rooms/"+f.room.ID+"/memory-enabled", map[string]any{"enabled": false}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("room off: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request("GET", "/api/rooms/"+f.room.ID, nil, false)
	var room store.Room
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if room.MemoryEnabled == nil || *room.MemoryEnabled {
		t.Fatalf("room setting: %+v", room)
	}
	resp = f.request("PUT", "/api/rooms/"+f.room.ID+"/memory-enabled", map[string]any{}, true)
	if resp.StatusCode != 400 {
		t.Fatalf("missing enabled: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request("GET", "/api/rooms/"+f.room.ID, nil, false)
	room = store.Room{}
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if room.MemoryEnabled == nil || *room.MemoryEnabled {
		t.Fatalf("missing field changed override: %+v", room)
	}
	resp = f.request("PUT", "/api/rooms/"+f.room.ID+"/memory-enabled", map[string]any{"enabled": nil}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("explicit null: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request("GET", "/api/rooms/"+f.room.ID, nil, false)
	room = store.Room{}
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if room.MemoryEnabled != nil {
		t.Fatalf("null did not clear override: %+v", room)
	}
}

func TestAgentMemoryStaleRevHidesOtherAgentsPendingState(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	author, authorKey := f.createToolAgentNamed(t, "role_worker_default", "memory-author")
	peer, peerKey := f.createToolAgentNamed(t, "role_worker_default", "memory-peer")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		for _, seat := range []struct{ session, agent string }{{"ses_stale_author", author.ID}, {"ses_stale_peer", peer.ID}} {
			if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','now')`, seat.session, seat.agent); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES (?,?,?,0,?,1,'normal','running','now')`, "trn_"+seat.session, seat.agent, seat.session, f.room.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	// The author proposes a profile note for a project member and the owner approves it.
	resp = f.toolPost(t, "/api/agent/memory", authorKey, "", map[string]string{"scope": "user_profile", "scope_key": owner.ID, "body": "accepted note"})
	if resp.StatusCode != 201 {
		t.Fatalf("propose note: %d", resp.StatusCode)
	}
	var note store.KnowledgeRecord
	if err := json.NewDecoder(resp.Body).Decode(&note); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp = f.request("POST", "/api/global-memory/user_profile/"+note.ID+"/review?scope_key="+owner.ID, map[string]any{"action": "approve", "rev": note.Rev}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("approve note: %d", resp.StatusCode)
	}
	// The approval bumps the revision once; the author leaves a pending update from its running turn's room.
	put := func(key, path string, body any) *http.Response {
		t.Helper()
		data, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPut, f.http.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		out, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	resp = put(authorKey, "/api/agent/memory/"+note.ID+"?scope=user_profile&scope_key="+owner.ID, map[string]any{"rev": note.Rev + 1, "body": "proposed top-up"})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("pending update: %d", resp.StatusCode)
	}
	// A second agent revises the note against a stale revision. The stale answer must show only the
	// agent-visible accepted record: the other agent's proposed text, waiting action and proposal
	// room are not the revising agent's to read.
	resp = put(peerKey, "/api/agent/memory/"+note.ID+"?scope=user_profile&scope_key="+owner.ID, map[string]any{"rev": 1, "body": "peer text"})
	if resp.StatusCode != 409 {
		t.Fatalf("stale update: %d", resp.StatusCode)
	}
	var stale struct {
		Error   string                `json:"error"`
		Current store.KnowledgeRecord `json:"current"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stale); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if stale.Error != "stale_rev" {
		t.Fatalf("stale: %+v", stale)
	}
	if stale.Current.Body != "accepted note" || stale.Current.PendingAction != "" || stale.Current.ApprovedBody != "" || stale.Current.ProposalRoomID != "" {
		t.Fatalf("stale answer leaks the waiting proposal: %+v", stale.Current)
	}
}

func TestAgentMemoryStaleRevWaitingAddAnswersPlainStale(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	author, authorKey := f.createToolAgentNamed(t, "role_worker_default", "memory-author")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		for _, seat := range []struct{ session, agent string }{{"ses_wait_author", author.ID}} {
			if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','now')`, seat.session, seat.agent); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES (?,?,?,0,?,1,'normal','running','now')`, "trn_"+seat.session, seat.agent, seat.session, f.room.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	// The author proposes a profile note that no one approves, so the record stays a waiting add
	// with no accepted version at all. A waiting add belongs to its author: another agent's write
	// to it is refused before the stale check, so the author is the one whose stale revision can
	// reach the waiting-add answer.
	resp = f.toolPost(t, "/api/agent/memory", authorKey, "", map[string]string{"scope": "user_profile", "scope_key": owner.ID, "body": "waiting add"})
	if resp.StatusCode != 201 {
		t.Fatalf("propose note: %d", resp.StatusCode)
	}
	var note store.KnowledgeRecord
	if err := json.NewDecoder(resp.Body).Decode(&note); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	put := func(key, path string, body any) *http.Response {
		t.Helper()
		data, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPut, f.http.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		out, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The author revises the waiting add against a stale revision. There is no accepted version
	// to answer with, so the answer is the plain stale error without a current record.
	resp = put(authorKey, "/api/agent/memory/"+note.ID+"?scope=user_profile&scope_key="+owner.ID, map[string]any{"rev": note.Rev + 1, "body": "revised add"})
	if resp.StatusCode != 409 {
		t.Fatalf("stale update: %d", resp.StatusCode)
	}
	var stale struct {
		Error   string          `json:"error"`
		Current json.RawMessage `json:"current"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stale); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if stale.Error != "stale_rev" {
		t.Fatalf("stale: %q", stale.Error)
	}
	if len(stale.Current) != 0 {
		t.Fatalf("stale answer carries a current record for a waiting add: %s", stale.Current)
	}
}

func TestGlobalMemoryListHidesProposalRoomFromNonReviewers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, _ := f.createToolAgent(t, "role_worker_default")
	targetCookie, targetCSRF := registerSecondUser(t, f, "profiletarget")
	memberCookie, memberCSRF := registerSecondUser(t, f, "plainmember")
	target, err := f.db.UserByLogin(t.Context(), "profiletarget")
	if err != nil {
		t.Fatal(err)
	}
	member, err := f.db.UserByLogin(t.Context(), "plainmember")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'viewer'),(?,?,'viewer')`, f.project.ID, target.ID, f.project.ID, member.ID)
		if err != nil {
			return err
		}
		return tx.AddMember(f.room.ID, "user", member.ID)
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("enable memory: %d", resp.StatusCode)
	}
	// The installation owner curates the target's accepted profile note (a plain member cannot),
	// then an agent proposes an update on it from the shared task room.
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	note, err := f.db.ManageGlobalKnowledge(t.Context(), "user_profile", target.ID, f.project.ID, "user", owner.ID, "", 0, "accepted note", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ManageGlobalKnowledgeWithSource(t.Context(), "user_profile", target.ID, f.project.ID, "agent", agent.ID, note.ID, note.Rev, "proposed top-up", false, "", f.room.ID); err != nil {
		t.Fatal(err)
	}
	// A fellow member who can see the calling room but may not review lists the profiles: the
	// waiting state is hidden from them, and the proposal room must be hidden with it. The target
	// still sees their own waiting proposal with its room, because they may review it.
	for _, who := range []struct {
		cookie   *http.Cookie
		csrf     string
		name     string
		wantRoom bool
	}{
		{memberCookie, memberCSRF, "member", false},
		{targetCookie, targetCSRF, "target", true},
	} {
		resp = userRequest(t, f, who.cookie, who.csrf, "GET", "/api/global-memory/user_profile", nil)
		if resp.StatusCode != 200 {
			t.Fatalf("%s list: %d", who.name, resp.StatusCode)
		}
		var listing struct {
			Records []store.KnowledgeRecord `json:"records"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		var shown *store.KnowledgeRecord
		for i := range listing.Records {
			if listing.Records[i].ID == note.ID {
				shown = &listing.Records[i]
			}
		}
		if shown == nil {
			t.Fatalf("%s list misses the note: %+v", who.name, listing.Records)
		}
		if who.wantRoom {
			if shown.PendingAction == "" || shown.ProposalRoomID == "" || shown.ProposalRoomTitle == "" {
				t.Fatalf("%s list must keep the reviewable proposal: %+v", who.name, shown)
			}
			continue
		}
		if shown.PendingAction != "" || shown.ApprovedBody != "" || shown.ProposalRoomID != "" || shown.ProposalRoomTitle != "" {
			t.Fatalf("%s list leaks the waiting proposal: %+v", who.name, shown)
		}
	}
}
