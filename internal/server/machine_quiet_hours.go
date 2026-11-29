package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (s *Server) quietHoursForMachine(ctx context.Context, c *machineConn) *protocol.QuietHoursSettings {
	if c == nil || !c.supportsQuietHoursConfig {
		return nil
	}
	q, err := s.Store.MachineQuietHours(ctx, c.id)
	if err != nil {
		return nil
	}
	return &q
}

func (s *Server) machineQuietHours(w http.ResponseWriter, r *http.Request) {
	if !s.adminMachine(w, r) {
		return
	}
	id := r.PathValue("id")
	var q store.MachineQuietHours
	if !readJSON(w, r, &q) {
		return
	}
	if q.Schedules == nil {
		q.Schedules = []quiet.Schedule{}
	}
	for i := range q.Schedules {
		if q.Schedules[i].Cores == 0 {
			q.Schedules[i].Cores = 2
		}
	}
	if err := store.ValidateMachineQuietHours(q); err != nil {
		apiError(w, 400, "invalid_request", err.Error())
		return
	}
	if err := s.Store.SetMachineQuietHours(r.Context(), id, q); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "not_found", "machine not found")
		} else {
			fail(w, err)
		}
		return
	}
	s.machineMu.Lock()
	var connections []*machineConn
	if c := s.machines[id]; c != nil && c.supportsQuietHoursConfig {
		connections = append(connections, c)
	}
	for _, c := range s.retiringMachines[id] {
		if c.supportsQuietHoursConfig {
			connections = append(connections, c)
		}
	}
	s.machineMu.Unlock()
	for _, c := range connections {
		_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.QuietHoursConfig, QuietHours: &q})
	}
	writeJSON(w, 200, q)
}
