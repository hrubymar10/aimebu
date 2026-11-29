package store

import (
	"context"
	"database/sql"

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
