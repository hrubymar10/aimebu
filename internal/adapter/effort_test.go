package adapter

import (
	"strings"
	"testing"
)

func TestEffortLevelsMatchTheCatalog(t *testing.T) {
	if got := EffortLevels("claude"); strings.Join(got, ",") != "low,medium,high" {
		t.Fatalf("claude levels = %v", got)
	}
	if got := EffortLevels("codex"); strings.Join(got, ",") != "low,medium,high,xhigh" {
		t.Fatalf("codex levels = %v", got)
	}
	if got := EffortLevels("pi"); strings.Join(got, ",") != "off,minimal,low,medium,high,xhigh,max" {
		t.Fatalf("pi levels = %v", got)
	}
	for _, tool := range []string{"opencode", "vibe", "fake", "unknown"} {
		if got := EffortLevels(tool); got != nil {
			t.Fatalf("%s levels = %v, want none", tool, got)
		}
	}
}

func TestEffortSupportedAndRefusal(t *testing.T) {
	if !EffortSupported("claude", "high") || EffortSupported("claude", "max") {
		t.Fatal("claude level support is wrong")
	}
	if EffortSupported("vibe", "low") {
		t.Fatal("vibe has no effort control")
	}
	if err := EffortRefusal("claude", "max"); err == nil || !strings.Contains(err.Error(), `claude does not support reasoning effort "max" (supported: low, medium, high)`) {
		t.Fatalf("refusal = %v", err)
	}
	if err := EffortRefusal("opencode", "low"); err == nil || !strings.Contains(err.Error(), "no reasoning effort control") {
		t.Fatalf("refusal = %v", err)
	}
}
