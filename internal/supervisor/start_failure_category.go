package supervisor

import (
	"errors"
	"os/exec"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// StartFailureCategory is the closed classification of a harness start failure carried to telemetry beside the
// fixed cause phrase and as the cause_category tag. The full set is fixed constants: a category is set only when a
// typed error kind or existing exit evidence proves it, and every ambiguous failure is unknown. No identifying text
// (agent id, turn id, path, stderr, harness output) is ever part of the category, cause or tag.
type StartFailureCategory string

const (
	StartFailureDockerUnavailable         StartFailureCategory = "docker_unavailable"
	StartFailureDockerContainerTimeout    StartFailureCategory = "docker_container_timeout"
	StartFailureDockerHarnessNotStarted   StartFailureCategory = "docker_harness_not_started"
	StartFailureDockerWorktreeNotMounted  StartFailureCategory = "docker_worktree_not_mounted"
	StartFailureHarnessImageOutdated      StartFailureCategory = "harness_image_outdated"
	StartFailureLauncherKilled            StartFailureCategory = "launcher_killed"
	StartFailureResourceExhausted         StartFailureCategory = "resource_exhausted"
	StartFailureDiskFull                  StartFailureCategory = "disk_full"
	StartFailureWarmProcessUnconfirmed    StartFailureCategory = "warm_process_unconfirmed"
	StartFailureKeepaliveScopeUnconfirmed StartFailureCategory = "keepalive_scope_unconfirmed"
	StartFailureLegacySessionCopyRejected StartFailureCategory = "legacy_session_copy_rejected"
	// StartFailureLauncherDeadline names what happened, not the one wait that causes it today: a start-time deadline
	// the launcher owed us an answer within ran out. Today that is the Docker launcher's feature probe budget
	// (adapter.ErrLauncherProbeTimeout); another launcher answer deadline can map to it without a new category.
	StartFailureLauncherDeadline                StartFailureCategory = "launcher_deadline"
	StartFailureContextOverflowCompactionFailed StartFailureCategory = "context_overflow_compaction_failed"
	StartFailureInvalidTurnSpec                 StartFailureCategory = "invalid_turn_spec"
	StartFailureHarnessBinaryMissing            StartFailureCategory = "harness_binary_missing"
	StartFailureUnknown                         StartFailureCategory = "unknown"
)

// Valid says whether the category is one of the closed constants. Telemetry only receives a category that passes
// this check; an invalid value falls back to unknown before the cause or tag is formed.
func (c StartFailureCategory) Valid() bool {
	switch c {
	case StartFailureDockerUnavailable, StartFailureDockerContainerTimeout, StartFailureDockerHarnessNotStarted,
		StartFailureDockerWorktreeNotMounted, StartFailureHarnessImageOutdated, StartFailureLauncherKilled,
		StartFailureResourceExhausted, StartFailureDiskFull, StartFailureWarmProcessUnconfirmed,
		StartFailureKeepaliveScopeUnconfirmed, StartFailureLegacySessionCopyRejected, StartFailureLauncherDeadline,
		StartFailureContextOverflowCompactionFailed, StartFailureInvalidTurnSpec, StartFailureHarnessBinaryMissing,
		StartFailureUnknown:
		return true
	}
	return false
}

// warning says whether the category goes to Sentry as a warning (a degradation the system recovers from or an
// environment condition) rather than an error. docker_unavailable is local-only and never reaches dispatch.
func (c StartFailureCategory) warning() bool {
	switch c {
	case StartFailureResourceExhausted, StartFailureWarmProcessUnconfirmed, StartFailureDockerHarnessNotStarted,
		StartFailureDockerContainerTimeout, StartFailureContextOverflowCompactionFailed, StartFailureLauncherDeadline:
		return true
	}
	return false
}

// startFailureCategory classifies a failed start from typed error kinds, the exit's ResourceNeverStarted evidence
// and the existing disk-full evidence detector, never by matching the error's message text. A category without such
// evidence is unknown.
func startFailureCategory(startErr error, exit adapter.ExitInfo) StartFailureCategory {
	if startErr == nil {
		return StartFailureUnknown
	}
	switch {
	case errors.Is(startErr, adapter.ErrDockerUnavailable):
		return StartFailureDockerUnavailable
	case errors.Is(startErr, adapter.ErrHarnessContainerTimeout):
		return StartFailureDockerContainerTimeout
	case errors.Is(startErr, adapter.ErrLauncherNeverStarted):
		return StartFailureDockerHarnessNotStarted
	case errors.Is(startErr, adapter.ErrLauncherKilled):
		return StartFailureLauncherKilled
	case errors.Is(startErr, adapter.ErrHarnessImageOutdated):
		return StartFailureHarnessImageOutdated
	case errors.Is(startErr, adapter.ErrInvalidTurnSpec):
		return StartFailureInvalidTurnSpec
	case errors.Is(startErr, exec.ErrNotFound):
		return StartFailureHarnessBinaryMissing
	case errors.Is(startErr, errWarmUnconfirmed):
		return StartFailureWarmProcessUnconfirmed
	case errors.Is(startErr, errUnconfirmed), errors.Is(startErr, errScopeNotHere):
		return StartFailureKeepaliveScopeUnconfirmed
	case errors.Is(startErr, errLegacySessionCopyRejected):
		return StartFailureLegacySessionCopyRejected
	case errors.Is(startErr, adapter.ErrLauncherProbeTimeout), errors.Is(startErr, errColdFirstEventDeadline):
		// The adapter's own probe deadline ran out, or a cold harness emitted no first event within its start
		// deadline: the host was too slow to answer/start. A machine condition, reported as a warning like the other
		// recoverable degradations; another launcher answer deadline belongs here too (StartFailureLauncherDeadline
		// names what happened, not one wait).
		return StartFailureLauncherDeadline
	case errors.Is(startErr, adapter.ErrContextOverflowCompactionFailed):
		return StartFailureContextOverflowCompactionFailed
	case exit.ResourceNeverStarted:
		return StartFailureResourceExhausted
	case store.DiskFullEvidence(exit.ErrorSummary, exit.StderrTail):
		return StartFailureDiskFull
	}
	return StartFailureUnknown
}
