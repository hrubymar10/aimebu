package server

import (
	"context"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// SupervisorDisconnectLimit is how long a supervisor instance may hold its journal without a server connection before the local manager hands
// it over (or writes it off when its process cannot be verified), and before a machine that still records two active instances reports the
// leftover. It is one bound for both so a machine cannot show a conflict the manager is already resolving, or the other way round.
const SupervisorDisconnectLimit = 10 * time.Minute

// supervisorLeftovers lists instances the server still records active on a machine that has another active instance, that are not connected
// now, and that have not been seen for SupervisorDisconnectLimit. A healthy instance reconnects within seconds.
func (s *Server) supervisorLeftovers(ctx context.Context) ([]store.SupervisorInstance, error) {
	conflicts, err := s.Store.SupervisorActiveConflicts(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := []store.SupervisorInstance{}
	for _, item := range conflicts {
		if s.supervisorInstanceConnected(item.MachineID, item.JournalID) {
			continue
		}
		seen, err := time.Parse(time.RFC3339Nano, item.LastSeenAt)
		if err != nil || now.Sub(seen) < SupervisorDisconnectLimit {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

func (s *Server) supervisorInstanceConnected(machineID, journalID string) bool {
	for _, conn := range s.machineConnections(machineID) {
		if conn.journalID == journalID {
			return true
		}
	}
	return false
}

// sweepMultipleActiveInstances makes two instances the server records active on one machine visible in the system-events feed. A leftover an
// operator never sees is the incident's state: the old instance keeps its journal and the turn it owns, and the connected instance cannot
// finish that turn. RecordSupervisorMultipleActive dedupes the event per instance and machine until the row stops being active or the instance
// connects again.
func (s *Server) sweepMultipleActiveInstances(ctx context.Context) error {
	leftovers, err := s.supervisorLeftovers(ctx)
	if err != nil {
		return err
	}
	for _, item := range leftovers {
		if err := s.Store.RecordSupervisorMultipleActive(ctx, item.MachineID, item.JournalID, item.LastSeenAt); err != nil {
			return err
		}
	}
	return nil
}
