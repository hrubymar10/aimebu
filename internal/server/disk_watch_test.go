package server

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func installFakeMachine(f *fixture) {
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
}

func recordDiskWatch(t *testing.T, f *fixture, volume, root string, free, total int64, dataRoot bool, observed time.Time) {
	t.Helper()
	report := store.DiskWatchReport{ObservedAt: observed.UTC().Format(time.RFC3339), Volumes: []store.DiskWatchVolume{{
		Volume: volume, FreeBytes: free, TotalBytes: total, Roots: []string{root}, DataRoot: dataRoot,
	}}}
	if err := f.db.RecordMachineDiskReport(context.Background(), f.machineID, report); err != nil {
		t.Fatal(err)
	}
	f.srv.diskMu.Lock()
	f.srv.diskCache = nil
	f.srv.diskMu.Unlock()
}

func TestDiskSettingsAPIDefaultsAndOverride(t *testing.T) {
	f := newFixture(t)
	resp := f.request("GET", "/api/disk/settings", nil, false)
	var got store.DiskSettings
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	want := store.DefaultDiskSettings()
	if resp.StatusCode != 200 || got != want {
		t.Fatalf("GET /api/disk/settings = %d %+v, want %+v", resp.StatusCode, got, want)
	}
	body := map[string]any{
		"notice":  map[string]any{"unit": "percent_used", "value": 70},
		"refusal": map[string]any{"unit": "gib_free", "value": 4},
	}
	resp = f.request("PUT", "/api/disk/settings", body, true)
	got = store.DiskSettings{}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || got.Notice.Unit != "percent_used" || got.Notice.Value != 70 || got.Refusal.Unit != "gib_free" || got.Refusal.Value != 4 {
		t.Fatalf("PUT /api/disk/settings = %d %+v", resp.StatusCode, got)
	}
	// One threshold at a time: an omitted refusal stays as saved.
	resp = f.request("PUT", "/api/disk/settings", map[string]any{"notice": map[string]any{"unit": "gib_free", "value": 5}}, true)
	got = store.DiskSettings{}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || got.Notice.Unit != "gib_free" || got.Notice.Value != 5 || got.Refusal.Unit != "gib_free" || got.Refusal.Value != 4 {
		t.Fatalf("PUT partial /api/disk/settings = %d %+v", resp.StatusCode, got)
	}
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"equal same unit", map[string]any{"notice": map[string]any{"unit": "gib_free", "value": 4}}},
		{"percent out of range", map[string]any{"notice": map[string]any{"unit": "percent_used", "value": 100}}},
		{"unknown unit", map[string]any{"notice": map[string]any{"unit": "gb_free", "value": 4}}},
		{"missing value", map[string]any{"notice": map[string]any{"unit": "percent_used"}}},
		{"empty", map[string]any{}},
	} {
		resp = f.request("PUT", "/api/disk/settings", tc.body, true)
		var failure map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&failure)
		resp.Body.Close()
		if resp.StatusCode != 400 || failure["error"] != "invalid_request" {
			t.Fatalf("%s: %d %v", tc.name, resp.StatusCode, failure)
		}
	}
}

