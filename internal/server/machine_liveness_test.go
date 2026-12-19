package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestMachineHeldWriterDoesNotDelayFrameBehindHeartbeat(t *testing.T) {
	for _, heartbeat := range []string{protocol.Ping, protocol.Pong} {
		t.Run(heartbeat, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			f.srv.MachinePingInterval = time.Hour
			conn, machine := f.dialReportingInstance(t, "journal-heartbeat-writer-"+heartbeat, true)
			sendCommandReport(t, conn, machine)
			ctx := context.Background()
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, "2000-01-01T00:00:00.000000000Z", f.machineID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			held := make(chan struct{})
			release := make(chan struct{})
			writerDone := make(chan error, 1)
			go func() {
				writerDone <- f.db.Tx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE machine SET name=name WHERE id=?`, f.machineID)
					close(held)
					<-release
					return err
				})
			}()
			<-held
			defer func() {
				close(release)
				if err := <-writerDone; err != nil {
					t.Errorf("held writer: %v", err)
				}
			}()
			machine.commandReport.Store(nil)
			writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: heartbeat})
			writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandReport, MachineID: machine.id,
				CommandOpen: []protocol.CommandOpen{{JobID: "job-behind-heartbeat", AgentID: "agt_test", Generation: 0, Pid: 42}}})
			deadline := time.Now().Add(5 * time.Second)
			for {
				snapshot := machine.commandReport.Load()
				if snapshot != nil && snapshot.ids["job-behind-heartbeat"] {
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("a held writer delayed the frame queued behind " + heartbeat)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestMachineSeenIsFlushedFromMemory(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.MachinePingInterval = 500 * time.Millisecond
	conn, _ := f.dialReportingInstance(t, "journal-seen-flush", true)
	ctx := context.Background()
	old := "2000-01-01T00:00:00.000000000Z"
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, old, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Pong})
	deadline := time.Now().Add(10 * time.Second)
	for {
		machine, err := f.db.MachineByID(ctx, f.machineID)
		if err != nil {
			t.Fatal(err)
		}
		if machine.LastSeen.String != old {
			seen, err := time.Parse(time.RFC3339Nano, machine.LastSeen.String)
			if err != nil {
				t.Fatalf("flushed last_seen=%q: %v", machine.LastSeen.String, err)
			}
			if time.Since(seen) > time.Minute {
				t.Fatalf("flushed last_seen=%s is stale", seen)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("machine last_seen was not flushed from memory")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A reconnecting supervisor is answering heartbeats while its handshake settles pending spawns:
// a held store write must not keep the read loop from replying to its ping until the writer releases.
func TestMachineReconnectAnswersHeartbeatWhilePendingSpawnsWaitForWriter(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.MachinePingInterval = time.Hour
	f.dialReportingInstance(t, "journal-reconnect-writer", true)

	handshake := make(chan struct{})
	releaseHandshake := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseHandshake) }) }
	defer release()
	f.srv.machineMu.Lock()
	f.srv.machineHelloAckQueued = func() {
		close(handshake)
		<-releaseHandshake
	}
	f.srv.machineMu.Unlock()

	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-reconnect-writer",
		SupportsStopReplay: true, SupportsCommands: true, SupportsContainerCommands: true, SupportsCommandReport: true})
	readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.HelloAck })
	select {
	case <-handshake:
	case <-time.After(5 * time.Second):
		t.Fatal("the reconnecting handshake never queued its hello acknowledgement")
	}

	held := make(chan struct{})
	releaseWriter := make(chan struct{})
	writerDone := make(chan error, 1)
	go func() {
		writerDone <- f.db.Tx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE machine SET name=name WHERE id=?`, f.machineID)
			close(held)
			<-releaseWriter
			return err
		})
	}()
	<-held
	defer func() {
		close(releaseWriter)
		if err := <-writerDone; err != nil {
			t.Errorf("held writer: %v", err)
		}
	}()

	release()
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ping})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("a held writer left the reconnecting supervisor's ping unanswered during the handshake: %v", err)
		}
		var frame protocol.Frame
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == protocol.Pong {
			return
		}
	}
}
