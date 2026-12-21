package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/claude"
	"github.com/hrubymar10/aimebu/v2/internal/agentlog"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// [compile-red / new-contract] A failing conversation start write is reported, the turn still runs, and the accepted ack carries
// conversation_start=failed. A log that cannot be opened carries unavailable and still lets the turn run.
func TestAcceptedAckCarriesConversationStartStatusAndTurnStillRuns(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full is unavailable")
	}
	for _, tc := range []struct {
		name, wantStatus, wantReport string
		store                        func(t *testing.T, agentID string) *agentlog.Store
	}{
		{
			name: "failed", wantStatus: "failed", wantReport: "conversation log start:",
			store: func(t *testing.T, agentID string) *agentlog.Store {
				store := agentlog.New(t.TempDir())
				dir := filepath.Join(store.Dir(), agentlog.DirName(agentID))
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/dev/full", filepath.Join(dir, agentlog.ConversationFileName)); err != nil {
					t.Fatal(err)
				}
				return store
			},
		},
		{
			name: "unavailable", wantStatus: "unavailable", wantReport: "conversation log: mkdir",
			store: func(t *testing.T, _ string) *agentlog.Store {
				blocked := filepath.Join(t.TempDir(), "not-a-directory")
				if err := os.WriteFile(blocked, []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
				return agentlog.New(blocked)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", t.TempDir())
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			const agentID = "agt_start_status"
			peer := newMachinePeer(t, activeAck(agentID))
			dir := t.TempDir()
			j, err := openJournalForTest(ctx, filepath.Join(dir, "journal.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			harness := filepath.Join(t.TempDir(), "claude")
			script := `#!/bin/sh
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"{\"messages\":[{\"room\":\"room\",\"body\":\"done\"}]}"}'
`
			if err := testenv.WriteExecutable(harness, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			c := NewClient("machine", "key", peer.server.URL, j, claude.New())
			var mu sync.Mutex
			var reports []string
			c.OnError = func(err error) {
				mu.Lock()
				reports = append(reports, err.Error())
				mu.Unlock()
			}
			c.AgentLogs = tc.store(t, agentID)
			if err := c.setAgentKey(agentID, "aak_"+strings.Repeat("s", 43)); err != nil {
				t.Fatal(err)
			}
			for i := range c.Harnesses {
				if c.Harnesses[i].Tool == "claude" && c.Harnesses[i].Variant == "native" {
					c.Harnesses[i].Available = true
					c.Harnesses[i].LauncherPath = harness
				}
			}
			done := make(chan error, 1)
			go func() { done <- peer.ran(c.RunOnce(ctx)) }()
			if hello := <-peer.hellos; !hello.SupportsAgentLogTurn {
				t.Fatal("the supervisor did not advertise exact-turn reads")
			}
			peer.out <- testDelivery(agentID, "turn-status", "claude", "native", t.TempDir())
			var accepted protocol.Frame
			for accepted.Level != "accepted" {
				accepted = peer.next(t, protocol.Ack)
			}
			if accepted.TurnID != "turn-status" || accepted.ConversationStart != tc.wantStatus {
				t.Fatalf("accepted ack: %+v, want conversation_start=%q", accepted, tc.wantStatus)
			}
			peer.next(t, protocol.Process)
			mu.Lock()
			gotReports := append([]string(nil), reports...)
			mu.Unlock()
			found := false
			for _, report := range gotReports {
				if strings.Contains(report, tc.wantReport) {
					found = true
				}
			}
			if !found {
				t.Fatalf("reports %q do not name %q", gotReports, tc.wantReport)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("RunOnce did not return")
			}
		})
	}
}

// [regression/contract] The conversation closer is idempotent: calling it twice writes one turn_end and closes the log once.
func TestConversationCloserWritesOneEnd(t *testing.T) {
	store := agentlog.New(t.TempDir())
	c := &Client{AgentLogs: store}
	delivery := protocol.Delivery{AgentID: "agt_close", TurnID: "turn-close", Generation: 0, Mode: adapter.ModeNormal}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{ID: "agt_close", Tool: "claude", Variant: "native", Model: "test"}}
	closeConversation, status := c.openConversation(delivery, &spec)
	if status != "written" {
		t.Fatalf("start status %q", status)
	}
	closeConversation(nil)
	closeConversation(nil)
	log, err := store.OpenConversation("agt_close")
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	page, err := store.TailStream("agt_close", agentlog.StreamConversation, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(page.Text, " turn_end "); got != 1 {
		t.Fatalf("turn_end records = %d, want 1:\n%s", got, page.Text)
	}
	if _, ok := c.conversations.Load("turn-close"); ok {
		t.Fatal("the conversation stayed registered after close")
	}
}

type closeCountingSink struct {
	closes atomic.Int32
}

func (s *closeCountingSink) Record(adapter.ConversationKind, string) {}
func (s *closeCountingSink) Close() error {
	s.closes.Add(1)
	return nil
}

type failingStartAdapter struct{}

func (failingStartAdapter) Start(context.Context, adapter.TurnSpec) (adapter.Turn, error) {
	return nil, errors.New("start failed")
}
func (failingStartAdapter) Catalog() []adapter.CatalogEntry { return nil }
func (failingStartAdapter) Capabilities(string, adapter.Environment) adapter.Capabilities {
	return adapter.Capabilities{}
}

// [regression/contract] Every delivery path closes an opened conversation exactly once: preflight failure, start failure,
// stopped before start, and normal async completion (where the turn goroutine owns the closer).
func TestConversationClosesExactlyOnceOnEveryDeliveryPath(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(h *warmHarness, delivery *protocol.Delivery)
	}{
		{
			name: "preflight failure",
			setup: func(_ *warmHarness, delivery *protocol.Delivery) {
				delivery.ImportLegacySession = true
				delivery.NativeSessionStarted = true
				delivery.NativeSessionHandle = "../bad"
			},
		},
		{
			name: "start failure",
			setup: func(h *warmHarness, _ *protocol.Delivery) {
				h.c.Adapter = failingStartAdapter{}
			},
		},
		{
			name: "stopped before start",
			setup: func(h *warmHarness, _ *protocol.Delivery) {
				h.c.beforeStartTurn = func() error { return errStoppedWhileWaiting }
			},
		},
		{name: "normal async completion", setup: func(*warmHarness, *protocol.Delivery) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWarmHarness(t)
			h.spawn("agt_a")
			h.c.mu.Lock()
			h.c.Harnesses = []protocol.HarnessRow{{HarnessSetting: protocol.HarnessSetting{Tool: "claude", Variant: "native"}, Available: true, LauncherPath: "/bin/claude"}}
			h.c.mu.Unlock()
			sink := &closeCountingSink{}
			h.c.openConversationLog = func(string) (conversationLog, error) { return sink, nil }
			checkout, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			delivery := protocol.Delivery{AgentID: "agt_a", TurnID: "turn_close_path", Generation: 1, DesiredRev: 1, Mode: adapter.ModeNormal,
				Agent: adapter.AgentSpec{ID: "agt_a", Tool: "claude", Variant: "native", Model: "haiku"}, CheckoutPath: checkout,
				Context: json.RawMessage(`{}`), Notes: []protocol.DeliveryNote{{NoteID: "note_close", RoomID: "room", MessageID: "msg", Body: "task", From: "owner"}}}
			tc.setup(h, &delivery)
			conn, _ := frameCatcher(t)
			if err := h.c.handleDeliver(context.Background(), conn, delivery); err != nil {
				t.Fatalf("handleDeliver: %v", err)
			}
			eventually(t, "the conversation closing once", func() bool { return sink.closes.Load() == 1 })
			if got := sink.closes.Load(); got != 1 {
				t.Fatalf("conversation closes = %d, want 1", got)
			}
			h.f.mu.Lock()
			started := h.f.started + h.f.cold
			h.f.mu.Unlock()
			if tc.name == "normal async completion" && started == 0 {
				t.Fatal("the normal path did not start a harness")
			}
			if tc.name != "normal async completion" && started != 0 {
				t.Fatalf("%s started a harness %d times", tc.name, started)
			}
		})
	}
}