func TestDiskWatchHelloReportAndStaleFlag(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-disk",
		SupportsStopReplay: true, SupportsDiskWatch: true})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, ackRaw, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ack protocol.Frame
	if err := json.Unmarshal(ackRaw, &ack); err != nil || ack.Type != protocol.HelloAck {
		t.Fatalf("ack=%+v err=%v", ack, err)
	}
	if ack.DiskWatch == nil {
		t.Fatal("hello_ack to a disk-watch supervisor has no disk_watch config")
	}
	if len(ack.DiskWatch.Roots) != 1 || ack.DiskWatch.Roots[0] != filepath.Clean(f.project.Folder) {
		t.Fatalf("disk watch roots = %v, want project folder", ack.DiskWatch.Roots)
	}
	if ack.DiskWatch.Notice != (freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 85}) {
		t.Fatalf("disk watch notice settings = %+v", ack.DiskWatch)
	}
	// A report over the wire stores the reading, posts one notice and shows up on /api/disk.
	now := time.Now().UTC()
	report := protocol.Frame{V: protocol.Version, Type: protocol.DiskWatch, ObservedAt: now.Format(time.RFC3339),
		Volumes: []protocol.DiskWatchVolume{{Volume: "/data", FreeBytes: 2 << 30, TotalBytes: 100 << 30,
			Roots: []string{f.project.Folder}, DataRoot: true,
			Worktrees: []protocol.DiskWatchWorktree{{Name: "room_1-worker", Bytes: 7 << 30}}}}}
	raw, _ = json.Marshal(report)
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM message WHERE author_kind='system' AND body LIKE 'Disk space is low%'`).Scan(&n); err == nil && n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("disk watch report did not post a notice")
		}
		time.Sleep(10 * time.Millisecond)
	}
	resp := f.request("GET", "/api/disk", nil, false)
	var disk struct {
		Thresholds store.DiskSettings `json:"thresholds"`
		Volumes    []struct {
			Volume    string `json:"volume"`
			FreeBytes int64  `json:"free_bytes"`
			Stale     bool   `json:"stale"`
			Notice    bool   `json:"notice"`
			MachineID string `json:"machine_id"`
			Machine   string `json:"machine_name"`
		} `json:"machine_volumes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&disk); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if disk.Thresholds.Notice != (freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 85}) || len(disk.Volumes) != 1 || disk.Volumes[0].Volume != "/data" ||
		disk.Volumes[0].Stale || !disk.Volumes[0].Notice || disk.Volumes[0].MachineID != f.machineID || disk.Volumes[0].Machine == "" {
		t.Fatalf("GET /api/disk thresholds=%+v volumes=%+v", disk.Thresholds, disk.Volumes)
	}
	// A snapshot older than 15 minutes is flagged stale and never blocks a new spawn.
	recordDiskWatch(t, f, "/data", f.project.Folder, 2<<30, 100<<30, true, now.Add(-20*time.Minute))
	status, _, rawSpawn := f.spawnRequest(t, "stale-disk-spawn", "worker")
	if status == 409 && rawSpawn["error"] == "disk_full" {
		t.Fatalf("a stale snapshot refused a spawn: %v", rawSpawn)
	}
	resp = f.request("GET", "/api/disk", nil, false)
	disk.Volumes = nil
	if err := json.NewDecoder(resp.Body).Decode(&disk); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(disk.Volumes) != 1 || !disk.Volumes[0].Stale {
		t.Fatalf("old snapshot not stale in /api/disk: %+v", disk.Volumes)
	}
}

func TestDiskWatchConfigPushedOnSettingsChange(t *testing.T) {
	f := newFixture(t)
	f.seed()
	conn, ack := f.dialMachineWithDiskWatch(t)
	defer conn.CloseNow()
	if ack.DiskWatch == nil {
		t.Fatal("hello_ack has no disk_watch")
	}
	resp := f.request("PUT", "/api/disk/settings", map[string]any{"notice": map[string]any{"unit": "percent_used", "value": 70}}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT settings status %d", resp.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for disk_watch_config: %v", err)
		}
		var frame protocol.Frame
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == protocol.DiskWatchConfig {
			if frame.DiskWatch == nil || frame.DiskWatch.Notice != (freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 70}) {
				t.Fatalf("pushed config = %+v", frame.DiskWatch)
			}
			return
		}
	}
}

func (f *fixture) dialMachineWithDiskWatch(t *testing.T) (*websocket.Conn, protocol.Frame) {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID,
		JournalID: "journal-disk", SupportsStopReplay: true, SupportsDiskWatch: true})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, raw, err = conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ack protocol.Frame
	if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != protocol.HelloAck {
		t.Fatalf("ack=%+v err=%v", ack, err)
	}
	return conn, ack
}

func TestDiskFullRefusesSpawnAtPercentAndAbsoluteThresholds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		settings    *store.DiskSettings
		free, total int64
	}{
		{"default gib_free threshold", nil, 2 << 30, 20 << 30}, // 90% used, 2 GiB free
		{"saved percent threshold", &store.DiskSettings{Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 85}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 95}}, 4 << 30, 100 << 30}, // 96% used, 4 GiB free
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			installFakeMachine(f)
			if tc.settings != nil {
				if err := f.db.SetDiskSettings(context.Background(), *tc.settings); err != nil {
					t.Fatal(err)
				}
			}
			recordDiskWatch(t, f, "/data", f.project.Folder, tc.free, tc.total, true, time.Now())
			status, _, raw := f.spawnRequest(t, "disk-spawn-"+tc.name, "worker")
			if status != http.StatusConflict || raw["error"] != "disk_full" {
				t.Fatalf("spawn on full disk: status=%d body=%v", status, raw)
			}
			message, _ := raw["message"].(string)
			for _, want := range []string{"/data", "Health", "GiB"} {
				if !strings.Contains(message, want) {
					t.Fatalf("refusal %q misses %q", message, want)
				}
			}
		})
	}
}

