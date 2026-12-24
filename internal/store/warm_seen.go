package store

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
)

// WarmSeenRecord is what a machine's supervisor last said about what it has
// running: warm slots and cache pings together, and when.
type WarmSeenRecord struct {
	Count int    `json:"count"`
	At    string `json:"at"`
}

// warmSeenFileName is the advisory state file kept beside the server database.
// It is an ordinary data-root file, so the full backup archives it and restore
// puts it back; it is not part of the SQLite schema.
const warmSeenFileName = "machine-warm-seen.json"

// warmSeenStore keeps the last warm report of each machine in memory and
// rewrites the whole small map atomically on every change. Its own mutex
// serializes writes and lets Close wait for one in flight; none of it shares
// the database writer connection.
type warmSeenStore struct {
	mu         sync.Mutex
	path       string
	records    map[string]WarmSeenRecord
	fileAbsent bool
}

func warmSeenPath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), warmSeenFileName)
}

// loadWarmSeen reads the warm-seen state file at path. A missing, unreadable
// or corrupt file starts empty. fileAbsent is true only when the file did not
// exist: an unreadable or corrupt file is remembered as present so callers do
// not fall back to a stale legacy row.
func loadWarmSeen(path string) *warmSeenStore {
	store := &warmSeenStore{path: path, records: map[string]WarmSeenRecord{}}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			store.fileAbsent = true
		} else {
			log.Printf("warm-seen state %s could not be read: %v; starting empty", path, err)
		}
		return store
	}
	var records map[string]WarmSeenRecord
	if err := json.Unmarshal(data, &records); err != nil {
		log.Printf("warm-seen state %s is not valid JSON: %v; starting empty", path, err)
		return store
	}
	if records != nil {
		store.records = records
	}
	return store
}

// publishLocked replaces the state file with records through atomicfile.Write:
// a 0600 temporary file with a .tmp suffix in the same directory, fsynced,
// renamed over the state file, then the directory fsynced. The caller holds
// mu.
func (w *warmSeenStore) publishLocked(records map[string]WarmSeenRecord) error {
	data, err := json.Marshal(records)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := atomicfile.Write(w.path, data, atomicfile.Options{Mode: 0600}); err != nil {
		return err
	}
	w.fileAbsent = false
	return nil
}

// SetWarmSeen saves one machine's latest warm report and only then updates the
// in-memory map, so a reread never returns a record that was not written.
func (s *Store) SetWarmSeen(ctx context.Context, machineID string, record WarmSeenRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.warmSeenState == nil {
		return errors.New("warm-seen state is not available")
	}
	w := s.warmSeenState
	w.mu.Lock()
	defer w.mu.Unlock()
	next := make(map[string]WarmSeenRecord, len(w.records)+1)
	for id, held := range w.records {
		next[id] = held
	}
	next[machineID] = record
	if err := w.publishLocked(next); err != nil {
		return err
	}
	w.records = next
	return nil
}

// WarmSeen returns a machine's saved warm report, if one is held.
func (s *Store) WarmSeen(machineID string) (WarmSeenRecord, bool) {
	if s.warmSeenState == nil {
		return WarmSeenRecord{}, false
	}
	w := s.warmSeenState
	w.mu.Lock()
	defer w.mu.Unlock()
	record, ok := w.records[machineID]
	return record, ok
}

// WarmSeenFileAbsent reports whether no state file was found at Open and none
// has been written since. Only then may a caller fall back to a legacy saved
// row: a state file that exists but could not be read counts as present, so
// callers take the conservative answer instead.
func (s *Store) WarmSeenFileAbsent() bool {
	if s.warmSeenState == nil {
		return true
	}
	w := s.warmSeenState
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fileAbsent
}

// DeleteWarmSeen removes a machine's saved warm report (none is not an error).
func (s *Store) DeleteWarmSeen(ctx context.Context, machineID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.warmSeenState == nil {
		return errors.New("warm-seen state is not available")
	}
	w := s.warmSeenState
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.records[machineID]; !ok {
		return nil
	}
	next := make(map[string]WarmSeenRecord, len(w.records))
	for id, held := range w.records {
		if id != machineID {
			next[id] = held
		}
	}
	if err := w.publishLocked(next); err != nil {
		return err
	}
	w.records = next
	return nil
}
