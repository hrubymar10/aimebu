package server

import (
	"context"
	"testing"
	"time"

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
