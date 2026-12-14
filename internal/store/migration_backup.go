package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/sqliteutil"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	sqlite "modernc.org/sqlite"
)

const migrationBackupKeep = 5

// migrationBackupSpaceMargin is the free space beyond the database and its WAL
// that the pre-migration backup demands up front, so a nearly full disk cannot
// fail mid-copy: the copy, its verification pass and its .verified sidecar need
// room of their own on top of the bytes being copied.
const migrationBackupSpaceMargin = 64 << 20 // 64 MiB

// skipPreMigrationBackupEnv lets an operator start once without the automatic
// pre-migration backup. The skip is never silent: store.Open logs a warning
// naming the database and schema range it is about to migrate unprotected.
const skipPreMigrationBackupEnv = "AIMEBU_SKIP_PREMIGRATE_BACKUP"

// skipPreMigrationBackup reports whether this start asked to migrate without a
// backup (AIMEBU_SKIP_PREMIGRATE_BACKUP=1). It is read per open, so the escape
// hatch covers one start rather than being a lasting setting.
func skipPreMigrationBackup() bool {
	return os.Getenv(skipPreMigrationBackupEnv) == "1"
}

// verificationSuffix names the sidecar the server writes next to a backup it
// has verified, and doctor reads to re-trust that backup without re-checking it.
const verificationSuffix = ".verified"

// MigrationVerification is the JSON record in a backup's .verified sidecar.
// It says what the server checked and when, and pins the file's size and
// SHA-256, so a later reader can tell whether the file is still the one the
// verification covered.
type MigrationVerification struct {
	Version    int    `json:"version"`
	File       string `json:"file"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Check      string `json:"check"`
	Result     string `json:"result"`
	VerifiedAt string `json:"verified_at"`
	SchemaFrom int    `json:"schema_from"`
	SchemaTo   int    `json:"schema_to"`
}

// MigrationVerificationVersion is the schema version of the sidecar record;
// a record with another version is not trusted.
const MigrationVerificationVersion = 1

var migrationBackupName = regexp.MustCompile(`^aimebu-pre-migrate-[0-9]+-to-[0-9]+-([0-9]{8}T[0-9]{6}\.[0-9]{9}Z)\.sqlite$`)

// pendingMigrationState inspects the database before migrate creates its first
// table. A truly empty database needs no backup; a populated database without
// schema_version is still worth preserving before migration attempts to run.
func pendingMigrationState(ctx context.Context, db *sql.DB) (current int, existing bool, err error) {
	var tables int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&tables); err != nil || tables == 0 {
		return 0, false, err
	}
	var hasVersion int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_version'`).Scan(&hasVersion); err != nil {
		return 0, true, err
	}
	if hasVersion == 0 {
		return 0, true, nil
	}
	err = db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&current)
	return current, true, err
}

