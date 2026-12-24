package server

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func warmSeenStateFile(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "machine-warm-seen.json")
}

func readWarmSeenStateFile(t *testing.T, dbPath string) map[string]warmSeenRecord {
	t.Helper()
	data, err := os.ReadFile(warmSeenStateFile(dbPath))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var records map[string]warmSeenRecord
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatal(err)
	}
	return records
}

// The warm report is saved to the state file, not through the single database
// writer: warm_claim and keep_alive_scope must be saved and acknowledged while
// a real main-store transaction holds the writer.
func TestWarmClaimAndKeepAliveScopeAckWhileMainStoreWriterHeld(t *testing.T) {
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	conn, _ := dialInstance(t, f, "warm-state-writer", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	done := make(chan error, 1)
	go func() {
		done <- f.db.Tx(context.Background(), func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE machine SET last_seen=last_seen WHERE id=?`, f.machineID); err != nil {
				return err
			}
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		unblock()
		t.Fatal("main store writer transaction did not begin")
	}
	defer func() {
		unblock()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("held writer transaction: %v", err)
			}
		case <-time.After(machineWaitGuard):
			t.Error("held writer transaction did not finish")
		}
	}()

	started := time.Now()
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmClaimFrame, ReqID: "claim-held", WarmSeq: 1, WarmCount: 0})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.WarmClaimAckFrame && frame.ReqID == "claim-held"
	}, 3*time.Second, "warm_claim ack while main store writer is held")
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("warm_claim ack took %s while main store writer was held", elapsed)
	}
	saved := readWarmSeenStateFile(t, f.db.DatabasePath())
	if record, ok := saved[agent.MachineID]; !ok || record.Count != 0 || record.At == "" {
		t.Fatalf("warm_claim record not saved before ack: %+v", saved)
	}

	started = time.Now()
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.KeepAliveScopeFrame, ReqID: "scope-held", AgentID: agent.ID, ScopeOn: true, ScopeGen: "g1", WarmSeq: 2})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.KeepAliveScopeAckFrame && frame.ReqID == "scope-held"
	}, 3*time.Second, "keep_alive_scope ack while main store writer is held")
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("keep_alive_scope ack took %s while main store writer was held", elapsed)
	}
	if !f.srv.keepAliveScoped(agent.ID) {
		t.Fatal("keep_alive_scope was not applied")
	}
	saved = readWarmSeenStateFile(t, f.db.DatabasePath())
	if record, ok := saved[agent.MachineID]; !ok || record.Count != 1 {
		t.Fatalf("keep_alive_scope record not saved before ack: %+v", saved)
	}

	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.KeepAliveScopeFrame, ReqID: "scope-off", AgentID: agent.ID, ScopeOn: false, ScopeGen: "g1"})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.KeepAliveScopeAckFrame && frame.ReqID == "scope-off"
	}, 3*time.Second, "keep_alive_scope off ack while main store writer is held")
	if f.srv.keepAliveScoped(agent.ID) {
		t.Fatal("keep_alive_scope off was not applied")
	}
}

func TestHostMayHaveWarmReadsStateFileOpenedAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "aimebu.sqlite")
	data := []byte(`{"mch_zero":{"count":0,"at":"2026-12-24T10:00:00Z"},"mch_busy":{"count":3,"at":"2026-12-24T10:00:00Z"}}`)
	if err := os.WriteFile(warmSeenStateFile(dbPath), data, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := &Server{Store: db}
	seen := sql.NullString{String: "2026-12-24T10:00:00Z", Valid: true}
	if srv.hostMayHaveWarm(ctx, store.Machine{ID: "mch_zero", LastSeen: seen}) {
		t.Fatal("a persisted zero report must not keep a host marked as having warm processes")
	}
	if !srv.hostMayHaveWarm(ctx, store.Machine{ID: "mch_busy", LastSeen: seen}) {
		t.Fatal("a persisted nonzero report must keep the host marked as having warm processes")
	}
}

func TestHostMayHaveWarmFallsBackToLegacyGlobalSetting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	host, err := f.srv.Store.HostMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, "2026-12-24T10:00:00Z", host.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	host, err = f.srv.Store.HostMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetGlobalSettingValue(ctx, warmSeenKeyPrefix+host.ID, `{"count":0,"at":"2026-12-24T10:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	if f.srv.hostMayHaveWarm(ctx, host) {
		t.Fatal("a legacy zero report must mark the host as having no warm processes")
	}
	if err := f.db.SetGlobalSettingValue(ctx, warmSeenKeyPrefix+host.ID, `{"count":2,"at":"2026-12-24T10:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	if !f.srv.hostMayHaveWarm(ctx, host) {
		t.Fatal("a legacy nonzero report must mark the host as having warm processes")
	}
}

func TestHostMayHaveWarmDoesNotFallBackToLegacyRowWhenStateFileIsCorrupt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	host, err := f.srv.Store.HostMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, "2026-12-24T10:00:00Z", host.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetWarmSeen(ctx, host.ID, warmSeenRecord{Count: 2, At: "2026-12-24T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetGlobalSettingValue(ctx, warmSeenKeyPrefix+host.ID, `{"count":0,"at":"2026-12-24T10:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	dbPath := f.db.DatabasePath()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(warmSeenStateFile(dbPath), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	host, err = reopened.HostMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: reopened}
	if !srv.hostMayHaveWarm(ctx, host) {
		t.Fatal("a corrupt state file must not fall back to the legacy count-0 row")
	}
}

func TestForgetWarmSeenRemovesStateFileRecordAndLegacyRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	host, err := f.srv.Store.HostMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetWarmSeen(ctx, host.ID, warmSeenRecord{Count: 1, At: "2026-12-24T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetGlobalSettingValue(ctx, warmSeenKeyPrefix+host.ID, `{"count":1,"at":"2026-12-24T10:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	f.srv.forgetWarmSeen(ctx, host.ID)
	if _, ok := f.db.WarmSeen(host.ID); ok {
		t.Fatal("state file record survived forgetWarmSeen")
	}
	if _, ok, _ := f.db.GlobalSettingValue(ctx, warmSeenKeyPrefix+host.ID); ok {
		t.Fatal("legacy global setting survived forgetWarmSeen")
	}
	if saved := readWarmSeenStateFile(t, f.db.DatabasePath()); saved != nil {
		if _, ok := saved[host.ID]; ok {
			t.Fatalf("state file still names the forgotten machine: %+v", saved)
		}
	}
}

func TestWarmClaimAckNotSentIsLogged(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	machine.journalID = "warm-ack-log"
	machine.sendQueue = make(chan protocol.Frame, 1)
	machine.sendQueue <- protocol.Frame{}
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: "claim-log", WarmSeq: 1, WarmCount: 1})
	line := logged.String()
	if !strings.Contains(line, "warm_claim ack not sent") {
		t.Fatalf("lost warm_claim ack was not logged:\n%s", line)
	}
	if !strings.Contains(line, "machine="+machine.id) || !strings.Contains(line, "seq=1") || !strings.Contains(line, "count=1") || !strings.Contains(line, "reason=") {
		t.Fatalf("warm_claim ack log line lacks expected fields:\n%s", line)
	}
}

func TestWarmSaveFailureWithStateFileKeepsWarmSaveFailedAndNoAck(t *testing.T) {
	f := newFixture(t)
	f.seed()
	host, err := f.srv.Store.HostMachine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	warmPath := warmSeenStateFile(f.db.DatabasePath())
	if err := os.Mkdir(warmPath, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(warmPath)
	machine := connectHost(t, f, true)
	machine.journalID = "warm-fail"
	f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: "claim-fail", WarmSeq: 1, WarmCount: 1})
	if len(machine.sendQueue) != 0 {
		t.Fatalf("a claim that was not saved was answered: %+v", <-machine.sendQueue)
	}
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "scope-fail", AgentID: "agt_ping", ScopeOn: true, ScopeGen: "g1", WarmSeq: 2}, func(string) bool { return true })
	if len(machine.sendQueue) != 0 {
		t.Fatalf("a keep_alive_scope that was not saved was answered: %+v", <-machine.sendQueue)
	}
	if f.srv.keepAliveScoped("agt_ping") {
		t.Fatal("a ping whose count was not saved must not be scoped")
	}
	f.srv.warmSeenMu.Lock()
	_, held := f.srv.warmSeen[machine.id]
	f.srv.warmSeenMu.Unlock()
	if held {
		t.Fatal("memory moved ahead of the failed save")
	}
	if err := os.Remove(warmPath); err != nil {
		t.Fatal(err)
	}
	f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: "claim-ok", WarmSeq: 3, WarmCount: 1})
	if ack := <-machine.sendQueue; ack.Type != protocol.WarmClaimAckFrame || ack.ReqID != "claim-ok" {
		t.Fatalf("claim after the state file became writable = %+v", ack)
	}
	saved := readWarmSeenStateFile(t, f.db.DatabasePath())
	if record, ok := saved[host.ID]; !ok || record.Count != 1 {
		t.Fatalf("saved record after retry = %+v", saved)
	}
}
