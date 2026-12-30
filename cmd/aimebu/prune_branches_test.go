package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// Real-shaped room ids: the prefix "room_" is part of the id, in the database and in the directory name.
const (
	roomMerged   = "room_01M9AAAAAAAAAAAAAAAAAAAAA1"
	roomPicked   = "room_01M9AAAAAAAAAAAAAAAAAAAAA2"
	roomUnmerged = "room_01M9AAAAAAAAAAAAAAAAAAAAA3"
	roomOpen     = "room_01M9AAAAAAAAAAAAAAAAAAAAA4"
	roomDirty    = "room_01M9AAAAAAAAAAAAAAAAAAAAA5"
	roomPlainDir = "room_01M9AAAAAAAAAAAAAAAAAAAAA6"
	roomSecond   = "room_01M9AAAAAAAAAAAAAAAAAAAAA7"
)

type pruneFixture struct {
	t    *testing.T
	repo string
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *pruneFixture) write(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.repo, name), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// newPruneFixture makes a git repository with one commit on master, and a fake server answering
// GET /api/doctor/closed-rooms with the closed rooms of the map: the command reads the closed rooms from the server, never
// from a database file. The fake server listens on the address resolveServerConfig reads from the environment, and the
// config directory holds the doctor key the command must present.
func newPruneFixture(t *testing.T, rooms map[string]string) *pruneFixture {
	t.Helper()
	return newPruneFixtureWithOrphans(t, rooms, nil)
}

func newPruneFixtureWithOrphans(t *testing.T, rooms map[string]string, orphans []string) *pruneFixture {
	t.Helper()
	return newPruneFixtureWithWarnings(t, rooms, orphans, nil)
}

// newPruneFixtureWithWarnings also answers warnings next to the rooms, the way the server answers when the orphan scan did not
// finish: the command must print them and still prune.
func newPruneFixtureWithWarnings(t *testing.T, rooms map[string]string, orphans, warnings []string) *pruneFixture {
	t.Helper()
	config := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", config)
	if err := os.MkdirAll(filepath.Join(config, "server"), 0o700); err != nil {
		t.Fatal(err)
	}
	key := "test-doctor-key"
	if err := os.WriteFile(filepath.Join(config, "server", "doctor.key"), []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/doctor/closed-rooms" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var body strings.Builder
		body.WriteString(`{"rooms":[`)
		first := true
		for id, lifecycle := range rooms {
			if lifecycle != "closed" {
				continue
			}
			if !first {
				body.WriteString(",")
			}
			first = false
			body.WriteString(`{"id":"` + id + `","project_id":"prj_1","closed_at":"2026-01-02 03:04:05"}`)
		}
		body.WriteString(`]`)
		if len(orphans) > 0 {
			body.WriteString(`,"orphans":[`)
			for i, path := range orphans {
				if i > 0 {
					body.WriteString(",")
				}
				body.WriteString(`{"name":"leftover","path":"` + path + `"}`)
			}
			body.WriteString(`]`)
		}
		if len(warnings) > 0 {
			body.WriteString(`,"warnings":[`)
			for i, warning := range warnings {
				if i > 0 {
					body.WriteString(",")
				}
				body.WriteString(`"` + warning + `"`)
			}
			body.WriteString(`]`)
		}
		body.WriteString(`}`)
		_, _ = w.Write([]byte(body.String()))
	}))
	t.Cleanup(server.Close)
	t.Setenv("AIMEBU_BIND", "127.0.0.1")
	t.Setenv("AIMEBU_PORT", strconv.Itoa(testServerPort(t, server.URL)))

	f := &pruneFixture{t: t, repo: t.TempDir()}
	git(t, f.repo, "init", "-b", "master")
	git(t, f.repo, "config", "user.email", "t@example.com")
	git(t, f.repo, "config", "user.name", "T")
	git(t, f.repo, "config", "commit.gpgsign", "false")
	f.write("base.txt", "base")
	git(t, f.repo, "add", ".")
	git(t, f.repo, "commit", "-m", "base")
	return f
}