// migrationBackupSpaceNeeded returns the free bytes a pre-migration backup
// wants before it starts: the database file, its WAL sidecar while it holds
// committed pages the backup copies, and a fixed margin for the copy itself.
func migrationBackupSpaceNeeded(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	need := uint64(info.Size())
	if wal, err := os.Stat(path + "-wal"); err == nil {
		need += uint64(wal.Size())
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	return need + migrationBackupSpaceMargin, nil
}

// ensureMigrationBackupSpace refuses a pre-migration backup that cannot fit on
// the backup directory's filesystem, before any file is created, so the server
// stops with a clear message instead of failing mid-copy on a full disk.
func ensureMigrationBackupSpace(dbPath, dir string) error {
	needed, err := migrationBackupSpaceNeeded(dbPath)
	if err != nil {
		return err
	}
	free, ok := diskFreeBytes(dir)
	if !ok {
		return nil
	}
	if free < needed {
		return fmt.Errorf("not enough free space in %s for a pre-migration backup: need %s (database, WAL and margin), %s available; free disk space and start again, or set %s=1 to start once without a backup",
			dir, humanByteSize(needed), humanByteSize(free), skipPreMigrationBackupEnv)
	}
	return nil
}

func humanByteSize(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for value := n / unit; value >= unit; value /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// backupBeforeMigration uses SQLite's online backup API, which includes
// committed WAL pages. It finishes and verifies the copy before migrate may
// write schema_version, and removes an incomplete copy on any failure.
func backupBeforeMigration(ctx context.Context, db *sql.DB, path string, from, to int, rotate func(string, string) error) (err error) {
	dir := filepath.Join(filepath.Dir(path), "backups")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe backup directory %s", dir)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		return err
	}
	if err = ensureMigrationBackupSpace(path, dir); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	dest := filepath.Join(dir, fmt.Sprintf("aimebu-pre-migrate-%d-to-%d-%s.sqlite", from, to, stamp))
	partial := dest + ".partial"
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		_ = os.Remove(partial)
		return err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(partial)
			_ = os.Remove(partial + "-wal")
			_ = os.Remove(partial + "-shm")
			_ = os.Remove(dest)
			_ = os.Remove(dest + verificationSuffix)
			_ = os.Remove(dest + "-wal")
			_ = os.Remove(dest + "-shm")
		}
	}()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	err = conn.Raw(func(driverConn any) error {
		backuper, ok := driverConn.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite driver has no online backup API")
		}
		backup, err := backuper.NewBackup(sqliteutil.DSN(partial, false))
		if err != nil {
			return err
		}
		for more := true; more; {
			if err = ctx.Err(); err != nil {
				break
			}
			more, err = backup.Step(256)
			if err != nil {
				break
			}
		}
		return errors.Join(err, backup.Finish())
	})
	if err != nil {
		return err
	}
	if err = os.Chmod(partial, 0600); err != nil {
		return err
	}
	if err = makeMigrationBackupStandalone(ctx, partial); err != nil {
		return err
	}
	if err = verifyMigrationBackup(ctx, partial); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, statErr := os.Lstat(partial + suffix); statErr == nil {
			return fmt.Errorf("backup still has a %s sidecar", suffix)
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
	}
	if err = syncMigrationBackup(partial, dir); err != nil {
		return err
	}
	if err = os.Link(partial, dest); err != nil {
		return err
	}
	if err = os.Remove(partial); err != nil {
		return err
	}
	if err = writeMigrationVerification(dir, filepath.Base(dest), from, to); err != nil {
		return err
	}
	if err = syncMigrationDirectory(dir); err != nil {
		return err
	}
	complete = true
	if info, statErr := os.Stat(dest); statErr == nil {
		log.Printf("pre-migration backup: wrote %s (%d bytes)", dest, info.Size())
	} else {
		log.Printf("pre-migration backup: wrote %s", dest)
	}
	if err := rotate(dir, filepath.Base(dest)); err != nil {
		if multiple, ok := err.(interface{ Unwrap() []error }); ok {
			for _, failure := range multiple.Unwrap() {
				log.Printf("pre-migration backup rotation: %v; verified backup retained at %s", failure, dest)
				telemetry.ReportWarning(context.Background(), "store", fmt.Errorf("pre-migration backup rotation: %w", failure))
			}
		} else {
			log.Printf("pre-migration backup rotation: %v; verified backup retained at %s", err, dest)
			telemetry.ReportWarning(context.Background(), "store", fmt.Errorf("pre-migration backup rotation: %w", err))
		}
	}
	return nil
}

// makeMigrationBackupStandalone checkpoints SQLite's copied WAL into the main
// file and closes the write connection before the file is verified or published.
func makeMigrationBackupStandalone(ctx context.Context, path string) error {
	copy, err := sql.Open("sqlite", sqliteutil.DSN(path, false))
	if err != nil {
		return err
	}
	var mode string
	err = copy.QueryRowContext(ctx, `PRAGMA journal_mode=DELETE`).Scan(&mode)
	err = errors.Join(err, copy.Close())
	if err != nil {
		return err
	}
	if mode != "delete" {
		return fmt.Errorf("backup journal mode remained %q", mode)
	}
	return nil
}

