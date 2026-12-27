package server

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A reviewer spawned into a task room does not get the room's shared worktree (the worker's): it gets a worktree of its own at the room's
// base, and the git guard its turns run under refuses it a ref move in the worker's worktree, which it can still read.
func TestReviewerSpawnsInACheckoutOfItsOwnAndCannotWriteTheWorkers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	f.connectSupervisor(t, true)
	f.room = f.newTaskRoom("review isolation")

	status, worker := f.spawnSession(t, "rev-worker", map[string]any{"role_key": "worker", "name": "wanda"})
	if status != 201 {
		t.Fatalf("worker: %d %v", status, worker)
	}
	status, reviewer := f.spawnSession(t, "rev-reviewer", map[string]any{"role_key": "reviewer", "name": "rhea"})
	if status != 201 {
		t.Fatalf("reviewer: %d %v", status, reviewer)
	}
	workerPath, err := f.db.AgentCheckoutPath(t.Context(), worker["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	reviewerPath, err := f.db.AgentCheckoutPath(t.Context(), reviewer["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if workerPath != filepath.Join(f.project.Folder, ".aimebu", "worktrees", f.room.ID) {
		t.Fatalf("the worker works in the room's worktree: %q", workerPath)
	}
	if reviewerPath == workerPath || reviewerPath != filepath.Join(f.project.Folder, ".aimebu", "worktrees", f.room.ID+"-rhea") {
		t.Fatalf("the reviewer's checkout %q must be its own, not the worker's %q", reviewerPath, workerPath)
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), reviewer["id"].(string)); err != nil || !found || own.Path != reviewerPath || own.State != "ready" {
		t.Fatalf("the reviewer's worktree is recorded: %+v found=%v err=%v", own, found, err)
	}
	if _, found, _ := f.db.AgentWorktreeOf(t.Context(), worker["id"].(string)); found {
		t.Fatal("the worker has no worktree of its own besides the room's")
	}

	probe := exec.Command("git", "--version")
	if out, err := probe.Output(); err != nil || !strings.Contains(string(out), "git version 2.") {
		t.Skip("no git")
	}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{ID: reviewer["id"].(string)}, CheckoutPath: reviewerPath,
		ContextJSON: []byte(`{"you_are":{"id":"` + reviewer["id"].(string) + `","role":"reviewer"}}`)}
	env := adapter.CheckoutGuardEnv(spec, os.Environ(), false, "")
	if !containsEnv(env, "AIMEBU_GUARD_CHECKOUT="+reviewerPath) {
		t.Skip("git older than 2.54: the guard is not set")
	}
	// The author is the checkout's configured identity, so the author guard lets the commit reach the checkout guard this test observes.
	run := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(env, "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(workerPath, "commit", "-q", "--allow-empty", "-m", "a reviewer wrote this"); err == nil || !strings.Contains(out, "a reviewer never moves HEAD or a branch") {
		t.Fatalf("a reviewer's commit in the worker's worktree was allowed: err=%v out=%s", err, out)
	}
	if out, err := run(workerPath, "log", "--oneline"); err != nil {
		t.Fatalf("reading the worker's worktree: %v %s", err, out)
	}
	if out, err := run(reviewerPath, "checkout", "-q", "--detach", "HEAD"); err != nil {
		t.Fatalf("moving its own checkout: %v %s", err, out)
	}
}

func containsEnv(env []string, want string) bool {
	for _, item := range env {
		if item == want {
			return true
		}
	}
	return false
}

