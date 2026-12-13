package store

import (
	"context"
	"fmt"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
)

// EffortEnabled reports the one switch that keeps reasoning effort in v2.0
// (AIMEBU_EFFORT, config key server.effort_enabled). It defaults to off; the
// stored preferences and pool entries stay in the database either way.
func EffortEnabled() bool { return appconfig.Bool("AIMEBU_EFFORT") }

// effectiveEffort is what a dispatch hands the launch and records: no
// preference at all while the switch is off, so every turn uses the harness
// default and the turn snapshot stays unknown rather than naming a level no
// launch passed.
func effectiveEffort(preference *string) *string {
	if !EffortEnabled() {
		return nil
	}
	return preference
}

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

// SetAgentEffortPreference writes the agent's reasoning-effort preference
// directly, without a switch or a turn: a level sets it, an empty string
// clears it back to the harness default, nil is refused. The caller has
// authorized the actor and checked the level against the agent's current
// harness (the server's routes); the vocabulary is checked here too, so no
// caller skips it. The answer is the fresh card.
func (s *Store) SetAgentEffortPreference(ctx context.Context, id string, effort *string) (AgentCard, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return AgentCard{}, err
	}
	var card AgentCard
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.SetAgentEffortPreference(id, effort)
		return err
	})
	if err != nil {
		return AgentCard{}, err
	}
	return card, nil
}

func (tx *Tx) SetAgentEffortPreference(id string, effort *string) (AgentCard, error) {
	if effort == nil {
		return AgentCard{}, fmt.Errorf("effort required (a level, or an empty string to clear)")
	}
	value := *effort
	if value != "" {
		if err := ValidateEffort(&value); err != nil {
			return AgentCard{}, err
		}
	}
	result, err := tx.tx.Exec(`UPDATE agent SET effort_preference=? WHERE id=?`, nullableString(value), id)
	if err != nil {
		return AgentCard{}, err
	}
	if count, err := result.RowsAffected(); err != nil {
		return AgentCard{}, err
	} else if count != 1 {
		return AgentCard{}, ErrForbidden
	}
	return tx.agentCardByID(id)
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
