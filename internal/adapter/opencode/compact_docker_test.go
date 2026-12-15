package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// compactDockerLauncher writes a fake opencode-docker. On the feature probe it
// prints the features it is given and exits, as the real launcher does before
// it touches Docker; in command mode it records what it was given (its argv,
// the password it was forwarded, the command line, the forward list) and then
// runs body, whose stdout is the launcher's own.
func compactDockerLauncher(t *testing.T, root string, features []string, body string) (path, record, argv, runCommand, passwordValue string) {
	t.Helper()
	path = filepath.Join(root, "opencode-docker")
	record = filepath.Join(root, "record")
	argv = filepath.Join(root, "argv")
	runCommand = filepath.Join(root, "run-command")
	passwordValue = filepath.Join(root, "password-value")
	source := "#!/bin/sh\nif [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then\n"
	for _, feature := range features {
		source += "  echo " + shellQuote(feature) + "\n"
	}
	source += "  exit 0\nfi\n" +
		"{ printf 'ARGV:'; for a in \"$@\"; do printf '[%s]' \"$a\"; done; printf '\\n'; } > " + shellQuote(argv) + "\n" +
		"printf '%s' \"$OPENCODE_SERVER_PASSWORD\" > " + shellQuote(passwordValue) + "\n" +
		"printf '%s' \"$HARNESS_DOCKER_RUN_COMMAND\" > " + shellQuote(runCommand) + "\n" +
		"{ printf 'FORWARD=%s\\n' \"$HARNESS_DOCKER_FORWARD_ENV\"; printf 'STOP_GRACE=%s\\n' \"$HARNESS_DOCKER_STOP_GRACE\";" +
		" printf 'TIMEOUT=%s\\n' \"$HARNESS_DOCKER_TIMEOUT_SECONDS\"; printf 'SESSION=%s\\n' \"$AIMEBU_OPENCODE_COMPACT_SESSION\";" +
		" printf 'PROVIDER=%s\\n' \"$AIMEBU_OPENCODE_COMPACT_PROVIDER\"; printf 'MODEL=%s\\n' \"$AIMEBU_OPENCODE_COMPACT_MODEL\";" +
		" printf 'DIRECTORY=%s\\n' \"$AIMEBU_OPENCODE_COMPACT_DIRECTORY\"; printf 'DB=%s\\n' \"$OPENCODE_DB\";" +
		" printf 'OLLAMA=%s\\n' \"$OLLAMA_API_KEY\";" +
		" printf 'DRIVER_BYTES=%s\\n' \"$(printf %s \"$AIMEBU_OPENCODE_COMPACT_JS\" | wc -c)\"; } > " + shellQuote(record) + "\n" +
		body + "\n"
	if err := testenv.WriteExecutable(path, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	return path, record, argv, runCommand, passwordValue
}

// compactDockerSpec is a Docker compaction the way the supervisor sends it.
func compactDockerSpec(checkout, launcher string) adapter.TurnSpec {
	return adapter.TurnSpec{
		TurnID:               "turn_compact",
		Agent:                adapter.AgentSpec{ID: "agt_compact", Tool: "opencode", Variant: "docker", Model: "acme/big-model"},
		NativeSessionHandle:  "ses_compact",
		NativeSessionStarted: true,
		CheckoutPath:         checkout,
		Mode:                 adapter.ModeNormal,
		LauncherPath:         launcher,
	}
}

func TestCompactDockerDrivesOneCommandModeSession(t *testing.T) {
	root := t.TempDir()
	result := filepath.Join(root, "result")
	if err := os.WriteFile(result, []byte("{\"ok\":true,\"before\":120,\"after\":7}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path, record, argv, runCommand, passwordValue := compactDockerLauncher(t, root,
		[]string{"forward_env", "run_command", "run_command_forward_env"}, "cat "+shellQuote(result)+"; exit 0")
	checkout := t.TempDir()
	compaction, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), compactDockerSpec(checkout, path))
	if err != nil {
		t.Fatal(err)
	}
	if compaction.PreTokens != 120 || compaction.PostTokens != 7 {
		t.Fatalf("compaction = %+v, want 120 -> 7", compaction)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{
		"SESSION=ses_compact", "PROVIDER=acme", "MODEL=big-model", "DIRECTORY=" + checkout,
		"STOP_GRACE=" + compactStopGrace, "TIMEOUT=180",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("launcher record misses %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "FORWARD=") || !strings.Contains(got, "OPENCODE_SERVER_PASSWORD") ||
		!strings.Contains(got, compactDriverEnv) {
		t.Fatalf("the forward list misses the compaction's own names:\n%s", got)
	}
	// The driver source rides the forwarded variable, and the command line
	// names it: the value itself is in no argument list.
	if !strings.Contains(got, "DRIVER_BYTES=") || strings.HasSuffix(strings.TrimSpace(got), "DRIVER_BYTES=0") {
		t.Fatalf("the driver source was not forwarded:\n%s", got)
	}
	command, err := os.ReadFile(runCommand)
	if err != nil {
		t.Fatal(err)
	}
	if string(command) != compactDockerCommand {
		t.Fatalf("run command = %q, want %q", string(command), compactDockerCommand)
	}
	argvData, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	password, err := os.ReadFile(passwordValue)
	if err != nil {
		t.Fatal(err)
	}
	if len(password) != 64 {
		t.Fatalf("forwarded password has %d bytes, want 64 hex characters", len(password))
	}
	if strings.Contains(string(argvData), string(password)) {
		t.Fatalf("the password reached the launcher's argv: %q", string(argvData))
	}
	if strings.Contains(string(command), string(password)) {
		t.Fatalf("the password reached the command line: %q", string(command))
	}
}

func TestCompactDockerRefusesAnOldLauncher(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features []string
		want     string
	}{
		{"no command mode", []string{"forward_env"}, adapter.FeatureRunCommand},
		{"no forwarding to a command", []string{"forward_env", "run_command"}, adapter.FeatureRunCommandForwardEnv},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path, record, _, _, _ := compactDockerLauncher(t, root, tc.features, "exit 0")
			_, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), compactDockerSpec(t.TempDir(), path))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "update harness-docker") {
				t.Fatalf("error = %v, want the update refusal naming %s", err, tc.want)
			}
			if _, err := os.Stat(record); !os.IsNotExist(err) {
				t.Fatalf("the launcher ran the command despite the missing feature (record %v)", err)
			}
		})
	}
}

func TestCompactDockerMapsTheLauncherExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		{"unconfirmed stop", 125, "could not confirm"},
		{"an image before command runs", 126, "rebuild"},
		{"a stopped session", 143, "stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path, _, _, _, _ := compactDockerLauncher(t, root,
				[]string{"forward_env", "run_command", "run_command_forward_env"}, "exit "+strconv.Itoa(tc.code))
			_, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), compactDockerSpec(t.TempDir(), path))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

// TestCompactDockerTrustsTheResultLine keeps the driver's record the source
// of truth: an error record wins whatever the exit was, an ok record with a
// non-zero exit is still an error, and a line without the driver's own
// discriminator (ok:true with both counts, or a non-empty error) is no record
// at all — the exit code answers instead.
func TestCompactDockerTrustsTheResultLine(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		record string
		want   string
	}{
		{"an error record on the driver's exit", 1, `{"error":"auth","message":"the compaction server answered an unauthenticated request with 200"}`, "unauthenticated"},
		{"an error record on a clean exit", 0, `{"error":"auth","message":"the compaction server answered an unauthenticated request with 200"}`, "unauthenticated"},
		{"an error record on a stop", 143, `{"error":"summarize","message":"the summarize request was not confirmed"}`, "not confirmed"},
		{"an ok record on the driver's exit", 1, `{"ok":true,"before":120,"after":7}`, "exit 1"},
		{"a stray empty object on a clean exit", 0, `{}`, "no result line"},
		{"token counts without the ok flag", 0, `{"before":1,"after":2}`, "no result line"},
		{"an ok flag without the counts", 0, `{"ok":true}`, "no result line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			result := filepath.Join(root, "result")
			if err := os.WriteFile(result, []byte(tc.record+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			path, _, _, _, _ := compactDockerLauncher(t, root,
				[]string{"forward_env", "run_command", "run_command_forward_env"},
				"cat "+shellQuote(result)+"; exit "+strconv.Itoa(tc.code))
			_, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), compactDockerSpec(t.TempDir(), path))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to name %q", err, tc.want)
			}
			if tc.name == "an ok record on the driver's exit" && !strings.Contains(err.Error(), tc.record) {
				t.Fatalf("error = %v, want it to carry the record %s", err, tc.record)
			}
		})
	}
}

