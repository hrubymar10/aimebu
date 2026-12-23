package server

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// rewriteAgentGitdirRecord replaces the stopped agent's worktree admin entry's recorded gitdir, the file the removal's
// preflight reads, with a path outside the project.
func rewriteAgentGitdirRecord(t *testing.T, root, ownPath, recorded string) {
	t.Helper()
	adminRoot := filepath.Join(root, ".git", "worktrees")
	entries, err := os.ReadDir(adminRoot)
	if err != nil {
		t.Fatal(err)
	}
	admin := ""
	for _, item := range entries {
		data, err := os.ReadFile(filepath.Join(adminRoot, item.Name(), "gitdir"))
		if err != nil {
			continue
		}
		if filepath.Clean(strings.TrimSpace(string(data))) == filepath.Clean(filepath.Join(ownPath, ".git")) {
			admin = filepath.Join(adminRoot, item.Name())
			break
		}
	}
	if admin == "" {
		t.Fatalf("no admin entry records %s", ownPath)
	}
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(recorded+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// rewriteAgentGitPointer replaces the worktree's .git pointer with an admin path outside the project's Git worktrees folder.
func rewriteAgentGitPointer(t *testing.T, ownPath, pointer string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ownPath, ".git"), []byte("gitdir: "+pointer+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// The sweep's refusal log is kept to one line per (worktree, reason) per server run: a refused row is recorded as preserved and
// the hourly re-check asks it again for ever, and the same line once an hour would drown the host log. A refusal whose reason
// changes is logged again, so a changed cause stays visible.
func TestAgentSweepLogsARefusalOncePerWorktreeAndReason(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Refusal log", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, ownPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_refusal_log", "refusal", "stopped", "stopped")

	outsideFirst := filepath.Join(t.TempDir(), "elsewhere-first", ".git")
	rewriteAgentGitdirRecord(t, root, ownPath, outsideFirst)

	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	// The ready sweep refuses once and logs the reason once; the row leaves the ready rotation as preserved.
	f.srv.sweepStoppedAgentWorktrees(t.Context())
	if got := strings.Count(logged.String(), "agent worktree sweep"); got != 1 {
		t.Fatalf("the first refusal must be logged once, saw %d:\n%s", got, logged.String())
	}
	if _, err := os.Stat(filepath.Join(ownPath, "tracked.txt")); err != nil {
		t.Fatalf("the refused worktree was changed: %v", err)
	}

	// The hourly re-check asks the same refusal again: the row is still preserved, and the same reason stays silent.
	f.srv.recheckPreservedAgentWorktrees(t.Context())
	if got := strings.Count(logged.String(), "agent worktree sweep"); got != 1 {
		t.Fatalf("the same refusal must not be logged again, saw %d:\n%s", got, logged.String())
	}

	// A changed reason is logged again, so a refusal whose cause moves stays visible in the host log. The tampered .git pointer is
	// refused by the removal's common-dir ownership check before the preflight's own pointer check runs (the removal refuses a
	// worktree of another repository outright), which is exactly the reason change the log-once rule must re-log.
	outsideSecond := filepath.Join(t.TempDir(), "elsewhere-second", ".git", "worktrees", "second")
	rewriteAgentGitPointer(t, ownPath, outsideSecond)
	f.srv.recheckPreservedAgentWorktrees(t.Context())
	if got := strings.Count(logged.String(), "agent worktree sweep"); got != 2 {
		t.Fatalf("a changed refusal reason must be logged again, saw %d:\n%s", got, logged.String())
	}
	if strings.Count(logged.String(), "records a gitdir outside") != 1 || strings.Count(logged.String(), "belongs to another repository") != 1 {
		t.Fatalf("the two reasons must each appear once:\n%s", logged.String())
	}
	if _, err := os.Stat(filepath.Join(ownPath, "tracked.txt")); err != nil {
		t.Fatalf("the refused worktree was changed: %v", err)
	}
}
