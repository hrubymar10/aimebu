package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/backup"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

type archiveFile = backup.File

type archiveManifest = backup.Manifest

func backupCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return backupCommandWithOptions(ctx, args, stdout, stderr, backupOptions{})
}

func backupCommandWithOptions(ctx context.Context, args []string, stdout, stderr io.Writer, opts backupOptions) int {
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "archive path")
	keep := flags.Int("keep", 0, "after a complete backup, delete all but the N newest aimebu-*.tar.gz files in the default backups folder (<data root>/backups); not applied when --out is outside that folder; default: delete nothing")
	includeV1 := flags.Bool("include-v1-backup", false, "also archive "+v1BackupName+", the rollback copy of the v1 data; excluded by default")
	keepSet := false
	if err := flags.Parse(args); err != nil {
		return 2
	}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "keep" {
			keepSet = true
		}
	})
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: aimebu backup [--out <file>] [--keep <N>] [--include-v1-backup]")
		return 2
	}
	if keepSet && *keep < 1 {
		fmt.Fprintf(stderr, "--keep must be 1 or more (got %d); omit the flag to keep every backup\n", *keep)
		return 2
	}
	config, err := resolveServerConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	root, err := safePruneRoot(config.root)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := refuseV1RootWrite(root); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *out == "" {
		*out = filepath.Join(root, "backups", backup.Name(resolveVersion(), time.Now()))
	}
	var manifest archiveManifest
	opts.includeV1Backup = *includeV1
	opts.manifest = &manifest
	if err := makeBackupOptions(ctx, config, root, *out, stdout, nil, opts); err != nil {
		fmt.Fprintln(stderr, "backup:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Backup saved to %s (mode 0600). It contains secrets, including keys.\n", *out)
	if keepSet {
		if reasons := manifest.Incomplete(); len(reasons) > 0 {
			fmt.Fprintf(stdout, "--keep not applied: the backup is incomplete (%s).\n", strings.Join(reasons, ", "))
		} else if err := pruneBackups(root, *out, *keep, stdout); err != nil {
			fmt.Fprintln(stderr, "backup: --keep:", err)
			return 1
		}
	}
	return 0
}

var backupStampPattern = regexp.MustCompile(`-(\d{8}T\d{6}(?:\.\d{9})?Z)\.tar\.gz$`)

