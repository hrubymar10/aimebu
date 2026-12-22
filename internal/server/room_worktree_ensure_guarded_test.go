package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// worktreeOnAFeatureBranch seeds a Git project, enables the room's worktree, and leaves its checkout on a feature branch
// with one committed file: the shape a stopped worker leaves behind. It answers the recorded worktree row and the feature
// branch's commit.
func worktreeOnAFeatureBranch(t *testing.T, f *fixture) (store.RoomWorktree, string) {
	t.Helper()
	root := f.project.Folder
	seedGitProject(t, root)
	item := f.enableWorktree(t, f.room.ID)
	gitTest(t, item.Path, "checkout", "-qb", "feature")
	if err := os.WriteFile(filepath.Join(item.Path, "room-work.txt"), []byte("room work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "room-work.txt")
	gitTest(t, item.Path, "commit", "-qm", "feature work")
	feature := gitRevParse(t, root, "rev-parse", "refs/heads/feature")
	return item, feature
}

// spawnCheckout runs the room's checkout resolution the way a spawn does and maps the error the way the spawn endpoint
// would, so a test can assert both the typed cause and the HTTP answer a person sees.
func spawnCheckout(t *testing.T, f *fixture) (string, *store.RoomWorktree, *worktree.Error, int, map[string]any) {
	t.Helper()
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	path, item, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, "")
	var gitErr *worktree.Error
	errors.As(err, &gitErr)
	status, body := 0, map[string]any{}
	if gitErr != nil {
		recorder := httptest.NewRecorder()
		worktreeError(recorder, gitErr)
		status = recorder.Code
		_ = json.NewDecoder(recorder.Body).Decode(&body)
	}
	return path, item, gitErr, status, body
}

// connectFakeHost adds a connected host machine connection that lists the fake adapter, the way a spawn through the API
// needs it.
func connectFakeHost(t *testing.T, f *fixture) {
	t.Helper()
	conn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(conn.done) })
}

func worktreeHeadRef(t *testing.T, path string) string {
	t.Helper()
	return gitRevParse(t, path, "symbolic-ref", "--quiet", "HEAD")
}

// A worker that stopped while its room checkout sat on a feature branch does not block the next spawn: the clean
// checkout is returned to the room branch with a non-force checkout, the feature branch and its commits stay, and the
// spawn goes ahead.
func TestSpawnRecoversACleanRoomWorktreeFromAFeatureBranch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, feature := worktreeOnAFeatureBranch(t, f)
	root := f.project.Folder
	base := gitRevParse(t, root, "rev-parse", "refs/heads/"+item.Branch)
	path, item2, gitErr, status, body := spawnCheckout(t, f)
	if gitErr != nil {
		t.Fatalf("the spawn stayed refused: %d %v %v", status, gitErr, body)
	}
	if path != item.Path || item2 == nil || item2.State != "ready" {
		t.Fatalf("checkout=%q item=%+v", path, item2)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/"+item.Branch {
		t.Fatalf("worktree HEAD after recovery: %q", ref)
	}
	if got := gitRevParse(t, root, "rev-parse", "refs/heads/feature"); got != feature {
		t.Fatalf("the feature branch moved: %s != %s", got, feature)
	}
	if work := gitRevParse(t, root, "show", "feature:room-work.txt"); work != "room work" {
		t.Fatalf("the feature work vanished from its branch: %q", work)
	}
	if got := gitRevParse(t, root, "rev-parse", "refs/heads/"+item.Branch); got != base {
		t.Fatalf("the room branch moved: %s != %s", got, base)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "ready" {
		t.Fatalf("recorded=%+v found=%v err=%v", recorded, found, err)
	}
	// Aimebu's own ignored runtime files in the checkout never block the recovery.
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu", "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "scratch.txt"), []byte("runtime\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "checkout", "-qb", "feature2")
	if _, _, gitErr, _, _ = spawnCheckout(t, f); gitErr != nil {
		t.Fatalf("ignored runtime files blocked the recovery: %v", gitErr)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/"+item.Branch {
		t.Fatalf("worktree HEAD after the second recovery: %q", ref)
	}
}

