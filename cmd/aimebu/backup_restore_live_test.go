package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/auth"
	"github.com/hrubymar10/aimebu/v2/internal/sqliteutil"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

// ownerFixturePassword is the owner password daemonFixture hands the server through the environment; the seed's owner
// row must carry a hash of the same password for the login check after the restore.
const ownerFixturePassword = "correct horse battery staple"

// backupSeed is the data one live backup/restore round trip must carry back: rows across the surfaces restore
// moves (project, room, agent, message, attachment, settings, credential metadata) and the attachment file itself.
type backupSeed struct {
	projectName   string
	roomTitle     string
	agentSlug     string
	messageBody   string
	settingValue  string
	userLogin     string
	providerTool  string
	providerLabel string
	attachmentRel string
	attachmentOld string
}

func seedBackupDatabase(t *testing.T, root string) backupSeed {
	t.Helper()
	ownerHash, ownerParams, err := auth.HashPassword(ownerFixturePassword, auth.PasswordPolicy{Iterations: 500, SaltBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "server", "aimebu.sqlite")
	copyFixtureDatabase(t, path)
	db, err := sql.Open("sqlite", sqliteutil.DSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var roleID string
	if err := db.QueryRow(`SELECT id FROM role LIMIT 1`).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		// The owner with a real hash of the fixture password, so the restored server accepts a login: a seeded user row also
		// means the start skips its own owner bootstrap (BootstrapWithKeySink only creates when no user exists).
		{`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_owner','owner',?,?,'2026-11-27T00:00:00Z')`, []any{ownerHash, ownerParams}},
		{`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_backup','backup-user','hash','{}','2026-11-27T00:00:00Z')`, nil},
		{`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_backup','backup project',?,'2026-11-27T00:00:00Z')`, []any{root}},
		{`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES ('room_backup','prj_backup',0,'task','backup room','owner','2026-11-27T00:00:00Z')`, nil},
		// The owner is a member, or the /api/projects list of the restored install stays empty and the login proves nothing about the data.
		{`INSERT INTO membership(project_id,user_id,role) VALUES ('prj_backup','usr_owner','owner')`, nil},
		{`INSERT INTO machine(id,name,key_hash,approved) VALUES ('machine_backup','host','hash',1)`, nil},
		{`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('checkout_backup','prj_backup','machine_backup',?)`, []any{root}},
		{`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES ('agent_backup','backup agent','prj_backup',?,'fake','test','test','fake','machine_backup','checkout_backup','hash','owner','2026-11-27T00:00:00Z')`, []any{roleID}},
		{`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at) VALUES ('message_backup',1,'room_backup','system','system','backup message','[]','2026-11-27T00:00:00Z')`, nil},
		{`UPDATE seq_counter SET value=1 WHERE id=1`, nil},
		{`INSERT INTO global_setting(key,value,updated_at) VALUES ('backup_probe_setting','kept setting','2026-11-27T00:00:00Z')`, nil},
		// Credential metadata only: the store keeps secrets in live credential files outside the data root, never in this table.
		{`INSERT INTO provider_account(id,tool,machine_id,label,owner_user_id) VALUES ('pa_backup','codex','machine_backup','backup account','usr_owner')`, nil},
	} {
		if _, err := db.Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	insertBackupAttachment(t, root, "kept", "attachment payload")
	return backupSeed{
		projectName:   "backup project",
		roomTitle:     "backup room",
		agentSlug:     "backup agent",
		messageBody:   "backup message",
		settingValue:  "kept setting",
		userLogin:     "backup-user",
		providerTool:  "codex",
		providerLabel: "backup account",
		attachmentRel: filepath.Join("server", "attachments", "kept.bin"),
		attachmentOld: "attachment payload",
	}
}

// readBackupSeed reads the seeded surfaces from a database nobody else has open, so it works on the source before
// the server starts and on the restored copy before the restored server starts.
func readBackupSeed(t *testing.T, path string) backupSeed {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteutil.DSN(path, true))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity = %q, %v", integrity, err)
	}
	var seed backupSeed
	for _, check := range []struct {
		query string
		into  *string
	}{
		{`SELECT name FROM project WHERE id='prj_backup'`, &seed.projectName},
		{`SELECT title FROM room WHERE id='room_backup'`, &seed.roomTitle},
		{`SELECT slug FROM agent WHERE id='agent_backup'`, &seed.agentSlug},
		{`SELECT body FROM message WHERE id='message_backup'`, &seed.messageBody},
		{`SELECT value FROM global_setting WHERE key='backup_probe_setting'`, &seed.settingValue},
		{`SELECT login FROM user WHERE id='usr_backup'`, &seed.userLogin},
		{`SELECT tool FROM provider_account WHERE id='pa_backup'`, &seed.providerTool},
		{`SELECT label FROM provider_account WHERE id='pa_backup'`, &seed.providerLabel},
	} {
		if err := db.QueryRow(check.query).Scan(check.into); err != nil {
			t.Fatalf("%s: %v", check.query, err)
		}
	}
	var absolute string
	if err := db.QueryRow(`SELECT path FROM attachment WHERE id='kept'`).Scan(&absolute); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Dir(filepath.Dir(filepath.Dir(absolute))), absolute)
	if err != nil {
		t.Fatal(err)
	}
	seed.attachmentRel = filepath.ToSlash(rel)
	body, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(absolute))), filepath.FromSlash(seed.attachmentRel)))
	if err != nil {
		t.Fatal(err)
	}
	seed.attachmentOld = string(body)
	return seed
}

