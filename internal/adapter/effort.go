package adapter

import (
	"fmt"
	"strings"
)

// effortLevels lists the reasoning effort levels each harness's launch can
// pass, in the order the spawn catalog offers them. The list is static per
// tool: every model of the tool advertises the same levels until a
// model-specific control can be discovered. A tool whose launch has no effort
// control is absent, and EffortLevels returns nil for it.
//
// The spawn catalog (the server's tools[].models[].effort_levels), the
// dispatch-time snapshot decision (the store records launch_explicit only for
// a level on this list) and every adapter's launch-time recheck read this one
// table, so the three cannot drift apart.
var effortLevels = map[string][]string{
	"claude": {"low", "medium", "high"},
	"codex":  {"low", "medium", "high", "xhigh"},
	"pi":     {"off", "minimal", "low", "medium", "high", "xhigh", "max"},
}

// EffortLevels returns the effort levels the tool's launch can pass. A tool
// with no effort control returns nil.
func EffortLevels(tool string) []string {
	return effortLevels[tool]
}

// EffortSupported says the tool's launch can pass this level.
func EffortSupported(tool, level string) bool {
	for _, item := range effortLevels[tool] {
		if item == level {
			return true
		}
	}
	return false
}

// EffortRefusal is the launch error for an effort preference the tool's
// harness cannot pass. Adapters return it before the harness process starts,
// so an unsupported preference is never silently clamped or relabeled.
func EffortRefusal(tool, level string) error {
	if levels := effortLevels[tool]; len(levels) > 0 {
		return fmt.Errorf("%s does not support reasoning effort %q (supported: %s); clear the agent's effort preference or choose one of the supported levels", tool, level, strings.Join(levels, ", "))
	}
	return fmt.Errorf("%s has no reasoning effort control; clear the agent's effort preference to launch it", tool)
}
