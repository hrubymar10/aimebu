package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// seedOpenCommands inserts one running and one queued run_command job of the agent, the state a stop must refuse to end silently.
func seedOpenCommands(t *testing.T, f *fixture, agentID string) {
	t.Helper()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,started_at,log_path,created_at)
			VALUES ('j_running',?,0,?,?,?,?,'go test ./...','.',3600,'running','2026-12-13T10:00:00.000000000Z',?,'2026-12-13T09:59:00.000000000Z')`,
			agentID, f.machineID, f.project.ID, f.room.ID, "red store test", "/tmp/j_running.log"); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,log_path,created_at)
			VALUES ('j_queued',?,0,?,?,?,?,'make lint','.',3600,'queued',?,'2026-12-13T10:01:00.000000000Z')`,
			agentID, f.machineID, f.project.ID, f.room.ID, "lint", "/tmp/j_queued.log")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func jobState(t *testing.T, f *fixture, jobID string) string {
	t.Helper()
	var state string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT state FROM command_job WHERE id=?`, jobID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func jobError(t *testing.T, f *fixture, jobID string) string {
	t.Helper()
	var message string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT error FROM command_job WHERE id=?`, jobID).Scan(&message); err != nil {
		t.Fatal(err)
	}
	return message
}

func agentDesired(t *testing.T, f *fixture, agentID string) string {
	t.Helper()
	card, err := f.db.AgentRuntimeByID(t.Context(), agentID)
	if err != nil {
		t.Fatal(err)
	}
	return card.Desired
}

// A stop of an agent that still has open run_command jobs is refused with 409 agent_has_running_commands naming the jobs, and the
// agent stays as it was; repeated with cancel_commands it goes through, the queued jobs are closed and the running ones are left to
// the machine's kill.
func TestToolStopRefusesWhileCommandsRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "guardlead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "guardworker")
	seedOpenCommands(t, f, worker.ID)
	stop := func(key, requestKey string, body map[string]any) (int, string) {
		resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/stop", key, requestKey, body)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	status, body := stop(leadKey, "guard-refused", map[string]any{"rev": 0})
	if status != http.StatusConflict {
		t.Fatalf("stop with open commands: %d %s", status, body)
	}
	var problem struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Error != "agent_has_running_commands" {
		t.Fatalf("error code %q", problem.Error)
	}
	if !strings.Contains(problem.Message, "j_running (red store test, running)") || !strings.Contains(problem.Message, "j_queued (lint, queued)") {
		t.Fatalf("the refusal must name the jobs: %s", problem.Message)
	}
	if desired := agentDesired(t, f, worker.ID); desired != "active" {
		t.Fatalf("the refused stop moved the agent: desired=%s", desired)
	}
	if state := jobState(t, f, "j_queued"); state != "queued" {
		t.Fatalf("the refused stop touched the queued job: %s", state)
	}
	status, body = stop(leadKey, "guard-accepted", map[string]any{"rev": 0, "cancel_commands": true})
	if status != http.StatusOK {
		t.Fatalf("stop with cancel_commands: %d %s", status, body)
	}
	if desired := agentDesired(t, f, worker.ID); desired != "stopped" {
		t.Fatalf("the accepted stop left the agent: desired=%s", desired)
	}
	if state := jobState(t, f, "j_queued"); state != "cancelled" {
		t.Fatalf("the accepted stop left the queued job: %s", state)
	}
	if reason := jobError(t, f, "j_queued"); reason != store.CommandCancelledBeforeStart {
		t.Fatalf("the queued job's closing reason: %q", reason)
	}
	if state := jobState(t, f, "j_running"); state != "running" {
		t.Fatalf("the accepted stop closed the running job itself: %s", state)
	}
}

// The person's Stop (POST /api/agents/{id}/control, the panel's route) is guarded the same way, and cancel_commands accepts it.
func TestPersonStopRefusesWhileCommandsRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "guardworker")
	seedOpenCommands(t, f, worker.ID)
	control := func(body map[string]any) (int, string) {
		resp := f.request(http.MethodPost, "/api/agents/"+worker.ID+"/control", body, true)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	status, body := control(map[string]any{"desired": "stopped", "rev": 0})
	if status != http.StatusConflict {
		t.Fatalf("person stop with open commands: %d %s", status, body)
	}
	var problem struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Error != "agent_has_running_commands" {
		t.Fatalf("error code %q", problem.Error)
	}
	if desired := agentDesired(t, f, worker.ID); desired != "active" {
		t.Fatalf("the refused stop moved the agent: desired=%s", desired)
	}
	if status, body = control(map[string]any{"desired": "stopped", "rev": 0, "cancel_commands": true}); status != http.StatusOK {
		t.Fatalf("person stop with cancel_commands: %d %s", status, body)
	}
	if desired := agentDesired(t, f, worker.ID); desired != "stopped" {
		t.Fatalf("the accepted stop left the agent: desired=%s", desired)
	}
	if state := jobState(t, f, "j_queued"); state != "cancelled" {
		t.Fatalf("the accepted stop left the queued job: %s", state)
	}
}

