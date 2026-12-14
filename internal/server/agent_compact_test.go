package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestCompactAgentQueuesSupportedSessionAndRejectsUnsupportedTarget(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "compactlead")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "compactworker")
	path := "/api/agent/agents/" + worker.ID + "/compact"
	call := func(key, requestKey string) (int, string) {
		t.Helper()
		resp := f.toolPost(t, path, key, requestKey, map[string]int{"rev": 0})
		defer resp.Body.Close()
		buf, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(buf)
	}
	// A worker passes the handler for its own session now and stops at the adapter check (its fake tool has no
	// explicit compaction): the self-target authorization happens before the adapter refusal.
	if status, body := call(workerKey, "compact-self"); status != http.StatusConflict || !strings.Contains(body, "compaction_unsupported") {
		t.Fatalf("worker self compact status=%d body=%s", status, body)
	}
	if status, body := call(leadKey, "compact-unsupported"); status != http.StatusConflict || !strings.Contains(body, "compaction_unsupported") || !strings.Contains(body, "fake") {
		t.Fatalf("unsupported status=%d body=%s", status, body)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='pi' WHERE id=?`, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,native_session_id,native_session_started_at,start_mode,started_at)
			VALUES ('ses_compact_test',?,0,'compact-session',?,'native_resume',?)`, worker.ID, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, supportsCompactRequest: true}
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		f.srv.machineMu.Lock()
		delete(f.srv.machines, f.machineID)
		f.srv.machineMu.Unlock()
	})
	if status, body := call(leadKey, "compact-first"); status != http.StatusOK || !strings.Contains(body, worker.ID) {
		t.Fatalf("queue status=%d body=%s", status, body)
	}
	if status, _ := call(leadKey, "compact-first"); status != http.StatusOK {
		t.Fatalf("replay status=%d", status)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: f.ownerUserID(t),
		Body: "@" + worker.ID + " next task"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := f.db.PrepareDispatch(t.Context(), worker.ID, "")
	if err != nil || !ready || delivery.CompactRequestID == "" {
		t.Fatalf("next turn: ready=%t request=%q err=%v", ready, delivery.CompactRequestID, err)
	}
	if status, _ := call(leadKey, "compact-again"); status != http.StatusConflict {
		t.Fatalf("duplicate status=%d", status)
	}
	var queued int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agent_context_compact WHERE agent_id=?`, worker.ID).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("queued=%d err=%v", queued, err)
	}
	frame, err := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Compaction, AgentID: worker.ID,
		Generation: delivery.Generation, TurnID: delivery.TurnID, SourceEventID: "manual-" + delivery.CompactRequestID,
		Compaction: &adapter.Compaction{PreTokens: 1200, PostTokens: 150}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordTurnEvent(t.Context(), delivery.TurnID, worker.ID, "manual-"+delivery.CompactRequestID,
		"compaction", "", frame); err != nil {
		t.Fatal(err)
	}
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agent_context_compact WHERE agent_id=?`, worker.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("pending after event=%d err=%v", queued, err)
	}
	var status string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT json_extract(payload_json,'$.status') FROM event WHERE kind='agent_context_compact_result' AND agent_id=?`, worker.ID).Scan(&status); err != nil || status != "done" {
		t.Fatalf("success result=%q err=%v", status, err)
	}
}

func TestCompactAgentRefusesSupervisorWithoutRequestCapability(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "compactoldlead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "compactoldworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='pi' WHERE id=?`, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,native_session_id,native_session_started_at,start_mode,started_at)
			VALUES ('ses_compact_old',?,0,'compact-session',?,'native_resume',?)`, worker.ID, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID}
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		f.srv.machineMu.Lock()
		delete(f.srv.machines, f.machineID)
		f.srv.machineMu.Unlock()
	})
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/compact", leadKey, "compact-old-supervisor", map[string]int{"rev": 0})
	defer resp.Body.Close()
	buf, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(buf), "compact_unsupported") || !strings.Contains(string(buf), "newer supervisor") {
		t.Fatalf("old supervisor status=%d body=%s", resp.StatusCode, buf)
	}
	var queued int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agent_context_compact WHERE agent_id=?`, worker.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued=%d err=%v", queued, err)
	}
}

