package store

import (
	"context"
	"fmt"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// ValidateEffort checks the bounded vocabulary shared by the supported harnesses.
// A nil value leaves the choice to the harness.
func ValidateEffort(value *string) error {
	if value == nil {
		return nil
	}
	// An empty string is the explicit clear — "no preference" — sent by a caller that wants the harness default over a pool default's
	// effort; it is stored as no preference at all.
	if *value == "" {
		return nil
	}
	switch *value {
	case "off", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		return nil
	default:
		return fmt.Errorf("invalid effort level %q", *value)
	}
}

// SetTurnEffortSelection records a launch decision while the turn is pending.
// It never derives a level from the harness output.
func (s *Store) SetTurnEffortSelection(ctx context.Context, turnID string, effective *string, source string, providerValue *string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		return tx.SetTurnEffortSelection(turnID, effective, source, providerValue)
	})
}

// SetTurnEffortSelection records a launch decision while the turn is pending.
// It never derives a level from the harness output.
func (tx *Tx) SetTurnEffortSelection(turnID string, effective *string, source string, providerValue *string) error {
	if err := ValidateEffort(effective); err != nil {
		return err
	}
	if providerValue != nil && len(*providerValue) > 128 {
		return fmt.Errorf("effort provider value is too long")
	}
	if source != "launch_explicit" && source != "harness_default" && source != "unknown" {
		return fmt.Errorf("invalid effort source %q", source)
	}
	if source == "unknown" && (effective != nil || providerValue != nil) {
		return fmt.Errorf("unknown effort cannot have a selected value")
	}
	if source == "launch_explicit" && effective == nil {
		return fmt.Errorf("explicit effort needs a selected value")
	}
	result, err := tx.tx.Exec(`UPDATE turn SET effort_effective=?,effort_source=?,effort_provider_value=? WHERE id=? AND exec='pending'`, effective, source, providerValue, turnID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return ErrInvalidTransition
	}
	return nil
}

// recordTurnEffortSelection records the launch decision the dispatch makes
// from the agent's preference and the harness's static effort levels: a level
// the launch will pass is launch_explicit, anything else stays unknown, and
// the adapter refuses what it cannot pass before the process starts. A turn
// without a preference keeps the harness's own behaviour, which the dispatch
// cannot know (a Codex warm session's model/list default among them), so it
// stays unknown rather than being guessed.
func (tx *Tx) recordTurnEffortSelection(turnID, tool string, preference *string) error {
	if preference == nil || !adapter.EffortSupported(tool, *preference) {
		return nil
	}
	return tx.SetTurnEffortSelection(turnID, preference, "launch_explicit", preference)
}
