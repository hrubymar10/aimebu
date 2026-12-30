package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (s *Server) closeRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("room")
	room, err := s.Store.RoomByID(r.Context(), roomID)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.projectAccess(w, r, room.ProjectID) {
		return
	}
	var req struct {
		LifecycleRev int64 `json:"lifecycle_rev"`
		Cascade      bool  `json:"cascade"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if roomKindIsRouting(room) {
		// A routing room closes its dispatcher pair in one transaction (F3);
		// the last dispatcher refusal names the remedy before anything changes.
		closed, err := s.Store.CloseDispatcherPairForRoom(r.Context(), roomID, userID(r), req.LifecycleRev)
		if err != nil {
			roomLifecycleError(w, err)
			return
		}
		s.sendRoomControls(r.Context(), closed.Controls)
		writeJSON(w, http.StatusAccepted, closed.Room)
		return
	}
	if room.TeamFlowRoomKey != "" && room.Kind != "home" {
		roomLifecycleError(w, store.ErrFlowRoom)
		return
	}
	// The person close route keeps the same lead_home_room guard as the room
	// close tool: an active lead or dispatcher whose home this is cannot be
	// resumed after the room closes. Routing rooms already went through their
	// pair close above.
	if room.Kind != "dm" {
		rows, err := s.Store.RoomCloseHomeSlugs(r.Context(), room)
		if err != nil {
			fail(w, err)
			return
		}
		if len(rows) > 0 {
			roomLifecycleError(w, &store.LeadHomeRoomError{Slugs: rows})
			return
		}
	}
	room, controls, err := s.Store.BeginRoomClose(r.Context(), roomID, userID(r), req.LifecycleRev, req.Cascade)
	if err != nil {
		roomLifecycleError(w, err)
		return
	}
	s.sendRoomControls(r.Context(), controls)
	writeJSON(w, http.StatusAccepted, room)
}

func (s *Server) reopenRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("room")
	room, err := s.Store.RoomByID(r.Context(), roomID)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.projectAccess(w, r, room.ProjectID) {
		return
	}
	var req struct {
		LifecycleRev int64 `json:"lifecycle_rev"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	room, err = s.Store.ReopenRoom(r.Context(), roomID, userID(r), req.LifecycleRev)
	if err != nil {
		roomLifecycleError(w, err)
		return
	}
	if item, found, err := s.Store.RoomWorktree(r.Context(), roomID, ""); err == nil && found {
		host, hostErr := s.Store.HostMachine(r.Context())
		if hostErr == nil {
			item, hostErr = s.ensureRoomWorktree(r.Context(), room, host, item.BaseRef)
		}
		if hostErr != nil {
			item.State, item.Reason = "failed", hostErr.Error()
		}
		room.Worktree = &item
	}
	writeJSON(w, http.StatusOK, room)
}

func roomLifecycleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrHomeRoom):
		apiError(w, 409, "home_room", "project home room cannot be closed")
	case errors.Is(err, store.ErrFlowRoom):
		apiError(w, 409, "flow_room", "the team flow's general and advice rooms cannot be closed; a routing room closes through its dispatcher pair")
	case errors.Is(err, store.ErrLastDispatcher):
		apiError(w, 409, "last_dispatcher", err.Error())
	case errors.Is(err, store.ErrRoutingRoomExists):
		apiError(w, 409, "routing_room_exists", "this project already has an open routing room with that name")
	case errors.As(err, new(*store.LeadHomeRoomError)):
		var leadHome *store.LeadHomeRoomError
		_ = errors.As(err, &leadHome)
		apiError(w, 409, "lead_home_room", leadHome.Error())
	case errors.As(err, new(*store.RoomAgentsBusyError)):
		var busy *store.RoomAgentsBusyError
		_ = errors.As(err, &busy)
		writeJSON(w, http.StatusConflict, map[string]any{"error": "room_agents_busy", "message": busy.Error(), "workers": busy.Workers})
	case errors.Is(err, store.ErrTrackClosed):
		apiError(w, 409, "track_closed", "this dispatcher's track was closed; it cannot be resumed")
	case errors.Is(err, store.ErrOpenChildren):
		apiError(w, 409, "open_children", "close child rooms first or confirm cascade")
	case errors.Is(err, store.ErrStaleRev):
		// The store carries the room's current lifecycle_rev in the error (read in the same transaction
		// that refused the stale one), so the 409 hands the caller the revision to retry with.
		body := map[string]any{"error": "stale_rev", "message": "room lifecycle revision changed"}
		var stale *store.StaleRoomRevError
		if errors.As(err, &stale) {
			body["lifecycle_rev"] = stale.Rev
		}
		writeJSON(w, http.StatusConflict, body)
	case errors.Is(err, store.ErrInvalidTransition):
		apiError(w, 409, "invalid_transition", "room state disallows this operation")
	default:
		fail(w, err)
	}
}

// sendRoomControls mirrors the normal agent-control route. It is also used
// by the dispatcher as closure advances after an HTTP request or restart.
func (s *Server) sendRoomControls(ctx context.Context, controls []store.AgentCard) {
	for _, control := range controls {
		card := control
		if card.MachineID == "" {
			if fetched, err := s.Store.AgentCardByID(ctx, control.ID); err == nil {
				card = fetched
			} else if machineID, err := s.Store.AgentMachineID(ctx, control.ID); err == nil {
				card.MachineID = machineID
			} else {
				continue
			}
		}
		_ = s.sendMachineControl(card.MachineID, protocol.Frame{V: protocol.Version, Type: protocol.Control, AgentID: control.ID,
			Generation: control.Generation, DesiredRev: control.DesiredRev, DesiredState: control.Desired})
		if control.Desired != "stopped" {
			// The remote-machines guard applies to the spawn a scope resume would send, like the agent-control route.
			if machine, err := s.machineForDispatchAllowed(card.MachineID); err == nil {
				if pending, ok, err := s.Store.PendingSpawnByID(ctx, control.ID); err == nil && ok {
					_ = s.sendPendingSpawn(ctx, machine, pending)
				}
			}
		}
	}
}

