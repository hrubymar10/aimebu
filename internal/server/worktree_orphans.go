package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

const orphanReclaimAfter = 24 * time.Hour

type diskOrphan struct {
	ProjectID    string `json:"project_id"`
	MachineID    string `json:"machine_id"`
	Name         string `json:"name"`
	Path         string `json:"path"`
	Bytes        int64  `json:"bytes"`
	LastModified string `json:"last_modified"`
	GitStatus    string `json:"git_status"`
	State        string `json:"state"`
	Branch       string `json:"branch,omitempty"`
	DirtyFiles   int    `json:"dirty_files,omitempty"`
	Error        string `json:"error,omitempty"`
	Root         string `json:"-"`
}

func (s *Server) machineOrphanCandidates(ctx context.Context, machine store.Machine, root string) ([]worktree.Orphan, error) {
	result, err := s.machineWorktreeTarget(ctx, machine, root, "", "", "orphans", false, false, nil)
	if err != nil {
		return nil, err
	}
	return result.Orphans, nil
}

func (s *Server) machineOrphans(ctx context.Context, machine store.Machine, root, projectID string) ([]worktree.Orphan, error) {
	orphans, err := s.machineOrphanCandidates(ctx, machine, root)
	if err != nil {
		return nil, err
	}
	owned, err := s.Store.OwnedWorktreePaths(ctx, machine.ID, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]worktree.Orphan, 0, len(orphans))
	for _, orphan := range orphans {
		// A host machine's orphan candidates come from worktree.ListOrphans, whose repo call canonicalizes the
		// project root through filepath.EvalSymlinks, so every host orphan path is already canonical and matches
		// the form the host's owned records are normalized to. A remote machine's orphan names a folder on that
		// machine, and resolving it against this machine's disk would rewrite it to whatever happens to sit at the
		// same spelling here, so the remote's reported spelling and the remote records' stored spellings are
		// compared as they are. A dangling orphan path keeps its spelling, as there is nothing on disk for it to
		// resolve to.
		path := filepath.Clean(orphan.Path)
		if owned[path] {
			continue
		}
		out = append(out, orphan)
	}
	return out, nil
}

// collectOrphans lists the unowned worktree folders of a project's machines (every project when projectID is empty), for
// Health, the daily cleanup and the doctor's closed-rooms route.
func (s *Server) collectOrphans(ctx context.Context, projectID string) []diskOrphan {
	names, err := s.Store.ProjectNames(ctx)
	if err != nil {
		return nil
	}
	machines, err := s.Store.Machines(ctx)
	if err != nil {
		return nil
	}
	var projectIDs []string
	if projectID != "" {
		projectIDs = []string{projectID}
	} else {
		for id := range names {
			projectIDs = append(projectIDs, id)
		}
	}
	sort.Strings(projectIDs)
	var out []diskOrphan
	for _, projectID := range projectIDs {
		for _, machine := range machines {
			if ctx.Err() != nil {
				return out
			}
			if machine.RevokedAt.Valid || !machine.Approved || machine.Disabled {
				continue
			}
			root, err := s.selectedMachinePath(ctx, projectID, machine)
			if err != nil {
				continue
			}
			orphans, err := s.machineOrphans(ctx, machine, root, projectID)
			if err != nil {
				continue
			}
			for _, orphan := range orphans {
				out = append(out, diskOrphan{ProjectID: projectID, MachineID: machine.ID, Name: orphan.Name, Path: orphan.Path,
					Bytes: orphan.Bytes, LastModified: orphan.LastModified, GitStatus: orphan.GitStatus, State: orphan.State,
					Branch: orphan.Branch, DirtyFiles: orphan.DirtyFiles, Error: orphan.Error, Root: root})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].MachineID < out[j].MachineID
	})
	return out
}

