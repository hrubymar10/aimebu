package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"modernc.org/sqlite"
)

// busyOnceSeq numbers the driver copies so parallel tests never share one.
var busyOnceSeq atomic.Int64

// busyOnceInjection is a copy of the SQLite driver whose next read of the
// docker-only setting answers SQLITE_BUSY once. The store opens both of its
// pools through the copy (store.Options.DriverName), so the injection lands on
// the statement a real busy window would land on, and on nothing else.
type busyOnceInjection struct {
	name string
	arm  atomic.Bool
}

// busyOnceDriver registers the copy for one test: the arm starts unset, and the
// test sets it right before the pass it wants to hit.
func busyOnceDriver(t *testing.T) *busyOnceInjection {
	t.Helper()
	injection := &busyOnceInjection{name: fmt.Sprintf("aimebu-busy-once-%d", busyOnceSeq.Add(1))}
	sql.Register(injection.name, busyOnceDriverShim{inner: &sqlite.Driver{}, arm: &injection.arm})
	return injection
}

// busyOnceWanted says whether this statement is the one the test holds busy:
// the docker-only setting read, the only one of its text the delivery makes,
// keyed by the argument so no other global setting is touched.
func busyOnceWanted(query string, args []driver.NamedValue) bool {
	if query != "SELECT value FROM global_setting WHERE key=?" {
		return false
	}
	return len(args) == 1 && args[0].Value == agentsDockerOnlyKey
}

type busyOnceDriverShim struct {
	inner driver.Driver
	arm   *atomic.Bool
}

func (d busyOnceDriverShim) Open(name string) (driver.Conn, error) {
	inner, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return busyOnceConn{inner: inner, arm: d.arm}, nil
}

type busyOnceConn struct {
	inner driver.Conn
	arm   *atomic.Bool
}

func (c busyOnceConn) Prepare(query string) (driver.Stmt, error) {
	return c.inner.Prepare(query)
}

func (c busyOnceConn) Close() error { return c.inner.Close() }

func (c busyOnceConn) Begin() (driver.Tx, error) { return c.inner.Begin() }

func (c busyOnceConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if inner, ok := c.inner.(driver.ConnBeginTx); ok {
		return inner.BeginTx(ctx, opts)
	}
	return c.Begin()
}

// QueryContext implements driver.QueryerContext, which database/sql prefers
// over the legacy one the inner driver carries, so every read passes here and
// the armed one of them is refused with the busy answer.
func (c busyOnceConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if busyOnceWanted(query, args) && c.arm.CompareAndSwap(true, false) {
		return nil, errors.New("SQLITE_BUSY: the write window the pin-down test holds (injected)")
	}
	if inner, ok := c.inner.(driver.QueryerContext); ok {
		return inner.QueryContext(ctx, query, args)
	}
	if inner, ok := c.inner.(driver.Queryer); ok {
		return inner.Query(query, namedValues(args))
	}
	stmt, err := c.Prepare(query)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	return stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}

