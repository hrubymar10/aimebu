package store

import (
	"context"
	"errors"
	"testing"
)

// resumeClosedFixture seeds a project with a worker whose home room is a task
// room and a lead that belongs to it, ready for ResumeAgentAsTool.
type resumeClosedFixture struct {
	s       *Store
	project Project
	home    Room
	task    Room
	worker  Agent
	lead    Agent
}

func newResumeClosedFixture(t *testing.T) resumeClosedFixture {
	t.Helper()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	f := seedExecution(t, s)
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_resume_closed','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AddProjectOwner(f.project.ID, "usr_resume_closed") }); err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "resume after close", CreatedBy: "usr_resume_closed"})
	if err != nil {
		t.Fatal(err)
	}
	lead, err := s.CreateAgent(ctx, Agent{Slug: "closinglead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "resume_lead_hash", CreatedBy: "usr_resume_closed"})
	if err != nil {
		t.Fatal(err)
	}
	// The lead joins the home room first, so its home room is not the task
	// room a later close would pause it in.
	if err := s.AddMember(ctx, f.room.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{f.agent.ID, lead.ID} {
		if err := s.AddMember(ctx, task.ID, "agent", member); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=?,desired='stopped',observed='stopped' WHERE id=?`, task.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	return resumeClosedFixture{s: s, project: f.project, home: f.room, task: task, worker: f.agent, lead: lead}
}

// closeFully runs the close to its end, so the room is closed and not closing.
func (f resumeClosedFixture) closeFully(t *testing.T, actor string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := f.s.BeginRoomClose(ctx, f.task.ID, actor, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f.s.AdvanceRoomClosures(ctx, 0); err != nil || len(failures) != 0 {
		t.Fatalf("close advance: %v failures=%v", err, failures)
	}
	room, err := f.s.RoomByID(ctx, f.task.ID)
	if err != nil || room.Lifecycle != "closed" {
		t.Fatalf("room is not closed: %+v err=%v", room, err)
	}
}

func TestResumeAgentReopensClosedRoom(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	f.closeFully(t, f.lead.ID)
	var resumed AgentCard
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		resumed, _, err = tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue the task")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if resumed.ID != f.worker.ID || resumed.Desired != "active" || resumed.RoomID != f.task.ID {
		t.Fatalf("resumed=%+v", resumed)
	}
	room, err := f.s.RoomByID(ctx, f.task.ID)
	if err != nil || room.Lifecycle != "open" || room.LifecycleRev != 3 || room.ClosedAt != "" {
		t.Fatalf("room after resume=%+v err=%v", room, err)
	}
	var actorID, reason string
	if err := f.s.db.QueryRow(`SELECT json_extract(payload_json,'$.actor_id'),json_extract(payload_json,'$.reason')
		FROM event WHERE room_id=? AND kind='room_reopened' ORDER BY seq DESC LIMIT 1`, f.task.ID).Scan(&actorID, &reason); err != nil {
		t.Fatalf("room_reopened event: %v", err)
	}
	if actorID != f.lead.ID || reason != "continue the task" {
		t.Fatalf("reopen record actor=%q reason=%q", actorID, reason)
	}
	var resumedEvents int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE room_id=? AND kind='agent_resumed' AND agent_id=?`, f.task.ID, f.worker.ID).Scan(&resumedEvents); err != nil || resumedEvents != 1 {
		t.Fatalf("agent_resumed events=%d err=%v", resumedEvents, err)
	}
}

func TestResumeAgentReopensClosingRoomAndRecordsTheCancel(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	if _, _, err := f.s.BeginRoomClose(ctx, f.task.ID, f.lead.ID, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "still needed")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	room, err := f.s.RoomByID(ctx, f.task.ID)
	if err != nil || room.Lifecycle != "open" {
		t.Fatalf("room after resume=%+v err=%v", room, err)
	}
	var actorID string
	if err := f.s.db.QueryRow(`SELECT json_extract(payload_json,'$.actor_id')
		FROM event WHERE room_id=? AND kind='room_close_cancelled' ORDER BY seq DESC LIMIT 1`, f.task.ID).Scan(&actorID); err != nil {
		t.Fatalf("room_close_cancelled event: %v", err)
	}
	if actorID != f.lead.ID {
		t.Fatalf("cancel record actor=%q", actorID)
	}
}

func TestResumeAgentRefusesClosedRoomAClosedPerson(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	f.closeFully(t, "usr_resume_closed")
	err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
		return err
	})
	if !errors.Is(err, ErrRoomClosingByPerson) {
		t.Fatalf("resume after person close: %v", err)
	}
	room, err := f.s.RoomByID(ctx, f.task.ID)
	if err != nil || room.Lifecycle != "closed" {
		t.Fatalf("person closure changed: %+v err=%v", room, err)
	}
}

