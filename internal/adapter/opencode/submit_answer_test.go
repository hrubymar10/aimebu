package opencode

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
	"github.com/hrubymar10/aimebu/v2/internal/adapter/adaptertest"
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
			add(map[string]any{"type": "step_start", "sessionID": testSession})
			for i := 0; i < tc.calls; i++ {
				body := "first"
				if i == tc.calls-1 {
					body = "second"
				}
				var input any = map[string]any{"messages": []any{map[string]any{"room": "room_1", "body": body}}}
				if tc.bad {
					input = map[string]any{"messages": "not a list"}
				}
				add(map[string]any{"type": "tool_use", "sessionID": testSession, "part": map[string]any{"tool": "aimebu_submit_answer", "callID": body, "state": map[string]any{"status": "completed", "input": input}}})
			}
			add(map[string]any{"type": "step_start", "sessionID": testSession})
			if tc.calls == 0 || tc.bad {
				add(map[string]any{"type": "text", "sessionID": testSession, "part": map[string]any{"text": tc.want}})
			} else if tc.calls == 2 {
				add(map[string]any{"type": "text", "sessionID": testSession, "part": map[string]any{"text": "trailing narration"}})
			}
			add(map[string]any{"type": "step_finish", "sessionID": testSession, "part": map[string]any{"reason": "stop"}})
			fixture := filepath.Join(root, "events.jsonl")
			if err := os.WriteFile(fixture, lines, 0600); err != nil {
				t.Fatal(err)
			}
			path, _ := script(t, root, "cat "+fixture+"\n")
			turn, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), spec(t, root))
			if err != nil {
				t.Fatal(err)
			}
			events, exit, err := drain(t, turn)
			if err != nil || !exit.TerminalEvent {
				t.Fatalf("exit=%+v err=%v", exit, err)
			}
			var got string
			for _, event := range events {
				if event.Kind == adapter.EventFinalAnswer {
					got = string(event.Answer)
				}
			}
			var gotObject, wantObject any
			_ = json.Unmarshal([]byte(got), &gotObject)
			_ = json.Unmarshal([]byte(tc.want), &wantObject)
			if !reflect.DeepEqual(gotObject, wantObject) {
				t.Fatalf("answer=%q want=%q", got, tc.want)
			}
		})
	}
}

func TestAnswerToolOfferedOnlyAtSupportedVersion(t *testing.T) {
	for version, want := range map[string]bool{"": false, "1.19.5": false, "1.19.6": true} {
		root := t.TempDir()
		capture := filepath.Join(root, "config.json")
		path := filepath.Join(root, "opencode")
		body := "#!/bin/sh\nprintf '%s' \"$OPENCODE_CONFIG_CONTENT\" > " + capture + "\ncat >/dev/null\ncat " + fixture(t, "ok.jsonl") + "\n"
		if err := testenv.WriteExecutable(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		turnSpec := spec(t, root)
		turnSpec.HarnessVersion = version
		turn, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), turnSpec)
		if err != nil {
			t.Fatal(err)
		}
		if _, exit, err := drain(t, turn); err != nil || !exit.TerminalEvent {
			t.Fatalf("exit=%+v err=%v", exit, err)
		}
		data, _ := os.ReadFile(capture)
		if got := strings.Contains(string(data), "answer_tool=1"); got != want {
			t.Fatalf("version %q: answer_tool offered=%t want %t\n%s", version, got, want, data)
		}
	}
}

// An OpenCode worker that keeps calling aimebu_submit_answer after "Answer accepted. End the turn now." never stops by itself (it looped
// until the turn limit). The fake OpenCode here does the same, one submit every 50 ms, and never exits: the turn must end on the first
// acceptance.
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
	// OpenCode carries a tool result as a string in state.output (the shape of the real turn turn_01M973MPEQ81B3YTWVF4TFAHF0's stream),
	// not as an MCP content object.
	accepted := agenttools.AnswerAccepted
	add(map[string]any{"type": "step_start", "sessionID": testSession})
	add(map[string]any{"type": "tool_use", "sessionID": testSession, "part": map[string]any{"tool": "aimebu_submit_answer", "callID": "sub_1", "state": map[string]any{"status": "completed", "input": args, "output": accepted}}})
	fixture := filepath.Join(root, "events.jsonl")
	if err := os.WriteFile(fixture, lines, 0600); err != nil {
		t.Fatal(err)
	}
	// The later calls carry the empty answer the real worker sent; they must not replace the accepted one.
	empty := map[string]any{"messages": []any{}}
	var loop []byte
	for _, event := range []any{
		map[string]any{"type": "tool_use", "sessionID": testSession, "part": map[string]any{"tool": "aimebu_submit_answer", "callID": "again", "state": map[string]any{"status": "completed", "input": empty, "output": accepted}}},
	} {
		raw, _ := json.Marshal(event)
		loop = append(append(loop, raw...), '\n')
	}
	loopFile := filepath.Join(root, "loop.jsonl")
	if err := os.WriteFile(loopFile, loop, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "opencode")
	script := "#!/bin/sh\ncat >/dev/null\ncat " + fixture + "\nwhile :; do cat " + loopFile + "; sleep 0.05; done\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), spec(t, root))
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

