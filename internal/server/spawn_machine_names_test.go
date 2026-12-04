package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// spawnMachineFixture adds machines to the fixture project: a mapped remote one, one that is revoked, one nobody mapped, and a mapped one
// whose name another machine shares.
func spawnMachineFixture(t *testing.T, f *fixture) (mapped, revoked, unmapped, twinA, twinB store.Machine) {
	t.Helper()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		add := func(name string, mapIt bool) (store.Machine, error) {
			m, err := tx.CreateMachine(store.Machine{Name: name, KeyHash: "key-" + name, Approved: true})
			if err == nil && mapIt {
				_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, m.ID, "/srv/"+name)
			}
			return m, err
		}
		var err error
		if mapped, err = add("mac-vm", true); err != nil {
			return err
		}
		if revoked, err = add("old-box", true); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE machine SET revoked_at='2026-01-01T00:00:00Z' WHERE id=?`, revoked.ID); err != nil {
			return err
		}
		if unmapped, err = add("secret-box", false); err != nil {
			return err
		}
		if twinA, err = add("twin", true); err != nil {
			return err
		}
		twinB, err = add("Twin", true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return
}

func TestSpawnWithAWrongMachineNamesTheMachinesItMayUse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	mapped, revoked, unmapped, _, _ := spawnMachineFixture(t, f)
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/agents", key, "wrong-machine", map[string]string{
		"room_id": f.room.ID, "role_key": "worker", "machine_id": "mch_nowhere",
	})
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var body map[string]string
	_ = json.Unmarshal(raw, &body)
	if resp.StatusCode != http.StatusNotFound || body["error"] != "machine_not_found" {
		t.Fatalf("wrong machine: %d %s", resp.StatusCode, raw)
	}
	message := body["message"]
	if !strings.HasPrefix(message, "machine 'mch_nowhere' not found; machines: ") || !strings.Contains(message, mapped.ID+" (mac-vm)") ||
		!strings.Contains(message, "(") {
		t.Fatalf("message does not name the machines: %q", message)
	}
	// Never a machine the project may not spawn on: revoked, or with no folder for the project.
	for _, hidden := range []string{revoked.ID, "old-box", unmapped.ID, "secret-box"} {
		if strings.Contains(message, hidden) {
			t.Fatalf("message leaks %q: %q", hidden, message)
		}
	}
}

func TestResolveSpawnMachineAcceptsAnUnambiguousName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	mapped, _, unmapped, twinA, twinB := spawnMachineFixture(t, f)
	resolve := func(ref string) (string, *httptest.ResponseRecorder, bool) {
		w := httptest.NewRecorder()
		ok := f.srv.resolveSpawnMachine(w, t.Context(), f.project.ID, &ref)
		return ref, w, ok
	}
	if got, _, ok := resolve("MAC-vm"); !ok || got != mapped.ID {
		t.Fatalf("name resolves to %q ok=%v, want %q", got, ok, mapped.ID)
	}
	if got, _, ok := resolve(mapped.ID); !ok || got != mapped.ID {
		t.Fatalf("id stays: %q ok=%v", got, ok)
	}
	if _, w, ok := resolve("twin"); ok || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "ambiguous_machine") ||
		!strings.Contains(w.Body.String(), twinA.ID) || !strings.Contains(w.Body.String(), twinB.ID) {
		t.Fatalf("ambiguous name: ok=%v %d %s", ok, w.Code, w.Body.String())
	}
	// A machine outside the project's list is not reachable by name, and its name is not echoed back as a candidate.
	if _, w, ok := resolve("secret-box"); ok || w.Code != http.StatusNotFound || strings.Contains(strings.SplitN(w.Body.String(), "machines:", 2)[1], "secret-box") {
		t.Fatalf("unmapped name: ok=%v %d %s", ok, w.Code, w.Body.String())
	}
	// An existing machine the list leaves out keeps the later, specific refusal instead of "not found".
	if got, _, ok := resolve(unmapped.ID); !ok || got != unmapped.ID {
		t.Fatalf("existing id passes on: %q ok=%v", got, ok)
	}
}

func TestListAgentsListsTheMachinesToWhoeverMaySpawn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	mapped, revoked, unmapped, _, _ := spawnMachineFixture(t, f)
	list := func(key string) map[string]json.RawMessage {
		resp := f.toolRequest(t, "/api/agent/agents", key)
		defer resp.Body.Close()
		var out map[string]json.RawMessage
		if resp.StatusCode != 200 {
			t.Fatalf("list_agents status=%d", resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "leadlist")
	_, workerKey := f.createToolAgentNamed(t, "role_worker_default", "workerlist")
	var machines []spawnMachineView
	raw, ok := list(leadKey)["machines"]
	if !ok {
		t.Fatal("a lead's list_agents has no machines")
	}
	if err := json.Unmarshal(raw, &machines); err != nil {
		t.Fatal(err)
	}
	ids := map[string]spawnMachineView{}
	for _, m := range machines {
		ids[m.ID] = m
	}
	if _, ok := ids[mapped.ID]; !ok || ids[mapped.ID].Name != "mac-vm" {
		t.Fatalf("mapped machine missing or wrong: %+v", machines)
	}
	hostSeen := false
	for _, m := range machines {
		hostSeen = hostSeen || m.Host
	}
	if !hostSeen {
		t.Fatalf("host machine missing: %+v", machines)
	}
	for _, id := range []string{revoked.ID, unmapped.ID} {
		if _, ok := ids[id]; ok {
			t.Fatalf("machine %s must not be listed: %+v", id, machines)
		}
	}
	if _, ok := list(workerKey)["machines"]; ok {
		t.Fatal("a worker must not get the machines key")
	}
}
