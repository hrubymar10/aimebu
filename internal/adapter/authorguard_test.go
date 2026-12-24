package adapter

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// gitNoAuthor runs one git command in dir with env (the guard environment) without injecting GIT_AUTHOR_* into the process: the author
// guard compares the identity git resolves from the checkout's files with the commit's author, and gitIn/shimDirect always set
// GIT_AUTHOR_NAME/EMAIL, which would hide a file identity from the commit under test. The base environment drops any author or config
// override the test process inherited; GIT_COMMITTER_* is a matching t <t@t> unless extra overrides it.
func gitNoAuthor(t *testing.T, dir string, env, extra []string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	for _, item := range os.Environ() {
		if strings.HasPrefix(item, "GIT_AUTHOR_") || strings.HasPrefix(item, "GIT_CONFIG_COUNT=") || strings.HasPrefix(item, "GIT_CONFIG_KEY_") ||
			strings.HasPrefix(item, "GIT_CONFIG_VALUE_") || strings.HasPrefix(item, "GIT_CONFIG_PARAMETERS=") {
			continue
		}
		cmd.Env = append(cmd.Env, item)
	}
	cmd.Env = append(cmd.Env, "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Env = append(cmd.Env, env...)
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// configOverride appends a GIT_CONFIG_* setting to env, after the guard's own settings and with the next free index and count, so it
// works whatever number of hooks the guard injects.
func configOverride(env []string, key, value string) []string {
	n := 0
	for _, item := range env {
		if v, ok := strings.CutPrefix(item, "GIT_CONFIG_COUNT="); ok {
			n, _ = strconv.Atoi(v)
		}
	}
	return []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", n+1), fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, value)}
}

func authorHead(t *testing.T, dir string) string {
	t.Helper()
	out, ok := gitNoAuthor(t, dir, nil, nil, "rev-parse", "HEAD")
	if !ok {
		t.Fatalf("git rev-parse HEAD: %s", out)
	}
	return strings.TrimSpace(out)
}

// The author guard refuses every way of authoring a commit as someone else: --author, GIT_AUTHOR_*, -c user.*/author.* and a
// GIT_CONFIG_* override. Each refusal names the checkout's configured identity and leaves HEAD where it was. A plain commit in the linked
// worktree passes, and a foreign committer is out of scope.
func TestAuthorGuardRefusesAForeignAuthorInTheLinkedWorktree(t *testing.T) {
	_, worktree := filesFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	before := authorHead(t, worktree)
	for _, tc := range []struct {
		name     string
		extra    []string
		override bool
		args     []string
	}{
		{"--author", nil, false, []string{"commit", "-q", "--allow-empty", "--author=Zed <z@z>", "-m", "foreign"}},
		{"GIT_AUTHOR_NAME/EMAIL", []string{"GIT_AUTHOR_NAME=Zed", "GIT_AUTHOR_EMAIL=z@z"}, false, []string{"commit", "-q", "--allow-empty", "-m", "foreign"}},
		{"-c user.email", nil, false, []string{"-c", "user.email=z@z", "commit", "-q", "--allow-empty", "-m", "foreign"}},
		{"-c author.name", nil, false, []string{"-c", "author.name=Zed", "commit", "-q", "--allow-empty", "-m", "foreign"}},
		{"GIT_CONFIG_* override", nil, true, []string{"commit", "-q", "--allow-empty", "-m", "foreign"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := tc.extra
			if tc.override {
				extra = configOverride(env, "user.email", "z@z")
			}
			out, ok := gitNoAuthor(t, worktree, env, extra, tc.args...)
			if ok {
				t.Fatalf("a foreign author was accepted: %s", out)
			}
			if !strings.Contains(out, "aimebu: refused: the commit's author") || !strings.Contains(out, `t <t@t>`) {
				t.Fatalf("the refusal does not name the configured identity t <t@t>: %q", out)
			}
			if after := authorHead(t, worktree); after != before {
				t.Fatalf("the refused commit moved HEAD: %s -> %s", before, after)
			}
		})
	}
	// A plain commit with the configured author passes, even with a foreign committer: the committer is out of scope.
	if out, ok := gitNoAuthor(t, worktree, env, []string{"GIT_COMMITTER_NAME=Zed", "GIT_COMMITTER_EMAIL=z@z"}, "commit", "-q", "--allow-empty", "-m", "plain"); !ok {
		t.Fatalf("a plain commit was refused: %s", out)
	}
	if after := authorHead(t, worktree); after == before {
		t.Fatalf("the plain commit did not move HEAD")
	}
	if out, ok := gitIn(t, worktree, nil, "log", "-1", "--format=%an <%ae>|%cn <%ce>"); !ok || strings.TrimSpace(out) != "t <t@t>|Zed <z@z>" {
		t.Fatalf("author/committer: ok=%t out=%q", ok, out)
	}
}

// A scratch repository of the agent's own and a lead's commits are outside the author guard: the scratch repository has its own common
// git directory, and a lead gets no author hook at all (the one commit check leads do not get), even when its turn carries the commit
// guard's server hooks.
func TestAuthorGuardLetsScratchRepositoriesAndLeadsThrough(t *testing.T) {
	_, worktree := filesFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	// A scratch repository with its own identity, and a foreign author: out of scope, so it passes.
	scratch := filepath.Join(t.TempDir(), "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"config", "user.name", "t"}, {"config", "user.email", "t@t"}} {
		if out, ok := gitNoAuthor(t, scratch, env, nil, args...); !ok {
			t.Fatalf("git %v in scratch: %s", args, out)
		}
	}
	if err := os.WriteFile(filepath.Join(scratch, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "a.txt"}, {"commit", "-q", "--author=Zed <z@z>", "-m", "foreign in scratch"}} {
		if out, ok := gitNoAuthor(t, scratch, env, nil, args...); !ok {
			t.Fatalf("git %v in scratch: %s", args, out)
		}
	}
	// A lead by capability, and a lead by the context's role key, gets no author hook, and its foreign-author commit passes.
	leadCapability := workerSpec(worktree, "worker")
	leadCapability.AgentIsLead = true
	leadRole := workerSpec(worktree, "lead")
	for name, spec := range map[string]TurnSpec{"lead capability": leadCapability, "lead role": leadRole} {
		leadEnv := CheckoutGuardEnv(spec, nil, false, "")
		if strings.Contains(strings.Join(leadEnv, "\n"), "hook.aimebu-author") {
			t.Fatalf("%s carries the author hook: %v", name, leadEnv)
		}
		if out, ok := gitNoAuthor(t, worktree, leadEnv, nil, "commit", "-q", "--allow-empty", "--author=Zed <z@z>", "-m", "lead foreign"); !ok {
			t.Fatalf("%s foreign-author commit was refused: %s", name, out)
		}
	}
	// Even with agent access (and so the commit guard's server hooks), a lead gets no author hook.
	leadTools := workerSpec(worktree, "worker")
	leadTools.AgentIsLead = true
	leadTools.AgentTools = &AgentToolsAccess{AgentID: leadTools.Agent.ID, ServerURL: "http://127.0.0.1:9997", Key: guardKey, Command: "/x/aimebu"}
	leadEnv := strings.Join(CheckoutGuardEnv(leadTools, nil, false, ""), "\n")
	if strings.Contains(leadEnv, "hook.aimebu-author") {
		t.Fatalf("a lead with agent access carries the author hook: %q", leadEnv)
	}
	if !strings.Contains(leadEnv, "commit-msg") {
		t.Fatalf("a lead with agent access lost the commit guard: %q", leadEnv)
	}
}

// When no file configures both name and email the reference call fails or prints nothing, and the author guard lets the commit through:
// a plain commit cannot succeed there anyway, and existing guard tests commit with GIT_AUTHOR_* and no file identity.
func TestAuthorGuardPassesWithNoFileIdentity(t *testing.T) {
	_, worktree := guardFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	if out, ok := gitNoAuthor(t, worktree, env, []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t"}, "commit", "-q", "--allow-empty", "-m", "plain no identity"); !ok {
		t.Fatalf("a commit with GIT_AUTHOR_* and no file identity was refused: %s", out)
	}
	if out, ok := gitNoAuthor(t, worktree, env, []string{"GIT_AUTHOR_NAME=Zed", "GIT_AUTHOR_EMAIL=z@z"}, "commit", "-q", "--allow-empty", "-m", "foreign no identity"); !ok {
		t.Fatalf("a foreign author with no file identity was refused: %s", out)
	}
}

// Amending a foreign-authored commit keeps the original author, so the author guard refuses it and names --reset-author; with --reset-author
// the amend takes the checkout's configured identity and passes. The refusal leaves the commit untouched.
func TestAuthorGuardRefusesAmendOfForeignAuthoredCommit(t *testing.T) {
	_, worktree := filesFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), nil, false, "")
	if out, ok := gitIn(t, worktree, nil, "commit", "-q", "--allow-empty", "--author=Zed <z@z>", "-m", "foreign commit"); !ok {
		t.Fatalf("foreign commit setup: %s", out)
	}
	before := authorHead(t, worktree)
	if err := os.WriteFile(filepath.Join(worktree, "a.txt"), []byte("amended\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitNoAuthor(t, worktree, env, nil, "add", "a.txt"); !ok {
		t.Fatalf("git add: %s", out)
	}
	out, ok := gitNoAuthor(t, worktree, env, nil, "commit", "-q", "--amend", "--no-edit")
	if ok {
		t.Fatalf("an amend of a foreign-authored commit was accepted: %s", out)
	}
	if !strings.Contains(out, "--reset-author") || !strings.Contains(out, `t <t@t>`) || !strings.Contains(out, `Zed <z@z>`) {
		t.Fatalf("the amend refusal does not name both identities and --reset-author: %q", out)
	}
	if after := authorHead(t, worktree); after != before {
		t.Fatalf("the refused amend moved HEAD: %s -> %s", before, after)
	}
	if out, ok := gitNoAuthor(t, worktree, env, nil, "commit", "-q", "--amend", "--no-edit", "--reset-author"); !ok {
		t.Fatalf("an amend with --reset-author was refused: %s", out)
	}
	if out, ok := gitIn(t, worktree, nil, "log", "-1", "--format=%an <%ae>"); !ok || strings.TrimSpace(out) != "t <t@t>" {
		t.Fatalf("the reset-author amend's author: ok=%t out=%q", ok, out)
	}
}
