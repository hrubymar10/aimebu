package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// An archived project is read-only: every change a person makes to it, its rooms, its agents and its Inbox is refused with 409
// project_archived, whatever the route. These are the few changes that stay possible (reopening and deleting it, reading a room or marking it unread, a
// person's own notification preference, leaving a chat between agents, stopping or pausing an agent, resolving a recovery or a failed delivery, and taking a worktree
// away so that the project can be deleted). Starting an agent is refused inside the store; a recovery decision there can only abandon,
// and ends with the agent stopped.
func archivedAllows(method, path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) == 4 && parts[1] == "projects" && method == http.MethodPost && (parts[3] == "reopen" || parts[3] == "archive"):
		return true
	case len(parts) == 3 && parts[1] == "projects" && method == http.MethodDelete:
		return true
	case len(parts) == 4 && parts[1] == "agents" && parts[3] == "control" && method == http.MethodPost:
		// Stopping and pausing an agent change no content; the store refuses starting one.
		return true
	case len(parts) == 4 && parts[1] == "inbox" && method == http.MethodPost && (parts[3] == "decision" || parts[3] == "dismiss"):
		// What resolves a problem that was already there (a recovery decision, a failed delivery) is how a stuck agent is freed so the
		// project can be deleted; the closed gate keeps anything from running meanwhile.
		return true
	case len(parts) == 4 && parts[1] == "rooms" && (((parts[3] == "read" || parts[3] == "unread") && method == http.MethodPost) || (parts[3] == "leave" && method == http.MethodPost) || (parts[3] == "preferences" && method == http.MethodPatch) || (parts[3] == "worktree" && method == http.MethodDelete)):
		return true
	}
	return false
}

// archivedGuard refuses a change to an archived project. It reads the id of the room, project, agent, inbox item or message from the
// path (the routes that reach a project all have that shape) and asks whether its project is archived; anything else passes.
func (s *Server) archivedGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions || !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 {
			next.ServeHTTP(w, r)
			return
		}
		kind := map[string]string{"projects": "project", "rooms": "room", "agents": "agent", "inbox": "inbox", "messages": "message"}[parts[1]]
		if kind == "" || archivedAllows(r.Method, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// Whoever may write to the project at all (a member, the instance owner, an admin) is refused with the archive named; anyone else
		// gets what the route itself would answer for an object they cannot see, so an id does not reveal anything.
		s.Auth.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, signed *http.Request) {
			if archived, err := s.Store.ArchivedScope(signed.Context(), userID(signed), kind, parts[2]); err == nil && archived {
				apiError(w, 409, "project_archived", "this project is archived and read-only; reopen it to change anything")
				return
			}
			next.ServeHTTP(w, r)
		})).ServeHTTP(w, r)
	})
}

// POST /api/projects/{project}/archive: the project's owner or an admin (who need not be a member) makes the project read-only and stops
// its agents. An agent that cannot be stopped (its execution is unknown until a recovery decision) is listed in stop_failed and left.
func (s *Server) archiveProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("project")
	if allowed, _ := s.projectOwnerOrAdmin(w, r, id); !allowed {
		return
	}
	controls, failures, err := s.Store.ArchiveProject(r.Context(), id, userID(r))
	if err != nil {
		s.projectLifecycleError(w, err)
		return
	}
	s.sendRoomControls(r.Context(), controls)
	project, err := s.Store.ProjectByID(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	s.pushDiskWatchConfigAll(r.Context())
	view := projectView(project)
	view["stop_failed"] = failures
	if failures == nil {
		view["stop_failed"] = []store.ArchiveFailure{}
	}
	writeJSON(w, 200, view)
}

// POST /api/projects/{project}/reopen: lifts the archive. Agents and schedules stay off until a person starts them again.
func (s *Server) reopenProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("project")
	if allowed, _ := s.projectOwnerOrAdmin(w, r, id); !allowed {
		return
	}
	if err := s.Store.ReopenProject(r.Context(), id, userID(r)); err != nil {
		s.projectLifecycleError(w, err)
		return
	}
	s.pushDiskWatchConfigAll(r.Context())
	s.projectState(w, r, id)
}

// How long a project's Delete waits for the stops its own archive asked for, and how often it looks; a test shortens the wait.
const (
	deleteProjectStopWait = 30 * time.Second
	deleteProjectStopPoll = 250 * time.Millisecond
)