// pruneBackups deletes all but the keep newest aimebu-*.tar.gz regular files in <root>/backups. It runs only after a
// successful backup and only when that backup's archive is itself in that folder. The new archive always counts toward keep
// and is never deleted. Age is the UTC timestamp in the file name (what backupCommand writes; it sorts as text because it
// has a fixed width); a file whose name has none is aged by its mtime. Files with other names, directories and symlinks are
// never touched.
func pruneBackups(root, output string, keep int, stdout io.Writer) error {
	dir := filepath.Join(root, "backups")
	absOut, err := filepath.Abs(output)
	if err != nil {
		return err
	}
	if !sameDir(filepath.Dir(absOut), dir) {
		fmt.Fprintf(stdout, "--keep not applied: %s is outside the default backups folder %s.\n", absOut, dir)
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type candidate struct {
		name string
		when time.Time
	}
	var old []candidate
	newName := filepath.Base(absOut)
	for _, e := range entries {
		name := e.Name()
		if name == newName || !e.Type().IsRegular() {
			continue
		}
		if ok, _ := filepath.Match("aimebu-*.tar.gz", name); !ok {
			continue
		}
		var when time.Time
		if m := backupStampPattern.FindStringSubmatch(name); m != nil {
			layout := "20060102T150405Z"
			if strings.Contains(m[1], ".") {
				layout = "20060102T150405.000000000Z"
			}
			when, _ = time.Parse(layout, m[1])
		}
		if when.IsZero() {
			info, infoErr := e.Info()
			if infoErr != nil {
				continue
			}
			when = info.ModTime()
		}
		old = append(old, candidate{name, when})
	}
	sort.Slice(old, func(i, j int) bool {
		if !old[i].when.Equal(old[j].when) {
			return old[i].when.After(old[j].when)
		}
		return old[i].name > old[j].name
	})
	room := keep - 1 // the new archive takes one slot
	if room >= len(old) {
		return nil
	}
	var failed []string
	for _, c := range old[room:] {
		p := filepath.Join(dir, c.name)
		if err := os.Remove(p); err != nil {
			failed = append(failed, err.Error())
			continue
		}
		fmt.Fprintf(stdout, "Deleted old backup %s (--keep %d).\n", p, keep)
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// backupOptions are the choices of one backup. The zero value is the default: the v1 rollback copy is not archived.
type backupOptions struct {
	includeV1Backup bool
	beforeEntryInfo func(string)
	manifest        *archiveManifest
}

func makeBackup(ctx context.Context, config serverConfig, root, output string, stdout io.Writer) (err error) {
	return makeBackupWithSnapshotHook(ctx, config, root, output, stdout, nil)
}

func makeBackupWithSnapshotHook(ctx context.Context, config serverConfig, root, output string, stdout io.Writer, afterSnapshot func()) (err error) {
	return makeBackupOptions(ctx, config, root, output, stdout, afterSnapshot, backupOptions{})
}

// makeBackupOptions writes the archive with internal/backup. The snapshot is the CLI's: over the doctor-key channel when the
// server runs, from the stopped database under the server writer lock otherwise.
func makeBackupOptions(ctx context.Context, config serverConfig, root, output string, stdout io.Writer, afterSnapshot func(), opts backupOptions) (err error) {
	params := backup.Params{
		Root:    root,
		Version: resolveVersion(),
		Prepare: func(ctx context.Context, snapshot string) (func(), error) {
			dbPath := filepath.Join(root, "server", "aimebu.sqlite")
			var lock *os.File
			serverUp, err := serverRunning(root)
			if err != nil {
				return nil, err
			}
			release := func() {}
			if !serverUp {
				lock, err = pruneLock(filepath.Join(root, "server", ".writer.lock"), "server")
				if err != nil { // The server may have started between the probe and lock.
					lockErr := err
					serverUp, err = serverRunning(root)
					if err != nil {
						return nil, err
					}
					if !serverUp {
						return nil, fmt.Errorf("server lock: %w", lockErr)
					}
				} else {
					release = func() { unlockServerDirectory(lock) }
				}
			}
			if _, statErr := os.Stat(dbPath); statErr == nil || serverUp {
				if serverUp {
					if err = fetchServerSnapshot(ctx, config, snapshot); err != nil {
						return release, err
					}
				} else if err = snapshotStoppedDatabase(ctx, lock, dbPath, snapshot); err != nil {
					return release, err
				}
			} else if !os.IsNotExist(statErr) {
				return release, statErr
			}
			return release, nil
		},
		LockJournal:   func(lockPath string) (*os.File, error) { return pruneLock(lockPath, "supervisor") },
		AfterSnapshot: afterSnapshot,
	}
	return backup.Make(ctx, params, output, stdout, backup.Options{IncludeV1Backup: opts.includeV1Backup, BeforeEntryInfo: opts.beforeEntryInfo, Manifest: opts.manifest})
}

// snapshotStoppedDatabase snapshots the live database of a stopped server. lock is the server's startup writer lock, which the caller took
// first; without it a server could start and open the same file while this process reads it.
func snapshotStoppedDatabase(ctx context.Context, lock *os.File, source, dest string) error {
	if lock == nil {
		return errors.New("refusing to open the server database without the server lock")
	}
	if err := store.VacuumFileInto(ctx, source, dest); err != nil {
		return err
	}
	return os.Chmod(dest, 0600)
}

func fetchServerSnapshot(ctx context.Context, config serverConfig, dest string) error {
	key, check, ok := readDoctorKey(config.root)
	if !ok {
		return errors.New(check.Description)
	}
	base := "http://" + net.JoinHostPort(config.bind, strconv.Itoa(config.port))
	requestCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, base+"/api/backup/database", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client := doctorHTTPClient(0)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server snapshot request: HTTP %d (restart the server from this build)", resp.StatusCode)
	}
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, resp.Body)
	return errors.Join(err, file.Close())
}

// snapshotSchema reads the schema version of a private copy: the snapshot taken for an archive or the database extracted from one.
func snapshotSchema(ctx context.Context, p string) (int, error) {
	return store.FileSchemaVersion(ctx, p)
}

func restoreCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(stderr)
	yes := flags.Bool("yes", false, "skip confirmation")
	// Allow --yes after the archive path too.
	var file string
	for _, arg := range args {
		if arg == "--yes" {
			*yes = true
		} else if file == "" && !strings.HasPrefix(arg, "-") {
			file = arg
		} else {
			fmt.Fprintln(stderr, "usage: aimebu restore <file> [--yes]")
			return 2
		}
	}
	if file == "" {
		fmt.Fprintln(stderr, "usage: aimebu restore <file> [--yes]")
		return 2
	}
	config, err := resolveServerConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	root, err := safePruneRoot(config.root)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := restoreArchive(ctx, root, file, *yes, stdout); err != nil {
		fmt.Fprintln(stderr, "restore:", err)
		return 1
	}
	return 0
}

