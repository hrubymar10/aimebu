package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
)

// pathContains says whether child is parent or lies inside it, both sides resolved through their symlinks first (best
// effort: a path that does not exist on this machine keeps its spelling, as a remote machine's path does): a checkout or
// target spelled through a link is the same folder as its resolved spelling, and only the folder decides.
func pathContains(parent, child string) bool {
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		parent = filepath.Clean(resolved)
	}
	if resolved, err := filepath.EvalSymlinks(child); err == nil {
		child = filepath.Clean(resolved)
	}
	parent, child = filepath.Clean(parent), filepath.Clean(child)
	return parent == child || strings.HasPrefix(child, parent+string(filepath.Separator))
}

func resolveCommandCwd(checkout, cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		cwd = "."
	}
	if filepath.IsAbs(cwd) {
		return filepath.Clean(cwd)
	}
	return filepath.Clean(filepath.Join(checkout, cwd))
}

// OwnedWorktreePaths lists every checkout path a room or agent record owns on the machine in the project, so orphan
// discovery can leave those folders alone.
func (s *Store) OwnedWorktreePaths(ctx context.Context, machineID, projectID string) (map[string]bool, error) {
	owned := map[string]bool{}
	// Only the host machine's paths can be resolved here: a remote machine's path names a folder on that machine, and
	// resolving it against this machine's disk would rewrite it to whatever happens to sit at the same spelling here.
	var host bool
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(is_host,0) FROM machine WHERE id=?`, machineID).Scan(&host); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	for _, query := range []string{
		`SELECT i.canonical_path FROM room_worktree_instance i JOIN room r ON r.id=i.room_id
			WHERE i.machine_id=? AND r.project_id=? AND i.canonical_path!='' AND i.state!='removed'`,
		`SELECT w.canonical_path FROM agent_worktree w JOIN room r ON r.id=w.room_id
			WHERE w.machine_id=? AND r.project_id=? AND w.canonical_path!='' AND w.state!='removed'`,
		`SELECT c.canonical_path FROM agent a JOIN checkout c ON c.id=a.checkout_id
			WHERE a.machine_id=? AND c.project_id=? AND a.revoked_at IS NULL AND c.canonical_path!=''`,
	} {
		rows, err := s.db.QueryContext(ctx, query, machineID, projectID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path string
			if err := rows.Scan(&path); err != nil {
				rows.Close()
				return nil, err
			}
			// A host record spelled through a link owns the folder the link resolves to, which is the form an orphan
			// discovery walks; a remote record keeps the spelling its machine reported, and a path that is gone keeps
			// its spelling on either machine, as there is nothing on disk to match.
			path = filepath.Clean(path)
			if host {
				if resolved, err := filepath.EvalSymlinks(path); err == nil {
					path = filepath.Clean(resolved)
				}
			}
			owned[path] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return owned, nil
}

// WorktreeGuard re-checks at operation time whether an active process works in target (a live agent checkout or a queued
// or running command whose cwd is inside target), and whether a room or agent record owns it. allowedRoomID names the
// closed room whose preserved worktree is being reclaimed; its own stopped records do not count as a conflicting owner.
func (s *Store) WorktreeGuard(ctx context.Context, machineID, target, allowedRoomID string) (inUse, owned bool, err error) {
	target = filepath.Clean(target)
	rows, err := s.db.QueryContext(ctx, `SELECT i.room_id,i.canonical_path FROM room_worktree_instance i
		WHERE i.machine_id=? AND i.canonical_path!='' AND i.state!='removed'`, machineID)
	if err != nil {
		return false, false, err
	}
	for rows.Next() {
		var roomID, path string
		if err := rows.Scan(&roomID, &path); err != nil {
			rows.Close()
			return false, false, err
		}
		path = filepath.Clean(path)
		if allowedRoomID != "" && roomID == allowedRoomID && pathContains(target, path) {
			continue
		}
		if pathContains(target, path) {
			owned = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, false, err
	}
	rows.Close()

	rows, err = s.db.QueryContext(ctx, `SELECT w.room_id,w.canonical_path FROM agent_worktree w
		WHERE w.machine_id=? AND w.canonical_path!='' AND w.state!='removed'`, machineID)
	if err != nil {
		return false, false, err
	}
	for rows.Next() {
		var roomID, path string
		if err := rows.Scan(&roomID, &path); err != nil {
			rows.Close()
			return false, false, err
		}
		path = filepath.Clean(path)
		if allowedRoomID != "" && roomID == allowedRoomID && pathContains(target, path) {
			continue
		}
		if pathContains(target, path) {
			owned = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, false, err
	}
	rows.Close()

	rows, err = s.db.QueryContext(ctx, `SELECT COALESCE(a.home_room_id,''),c.canonical_path,
		(a.desired!='stopped' OR a.observed!='stopped')
		FROM agent a JOIN checkout c ON c.id=a.checkout_id
		WHERE a.machine_id=? AND a.revoked_at IS NULL AND c.canonical_path!=''`, machineID)
	if err != nil {
		return false, false, err
	}
	for rows.Next() {
		var roomID, path string
		var active bool
		if err := rows.Scan(&roomID, &path, &active); err != nil {
			rows.Close()
			return false, false, err
		}
		path = filepath.Clean(path)
		if active && pathContains(target, path) {
			inUse = true
		}
		if allowedRoomID != "" && roomID == allowedRoomID && pathContains(target, path) {
			continue
		}
		if pathContains(target, path) {
			owned = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, false, err
	}
	rows.Close()

	rows, err = s.db.QueryContext(ctx, `SELECT c.canonical_path,j.cwd FROM command_job j
		JOIN agent a ON a.id=j.agent_id JOIN checkout c ON c.id=a.checkout_id
		WHERE j.machine_id=? AND j.state IN ('queued','running') AND c.canonical_path!=''`, machineID)
	if err != nil {
		return false, false, err
	}
	for rows.Next() {
		var checkout, cwd string
		if err := rows.Scan(&checkout, &cwd); err != nil {
			rows.Close()
			return false, false, err
		}
		if pathContains(target, resolveCommandCwd(checkout, cwd)) {
			inUse = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, false, err
	}
	rows.Close()
	return inUse, owned, nil
}