// A stop of an agent with no open command is untouched by the guard.
func TestStopWithoutCommandsIsUnchanged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "guardlead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "guardworker")
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/stop", leadKey, "plain-stop", map[string]any{"rev": 0})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("plain stop: %d %s", resp.StatusCode, raw)
	}
	if desired := agentDesired(t, f, worker.ID); desired != "stopped" {
		t.Fatalf("plain stop left the agent: desired=%s", desired)
	}
}

// list_commands with agent_id: a worker may list only its own jobs, an active lead or dispatcher any agent of its project, and an
// unknown id answers 404 like an unknown id does.
func TestAgentToolCommandsAcceptsAnAgentID(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// The dispatcher manages the worker it spawned; a person-spawned worker
	// (the other one below) has no durable owner and stays with the lead and
	// the people.
	dispatcher, dispatcherKey := f.createToolAgentNamed(t, "role_dispatcher_default", "guarddispatcher")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "guardworker", dispatcher.ID)
	other, otherKey := f.createToolAgentNamed(t, "role_worker_default", "otherworker")
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "guardlead")
	if _, err := f.exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	seedOpenCommands(t, f, worker.ID)
	list := func(key, query string) (int, string) {
		path := "/api/agent/commands"
		if query != "" {
			path += "?" + query
		}
		resp := f.toolRequest(t, path, key)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	if status, body := list(otherKey, "agent_id="+worker.ID); status != http.StatusForbidden {
		t.Fatalf("a worker listing another agent's commands: %d %s", status, body)
	}
	if status, body := list(workerKey, ""); status != http.StatusOK || !strings.Contains(body, `"j_running"`) || !strings.Contains(body, `"j_queued"`) {
		t.Fatalf("a worker's own list: %d %s", status, body)
	}
	if status, body := list(workerKey, "agent_id=self"); status != http.StatusOK || !strings.Contains(body, `"j_running"`) {
		t.Fatalf("agent_id=self: %d %s", status, body)
	}
	for _, key := range []string{leadKey, dispatcherKey} {
		if status, body := list(key, "agent_id="+worker.ID); status != http.StatusOK || !strings.Contains(body, `"j_queued"`) {
			t.Fatalf("manager's list of the worker's commands: %d %s", status, body)
		}
	}
	if status, _ := list(leadKey, "agent_id=agt_missing"); status != http.StatusNotFound {
		t.Fatalf("an unknown agent_id: %d", status)
	}
	_ = other
}

// The person route GET /api/agents/{id}/commands answers the open jobs to a person with room access, and an unknown agent gets the
// same 403 as one the person may not see, so the answer does not tell a stranger which agent ids exist.
func TestPersonAgentCommandsRoute(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "guardworker")
	seedOpenCommands(t, f, worker.ID)
	resp := f.request(http.MethodGet, "/api/agents/"+worker.ID+"/commands", nil, false)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("owner's list: %d %s", resp.StatusCode, raw)
	}
	var answer struct {
		Commands []map[string]any `json:"commands"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Commands) != 2 {
		t.Fatalf("the owner's list: %+v", answer.Commands)
	}
	probe := f.request(http.MethodGet, "/api/agents/agt_missing/commands", nil, false)
	defer probe.Body.Close()
	if probe.StatusCode != http.StatusForbidden {
		t.Fatalf("an unknown agent: %d", probe.StatusCode)
	}
}

// A stop the caller may not make at all answers before the commands guard reads anything: an agent of one project stopping another
// project's agent that still has an open run_command job gets the plain 403, and the answer carries none of the other project's
// command ids or labels (the guard used to run first and leak them).
func TestToolStopRefusalNamesNoForeignCommands(t *testing.T) {
	t.Parallel()
	w := newCrossWorld(t)
	code, body := w.call(true, http.MethodPost, "/api/agent/agents/"+w.p2["agent"]+"/stop", map[string]any{"rev": 0})
	if code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("a P1 agent stopping P2's agent with an open command: %d %s", code, body)
	}
	if strings.Contains(body, "cmd_") || strings.Contains(body, p2Mark+" label") {
		t.Fatalf("the refusal names the other project's commands: %s", body)
	}
}
