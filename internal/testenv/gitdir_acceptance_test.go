package testenv

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A representative part of the suite, run with GIT_DIR pointing at a decoy repository in a temporary folder, must leave that repository
// untouched: its config, refs, hooks and info are the sentinel state seeded here and no test may delete or rewrite any of them.
func TestInheritedGitDirLeavesDecoyRepositoryUntouched(t *testing.T) {
	root := moduleRoot(t)
	decoy := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", decoy}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Decoy")
	runGit("config", "user.email", "decoy@example.invalid")
	runGit("commit", "-q", "--allow-empty", "-m", "decoy sentinel")
	runGit("branch", "decoy-keep")
	before := decoyGitSnapshot(t, decoy)

	const representative = "TestPrepareCheckoutResetsBetweenCases|TestScenarioCheckoutsCarryTheirNamedBranches|TestHostGitRunsNoProgramTheRepositoryNames|TestHostGitKeepsGlobalFiltersAndDropsLocalOnes|TestGitShimLeavesTheMainCheckoutUntouched|TestCheckoutGuardRefusesTheMainCheckoutForAWorker|TestCheckFindsTheNewestStableRelease"
	cmd := exec.Command("go", "test", "-count=1", "-buildvcs=false", "-run", representative,
		"./internal/eval/live", "./internal/worktree", "./internal/adapter", "./internal/updatecheck")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_DIR="+filepath.Join(decoy, ".git"))
	out, runErr := cmd.CombinedOutput()
	after := decoyGitSnapshot(t, decoy)
	if before != after {
		t.Fatalf("the decoy repository changed under GIT_DIR:\nbefore:\n%s\nafter:\n%s\nchild: %v\n%s", before, after, runErr, out)
	}
	if runErr != nil {
		t.Fatalf("the representative suite failed with GIT_DIR pointing at the decoy: %v\n%s", runErr, out)
	}
}

func decoyGitSnapshot(t *testing.T, repo string) string {
	t.Helper()
	var b strings.Builder
	for _, name := range []string{"config", "refs", "hooks", "info"} {
		root := filepath.Join(repo, ".git", name)
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repo, path)
			info, err := entry.Info()
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s mode=%v size=%d\n", rel, info.Mode(), info.Size())
			if entry.Type().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				fmt.Fprintf(&b, "%x\n", sha256.Sum256(data))
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return b.String()
}
