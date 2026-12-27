package codex

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
)

// TestLiveCommandGuardDockerTurnBlocksTheCommand is the opt-in Docker canary
// of the command guard: a real cold `codex exec` in the local harness image,
// with the hook the adapter generates for a Docker turn (its script and
// pattern paths the way the container sees them, its base URL rewritten to
// host.docker.internal), mounted from the repository's own tmp/ tree. The
// model asks for a blocked `touch`; the hook must refuse it in-container with
// only the image's tools, the marker must never appear, and the model must
// read the refusal.
//
// The container overrides the harness image's compose labels, gets a unique
// name, a hard timeout and a cleanup that removes it even on failure, like
// the otel Docker canary.
func TestLiveCommandGuardDockerTurnBlocksTheCommand(t *testing.T) {
	if os.Getenv("AIMEBU_LIVE_CODEX_GUARD_DOCKER") != "1" {
		t.Skip("set AIMEBU_LIVE_CODEX_GUARD_DOCKER=1 to run the cold Docker command-guard canary (needs docker and the harness image)")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("Docker is not installed")
	}
	const image = "harness-docker:38c1024"
	out, err := exec.Command("docker", "images", "--format", "{{.Repository}}:{{.Tag}}", image).CombinedOutput()
	if err != nil {
		t.Skipf("docker images failed: %s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), image) {
		t.Skipf("the harness image is not available")
	}
	guard := newCommandGuardFixtureOnAllInterfaces()
	defer guard.server.Close()
	api, apiCalls, bodies := guardFakeAPIOnAllInterfaces("/work/marker-guard-test")
	defer api.Close()

	// The checkout lives under the repository's tmp/ tree (never /tmp) and is
	// mounted at /work, the visible path the adapter's own translation
	// produces for this spec.
	repo, err := filepath.EvalSymlinks(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tmpRoot := filepath.Join(repo, "tmp")
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	checkout, err := os.MkdirTemp(tmpRoot, "guard-docker-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(checkout)

	spec := adapter.TurnSpec{
		TurnID:              "cmdguard-live-docker",
		CheckoutPath:        checkout,
		VisibleCheckoutPath: "/work",
		Mode:                adapter.ModeNormal,
		NotesJSON:           json.RawMessage(`[]`),
		Agent: adapter.AgentSpec{
			ID:                   "agt_cmdguard_live",
			Tool:                 "codex",
			Variant:              "docker",
			Model:                "gpt-5",
			CommandGuardPatterns: []string{"*touch /work/marker-guard-test*"},
		},
		AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_cmdguard_live", ServerURL: guard.server.URL, Key: "aak_live_guard_test", Command: "/usr/bin/aimebu"},
	}
	a := &Adapter{Variant: "docker", AuthPath: "unused"}
	runtimeDir, err := a.prepareRuntime(spec, userMCP{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake-local-test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	guardArgs, _, guardInstalled, err := a.commandGuard(spec, runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	if !guardInstalled {
		t.Fatal("the Docker turn did not install the command guard")
	}
	visibleRuntime, err := adapter.VisiblePath(spec, runtimeDir)
	if err != nil {
		t.Fatal(err)
	}

	name := fmt.Sprintf("guard-live-test-%d", time.Now().UnixNano())
	cleanup := func() { _ = exec.Command("docker", "rm", "-f", name).Run() }
	cleanup()
	t.Cleanup(cleanup)

	args := []string{"run", "--rm", "--name", name,
		"--label", "com.docker.compose.service=guard-live-test",
		"--label", "com.docker.compose.project=guard-live-test",
		"--stop-timeout", "5",
		"-v", checkout + ":/work",
		"-w", "/work",
		"--add-host", "host.docker.internal:host-gateway",
		"-e", "HOME=/tmp",
		"-e", "OPENAI_API_KEY=sk-fake-local-test",
		"-e", "AIMEBU_AGENT_KEY=aak_live_guard_test",
		"-e", "CODEX_HOME=" + visibleRuntime,
		image, "codex", "-C", "/work"}
	args = append(args, guardArgs...)
	args = append(args, "--dangerously-bypass-hook-trust",
		"-c", `model_providers.local={name="local",base_url="`+strings.Replace(api.URL, "127.0.0.1", "host.docker.internal", 1)+`/v1",wire_api="responses",env_key="OPENAI_API_KEY"}`,
		"-c", `model_provider="local"`,
		"--dangerously-bypass-approvals-and-sandbox", "exec", "--ignore-user-config", "--json", "-m", "gpt-5", "-")

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(stdin, "hi\n")
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		t.Fatalf("the Docker turn hit the test deadline: %v\nstdout=%s\nstderr=%s", waitErr, stdout.String(), stderr.String())
	}
	if waitErr != nil {
		t.Fatalf("the Docker turn failed: %v\nstdout=%s\nstderr=%s", waitErr, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `"type":"turn.completed"`) {
		t.Fatalf("the Docker turn did not complete: %s\nstderr=%s", stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(checkout, "marker-guard-test")); err == nil {
		t.Fatalf("the blocked command ran in the container: the marker exists")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got := apiCalls.Load(); got < 2 {
		t.Fatalf("the model was called %d times, want at least 2", got)
	}
	if guard.deniesCount() == 0 {
		t.Fatalf("the guard endpoint was never asked to deny; the hook did not fire in the container")
	}
	// Codex 0.180.0 re-requests the turn when the response stream cuts before
	// completion ("Reconnecting…"), so which call carries the tool output is
	// an implementation detail; any call carrying it proves the refusal was
	// fed back. Codex prefixes the reason with "Command blocked by PreToolUse
	// hook: " and drops the sentence's trailing period, so the match is on the
	// sentence without it.
	refusalText := strings.TrimSuffix(commandguard.Refusal, ".")
	refusalBody := -1
	for i, body := range *bodies {
		if strings.Contains(body, refusalText) {
			refusalBody = i
			break
		}
	}
	if refusalBody < 0 {
		t.Fatalf("no model call carries the command-guard refusal (%d calls):\n%.2000s", len(*bodies), strings.Join(*bodies, "\n---\n"))
	}
}
