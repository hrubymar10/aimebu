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
// and reports no such process (StartGone), or it could not tell (StartUnknown: neither the ps query nor Linux procfs gave a usable
// start and the pid could not be confirmed gone, for example because both are missing, not runnable, out of permission, or
// answering anything else). Only StartGone, and a StartKnown whose start differs, prove a pid's process changed; StartUnknown
// proves nothing and must never be read as either.
type StartState int

const (
	StartKnown StartState = iota
	StartGone
	StartUnknown
)

// procRoot is /proc on Linux; tests point it at a temporary root to exercise a host or pid without procfs.
var procRoot = "/proc"

// State reports a process's own start with three outcomes. A non-positive pid is unknown rather than a signal target.
func State(pid int) (StartState, string) {
	if pid <= 0 {
		return StartUnknown, ""
	}
	if start, ok := lookupStart(pid); ok {
		return StartKnown, start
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
	start, _ := lookupStart(pid)
	return start
}

// lookupStart asks the system for pid's start. ps goes first so hosts where it works keep the lstart value byte-for-byte; a ps
// that is missing, exits nonzero, prints nothing or prints a non-lstart answer falls back to Linux procfs. An answer from either
// source is only trusted when it has the lstart shape; neither source failing proves nothing about the process.
func lookupStart(pid int) (string, bool) {
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err == nil {
		if start := strings.TrimSpace(string(out)); isLstart(start) {
			return start, true
		}
	}
	if start, ok := procStart(pid); ok && isLstart(start) {
		return start, true
	}
	return "", false
}

// isLstart reports whether start has the shape ps prints for lstart (weekday, month, day, clock and year), so a garbled answer
// from a ps that does not support the query is not mistaken for a known process start.
func isLstart(start string) bool {
	fields := strings.Fields(start)
	if len(fields) != 5 {
		return false
	}
	if !digits(fields[2]) {
		return false
	}
	if day, err := strconv.Atoi(fields[2]); err != nil || day < 1 || day > 31 {
		return false
	}
	clock := fields[3]
	if len(clock) != 8 || clock[2] != ':' || clock[5] != ':' ||
		!digits(clock[:2]) || !digits(clock[3:5]) || !digits(clock[6:]) {
		return false
	}
	if hour, _ := strconv.Atoi(clock[:2]); hour > 23 {
		return false
	}
	if minute, _ := strconv.Atoi(clock[3:5]); minute > 59 {
		return false
	}
	if second, _ := strconv.Atoi(clock[6:]); second > 60 {
		return false
	}
	if len(fields[4]) != 4 || !digits(fields[4]) {
		return false
	}
	return true
}

func digits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
