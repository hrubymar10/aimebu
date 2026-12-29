package task

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// toolchainProbeWait bounds the precheck's run of rustc and cargo. A
// rustup proxy answers within milliseconds, and a probe that hangs must
// not hold the test before it can hand itself to the lane.
const toolchainProbeWait = 10 * time.Second

// The eval lane (scripts/eval-lane, the make test-eval-task target) is the
// Docker run that carries every toolchain the fixtures use — go, cargo and
// rustc, node with a global tsc — for the hosts that lack one of them (the
// macOS host has no node and no cargo, and there the five
// toolchain-dependent tests of this package used to fail with a Missing).
// The package tells the two cases apart by environment alone, and nothing
// but these two variables turns a Missing into anything but a failure:
//
//   - LaneEnv is set only inside the lane container, by the lane runner
//     (scripts/eval-lane). A Missing there means the image lost a
//     toolchain, and the failure names the image defect.
//   - LaneHandoffEnv is set only by the host's test-race target (the
//     Makefile exports it for its go test). It alone authorizes a
//     toolchain-dependent test to hand itself to the lane: the test
//     re-runs, alone, inside the lane, and the lane's verdict is the
//     test's.
//
// A bare go test on a machine without the toolchains therefore still
// fails, as it always has: no marker, no handover, no skip, no CI-only
// test. The handover covers exactly the tests in lane_test.go's
// laneHandoffTests list — the helper refuses any other caller, and the
// list's membership test refuses a name no test answers to.
const (
	LaneEnv        = "AIMEBU_EVAL_TASK_LANE"
	LaneHandoffEnv = "AIMEBU_EVAL_TASK_LANE_HANDOFF"
)

// laneActive reports whether this process runs inside the lane container.
func laneActive() bool { return os.Getenv(LaneEnv) != "" }

// laneHandoverAuthorized reports whether the host run handed the
// toolchain-dependent tests over to the lane.
func laneHandoverAuthorized() bool { return os.Getenv(LaneHandoffEnv) != "" }

// MissingOutcome is what a caller does with a Missing toolchain: hand the
// test to the lane, or fail with a message that says where the test runs
// for real.
type MissingOutcome struct {
	Handoff bool
	Fail    string // the failure message, when Handoff is false
}

// MissingOutcomeFor is the handover's decision, from the two environment
// variables alone. In the lane, a Missing is an image defect; with the
// handover authorized, the test is handed off; with neither, the Missing
// fails with the guidance the grader's hidden_tests check shows too. The
// marker wins over the handover setting: a host cannot talk a test inside
// the lane into handing itself out again.
func MissingOutcomeFor(m *Missing) MissingOutcome {
	switch {
	case laneActive():
		return MissingOutcome{Fail: m.Error() + "; the eval lane image carries no " + m.Tool +
			" toolchain: make test-eval-task rebuilds the image from scripts/eval-lane/Dockerfile"}
	case laneHandoverAuthorized():
		return MissingOutcome{Handoff: true}
	default:
		return MissingOutcome{Fail: MissingGuidance(m)}
	}
}

// MissingGuidance extends a Missing with what to do about it on a host:
// the toolchain-dependent tests run for real only in the lane, and the
// host's test-race target is what hands them over. A bare go test sees
// the same words and still fails.
func MissingGuidance(m *Missing) string {
	return m.Error() + "; the toolchain-dependent tests of this package run in the eval lane (make test-eval-task, or make test-race, which hands them over; Docker required; docs/eval.md)"
}

// missingToolchain looks executable names up on PATH the way runTool does
// (exec.LookPath), then proves the rust toolchain really runs under the
// same clean environment runTool gives it (cleanEnv): a rustup proxy on
// PATH passes LookPath, but under a redirected HOME it exits non-zero with
// no default toolchain, and the replay's cargoBinary failed on it halfway
// through the work. It returns the first Missing with the probe's error
// kept, so a test that needs several toolchains checks them all before it
// starts and hands itself to the lane at once instead of stopping halfway
// through its work.
func missingToolchain(names ...string) *Missing {
	for _, name := range names {
		path, err := exec.LookPath(name)
		if err != nil {
			return &Missing{Tool: name, Err: err}
		}
		if missing := probeToolchain(name, path); missing != nil {
			return missing
		}
	}
	return nil
}

// probeToolchain runs --version on rustc and cargo under runTool's
// environment and returns the Missing when the executable cannot run. Only
// the rust tools are probed: their executables are rustup proxies, which
// LookPath accepts even when the proxy finds no toolchain to run, while the
// other fixture tools (go, node, tsc) either run or are absent from PATH.
func probeToolchain(name, path string) *Missing {
	if name != "rustc" && name != "cargo" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolchainProbeWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = cleanEnv()
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("%w: %v", ctx.Err(), err)
	}
	detail := strings.TrimSpace(string(out))
	if detail != "" {
		err = fmt.Errorf("%w: %s", err, tail(detail, 200))
	}
	return &Missing{Tool: name, Err: fmt.Errorf("%s --version failed: %w", name, err)}
}
