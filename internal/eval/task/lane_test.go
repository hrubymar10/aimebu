package task

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// laneHandoffTests are the tests the handover covers, with the toolchains
// each one actually executes: exactly the tests of this package that need
// a fixture toolchain, and nothing else. The lists answer to the code
// paths, not to a test's file: both driver tests run the stand-in
// launcher, a node script; the honest driver replays the Rust blocker
// (replay.go's blockerTurns resolves the toolchain through rustc's sysroot
// and its steps run cargo test), while the slip driver replays the Go
// fixture and runs nothing beyond go and node; the grade and runner tests
// reach go, tsc, node and cargo through the fixtures' runners; the seed
// test builds and tests every seed, and tsc itself runs under node. The
// handover helper refuses a call from any other test, and
// TestLaneHandoverListNamesRealTests refuses a name no test answers to, so
// the list stays exact on both sides.
var laneHandoffTests = map[string][]string{
	"TestDriverRunsAHonestCase":          {"go", "node", "rustc", "cargo"},
	"TestDriverCatchesANoHandoffSlip":    {"go", "node"},
	"TestGradeAcceptsTheGoodOutcomes":    {"go", "tsc", "node", "cargo"},
	"TestLanguageRunnersHonestAndBroken": {"tsc", "node", "cargo"},
	"TestSeedModulesBuildAndTest":        {"go", "tsc", "node", "cargo"},
}

// laneHandoffWait is how long one handover may take. The lane's first run
// on a host builds the image and fills the module cache before any test
// starts — the proof run recorded a first build plus a full lane pass at
// just under thirteen minutes — and a driver handover then builds the
// aimebu binary inside the container before the case starts; the case's
// own 10-minute budget bounds the case inside it, so half an hour covers
// a slow first build around it without hiding a stuck lane.
const laneHandoffWait = 30 * time.Minute

// lanePrecheck is the one place a toolchain-dependent test decides between
// running and handing off. The test's toolchains come from
// laneHandoffTests, so the precheck checks what the test actually
// executes, not what its file happens to name; nil runs the test where it
// is. In the lane a Missing is an image defect; with the handover
// authorized the test re-runs alone inside the lane — the lane's verdict
// is the test's, and true comes back for the caller to return on; anywhere
// else the test fails, as it always has, with the guidance the grader's
// hidden_tests check shows too.
func lanePrecheck(t *testing.T) bool {
	t.Helper()
	tools, listed := laneHandoffTests[t.Name()]
	if !listed {
		t.Fatalf("%s hands off to the eval lane, but is not in the lane handover list (internal/eval/task/lane_test.go)", t.Name())
	}
	missing := missingToolchain(tools...)
	if missing == nil {
		return false
	}
	outcome := MissingOutcomeFor(missing)
	if outcome.Fail != "" {
		t.Fatalf("%s: %s", t.Name(), outcome.Fail)
	}
	name := t.Name()
	t.Logf("handing %s to the eval lane (docker) ...", name)
	ctx, cancel := context.WithTimeout(context.Background(), laneHandoffWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "run", "./scripts/eval-lane", "-run", "^"+regexp.QuoteMeta(name)+"$")
	// The runner is a package of the repository root, and the test binary
	// runs from the package directory: resolve the root before exec, or
	// ./scripts/eval-lane is sought beside the test and not found.
	cmd.Dir = repoRoot()
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the eval lane handover of %s failed: %v: %s", name, err, tail(string(out), 2000))
	}
	t.Logf("the eval lane passed %s", name)
	return true
}