func restoreArchive(ctx context.Context, root, archive string, yes bool, stdout io.Writer) error {
	if running, err := serverRunning(root); err != nil {
		return err
	} else if running {
		return errors.New("server is running; stop it with `aimebu server stop --with-supervisor` or `brew services stop aimebu`")
	}
	if held, err := heldSupervisors(root); err != nil {
		return err
	} else if len(held) > 0 {
		return errors.New("supervisor is running; stop it with `aimebu server stop --with-supervisor` or `brew services stop aimebu`")
	}
	stage, err := os.MkdirTemp(filepath.Dir(root), ".aimebu-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	manifest, err := extractVerified(archive, stage)
	if err != nil {
		return err
	}
	if manifest.SchemaVersion > store.LatestSchemaVersion() {
		return fmt.Errorf("archive schema v%d is newer than this binary supports (v%d)", manifest.SchemaVersion, store.LatestSchemaVersion())
	}
	copyPath := filepath.Join(stage, "server", "aimebu.sqlite")
	if _, err := os.Stat(copyPath); err == nil {
		actual, schemaErr := snapshotSchema(ctx, copyPath)
		if schemaErr != nil {
			return schemaErr
		}
		if actual != manifest.SchemaVersion {
			return fmt.Errorf("manifest schema v%d does not match database schema v%d", manifest.SchemaVersion, actual)
		}
		sourceRoot := manifest.SourceRoot
		if sourceRoot == "" {
			sourceRoot, err = store.InferSnapshotAttachmentSourceRoot(ctx, copyPath, root)
			if err != nil {
				return err
			}
		}
		if err := store.RebaseSnapshotAttachments(ctx, copyPath, sourceRoot, root); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	} else if manifest.SchemaVersion != 0 {
		return errors.New("manifest names a database schema but the archive has no database")
	}
	if !yes {
		tty, ttyErr := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if ttyErr != nil {
			return errors.New("confirmation needs a TTY; rerun with --yes")
		}
		defer tty.Close()
		fmt.Fprintf(tty, "Replace %s with the verified backup? The original will be kept. [y/N] ", root)
		answer, _ := bufio.NewReader(tty).ReadString('\n')
		if strings.TrimSpace(strings.ToLower(answer)) != "y" {
			return errors.New("restore cancelled")
		}
	}
	// Recheck after confirmation, and hold the existing locks until replacement.
	if err := os.MkdirAll(filepath.Join(root, "server"), 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(root, "supervisor"), 0700); err != nil {
		return err
	}
	serverLock, err := pruneLock(filepath.Join(root, "server", ".writer.lock"), "server")
	if err != nil {
		return fmt.Errorf("server is running; stop it with `aimebu server stop --with-supervisor` or `brew services stop aimebu`: %w", err)
	}
	defer unlockServerDirectory(serverLock)
	journals := supervisor.InstanceJournals(filepath.Join(root, "supervisor"))
	legacy := supervisorJournalPath(root)
	foundLegacy := false
	for _, journal := range journals {
		if journal == legacy {
			foundLegacy = true
		}
	}
	if !foundLegacy {
		journals = append(journals, legacy)
	}
	journalLocks := []*os.File{}
	defer func() {
		for _, held := range journalLocks {
			unlockServerDirectory(held)
		}
	}()
	for _, journal := range journals {
		locked, lockErr := pruneLock(journal+".lock", "supervisor")
		if lockErr != nil {
			return fmt.Errorf("supervisor is running; stop it with `aimebu server stop --with-supervisor` or `brew services stop aimebu`: %w", lockErr)
		}
		journalLocks = append(journalLocks, locked)
	}
	old := root + ".pre-restore-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	if err := os.Rename(root, old); err != nil {
		return err
	}
	if err := os.Rename(stage, root); err != nil {
		_ = os.Rename(old, root)
		return err
	}
	fmt.Fprintf(stdout, "Restored %s. Original data kept at %s. Start the server to apply any older schema migrations.\n", root, old)
	if len(manifest.MissingAttachments) > 0 {
		fmt.Fprintf(stdout, "Warning: %d attachment(s) were missing when backed up: %s.\n", len(manifest.MissingAttachments), strings.Join(manifest.MissingAttachments, ", "))
	}
	if len(manifest.SkippedConversationLogs) > 0 {
		fmt.Fprintf(stdout, "Warning: the archive was made without %d conversation log(s): %s.\n", len(manifest.SkippedConversationLogs), strings.Join(manifest.SkippedConversationLogs, ", "))
	}
	if len(manifest.SkippedJournals) > 0 {
		fmt.Fprintf(stdout, "Warning: the archive was made without %d running supervisor journal(s): %s.\n", len(manifest.SkippedJournals), strings.Join(manifest.SkippedJournals, ", "))
	}
	return nil
}

