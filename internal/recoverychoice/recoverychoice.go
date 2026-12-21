// Package recoverychoice is the one table of which decisions each kind of recovery item takes. The store enforces it when a recovery is
// decided, the server names from it the choices a refused decision could have used, and the resolve_recovery tool's description is generated
// from it, so the three cannot drift apart.
package recoverychoice

import "strings"

// Kind names one kind of recovery item and the choices it takes.
type Kind struct {
	Name    string
	Label   string // how the tool description names the kind
	Choices []string
}

// The kinds. A turn recovery covers an uncertain outcome, a failed start and a warm process that was not confirmed ended; the item itself may
// offer fewer of its choices (a turn that did nothing offers Retry and Abandon only), see Offered.
const (
	Turn           = "turn"
	BrokenSession  = "broken_session"
	AnswerHeld     = "answer_held"
	Paused         = "paused"
	OverlapWait    = "overlap_wait"
	CompactionLoop = "compaction_loop"
)

var kinds = []Kind{
	{Turn, "a turn that failed, was lost, failed to start or left a warm process unconfirmed ended", []string{"resume", "retry", "abandon", "abandon_stop"}},
	{BrokenSession, "a broken session", []string{"restart", "abandon", "abandon_stop"}},
	{AnswerHeld, "a held answer", []string{"retry", "abandon", "abandon_stop"}},
	{Paused, "a loop-budget pause", []string{"continue", "abandon", "abandon_stop"}},
	{OverlapWait, "a wait for an old process to end", []string{"override", "abandon", "abandon_stop"}},
	{CompactionLoop, "a compaction loop pause", []string{"continue", "abandon", "abandon_stop"}},
}

// ToolChoices is the enum of the resolve_recovery tool.
var ToolChoices = []string{"resume", "retry", "abandon", "abandon_stop", "restart", "continue", "override"}

// Choices returns what a kind takes, or nil for an unknown kind.
func Choices(kind string) []string {
	for _, k := range kinds {
		if k.Name == kind {
			return append([]string(nil), k.Choices...)
		}
	}
	return nil
}

// Allows says whether the kind takes the choice.
func Allows(kind, choice string) bool {
	for _, c := range Choices(kind) {
		if c == choice {
			return true
		}
	}
	return false
}

// Offered is what a kind takes that the item still offers: options are the item's own (empty when it kept none, which offers everything the
// kind takes). Abandon and stop is offered whenever Abandon is.
func Offered(kind string, options []string) []string {
	var out []string
	for _, c := range Choices(kind) {
		if len(options) == 0 || has(options, c) || c == "abandon_stop" && has(options, "abandon") {
			out = append(out, c)
		}
	}
	return out
}

func has(options []string, choice string) bool {
	for _, o := range options {
		if strings.EqualFold(o, choice) {
			return true
		}
	}
	return false
}

// Describe is the sentence of the resolve_recovery description that lists the choices of each kind, limited to the ones the tool offers.
func Describe() string {
	var parts []string
	for _, k := range kinds {
		var names []string
		for _, c := range k.Choices {
			if has(ToolChoices, c) {
				names = append(names, c)
			}
		}
		parts = append(parts, k.Label+" takes "+strings.Join(names, ", "))
	}
	return "Choices by kind of recovery: " + strings.Join(parts, "; ") + "."
}
