package server

import (
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"
)

// TestRunRecoverySweepLogsSlowSweepsByName pins the recovery block's
// slow-sweep line: a sweep over the threshold is logged with its name and
// duration, a fast one is silent, and an error still reaches the caller the
// way the unlogged path reported it.
func TestRunRecoverySweepLogsSlowSweepsByName(t *testing.T) {
	d := &Dispatcher{}
	prevThreshold := slowRecoverySweepLogAfter
	slowRecoverySweepLogAfter = time.Nanosecond
	t.Cleanup(func() { slowRecoverySweepLogAfter = prevThreshold })

	var buf strings.Builder
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })

	errs := []error{}
	d.runRecoverySweep(context.Background(), "SweepDispatcherFailovers", func() error {
		time.Sleep(2 * time.Millisecond)
		return nil
	}, func(err error) { errs = append(errs, err) })
	line := buf.String()
	if !strings.Contains(line, "recovery sweep SweepDispatcherFailovers took") {
		t.Fatalf("slow sweep not logged by name; log = %q", line)
	}

	buf.Reset()
	slowRecoverySweepLogAfter = time.Hour
	sentinel := errors.New("sweep failed")
	d.runRecoverySweep(context.Background(), "SweepWorkerAsks", func() error { return sentinel }, func(err error) { errs = append(errs, err) })
	if line := buf.String(); line != "" {
		t.Fatalf("a fast sweep was logged; log = %q", line)
	}
	if len(errs) != 1 || !errors.Is(errs[0], sentinel) {
		t.Fatalf("sweep errors reported = %v, want the sweep's own error once", errs)
	}

	buf.Reset()
	d.runRecoverySweep(context.Background(), "SweepWorkerRecoveries", func() error { return nil }, func(err error) { errs = append(errs, err) })
	if line := buf.String(); line != "" {
		t.Fatalf("a healthy sweep was logged; log = %q", line)
	}
	if len(errs) != 1 {
		t.Fatalf("healthy sweeps reported errors = %v", errs)
	}
}