// TestCompactDockerKeepsTheResultLineOfASwiftLauncher reads the result line
// through Wait itself: a launcher that prints the line and ends at once must
// never lose it between the process exit and the parse.
func TestCompactDockerKeepsTheResultLineOfASwiftLauncher(t *testing.T) {
	root := t.TempDir()
	result := filepath.Join(root, "result")
	if err := os.WriteFile(result, []byte("{\"ok\":true,\"before\":120,\"after\":7}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path, _, _, _, _ := compactDockerLauncher(t, root,
		[]string{"forward_env", "run_command", "run_command_forward_env"}, "cat "+shellQuote(result)+"; exit 0")
	compaction, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), compactDockerSpec(t.TempDir(), path))
	if err != nil {
		t.Fatal(err)
	}
	if compaction.PreTokens != 120 || compaction.PostTokens != 7 {
		t.Fatalf("compaction = %+v, want 120 -> 7", compaction)
	}
}

// TestCompactDockerMatchesTheTurnEnvironment keeps the compaction's launcher
// environment at parity with a Docker turn's: an owner's reference to a
// variable the adapter sets itself or forwards by name must be dropped, not
// let to replace the compaction's values.
func TestCompactDockerMatchesTheTurnEnvironment(t *testing.T) {
	t.Setenv("OWNER_SECRET", "owner-value")
	t.Setenv("OLLAMA_API_KEY", "host-key")
	root := t.TempDir()
	result := filepath.Join(root, "result")
	if err := os.WriteFile(result, []byte("{\"ok\":true,\"before\":120,\"after\":7}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path, record, _, _, _ := compactDockerLauncher(t, root,
		[]string{"forward_env", "run_command", "run_command_forward_env"}, "cat "+shellQuote(result)+"; exit 0")
	spec := compactDockerSpec(t.TempDir(), path)
	spec.LauncherEnvRefs = map[string]string{"OPENCODE_DB": "OWNER_SECRET", "OLLAMA_API_KEY": "OWNER_SECRET"}
	_, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	dbLine, ollamaLine := "", ""
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "DB=") {
			dbLine = line
		}
		if strings.HasPrefix(line, "OLLAMA=") {
			ollamaLine = line
		}
	}
	if !strings.HasSuffix(dbLine, "opencode.db") || strings.Contains(dbLine, "owner-value") {
		t.Fatalf("the owner's reference replaced the database path: %q", dbLine)
	}
	if ollamaLine != "OLLAMA=host-key" {
		t.Fatalf("the owner's reference replaced the forwarded key: %q", ollamaLine)
	}
}

func TestCompactDockerRefusesAnUnparsableResult(t *testing.T) {
	root := t.TempDir()
	path, _, _, _, _ := compactDockerLauncher(t, root,
		[]string{"forward_env", "run_command", "run_command_forward_env"}, "echo 'the server never started'; exit 0")
	_, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), compactDockerSpec(t.TempDir(), path))
	if err == nil || !strings.Contains(err.Error(), "no result line") {
		t.Fatalf("error = %v, want the missing result line", err)
	}
}

// TestCompactDockerCancelsWithTheTerminateFirst proves a cancel sends TERM to
// the launcher's process group first and keeps the kill back until the grace
// has passed: the launcher stops the in-container server itself, which a plain
// kill would leave running.
func TestCompactDockerCancelsWithTheTerminateFirst(t *testing.T) {
	root := t.TempDir()
	signals := filepath.Join(root, "signals")
	body := "trap 'echo TERM >> " + shellQuote(signals) + "' TERM\n" +
		"echo started > " + shellQuote(filepath.Join(root, "started")) + "\n" +
		"while :; do sleep 0.1; done\n"
	path, _, _, _, _ := compactDockerLauncher(t, root,
		[]string{"forward_env", "run_command", "run_command_forward_env"}, body)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := (&Adapter{Command: path, Variant: "docker"}).Compact(ctx, compactDockerSpec(t.TempDir(), path))
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake launcher never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	cancel()
	err := <-done
	elapsed := time.Since(start)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cancellation", err)
	}
	if elapsed < compactKillGrace-500*time.Millisecond || elapsed > 20*time.Second {
		t.Fatalf("cancel returned after %s, want the kill held back for the %s grace", elapsed, compactKillGrace)
	}
	recorded, err := os.ReadFile(signals)
	if err != nil || string(recorded) != "TERM\n" {
		t.Fatalf("signals = %q (%v), want one terminate and no kill of the live process", recorded, err)
	}
}
