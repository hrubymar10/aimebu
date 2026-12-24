package server

import (
	"context"
	"fmt"
	"os"
	"runtime/pprof"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// waitGuard bounds waits in the server tests for a state that should arrive
// once its cause runs. It is generous on purpose: it is for a hang, not for a
// slow machine.
const waitGuard = 30 * time.Second

// frameReadLimit bounds one websocket frame read. A frame for a write the test
// just sent has been seen taking past 10 s under the full gate, so this is
// deliberately larger than waitGuard.
const frameReadLimit = 60 * time.Second

// dumpGoroutines prints every goroutine of the test binary to stderr, the way
// a SIGQUIT would, so a wait that gave up shows what it was waiting for.
func dumpGoroutines(reason string) {
	fmt.Fprintf(os.Stderr, "--- %s; goroutines of the test binary:\n", reason)
	_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
}

// timedOut dumps the goroutines and fails a wait that waited out its guard.
func timedOut(t *testing.T, what string, limit time.Duration) {
	t.Helper()
	dumpGoroutines(fmt.Sprintf("%s: nothing within %s", what, limit))
	t.Fatalf("%s: nothing within %s (the goroutines are on stderr)", what, limit)
}

// receive waits for a value for at most limit and dumps the goroutines on a
// timeout, so a hang shows what it was waiting for.
func receive[T any](t testing.TB, what string, ch <-chan T, limit time.Duration) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(limit):
		dumpGoroutines(fmt.Sprintf("%s: nothing within %s", what, limit))
		t.Fatalf("%s: nothing within %s (the goroutines are on stderr)", what, limit)
		panic("unreachable")
	}
}

// readWithin reads one websocket frame with the generous frame limit. A
// deadline dumps the goroutines and fails; any other read error (for example
// the server closing the socket) is returned so the test can assert the close.
func readWithin(t *testing.T, conn *websocket.Conn, what string) (websocket.MessageType, []byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), frameReadLimit)
	defer cancel()
	typ, raw, err := conn.Read(ctx)
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		timedOut(t, what, frameReadLimit)
	}
	return typ, raw, err
}
