package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The spawn refuses to seat an agent in the project's main checkout where a worktree could be held; no activation path may
// put one back there either. These tests cover the two activation handlers: a person's control resume
// (POST /api/agents/{id}/control) and a lead's resume_agent (POST /api/agent/agents/{id}/resume).

func resumeRefusalFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	return f
}

// seatInMainCheckout records the toolbox checkout as the project's main checkout, the state a sweep leaves an agent in when
// its sound destinations are gone. It runs after the agent exists, because createToolAgentNamed's INSERT OR IGNORE would
// otherwise recreate the row with the toolbox path.
func seatInMainCheckout(t *testing.T, f *fixture) {
	t.Helper()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, filepath.ToSlash(f.project.Folder))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func controlDesired(t *testing.T, f *fixture, agentID, desired string, rev int64) (int, map[string]any) {
	t.Helper()
	resp := f.request(http.MethodPost, "/api/agents/"+agentID+"/control", map[string]any{"desired": desired, "rev": rev}, true)
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// stopViaControl parks the agent with a person's control stop, so the resume under test is a real stopped-to-active transition.
func stopViaControl(t *testing.T, f *fixture, agentID string, rev int64) {
	t.Helper()
	status, body := controlDesired(t, f, agentID, "stopped", rev)
	if status != http.StatusOK {
		t.Fatalf("stop for the resume test: %d %v", status, body)
	}
}

func toolResume(t *testing.T, f *fixture, leadKey, agentID, key string) (int, map[string]any) {
	t.Helper()
	resp := f.toolPost(t, "/api/agent/agents/"+agentID+"/resume", leadKey, key, map[string]string{})
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// A reviewer whose checkout is the project's main checkout, in a project that can hold worktrees, is refused on the person's
// control resume: the spawn would not have seated it there, and a resume must not run it there either.
func TestAControlResumeOfAReviewerInTheMainCheckoutIsRefused(t *testing.T) {
	t.Parallel()
	f := resumeRefusalFixture(t)
	reviewer, _ := f.createToolAgentNamed(t, "role_reviewer_default", "resumerev")
	seatInMainCheckout(t, f)
	stopViaControl(t, f, reviewer.ID, 0)
	status, body := controlDesired(t, f, reviewer.ID, "active", 1)
	if status != http.StatusConflict || body["error"] != "reviewer_checkout_required" {
		t.Fatalf("a reviewer in the main checkout must not be activated there: %d %v", status, body)
	}
}

// The lead's resume_agent is refused the same way.
func TestAToolResumeOfAReviewerInTheMainCheckoutIsRefused(t *testing.T) {
	t.Parallel()
	f := resumeRefusalFixture(t)
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "resumerevlead")
	reviewer, _ := f.createToolAgentNamed(t, "role_reviewer_default", "resumerev2")
	seatInMainCheckout(t, f)
	stop := f.toolPost(t, "/api/agent/agents/"+reviewer.ID+"/stop", leadKey, "resumerev-stop", map[string]any{"rev": 0})
	stop.Body.Close()
	if stop.StatusCode != http.StatusOK {
		t.Fatalf("stop status=%d", stop.StatusCode)
	}
	status, body := toolResume(t, f, leadKey, reviewer.ID, "resumerev-resume")
	if status != http.StatusConflict || body["error"] != "reviewer_checkout_required" {
		t.Fatalf("a lead's resume of a reviewer in the main checkout must be refused: %d %v", status, body)
	}
	if lead.ID == reviewer.ID {
		t.Fatal("lead and reviewer identities collided")
	}
}

// A worker whose checkout is the main checkout of a room whose decision is a worktree is refused with
// main_checkout_refused, on the person's control resume.
func TestAControlResumeOfAWorkerInTheMainCheckoutOfAWorktreeRoomIsRefused(t *testing.T) {
	t.Parallel()
	f := resumeRefusalFixture(t)
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "resumeworker")
	seatInMainCheckout(t, f)
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	// The room's checkout decision becomes a worktree, so the main checkout is not where its agents work.
	if _, item, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, ""); err != nil || item == nil {
		t.Fatalf("the room's worktree: %v", err)
	}
	if mode, _ := f.db.RoomCheckoutMode(t.Context(), f.room.ID); mode != "worktree" {
		t.Fatalf("the room must work in a worktree: %q", mode)
	}
	stopViaControl(t, f, worker.ID, 0)
	status, body := controlDesired(t, f, worker.ID, "active", 1)
	if status != http.StatusConflict || body["error"] != "main_checkout_refused" {
		t.Fatalf("a worker in the main checkout of a worktree room must not be activated there: %d %v", status, body)
	}
}

