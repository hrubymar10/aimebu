package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

func TestOrphanWorktreeAPIListsAndRemovesWithKeepRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	initRepo(t, root)
	orphan := filepath.Join(root, ".aimebu", "worktrees", "leftover")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "junk.bin"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodGet, "/api/disk", nil, true)
	var report struct {
		Orphans []diskOrphan `json:"orphans"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(report.Orphans) != 1 {
		t.Fatalf("disk status=%d orphans=%+v", resp.StatusCode, report.Orphans)
	}
	got := report.Orphans[0]
	if got.ProjectID != f.project.ID || got.MachineID != f.machineID || got.Name != "leftover" || got.Path != orphan || got.State != "orphan" || got.Bytes == 0 {
		t.Fatalf("orphan=%+v", got)
	}
	path := "/api/projects/" + f.project.ID + "/orphan-worktrees"
	// The request names the orphan only: a path field is rejected rather than
	// steering the removal, and a name absent from the scan is 404.
	opCookie, opCSRF := f.member(t, "orphanop", "operator")
	adminCookie, adminCSRF := f.member(t, "orphanadmin", "viewer")
	if _, err := f.exec(`UPDATE user SET admin=1 WHERE login='orphanadmin'`); err != nil {
		t.Fatal(err)
	}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "leftover", "path": "/outside/.aimebu/worktrees/leftover"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("path field accepted by status=%d", resp.StatusCode)
	}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "missing"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown orphan name status=%d", resp.StatusCode)
	}
	body := map[string]any{"machine_id": f.machineID, "name": "leftover"}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, body)
	var kept map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&kept); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || kept["state"] != "preserved" || !strings.Contains(kept["reason"].(string), "not a git worktree") {
		t.Fatalf("keep status=%d body=%+v", resp.StatusCode, kept)
	}
	if _, has := kept["path"]; has {
		t.Fatalf("operator keep answer leaked path: %+v", kept)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("kept orphan removed: %v", err)
	}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "leftover", "force": true, "confirm": "wrong"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong confirmation status=%d", resp.StatusCode)
	}
	if _, err := f.db.RequestRoomWorktree(t.Context(), f.room.ID, "main"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordRoomWorktree(t.Context(), f.room.ID, f.machineID, orphan, "main", "base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "leftover", "force": true, "confirm": "REMOVE leftover"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("newly owned orphan removal status=%d", resp.StatusCode)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room_worktree_instance SET state='removed' WHERE room_id=? AND machine_id=?`, f.room.ID, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.requestAs(t, adminCookie, adminCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "leftover", "force": true, "confirm": "REMOVE leftover"})
	var removed map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&removed); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || removed["state"] != "removed" || removed["path"] != orphan {
		t.Fatalf("admin remove status=%d body=%+v", resp.StatusCode, removed)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("forced orphan survived: %v", err)
	}
}

