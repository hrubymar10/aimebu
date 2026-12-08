// Package backup writes the full-backup archive that `aimebu backup` and the
// server's owner-only "Create full backup now" both produce: the data-root
// files, a SQLite snapshot of the server database, the attachments the
// snapshot names, and manifest.json with a checksum for each file.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/agentlog"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

// V1BackupName is the v1 rollback copy the v1 cutover leaves in the data root.
const V1BackupName = ".old-v1-bkp"

// File is one archived file in the manifest.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest is manifest.json, the last entry of an archive.
type Manifest struct {
	Version                 string   `json:"version"`
	CreatedAt               string   `json:"created_at"`
	SchemaVersion           int      `json:"schema_version"`
	SourceRoot              string   `json:"source_root,omitempty"`
	Files                   []File   `json:"files"`
	MissingAttachments      []string `json:"missing_attachments,omitempty"`
	SkippedJournals         []string `json:"skipped_journals,omitempty"`
	SkippedConversationLogs []string `json:"skipped_conversation_logs,omitempty"`
}

// Incomplete lists why the archive misses data its manifest names, empty for a complete backup.
func (m Manifest) Incomplete() []string {
	var reasons []string
	if len(m.MissingAttachments) > 0 {
		reasons = append(reasons, "missing attachments")
	}
	if len(m.SkippedJournals) > 0 {
		reasons = append(reasons, "skipped journals")
	}
	if len(m.SkippedConversationLogs) > 0 {
		reasons = append(reasons, "skipped conversation logs")
	}
	return reasons
}

// Options are the choices of one backup. The zero value is the default: the v1 rollback copy is not archived.
type Options struct {
	IncludeV1Backup bool
	BeforeEntryInfo func(string)
	Manifest        *Manifest // receives the manifest of a successful backup
}

// Params is what the caller knows about its own process.
type Params struct {
	Root    string // the data root
	Version string // recorded in the manifest
	// Prepare makes the database snapshot at dest, a path that does not exist yet; leaving dest absent archives no database.
	// The release it returns runs when the backup ends, whatever the result (a CLI backup holds the server lock until then).
	Prepare func(ctx context.Context, dest string) (release func(), err error)
	// LockJournal takes the lock file of a supervisor journal; an error means the journal is held, or unusable.
	LockJournal   func(lockPath string) (*os.File, error)
	AfterSnapshot func() // a test hook
}

// rotatedLogPattern matches a log and its rotated backups: logfile.Names writes name, name.1, name.2, ... with no compression.
var rotatedLogPattern = regexp.MustCompile(`\.log(\.[0-9]+)?$`)

func isLogFileName(base string) bool { return rotatedLogPattern.MatchString(base) }

// isAgentConversationLog reports whether name (slash-separated, relative to the data root) is an agent's current conversation log,
// supervisor/agent-logs/<agent dir>/conversation.log. That one file is data, read by the agent output view, so it is archived;
// agentlog.Store keeps it at exactly this depth (agentDir, internal/agentlog/agentlog.go:139).
func isAgentConversationLog(name string) bool {
	rest, ok := strings.CutPrefix(name, "supervisor/agent-logs/")
	if !ok {
		return false
	}
	dir, file, ok := strings.Cut(rest, "/")
	return ok && dir != "" && file == agentlog.ConversationFileName
}

