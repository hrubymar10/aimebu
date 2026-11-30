package main

import (
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

// Only the answer `supervisor status` gives for "no supervisor" counts as gone; a status that hangs, cannot start or errors must fail the check.
func TestSupervisorState(t *testing.T) {
	for _, tc := range []struct {
		name           string
		code           int
		stdout, stderr string
		want           supervisorAnswer
	}{
		{"gone", 1, "supervisor is not running\n", "", supervisorGone},
		{"running", 0, "supervisor is running (pid 7)\n", "", supervisorRunning},
		{"could not start or timed out", -1, "", "fork/exec: no such file", supervisorFailure},
		{"exit 1 with an error on stderr", 1, "", "read supervisors: permission denied\n", supervisorFailure},
		{"exit 1 with the line and an error on stderr", 1, "supervisor is not running\n", "warning: x\n", supervisorFailure},
		{"exit 2", 2, "supervisor is not running\n", "", supervisorFailure},
		{"exit 1 without the line", 1, "something else\n", "", supervisorFailure},
		{"empty output", 1, "", "", supervisorFailure},
		{"exit 1 saying running", 1, "supervisor is running (pid 7)\n", "", supervisorFailure},
		{"exit 0 without the line", 0, "", "", supervisorFailure},
		{"killed with partial output", -1, "supervisor is not running", "", supervisorFailure},
	} {
		if got := supervisorState(tc.code, tc.stdout, tc.stderr); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
