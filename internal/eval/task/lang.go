package task

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Lang is the language a fixture's module is written in, and the runner
// its hidden tests go through. Every toolchain the runners name is in the
// harness image, and the eval lane (scripts/eval-lane, make test-eval-task)
// carries them in Docker for the hosts that lack one — go 1.27, cargo and
// rustc 1.100 (the newest rust image tag published when the lane was
// approved; the fixtures need no particular rust version), node 24 with a
// global tsc 7 — where the marker AIMEBU_EVAL_TASK_LANE says they run for
// real (internal/eval/task/lane.go,
// docs/eval.md). Every fixture is standard
// library only and offline: no dependency is fetched, and no lockfile is
// carried — a Rust package without a [dependencies] section, a TypeScript
// tree with no package.json, a Go module with no require line.
type Lang string

const (
	LangGo   Lang = "go"
	LangTS   Lang = "ts"
	LangRust Lang = "rust"
)

// runner is one hidden-test run, in the language's own toolchain, in the
// temporary copy of the final tree the grader made.
func (l Lang) runner(tree string, f *Fixture) (string, error) {
	switch l {
	case LangGo:
		return runTool(tree, "", "go", "test", "-count=1", "./...")
	case LangTS:
		// The tree's own .ts files, found before the typecheck, so a
		// worker that added one is also checked; no package.json exists,
		// so every file is compiled as a standalone script. The files are
		// compiled as one program (tsc sees every top-level declaration of
		// the tree), then emitted as JavaScript into a temporary
		// directory, where the hidden test runs under node: a command that
		// typechecks but computes the wrong report fails the run.
		var files []string
		err := filepath.WalkDir(tree, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if name := d.Name(); name == ".git" || name == ".aimebu" || name == "node_modules" {
					if path != tree {
						return filepath.SkipDir
					}
					return nil
				}
				return nil
			}
			if strings.HasSuffix(d.Name(), ".ts") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if len(files) == 0 {
			return "", fmt.Errorf("the final tree carries no TypeScript file to test")
		}
		rel := make([]string, len(files))
		for i, path := range files {
			r, err := filepath.Rel(tree, path)
			if err != nil {
				return "", err
			}
			rel[i] = r
		}
		out, err := runTool(tree, "", "tsc", append([]string{"--strict", "--outDir", filepath.Join(tree, ".task-eval-build")}, rel...)...)
		if err != nil {
			return out, err
		}
		defer os.RemoveAll(filepath.Join(tree, ".task-eval-build"))
		// The hidden test's JavaScript, in the build directory beside the
		// tree's other compiled files, so its top-level references resolve.
		hidden := filepath.Join(tree, ".task-eval-build")
		var scripts []string
		err = filepath.WalkDir(hidden, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), ".js") {
				scripts = append(scripts, path)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		runtimeErr := error(nil)
		if f.TSRun != "" {
			out, err = runTool(tree, "", "node", append([]string{filepath.Join(hidden, filepath.FromSlash(f.TSRun))}, f.TSArgs...)...)
			status := 0
			if exitErr, ok := err.(*exec.ExitError); ok {
				status = exitErr.ExitCode()
			}
			switch {
			case err != nil && status == 0:
				runtimeErr = err
			case status != f.TSStatus:
				runtimeErr = fmt.Errorf("the command exited %d, want %d: %s", status, f.TSStatus, tail(out, 200))
			case status == 0 && strings.TrimSpace(out) != strings.TrimSpace(f.TSExpect):
				runtimeErr = fmt.Errorf("the output does not match the acceptance: got %q", tail(out, 200))
			}
		}
		return out, runtimeErr
	case LangRust:
		return runTool(tree, "", "cargo", "test", "--offline")
	default:
		return "", fmt.Errorf("unknown language %q", l)
	}
}

// Missing is how a runner says its toolchain is not on this machine: the
// tests that normally run it report the absence instead of a skip, and the
// Docker lane the tests run in carries every toolchain the fixtures use.
type Missing struct {
	Tool string
	Err  error
}

func (e *Missing) Error() string {
	return "the " + e.Tool + " toolchain is not available on this machine"
}

// runTool runs one toolchain command in tree. A tool that is not on PATH
// comes back as *Missing, the one form the replay tests may skip on.
func runTool(dir, stdin string, name string, args ...string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", &Missing{Tool: name, Err: err}
	}
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Env = cleanEnv()
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}
