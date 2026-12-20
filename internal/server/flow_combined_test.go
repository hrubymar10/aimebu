package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestCombinedFlowAdvisorConsultRefusedForNonLeader(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "lead")
	_, dispatcherKey := f.createToolAgentNamed(t, "role_dispatcher_default", "disp")
	_, workerKey := f.createToolAgentNamed(t, "role_worker_default", "work")
	advisor, _ := f.createToolAgentNamed(t, "role_advisor_default", "adv")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE project SET team_flow_key='leader-advisor-dispatcher' WHERE id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	call := func(key, request, target string, force bool) (int, string) {
		t.Helper()
		resp := f.toolPost(t, "/api/agent/dms", key, request, map[string]any{"target_agent_id": target, "body": "please advise", "force": force})
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	for _, tc := range []struct{ name, key, request string }{
		{"dispatcher", dispatcherKey, "dm-disp"},
		{"worker", workerKey, "dm-work"},
	} {
		status, body := call(tc.key, tc.request, advisor.ID, true)
		if status != 403 || !strings.Contains(body, "only the project leader may consult the advisor; bring the question to the leader instead") {
			t.Fatalf("%s consult advisor: %d %s", tc.name, status, body)
		}
	}
	f.ownerTurn(t, lead)
	status, body := call(leadKey, "dm-lead", advisor.ID, true)
	if status != 200 {
		t.Fatalf("leader consult advisor: %d %s", status, body)
	}
}

func TestTeamSetupCombinedPreviewAndCreate(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	path := "/api/projects/" + f.project.ID + "/team-setup"
	leader := map[string]any{"machine_id": f.machineID, "tool": "fake", "variant": "test", "model": "test", "name": "lead-one"}
	dispatcher := map[string]any{"machine_id": f.machineID, "tool": "fake", "variant": "test", "model": "test", "name": "disp-one"}
	advisor := map[string]any{"machine_id": f.machineID, "tool": "fake", "variant": "test", "model": "test", "name": "adv-one"}
	body := map[string]any{"flow_key": "leader-advisor-dispatcher", "flow_rev": 0, "leader": leader, "dispatcher": dispatcher, "advisor": advisor}
	preview := f.request(http.MethodPost, path+"/preview", body, true)
	var data struct {
		Agents       []store.TeamSetupAgent `json:"agents"`
		CreatedRooms []store.Room           `json:"created_rooms"`
	}
	if err := json.NewDecoder(preview.Body).Decode(&data); err != nil {
		t.Fatal(err)
	}
	preview.Body.Close()
	if preview.StatusCode != 200 || len(data.Agents) != 3 || data.Agents[0].Role != "leader" || data.Agents[1].Role != "dispatcher" || data.Agents[2].Role != "advisor" || data.Agents[1].RoomKey != "routing" || data.Agents[2].RoomKey != "advice" {
		t.Fatalf("preview %d %+v", preview.StatusCode, data)
	}
	missingAdvisor := f.request(http.MethodPost, path+"/preview", map[string]any{"flow_key": "leader-advisor-dispatcher", "flow_rev": 0, "leader": leader, "dispatcher": dispatcher}, true)
	missingAdvisor.Body.Close()
	if missingAdvisor.StatusCode != 400 {
		t.Fatalf("missing advisor preview status=%d", missingAdvisor.StatusCode)
	}
	encoded, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+path, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "combined-setup")
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var created store.TeamSetupResult
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 201 || len(created.Agents) != 3 || created.Agents[1].Role != "dispatcher" || created.Agents[2].Role != "advisor" || created.Flow.Key != "leader-advisor-dispatcher" {
		t.Fatalf("create %d %+v", resp.StatusCode, created)
	}
}
