package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type RoomWorktree struct {
	RoomID         string `json:"room_id"`
	BaseRef        string `json:"base_ref"`
	BaseCommit     string `json:"base_commit"`
	Branch         string `json:"branch"`
	RelativePath   string `json:"relative_path"`
	State          string `json:"state"`
	Reason         string `json:"reason,omitempty"`
	DirtyBaseCount int    `json:"dirty_base_count,omitempty"`
	Path           string `json:"path,omitempty"`
	MachineID      string `json:"machine_id,omitempty"`
}

func (s *Store) AgentHomeRoomID(ctx context.Context, agentID string) (string, error) {
	var roomID string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(home_room_id,'') FROM agent WHERE id=?`, agentID).Scan(&roomID)
	return roomID, err
}

// RoomWorktreeInUse says whether a live agent or a queued or running command works in the checkout, which blocks removing it.
func (s *Store) RoomWorktreeInUse(ctx context.Context, machineID, path string) (bool, error) {
	return s.CheckoutInUse(ctx, machineID, path)
}

// CheckoutInUse says whether a live agent works in the checkout, or a queued or running run_command job's cwd is inside it.
func (s *Store) CheckoutInUse(ctx context.Context, machineID, path string) (bool, error) {
	inUse, _, err := s.WorktreeGuard(ctx, machineID, path, "")
	return inUse, err
}

// ClosedRoomWorktrees lists the worktrees of closed task rooms that still stand ready on some machine, ordered by room id and machine id
// from strictly after the cursor pair (the cursor pair itself excluded, "", "" starting at the first), wrapping back to the start once the
// tail is spent. The cursor keeps the close sweep fair: rows that stay `ready` on purpose (an agent whose stop is still being observed, a
// machine away or revoked, a supervisor without supports_worktree, a removal error) would otherwise be offered again on every pass and,
// once the limit is full of such rooms, starve every later closed room for ever. Every row's keep-or-remove decision is still the
// removal's own (internal/worktree). limit bounds one pass. The cursor is a (room, machine) pair, not a room id: a room with ready
// instances on several machines is one room id, so a room-id cursor offers one of its machines and leaves the others waiting behind the
// rest of the rotation (a wrap ordered by room id alone re-offers the same first row of that room every time).
func (s *Store) ClosedRoomWorktrees(ctx context.Context, afterRoomID, afterMachineID string, limit int) ([]RoomWorktreeInstance, error) {
	const columns = `SELECT i.room_id,r.title,r.lifecycle,r.project_id,p.name,i.machine_id,i.canonical_path,w.base_ref,i.base_commit,i.dirty_base_count,
		EXISTS(SELECT 1 FROM agent a JOIN checkout c ON c.id=a.checkout_id WHERE a.machine_id=i.machine_id AND c.canonical_path=i.canonical_path
			AND a.revoked_at IS NULL AND (a.desired!='stopped' OR a.observed!='stopped')),'','',''
		FROM room_worktree_instance i JOIN room r ON r.id=i.room_id JOIN project p ON p.id=r.project_id
		JOIN room_worktree w ON w.room_id=i.room_id WHERE `
	items, err := queryClosedRoomWorktrees(ctx, s, columns+`r.kind='task' AND r.lifecycle='closed' AND i.state='ready' AND i.canonical_path!=''
		AND (i.room_id>? OR (i.room_id=? AND i.machine_id>?)) ORDER BY i.room_id, i.machine_id LIMIT ?`, limit, afterRoomID, afterRoomID, afterMachineID)
	if err != nil {
		return nil, err
	}
	if len(items) >= limit {
		return items, nil
	}
	// The tail after the cursor is spent: wrap around to the start, taking the pairs the cursor sits past (the cursor pair itself excluded,
	// since the previous pass offered or skipped it, and its room's machines behind the cursor machine belong to the first page's strictly
	// after). Without this second half the rotation would end once the cursor has passed the last candidate and a pair that became
	// removable later — closed after a younger room, machine back online, agent stopped — would never be offered again; room ids sort by
	// creation, closing order does not.
	wrapped, err := queryClosedRoomWorktrees(ctx, s, columns+`r.kind='task' AND r.lifecycle='closed' AND i.state='ready' AND i.canonical_path!=''
		AND (i.room_id<? OR (i.room_id=? AND i.machine_id<?)) ORDER BY i.room_id, i.machine_id LIMIT ?`, limit-len(items), afterRoomID, afterRoomID, afterMachineID)
	if err != nil {
		return items, err
	}
	// A pair already offered this pass is not offered twice: the first page's strictly-after cannot meet the wrap's strictly-before the
	// cursor pair, and the guard keeps the pass's promise whatever the ids do.
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.RoomID+"\x00"+item.MachineID] = true
	}
	for _, item := range wrapped {
		if !seen[item.RoomID+"\x00"+item.MachineID] {
			items = append(items, item)
		}
	}
	return items, nil
}

// queryClosedRoomWorktrees runs one page of the ClosedRoomWorktrees query: the shared column list, the per-pass limit, and the cursor
// bounds (two for the first page, three for the wrap, which names the cursor room twice). After the page is read, each row's InUse is
// widened to the guard's own answer: a queued or running command whose working directory sits inside the worktree holds it the same
// way an active agent at the path does, so the sweep and the re-check leave such a worktree for a later pass. It is a pre-filter only:
// the removal's last-look guard stays the authority.
func queryClosedRoomWorktrees(ctx context.Context, s *Store, query string, limit int, bounds ...string) ([]RoomWorktreeInstance, error) {
	if limit <= 0 {
		return nil, nil
	}
	args := make([]any, 0, len(bounds)+1)
	for _, bound := range bounds {
		args = append(args, bound)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []RoomWorktreeInstance
	for rows.Next() {
		var item RoomWorktreeInstance
		if err := rows.Scan(&item.RoomID, &item.RoomTitle, &item.Lifecycle, &item.ProjectID, &item.ProjectName, &item.MachineID, &item.Path, &item.BaseRef, &item.BaseCommit, &item.DirtyBase, &item.InUse, &item.AgentSlug, &item.Name, &item.AgentID); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range out {
		inUse, err := s.CheckoutInUse(ctx, out[i].MachineID, out[i].Path)
		if err != nil {
			return nil, err
		}
		out[i].InUse = out[i].InUse || inUse
	}
	return out, nil
}

// PreservedRoomWorktrees lists the worktree instances of closed task rooms that stand recorded as preserved with their real path
// (the close sweep's keep for a person, refusals included), so a later re-check can offer each of them to the removal again: a
// worktree the removal once refused because it could not prove it safe may be safe now (the stray branch switched back, the
// stray branch deleted), and only a fresh answer of the removal's own decides. The ordinary preserved rows — uncommitted work,
// unmerged commits — are re-answered preserved the same way, with no new notice: a record whose state was preserved before
// posts none.
func (s *Store) PreservedRoomWorktrees(ctx context.Context) ([]RoomWorktreeInstance, error) {
	return s.PreservedRoomWorktreesAfter(ctx, "", "", 1_000_000)
}

// PreservedRoomWorktreesAfter lists at most limit preserved worktrees of closed task rooms ordered by room and machine id,
// strictly after the (room, machine) cursor. The hourly re-check pages through them with a cursor so one run's git work is
// bounded, however many preserved rows a server has; the cursor is a pair like ClosedRoomWorktrees so a room preserved on
// several machines does not starve the others.
func (s *Store) PreservedRoomWorktreesAfter(ctx context.Context, afterRoomID, afterMachineID string, limit int) ([]RoomWorktreeInstance, error) {
	if limit <= 0 {
		return nil, nil
	}
	const columns = `SELECT i.room_id,r.title,r.lifecycle,r.project_id,p.name,i.machine_id,i.canonical_path,w.base_ref,i.base_commit,i.dirty_base_count,
		EXISTS(SELECT 1 FROM agent a JOIN checkout c ON c.id=a.checkout_id WHERE a.machine_id=i.machine_id AND c.canonical_path=i.canonical_path
			AND a.revoked_at IS NULL AND (a.desired!='stopped' OR a.observed!='stopped')),'','',''
		FROM room_worktree_instance i JOIN room r ON r.id=i.room_id JOIN project p ON p.id=r.project_id
		JOIN room_worktree w ON w.room_id=i.room_id`
	query := columns + ` WHERE r.kind='task' AND r.lifecycle='closed' AND i.state='preserved' AND i.canonical_path!=''
		AND (i.room_id>? OR (i.room_id=? AND i.machine_id>?)) ORDER BY i.room_id, i.machine_id LIMIT ?`
	return queryClosedRoomWorktrees(ctx, s, query, limit, afterRoomID, afterRoomID, afterMachineID)
}

// CancelRoomWorktree clears a pending or failed opt-in while the room is open.
func (s *Store) CancelRoomWorktree(ctx context.Context, roomID string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID, lifecycle string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,lifecycle FROM room WHERE id=?`, roomID).Scan(&projectID, &lifecycle); err != nil {
			return err
		}
		if lifecycle != "open" {
			return ErrInvalidTransition
		}
		var count int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_worktree_instance WHERE room_id=? AND canonical_path!=''`, roomID).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return ErrConflict
		}
		if _, err := tx.Exec(`DELETE FROM room_worktree_instance WHERE room_id=?`, roomID); err != nil {
			return err
		}
		result, err := tx.Exec(`DELETE FROM room_worktree WHERE room_id=?`, roomID)
		if err != nil {
			return err
		}
		// A spawn that tries a worktree on its own (the project's "auto" mode) and cannot make one (a folder that is not a git repository, a machine not
		// admitted) clears whatever it started before it falls back to the project folder, and often started nothing: the check that fails comes before
		// the request is written. Nothing was asked for and nothing is cancelled, so nothing is said: the system events are the person's record of what
		// happened to their rooms, and "Worktree cancelled" for a worktree nobody requested is noise.
		if removed, err := result.RowsAffected(); err != nil || removed == 0 {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "room_worktree_cancelled", ProjectID: projectID, RoomID: roomID,
			PayloadJSON: payloadJSON(map[string]string{"room_id": roomID})})
		return err
	})
}

func (s *Store) RoomWorktree(ctx context.Context, roomID, machineID string) (RoomWorktree, bool, error) {
	var item RoomWorktree
	err := s.db.QueryRowContext(ctx, `SELECT room_id,base_ref,base_commit,branch_name,relative_path,state,cleanup_reason,dirty_base_count
		FROM room_worktree WHERE room_id=?`, roomID).Scan(&item.RoomID, &item.BaseRef, &item.BaseCommit, &item.Branch,
		&item.RelativePath, &item.State, &item.Reason, &item.DirtyBaseCount)
	if errors.Is(err, sql.ErrNoRows) {
		return item, false, nil
	}
	if err != nil {
		return item, false, err
	}
	if machineID != "" {
		item.MachineID = machineID
		var state, reason string
		err = s.db.QueryRowContext(ctx, `SELECT canonical_path,base_commit,state,reason,dirty_base_count FROM room_worktree_instance WHERE room_id=? AND machine_id=?`, roomID, machineID).
			Scan(&item.Path, &item.BaseCommit, &state, &reason, &item.DirtyBaseCount)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return item, true, err
		}
		if err == nil {
			item.State, item.Reason = state, reason
		} else {
			item.Path, item.BaseCommit, item.DirtyBaseCount = "", "", 0
			item.State, item.Reason = "pending", ""
		}
	}
	return item, true, nil
}

func (s *Store) RequestRoomWorktree(ctx context.Context, roomID, baseRef string) (RoomWorktree, error) {
	var item RoomWorktree
	err := s.Tx(ctx, func(tx *Tx) error {
		var projectID, kind, lifecycle string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,lifecycle FROM room WHERE id=?`, roomID).Scan(&projectID, &kind, &lifecycle); err != nil {
			return err
		}
		if kind != "task" || lifecycle != "open" {
			return ErrInvalidTransition
		}
		var prior string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT base_ref FROM room_worktree WHERE room_id=?`, roomID).Scan(&prior)
		if err == nil {
			if baseRef != "" && prior != "" && baseRef != prior {
				// The room's worktree is made once, from one base. Say so, or the caller sees only "conflict".
				return fmt.Errorf("the room's worktree is already based on %q, so base_ref %q cannot change it (omit base_ref, or send %q): %w", prior, baseRef, prior, ErrConflict)
			}
			// A retry after a failed opt-in that never recorded a base may still name one: the row was made
			// before the request's base was known, so fill it in instead of leaving it empty for ever. A later
			// differing base then conflicts like any other.
			if prior == "" && baseRef != "" {
				if _, err := tx.Exec(`UPDATE room_worktree SET base_ref=?,updated_at=? WHERE room_id=? AND base_ref=''`, baseRef, timestamp(), roomID); err != nil {
					return err
				}
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,?,?,?, 'pending',?,?)`, roomID, baseRef, "aimebu/"+roomID, ".aimebu/worktrees/"+roomID, timestamp(), timestamp())
		if err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "room_worktree_requested", ProjectID: projectID, RoomID: roomID,
			PayloadJSON: payloadJSON(map[string]string{"room_id": roomID})})
		return err
	})
	if err != nil {
		return item, err
	}
	item, _, err = s.RoomWorktree(ctx, roomID, "")
	return item, err
}