// After submit_answer is accepted, OpenCode may still emit trailing tool parts while it is stopped; those belong to no turn outcome and
// must not reach the conversation log, while the accepting call itself stays logged.
func TestAcceptedAnswerIgnoresLaterToolEvents(t *testing.T) {
	type m = map[string]any
	root := t.TempDir()
	args := map[string]any{"messages": []any{map[string]any{"room": "room_1", "body": "answer"}}}
	stream := adaptertest.ConversationStream(t, root,
		m{"type": "step_start", "sessionID": testSession},
		m{"type": "tool_use", "sessionID": testSession, "part": m{"tool": "aimebu_submit_answer", "callID": "sub_1", "state": m{"status": "completed", "input": args, "output": agenttools.AnswerAccepted}}},
		m{"type": "tool_use", "sessionID": testSession, "part": m{"tool": "bash", "callID": "after_1", "state": m{"status": "completed", "input": m{"command": "echo after"}, "output": "after output"}}},
		m{"type": "text", "sessionID": testSession, "part": m{"text": "late narration"}},
		m{"type": "step_finish", "sessionID": testSession, "part": m{"reason": "stop"}},
	)
	path := filepath.Join(root, "opencode")
	script := "#!/bin/sh\ncat >/dev/null\ncat '" + stream + "'\nsleep 30\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	records := adaptertest.ConversationRecords(t, &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}, spec(t, root))
	if len(records) != 2 {
		t.Fatalf("conversation records after acceptance = %+v, want only the accepting call and its result", records)
	}
	if records[0].Kind != adapter.ConversationToolCall || !strings.HasPrefix(records[0].Text, "aimebu_submit_answer ") {
		t.Fatalf("accepting tool call was not logged: %+v", records[0])
	}
	if records[1].Kind != adapter.ConversationToolResult || records[1].Text != "aimebu_submit_answer\n"+agenttools.AnswerAccepted {
		t.Fatalf("accepting tool result was not logged: %+v", records[1])
	}
	for _, record := range records {
		if strings.Contains(record.Text, "after_1") || strings.Contains(record.Text, "echo after") {
			t.Fatalf("post-acceptance tool event reached the conversation log: %+v", record)
		}
	}
}

// The real stream carries a tool result as a string in state.output (turn turn_01M973MPEQ81B3YTWVF4TFAHF0's), but the matcher must also
// read an MCP content object, the shape the toolbox's own result takes in other clients.
func TestToolResultTextShapes(t *testing.T) {
	for name, raw := range map[string]string{
		"string":        `"Answer accepted. End the turn now."`,
		"content block": `{"content":[{"type":"text","text":"Answer accepted. End the turn now."}],"isError":false}`,
		"other text":    `"not the acceptance"`,
	} {
		got := toolResultText(json.RawMessage(raw))
		if name == "other text" {
			if got == agenttools.AnswerAccepted {
				t.Fatalf("%s: matched the acceptance", name)
			}
			continue
		}
		if got != agenttools.AnswerAccepted {
			t.Fatalf("%s: got %q", name, got)
		}
	}
}

