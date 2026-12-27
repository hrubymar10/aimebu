package codex

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// compactTimeout bounds one manual compaction: the app-server reads the whole
// conversation, summarizes it with the model, and writes the retained context.
const compactTimeout = 10 * time.Minute

// Compact resumes a stored native thread and asks the app-server to compact
// it. The app-server reports no token counts for the compaction, so the
// returned Compaction leaves them zero, like the automatic compaction events
// this adapter already emits.
func (a *Adapter) Compact(ctx context.Context, spec adapter.TurnSpec) (adapter.Compaction, error) {
	handle := strings.TrimSpace(spec.NativeSessionHandle)
	if handle == "" || !spec.NativeSessionStarted {
		return adapter.Compaction{}, errors.New("Codex compaction needs a started native session")
	}
	l, err := a.prepareWarm(spec)
	if err != nil {
		return adapter.Compaction{}, err
	}
	w, err := a.startWarmProcess(ctx, spec, l)
	if err != nil {
		return adapter.Compaction{}, err
	}
	fail := func(err error) (adapter.Compaction, error) {
		// No turn ran, so there is no telemetry to flush: close with the short
		// grace the failed launch path also uses.
		w.otel = false
		if closeErr := w.Close(2 * time.Second); closeErr != nil {
			return adapter.Compaction{}, fmt.Errorf("%w (and the app-server did not end: %v)", err, closeErr)
		}
		return adapter.Compaction{}, err
	}
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var answer struct {
		CodexHome string `json:"codexHome"`
	}
	err = w.call(initCtx, "initialize", map[string]any{"clientInfo": map[string]string{
		"name": "aimebu", "title": "aimebu", "version": "2"},
		"capabilities": map[string]bool{"experimentalApi": false, "requestAttestation": false}}, &answer)
	expectedHome := l.runtimeDir
	if a.variant() == "docker" {
		expectedHome = filepath.Dir(l.authPath)
	}
	if err == nil && filepath.Clean(answer.CodexHome) != filepath.Clean(expectedHome) {
		err = fmt.Errorf("Codex app-server home %q differs from expected home %q", answer.CodexHome, expectedHome)
	}
	if err == nil {
		err = w.notify("initialized", map[string]any{})
	}
	if err != nil {
		return fail(err)
	}
	compactCtx, cancelCompact := context.WithTimeout(ctx, compactTimeout)
	defer cancelCompact()
	var resumed struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	params := map[string]any{"threadId": handle, "model": spec.Agent.Model,
		"cwd": l.visibleCheckout, "approvalPolicy": "never", "sandbox": "danger-full-access",
		"excludeTurns": true}
	// The same bypass a guarded turn's thread/resume carries (warm_turn.go): the hook outside the person's config is untrusted.
	if w.guardHook {
		params["config"] = map[string]any{"bypass_hook_trust": true}
	}
	if err := w.call(compactCtx, "thread/resume", params, &resumed); err != nil {
		return fail(err)
	}
	if resumed.Thread.ID != handle {
		return fail(fmt.Errorf("Codex warm thread ID missing or changed"))
	}
	done := make(chan struct{})
	w.mu.Lock()
	w.compactDone = done
	w.mu.Unlock()
	started := make(chan error, 1)
	go func() {
		started <- w.call(compactCtx, "thread/compact/start", map[string]any{"threadId": handle}, nil)
	}()
	if err := w.awaitCompactStart(compactCtx, started, done); err != nil {
		return fail(err)
	}
	if err := w.Close(2 * time.Second); err != nil {
		return adapter.Compaction{}, fmt.Errorf("Codex app-server did not end after the compaction: %w", err)
	}
	return adapter.Compaction{}, nil
}

// awaitCompactStart waits for the compaction's start call, the compacted
// notification, or the context. The start can fail because the deadline fired
// (the app-server is killed with the context), so the context's own cause is
// what the caller classifies: it wins over the start's error.
func (w *codexWarmSession) awaitCompactStart(ctx context.Context, started <-chan error, done chan struct{}) error {
	select {
	case err := <-started:
		if err != nil {
			// The start's error can be the kill the caller's deadline sent (the
			// process's stdin closed under it), observed before the deadline has
			// reached this context: the context's own cause is what the caller
			// classifies.
			if ctxErr := contextCause(ctx); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		return w.awaitCompaction(ctx)
	case <-done:
		// The compacted notification is the completion evidence; the start RPC's reply can be absent or delayed.
		select {
		case err := <-started:
			if err != nil {
				// The same classification the start branch applies: the error
				// can be the kill the caller's deadline sent, observed before
				// the deadline has reached this context.
				if ctxErr := contextCause(ctx); ctxErr != nil {
					return ctxErr
				}
				return err
			}
		default:
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}