// An agent that legitimately works in the project folder — the worktree mode off — resumes as before, worker and reviewer
// alike.
func TestAnAgentInTheProjectFolderResumesWhereWorktreesAreImpossible(t *testing.T) {
	t.Parallel()
	f := resumeRefusalFixture(t)
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "off"}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("settings: %d", resp.StatusCode)
	}
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "resumeworkerok")
	reviewer, _ := f.createToolAgentNamed(t, "role_reviewer_default", "resumerevok")
	seatInMainCheckout(t, f)
	for _, agent := range []store.Agent{worker, reviewer} {
		stopViaControl(t, f, agent.ID, 0)
		status, body := controlDesired(t, f, agent.ID, "active", 1)
		if status != http.StatusOK {
			t.Fatalf("%s in the project folder must resume with the worktree mode off: %d %v", agent.Slug, status, body)
		}
	}
}

// A dispatcher in its home room is not a task-room agent: the refusal does not apply, whatever its checkout is.
func TestADispatcherInAHomeRoomResumes(t *testing.T) {
	t.Parallel()
	f := resumeRefusalFixture(t)
	dispatcher, _ := f.createToolAgentNamed(t, "role_dispatcher_default", "resumedisp")
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.Kind == "home" {
			if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
				if err := tx.AddMember(room.ID, "agent", dispatcher.ID); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, room.ID, dispatcher.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	seatInMainCheckout(t, f)
	stopViaControl(t, f, dispatcher.ID, 0)
	status, body := controlDesired(t, f, dispatcher.ID, "active", 1)
	if status != http.StatusOK {
		t.Fatalf("a dispatcher in its home room must resume: %d %v", status, body)
	}
}

// A stale project_folder room (one stamped by a failure a retry could clear) in a project that can hold worktrees never
// seats a reviewer in the main checkout: the spawn gives the reviewer a worktree of its own instead of trusting the stale
// decision, and a reviewer already recorded in the main checkout is refused on activation.
func TestAReviewerInAStaleProjectFolderRoomIsRefusedWhereWorktreesAreSupported(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	f.connectSupervisor(t, true)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET checkout_mode='project_folder' WHERE id=?`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, body := f.spawnSession(t, "stale-rev", map[string]any{"role_key": "reviewer", "name": "rhea"})
	if status != http.StatusCreated {
		t.Fatalf("a stale project_folder room must not stop a reviewer from a worktree of its own: %d %v", status, body)
	}
	path, err := f.db.AgentCheckoutPath(t.Context(), body["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if path == filepath.ToSlash(f.project.Folder) {
		t.Fatalf("the stale project_folder decision must not seat the reviewer in the main checkout: %q", path)
	}
	if path == filepath.Join(f.project.Folder, ".aimebu", "worktrees", f.room.ID) {
		t.Fatalf("the reviewer must not share the room's worktree either: %q", path)
	}
	// A reviewer already recorded in the main checkout of the stale room is refused on activation too.
	reviewer, _ := f.createToolAgentNamed(t, "role_reviewer_default", "stalerev")
	seatInMainCheckout(t, f)
	stopViaControl(t, f, reviewer.ID, 0)
	status, body = controlDesired(t, f, reviewer.ID, "active", 1)
	if status != http.StatusConflict || body["error"] != "reviewer_checkout_required" {
		t.Fatalf("a reviewer in the main checkout of a stale project_folder room must not be activated there: %d %v", status, body)
	}
}
