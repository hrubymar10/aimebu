package pi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// quoteShellLines renders one shell word per line, each single-quoted.
func quoteShellLines(lines []string) string {
	words := make([]string, len(lines))
	for i, line := range lines {
		words[i] = "'" + strings.ReplaceAll(line, "'", `'\''`) + "'"
	}
	return strings.Join(words, " ")
}

// The compact's process runs where the turn's does, so its --session-dir is the checkout path the harness sees: a
// Docker turn's checkout is mirrored under another path, and a host path there would have Pi start a new session
// instead of compacting the stored one.
func TestCompactUsesTheVisibleSessionDir(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "launcher")
	argvPath := filepath.Join(root, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + quoteShellLines([]string{argvPath}) + "\nexit 1\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: path, AllowNative: true}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root,
		NativeSessionHandle: testSession, LauncherPath: path}
	if _, err := a.Compact(context.Background(), spec); err == nil {
		t.Fatal("a launcher that exits 1 must fail the compact")
	}
	hostSessionDir := filepath.Join(root, ".aimebu", "pi-sessions", func() string {
		sum := sha256.Sum256([]byte("agt_test"))
		return hex.EncodeToString(sum[:])
	}())
	spec.VisibleCheckoutPath = "/workspace/project"
	if _, err := a.Compact(context.Background(), spec); err == nil {
		t.Fatal("a launcher that exits 1 must fail the compact")
	}
	raw, err := os.ReadFile(argvPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var seen []string
	for i, line := range lines {
		if line == "--session-dir" && i+1 < len(lines) {
			seen = append(seen, lines[i+1])
		}
	}
	if len(seen) != 2 || seen[0] != hostSessionDir || seen[1] != filepath.Join(spec.VisibleCheckoutPath, ".aimebu", "pi-sessions", filepath.Base(hostSessionDir)) {
		t.Fatalf("session dirs = %v, want %q then the visible path", seen, hostSessionDir)
	}
}
