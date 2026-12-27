package opencode

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// withRoomWorktrees sets the joined-room worktree inputs through reflection, so these behavior tests also compile on the
// parent commit and fail there on behavior instead of a build error (red-on-parent).
func withRoomWorktrees(base adapter.TurnSpec, joined []string, mainCheckout string) adapter.TurnSpec {
	value := reflect.ValueOf(&base).Elem()
	if field := value.FieldByName("JoinedRoomWorktrees"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(joined))
	}
	if field := value.FieldByName("MainCheckoutPath"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(mainCheckout))
	}
	return base
}

func externalDirectoryAction(rules map[string]string, path string) string {
	resource := filepath.ToSlash(filepath.Join(filepath.Dir(path), "*"))
	patterns := make([]string, 0, len(rules))
	for pattern := range rules {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns) // the encoder writes "*" before absolute paths, and OpenCode takes the last match
	action := ""
	for _, pattern := range patterns {
		if openCodeGlobMatch(pattern, resource) {
			action = rules[pattern]
		}
	}
	return action
}

// A native non-lead turn allows each joined room worktree (both the configured and symlink-resolved spelling), keeps the checkout
// and runtime roots, denies the project's main checkout even when a room record names it or the current checkout sits there, and
// drops the joined root again after leaving the room.
func TestJoinedRoomWorktreesAreReadableRoots(t *testing.T) {
	base := resolvedTempDir(t)
	main := filepath.Join(base, "main")
	if err := os.MkdirAll(main, 0o700); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(base, "agent-checkout")
	if err := os.MkdirAll(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	joinedReal := filepath.Join(main, ".aimebu", "worktrees", "room_b")
	if err := os.MkdirAll(joinedReal, 0o700); err != nil {
		t.Fatal(err)
	}
	joinedAlias := filepath.Join(base, "joined-alias")
	if err := os.Symlink(joinedReal, joinedAlias); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(base, "runtime", "state")
	turnSpec := withRoomWorktrees(spec(t, checkout), []string{joinedAlias}, main)
	got := externalDirectoryPermission(turnSpec, false, runtimeDir)
	want := map[string]string{
		"*": "deny",
		filepath.ToSlash(filepath.Join(checkout, "*")):    "allow",
		filepath.ToSlash(filepath.Join(joinedAlias, "*")): "allow",
		filepath.ToSlash(filepath.Join(joinedReal, "*")):  "allow",
		filepath.ToSlash(filepath.Join(runtimeDir, "*")):  "allow",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native external_directory = %+v, want %+v", got, want)
	}
	if action := externalDirectoryAction(got, filepath.Join(joinedReal, "sub", "file.txt")); action != "allow" {
		t.Fatalf("joined worktree file resolves as %q, want allow", action)
	}
	if action := externalDirectoryAction(got, filepath.Join(main, "README.md")); action != "deny" {
		t.Fatalf("main checkout file resolves as %q, want deny", action)
	}

	// Leaving the room drops it from the next turn's roots, so the path is denied again.
	left := withRoomWorktrees(spec(t, checkout), nil, main)
	afterLeave := externalDirectoryPermission(left, false, runtimeDir)
	if action := externalDirectoryAction(afterLeave, filepath.Join(joinedReal, "sub", "file.txt")); action != "deny" {
		t.Fatalf("left room worktree file resolves as %q, want deny (%+v)", action, afterLeave)
	}

	// Even when the room record and the agent's own checkout both spell the main checkout (through its alias), a non-lead gets no
	// rule for it.
	mainAlias := filepath.Join(base, "main-alias")
	if err := os.Symlink(main, mainAlias); err != nil {
		t.Fatal(err)
	}
	sneaky := spec(t, mainAlias)
	sneaky.AgentIsLead = false
	sneaky = withRoomWorktrees(sneaky, []string{main, mainAlias}, main)
	sneakyRules := externalDirectoryPermission(sneaky, false, runtimeDir)
	wantSneaky := map[string]string{
		"*": "deny",
		filepath.ToSlash(filepath.Join(runtimeDir, "*")): "allow",
	}
	if !reflect.DeepEqual(sneakyRules, wantSneaky) {
		t.Fatalf("non-lead main checkout external_directory = %+v, want %+v", sneakyRules, wantSneaky)
	}

	// A lead keeps the main checkout when it is its checkout.
	lead := spec(t, main)
	lead.AgentIsLead = true
	lead = withRoomWorktrees(lead, []string{joinedReal}, main)
	leadRules := externalDirectoryPermission(lead, false, runtimeDir)
	if action := externalDirectoryAction(leadRules, filepath.Join(main, "README.md")); action != "allow" {
		t.Fatalf("lead main checkout file resolves as %q, want allow (%+v)", action, leadRules)
	}
	if action := externalDirectoryAction(leadRules, filepath.Join(joinedReal, "notes.txt")); action != "allow" {
		t.Fatalf("lead joined worktree file resolves as %q, want allow (%+v)", action, leadRules)
	}
}

// A containerized non-lead turn translates mapped joined room worktrees to their visible paths, keeps an unmapped joined worktree at
// its own path, keeps the visible checkout and runtime, and never allows the visible project main checkout.
func TestDockerJoinedRoomWorktreesTranslateAndMainCheckoutStaysDenied(t *testing.T) {
	base := resolvedTempDir(t)
	mapped := filepath.Join(base, "mapped")
	checkout := filepath.Join(mapped, "checkout")
	joinedMapped := filepath.Join(mapped, "room-mapped")
	mainCheckout := filepath.Join(mapped, "main")
	for _, dir := range []string{checkout, joinedMapped, mainCheckout} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outside := resolvedTempDir(t)
	joinedUnmapped := filepath.Join(outside, "room-unmapped")
	if err := os.MkdirAll(joinedUnmapped, 0o700); err != nil {
		t.Fatal(err)
	}
	turnSpec := dockerSpec(t, checkout)
	turnSpec.VisibleCheckoutPath = "/workspace/checkout"
	turnSpec.LauncherPathMaps = []adapter.LauncherPathMap{{Host: mapped, Visible: "/workspace"}}
	turnSpec.AgentIsLead = false
	turnSpec = withRoomWorktrees(turnSpec, []string{joinedMapped, joinedUnmapped, mainCheckout}, mainCheckout)
	runtimeDir := "/workspace/checkout/.aimebu/opencode/state"
	got := externalDirectoryPermission(turnSpec, true, runtimeDir)
	want := map[string]string{
		"*":                     "deny",
		"/workspace/checkout/*": "allow",
		filepath.ToSlash(filepath.Join(runtimeDir, "*")):     "allow",
		"/workspace/room-mapped/*":                           "allow",
		filepath.ToSlash(filepath.Join(joinedUnmapped, "*")): "allow",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("docker external_directory = %+v, want %+v", got, want)
	}
	if action := externalDirectoryAction(got, "/workspace/main/README.md"); action != "deny" {
		t.Fatalf("visible main checkout file resolves as %q, want deny", action)
	}

	// A non-lead whose current checkout is the main checkout gets no visible rule for it either.
	mainSpec := dockerSpec(t, mainCheckout)
	mainSpec.VisibleCheckoutPath = "/workspace/main"
	mainSpec.LauncherPathMaps = []adapter.LauncherPathMap{{Host: mapped, Visible: "/workspace"}}
	mainSpec.AgentIsLead = false
	mainSpec = withRoomWorktrees(mainSpec, []string{mainCheckout}, mainCheckout)
	mainRules := externalDirectoryPermission(mainSpec, true, "/workspace/main/.aimebu/opencode/state")
	wantMain := map[string]string{
		"*": "deny",
		"/workspace/main/.aimebu/opencode/state/*": "allow",
	}
	if !reflect.DeepEqual(mainRules, wantMain) {
		t.Fatalf("non-lead docker main checkout external_directory = %+v, want %+v", mainRules, wantMain)
	}
}

// The inline config recorded for a turn resolves a joined room worktree to allow while the project main checkout stays deny, and the
// next turn after leaving the room records no rule for that worktree.
func TestRecordedConfigAllowsJoinedRoomWorktreeAndDeniesMainCheckout(t *testing.T) {
	base := resolvedTempDir(t)
	main := filepath.Join(base, "main")
	joined := filepath.Join(main, ".aimebu", "worktrees", "room_b")
	checkout := filepath.Join(base, "agent-checkout")
	for _, dir := range []string{main, joined, checkout} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	recordRules := func(spec adapter.TurnSpec) map[string]string {
		t.Helper()
		work := resolvedTempDir(t)
		path, record := script(t, work, "cat "+fixture(t, "ok.jsonl")+"\n")
		a := &Adapter{Command: path, RuntimeRoot: filepath.Join(work, "runtime")}
		if _, err := runProviderTurn(t, a, spec); err != nil {
			t.Fatal(err)
		}
		config, _ := recordedConfig(t, record)
		permission, _ := config["permission"].(map[string]any)
		external, _ := permission["external_directory"].(map[string]any)
		rules := map[string]string{}
		for key, value := range external {
			if action, ok := value.(string); ok {
				rules[key] = action
			}
		}
		return rules
	}

	joinedTurn := withRoomWorktrees(spec(t, checkout), []string{joined}, main)
	rules := recordRules(joinedTurn)
	if action := externalDirectoryAction(rules, filepath.Join(joined, "notes.txt")); action != "allow" {
		t.Fatalf("joined worktree file resolves as %q, want allow (%+v)", action, rules)
	}
	if action := externalDirectoryAction(rules, filepath.Join(main, "README.md")); action != "deny" {
		t.Fatalf("main checkout file resolves as %q, want deny (%+v)", action, rules)
	}

	leftTurn := withRoomWorktrees(spec(t, checkout), nil, main)
	leftRules := recordRules(leftTurn)
	if action := externalDirectoryAction(leftRules, filepath.Join(joined, "notes.txt")); action != "deny" {
		t.Fatalf("left room worktree file resolves as %q, want deny (%+v)", action, leftRules)
	}
}
