package store

import (
	"context"
	"database/sql"
	"errors"
)

// ensureSessionNativeCwdColumn adds session.native_session_cwd (migration 224), the canonical working directory the
// harness ran in when the session's native handle was first reported; NULL resumes as before. Replaying the migration
// cannot add a column an earlier run already added.
func ensureSessionNativeCwdColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('session') WHERE name='native_session_cwd'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE session ADD COLUMN native_session_cwd TEXT`)
	return err
}

// RecordNativeSessionStarted binds a CLI-reported session handle to the
// admitted turn's session. Journal replay is idempotent, including after a
// generation changes, but a different handle cannot replace the first one —
// unless the report says the harness recreated the session it was delivered
// (recreated, the adapter's fresh start after the stored session directory was
// lost) and the turn was indeed delivered the handle that is still stored: the
// fresh handle and directory then replace the lost ones. The replaced cwd is
// overwritten, not kept: the stored directory belonged to the lost thread.
// cwd is the canonical working directory the harness ran in at that turn
// (symlinks resolved, path cleaned, taken on the host where the harness runs);
// like the handle it is recorded at the first report and carried by every
// later deliver of the same session, so a resume can tell that the checkout
// moved. An empty cwd — an older supervisor, which sends none — leaves the
// column as it is (NULL on a session that never reported one).
func (s *Store) RecordNativeSessionStarted(ctx context.Context, turnID, agentID string, generation int, sourceID, handle, cwd string, recreated bool) error {
	if sourceID == "" || handle == "" || len(handle) > 512 || len(cwd) > 512 {
		return ErrConflict
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var sessionID, turnAgent, projectID, roomID string
		var turnGeneration int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.session_id,t.agent_id,t.generation,a.project_id,t.room_id
			FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).
			Scan(&sessionID, &turnAgent, &turnGeneration, &projectID, &roomID); err != nil {
			return err
		}
		if turnAgent != agentID {
			return ErrForbidden
		}
		if turnGeneration != generation {
			return ErrStaleGeneration
		}
		var existing, forkOf sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT native_session_id,fork_of FROM session WHERE id=? AND agent_id=? AND generation=?`,
			sessionID, agentID, generation).Scan(&existing, &forkOf); err != nil {
			return err
		}
		// A session forked from another names the original until its first turn reports the copy's id: that one report changes the handle.
		forking := forkOf.Valid && existing.Valid && existing.String == forkOf.String && handle != forkOf.String
		// A recreated turn's fresh report replaces a stored session only when
		// the turn's dispatch carried the handle that is still stored: a stray
		// marked report must not overwrite a live session's handle. An older
		// server build recorded no delivered handle on the dispatch, so its
		// marked reports are refused like any differing handle. The check
		// needs a stored handle to compare against: a marked report into a
		// session that has none is accepted like any first report.
		replace := false
		if existing.Valid && existing.String != handle && !forking {
			if !recreated {
				return ErrConflict
			}
			var delivered string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(json_extract(payload_json,'$.native_session_handle'),'')
				FROM event WHERE turn_id=? AND kind='turn_dispatch_requested' ORDER BY seq DESC LIMIT 1`, turnID).Scan(&delivered); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrConflict
				}
				return err
			}
			if delivered == "" || delivered != existing.String {
				return ErrConflict
			}
			replace = true
		}
		payloadMap := map[string]string{"source_event_id": sourceID, "native_session_handle": handle}
		if cwd != "" {
			payloadMap["native_session_cwd"] = cwd
		}
		if recreated {
			payloadMap["native_session_recreated"] = "1"
		}
		payload := payloadJSON(payloadMap)
		var oldPayload string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT payload_json FROM event WHERE turn_id=? AND kind='native_session_started'
			AND json_extract(payload_json,'$.source_event_id')=?`, turnID, sourceID).Scan(&oldPayload)
		if err == nil {
			if oldPayload != payload {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// A replacement overwrites the handle, the directory and the start time:
		// they all belonged to the lost thread. An ordinary first report keeps
		// what an earlier report of the same session left, and an empty cwd (an
		// older supervisor) changes nothing — NULLIF keeps the column's NULL.
		var update string
		var args []any
		if replace {
			update = `UPDATE session SET native_session_id=?,native_session_cwd=NULLIF(?, ''),native_session_started_at=? WHERE id=?`
			args = []any{handle, cwd, timestamp(), sessionID}
		} else {
			update = `UPDATE session SET native_session_id=?,native_session_cwd=COALESCE(native_session_cwd,NULLIF(?, '')),native_session_started_at=COALESCE(native_session_started_at,?) WHERE id=?`
			args = []any{handle, cwd, timestamp(), sessionID}
		}
		if _, err := tx.Exec(update, args...); err != nil {
			return err
		}
		if forking {
			if _, err := tx.Exec(`UPDATE imported_session SET forked_session_id=? WHERE agent_id=?`, handle, agentID); err != nil {
				return err
			}
		}
		_, err = tx.AppendEvent(Event{Kind: "native_session_started", ProjectID: projectID, RoomID: roomID,
			AgentID: agentID, TurnID: turnID, PayloadJSON: payload})
		return err
	})
}

func sessionNativeState(tx *Tx, sessionID string) (string, string, bool, error) {
	handle, cwd, started, _, err := sessionNativeFork(tx, sessionID)
	return handle, cwd, started, err
}

// sessionNativeFork is sessionNativeState with the session's stored cwd and
// whether the session is a fork whose copy has not been named yet: the next turn forks the
// session it names (the original) and reports the copy's id.
func sessionNativeFork(tx *Tx, sessionID string) (handle, cwd string, started, forking bool, err error) {
	var h, s, f, c sql.NullString
	var tool string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT se.native_session_id,se.native_session_started_at,se.fork_of,se.native_session_cwd,a.tool FROM session se JOIN agent a ON a.id=se.agent_id WHERE se.id=?`, sessionID).Scan(&h, &s, &f, &c, &tool)
	if err != nil {
		return "", "", false, false, err
	}
	if !h.Valid && !s.Valid {
		// A session of a tool that names its own session (claude, pi) always has a handle: the pi adapter refuses a turn without one
		// (pi.go Start). A session cleared before resets named a new one (forgetNativeSession) is given one here, at the first delivery.
		fresh, err := nativeSessionID(tool)
		if err != nil || fresh == "" {
			return "", "", false, false, err
		}
		if _, err := tx.Exec(`UPDATE session SET native_session_id=? WHERE id=? AND native_session_id IS NULL`, fresh, sessionID); err != nil {
			return "", "", false, false, err
		}
		h = sql.NullString{String: fresh, Valid: true}
	}
	return h.String, c.String, s.Valid, f.Valid && h.Valid && h.String == f.String, nil
}
