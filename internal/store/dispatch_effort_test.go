package store

import (
	"context"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// The dispatch records the launch decision while the turn is pending: a
// preference the harness's static level list supports is launch_explicit with
// the level as the provider value, anything else stays unknown, and the
// delivery always carries the preference for the launch to pass (or refuse).
func TestDispatchRecordsEffortSelectionAndCarriesThePreference(t *testing.T) {
	t.Parallel()
	s, _, room, worker, _ := wakeFixture(t)
	ctx := context.Background()
	dispatch := func(tool, preference string) protocol.Delivery {
		t.Helper()
		var err error
		if preference == "" {
			_, err = s.db.Exec(`UPDATE agent SET tool=?,effort_preference=NULL WHERE id=?`, tool, worker.ID)
		} else {
			_, err = s.db.Exec(`UPDATE agent SET tool=?,effort_preference=? WHERE id=?`, tool, preference, worker.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "work"}); err != nil {
			t.Fatal(err)
		}
		delivery, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
		if err != nil || !ready {
			t.Fatalf("dispatch %s: ready=%t %v", tool, ready, err)
		}
		// Settle the turn so the next dispatch is not blocked by an open one.
		if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`,
			time.Now().UTC().Add(-3*time.Second).Format(timestampLayout), delivery.TurnID); err != nil {
			t.Fatal(err)
		}
		return delivery
	}
	snapshot := func() (requested, effective *string, source, provider string) {
		t.Helper()
		var prov any
		if err := s.db.QueryRow(`SELECT effort_requested,effort_effective,effort_source,effort_provider_value FROM turn WHERE agent_id=? ORDER BY id DESC LIMIT 1`, worker.ID).
			Scan(&requested, &effective, &source, &prov); err != nil {
			t.Fatal(err)
		}
		if text, ok := prov.(string); ok {
			provider = text
		}
		return requested, effective, source, provider
	}

	delivery := dispatch("claude", "high")
	if delivery.Agent.Effort == nil || *delivery.Agent.Effort != "high" || delivery.Agent.Tool != "claude" {
		t.Fatalf("delivery agent = %+v", delivery.Agent)
	}
	requested, effective, source, provider := snapshot()
	if requested == nil || *requested != "high" || effective == nil || *effective != "high" || source != "launch_explicit" || provider != "high" {
		t.Fatalf("snapshot = %v %v %q %q", requested, effective, source, provider)
	}

	// A tool with no effort control keeps the snapshot unknown; the preference still rides to the launch, which refuses it.
	dispatch("opencode", "high")
	_, effective, source, _ = snapshot()
	if effective != nil || source != "unknown" {
		t.Fatalf("opencode snapshot = %v %q", effective, source)
	}

	// A level outside the harness's static list stays unknown too; the launch refuses it.
	dispatch("claude", "max")
	_, effective, source, _ = snapshot()
	if effective != nil || source != "unknown" {
		t.Fatalf("unsupported snapshot = %v %q", effective, source)
	}

	// Without a preference nothing is claimed: the harness's own behaviour is unknown at the dispatch.
	delivery = dispatch("claude", "")
	_, effective, source, _ = snapshot()
	if effective != nil || source != "unknown" {
		t.Fatalf("no-preference snapshot = %v %q", effective, source)
	}
	if delivery.Agent.Effort != nil {
		t.Fatalf("delivery carried an effort preference: %+v", delivery.Agent.Effort)
	}
}

func TestCorrectionDispatchRecordsEffortSelection(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, true)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude',effort_preference='high' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	first, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, `{"messages":[`)
	if err != nil || first.Result != "correction_requested" {
		t.Fatalf("correction request: %+v %v", first, err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 0, true, false); err != nil {
		t.Fatal(err)
	}
	turn, err := s.CorrectionTurn(ctx, f.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || delivery.TurnID != turn.ID {
		t.Fatalf("correction dispatch: ready=%t delivery=%+v err=%v", ready, delivery, err)
	}
	var requested, effective, provider *string
	var source string
	if err := s.db.QueryRow(`SELECT effort_requested,effort_effective,effort_source,effort_provider_value FROM turn WHERE id=?`, turn.ID).
		Scan(&requested, &effective, &source, &provider); err != nil {
		t.Fatal(err)
	}
	if requested == nil || *requested != "high" || effective == nil || *effective != "high" || provider == nil || *provider != "high" || source != "launch_explicit" {
		t.Fatalf("correction effort = %v %v %q %v", requested, effective, source, provider)
	}
}

// The effort selection is recorded only for a supervisor that says
// supports_effort (Admission.SupportsEffort): an older supervisor drops
// Delivery.Agent.Effort as an unknown JSON field and launches with the
// harness's own effort, so a recorded launch_explicit would claim a decision
// the launch never made. A turn dispatched without the capability loses the
// selection an earlier dispatch recorded.
func TestAdmitTurnRecordsEffortSelectionOnlyWhenTheMachineSupportsIt(t *testing.T) {
	t.Parallel()
	s, _, room, worker, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude',effort_preference='high' WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "work"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch: ready=%t %v", ready, err)
	}
	noteIDs := func() []string {
		t.Helper()
		rows, err := s.db.Query(`SELECT note_id FROM turn_note WHERE turn_id=?`, delivery.TurnID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}()
	admit := func(supports bool) error {
		t.Helper()
		return s.AdmitTurn(ctx, Admission{TurnID: delivery.TurnID, AgentID: worker.ID, MachineID: worker.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: noteIDs, SupportsEffort: supports})
	}
	snapshot := func() (effective *string, source string) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT effort_effective,effort_source FROM turn WHERE id=?`, delivery.TurnID).Scan(&effective, &source); err != nil {
			t.Fatal(err)
		}
		return effective, source
	}
	// PrepareDispatch recorded the selection already (the old behaviour); the admit gates it.
	if effective, source := snapshot(); effective == nil || source != "launch_explicit" {
		t.Fatalf("pre-admit snapshot = %v %q", effective, source)
	}
	if err := admit(false); err != nil {
		t.Fatalf("admit without the capability: %v", err)
	}
	if effective, source := snapshot(); effective != nil || source != "unknown" {
		t.Fatalf("without supports_effort the selection stayed: %v %q", effective, source)
	}
	// A turn sent again takes the flag of the supervisor it is sent to now: with the capability it records again.
	if err := admit(true); err != nil {
		t.Fatalf("admit with the capability: %v", err)
	}
	if effective, source := snapshot(); effective == nil || *effective != "high" || source != "launch_explicit" {
		t.Fatalf("with supports_effort snapshot = %v %q", effective, source)
	}
}