// An automatic worktree that cannot be made for a fixable reason (a leftover detached worktree at the room's path, a machine the
// owner has not admitted) refuses the spawn instead of answering with the project's main checkout: the refusal keeps the room's
// checkout decision open, so a fix is followed by a retry that makes the worktree, and the room is never pinned to the main
// checkout for good. The refusal names the folder that blocks the worktree.
func TestAutoWorktreeRefusesAFixableFailureAndKeepsTheDecisionOpen(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	root := f.project.Folder
	initRepo(t, root)
	if err := os.MkdirAll(filepath.Join(root, ".aimebu", "worktrees"), 0700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "worktree", "add", "-q", "--detach", filepath.Join(root, ".aimebu", "worktrees", f.room.ID))
	_, _, err = f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, "")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, ".aimebu", "worktrees", f.room.ID)) {
		t.Fatalf("a leftover detached worktree must refuse the spawn naming its folder: %v", err)
	}
	if mode, _ := f.db.RoomCheckoutMode(t.Context(), f.room.ID); mode != "" {
		t.Fatalf("a refused spawn must not settle the room's checkout: %q", mode)
	}
	if item, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID); err != nil || !found || item.State != "failed" {
		t.Fatalf("the refused ensure is recorded as failed, not ready: %+v found=%v err=%v", item, found, err)
	}
	// Once the leftover is gone, the same call makes the worktree.
	gitTest(t, root, "worktree", "remove", "--force", filepath.Join(root, ".aimebu", "worktrees", f.room.ID))
	path, item, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, "")
	if err != nil || item == nil || item.State != "ready" || path != filepath.Join(root, ".aimebu", "worktrees", f.room.ID) {
		t.Fatalf("after the fix the worktree is made: path=%q item=%+v err=%v", path, item, err)
	}
}

