package store

import (
	"database/sql"
	"errors"

	"github.com/goccy/go-json"
)

// SystemAlertDiskSpaceLow is the subtype of the owner-addressed card raised
// beside the low-disk system notice.
const SystemAlertDiskSpaceLow = "disk_space_low"

func diskSpaceLowRequester(machineID, volume string) string {
	return SystemAlertDiskSpaceLow + ":" + machineID + ":" + volume
}

func diskSpaceLowRequesterPrefix(machineID string) string {
	return SystemAlertDiskSpaceLow + ":" + machineID + ":"
}

// createSystemAlert raises one open system_alert item for a project and
// requester unless one is already open, so repeated reports never stack cards.
func (tx *Tx) createSystemAlert(projectID, roomID, subtype, requesterID, text string) (string, bool, error) {
	var existing string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM inbox_item WHERE project_id=? AND kind='system_alert' AND requester_id=? AND state='open'
		ORDER BY created_at,id LIMIT 1`, projectID, requesterID).Scan(&existing)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	options, err := json.Marshal(inboxAsk{Text: text, Subtype: subtype})
	if err != nil {
		return "", false, err
	}
	id, err := newID("inb")
	if err != nil {
		return "", false, err
	}
	if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES (?,?,?,'system',?,'system_alert',?,?)`, id, projectID, roomID, requesterID, string(options), timestamp()); err != nil {
		return "", false, err
	}
	if _, err := tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "kind": "system_alert", "subtype": subtype})}); err != nil {
		return "", false, err
	}
	return id, true, nil
}

func (tx *Tx) resolveSystemAlertsByRequester(requesterID, reason string) error {
	return tx.resolveSystemAlerts(`requester_id=?`, []any{requesterID}, reason)
}

func (tx *Tx) resolveSystemAlertsByPrefix(prefix, reason string) error {
	return tx.resolveSystemAlerts(`instr(requester_id,?)=1`, []any{prefix}, reason)
}

type systemAlertTarget struct {
	id, projectID, roomID, subtype string
}

// resolveSystemAlerts closes the matching open cards under the system actor
// and records one resolution event per card.
func (tx *Tx) resolveSystemAlerts(cond string, args []any, reason string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,project_id,room_id,COALESCE(options_json,'') FROM inbox_item
		WHERE kind='system_alert' AND state='open' AND `+cond+` ORDER BY created_at,id`, args...)
	if err != nil {
		return err
	}
	var targets []systemAlertTarget
	for rows.Next() {
		var target systemAlertTarget
		var options string
		if err := rows.Scan(&target.id, &target.projectID, &target.roomID, &options); err != nil {
			rows.Close()
			return err
		}
		var ask inboxAsk
		if options != "" {
			if err := json.Unmarshal([]byte(options), &ask); err != nil {
				rows.Close()
				return err
			}
		}
		target.subtype = ask.Subtype
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	actor := "system (" + reason + ")"
	now := timestamp()
	for _, target := range targets {
		result, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_by=?,resolved_at=? WHERE id=? AND state='open'`,
			actor, now, target.id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			continue
		}
		fields := map[string]string{"inbox_item_id": target.id, "resolution": "resolved", "reason": reason, "source": "system"}
		if target.subtype != "" {
			fields["subtype"] = target.subtype
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: target.projectID, RoomID: target.roomID,
			PayloadJSON: payloadJSON(fields)}); err != nil {
			return err
		}
	}
	return nil
}
