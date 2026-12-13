package store

import (
	"context"
	"strings"
	"testing"
)

// A codex or vibe model in a role's effective pool that the price list does
// not price raises one notable system event for the project, naming the role
// and the model; a priced model does not, the event does not repeat on a
// restart, and a harness that reports its own cost never raises it.
func TestDetectUnpricedPoolModels(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('l_cx','mch_test','codex','native','codex',1)`); err != nil {
		t.Fatal(err)
	}
	setPool := func(t *testing.T, items string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE role SET spawn_defaults_json=? WHERE id='role_test'`, items); err != nil {
			t.Fatal(err)
		}
	}
	setPool(t, `[{"launcher_id":"l_cx","model":"gpt-6.9-unknown"},{"launcher_id":"l_cx","model":"gpt-6-sol"}]`)
	read := func(t *testing.T) (count int, payload string) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='pricing_missing' AND project_id=?`, f.project.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='pricing_missing' AND project_id=? ORDER BY seq DESC LIMIT 1`, f.project.ID).Scan(&payload); err != nil {
				t.Fatal(err)
			}
		}
		return count, payload
	}
	if err := s.DetectUnpricedPoolModels(ctx); err != nil {
		t.Fatal(err)
	}
	count, payload := read(t)
	if count != 1 || !strings.Contains(payload, `"role":"worker"`) || !strings.Contains(payload, `"name":"gpt-6.9-unknown"`) || strings.Contains(payload, "gpt-6-sol") {
		t.Fatalf("first scan: %d events, payload %s", count, payload)
	}
	if IsNotableSystemEvent("pricing_missing", payload) != true {
		t.Fatal("the warning is not notable")
	}
	// A restart with the same set adds nothing.
	if err := s.DetectUnpricedPoolModels(ctx); err != nil {
		t.Fatal(err)
	}
	if count, _ := read(t); count != 1 {
		t.Fatalf("a restart repeated the warning: %d events", count)
	}
	// The project override is the effective pool: it can raise a warning the
	// global pool does not.
	setPool(t, `[{"launcher_id":"l_cx","model":"gpt-6-sol"}]`)
	if _, err := s.db.Exec(`INSERT INTO project_role_spawn_default(project_id,role_id,items_json,pick_mode) VALUES (?, 'role_test', ?, 'in_turn')`,
		f.project.ID, `[{"launcher_id":"l_cx","model":"gpt-6.8-unknown"}]`); err != nil {
		t.Fatal(err)
	}
	if err := s.DetectUnpricedPoolModels(ctx); err != nil {
		t.Fatal(err)
	}
	if count, payload := read(t); count != 2 || !strings.Contains(payload, "gpt-6.8-unknown") {
		t.Fatalf("the project override: %d events, payload %s", count, payload)
	}
	// A harness that reports its own cost needs no price.
	if _, err := s.db.Exec(`UPDATE machine_launcher SET tool='claude' WHERE id='l_cx'`); err != nil {
		t.Fatal(err)
	}
	setPool(t, `[{"launcher_id":"l_cx","model":"gpt-6.9-unknown"}]`)
	if _, err := s.db.Exec(`DELETE FROM project_role_spawn_default WHERE project_id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DetectUnpricedPoolModels(ctx); err != nil {
		t.Fatal(err)
	}
	if count, _ := read(t); count != 2 {
		t.Fatalf("a claude pool raised a pricing warning: %d events", count)
	}
}
