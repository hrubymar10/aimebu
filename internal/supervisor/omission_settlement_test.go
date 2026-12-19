package supervisor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

type omitStartFake struct {
	adapter.Adapter
	dir        string
	startErr   error
	started    chan struct{}
	startOnce  sync.Once
	release    chan struct{}
	releaseOne sync.Once
	mu         sync.Mutex
	forgotten  []string
}

func newOmitStartFake(t *testing.T, startErr error) *omitStartFake {
	t.Helper()
	fake := &omitStartFake{Adapter: adapter.NewFake(), dir: t.TempDir(), startErr: startErr,
		started: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(fake.letStartFinish)
	return fake
}

func (f *omitStartFake) Start(ctx context.Context, _ adapter.TurnSpec) (adapter.Turn, error) {
	f.startOnce.Do(func() { close(f.started) })
	select {
	case <-f.release:
		return nil, f.startErr
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *omitStartFake) letStartFinish() {
	f.releaseOne.Do(func() { close(f.release) })
}

func (f *omitStartFake) configPath(agentID string) string {
	return filepath.Join(f.dir, agentID+".mcp.json")
}

func (f *omitStartFake) writeConfig(t *testing.T, agentID string) {
	t.Helper()
	if err := os.WriteFile(f.configPath(agentID), []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *omitStartFake) ForgetAgent(agentID string) {
	_ = os.Remove(f.configPath(agentID))
	f.mu.Lock()
	f.forgotten = append(f.forgotten, agentID)
	f.mu.Unlock()
}

func (f *omitStartFake) forgottenAgents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.forgotten...)
}

func rawDeliveryConn(t *testing.T) (*websocket.Conn, <-chan protocol.Frame) {
	t.Helper()
	frames := make(chan protocol.Frame, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			frame, err := readFrame(r.Context(), conn)
			if err != nil {
				return
			}
			select {
			case frames <- frame:
			default:
			}
		}
	}))
	t.Cleanup(server.Close)
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial delivery websocket: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn, frames
}

func runOmittedStartSettlement(t *testing.T, startErr error, wantCancel bool) {
	t.Helper()
	const agentID = "agt_omitted"
	const turnID = "turn_omitted"
	journal, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	fake := newOmitStartFake(t, startErr)
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, fake)
	client.OnError = func(error) {}
	if err := client.setAgentKey(agentID, "aak_"+strings.Repeat("o", 43)); err != nil {
		t.Fatal(err)
	}
	fake.writeConfig(t, agentID)
	client.mu.Lock()
	client.desired[agentID] = protocol.DesiredAgent{AgentID: agentID, Generation: 1, Desired: "active", DesiredRev: 1}
	client.mu.Unlock()
	conn, frames := rawDeliveryConn(t)
	frame := testDelivery(agentID, turnID, "fake", "test", t.TempDir())
	frame.Generation, frame.DesiredRev = 1, 1
	delivery := frame.Delivery()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.handleDeliver(ctx, conn, delivery) }()
	select {
	case <-fake.started:
	case <-time.After(waitGuard):
		t.Fatal("the harness start was not reached")
	}
	runHelloAckOnce(t, client, nil)
	if keys := client.heldKeys(); len(keys) != 1 || keys[0] != agentID {
		t.Fatalf("setup: hello_ack omission did not leave the in-flight key to settle: %v", keys)
	}
	fake.letStartFinish()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("settled delivery returned %v", err)
		}
	case <-time.After(waitGuard):
		t.Fatal("the omitted delivery did not settle")
	}
	if keys := client.heldKeys(); len(keys) != 0 {
		t.Fatalf("an omitted agent's key stayed held after settlement: %v", keys)
	}
	if key := client.keyOf(agentID); key != "" {
		t.Fatalf("an omitted agent's key stayed in memory: %q", key)
	}
	if _, err := os.Stat(fake.configPath(agentID)); !os.IsNotExist(err) {
		t.Fatalf("an omitted agent's config file stayed: err=%v", err)
	}
	if forgotten := fake.forgottenAgents(); len(forgotten) != 1 || forgotten[0] != agentID {
		t.Fatalf("adapter ForgetAgent calls = %v", forgotten)
	}
	deadline := time.After(waitGuard)
	for {
		select {
		case frame := <-frames:
			if frame.Type == protocol.Ack && frame.Level == "control" {
				t.Fatalf("a settled omitted turn sent a control ack: %+v", frame)
			}
			if frame.Type == protocol.Process {
				if frame.AgentID != agentID || frame.TurnID != turnID {
					t.Fatalf("unexpected Process frame: %+v", frame)
				}
				if frame.Exit == nil || frame.Exit.CancelIntent != wantCancel {
					t.Fatalf("Process exit = %+v, want cancel=%v", frame.Exit, wantCancel)
				}
				return
			}
		case <-deadline:
			t.Fatal("the settled turn sent no Process frame")
		}
	}
}

func TestHelloAckOmissionDropsKeyWhenAdmittedStartFails(t *testing.T) {
	runOmittedStartSettlement(t, errors.New("harness failed to start in test"), false)
}

func TestHelloAckOmissionDropsKeyWhenStartStopsWhileWaiting(t *testing.T) {
	runOmittedStartSettlement(t, errors.New("harness is not started"), true)
}
