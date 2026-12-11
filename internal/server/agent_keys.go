package server

import (
	"context"
	"fmt"

	"github.com/coder/websocket"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// grantAgentKeys gives a supervisor the missing keys it needs in hello_ack.
// A frame-capable instance leaves an existing valid key with the old process
// until its first delivery; issuing a key here would revoke that process's
// toolbox while it may still be alive after a connection loss. An older
// supervisor cannot read the pre-delivery frame, so it gets its key here.
func (s *Server) grantAgentKeys(ctx context.Context, machine *machineConn, held []string) ([]protocol.AgentKeyGrant, error) {
	if !machine.supportsAgentKeys {
		return nil, nil
	}
	// A spawn issues its key under spawnMu and keeps it there until the supervisor answers. Looking and issuing under the same lock means a key is never
	// replaced after a spawn or a switch has already sent its own (the agent would keep a dead key until it restarted), and an agent whose spawn key is still
	// waiting for its answer is left to that spawn.
	s.spawnMu.Lock()
	defer s.spawnMu.Unlock()
	have := make(map[string]bool, len(held))
	for _, id := range held {
		have[id] = true
	}
	candidates, err := s.Store.AgentsToKey(ctx, machine.id)
	if err != nil {
		return nil, err
	}
	var grants []protocol.AgentKeyGrant
	for _, candidate := range candidates {
		if have[candidate.AgentID] || s.spawnKeys[fmt.Sprintf("%s/%d", candidate.AgentID, candidate.Generation)] != "" {
			continue
		}
		if s.connRetiring(machine) {
			continue
		}
		blocked, err := s.handoverBlocked(ctx, machine.id, candidate.AgentID)
		if err != nil {
			return nil, err
		}
		if blocked {
			continue
		}
		// A disconnected supervisor may still be draining a warm harness.
		// Its process holds the old key even though no connection can report
		// it now. A frame-capable replacement can wait until its first
		// delivery to take a new key, leaving the old toolbox usable meanwhile.
		// Older supervisors need the grant in hello_ack: they cannot read the
		// standalone agent_keys frame used before delivery.
		if machine.supportsAgentKeysFrame {
			valid, err := s.Store.AgentKeyValidFor(ctx, candidate.AgentID)
			if err != nil {
				return nil, err
			}
			if valid {
				continue
			}
		}
		key, err := s.Auth.IssueAgentKey(ctx, candidate.AgentID)
		if err != nil {
			return nil, err
		}
		grants = append(grants, protocol.AgentKeyGrant{AgentID: candidate.AgentID, Generation: candidate.Generation, Key: key})
		machine.keysMu.Lock()
		machine.keys[candidate.AgentID] = true
		machine.keysMu.Unlock()
	}
	return grants, nil
}

// grantHandoverKey sends a key on the active connection before its first delivery for an agent released by retiring instances. Only an instance
// that says it handles the standalone frame gets one. An older build that takes keys only in hello_ack must reconnect before delivery.
func (s *Server) grantHandoverKey(ctx context.Context, machine *machineConn, agentID string, generation int) error {
	if !machine.supportsAgentKeys {
		return nil
	}
	s.spawnMu.Lock()
	defer s.spawnMu.Unlock()
	machine.keysMu.Lock()
	defer machine.keysMu.Unlock()
	if machine.keys[agentID] {
		// The map says this instance holds the key. That is only a reason to
		// skip when the stored key still authenticates: a stop made the
		// supervisor drop its copy while this connection's map still says
		// held, and a cleared or binding-mismatched key verifies against
		// nothing, so the agent would run without a working key until the
		// instance reconnected. Granting a key whose predecessor cannot
		// authenticate breaks nothing that worked.
		valid, err := s.Store.AgentKeyValidFor(ctx, agentID)
		if err != nil {
			return err
		}
		if valid {
			return nil
		}
	}
	if s.spawnKeys[fmt.Sprintf("%s/%d", agentID, generation)] != "" {
		return ErrMachineUnavailable
	}
	if !machine.supportsAgentKeysFrame {
		_ = machine.conn.Close(websocket.StatusTryAgainLater, "agent key requires reconnect")
		machine.stop()
		return ErrMachineUnavailable
	}
	key, err := s.Auth.IssueAgentKey(ctx, agentID)
	if err != nil {
		return err
	}
	if err := machine.send(protocol.Frame{V: protocol.Version, Type: protocol.AgentKeys, AgentKeys: []protocol.AgentKeyGrant{{AgentID: agentID, Generation: generation, Key: key}}}); err != nil {
		return err
	}
	machine.keys[agentID] = true
	return nil
}
