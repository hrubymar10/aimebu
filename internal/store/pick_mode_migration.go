package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// widenRolePickModes lets role.spawn_pick_mode and project_role_spawn_default.pick_mode accept priority (migration 185). SQLite cannot
// change a CHECK in place, so each table is rebuilt the way SQLite documents it: a copy under a new name whose definition is the table's
// own stored one with the CHECK widened (so columns that later migrations added with ALTER TABLE stay), the rows copied across, the old
// table dropped, the copy renamed back, and the table's indexes recreated. It runs with foreign keys off (migrateWithForeignKeysOff):
// dropping role with them on would cascade into agent, role_spawn_cursor and the other children that reference it.
func widenRolePickModes(ctx context.Context, tx *sql.Tx) error {
	for _, item := range []struct{ table, column string }{{"role", "spawn_pick_mode"}, {"project_role_spawn_default", "pick_mode"}} {
		if err := rebuildPickModeTable(ctx, tx, item.table, item.column); err != nil {
			return fmt.Errorf("%s: %w", item.table, err)
		}
	}
	return nil
}

func rebuildPickModeTable(ctx context.Context, tx *sql.Tx, table, column string) error {
	var ddl string
	if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&ddl); err != nil {
		return err
	}
	prefix := "CREATE TABLE " + table + " ("
	narrow := "CHECK (" + column + " IN ('in_turn','randomly'))"
	wide := "CHECK (" + column + " IN ('in_turn','randomly','priority'))"
	// A replay over a schema that already accepts priority (the migration tests rewind the version and run the rest again) has nothing
	// to widen: it stays as it is, the way migration 183 skips on a replay.
	if strings.Contains(ddl, wide) {
		return nil
	}
	if !strings.HasPrefix(ddl, prefix) || strings.Count(ddl, narrow) != 1 {
		return fmt.Errorf("the stored definition has no single %s check to widen", column)
	}
	rows, err := tx.QueryContext(ctx, `SELECT sql FROM sqlite_master WHERE type='index' AND tbl_name=? AND sql IS NOT NULL`, table)
	if err != nil {
		return err
	}
	var indexes []string
	for rows.Next() {
		var sqlText string
		if err := rows.Scan(&sqlText); err != nil {
			rows.Close()
			return err
		}
		indexes = append(indexes, sqlText)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	copyName := table + "_widened"
	statements := []string{
		"CREATE TABLE " + copyName + " (" + strings.TrimPrefix(strings.Replace(ddl, narrow, wide, 1), prefix),
		`INSERT INTO ` + copyName + ` SELECT * FROM ` + table,
		`DROP TABLE ` + table,
		`ALTER TABLE ` + copyName + ` RENAME TO ` + table,
	}
	statements = append(statements, indexes...)
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
