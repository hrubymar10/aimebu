package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// stepClock returns a deterministic clock that steps `step` forward on every
// reading, so a test drives the slow-frame timer past its threshold and
// asserts on exact durations without sleeping.
func stepClock(step time.Duration) func() time.Time {
	now := time.Unix(0, 0)
	var mu sync.Mutex
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(step)
		return now
	}
}

// sendAnswer writes one answer frame to a dialed machine socket and reads the receipt frame it answers with.
func sendAnswer(t *testing.T, conn *websocket.Conn, agentID string, turnID string, candidate string) protocol.Frame {
	t.Helper()
	sum := sha256.Sum256([]byte(candidate))
	raw, err := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Answer, AgentID: agentID, Generation: 0,
		TurnID: turnID, AnswerRev: 0, Digest: hex.EncodeToString(sum[:]), Candidate: candidate})
	if err != nil {
		t.Fatal(err)
	}
	ioCtx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	if err := conn.Write(ioCtx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, raw, err = readWithin(t, conn, "answer receipt")
	if err != nil {
		t.Fatal(err)
	}
	var response protocol.Frame
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	return response
}

// waitForLog polls the captured log until the wanted line appears, so the
// deferred slow-frame log of a frame whose receipt the test already read is
// not missed.
func waitForLog(t *testing.T, buf *lockedBuffer, contains string) string {
	t.Helper()
	deadline := time.Now().Add(waitGuard)
	for {
		if line := strings.Contains(buf.String(), contains); line {
			for _, entry := range strings.Split(buf.String(), "\n") {
				if strings.Contains(entry, contains) {
					return entry
				}
			}
		}
		if time.Now().After(deadline) {
			dumpGoroutines(fmt.Sprintf("log line %q missing", contains))
			t.Fatalf("log line with %q did not appear within %s (the goroutines are on stderr); log:\n%s", contains, waitGuard, buf.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The slow-frame line of an answer names the sub-phases of its handling, and
// the phases plus the unmeasured remainder add up to the whole handling time,
// so the line decomposes the frame instead of measuring a narrower span.
func TestSlowAnswerFrameLogsPhasesThatAddUpToHandling(t *testing.T) {
	// Not parallel: it replaces the server's frame clock and the process-wide log output.
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	const step = 100 * time.Millisecond
	f.srv.frameClock = stepClock(step)
	var logs lockedBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	defer conn.Close(websocket.StatusNormalClosure, "")
	candidate := fmt.Sprintf(`{"messages":[{"room":%q,"body":"one"},{"room":%q,"body":"two"}]}`, f.room.ID, f.room.ID)
	response := sendAnswer(t, conn, agent.ID, turn.ID, candidate)
	if response.Type != protocol.Receipt || response.Result != "committed" {
		t.Fatalf("answer rejected: %+v", response)
	}

	line := waitForLog(t, &logs, "slow frame type=answer")
	fields := map[string]string{}
	for _, field := range strings.Fields(line) {
		if key, value, found := strings.Cut(field, "="); found {
			fields[key] = value
		}
	}
	parse := func(key string) time.Duration {
		t.Helper()
		value, ok := fields[key]
		if !ok {
			t.Fatalf("slow-frame line has no %s=: %s", key, line)
		}
		duration, err := time.ParseDuration(value)
		if err != nil {
			t.Fatalf("slow-frame line %s=%q: %v", key, value, err)
		}
		return duration
	}
	handling := parse("handling")
	if handling <= time.Second {
		t.Fatalf("the deterministic clock did not carry the answer past the slow-frame threshold: %s", line)
	}
	phases := []string{"turn_binding", "turn_mode", "pre", "begin_tx", "cb_head", "cb_validate", "cb_messages", "cb_tail", "commit", "post", "other"}
	sum := time.Duration(0)
	for _, phase := range phases {
		duration := parse(phase)
		if phase != "other" && duration < step {
			t.Fatalf("phase %s=%s is empty; the deterministic clock gives every marked phase at least one step: %s", phase, duration, line)
		}
		sum += duration
	}
	if sum != handling {
		t.Fatalf("phases and remainder do not add up to the handling time: %s != %s in %s", sum, handling, line)
	}
	if other := parse("other"); other >= handling/2 {
		t.Fatalf("the unmeasured remainder dominates the phases: other=%s in %s", other, line)
	}
	if fields["parsed"] != "2" || fields["committed"] != "2" {
		t.Fatalf("message counts: parsed=%s committed=%s in %s", fields["parsed"], fields["committed"], line)
	}
}

// A slow frame that is not an answer keeps the plain slow-frame line.
func TestSlowNonAnswerFrameKeepsPlainLine(t *testing.T) {
	// Not parallel: it replaces the server's frame clock and the process-wide log output.
	f := newFixture(t)
	f.seed()
	// A non-answer frame reads the clock twice (start, elapsed), so the step must clear the 1s threshold on its own.
	f.srv.frameClock = stepClock(1100 * time.Millisecond)
	var logs lockedBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	conn := f.dialMachine(t, nil)
	defer conn.Close(websocket.StatusNormalClosure, "")
	raw, err := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.KeepAliveFrame})
	if err != nil {
		t.Fatal(err)
	}
	ioCtx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	if err := conn.Write(ioCtx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	line := waitForLog(t, &logs, "slow frame type=keep_alive")
	if strings.Contains(line, "turn_binding=") || strings.Contains(line, "cb_head=") {
		t.Fatalf("a non-answer frame grew answer phases: %s", line)
	}
}
