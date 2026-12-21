package opencode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// A normal turn on a project with a command guard carries it as its own `permission.bash` key per pattern, all "deny", and never as a catch-all
// key: OpenCode takes the last matching rule, so one "*" entry would deny every command.
func TestNormalTurnCarriesTheProjectCommandGuard(t *testing.T) {
	root := t.TempDir()
	path, record := script(t, root, "cat "+fixture(t, "ok.jsonl")+"\n")
	a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
	s := spec(t, t.TempDir())
	s.Agent.CommandGuardPatterns = []string{"*cargo test*", "timeout -k 10 300 *"}
	if _, err := runProviderTurn(t, a, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	permission, _ := config["permission"].(map[string]any)
	if permission == nil {
		t.Fatalf("no permission block:\n%s", raw)
	}
	bash, _ := permission["bash"].(map[string]any)
	if len(bash) != 2 || bash["*cargo test*"] != "deny" || bash["timeout -k 10 300 *"] != "deny" {
		t.Fatalf("permission.bash = %+v", bash)
	}
	if _, catchAll := bash["*"]; catchAll {
		t.Fatal("a catch-all rule denies every command")
	}
	if _, denied := permission["edit"]; denied {
		t.Fatal("the guard denied a tool it does not own")
	}
	external, _ := permission["external_directory"].(map[string]any)
	runtimeDir := filepath.Join(root, "runtime", agentHash("agt_test"))
	if external["*"] != "deny" || external[filepath.ToSlash(filepath.Join(s.CheckoutPath, "*"))] != "allow" ||
		external[filepath.ToSlash(filepath.Join(runtimeDir, "*"))] != "allow" {
		t.Fatalf("permission.external_directory = %+v", external)
	}
	if _, broad := external[filepath.ToSlash(filepath.Join(root, "*"))]; broad {
		t.Fatalf("permission.external_directory allowed the temp parent: %+v", external)
	}
}

// A project with no pattern carries no bash guard, while the normal turn still denies every external directory except its own roots.
func TestNormalTurnWithoutAGuardStillPoliciesExternalDirectories(t *testing.T) {
	root := t.TempDir()
	path, record := script(t, root, "cat "+fixture(t, "ok.jsonl")+"\n")
	a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
	s := spec(t, t.TempDir())
	if _, err := runProviderTurn(t, a, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	permission, _ := config["permission"].(map[string]any)
	if _, guarded := permission["bash"]; guarded {
		t.Fatalf("a project with no guard wrote a bash rule: %+v\n%s", permission, raw)
	}
	external, _ := permission["external_directory"].(map[string]any)
	runtimeDir := filepath.Join(root, "runtime", agentHash("agt_test"))
	if external["*"] != "deny" || external[filepath.ToSlash(filepath.Join(s.CheckoutPath, "*"))] != "allow" ||
		external[filepath.ToSlash(filepath.Join(runtimeDir, "*"))] != "allow" {
		t.Fatalf("permission.external_directory = %+v\n%s", external, raw)
	}
	if _, broad := external[filepath.ToSlash(filepath.Join(root, "*"))]; broad {
		t.Fatalf("permission.external_directory allowed the temp parent: %+v\n%s", external, raw)
	}
}

// A diagnostic turn denies the tools that act whatever the project's guard says, and the guard text never reaches it.
func TestDiagnosticTurnKeepsItsOwnDenialAndAddsNoGuard(t *testing.T) {
	root := t.TempDir()
	path, record := script(t, root, "cat "+fixture(t, "ok.jsonl")+"\n")
	a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
	s := spec(t, t.TempDir())
	s.Mode = adapter.ModeDiagnostic
	s.Agent.CommandGuardPatterns = []string{"*cargo test*"}
	if _, err := runProviderTurn(t, a, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	permission, _ := config["permission"].(map[string]any)
	if permission["bash"] != "deny" || permission["edit"] != "deny" || permission["webfetch"] != "deny" || permission["external_directory"] != "deny" {
		t.Fatalf("a diagnostic turn lost its own denial: %+v\n%s", permission, raw)
	}
}

// The generated document is what OpenCode itself resolves: the real binary, in an isolated HOME with no model call, prints the permission
// rules of the build agent, and the project's patterns must be there as bash denies. Skipped where the binary is not installed.
func TestOpenCodeResolvesTheGeneratedGuardMap(t *testing.T) {
	binary, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("the opencode binary is not installed")
	}
	root := t.TempDir()
	path, record := script(t, root, "cat "+fixture(t, "ok.jsonl")+"\n")
	a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
	s := spec(t, t.TempDir())
	s.Agent.CommandGuardPatterns = []string{"*cargo test*", "timeout -k 10 300 *"}
	if _, err := runProviderTurn(t, a, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	if _, ok := config["permission"]; !ok {
		t.Fatalf("the turn wrote no permission block:\n%s", raw)
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "debug", "agent", "build", "--pure")
	cmd.Env = append(os.Environ(), "OPENCODE_CONFIG_CONTENT="+string(configJSON))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("opencode debug agent build: %v\n%s", err, out)
	}
	var resolved struct {
		Permission []struct {
			Permission, Pattern, Action string
		} `json:"permission"`
	}
	if err := json.Unmarshal(out, &resolved); err != nil {
		t.Fatalf("resolved agent: %v\n%s", err, out)
	}
	denied := map[string]string{}
	var bashAllow []string
	for _, rule := range resolved.Permission {
		if rule.Permission != "bash" {
			continue
		}
		if rule.Action == "allow" {
			bashAllow = append(bashAllow, rule.Pattern)
		}
		denied[rule.Pattern] = rule.Action
	}
	for _, pattern := range []string{"*cargo test*", "timeout -k 10 300 *"} {
		if denied[pattern] != "deny" {
			t.Fatalf("OpenCode resolved %q as %q; bash rules: %+v\n%s", pattern, denied[pattern], resolved.Permission, out)
		}
	}
	if len(bashAllow) != 0 {
		t.Fatalf("OpenCode resolved a bash allow over the guard: %q", bashAllow)
	}
}
