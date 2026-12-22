package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// seedRemovedRoomWorktreeFor makes the agent's checkout the room worktree that
// was removed, as a person's remove or close leaves it.
func seedRemovedRoomWorktreeFor(t *testing.T, s *Store, roomID, agentID, treePath string) {
	t.Helper()
	ts := timestamp()
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id=(SELECT checkout_id FROM agent WHERE id=?)`, treePath, agentID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
		VALUES (?,?,?,?, 'removed',?,?)`, roomID, "abc123def456abc123def456abc123def456abc1", "gone-branch", "gone", ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
		SELECT ?,(SELECT machine_id FROM agent WHERE id=?),?,'removed',?`, roomID, agentID, treePath, ts); err != nil {
		t.Fatal(err)
	}
}

func seedOwner(t *testing.T, s *Store, projectID, userID string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,'owner','hash','{}',?)`, userID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, projectID, userID); err != nil {
		t.Fatal(err)
	}
}

func TestBoundarySpawnApprovalRefusesRemovedWorktree(t *testing.T) {
	t.Parallel()
	s, project, room, agent, _ := wakeFixture(t)
	ctx := context.Background()
	seedOwner(t, s, project.ID, "usr_gone_spawn")
	treePath := filepath.Join(t.TempDir(), "room-tree")
	seedRemovedRoomWorktreeFor(t, s, room.ID, agent.ID, treePath)
	allowed, err := s.EnsureSpawnBoundary(ctx, agent.ID)
	if err != nil || allowed {
		t.Fatalf("held spawn allowed=%t err=%v", allowed, err)
	}
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || card.BoundaryPending == "" || card.Desired != "not_accepting" {
		t.Fatalf("pending card=%+v err=%v", card, err)
	}
	if _, _, err := s.DecideBoundary(ctx, card.BoundaryPending, "usr_gone_spawn", "approve-gone-spawn", "approve", 0); !errors.Is(err, ErrResumeWorktreeGone) {
		t.Fatalf("approval of a removed worktree: %v", err)
	}
	after, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Desired != "not_accepting" || after.BoundaryPending != card.BoundaryPending {
		t.Fatalf("refused approval changed the agent: %+v err=%v", after, err)
	}
}

