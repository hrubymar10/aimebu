package pi

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestSubmitAnswerWinsOverTrailingText(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls int
		want  string
		bad   bool
	}{
		{"tool only", 1, `{"messages":[{"room":"room_1","body":"second"}]}`, false},
		{"tool and trailing text", 2, `{"messages":[{"room":"room_1","body":"second"}]}`, false},
		{"free text fallback", 0, `{"messages":[{"room":"room_1","body":"fallback"}]}`, false},
		{"invalid tool input falls back to text", 1, `{"messages":[{"room":"room_1","body":"fallback"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			var lines []byte
			add := func(event any) {
				raw, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				lines = append(append(lines, raw...), '\n')
			}
			add(map[string]any{"type": "session", "id": testSession})
			for i := 0; i < tc.calls; i++ {
				body := "first"
				if i == tc.calls-1 {
					body = "second"
				}
				id := body
				var args any = map[string]any{"messages": []any{map[string]any{"room": "room_1", "body": body}}}
				if tc.bad {
					args = map[string]any{"messages": "not a list"}
				}
				add(map[string]any{"type": "tool_execution_start", "toolCallId": id, "toolName": "mcp__aimebu__submit_answer", "args": args})
				add(map[string]any{"type": "tool_execution_end", "toolCallId": id, "toolName": "mcp__aimebu__submit_answer", "isError": false})
			}
			content := []any{}
			if tc.calls == 0 || tc.bad {
				content = append(content, map[string]any{"type": "text", "text": tc.want})
			} else if tc.calls == 2 {
				content = append(content, map[string]any{"type": "text", "text": "trailing narration"})
			}
			add(map[string]any{"type": "turn_end", "message": map[string]any{"role": "assistant", "content": content}})
			add(map[string]any{"type": "agent_settled"})
			fixture := filepath.Join(root, "events.jsonl")
			if err := os.WriteFile(fixture, lines, 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "pi")
			if err := testenv.WriteExecutable(path, []byte("#!/bin/sh\ncat >/dev/null\ncat "+fixture+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "submit", Agent: adapter.AgentSpec{ID: "agt_test", Model: "fake-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
			if err != nil {
				t.Fatal(err)
			}
			var got string
			for event := range turn.Events() {
				if event.Kind == adapter.EventFinalAnswer {
					got = string(event.Answer)
				}
			}
			exit, err := turn.Wait()
			var gotObject, wantObject any
			_ = json.Unmarshal([]byte(got), &gotObject)
			_ = json.Unmarshal([]byte(tc.want), &wantObject)
			if err != nil || !exit.TerminalEvent || !reflect.DeepEqual(gotObject, wantObject) {
				t.Fatalf("answer=%q want=%q exit=%+v err=%v", got, tc.want, exit, err)
			}
		})
	}
}

func TestAnswerToolOfferedOnlyAtSupportedVersion(t *testing.T) {
	for version, want := range map[string]bool{"": false, "1.6.0": false, "1.6.1": true} {
		root := t.TempDir()
		path := filepath.Join(root, "pi")
		if err := testenv.WriteExecutable(path, []byte("#!/bin/sh\ncat >/dev/null\n"), 0700); err != nil {
			t.Fatal(err)
		}
		turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "offer", Agent: adapter.AgentSpec{ID: "agt_test", Model: "fake-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, HarnessVersion: version, AgentTools: testToolsConfig(t, "agt_test")})
		if err != nil {
			t.Fatal(err)
		}
		for range turn.Events() {
		}
		_, _ = turn.Wait()
		var found bool
		_ = filepath.WalkDir(filepath.Join(root, "runtime"), func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Name() == "mcp.json" {
				data, _ := os.ReadFile(p)
				found = true
				if got := strings.Contains(string(data), "answer_tool=1"); got != want {
					t.Errorf("version %q: answer_tool offered=%t want %t\n%s", version, got, want, data)
				}
			}
			return nil
		})
		if !found {
			t.Fatalf("version %q: no mcp.json written", version)
		}
	}
}

// A Pi worker that keeps calling aimebu_submit_answer after "Answer accepted. End the turn now." never stops by itself (it looped until the
// turn limit). The fake Pi here does the same, one submit every 50 ms, and never exits: the turn must end on the first acceptance.
func TestSubmitAnswerEndsTurnOnAcceptance(t *testing.T) {
	root := t.TempDir()
	var lines []byte
	add := func(event any) {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, raw...), '\n')
	}
	args := map[string]any{"messages": []any{map[string]any{"room": "room_1", "body": "answer"}}}
	accepted := map[string]any{"content": []any{map[string]string{"type": "text", "text": agenttools.AnswerAccepted}}}
	add(map[string]any{"type": "session", "id": testSession})
	add(map[string]any{"type": "tool_execution_start", "toolCallId": "sub_1", "toolName": "mcp__aimebu__submit_answer", "args": args})
	add(map[string]any{"type": "tool_execution_end", "toolCallId": "sub_1", "toolName": "mcp__aimebu__submit_answer", "result": accepted, "isError": false})
	fixture := filepath.Join(root, "events.jsonl")
	if err := os.WriteFile(fixture, lines, 0600); err != nil {
		t.Fatal(err)
	}
	// The later calls carry the empty answer the real worker sent; they must not replace the accepted one.
	empty := map[string]any{"messages": []any{}}
	var loop []byte
	for _, event := range []any{
		map[string]any{"type": "tool_execution_start", "toolCallId": "again", "toolName": "mcp__aimebu__submit_answer", "args": empty},
		map[string]any{"type": "tool_execution_end", "toolCallId": "again", "toolName": "mcp__aimebu__submit_answer", "result": accepted, "isError": false},
	} {
		raw, _ := json.Marshal(event)
		loop = append(append(loop, raw...), '\n')
	}
	loopFile := filepath.Join(root, "loop.jsonl")
	if err := os.WriteFile(loopFile, loop, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\ncat " + fixture + "\nwhile :; do cat " + loopFile + "; sleep 0.05; done\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "accept", Agent: adapter.AgentSpec{ID: "agt_test", Model: "fake-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	var gotAnswer string
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for event := range turn.Events() {
			if event.Kind == adapter.EventFinalAnswer {
				gotAnswer = string(event.Answer)
			}
		}
	}()
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		_ = turn.Cancel()
		t.Fatal("the turn did not end after the answer was accepted")
	}
	exit, err := turn.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !exit.TerminalEvent || exit.ExitCode != 0 || exit.CancelIntent {
		t.Fatalf("exit=%+v, want a terminal exit 0 without cancel intent", exit)
	}
	var gotObj, wantObj any
	_ = json.Unmarshal([]byte(gotAnswer), &gotObj)
	_ = json.Unmarshal([]byte(`{"messages":[{"room":"room_1","body":"answer"}]}`), &wantObj)
	if !reflect.DeepEqual(gotObj, wantObj) {
		t.Fatalf("answer=%q", gotAnswer)
	}
}
