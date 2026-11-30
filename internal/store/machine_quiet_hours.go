package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
)

type MachineQuietHours = quiet.Settings

func ValidateMachineQuietHours(q MachineQuietHours) error { return quiet.Validate(q) }

func (s *Store) MachineQuietHours(ctx context.Context, id string) (MachineQuietHours, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return MachineQuietHours{}, err
	}
	q := MachineQuietHours{Schedules: []quiet.Schedule{}}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT schedules_json,time_zone FROM machine_quiet_hours WHERE machine_id=?`, id).Scan(&raw, &q.TimeZone)
	if err == sql.ErrNoRows {
		return q, nil
	}
	if err != nil {
		return q, err
	}
	err = json.Unmarshal([]byte(raw), &q.Schedules)
	if q.Schedules == nil {
		q.Schedules = []quiet.Schedule{}
	}
	return q, err
}

// machineQuietHoursState evaluates the machine's saved quiet-hours schedules
// at quietNow(), for the turn context (a nil state when the machine saves no
// effective row: an empty list or one whose every row is disabled). A machine
// that saves no zone falls back to the local zone only on the host machine:
// a remote machine without a zone gets no context field, because the server
// cannot know which zone its lock enforces in.
func (tx *Tx) machineQuietHoursState(machineID string) *quiet.State {
	var raw, zone string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT schedules_json,time_zone FROM machine_quiet_hours WHERE machine_id=?`, machineID).Scan(&raw, &zone)
	if err != nil {
		return nil
	}
	var settings quiet.Settings
	if json.Unmarshal([]byte(raw), &settings.Schedules) != nil {
		return nil
	}
	if zone == "" {
		var isHost bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT is_host=1 FROM machine WHERE id=?`, machineID).Scan(&isHost); err != nil || !isHost {
			return nil // a remote machine with no zone: the lock's zone is unknown here
		}
	}
	settings.TimeZone = zone
	state := quiet.Evaluate(settings, quietNow())
	if !state.Active {
		return nil // no effective row: the context carries nothing
	}
	return &state
}

// quietNow is the clock the turn context's quiet-hours state is evaluated
// at, through a package seam so tests pin it instead of reading the wall
// clock (F008: a test that reads the wall clock goes red at weekends and at
// window edges).
var quietNow = time.Now

func (s *Store) SetMachineQuietHours(ctx context.Context, id string, q MachineQuietHours) error {
	if q.Schedules == nil {
		q.Schedules = []quiet.Schedule{}
	}
	for i := range q.Schedules {
		if q.Schedules[i].Cores == 0 {
			q.Schedules[i].Cores = 2
		}
	}
	if err := ValidateMachineQuietHours(q); err != nil {
		return err
	}
	raw, err := json.Marshal(q.Schedules)
	if err != nil {
		return err
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var exists int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT 1 FROM machine WHERE id=?`, id).Scan(&exists); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO machine_quiet_hours(machine_id,schedules_json,time_zone) VALUES (?,?,?)
			ON CONFLICT(machine_id) DO UPDATE SET schedules_json=excluded.schedules_json,time_zone=excluded.time_zone`, id, string(raw), q.TimeZone)
		return err
	})
}