// Make writes the archive to output (created exclusively, mode 0600, removed again on failure) and prints its notices and warnings to stdout.
func Make(ctx context.Context, p Params, output string, stdout io.Writer, opts Options) (err error) {
	root := p.Root
	if info, statErr := os.Lstat(filepath.Join(root, V1BackupName)); statErr == nil && info.IsDir() {
		if opts.IncludeV1Backup {
			fmt.Fprintf(stdout, "%s (the v1 rollback copy) is included in this backup; run without --include-v1-backup to exclude it.\n", V1BackupName)
		} else {
			fmt.Fprintf(stdout, "%s (the v1 rollback copy) is excluded from this backup; add --include-v1-backup to include it.\n", V1BackupName)
		}
	}
	if err = os.MkdirAll(filepath.Dir(output), 0700); err != nil {
		return err
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(output); err == nil {
		return fmt.Errorf("output already exists: %s", output)
	} else if !os.IsNotExist(err) {
		return err
	}
	// Reserve the destination before walking, so it cannot be included in itself.
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		file.Close()
		if !complete {
			os.Remove(output)
		}
	}()
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		return err
	}
	backupInfo, err := os.Lstat(backupDir)
	if err != nil {
		return err
	}
	if !backupInfo.IsDir() || backupInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe backup directory %s", backupDir)
	}
	if err := os.Chmod(backupDir, 0700); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(backupDir, ".tmp-backup-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	snapshot := filepath.Join(scratch, "aimebu.sqlite")
	if p.Prepare != nil {
		release, prepErr := p.Prepare(ctx, snapshot)
		if release != nil {
			defer release()
		}
		if prepErr != nil {
			return prepErr
		}
	}
	if p.AfterSnapshot != nil {
		p.AfterSnapshot()
	}
	manifest := Manifest{Version: p.Version, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), SourceRoot: root, Files: []File{}}
	attachmentPaths := map[string]string{}
	if _, statErr := os.Stat(snapshot); statErr == nil {
		manifest.SchemaVersion, err = store.FileSchemaVersion(ctx, snapshot)
		if err != nil {
			return err
		}
		attachmentPaths, err = store.SnapshotAttachments(ctx, snapshot, root)
		if err != nil {
			return err
		}
	}
	// Hold the free journal locks while copying. A live journal is skipped: its
	// owner alone may open it, and copying its WAL files would be inconsistent.
	journalLocks := []*os.File{}
	defer func() {
		for _, held := range journalLocks {
			UnlockFile(held)
		}
	}()
	skipped := map[string]bool{}
	for _, journal := range supervisor.InstanceJournals(filepath.Join(root, "supervisor")) {
		l, lockErr := p.LockJournal(journal + ".lock")
		if lockErr != nil {
			if held, _, _, probeErr := supervisor.JournalLockInfo(journal); probeErr == nil && held {
				rel, _ := filepath.Rel(root, journal)
				skipped[filepath.ToSlash(rel)] = true
				manifest.SkippedJournals = append(manifest.SkippedJournals, filepath.ToSlash(rel))
				continue
			}
			return lockErr
		}
		journalLocks = append(journalLocks, l)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	defer func() {
		if !complete {
			tarWriter.Close()
			gzipWriter.Close()
		}
	}()
	write := func(name, source string, mode int64) error {
		f, openErr := os.Open(source)
		if openErr != nil {
			return openErr
		}
		defer f.Close()
		info, statErr := f.Stat()
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsafe source file %s", source)
		}
		header := &tar.Header{Name: name, Mode: mode, Size: info.Size(), Typeflag: tar.TypeReg, ModTime: info.ModTime()}
		if writeErr := tarWriter.WriteHeader(header); writeErr != nil {
			return writeErr
		}
		hash := sha256.New()
		if _, copyErr := io.CopyN(io.MultiWriter(tarWriter, hash), f, info.Size()); copyErr != nil {
			return copyErr
		}
		manifest.Files = append(manifest.Files, File{Path: name, SHA256: hex.EncodeToString(hash.Sum(nil)), Size: info.Size()})
		return nil
	}
	if _, statErr := os.Stat(snapshot); statErr == nil {
		if err = write("server/aimebu.sqlite", snapshot, 0600); err != nil {
			return err
		}
	}
	err = filepath.WalkDir(root, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		if rel == "." {
			return nil
		}
		name := filepath.ToSlash(rel)
		base := entry.Name()
		if entry.IsDir() {
			if base == "backups" || base == "tmp" || base == "temp" {
				return filepath.SkipDir
			}
			if name == "server/attachments" {
				return filepath.SkipDir
			}
			if name == V1BackupName && !opts.IncludeV1Backup {
				return filepath.SkipDir
			}
			return nil
		}
		if name == "server/aimebu.sqlite" || name == "server/aimebu.sqlite-wal" || name == "server/aimebu.sqlite-shm" || name == "server/doctor.key" || name == "server/aimebu.pid" || strings.HasSuffix(base, ".lock") || (isLogFileName(base) && !isAgentConversationLog(name)) || strings.HasSuffix(base, ".tmp") || strings.HasPrefix(base, ".backup-snapshot-") {
			return nil
		}
		for journal := range skipped {
			if name == journal || name == journal+"-wal" || name == journal+"-shm" || name == journal+"-journal" {
				return nil
			}
		}
		if name == filepath.ToSlash(strings.TrimPrefix(output, root+string(filepath.Separator))) && strings.HasPrefix(output, root+string(filepath.Separator)) {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in data root: %s", name)
		}
		if opts.BeforeEntryInfo != nil {
			opts.BeforeEntryInfo(name)
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			if os.IsNotExist(infoErr) && isAgentConversationLog(name) {
				manifest.SkippedConversationLogs = append(manifest.SkippedConversationLogs, name)
				return nil
			}
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular file in data root: %s", name)
		}
		if writeErr := write(name, p, int64(info.Mode().Perm())); writeErr != nil {
			if os.IsNotExist(writeErr) && isAgentConversationLog(name) {
				manifest.SkippedConversationLogs = append(manifest.SkippedConversationLogs, name)
				return nil
			}
			return writeErr
		}
		return nil
	})
	if err != nil {
		return err
	}
	attachmentIDs := make([]string, 0, len(attachmentPaths))
	for id := range attachmentPaths {
		attachmentIDs = append(attachmentIDs, id)
	}
	sort.Strings(attachmentIDs)
	writtenAttachments := map[string]bool{}
	for _, id := range attachmentIDs {
		attachmentPath := attachmentPaths[id]
		rel, relErr := filepath.Rel(root, attachmentPath)
		if relErr != nil || !filepath.IsAbs(attachmentPath) || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !strings.HasPrefix(filepath.ToSlash(rel), "server/attachments/") {
			return fmt.Errorf("attachment %s has path outside the backup attachments folder: %s", id, attachmentPath)
		}
		info, statErr := os.Lstat(attachmentPath)
		if os.IsNotExist(statErr) {
			manifest.MissingAttachments = append(manifest.MissingAttachments, id)
			continue
		}
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsafe attachment file %s", attachmentPath)
		}
		if writtenAttachments[rel] {
			continue
		}
		if err := write(filepath.ToSlash(rel), attachmentPath, int64(info.Mode().Perm())); err != nil {
			if os.IsNotExist(err) {
				manifest.MissingAttachments = append(manifest.MissingAttachments, id)
				continue
			}
			return err
		}
		writtenAttachments[rel] = true
	}
	sort.Slice(manifest.Files, func(i, j int) bool { return manifest.Files[i].Path < manifest.Files[j].Path })
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if err = tarWriter.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0600, Size: int64(len(encoded)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err = tarWriter.Write(encoded); err != nil {
		return err
	}
	if err = tarWriter.Close(); err != nil {
		return err
	}
	if err = gzipWriter.Close(); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	complete = true
	if opts.Manifest != nil {
		*opts.Manifest = manifest
	}
	if len(manifest.SkippedJournals) > 0 {
		fmt.Fprintf(stdout, "Skipped %d running supervisor journal(s); their owner must snapshot them.\n", len(manifest.SkippedJournals))
	}
	if len(manifest.MissingAttachments) > 0 {
		fmt.Fprintf(stdout, "Warning: %d attachment(s) missing from the snapshot: %s.\n", len(manifest.MissingAttachments), strings.Join(manifest.MissingAttachments, ", "))
	}
	if len(manifest.SkippedConversationLogs) > 0 {
		fmt.Fprintf(stdout, "Warning: %d conversation log(s) disappeared during backup: %s; backup is incomplete.\n", len(manifest.SkippedConversationLogs), strings.Join(manifest.SkippedConversationLogs, ", "))
	}
	return nil
}

// UnlockFile releases and closes a lock taken by LockFile.
func UnlockFile(file *os.File) {
	if file == nil {
		return
	}
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	_ = file.Close()
}

// LockFile takes the exclusive, non-blocking flock of a regular file, creating it. It refuses a symlink or any other
// non-regular file.
func LockFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing unsafe lock: %s", path)
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("refusing unsafe lock: %s", path)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// Name is the file name of a backup made at t by a build of this version: aimebu-<version>-<UTC stamp>.tar.gz.
func Name(version string, t time.Time) string {
	v := "v2"
	if f := strings.Fields(version); len(f) > 1 {
		v = f[1]
	}
	return "aimebu-" + v + "-" + t.UTC().Format("20060102T150405.000000000Z") + ".tar.gz"
}