func TestCloseSweepReclaimsBuildDirsInPreservedWorktreeAndLogsThem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore build output")
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "scratch.txt"), []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(item.Path, "target")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "app.bin"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("preserved worktree was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); err != nil {
		t.Fatalf("uncommitted file was removed: %v", err)
	}
	if _, err := os.Stat(build); !os.IsNotExist(err) {
		t.Fatalf("build output survived in preserved worktree: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "preserved" {
		t.Fatalf("recorded=%+v found=%v err=%v", recorded, found, err)
	}
	entries, err := f.db.CleanupLog(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Category != "worktree_build" || entries[0].Target != build || entries[0].ProjectID != f.project.ID || entries[0].Action != "removed" || entries[0].Bytes != 10 || !strings.Contains(entries[0].Reason, "preserved closed-room") || !strings.Contains(entries[0].Reason, f.room.ID) {
		t.Fatalf("cleanup log=%+v", entries)
	}
}

func TestCleanupReclaimsBuildOutputOfOldOrphanWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore build output")
	orphan := filepath.Join(root, ".aimebu", "worktrees", "old_orphan")
	if err := os.MkdirAll(filepath.Dir(orphan), 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "worktree", "add", "-q", "-b", "orphan_branch", orphan)
	build := filepath.Join(orphan, "target")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "app.bin"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageTree(t, orphan, 26*time.Hour)
	plan := f.cleanup(true)
	var found bool
	for _, item := range plan.Items {
		if item.Target == build {
			found = item.Action == "would_remove" && item.Category == "worktree_build" && item.Bytes == 10 && strings.Contains(item.Reason, "older than 24 h")
		}
	}
	if !found {
		t.Fatalf("dry-run plan did not list %s: %+v", build, plan.Items)
	}
	if _, err := os.Stat(build); err != nil {
		t.Fatalf("dry run removed build output: %v", err)
	}
	if log, err := f.db.CleanupLog(t.Context(), 10); err != nil || len(log) != 0 {
		t.Fatalf("dry run logged cleanup: %+v %v", log, err)
	}
	plan = f.cleanup(false)
	if plan.Bytes < 10 {
		t.Fatalf("actual cleanup bytes=%d items=%+v", plan.Bytes, plan.Items)
	}
	if _, err := os.Stat(build); !os.IsNotExist(err) {
		t.Fatalf("old orphan build output survived cleanup: %v", err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("cleanup removed the orphan worktree itself: %v", err)
	}
	log, err := f.db.CleanupLog(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var logged bool
	for _, entry := range log {
		if entry.Target == build && entry.Category == "worktree_build" && entry.Action == "removed" && entry.Bytes == 10 && strings.Contains(entry.Reason, "older than 24 h") {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("cleanup log=%+v", log)
	}
}

// An old orphan folder that is not itself a Git worktree root (a leftover folder under the worktrees directory, the
// o11y-grafana case) is an expected reclaim skip: the folder and its build output stay, Clean now keeps one clear row
// naming the reason, and the server logs the skip once per run instead of logging a failure on every pass.
func TestCleanupSkipsBuildOutputReclaimWhenAnOrphanIsNotAWorktreeRoot(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore build output")
	orphan := filepath.Join(root, ".aimebu", "worktrees", "o11y-grafana")
	build := filepath.Join(orphan, "target")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "app.bin"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageTree(t, orphan, 26*time.Hour)

	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	for _, dryRun := range []bool{true, false} {
		plan := f.cleanup(dryRun)
		var kept bool
		for _, item := range plan.Items {
			if item.Target == orphan && item.Category == "worktree_build" && item.Action == "kept" &&
				item.Reason == "build-output reclaim skipped: folder is not a Git worktree root" {
				kept = true
			}
		}
		if !kept {
			t.Fatalf("dryRun=%v plan did not keep %s with the skip reason: %+v", dryRun, orphan, plan.Items)
		}
	}
	if _, err := os.Stat(filepath.Join(build, "app.bin")); err != nil {
		t.Fatalf("the folder was changed: %v", err)
	}
	if got := strings.Count(logged.String(), "build-output reclaim in orphan worktree o11y-grafana skipped: folder is not a Git worktree root"); got != 1 {
		t.Fatalf("the skip must be logged once per server run, saw %d:\n%s", got, logged.String())
	}
	if strings.Contains(logged.String(), "failed:") {
		t.Fatalf("the skip was logged as a failure:\n%s", logged.String())
	}
}

func TestOrphanWorktreeRemovalGuardRefusesRoomClaimedAfterScan(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remoteRoot := filepath.Join(t.TempDir(), "remote-project")
	orphan := filepath.Join(remoteRoot, ".aimebu", "worktrees", "raced")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		if remote, err = tx.CreateMachine(store.Machine{Name: "orphan-race", KeyHash: "orphan-race-key", Approved: true}); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote.ID, remoteRoot)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: remote.ID, supportsPathProbe: true, supportsWorktree: true, supportsWorktreeOrphans: true, sendQueue: make(chan protocol.Frame, 16), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[remote.ID] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		select {
		case <-conn.done:
		default:
			close(conn.done)
		}
	})
	done := make(chan error, 1)
	go func() {
		ctx := context.Background()
		scanned := false
		for i := 0; i < 3; i++ {
			request := <-conn.sendQueue
			conn.harnessMu.Lock()
			waiter := conn.pathPending[request.ReqID]
			conn.harnessMu.Unlock()
			switch request.Type {
			case protocol.PathProbe:
				waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: remoteRoot}
			case protocol.WorktreeOp:
				switch request.WorktreeAction {
				case "orphans":
					scanned = true
					payload, _ := json.Marshal(worktree.Result{Orphans: []worktree.Orphan{{Name: "raced", Path: orphan, State: "orphan"}}})
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
				case "remove_orphan":
					if !scanned {
						done <- fmt.Errorf("remove_orphan sent before the orphan scan")
						return
					}
					if _, err := f.db.RequestRoomWorktree(ctx, f.room.ID, "main"); err != nil {
						done <- err
						return
					}
					if err := f.db.RecordRoomWorktree(ctx, f.room.ID, remote.ID, request.WorktreeTarget, "main", "base", "ready", "", 0); err != nil {
						done <- err
						return
					}
					inUse, owned, err := f.srv.Store.WorktreeGuard(ctx, remote.ID, request.WorktreeTarget, "")
					if err != nil {
						done <- err
						return
					}
					if inUse || !owned {
						done <- fmt.Errorf("guard after room claim: inUse=%v owned=%v", inUse, owned)
						return
					}
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Code: "worktree_owned", Message: "a room or agent record owns this worktree"}
				default:
					done <- fmt.Errorf("unexpected worktree action %q", request.WorktreeAction)
					return
				}
			default:
				done <- fmt.Errorf("unexpected frame %q", request.Type)
				return
			}
		}
		done <- nil
	}()
	opCookie, opCSRF := f.member(t, "orphanrace", "operator")
	resp := f.requestAs(t, opCookie, opCSRF, http.MethodDelete, "/api/projects/"+f.project.ID+"/orphan-worktrees", map[string]any{"machine_id": remote.ID, "name": "raced", "force": true, "confirm": "REMOVE raced"})
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || body["error"] != "worktree_owned" {
		t.Fatalf("removal after room claim status=%d body=%+v", resp.StatusCode, body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("owned orphan was removed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(orphan, "keep.txt"))
	if err != nil || string(data) != "keep" {
		t.Fatalf("owned orphan content changed: %q err=%v", data, err)
	}
}

// A worktree a person registered outside <project>/.aimebu/worktrees is not an orphan: the daily cleanup never reaches it, however old
// it is, and Health does not list it.
func TestCleanupLeavesAWorktreeRegisteredOutsideTheFolderAlone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore build output")
	mine := filepath.Join(t.TempDir(), "gate")
	gitTest(t, root, "worktree", "add", "-q", "-b", "gate_branch", mine)
	build := filepath.Join(mine, "target")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "app.bin"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageTree(t, mine, 26*time.Hour)
	for _, orphan := range f.srv.collectOrphans(t.Context(), "") {
		if orphan.Path == mine {
			t.Fatalf("a worktree outside the folder is listed: %+v", orphan)
		}
	}
	for _, dryRun := range []bool{true, false} {
		plan := f.cleanup(dryRun)
		for _, item := range plan.Items {
			if strings.HasPrefix(item.Target, mine) {
				t.Fatalf("dry=%v: cleanup reached the person's worktree: %+v", dryRun, item)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(build, "app.bin")); err != nil {
		t.Fatalf("build output of a person's own worktree was removed: %v", err)
	}
}

// An orphan's name is its path relative to .aimebu/worktrees, so two nested orphans with one base name are listed under distinct names and
// each is removed by its own (the typed confirmation carries the slashes); a name that cannot be such a path is a 400, an unknown one a 404.
func TestOrphanWorktreeNamesAreRelativePathsAndValidated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	initRepo(t, root)
	first := filepath.Join(root, ".aimebu", "worktrees", "a", "tmp", "base")
	second := filepath.Join(root, ".aimebu", "worktrees", "b", "tmp", "base")
	gitTest(t, root, "worktree", "add", "-q", "-b", "first_branch", first, "HEAD")
	gitTest(t, root, "worktree", "add", "-q", "-b", "second_branch", second, "HEAD")
	opCookie, opCSRF := f.member(t, "nameop", "operator")
	path := "/api/projects/" + f.project.ID + "/orphan-worktrees"
	got := map[string]bool{}
	for _, orphan := range f.srv.collectOrphans(t.Context(), "") {
		got[orphan.Name] = true
	}
	if len(got) != 2 || !got["a/tmp/base"] || !got["b/tmp/base"] {
		t.Fatalf("orphan names=%v", got)
	}
	for _, name := range []string{"../x", "/etc", "a//b", "a/../b", "./a", "a/", "a\\b"} {
		resp := f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": name})
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("name %q status=%d", name, resp.StatusCode)
		}
	}
	resp := f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "c/tmp/base"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown name status=%d", resp.StatusCode)
	}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "b/tmp/base"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("remove b/tmp/base status=%d", resp.StatusCode)
	}
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Fatalf("b/tmp/base still there: %v", err)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("a/tmp/base went with it: %v", err)
	}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "a/tmp/base", "force": true, "confirm": "REMOVE base"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a confirmation that names only the base name status=%d", resp.StatusCode)
	}
	resp = f.requestAs(t, opCookie, opCSRF, http.MethodDelete, path, map[string]any{"machine_id": f.machineID, "name": "a/tmp/base", "force": true, "confirm": "REMOVE a/tmp/base"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forced remove with the slashed confirmation status=%d", resp.StatusCode)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("a/tmp/base still there: %v", err)
	}
}

