package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// errWorktreeUnsupported is a machine whose supervisor predates worktree operations.
var errWorktreeUnsupported = errors.New("remote worktree requires an updated supervisor")

// errWorktreeCleanupGuard is a machine whose supervisor predates the reclaim safeguard (supports_worktree_cleanup_guard): the
// server refuses it reclaim and closed-room removal frames, because such a supervisor's build-output reclaim could delete a
// nested repository inside a build directory it reclaims.
var errWorktreeCleanupGuard = errors.New("the supervisor predates the reclaim safeguard; update aimebu on that machine")

// errWorktreeScratchUnsupported is a machine whose supervisor predates the scratch actions (supports_worktree_scratch): the
// server refuses it scratch listing and discard frames until aimebu is updated there.
var errWorktreeScratchUnsupported = errors.New("the supervisor predates worktree scratch; update aimebu on that machine")

type worktreeRequest struct {
	Enabled bool   `json:"enabled"`
	BaseRef string `json:"base_ref,omitempty"`
}

func (s *Server) machineWorktree(ctx context.Context, machine store.Machine, root, roomID, baseRef, action string, force bool) (worktree.Result, error) {
	return s.machineWorktreeOp(ctx, machine, root, roomID, baseRef, action, force, nil)
}

func (s *Server) machineWorktreeBase(ctx context.Context, machine store.Machine, root, roomID, baseRef, baseCommit, action string, force bool) (worktree.Result, error) {
	return s.machineWorktreeOpBase(ctx, machine, root, roomID, baseRef, baseCommit, action, force, nil, "")
}

// machineWorktreeOp is machineWorktree with the closed-room removal named: a non-nil reclaimable list (even an empty one) is the close
// sweep's removal of a closed room's worktree, where those ignored build directories do not keep it; nil is every other call, including a
// manual removal, which keeps every ignored file (see worktree.RemoveClosedRoom).
func (s *Server) machineWorktreeOp(ctx context.Context, machine store.Machine, root, roomID, baseRef, action string, force bool, reclaimable []string) (worktree.Result, error) {
	return s.machineWorktreeOpBase(ctx, machine, root, roomID, baseRef, "", action, force, reclaimable, "")
}

// machineWorktreeOpBase is machineWorktreeOp with the recorded base commit and, for the removal of an agent's own worktree, the allowed
// room named: the frame's room_id is then only the worktree's name, and the owning room travels in WorktreeAllowedRoom for the guard
// question. An empty allowedRoom keeps today's behaviour, where the worktree's own room is allowed.
func (s *Server) machineWorktreeOpBase(ctx context.Context, machine store.Machine, root, roomID, baseRef, baseCommit, action string, force bool, reclaimable []string, allowedRoom string) (worktree.Result, error) {
	if allowedRoom == "" {
		allowedRoom = roomID
	}
	if machine.IsHost {
		if action == "validate" {
			return worktree.Result{}, worktree.Validate(ctx, root)
		}
		if action == "ensure" {
			return worktree.Ensure(ctx, root, roomID, baseRef)
		}
		// The room ensure's guarded action: an existing clean worktree on another branch is returned to the room branch
		// under the worktree guard; agent own-worktree ensure keeps the strict action above.
		if action == "ensure_guarded" {
			return worktree.EnsureGuarded(ctx, root, roomID, baseRef, func(gctx context.Context, path string) (bool, bool, error) {
				return s.Store.WorktreeGuard(gctx, machine.ID, path, allowedRoom)
			})
		}
		if action == "remove" {
			if reclaimable != nil {
				return worktree.RemoveClosedRoomGuardedWithBase(ctx, root, roomID, baseRef, baseCommit, reclaimable, func(gctx context.Context, path string) (bool, bool, error) {
					return s.Store.WorktreeGuard(gctx, machine.ID, path, allowedRoom)
				})
			}
			return worktree.RemoveWithBase(ctx, root, roomID, baseRef, baseCommit, force)
		}
		if action == "inspect" {
			return worktree.InspectWithBase(ctx, root, roomID, baseRef, baseCommit)
		}
		if action == "retire" {
			return worktree.Retire(ctx, root, roomID)
		}
		return worktree.Ensure(ctx, root, roomID, baseRef)
	}
	conn, err := s.machineForID(machine.ID)
	if err != nil {
		return worktree.Result{}, err
	}
	if !conn.supportsWorktree {
		return worktree.Result{}, errWorktreeUnsupported
	}
	// A closed-room removal carries the reclaimable build directories (WorktreeClosed): a supervisor without the safeguard
	// would reclaim them without the nested-repository check, so the frame is refused until it is updated.
	if reclaimable != nil && !conn.supportsWorktreeCleanupGuard {
		return worktree.Result{}, errWorktreeCleanupGuard
	}
	// The guarded room ensure goes only to a supervisor that advertised the capability; an older one receives the strict
	// ensure, whose branch_conflict refusal stays in force for it.
	sentAction := action
	if action == "ensure_guarded" && !conn.supportsWorktreeEnsureGuard {
		sentAction = "ensure"
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return worktree.Result{}, err
	}
	id := hex.EncodeToString(nonce[:])
	channel := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.pathPending == nil {
		conn.pathPending = make(map[string]chan protocol.Frame)
	}
	conn.pathPending[id] = channel
	conn.harnessMu.Unlock()
	defer func() { conn.harnessMu.Lock(); delete(conn.pathPending, id); conn.harnessMu.Unlock() }()
	if err := conn.send(protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: id,
		CheckoutPath: root, RoomID: roomID, BaseRef: baseRef, BaseCommit: baseCommit, WorktreeAction: sentAction, WorktreeForce: force,
		WorktreeClosed: reclaimable != nil, WorktreeReclaimable: reclaimable, WorktreeAllowedRoom: allowedRoom}); err != nil {
		return worktree.Result{}, err
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case frame := <-channel:
		var result worktree.Result
		// A closed-room removal that preserved the worktree may still have reclaimed part of the build output before an error:
		// the partial result travels beside the code, the same way the target operations carry it.
		if len(frame.Details) > 0 {
			if err := json.Unmarshal(frame.Details, &result); err != nil {
				return result, err
			}
		}
		if frame.Code != "" {
			return result, &worktree.Error{Code: frame.Code, Err: errors.New(frame.Message)}
		}
		return result, nil
	case <-conn.done:
		return worktree.Result{}, fmt.Errorf("%w: supervisor disconnected during worktree operation", ErrMachineUnavailable)
	case <-ctx.Done():
		return worktree.Result{}, ctx.Err()
	case <-timer.C:
		return worktree.Result{}, fmt.Errorf("%w: supervisor did not answer worktree operation", ErrSlowMachine)
	}
}

// machineWorktreeScratch lists or discards scratch files of a room's worktree. The person's category and digest travel only on a
// discard; the reconnectable path is the same as machineWorktreeOpBase, with the capability check of its own because an old
// supervisor would treat an unknown action as a failed worktree operation rather than refusing safely.
func (s *Server) machineWorktreeScratch(ctx context.Context, machine store.Machine, root, roomID, baseRef, baseCommit, action, category, digest string, reclaimable []string) (worktree.Result, error) {
	if machine.IsHost {
		switch action {
		case "inspect_scratch":
			return worktree.InspectScratch(ctx, root, roomID, baseRef, baseCommit, reclaimable)
		case "discard_scratch":
			return worktree.DiscardScratch(ctx, root, roomID, baseRef, baseCommit, category, digest, reclaimable, func(gctx context.Context, path string) (bool, bool, error) {
				return s.Store.WorktreeGuard(gctx, machine.ID, path, roomID)
			})
		default:
			return worktree.Result{}, errors.New("unknown worktree scratch action")
		}
	}
	conn, err := s.machineForID(machine.ID)
	if err != nil {
		return worktree.Result{}, err
	}
	if !conn.supportsWorktree {
		return worktree.Result{}, errWorktreeUnsupported
	}
	if !conn.supportsWorktreeScratch {
		return worktree.Result{}, errWorktreeScratchUnsupported
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return worktree.Result{}, err
	}
	id := hex.EncodeToString(nonce[:])
	channel := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.pathPending == nil {
		conn.pathPending = make(map[string]chan protocol.Frame)
	}
	conn.pathPending[id] = channel
	conn.harnessMu.Unlock()
	defer func() { conn.harnessMu.Lock(); delete(conn.pathPending, id); conn.harnessMu.Unlock() }()
	if err := conn.send(protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: id,
		CheckoutPath: root, RoomID: roomID, BaseRef: baseRef, BaseCommit: baseCommit, WorktreeAction: action,
		WorktreeCategory: category, WorktreeDigest: digest, WorktreeReclaimable: reclaimable}); err != nil {
		return worktree.Result{}, err
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case frame := <-channel:
		var result worktree.Result
		if len(frame.Details) > 0 {
			if err := json.Unmarshal(frame.Details, &result); err != nil {
				return result, err
			}
		}
		if frame.Code != "" {
			return result, &worktree.Error{Code: frame.Code, Err: errors.New(frame.Message)}
		}
		return result, nil
	case <-conn.done:
		return worktree.Result{}, fmt.Errorf("%w: supervisor disconnected during worktree scratch operation", ErrMachineUnavailable)
	case <-ctx.Done():
		return worktree.Result{}, ctx.Err()
	case <-timer.C:
		return worktree.Result{}, fmt.Errorf("%w: supervisor did not answer worktree scratch operation", ErrSlowMachine)
	}
}

