package server

import "testing"

// The queue position the shared test lock's waiter prints, read leniently from the last line of a running command's log tail.
// The first case is a line captured from a real wait on 2026-11-28 (the holder text is what scripts/test-lock.sh wrote then);
// the parser must survive rewording of everything but the `position N` field.
const testLockSample = `waiting for the test lock (position 6, held by env HOME=/tmp/tmp.djdAJA/home CODEX_HOME=/tmp/tmp.djdAJA/codex CLAUDE_CONFIG_DIR=/tmp/tmp.djdAJA/claude AIMEBU_CONFIG_DIR=/tmp/tmp.djdAJA/aimebu AIMEBU_SENTRY_DSN=off go test -count=20 -run ^TestRemoteFolderMappingRequiresInstanceAdmin$ ./internal/store since 2026-11-28T11:46:38Z)`

func TestTestLockQueue(t *testing.T) {
	cases := []struct {
		why  string
		tail string
		want int
	}{
		{"a captured wait line", testLockSample, 6},
		{"the wait line as the tail's last line, after other output", "building ./...\nok  \texample.test/pkg 0.4s\n" + testLockSample, 6},
		{"a wait line followed by trailing blank lines", testLockSample + "\n\n", 6},
		{"a tail that ends mid-line under the wait line", testLockSample + "\nok \tpartial", 0},
		{"a log with no wait line at all", "ok  \texample.test/pkg 0.490s\n", 0},
		{"an empty tail", "", 0},
		{"the words without a position", "waiting for the test lock (held by go test since 2026-11-28T11:46:38Z)", 0},
		{"a wait line whose position is not a number", "waiting for the test lock (position soon, held by go test)", 0},
		{"a position of zero is not a queue", "waiting for the test lock (position 0, held by go test)", 0},
		{"the last of several wait lines wins", "waiting for the test lock (position 2, held by go test)\nwaiting for the test lock (position 5, held by go test)", 5},
	}
	for _, test := range cases {
		if got := testLockQueue(test.tail); got != test.want {
			t.Fatalf("%s: queue=%d, want %d", test.why, got, test.want)
		}
	}
}
