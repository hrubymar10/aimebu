package server

import (
	"context"
	"errors"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// remoteMachinesEnvVar is the switch the server's environment can set to "1" to force-enable
// remote machines while they are disabled by default in the v2.0 series.
const remoteMachinesEnvVar = "AIMEBU_FORCE_ENABLE_REMOTE_MACHINES"

// errRemoteMachinesDisabled is the refusal to pair, redeem, approve or use a machine that is
// not the host while remote machines are disabled in the v2.0 series. They are experimental
// and come back in v2.1; the message names the environment variable that force-enables them.
var errRemoteMachinesDisabled = errors.New("remote machines are disabled in v2.0 and come back in v2.1; they are experimental, so they are off unless the server's environment sets " + remoteMachinesEnvVar + "=1")

// remoteMachinesEnabled says whether the server's environment or config file force-enables remote machines.
func remoteMachinesEnabled() bool {
	return appconfig.Bool(remoteMachinesEnvVar)
}

// requireMachineAllowed refuses work on any machine that is not the host while remote machines
// are disabled: pairing, redeeming, approving, and every path that picks a machine for an agent
// (spawn, switch, resume, Claude-session continue, team setup) asks it through selectedMachine
// or directly. The host machine is unaffected in both modes.
func requireMachineAllowed(m store.Machine) error {
	if !m.IsHost && !remoteMachinesEnabled() {
		return errRemoteMachinesDisabled
	}
	return nil
}

// machineAllowedForDispatch is the store's switch-advance predicate over the
// server's remote-machines mode: a switch whose target machine is not the host
// is refused while remote machines are disabled. It reads through the advance
// transaction, so it must not start its own.
func (s *Server) machineAllowedForDispatch(tx *store.Tx, machineID string) bool {
	isHost, err := tx.MachineIsHostByID(machineID)
	if err != nil {
		return false
	}
	return isHost || remoteMachinesEnabled()
}

// machineForDispatchAllowed is machineForDispatch under the server's
// remote-machines mode: any machine that is not the host is refused while
// remote machines are disabled, so a pending spawn can never be sent there.
func (s *Server) machineForDispatchAllowed(id string) (*machineConn, error) {
	m, err := s.Store.MachineByID(context.Background(), id)
	if err != nil {
		return nil, err
	}
	if err := requireMachineAllowed(m); err != nil {
		return nil, err
	}
	return s.machineForDispatch(id)
}
