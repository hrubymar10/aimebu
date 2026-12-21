package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/recoverychoice"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestAgentRecoveryToolRequiresAssignedProjectLead(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "recoverylead")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "recoveryworker")
	itemID := "inb_recovery_tool"
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,lead_due_at,recovery_lead_id,created_at) VALUES (?,?,?,?,'agent',?,'recovery','2099-01-01T00:00:00.000000000Z',?,?)`, itemID, f.project.ID, f.room.ID, worker.ID, worker.ID, lead.ID, "2026-01-01T00:00:00.000000000Z")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/agent/recoveries/" + itemID + "/decision"
	resp := f.toolRequest(t, "/api/agent/recoveries", workerKey)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("worker list status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, path, workerKey, "worker-recovery", map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("worker decision status=%d", resp.StatusCode)
	}
	other, err := f.db.CreateProject(context.Background(), store.Project{Name: "other", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var otherLead store.Agent
	err = f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_other_recovery',?,?,?)`, other.ID, f.machineID, "/tmp/other-recovery"); err != nil {
			return err
		}
		var err error
		otherLead, err = tx.CreateAgent(store.Agent{Slug: "otherrecoverylead", ProjectID: other.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_other_recovery", KeyHash: "other-recovery", CreatedBy: "test"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := f.srv.Auth.IssueAgentKey(context.Background(), otherLead.ID)
	if err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, path, otherKey, "foreign-recovery", map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("foreign lead decision status=%d", resp.StatusCode)
	}
	resp = f.toolRequest(t, "/api/agent/recoveries", leadKey)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("assigned lead list status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, path, leadKey, "assigned-recovery", map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("assigned lead decision status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, path, leadKey, "assigned-recovery", map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("lead replay status=%d", resp.StatusCode)
	}
}

// Every choice the tool enum offers is a valid choice: on an item that does not exist the server answers 404, not 400.
func TestAgentRecoveryToolAcceptsEveryEnumChoice(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "overridelead")
	path := "/api/agent/recoveries/inb_missing/decision"
	for _, choice := range []string{"override", "restart", "continue"} {
		resp := f.toolPost(t, path, leadKey, "missing-"+choice, map[string]string{"choice": choice})
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("%s on a missing item status=%d, want 404 (the choice is valid)", choice, resp.StatusCode)
		}
	}
}

// A person may pick restart (the broken-session choice) on the Inbox decision route: it fails on the item that does not exist, not on the choice.
func TestInboxDecisionAcceptsRestart(t *testing.T) {
	f := newFixture(t)
	f.seed()
	post := func(choice string) int {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"choice": choice, "rev": 0})
		req, _ := http.NewRequest("POST", f.http.URL+"/api/inbox/inb_missing/decision", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Idempotency-Key", "restart-"+choice)
		req.AddCookie(f.cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := post("restart"); status != 404 {
		t.Fatalf("restart on a missing item status=%d, want 404 (the choice is valid)", status)
	}
	if status := post("bogus"); status != 400 {
		t.Fatalf("made-up choice status=%d, want 400", status)
	}
}

// After the sweep hands an open recovery to the people's Inbox, any active manager of the project — the one it was assigned to or
// another one — may take it back and decide it through the tool; an agent without the role still gets the plain refusal.
func TestAgentRecoveryToolTakesAHumanRoutedItemBack(t *testing.T) {
	f := newFixture(t)
	f.seed()
	assigned, assignedKey := f.createToolAgentNamed(t, "role_leader_default", "sweptassignee")
	_, otherKey := f.createToolAgentNamed(t, "role_leader_default", "sweptother")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "sweptworker")
	handedID, dueID := "inb_recovery_handed", "inb_recovery_due"
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		// The sweep cleared lead_due_at and recorded the lead_escalation handoff; recovery_lead_id stays on the item. The items carry
		// no options, so they are loop-budget pauses (no turn): Abandon decides them without a turn to continue.
		if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,recovery_lead_id,created_at) VALUES (?,?,?,?,'agent',?,'recovery',?,?)`,
			handedID, f.project.ID, f.room.ID, worker.ID, worker.ID, assigned.ID, "2026-01-01T00:00:00.000000000Z"); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(store.Event{ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: worker.ID, Kind: "inbox_item_created",
			PayloadJSON: `{"inbox_item_id":"` + handedID + `","kind":"recovery","reason":"lead_escalation"}`}); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,lead_due_at,recovery_lead_id,created_at) VALUES (?,?,?,?,'agent',?,'recovery','2099-01-01T00:00:00.000000000Z',?,?)`,
			dueID, f.project.ID, f.room.ID, worker.ID, worker.ID, assigned.ID, "2026-01-01T00:00:00.000000000Z")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// The assigned manager takes the handed item back; the item leaves the people's Inbox.
	resp := f.toolPost(t, "/api/agent/recoveries/"+handedID+"/decision", assignedKey, "handed-"+assignedKey, map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 201 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("the assigned manager takes a handed item back: status=%d body=%s", resp.StatusCode, body)
	}
	// An item still within its lead deadline was never handed to people: another manager is told whom to ask, and only the manager it is
	// assigned to decides it; a worker cannot.
	resp = f.toolPost(t, "/api/agent/recoveries/"+dueID+"/decision", otherKey, "due-other", map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("another manager before the deadline: status=%d body=%s", resp.StatusCode, body)
	}
	resp = f.toolPost(t, "/api/agent/recoveries/"+dueID+"/decision", assignedKey, "due-assigned", map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 201 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("the assigned manager decides its own due item: status=%d body=%s", resp.StatusCode, body)
	}
	resp = f.toolPost(t, "/api/agent/recoveries/"+dueID+"/decision", workerKey, "handed-worker", map[string]string{"choice": "abandon"})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("an agent without the role: status=%d", resp.StatusCode)
	}
}

