package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestCompactAgentWorkerMayCompactItselfOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "selfworker")
	other, otherKey := f.createToolAgentNamed(t, "role_worker_default", "otherworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='pi' WHERE id=? OR id=?`, worker.ID, other.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,native_session_id,native_session_started_at,start_mode,started_at)
			VALUES ('ses_self_compact',?,0,'self-compact-session',?,'native_resume',?)`, worker.ID, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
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
	read := func(resp *http.Response) (int, string) {
		t.Helper()
		defer resp.Body.Close()
		buf, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(buf)
	}
	if status, body := read(f.toolPost(t, "/api/agent/agents/"+worker.ID+"/compact", workerKey, "compact-self", map[string]int{"rev": 0})); status != http.StatusOK || !strings.Contains(body, worker.ID) {
		t.Fatalf("self status=%d body=%s", status, body)
	}
	if status, _ := read(f.toolPost(t, "/api/agent/agents/"+other.ID+"/compact", workerKey, "compact-other", map[string]int{"rev": 0})); status != http.StatusForbidden {
		t.Fatalf("other-worker target status=%d", status)
	}
	if status, _ := read(f.toolPost(t, "/api/agent/agents/"+worker.ID+"/compact", otherKey, "compact-foreign", map[string]int{"rev": 0})); status != http.StatusForbidden {
		t.Fatalf("foreign caller status=%d", status)
	}
	if status, _ := read(f.toolPost(t, "/api/agent/agents/self/compact", workerKey, "compact-self-placeholder", map[string]int{"rev": 0})); status != http.StatusConflict {
		t.Fatalf("self placeholder replay status=%d (idempotent retry of the same queued request is a conflict, not 403)", status)
	}
}