func TestResumeAgentRefusesANullHomeRoom(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	if _, err := f.s.db.Exec(`UPDATE agent SET home_room_id=NULL WHERE id=?`, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
		return err
	})
	if !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("resume without a home room: %v", err)
	}
}

func TestResumeAgentRefusesARoomRowReallyGone(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	f.closeFully(t, f.lead.ID)
	// One connection per store, so the pragma holds for the update below.
	if _, err := f.s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET home_room_id='room_missing' WHERE id=?`, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
		return err
	})
	if !errors.Is(err, ErrResumeRoomGone) {
		t.Fatalf("resume over a removed room row: %v", err)
	}
}

func TestResumeAgentReopensAfterDetachedWorktree(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	// The worker works in its own worktree.
	worktreePath := f.project.Folder + "/wt-agent"
	if _, err := f.s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_test'`, worktreePath); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO agent_worktree(agent_id,room_id,machine_id,name,branch_name,canonical_path,state,created_at,updated_at)
		VALUES (?,?,'mch_test','wt','wt-branch',?,'ready',?,?)`, f.worker.ID, f.task.ID, worktreePath, timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	f.closeFully(t, f.lead.ID)
	// A person detaches the worktree: the checkout goes back to the room's
	// checkout, so the worker has a folder to return to.
	if err := f.s.DetachAgentWorktree(ctx, f.worker.ID, "mch_test", f.project.Folder+"/checkout"); err != nil {
		t.Fatal(err)
	}
	var resumed AgentCard
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		resumed, _, err = tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
		return err
	}); err != nil {
		t.Fatalf("resume after detach: %v", err)
	}
	if resumed.ID != f.worker.ID || resumed.Desired != "active" {
		t.Fatalf("resumed=%+v", resumed)
	}
	room, err := f.s.RoomByID(ctx, f.task.ID)
	if err != nil || room.Lifecycle != "open" {
		t.Fatalf("room after resume=%+v err=%v", room, err)
	}
}

func TestResumeAgentRefusesARemovedWorktree(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	// The worker sits in the room's worktree.
	treePath := f.project.Folder + "/room-tree"
	if _, err := f.s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_test'`, treePath); err != nil {
		t.Fatal(err)
	}
	f.closeFully(t, f.lead.ID)
	if _, err := f.s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
		VALUES (?,?,'tree-branch','tree','removed',?,?)`, f.task.ID, "abc123def456abc123def456abc123def456abc1", timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
		VALUES (?,'mch_test',?,'removed',?)`, f.task.ID, treePath, timestamp()); err != nil {
		t.Fatal(err)
	}
	err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
		return err
	})
	if !errors.Is(err, ErrResumeWorktreeGone) {
		t.Fatalf("resume over a removed worktree: %v", err)
	}
	room, err := f.s.RoomByID(ctx, f.task.ID)
	if err != nil || room.Lifecycle != "closed" {
		t.Fatalf("refused resume changed the room: %+v err=%v", room, err)
	}
}