func (f *pruneFixture) worktree(id string) string {
	return filepath.Join(f.repo, ".aimebu", "worktrees", id)
}

// roomBranch commits a file on aimebu/<id> and returns to master. How: "merge" merges it, "pick" cherry-picks it, "" leaves it unmerged.
func (f *pruneFixture) roomBranch(id, how string) {
	f.t.Helper()
	f.branch("aimebu/"+id, how)
}

func (f *pruneFixture) branch(name, how string) {
	f.t.Helper()
	git(f.t, f.repo, "checkout", "-b", name)
	f.write(strings.ReplaceAll(name, "/", "_")+".txt", name)
	git(f.t, f.repo, "add", ".")
	git(f.t, f.repo, "commit", "-m", "work on "+name)
	sha := git(f.t, f.repo, "rev-parse", "HEAD")
	git(f.t, f.repo, "checkout", "master")
	switch how {
	case "merge":
		git(f.t, f.repo, "merge", "--no-edit", name)
	case "pick":
		// A commit of its own on master first: onto the same parent in the same second, a cherry-pick would reproduce the
		// very same SHA and the branch would count as merged.
		f.write("master-"+strings.ReplaceAll(name, "/", "_")+".txt", "m")
		git(f.t, f.repo, "add", ".")
		git(f.t, f.repo, "commit", "-m", "master moves on")
		git(f.t, f.repo, "cherry-pick", sha)
	}
}

func (f *pruneFixture) run(apply, held bool) string {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	if err := pruneBranches(context.Background(), f.repo, apply, held, &stdout, &stderr); err != nil {
		f.t.Fatalf("pruneBranches: %v\n%s", err, stderr.String())
	}
	return stdout.String()
}

// runErr runs the command expecting the closed-room source to fail: the command prunes nothing and the error is one line.
func (f *pruneFixture) runErr(apply, held bool) string {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	err := pruneBranches(context.Background(), f.repo, apply, held, &stdout, &stderr)
	if err == nil {
		f.t.Fatalf("pruneBranches succeeded, want an error\n%s", stdout.String())
	}
	if strings.ContainsAny(err.Error(), "\n") {
		f.t.Errorf("the failure is not one line: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "nothing pruned") {
		f.t.Errorf("the failure does not say nothing was pruned: %q", err.Error())
	}
	return err.Error()
}

func (f *pruneFixture) branches() string {
	return git(f.t, f.repo, "branch", "--format=%(refname:short)")
}

func (f *pruneFixture) exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func want(t *testing.T, output string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(output, line) {
			t.Errorf("missing %q in:\n%s", line, output)
		}
	}
}

func wantNot(t *testing.T, output string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if strings.Contains(output, line) {
			t.Errorf("unexpected %q in:\n%s", line, output)
		}
	}
}