func (s *Server) machineWorktreeTarget(ctx context.Context, machine store.Machine, root, target, roomID, action string, force, dryRun bool, reclaimable []string) (worktree.Result, error) {
	hostGuard := func(gctx context.Context, path string) (bool, bool, error) {
		return s.Store.WorktreeGuard(gctx, machine.ID, path, roomID)
	}
	if machine.IsHost {
		switch action {
		case "orphans":
			orphans, err := worktree.ListOrphans(ctx, root, nil)
			return worktree.Result{Orphans: orphans}, err
		case "reclaim":
			return worktree.ReclaimBuildOutputGuarded(ctx, target, reclaimable, dryRun, hostGuard)
		case "remove_orphan":
			return worktree.RemoveOrphanGuarded(ctx, root, target, force, hostGuard)
		default:
			return worktree.Result{}, errors.New("unknown worktree action")
		}
	}
	conn, err := s.machineForID(machine.ID)
	if err != nil {
		return worktree.Result{}, err
	}
	if !conn.supportsWorktree || (action == "orphans" || action == "remove_orphan") && !conn.supportsWorktreeOrphans {
		return worktree.Result{}, errWorktreeUnsupported
	}
	// A reclaim without the safeguard could delete a nested repository inside a build directory; refuse it to an older supervisor.
	if action == "reclaim" && !conn.supportsWorktreeCleanupGuard {
		return worktree.Result{}, errWorktreeCleanupGuard
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return worktree.Result{}, err
	}
	id := hex.EncodeToString(nonce[:])
	channel := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.pathPending == nil {
		conn.pathPending = make(map[string]chan protocol.Frame)
	}
	conn.pathPending[id] = channel
	conn.harnessMu.Unlock()
	defer func() { conn.harnessMu.Lock(); delete(conn.pathPending, id); conn.harnessMu.Unlock() }()
	if err := conn.send(protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: id,
		CheckoutPath: root, RoomID: roomID, BaseRef: "", WorktreeAction: action, WorktreeForce: force,
		WorktreeTarget: target, WorktreeDryRun: dryRun, WorktreeReclaimable: reclaimable}); err != nil {
		return worktree.Result{}, err
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case frame := <-channel:
		var result worktree.Result
		// A reclaim that stopped partway answers a code and the partial result (what was removed, what stayed): both travel.
		if len(frame.Details) > 0 {
			if err := json.Unmarshal(frame.Details, &result); err != nil {
				return result, err
			}
		}
		if frame.Code != "" {
			return result, &worktree.Error{Code: frame.Code, Err: errors.New(frame.Message)}
		}
		return result, nil
	case <-conn.done:
		return worktree.Result{}, fmt.Errorf("%w: supervisor disconnected during worktree operation", ErrMachineUnavailable)
	case <-ctx.Done():
		return worktree.Result{}, ctx.Err()
	case <-timer.C:
		return worktree.Result{}, fmt.Errorf("%w: supervisor did not answer worktree operation", ErrSlowMachine)
	}
}

func (s *Server) ensureRoomWorktree(ctx context.Context, room store.Room, machine store.Machine, baseRef string) (store.RoomWorktree, error) {
	if err := s.Store.CheckMachineProject(ctx, room.ProjectID, machine.ID); err != nil {
		return store.RoomWorktree{}, err
	}
	// A worktree is made in the project's folder on the machine: not before the owner has admitted that machine for the project.
	if admitted, err := s.machineAdmitted(ctx, room.ProjectID, machine); err != nil {
		return store.RoomWorktree{}, err
	} else if !admitted {
		return store.RoomWorktree{}, errMachineNotAdmitted
	}
	root, err := s.selectedMachinePath(ctx, room.ProjectID, machine)
	if err != nil {
		return store.RoomWorktree{}, err
	}
	if _, err := s.machineWorktree(ctx, machine, root, room.ID, baseRef, "validate", false); err != nil {
		return store.RoomWorktree{}, err
	}
	item, err := s.Store.RequestRoomWorktree(ctx, room.ID, baseRef)
	if err != nil {
		return item, err
	}
	result, err := s.machineWorktree(ctx, machine, root, room.ID, item.BaseRef, "ensure_guarded", false)
	if err != nil {
		err = nameRoomWorktreeInConflict(root, room.ID, err)
		prior, found, lookupErr := s.Store.RoomWorktree(ctx, room.ID, machine.ID)
		state := "failed"
		baseCommit := item.BaseCommit
		if lookupErr == nil && found && prior.Path != "" && prior.State == "ready" {
			state = "ready"
			baseCommit = prior.BaseCommit
		}
		_ = s.Store.RecordRoomWorktree(ctx, room.ID, machine.ID, "", item.BaseRef, baseCommit, state, err.Error(), 0)
		return item, err
	}
	if prior, found, priorErr := s.Store.RoomWorktree(ctx, room.ID, machine.ID); priorErr == nil && found && prior.BaseCommit != "" {
		result.BaseCommit = prior.BaseCommit
	}
	if err := s.Store.RecordRoomWorktree(ctx, room.ID, machine.ID, result.Path, result.BaseRef, result.BaseCommit, "ready", "", result.DirtyBase); err != nil {
		return item, err
	}
	if _, err := s.Store.DecideRoomCheckout(ctx, room.ID, "worktree", true); err != nil {
		return item, err
	}
	item, _, err = s.Store.RoomWorktree(ctx, room.ID, machine.ID)
	return item, err
}

// nameRoomWorktreeInConflict appends the room worktree's folder and the way out to a branch_conflict refusal that does not
// already name the folder (the guarded ensure's own refusals do): a leftover worktree on another branch or in a detached
// HEAD blocks every later spawn of the room until it is removed or returned to the room branch, and the refusal is where
// the person learns which folder that is.
func nameRoomWorktreeInConflict(root, roomID string, err error) error {
	var werr *worktree.Error
	if !errors.As(err, &werr) || werr.Code != "branch_conflict" {
		return err
	}
	path, pathErr := worktree.RoomWorktreePath(root, roomID)
	if pathErr != nil || strings.Contains(err.Error(), path) {
		return err
	}
	return fmt.Errorf("%w; the room's worktree is %s: remove that folder (git worktree remove --force, run in the project folder) or put it back on the room branch, then retry", err, path)
}

