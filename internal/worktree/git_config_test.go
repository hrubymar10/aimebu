package worktree

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestGuardedGitKeepsCallerConfig(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "test.caller")
	t.Setenv("GIT_CONFIG_VALUE_0", "kept")
	out, err := guardedGit(context.Background(), repo, nil, "config", "--get", "test.caller").Output()
	if err != nil {
		t.Fatalf("guardedGit config --get test.caller: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "kept" {
		t.Fatalf("guardedGit dropped the caller's git config: got %q, want %q", got, "kept")
	}
}
