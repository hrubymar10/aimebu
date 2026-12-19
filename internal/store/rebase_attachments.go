package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/sqliteutil"
)

// attachmentQueryActiveOnly picks the attachment row query for a private
// snapshot or extracted database. columns is the selected column list, for
// example "id,path". Migration 60 added removed_at; a schema that has it lets
// restore consider only active rows, matching what backup copied, while an
// older schema keeps every row (none can be removed yet).
func attachmentQueryActiveOnly(ctx context.Context, db *sql.DB, columns string) (string, error) {
	columnsInfo, err := db.QueryContext(ctx, `PRAGMA table_info(attachment)`)
	if err != nil {
		return "", err
	}
	defer columnsInfo.Close()
	hasRemovedAt := false
	for columnsInfo.Next() {
		var cid, notNull, primaryKey int
		var name, kind string
		var defaultValue sql.NullString
		if err := columnsInfo.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primaryKey); err != nil {
			return "", err
		}
		if name == "removed_at" {
			hasRemovedAt = true
		}
	}
	if err := columnsInfo.Err(); err != nil {
		return "", err
	}
	if hasRemovedAt {
		return `SELECT ` + columns + ` FROM attachment WHERE removed_at IS NULL`, nil
	}
	return `SELECT ` + columns + ` FROM attachment`, nil
}

// RebaseSnapshotAttachments changes only attachment file paths in a verified
// extracted database. It refuses any path outside the manifest's source root.
// Removed rows (removed_at set) are skipped, matching what backup snapshots.
func RebaseSnapshotAttachments(ctx context.Context, snapshot, sourceRoot, targetRoot string) error {
	if !filepath.IsAbs(sourceRoot) || !filepath.IsAbs(targetRoot) || filepath.Clean(sourceRoot) != sourceRoot {
		return fmt.Errorf("invalid backup source or target root")
	}
	db, err := sql.Open(SQLDriverName, sqliteutil.DSN(snapshot, false))
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	query, err := attachmentQueryActiveOnly(ctx, db, "id,path")
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	type change struct{ id, path string }
	var changes []change
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return err
		}
		if !filepath.IsAbs(path) {
			if !safeRelativeAttachmentPath(id, path) {
				rows.Close()
				return fmt.Errorf("attachment %s has unsafe relative path: %s", id, path)
			}
			continue
		}
		rel, err := filepath.Rel(sourceRoot, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			rows.Close()
			return fmt.Errorf("attachment %s has path outside backup source_root: %s", id, path)
		}
		changes = append(changes, change{id, filepath.Join(targetRoot, rel)})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range changes {
		if _, err := tx.ExecContext(ctx, `UPDATE attachment SET path=? WHERE id=?`, item.path, item.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// InferSnapshotAttachmentSourceRoot finds the data root encoded in attachment
// paths of an older archive whose manifest omitted source_root. Removed rows
// (removed_at set) are skipped, matching what backup snapshots.
func InferSnapshotAttachmentSourceRoot(ctx context.Context, snapshot, targetRoot string) (string, error) {
	db, err := sql.Open(SQLDriverName, sqliteutil.DSN(snapshot, true))
	if err != nil {
		return "", err
	}
	defer db.Close()
	query, err := attachmentQueryActiveOnly(ctx, db, "path")
	if err != nil {
		return "", err
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var paths []string
	allAtTarget := true
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return "", err
		}
		if !filepath.IsAbs(path) {
			continue
		}
		paths = append(paths, path)
		rel, err := filepath.Rel(targetRoot, path)
		if err != nil || !filepath.IsAbs(path) || !strings.HasPrefix(filepath.ToSlash(rel), "server/attachments/") {
			allAtTarget = false
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if allAtTarget {
		return targetRoot, nil
	}
	const noCommonRoot = "archive manifest has no source_root and attachment paths do not share a common server/attachments root"
	marker := string(filepath.Separator) + filepath.Join("server", "attachments") + string(filepath.Separator)
	var sourceRoot string
	for _, path := range paths {
		index := strings.LastIndex(path, marker)
		if index < 0 || !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return "", fmt.Errorf("%s", noCommonRoot)
		}
		candidate := path[:index]
		if candidate == "" {
			candidate = string(filepath.Separator)
		}
		if sourceRoot != "" && sourceRoot != candidate {
			return "", fmt.Errorf("%s", noCommonRoot)
		}
		sourceRoot = candidate
	}
	return sourceRoot, nil
}

func safeRelativeAttachmentPath(id, path string) bool {
	return path == filepath.Join("server", "attachments", id+".bin")
}