// Accepting submit_answer ends the turn at the tool result, before OpenCode finishes the step, but the accepting step still spent tokens and
// money: its own step_finish stays part of the turn's usage and cost, while anything after that step is ignored.
func TestAcceptedAnswerKeepsAcceptingStepUsage(t *testing.T) {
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
	add(map[string]any{"type": "step_start", "sessionID": testSession})
	add(map[string]any{"type": "tool_use", "sessionID": testSession, "part": map[string]any{"tool": "aimebu_submit_answer", "callID": "sub_1", "state": map[string]any{"status": "completed", "input": args, "output": agenttools.AnswerAccepted}}})
	add(map[string]any{"type": "step_finish", "sessionID": testSession, "part": map[string]any{"reason": "tool-calls", "cost": 0.004, "tokens": map[string]any{"input": 5, "output": 2, "cache": map[string]any{"read": 7, "write": 3}}}})
	add(map[string]any{"type": "step_start", "sessionID": testSession})
	add(map[string]any{"type": "step_finish", "sessionID": testSession, "part": map[string]any{"reason": "stop", "cost": 9, "tokens": map[string]any{"input": 100, "output": 100, "cache": map[string]any{"read": 100, "write": 100}}}})
	fixture := filepath.Join(root, "events.jsonl")
	if err := os.WriteFile(fixture, lines, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "opencode")
	script := "#!/bin/sh\ncat >/dev/null\ncat " + fixture + "\nsleep 30\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), spec(t, root))
	if err != nil {
		t.Fatal(err)
	}
	events, exit, err := drain(t, turn)
	if err != nil || !exit.TerminalEvent || exit.ExitCode != 0 || exit.CancelIntent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	var usage *adapter.Usage
	var answer string
	for _, event := range events {
		switch event.Kind {
		case adapter.EventUsage:
			usage = event.Usage
		case adapter.EventFinalAnswer:
			answer = string(event.Answer)
		}
	}
	if usage == nil || usage.Partial || usage.TokensIn == nil || *usage.TokensIn != 5 || usage.TokensOut == nil || *usage.TokensOut != 2 ||
		usage.TokensCacheRead == nil || *usage.TokensCacheRead != 7 || usage.TokensCacheWrite == nil || *usage.TokensCacheWrite != 3 ||
		usage.ContextUsed == nil || *usage.ContextUsed != 17 || usage.CostEstimate == nil || *usage.CostEstimate != 0.004 {
		t.Fatalf("usage=%+v, want the accepting step's non-partial usage and cost only", usage)
	}
	if !strings.Contains(answer, `"body":"answer"`) {
		t.Fatalf("answer=%q", answer)
	}
}

// TestAcceptedSubmitStillEmitsTheFinalAnswerEvent: after aimebu_submit_answer is accepted OpenCode stops, and the
// adapter emits the recorded tool input as the turn's EventFinalAnswer on the way out (opencode.go's run: submitted
// becomes the candidate and the terminal emit sends it). That stdout event is the replay the supervisor must drop
// behind the endpoint-accepted answer; this test guards the adapter side of that sequence — the exact bytes and the
// exact emission — so the supervisor's replay rule keeps matching what OpenCode actually sends.
func TestAcceptedSubmitStillEmitsTheFinalAnswerEvent(t *testing.T) {
	type m = map[string]any
	root := t.TempDir()
	// The accepted tool input is the answer the model sent, the same object the toolbox POSTed to the endpoint;
	// the replayed event must be byte-identical to it (opencode.go keeps state.input as is).
	args := m{"messages": []any{m{"room": "room_1", "body": "answer"}}}
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	stream := adaptertest.ConversationStream(t, root,
		m{"type": "step_start", "sessionID": testSession},
		m{"type": "tool_use", "sessionID": testSession, "part": m{"tool": "aimebu_submit_answer", "callID": "sub_1",
			"state": m{"status": "completed", "input": json.RawMessage(input), "output": agenttools.AnswerAccepted}}},
		m{"type": "step_start", "sessionID": testSession},
		m{"type": "step_finish", "sessionID": testSession, "part": m{"reason": "stop", "cost": 0.01, "tokens": m{"input": 5, "output": 2}}},
	)
	path, _ := script(t, root, "cat "+stream+"\n")
	turn, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), spec(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var answers []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range turn.Events() {
			if event.Kind == adapter.EventFinalAnswer {
				answers = append(answers, string(event.Answer))
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = turn.Cancel()
		t.Fatal("the turn never ended after the accepted submit")
	}
	exit, err := turn.Wait()
	if err != nil || !exit.TerminalEvent || exit.ExitCode != 0 || exit.CancelIntent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	if len(answers) != 1 {
		t.Fatalf("got %d final answer events (%q), want exactly one with the accepted input's bytes", len(answers), answers)
	}
	if answers[0] != string(input) {
		t.Fatalf("the replayed answer %q is not the accepted tool input %q", answers[0], input)
	}
}