func TestDiskFullRefusesRunCommandAtPercentAndAbsoluteThresholds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		settings    *store.DiskSettings
		free, total int64
	}{
		{"default gib_free threshold", nil, 2 << 30, 20 << 30},
		{"saved percent threshold", &store.DiskSettings{Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 85}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 95}}, 4 << 30, 100 << 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			if tc.settings != nil {
				if err := f.db.SetDiskSettings(context.Background(), *tc.settings); err != nil {
					t.Fatal(err)
				}
			}
			agent, key := f.createToolAgentNamed(t, "role_worker_default", "diskworker")
			checkout := filepath.Join(f.project.Folder, "checkout")
			if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			// The project's volume on this machine is full; the data-root volume is not.
			recordDiskWatch(t, f, "/project-vol", f.project.Folder, tc.free, tc.total, false, time.Now())
			f.dialCommandMachine(t, nil, nil)
			resp := f.toolPost(t, "/api/agent/commands", key, "disk-cmd-"+tc.name, map[string]any{"cmd": "make test", "room_id": f.room.ID})
			var body map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusConflict || body["error"] != "disk_full" {
				t.Fatalf("run_command on full disk: status=%d body=%v", resp.StatusCode, body)
			}
			message, _ := body["message"].(string)
			for _, want := range []string{"/project-vol", "Health", "GiB"} {
				if !strings.Contains(message, want) {
					t.Fatalf("refusal %q misses %q", message, want)
				}
			}
			// The refusal did not touch the agent: it is still active and its checkout remains the one it had.
			if card, err := f.db.AgentCardByID(context.Background(), agent.ID); err != nil || card.Desired != "active" {
				t.Fatalf("agent after refusal = %+v err=%v", card, err)
			}
		})
	}
}

func TestDiskFullSettingsOverrideAppliesToAdmission(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	resp := f.request("PUT", "/api/disk/settings", map[string]any{
		"notice":  map[string]any{"unit": "percent_used", "value": 50},
		"refusal": map[string]any{"unit": "percent_used", "value": 70},
	}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT settings status %d", resp.StatusCode)
	}
	// 75% used (7.5 GiB free of 30 GiB): used exceeds the saved refusal level of 70%.
	recordDiskWatch(t, f, "/data", f.project.Folder, int64(7.5*float64(1<<30)), 30<<30, true, time.Now())
	status, _, raw := f.spawnRequest(t, "override-spawn", "worker")
	if status != http.StatusConflict || raw["error"] != "disk_full" {
		t.Fatalf("spawn against overridden threshold: status=%d body=%v", status, raw)
	}
}