// A reviewer that cannot be given a worktree of its own is refused where the folder could hold one (a leftover worktree at its
// path, an unadmitted machine): silently seating it in the project's main checkout is the bug. Where a worktree could never be
// made anyway (the worktree mode off) the reviewer still shares the checkout, as before.
func TestReviewerWithoutAWorktreeOfItsOwnIsRefusedWhereWorktreesAreSupported(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	f.connectSupervisor(t, true)
	f.room = f.newTaskRoom("review refusal")
	root := f.project.Folder
	if err := os.MkdirAll(filepath.Join(root, ".aimebu", "worktrees"), 0700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "worktree", "add", "-q", "--detach", filepath.Join(root, ".aimebu", "worktrees", f.room.ID+"-rhea"))
	status, body := f.spawnSession(t, "rev-refused", map[string]any{"role_key": "reviewer", "name": "rhea"})
	if status != 409 {
		t.Fatalf("a reviewer whose own worktree cannot be made must be refused: %d %v", status, body)
	}
	if body["error"] != "reviewer_checkout_required" {
		t.Fatalf("the refusal must say why: %v", body)
	}
	var count int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agent WHERE project_id=?`, f.project.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("a refused spawn must not leave an agent behind: %d", count)
	}
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "off"}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("settings: %d", resp.StatusCode)
	}
	// The first room's checkout decision was already made (its worktree was made before the reviewer was refused): sharing is
	// exercised on a fresh room, which the mode off keeps in the project folder.
	shared := f.newTaskRoom("review shared")
	saved := f.room
	f.room = shared
	status, rhea := f.spawnSession(t, "rev-shared", map[string]any{"role_key": "reviewer", "name": "rhea"})
	f.room = saved
	if status != 201 {
		t.Fatalf("with the mode off the reviewer shares the checkout: %d %v", status, rhea)
	}
	path, err := f.db.AgentCheckoutPath(t.Context(), rhea["id"].(string))
	if err != nil || path != root {
		t.Fatalf("the reviewer works in the project folder: %q %v", path, err)
	}
}

// Adding an agent to a room never moves its checkout, so a reviewer whose checkout is the project's main checkout must not be
// added to a task room that works in a worktree: the add is refused with the way out (a fresh reviewer spawned in the room). A
// reviewer in a checkout of its own, and a worker in the main checkout, join as before.
func TestAddingAReviewerInTheMainCheckoutToAWorktreeRoomIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "joinlead")
	reviewer, _ := f.createToolAgentNamed(t, "role_reviewer_default", "revjoin")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "workjoin")
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "review join", CreatedBy: lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	if _, item, err := f.srv.roomCheckoutPath(t.Context(), room, machine, false, ""); err != nil || item == nil {
		t.Fatalf("the room's worktree: %v", err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, f.project.Folder)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	path := "/api/agent/rooms/" + room.ID + "/agents"
	resp := f.toolPost(t, path, leadKey, "join-refused", map[string]string{"agent_id": reviewer.ID})
	defer resp.Body.Close()
	var refused map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&refused)
	if resp.StatusCode != http.StatusConflict || refused["error"] != "reviewer_checkout_required" {
		t.Fatalf("a reviewer in the main checkout must not join a worktree room: %d %v", resp.StatusCode, refused)
	}
	resp = f.toolPost(t, path, leadKey, "join-worker", map[string]string{"agent_id": worker.ID})
	defer resp.Body.Close()
	var workerJoin struct {
		Agent  store.AgentCard `json:"agent"`
		Joined bool            `json:"joined"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&workerJoin); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !workerJoin.Joined {
		t.Fatalf("a worker in the main checkout joins as before: %d %+v", resp.StatusCode, workerJoin)
	}
	// The reviewer in a checkout of its own joins too.
	own := filepath.Join(f.project.Folder, ".aimebu", "worktrees", room.ID+"-own")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, own)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, path, leadKey, "join-reviewer-own", map[string]string{"agent_id": reviewer.ID})
	defer resp.Body.Close()
	var reviewerJoin struct {
		Joined bool `json:"joined"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reviewerJoin); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !reviewerJoin.Joined {
		t.Fatalf("a reviewer with a checkout of its own joins: %d %+v", resp.StatusCode, reviewerJoin)
	}
}

// sameMachinePath resolves both sides through their symlinks on the host, so an alias spelling of the same folder (a symlink
// in the path, a /var against a /private/var) still names it; on another machine, whose links the server cannot walk, only
// the cleaned spellings are compared. Neither side may be relative.
func TestSameMachinePathResolvesBothSidesOnTheHost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("no symlinks")
	}
	host := store.Machine{ID: "m1", IsHost: true}
	peer := store.Machine{ID: "m2"}
	if !sameMachinePath(host, dir, link) {
		t.Fatalf("an alias spelling of the same folder on the host names it: %q vs %q", dir, link)
	}
	if !sameMachinePath(host, dir, dir) {
		t.Fatal("the same spelling on the host names it")
	}
	if sameMachinePath(peer, dir, link) {
		t.Fatalf("another machine's spellings are compared as written: %q vs %q", dir, link)
	}
	if !sameMachinePath(peer, dir, dir) {
		t.Fatal("the same spelling on another machine names it")
	}
	if sameMachinePath(host, dir, "relative") {
		t.Fatal("a relative path names nothing")
	}
}

// The add refusal decides only within the caller's own project: a room or an agent of another project returns "" and the
// ordinary join path answers with its 404, so a cross-project caller cannot learn a reviewer's slug or checkout state from
// the 409.
func TestAddingAnotherProjectsReviewerIsAnsweredByTheOrdinaryJoinPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "xlead")
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "cross join", CreatedBy: lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	if _, item, err := f.srv.roomCheckoutPath(t.Context(), room, machine, false, ""); err != nil || item == nil {
		t.Fatalf("the room's worktree: %v", err)
	}
	other, _ := f.otherProjectAgent(t)
	var otherReviewer store.Agent
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		otherReviewer, err = tx.CreateAgent(store.Agent{Slug: "otherrev", ProjectID: other.ID, RoleID: "role_reviewer_default", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_second", KeyHash: "placeholder3", CreatedBy: "test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if refusal := f.srv.reviewerAddRefusal(t.Context(), lead.ID, room.ID, otherReviewer.ID); refusal != "" {
		t.Fatalf("another project's reviewer is not this refusal's to name: %q", refusal)
	}
	path := "/api/agent/rooms/" + room.ID + "/agents"
	resp := f.toolPost(t, path, leadKey, "join-cross", map[string]string{"agent_id": otherReviewer.ID})
	defer resp.Body.Close()
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode == http.StatusConflict || body["error"] == "reviewer_checkout_required" {
		t.Fatalf("the add refusal must not answer a cross-project reviewer: %d %v", resp.StatusCode, body)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("the ordinary join path answers a cross-project agent: %d %v", resp.StatusCode, body)
	}
}
