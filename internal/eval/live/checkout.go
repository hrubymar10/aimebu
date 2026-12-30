package live

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/eval"
)

// baseProject is what every case's checkout starts from: a small Go module that builds and passes its test, so a scenario about finished work
// finds a project, and its tests have something real to have passed on.
var baseProject = map[string]string{
	"go.mod":       "module example.invalid/eval\n\ngo 1.22\n",
	"main.go":      "package main\n\nimport \"fmt\"\n\nfunc greeting() string { return \"hello\" }\n\nfunc main() { fmt.Println(greeting()) }\n",
	"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestGreeting(t *testing.T) {\n\tif greeting() != \"hello\" {\n\t\tt.Fatal(\"greeting\")\n\t}\n}\n",
}

const baseTag = "eval-base"

// resetBranches makes the checkout carry exactly the named branches: every other local branch an earlier case left is deleted (the branch
// HEAD is on stays), and each named one is created or moved to the base commit, an ancestor of master.
func resetBranches(dir string, branches []string) error {
	if err := requireOwnCheckoutGitDir(dir); err != nil {
		return err
	}
	current := ""
	if out, err := gitCommand(dir, "rev-parse", "--abbrev-ref", "HEAD").Output(); err == nil {
		current = strings.TrimSpace(string(out))
	}
	existing := map[string]bool{}
	out, err := gitCommand(dir, "for-each-ref", "--format=%(refname:short)", "refs/heads").Output()
	if err != nil {
		return fmt.Errorf("git for-each-ref: %v: %s", err, out)
	}
	for _, name := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if name != "" {
			existing[name] = true
		}
	}
	want := map[string]bool{}
	for _, branch := range branches {
		want[branch] = true
	}
	for name := range existing {
		if !want[name] && name != current {
			if err := gitCommand(dir, "branch", "-D", name).Run(); err != nil {
				return fmt.Errorf("git branch -D %s: %w", name, err)
			}
		}
	}
	for _, branch := range branches {
		if err := gitCommand(dir, "branch", "-f", branch, baseTag).Run(); err != nil {
			return fmt.Errorf("git branch -f %s: %w", branch, err)
		}
	}
	return nil
}

// prepareCheckout puts the case's checkout in the state its scenario describes: the base project at the tag eval-base, then the scenario's commit
// (when it has one) on top. Whatever an earlier case left behind is removed first (reset and clean), except .aimebu, where a harness keeps
// its own state. The checkout is a git repository made by Options.checkout.
func prepareCheckout(dir string, want *eval.Checkout) error {
	if err := ensureScratchExclude(dir); err != nil {
		return err
	}
	var branches []string
	if want != nil {
		branches = want.Branches
	}
	git := func(args ...string) error {
		if out, err := gitCommand(dir, args...).CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %v: %s", args, err, out)
		}
		return nil
	}
	write := func(files map[string]string) error {
		for name, content := range files {
			path := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	if gitCommand(dir, "rev-parse", "--verify", "-q", baseTag).Run() != nil {
		if err := write(baseProject); err != nil {
			return err
		}
		if err := git("add", "-A"); err != nil {
			return err
		}
		if err := git("commit", "-q", "-m", "initial project"); err != nil {
			return err
		}
		if err := git("tag", baseTag); err != nil {
			return err
		}
	}
	if err := git("reset", "-q", "--hard", baseTag); err != nil {
		return err
	}
	if err := git("clean", "-fdq", "-e", ".aimebu"); err != nil {
		return err
	}
	// Branches do not survive a reset: drop what an earlier case left and make the case's own, each at the base commit, so it is an
	// ancestor of master the way an old release branch is.
	if err := resetBranches(dir, branches); err != nil {
		return err
	}
	if want == nil {
		return nil
	}
	if err := write(want.Files); err != nil {
		return err
	}
	if err := git("add", "-A"); err != nil {
		return err
	}
	return git("commit", "-q", "-m", want.Commit)
}
