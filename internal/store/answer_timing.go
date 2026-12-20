package store

import (
	"context"
	"time"
)

// AnswerPhase names one measured span of one answer frame's handling. The
// spans are cut so that, together with the unmeasured remainder the server
// logs as `other`, they add up to the whole slow-frame `handling=` time: the
// pre-ApplyAnswer reads (TurnBinding and TurnMode timed separately, because
// both read on the single writer connection and can absorb writer wait), the
// transaction's BeginTx wait and COMMIT, the commit callback from its head
// through the per-message commit to the settlement tail, and the post-handler
// work (the notice prefetch and the receipt sends).
type AnswerPhase int

const (
	// PhaseTurnBinding is the TurnBinding read before ApplyAnswer.
	PhaseTurnBinding AnswerPhase = iota
	// PhaseTurnMode is the TurnMode read before ApplyAnswer.
	PhaseTurnMode
	// PhasePre is the rest of the pre-ApplyAnswer work: the digest check, the
	// parse, and the empty-answer evidence read.
	PhasePre
	// PhaseBeginTx is Store.Tx's wait for the single writer connection and its
	// BEGIN.
	PhaseBeginTx
	// PhaseCallbackHead is the commit callback through the turn and receipt
	// lookups and a switch-handoff answer.
	PhaseCallbackHead
	// PhaseCallbackValidate is reference resolution, validation, and the
	// held-or-committed decision.
	PhaseCallbackValidate
	// PhaseCommitMessages is commitAnswerMessages: the per-message inserts and
	// their fan-out.
	PhaseCommitMessages
	// PhaseCallbackTail is settlement through diagnostic completion.
	PhaseCallbackTail
	// PhaseCommit is the transaction's COMMIT.
	PhaseCommit
	// PhasePost is the post-handler work: the notice-output prefetch and the
	// receipt sends.
	PhasePost
	phaseCount
)

// AnswerPhases accumulates the wall time of one answer frame's phases. The
// server creates one per answer frame and hands it to the store on the
// AnswerInput; every phase boundary calls Mark, which adds the time since the
// previous mark (or the recorder's creation) to the named phase. A nil
// recorder times nothing, so the marks on paths that were not given one cost
// nothing.
type AnswerPhases struct {
	now   func() time.Time
	last  time.Time
	spans [phaseCount]time.Duration
}

// NewAnswerPhases starts a recorder whose durations are measured with now.
func NewAnswerPhases(now func() time.Time) *AnswerPhases {
	return &AnswerPhases{now: now, last: now()}
}

// Mark closes the named phase: the time since the previous mark joins it, and
// the next span opens. Nil-receiver calls are ignored.
func (p *AnswerPhases) Mark(phase AnswerPhase) {
	if p == nil {
		return
	}
	now := p.now()
	p.spans[phase] += now.Sub(p.last)
	p.last = now
}

// Duration returns the recorded total of one phase.
func (p *AnswerPhases) Duration(phase AnswerPhase) time.Duration {
	if p == nil {
		return 0
	}
	return p.spans[phase]
}

// Sum returns the total of every recorded phase.
func (p *AnswerPhases) Sum() time.Duration {
	if p == nil {
		return 0
	}
	var total time.Duration
	for _, span := range p.spans {
		total += span
	}
	return total
}

// txTimingKey carries an answer's phase recorder through the context, so the
// Store.Tx that runs its commit can mark the BeginTx wait and the commit.
type txTimingKey struct{}

// withTxTiming returns a context that makes a Store.Tx started with it mark
// its BeginTx wait and its commit duration on the recorder.
func withTxTiming(ctx context.Context, phases *AnswerPhases) context.Context {
	if phases == nil {
		return ctx
	}
	return context.WithValue(ctx, txTimingKey{}, phases)
}
