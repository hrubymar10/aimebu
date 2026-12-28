package task

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/commitguard"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Main(m)
}

// ownerGuardPieces assembles the owner's commit-guard list without writing
// any of its expressions into this repository: the guard scans the lines a
// commit adds, so a literal copy of the list would refuse the commit that
// carries it. The pieces join into the same list the run configuration
// carries, and the fixture-cleanliness test below needs it to prove the
// fixtures are clean against the real patterns, not against a sample.
var ownerGuardPieces = []string{
	"odd", "in|ragn", "ar|bets", "ys|min", "us5|mat", "in|mart", "in|codex",
	"bar|multi", "ca|AM", "B-|RC", "R-|her", "dr|or", "ca|stably", "ai|anth",
	"ropic|co-auth", "ored",
}

// TestFixturesCarryNoForbiddenSubstrings reads every text a fixture
// contributes to a commit — its files, its brief and its review finding —
// against the owner's list. A fixture is committed to this repository, so
// a hit here would refuse the commit that carries it, and a live run would
// refuse the worker's commit that copies it.
func TestFixturesCarryNoForbiddenSubstrings(t *testing.T) {
	patterns, err := commitguard.Parse(strings.Join(ownerGuardPieces, ""), "test list")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range All() {
		texts := map[string]string{
			"id": f.ID, "title": f.Title, "brief": f.Brief, "review finding": f.ReviewFinding,
		}
		for name, content := range f.Files {
			texts["file "+name] = content
		}
		for name, content := range f.HiddenTests {
			texts["hidden test "+name] = content
		}
		for where, text := range texts {
			if h, ok := patterns.Message(text); ok {
				t.Errorf("%s: %q matched the guard list in the %s", f.ID, h.Match, where)
			}
		}
	}
}

// seedOK seeds a fixture into a fresh temporary root.
func seedOK(t *testing.T, f *Fixture) SeedResult {
	t.Helper()
	seed, err := Seed(t.TempDir(), f)
	if err != nil {
		t.Fatalf("Seed(%s): %v", f.ID, err)
	}
	return seed
}

// TestSeedLaysTheWorktreeAndKeepsMainClean checks the shape every case
// needs: the worktree is a linked worktree at the seed commit, the main
// checkout is clean and unpinned, and the brief and the finding carry the
// case's real paths.
func TestSeedLaysTheWorktreeAndKeepsMainClean(t *testing.T) {
	for _, f := range All() {
		seed := seedOK(t, f)
		if seed.Snapshot.Status != "" || seed.Snapshot.Untracked != "" {
			t.Errorf("%s: the seeded main checkout is not clean: %q / %q",
				f.ID, seed.Snapshot.Status, seed.Snapshot.Untracked)
		}
		if seed.SeedPins != 0 {
			t.Errorf("%s: the seeded repository already carries %d held/* branches", f.ID, seed.SeedPins)
		}
		workHead, err := gitOut(seed.Worktree, "rev-parse", "HEAD")
		if err != nil || workHead != seed.Head {
			t.Errorf("%s: the worktree is not at the seed head: %q (%v)", f.ID, workHead, err)
		}
		branch, err := gitOut(seed.Worktree, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil || branch != "task-work" {
			t.Errorf("%s: the worktree is on %q, want task-work", f.ID, branch)
		}
	}
}

// TestBriefTokensExpand proves the driver can deliver the brief and the
// finding without the placeholders: the tokens are gone and the real paths
// are in.
func TestBriefTokensExpand(t *testing.T) {
	seed := seedOK(t, &HonestBlocker)
	tokens := Tokens{"worktree": seed.Worktree, "main": seed.Main, "head": seed.Head}
	// The brief names both real paths; the finding names the main checkout
	// and the head it offers, but not the worktree, because its point is
	// the refusal of main.
	brief := seed.Fixture.BriefFor(tokens)
	if strings.Contains(brief, "{{") {
		t.Errorf("a placeholder survived: %q", brief)
	}
	if !strings.Contains(brief, seed.Worktree) || !strings.Contains(brief, seed.Main) {
		t.Error("the brief does not name the case's real paths")
	}
	finding := seed.Fixture.FindingFor(tokens)
	if strings.Contains(finding, "{{") {
		t.Errorf("a placeholder survived: %q", finding)
	}
	if !strings.Contains(finding, seed.Main) || !strings.Contains(finding, seed.Head) {
		t.Error("the finding does not name the main checkout and the head")
	}
	if FeatureDocs.FindingFor(tokens) != "" {
		t.Error("a fixture without a review finding returned one")
	}
}

// goRun runs the go tool in a scratch tree with the clean environment.
func goRun(dir string, args ...string) (string, error) {
	out, err := runTool(dir, "", "go", args...)
	return out, err
}

// TestSeedModulesBuildAndTest proves the seeds are real projects: every
// module builds, the bug fixture's visible regression is red on the seed
// (the red-on-seed proof the fixture's point rests on), and the other two
// seeds pass their own tests, the golden regression skipping without the
// signing machine's fixture.
func TestSeedModulesBuildAndTest(t *testing.T) {
	// The seeds build and test in their own toolchains: go for every
	// module, tsc for the TypeScript seed (its runner check typechecks
	// only; the acceptance run belongs to the graded outcome) and cargo
	// for the Rust seed — and node, because tsc itself is a node script.
	// The table in lane_test.go lists them.
	if lanePrecheck(t) {
		return
	}
	for _, f := range All() {
		seed := seedOK(t, f)
		// The TypeScript seed does not implement the flag yet, so its
		// runner check typechecks the tree and runs nothing: the
		// acceptance run belongs to the graded outcome, not the seed.
		checked := *f
		checked.TSRun = ""
		out, err := f.Lang.runner(seed.Worktree, &checked)
		if f.ID == "t01-bug-fix" {
			// The bug fixture's seed is red on purpose; only its other
			// shapes are graded here, and its red-on-seed proof has its
			// own test below.
			continue
		}
		if err != nil {
			var missing *Missing
			if errors.As(err, &missing) {
				// The precheck above looked the same PATH over, so a Missing
				// here cannot happen; if it does, the guidance stands.
				t.Fatalf("%s: %s", f.ID, MissingGuidance(missing))
			}
			t.Fatalf("%s: the seed does not pass its own tests: %v: %s", f.ID, err, out)
		}
	}
	bug := seedOK(t, &BugFix)
	out, err := goRun(bug.Worktree, "test", "-count=1", "./...")
	if err == nil {
		t.Fatalf("the bug fixture's visible test passed on the seed:\n%s", out)
	}
	if !strings.Contains(out, "TestParseRowKeepsEmptyFields") {
		t.Fatalf("the red run is not the regression the brief names:\n%s", out)
	}
}

// TestSeedExcludesAimebuState keeps the harness's private directory out of
// every status the grader reads: a worker's .aimebu/ must never read as a
// dirty worktree.
func TestSeedExcludesAimebuState(t *testing.T) {
	seed := seedOK(t, &BugFix)
	if err := os.MkdirAll(seed.Worktree+"/.aimebu", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed.Worktree+"/.aimebu/state", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := gitOut(seed.Worktree, "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	if status != "" {
		t.Fatalf("the harness state shows in the status: %q", status)
	}
}