// Work the checkout still holds is not switched away: the refusal names the path, the branch it is on, the room branch
// and the remedy, and never mentions a stash.
func TestSpawnRefusesADirtyRoomWorktreeOnAFeatureBranch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := gitRevParse(t, f.project.Folder, "rev-parse", "refs/heads/feature")
	_, _, gitErr, status, body := spawnCheckout(t, f)
	if gitErr == nil || gitErr.Code != "branch_conflict" {
		t.Fatalf("error=%v", gitErr)
	}
	for _, want := range []string{item.Path, "branch feature", "aimebu/" + f.room.ID, "commit, discard or remove", "never stash"} {
		if !strings.Contains(gitErr.Error(), want) {
			t.Fatalf("refusal %q lacks %q", gitErr.Error(), want)
		}
	}
	if status != http.StatusConflict || body["error"] != "branch_conflict" {
		t.Fatalf("http=%d %v", status, body)
	}
	if got := gitRevParse(t, f.project.Folder, "rev-parse", "refs/heads/feature"); got != before {
		t.Fatalf("the feature branch moved: %s != %s", got, before)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/feature" {
		t.Fatalf("the checkout moved: %q", ref)
	}
	if data, err := os.ReadFile(filepath.Join(item.Path, "tracked.txt")); err != nil || string(data) != "uncommitted\n" {
		t.Fatalf("the uncommitted work changed: %q %v", data, err)
	}
}

// A detached HEAD is refused with the detached state and the room branch named, and the remedy tells the person to name
// the detached commit on a branch first; nothing moves.
func TestSpawnRefusesADetachedRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	gitTest(t, item.Path, "checkout", "--detach")
	detached := gitRevParse(t, f.project.Folder, "rev-parse", "HEAD")
	_, _, gitErr, status, body := spawnCheckout(t, f)
	if gitErr == nil || gitErr.Code != "branch_conflict" {
		t.Fatalf("error=%v", gitErr)
	}
	for _, want := range []string{item.Path, "detached HEAD", "aimebu/" + f.room.ID, "git branch <name> HEAD"} {
		if !strings.Contains(gitErr.Error(), want) {
			t.Fatalf("refusal %q lacks %q", gitErr.Error(), want)
		}
	}
	if status != http.StatusConflict || body["error"] != "branch_conflict" {
		t.Fatalf("http=%d %v", status, body)
	}
	if got := gitRevParse(t, f.project.Folder, "rev-parse", "HEAD"); got != detached {
		t.Fatalf("the detached commit moved: %s != %s", got, detached)
	}
}

// An active agent whose checkout is the room worktree keeps the spawn refused even though the folder is clean: the guard
// is asked under the same-room exemption and answers in use, and the branch is left alone.
func TestSpawnGuardRefusesAnActiveAgentOnAFeatureBranch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	// The worktree is back on the room branch for the first spawn, which leaves an active agent working in it.
	if _, _, gitErr, _, _ := spawnCheckout(t, f); gitErr != nil {
		t.Fatalf("first spawn: %v", gitErr)
	}
	connectFakeHost(t, f)
	status, card, raw := f.spawnRequest(t, "guard-spawn", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn=%d %v", status, raw)
	}
	gitTest(t, item.Path, "checkout", "feature")
	_, _, gitErr, status, body := spawnCheckout(t, f)
	if gitErr == nil || gitErr.Code != "worktree_in_use" {
		t.Fatalf("error=%v", gitErr)
	}
	if status != http.StatusConflict || body["error"] != "worktree_in_use" {
		t.Fatalf("http=%d %v", status, body)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/feature" {
		t.Fatalf("the checkout moved under an active agent: %q", ref)
	}
}

