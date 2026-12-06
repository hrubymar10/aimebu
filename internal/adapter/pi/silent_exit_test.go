package pi

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

type recordSink struct {
	mu      sync.Mutex
	records []string
}

func (r *recordSink) Record(kind adapter.ConversationKind, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, string(kind)+": "+text)
}

func (r *recordSink) has(kind adapter.ConversationKind, text string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, record := range r.records {
		if record == string(kind)+": "+text {
			return true
		}
	}
	return false
}

// runFakeEvents runs a fake Pi that prints the events and exits 0, and returns the exit the adapter reports.
func runFakeEvents(t *testing.T, sink adapter.ConversationSink, events ...map[string]any) adapter.ExitInfo {
	t.Helper()
	root := t.TempDir()
	var lines []byte
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, raw...), '\n')
	}
	fixture := filepath.Join(root, "events.jsonl")
	if err := os.WriteFile(fixture, lines, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "pi")
	if err := testenv.WriteExecutable(path, []byte("#!/bin/sh\ncat >/dev/null\ncat "+fixture+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "silent", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, ConversationSink: sink, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil {
		t.Fatal(err)
	}
	return exit
}

// The logs of the pi + ollama-cloud/gemma4:31b turns that "ended without an answer (exit code 0)" all end on a message holding only
// reasoning, right after a tool result. Pi ends a run on a message without a tool call and reports no error for it.
func TestReasoningOnlyReplyIsNamed(t *testing.T) {
	sink := &recordSink{}
	reply := map[string]any{"role": "assistant", "stopReason": "length", "content": []any{map[string]any{"type": "thinking", "thinking": "I will now write the tests."}}}
	exit := runFakeEvents(t, sink,
		map[string]any{"type": "session", "id": testSession},
		map[string]any{"type": "message_end", "message": reply},
		map[string]any{"type": "turn_end", "message": reply},
		map[string]any{"type": "agent_settled"},
	)
	if exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("exit=%+v", exit)
	}
	if want := adapter.SilentExitMarker + "Pi model ended the turn with a reasoning-only reply: no text, no tool call (stop reason: length)"; exit.ErrorEvent != want {
		t.Fatalf("error event %q, want %q", exit.ErrorEvent, want)
	}
	if !sink.has(adapter.ConversationEvent, "reasoning-only reply, no text, no tool call (stop reason: length)") {
		t.Fatalf("the turn log lacks the stop reason: %v", sink.records)
	}
}

// A stream that stops before any turn_end is something else, and the evidence must not claim a reason Pi did not give.
func TestExitBeforeTurnEndIsNotBlamedOnTheProvider(t *testing.T) {
	exit := runFakeEvents(t, nil,
		map[string]any{"type": "session", "id": testSession},
		map[string]any{"type": "tool_execution_start", "toolCallId": "t1", "toolName": "ls", "args": []any{}},
		map[string]any{"type": "tool_execution_end", "toolCallId": "t1", "toolName": "ls", "result": "output", "isError": false},
	)
	if want := adapter.SilentExitMarker + "Pi exited 0 before the end of a model turn (no turn_end event, no provider error)"; exit.TerminalEvent || exit.ErrorEvent != want {
		t.Fatalf("exit=%+v, want error event %q", exit, want)
	}
}