func extractVerified(archive, stage string) (archiveManifest, error) {
	var manifest archiveManifest
	file, err := os.Open(archive)
	if err != nil {
		return manifest, err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return manifest, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	seen := map[string]archiveFile{}
	manifestSeen := false
	for {
		h, nextErr := tr.Next()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			return manifest, nextErr
		}
		name := h.Name
		if name == "" || path.Clean(name) != name || strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
			return manifest, fmt.Errorf("unsafe archive path %q", name)
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			return manifest, fmt.Errorf("archive contains a non-regular entry: %s", name)
		}
		if _, exists := seen[name]; exists || name == "manifest.json" && manifestSeen {
			return manifest, fmt.Errorf("duplicate archive path %s", name)
		}
		if name == "manifest.json" {
			if h.Size > 16<<20 {
				return manifest, errors.New("manifest too large")
			}
			data, readErr := io.ReadAll(tr)
			if readErr != nil {
				return manifest, readErr
			}
			if err := json.Unmarshal(data, &manifest); err != nil {
				return manifest, err
			}
			manifestSeen = true
			continue
		}
		dest := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return manifest, err
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(h.Mode)&0777)
		if err != nil {
			return manifest, err
		}
		hash := sha256.New()
		size, err := io.Copy(io.MultiWriter(out, hash), tr)
		err = errors.Join(err, out.Close())
		if err != nil {
			return manifest, err
		}
		seen[name] = archiveFile{Path: name, SHA256: hex.EncodeToString(hash.Sum(nil)), Size: size}
	}
	if !manifestSeen {
		return manifest, errors.New("archive has no manifest.json")
	}
	if manifest.Version == "" || manifest.SchemaVersion < 0 {
		return manifest, errors.New("invalid archive manifest")
	}
	if _, err := time.Parse(time.RFC3339Nano, manifest.CreatedAt); err != nil {
		return manifest, fmt.Errorf("invalid archive time: %w", err)
	}
	if len(manifest.Files) != len(seen) {
		return manifest, errors.New("manifest file list does not match archive")
	}
	listed := map[string]bool{}
	for _, entry := range manifest.Files {
		actual, ok := seen[entry.Path]
		if !ok || listed[entry.Path] || entry.SHA256 != actual.SHA256 || entry.Size != actual.Size {
			return manifest, fmt.Errorf("checksum or file list mismatch: %s", entry.Path)
		}
		listed[entry.Path] = true
	}
	return manifest, nil
}
