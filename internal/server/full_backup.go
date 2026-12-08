package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/backup"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// fullBackupState is the owner's "Create full backup now": one run at a time, started by POST /api/backups, running in the background
// on the server's own context, so no request goroutine and no store transaction waits for it.
type fullBackupState struct {
	mu      sync.Mutex
	running bool
	started time.Time
	last    *fullBackupResult
	wg      sync.WaitGroup
}

// fullBackupResult is what the last run left: the archive and its warnings, or the error.
type fullBackupResult struct {
	OK         bool     `json:"ok"`
	Name       string   `json:"name,omitempty"`
	Path       string   `json:"path,omitempty"`
	Size       int64    `json:"size,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	Error      string   `json:"error,omitempty"`
	FinishedAt string   `json:"finished_at"`
}

type fullBackupArchive struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Created string `json:"created_at"`
	Version string `json:"version,omitempty"`
	Restore string `json:"restore_command"`
}

var fullBackupNamePattern = regexp.MustCompile(`^aimebu-(.*?)-?(\d{8}T\d{6}(?:\.\d{9})?Z)?\.tar\.gz$`)

// fullBackupDir is <data root>/backups, where `aimebu backup` puts its archives too.
func (s *Server) fullBackupDir() string { return filepath.Join(s.dataRoot(), "backups") }

// WaitFullBackup blocks until a running full backup has ended.
func (s *Server) WaitFullBackup() { s.fullBackup.wg.Wait() }

// FullBackupNow writes one archive the way `aimebu backup` does, with the snapshot taken through the server's own store, and returns its
// result. The caller has the single slot (see startFullBackup); --keep is never applied here.
func (s *Server) FullBackupNow(ctx context.Context) fullBackupResult {
	root := s.dataRoot()
	output := filepath.Join(s.fullBackupDir(), backup.Name(s.Version, time.Now()))
	var manifest backup.Manifest
	var out strings.Builder
	snapshot := s.backupSnapshot
	if snapshot == nil {
		snapshot = s.Store.Snapshot
	}
	params := backup.Params{
		Root:    root,
		Version: s.Version,
		Prepare: func(ctx context.Context, dest string) (func(), error) {
			if err := snapshot(ctx, dest); err != nil {
				return nil, err
			}
			return nil, os.Chmod(dest, 0600)
		},
		LockJournal: backup.LockFile,
	}
	err := backup.Make(ctx, params, output, &out, backup.Options{Manifest: &manifest})
	result := fullBackupResult{FinishedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.OK, result.Name, result.Path = true, filepath.Base(output), output
	if info, statErr := os.Stat(output); statErr == nil {
		result.Size = info.Size()
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			result.Warnings = append(result.Warnings, line)
		}
	}
	return result
}

// startFullBackup claims the single slot and runs the backup in the background; false when one is running already.
func (s *Server) startFullBackup() bool {
	st := &s.fullBackup
	st.mu.Lock()
	if st.running {
		st.mu.Unlock()
		return false
	}
	st.running, st.started = true, time.Now().UTC()
	st.wg.Add(1)
	st.mu.Unlock()
	go func() {
		defer st.wg.Done()
		defer telemetry.Recover(s.socketCtx)
		result := s.FullBackupNow(s.socketCtx)
		st.mu.Lock()
		st.last, st.running = &result, false
		st.mu.Unlock()
		fields := map[string]string{"ok": strconv.FormatBool(result.OK), "name": result.Name, "size": fmt.Sprint(result.Size), "warnings": strconv.Itoa(len(result.Warnings))}
		if result.Error != "" {
			fields["error"] = result.Error
		}
		_ = s.Store.RecordFullBackupEvent(context.WithoutCancel(s.socketCtx), fields)
	}()
	return true
}

// fullBackupArchives lists the aimebu-*.tar.gz regular files of the backups folder, newest first. Names come from this directory
// listing only; a symlink or a directory is left out, and no path is built from anything else.
func (s *Server) fullBackupArchives() ([]fullBackupArchive, error) {
	dir := s.fullBackupDir()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []fullBackupArchive{}, nil
	}
	if err != nil {
		return nil, err
	}
	archives := []fullBackupArchive{}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, "aimebu-") || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		created := info.ModTime().UTC()
		var version string
		if m := fullBackupNamePattern.FindStringSubmatch(name); m != nil {
			version = m[1]
			if m[2] != "" {
				layout := "20060102T150405Z"
				if strings.Contains(m[2], ".") {
					layout = "20060102T150405.000000000Z"
				}
				if t, parseErr := time.Parse(layout, m[2]); parseErr == nil {
					created = t
				}
			}
		}
		path := filepath.Join(dir, name)
		archives = append(archives, fullBackupArchive{Name: name, Path: path, Size: info.Size(), Created: created.Format(time.RFC3339), Version: version, Restore: "aimebu restore " + shellQuote(path)})
	}
	sort.Slice(archives, func(i, j int) bool {
		if archives[i].Created != archives[j].Created {
			return archives[i].Created > archives[j].Created
		}
		return archives[i].Name > archives[j].Name
	})
	return archives, nil
}

// shellQuote leaves a plain path as it is and single-quotes any other, so the shown command pastes into a shell as written.
func shellQuote(p string) string {
	if p != "" && strings.Trim(p, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+=:,@%") == "" {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// GET /api/backups: owner-only. The archives in <data root>/backups, the running state and the last result.
func (s *Server) fullBackupList(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	archives, err := s.fullBackupArchives()
	if err != nil {
		fail(w, fmt.Errorf("list backups: %w", err))
		return
	}
	st := &s.fullBackup
	st.mu.Lock()
	running, started, last := st.running, st.started, st.last
	st.mu.Unlock()
	body := map[string]any{"running": running, "archives": archives, "dir": s.fullBackupDir(), "docs": "docs/backup.md"}
	if running {
		body["started_at"] = started.Format(time.RFC3339Nano)
	}
	if last != nil {
		body["last"] = last
	}
	writeJSON(w, 200, body)
}

// POST /api/backups: owner-only; takes no body and no path. It starts the backup and answers at once; 409 when one is running.
func (s *Server) fullBackupStart(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	if !s.startFullBackup() {
		apiError(w, 409, "backup_running", "a full backup is already running")
		return
	}
	writeJSON(w, 200, map[string]any{"running": true})
}