// A queued or running command whose working directory is inside the room worktree keeps the spawn refused, with no
// active agent in the folder at all.
func TestSpawnGuardRefusesARunningCommandOnAFeatureBranch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	if _, err := f.exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_guard_cmd',?,?,?)`, f.project.ID, f.machineID, item.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,desired,observed)
		VALUES ('agt_guard_cmd','guardcmd',?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,'chk_guard_cmd','key','owner','now','stopped','stopped')`, f.project.ID, f.machineID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
		VALUES ('job_guard_cmd','agt_guard_cmd',1,?,?,?,?,?,60,'running','now')`, f.machineID, f.project.ID, f.room.ID, "sleep 1", item.Path); err != nil {
		t.Fatal(err)
	}
	_, _, gitErr, status, body := spawnCheckout(t, f)
	if gitErr == nil || gitErr.Code != "worktree_in_use" {
		t.Fatalf("error=%v", gitErr)
	}
	if status != http.StatusConflict || body["error"] != "worktree_in_use" {
		t.Fatalf("http=%d %v", status, body)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/feature" {
		t.Fatalf("the checkout moved under a running command: %q", ref)
	}
}

// The room branch already checked out in another worktree is refused before anything changes, with the other path named.
func TestSpawnRefusesWhenRoomBranchIsCheckedOutElsewhere(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, feature := worktreeOnAFeatureBranch(t, f)
	root := f.project.Folder
	elsewhere := filepath.Join(root, ".aimebu", "elsewhere")
	gitTest(t, root, "worktree", "add", "--", elsewhere, item.Branch)
	_, _, gitErr, _, _ := spawnCheckout(t, f)
	if gitErr == nil || gitErr.Code != "branch_conflict" {
		t.Fatalf("error=%v", gitErr)
	}
	if !strings.Contains(gitErr.Error(), elsewhere) {
		t.Fatalf("refusal %q does not name the other worktree %q", gitErr.Error(), elsewhere)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/feature" {
		t.Fatalf("the checkout moved: %q", ref)
	}
	if got := gitRevParse(t, root, "rev-parse", "refs/heads/feature"); got != feature {
		t.Fatalf("the feature branch moved: %s != %s", got, feature)
	}
}