// validOrphanName accepts the name an orphan carries: a slash-separated path relative to the worktrees folder, clean, with no empty or
// dot segment, no .. and no absolute form. The server still resolves the path from its own scan; this only refuses a name that cannot
// be one.
func validOrphanName(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || path.Clean(name) != name {
		return false
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

type orphanRemoveRequest struct {
	MachineID string `json:"machine_id"`
	Name      string `json:"name"`
	Force     bool   `json:"force"`
	Confirm   string `json:"confirm"`
}

// DELETE /api/projects/{project}/orphan-worktrees: remove one unowned worktree folder by the same keep rules as an agent's
// worktree. A force removal needs the typed confirmation, and the supervisor re-checks ownership and active work under its
// worktree lock before changing anything.
func (s *Server) orphanWorktreeRemove(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("project")
	admin, err := s.Store.IsGlobalAdmin(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	if !admin && !s.projectOperator(w, r, projectID) {
		return
	}
	var req orphanRemoveRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.Name == "" {
		apiError(w, 400, "invalid_request", "name is required")
		return
	}
	if !validOrphanName(req.Name) {
		apiError(w, 400, "invalid_request", "name must be a path relative to .aimebu/worktrees without .., an absolute path or empty segments")
		return
	}
	machines, err := s.Store.Machines(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	type match struct {
		machine store.Machine
		root    string
		orphan  diskOrphan
	}
	var matches []match
	for _, machine := range machines {
		if req.MachineID != "" && machine.ID != req.MachineID {
			continue
		}
		if machine.RevokedAt.Valid || !machine.Approved || machine.Disabled {
			continue
		}
		root, err := s.selectedMachinePath(r.Context(), projectID, machine)
		if err != nil {
			continue
		}
		orphans, err := s.machineOrphanCandidates(r.Context(), machine, root)
		if err != nil {
			continue
		}
		for _, orphan := range orphans {
			if orphan.Name != req.Name {
				continue
			}
			matches = append(matches, match{machine: machine, root: root, orphan: diskOrphan{ProjectID: projectID, MachineID: machine.ID,
				Name: orphan.Name, Path: orphan.Path, Bytes: orphan.Bytes}})
			break
		}
	}
	if len(matches) == 0 {
		apiError(w, 404, "not_found", "orphan worktree not found")
		return
	}
	if len(matches) > 1 && req.MachineID == "" {
		apiError(w, 409, "ambiguous_orphan", "more than one machine has an orphan worktree with that name; send machine_id")
		return
	}
	chosen := matches[0]
	if req.Force && req.Confirm != "REMOVE "+chosen.orphan.Name {
		apiError(w, 400, "confirmation_required", "confirm with REMOVE followed by the worktree's name, "+chosen.orphan.Name)
		return
	}
	result, err := s.machineWorktreeTarget(r.Context(), chosen.machine, chosen.root, chosen.orphan.Path, "", "remove_orphan", req.Force, false, nil)
	if err != nil {
		worktreeError(w, err)
		return
	}
	s.diskMu.Lock()
	s.diskCache = nil
	s.diskMu.Unlock()
	answer := map[string]any{"name": chosen.orphan.Name, "state": result.State, "reason": result.Reason, "bytes": chosen.orphan.Bytes}
	if admin {
		answer["path"] = chosen.orphan.Path
	}
	writeJSON(w, 200, answer)
}

func (s *Server) reclaimBuildDirs(ctx context.Context, machine store.Machine, root, target, roomID, projectID, reason string, dryRun bool) ([]store.CleanupEntry, error) {
	reclaimable, err := s.Store.ProjectReclaimableBuildDirs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	result, err := s.machineWorktreeTarget(ctx, machine, root, target, roomID, "reclaim", false, dryRun, reclaimable)
	// A reclaim that stopped partway still answers what it removed and what it kept (the result travels beside the error), so
	// the cleanup log records both and the caller logs the failure instead of skipping it silently.
	if err != nil && len(result.Reclaimed) == 0 && len(result.CleanupIssues) == 0 {
		return nil, err
	}
	entries := make([]store.CleanupEntry, 0, len(result.Reclaimed)+len(result.CleanupIssues))
	for _, dir := range result.Reclaimed {
		entries = append(entries, store.CleanupEntry{Category: "worktree_build", Target: dir.Path, ProjectID: projectID, Bytes: dir.Bytes,
			Action: "removed", Reason: reason})
	}
	for _, issue := range result.CleanupIssues {
		entries = append(entries, keptCleanupEntry(projectID, target, reason, issue))
	}
	return entries, err
}

// keptCleanupEntry is the cleanup row for one issue of a reclaim: a kept, never removed, entry that names the candidate and why
// it stayed, the same in the dry run as in Clean now.
func keptCleanupEntry(projectID, fallbackTarget, reason string, issue worktree.CleanupIssue) store.CleanupEntry {
	target := issue.Path
	if target == "" {
		target = fallbackTarget
	}
	return store.CleanupEntry{Category: "worktree_build", Target: target, ProjectID: projectID, Action: "kept",
		Reason: reason + ": " + issue.Code + ": " + issue.Message}
}

func (s *Server) reclaimOldOrphanBuildOutputs(ctx context.Context, now time.Time, dryRun bool) []store.CleanupEntry {
	now = now.UTC()
	var entries []store.CleanupEntry
	for _, orphan := range s.collectOrphans(ctx, "") {
		modified, err := time.Parse(time.RFC3339, orphan.LastModified)
		if err != nil || now.Sub(modified) <= orphanReclaimAfter {
			continue
		}
		machine, err := s.Store.MachineByID(ctx, orphan.MachineID)
		if err != nil || machine.RevokedAt.Valid {
			continue
		}
		found, err := s.reclaimBuildDirs(ctx, machine, orphan.Root, orphan.Path, "", orphan.ProjectID,
			"build output in unused orphan worktree "+orphan.Name+" older than 24 h", dryRun)
		if err != nil {
			entries = append(entries, s.reclaimFailureEntries(orphan.ProjectID, orphan.MachineID, orphan.Path, "orphan worktree "+orphan.Name, found, err)...)
			continue
		}
		entries = append(entries, found...)
	}
	return entries
}

func (s *Server) reclaimPreservedClosedRoomBuildOutputs(ctx context.Context, dryRun bool) []store.CleanupEntry {
	items, err := s.Store.PreservedRoomWorktrees(ctx)
	if err != nil {
		return nil
	}
	var entries []store.CleanupEntry
	for _, item := range items {
		if item.InUse {
			continue
		}
		machine, err := s.Store.MachineByID(ctx, item.MachineID)
		if err != nil || machine.RevokedAt.Valid {
			continue
		}
		root, err := s.selectedMachinePath(ctx, item.ProjectID, machine)
		if err != nil {
			continue
		}
		found, err := s.reclaimBuildDirs(ctx, machine, root, item.Path, item.RoomID, item.ProjectID,
			"build output in preserved closed-room worktree "+item.RoomTitle+" ("+item.RoomID+")", dryRun)
		if err != nil {
			entries = append(entries, s.reclaimFailureEntries(item.ProjectID, item.MachineID, item.Path, "closed-room worktree "+item.RoomID, found, err)...)
			continue
		}
		entries = append(entries, found...)
	}
	return entries
}

// reclaimFailureEntries turns a failed reclaim into kept cleanup rows, so a cleanup error is visible in the dry run and in
// Clean now instead of skipped silently: what the run did reclaim is already in found; a guard refusal (another owner or an
// active checkout, asked again on the next sweep) stays silent. A target that is not a Git worktree root (a leftover folder
// under the worktrees directory, or one whose worktree was removed) is an expected skip: logged once per (target, reason)
// per server run, never failed, and kept as a row so Clean now names why it stayed. Everything else is logged here and kept
// as a row.
func (s *Server) reclaimFailureEntries(projectID, machineID, target, label string, found []store.CleanupEntry, err error) []store.CleanupEntry {
	var wtErr *worktree.Error
	if errors.As(err, &wtErr) {
		switch wtErr.Code {
		case "worktree_owned", "worktree_in_use":
			return nil
		case "not_worktree_root", "not_git_root":
			// not_git_root is the same skip from a supervisor that predates not_worktree_root.
			s.worktreeSweep().logKeepOnce("reclaim\x00"+projectID+"\x00"+machineID+"\x00"+target,
				"cleanup: build-output reclaim in %s skipped: folder is not a Git worktree root", label)
			if len(found) > 0 {
				return nil
			}
			return []store.CleanupEntry{{Category: "worktree_build", Target: target, ProjectID: projectID, Action: "kept",
				Reason: "build-output reclaim skipped: folder is not a Git worktree root"}}
		}
	}
	log.Printf("cleanup: build-output reclaim in %s failed: %v", label, err)
	if len(found) > 0 {
		return nil // the partial answer already carries its kept rows and their issues
	}
	return []store.CleanupEntry{{Category: "worktree_build", Target: target, ProjectID: projectID, Action: "kept",
		Reason: "build-output reclaim failed: " + err.Error()}}
}

func (s *Server) logReclaimedBuildDirs(ctx context.Context, projectID, reason, actor string, reclaimed []worktree.ReclaimedDir) {
	if len(reclaimed) == 0 {
		return
	}
	entries := make([]store.CleanupEntry, 0, len(reclaimed))
	for _, dir := range reclaimed {
		entries = append(entries, store.CleanupEntry{Category: "worktree_build", Target: dir.Path, ProjectID: projectID, Bytes: dir.Bytes, Action: "removed", Reason: reason, Actor: actor})
	}
	if err := s.Store.AppendCleanupLog(ctx, entries); err != nil {
		return
	}
	s.diskMu.Lock()
	s.diskCache = nil
	s.diskMu.Unlock()
}
