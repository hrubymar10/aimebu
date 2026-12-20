package store

import (
	"fmt"
	"strings"
)

// TeamSetupDispatcher is one dispatcher target with its routing track name.
// The target fields match TeamSetupTarget; Track is empty on the first target
// when the default routing track is intended.
type TeamSetupDispatcher struct {
	TeamSetupTarget
	Track string `json:"track,omitempty"`
}

// DispatcherTargets normalizes a single dispatcher payload and the dispatchers
// list into one ordered list of targets with their routing tracks. Sending
// both shapes is refused; the single dispatcher is the one-entry list with the
// default routing track.
func DispatcherTargets(dispatcher *TeamSetupTarget, dispatchers []TeamSetupDispatcher) ([]TeamSetupDispatcher, error) {
	if dispatcher != nil && dispatchers != nil {
		return nil, fmt.Errorf("%w: send dispatcher or dispatchers, not both", ErrTeamSetupInvalid)
	}
	var specs []TeamSetupDispatcher
	if dispatchers != nil {
		specs = append(specs, dispatchers...)
	} else if dispatcher != nil {
		specs = []TeamSetupDispatcher{{TeamSetupTarget: *dispatcher}}
	}
	if len(specs) > DispatcherLimit {
		return nil, &DispatcherLimitError{Count: len(specs), Limit: DispatcherLimit}
	}
	seen := map[string]bool{}
	for i := range specs {
		track, err := normalizeDispatcherTrack(specs[i].Track, i == 0)
		if err != nil {
			return nil, err
		}
		if seen[track] {
			return nil, ErrRoutingRoomExists
		}
		seen[track] = true
		specs[i].Track = track
	}
	return specs, nil
}

func normalizeDispatcherTrack(raw string, first bool) (string, error) {
	track := strings.TrimSpace(raw)
	if track == "" {
		if first {
			return routingRoomKey, nil
		}
		return "", fmt.Errorf("%w: every dispatcher after the first needs its own track", ErrTeamSetupInvalid)
	}
	if track == routingRoomKey {
		if first {
			return track, nil
		}
		return "", fmt.Errorf("%w: only the first dispatcher may use the routing track; every dispatcher after the first needs its own routing-<name> track", ErrTeamSetupInvalid)
	}
	if key, ok := routingRoomKeyFromTitle(track); ok && key == track {
		return key, nil
	}
	return "", fmt.Errorf("%w: a dispatcher track is routing or routing-<name> (lowercase letters, digits, - and _, at most 32 characters after routing-)", ErrTeamSetupInvalid)
}

// flowRoomSpecsForTracks replaces the template's single routing room with one
// restricted routing room per supplied track, preserving the template's room
// order and the other rooms.
func flowRoomSpecsForTracks(t TeamFlowTemplate, tracks []string) []FlowRoom {
	if len(tracks) == 0 {
		return t.Rooms
	}
	out := make([]FlowRoom, 0, len(t.Rooms)+len(tracks))
	inserted := false
	for _, spec := range t.Rooms {
		if spec.Key == routingRoomKey {
			if !inserted {
				for _, track := range tracks {
					out = append(out, FlowRoom{Key: track, Title: track, Kind: "task", Restricted: true})
				}
				inserted = true
			}
			continue
		}
		out = append(out, spec)
	}
	if !inserted {
		for _, track := range tracks {
			out = append(out, FlowRoom{Key: track, Title: track, Kind: "task", Restricted: true})
		}
	}
	return out
}

func dispatcherTrackNames(specs []TeamSetupDispatcher) []string {
	tracks := make([]string, 0, len(specs))
	for _, spec := range specs {
		tracks = append(tracks, spec.Track)
	}
	return tracks
}

// dispatcherTrackRoomCollision refuses a supplied dispatcher track when an open
// room of the project already holds that routing key.
func (tx *Tx) dispatcherTrackRoomCollision(projectID string, specs []TeamSetupDispatcher) error {
	for _, spec := range specs {
		var exists bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room WHERE project_id=? AND lifecycle<>'closed' AND team_flow_room_key=?)`, projectID, spec.Track).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrRoutingRoomExists
		}
	}
	return nil
}
