// Package dbcheck owns the record of the aimebu-server's periodic
// `PRAGMA quick_check`: <server data dir>/db-check.json. The server writes it
// after every check, and `aimebu doctor` reads it, so doctor can answer "is the
// database still healthy?" without opening the live database (the one thing a
// second process must not do while the server runs).
package dbcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-json"
)

const (
	// FileName is the record's name in the server's data directory
	// (next to the database).
	FileName = "db-check.json"

	// FreshFor is how long a healthy record speaks for the database. The
	// server checks every hour, so a record older than this says the check
	// stopped running rather than that the database is unhealthy.
	FreshFor = 2 * time.Hour

	// OK is SQLite's answer for a healthy database: `PRAGMA quick_check`
	// answers exactly this one row and nothing else.
	OK = "ok"

	// ResultLines bounds the lines of SQLite's answer that are kept. A
	// damaged database's report can be long; the first lines name the first
	// problem, which is what a record, a log line or a notice needs.
	ResultLines = 5

	// MaxResultBytes bounds the kept result, so the record and the telemetry
	// tag that carry it stay small. SQLite's lines are short; this only caps a
	// pathological answer.
	MaxResultBytes = 600
)

// Record is one check's outcome: when it finished, what SQLite answered, and
// how long the check took.
type Record struct {
	At         time.Time `json:"at"`
	Result     string    `json:"result"`
	DurationMS int64     `json:"duration_ms"`
}

// Path is the record's path inside a server data directory.
func Path(serverDir string) string { return filepath.Join(serverDir, FileName) }

// Healthy says whether the check answered SQLite's "ok".
func (r Record) Healthy() bool { return strings.TrimSpace(r.Result) == OK }

// Age is how long before now the check finished. A record stamped in the
// future (a clock that moved back) is no age at all rather than a negative one.
func (r Record) Age(now time.Time) time.Duration {
	if age := now.Sub(r.At); age > 0 {
		return age
	}
	return 0
}

// Summarize keeps SQLite's result for a record: the first ResultLines lines,
// at most MaxResultBytes of them. An empty answer is reported as such, so a
// check that said nothing is not mistaken for a healthy one.
func Summarize(lines []string) string {
	kept := lines
	if len(kept) > ResultLines {
		kept = kept[:ResultLines]
	}
	summary := strings.Join(kept, "\n")
	if len(summary) > MaxResultBytes {
		summary = summary[:MaxResultBytes]
	}
	if strings.TrimSpace(summary) == "" {
		return "no result"
	}
	return summary
}

// Read reads the record of the server data directory. A missing file is
// os.ErrNotExist: nothing has checked this database yet.
func Read(serverDir string) (Record, error) {
	data, err := os.ReadFile(Path(serverDir))
	if err != nil {
		return Record{}, err
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return Record{}, fmt.Errorf("read %s: %w", Path(serverDir), err)
	}
	return record, nil
}

// Write stores the record atomically: a temp file in the same directory, mode
// 0600, then a rename over the record, so a reader sees the previous record or
// the new one and never a half-written file.
func Write(serverDir string, record Record) error {
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if err := os.MkdirAll(serverDir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(serverDir, ".db-check-*.json")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(body); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(name, Path(serverDir))
}
