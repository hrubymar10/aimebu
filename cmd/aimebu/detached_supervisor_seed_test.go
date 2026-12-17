package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sqlite "modernc.org/sqlite"

	"github.com/hrubymar10/aimebu/v2/internal/sqliteutil"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The seed of the detached-supervisor restart tests writes the project, the room, the agent and the message through its own store
// while the first server is still running and writing the same database: the test's store is a second writer. Every seed call
// reads and then writes inside one deferred transaction, so a commit that lands in between refuses the read-to-write upgrade
// with SQLITE_BUSY_SNAPSHOT and the whole run once failed in AddMember with "database is locked (517)". These hooks reproduce
// that exactly, deterministically: the driver copy lets a second connection commit after the AddMember transaction has read
// (Tx.addMemberOnly's room/project read) and just before its first write (Tx.setFlowRoomHome) is sent.

var seedHookSeq atomic.Int64

type seedBusyHook struct {
	once      sync.Once
	armed     atomic.Bool
	fired     atomic.Bool
	start     chan struct{}
	committed chan struct{}
}

// arm lets the hook fire from then on; the store's own opening migrations run through the same driver and must never fire it.
func (h *seedBusyHook) arm() { h.armed.Store(true) }

// fired says whether the hook ever fired; the pin-down test fails when it did not, so a silent hook cannot make the test pass.
func (h *seedBusyHook) wasFired() bool { return h.fired.Load() }

func newSeedBusyHook() *seedBusyHook {
	return &seedBusyHook{start: make(chan struct{}), committed: make(chan struct{})}
}

// driverName registers a copy of the plain SQLite driver that reports to this hook, for store.Options.DriverName.
func (h *seedBusyHook) driverName() string {
	name := fmt.Sprintf("aimebu-seed-busy-%d", seedHookSeq.Add(1))
	sql.Register(name, seedHookDriver{inner: &sqlite.Driver{}, hook: h})
	return name
}

// fire tells the competing writer to commit and waits until it has, so the transaction's later writes meet a WAL that moved
// past the snapshot the transaction's first read took. It acts once.
func (h *seedBusyHook) fire() {
	h.once.Do(func() {
		h.fired.Store(true)
		close(h.start)
		<-h.committed
	})
}

type seedHookDriver struct {
	inner driver.Driver
	hook  *seedBusyHook
}

func (d seedHookDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &seedHookConn{Conn: conn, hook: d.hook}, nil
}

type seedHookConn struct {
	driver.Conn
	hook *seedBusyHook
	inTx atomic.Bool
}

func seedHookWatches(query string) bool {
	// Tx.setFlowRoomHome's first write, the first write of the AddMember transaction: the hook fires just before it is sent. The
	// "? WHERE id=?" keeps the migrations' UPDATE agent SET home_room_id=(SELECT ...) statements, which run through the same
	// driver at store.Open, from matching.
	return strings.Contains(query, "UPDATE agent SET home_room_id=? WHERE id=?")
}

func (c *seedHookConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return queryer.QueryContext(ctx, query, args)
}

func (c *seedHookConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	execer, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	// The hook fires before the transaction's first write is sent: by then the transaction has read (the room/project read's Scan
	// ran before setFlowRoomHome), so its snapshot predates the competing commit, and the write meets a moved WAL.
	if c.hook.armed.Load() && c.inTx.Load() && seedHookWatches(query) {
		c.hook.fire()
	}
	return execer.ExecContext(ctx, query, args)
}

func (c *seedHookConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *seedHookConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	c.inTx.Store(true)
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		inner, err := beginner.BeginTx(ctx, options)
		return &seedHookTx{conn: c, inner: inner}, err
	}
	inner, err := c.Conn.Begin() //nolint:staticcheck
	return &seedHookTx{conn: c, inner: inner}, err
}

type seedHookTx struct {
	conn  *seedHookConn
	inner driver.Tx
}

func (t *seedHookTx) Commit() error {
	err := t.inner.Commit()
	t.conn.inTx.Store(false)
	return err
}

func (t *seedHookTx) Rollback() error {
	err := t.inner.Rollback()
	t.conn.inTx.Store(false)
	return err
}

// TestDetachedSupervisorSeedSurvivesASecondWriter pins the seed's busy-snapshot exposure down (a pin-down of the flake behind
// TestDetachedSupervisorCompletesTurnAcrossServerRestart, not a red of product behaviour: the store's deferred transactions are
// right for its single production writer, and the seed, as the second writer, restarts its calls on a busy answer). The hook
// commits a competing write between the AddMember transaction's read and its first write; without the restart the call fails
// with "database is locked (517)", with it the seed finishes.
func TestDetachedSupervisorSeedSurvivesASecondWriter(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "server", "aimebu.sqlite")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	hook := newSeedBusyHook()
	db, err := store.Open(context.Background(), path, store.Options{DriverName: hook.driverName()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	competitor, err := sql.Open("sqlite", sqliteutil.DSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	defer competitor.Close()
	if _, err := competitor.Exec(`CREATE TABLE busy_probe(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var machineID string
	if err := db.Tx(ctx, func(tx *store.Tx) error {
		machine, err := tx.CreateMachine(store.Machine{Name: "seed", KeyHash: "hash", Approved: true, IsHost: true})
		machineID = machine.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	go func() {
		<-hook.start
		if _, err := competitor.Exec(`INSERT INTO busy_probe(id) VALUES (1)`); err != nil {
			t.Errorf("the competing write failed: %v", err)
		}
		close(hook.committed)
	}()
	hook.arm()
	seedRestartProject(t, db, root, machineID, false)
	if !hook.wasFired() {
		t.Fatal("the hook never fired: the AddMember read was not seen")
	}
}