// The resume decides from the worker machine's own instance row: an instance
// removed with its path kept on that machine refuses even while the room's
// global row still reads ready, and a live instance on that machine lets the
// resume through even while the global row reads removed.
func TestResumeAgentDecidesFromTheWorkerMachineInstance(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) resumeClosedFixture {
		t.Helper()
		f := newResumeClosedFixture(t)
		treePath := f.project.Folder + "/room-tree"
		if _, err := f.s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_test'`, treePath); err != nil {
			t.Fatal(err)
		}
		f.closeFully(t, f.lead.ID)
		if _, err := f.s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,?,'tree-branch','tree','removed',?,?)`, f.task.ID, "abc123def456abc123def456abc123def456abc1", timestamp(), timestamp()); err != nil {
			t.Fatal(err)
		}
		return f
	}
	seedInstance := func(f resumeClosedFixture, state string) {
		t.Helper()
		if _, err := f.s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			VALUES (?, 'mch_test', ?, ?, ?)`, f.task.ID, f.project.Folder+"/room-tree", state, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("instance removed while the global row reads ready", func(t *testing.T) {
		t.Parallel()
		f := seed(t)
		if _, err := f.s.db.Exec(`UPDATE room_worktree SET state='ready' WHERE room_id=?`, f.task.ID); err != nil {
			t.Fatal(err)
		}
		seedInstance(f, "removed")
		err := f.s.Tx(context.Background(), func(tx *Tx) error {
			_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
			return err
		})
		if !errors.Is(err, ErrResumeWorktreeGone) {
			t.Fatalf("resume over the worker machine's removed instance: %v", err)
		}
		room, err := f.s.RoomByID(context.Background(), f.task.ID)
		if err != nil || room.Lifecycle != "closed" {
			t.Fatalf("refused resume changed the room: %+v err=%v", room, err)
		}
	})
	t.Run("instance live while the global row reads removed", func(t *testing.T) {
		t.Parallel()
		for _, state := range []string{"ready", "preserved"} {
			f := seed(t)
			if _, err := f.s.db.Exec(`UPDATE room_worktree SET state='removed' WHERE room_id=?`, f.task.ID); err != nil {
				t.Fatal(err)
			}
			seedInstance(f, state)
			var resumed AgentCard
			if err := f.s.Tx(context.Background(), func(tx *Tx) error {
				var err error
				resumed, _, err = tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
				return err
			}); err != nil {
				t.Fatalf("%s: resume over a live instance: %v", state, err)
			}
			if resumed.Desired != "active" {
				t.Fatalf("%s: resumed=%+v", state, resumed)
			}
			room, err := f.s.RoomByID(context.Background(), f.task.ID)
			if err != nil || room.Lifecycle != "open" {
				t.Fatalf("%s: room after resume=%+v err=%v", state, room, err)
			}
		}
	})
	t.Run("instance failed does not refuse", func(t *testing.T) {
		t.Parallel()
		f := seed(t)
		if _, err := f.s.db.Exec(`UPDATE room_worktree SET state='removed' WHERE room_id=?`, f.task.ID); err != nil {
			t.Fatal(err)
		}
		seedInstance(f, "failed")
		if err := f.s.Tx(context.Background(), func(tx *Tx) error {
			_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
			return err
		}); err != nil {
			t.Fatalf("resume over a failed instance: %v", err)
		}
	})
	t.Run("missing instance row does not refuse", func(t *testing.T) {
		t.Parallel()
		f := seed(t)
		if _, err := f.s.db.Exec(`UPDATE room_worktree SET state='removed' WHERE room_id=?`, f.task.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.s.Tx(context.Background(), func(tx *Tx) error {
			_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
			return err
		}); err != nil {
			t.Fatalf("resume without an instance row: %v", err)
		}
	})
}

