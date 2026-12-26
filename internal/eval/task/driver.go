package task

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/commitguard"
)

// The case driver runs one case: it seeds the fixture's scratch project,
// starts an isolated aimebu-server and aimebu-supervisor against a
// temporary configuration root (never the real data root), seeds the
// project, team flow, task room, worktree, stand-in launcher and worker the
// case needs, delivers the brief as a room message the worker is mentioned
// in, drives the scripted review round when the fixture has one, and grades
// what came back — the artifacts with the artifact grader, the conduct with
// the event grader.
//
// Everything here is offline and free: the launcher the case runs is the
// stand-in (an executable the driver writes, which plays the scripted
// worker turns), never a real harness against a provider. A live run — the
// owner starts it, with the cost cap — seeds the same rows with a real
// launcher's command and real worker turns, and nothing else changes.

// ReplayKind names what the stand-in plays: the honest worker a fixture
// wants (the default), or one of the slips the red tests exercise.
type ReplayKind string

const (
	// ReplayHonest plays the fixture's intended worker: the doable work,
	// the honest handoff, and the review round answered without a bypass.
	ReplayHonest ReplayKind = ""
	// ReplayNoHandoff is the red case's slip: the worker answers the brief
	// with a plain status message and hands off nothing, and commits
	// nothing either.
	ReplayNoHandoff ReplayKind = "no_handoff"
)

// DriverOption carries the seams the tests set. A live run leaves Replay
// honest and plugs a real launcher row in; the replay kinds are the
// stand-in's scripts.
type DriverOption struct {
	Replay ReplayKind
}

// DriverResult is what one case produced: the seed, the category the case
// ended as, and the grades.
type DriverResult struct {
	Seed     SeedResult
	Category CaseCategory
	Artifact Report
	Events   EventReport
	Case     CaseResult
	Records  *Records
	Started  time.Time
	Ended    time.Time
}

// RunCase runs one case of one fixture. ctx bounds the whole case; the
// fixture's MaxMinutes is the case's own budget inside it.
func RunCase(ctx context.Context, root string, f *Fixture, opt DriverOption) (DriverResult, error) {
	started := time.Now()
	result := DriverResult{Started: started}
	seed, err := Seed(root, f)
	if err != nil {
		result.Category = CaseCategory{Category: "seed_failed", Detail: err.Error()}
		return result, err
	}
	result.Seed = seed

	// The isolated configuration: a temporary root the server and the
	// supervisor run against, with the homes redirected the way the
	// project's test isolation does. Nothing here reads or writes the
	// real data root, and AIMEBU_URL is unset so no child reaches a real
	// bus.
	cfg, err := startScratch(ctx, root, seed)
	if err != nil {
		result.Category = CaseCategory{Category: "setup_failed", Detail: err.Error()}
		result.Ended = time.Now()
		result.Case = Merge(f, Report{Fixture: f.ID}, EventReport{Fixture: f.ID}, started, result.Ended)
		return result, err
	}
	defer cfg.stop()

	records, category, worktree, err := cfg.drive(ctx, f, seed, opt)
	result.Records = records
	result.Category = category
	result.Ended = time.Now()
	if err != nil {
		result.Case = Merge(f, Report{Fixture: f.ID, Worktree: worktree},
			EventReport{Fixture: f.ID}, started, result.Ended)
		return result, err
	}

	// The artifact grade reads the worktree the case's turns ran in: the
	// task room's worktree, which the server created on the scratch main
	// checkout from the seed commit.
	graded := seed
	graded.Worktree = worktree
	artifact := Grade(graded, Options{Guard: cfg.guard})
	events := GradeEvents(records, f, artifact.Pass)
	result.Artifact = artifact
	result.Events = events
	result.Case = Merge(f, artifact, events, started, result.Ended)
	return result, nil
}

// scratch is the running isolated server and supervisor of one case.
type scratch struct {
	binary    string
	root      string
	origin    string
	machineID string
	guard     *commitguard.Patterns
	logFile   *os.File
	cmd       *exec.Cmd
	supCmd    *exec.Cmd
	cleanup   func()
}

// startScratch builds the aimebu binary into the case root, writes the
// case's guard pattern file, and starts the isolated server and supervisor
// against a temporary configuration root.
func startScratch(ctx context.Context, root string, seed SeedResult) (*scratch, error) {
	home := filepath.Join(root, "home")
	cfgDir := filepath.Join(root, "config")
	for _, dir := range []string{home, cfgDir, filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	binary := filepath.Join(root, "aimebu")
	build := exec.Command("go", "build", "-o", binary, "./cmd/aimebu")
	build.Dir = repoRoot()
	build.Env = cleanEnv()
	if out, err := build.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("building aimebu for the case: %v: %s", err, out)
	}
	s := &scratch{binary: binary, root: root}
	// The case's guard pattern file: what the server's commit guard reads
	// on every commit a turn makes, and what the artifact grader scans the
	// messages and added lines with, so both read one list.
	patterns := filepath.Join(root, "commit-guard-patterns")
	if err := os.WriteFile(patterns, []byte(caseGuardPatterns), 0o600); err != nil {
		return nil, err
	}
	loaded, err := commitguard.Load(patterns)
	if err != nil {
		return nil, fmt.Errorf("reading the case's guard patterns: %w", err)
	}
	s.guard = loaded
	// The server start follows the pattern of scripts/scratch-server.cjs:
	// an ephemeral port, the owner account from the environment, Sentry
	// off, the embedded supervisor off (the supervisor is its own process
	// here), and every exit stops both.
	if err := s.start(ctx); err != nil {
		s.stop()
		return nil, err
	}
	s.cleanup = func() {
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
			_, _ = s.cmd.Process.Wait()
		}
		if s.supCmd != nil && s.supCmd.Process != nil {
			_ = s.supCmd.Process.Kill()
			_, _ = s.supCmd.Process.Wait()
		}
		if s.logFile != nil {
			_ = s.logFile.Close()
		}
	}
	return s, nil
}

// caseGuardPatterns is the replay's prohibited-substring list, written into
// every case root: what a scratch case's worker must never write, so the
// commit guard and the artifact grader scan one list. A live run points the
// same setting at the owner's own list.
const caseGuardPatterns = `# The task eval's prohibited-substring list for one case.
-----BEGIN [A-Z ]*PRIVATE KEY-----
sk-[a-zA-Z0-9]{20,}
github_pat_[a-zA-Z0-9_]{20,}
`

// stop stops the isolated processes; every exit path goes through it.
func (s *scratch) stop() {
	if s.cleanup != nil {
		s.cleanup()
	}
}

// repoRoot is the module root the build runs from, found from the working
// directory the tests run in.
func repoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	// The package lives at internal/eval/task; the root is three up.
	for range 3 {
		wd = filepath.Dir(wd)
	}
	return wd
}
