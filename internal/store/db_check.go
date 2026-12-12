package store

import (
	"context"
	"database/sql"

	"github.com/hrubymar10/aimebu/v2/internal/sqliteutil"
)

// QuickCheckFile runs `PRAGMA quick_check` on a read-only connection to the
// database at path and returns SQLite's own answer lines, at most maxLines of
// them (0 keeps every line): the single line "ok" for a healthy database,
// otherwise one line per problem it found.
//
// The connection is read-only and holds no write transaction, so the
// write-ahead log lets the server keep writing while the check runs; the
// caller bounds it with a deadline on ctx. Opening a connection of its own
// (rather than taking one from the store's read pool) keeps a long check from
// holding one of the pool's four readers for minutes, and lets the caller check
// a copy of the file, as the corruption tests do.
func QuickCheckFile(ctx context.Context, path string, maxLines int) ([]string, error) {
	db, err := sql.Open(SQLDriverName, readOnlyDSN(path))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var lines []string
	// A read-only connection opened while the server checkpoints its log can
	// get SQLite's "busy" answer however long its busy timeout is; the retry
	// covers that and nothing else.
	err = sqliteutil.Retry(func() error {
		lines = nil
		rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			lines = append(lines, line)
			if maxLines > 0 && len(lines) >= maxLines {
				return nil
			}
		}
		return rows.Err()
	})
	if err != nil {
		return lines, err
	}
	return lines, nil
}

// RecordDBCheckFailure records a failed periodic `PRAGMA quick_check` as a
// project-less system event, which only the owner sees: a database that rots
// under the running server is an operational problem of the installation, not
// of one project. result is SQLite's own verdict (the store never puts row data
// in it).
func (s *Store) RecordDBCheckFailure(ctx context.Context, result string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "db_check_failed",
			PayloadJSON: payloadJSON(map[string]string{"result": result})})
		return err
	})
}