// DELETE /api/projects/{project} {name}: the project's owner or an admin archives
// a live project, waits for the agents it stopped to report their stops, and deletes it. The body names the project, as the person typed
// it to confirm.
//
// A stop applied by a machine is what the deletion needs; the control reaches a connected machine at once, and the wait covers one that
// is slow to report. It is a wait rather than a state of its own on purpose: the deletion is one transaction, so an unfinished wait leaves
// the project archived and whole, never half-removed, and a server that restarts during the wait has nothing to reconcile (the person
// deletes it again). The wait is not tied to the request: a closed tab or a proxy that gave up must not leave the project archived with a
// stop already applied.
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("project")
	if allowed, _ := s.projectOwnerOrAdmin(w, r, id); !allowed {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	project, err := s.Store.ProjectByID(r.Context(), id)
	if err != nil {
		s.projectLifecycleError(w, err)
		return
	}
	if req.Name != project.Name {
		s.projectLifecycleError(w, store.ErrProjectNameMismatch)
		return
	}
	if project.ArchivedAt == "" {
		controls, _, err := s.Store.ArchiveProject(r.Context(), id, userID(r))
		if err != nil {
			s.projectLifecycleError(w, err)
			return
		}
		s.sendRoomControls(r.Context(), controls)
	}
	base := context.WithoutCancel(r.Context())
	ctx, cancel := context.WithTimeout(base, s.deleteStopWait())
	defer cancel()
	pending, err := s.waitForProjectStops(ctx, id)
	if err != nil {
		s.projectLifecycleError(w, err)
		return
	}
	if len(pending) > 0 {
		s.projectDeleteWaitsOnStops(w, pending)
		return
	}
	// The deletion gets its own time: the wait's budget may be spent, or a client
	// may have given up, and neither may leave the project archived with every
	// stop applied.
	if err := s.Store.DeleteProject(base, id, req.Name, userID(r)); err != nil {
		var stops *store.StopPendingError
		if errors.As(err, &stops) {
			s.projectDeleteWaitsOnStops(w, stops.Stops)
			return
		}
		s.projectLifecycleError(w, err)
		return
	}
	s.pushDiskWatchConfigAll(base)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteStopWait() time.Duration {
	if s.ProjectStopWait <= 0 {
		return deleteProjectStopWait
	}
	return s.ProjectStopWait
}

// waitForProjectStops waits until no agent's stop is outstanding, and gives up after the wait with whatever is still pending, so the
// answer can name it: a stop that lands while the request waits is never refused for being late. A stop whose machine has no live
// connection cannot arrive while the request waits — the machine is told again when it reconnects — so that answer comes at once.
func (s *Server) waitForProjectStops(ctx context.Context, projectID string) ([]store.PendingStop, error) {
	deadline := time.Now().Add(s.deleteStopWait())
	var pending []store.PendingStop
	for {
		stops, err := s.Store.ProjectPendingStops(ctx, projectID)
		if err != nil {
			if ctx.Err() != nil {
				return pending, nil
			}
			return nil, err
		}
		pending = stops
		if len(pending) == 0 || !time.Now().Before(deadline) {
			return pending, nil
		}
		if !s.aStopMachineIsConnected(pending) {
			return pending, nil
		}
		select {
		case <-ctx.Done():
			return pending, nil
		case <-time.After(deleteProjectStopPoll):
		}
	}
}

// aStopMachineIsConnected reports whether some pending stop's machine has a live connection (current or retiring) that could still apply
// it while the request waits: an offline machine cannot apply a stop, so waiting for its report only delays the answer the person
// needs before they bring the machine back or revoke it.
func (s *Server) aStopMachineIsConnected(pending []store.PendingStop) bool {
	for _, stop := range pending {
		if len(s.machineConnections(stop.MachineID)) > 0 {
			return true
		}
	}
	return false
}

// projectDeleteWaitsOnStops answers a delete that a stop holds: the project stays archived and whole, and the person is told which agents
// and machines it waits on where the button was pressed.
func (s *Server) projectDeleteWaitsOnStops(w http.ResponseWriter, pending []store.PendingStop) {
	writeJSON(w, http.StatusConflict, map[string]any{"error": "project_busy", "message": pendingStopsMessage(pending), "pending": pending})
}

// pendingStopsMessage names the agents whose stop a deletion waits on and the machines that must apply it.
func pendingStopsMessage(pending []store.PendingStop) string {
	agents, machines := make([]string, 0, len(pending)), []string{}
	for _, stop := range pending {
		agents = append(agents, stop.AgentSlug)
		if !containsString(machines, stop.Machine) {
			machines = append(machines, stop.Machine)
		}
	}
	verb, pronoun, them := "has", "its", "it"
	if len(pending) > 1 {
		verb, pronoun, them = "have", "their", "them"
	}
	return fmt.Sprintf("the project stays archived: %s on %s %s not reported %s stop to the server yet, so the machine may still be running %s. Bring the machine online or revoke it, then try again.",
		joinWords(agents), joinWords(machines), verb, pronoun, them)
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// joinWords words a list the way a sentence does: "a", "a and b", "a, b and c".
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

func (s *Server) projectState(w http.ResponseWriter, r *http.Request, id string) {
	project, err := s.Store.ProjectByID(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, projectView(project))
}

func (s *Server) projectLifecycleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		apiError(w, 404, "not_found", "no such project")
	case errors.Is(err, store.ErrProjectNotArchived):
		apiError(w, 409, "project_not_archived", "archive the project before deleting it")
	case errors.Is(err, store.ErrProjectBusy):
		var pending *store.StopPendingError
		if errors.As(err, &pending) {
			s.projectDeleteWaitsOnStops(w, pending.Stops)
			return
		}
		apiError(w, 409, "project_busy", "an agent may still be running or a worktree is still live: stop the agents (abandon a waiting recovery item in the Inbox), bring the machine of an agent that has not reported stopping online or revoke it, and remove the worktrees first")
	case errors.Is(err, store.ErrProjectNameMismatch):
		apiError(w, 400, "invalid_request", "name must be the project's name")
	case errors.Is(err, store.ErrProjectArchived):
		apiError(w, 409, "project_archived", "this project is archived and read-only; reopen it to change anything")
	default:
		fail(w, err)
	}
}

// systemProjectGuard answers every route that names the reserved project of chats between agents as for a project that does not exist, so no
// route can archive, rename, delete, read or give people access to it. (The store refuses the same things on its own.)
func (s *Server) systemProjectGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) >= 3 && parts[0] == "api" && parts[1] == "projects" && parts[2] == store.AgentDMProjectID {
			apiError(w, http.StatusNotFound, "not_found", "no such project")
			return
		}
		next.ServeHTTP(w, r)
	})
}