// fixtureWithEveryKind builds closed rooms (merged, cherry-picked, unmerged, dirty, plain directory) and an open merged one.
func fixtureWithEveryKind(t *testing.T) *pruneFixture {
	f := newPruneFixture(t, map[string]string{
		roomMerged: "closed", roomPicked: "closed", roomUnmerged: "closed", roomOpen: "open", roomDirty: "closed", roomPlainDir: "closed",
	})
	f.roomBranch(roomMerged, "merge")
	f.roomBranch(roomPicked, "pick")
	f.roomBranch(roomUnmerged, "")
	f.roomBranch(roomOpen, "merge")
	f.roomBranch(roomDirty, "merge")
	for _, id := range []string{roomMerged, roomPicked, roomUnmerged, roomOpen, roomDirty} {
		git(t, f.repo, "worktree", "add", f.worktree(id), "aimebu/"+id)
	}
	if err := os.WriteFile(filepath.Join(f.worktree(roomDirty), "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.worktree(roomPlainDir), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPruneBranchesDryRunListsTheEligibleSetAndDeletesNothing(t *testing.T) {
	f := fixtureWithEveryKind(t)
	before := f.branches()
	out := f.run(false, false)

	// A branch checked out in a worktree that is itself pruned goes with it; a dirty worktree keeps its branch.
	want(t, out,
		"Prune worktree: "+f.worktree(roomMerged),
		"Prune worktree: "+f.worktree(roomPicked),
		"Prune worktree: "+f.worktree(roomUnmerged),
		"Prune branch: aimebu/"+roomMerged,
		"Prune branch: aimebu/"+roomPicked, // cherry-picked: only the patch-id is on master
		"Skip preserved worktree: "+f.worktree(roomDirty)+" (1 uncommitted or generated files)",
		"Skip non-worktree directory: "+f.worktree(roomPlainDir),
		"Skip branch (checked out, or commits not all on master): aimebu/"+roomUnmerged,
		"Skip branch (checked out, or commits not all on master): aimebu/"+roomDirty,
		"Dry-run complete",
	)
	wantNot(t, out, "worktree: "+f.worktree(roomOpen), "branch: aimebu/"+roomOpen, "Prune worktree: "+f.worktree(roomDirty), "Prune worktree: "+f.worktree(roomPlainDir))
	if after := f.branches(); after != before {
		t.Errorf("a dry run changed the branches:\nbefore %s\nafter %s", before, after)
	}
	if !f.exists(f.worktree(roomMerged)) {
		t.Error("a dry run removed a worktree")
	}
}

func TestPruneBranchesDryRunListsOrphanWorktreesWithoutDeleting(t *testing.T) {
	orphan := "/repo/.aimebu/worktrees/leftover"
	f := newPruneFixtureWithOrphans(t, map[string]string{}, []string{orphan})
	out := f.run(false, false)
	want(t, out, "Orphan worktree: "+orphan, "Dry-run complete")
	if !f.exists(f.repo) {
		t.Fatal("the repository disappeared")
	}
}

func TestPruneBranchesApplyDeletesOnlyTheEligibleSet(t *testing.T) {
	f := fixtureWithEveryKind(t)
	f.run(true, false)

	branches := f.branches()
	wantNot(t, branches, "aimebu/"+roomMerged, "aimebu/"+roomPicked)
	want(t, branches, "master", "aimebu/"+roomUnmerged, "aimebu/"+roomOpen, "aimebu/"+roomDirty)
	for _, id := range []string{roomMerged, roomPicked, roomUnmerged} {
		if f.exists(f.worktree(id)) {
			t.Errorf("worktree of %s should be removed", id)
		}
	}
	for _, id := range []string{roomOpen, roomDirty, roomPlainDir} {
		if !f.exists(f.worktree(id)) {
			t.Errorf("worktree of %s must stay", id)
		}
	}
	if !f.exists(filepath.Join(f.worktree(roomDirty), "dirty.txt")) {
		t.Error("the dirty worktree lost its file")
	}
}

func TestPruneBranchesIgnoredFilesAreRemovedWithTheWorktree(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.write(".gitignore", "ignored.txt\n")
	git(t, f.repo, "add", ".gitignore")
	git(t, f.repo, "commit", "-m", "ignore")
	f.roomBranch(roomMerged, "merge")
	path := f.worktree(roomMerged)
	git(t, f.repo, "worktree", "add", path, "aimebu/"+roomMerged)
	if err := os.WriteFile(filepath.Join(path, "ignored.txt"), []byte("build output"), 0o644); err != nil {
		t.Fatal(err)
	}

	dry := f.run(false, false)
	want(t, dry, "Prune worktree: "+path, "Prune branch: aimebu/"+roomMerged)
	wantNot(t, dry, "Skip preserved worktree: "+path)

	applied := f.run(true, false)
	want(t, applied, "Removed worktree: "+path, "Deleted branch: aimebu/"+roomMerged)
	wantNot(t, applied, "Preserved worktree: "+path, "failed to delete branch")
	if f.exists(path) {
		t.Error("a worktree with only ignored files should be removed with them")
	}
	want(t, f.branches(), "master")
	wantNot(t, f.branches(), "aimebu/"+roomMerged)
}

func TestPruneBranchesPreservesUntrackedFilesAndSkipsTheirBranch(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.roomBranch(roomMerged, "merge")
	path := f.worktree(roomMerged)
	git(t, f.repo, "worktree", "add", path, "aimebu/"+roomMerged)
	if err := os.WriteFile(filepath.Join(path, "scratch.txt"), []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}

	dry := f.run(false, false)
	want(t, dry, "Skip preserved worktree: "+path+" (1 uncommitted or generated files)")
	wantNot(t, dry, "Prune worktree: "+path, "Prune branch: aimebu/"+roomMerged)

	applied := f.run(true, false)
	wantNot(t, applied, "Prune worktree: "+path, "Removed worktree: "+path, "Deleted branch: aimebu/"+roomMerged)
	if !f.exists(path) {
		t.Error("the worktree with an untracked file was removed")
	}
	if data, err := os.ReadFile(filepath.Join(path, "scratch.txt")); err != nil || string(data) != "work" {
		t.Fatalf("the untracked file was lost: %q err=%v", data, err)
	}
	want(t, f.branches(), "aimebu/"+roomMerged)
}

func TestPruneBranchesPreservesNestedRepositories(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.write(".gitignore", "nested/\n")
	git(t, f.repo, "add", ".gitignore")
	git(t, f.repo, "commit", "-m", "ignore")
	f.roomBranch(roomMerged, "merge")
	path := f.worktree(roomMerged)
	git(t, f.repo, "worktree", "add", path, "aimebu/"+roomMerged)
	nested := filepath.Join(path, "nested")
	if err := os.MkdirAll(filepath.Join(nested, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "payload.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	dry := f.run(false, false)
	want(t, dry, "Skip preserved worktree: "+path+" (contains an embedded repository)")
	wantNot(t, dry, "Prune worktree: "+path, "Prune branch: aimebu/"+roomMerged)

	applied := f.run(true, false)
	wantNot(t, applied, "Removed worktree: "+path, "Deleted branch: aimebu/"+roomMerged)
	if !f.exists(filepath.Join(nested, "payload.txt")) {
		t.Error("the nested repository was removed with the worktree")
	}
	want(t, f.branches(), "aimebu/"+roomMerged)
}

func TestPruneBranchesCanonicalizesSymlinkedRepoPath(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.roomBranch(roomMerged, "merge")
	path := f.worktree(roomMerged)
	git(t, f.repo, "worktree", "add", path, "aimebu/"+roomMerged)
	repo, err := filepath.EvalSymlinks(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := pruneBranchesCommand(context.Background(), []string{"--repo", link, "--apply"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("pruneBranchesCommand exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	out := stdout.String()
	want(t, out, "Removed worktree: "+filepath.Join(repo, ".aimebu", "worktrees", roomMerged), "Deleted branch: aimebu/"+roomMerged)
	wantNot(t, out, "failed to remove worktree", "failed to delete branch")
	if f.exists(path) {
		t.Error("the worktree was not removed through the symlinked --repo path")
	}
	want(t, f.branches(), "master")
	wantNot(t, f.branches(), "aimebu/"+roomMerged)
}

// A branch checked out in a worktree outside the prune set must be skipped by our own guard. `git worktree list --porcelain`
// prints "branch refs/heads/<name>", so comparing the short name never matched.
func TestPruneBranchesSkipsABranchCheckedOutInAnotherWorktree(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomSecond: "closed"})
	f.roomBranch(roomSecond, "merge")
	other := filepath.Join(t.TempDir(), "elsewhere")
	git(t, f.repo, "worktree", "add", other, "aimebu/"+roomSecond)

	set, err := checkedOutBranches(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if got := set["aimebu/"+roomSecond]; len(got) != 1 {
		t.Fatalf("checked-out set = %v, want the branch in one worktree", set)
	}
	out := f.run(true, false)
	want(t, out, "Skip branch (checked out, or commits not all on master): aimebu/"+roomSecond)
	wantNot(t, out, "Prune branch")
	want(t, f.branches(), "aimebu/"+roomSecond)
	if !f.exists(other) {
		t.Error("the other worktree was removed")
	}
}

func TestPruneBranchesSkipsTheBranchCheckedOutInTheMainCheckout(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.roomBranch(roomMerged, "merge")
	git(t, f.repo, "checkout", "aimebu/"+roomMerged)
	out := f.run(true, false)
	want(t, out, "Skip branch (checked out, or commits not all on master): aimebu/"+roomMerged)
	want(t, f.branches(), "aimebu/"+roomMerged, "master")
}

func TestPruneBranchesHeldNeedsTheFlagAndMasterCommits(t *testing.T) {
	f := newPruneFixture(t, map[string]string{})
	f.branch("held/b1-merged", "pick")
	f.branch("held/b2-open", "")
	f.branch("held/b3-checked-out", "merge")
	git(t, f.repo, "worktree", "add", filepath.Join(t.TempDir(), "held-wt"), "held/b3-checked-out")

	out := f.run(true, false)
	wantNot(t, out, "held/")
	want(t, f.branches(), "held/b1-merged", "held/b2-open", "held/b3-checked-out")

	out = f.run(true, true)
	want(t, out, "Deleted branch: held/b1-merged", "Skip branch (checked out, or commits not all on master): held/b2-open", "Skip branch (checked out, or commits not all on master): held/b3-checked-out")
	branches := f.branches()
	wantNot(t, branches, "held/b1-merged")
	want(t, branches, "held/b2-open", "held/b3-checked-out", "master")
}

func TestPruneBranchesNeverDeletesAMovedBranch(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomPicked: "closed"})
	f.roomBranch(roomPicked, "pick")
	stale := git(t, f.repo, "rev-parse", "master") // not the branch tip
	if err := gitDeleteBranch(f.repo, branchPlan{name: "aimebu/" + roomPicked, tip: stale}); err == nil {
		t.Fatal("deleted a branch that is not at the judged tip")
	}
	want(t, f.branches(), "aimebu/"+roomPicked)
}

// The command must never open the server database itself: the closed rooms come from the server through the doctor-key
// route. With no key file, an unreachable server or a rejected key nothing is pruned and the failure is one clear line.
func TestPruneBranchesWithoutADoctorKeyPrunesNothing(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.roomBranch(roomMerged, "merge")
	config, err := resolveServerConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(config.root, "server", "doctor.key")); err != nil {
		t.Fatal(err)
	}
	out := f.runErr(true, false)
	want(t, out, "nothing pruned")
	want(t, f.branches(), "master", "aimebu/"+roomMerged)
}

func TestPruneBranchesWithAnUnreachableServerPrunesNothing(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.roomBranch(roomMerged, "merge")
	t.Setenv("AIMEBU_PORT", "1") // nothing listens on port 1
	out := f.runErr(true, false)
	want(t, out, "server not reachable: nothing pruned")
	want(t, f.branches(), "master", "aimebu/"+roomMerged)
}

func TestPruneBranchesWithARejectedKeyPrunesNothing(t *testing.T) {
	f := newPruneFixture(t, map[string]string{roomMerged: "closed"})
	f.roomBranch(roomMerged, "merge")
	config, err := resolveServerConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.root, "server", "doctor.key"), []byte("stale-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := f.runErr(true, false)
	want(t, out, "the server refused the doctor key: nothing pruned")
	want(t, f.branches(), "master", "aimebu/"+roomMerged)
}

func TestPruneBranchesNeverTouchesMaster(t *testing.T) {
	f := newPruneFixture(t, map[string]string{})
	f.run(true, true)
	want(t, f.branches(), "master")
}

// A warning from the server's orphan scan is printed and does not stop the pruning: the closed rooms are complete even when the
// orphan list is not.
func TestPruneBranchesPrintsScanWarningsAndStillPrunes(t *testing.T) {
	f := newPruneFixtureWithWarnings(t, map[string]string{roomMerged: "closed"}, nil,
		[]string{"the orphan worktree scan did not finish within 3s; the rooms are complete"})
	f.roomBranch(roomMerged, "merge")
	path := f.worktree(roomMerged)
	git(t, f.repo, "worktree", "add", path, "aimebu/"+roomMerged)
	out := f.run(true, false)
	if !strings.Contains(out, "Warning: the orphan worktree scan did not finish") {
		t.Fatalf("the warning is missing:\n%s", out)
	}
	if !strings.Contains(out, "Prune worktree: ") || !strings.Contains(out, "Deleted branch: aimebu/"+roomMerged) {
		t.Fatalf("the merge was not pruned despite the warning:\n%s", out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the worktree survived: %v", err)
	}
}

// With nothing to prune and a warning, the warning is still the answer the person sees.
func TestPruneBranchesPrintsScanWarningsWithNothingToPrune(t *testing.T) {
	f := newPruneFixtureWithWarnings(t, nil, nil,
		[]string{"the orphan worktree scan did not finish within 3s; the rooms are complete"})
	out := f.run(false, false)
	if !strings.Contains(out, "Warning: the orphan worktree scan did not finish") {
		t.Fatalf("the warning is missing:\n%s", out)
	}
	if !strings.Contains(out, "Nothing to prune.") {
		t.Fatalf("the nothing-to-prune line is missing:\n%s", out)
	}
}

// prune-branches resolves and inspects the repository with its own -C path, never an inherited GIT_DIR.
func TestPruneGitIgnoresInheritedGitDir(t *testing.T) {
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "config", "user.name", "Prune")
	git(t, repo, "config", "user.email", "prune@example.invalid")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, repo, "branch", "repo-branch")
	decoy := t.TempDir()
	git(t, decoy, "init", "-q")
	git(t, decoy, "config", "user.name", "Decoy")
	git(t, decoy, "config", "user.email", "decoy@example.invalid")
	git(t, decoy, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, decoy, "branch", "decoy-branch")
	t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
	branches, err := gitListBranches(repo)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(branches, ",")
	if !strings.Contains(joined, "repo-branch") || strings.Contains(joined, "decoy-branch") {
		t.Fatalf("gitListBranches = %v, want the repo's branches only", branches)
	}
}

func writeHeldRefusingHook(t *testing.T, hooks string) {
	t.Helper()
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\n[ \"$1\" = prepared ] || exit 0\nwhile read old new ref; do\n  case \"$ref\" in\n    refs/heads/held/*) echo \"refused held ref $ref\" >&2; exit 1 ;;\n  esac\ndone\nexit 0\n"
	if err := testenv.WriteExecutable(filepath.Join(hooks, "reference-transaction"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func heldHookTestRepo(t *testing.T) (repo, hooks string) {
	t.Helper()
	repo = t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "config", "user.name", "Hooks")
	git(t, repo, "config", "user.email", "hooks@example.invalid")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, repo, "branch", "held/b")
	hooks = t.TempDir()
	writeHeldRefusingHook(t, hooks)
	return repo, hooks
}

func TestPruneGitKeepsReferenceTransactionHookFromConfig(t *testing.T) {
	for _, carrier := range []string{"count", "parameters"} {
		t.Run(carrier, func(t *testing.T) {
			repo, hooks := heldHookTestRepo(t)
			switch carrier {
			case "count":
				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
				t.Setenv("GIT_CONFIG_VALUE_0", hooks)
			case "parameters":
				t.Setenv("GIT_CONFIG_PARAMETERS", "'core.hooksPath="+hooks+"'")
			}
			if out, err := pruneGit(repo, "branch", "-D", "held/b").CombinedOutput(); err == nil {
				t.Fatalf("pruneGit deleted held/b despite the caller's reference-transaction hook: %s", out)
			}
			if out, err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/held/b").CombinedOutput(); err != nil {
				t.Fatalf("held/b did not survive: %v %s", err, out)
			}
		})
	}
}
