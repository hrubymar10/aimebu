package adapter

import (
	"context"
	"time"
)

// LauncherStartAnswerLimit bounds how long a cold start waits for a launcher with turn_activity to answer whether it reached its
// `docker exec`: its exec ID line, or the end of its stderr with no such line. The launcher prints the line before it starts the
// container process, so this only covers a launcher that is slow to resolve its container; a launcher that hangs stays under the
// supervisor's cold first-event deadline, which is longer and is also the one that classifies the failure.
const LauncherStartAnswerLimit = 5 * time.Second

// AwaitColdLauncherStart lets a cold start see a launcher that ended before starting its harness process. It waits up to
// LauncherStartAnswerLimit for the launcher's start answer (or until ctx ends). When the launcher was asked for its exec ID and ended
// without printing one, it aborts the returned turn and returns ErrLauncherNeverStarted instead of a live-looking Turn.
func AwaitColdLauncherStart(ctx context.Context, turn Turn, identity *ContainerIdentity) (Turn, error) {
	if turn == nil || identity == nil {
		return turn, nil
	}
	if err := identity.AwaitLauncherStarted(ctx, LauncherStartAnswerLimit); err != nil {
		AbortStartedTurn(turn)
		return nil, err
	}
	if _, neverStarted := identity.Container(); neverStarted {
		AbortStartedTurn(turn)
		return nil, identity.NeverStartedError()
	}
	return turn, nil
}

// AbortStartedTurn ends a turn whose start failed after its process had already been created, and waits for the process to be reaped:
// a start failure must not leave a harness running untracked.
func AbortStartedTurn(turn Turn) {
	if turn == nil {
		return
	}
	if killer, ok := turn.(interface{ Kill() error }); ok {
		_ = killer.Kill()
	} else {
		_ = turn.Cancel()
	}
	for range turn.Events() {
	}
	_, _ = turn.Wait()
}