// A build directory holding an embedded repository stays, and the dry run and Clean now both say so with a kept row: the safe
// sibling is still reclaimed.
func TestCleanupKeepsABuildDirWithAnEmbeddedRepositoryAndSaysSo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\nnode_modules/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore build output")
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "scratch.txt"), []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// an embedded repository, the way a vendored dependency sits inside a build directory
	nested := filepath.Join(item.Path, "node_modules", "pkg")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, nested, "init", "-q")
	if err := os.WriteFile(filepath.Join(nested, "lib.go"), []byte("package pkg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(item.Path, "target")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "app.bin"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeForSweep(t, f)
	// Record the keep the sweep would answer, so the daily cleanup loop reclaims this worktree's build output.
	if _, err := f.exec(`UPDATE room_worktree_instance SET state='preserved', reason='1 uncommitted or untracked files' WHERE room_id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	dry := f.cleanup(true)
	var dryKept, dryPlanned []store.CleanupEntry
	for _, entry := range dry.Items {
		if entry.Category != "worktree_build" {
			continue
		}
		if entry.Action == "kept" {
			dryKept = append(dryKept, entry)
		} else {
			dryPlanned = append(dryPlanned, entry)
		}
	}
	if len(dryPlanned) != 1 || dryPlanned[0].Target != build || dryPlanned[0].Action != "would_remove" {
		t.Fatalf("dry run build rows=%+v, want target planned", dry.Items)
	}
	if len(dryKept) != 1 || dryKept[0].Target != "node_modules" ||
		!strings.Contains(dryKept[0].Reason, "safety_skip") || !strings.Contains(dryKept[0].Reason, "embedded repository") {
		t.Fatalf("dry run kept rows=%+v, want the node_modules safety skip", dry.Items)
	}
	if _, err := os.Stat(build); err != nil {
		t.Fatalf("dry run removed the candidate: %v", err)
	}
	real := f.cleanup(false)
	var realKept, realRemoved []store.CleanupEntry
	for _, entry := range real.Items {
		if entry.Category != "worktree_build" {
			continue
		}
		if entry.Action == "kept" {
			realKept = append(realKept, entry)
		} else {
			realRemoved = append(realRemoved, entry)
		}
	}
	if len(realRemoved) != 1 || realRemoved[0].Target != build {
		t.Fatalf("Clean now removed=%+v, want only target", real.Items)
	}
	if len(realKept) != 1 || realKept[0].Target != "node_modules" {
		t.Fatalf("Clean now kept=%+v, want the node_modules safety skip", real.Items)
	}
	if _, err := os.Stat(build); !os.IsNotExist(err) {
		t.Fatalf("the safe sibling survived Clean now: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nested, "lib.go")); err != nil {
		t.Fatalf("the embedded repository was removed: %v", err)
	}
}

// The old-orphan cleanup loop answers the same way: the nested repository keeps its build directory, the safe sibling goes, and
// the kept row names why.
func TestCleanupOldOrphanKeepsABuildDirWithAnEmbeddedRepository(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	initRepo(t, root)
	orphan := filepath.Join(root, ".aimebu", "worktrees", "leftover")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, orphan, "init", "-q")
	gitTest(t, orphan, "config", "user.name", "Test")
	gitTest(t, orphan, "config", "user.email", "test@example.invalid")
	gitTest(t, orphan, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(orphan, ".gitignore"), []byte("target/\nnode_modules/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, orphan, "add", ".gitignore")
	gitTest(t, orphan, "commit", "-qm", "ignore build output")
	nested := filepath.Join(orphan, "node_modules", "pkg")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, nested, "init", "-q")
	if err := os.WriteFile(filepath.Join(nested, "lib.go"), []byte("package pkg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(orphan, "target")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "app.bin"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageTree(t, orphan, 25*time.Hour)
	plan := f.cleanup(false)
	var kept, removed []store.CleanupEntry
	for _, entry := range plan.Items {
		if entry.Category != "worktree_build" {
			continue
		}
		if entry.Action == "kept" {
			kept = append(kept, entry)
		} else {
			removed = append(removed, entry)
		}
	}
	if len(removed) != 1 || removed[0].Target != build {
		t.Fatalf("removed=%+v, want only target", plan.Items)
	}
	if len(kept) != 1 || kept[0].Target != "node_modules" ||
		!strings.Contains(kept[0].Reason, "safety_skip") || !strings.Contains(kept[0].Reason, "embedded repository") {
		t.Fatalf("kept=%+v, want the node_modules safety skip", plan.Items)
	}
	if _, err := os.Stat(filepath.Join(nested, "lib.go")); err != nil {
		t.Fatalf("the embedded repository was removed: %v", err)
	}
	if _, err := os.Stat(build); !os.IsNotExist(err) {
		t.Fatalf("the safe sibling survived: %v", err)
	}
}

// A supervisor without the reclaim safeguard is refused the frames that could delete a nested repository, without sending: the
// reclaim target frame and the closed-room removal frame both stop, and with the capability they go out.
func TestReclaimFramesNeedTheCleanupGuardCapability(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	machine := &machineConn{id: "mch_reclaim_old", supportsWorktree: true, supportsWorktreeOrphans: true, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	ctx := context.Background()
	if _, err := f.srv.machineWorktreeTarget(ctx, store.Machine{ID: machine.id}, "/remote/project",
		"/remote/project/.aimebu/worktrees/room_x/target", "room_x", "reclaim", false, false, []string{"target"}); !errors.Is(err, errWorktreeCleanupGuard) {
		t.Fatalf("reclaim to an old supervisor: %v", err)
	}
	if _, err := f.srv.machineWorktreeOp(ctx, store.Machine{ID: machine.id}, "/remote/project", "room_x", "main", "remove", false, []string{"target"}); !errors.Is(err, errWorktreeCleanupGuard) {
		t.Fatalf("closed-room removal to an old supervisor: %v", err)
	}
	if len(machine.sendQueue) != 0 {
		t.Fatal("a frame reached a supervisor without the safeguard")
	}
	// With the capability the frames go out and the answers decode.
	guarded := &machineConn{id: "mch_reclaim_new", supportsWorktree: true, supportsWorktreeOrphans: true, supportsWorktreeCleanupGuard: true, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[guarded.id] = guarded
	f.srv.machineMu.Unlock()
	go func() {
		request := <-guarded.sendQueue
		payload, _ := json.Marshal(worktree.Result{Path: request.WorktreeTarget, Reclaimed: []worktree.ReclaimedDir{{Path: request.WorktreeTarget, Bytes: 10}}})
		guarded.harnessMu.Lock()
		waiter := guarded.pathPending[request.ReqID]
		guarded.harnessMu.Unlock()
		waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
	}()
	result, err := f.srv.machineWorktreeTarget(ctx, store.Machine{ID: guarded.id}, "/remote/project",
		"/remote/project/.aimebu/worktrees/room_x/target", "room_x", "reclaim", false, false, []string{"target"})
	if err != nil || len(result.Reclaimed) != 1 {
		t.Fatalf("reclaim to an updated supervisor=%+v %v", result, err)
	}
	go func() {
		request := <-guarded.sendQueue
		guarded.harnessMu.Lock()
		waiter := guarded.pathPending[request.ReqID]
		guarded.harnessMu.Unlock()
		waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: []byte(`{}`)}
	}()
	if _, err := f.srv.machineWorktreeOp(ctx, store.Machine{ID: guarded.id}, "/remote/project", "room_x", "main", "remove", false, []string{"target"}); err != nil {
		t.Fatalf("closed-room removal to an updated supervisor: %v", err)
	}
}

// A reclaim that stopped partway answers its code and the partial result in one frame: the entries carry what was removed and a
// kept row for the issue, and the caller's error stands.
func TestReclaimResultTravelsBesideAnError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: "mch_reclaim_partial", supportsWorktree: true, supportsWorktreeOrphans: true, supportsWorktreeCleanupGuard: true, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	target := "/remote/project/.aimebu/worktrees/room_x"
	go func() {
		for request := range machine.sendQueue {
			payload, _ := json.Marshal(worktree.Result{Path: target,
				Reclaimed:     []worktree.ReclaimedDir{{Path: filepath.Join(target, "node_modules"), Bytes: 5}},
				CleanupIssues: []worktree.CleanupIssue{{Code: "io_error", Message: "could not remove target: boom", Path: "target"}}})
			machine.harnessMu.Lock()
			waiter := machine.pathPending[request.ReqID]
			machine.harnessMu.Unlock()
			waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID,
				Code: "worktree_failed", Message: "could not remove target: boom", Details: payload}
		}
	}()
	result, err := f.srv.machineWorktreeTarget(context.Background(), store.Machine{ID: machine.id}, "/remote/project", target, "", "reclaim", false, false, []string{"target"})
	var wtErr *worktree.Error
	if !errors.As(err, &wtErr) || wtErr.Code != "worktree_failed" {
		t.Fatalf("err=%v, want the supervisor's own code", err)
	}
	if len(result.Reclaimed) != 1 || len(result.CleanupIssues) != 1 {
		t.Fatalf("partial result=%+v", result)
	}
	entries, err := f.srv.reclaimBuildDirs(context.Background(), store.Machine{ID: machine.id}, "/remote/project", target, "", f.project.ID, "closed-room worktree room_x", false)
	if err == nil {
		t.Fatal("the reclaim error was swallowed")
	}
	if len(entries) != 2 {
		t.Fatalf("entries=%+v, want one removed and one kept", entries)
	}
	var kept store.CleanupEntry
	for _, entry := range entries {
		if entry.Action == "kept" {
			kept = entry
		}
	}
	if kept.Target != "target" || !strings.Contains(kept.Reason, "io_error") || !strings.Contains(kept.Reason, "boom") {
		t.Fatalf("kept row=%+v", kept)
	}
}
