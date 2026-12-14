package pi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// A normal turn loads the generated command guard as an extension: the file lands in the private agent directory (a real file, which a Docker
// turn's layer leaves alone) and its path is passed to Pi as Pi itself sees it.
func TestNativeTurnLoadsTheCommandGuardExtension(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	argsPath := filepath.Join(root, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\ncat >/dev/null\n" +
		"printf '%s\\n' '{\"type\":\"session\",\"id\":\"" + testSession + "\"}' '{\"type\":\"turn_start\"}'" +
		" '{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"messages\\\":[]}\"}]}}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for name, patterns := range map[string][]string{"guarded": {"*cargo test*"}, "empty": nil} {
		t.Run(name, func(t *testing.T) {
			sum := sha256.Sum256([]byte("agt_guard"))
			agentDir := filepath.Join(root, "runtime", hex.EncodeToString(sum[:]))
			_ = os.Remove(filepath.Join(argsPath))
			turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(),
				adapter.TurnSpec{TurnID: "guard-" + name, Agent: adapter.AgentSpec{ID: "agt_guard", Model: "ollama-cloud/gemma4:31b", CommandGuardPatterns: patterns},
					CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_guard"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal,
					NotesJSON: json.RawMessage(`[]`)})
			if err != nil {
				t.Fatal(err)
			}
			for range turn.Events() {
			}
			if _, err := turn.Wait(); err != nil {
				t.Fatal(err)
			}
			extension := filepath.Join(agentDir, commandGuardExtensionFile)
			source, err := os.ReadFile(extension)
			if err != nil {
				t.Fatalf("the guard extension was not written: %v", err)
			}
			// The extension is loaded by path, after the config file was written, so the Docker layer never links over it.
			args, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(args), "--extension\n"+extension+"\n") {
				t.Fatalf("the turn does not load %s: %q", extension, args)
			}
			// The timeout part is on for a project with no pattern: a command that never returns still ends in ten minutes.
			if !strings.Contains(string(source), "defaultTimeoutSeconds = 600") || !strings.Contains(string(source), `pi.on("tool_call"`) {
				t.Fatalf("the extension lost its timeout or its hook:\n%s", source)
			}
			if patterns == nil {
				if !strings.Contains(string(source), "const patterns: string[] = [];") {
					t.Fatalf("an empty setting produced patterns:\n%s", source)
				}
			} else if !strings.Contains(string(source), `const patterns: string[] = ["*cargo test*"];`) {
				t.Fatalf("the project's pattern is missing:\n%s", source)
			}
			info, err := os.Stat(extension)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("the extension is not 0600: %v %v", info, err)
			}
		})
	}
}

// A Docker turn's extension lives in the private directory under the checkout, and the path passed to the harness is the one the container sees.
func TestDockerTurnPassesTheVisibleCommandGuardPath(t *testing.T) {
	checkout := t.TempDir()
	sum := sha256.Sum256([]byte("agt_docker_guard"))
	agentDir := filepath.Join(checkout, ".aimebu", "pi", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(agentDir, 0700); err != nil {
		t.Fatal(err)
	}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{ID: "agt_docker_guard", CommandGuardPatterns: []string{"timeout -k 10 300 *"}},
		CheckoutPath: checkout, VisibleCheckoutPath: "/mnt/checkout"}
	args, err := writeCommandGuardExtension(spec, agentDir)
	if err != nil {
		t.Fatal(err)
	}
	want := "/mnt/checkout/.aimebu/pi/" + hex.EncodeToString(sum[:]) + "/" + commandGuardExtensionFile
	if len(args) != 2 || args[0] != "--extension" || args[1] != want {
		t.Fatalf("args = %q, want the visible path %q", args, want)
	}
	if source, err := os.ReadFile(filepath.Join(agentDir, commandGuardExtensionFile)); err != nil || !strings.Contains(string(source), "timeout -k 10 300 *") {
		t.Fatalf("the host copy is not the generated guard: %v\n%s", err, source)
	}
}
