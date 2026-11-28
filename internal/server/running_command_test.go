package server

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A running long command (run_command) counts as work everywhere a person looks: the room list reports the room working with
// the command named, the room's agent cards and the member list carry it on the agent (and "finished, not yet seen" stays down
// while it runs), and a command on the host machine shows its place in the shared test queue, read from its log tail.
func TestRunningCommandCountsAsWork(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	status, card, raw := f.spawnRequest(t, "running-command", "worker")
	if status != 201 {
		t.Fatalf("spawn: %d %v", status, raw)
	}
	// A log tail whose last line is the shared test lock's wait line, as scripts/test-lock.sh prints it.
	log := filepath.Join(t.TempDir(), "job.log")
	if err := os.WriteFile(log, []byte("building ./...\nok \texample.test/pkg 0.4s\nwaiting for the test lock (position 4, held by go test ./internal/store since 2026-11-28T11:47:03Z)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,started_at,log_path,created_at)
			VALUES ('j_run',?,0,?,?,?,?,'go test ./...','.',3600,'running','2026-11-28T11:47:00.000000000Z',?,'2026-11-28T11:46:00.000000000Z')`,
			card.ID, card.MachineID, f.project.ID, f.room.ID, "red store test", log)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	roomView := func() (working bool, agents int, commands []map[string]any) {
		t.Helper()
		resp := f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/rooms", nil, false)
		defer resp.Body.Close()
		var rooms []struct {
			ID              string           `json:"id"`
			Working         bool             `json:"working"`
			WorkingAgents   int              `json:"working_agents"`
			RunningCommands []map[string]any `json:"running_commands"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&rooms); err != nil {
			t.Fatal(err)
		}
		for _, r := range rooms {
			if r.ID == f.room.ID {
				return r.Working, r.WorkingAgents, r.RunningCommands
			}
		}
		t.Fatal("the room is not in the list")
		return
	}
	working, agents, commands := roomView()
	if !working || agents != 1 {
		t.Fatalf("a running command does not count as work: working=%v agents=%d", working, agents)
	}
	if len(commands) != 1 || commands[0]["cmd"] != "go test ./..." || commands[0]["agent_id"] != card.ID || commands[0]["queue"] != float64(4) {
		t.Fatalf("the room list's running command: %+v", commands)
	}
	cardView := func() (commands []map[string]any, finished bool) {
		t.Helper()
		resp := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/agents", nil, false)
		defer resp.Body.Close()
		var cards []struct {
			ID              string           `json:"id"`
			RunningCommands []map[string]any `json:"running_commands"`
			FinishedUnseen  bool             `json:"finished_unseen"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&cards); err != nil {
			t.Fatal(err)
		}
		for _, c := range cards {
			if c.ID == card.ID {
				return c.RunningCommands, c.FinishedUnseen
			}
		}
		t.Fatal("the agent is not in the room's list")
		return
	}
	commands, finished := cardView()
	if len(commands) != 1 || commands[0]["queue"] != float64(4) {
		t.Fatalf("the card's running command: %+v", commands)
	}
	if finished {
		t.Fatal("a card with a running command is not finished")
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: card.ID, Body: "@owner done", OnlyTargets: []string{f.ownerUserID(t)}}); err != nil {
		t.Fatal(err)
	}
	if _, finished = cardView(); finished {
		t.Fatal("an unseen message behind a running command is not a finished agent")
	}
	memberView := func() []map[string]any {
		t.Helper()
		resp := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/members", nil, false)
		defer resp.Body.Close()
		var members struct {
			Agents []struct {
				ID              string           `json:"id"`
				RunningCommands []map[string]any `json:"running_commands"`
			} `json:"agents"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&members); err != nil {
			t.Fatal(err)
		}
		for _, a := range members.Agents {
			if a.ID == card.ID {
				return a.RunningCommands
			}
		}
		t.Fatal("the agent is not in the member list")
		return nil
	}
	if commands = memberView(); len(commands) != 1 || commands[0]["label"] != "red store test" || commands[0]["cmd"] != "go test ./..." || commands[0]["queue"] != float64(4) {
		t.Fatalf("the member list's running command: %+v", commands)
	}
	// The command ends: the room is idle again, the lists carry no command, and the finished message shows.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE command_job SET state='done',exit_code=0 WHERE id='j_run'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if working, agents, commands = roomView(); working || agents != 0 || len(commands) != 0 {
		t.Fatalf("after the command ends: working=%v agents=%d commands=%+v", working, agents, commands)
	}
	if commands, finished = cardView(); len(commands) != 0 || !finished {
		t.Fatalf("after the command ends: commands=%+v finished=%v", commands, finished)
	}
	if commands = memberView(); len(commands) != 0 {
		t.Fatalf("after the command ends, the member list carries %+v", commands)
	}
}