// roomCheckoutPath says where an agent spawned into a room works. For a task room the first spawn decides (a worktree, or the project
// folder) and the decision is kept, so a room is never split between the two: a repository that gets its first commit after an agent
// fell back to the project folder does not give the next agent a worktree. Task rooms get a worktree by default (project worktree_mode
// "auto", room created after that took effect); when the folder cannot hold one at all (not a Git root, or an unborn HEAD to branch
// from) the room uses the project folder and the half-made request is dropped. Every other ensure failure is returned, so the spawn
// is refused or can be retried, instead of being answered with the project's main checkout and kept there for good. An explicit
// request still reports its failure.
func (s *Server) roomCheckoutPath(ctx context.Context, room store.Room, machine store.Machine, optIn bool, baseRef string) (string, *store.RoomWorktree, error) {
	if room.Kind != "task" {
		return s.checkoutPathFor(ctx, room, machine, optIn, baseRef)
	}
	// One room's first spawn does not wait for another room's git work.
	lock, _ := s.checkoutLocks.LoadOrStore(room.ID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	mode, err := s.Store.RoomCheckoutMode(ctx, room.ID)
	if err != nil {
		return "", nil, err
	}
	item, exists, err := s.Store.RoomWorktree(ctx, room.ID, machine.ID)
	if err != nil {
		return "", nil, err
	}
	switch {
	case optIn || exists || mode == "worktree":
		item, err = s.ensureRoomWorktree(ctx, room, machine, baseRef)
		if err != nil {
			return "", nil, err
		}
		return item.Path, &item, nil
	case mode == "project_folder":
		return s.projectCheckoutPath(ctx, room, machine)
	}
	// Undecided: this spawn decides.
	auto := false
	if room.Lifecycle == "open" {
		if auto, err = s.Store.AutoWorktreeApplies(ctx, room.ID); err != nil {
			return "", nil, err
		}
	}
	if auto {
		item, err = s.ensureRoomWorktree(ctx, room, machine, baseRef)
		if err == nil {
			return item.Path, &item, nil
		}
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		if autoWorktreeFallback(err, baseRef) {
			// The folder cannot hold a worktree at all, so the undecided room settles on the project folder as it always has.
			if cancelErr := s.Store.CancelRoomWorktree(ctx, room.ID); cancelErr != nil && !errors.Is(cancelErr, store.ErrConflict) {
				return "", nil, cancelErr
			}
		} else {
			// A leftover detached worktree, an unadmitted machine, a lost base: refusing keeps the decision open, so a fix
			// (or the machine's admission) is followed by a retry that makes the worktree, instead of pinning every later
			// spawn of the room to the project's main checkout.
			return "", nil, err
		}
	}
	path, item2, err := s.projectCheckoutPath(ctx, room, machine)
	if err != nil {
		return "", nil, err
	}
	if _, err := s.Store.DecideRoomCheckout(ctx, room.ID, "project_folder", false); err != nil {
		return "", nil, err
	}
	return path, item2, nil
}

// autoWorktreeFallback says whether an automatic worktree's ensure failed for a reason that means the machine can never
// hold the room's worktree, so the undecided room falls back to the project folder and keeps that decision: the folder is
// not the root of a Git repository (or Git cannot use it), the repository has no commit yet for the room branch to start
// from (an empty base ref whose HEAD is unborn), or the machine's supervisor predates worktree support (or its scratch
// directories) altogether. Every other failure — a leftover detached worktree, an unadmitted machine, a base the room
// recorded that no longer resolves — stays an error the spawn reports, so a fix is followed by a retry.
func autoWorktreeFallback(err error, baseRef string) bool {
	if errors.Is(err, errWorktreeUnsupported) || errors.Is(err, errWorktreeScratchUnsupported) {
		return true
	}
	var werr *worktree.Error
	if !errors.As(err, &werr) {
		return false
	}
	switch werr.Code {
	case "not_git_repo", "not_git_root", "git_unusable":
		return true
	case "invalid_base":
		// An unborn HEAD can only be named by the empty base ref: a recorded base that no longer resolves is a lost
		// base, and the room waits for a fix instead of quietly leaving the repository.
		return baseRef == ""
	}
	return false
}

// existingCheckoutPath is where an agent of the room goes when its own worktree is gone: the room's worktree when one exists on
// disk — ready, or preserved (a removal was refused because content was kept, so the folder is still there) — else the project
// folder. The recorded state is trusted only where the server can walk the folder: on the host a stale row (a preserved or
// ready worktree whose folder was since taken away) is passed over, so a destination that is not there is never offered. A
// remote machine's folder is the supervisor's knowledge; the removal this answer feeds answers for it there. The second answer
// says whether that fallback is sound: the project folder is where the agent can go when the room has
// no worktree on disk, but while the project could hold worktrees it is the project's main checkout, and an agent sent there
// stays there for good (a resume keeps the stored checkout, and adding the agent to another room never moves it) — a caller
// that must not seat an agent in the main checkout leaves the agent's own worktree alone instead. It only reads, so it works
// for a room that is archived and never makes a worktree as a side effect.
func (s *Server) existingCheckoutPath(ctx context.Context, room store.Room, machine store.Machine) (string, bool, error) {
	item, exists, err := s.Store.RoomWorktree(ctx, room.ID, machine.ID)
	if err != nil {
		return "", false, err
	}
	if exists && (item.State == "ready" || item.State == "preserved") && item.Path != "" {
		if !machine.IsHost {
			return item.Path, true, nil
		}
		if _, statErr := os.Stat(item.Path); statErr == nil {
			return item.Path, true, nil
		}
	}
	path, _, err := s.projectCheckoutPath(ctx, room, machine)
	return path, false, err
}

func (s *Server) projectCheckoutPath(ctx context.Context, room store.Room, machine store.Machine) (string, *store.RoomWorktree, error) {
	path, err := s.selectedMachinePath(ctx, room.ProjectID, machine)
	return path, nil, err
}

// checkoutPathFor is the checkout of a room that is not a task room: its worktree if it has one or one is asked for, else the project folder.
func (s *Server) checkoutPathFor(ctx context.Context, room store.Room, machine store.Machine, optIn bool, baseRef string) (string, *store.RoomWorktree, error) {
	item, exists, err := s.Store.RoomWorktree(ctx, room.ID, machine.ID)
	if err != nil {
		return "", nil, err
	}
	if optIn || exists {
		item, err = s.ensureRoomWorktree(ctx, room, machine, baseRef)
		if err != nil {
			return "", nil, err
		}
		return item.Path, &item, nil
	}
	return s.projectCheckoutPath(ctx, room, machine)
}

func (s *Server) roomWorktree(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	if room.Kind != "task" {
		apiError(w, 409, "invalid_kind", "only task rooms can have worktrees")
		return
	}
	machineID := r.URL.Query().Get("machine_id")
	if machineID == "" {
		host, err := s.Store.HostMachine(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		machineID = host.ID
	}
	if r.Method == http.MethodGet {
		item, found, err := s.Store.RoomWorktree(r.Context(), room.ID, machineID)
		if err != nil {
			fail(w, err)
			return
		}
		if !found {
			writeJSON(w, 200, map[string]any{"enabled": false})
			return
		}
		item = s.refreshMissingWorktree(r.Context(), room, machineID, item)
		// A viewer sees where the worktree is under the project (relative_path), not the absolute path on the machine's disk.
		if role, err := s.Store.UserProjectRole(r.Context(), userID(r), room.ProjectID); err != nil {
			fail(w, err)
			return
		} else if role == "viewer" {
			item.Path = ""
		}
		writeJSON(w, 200, item)
		return
	}
	role, err := s.Store.UserProjectRole(r.Context(), userID(r), room.ProjectID)
	if err != nil {
		fail(w, err)
		return
	}
	if role != "owner" && role != "operator" {
		apiError(w, 403, "forbidden", "project owner or operator required")
		return
	}
	var machine store.Machine
	machine, err = s.Store.MachineByID(r.Context(), machineID)
	if err != nil {
		fail(w, err)
		return
	}
	if r.Method == http.MethodPost {
		var req worktreeRequest
		if !readJSON(w, r, &req) {
			return
		}
		if !req.Enabled {
			apiError(w, 400, "invalid_request", "enabled must be true")
			return
		}
		item, err := s.ensureRoomWorktree(r.Context(), room, machine, req.BaseRef)
		if err != nil {
			worktreeError(w, err)
			return
		}
		writeJSON(w, 200, item)
		return
	}
	var req struct {
		Confirm string `json:"confirm"`
		Force   bool   `json:"force"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Force && req.Confirm != "REMOVE "+room.ID {
		apiError(w, 400, "confirmation_required", "confirm with REMOVE followed by the room ID")
		return
	}
	item, found, err := s.Store.RoomWorktree(r.Context(), room.ID, machineID)
	if err != nil || !found {
		if err != nil {
			fail(w, err)
		} else {
			apiError(w, 404, "not_found", "room has no worktree")
		}
		return
	}
	if room.Lifecycle != "closed" {
		if item.Path == "" {
			if err := s.Store.CancelRoomWorktree(r.Context(), room.ID); err != nil {
				worktreeError(w, err)
				return
			}
			writeJSON(w, 200, map[string]any{"enabled": false})
			return
		}
		room, err = s.archiveRoomForDeletion(r.Context(), room, userID(r))
		if err != nil {
			s.roomRemoveError(w, r.Context(), room, err)
			return
		}
	}
	if item.Path == "" {
		apiError(w, 404, "not_found", "worktree was not created on this machine")
		return
	}
	inUse, err := s.Store.RoomWorktreeInUse(r.Context(), machine.ID, item.Path)
	if err != nil {
		fail(w, err)
		return
	}
	if inUse {
		apiError(w, 409, "worktree_in_use", "an active agent still uses this worktree")
		return
	}
	root, err := s.selectedMachinePath(r.Context(), room.ProjectID, machine)
	if err != nil {
		worktreeError(w, err)
		return
	}
	result, err := s.machineWorktreeBase(r.Context(), machine, root, room.ID, item.BaseRef, item.BaseCommit, "remove", req.Force)
	if err != nil {
		worktreeError(w, err)
		return
	}
	if err := s.Store.RecordRoomWorktree(r.Context(), room.ID, machine.ID, result.Path, item.BaseRef, item.BaseCommit, result.State, result.Reason, item.DirtyBaseCount); err != nil {
		fail(w, err)
		return
	}
	item, _, err = s.Store.RoomWorktree(r.Context(), room.ID, machineID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, item)
}

// roomWorktreeScratchTarget resolves the room, machine, worktree record and project folder shared by the scratch endpoints, and
// writes the error response itself when the person or the worktree is not eligible.
func (s *Server) roomWorktreeScratchTarget(w http.ResponseWriter, r *http.Request) (store.Room, store.Machine, store.RoomWorktree, string, []string, bool) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	if room.Kind != "task" {
		apiError(w, 409, "invalid_kind", "only task rooms can have worktrees")
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	role, err := s.Store.UserProjectRole(r.Context(), userID(r), room.ProjectID)
	if err != nil {
		fail(w, err)
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	if role != "owner" && role != "operator" {
		apiError(w, 403, "forbidden", "project owner or operator required")
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	machineID := r.URL.Query().Get("machine_id")
	if machineID == "" {
		host, err := s.Store.HostMachine(r.Context())
		if err != nil {
			fail(w, err)
			return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
		}
		machineID = host.ID
	}
	machine, err := s.Store.MachineByID(r.Context(), machineID)
	if err != nil {
		fail(w, err)
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	item, found, err := s.Store.RoomWorktree(r.Context(), room.ID, machine.ID)
	if err != nil {
		fail(w, err)
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	if !found || item.Path == "" || (item.State != "ready" && item.State != "preserved") {
		apiError(w, 404, "not_found", "room has no worktree")
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	root, err := s.selectedMachinePath(r.Context(), room.ProjectID, machine)
	if err != nil {
		worktreeError(w, err)
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	reclaimable, err := s.Store.ProjectReclaimableBuildDirs(r.Context(), room.ProjectID)
	if err != nil {
		fail(w, err)
		return store.Room{}, store.Machine{}, store.RoomWorktree{}, "", nil, false
	}
	return room, machine, item, root, reclaimable, true
}

// roomWorktreeScratch lists a worktree's untracked and ignored non-build paths, with totals, truncation and the digest of the
// list a person confirms. Only a person who may manage the room's worktree sees the paths; a viewer sees no scratch endpoint.
func (s *Server) roomWorktreeScratch(w http.ResponseWriter, r *http.Request) {
	room, machine, item, root, reclaimable, ok := s.roomWorktreeScratchTarget(w, r)
	if !ok {
		return
	}
	result, err := s.machineWorktreeScratch(r.Context(), machine, root, room.ID, item.BaseRef, item.BaseCommit, "inspect_scratch", "", "", reclaimable)
	if err != nil {
		worktreeError(w, err)
		return
	}
	writeJSON(w, 200, result)
}

// roomWorktreeScratchDiscard deletes the confirmed category of scratch files from a room's worktree and leaves the worktree
// itself. It refuses when the list changed since it was shown (409 scratch_changed), when tracked changes exist, or when the
// worktree contains a nested repository / symlink path / active owner; the worktree package holds every check under its lock.
func (s *Server) roomWorktreeScratchDiscard(w http.ResponseWriter, r *http.Request) {
	room, machine, item, root, reclaimable, ok := s.roomWorktreeScratchTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Category    string `json:"category"`
		PathsDigest string `json:"paths_digest"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Category != "untracked" && req.Category != "ignored" {
		apiError(w, 400, "invalid_category", "category must be untracked or ignored")
		return
	}
	if req.PathsDigest == "" {
		apiError(w, 400, "invalid_request", "paths_digest is required")
		return
	}
	result, err := s.machineWorktreeScratch(r.Context(), machine, root, room.ID, item.BaseRef, item.BaseCommit, "discard_scratch", req.Category, req.PathsDigest, reclaimable)
	if err != nil {
		worktreeError(w, err)
		return
	}
	writeJSON(w, 200, result)
}

// refreshMissingWorktree is the read-time check of A12-21: a worktree recorded as ready or preserved whose directory is gone (removed outside
// the API, for example with `git worktree remove`) is recorded as removed, with the usual room_worktree_updated event. It looks at one room's
// one path, so a read stays cheap, and once the record says removed it is not written again. Where the answer is not known (a machine that
// cannot be asked, a path that cannot be inspected) the record is left alone.
func (s *Server) refreshMissingWorktree(ctx context.Context, room store.Room, machineID string, item store.RoomWorktree) store.RoomWorktree {
	if item.Path == "" || (item.State != "ready" && item.State != "preserved") {
		return item
	}
	machine, err := s.Store.MachineByID(ctx, machineID)
	if err != nil {
		return item
	}
	missing := false
	if machine.IsHost {
		if _, err := os.Lstat(item.Path); err != nil {
			missing = errors.Is(err, os.ErrNotExist)
		}
	} else {
		root, err := s.selectedMachinePath(ctx, room.ProjectID, machine)
		if err != nil {
			return item
		}
		askCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		result, err := s.machineWorktreeBase(askCtx, machine, root, room.ID, item.BaseRef, item.BaseCommit, "inspect", false)
		missing = err == nil && result.State == "removed"
	}
	if !missing {
		return item
	}
	if err := s.Store.RecordRoomWorktree(ctx, room.ID, machine.ID, item.Path, item.BaseRef, item.BaseCommit, "removed", "worktree directory is missing", item.DirtyBaseCount); err != nil {
		return item
	}
	if fresh, found, err := s.Store.RoomWorktree(ctx, room.ID, machineID); err == nil && found {
		return fresh
	}
	return item
}

// closedWorktreeSweepLimit is how many closed rooms' worktrees one pass offers a removal to, so a batch of closures spreads its git work
// over passes instead of costing it all at once.
const closedWorktreeSweepLimit = 4

// worktreeSweepState is the close sweep's memory between passes: the cursor keeps the rotation fair (a room that stays ready on purpose is
// not offered again before every other candidate has had its turn), and reportedErrors keeps a failing room's telemetry to one report per
// server run, so a removal error that never heals does not call Sentry once a minute for ever. The cursor is a (room, machine) pair: a
// room id alone offers one machine of a room with several and leaves the others waiting behind the rest of the rotation.
// loggedKeeps keeps the worktree keeps' log (removal refusals and guard skips, agent and closed-room sweeps and re-checks, and
// build-output reclaims of folders that are not Git worktree roots) to one line per (worktree, reason) per server run, so a
// kept worktree the sweep or re-check asks again does not repeat the same line for ever.
type worktreeSweepState struct {
	mu                    sync.Mutex
	afterRoomID           string
	afterMachineID        string
	preservedAfterRoom    string
	preservedAfterMachine string
	afterAgentID          string
	afterAgentMachineID   string
	preservedAfterAgent   string
	preservedAfterAgentM  string
	reportedErrors        map[string]bool
	loggedKeeps           map[string]bool
}

func (s *Server) worktreeSweep() *worktreeSweepState {
	s.worktreeSweepOnce.Do(func() { s.worktreeSweepState = &worktreeSweepState{reportedErrors: map[string]bool{}} })
	return s.worktreeSweepState
}

// sweepRoomError reports one room's removal error at most once per server run, with the error text in the key so a room whose failure
// changes its cause can be reported again; the log line stays every time, so the host log still shows a repeating failure.
// The room id is not in the Sentry message (a message per room would make every room its own issue): it travels in an
// extra, so the same failure in many rooms groups into one.
func (state *worktreeSweepState) sweepRoomError(ctx context.Context, roomID string, err error) {
	log.Printf("closed-room worktree sweep %s: %v", roomID, err)
	text := err.Error()
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.reportedErrors == nil {
		state.reportedErrors = map[string]bool{}
	}
	key := roomID + "\x00" + text
	if state.reportedErrors[key] {
		return
	}
	state.reportedErrors[key] = true
	telemetry.ReportErrorWithTags(ctx, "dispatcher", fmt.Errorf("closed-room worktree sweep: %w", err), map[string]string{"room_id": roomID})
}

// removalRefusal names the removal errors that say the worktree is not provably safe to remove (another branch checked
// out at the path, the path occupied by something the worktree is not, the path in another repository): expected
// refusals the removal keeps for a person, not failures of the sweep.
func removalRefusal(err error) *worktree.Error {
	var problem *worktree.Error
	if !errors.As(err, &problem) {
		return nil
	}
	switch problem.Code {
	case "branch_conflict", "path_exists", "unsafe_path":
		return problem
	}
	return nil
}

// guardSkip names the guard's expected skips on a clean worktree: an active agent or command still works
// in the folder, or another room or agent record owns it. The sweep leaves the row exactly as it was — ready,
// with no new record and no room notice. The skip advances the sweep's cursor past the pair, so the worktree
// is offered again after the rotation wraps (an empty page after the cursor resets it): within three passes a
// command that has ended frees the worktree for the ordinary removal without a person's hand.
func guardSkip(err error) bool {
	var problem *worktree.Error
	if !errors.As(err, &problem) {
		return false
	}
	switch problem.Code {
	case "worktree_in_use", "worktree_owned":
		return true
	}
	return false
}

// removeMergedClosedRoomWorktrees removes the worktrees of closed rooms that the closed-room removal accepts: no agent checkout uses the
// worktree, and the removal can prove it clean — uncommitted or untracked work, a nested repository and a kept ignored file each keep it,
// while an unmerged branch or an unresolvable base does not (the branch keeps every commit and reopening re-adds the worktree from it; the
// decision and its keep rules are internal/worktree). It is the manual DELETE /api/rooms/{room}/worktree route's non-force removal with one difference:
// the project's reclaimable build directories (its "reclaimable build dirs" setting) do not keep a closed room's worktree, so a built room
// is removed instead of piling up, while any other ignored file still keeps it (worktree.RemoveClosedRoom). It is driven by the
// dispatcher's pass once a room's closure has finished. Each pass starts after the room id the previous pass
// ended on and wraps around, so a room that stays ready on purpose (in use, machine away or revoked, an old supervisor, a removal error)
// never starves the later ones. A machine that cannot be asked and anything the removal would keep are left for a later pass — or for the
// owner's hand, as before.
func (s *Server) removeMergedClosedRoomWorktrees(ctx context.Context) {
	s.removeMergedClosedRoomWorktreesN(ctx, closedWorktreeSweepLimit)
}

// removeMergedClosedRoomWorktreesN is removeMergedClosedRoomWorktrees with the per-pass limit named: the rotation test drives it with a
// limit of 2, the dispatcher's pass with the real one.
func (s *Server) removeMergedClosedRoomWorktreesN(ctx context.Context, limit int) {
	state := s.worktreeSweep()
	state.mu.Lock()
	after, afterMachine := state.afterRoomID, state.afterMachineID
	state.mu.Unlock()
	items, err := s.Store.ClosedRoomWorktrees(ctx, after, afterMachine, limit)
	if err != nil {
		log.Printf("closed-room worktree sweep: %v", err)
		telemetry.ReportError(ctx, "dispatcher", fmt.Errorf("closed-room worktree sweep: %w", err))
		return
	}
	// The cursor advances to the last pair this pass offered, whatever became of it, so the next pass starts behind it. A pass that
	// came back with fewer candidates than the limit after the cursor had moved has wrapped through the whole candidate set (the store
	// back-fills the page from the start), so the rotation is complete: the cursor resets to the start, and a pair whose id sits below
	// the old cursor but became removable later — closed after a younger room, machine back online, agent stopped — is offered again.
	state.mu.Lock()
	if len(items) == 0 || len(items) < limit && after != "" {
		state.afterRoomID, state.afterMachineID = "", ""
	} else if len(items) > 0 {
		state.afterRoomID, state.afterMachineID = items[len(items)-1].RoomID, items[len(items)-1].MachineID
	}
	state.mu.Unlock()
	for _, item := range items {
		if item.InUse {
			continue // a stopped agent whose stop has not been observed yet, or another checkout at the path: the next rotation asks again
		}
		machine, err := s.Store.MachineByID(ctx, item.MachineID)
		if err != nil || machine.RevokedAt.Valid {
			continue
		}
		root, err := s.selectedMachinePath(ctx, item.ProjectID, machine)
		if err != nil {
			continue
		}
		reclaimable, err := s.Store.ProjectReclaimableBuildDirs(ctx, item.ProjectID)
		if err != nil {
			continue
		}
		result, err := s.machineWorktreeOpBase(ctx, machine, root, item.RoomID, item.BaseRef, item.BaseCommit, "remove", false, reclaimable, "")
		if err != nil {
			// A removal that preserved the worktree may still have reclaimed part of the build output before it stopped: what
			// was removed and what stayed still reach the log and the sweep's own output, so the partial answer is not lost to
			// the error answer.
			if len(result.Reclaimed) > 0 {
				s.logReclaimedBuildDirs(ctx, item.ProjectID, "build output in preserved closed-room worktree "+item.RoomTitle+" ("+item.RoomID+")", "schedule", result.Reclaimed)
			}
			for _, issue := range result.CleanupIssues {
				log.Printf("closed-room worktree sweep %s: reclaim kept %s (%s: %s)", item.RoomID, issue.Path, issue.Code, issue.Message)
			}
			// An old supervisor keeps its worktree ready without being asked again with a frame; a machine that is merely away is
			// equally unremarkable. Anything else is logged here and reported to telemetry once per server run, not once a minute.
			if errors.Is(err, errWorktreeUnsupported) || errors.Is(err, errWorktreeCleanupGuard) || errors.Is(err, ErrMachineUnavailable) || errors.Is(err, ErrSlowMachine) {
				continue
			}
			// A guard skip on a clean worktree (a queued or running command inside, another owner) is as expected
			// as a refusal: the row stays as it was, with no record and no notice, and the rotation offers the
			// pair again after it wraps. The log line is kept to one per (worktree, reason) per server run, shared
			// with the re-check, so a recurring skip does not repeat the same line for ever.
			if guardSkip(err) {
				state.logClosedRoomKeepOnce(item, "closed-room worktree sweep", err)
				continue
			}
			// A refusal that says the worktree is not provably safe to remove (another branch at the path, the path occupied,
			// the path in another repository) is an expected keep, not a failure: it is recorded as the room's worktree state
			// with its reason and the worktree's real path, so the cleanup views keep showing the row and what is left for a
			// person, and nothing goes to telemetry — one issue per room for one expected cause would be noise. The room leaves
			// the rotation with the state, so a refusal does not starve the later rooms either; the re-check looks at it again
			// on its slow cadence, so a refusal that has cleared still reaches the ordinary removal.
			if refusal := removalRefusal(err); refusal != nil {
				log.Printf("closed-room worktree sweep %s: %v", item.RoomID, err)
				if recordErr := s.Store.RecordRoomWorktree(ctx, item.RoomID, item.MachineID, item.Path, item.BaseRef, item.BaseCommit, "preserved", refusal.Error(), item.DirtyBase); recordErr != nil {
					state.sweepRoomError(ctx, item.RoomID, recordErr)
				}
				continue
			}
			state.sweepRoomError(ctx, item.RoomID, err)
			continue
		}
		if len(result.Reclaimed) > 0 {
			s.logReclaimedBuildDirs(ctx, item.ProjectID, "build output in preserved closed-room worktree "+item.RoomTitle+" ("+item.RoomID+")", "schedule", result.Reclaimed)
		}
		for _, issue := range result.CleanupIssues {
			log.Printf("closed-room worktree sweep %s: reclaim kept %s (%s: %s)", item.RoomID, issue.Path, issue.Code, issue.Message)
		}
		// A preserved answer records its reason and posts the room's usual preserved notice; a removed one frees the directory.
		if err := s.Store.RecordRoomWorktree(ctx, item.RoomID, item.MachineID, result.Path, item.BaseRef, item.BaseCommit, result.State, result.Reason, item.DirtyBase); err != nil {
			state.sweepRoomError(ctx, item.RoomID, err)
		}
	}
}

// recheckPreservedClosedRoomWorktrees offers the preserved worktrees of closed rooms (the sweep's keep for a person: a
// refusal such as another branch at the path, and the ordinary keeps such as uncommitted work) to the removal again, so a
// keep that has cleared — the stray branch switched back or deleted, the work committed or merged — reaches the ordinary
// removal instead of waiting for a person for ever. It runs once at server start and then on a slow cadence (an hour),
// never inside the minute passes: the keeps are not failures, and re-asking them once an hour is all the attention they
// need. It reports nothing to telemetry: a refusal is an expected answer, and a real failure here is one the next pass of
// the ordinary sweep reports when the room leaves the keep.
func (s *Server) recheckPreservedClosedRoomWorktrees(ctx context.Context) {
	s.recheckPreservedClosedRoomWorktreesN(ctx, preservedWorktreeRecheckLimit)
}

// preservedWorktreeRecheckLimit bounds one hourly re-check to 50 preserved rows, so a server with many kept worktrees spreads
// the git work over hours instead of running all of it in one dispatcher pass.
const preservedWorktreeRecheckLimit = 50

// recheckPreservedClosedRoomWorktreesN is recheckPreservedClosedRoomWorktrees with the per-run limit named for tests.
func (s *Server) recheckPreservedClosedRoomWorktreesN(ctx context.Context, limit int) {
	state := s.worktreeSweep()
	state.mu.Lock()
	afterRoom, afterMachine := state.preservedAfterRoom, state.preservedAfterMachine
	state.mu.Unlock()
	items, err := s.Store.PreservedRoomWorktreesAfter(ctx, afterRoom, afterMachine, limit)
	if err != nil {
		log.Printf("closed-room worktree re-check: %v", err)
		return
	}
	if len(items) == 0 && (afterRoom != "" || afterMachine != "") {
		// The cursor reached the end of the preserved rows: start the next rotation at the beginning. If there are no rows at
		// all the reset still leaves the cursor clean for a later keep.
		state.mu.Lock()
		state.preservedAfterRoom, state.preservedAfterMachine = "", ""
		state.mu.Unlock()
		afterRoom, afterMachine = "", ""
		items, err = s.Store.PreservedRoomWorktreesAfter(ctx, "", "", limit)
		if err != nil {
			log.Printf("closed-room worktree re-check: %v", err)
			return
		}
	}
	if len(items) > 0 {
		state.mu.Lock()
		if len(items) < limit {
			state.preservedAfterRoom, state.preservedAfterMachine = "", ""
		} else {
			last := items[len(items)-1]
			state.preservedAfterRoom, state.preservedAfterMachine = last.RoomID, last.MachineID
		}
		state.mu.Unlock()
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		if item.InUse {
			continue // a checkout an agent still holds is not the person's to clean, and the removal would keep it anyway
		}
		machine, err := s.Store.MachineByID(ctx, item.MachineID)
		if err != nil || machine.RevokedAt.Valid {
			continue
		}
		root, err := s.selectedMachinePath(ctx, item.ProjectID, machine)
		if err != nil {
			continue
		}
		reclaimable, err := s.Store.ProjectReclaimableBuildDirs(ctx, item.ProjectID)
		if err != nil {
			continue
		}
		result, err := s.machineWorktreeOpBase(ctx, machine, root, item.RoomID, item.BaseRef, item.BaseCommit, "remove", false, reclaimable, "")
		if err != nil {
			// The same partial answer as the sweep's: what a stopped reclaim removed is still logged.
			if len(result.Reclaimed) > 0 {
				s.logReclaimedBuildDirs(ctx, item.ProjectID, "build output in preserved closed-room worktree "+item.RoomTitle+" ("+item.RoomID+")", "schedule", result.Reclaimed)
			}
			for _, issue := range result.CleanupIssues {
				log.Printf("closed-room worktree re-check %s: reclaim kept %s (%s: %s)", item.RoomID, issue.Path, issue.Code, issue.Message)
			}
			// An old supervisor and a machine away are as unremarkable here as in the sweep; a refusal is an expected keep:
			// the preserved row stays preserved, silent as before.
			if errors.Is(err, errWorktreeUnsupported) || errors.Is(err, errWorktreeCleanupGuard) || errors.Is(err, ErrMachineUnavailable) || errors.Is(err, ErrSlowMachine) || removalRefusal(err) != nil {
				continue
			}
			// A guard skip (a queued or running command inside, another owner) also keeps the preserved row preserved, but
			// is logged once per (worktree, reason) per server run, shared with the sweep's memory, instead of staying silent.
			if guardSkip(err) {
				state.logClosedRoomKeepOnce(item, "closed-room worktree re-check", err)
				continue
			}
			log.Printf("closed-room worktree re-check %s: %v", item.RoomID, err)
			continue
		}
		if len(result.Reclaimed) > 0 {
			s.logReclaimedBuildDirs(ctx, item.ProjectID, "build output in preserved closed-room worktree "+item.RoomTitle+" ("+item.RoomID+")", "schedule", result.Reclaimed)
		}
		for _, issue := range result.CleanupIssues {
			log.Printf("closed-room worktree re-check %s: reclaim kept %s (%s: %s)", item.RoomID, issue.Path, issue.Code, issue.Message)
		}
		if err := s.Store.RecordRoomWorktree(ctx, item.RoomID, item.MachineID, result.Path, item.BaseRef, item.BaseCommit, result.State, result.Reason, item.DirtyBase); err != nil {
			log.Printf("closed-room worktree re-check %s: %v", item.RoomID, err)
		}
	}
}

// keepLogCap bounds the once-per-(worktree, reason) keep memory (removal refusals and guard skips, agent and closed-room sweeps
// and re-checks): past the cap the memory is dropped and the next pass logs again, so a churn of reasons cannot grow the
// server's memory without bound.
const keepLogCap = 1024

// logAgentKeepOnce logs one agent worktree's keep — a removal refusal or a guard skip — the first time this server run sees
// that (worktree, reason) pair and stays quiet for the pair afterwards: the sweep asks a kept worktree again (the hourly
// re-check for a preserved refusal, the next rotation pass for a guard skip), and a line per pass per kept worktree would
// drown the host log. The reason text is in the key, so a keep whose cause changes is logged again, and the worktree key
// carries the agent and machine ids, so same-named worktrees of different agents or machines never share the memory.
func (state *worktreeSweepState) logAgentKeepOnce(own store.AgentWorktree, err error) {
	key := "agent\x00" + own.AgentID + "\x00" + own.MachineID + "\x00" + own.Name + "\x00" + err.Error()
	state.logKeepOnce(key, "agent worktree sweep %s: %v", own.Name, err)
}

// logClosedRoomKeepOnce logs one closed room's worktree keep — a guard skip in the sweep or the re-check — the first time
// this server run sees that (worktree, reason) pair and stays quiet for the pair afterwards. The sweep and the re-check
// share the key (the room, machine and path identity plus the reason text), so the same (worktree, reason) is logged once
// across both, while a changed reason or another worktree is logged again.
func (state *worktreeSweepState) logClosedRoomKeepOnce(item store.RoomWorktreeInstance, stage string, err error) {
	key := "room\x00" + item.RoomID + "\x00" + item.MachineID + "\x00" + item.Path + "\x00" + err.Error()
	state.logKeepOnce(key, "%s %s: %v", stage, item.RoomID, err)
}

// logKeepOnce logs the line behind key the first time this server run sees that (worktree, reason) pair; the shared memory
// behind it is bounded by keepLogCap.
func (state *worktreeSweepState) logKeepOnce(key, format string, args ...any) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.loggedKeeps == nil {
		state.loggedKeeps = map[string]bool{}
	}
	if state.loggedKeeps[key] {
		return
	}
	if len(state.loggedKeeps) >= keepLogCap {
		state.loggedKeeps = map[string]bool{}
	}
	state.loggedKeeps[key] = true
	log.Printf(format, args...)
}

// sweepAgentError reports one agent's removal error at most once per server run, with the error text in the key so an agent
// whose failure changes its cause can be reported again; the log line stays every time.
func (state *worktreeSweepState) sweepAgentError(ctx context.Context, agentID string, err error) {
	log.Printf("agent worktree sweep %s: %v", agentID, err)
	text := err.Error()
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.reportedErrors == nil {
		state.reportedErrors = map[string]bool{}
	}
	key := "agent\x00" + agentID + "\x00" + text
	if state.reportedErrors[key] {
		return
	}
	state.reportedErrors[key] = true
	telemetry.ReportErrorWithTags(ctx, "dispatcher", fmt.Errorf("agent worktree sweep: %w", err), map[string]string{"agent_id": agentID})
}

// sweepStoppedAgentWorktrees removes the own worktrees of fully stopped agents (desired and observed 'stopped') the way the
// close sweep removes a closed room's worktree, whatever state the agent's room is in: no active agent checkout or queued or
// running command uses the worktree, the removal can prove it clean under the closed-room keep rules (aimebu's own runtime
// files and reserved .aimebu/tmp content and the reclaimable build directories do not keep it), and the branch's merge state is
// not a gate — the branch is kept under its own name, and a later spawn naming the same slug makes the worktree from it
// again (a resume after a removal lands the agent on its room's checkout, it does not re-create the worktree). The room's own live
// records still hold the removal the same way: the guard question names the worktree as the operation's room and the owning
// room as the allowed room, so the agent's own room and agent records do not count as a conflicting owner, while a supervisor
// that predates worktree_allowed_room echoes only the room_id — the worktree's name — and its question exempts nothing, failing
// closed with the row kept. Each pass starts
// after the (agent, machine) pair the previous pass ended on and wraps around, so a row that stays in place on purpose never
// starves the later ones. A machine that cannot be asked, and anything the removal would keep, are left for a later pass — or
// for the owner's hand, as before.
func (s *Server) sweepStoppedAgentWorktrees(ctx context.Context) {
	s.sweepStoppedAgentWorktreesN(ctx, closedWorktreeSweepLimit)
}

// sweepStoppedAgentWorktreesN is sweepStoppedAgentWorktrees with the per-pass limit named: the rotation test drives it with a
// limit of 2, the dispatcher's pass with the real one.
func (s *Server) sweepStoppedAgentWorktreesN(ctx context.Context, limit int) {
	state := s.worktreeSweep()
	state.mu.Lock()
	after, afterMachine := state.afterAgentID, state.afterAgentMachineID
	state.mu.Unlock()
	items, err := s.Store.StoppedAgentWorktrees(ctx, after, afterMachine, limit)
	if err != nil {
		log.Printf("agent worktree sweep: %v", err)
		telemetry.ReportError(ctx, "dispatcher", fmt.Errorf("agent worktree sweep: %w", err))
		return
	}
	// The same cursor rule as the room sweep: advance to the last pair this pass offered, whatever became of it, and reset
	// once a pass came back with fewer candidates than the limit after the cursor had moved (the rotation is complete).
	state.mu.Lock()
	if len(items) == 0 || len(items) < limit && after != "" {
		state.afterAgentID, state.afterAgentMachineID = "", ""
	} else if len(items) > 0 {
		state.afterAgentID, state.afterAgentMachineID = items[len(items)-1].AgentID, items[len(items)-1].MachineID
	}
	state.mu.Unlock()
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		if item.InUse {
			continue // a stopped agent whose stop has not been observed yet, or another checkout at the path: the next rotation asks again
		}
		// The same lock a start holds from making the worktree through recording it, and a manual removal holds: taken and
		// released per row, so one slow row never holds the whole pass.
		unlock := s.lockAgentWorktree(item.Name)
		own, found, err := s.Store.AgentWorktreeOf(ctx, item.AgentID)
		if err != nil || !found || own.State == "removed" || own.Name != item.Name {
			unlock()
			continue // the row moved while the page was in flight; the next rotation asks again
		}
		s.sweepOneAgentWorktree(ctx, state, own)
		unlock()
	}
}

// agentSweepDetachSeam, when set, runs between a sweep removal that answered removed and the detach that sends the agent back
// to its room's checkout: a test injects the concurrent start of the agent here, the window where the folder is already gone
// but the row is not yet detached. Nil in production.
var agentSweepDetachSeam func(agentID string)

// errNoDetachDestination says why a reviewer's own worktree is not removed: its room has no worktree on disk and the project
// could hold worktrees, so the only place to send the reviewer is the project's main checkout, and an agent sent there stays
// there for good.
var errNoDetachDestination = errors.New("the room has no worktree on disk and the project could hold worktrees: removing the reviewer's own worktree would leave it in the project's main checkout")

// sweepOneAgentWorktree removes one re-read agent worktree row: it resolves the machine and the project from the fresh row, asks
// the removal by the closed-room rules, and on a removed answer sends the agent back to its room's checkout. On detach
// ErrConflict — the agent was started while its folder was being taken away — nothing is written: the row stays exactly as it
// was, never marked removed, and once the agent is stopped again the next pass completes the removal of the missing path and the
// detach. Every path out releases the caller's worktree lock.
func (s *Server) sweepOneAgentWorktree(ctx context.Context, state *worktreeSweepState, own store.AgentWorktree) {
	room, err := s.Store.RoomByID(ctx, own.RoomID)
	if err != nil {
		state.sweepAgentError(ctx, own.AgentID, err)
		return
	}
	machine, err := s.Store.MachineByID(ctx, own.MachineID)
	if err != nil || machine.RevokedAt.Valid {
		return
	}
	root, err := s.selectedMachinePath(ctx, room.ProjectID, machine)
	if err != nil {
		return
	}
	// Where the agent goes when its worktree is gone is decided before the folder is taken away: a removal without a sound
	// destination is not started at all, so no pass ever leaves the agent seated in the project's main checkout.
	roomPath, sound, pathErr := s.existingCheckoutPath(ctx, room, machine)
	if pathErr != nil {
		state.sweepAgentError(ctx, own.AgentID, pathErr)
		return
	}
	if !sound {
		if reviewer, revErr := s.agentIsReviewer(ctx, own.AgentID); revErr == nil && reviewer {
			// Where the reviewer may share the project folder — the project's worktree mode off, a folder that cannot hold
			// a worktree, or a supervisor that predates worktree support — the folder is a sound destination and the sweep
			// goes ahead; where the project could hold worktrees the reviewer never lands in the main checkout.
			if allowed, _ := s.reviewerSharedCheckoutAllowed(ctx, room, machine); !allowed {
				// The row and the folder stay as they are, and the rotation offers the pair again (a room whose worktree comes
				// back — a reopen — gives the next pass its destination); the owner's ways out are in the error's text.
				state.logAgentKeepOnce(own, errNoDetachDestination)
				return
			}
		}
	}
	reclaimable, err := s.Store.ProjectReclaimableBuildDirs(ctx, room.ProjectID)
	if err != nil {
		return
	}
	result, err := s.machineWorktreeOpBase(ctx, machine, root, own.Name, own.BaseRef, own.BaseCommit, "remove", false, reclaimable, own.RoomID)
	if err != nil {
		// A removal that preserved the worktree may still have reclaimed part of the build output before it stopped: what
		// was removed and what stayed still reach the log, so the partial answer is not lost to the error answer.
		if len(result.Reclaimed) > 0 {
			s.logReclaimedBuildDirs(ctx, room.ProjectID, "build output in preserved worktree of stopped agent "+own.Name, "schedule", result.Reclaimed)
		}
		for _, issue := range result.CleanupIssues {
			log.Printf("agent worktree sweep %s: reclaim kept %s (%s: %s)", own.Name, issue.Path, issue.Code, issue.Message)
		}
		if errors.Is(err, errWorktreeUnsupported) || errors.Is(err, errWorktreeCleanupGuard) || errors.Is(err, ErrMachineUnavailable) || errors.Is(err, ErrSlowMachine) {
			return
		}
		// A guard skip on a clean worktree (a queued or running command inside, another owner) is as expected as a refusal:
		// the row stays as it was, with no record, and the rotation offers the pair again after it wraps.
		if guardSkip(err) {
			// The same log-once rule as a refusal: the rotation offers the pair again after it wraps, and a skip that recurs
			// every pass would repeat the same line for ever.
			state.logAgentKeepOnce(own, err)
			return
		}
		// A refusal that says the worktree is not provably safe to remove is an expected keep: it is recorded as the agent
		// worktree's state, so the row leaves the ready rotation until the hourly re-check asks again, and nothing goes to
		// telemetry — one issue per agent for one expected cause would be noise. The re-check asks the same refusal again
		// every hour, so the log line is kept to one per (worktree, reason) per server run.
		if refusal := removalRefusal(err); refusal != nil {
			state.logAgentKeepOnce(own, err)
			if recordErr := s.Store.SetAgentWorktreeState(ctx, own.AgentID, "preserved"); recordErr != nil {
				state.sweepAgentError(ctx, own.AgentID, recordErr)
			}
			return
		}
		state.sweepAgentError(ctx, own.AgentID, err)
		return
	}
	if len(result.Reclaimed) > 0 {
		s.logReclaimedBuildDirs(ctx, room.ProjectID, "build output in preserved worktree of stopped agent "+own.Name, "schedule", result.Reclaimed)
	}
	for _, issue := range result.CleanupIssues {
		log.Printf("agent worktree sweep %s: reclaim kept %s (%s: %s)", own.Name, issue.Path, issue.Code, issue.Message)
	}
	if result.State != "removed" {
		if err := s.Store.SetAgentWorktreeState(ctx, own.AgentID, result.State); err != nil {
			state.sweepAgentError(ctx, own.AgentID, err)
		}
		return
	}
	// The agent goes back to its room's checkout, so no way of starting it ever goes to the folder that is gone.
	if agentSweepDetachSeam != nil {
		agentSweepDetachSeam(own.AgentID)
	}
	if pathErr = s.Store.DetachAgentWorktree(ctx, own.AgentID, own.MachineID, roomPath); errors.Is(pathErr, store.ErrConflict) {
		// The agent was started while its folder was being taken away: the row stays exactly as it was — never marked
		// removed — and once it is stopped again the next pass completes the removal of the missing path and the detach.
		log.Printf("agent worktree sweep %s: the agent was started while its worktree was being removed; the next pass completes the detach", own.Name)
		return
	}
	if pathErr != nil {
		state.sweepAgentError(ctx, own.AgentID, pathErr)
	}
}

// recheckPreservedAgentWorktrees offers the preserved own worktrees of fully stopped agents (a refusal's keep, or one a
// person's manual removal recorded) to the removal again, on the hourly cadence beside the preserved room rows and on their
// own cursor over (agent, machine): a keep that has cleared reaches the ordinary removal instead of waiting for a person for
// ever. It reports nothing to telemetry: a refusal is an expected answer, and a real failure here is one the next pass of the
// ready sweep reports when the row leaves the keep.
func (s *Server) recheckPreservedAgentWorktrees(ctx context.Context) {
	s.recheckPreservedAgentWorktreesN(ctx, preservedWorktreeRecheckLimit)
}

// recheckPreservedAgentWorktreesN is recheckPreservedAgentWorktrees with the per-run limit named for tests.
func (s *Server) recheckPreservedAgentWorktreesN(ctx context.Context, limit int) {
	state := s.worktreeSweep()
	state.mu.Lock()
	afterAgent, afterMachine := state.preservedAfterAgent, state.preservedAfterAgentM
	state.mu.Unlock()
	items, err := s.Store.PreservedStoppedAgentWorktrees(ctx, afterAgent, afterMachine, limit)
	if err != nil {
		log.Printf("agent worktree re-check: %v", err)
		return
	}
	if len(items) == 0 && (afterAgent != "" || afterMachine != "") {
		// The cursor reached the end of the preserved rows: start the next rotation at the beginning.
		state.mu.Lock()
		state.preservedAfterAgent, state.preservedAfterAgentM = "", ""
		state.mu.Unlock()
		afterAgent, afterMachine = "", ""
		items, err = s.Store.PreservedStoppedAgentWorktrees(ctx, "", "", limit)
		if err != nil {
			log.Printf("agent worktree re-check: %v", err)
			return
		}
	}
	if len(items) > 0 {
		state.mu.Lock()
		if len(items) < limit {
			state.preservedAfterAgent, state.preservedAfterAgentM = "", ""
		} else {
			last := items[len(items)-1]
			state.preservedAfterAgent, state.preservedAfterAgentM = last.AgentID, last.MachineID
		}
		state.mu.Unlock()
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		if item.InUse {
			continue // a checkout an agent still holds is not the person's to clean, and the removal would keep it anyway
		}
		unlock := s.lockAgentWorktree(item.Name)
		own, found, err := s.Store.AgentWorktreeOf(ctx, item.AgentID)
		if err != nil || !found || own.State != "preserved" || own.Name != item.Name {
			unlock()
			continue // the row moved while the page was in flight; the next rotation asks again
		}
		s.sweepOneAgentWorktree(ctx, state, own)
		unlock()
	}
}

func worktreeError(w http.ResponseWriter, err error) {
	var gitErr *worktree.Error
	if errors.As(err, &gitErr) {
		apiError(w, 409, gitErr.Code, gitErr.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "not_found", "room or machine not found")
		return
	}
	if errors.Is(err, store.ErrInvalidTransition) {
		apiError(w, 409, "invalid_transition", "room is not open or is not a task room")
		return
	}
	if errors.Is(err, errMachineNotAdmitted) {
		apiError(w, 403, "machine_not_admitted", err.Error())
		return
	}
	if errors.Is(err, store.ErrMachineScope) {
		apiError(w, 409, "machine_scope", err.Error())
		return
	}
	if errors.Is(err, store.ErrForbidden) {
		apiError(w, 403, "forbidden", "not allowed to manage this room worktree")
		return
	}
	if errors.Is(err, errWorktreeUnsupported) {
		apiError(w, 409, "supervisor_update_needed", "this machine's supervisor cannot manage worktrees; update it and retry")
		return
	}
	if errors.Is(err, errWorktreeScratchUnsupported) || errors.Is(err, errWorktreeCleanupGuard) {
		apiError(w, 409, "supervisor_update_needed", err.Error())
		return
	}
	if errors.Is(err, ErrMachineUnavailable) || errors.Is(err, ErrSlowMachine) {
		apiError(w, 503, "machine_unavailable", "the supervisor could not answer the worktree operation; reconnect it and retry")
		return
	}
	// SQLite failures are internal; path checks, git commands and request
	// cancellation remain fixable worktree errors with their useful message.
	var databaseError interface{ Code() int }
	if errors.As(err, &databaseError) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, sql.ErrTxDone) {
		fail(w, fmt.Errorf("worktree operation: %w", err))
		return
	}
	apiError(w, 409, "worktree_failed", fmt.Sprint(err))
}
