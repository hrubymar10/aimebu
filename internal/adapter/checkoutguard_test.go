package adapter

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

type noteSink struct{ got []string }

func (s *noteSink) Record(_ ConversationKind, text string) { s.got = append(s.got, text) }

func TestGitHasConfigHooks(t *testing.T) {
	for version, want := range map[string]bool{"git version 2.54.1": true, "git version 2.54.0.windows.1": true, "git version 3.0.0": true, "git version 2.53.9": false, "git version 2.39.5 (Apple Git-154)": false, "": false, "nonsense": false} {
		if got := gitHasConfigHooks(version); got != want {
			t.Errorf("%q: %t, want %t", version, got, want)
		}
	}
}

// git runs one git command in dir with env (the process's own environment plus extra), and gives its output and whether it succeeded.
func gitIn(t *testing.T, dir string, extra []string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func guardFixture(t *testing.T) (main, worktree string) {
	t.Helper()
	if !hostGitHooks().ok() {
		t.Skip("git older than 2.54: no config-based hooks")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main = filepath.Join(root, "main")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"commit", "-q", "--allow-empty", "-m", "one"}, {"commit", "-q", "--allow-empty", "-m", "two"}, {"worktree", "add", "-q", "-b", "task", filepath.Join(main, ".aimebu", "wt")}} {
		if out, ok := gitIn(t, main, nil, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	return main, filepath.Join(main, ".aimebu", "wt")
}

// mainOnlyFixture builds a project repository whose main checkout has no linked worktree at all: the state a project is in before any
// task worktree exists. A fixture that always has a worktree hides what the worktrees/*/ glob does when nothing matches.
func mainOnlyFixture(t *testing.T) string {
	t.Helper()
	if !hostGitHooks().ok() {
		t.Skip("git older than 2.54: no config-based hooks")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(root, "main")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"commit", "-q", "--allow-empty", "-m", "one"}, {"commit", "-q", "--allow-empty", "-m", "two"}} {
		if out, ok := gitIn(t, main, nil, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	return main
}

func workerSpec(worktree, role string) TurnSpec {
	return TurnSpec{Agent: AgentSpec{ID: "agt_guard_" + role}, CheckoutPath: worktree, ContextJSON: []byte(`{"you_are":{"id":"agt_1","role":"` + role + `"}}`)}
}

// A worker's environment refuses checkout, commit and reset in the main checkout (and names the worktree), and lets the same in its own
// worktree through, branch creation under held/ included.
func TestCheckoutGuardRefusesTheMainCheckoutForAWorker(t *testing.T) {
	main, worktree := guardFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	for _, args := range [][]string{{"checkout", "-q", "-b", "fix/x"}, {"commit", "-q", "--allow-empty", "-m", "x"}, {"reset", "-q", "--soft", "HEAD~1"}, {"checkout", "-q", "--detach"}, {"branch", "stray"}} {
		out, ok := gitIn(t, main, env, args...)
		if ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
			t.Errorf("git %v in main: ok=%t out=%q", args, ok, out)
		}
	}
	if out, _ := gitIn(t, main, nil, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(out) != "master" {
		t.Fatalf("main moved: %q", out)
	}
	// reset moves the current branch's ref, so it runs while the worktree is still on its own task branch: once HEAD is on
	// a held branch, advancing it is a move of an existing held ref and the held-branch rule refuses it.
	for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", "in worktree"}, {"reset", "-q", "--soft", "HEAD~1"}, {"branch", "held/a22-test"}, {"checkout", "-q", "-b", "held/other"}} {
		if out, ok := gitIn(t, worktree, env, args...); !ok {
			t.Errorf("git %v in the worktree: %s", args, out)
		}
	}
	// Reading is not refused anywhere.
	if out, ok := gitIn(t, main, env, "log", "--oneline"); !ok {
		t.Errorf("git log in main: %s", out)
	}
}

// An agent whose own checkout IS the project's main checkout (no worktree: the dispatcher's case) is now refused there like every other
// non-lead agent: commit, reset, checkout, switch and branch moves are refused, reads pass, and the scratch-worktree way out the refusal
// names still works. The hook lets a detached `git worktree add` through by the half-built worktree it finds under worktrees/, not by any
// marker; a branch-creating one stays a branch move and is refused.
func TestCheckoutGuardRefusesTheMainCheckoutForADispatcher(t *testing.T) {
	main, _ := guardFixture(t)
	env := CheckoutGuardEnv(workerSpec(main, "dispatcher"), nil, false, "")
	for _, args := range [][]string{
		{"commit", "-q", "--allow-empty", "-m", "x"},
		{"reset", "-q", "--soft", "HEAD~1"},
		{"checkout", "-q", "--detach"},
		{"checkout", "-q", "-b", "fix/x"},
		{"switch", "--detach", "-q"},
		{"branch", "stray"},
	} {
		out, ok := gitIn(t, main, env, args...)
		if ok || !strings.Contains(out, "project's main checkout") {
			t.Errorf("git %v in the dispatcher's own main checkout: ok=%t out=%q", args, ok, out)
		}
	}
	if out, _ := gitIn(t, main, nil, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(out) != "master" {
		t.Fatalf("main moved: %q", out)
	}
	for _, args := range [][]string{{"log", "--oneline"}, {"show", "-s", "--format=%H", "HEAD"}, {"status", "--porcelain"}, {"rev-parse", "HEAD"}, {"diff", "--stat"}} {
		if out, ok := gitIn(t, main, env, args...); !ok {
			t.Errorf("reading git %v in the dispatcher's main checkout was refused: %s", args, out)
		}
	}
	// The old AIMEBU_GUARD_WORKTREE marker was a bypass: with it set, a real git detached the main checkout's HEAD without the shim
	// ever seeing a `worktree` invocation. The variable means nothing now; the detach is refused and HEAD stays on master.
	bypass := append(append([]string{}, env...), "AIMEBU_GUARD_WORKTREE=1")
	if out, ok := gitIn(t, main, bypass, "checkout", "-q", "--detach", "HEAD~1"); ok || !strings.Contains(out, "project's main checkout") {
		t.Fatalf("AIMEBU_GUARD_WORKTREE=1 git checkout --detach in the dispatcher's main checkout: ok=%t out=%q", ok, out)
	}
	if out, _ := gitIn(t, main, nil, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(out) != "master" {
		t.Fatalf("main HEAD moved by the marker bypass: %q", out)
	}
	// The one HEAD creation `git worktree add --detach` makes is allowed without any marker, told apart by the worktree it is still
	// building (its admin directory exists, its HEAD file does not yet); a branch-creating worktree add moves a branch and is refused.
	scratch := filepath.Join(filepath.Dir(main), "dispatcher-scratch")
	if out, ok := gitIn(t, main, env, "worktree", "add", "--detach", scratch, "HEAD~1"); !ok {
		t.Fatalf("git worktree add --detach from the dispatcher's own main checkout was refused: %s", out)
	}
	if out, ok := gitIn(t, main, env, "worktree", "add", "-b", "via-main", filepath.Join(filepath.Dir(main), "dispatcher-branch-wt"), "HEAD"); ok || !strings.Contains(out, "project's main checkout") {
		t.Fatalf("a branch-creating worktree add in the dispatcher's main checkout: ok=%t out=%q", ok, out)
	}
}

// A main checkout with NO linked worktree must still refuse a real-git HEAD detach: the worktrees/*/ glob matches nothing, and the
// unmatched literal pattern must not count as a half-built worktree. A first `git worktree add --detach` from exactly that checkout passes
// because git creates worktrees/<name> before the HEAD transaction; a second add next to one complete worktree passes too.
func TestCheckoutGuardRefusesDetachInAMainCheckoutWithoutWorktrees(t *testing.T) {
	main := mainOnlyFixture(t)
	env := CheckoutGuardEnv(workerSpec(main, "dispatcher"), nil, false, "")
	if out, ok := gitIn(t, main, env, "checkout", "-q", "--detach", "HEAD~1"); ok || !strings.Contains(out, "project's main checkout") {
		t.Fatalf("real-git checkout --detach with no linked worktree: ok=%t out=%q", ok, out)
	}
	if out, _ := gitIn(t, main, nil, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(out) != "master" {
		t.Fatalf("main HEAD moved with no linked worktree: %q", out)
	}
	first := filepath.Join(filepath.Dir(main), "first-wt")
	if out, ok := gitIn(t, main, env, "worktree", "add", "--detach", first, "HEAD~1"); !ok {
		t.Fatalf("first git worktree add --detach from a main checkout without worktrees: %s", out)
	}
	second := filepath.Join(filepath.Dir(main), "second-wt")
	if out, ok := gitIn(t, main, env, "worktree", "add", "--detach", second, "HEAD"); !ok {
		t.Fatalf("second git worktree add --detach next to one complete worktree: %s", out)
	}
	if out, ok := gitIn(t, main, env, "checkout", "-q", "--detach", "HEAD~1"); ok || !strings.Contains(out, "project's main checkout") {
		t.Fatalf("real-git checkout --detach with complete worktrees: ok=%t out=%q", ok, out)
	}
}

// A lead, a person without the variables, and a turn with no agent are not refused; the owner's own hook still runs next to the guard.
func TestCheckoutGuardExemptsLeadsAndPeopleAndKeepsOwnerHooks(t *testing.T) {
	main, worktree := guardFixture(t)
	if env := CheckoutGuardEnv(workerSpec(worktree, "lead"), nil, false, ""); len(env) != 0 {
		t.Fatalf("lead got %v", env)
	}
	if out, ok := gitIn(t, main, nil, "commit", "-q", "--allow-empty", "-m", "a person"); !ok {
		t.Fatalf("person: %s", out)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	hook := "#!/bin/sh\necho \"$1\" >> " + marker + "\n"
	if err := testenv.WriteExecutable(filepath.Join(main, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.abbrev", "GIT_CONFIG_VALUE_0=9"}, false, "")
	if out, ok := gitIn(t, worktree, env, "commit", "-q", "--allow-empty", "-m", "w"); !ok {
		t.Fatalf("worktree commit: %s", out)
	}
	if data, _ := os.ReadFile(marker); !strings.Contains(string(data), "committed") {
		t.Fatalf("the owner's hook did not run: %q", data)
	}
	if out, _ := gitIn(t, main, env, "config", "core.abbrev"); strings.TrimSpace(out) != "9" {
		t.Fatalf("a setting the env already had was lost: %q", out)
	}
	if out, ok := gitIn(t, main, env, "commit", "-q", "--allow-empty", "-m", "refused"); ok {
		t.Fatalf("worker committed in main: %s", out)
	}
}

// A repository of its own — a scratch repository a test fixture builds, or a clone of the agent's own checkout — is never refused:
// the guard's variables reach every subprocess of the agent, and its tests build temp repositories and clone checkouts. Only
// the main checkout of the project's own repository is refused.
func TestCheckoutGuardLeavesEveryOtherRepositoryAlone(t *testing.T) {
	main, worktree := guardFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	root := t.TempDir()
	scratch := filepath.Join(root, "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "x"}, {"branch", "scratch/x"}} {
		if out, ok := gitIn(t, scratch, env, args...); !ok {
			t.Fatalf("git %v in a scratch repository: %s", args, out)
		}
	}
	clone := filepath.Join(root, "clone")
	if out, ok := gitIn(t, root, env, "clone", "-q", main, clone); ok {
		for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", "in clone"}, {"checkout", "-q", "-b", "clone/x"}} {
			if out, ok := gitIn(t, clone, env, args...); !ok {
				t.Fatalf("git %v in a clone: %s", args, out)
			}
		}
	} else if strings.Contains(out, "aimebu: refused") {
		// A local clone's transport is broken on some git builds (its upload-pack child misparses command-line config), which
		// fails the clone without aimebu; the hook's own decision is what this test holds: the fresh destination repository, a
		// standalone one like the clone's, is exercised above, and aimebu's refusal may not be the reason a clone fails.
		t.Fatalf("the guard refused a clone: %s", out)
	}
	// The project's main checkout stays refused.
	if out, ok := gitIn(t, main, env, "commit", "-q", "--allow-empty", "-m", "refused"); ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
		t.Fatalf("main: ok=%t out=%q", ok, out)
	}
}

// The lead capability exempts a turn whatever its role key is named (the store knows a lead by its role row's cap_is_lead,
// which the dispatch carries on the turn spec); the context's "lead" role key keeps exempting too.
func TestCheckoutGuardExemptsTheLeadCapability(t *testing.T) {
	_, worktree := guardFixture(t)
	if env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, ""); len(env) == 0 {
		t.Fatal("a worker got no guard")
	}
	spec := workerSpec(worktree, "worker")
	spec.AgentIsLead = true
	if env := CheckoutGuardEnv(spec, nil, false, ""); len(env) != 0 {
		t.Fatalf("a lead capability got %v", env)
	}
}

// A Docker launcher is told to forward the variables by name, with the owner's own list kept.
func TestCheckoutGuardEnvIsForwardedToADockerLauncher(t *testing.T) {
	guardGitVersions.Store("docker\x00pi-docker-test\x00", guardGit{})
	spec := workerSpec("/host/wt", "worker")
	spec.LauncherPath = "/x/pi-docker-test"
	spec.VisibleCheckoutPath = "/box/wt"
	env := CheckoutGuardEnv(spec, []string{"HARNESS_DOCKER_FORWARD_ENV=AIMEBU_AGENT_KEY"}, true, "pi-docker-test")
	joined := strings.Join(env, "\n")
	for _, want := range []string{"AIMEBU_GUARD_CHECKOUT=/box/wt", "GIT_CONFIG_COUNT=4", "GIT_CONFIG_KEY_0=hook.aimebu-guard.event", "GIT_CONFIG_KEY_2=hook.aimebu-author.event", "HARNESS_DOCKER_FORWARD_ENV=AIMEBU_AGENT_KEY,GIT_CONFIG_COUNT,AIMEBU_GUARD_CHECKOUT,GIT_CONFIG_KEY_0,GIT_CONFIG_VALUE_0,GIT_CONFIG_KEY_1,GIT_CONFIG_VALUE_1,GIT_CONFIG_KEY_2,GIT_CONFIG_VALUE_2,GIT_CONFIG_KEY_3,GIT_CONFIG_VALUE_3"} {
		if !strings.Contains(joined, want) {
			t.Errorf("%s missing from %q", want, joined)
		}
	}
}

// A git too old for config hooks gets no guard, and the agent is told so once.
func TestCheckoutGuardWithATooOldGitSaysSoOnce(t *testing.T) {
	guardGitVersions.Store("docker\x00old-docker\x00", guardGit{tooOld: true, reason: "the container's git is git version 2.40.0, older than 2.54"})
	sink := &noteSink{}
	spec := workerSpec("/host/wt", "worker")
	spec.LauncherPath = "/x/old-docker"
	spec.Agent.ID = "agt_old_git_" + fmt.Sprint(time.Now().UnixNano())
	spec.ConversationSink = sink
	for i := 0; i < 2; i++ {
		if env := CheckoutGuardEnv(spec, []string{"A=1"}, true, "old-docker"); len(env) != 1 {
			t.Fatalf("env=%v", env)
		}
	}
	if len(sink.got) != 1 || !strings.Contains(sink.got[0], "guards are not active") || !strings.Contains(sink.got[0], "2.40.0") {
		t.Fatalf("notices=%q", sink.got)
	}
}

// An agent may create worktrees from its own checkout (the new worktree's HEAD and branch are written from inside it), commit in them and
// move branches there, and its git may work in another worktree of the project; the project's main checkout is refused, even its own.
func TestCheckoutGuardAllowsWorktreeAdd(t *testing.T) {
	main, worktree := guardFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	scratch := filepath.Join(filepath.Dir(main), "scratch")
	for _, args := range [][]string{{"worktree", "add", "-b", "scratch/x", scratch, "HEAD"}, {"worktree", "add", "--detach", scratch + "2", "HEAD"}} {
		if out, ok := gitIn(t, worktree, env, args...); !ok {
			t.Fatalf("git %v from the agent's checkout: %s", args, out)
		}
	}
	for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", "in scratch"}, {"checkout", "-q", "-b", "scratch/y"}} {
		if out, ok := gitIn(t, scratch, env, args...); !ok {
			t.Fatalf("git %v in a worktree it made: %s", args, out)
		}
	}
	if out, ok := gitIn(t, worktree, env, "worktree", "remove", "--force", scratch+"2"); !ok {
		t.Fatalf("worktree remove: %s", out)
	}
	// The main checkout stays refused, also with its own worktrees around.
	if out, ok := gitIn(t, main, env, "checkout", "-q", "-b", "fix/x"); ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
		t.Fatalf("main: ok=%t out=%q", ok, out)
	}
	if out, ok := gitIn(t, main, env, "worktree", "add", "-b", "via-main", filepath.Join(filepath.Dir(main), "m")); ok {
		t.Fatalf("worktree add run in the main checkout was allowed: %s", out)
	}
}

// A worker may create a new held/* branch but never delete, move or force-update one that already exists — not from its own
// worktree, not from the main checkout, not after pack-refs has packed it — and every refusal names the rule. A lead, which
// gets no guard, may do all of it, and a repository of its own is not the project's. An update that changes nothing (the
// branch already points there) is no move, and pack-refs retiring the loose copy it has just packed keeps the ref, so both
// stay allowed and git gc keeps working.
func TestCheckoutGuardHeldBranchesAreFrozen(t *testing.T) {
	main, worktree := guardFixture(t)
	for _, args := range [][]string{{"branch", "held/pin"}, {"branch", "held/other", "HEAD~1"}} {
		if out, ok := gitIn(t, main, nil, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	// Creating a new held branch, at HEAD or at another branch's value, stays allowed, and so do an update that changes
	// nothing and pack-refs packing the loose copies it just wrote.
	for _, args := range [][]string{{"branch", "held/new"}, {"branch", "held/copy", "held/pin"}, {"branch", "-f", "held/pin", "held/pin"}, {"pack-refs", "--all"}} {
		if out, ok := gitIn(t, worktree, env, args...); !ok {
			t.Fatalf("git %v in the worktree was refused: %s", args, out)
		}
	}
	for _, args := range [][]string{
		{"branch", "-D", "held/pin"}, {"branch", "-d", "held/other"}, {"branch", "-f", "held/pin", "held/other"},
		{"update-ref", "-d", "refs/heads/held/pin"}, {"update-ref", "refs/heads/held/pin", "refs/heads/held/other"},
		{"branch", "-m", "held/pin", "held/moved"}, {"branch", "-M", "held/pin", "held/moved"}, {"branch", "-m", "held/pin", "plain"},
		{"branch", "-D", "held/new"},
	} {
		out, ok := gitIn(t, worktree, env, args...)
		if ok || !strings.Contains(out, "held-branch rule") {
			t.Errorf("git %v in the worktree: ok=%t out=%q", args, ok, out)
		}
	}
	// The main checkout is refused by the held-branch rule too, not only by the main-checkout rule.
	if out, ok := gitIn(t, main, env, "update-ref", "-d", "refs/heads/held/other"); ok || !strings.Contains(out, "held-branch rule") {
		t.Errorf("held delete in main: ok=%t out=%q", ok, out)
	}
	for _, name := range []string{"held/pin", "held/other", "held/new"} {
		if out, ok := gitIn(t, main, nil, "rev-parse", "--verify", "-q", "refs/heads/"+name); !ok {
			t.Errorf("%s did not survive the refused moves: %s", name, out)
		}
	}
	// A branch outside held/ is the worker's to manage.
	if out, ok := gitIn(t, worktree, env, "branch", "plain"); !ok {
		t.Fatalf("plain branch: %s", out)
	}
	if out, ok := gitIn(t, worktree, env, "branch", "-D", "plain"); !ok {
		t.Errorf("plain branch delete: %s", out)
	}
	// A lead gets no guard variables, and unguarded git may move and delete held branches.
	if env := CheckoutGuardEnv(workerSpec(worktree, "lead"), nil, false, ""); len(env) != 0 {
		t.Fatalf("lead got %v", env)
	}
	for _, args := range [][]string{{"branch", "-f", "held/pin", "HEAD~1"}, {"branch", "-D", "held/pin"}} {
		if out, ok := gitIn(t, main, nil, args...); !ok {
			t.Errorf("unguarded git %v: %s", args, out)
		}
	}
	// A scratch repository of the agent's own is not the project's, its held branches included.
	scratch := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "x"}, {"branch", "held/s"}, {"branch", "-D", "held/s"}} {
		if out, ok := gitIn(t, scratch, env, args...); !ok {
			t.Fatalf("git %v in a scratch repository: %s", args, out)
		}
	}
}

// A worker may create a new held/* tag but never delete, move or force-update one that already exists — lightweight or
// annotated, loose or packed, in its own worktree or in the main checkout — and every refusal names the tag rule.
// Ordinary tags, the creation of a new held tag and a force-update that changes nothing stay allowed.
func TestCheckoutGuardHeldTagsAreFrozen(t *testing.T) {
	main, worktree := guardFixture(t)
	for _, args := range [][]string{{"tag", "held/pin", "HEAD~1"}, {"tag", "-m", "note", "held/ann", "HEAD"}, {"tag", "plain"}, {"tag", "-m", "note", "plainann"}} {
		if out, ok := gitIn(t, main, nil, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	pin := revParse(t, main, "refs/tags/held/pin")
	ann := revParse(t, main, "refs/tags/held/ann")
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	// Creating new held tags (lightweight and annotated, the main checkout included), ordinary tags, a force-update
	// that changes nothing, and pack-refs packing the loose copies it just wrote stay allowed.
	for _, args := range [][]string{
		{"tag", "held/new"}, {"tag", "-m", "note", "held/newann"}, {"tag", "-f", "held/pin", "HEAD~1"},
		{"tag", "plain2"}, {"tag", "-d", "plain2"}, {"tag", "-d", "plain"}, {"tag", "-d", "plainann"},
	} {
		if out, ok := gitIn(t, worktree, env, args...); !ok {
			t.Errorf("git %v in the worktree was refused: %s", args, out)
		}
	}
	if out, ok := gitIn(t, main, env, "tag", "held/inmain"); !ok {
		t.Errorf("a new held tag in the main checkout was refused: %s", out)
	}
	// Deleting, renaming (a deletion of the old name), moving or force-updating an existing held tag is refused, first
	// with the refs still loose (the state a just-created held tag is in), then with the same refs packed by the
	// pack-refs at the end of the loose pass.
	for _, pass := range []string{"loose", "packed"} {
		for _, args := range [][]string{
			{"tag", "-d", "held/pin"}, {"tag", "-d", "held/ann"},
			{"tag", "-f", "held/pin", "HEAD"}, {"tag", "-f", "held/ann", "HEAD~1"},
			{"update-ref", "-d", "refs/tags/held/pin"}, {"update-ref", "-d", "refs/tags/held/ann"},
			{"update-ref", "refs/tags/held/pin", "HEAD"},
			{"tag", "-d", "held/new"}, {"tag", "-d", "held/inmain"},
		} {
			out, ok := gitIn(t, worktree, env, args...)
			if ok || !strings.Contains(out, "held-tag rule") {
				t.Errorf("%s: git %v in the worktree: ok=%t out=%q", pass, args, ok, out)
			}
		}
		if out, ok := gitIn(t, main, env, "update-ref", "-d", "refs/tags/held/pin"); ok || !strings.Contains(out, "held-tag rule") {
			t.Errorf("%s: held tag delete in main: ok=%t out=%q", pass, ok, out)
		}
		if pass == "loose" {
			if out, ok := gitIn(t, worktree, env, "pack-refs", "--all"); !ok {
				t.Fatalf("pack-refs before the packed pass: %s", out)
			}
		}
	}
	for name, want := range map[string]string{"held/pin": pin, "held/ann": ann} {
		if got := revParse(t, main, "refs/tags/"+name); got != want {
			t.Errorf("%s moved: %s, want %s", name, got, want)
		}
	}
	// A fetch case is not tested here: this machine's git build takes no local path as a fetch source (git 2.98.0 answers
	// every local-path fetch, ls-remote, pull and clone with "is not a git command"), and a test must not reach a network
	// remote. The refusal follows from the rule itself: a fetch writes refs/tags/held/* through the same reference
	// transaction the hook already guards.
	// A branch outside held/ and a tag outside held/ are the worker's to manage.
	if out, ok := gitIn(t, worktree, env, "tag", "plain3"); !ok {
		t.Errorf("ordinary tag create after the refusals: %s", out)
	}
}

// The packed-plus-loose state — packed-refs carries the ref and a loose file sits beside it, the state a worktree's
// next write to a packed ref leaves behind — used to let every change of such a held ref through the pack-refs
// exception. Deleting and force-updating a held branch or tag in that state are refused like every other change of an
// existing held ref, while pack-refs retiring the loose copies still passes.
func TestCheckoutGuardHeldPackedPlusLooseIsFrozenToo(t *testing.T) {
	main, worktree := guardFixture(t)
	for _, args := range [][]string{{"branch", "held/pb", "HEAD"}, {"tag", "held/pt", "HEAD"}, {"pack-refs", "--all"}} {
		if out, ok := gitIn(t, main, nil, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	want := revParse(t, main, "refs/heads/held/pb")
	// Recreate the loose copies over the packed entries, the state the exception used to excuse wholesale.
	for _, rel := range []string{"refs/heads/held/pb", "refs/tags/held/pt"} {
		loose := filepath.Join(main, ".git", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(loose), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(loose, []byte(want+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	packed, err := os.ReadFile(filepath.Join(main, ".git", "packed-refs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"refs/heads/held/pb", "refs/tags/held/pt"} {
		if !strings.Contains(string(packed), " "+ref+"\n") {
			t.Fatalf("%s is not packed: %s", ref, packed)
		}
	}
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	for _, args := range [][]string{
		{"branch", "-D", "held/pb"}, {"branch", "-f", "held/pb", "master~1"}, {"update-ref", "-d", "refs/heads/held/pb"},
	} {
		out, ok := gitIn(t, worktree, env, args...)
		if ok || !strings.Contains(out, "held-branch rule") {
			t.Errorf("git %v in the worktree: ok=%t out=%q", args, ok, out)
		}
	}
	for _, args := range [][]string{
		{"tag", "-d", "held/pt"}, {"tag", "-f", "held/pt", "master~1"}, {"update-ref", "-d", "refs/tags/held/pt"},
	} {
		out, ok := gitIn(t, worktree, env, args...)
		if ok || !strings.Contains(out, "held-tag rule") {
			t.Errorf("git %v in the worktree: ok=%t out=%q", args, ok, out)
		}
	}
	if out, ok := gitIn(t, worktree, env, "pack-refs", "--all"); !ok {
		t.Errorf("pack-refs retiring the packed-plus-loose held refs was refused: %s", out)
	}
	if got := revParse(t, main, "refs/heads/held/pb"); got != want {
		t.Errorf("held/pb moved: %s, want %s", got, want)
	}
	if got := revParse(t, main, "refs/tags/held/pt"); got != want {
		t.Errorf("held/pt moved: %s, want %s", got, want)
	}
}

// revParse resolves one rev in dir and fails the test when git cannot.
func revParse(t *testing.T, dir, rev string) string {
	t.Helper()
	out, ok := gitIn(t, dir, nil, "rev-parse", rev)
	if !ok {
		t.Fatalf("git rev-parse %s in %s: %s", rev, dir, out)
	}
	return strings.TrimSpace(out)
}

// aliasGit puts a git as git's exec path that spells the toplevel a `git -C` call reports (the hook's reading of the agent's own checkout)
// through alias instead of root, the way git on a firmlinked or bind-mounted volume names one directory by two paths (the common directory
// is left alone: git reports it from the resolved git directory). It gives the env to use.
func aliasGit(t *testing.T, root, alias string) []string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = -C ] && [ \"$3\" = rev-parse ] && [ \"$4\" = --show-toplevel ]; then out=$('" + real + "' \"$@\") || exit $?; printf '%s\\n' \"$out\" | sed 's#^" + root + "#" + alias + "#'; exit 0; fi\nexec '" + real + "' \"$@\"\n"
	if err := testenv.WriteExecutable(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// git puts its exec path in front of PATH for a hook, so the shim has to be that exec path.
	return []string{"GIT_EXEC_PATH=" + dir}
}

// One checkout reached through two paths is one checkout: an agent's own linked worktree, named through a symlinked path, is still not
// refused there, while its own main checkout (named through the same alias) is refused like any other main checkout, because the main
// checkout is foreign to a non-lead agent even when it is the agent's own.
func TestCheckoutGuardTreatsTwoPathsToOneCheckoutAsOne(t *testing.T) {
	main, worktree := guardFixture(t)
	root := filepath.Dir(main)
	alias := root + "-alias"
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	shim := aliasGit(t, root, alias)
	env := append(CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, ""), shim...)
	if out, ok := gitIn(t, worktree, env, "commit", "-q", "--allow-empty", "-m", "own worktree"); !ok {
		t.Fatalf("the agent's own worktree, spelled through another path, was refused: %s", out)
	}
	env = append(CheckoutGuardEnv(workerSpec(main, "worker"), nil, false, ""), shim...)
	if out, ok := gitIn(t, main, env, "commit", "-q", "--allow-empty", "-m", "own main"); ok || !strings.Contains(out, "project's main checkout") {
		t.Fatalf("the agent's own main checkout, spelled through another path, was allowed: ok=%t out=%q", ok, out)
	}
	env = append(CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, ""), shim...)
	if out, ok := gitIn(t, main, env, "commit", "-q", "--allow-empty", "-m", "foreign"); ok || !strings.Contains(out, "main checkout that is not yours") {
		t.Fatalf("a different main checkout was allowed: ok=%t out=%q", ok, out)
	}
}

// A reviewer's environment refuses a ref move in every working tree but its own: the main checkout and the worker's linked worktree alike,
// where a worker's environment, in the same fixture, is only refused in the main checkout. Its own checkout (a worktree made for it) moves
// freely, so it can go to each commit under review.
func TestCheckoutGuardRefusesAReviewerInTheWorkersWorktree(t *testing.T) {
	main, workerTree := guardFixture(t)
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	reviewer := CheckoutGuardEnv(workerSpec(reviewerTree, "reviewer"), nil, false, "")
	for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", "written by a reviewer"}, {"checkout", "-q", "--detach", "HEAD~1"}, {"branch", "stray"}} {
		out, ok := gitIn(t, workerTree, reviewer, args...)
		if ok || !strings.Contains(out, "a reviewer never moves HEAD or a branch in another checkout") || !strings.Contains(out, "Your own checkout is "+reviewerTree) {
			t.Errorf("git %v in the worker's worktree: ok=%t out=%q", args, ok, out)
		}
	}
	if out, ok := gitIn(t, main, reviewer, "checkout", "-q", "-b", "fix/x"); ok || !strings.Contains(out, "a reviewer never moves HEAD or a branch") {
		t.Errorf("git checkout in main: ok=%t out=%q", ok, out)
	}
	if out, _ := gitIn(t, workerTree, nil, "rev-list", "--count", "HEAD"); strings.TrimSpace(out) != "2" {
		t.Fatalf("the worker's worktree moved: %q commits", out)
	}
	for _, args := range [][]string{{"checkout", "-q", "--detach", "HEAD~1"}, {"checkout", "-q", "--detach", "master"}, {"commit", "-q", "--allow-empty", "-m", "scratch in its own checkout"}} {
		if out, ok := gitIn(t, reviewerTree, reviewer, args...); !ok {
			t.Errorf("git %v in the reviewer's own checkout: %s", args, out)
		}
	}
	if out, ok := gitIn(t, workerTree, reviewer, "log", "--oneline"); !ok {
		t.Errorf("reading the worker's worktree is not refused: %s", out)
	}
	// A worker in the same fixture is still free to use a linked worktree that is not its own (the half the reviewer's hook tightens).
	worker := CheckoutGuardEnv(workerSpec(reviewerTree, "worker"), nil, false, "")
	if out, ok := gitIn(t, workerTree, worker, "commit", "-q", "--allow-empty", "-m", "worker's own tree"); !ok {
		t.Errorf("a worker's linked worktree is not refused: %s", out)
	}
}

// A reviewer whose own checkout IS the project's main checkout — no reviewer worktree was made for it, or a sweep sent it back to the
// room's checkout — is refused there like every other agent: the own-check exemption is a linked worktree's alone, and a HEAD-only move
// (checkout --detach, switch --detach, reset) is caught by the reviewer's tail, not only a refs/heads/* one. A symlinked spelling of the
// main checkout is the same checkout (the guard compares device and inode and canonical paths), so the refusal reaches it too. Reads
// pass, and a reviewer whose own checkout is a linked worktree in the same fixture still detaches there.
func TestCheckoutGuardRefusesAReviewerWhoseOwnCheckoutIsTheMainCheckout(t *testing.T) {
	main, workerTree := guardFixture(t)
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	env := CheckoutGuardEnv(workerSpec(main, "reviewer"), nil, false, "")
	for _, args := range [][]string{
		{"checkout", "-q", "--detach", "HEAD~1"},
		{"switch", "--detach", "-q", "HEAD~1"},
		{"reset", "-q", "--hard", "HEAD~1"},
		{"checkout", "-q", "-b", "review/x"},
		{"branch", "stray"},
		{"commit", "-q", "--allow-empty", "-m", "x"},
	} {
		out, ok := gitIn(t, main, env, args...)
		if ok || !strings.Contains(out, "never a reviewer's to move") {
			t.Errorf("git %v in the reviewer's own main checkout: ok=%t out=%q", args, ok, out)
		}
	}
	alias := filepath.Dir(main) + "-alias"
	if err := os.Symlink(filepath.Dir(main), alias); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, filepath.Join(alias, "main"), env, "checkout", "-q", "--detach", "HEAD~1"); ok || !strings.Contains(out, "never a reviewer's to move") {
		t.Errorf("git checkout --detach in a symlinked spelling of the reviewer's own main checkout: ok=%t out=%q", ok, out)
	}
	if out, _ := gitIn(t, main, nil, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(out) != "master" {
		t.Fatalf("main moved: %q", out)
	}
	for _, args := range [][]string{{"log", "--oneline"}, {"status", "--porcelain"}, {"rev-parse", "HEAD"}} {
		if out, ok := gitIn(t, main, env, args...); !ok {
			t.Errorf("reading git %v in the reviewer's main checkout was refused: %s", args, out)
		}
	}
	own := CheckoutGuardEnv(workerSpec(reviewerTree, "reviewer"), nil, false, "")
	if out, ok := gitIn(t, reviewerTree, own, "checkout", "-q", "--detach", "HEAD~1"); !ok {
		t.Errorf("git checkout --detach in the reviewer's own linked worktree: %s", out)
	}
	if out, ok := gitIn(t, workerTree, own, "checkout", "-q", "--detach", "HEAD~1"); ok || !strings.Contains(out, "a reviewer never moves HEAD or a branch in another checkout") {
		t.Errorf("git checkout --detach in the worker's worktree: ok=%t out=%q", ok, out)
	}
}

// Even in its own checkout a reviewer cannot move a branch another worktree has checked out: low-level plumbing (`git update-ref`) does
// not check worktree ownership the way `git branch -f` does, so the guard does it itself. HEAD and a branch checked out nowhere still move.
func TestCheckoutGuardRefusesAReviewerMovingAWorktreesBranchFromItsOwnCheckout(t *testing.T) {
	main, workerTree := guardFixture(t) // the worker's worktree is on the task branch
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	reviewer := CheckoutGuardEnv(workerSpec(reviewerTree, "reviewer"), nil, false, "")
	if out, ok := gitIn(t, reviewerTree, reviewer, "update-ref", "refs/heads/task", "HEAD"); ok || !strings.Contains(out, "the branch refs/heads/task is checked out in another checkout") {
		t.Errorf("git update-ref of the worker's checked-out branch from the reviewer's own checkout: ok=%t out=%q", ok, out)
	}
	if out, _ := gitIn(t, workerTree, nil, "rev-parse", "refs/heads/task"); strings.TrimSpace(out) == "" {
		t.Fatal("the worker's branch vanished")
	}
	// A branch checked out nowhere, and the reviewer's own HEAD, still move in its own checkout.
	if out, ok := gitIn(t, reviewerTree, reviewer, "update-ref", "refs/heads/stray", "HEAD"); !ok {
		t.Errorf("git update-ref of a branch no worktree checks out: %s", out)
	}
	if out, ok := gitIn(t, reviewerTree, reviewer, "checkout", "-q", "--detach", "HEAD~1"); !ok {
		t.Errorf("git checkout --detach in the reviewer's own checkout: %s", out)
	}
	// A worker in the same position keeps moving refs from its own worktree: the tightening is the reviewer's alone.
	worker := CheckoutGuardEnv(workerSpec(reviewerTree, "worker"), nil, false, "")
	if out, ok := gitIn(t, reviewerTree, worker, "update-ref", "refs/heads/task", "HEAD"); !ok {
		t.Errorf("git update-ref of the worker's branch from a worker's own worktree: %s", out)
	}
}

func TestIsReviewerRole(t *testing.T) {
	for key, want := range map[string]bool{"reviewer": true, "sec-reviewer": true, "test-reviewer": true, "ux-reviewer": true, "worker": false, "leader": false, "reviewers": false, "": false} {
		if got := IsReviewerRole(key); got != want {
			t.Errorf("IsReviewerRole(%q) = %t", key, got)
		}
	}
}

// The delivery's reviewer flag, decided by role lineage, gives the reviewer's hook to a role whose key does not say reviewer (a custom role
// extending it); without the flag the same key gets the ordinary hook.
func TestCheckoutGuardFollowsTheDeliverysReviewerFlag(t *testing.T) {
	main, workerTree := guardFixture(t)
	customTree := filepath.Join(filepath.Dir(main), "custom-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", customTree, "HEAD"); !ok {
		t.Fatalf("worktree: %s", out)
	}
	flagged := workerSpec(customTree, "qa-check")
	flagged.AgentIsReviewer = true
	if out, ok := gitIn(t, workerTree, CheckoutGuardEnv(flagged, nil, false, ""), "commit", "-q", "--allow-empty", "-m", "x"); ok || !strings.Contains(out, "a reviewer never moves HEAD or a branch") {
		t.Errorf("a flagged custom role in the worker's worktree: ok=%t out=%q", ok, out)
	}
	if out, ok := gitIn(t, workerTree, CheckoutGuardEnv(workerSpec(customTree, "qa-check"), nil, false, ""), "commit", "-q", "--allow-empty", "-m", "x"); !ok {
		t.Errorf("an unflagged custom key keeps the ordinary hook: %s", out)
	}
}

// The hook takes the agent's own checkout from the copy CheckoutGuardEnv wrote into it, never from AIMEBU_GUARD_CHECKOUT in the process
// environment, which the agent controls: an agent that sets the variable to the main checkout itself (the way a worker re-ran the leader's
// gate script after a refusal) gets refused in the main checkout all the same, and its own worktree still takes its commits.
func TestCheckoutGuardIgnoresTheCheckoutVariableAnAgentSets(t *testing.T) {
	main, worktree := guardFixture(t)
	env := append(CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, ""), checkoutGuardEnvName+"="+main)
	for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", "forced"}, {"checkout", "-q", "--detach"}, {"branch", "stray"}} {
		out, ok := gitIn(t, main, env, args...)
		if ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
			t.Errorf("git %v in main with the variable set to main: ok=%t out=%q", args, ok, out)
		}
	}
	if out, _ := gitIn(t, main, nil, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(out) != "master" {
		t.Fatalf("main moved: %q", out)
	}
	if out, ok := gitIn(t, worktree, env, "commit", "-q", "--allow-empty", "-m", "own worktree"); !ok {
		t.Fatalf("the agent's own worktree refused a commit with the variable set to main: %s", out)
	}
}

// reviewerSpecWithFact is a reviewer's spec with the deliver's own-worktree fact on it (nil: the field an older server leaves absent).
func reviewerSpecWithFact(checkout string, own *bool) TurnSpec {
	spec := workerSpec(checkout, "reviewer")
	spec.AgentOwnWorktree = own
	return spec
}

// reviewerSpecWithFactValueEnv is GuardEnv for a reviewer whose spec carries no fact, with an arbitrary value written over the
// own-worktree variable (the empty and garbage spellings a broken delivery could carry).
func reviewerSpecWithFactValueEnv(checkout, value string) []string {
	return append(GuardEnv(reviewerSpecWithFact(checkout, nil), nil, false, ""), OwnWorktreeEnvName+"="+value)
}

// The reviewer's own-checkout exemption follows the own-worktree fact the guard's environment names (AIMEBU_GUARD_OWN_WORKTREE):
// with the fact true, or absent (an older server's delivery, the permissive fallback), the exemption is the linked worktree's alone
// as before; with the fact false — or any set value other than 1, an empty one or garbage included — the server has not granted
// this checkout, so nothing is exempt there —
// the reviewer's own linked worktree included, and the room's shared one (the worker's, a linked worktree of the project) that a
// sweep points a reviewer back at. The project's main checkout is refused in every state.
func TestCheckoutGuardReviewerExemptionFollowsTheOwnWorktreeFact(t *testing.T) {
	main, workerTree := guardFixture(t)
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	one, zero := true, false
	if out, ok := gitIn(t, reviewerTree, GuardEnv(reviewerSpecWithFact(reviewerTree, &one), nil, false, ""), "commit", "-q", "--allow-empty", "-m", "own worktree, fact true"); !ok {
		t.Fatalf("a commit in the reviewer's own worktree with the fact true: %s", out)
	}
	env0 := GuardEnv(reviewerSpecWithFact(reviewerTree, &zero), nil, false, "")
	out, ok := gitIn(t, reviewerTree, env0, "commit", "-q", "--allow-empty", "-m", "own worktree, fact false")
	if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
		t.Errorf("a commit in the reviewer's own worktree with the fact false: ok=%t out=%q", ok, out)
	}
	envSwept := GuardEnv(reviewerSpecWithFact(workerTree, &zero), nil, false, "")
	out, ok = gitIn(t, workerTree, envSwept, "commit", "-q", "--allow-empty", "-m", "the room's worktree, fact false")
	if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
		t.Errorf("a commit in the room's shared worktree with the fact false: ok=%t out=%q", ok, out)
	}
	envOld := GuardEnv(reviewerSpecWithFact(workerTree, nil), nil, false, "")
	if out, ok := gitIn(t, workerTree, envOld, "commit", "-q", "--allow-empty", "-m", "the room's worktree, fact absent"); !ok {
		t.Errorf("a commit in the room's shared worktree with the fact absent (the permissive fallback): %s", out)
	}
	// Any set value other than 1 closes the exemption too: an empty value and garbage are set values, and the gate reads = 1
	// so neither fails open.
	for name, value := range map[string]string{"empty": "", "garbage": "maybe"} {
		out, ok := gitIn(t, reviewerTree, reviewerSpecWithFactValueEnv(reviewerTree, value), "commit", "-q", "--allow-empty", "-m", "own worktree, fact "+name)
		if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
			t.Errorf("a commit in the reviewer's own worktree with the fact %s: ok=%t out=%q", name, ok, out)
		}
		out, ok = gitIn(t, workerTree, reviewerSpecWithFactValueEnv(workerTree, value), "commit", "-q", "--allow-empty", "-m", "the room's worktree, fact "+name)
		if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
			t.Errorf("a commit in the room's shared worktree with the fact %s: ok=%t out=%q", name, ok, out)
		}
	}
	for name, env := range map[string][]string{"fact false": env0, "fact absent": envOld} {
		out, ok := gitIn(t, main, env, "commit", "-q", "--allow-empty", "-m", "main, "+name)
		if ok || !strings.Contains(out, "a reviewer never moves HEAD or a branch in another checkout") {
			t.Errorf("a commit in main with the %s: ok=%t out=%q", name, ok, out)
		}
	}
	// A reviewer whose own checkout IS the main checkout, with the fact false: the tail's main wording stands (the fact-denied
	// wording is for a linked worktree, and main is not one).
	out, ok = gitIn(t, main, GuardEnv(reviewerSpecWithFact(main, &zero), nil, false, ""), "commit", "-q", "--allow-empty", "-m", "own main, fact false")
	if ok || !strings.Contains(out, "never a reviewer's to move") {
		t.Errorf("a commit in the reviewer's own main checkout with the fact false: ok=%t out=%q", ok, out)
	}
	// The Docker spelling carries the fact too: the variable is set (false included) and its name joins the forward list.
	docker := GuardEnv(reviewerSpecWithFact(reviewerTree, &zero), nil, true, "pi-docker-test")
	joined := strings.Join(docker, "\n")
	if !strings.Contains(joined, OwnWorktreeEnvName+"=0") || !strings.Contains(joined, "HARNESS_DOCKER_FORWARD_ENV="+OwnWorktreeEnvName) && !strings.Contains(joined, ","+OwnWorktreeEnvName) {
		t.Errorf("the docker spelling of a reviewer's environment lost the fact: %s", joined)
	}
}
