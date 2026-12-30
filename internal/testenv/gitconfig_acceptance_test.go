package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitConfigHookEnv(base []string, carrier, hooks, lock, queue string) []string {
	env := make([]string, 0, len(base)+4)
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if name == "AIMEBU_TEST_LOCK" || name == "AIMEBU_TEST_QUEUE" ||
			strings.HasPrefix(name, "AIMEBU_TEST_LOCK_") ||
			name == "GIT_CONFIG_COUNT" || name == "GIT_CONFIG_PARAMETERS" ||
			strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "AIMEBU_TEST_LOCK="+lock, "AIMEBU_TEST_QUEUE="+queue)
	switch carrier {
	case "count":
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0="+hooks)
	case "parameters":
		env = append(env, "GIT_CONFIG_PARAMETERS='core.hooksPath="+hooks+"'")
	}
	return env
}

func TestTestLockKeepsReferenceTransactionHookFromConfig(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	script := filepath.Join(root, "scripts", "test-lock.sh")
	for _, carrier := range []string{"count", "parameters"} {
		t.Run(carrier, func(t *testing.T) {
			repo := t.TempDir()
			runGit := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			runGit("init", "-q")
			runGit("config", "user.name", "Hooks")
			runGit("config", "user.email", "hooks@example.invalid")
			runGit("commit", "-q", "--allow-empty", "-m", "base")
			runGit("branch", "held/b")

			hooks := filepath.Join(t.TempDir(), "hooks")
			if err := os.MkdirAll(hooks, 0o755); err != nil {
				t.Fatal(err)
			}
			body := "#!/bin/sh\n[ \"$1\" = prepared ] || exit 0\nwhile read old new ref; do\n  case \"$ref\" in\n    refs/heads/held/*) echo \"refused held ref $ref\" >&2; exit 1 ;;\n  esac\ndone\nexit 0\n"
			if err := WriteExecutable(filepath.Join(hooks, "reference-transaction"), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}

			lockDir := t.TempDir()
			queue := filepath.Join(lockDir, "queue")
			if err := os.MkdirAll(queue, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(script, "git", "-C", repo, "branch", "-D", "held/b")
			cmd.Dir = root
			cmd.Env = gitConfigHookEnv(os.Environ(), carrier, hooks, filepath.Join(lockDir, "lock"), queue)
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("scripts/test-lock.sh let git delete held/b despite the caller's reference-transaction hook: %s", out)
			}
			if out, err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/held/b").CombinedOutput(); err != nil {
				t.Fatalf("held/b did not survive: %v %s", err, out)
			}
		})
	}
}
