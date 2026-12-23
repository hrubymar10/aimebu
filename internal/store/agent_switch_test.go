package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAgentSwitchWaitsForTurnAndHandsOffRoomLocalContext(t *testing.T) {
	t.Parallel()
	s, project, room, agent, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET effort_preference='xhigh' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_switch','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_switch','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	secretRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "private", CreatedBy: "usr_switch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, secretRoom.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: secretRoom.ID, AuthorKind: "user", AuthorID: "usr_switch", Body: "private secret 123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "usr_switch", Body: "finish the feature"}); err != nil {
		t.Fatal(err)
	}
	before, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: agent.ID, Body: "old model reply"})
	if err != nil || before.AuthorHarness != agent.Tool || before.AuthorModel != agent.Model {
		t.Fatalf("old message model %+v %v", before, err)
	}
	turn, err := s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: "ses_one", Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	var requested AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		requested, err = tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if requested.Switch == nil || requested.Switch.State != "draining" || requested.Desired != "not_accepting" {
		t.Fatalf("request %+v", requested)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, "usr_switch", "active", requested.DesiredRev)
		return err
	}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("manual control during switch: %v", err)
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 0 {
		t.Fatalf("premature switch: %+v %v", controls, err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if controls, err := s.AdvanceAgentSwitches(ctx); err != nil || len(controls) != 0 {
		t.Fatalf("recovery bypass: %+v %v", controls, err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=0 WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	controls, err = s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 {
		t.Fatalf("switch activation: %+v %v", controls, err)
	}
	card := controls[0]
	if card.ID != agent.ID || card.Generation != 1 || card.Tool != "claude" || card.Model != "haiku" || card.Switch == nil || card.Switch.State != "starting" || card.EffortPreference == nil || *card.EffortPreference != "xhigh" {
		t.Fatalf("starting generation must keep the outgoing effort until confirmation: %+v", card)
	}
	var ended string
	if err := s.db.QueryRow(`SELECT ended_at FROM session WHERE agent_id=? AND generation=0`, agent.ID).Scan(&ended); err != nil || ended == "" {
		t.Fatalf("old session end %q %v", ended, err)
	}
	messages, err := s.ListMessagesAfter(ctx, room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var handoff Message
	clearedEffort := false
	for _, message := range messages {
		if strings.Contains(message.Body, "Recent room context:") {
			handoff = message
		}
		if strings.Contains(message.Body, "Reasoning effort preference was cleared") {
			clearedEffort = true
		}
	}
	if clearedEffort {
		t.Fatal("the unconfirmed switch cleared effort before the successor was confirmed")
	}
	if handoff.ID == "" || !strings.Contains(handoff.Body, "finish the feature") || strings.Contains(handoff.Body, "private secret 123") {
		t.Fatalf("handoff %+v", handoff)
	}
	if strings.HasPrefix(handoff.Body, "@") || !strings.Contains(handoff.SwitchHandoffJSON, `"agent_slug":"`+agent.Slug+`"`) ||
		!strings.Contains(handoff.SwitchHandoffJSON, `"new_model":"haiku"`) || !strings.Contains(handoff.SwitchHandoffJSON, `"source":"automatic"`) {
		t.Fatalf("structured handoff %+v", handoff)
	}
	after, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: agent.ID, Body: "new model reply"})
	if err != nil || after.AuthorHarness != "claude" || after.AuthorModel != "haiku" {
		t.Fatalf("new message model %+v %v", after, err)
	}
	messages, err = s.ListMessagesAfter(ctx, room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.ID == before.ID && (message.AuthorModel != agent.Model || message.AuthorHarness != agent.Tool) {
			t.Fatalf("old message changed after switch %+v", message)
		}
	}
	if _, err := s.NoteForAgentMessage(ctx, agent.ID, handoff.ID); err != nil {
		t.Fatalf("handoff did not wake new generation: %v", err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || ready {
		t.Fatalf("dispatched before spawn confirmation: ready=%t %v", ready, err)
	}
	if err := s.ConfirmSpawn(ctx, agent.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
		t.Fatal(err)
	}
	card, err = s.AgentCardByID(ctx, agent.ID)
	if err != nil || card.Switch != nil || card.EffortPreference != nil {
		t.Fatalf("completed switch %+v %v", card, err)
	}
	messages, err = s.ListMessagesAfter(ctx, room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	clearedEffort = false
	for _, message := range messages {
		if strings.Contains(message.Body, "Reasoning effort preference was cleared") {
			clearedEffort = true
		}
	}
	if !clearedEffort {
		t.Fatal("the confirmed switch did not tell the room it cleared unsupported effort")
	}
	// A switched leader's new native session receives the durable handbook on
	// its first delivery, even when the handoff already has room context.
	if _, err := s.db.Exec(`UPDATE role SET cap_is_lead=1 WHERE id='role_worker'`); err != nil {
		t.Fatal(err)
	}
	state := "Decision retained across switch"
	if _, err := s.UpdateHandbook(ctx, project.ID, agent.ID, "current_state", &state, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("handoff not dispatched after spawn confirmation: ready=%t %v", ready, err)
	}
	if !strings.Contains(string(delivery.Context), state) || !strings.Contains(string(delivery.Context), "previous leader") {
		t.Fatalf("switched lead missing handbook: %s", delivery.Context)
	}
}

func TestAgentSwitchMovesMachineCheckoutAfterDrain(t *testing.T) {
	t.Parallel()
	s, project, room, agent, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_remote','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_remote','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_remote','remote','hash',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_remote','/remote/wake')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at) VALUES (?,'mch_remote','usr_remote',?)`, project.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE role SET cap_singleton_writer=1 WHERE id='role_worker'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE checkout SET writer_agent_id=?,writer_state='reserved' WHERE id='chk_wake'`, agent.ID); err != nil {
		t.Fatal(err)
	}
	// The agent continues a Claude Code session made under a link to its folder here; the spelling means nothing on another machine.
	if _, err := s.db.Exec(`UPDATE agent SET launch_path='/link/to/wake' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginAgentSwitchTo(agent.ID, "usr_remote", room.ID, "fake", "test", "test", "fake", nil, "mch_remote", "/remote/wake", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].MachineID != "mch_remote" {
		t.Fatalf("move %+v %v", controls, err)
	}
	var machine, path, key string
	if err := s.db.QueryRow(`SELECT a.machine_id,c.canonical_path,a.key_hash FROM agent a JOIN checkout c ON c.id=a.checkout_id WHERE a.id=?`, agent.ID).Scan(&machine, &path, &key); err != nil {
		t.Fatal(err)
	}
	if machine != "mch_remote" || path != "/remote/wake" || key != "" {
		t.Fatalf("moved agent: %s %s %q", machine, path, key)
	}
	if launch, err := s.AgentLaunchPath(ctx, agent.ID); err != nil || launch != "" {
		t.Fatalf("the old checkout's spelling followed the agent to another machine: %q %v", launch, err)
	}
	var newState string
	if err := s.db.QueryRow(`SELECT writer_state FROM checkout WHERE machine_id='mch_remote' AND canonical_path='/remote/wake'`).Scan(&newState); err != nil {
		t.Fatal(err)
	}
	if newState != "none" {
		t.Fatalf("new checkout should not reserve a writer: %s", newState)
	}
	messages, err := s.ListMessagesAfter(ctx, room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		if strings.Contains(message.Body, "Files in the target checkout may differ") {
			found = true
		}
	}
	if !found {
		t.Fatal("handoff lacks file difference warning")
	}
}

func TestAgentSwitchEligibility(t *testing.T) {
	t.Parallel()
	s, project, room, agent, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_switch','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_switch','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	request := func(rev int64) error {
		return s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, rev)
			return err
		})
	}
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := request(0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("recovery block: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=0 WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := request(0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("closing room: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='open' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := request(0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("stopped agent: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='not_accepting',observed='idle' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := request(0); err != nil {
		t.Fatalf("paused agent: %v", err)
	}
}

func switchReviewFixture(t *testing.T) (*Store, Project, Room, Agent) {
	t.Helper()
	s, project, room, agent, _ := wakeFixture(t)
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_switch','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_switch','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	return s, project, room, agent
}

func TestFailedSwitchStopReactivateAndSameTargetRetry(t *testing.T) {
	t.Parallel()
	for _, recovery := range []string{"stop_reactivate", "same_target"} {
		t.Run(recovery, func(t *testing.T) {
			s, _, room, agent := switchReviewFixture(t)
			ctx := context.Background()
			if err := s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			controls, err := s.AdvanceAgentSwitches(ctx)
			if err != nil || len(controls) != 1 || controls[0].Generation != 1 {
				t.Fatalf("starting %+v %v", controls, err)
			}
			if err := s.FailSpawn(ctx, agent.ID, 1, "adapter unavailable"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
				t.Fatal(err)
			}
			failed, err := s.AgentCardByID(ctx, agent.ID)
			if err != nil || failed.Switch == nil || failed.Switch.State != "failed" {
				t.Fatalf("failed %+v %v", failed, err)
			}
			if _, ready, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || ready {
				t.Fatalf("failed switch dispatched: ready=%t %v", ready, err)
			}
			if recovery == "same_target" {
				if err := s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, failed.DesiredRev)
					return err
				}); err != nil {
					t.Fatalf("same target retry: %v", err)
				}
				controls, err := s.AdvanceAgentSwitches(ctx)
				if err != nil || len(controls) != 1 || controls[0].Generation != 2 {
					t.Fatalf("retry generation %+v %v", controls, err)
				}
				if err := s.ConfirmSpawn(ctx, agent.ID, 2); err != nil {
					t.Fatal(err)
				}
				if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				var stopped AgentCard
				if err := s.Tx(ctx, func(tx *Tx) error {
					var err error
					stopped, err = tx.SetAgentDesired(agent.ID, "usr_switch", "stopped", failed.DesiredRev)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				stopped, err = s.AgentCardByID(ctx, agent.ID)
				if err != nil {
					t.Fatal(err)
				}
				if stopped.Switch != nil {
					t.Fatalf("stop kept failed switch %+v", stopped)
				}
				if err := s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.SetAgentDesired(agent.ID, "usr_switch", "active", stopped.DesiredRev)
					return err
				}); err != nil {
					t.Fatalf("reactivate: %v", err)
				}
			}
			card, err := s.AgentCardByID(ctx, agent.ID)
			if err != nil || card.Switch != nil || card.Desired != "active" || card.Generation != 2 {
				t.Fatalf("recovered %+v %v", card, err)
			}
			if _, ready, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || !ready {
				t.Fatalf("dispatch did not resume: ready=%t %v", ready, err)
			}
		})
	}
}

func TestFailedMovedSwitchRetryKeepsOriginalMetadataAndMoveNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		firstMachine, firstPath string
		firstMoved              bool
		retryMachine, retryPath string
	}{
		{"different_machine", "mch_move_a", "/remote/a", true, "mch_move_b", "/remote/b"},
		{"same_machine", "mch_move_a", "/remote/a", true, "mch_move_a", "/remote/a"},
		{"newly_moves", "mch_wake", "/tmp/wake", false, "mch_move_b", "/remote/b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, project, room, agent := continuityFixture(t, false)
			ctx := context.Background()
			if _, err := s.db.Exec(`UPDATE agent SET desired='not_accepting',observed='idle' WHERE id=?`, agent.ID); err != nil {
				t.Fatal(err)
			}
			for _, machine := range []struct{ id, folder string }{{"mch_move_a", "/remote/a"}, {"mch_move_b", "/remote/b"}} {
				if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES (?,?,'hash',1)`, machine.id, machine.id); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, project.ID, machine.id, machine.folder); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`INSERT INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at) VALUES (?,?,?,?)`, project.ID, machine.id, "usr_switch_cont", timestamp()); err != nil {
					t.Fatal(err)
				}
			}
			card, err := s.AgentCardByID(ctx, agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			var requested AgentCard
			if err := s.Tx(ctx, func(tx *Tx) error {
				var err error
				requested, err = tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_cont", room.ID, "claude", "native", "haiku", "anthropic", nil, tc.firstMachine, tc.firstPath, "", card.DesiredRev, true)
				return err
			}); err != nil {
				t.Fatalf("move request: %v", err)
			}
			if requested.Switch == nil {
				t.Fatalf("move request did not start: %+v", requested)
			}
			controls, err := s.AdvanceAgentSwitches(ctx)
			if err != nil || len(controls) != 1 || controls[0].Generation != 1 {
				t.Fatalf("move cutover %+v %v", controls, err)
			}
			var moved bool
			if err := s.db.QueryRow(`SELECT moved_checkout FROM switch_handoff WHERE agent_id=?`, agent.ID).Scan(&moved); err != nil || moved != tc.firstMoved {
				t.Fatalf("first switch moved_checkout=%t want %t err=%v", moved, tc.firstMoved, err)
			}
			if err := s.FailSpawn(ctx, agent.ID, 1, "adapter unavailable"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
				t.Fatal(err)
			}
			failed, err := s.AgentCardByID(ctx, agent.ID)
			if err != nil || failed.Switch == nil || failed.Switch.State != "failed" {
				t.Fatalf("failed moved switch %+v %v", failed, err)
			}
			if err := s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_cont", room.ID, "claude", "native", "haiku", "anthropic", nil, tc.retryMachine, tc.retryPath, "", failed.DesiredRev, true)
				return err
			}); err != nil {
				t.Fatalf("retry request: %v", err)
			}
			controls, err = s.AdvanceAgentSwitches(ctx)
			if err != nil || len(controls) != 1 || controls[0].Generation != 2 {
				t.Fatalf("retry cutover %+v %v", controls, err)
			}
			var oldTool, oldVariant, oldProvider, oldModel, oldMachine string
			if err := s.db.QueryRow(`SELECT old_tool,old_variant,old_provider,old_model,old_machine_id,moved_checkout FROM switch_handoff WHERE agent_id=?`, agent.ID).
				Scan(&oldTool, &oldVariant, &oldProvider, &oldModel, &oldMachine, &moved); err != nil {
				t.Fatal(err)
			}
			if oldTool != "fake" || oldVariant != "test" || oldProvider != "test" || oldModel != "test" || oldMachine != "mch_wake" || !moved {
				t.Fatalf("retry metadata old=%s/%s/%s/%s machine=%s moved=%t", oldTool, oldVariant, oldProvider, oldModel, oldMachine, moved)
			}
			var body, meta string
			if err := s.db.QueryRow(`SELECT body,switch_handoff_json FROM message WHERE room_id=? AND switch_handoff_json IS NOT NULL ORDER BY seq DESC LIMIT 1`, room.ID).Scan(&body, &meta); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body, "Switched from fake/test/test/test to claude/native/anthropic/haiku") ||
				!strings.Contains(body, "Machine changed; verify files in the target checkout.") {
				t.Fatalf("retry notice body: %q", body)
			}
			if !strings.Contains(meta, `"old_tool":"fake"`) || !strings.Contains(meta, `"old_model":"test"`) ||
				!strings.Contains(meta, `"new_tool":"claude"`) || !strings.Contains(meta, `"new_model":"haiku"`) {
				t.Fatalf("retry notice metadata: %s", meta)
			}
		})
	}
}

