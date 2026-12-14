package store

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Migration 199 rebuilds harness_provider to the provider id alone: the endpoint, the key variable's name and the token limits are the machine's
// own OpenCode config now, read at every start, so the columns are dropped rather than left in place dead. A saved provider keeps its id and its
// place in the owner's order, and the server log names every dropped provider (id, endpoint, key variable NAME) so one that existed only in
// aimebu can be added to the machine's config after the upgrade.
func TestMigration199KeepsTheProviderIDsOnly(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m199.sqlite"), 198)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_m199','host','hash',1,1,'2026-01-01T00:00:00Z')`,
		`INSERT INTO machine_launcher(id,machine_id,tool,name,label,command,enabled,containerized) VALUES ('lch_m199','mch_m199','opencode','native','OpenCode','opencode',1,0)`,
		`INSERT INTO harness_provider(launcher_id,id,name,npm,base_url,key_env,context_tokens,output_tokens,position) VALUES
			('lch_m199','corp-llm','Corp','@ai-sdk/openai-compatible','https://llm.example.com/v1','CORP_KEY',128000,8192,0),
			('lch_m199','lab-llm','Lab','@ai-sdk/openai-compatible','http://127.0.0.1:8080/v1','',0,0,1)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// The key variable's name is logged; its value never is, even when the process has it in its environment.
	const secret = "sk-migration-199-must-not-be-logged"
	t.Setenv("CORP_KEY", secret)
	var buffer strings.Builder
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buffer.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if err := migrateUpTo(context.Background(), db, 199); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	text := buffer.String()
	mu.Unlock()
	for _, want := range []string{
		"migration 199: harness lch_m199 provider corp-llm dropped: endpoint https://llm.example.com/v1, key variable CORP_KEY",
		"migration 199: harness lch_m199 provider lab-llm dropped: endpoint http://127.0.0.1:8080/v1, key variable none",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the log lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, secret) {
		t.Fatalf("the log carries the key's value:\n%s", text)
	}
	rows, err := db.Query(`SELECT id,position FROM harness_provider WHERE launcher_id='lch_m199' ORDER BY position`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	var positions []int
	for rows.Next() {
		var id string
		var position int
		if err := rows.Scan(&id, &position); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		positions = append(positions, position)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "corp-llm" || ids[1] != "lab-llm" || positions[0] != 0 || positions[1] != 1 {
		t.Fatalf("providers after the migration: %v %v", ids, positions)
	}
	// No column of the old shape is left to be read by mistake, and the id is still the key with the harness.
	columns := map[string]bool{}
	cols, err := db.Query(`PRAGMA table_info(harness_provider)`)
	if err != nil {
		t.Fatal(err)
	}
	for cols.Next() {
		var cid int
		var name, kind string
		var notNull, primaryKey int
		var fallback any
		if err := cols.Scan(&cid, &name, &kind, &notNull, &fallback, &primaryKey); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	cols.Close()
	if len(columns) != 3 || !columns["launcher_id"] || !columns["id"] || !columns["position"] {
		t.Fatalf("columns after the migration: %v", columns)
	}
	if _, err := db.Exec(`INSERT INTO harness_provider(launcher_id,id,position) VALUES ('lch_m199','corp-llm',2)`); err == nil {
		t.Fatal("a second row with the same id was accepted")
	}
	if _, err := db.Exec(`DELETE FROM machine_launcher WHERE id='lch_m199'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT COUNT(*) FROM harness_provider WHERE launcher_id='lch_m199'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("providers left after removing the harness: %d %v", left, err)
	}
}