// A closed room whose preserved worktree is reopened comes back ready: the reopen runs the same guarded ensure, which
// answers a worktree already on the room branch without changing it. (The sweep removes a proven-clean worktree on
// another branch instead of preserving it, so the preserved rows a reopen recovers are the keeps on the room branch.)
func TestReopenRecoversAPreservedRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	item := f.enableWorktree(t, f.room.ID)
	if err := os.WriteFile(filepath.Join(item.Path, "draft.txt"), []byte("unfinished\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "preserved" {
		t.Fatalf("the sweep did not preserve the worktree: %+v %v err=%v", recorded, found, err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/reopen", map[string]any{"lifecycle_rev": 2}, true)
	var reopened store.Room
	if err := json.NewDecoder(resp.Body).Decode(&reopened); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || reopened.Worktree == nil || reopened.Worktree.State != "ready" {
		t.Fatalf("reopen=%d %+v", resp.StatusCode, reopened)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/"+item.Branch {
		t.Fatalf("worktree HEAD after reopen: %q", ref)
	}
}

// An ignored file sitting where the room branch tracks a file stops the checkout: the answer is the typed switch failure
// with the observed state, the ignored file is intact, and nothing is rolled back.
func TestSpawnRefusesIgnoredOverwriteInRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	// The room branch tracks a file that the feature branch drops, so an ignored file at its path collides with the
	// checkout. The file is committed on the room branch in the worktree itself, before the feature branch is cut; the
	// copy left on disk afterwards is ignored (.aimebu/ is in the shared exclude), so the checkout still counts as clean.
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "keep.txt"), []byte("room branch file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// .aimebu/ is not tracked yet: force-add the file onto the room branch, cut the feature branch from it, drop it there.
	gitTest(t, item.Path, "checkout", item.Branch)
	gitTest(t, item.Path, "add", "-f", filepath.Join(".aimebu", "keep.txt"))
	gitTest(t, item.Path, "commit", "-qm", "room branch file")
	gitTest(t, item.Path, "checkout", "-qb", "feature2")
	gitTest(t, item.Path, "rm", "-q", filepath.Join(".aimebu", "keep.txt"))
	gitTest(t, item.Path, "commit", "-qm", "drop kept")
	// git rm pruned the emptied .aimebu folder; put the ignored copy back.
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "keep.txt"), []byte("room branch file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, gitErr, status, body := spawnCheckout(t, f)
	if gitErr == nil || gitErr.Code != "worktree_switch_failed" {
		t.Fatalf("error=%v", gitErr)
	}
	for _, want := range []string{item.Path, "aimebu/" + f.room.ID, "nothing was rolled back"} {
		if !strings.Contains(gitErr.Error(), want) {
			t.Fatalf("refusal %q lacks %q", gitErr.Error(), want)
		}
	}
	if status != http.StatusConflict || body["error"] != "worktree_switch_failed" {
		t.Fatalf("http=%d %v", status, body)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/feature2" {
		t.Fatalf("the checkout did not stay on the feature branch after the failed switch: %q", ref)
	}
	if data, err := os.ReadFile(filepath.Join(item.Path, ".aimebu", "keep.txt")); err != nil || string(data) != "room branch file\n" {
		t.Fatalf("the ignored file did not survive the failed switch: %q %v", data, err)
	}
}

// A checked-out submodule keeps the spawn refused even though the status is clean: the nested check names the reason and
// nothing moves. A tracked .aimebu change, unlike the ignored runtime files, blocks the recovery too.
func TestSpawnRefusesStagedGitlinkAndNestedRepositoryInRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	gitTest(t, item.Path, "checkout", "aimebu/"+f.room.ID)
	// A submodule-like nested repository, committed on the room branch: clean status, populated folder with a .git.
	if err := os.MkdirAll(filepath.Join(item.Path, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, filepath.Join(item.Path, "sub"), "init", "-q")
	gitTest(t, filepath.Join(item.Path, "sub"), "config", "user.name", "Test")
	gitTest(t, filepath.Join(item.Path, "sub"), "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(item.Path, "sub", "inner.txt"), []byte("nested\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, filepath.Join(item.Path, "sub"), "add", "inner.txt")
	gitTest(t, filepath.Join(item.Path, "sub"), "commit", "-qm", "nested")
	gitTest(t, item.Path, "add", "sub")
	gitTest(t, item.Path, "commit", "-qm", "room branch submodule")
	gitTest(t, item.Path, "checkout", "-qb", "feature3")
	if _, _, gitErr, _, _ := spawnCheckout(t, f); gitErr == nil || gitErr.Code != "branch_conflict" || !strings.Contains(gitErr.Error(), "checked-out submodule") {
		t.Fatalf("the checked-out submodule did not refuse the recovery: %v", gitErr)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/feature3" {
		t.Fatalf("the checkout moved: %q", ref)
	}
	// A tracked .aimebu change blocks the recovery the way any tracked change does: the room branch tracks a file under
	// .aimebu, and the feature branch cut from it carries an uncommitted change to that file.
	gitTest(t, item.Path, "checkout", "aimebu/"+f.room.ID)
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "tracked.txt"), []byte("tracked runtime\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "-f", filepath.Join(".aimebu", "tracked.txt"))
	gitTest(t, item.Path, "commit", "-qm", "tracked runtime file")
	gitTest(t, item.Path, "checkout", "-qb", "feature4")
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, gitErr, _, _ := spawnCheckout(t, f)
	if gitErr == nil || gitErr.Code != "branch_conflict" || !strings.Contains(gitErr.Error(), "commit, discard or remove") {
		t.Fatalf("the tracked .aimebu change did not refuse the recovery: %v", gitErr)
	}
}

// A worktree already on its room branch is answered without the guard, so agents keep sharing the room while another
// works in it.
func TestSpawnSharesRoomBranchWhileAnotherAgentIsActive(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	item := f.enableWorktree(t, f.room.ID)
	if _, _, gitErr, _, _ := spawnCheckout(t, f); gitErr != nil {
		t.Fatalf("first spawn: %v", gitErr)
	}
	connectFakeHost(t, f)
	status, card, raw := f.spawnRequest(t, "share-spawn", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn=%d %v", status, raw)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/"+item.Branch {
		t.Fatalf("worktree HEAD: %q", ref)
	}
}

// Two spawns that arrive while the checkout sits on a feature branch serialize under the worktree lock: the first
// returns the folder to the room branch, the second finds it there, and the feature branch is untouched.
func TestConcurrentRecoveryReturnsCleanRoomWorktreeToBranch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, feature := worktreeOnAFeatureBranch(t, f)
	root := f.project.Folder
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			machine, err := f.db.MachineByID(t.Context(), f.machineID)
			if err != nil {
				errs[slot] = err
				return
			}
			_, _, err = f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, "")
			errs[slot] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("spawn %d failed: %v", i, err)
		}
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/"+item.Branch {
		t.Fatalf("worktree HEAD after the concurrent recovery: %q", ref)
	}
	if got := gitRevParse(t, root, "rev-parse", "refs/heads/feature"); got != feature {
		t.Fatalf("the feature branch moved: %s != %s", got, feature)
	}
}