func TestBoundarySwitchDenialRefusesRemovedWorktree(t *testing.T) {
	t.Parallel()
	s, project, room, agent, _ := wakeFixture(t)
	ctx := context.Background()
	seedOwner(t, s, project.ID, "usr_gone_switch")
	treePath := filepath.Join(t.TempDir(), "other-worktree")
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id=?`, treePath, agent.CheckoutID); err != nil {
		t.Fatal(err)
	}
	var card AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitch(agent.ID, "usr_gone_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if card.BoundaryPending == "" || card.Desired != "not_accepting" {
		t.Fatalf("switch pending: %+v", card)
	}
	seedRemovedRoomWorktreeFor(t, s, room.ID, agent.ID, treePath)
	if _, _, err := s.DecideBoundary(ctx, card.BoundaryPending, "usr_gone_switch", "deny-gone-switch", "deny", 0); !errors.Is(err, ErrResumeWorktreeGone) {
		t.Fatalf("denial restoring a removed worktree: %v", err)
	}
	after, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Desired != "not_accepting" || after.BoundaryPending != card.BoundaryPending || after.Switch == nil {
		t.Fatalf("refused denial changed the switch: %+v err=%v", after, err)
	}
}

// drainContinuitySwitch starts a continuity switch, lets its handoff start and
// expires the handoff deadline, so the switch is draining with the outgoing
// agent not accepting and the handoff marked automatic.
func drainContinuitySwitch(t *testing.T, s *Store, room Room, agent Agent) (AgentCard, string) {
	t.Helper()
	ctx := context.Background()
	card := beginContinuity(t, s, room, agent)
	if controls, err := s.AdvanceAgentSwitches(ctx); err != nil || len(controls) != 0 {
		t.Fatalf("handoff start %+v %v", controls, err)
	}
	if _, err := s.db.Exec(`UPDATE switch_handoff SET handoff_deadline='2000-01-01T00:00:00.000000000Z' WHERE agent_id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("handoff dispatch %t %v", ready, err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='running' WHERE id=?`, delivery.TurnID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE switch_handoff SET handoff_deadline='2000-01-01T00:00:00.000000000Z' WHERE agent_id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].Desired != "not_accepting" || controls[0].Generation != 0 {
		t.Fatalf("handoff drain %+v %v", controls, err)
	}
	card, err = s.AgentCardByID(ctx, agent.ID)
	if err != nil || card.Switch == nil || card.Switch.HandoffStatus != "automatic" {
		t.Fatalf("drained card %+v err=%v", card, err)
	}
	return card, delivery.TurnID
}

func TestSwitchCancelRefusesRemovedWorktree(t *testing.T) {
	t.Parallel()
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	card, _ := drainContinuitySwitch(t, s, room, agent)
	seedRemovedRoomWorktreeFor(t, s, room.ID, agent.ID, "/tmp/wake")
	if _, err := s.SwitchContinuityAction(ctx, agent.ID, "usr_switch_cont", "cancel", card.DesiredRev); !errors.Is(err, ErrResumeWorktreeGone) {
		t.Fatalf("cancel restoring a removed worktree: %v", err)
	}
	after, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Desired != "not_accepting" || after.Switch == nil {
		t.Fatalf("refused cancel changed the switch: %+v err=%v", after, err)
	}
}

func TestSwitchRetryHandoffRefusesRemovedWorktree(t *testing.T) {
	t.Parallel()
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	card, turnID := drainContinuitySwitch(t, s, room, agent)
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := s.AgentSwitchPreview(ctx, agent.ID, "usr_switch_cont", room.ID, agent.Tool, agent.Variant, "haiku", agent.MachineID, "", "", true)
	if err != nil || !preview.CanRetry {
		t.Fatalf("retry preview %+v %v", preview, err)
	}
	seedRemovedRoomWorktreeFor(t, s, room.ID, agent.ID, "/tmp/wake")
	if _, err := s.SwitchContinuityAction(ctx, agent.ID, "usr_switch_cont", "retry-handoff", card.DesiredRev); !errors.Is(err, ErrResumeWorktreeGone) {
		t.Fatalf("retry-handoff on a removed worktree: %v", err)
	}
	after, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Desired != "not_accepting" || after.Switch == nil || after.Switch.HandoffStatus != "automatic" {
		t.Fatalf("refused retry changed the switch: %+v err=%v", after, err)
	}
}

func TestSwitchAdvanceFailsRemovedWorktree(t *testing.T) {
	t.Parallel()
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	_, turnID := drainContinuitySwitch(t, s, room, agent)
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	seedRemovedRoomWorktreeFor(t, s, room.ID, agent.ID, "/tmp/wake")
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil {
		t.Fatalf("advance returned error instead of failing the switch: %v", err)
	}
	if len(controls) != 0 {
		t.Fatalf("advance controls=%+v", controls)
	}
	after, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Switch == nil || after.Switch.State != "failed" || !strings.Contains(after.Switch.Error, "worktree was removed") || after.Desired != "not_accepting" {
		t.Fatalf("failed switch card=%+v err=%v", after, err)
	}
	var failedEvents int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='agent_switch_failed' AND agent_id=?`, agent.ID).Scan(&failedEvents); err != nil || failedEvents != 1 {
		t.Fatalf("agent_switch_failed events=%d err=%v", failedEvents, err)
	}
	if controls, err := s.AdvanceAgentSwitches(ctx); err != nil || len(controls) != 0 {
		t.Fatalf("second advance controls=%+v err=%v", controls, err)
	}
}

func TestScopeResumeRefusesRemovedWorktree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, baseDesired string }{
		{"active", "active"},
		{"restore paused", "not_accepting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := scopeReviewFixture(t)
			ctx := context.Background()
			otherPath := filepath.Join(f.project.Folder, "sibling-checkout")
			if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_scope_other',?,?,?)`, f.project.ID, f.agent.MachineID, otherPath); err != nil {
				t.Fatal(err)
			}
			sibling, err := s.CreateAgent(ctx, Agent{Slug: "sibling", ProjectID: f.project.ID, RoleID: f.agent.RoleID, Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: "chk_scope_other", KeyHash: "sibling", CreatedBy: "usr_scope"})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.AddMember(ctx, f.room.ID, "agent", sibling.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE agent_id=?`, timestamp(), f.agent.ID); err != nil {
				t.Fatal(err)
			}
			if tc.baseDesired == "not_accepting" {
				if _, err := s.db.Exec(`UPDATE agent SET desired='not_accepting',desired_rev=desired_rev+1 WHERE id=?`, f.agent.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id IN (?,?)`, f.agent.ID, sibling.ID); err != nil {
				t.Fatal(err)
			}
			stopped := applyScopeReview(t, s, "project", f.project.ID, "stop")
			if stopped.Desired != "stopped" || len(stopped.Failures) != 0 {
				t.Fatalf("stop=%+v", stopped)
			}
			seedRemovedRoomWorktreeFor(t, s, f.room.ID, f.agent.ID, filepath.Join(f.project.Folder, "checkout"))
			resumed := applyScopeReview(t, s, "project", f.project.ID, "resume")
			var refused, active bool
			for _, result := range resumed.Results {
				if result.Agent != nil && result.Agent.ID == sibling.ID && result.Agent.Desired == "active" {
					active = true
				}
				if result.Agent == nil && strings.HasPrefix(result.Error, f.agent.ID+": ") && strings.Contains(result.Error, "worktree was removed") {
					refused = true
				}
			}
			if !refused || !active {
				t.Fatalf("resume results=%+v", resumed.Results)
			}
			if len(resumed.Failures) != 1 || resumed.Failures[0].AgentID != f.agent.ID || resumed.Failures[0].Action != "resume" || resumed.Failures[0].Error != "the room's worktree was removed; reopen the room and start a worktree again" {
				t.Fatalf("scope failures=%+v", resumed.Failures)
			}
			var desired string
			if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&desired); err != nil || desired != "stopped" {
				t.Fatalf("refused agent desired=%q err=%v", desired, err)
			}
			var hold string
			if err := s.db.QueryRow(`SELECT hold_desired FROM scope_control_agent WHERE scope_kind='project' AND scope_id=? AND agent_id=?`, f.project.ID, f.agent.ID).Scan(&hold); err != nil || hold != "stopped" {
				t.Fatalf("refused agent hold=%q err=%v", hold, err)
			}
			var siblingDesired string
			if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, sibling.ID).Scan(&siblingDesired); err != nil || siblingDesired != "active" {
				t.Fatalf("sibling desired=%q err=%v", siblingDesired, err)
			}
		})
	}
}

