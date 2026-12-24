package server

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMachineQuietHoursAPIValidation(t *testing.T) {
	f := newFixture(t)
	f.seed()
	path := "/api/machines/" + f.machineID + "/quiet-hours"
	for _, request := range []struct{ window, zone string }{{"25:00-09:00", "UTC"}, {"22:00-09:00", "No/Such_Zone"}} {
		resp := f.request("PUT", path, quietBody(request.window, request.zone), true)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 || !strings.Contains(string(body), "invalid_request") {
			t.Fatalf("invalid schedule %q %q: %d %s", request.window, request.zone, resp.StatusCode, body)
		}
	}
	resp := f.request("PUT", path, quietBody("22:00-09:00", "Europe/Prague"), true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	resp = f.request("GET", "/api/machines", nil, false)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"window":"22:00-09:00"`) {
		t.Fatalf("list: %d %s", resp.StatusCode, body)
	}
	for _, value := range []map[string]any{{"time_zone": "UTC"}, {"schedules": nil, "time_zone": "UTC"}} {
		resp = f.request("PUT", path, value, true)
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), `"schedules":[]`) {
			t.Fatalf("empty schedules PUT: %d %s", resp.StatusCode, body)
		}
		resp = f.request("GET", "/api/machines", nil, false)
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), `"schedules":[]`) || strings.Contains(string(body), `"schedules":null`) {
			t.Fatalf("empty schedules list: %d %s", resp.StatusCode, body)
		}
	}
}

func TestChangedMachineScheduleReachesTestLockInAgentCommand(t *testing.T) {
	f := newFixture(t)
	f.seed()
	source, err := os.ReadFile("../../scripts/test-lock.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.project.Folder, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(filepath.Join(f.project.Folder, "scripts", "test-lock.sh"), source, 0700); err != nil {
		t.Fatal(err)
	}
	agent, _ := f.createToolAgent(t, "role_worker_default")
	if _, err := f.exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, f.project.Folder); err != nil {
		t.Fatal(err)
	}
	journal, err := supervisor.OpenJournal(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, adapter.NewFake())
	client.OnError = func(error) {}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if conn, err := f.srv.machineForID(f.machineID); err == nil && conn.helloAcked.Load() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Hello reconciles held keys. Issue this test caller's key afterward so the
	// request can authenticate while the real supervisor owns the connection.
	key, err := f.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	resp := f.request("PUT", "/api/machines/"+f.machineID+"/quiet-hours", quietBody("22:00-09:00", "UTC"), true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("change: %d", resp.StatusCode)
	}
	// The live frame reaches the supervisor before its next command frame on
	// this connection. The script's own lock and queue live in the scratch folder.
	// Server tests hide host tools on PATH; the lock script needs a lock mechanism
	// on PATH (flock(1), or its python3 fallback where flock is missing, as on
	// macOS), so expose standard tool directories to this scratch job.
	cmd := "PATH=/usr/bin:/bin AIMEBU_TEST_LOCK=./test.lock AIMEBU_TEST_QUEUE=./test.queue sh scripts/test-lock.sh env"
	resp = f.toolPost(t, "/api/agent/commands", key, "quiet-command", map[string]any{"cmd": cmd, "room_id": f.room.ID})
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 201 && resp.StatusCode != 202 {
		t.Fatalf("run_command: %d %s", resp.StatusCode, data)
	}
	var job struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &job); err != nil || job.ID == "" {
		t.Fatalf("job: %v %s", err, data)
	}
	deadline = time.Now().Add(20 * time.Second)
	for {
		state, err := f.db.CommandJobByAnyAgent(t.Context(), job.ID)
		if err == nil && (state.State == "done" || state.State == "failed") {
			if state.State != "done" {
				t.Fatalf("command state: %+v", state)
			}
			break
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(f.project.Folder, ".aimebu", "commands", job.ID+".log"))
			t.Fatalf("command did not finish: state=%+v err=%v log=%q", state, err, log)
		}
		time.Sleep(20 * time.Millisecond)
	}
	log, err := os.ReadFile(filepath.Join(f.project.Folder, ".aimebu", "commands", job.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AIMEBU_TEST_LOCK_QUIET=22:00-09:00", "AIMEBU_TEST_LOCK_QUIET_TZ=UTC"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("agent command missed %s", want)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(waitGuard):
		timedOut(t, "the supervisor stopping", waitGuard)
	}
}

func quietBody(window, zone string) map[string]any {
	return map[string]any{"schedules": []any{map[string]any{"days": []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}, "window": window, "cores": 2}}, "time_zone": zone}
}

func TestQuietHoursHelloAndLivePushAreCapabilityGated(t *testing.T) {
	for _, capable := range []bool{true, false} {
		f := newFixture(t)
		f.seed()
		resp := f.request("PUT", "/api/machines/"+f.machineID+"/quiet-hours", quietBody("22:00-09:00", "UTC"), true)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("initial save: %d", resp.StatusCode)
		}
		header := http.Header{}
		header.Set("X-Machine-ID", f.machineID)
		header.Set("Authorization", "Bearer "+f.machineKey)
		conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		hello, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "quiet-journal", SupportsQuietHoursConfig: capable})
		ctx, cancel := context.WithTimeout(t.Context(), waitGuard)
		if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
			t.Fatal(err)
		}
		cancel()
		ack := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.HelloAck })
		if capable != (ack.QuietHours != nil) {
			t.Fatalf("capable=%t ack=%+v", capable, ack.QuietHours)
		}
		if capable && (len(ack.QuietHours.Schedules) != 1 || ack.QuietHours.Schedules[0].Window != "22:00-09:00" || ack.QuietHours.TimeZone != "UTC") {
			t.Fatalf("ack schedule: %+v", ack.QuietHours)
		}
		resp = f.request("PUT", "/api/machines/"+f.machineID+"/quiet-hours", quietBody("20:00-06:00", "Europe/Prague"), true)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("change: %d", resp.StatusCode)
		}
		if capable {
			frame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.QuietHoursConfig })
			if frame.QuietHours == nil || len(frame.QuietHours.Schedules) != 1 || frame.QuietHours.Schedules[0].Window != "20:00-06:00" {
				t.Fatalf("update: %+v", frame)
			}
		}
	}
}
