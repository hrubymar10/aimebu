package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// guardPathContains says whether child is parent or lies inside it, both sides resolved through their symlinks first: a
// checkout or target spelled through a link is the same folder as its resolved spelling, and only the folder decides.
func guardPathContains(parent, child string) bool {
	return rawGuardPathContains(resolveBestEffort(parent), resolveBestEffort(child))
}

func rawGuardPathContains(parent, child string) bool {
	parent, child = filepath.Clean(parent), filepath.Clean(child)
	return parent == child || strings.HasPrefix(child, parent+string(filepath.Separator))
}

// worktreeProcessInUse says whether this supervisor runs a turn or command whose working directory is inside target.
func (c *Client) worktreeProcessInUse(target string) bool {
	c.mu.Lock()
	agents := map[string]bool{}
	for id := range c.running {
		agents[id] = true
	}
	for id, turnID := range c.active {
		if turnID != "" {
			agents[id] = true
		}
	}
	for id := range agents {
		info := c.activeTurns[id]
		if info.checkout != "" && guardPathContains(target, info.checkout) {
			c.mu.Unlock()
			return true
		}
	}
	runner := c.commands
	c.mu.Unlock()
	if runner == nil {
		return false
	}
	runner.mu.Lock()
	defer runner.mu.Unlock()
	for _, job := range runner.jobs {
		checkout := job.spec.CheckoutPath
		cwd := strings.TrimSpace(job.spec.Cwd)
		if cwd == "" {
			cwd = "."
		}
		workPath := cwd
		if !filepath.IsAbs(cwd) {
			workPath = filepath.Join(checkout, cwd)
		}
		if guardPathContains(target, workPath) {
			return true
		}
	}
	return false
}

func randomRequestID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("wt-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}

// queryWorktreeGuard asks the server, while the caller holds the worktree lock, whether a room or agent record owns target
// or any active agent/command uses it. The operation's room travels in room_id and the exempt room in worktree_allowed_room;
// on the removal of an agent's own worktree the two differ. A server that predates worktree_allowed_room reads room_id as the
// allowed room — the same room for every operation today. The server's answer is delivered by the connection read loop while
// WorktreeOp runs in its own goroutine.
func (c *Client) queryWorktreeGuard(ctx context.Context, conn *websocket.Conn, target, opRoom, allowedRoomID string) (inUse, owned bool, err error) {
	id := randomRequestID()
	ch := make(chan protocol.Frame, 1)
	c.mu.Lock()
	if c.guardPending == nil {
		c.guardPending = map[string]chan protocol.Frame{}
	}
	c.guardPending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.guardPending, id)
		c.mu.Unlock()
	}()
	if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuard, ReqID: id,
		WorktreeTarget: target, RoomID: opRoom, WorktreeAllowedRoom: allowedRoomID}); err != nil {
		return false, false, err
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case frame := <-ch:
		if frame.Code != "" {
			return false, false, &worktree.Error{Code: frame.Code, Err: errors.New(frame.Message)}
		}
		return frame.WorktreeInUse, frame.WorktreeOwned, nil
	case <-ctx.Done():
		return false, false, ctx.Err()
	case <-timer.C:
		return false, false, errors.New("server did not answer the worktree ownership check")
	}
}

// errUnsupportedOwnershipCheck is what a guarded mutation gets when the connected server did not advertise
// supports_worktree_guard in its hello_ack: the supervisor never sends that server a worktree_guard frame (one would sit
// unanswered for the whole wait), so the mutation fails at once, names why in its result frame and changes nothing.
var errUnsupportedOwnershipCheck = errors.New("unsupported ownership check")

func (c *Client) worktreeGuard(ctx context.Context, conn *websocket.Conn, opRoom, allowedRoomID string) worktree.Guard {
	return func(ctx context.Context, target string) (bool, bool, error) {
		if c.worktreeProcessInUse(target) {
			return true, false, nil
		}
		c.mu.Lock()
		advertised := c.serverWorktreeGuarded
		c.mu.Unlock()
		if !advertised {
			return false, false, errUnsupportedOwnershipCheck
		}
		inUse, owned, err := c.queryWorktreeGuard(ctx, conn, target, opRoom, allowedRoomID)
		if err != nil {
			return false, false, err
		}
		return inUse, owned, nil
	}
}

