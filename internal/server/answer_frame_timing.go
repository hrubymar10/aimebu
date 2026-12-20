package server

import (
	"fmt"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// answerFrameTiming collects one answer frame's phase timings and message
// counts for its slow-frame log line. The store records the transaction
// phases on the AnswerPhases it is handed on the AnswerInput; the server
// records its own phases around them and the parsed and committed message
// counts beside them.
type answerFrameTiming struct {
	phases    *store.AnswerPhases
	parsed    int // the messages the frame's candidate parsed into (0 when it did not parse)
	committed int // the messages the commit committed (a held or error answer commits none)
}

// newAnswerFrameTiming starts a recorder whose durations are measured with now.
func newAnswerFrameTiming(now func() time.Time) *answerFrameTiming {
	return &answerFrameTiming{phases: store.NewAnswerPhases(now)}
}

// answerPhaseFields are the phases the slow-frame line names, in log order.
var answerPhaseFields = []struct {
	name  string
	phase store.AnswerPhase
}{
	{"turn_binding", store.PhaseTurnBinding},
	{"turn_mode", store.PhaseTurnMode},
	{"pre", store.PhasePre},
	{"begin_tx", store.PhaseBeginTx},
	{"cb_head", store.PhaseCallbackHead},
	{"cb_validate", store.PhaseCallbackValidate},
	{"cb_messages", store.PhaseCommitMessages},
	{"cb_tail", store.PhaseCallbackTail},
	{"commit", store.PhaseCommit},
	{"post", store.PhasePost},
}

// phaseLine renders the named phases and the unmeasured remainder. The phases
// and the remainder add up to the whole handling time: everything the frame
// spent outside a measured phase (the inbound dispatch and this line's own
// formatting) is the remainder, so a reader can trust the phases to account
// for the total.
func (t *answerFrameTiming) phaseLine(handling time.Duration) string {
	line := ""
	measured := time.Duration(0)
	for _, phase := range answerPhaseFields {
		duration := t.phases.Duration(phase.phase)
		measured += duration
		line += fmt.Sprintf(" %s=%s", phase.name, duration.Round(time.Millisecond))
	}
	other := handling - measured
	if other < 0 {
		other = 0
	}
	return line + fmt.Sprintf(" other=%s", other.Round(time.Millisecond))
}

// frameNow is the clock the slow-frame timer reads: time.Now, or what a test
// replaced it with.
func (s *Server) frameNow() time.Time {
	if s.frameClock != nil {
		return s.frameClock()
	}
	return time.Now()
}