func (c busyOnceConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if inner, ok := c.inner.(driver.ExecerContext); ok {
		return inner.ExecContext(ctx, query, args)
	}
	if inner, ok := c.inner.(driver.Execer); ok {
		return inner.Exec(query, namedValues(args))
	}
	stmt, err := c.Prepare(query)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	return stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

// namedValues flattens the named arguments to the plain values the legacy
// driver interfaces take.
func namedValues(args []driver.NamedValue) []driver.Value {
	values := make([]driver.Value, len(args))
	for i, arg := range args {
		values[i] = arg.Value
	}
	return values
}

// TestABusyReadDuringDispatchKeepsBothAgentsInTheCount pins down the
// ./internal/server flake of TestFakeDispatcherWakesHumanRoomAndTargetedAgent
// ("first dispatch=1 <nil>", once in a whole-package run): a busy answer from a
// read the delivery makes before it admits the turn — here the docker-only
// setting read of the pass's first agent — used to be judged a dispatch
// failure. The freshly prepared turn was cancelled, the agent was put on the
// failure backoff, and the pass returned a count without the agent and no
// error. The pass now retries the send while the answer says busy and the turn
// is still unadmitted (Dispatcher.sendPrepared), so both agents of the message
// go out in the same pass and both notes run to done on the fake supervisor.
func TestABusyReadDuringDispatchKeepsBothAgentsInTheCount(t *testing.T) {
	t.Parallel()
	injection := busyOnceDriver(t)
	f := newFixtureWith(t, store.Options{DriverName: injection.name}, nil)
	f.seed()
	agents := dispatchPair(t, f)
	ctx := context.Background()
	startFakeSupervisor(t, f)
	post := func(body string) string {
		response := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": body}, true)
		if response.StatusCode != 201 {
			t.Fatalf("post status=%d", response.StatusCode)
		}
		var message struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(response.Body).Decode(&message); err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return message.ID
	}
	first := post("everyone please work")
	injection.arm.Store(true)
	dispatcher := NewDispatcher(f.srv)
	if count, err := dispatcher.Pass(ctx); err != nil || count != 2 {
		t.Fatalf("first dispatch=%d %v", count, err)
	}
	for _, agent := range agents {
		waitNoteDone(t, f, agent.ID, first)
	}
}

// waitNoteDone polls one note until its turn ran to done on the fake supervisor.
func waitNoteDone(t *testing.T, f *fixture, agentID, messageID string) {
	t.Helper()
	deadline := time.Now().Add(machineWaitGuard)
	for {
		note, err := f.db.NoteForAgentMessage(context.Background(), agentID, messageID)
		if err != nil {
			t.Fatalf("the note for agent %s: %v", agentID, err)
		}
		if note.State == "done" {
			return
		}
		if note.State == "dropped" || note.State == "aborted" || note.State == "bad" {
			t.Fatalf("the note for agent %s ended in state %q instead of done", agentID, note.State)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the note for agent %s did not finish within %s (state %q)", agentID, machineWaitGuard, note.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAnAdmittedTurnIsNotSentAgainAfterABusyAnswer arms the busy injection on
// the docker-only read inside Dispatch, sends an already admitted turn, and
// holds that the send stops instead of trying again: the machine owns an
// admitted turn, and a repeat send can rerun it.
func TestAnAdmittedTurnIsNotSentAgainAfterABusyAnswer(t *testing.T) {
	t.Parallel()
	injection := busyOnceDriver(t)
	f := newFixtureWith(t, store.Options{DriverName: injection.name}, nil)
	agent, turn, note, delivery := f.execution(t)
	ctx := context.Background()
	conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	defer conn.CloseNow()
	if err := f.db.AdmitTurn(ctx, store.Admission{TurnID: turn.ID, AgentID: agent.ID, MachineID: f.machineID,
		Generation: 0, DesiredRev: 0, NoteIDs: []string{note.ID}}); err != nil {
		t.Fatal(err)
	}
	injection.arm.Store(true)
	d := NewDispatcher(f.srv)
	err := d.sendPrepared(ctx, delivery)
	if err == nil || !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Fatalf("the busy answer did not come back from the admitted send: %v", err)
	}
	// A wrong repeat send writes the delivery to the machine socket; a bounded
	// read catches it. Nothing else carries this turn's frame, so the quiet
	// read means the send stopped.
	deadline := time.Now().Add(3 * time.Second)
	for {
		readCtx, cancel := context.WithDeadline(context.Background(), deadline)
		_, raw, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			break
		}
		var frame protocol.Frame
		if jsonErr := json.Unmarshal(raw, &frame); jsonErr != nil {
			t.Fatalf("machine frame did not parse: %v", jsonErr)
		}
		if frame.Type == protocol.Deliver && frame.TurnID == turn.ID {
			t.Fatalf("the admitted turn was sent again after the busy answer")
		}
	}
	state, err := f.db.DeliveryState(ctx, turn.ID)
	if err != nil || state.Exec != "pending" {
		t.Fatalf("admitted turn state=%+v %v", state, err)
	}
}

// TestRetryBusyBoundsBusyRetriesAndPassesOthersThrough holds the retry shape
// the send and the event stream share: a busy answer is tried at most four
// times, any other error and a clean answer come back after one call.
func TestRetryBusyBoundsBusyRetriesAndPassesOthersThrough(t *testing.T) {
	t.Parallel()
	calls := 0
	busy := errors.New("SQLITE_BUSY: injected")
	_, err := retryBusy(context.Background(), func() (struct{}, error) {
		calls++
		return struct{}{}, busy
	})
	if calls != 4 || !errors.Is(err, busy) {
		t.Fatalf("busy retries=%d err=%v", calls, err)
	}
	calls = 0
	other := errors.New("not busy")
	_, err = retryBusy(context.Background(), func() (struct{}, error) {
		calls++
		return struct{}{}, other
	})
	if calls != 1 || !errors.Is(err, other) {
		t.Fatalf("other retries=%d err=%v", calls, err)
	}
	calls = 0
	_, err = retryBusy(context.Background(), func() (struct{}, error) {
		calls++
		return struct{}{}, nil
	})
	if calls != 1 || err != nil {
		t.Fatalf("clean retries=%d err=%v", calls, err)
	}
}