func verifyMigrationBackup(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", sqliteutil.DSN(path, true))
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var result string
	if !rows.Next() {
		return errors.New("integrity_check returned no result")
	}
	if err := rows.Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("integrity_check: %s", result)
	}
	if rows.Next() {
		return errors.New("integrity_check returned additional errors")
	}
	return rows.Err()
}

func syncMigrationBackup(path, dir string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	err = file.Sync()
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return syncMigrationDirectory(dir)
}

func syncMigrationDirectory(dir string) error {
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

// hashMigrationBackup reads the whole file once and returns its SHA-256 and
// size. It runs on the just-written copy, so the pages are still warm in the
// page cache and the pass costs little beyond the verification itself.
func hashMigrationBackup(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	err = errors.Join(err, file.Close())
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

// writeMigrationVerification records, next to a published backup, that the
// server verified it: file name, size, SHA-256, check and result, verification
// time and the schema range the backup was taken across. The record is fsync'd
// before the caller fsyncs the directory, so it never advertises a backup that
// lost its verification.
func writeMigrationVerification(dir, name string, from, to int) error {
	path := filepath.Join(dir, name)
	sum, size, err := hashMigrationBackup(path)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(MigrationVerification{
		Version:    MigrationVerificationVersion,
		File:       name,
		Size:       size,
		SHA256:     sum,
		Check:      "integrity_check",
		Result:     "ok",
		VerifiedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SchemaFrom: from,
		SchemaTo:   to,
	})
	if err != nil {
		return err
	}
	sidecar := path + verificationSuffix
	if err = os.WriteFile(sidecar, append(raw, '\n'), 0600); err != nil {
		return err
	}
	file, err := os.Open(sidecar)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func rotateMigrationBackups(dir, fresh string) error {
	return rotateMigrationBackupsWithRemove(dir, fresh, os.Remove)
}

func rotateMigrationBackupsWithRemove(dir, fresh string, remove func(string) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var failures []error
	removeFile := func(path string, optional bool) bool {
		if err := remove(path); err != nil {
			if optional && os.IsNotExist(err) {
				return true
			}
			failures = append(failures, fmt.Errorf("remove %s: %w", path, err))
			return false
		}
		return true
	}
	type backupFile struct{ name, stamp string }
	var files []backupFile
	for _, entry := range entries {
		for _, suffix := range []string{"-wal", "-shm", verificationSuffix} {
			if !strings.HasSuffix(entry.Name(), suffix) {
				continue
			}
			base := strings.TrimSuffix(entry.Name(), suffix)
			if !migrationBackupName.MatchString(base) && !migrationBackupName.MatchString(strings.TrimSuffix(base, ".partial")) {
				continue
			}
			if _, err := os.Lstat(filepath.Join(dir, base)); os.IsNotExist(err) {
				removeFile(filepath.Join(dir, entry.Name()), true)
			} else if err != nil {
				return err
			}
		}
		match := migrationBackupName.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if _, err := time.Parse("20060102T150405.000000000Z", match[1]); err != nil {
			continue
		}
		files = append(files, backupFile{entry.Name(), match[1]})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].stamp != files[j].stamp {
			return files[i].stamp > files[j].stamp
		}
		return strings.Compare(files[i].name, files[j].name) > 0
	})
	freshFound := false
	for _, file := range files {
		if file.name == fresh {
			freshFound = true
			break
		}
	}
	if !freshFound {
		return fmt.Errorf("fresh backup %s is missing during rotation", fresh)
	}
	kept := 0
	for _, file := range files {
		if file.name == fresh {
			continue
		}
		if kept < migrationBackupKeep-1 {
			kept++
			continue
		}
		if !removeFile(filepath.Join(dir, file.name), false) {
			continue
		}
		for _, suffix := range []string{"-wal", "-shm", verificationSuffix} {
			removeFile(filepath.Join(dir, file.name+suffix), true)
		}
	}
	return errors.Join(failures...)
}
