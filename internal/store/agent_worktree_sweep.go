package store

import (
	"context"
)

// stoppedAgentWorktrees lists the own worktrees of fully stopped agents (desired and observed 'stopped') whose row stands in the
// wanted state on some machine, ordered by agent id and machine id from strictly after the cursor pair (the cursor pair itself
// excluded, "", "" starting at the first), wrapping back to the start once the tail is spent. The cursor keeps the agent sweep
// fair the same way the closed-room sweep's does: a row that stays in place on purpose (a machine away or revoked, an old
// supervisor, a removal error) would otherwise be offered again on every pass and starve the later ones. Every row's
// keep-or-remove decision is still the removal's own (internal/worktree). limit bounds one pass. The sweep carries no
// room-lifecycle filter on purpose: a fully stopped agent's worktree is swept whatever state its room is in, and the room's own
// live records still own-guard the removal.
func (s *Store) stoppedAgentWorktrees(ctx context.Context, state, afterAgentID, afterMachineID string, limit int) ([]RoomWorktreeInstance, error) {
	const columns = `SELECT w.room_id,r.title,r.lifecycle,r.project_id,p.name,w.machine_id,w.canonical_path,w.base_ref,w.base_commit,w.dirty_base_count,
		EXISTS(SELECT 1 FROM agent a2 JOIN checkout c2 ON c2.id=a2.checkout_id WHERE a2.machine_id=w.machine_id AND c2.canonical_path=w.canonical_path
			AND a2.revoked_at IS NULL AND (a2.desired!='stopped' OR a2.observed!='stopped')),a.slug,w.name,w.agent_id
		FROM agent_worktree w JOIN agent a ON a.id=w.agent_id JOIN room r ON r.id=w.room_id JOIN project p ON p.id=r.project_id
		WHERE w.state=? AND w.canonical_path!='' AND a.desired='stopped' AND a.observed='stopped' AND `
	items, err := queryAgentWorktrees(ctx, s, columns+`(w.agent_id>? OR (w.agent_id=? AND w.machine_id>?)) ORDER BY w.agent_id, w.machine_id LIMIT ?`,
		limit, state, afterAgentID, afterAgentID, afterMachineID)
	if err != nil {
		return nil, err
	}
	if len(items) >= limit {
		return items, nil
	}
	// The tail after the cursor is spent: wrap around to the start, taking the pairs the cursor sits past (the cursor pair itself
	// excluded, since the previous pass offered or skipped it). Without this second half the rotation would end once the cursor has
	// passed the last candidate and a pair that became sweeable later — an agent stopped after a younger one, a machine back
	// online — would never be offered again; agent ids sort by creation, stopping order does not.
	wrapped, err := queryAgentWorktrees(ctx, s, columns+`(w.agent_id<? OR (w.agent_id=? AND w.machine_id<?)) ORDER BY w.agent_id, w.machine_id LIMIT ?`,
		limit-len(items), state, afterAgentID, afterAgentID, afterMachineID)
	if err != nil {
		return items, err
	}
	// A pair already offered this pass is not offered twice: the first page's strictly-after cannot meet the wrap's strictly-before
	// the cursor pair, and the guard keeps the pass's promise whatever the ids do.
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.AgentID+"\x00"+item.MachineID] = true
	}
	for _, item := range wrapped {
		if !seen[item.AgentID+"\x00"+item.MachineID] {
			items = append(items, item)
		}
	}
	return items, nil
}

// StoppedAgentWorktrees is stoppedAgentWorktrees for the rows that stand ready: the minute pass's candidates beside the closed rooms.
func (s *Store) StoppedAgentWorktrees(ctx context.Context, afterAgentID, afterMachineID string, limit int) ([]RoomWorktreeInstance, error) {
	return s.stoppedAgentWorktrees(ctx, "ready", afterAgentID, afterMachineID, limit)
}

// PreservedStoppedAgentWorktrees is stoppedAgentWorktrees for the rows that stand preserved: the hourly re-check's candidates,
// on its own cursor over (agent, machine), beside the preserved room rows.
func (s *Store) PreservedStoppedAgentWorktrees(ctx context.Context, afterAgentID, afterMachineID string, limit int) ([]RoomWorktreeInstance, error) {
	return s.stoppedAgentWorktrees(ctx, "preserved", afterAgentID, afterMachineID, limit)
}

// queryAgentWorktrees runs one page of the stopped-agent sweep query: the shared column list, the wanted state, the per-pass
// limit and the cursor bounds (state first, then two for the first page, three for the wrap, which names the cursor agent twice).
// After the page is read, each row's InUse is widened to the guard's own answer: a queued or running command whose working
// directory sits inside the worktree holds it the same way an active agent at the path does, so the sweep leaves such a worktree
// for a later pass. It is a pre-filter only: the removal's last-look guard stays the authority.
func queryAgentWorktrees(ctx context.Context, s *Store, query string, limit int, args ...any) ([]RoomWorktreeInstance, error) {
	if limit <= 0 {
		return nil, nil
	}
	bounds := make([]any, 0, len(args)+1)
	bounds = append(bounds, args...)
	bounds = append(bounds, limit)
	rows, err := s.db.QueryContext(ctx, query, bounds...)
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
