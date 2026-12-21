package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// The compact process must run through the same launcher argv and environment
// references as the turn (Start in pi.go): an owner's launcher wrapper wraps it
// too, and an env value configured by reference is only found through
// LauncherEnv. A Docker turn's own variables stay protected
// (dockerLauncherRefs), so a reference to one of them is dropped.
func TestCompactRunsThroughLauncherArgsAndEnvRefs(t *testing.T) {
	t.Setenv("COMPACT_SOURCE_VAR", "source-value")
	compaction := `{"type":"compaction_end","result":{"tokensBefore":2125,"estimatedTokensAfter":2033}}`
	root := t.TempDir()
	path := filepath.Join(root, "launcher")
	argvPath := filepath.Join(root, "argv")
	// The owner arg must come before --mode: LauncherArgs prepends the
	// owner's argv to the adapter's protocol flags. The referenced env
	// variable must carry its source's value. Reading stdin first keeps the
	// process alive until Compact writes its request, so the write cannot hit
	// a broken pipe when the machine is loaded.
	script := "#!/bin/sh\n" +
		"read request\n" +
		"printf '%s\\n' \"$@\" >> " + strings.ReplaceAll(argvPath, "'", `'\''`) + "\n" +
		"if [ \"$1\" != \"--owner-flag\" ] || [ \"$2\" != \"--mode\" ]; then exit 3; fi\n" +
		"if [ \"$COMPACT_PROBE\" != \"source-value\" ]; then exit 4; fi\n" +
		"printf '%s\\n' '" + compaction + "'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	compact, err := (&Adapter{Command: "unused", AllowNative: true}).Compact(context.Background(), adapter.TurnSpec{
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root,
		NativeSessionHandle: testSession, LauncherPath: path, LauncherArgs: []string{"--owner-flag"},
		LauncherEnvRefs: map[string]string{"COMPACT_PROBE": "COMPACT_SOURCE_VAR"}})
	if err != nil || compact.PreTokens != 2125 || compact.PostTokens != 2033 {
		t.Fatalf("compact=%+v err=%v", compact, err)
	}
	raw, err := os.ReadFile(argvPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	// The owner's argv is prepended: its flag must land before --mode rpc.
	mode := -1
	for i, line := range lines {
		if line == "--mode" {
			mode = i
			break
		}
	}
	if mode < 1 || lines[0] != "--owner-flag" || lines[mode-1] != "--owner-flag" || lines[mode+1] != "rpc" {
		t.Fatalf("argv = %q, want the owner's flag first and the protocol flags after it", lines)
	}
}

func TestCompactDockerDropsRefsToItsOwnVariables(t *testing.T) {
	t.Setenv("COMPACT_SOURCE_VAR", "source-value")
	compaction := `{"type":"compaction_end","result":{"tokensBefore":2125,"estimatedTokensAfter":2033}}`
	root := t.TempDir()
	path := filepath.Join(root, "launcher")
	envPath := filepath.Join(root, "env")
	// A Docker compact runs with PI_LAUNCH_FLAGS= set by the adapter itself; a
	// launcher env reference that would swap in an owner's value for it is
	// dropped (dockerLauncherRefs), while an ordinary reference passes.
	// Reading stdin first keeps the process alive until Compact writes its
	// request, so the write cannot hit a broken pipe.
	script := "#!/bin/sh\n" +
		"read request\n" +
		"env | grep -E '^(PI_LAUNCH_FLAGS|COMPACT_PROBE)=' | sort > " + strings.ReplaceAll(envPath, "'", `'\''`) + "\n" +
		"if [ \"$PI_LAUNCH_FLAGS\" != \"\" ] || [ \"$COMPACT_PROBE\" != \"source-value\" ]; then exit 4; fi\n" +
		"printf '%s\\n' '" + compaction + "'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	compact, err := (&Adapter{Command: "unused", Variant: "docker"}).Compact(context.Background(), adapter.TurnSpec{
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root,
		NativeSessionHandle: testSession, LauncherPath: path,
		LauncherEnvRefs: map[string]string{"PI_LAUNCH_FLAGS": "COMPACT_SOURCE_VAR", "COMPACT_PROBE": "COMPACT_SOURCE_VAR"}})
	if err != nil || compact.PreTokens != 2125 || compact.PostTokens != 2033 {
		t.Fatalf("compact=%+v err=%v", compact, err)
	}
	raw, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 || lines[0] != "COMPACT_PROBE=source-value" || lines[1] != "PI_LAUNCH_FLAGS=" {
		t.Fatalf("docker compact env = %q, want the ordinary ref resolved and PI_LAUNCH_FLAGS kept empty", lines)
	}
}