func (c *Client) worktreeOp(ctx context.Context, conn *websocket.Conn, frame protocol.Frame) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: frame.ReqID}
	var info worktree.Result
	var opErr error
	opCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var guard worktree.Guard
	if frame.WorktreeAction == "reclaim" && frame.WorktreeDryRun {
		// A dry-run reclaim removes nothing: its guard stays local (this supervisor's own live turns and command cwd, the
		// same check the remote answer adds) and never asks the server, so the read-only rehearsal also works against a
		// server that did not advertise supports_worktree_guard.
		guard = func(ctx context.Context, target string) (bool, bool, error) {
			return c.worktreeProcessInUse(target), false, nil
		}
	} else {
		// The guard question carries the operation's room and the exempt room; when the frame names no exempt room the room
		// itself is allowed, the same fallback the server applies to a supervisor that predates worktree_allowed_room.
		guard = c.worktreeGuard(opCtx, conn, frame.RoomID, frame.WorktreeAllowedRoom)
	}
	switch frame.WorktreeAction {
	case "validate":
		opErr = worktree.Validate(opCtx, frame.CheckoutPath)
	case "ensure":
		info, opErr = worktree.Ensure(opCtx, frame.CheckoutPath, frame.RoomID, frame.BaseRef)
	case "ensure_guarded":
		info, opErr = worktree.EnsureGuarded(opCtx, frame.CheckoutPath, frame.RoomID, frame.BaseRef, guard)
	case "remove":
		if frame.WorktreeClosed {
			info, opErr = worktree.RemoveClosedRoomGuardedWithBase(opCtx, frame.CheckoutPath, frame.RoomID, frame.BaseRef, frame.BaseCommit, frame.WorktreeReclaimable, guard)
		} else {
			info, opErr = worktree.RemoveWithBase(opCtx, frame.CheckoutPath, frame.RoomID, frame.BaseRef, frame.BaseCommit, frame.WorktreeForce)
		}
	case "inspect":
		info, opErr = worktree.InspectWithBase(opCtx, frame.CheckoutPath, frame.RoomID, frame.BaseRef, frame.BaseCommit)
	case "inspect_scratch":
		info, opErr = worktree.InspectScratch(opCtx, frame.CheckoutPath, frame.RoomID, frame.BaseRef, frame.BaseCommit, frame.WorktreeReclaimable)
	case "discard_scratch":
		info, opErr = worktree.DiscardScratch(opCtx, frame.CheckoutPath, frame.RoomID, frame.BaseRef, frame.BaseCommit, frame.WorktreeCategory, frame.WorktreeDigest, frame.WorktreeReclaimable, guard)
	case "retire":
		info, opErr = worktree.Retire(opCtx, frame.CheckoutPath, frame.RoomID)
	case "orphans":
		info.Orphans, opErr = worktree.ListOrphans(opCtx, frame.CheckoutPath, nil)
	case "reclaim":
		info, opErr = worktree.ReclaimBuildOutputGuarded(opCtx, frame.WorktreeTarget, frame.WorktreeReclaimable, frame.WorktreeDryRun, guard)
	case "remove_orphan":
		info, opErr = worktree.RemoveOrphanGuarded(opCtx, frame.CheckoutPath, frame.WorktreeTarget, frame.WorktreeForce, guard)
	default:
		opErr = errors.New("unknown worktree action")
	}
	if opErr != nil {
		result.Code, result.Message = "worktree_failed", opErr.Error()
		var gitErr *worktree.Error
		if errors.As(opErr, &gitErr) {
			result.Code = gitErr.Code
		}
		// A reclaim that stopped partway still reports the directories it did remove and its cleanup issues: the state the
		// server records must not depend on the run finishing, and what was removed must still reach the cleanup log. The same
		// holds for a closed-room removal that preserved the worktree and reclaimed part of its build output.
		if frame.WorktreeAction == "reclaim" || frame.WorktreeClosed {
			result.Details, _ = json.Marshal(info)
		}
		return result
	}
	result.Details, _ = json.Marshal(info)
	if frame.WorktreeAction == "remove" {
		c.forgetProbeDir(info.Path)
	}
	return result
}