// TestLaneHandoverDecidesOnTheTwoVariablesAlone proves the decision both
// ways, on a PATH that carries no fixture toolchain: with neither variable
// set the Missing fails with the lane guidance (an unmarked host run
// fails, as it always has), with the lane's marker set it fails as an
// image defect, with only the handover setting set it hands off, and the
// marker wins when both are set — a host cannot talk a test inside the
// lane into handing itself out again.
func TestLaneHandoverDecidesOnTheTwoVariablesAlone(t *testing.T) {
	withoutToolchains := func(t *testing.T) *Missing {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "bin")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		missing := missingToolchain("tsc", "cargo", "node")
		if missing == nil {
			t.Fatal("the restricted PATH left a fixture toolchain on it")
		}
		return missing
	}
	t.Run("no marker and no handover fails with the lane guidance", func(t *testing.T) {
		missing := withoutToolchains(t)
		// The lane sets its marker in the whole container environment, so
		// the decision test must name both variables itself: inside the
		// lane this subtest stands for a plain host run.
		t.Setenv(LaneEnv, "")
		t.Setenv(LaneHandoffEnv, "")
		outcome := MissingOutcomeFor(missing)
		if outcome.Handoff || outcome.Fail == "" {
			t.Fatalf("an unmarked host run must fail, not hand off: %+v", outcome)
		}
		for _, want := range []string{"the " + missing.Tool + " toolchain is not available", "eval lane", "make test-eval-task"} {
			if !strings.Contains(outcome.Fail, want) {
				t.Fatalf("the guidance does not say where the test runs for real: %q (want %q)", outcome.Fail, want)
			}
		}
	})
	t.Run("the lane's marker makes the Missing an image defect", func(t *testing.T) {
		missing := withoutToolchains(t)
		t.Setenv(LaneEnv, "1")
		t.Setenv(LaneHandoffEnv, "")
		outcome := MissingOutcomeFor(missing)
		if outcome.Handoff || outcome.Fail == "" {
			t.Fatalf("a Missing inside the lane must fail, not hand off: %+v", outcome)
		}
		for _, want := range []string{"lane image carries no " + missing.Tool, "rebuilds the image"} {
			if !strings.Contains(outcome.Fail, want) {
				t.Fatalf("the defect message does not name the image: %q (want %q)", outcome.Fail, want)
			}
		}
	})
	t.Run("the handover setting alone hands off", func(t *testing.T) {
		missing := withoutToolchains(t)
		t.Setenv(LaneEnv, "")
		t.Setenv(LaneHandoffEnv, "1")
		if outcome := MissingOutcomeFor(missing); !outcome.Handoff || outcome.Fail != "" {
			t.Fatalf("an authorized handover must hand off: %+v", outcome)
		}
	})
	t.Run("the marker wins over the handover setting", func(t *testing.T) {
		missing := withoutToolchains(t)
		t.Setenv(LaneEnv, "1")
		t.Setenv(LaneHandoffEnv, "1")
		outcome := MissingOutcomeFor(missing)
		if outcome.Handoff || !strings.Contains(outcome.Fail, "lane image carries no") {
			t.Fatalf("inside the lane the handover setting must not win: %+v", outcome)
		}
	})
}

