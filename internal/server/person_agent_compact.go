package server

import (
	"errors"
	"net/http"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// personAgentCompact queues the same native-session operation as compact_agent.
// The store checks the person's room or project authority in the transaction.
func (s *Server) personAgentCompact(w http.ResponseWriter, r *http.Request) {
	var req agentCompactRequest
	if !readJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	supports := false
	if target, err := s.Store.AgentRuntimeByID(r.Context(), id); err == nil {
		if machine, err := s.machineForID(target.MachineID); err == nil {
			supports = machine.supportsCompactRequest
		}
	}
	var card store.AgentCard
	err := s.Store.Tx(r.Context(), func(tx *store.Tx) error {
		var err error
		card, err = tx.RequestPersonAgentCompact(id, userID(r), req.Rev, supports)
		return err
	})
	if err != nil {
		var unsupported *store.UnsupportedCompactionError
		if errors.As(err, &unsupported) {
			apiError(w, http.StatusConflict, "compaction_unsupported", unsupported.Error())
			return
		}
		var oldSupervisor *store.UnsupportedCompactSupervisorError
		if errors.As(err, &oldSupervisor) {
			apiError(w, http.StatusConflict, "compact_unsupported", oldSupervisor.Error())
			return
		}
		spawnError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, card)
}
