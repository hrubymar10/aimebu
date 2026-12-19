package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func databaseBeforeLatestMigration(t *testing.T, path string) *sql.DB {
	t.Helper()
	db := databaseAtVersion(t, path, migrations[len(migrations)-2].version)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE backup_probe (value TEXT); INSERT INTO backup_probe(value) VALUES ('committed WAL data')`); err != nil {
		t.Fatal(err)
	}
	return db
}

func migrationBackupFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if migrationBackupName.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// checkBackupVerification parses the .verified sidecar next to a backup and
// checks it against the file: version, file name, size, SHA-256, check and
// result, verification time and the schema range.
func checkBackupVerification(t *testing.T, backupPath string, from, to int) {
	t.Helper()
	raw, err := os.ReadFile(backupPath + verificationSuffix)
	if err != nil {
		t.Fatalf("verification sidecar: %v", err)
	}
	if info, err := os.Stat(backupPath + verificationSuffix); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("verification sidecar mode = %v, %v", info, err)
	}
	var record MigrationVerification
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("verification sidecar is not JSON: %v", err)
	}
	data, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	want := MigrationVerification{
		Version:    MigrationVerificationVersion,
		File:       filepath.Base(backupPath),
		Size:       int64(len(data)),
		SHA256:     hex.EncodeToString(sum[:]),
		Check:      "integrity_check",
		Result:     "ok",
		SchemaFrom: from,
		SchemaTo:   to,
	}
	if record.Version != want.Version || record.File != want.File || record.Size != want.Size ||
		record.SHA256 != want.SHA256 || record.Check != want.Check || record.Result != want.Result ||
		record.SchemaFrom != want.SchemaFrom || record.SchemaTo != want.SchemaTo {
		t.Fatalf("verification record = %+v, want %+v", record, want)
	}
	if _, err := time.Parse(time.RFC3339Nano, record.VerifiedAt); err != nil {
		t.Fatalf("verification time %q: %v", record.VerifiedAt, err)
	}
}

func TestOpenBacksUpPendingMigrationAndIncludesWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server", "aimebu.sqlite")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	old := databaseBeforeLatestMigration(t, path)
	opened, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	_ = old
	dir := filepath.Join(filepath.Dir(path), "backups")
	names := migrationBackupFiles(t, dir)
	if len(names) != 1 || !strings.Contains(names[0], fmt.Sprintf("-%d-to-%d-", migrations[len(migrations)-2].version, LatestSchemaVersion())) {
		t.Fatalf("backups = %v", names)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("backup folder should hold the backup and its .verified sidecar: %v", entries)
	}
	for _, entry := range entries {
		if entry.Name() != names[0] && entry.Name() != names[0]+verificationSuffix {
			t.Fatalf("unexpected backup folder entry: %v", entry.Name())
		}
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("backup directory mode = %v, %v", info, err)
	}
	backupPath := filepath.Join(dir, names[0])
	if info, err := os.Stat(backupPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("backup file mode = %v, %v", info, err)
	}
	if err := verifyMigrationBackup(context.Background(), backupPath); err != nil {
		t.Fatal(err)
	}
	checkBackupVerification(t, backupPath, migrations[len(migrations)-2].version, LatestSchemaVersion())
	copy, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	var version int
	var value string
	if err := copy.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != migrations[len(migrations)-2].version {
		t.Fatalf("backup version = %d, %v", version, err)
	}
	if err := copy.QueryRow(`SELECT value FROM backup_probe`).Scan(&value); err != nil || value != "committed WAL data" {
		t.Fatalf("backup probe = %q, %v", value, err)
	}
	if err := opened.db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != LatestSchemaVersion() {
		t.Fatalf("upgraded version = %d, %v", version, err)
	}
}

func TestOpenSkipsBackupForFreshAndCurrentDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu.sqlite")
	first, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := os.Lstat(filepath.Join(filepath.Dir(path), "backups")); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup directory: %v", err)
	}
}

func TestOpenAbortsMigrationWhenBackupCannotBeCreated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu.sqlite")
	db := databaseBeforeLatestMigration(t, path)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "backups"), []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), path, Options{}); err == nil || !strings.Contains(err.Error(), "pre-migration backup") {
		t.Fatalf("Open error = %v", err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != migrations[len(migrations)-2].version {
		t.Fatalf("migration ran after backup failure: version = %d, %v", version, err)
	}
}

func TestMigrationBackupIntegrityRejectsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.sqlite")
	if err := os.WriteFile(path, []byte("not a SQLite database"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyMigrationBackup(context.Background(), path); err == nil {
		t.Fatal("corrupt backup passed integrity check")
	}
}

func TestMigrationBackupRotationFailureDoesNotBlockUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu.sqlite")
	db := databaseBeforeLatestMigration(t, path)
	if err := backupBeforeMigration(context.Background(), db, path, migrations[len(migrations)-2].version, LatestSchemaVersion(), func(string, string) error {
		return errors.New("old backup could not be removed")
	}); err != nil {
		t.Fatalf("verified backup rejected because rotation failed: %v", err)
	}
	dir := filepath.Join(filepath.Dir(path), "backups")
	names := migrationBackupFiles(t, dir)
	if len(names) != 1 {
		t.Fatalf("verified backup missing after rotation warning: %v", names)
	}
	if err := verifyMigrationBackup(context.Background(), filepath.Join(dir, names[0])); err != nil {
		t.Fatal(err)
	}
	if err := migrate(context.Background(), db); err != nil {
		t.Fatalf("migration after rotation warning: %v", err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != LatestSchemaVersion() {
		t.Fatalf("version = %d, %v", version, err)
	}
}

func TestOpenKeepsFreshBackupWhenOlderNamesHaveFutureTimestamps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu.sqlite")
	databaseBeforeLatestMigration(t, path)
	dir := filepath.Join(filepath.Dir(path), "backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for day := 1; day <= 5; day++ {
		name := fmt.Sprintf("aimebu-pre-migrate-1-to-2-209901%02dT000000.000000000Z.sqlite", day)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("older copy"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	orphan := filepath.Join(dir, "aimebu-pre-migrate-1-to-2-20990201T000000.000000000Z.sqlite-wal")
	if err := os.WriteFile(orphan, []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan sidecar retained: %v", err)
	}
	names := migrationBackupFiles(t, dir)
	if len(names) != migrationBackupKeep {
		t.Fatalf("kept backups = %v", names)
	}
	var fresh string
	for _, name := range names {
		if !strings.Contains(name, "-2099") {
			fresh = name
		}
	}
	if fresh == "" {
		t.Fatalf("newly verified backup was rotated away: %v", names)
	}
	if err := verifyMigrationBackup(context.Background(), filepath.Join(dir, fresh)); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationBackupRotationRemovesSidecarWithBackup(t *testing.T) {
	dir := t.TempDir()
	fresh := "aimebu-pre-migrate-1-to-2-20261020T000000.000000000Z.sqlite"
	var keptSidecars []string
	write := func(name string) {
		t.Helper()
		for _, path := range []string{filepath.Join(dir, name), filepath.Join(dir, name+verificationSuffix)} {
			if err := os.WriteFile(path, []byte("backup"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for day := 1; day <= 6; day++ {
		name := fmt.Sprintf("aimebu-pre-migrate-1-to-2-202610%02dT000000.000000000Z.sqlite", day)
		write(name)
		if day >= 3 {
			keptSidecars = append(keptSidecars, name+verificationSuffix)
		}
	}
	write(fresh)
	// A sidecar whose backup is already gone is an orphan and is cleaned too.
	orphan := "aimebu-pre-migrate-1-to-2-20260901T000000.000000000Z.sqlite.verified"
	if err := os.WriteFile(filepath.Join(dir, orphan), []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := rotateMigrationBackups(dir, fresh); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"aimebu-pre-migrate-1-to-2-20261001T000000.000000000Z.sqlite",
		"aimebu-pre-migrate-1-to-2-20261002T000000.000000000Z.sqlite",
		"aimebu-pre-migrate-1-to-2-20261001T000000.000000000Z.sqlite.verified",
		"aimebu-pre-migrate-1-to-2-20261002T000000.000000000Z.sqlite.verified",
		orphan,
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s retained with its backup removed: %v", name, err)
		}
	}
	for _, name := range append([]string{fresh, fresh + verificationSuffix}, keptSidecars...) {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("kept file missing: %s: %v", name, err)
		}
	}
}

func TestMigrationBackupRotationContinuesAfterRemoveFailures(t *testing.T) {
	dir := t.TempDir()
	fresh := "aimebu-pre-migrate-1-to-2-20261020T000000.000000000Z.sqlite"
	if err := os.WriteFile(filepath.Join(dir, fresh), []byte("fresh"), 0600); err != nil {
		t.Fatal(err)
	}
	for day := 1; day <= 7; day++ {
		name := fmt.Sprintf("aimebu-pre-migrate-1-to-2-202610%02dT000000.000000000Z.sqlite", day)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	failed := filepath.Join(dir, "aimebu-pre-migrate-1-to-2-20261003T000000.000000000Z.sqlite")
	orphan := filepath.Join(dir, "aimebu-pre-migrate-1-to-2-20260901T000000.000000000Z.sqlite-wal")
	if err := os.WriteFile(orphan, []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	var attempted []string
	err := rotateMigrationBackupsWithRemove(dir, fresh, func(path string) error {
		attempted = append(attempted, path)
		if path == failed || path == orphan {
			return errors.New("injected deletion failure")
		}
		return os.Remove(path)
	})
	if err == nil || !strings.Contains(err.Error(), failed) || !strings.Contains(err.Error(), orphan) {
		t.Fatalf("all removal failures should be reported: %v", err)
	}
	for _, day := range []int{1, 2} {
		name := fmt.Sprintf("aimebu-pre-migrate-1-to-2-202610%02dT000000.000000000Z.sqlite", day)
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("rotation stopped before removing %s: %v (attempted %v)", name, err, attempted)
		}
	}
	for _, path := range []string{filepath.Join(dir, fresh), failed, orphan} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("failed or protected backup should remain at %s: %v", path, err)
		}
	}
}

func TestOpenRotatesOnlyMigrationBackups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu.sqlite")
	databaseBeforeLatestMigration(t, path)
	dir := filepath.Join(filepath.Dir(path), "backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for day := 1; day <= 6; day++ {
		name := fmt.Sprintf("aimebu-pre-migrate-1-to-2-202610%02dT000000.000000000Z.sqlite", day)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old backup"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	unrelated := filepath.Join(dir, "operator-snapshot.sqlite")
	if err := os.WriteFile(unrelated, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if names := migrationBackupFiles(t, dir); len(names) != migrationBackupKeep {
		t.Fatalf("kept backups = %v", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "aimebu-pre-migrate-1-to-2-20261001T000000.000000000Z.sqlite")); !os.IsNotExist(err) {
		t.Fatalf("old backup retained: %v", err)
	}
	if data, err := os.ReadFile(unrelated); err != nil || string(data) != "keep" {
		t.Fatalf("unrelated file = %q, %v", data, err)
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &buf
}

// The escape hatch skips the backup for this start, warns instead of staying
// silent, and lets the migration run.
func TestOpenSkipsBackupWithEscapeHatchAndWarns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server", "aimebu.sqlite")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	databaseBeforeLatestMigration(t, path)
	t.Setenv("AIMEBU_SKIP_PREMIGRATE_BACKUP", "1")
	logged := captureLog(t)
	opened, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	dir := filepath.Join(filepath.Dir(path), "backups")
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("backup directory created despite the escape hatch: %v", err)
	}
	var version int
	if err := opened.db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != LatestSchemaVersion() {
		t.Fatalf("migration did not proceed under the escape hatch: version = %d, %v", version, err)
	}
	output := logged.String()
	if !strings.Contains(output, "AIMEBU_SKIP_PREMIGRATE_BACKUP") || !strings.Contains(output, "WARNING") {
		t.Fatalf("escape hatch was not warned: %q", output)
	}
}

// A read-only parent directory makes the backup directory impossible to create;
// the server must not migrate and must not leave a partial copy behind.
func TestOpenAbortsMigrationWhenBackupDirIsReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server", "aimebu.sqlite")
	serverDir := filepath.Dir(path)
	if err := os.MkdirAll(serverDir, 0700); err != nil {
		t.Fatal(err)
	}
	old := databaseBeforeLatestMigration(t, path)
	if err := os.Chmod(serverDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(serverDir, 0700) })
	if _, err := Open(context.Background(), path, Options{}); err == nil || !strings.Contains(err.Error(), "pre-migration backup") {
		t.Fatalf("Open error = %v, want a pre-migration backup failure", err)
	}
	var version int
	if err := old.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != migrations[len(migrations)-2].version {
		t.Fatalf("migration ran after a backup failure: version = %d, %v", version, err)
	}
	if _, err := os.Lstat(filepath.Join(serverDir, "backups")); !os.IsNotExist(err) {
		t.Fatalf("backup directory left behind after a read-only failure: %v", err)
	}
}

// The up-front space check pins an almost-full filesystem through the seam: the
// backup must not start, the migration must not run and the folder must hold no
// copy, while the error names what it needed.
func TestOpenAbortsMigrationWhenSpaceIsTooLow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server", "aimebu.sqlite")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	old := databaseBeforeLatestMigration(t, path)
	previous := diskFreeBytes
	diskFreeBytes = func(string) (uint64, bool) { return 1, true }
	t.Cleanup(func() { diskFreeBytes = previous })
	_, err := Open(context.Background(), path, Options{})
	if err == nil || !strings.Contains(err.Error(), "free space") {
		t.Fatalf("Open error = %v, want a free-space failure", err)
	}
	if names := migrationBackupFiles(t, filepath.Join(filepath.Dir(path), "backups")); len(names) != 0 {
		t.Fatalf("backup written despite too little space: %v", names)
	}
	var version int
	if err := old.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != migrations[len(migrations)-2].version {
		t.Fatalf("migration ran after a space failure: version = %d, %v", version, err)
	}
}

// A successful backup logs its path and its size.
func TestOpenLogsPreMigrationBackupPathAndSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server", "aimebu.sqlite")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	databaseBeforeLatestMigration(t, path)
	logged := captureLog(t)
	opened, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	dir := filepath.Join(filepath.Dir(path), "backups")
	names := migrationBackupFiles(t, dir)
	if len(names) != 1 {
		t.Fatalf("backups = %v", names)
	}
	backupPath := filepath.Join(dir, names[0])
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	output := logged.String()
	if !strings.Contains(output, backupPath) {
		t.Fatalf("success log does not name %s: %q", backupPath, output)
	}
	if !strings.Contains(output, fmt.Sprintf("%d bytes", info.Size())) {
		t.Fatalf("success log does not name the size %d: %q", info.Size(), output)
	}
}

// The open-Inbox index migration upgrades a populated database only after the
// pre-migration backup: the backup, including the rows still in the WAL, is
// readable at the old version without the index, and the upgraded database
// keeps its rows with the index. Reopening at the new version writes no backup.
func TestOpenBacksUpAndUpgradesInboxOpenAgentKindIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server", "aimebu.sqlite")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	version := inboxOpenAgentKindIndexVersion()
	old := databaseAtVersion(t, path, version-1)
	seedInboxIndexRows(t, old)
	before := inboxItemSnapshot(t, old)
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("committed rows should be in the WAL before the upgrade: %v", err)
	}
	ctx := context.Background()
	opened, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Dir(path), "backups")
	names := migrationBackupFiles(t, dir)
	if len(names) != 1 || !strings.Contains(names[0], fmt.Sprintf("-%d-to-%d-", version-1, LatestSchemaVersion())) {
		t.Fatalf("backups = %v", names)
	}
	backup, err := sql.Open("sqlite", filepath.Join(dir, names[0]))
	if err != nil {
		t.Fatal(err)
	}
	var backupVersion int
	if err := backup.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&backupVersion); err != nil || backupVersion != version-1 {
		t.Fatalf("backup version = %d, %v; want %d", backupVersion, err, version-1)
	}
	var count int
	if err := backup.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='inbox_open_agent_kind'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("backup carries the post-migration index: count=%d err=%v", count, err)
	}
	if after := inboxItemSnapshot(t, backup); !reflect.DeepEqual(before, after) {
		t.Fatalf("backup rows differ from the pre-upgrade rows:\nbefore %v\nbackup %v", before, after)
	}
	if err := backup.Close(); err != nil {
		t.Fatal(err)
	}
	checkInboxOpenAgentKindIndex(t, opened.db)
	if after := inboxItemSnapshot(t, opened.db); !reflect.DeepEqual(before, after) {
		t.Fatalf("upgraded rows differ from the pre-upgrade rows:\nbefore %v\nafter  %v", before, after)
	}
	var versionAfter int
	if err := opened.db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&versionAfter); err != nil || versionAfter != LatestSchemaVersion() {
		t.Fatalf("upgraded version = %d, %v; want %d", versionAfter, err, LatestSchemaVersion())
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if names := migrationBackupFiles(t, dir); len(names) != 1 {
		t.Fatalf("reopening at the current version wrote another backup: %v", names)
	}
	checkInboxOpenAgentKindIndex(t, again.db)
}

// Under the normal backup policy an upgrade whose pre-migration backup cannot
// be created aborts before the index migration: version, schema and rows stay
// at the pre-index state.
func TestOpenAbortOnBackupFailureLeavesInboxIndexUnapplied(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu.sqlite")
	version := inboxOpenAgentKindIndexVersion()
	old := databaseAtVersion(t, path, version-1)
	seedInboxIndexRows(t, old)
	before := inboxItemSnapshot(t, old)
	t.Setenv(skipPreMigrationBackupEnv, "")
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "backups"), []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), path, Options{}); err == nil || !strings.Contains(err.Error(), "pre-migration backup") {
		t.Fatalf("Open error = %v", err)
	}
	var now int
	if err := old.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&now); err != nil || now != version-1 {
		t.Fatalf("version after backup failure = %d, %v; want %d", now, err, version-1)
	}
	var count int
	if err := old.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='inbox_open_agent_kind'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("index exists after backup failure: count=%d err=%v", count, err)
	}
	if after := inboxItemSnapshot(t, old); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed after backup failure:\nbefore %v\nafter  %v", before, after)
	}
}