func compareBackupSeed(t *testing.T, want, got backupSeed) {
	t.Helper()
	if want != got {
		t.Fatalf("restored data differs:\nwant %+v\ngot  %+v", want, got)
	}
}

func waitForServerAnswer(t *testing.T, base string) {
	t.Helper()
	// Generous like the other waits on a detached start (waitGenerouslyForADetachedStart): the limit is a ceiling a healthy start
	// never reaches, and under the whole race suite one has taken about 40 s.
	deadline := time.Now().Add(detachedStartTestLimit)
	for {
		resp, err := testHTTP.Get(base + "/")
		if err == nil {
			resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server at %s never answered: %v", base, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func ownerClient(t *testing.T, base string) *http.Client {
	t.Helper()
	body := strings.NewReader(`{"login":"owner","password":"` + ownerFixturePassword + `"}`)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	login, err := client.Post(base+"/api/login", "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	login.Body.Close()
	if login.StatusCode != http.StatusOK {
		t.Fatalf("owner login status = %d", login.StatusCode)
	}
	return client
}

// TestRestoreFromLiveServerBackupEndToEnd closes the loop the command exists for: a backup taken while the real
// server runs (the doctor-key HTTP snapshot), a wipe, a restore, and a server that starts on the restored data,
// passes doctor and serves the same rows. Everything runs in the test's isolated root (see daemonFixture).
func TestRestoreFromLiveServerBackupEndToEnd(t *testing.T) {
	home, _ := daemonFixture(t)
	// The config root sits below the test's temporary directory, so the .pre-restore sibling restore leaves behind
	// is cleaned with it.
	root := filepath.Join(home, "data")
	t.Setenv("AIMEBU_CONFIG_DIR", root)
	want := seedBackupDatabase(t, root)

	waitGenerouslyForADetachedStart(t)
	if code, out, errOut := runServerStart(t); code != 0 {
		t.Fatalf("first start: %d %q %q", code, out, errOut)
	}
	base := "http://127.0.0.1:" + strconv.Itoa(daemonPort(t))
	waitForServerAnswer(t, base)

	// Backup through the real command while the server runs: the snapshot must come over the doctor-key channel, which
	// the server writes late in its start, so wait for it instead of racing the startup.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "server", "doctor.key")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the server never wrote its doctor key")
		}
		time.Sleep(50 * time.Millisecond)
	}
	archiveDir, err := os.MkdirTemp(packageTestRoot, "live-backup-")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(archiveDir, "live.tar.gz")
	var backupOut, backupErr bytes.Buffer
	if code := run([]string{"backup", "--out", archive}, &backupOut, &backupErr); code != 0 {
		t.Fatalf("backup: %d %q %q", code, backupOut.String(), backupErr.String())
	}
	if _, err := os.Stat(archive); err != nil {
		t.Fatal(err)
	}

	if code, out, errOut := runServerAction("stop"); code != 0 {
		t.Fatalf("stop: %d %q %q", code, out, errOut)
	}
	// Wipe: restore must rebuild a working install from the archive alone.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	var restoreOut, restoreErr bytes.Buffer
	if code := run([]string{"restore", archive, "--yes"}, &restoreOut, &restoreErr); code != 0 {
		t.Fatalf("restore: %d %q %q", code, restoreOut.String(), restoreErr.String())
	}
	if !strings.Contains(restoreOut.String(), "Restored "+root) {
		t.Fatalf("restore output: %q", restoreOut.String())
	}

	compareBackupSeed(t, want, readBackupSeed(t, filepath.Join(root, "server", "aimebu.sqlite")))
	if got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(want.attachmentRel))); err != nil || string(got) != want.attachmentOld {
		t.Fatalf("restored attachment: %q %v", got, err)
	}

	// The restored install starts, answers, and passes doctor.
	if code, out, errOut := runServerStart(t); code != 0 {
		t.Fatalf("restored start: %d %q %q", code, out, errOut)
	}
	base = "http://127.0.0.1:" + strconv.Itoa(daemonPort(t))
	waitForServerAnswer(t, base)

	var doctorOut, doctorErr bytes.Buffer
	if code := run([]string{"doctor"}, &doctorOut, &doctorErr); code != 0 || strings.Contains(doctorOut.String(), "✗") {
		t.Fatalf("doctor: code=%d\nstdout:\n%s\nstderr:\n%s", code, doctorOut.String(), doctorErr.String())
	}

	// The restored server serves the restored data: the owner logs in and sees the seeded project.
	client := ownerClient(t, base)
	projects, err := client.Get(base + "/api/projects")
	if err != nil {
		t.Fatal(err)
	}
	defer projects.Body.Close()
	projectsBody, err := io.ReadAll(projects.Body)
	if err != nil {
		t.Fatal(err)
	}
	if projects.StatusCode != http.StatusOK || !strings.Contains(string(projectsBody), want.projectName) {
		t.Fatalf("projects after restore: status=%d body=%q", projects.StatusCode, string(projectsBody))
	}

	if code, out, errOut := runServerAction("stop"); code != 0 {
		t.Fatalf("final stop: %d %q %q", code, out, errOut)
	}
}

// TestRestoreRefusesRunningSupervisor covers the other half of the refusal: a supervisor holds its journal lock on
// the target, so restore refuses before it touches the data root.
func TestRestoreRefusesRunningSupervisor(t *testing.T) {
	root, archive := backupFixture(t)
	config, err := resolveServerConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := makeBackup(context.Background(), config, root, archive, io.Discard); err != nil {
		t.Fatal(err)
	}
	journal, err := supervisor.OpenJournal(context.Background(), filepath.Join(root, "supervisor", "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	// The journal holder is this test process, which no probe would believe is a supervisor: describe it as one, the way
	// the real supervisor's command line looks (an executable named aimebu run with the supervisor subcommand).
	previous := processInfo
	processInfo = func(int) (string, string, error) { return "", "/usr/local/bin/aimebu supervisor", nil }
	defer func() { processInfo = previous }()
	if err := restoreArchive(context.Background(), root, archive, true, io.Discard); err == nil || !strings.Contains(err.Error(), "supervisor is running") {
		t.Fatalf("running supervisor: %v", err)
	}
}
