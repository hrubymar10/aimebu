// Package processid reports when a process started, for telling a process from a later one that reuses its pid.
package processid

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// StartState is what the system said about a process's start: it ran and reports one (StartKnown, with the start string), it ran
// and reports no such process (StartGone), or it could not tell (StartUnknown: ps missing, not runnable, out of permission, or
// answering anything else). Only StartGone, and a StartKnown whose start differs, prove a pid's process changed; StartUnknown
// proves nothing and must never be read as either.
type StartState int

const (
	StartKnown StartState = iota
	StartGone
	StartUnknown
)

// State reports a process's own start with three outcomes. A non-positive pid is unknown rather than a signal target.
func State(pid int) (StartState, string) {
	if pid <= 0 {
		return StartUnknown, ""
	}
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err == nil {
		if start := strings.TrimSpace(string(out)); start != "" {
			return StartKnown, start
		}
		return StartUnknown, ""
	}
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return StartGone, ""
	}
	return StartUnknown, ""
}

// Start is the system's own record of when a process started, or "" when it cannot be established (gone or unknown).
func Start(pid int) string {
	if pid <= 0 {
		return ""
	}
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
