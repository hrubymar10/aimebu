package store

import (
	"context"
)

// TrackDispatcher is one live healthy dispatcher offered by the room panel's
// Dispatcher select, with its routing track key when it owns one.
type TrackDispatcher struct {
	ID    string `json:"id"`
	Slug  string `json:"slug"`
	Track string `json:"track,omitempty"`
}

// RoomTrackDispatchers lists the live healthy dispatchers of a project and
// says whether the project's flow has a dispatcher at all. The room panel
// reads it to show the Dispatcher select only in a flow with a dispatcher.
func (s *Store) RoomTrackDispatchers(ctx context.Context, projectID, roomID string) (dispatchers []TrackDispatcher, hasDispatcher bool, err error) {
	dispatchers = []TrackDispatcher{}
	var flowKey string
	if err := s.readDB.QueryRowContext(ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return dispatchers, false, err
	}
	hasDispatcher = flowHasCoreRole(flowKey, "dispatcher")
	if !hasDispatcher && (flowKey == "custom" || flowKey == "") {
		if err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND a.revoked_at IS NULL AND r.role_key='dispatcher')`, projectID).Scan(&hasDispatcher); err != nil {
			return dispatchers, false, err
		}
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT a.id,a.slug,
		COALESCE((SELECT hr.team_flow_room_key FROM room hr WHERE hr.id=a.home_room_id),'')
		FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.revoked_at IS NULL AND r.role_key='dispatcher'
			AND a.desired='active' AND a.recovery_block=0 AND a.observed NOT IN ('stopped','lost')
		ORDER BY a.slug,a.id`, projectID)
	if err != nil {
		return dispatchers, hasDispatcher, err
	}
	defer rows.Close()
	for rows.Next() {
		var item TrackDispatcher
		if err := rows.Scan(&item.ID, &item.Slug, &item.Track); err != nil {
			return dispatchers, hasDispatcher, err
		}
		if !isRoutingRoomKey(item.Track) {
			item.Track = ""
		}
		dispatchers = append(dispatchers, item)
	}
	return dispatchers, hasDispatcher, rows.Err()
}
