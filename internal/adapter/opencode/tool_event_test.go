package opencode

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// A finished tool part names the tool and carries its command, redacted, so a hung-tool report can say what is in flight.
func TestToolUseEventCarriesNameAndCommand(t *testing.T) {
	root := t.TempDir()
	stream := filepath.Join(root, "events.jsonl")
	lines := `{"type":"tool_use","sessionID":"` + testSession + `","part":{"tool":"bash","callID":"c1","state":{"status":"completed","input":{"command":"timeout 300 cargo test | tail -8 aak_secret"},"output":""}}}` + "\n"
	if err := os.WriteFile(stream, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	path, _ := script(t, root, "cat '"+stream+"'\n")
	turn, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), spec(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var got [][]adapter.ToolEvent
	for event := range turn.Events() {
		if event.Kind == adapter.EventActivity && len(event.Tools) > 0 {
			got = append(got, event.Tools)
		}
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	want := [][]adapter.ToolEvent{{{ID: "c1", Name: "bash", Command: "timeout 300 cargo test | tail -8 [redacted]"}, {ID: "c1", Done: true}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tool events = %+v, want %+v", got, want)
	}
}