func TestFailedSwitchFromRoomCloseCanReactivate(t *testing.T) {
	t.Parallel()
	s, project, room, agent := switchReviewFixture(t)
	ctx := context.Background()
	other, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "still open", CreatedBy: "usr_switch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, other.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: other.ID, AuthorKind: "user", AuthorID: "usr_switch", Body: "Continue here"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
		t.Fatal(err)
	}
	failed, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || failed.Switch == nil || failed.Switch.State != "failed" || failed.Desired != "not_accepting" {
		t.Fatalf("room-close failure %+v %v", failed, err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, "usr_switch", "active", failed.DesiredRev)
		return err
	}); err != nil {
		t.Fatalf("reactivate after room close: %v", err)
	}
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || card.Switch != nil || card.Desired != "active" {
		t.Fatalf("recovered %+v %v", card, err)
	}
	if delivery, ready, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || !ready || delivery.Notes[0].RoomID != other.ID {
		t.Fatalf("other room did not dispatch: %+v ready=%t %v", delivery, ready, err)
	}
}

func TestPausedSwitchStaysPausedAndHandoffIsValidUTF8(t *testing.T) {
	t.Parallel()
	s, _, room, agent := switchReviewFixture(t)
	ctx := context.Background()
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "usr_switch", Body: strings.Repeat("a", 499) + "é" + "tail"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, "usr_switch", "not_accepting", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].Desired != "active" {
		t.Fatalf("spawn phase %+v %v", controls, err)
	}
	if err := s.ConfirmSpawn(ctx, agent.ID, 1); err != nil {
		t.Fatal(err)
	}
	controls, err = s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].Desired != "not_accepting" {
		t.Fatalf("pause restore %+v %v", controls, err)
	}
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || card.Desired != "not_accepting" || card.Switch != nil {
		t.Fatalf("paused final card %+v %v", card, err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || ready {
		t.Fatalf("paused agent dispatched: ready=%t %v", ready, err)
	}
	messages, err := s.ListMessagesAfter(ctx, room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var handoff string
	for _, message := range messages {
		if strings.Contains(message.Body, "Recent room context:") {
			handoff = message.Body
		}
	}
	if !utf8.ValidString(handoff) || !strings.Contains(handoff, strings.Repeat("a", 499)+"…") {
		t.Fatalf("invalid handoff truncation %q", handoff)
	}
}

func TestPausedSwitchSpawnFailureRestoresPause(t *testing.T) {
	t.Parallel()
	s, _, room, agent := switchReviewFixture(t)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, "usr_switch", "not_accepting", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.FailSpawn(ctx, agent.ID, 1, "adapter unavailable"); err != nil {
		t.Fatal(err)
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].Desired != "not_accepting" || controls[0].Switch == nil || controls[0].Switch.State != "failed" {
		t.Fatalf("paused failure %+v %v", controls, err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || ready {
		t.Fatalf("failed paused agent dispatched: ready=%t %v", ready, err)
	}
}

func TestQuotaOnlyHoldDoesNotBlockSwitch(t *testing.T) {
	t.Parallel()
	s, _, room, agent := switchReviewFixture(t)
	ctx := context.Background()
	s.SetToolHold(agent.Tool, "approaching the usage limit")
	var requested AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		requested, err = tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatalf("a quota-only hold refused the switch: %v", err)
	}
	if requested.Switch == nil || requested.Switch.State != "draining" {
		t.Fatalf("switch not requested: %+v", requested)
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].Generation != 1 {
		t.Fatalf("switch did not advance under a quota-only hold: %+v %v", controls, err)
	}
}

func TestGenuineRecoveryBlocksSwitchUntilResolved(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	attempt := func(rev int64) error {
		return s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.BeginAgentSwitch(f.agent.ID, owner, f.room.ID, "claude", "native", "haiku", "anthropic", nil, rev)
			return err
		})
	}
	if err := attempt(0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("switch with open recovery: %v", err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead recoveries=%+v err=%v", recoveries, err)
	}
	if _, _, err := s.DecideRecoveryAsAgent(ctx, recoveries[0].ID, lead.ID, "resolve-for-switch", "abandon", "checked", recoveries[0].Rev); err != nil {
		t.Fatal(err)
	}
	if err := attempt(0); err != nil {
		t.Fatalf("switch after recovery resolved: %v", err)
	}
}