func (s *Store) RecordRoomWorktree(ctx context.Context, roomID, machineID, path, baseRef, baseCommit, state, reason string, dirty int) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM room WHERE id=?`, roomID).Scan(&projectID); err != nil {
			return err
		}
		if state != "ready" && state != "failed" && state != "preserved" && state != "removed" {
			return ErrInvalidTransition
		}
		var oldState string
		oldErr := tx.tx.QueryRowContext(tx.ctx, `SELECT state FROM room_worktree_instance WHERE room_id=? AND machine_id=?`, roomID, machineID).Scan(&oldState)
		if oldErr != nil && !errors.Is(oldErr, sql.ErrNoRows) {
			return oldErr
		}
		if _, err := tx.Exec(`UPDATE room_worktree SET base_ref=?,base_commit=?,state=?,cleanup_reason=?,dirty_base_count=?,updated_at=? WHERE room_id=?`,
			baseRef, baseCommit, state, reason, dirty, timestamp(), roomID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,base_commit,dirty_base_count,state,reason,updated_at) VALUES (?,?,?,?,?,?,?,?)
			ON CONFLICT(room_id,machine_id) DO UPDATE SET
			canonical_path=CASE WHEN excluded.canonical_path='' THEN room_worktree_instance.canonical_path ELSE excluded.canonical_path END,
			base_commit=CASE WHEN excluded.base_commit='' THEN room_worktree_instance.base_commit ELSE excluded.base_commit END,
			dirty_base_count=CASE WHEN excluded.canonical_path='' THEN room_worktree_instance.dirty_base_count ELSE excluded.dirty_base_count END,
			state=excluded.state,reason=excluded.reason,updated_at=excluded.updated_at`, roomID, machineID, path, baseCommit, dirty, state, reason, timestamp()); err != nil {
			return err
		}
		if dirty > 0 && state == "ready" && oldState != "ready" {
			if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
				Body: fmt.Sprintf("The base has %d uncommitted changes, which are not in the worktree.", dirty)}); err != nil {
				return err
			}
		}
		if state == "preserved" && oldState != "preserved" {
			if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
				Body: "Room worktree was preserved: " + reason}); err != nil {
				return err
			}
		}
		_, err := tx.AppendEvent(Event{Kind: "room_worktree_updated", ProjectID: projectID, RoomID: roomID,
			PayloadJSON: payloadJSON(map[string]string{"room_id": roomID, "state": state})})
		return err
	})
}