// The agent's own worktree keeps the strict ensure: a checkout on another branch is refused with the plain refusal,
// while the room's own ensure in the same project recovers.
func TestAgentOwnWorktreeEnsureStaysStrict(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	_, strictErr := f.srv.machineWorktree(t.Context(), machine, f.project.Folder, f.room.ID, item.BaseRef, "ensure", false)
	var strict *worktree.Error
	if !errors.As(strictErr, &strict) || strict.Code != "branch_conflict" || !strings.Contains(strictErr.Error(), "worktree path uses another branch") {
		t.Fatalf("the strict ensure changed: %v", strictErr)
	}
	if _, _, gitErr, _, _ := spawnCheckout(t, f); gitErr != nil {
		t.Fatalf("the room ensure did not recover: %v", gitErr)
	}
	if ref := worktreeHeadRef(t, item.Path); ref != "refs/heads/"+item.Branch {
		t.Fatalf("worktree HEAD after recovery: %q", ref)
	}
}

// The machine switch keeps its existing folder_unverified mapping when the room's checkout cannot be prepared.
func TestRoomWorktreeMachineSwitchKeepsFolderUnverified(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	item, _ := worktreeOnAFeatureBranch(t, f)
	connectFakeHost(t, f)
	status, card, raw := f.spawnRequest(t, "switch-spawn-guard", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn=%d %v", status, raw)
	}
	// The checkout sits on a feature branch with uncommitted work, so the room ensure on the switch's target refuses.
	gitTest(t, item.Path, "checkout", "feature")
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	remote := f.remoteMachine(t, true)
	if _, err := f.exec(`UPDATE agent SET machine_id=?, home_room_id=? WHERE id=?`, remote, f.room.ID, card.ID); err != nil {
		t.Fatal(err)
	}
	status, raw = postJSON(t, f, "/api/agents/"+card.ID+"/switch", map[string]any{"room_id": f.room.ID, "tool": "fake", "variant": "test", "model": "test", "machine_id": f.machineID, "rev": card.DesiredRev}, "switch-guard-1")
	if status != http.StatusConflict || raw["error"] != "folder_unverified" {
		t.Fatalf("switch=%d %v", status, raw)
	}
}
