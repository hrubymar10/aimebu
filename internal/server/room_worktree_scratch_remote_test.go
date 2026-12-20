package server

import (
	"errors"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

func TestRemoteWorktreeScratchRequiresTheCapabilityAndCarriesTheConfirmation(t *testing.T) {
	f := newFixture(t)
	machine := &machineConn{id: "mch_scratch_old", supportsWorktree: true, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	if _, err := f.srv.machineWorktreeScratch(t.Context(), store.Machine{ID: machine.id}, "/remote/project", "room_test", "main", "base", "inspect_scratch", "", "", []string{"target"}); !errors.Is(err, errWorktreeScratchUnsupported) {
		t.Fatalf("old supervisor scratch err=%v", err)
	}
	if len(machine.sendQueue) != 0 {
		t.Fatal("old supervisor received a scratch frame")
	}
	scratchMachine := &machineConn{id: "mch_scratch_new", supportsWorktree: true, supportsWorktreeScratch: true, sendQueue: make(chan protocol.Frame, 4), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[scratchMachine.id] = scratchMachine
	f.srv.machineMu.Unlock()
	got := make(chan protocol.Frame, 1)
	go func() {
		request := <-scratchMachine.sendQueue
		got <- request
		payload, _ := json.Marshal(worktree.Result{State: "scratch_discarded", ScratchRemoved: 2})
		scratchMachine.harnessMu.Lock()
		waiter := scratchMachine.pathPending[request.ReqID]
		scratchMachine.harnessMu.Unlock()
		waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
	}()
	result, err := f.srv.machineWorktreeScratch(t.Context(), store.Machine{ID: scratchMachine.id}, "/remote/project", "room_test", "main", "base", "discard_scratch", "ignored", "digest-1", []string{"target"})
	if err != nil || result.ScratchRemoved != 2 {
		t.Fatalf("remote scratch=%+v %v", result, err)
	}
	request := <-got
	if request.WorktreeAction != "discard_scratch" || request.WorktreeCategory != "ignored" || request.WorktreeDigest != "digest-1" || len(request.WorktreeReclaimable) != 1 {
		t.Fatalf("scratch request=%+v", request)
	}
}
