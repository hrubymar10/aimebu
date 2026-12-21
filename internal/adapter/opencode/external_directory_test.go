package opencode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// A symlinked checkout has two spellings, configured and resolved. A native normal turn may read through either at any depth and its
// runtime/state root, ignores launcher roots, and denies every other path so no permission ask is raised.
func TestNormalTurnAllowsConfiguredAndResolvedRootsAndDeniesTheRest(t *testing.T) {
	base := resolvedTempDir(t)
	realCheckout := filepath.Join(base, "real-checkout")
	if err := os.MkdirAll(realCheckout, 0o700); err != nil {
		t.Fatal(err)
	}
	aliasCheckout := filepath.Join(base, "alias-checkout")
	if err := os.Symlink(realCheckout, aliasCheckout); err != nil {
		t.Fatal(err)
	}
	launcherRoot := resolvedTempDir(t)
	work := resolvedTempDir(t)
	path, record := script(t, work, "cat "+fixture(t, "ok.jsonl")+"\n")
	a := &Adapter{Command: path, RuntimeRoot: filepath.Join(work, "runtime")}
	s := spec(t, aliasCheckout)
	s.LauncherReadableRoots = []string{launcherRoot}
	if _, err := runProviderTurn(t, a, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	permission, _ := config["permission"].(map[string]any)
	external, _ := permission["external_directory"].(map[string]any)
	runtimeDir := filepath.Join(work, "runtime", agentHash("agt_test"))
	want := map[string]any{
		"*": "deny",
		filepath.ToSlash(filepath.Join(aliasCheckout, "*")): "allow",
		filepath.ToSlash(filepath.Join(realCheckout, "*")):  "allow",
		filepath.ToSlash(filepath.Join(runtimeDir, "*")):    "allow",
	}
	if !reflect.DeepEqual(external, want) {
		t.Fatalf("permission.external_directory = %+v, want %+v\n%s", external, want, raw)
	}
	if !strings.Contains(raw, `"external_directory":{"*":"deny","`) {
		t.Fatalf("the catch-all deny must precede the allow rules:\n%s", raw)
	}
}

// A containerized normal turn allows its launcher's configured and resolved readable roots, translated through the path map.
func TestDockerNormalTurnAllowsConfiguredAndResolvedLauncherRoots(t *testing.T) {
	root := resolvedTempDir(t)
	path, record := dockerLauncher(t, root, true, "cat "+fixture(t, "ok.jsonl")+"\n")
	base := resolvedTempDir(t)
	realRoot := filepath.Join(base, "real-root")
	if err := os.MkdirAll(realRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	aliasRoot := filepath.Join(base, "alias-root")
	if err := os.Symlink(realRoot, aliasRoot); err != nil {
		t.Fatal(err)
	}
	checkout := resolvedTempDir(t)
	a := &Adapter{Command: path, Variant: "docker"}
	s := dockerSpec(t, checkout)
	s.VisibleCheckoutPath = "/workspace/project"
	s.LauncherPathMaps = []adapter.LauncherPathMap{{Host: realRoot, Visible: "/read-only"}}
	s.LauncherReadableRoots = []string{aliasRoot, realRoot}
	if _, err := runProviderTurn(t, a, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	permission, _ := config["permission"].(map[string]any)
	external, _ := permission["external_directory"].(map[string]any)
	state := "/workspace/project/.aimebu/opencode/" + agentHash("agt_test")
	want := map[string]any{
		"*":                    "deny",
		"/workspace/project/*": "allow",
		filepath.ToSlash(filepath.Join(state, "*")): "allow",
		"/read-only/*": "allow",
	}
	if !reflect.DeepEqual(external, want) {
		t.Fatalf("permission.external_directory = %+v, want %+v\n%s", external, want, raw)
	}
}

func TestExternalDirectoryPermissionTranslatesDockerRoots(t *testing.T) {
	base := resolvedTempDir(t)
	realRoot := filepath.Join(base, "real-root")
	nested := filepath.Join(realRoot, "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	aliasRoot := filepath.Join(base, "alias-root")
	if err := os.Symlink(realRoot, aliasRoot); err != nil {
		t.Fatal(err)
	}
	spec := adapter.TurnSpec{
		CheckoutPath:        filepath.Join(realRoot, "checkout"),
		VisibleCheckoutPath: "/workspace/project",
		LauncherPathMaps: []adapter.LauncherPathMap{
			{Host: realRoot, Visible: "/read-only"},
			{Host: nested, Visible: "/nested"},
		},
		LauncherReadableRoots: []string{aliasRoot, nested},
	}
	got := externalDirectoryPermission(spec, true, "/workspace/project/.aimebu/opencode/state")
	want := map[string]string{
		"*":                    "deny",
		"/workspace/project/*": "allow",
		"/workspace/project/.aimebu/opencode/state/*": "allow",
		"/read-only/*": "allow",
		"/nested/*":    "allow",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("docker external_directory = %+v, want %+v", got, want)
	}
}

// The real binary resolves the generated document: both root spellings and nested paths are allowed, an unlisted path is denied rather than
// asked, and OpenCode's own rule keeps tool output readable. Skipped where the binary is not installed.
func TestOpenCodeResolvesExternalDirectoryRules(t *testing.T) {
	binary, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("the opencode binary is not installed")
	}
	base := resolvedTempDir(t)
	realCheckout := filepath.Join(base, "real-checkout")
	if err := os.MkdirAll(filepath.Join(realCheckout, "sub", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	aliasCheckout := filepath.Join(base, "alias-checkout")
	if err := os.Symlink(realCheckout, aliasCheckout); err != nil {
		t.Fatal(err)
	}
	launcherRoot := resolvedTempDir(t)
	work := resolvedTempDir(t)
	path, record := script(t, work, "cat "+fixture(t, "ok.jsonl")+"\n")
	a := &Adapter{Command: path, RuntimeRoot: filepath.Join(work, "runtime")}
	s := spec(t, aliasCheckout)
	s.LauncherReadableRoots = []string{launcherRoot}
	if _, err := runProviderTurn(t, a, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	runtimeDir := filepath.Join(work, "runtime", agentHash("agt_test"))
	configJSON, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := resolvedTempDir(t)
	t.Setenv("HOME", resolvedTempDir(t))
	t.Setenv("XDG_CONFIG_HOME", resolvedTempDir(t))
	t.Setenv("XDG_DATA_HOME", dataDir)
	t.Setenv("XDG_CACHE_HOME", resolvedTempDir(t))
	t.Setenv("XDG_STATE_HOME", resolvedTempDir(t))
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
	// OpenCode asks external_directory with "<directory>/*" for the parent of a concrete file, or the directory itself. Follow that
	// resolution so the test exercises exact-root and nested paths, not pre-shaped rule strings.
	actionFor := func(path string, directory bool) string {
		parent := path
		if !directory {
			parent = filepath.Dir(path)
		}
		resource := filepath.ToSlash(filepath.Join(parent, "*"))
		action := ""
		for _, rule := range resolved.Permission {
			if rule.Permission == "external_directory" && openCodeGlobMatch(rule.Pattern, resource) {
				action = rule.Action
			}
		}
		return action
	}
	for _, tc := range []struct {
		name      string
		path      string
		directory bool
	}{
		{"configured checkout root", aliasCheckout, true},
		{"file at configured checkout root", filepath.Join(aliasCheckout, "notes.txt"), false},
		{"nested file under configured checkout", filepath.Join(aliasCheckout, "sub", "deep", "notes.txt"), false},
		{"resolved checkout root", realCheckout, true},
		{"nested directory under resolved checkout", filepath.Join(realCheckout, "sub", "deep"), true},
		{"runtime state file", filepath.Join(runtimeDir, "opencode.db"), false},
		{"runtime config file", filepath.Join(runtimeDir, "config", "opencode.json"), false},
		{"OpenCode tool output", filepath.Join(dataDir, "opencode", "tool-output", "session", "file.txt"), false},
	} {
		if action := actionFor(tc.path, tc.directory); action != "allow" {
			t.Fatalf("%s %q resolves as %q, want allow\n%s\n%s", tc.name, tc.path, action, raw, out)
		}
	}
	for _, tc := range []struct {
		name      string
		path      string
		directory bool
	}{
		{"sibling path", filepath.Join(work, "unlisted.txt"), false},
		{"ignored native launcher root", filepath.Join(launcherRoot, "notes.txt"), false},
		{"absolute outside path", "/outside-aimebu-roots/notes.txt", false},
	} {
		if action := actionFor(tc.path, tc.directory); action != "deny" {
			t.Fatalf("unlisted external path %s %q resolves as %q, want deny\n%s", tc.name, tc.path, action, out)
		}
	}
}

// openCodeGlobMatch follows OpenCode's permission glob: "*" and "?" match across path separators.
func openCodeGlobMatch(pattern, value string) bool {
	var b strings.Builder
	b.WriteString("(?s)^")
	for _, r := range strings.ReplaceAll(pattern, `\`, "/") {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	matched, err := regexp.MatchString(b.String(), strings.ReplaceAll(value, `\`, "/"))
	return err == nil && matched
}