func TestCloseRoomToolRefusesAnActiveLeadHomeRoom(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	// Production puts an agent's home in the first non-dm room it joins
	// while the pointer is still NULL, so a lead can sit in a task room.
	if _, err := f.s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, f.task.ID, f.lead.ID); err != nil {
		t.Fatal(err)
	}
	err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(f.task.ID, f.lead.ID, 0, false, "")
		return err
	})
	var leadHome *LeadHomeRoomError
	if !errors.As(err, &leadHome) {
		t.Fatalf("close of an active lead's home room: %v", err)
	}
	if len(leadHome.Slugs) != 1 || leadHome.Slugs[0] != f.lead.Slug {
		t.Fatalf("refusal names %+v", leadHome.Slugs)
	}
	room, err := f.s.RoomByID(ctx, f.task.ID)
	if err != nil || room.Lifecycle != "open" {
		t.Fatalf("refused close changed the room: %+v err=%v", room, err)
	}
}

func TestCloseRoomToolRefusesAnActiveDispatcherHomeRoom(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	dispatcher, err := f.s.CreateAgent(ctx, Agent{Slug: "closingdispatcher", ProjectID: f.project.ID, RoleID: "role_dispatcher_default", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "dispatcher_hash", CreatedBy: "usr_resume_closed"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, f.task.ID, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	err = f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(f.task.ID, f.lead.ID, 0, false, "")
		return err
	})
	var leadHome *LeadHomeRoomError
	if !errors.As(err, &leadHome) || len(leadHome.Slugs) != 1 || leadHome.Slugs[0] != dispatcher.Slug {
		t.Fatalf("close of an active dispatcher's home room: %v", err)
	}
}

func TestCloseRoomToolAllowsAWorkerHomeRoom(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	// A worker whose home room this is can be resumed after the close, so
	// the room stays closable.
	if _, err := f.s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, f.task.ID, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	var closing Room
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		closing, _, err = tx.CloseTaskRoomAsTool(f.task.ID, f.lead.ID, 0, false, "")
		return err
	}); err != nil {
		t.Fatalf("close of a worker's home room: %v", err)
	}
	if closing.Lifecycle != "closing" {
		t.Fatalf("close=%+v", closing)
	}
}

func TestResumeAgentAfterRoomRemovedNamesTheReason(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	f.closeFully(t, f.lead.ID)
	if err := f.s.RemoveRoom(ctx, f.task.ID); err != nil {
		t.Fatalf("remove room: %v", err)
	}
	// The removal cleared the worker's home pointer; the resume must still
	// name the real reason instead of a bare transition refusal.
	err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.ResumeAgentAsTool(f.worker.ID, f.lead.ID, "continue")
		return err
	})
	if !errors.Is(err, ErrResumeRoomGone) {
		t.Fatalf("resume after room removal: %v", err)
	}
}

func TestCloseRoomToolRefusesAPausedLeadHomeRoom(t *testing.T) {
	t.Parallel()
	f := newResumeClosedFixture(t)
	ctx := context.Background()
	// A second active lead closes; the first is paused (not accepting) with
	// its home in the task room. A paused lead cannot be resumed either.
	lead2, err := f.s.CreateAgent(ctx, Agent{Slug: "secondlead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "second_lead_hash", CreatedBy: "usr_resume_closed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(ctx, f.home.ID, "agent", lead2.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(ctx, f.task.ID, "agent", lead2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, f.task.ID, f.lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='not_accepting' WHERE id=?`, f.lead.ID); err != nil {
		t.Fatal(err)
	}
	err = f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(f.task.ID, lead2.ID, 0, false, "")
		return err
	})
	var leadHome *LeadHomeRoomError
	if !errors.As(err, &leadHome) {
		t.Fatalf("close of a paused lead's home room: %v", err)
	}
	if len(leadHome.Slugs) != 1 || leadHome.Slugs[0] != f.lead.Slug {
		t.Fatalf("refusal names %+v", leadHome.Slugs)
	}
}