func TestDiskFullRefusalDoesNotStopRunningTurns(t *testing.T) {
	f := newFixture(t)
	installFakeMachine(f)
	agent, turn, _, _ := f.execution(t)
	recordDiskWatch(t, f, "/data", f.project.Folder, 1<<30, 100<<30, true, time.Now())
	status, _, raw := f.spawnRequest(t, "running-spawn", "worker")
	if status != http.StatusConflict || raw["error"] != "disk_full" {
		t.Fatalf("spawn on full disk: status=%d body=%v", status, raw)
	}
	card, err := f.db.AgentCardByID(context.Background(), agent.ID)
	if err != nil || card.Desired != "active" {
		t.Fatalf("agent after disk refusal = %+v err=%v", card, err)
	}
	var settle string
	if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT COALESCE(settle,'') FROM turn WHERE id=?`, turn.ID).Scan(&settle); err != nil {
		t.Fatal(err)
	}
	if settle == "settled" {
		t.Fatalf("the existing turn was settled by the disk refusal")
	}
}

func TestDiskFullKeyedCommandReplayReturnsStoredJob(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_worker_default", "replayworker")
	checkout := filepath.Join(f.project.Folder, "checkout")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "disk-replay-command")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != http.StatusCreated {
		t.Fatalf("first command status=%d body=%s", call.status, call.body)
	}
	recordDiskWatch(t, f, "/project-vol", f.project.Folder, 1<<30, 100<<30, false, time.Now())
	resp := f.toolPost(t, "/api/agent/commands", key, "disk-replay-command", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	var job store.CommandJob
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || job.ID != run.JobID {
		t.Fatalf("keyed replay on full disk: status=%d job=%+v want %s", resp.StatusCode, job, run.JobID)
	}
	resp = f.toolPost(t, "/api/agent/commands", key, "disk-fresh-command", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	var refusal map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&refusal); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || refusal["error"] != "disk_full" {
		t.Fatalf("fresh command on full disk: status=%d body=%v", resp.StatusCode, refusal)
	}
}

func TestDiskDefaultsAllowSpawnAndRunCommandAtNoticeOnly(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	recordDiskWatch(t, f, "/data", f.project.Folder, 16<<30, 400<<30, true, time.Now())
	status, card, raw := f.spawnRequest(t, "notice-only-spawn", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn at 96%% used with 16 GiB free under defaults: status=%d body=%v", status, raw)
	}
	_, key := f.createToolAgentNamed(t, "role_worker_default", "noticeonlyworker")
	checkout := filepath.Join(f.project.Folder, "checkout")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "notice-only-command")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != http.StatusCreated {
		t.Fatalf("run_command at 96%% used with 16 GiB free under defaults: status=%d body=%s", call.status, call.body)
	}
}

func TestDiskDefaultsRaiseNoticeNotRefusalAtNoticeOnly(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	recordDiskWatch(t, f, "/data", f.project.Folder, 16<<30, 400<<30, true, time.Now())
	var payload string
	if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT payload_json FROM event WHERE kind='disk_space_low' ORDER BY rowid DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"volume":"/data"`, `"used_percent":96`, `"notice":{"unit":"percent_used","value":85}`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("disk_space_low payload %q misses %q", payload, want)
		}
	}
	var notices int
	if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM message WHERE author_kind='system' AND body LIKE 'Disk space is low%'`).Scan(&notices); err != nil || notices == 0 {
		t.Fatalf("disk notice messages = %d err=%v, want at least one", notices, err)
	}
	previous := freespace.Measure
	freespace.Measure = func(string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/data", FreeBytes: 16 << 30, TotalBytes: 400 << 30}, nil
	}
	defer func() { freespace.Measure = previous }()
	resp := f.request("GET", "/api/disk", nil, false)
	var report diskReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/disk status %d", resp.StatusCode)
	}
	if report.Thresholds != store.DefaultDiskSettings() {
		t.Fatalf("disk thresholds = %+v, want defaults %+v", report.Thresholds, store.DefaultDiskSettings())
	}
	if !report.LowDisk {
		t.Fatalf("low_disk is false at 96%% used with the default 85%% notice: %+v", report)
	}
	if len(report.MachineVolumes) != 1 || !report.MachineVolumes[0].Notice || report.MachineVolumes[0].Volume != "/data" {
		t.Fatalf("machine volumes = %+v, want /data marked notice", report.MachineVolumes)
	}
	if message := f.srv.diskAdmissionRefusal(context.Background(), f.machineID, f.project.Folder); message != "" {
		t.Fatalf("admission refused at 96%% used with 16 GiB free under defaults: %s", message)
	}
}

func TestDiskDefaultsRefusalStillFiresAtSameVolumeWith2GiBFree(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	recordDiskWatch(t, f, "/data", f.project.Folder, 2<<30, 400<<30, true, time.Now())
	status, _, raw := f.spawnRequest(t, "refusal-400g-spawn", "worker")
	if status != http.StatusConflict || raw["error"] != "disk_full" {
		t.Fatalf("spawn at 2 GiB free of 400 GiB under defaults: status=%d body=%v", status, raw)
	}
	_, key := f.createToolAgentNamed(t, "role_worker_default", "refusal400worker")
	checkout := filepath.Join(f.project.Folder, "checkout")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.dialCommandMachine(t, nil, nil)
	resp := f.toolPost(t, "/api/agent/commands", key, "refusal-400g-command", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	var refusal map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&refusal); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || refusal["error"] != "disk_full" {
		t.Fatalf("run_command at 2 GiB free of 400 GiB under defaults: status=%d body=%v", resp.StatusCode, refusal)
	}
}
