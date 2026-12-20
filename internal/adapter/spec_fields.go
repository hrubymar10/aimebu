package adapter

import (
	"errors"
	"strings"
)

// ErrInvalidTurnSpec marks a turn spec refused by RequireSpecFields as invalid input; the reporting path classifies
// it by this kind, keeping the exact field list in the error text.
var ErrInvalidTurnSpec = errors.New("invalid turn spec")

// RequireSpecFields refuses a turn spec with an empty field every adapter needs, and names each empty one in the order of the check
// (turn ID, agent ID, checkout path, model, then the server session ID when needSession is set), so a start failure says which field the
// server sent empty instead of listing all of them.
func RequireSpecFields(spec TurnSpec, needSession bool) error {
	var empty []string
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"turn ID", spec.TurnID != ""},
		{"agent ID", spec.Agent.ID != ""},
		{"checkout path", spec.CheckoutPath != ""},
		{"model", spec.Agent.Model != ""},
		{"server session ID", !needSession || spec.NativeSessionHandle != ""},
	} {
		if !field.set {
			empty = append(empty, "empty "+field.name)
		}
	}
	if len(empty) == 0 {
		return nil
	}
	return ClassifyError(errors.New(strings.Join(empty, ", ")), ErrInvalidTurnSpec)
}