// A lead deciding a recovery someone resolved while the item was with people reads the resolution, not a bare "project lead required".
func TestAgentRecoveryToolOnAResolvedItemSaysWhoResolvedIt(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "laterecoverylead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "laterecoveryworker")
	itemID := "inb_recovery_resolved"
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	ownerID := owner.ID
	err = f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,lead_due_at,recovery_lead_id,created_at) VALUES (?,?,?,?,'agent',?,'recovery','2099-01-01T00:00:00.000000000Z',?,?)`,
			itemID, f.project.ID, f.room.ID, worker.ID, worker.ID, lead.ID, "2026-01-01T00:00:00.000000000Z"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_by=?,resolved_at='2026-01-02T00:00:00.000000000Z' WHERE id=?`, ownerID, itemID); err != nil {
			return err
		}
		_, err := tx.AppendEvent(store.Event{ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: worker.ID, Kind: "inbox_item_resolved",
			PayloadJSON: `{"inbox_item_id":"` + itemID + `","choice":"abandon","actor":"` + ownerID + `"}`})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/recoveries/"+itemID+"/decision", leadKey, "late-recovery", map[string]string{"choice": "abandon"})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 409 {
		t.Fatalf("late decision status=%d body=%s", resp.StatusCode, body)
	}
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Error != "already_resolved" ||
		payload.Message != "already resolved by "+ownerID+" (choice abandon)" {
		t.Fatalf("payload=%+v body=%s", payload, body)
	}
}

// Restart exists only for a broken session: on any other recovery the store refuses it, and that is a 409 the lead can read, not a 500
// that lands in Sentry.
func TestAgentRecoveryToolRestartOnAnotherKindIsConflict(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "restartlead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "restartworker")
	itemID := "inb_recovery_restart"
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,lead_due_at,recovery_lead_id,created_at) VALUES (?,?,?,?,'agent',?,'recovery','2099-01-01T00:00:00.000000000Z',?,?)`,
			itemID, f.project.ID, f.room.ID, worker.ID, worker.ID, lead.ID, "2026-01-01T00:00:00.000000000Z")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/recoveries/"+itemID+"/decision", leadKey, "restart-other-kind", map[string]string{"choice": "restart"})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 409 || !strings.Contains(string(body), `"invalid_transition"`) {
		t.Fatalf("restart on another kind: status=%d body=%s", resp.StatusCode, body)
	}
}

// Every kind of recovery takes the choices its table row says and refuses the others with a 409 that names the choices that work now. The
// refusal's text is checked for each kind and each choice of the tool, so a choice one side gains and the other lacks fails here.
func TestAgentRecoveryRefusalNamesTheChoicesTheKindTakes(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "choicelead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "choiceworker")
	kinds := map[string]struct{ options, takes string }{
		recoverychoice.Paused:         {``, "continue, abandon, abandon_stop"},
		recoverychoice.BrokenSession:  {`{"phase":"broken_session"}`, "restart, abandon, abandon_stop"},
		recoverychoice.AnswerHeld:     {`{"phase":"answer_held"}`, "retry, abandon, abandon_stop"},
		recoverychoice.CompactionLoop: {`{"phase":"compaction_loop"}`, "continue, abandon, abandon_stop"},
	}
	n := 0
	for kind, tc := range kinds {
		for _, choice := range recoverychoice.ToolChoices {
			if choice == "abandon_stop" {
				continue // needs the stop permission, which is its own rule
			}
			n++
			itemID := fmt.Sprintf("inb_choice_%d", n)
			err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
				if choice == "continue" {
					// Continue resumes a paused agent; the synthetic item has no earlier pause of its own.
					if _, err := tx.Exec(`UPDATE agent SET desired='not_accepting' WHERE id=?`, worker.ID); err != nil {
						return err
					}
				}
				_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,lead_due_at,recovery_lead_id,created_at) VALUES (?,?,?,?,'agent',?,'recovery',?,'2099-01-01T00:00:00.000000000Z',?,?)`,
					itemID, f.project.ID, f.room.ID, worker.ID, worker.ID, tc.options, lead.ID, "2026-01-01T00:00:00.000000000Z")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			resetsBefore := compactionLoopResetCount(t, f, worker.ID)
			resp := f.toolPost(t, "/api/agent/recoveries/"+itemID+"/decision", leadKey, "choice-"+itemID, map[string]string{"choice": choice})
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			refused := resp.StatusCode == 409 && strings.Contains(string(body), `"invalid_transition"`)
			if taken := recoverychoice.Allows(kind, choice); taken == refused {
				t.Fatalf("%s %s: the table says taken=%t, the server answered %d %s", kind, choice, taken, resp.StatusCode, body)
			}
			if refused && !strings.Contains(string(body), "it takes "+tc.takes+" now") {
				t.Fatalf("%s %s: the refusal does not name %q: %s", kind, choice, tc.takes, body)
			}
			if refused && strings.Contains(string(body), "quarantine") {
				t.Fatalf("%s %s: the refusal talks of a quarantine: %s", kind, choice, body)
			}
			if !refused && (kind == recoverychoice.Paused || kind == recoverychoice.CompactionLoop) && choice == "continue" {
				want := 1
				if kind == recoverychoice.Paused {
					want = 0
				}
				if delta := compactionLoopResetCount(t, f, worker.ID) - resetsBefore; delta != want {
					t.Fatalf("%s %s: compaction-loop resets delta=%d want %d", kind, choice, delta, want)
				}
			}
		}
	}
}

func compactionLoopResetCount(t *testing.T, f *fixture, agentID string) int {
	t.Helper()
	count := 0
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop_reset' AND json_extract(payload_json,'$.reason')='continue'`, agentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}
