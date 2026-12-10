package supervisor

import (
	"errors"
	"regexp"
	"strings"
	"syscall"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

var resourceErrno = regexp.MustCompile(`(?i)\b(?:EAGAIN|ENOMEM)\b`)
var launchPrefix = regexp.MustCompile(`(?i)\b(?:exec|fork)(?:\s|:)`)

func resourceLaunchError(err error) bool {
	return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOMEM) || launchPrefix.MatchString(err.Error())
}

// resourceExhaustion reads only process launch and exit evidence. Adapter events
// describing tool activity are deliberately absent from this decision.
func resourceExhaustion(exit adapter.ExitInfo) bool {
	if exit.TerminalEvent || exit.CancelIntent || exit.LimitStall || exit.ExitCode == 0 {
		return false
	}
	for _, evidence := range []string{exit.ErrorEvent, exit.ErrorSummary, exit.StderrTail} {
		lower := strings.ToLower(evidence)
		if resourceErrno.MatchString(evidence) || strings.Contains(lower, "resource temporarily unavailable") ||
			strings.Contains(lower, "cannot allocate memory") {
			return true
		}
	}
	return false
}
