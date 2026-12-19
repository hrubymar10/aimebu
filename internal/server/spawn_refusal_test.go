package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// A supervisor's spawn_result error whose checkout folder is gone is the room worktree removed. The server classifies it
// before storing: the event reason and the card's spawn_refusal are path-free, no error frame goes back, and no Sentry
// event is reported. Not parallel: the reporter is process-wide.
func TestMachineSpawnResultCheckoutGoneIsClassified(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	card, err := f.db.AgentCardByID(context.Background(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: agent.ID, Generation: card.Generation}})
	defer conn.Close(websocket.StatusNormalClosure, "")
	rawMessage := protocol.SpawnCheckoutGonePrefix + "/Users/alice/private/removed-tree"
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.SpawnResult, AgentID: agent.ID, Generation: card.Generation,
		ReqID: fmt.Sprintf("%s/%d", agent.ID, card.Generation), Result: "error", Message: rawMessage})
	writeCtx, writeCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer writeCancel()
	if err := conn.Write(writeCtx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	readCtx, readCancel := context.WithTimeout(context.Background(), time.Second)
	defer readCancel()
	if _, _, err := conn.Read(readCtx); err == nil {
		t.Fatal("a checkout-gone spawn_result must not be answered with an error frame")
	}
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var failures int
	var reason, payload string
	if err := reader.QueryRow(`SELECT COUNT(*), COALESCE(MAX(json_extract(payload_json,'$.reason')),''), COALESCE(MAX(payload_json),'')
		FROM event WHERE agent_id=? AND kind='agent_spawn_failed'`, agent.ID).Scan(&failures, &reason, &payload); err != nil {
		t.Fatal(err)
	}
	if failures != 1 || reason != protocol.SpawnRefusedWorktreeGone {
		t.Fatalf("failures=%d reason=%q", failures, reason)
	}
	if strings.Contains(payload, "/Users/") || strings.Contains(payload, "alice") {
		t.Fatalf("the stored failure echoes the supervisor path: %s", payload)
	}
	stored, err := f.db.AgentCardByID(context.Background(), agent.ID)
	if err != nil || stored.SpawnRefusal != protocol.SpawnRefusedWorktreeGone {
		t.Fatalf("card spawn_refusal=%q err=%v", stored.SpawnRefusal, err)
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	for _, event := range transport.events {
		if len(event.Exception) == 0 {
			continue
		}
		if strings.HasPrefix(event.Exception[0].Value, "agent frame spawn_result failed") {
			t.Fatalf("the checkout-gone spawn_result reached Sentry: %s", event.Exception[0].Value)
		}
	}
}

func TestMachineWorktreeGoneErrorFrameIsQuiet(t *testing.T) {
	if code, report := agentFrameError(fmt.Errorf("wrapped: %w", store.ErrResumeWorktreeGone)); code != "worktree_gone" || report {
		t.Fatalf("worktree gone frame: code=%q report=%t", code, report)
	}
	if code, report := agentFrameError(errors.New("unknown failure")); code != "invalid_request" || !report {
		t.Fatalf("unclassified frame: code=%q report=%t", code, report)
	}
}
