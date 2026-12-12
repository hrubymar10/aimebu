package protocol

import (
	"strings"
	"time"
)

// TurnIdleEnv names the supervisor setting recorded in idle deadline evidence.
const TurnIdleEnv = "AIMEBU_TURN_IDLE"

const (
	turnLimitMaxPrefix  = "turn exceeded the "
	turnLimitMaxSuffix  = " turn limit"
	turnLimitIdlePrefix = "turn produced no output for "
	turnLimitIdleSuffix = " (" + TurnIdleEnv + ")"
)

// MaxTurnLimitReason is the exit evidence for a wall-clock turn cap.
func MaxTurnLimitReason(d time.Duration) string {
	return turnLimitMaxPrefix + d.String() + turnLimitMaxSuffix
}

// IdleTurnLimitReason is the exit evidence for an idle deadline.
func IdleTurnLimitReason(d time.Duration) string {
	return turnLimitIdlePrefix + d.String() + turnLimitIdleSuffix
}

// ParseTurnLimitReason recognizes deadline evidence shared by the supervisor
// and server. Older or unknown evidence keeps the server's generic fallback.
func ParseTurnLimitReason(reason string) (kind string, duration time.Duration, ok bool) {
	for _, candidate := range []struct {
		kind           string
		prefix, suffix string
	}{
		{"max", turnLimitMaxPrefix, turnLimitMaxSuffix},
		{"idle", turnLimitIdlePrefix, turnLimitIdleSuffix},
	} {
		if !strings.HasPrefix(reason, candidate.prefix) || !strings.HasSuffix(reason, candidate.suffix) {
			continue
		}
		raw := strings.TrimSuffix(strings.TrimPrefix(reason, candidate.prefix), candidate.suffix)
		value, err := time.ParseDuration(raw)
		if err == nil && value > 0 {
			return candidate.kind, value, true
		}
	}
	return "", 0, false
}