func TestCompactAgentDowngradedSupervisorSettlesFailureAndDeliversTurn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "compactdowngradelead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "compactdowngradeworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='pi' WHERE id=?`, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,native_session_id,native_session_started_at,start_mode,started_at)
			VALUES ('ses_compact_downgrade',?,0,'compact-session',?,'native_resume',?)`, worker.ID, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: f.machineID, keyHash: machine.KeyHash, supportsCompactRequest: true,
		sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{worker.ID: 0}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		f.srv.machineMu.Lock()
		delete(f.srv.machines, f.machineID)
		f.srv.machineMu.Unlock()
	})
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/compact", leadKey, "compact-downgrade", map[string]int{"rev": 0})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("queue status=%d", resp.StatusCode)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: f.ownerUserID(t), Body: "@" + worker.ID + " next task"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := f.db.PrepareDispatch(t.Context(), worker.ID, "")
	if err != nil || !ready || delivery.CompactRequestID == "" {
		t.Fatalf("next turn: ready=%t request=%q err=%v", ready, delivery.CompactRequestID, err)
	}
	conn.supportsCompactRequest = false // the supervisor reconnected on an older build before delivery
	if err := f.srv.Dispatch(t.Context(), delivery); err != nil {
		t.Fatal(err)
	}
	select {
	case sent := <-conn.sendQueue:
		if sent.Type != protocol.Deliver || sent.Delivery().CompactRequestID != "" {
			t.Fatalf("delivered frame=%+v", sent)
		}
	default:
		t.Fatal("turn was not delivered")
	}
	var queued int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agent_context_compact WHERE agent_id=?`, worker.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("pending=%d err=%v", queued, err)
	}
	var status, reason string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT json_extract(payload_json,'$.status'),json_extract(payload_json,'$.error') FROM event WHERE kind='agent_context_compact_result' AND agent_id=?`, worker.ID).Scan(&status, &reason); err != nil || status != "failed" || !strings.Contains(reason, "newer supervisor") {
		t.Fatalf("result=%q reason=%q err=%v", status, reason, err)
	}
}

func TestCompactAgentFailedCompactionSettlesRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, _ := f.createToolAgentNamed(t, "role_leader_default", "compactfaillead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "compactfailworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='pi' WHERE id=?`, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,native_session_id,native_session_started_at,start_mode,started_at)
			VALUES ('ses_compact_fail',?,0,'compact-session',?,'native_resume',?)`, worker.ID, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
		if err != nil {
			return err
		}
		_, err = tx.RequestAgentCompact(worker.ID, lead.ID, 0, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: f.ownerUserID(t), Body: "@" + worker.ID + " next task"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := f.db.PrepareDispatch(t.Context(), worker.ID, "")
	if err != nil || !ready || delivery.CompactRequestID == "" {
		t.Fatalf("next turn: ready=%t request=%q err=%v", ready, delivery.CompactRequestID, err)
	}
	frame, err := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Compaction, AgentID: worker.ID,
		Generation: delivery.Generation, TurnID: delivery.TurnID, SourceEventID: "manual-" + delivery.CompactRequestID,
		Result: "failed", Message: "compact failed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordTurnEvent(t.Context(), delivery.TurnID, worker.ID, "manual-"+delivery.CompactRequestID,
		"compaction", "compact failed", frame); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agent_context_compact WHERE agent_id=?`, worker.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("pending=%d err=%v", queued, err)
	}
	var status, reason string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT json_extract(payload_json,'$.status'),json_extract(payload_json,'$.error') FROM event WHERE kind='agent_context_compact_result' AND agent_id=?`, worker.ID).Scan(&status, &reason); err != nil || status != "failed" || reason != "compact failed" {
		t.Fatalf("result=%q reason=%q err=%v", status, reason, err)
	}
	messages, err := f.db.ListMessagesAfter(t.Context(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	notified := false
	for _, message := range messages {
		if message.AuthorKind == "system" && strings.Contains(message.Body, "compact failed") && message.TargetsJSON == "[]" {
			notified = true
		}
	}
	if !notified {
		t.Fatal("room did not receive a routine failure notice")
	}
}

func TestPersonCompactAuthorizationAndResultCard(t *testing.T) {
	f := newFixture(t)
	f.seed()
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "compactpersonworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='pi' WHERE id=?`, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,native_session_id,native_session_started_at,start_mode,started_at)
			VALUES ('ses_compact_person',?,0,'compact-session',?,'native_resume',?)`, worker.ID, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, supportsCompactRequest: true}
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		f.srv.machineMu.Lock()
		delete(f.srv.machines, f.machineID)
		f.srv.machineMu.Unlock()
	})
	type account struct {
		name   string
		cookie *http.Cookie
		csrf   string
		allow  bool
	}
	accounts := []account{{name: "owner", allow: true}}
	for _, entry := range []struct{ name, role string }{{"operator", "operator"}, {"roommember", ""}, {"outsider", ""}} {
		cookie, csrf := registerSecondUser(t, f, entry.name)
		person, err := f.db.UserByLogin(t.Context(), entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			if entry.role != "" {
				_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, person.ID, entry.role)
				return err
			}
			if entry.name == "roommember" {
				return tx.AddMember(f.room.ID, "user", person.ID)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		accounts = append(accounts, account{entry.name, cookie, csrf, entry.name != "outsider"})
	}
	for _, actor := range accounts {
		t.Run(actor.name, func(t *testing.T) {
			var resp *http.Response
			if actor.cookie == nil {
				resp = f.request(http.MethodPost, "/api/agents/"+worker.ID+"/compact", map[string]int{"rev": 0}, true)
			} else {
				resp = f.requestAs(t, actor.cookie, actor.csrf, http.MethodPost, "/api/agents/"+worker.ID+"/compact", map[string]int{"rev": 0})
			}
			defer resp.Body.Close()
			if !actor.allow {
				if resp.StatusCode != http.StatusForbidden {
					t.Fatalf("outsider status=%d", resp.StatusCode)
				}
				return
			}
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("request status=%d body=%s", resp.StatusCode, body)
			}
			var requesterID, requesterKind, requestID string
			if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id,requested_by_kind,requested_by_id FROM agent_context_compact WHERE agent_id=?`, worker.ID).Scan(&requestID, &requesterKind, &requesterID); err != nil {
				t.Fatal(err)
			}
			if requesterKind != "user" {
				t.Fatalf("requester kind=%q", requesterKind)
			}
			if err := f.db.SettleAgentCompact(t.Context(), requestID, worker.ID, "failed", "compact failed"); err != nil {
				t.Fatal(err)
			}
			var kind, storedRequester string
			if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT kind,json_extract(payload_json,'$.requested_by_id') FROM event WHERE agent_id=? AND kind='agent_compact_failed' ORDER BY rowid DESC LIMIT 1`, worker.ID).Scan(&kind, &storedRequester); err != nil || kind != "agent_compact_failed" || storedRequester != requesterID {
				t.Fatalf("result kind=%q requester=%q err=%v", kind, storedRequester, err)
			}
			states, err := f.db.AgentCompactStatesForRoom(t.Context(), f.room.ID, requesterID)
			if err != nil {
				t.Fatal(err)
			}
			if got := states[worker.ID]; !got.CanRequest || got.State == nil || got.State.Status != "failed" || got.State.Error != "compact failed" {
				t.Fatalf("card state=%+v", got)
			}
		})
	}
}

func TestListAgentsReportsCompactionCapability(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "caplead")
	native, _ := f.createToolAgentNamed(t, "role_worker_default", "capnative")
	docker, _ := f.createToolAgentNamed(t, "role_worker_default", "capdocker")
	codex, _ := f.createToolAgentNamed(t, "role_worker_default", "capcodex")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		for _, set := range []struct{ id, tool, variant string }{
			{native.ID, "opencode", "native"},
			{docker.ID, "opencode", "docker"},
			{codex.ID, "codex", "docker"},
		} {
			if _, err := tx.Exec(`UPDATE agent SET tool=?,variant=? WHERE id=?`, set.tool, set.variant, set.id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolRequest(t, "/api/agent/agents", leadKey)
	defer resp.Body.Close()
	var answer struct {
		Agents []struct {
			ID         string `json:"id"`
			CanCompact bool   `json:"can_compact"`
		} `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, agent := range answer.Agents {
		got[agent.ID] = agent.CanCompact
	}
	if !got[native.ID] || got[docker.ID] || !got[codex.ID] {
		t.Fatalf("can_compact native=%t docker=%t codex=%t, want true, false, true", got[native.ID], got[docker.ID], got[codex.ID])
	}
}