func TestScopeResumeAllRefusedKeepsHoldAndGate(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"room", "project"} {
		t.Run(kind, func(t *testing.T) {
			s, f := scopeReviewFixture(t)
			ctx := context.Background()
			scopeID := f.room.ID
			if kind == "project" {
				scopeID = f.project.ID
			}
			if _, err := s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE agent_id=?`, timestamp(), f.agent.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, f.agent.ID); err != nil {
				t.Fatal(err)
			}
			stopped := applyScopeReview(t, s, kind, scopeID, "stop")
			if stopped.Desired != "stopped" || stopped.EffectiveState != "stopped" || len(stopped.Failures) != 0 {
				t.Fatalf("stop=%+v", stopped)
			}
			var gateBefore, controlBefore string
			var gateRevBefore int64
			if err := s.db.QueryRow("SELECT control_desired,gate,gate_rev FROM "+kind+" WHERE id=?", scopeID).Scan(&controlBefore, &gateBefore, &gateRevBefore); err != nil {
				t.Fatal(err)
			}
			if controlBefore != "stopped" || gateBefore != "paused" || gateRevBefore != stopped.Rev {
				t.Fatalf("after stop scope=%s gate=%s rev=%d control=%+v", controlBefore, gateBefore, gateRevBefore, stopped)
			}
			seedRemovedRoomWorktreeFor(t, s, f.room.ID, f.agent.ID, filepath.Join(f.project.Folder, "checkout"))
			resumed := applyScopeReview(t, s, kind, scopeID, "resume")
			if resumed.Desired != "stopped" || resumed.EffectiveState != "stopped" || resumed.Rev != stopped.Rev {
				t.Fatalf("all-refused resume changed the scope: %+v", resumed)
			}
			if len(resumed.Failures) != 1 || resumed.Failures[0].AgentID != f.agent.ID || resumed.Failures[0].Action != "resume" || !strings.Contains(resumed.Failures[0].Error, "worktree was removed") {
				t.Fatalf("resume failures=%+v", resumed.Failures)
			}
			var refused bool
			for _, result := range resumed.Results {
				if result.Agent != nil {
					t.Fatalf("all-refused resume reported an agent: %+v", result.Agent)
				}
				if strings.Contains(result.Error, f.agent.ID) && strings.Contains(result.Error, "worktree was removed") {
					refused = true
				}
			}
			if !refused || len(resumed.Results) != 1 {
				t.Fatalf("resume results=%+v", resumed.Results)
			}
			var controlAfter, gateAfter string
			var gateRevAfter int64
			if err := s.db.QueryRow("SELECT control_desired,gate,gate_rev FROM "+kind+" WHERE id=?", scopeID).Scan(&controlAfter, &gateAfter, &gateRevAfter); err != nil {
				t.Fatal(err)
			}
			if controlAfter != "stopped" || gateAfter != "paused" || gateRevAfter != stopped.Rev {
				t.Fatalf("all-refused resume changed scope row: control=%s gate=%s rev=%d want rev=%d", controlAfter, gateAfter, gateRevAfter, stopped.Rev)
			}
			var desired, hold string
			if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&desired); err != nil || desired != "stopped" {
				t.Fatalf("refused agent desired=%q err=%v", desired, err)
			}
			if err := s.db.QueryRow(`SELECT hold_desired FROM scope_control_agent WHERE scope_kind=? AND scope_id=? AND agent_id=?`, kind, scopeID, f.agent.ID).Scan(&hold); err != nil || hold != "stopped" {
				t.Fatalf("refused agent hold=%q err=%v", hold, err)
			}
			state, err := s.ScopeControl(ctx, kind, scopeID)
			if err != nil || state.Desired != "stopped" || state.EffectiveState != "stopped" || state.Rev != stopped.Rev || len(state.Failures) != 1 {
				t.Fatalf("scope state=%+v err=%v", state, err)
			}
		})
	}
}
