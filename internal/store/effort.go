package store

import (
	"context"
	"fmt"
)

// ValidateEffort checks the bounded vocabulary shared by the supported harnesses.
// A nil value leaves the choice to the harness.
func ValidateEffort(value *string) error {
	if value == nil {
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
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE turn SET effort_effective=?,effort_source=?,effort_provider_value=? WHERE id=? AND exec='pending'`, effective, source, providerValue, turnID)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil {
			return err
		} else if count != 1 {
			return ErrInvalidTransition
		}
		return nil
	})
}