// archiveRoomForDeletion starts the ordinary close and advances it once. A
// running turn may keep the room closing; the caller then gets the same
// not-closed conflict as an explicit archive followed by delete.
func (s *Server) archiveRoomForDeletion(ctx context.Context, room store.Room, actor string) (store.Room, error) {
	if room.Lifecycle == "open" {
		var closed store.Room
		var controls []store.AgentCard
		var err error
		if room.Kind == "dm" {
			closed, controls, err = s.Store.BeginDMCloseForDeletion(ctx, room.ID, actor, room.LifecycleRev)
		} else {
			closed, controls, err = s.Store.BeginRoomClose(ctx, room.ID, actor, room.LifecycleRev, false)
		}
		if err != nil {
			return room, err
		}
		room = closed
		s.sendRoomControls(ctx, controls)
	}
	if room.Lifecycle == "closing" {
		controls, _, err := s.Store.AdvanceRoomClosures(ctx, store.RoomCloseGrace)
		if err != nil {
			return room, err
		}
		s.sendRoomControls(ctx, controls)
		room, err = s.Store.RoomByID(ctx, room.ID)
		if err != nil {
			return room, err
		}
	}
	if room.Lifecycle != "closed" {
		return room, store.ErrRoomNotClosed
	}
	return room, nil
}

// DELETE /api/rooms/{room}: archive a live room and remove it when its close
// can finish immediately.
func (s *Server) removeRoom(w http.ResponseWriter, r *http.Request) {
	room, err := s.Store.RoomByID(r.Context(), r.PathValue("room"))
	if err != nil {
		fail(w, err)
		return
	}
	if room.Kind == "dm" {
		allowed, err := s.Store.DMRemovalAllowed(r.Context(), room.ID, userID(r))
		if err != nil {
			fail(w, err)
			return
		}
		if !allowed {
			apiError(w, 403, "forbidden", "current project member and chat member, administrator, or agent project owner required")
			return
		}
	} else {
		if !s.projectAccess(w, r, room.ProjectID) {
			return
		}
		role, err := s.Store.UserProjectRole(r.Context(), userID(r), room.ProjectID)
		if err != nil {
			userError(w, err)
			return
		}
		if role != "owner" {
			apiError(w, 403, "forbidden", "project owner required")
			return
		}
	}
	if room.Kind == "home" {
		s.roomRemoveError(w, r.Context(), room, store.ErrHomeRoom)
		return
	}
	if roomKindIsRouting(room) || room.TeamFlowRoomKey != "" {
		// Flow rooms are closed or paired through their own paths, never
		// removed as ordinary task rooms; routing history is always kept.
		s.roomRemoveError(w, r.Context(), room, store.ErrFlowRoom)
		return
	}
	room, err = s.archiveRoomForDeletion(r.Context(), room, userID(r))
	if err != nil {
		s.roomRemoveError(w, r.Context(), room, err)
		return
	}
	if err := s.Store.RemoveRoom(r.Context(), room.ID); err != nil {
		s.roomRemoveError(w, r.Context(), room, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) roomRemoveError(w http.ResponseWriter, ctx context.Context, room store.Room, err error) {
	switch {
	case errors.Is(err, store.ErrHomeRoom):
		apiError(w, 409, "home_room", "project home room cannot be removed")
	case errors.Is(err, store.ErrRoomNotClosed):
		// A closing room answers when its grace period ends, which is the
		// earliest a repeated delete can find the room closed and remove it.
		if room.Lifecycle == "closing" {
			if seconds, retryErr := s.Store.RoomCloseRetryAfter(ctx, room.ID, store.RoomCloseGrace); retryErr == nil {
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
				writeJSON(w, http.StatusConflict, map[string]any{"error": "room_not_closed",
					"message":         fmt.Sprintf("room archive is still in progress; retry in %d s", seconds),
					"retry_after_sec": seconds})
				return
			}
		}
		apiError(w, 409, "room_not_closed", "room archive is still in progress; retry when it closes")
	case errors.Is(err, store.ErrOpenChildren):
		apiError(w, 409, "has_children", "remove the child rooms first")
	case errors.Is(err, store.ErrRoomNotRemovable):
		apiError(w, 409, "room_not_removable", "rooms with a live worktree cannot be removed")
	case errors.Is(err, store.ErrFlowRoom):
		apiError(w, 409, "flow_room", "a flow room is closed with its team flow and its history is kept; it cannot be removed")
	case errors.Is(err, store.ErrStaleRev), errors.Is(err, store.ErrInvalidTransition):
		roomLifecycleError(w, err)
	default:
		fail(w, err)
	}
}

// roomKindIsRouting says whether a room is a routing room: its stored flow
// key is routing or routing-*. A task room titled "routing" or routing-<name>
// without that key is an ordinary task room.
func roomKindIsRouting(room store.Room) bool {
	return room.TeamFlowRoomKey == "routing" || strings.HasPrefix(room.TeamFlowRoomKey, "routing-")
}