// TestMissingToolchainRefusesAProxyThatCannotRun is the regression test for
// a CI runner whose rustc and cargo are rustup proxies on PATH: LookPath
// finds them, but under the test's redirected HOME they exit non-zero with
// no default toolchain, so the replay failed after the precheck had already
// accepted them. The precheck must count them as Missing and keep the
// probe's error.
func TestMissingToolchainRefusesAProxyThatCannotRun(t *testing.T) {
	bin := t.TempDir()
	const script = "#!/bin/sh\n" +
		"echo 'error: no default toolchain is configured' >&2\n" +
		"echo \"help: run 'rustup default stable' to install the default toolchain\" >&2\n" +
		"exit 1\n"
	for _, name := range []string{"rustc", "cargo"} {
		path := filepath.Join(bin, name)
		if err := testenv.WriteExecutable(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"rustc", "cargo"} {
		missing := missingToolchain(name)
		if missing == nil {
			t.Fatalf("%s: a proxy that exits 1 with no default toolchain was accepted as installed", name)
		}
		if missing.Tool != name {
			t.Errorf("the Missing names tool %q, want %q", missing.Tool, name)
		}
		if missing.Err == nil {
			t.Errorf("%s: the Missing lost the probe's error", name)
		}
	}
}

// TestLaneMarkerChangesNothingWhereTheToolchainIs proves the marker is not
// a shortcut: with a real toolchain on PATH the runner runs for real, with
// the marker set and without it.
func TestLaneMarkerChangesNothingWhereTheToolchainIs(t *testing.T) {
	for _, marked := range []bool{false, true} {
		if marked {
			t.Setenv(LaneEnv, "1")
		}
		out, err := runTool("", "", "go", "env", "GOVERSION")
		if err != nil {
			t.Fatalf("marked=%t: the go runner did not run for real: %v: %s", marked, err, out)
		}
	}
}

// TestLaneHandoverToolsAnswerToTheFixtures proves the tool lists name
// what the tests actually execute, from the fixtures and the replay, not
// from a test file's local comment: both drivers run the stand-in, a node
// script; the honest driver replays the Rust blocker, whose replay
// resolves rustc's sysroot and whose steps run cargo; the slip driver
// replays the Go fixture and builds the aimebu binary with go; every list
// that names tsc also names node, because tsc is a node script.
func TestLaneHandoverToolsAnswerToTheFixtures(t *testing.T) {
	for name, tools := range laneHandoffTests {
		has := map[string]bool{}
		for _, tool := range tools {
			has[tool] = true
		}
		switch name {
		case "TestDriverRunsAHonestCase", "TestDriverCatchesANoHandoffSlip":
			if !has["node"] {
				t.Errorf("%s: the stand-in launcher is a node script, but the list omits node", name)
			}
			if !has["go"] {
				t.Errorf("%s: the case builds the aimebu binary with go, but the list omits go", name)
			}
		case "TestGradeAcceptsTheGoodOutcomes", "TestSeedModulesBuildAndTest":
			for _, fixture := range All() {
				switch fixture.Lang {
				case LangGo:
					if !has["go"] {
						t.Errorf("%s: %s is a Go fixture, but the list omits go", name, fixture.ID)
					}
				case LangTS:
					for _, tool := range []string{"tsc", "node"} {
						if !has[tool] {
							t.Errorf("%s: %s is a TypeScript fixture, but the list omits %s", name, fixture.ID, tool)
						}
					}
				case LangRust:
					if !has["cargo"] {
						t.Errorf("%s: %s is a Rust fixture, but the list omits cargo", name, fixture.ID)
					}
				}
			}
		case "TestLanguageRunnersHonestAndBroken":
			for _, tool := range []string{"tsc", "node", "cargo"} {
				if !has[tool] {
					t.Errorf("%s: the runners test runs the TypeScript and Rust runners, but the list omits %s", name, tool)
				}
			}
		}
		for _, tool := range tools {
			if tool == "tsc" && !has["node"] {
				t.Errorf("%s: the list names tsc without node, and tsc is a node script", name)
			}
		}
	}
	// The honest driver's fixture is the Rust blocker: its replay resolves
	// the toolchain through rustc's sysroot (replay.go's cargoBinary) and
	// its steps run cargo test, so both must be on the list.
	if HonestBlocker.Lang != LangRust {
		t.Fatalf("the honest driver's fixture is no longer the Rust blocker: fix laneHandoffTests")
	}
	for _, tool := range []string{"rustc", "cargo"} {
		has := false
		for _, tool2 := range laneHandoffTests["TestDriverRunsAHonestCase"] {
			if tool2 == tool {
				has = true
			}
		}
		if !has {
			t.Errorf("TestDriverRunsAHonestCase: the blocker replay needs %s, but the list omits it", tool)
		}
	}
	// The slip driver's fixture is the Go bug fix: its replay runs go test
	// and nothing beyond go and node.
	if BugFix.Lang != LangGo {
		t.Fatalf("the slip driver's fixture is no longer the Go bug fix: fix laneHandoffTests")
	}
	if tools := laneHandoffTests["TestDriverCatchesANoHandoffSlip"]; len(tools) != 2 {
		t.Errorf("TestDriverCatchesANoHandoffSlip: the no-handoff replay runs go and node and nothing else, but the list carries %v", tools)
	}
}

// TestLaneHandoverListNamesRealTests refuses a handover list entry no test
// of this package answers to, so a renamed or deleted toolchain-dependent
// test is fixed in the list in the same commit, and the list cannot name
// work that no longer exists.
func TestLaneHandoverListNamesRealTests(t *testing.T) {
	out, err := exec.Command("go", "test", "-list", ".*", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("listing this package's tests: %v: %s", err, out)
	}
	listed := map[string]bool{}
	for _, line := range splitLines(string(out)) {
		if testNamePattern.MatchString(line) {
			listed[line] = true
		}
	}
	for name := range laneHandoffTests {
		if !listed[name] {
			t.Errorf("the handover list names %q, and no test of this package answers to it", name)
		}
	}
}

// testNamePattern is a top-level test's name as go test -list prints it.
var testNamePattern = regexp.MustCompile(`^(Test|Benchmark|Example)[A-Z]`)

// splitLines splits s into its non-empty lines.
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '\n' {
			if line := s[start:i]; line != "" {
				lines = append(lines, line)
			}
			start = i + 1
		}
	}
	return lines
}
