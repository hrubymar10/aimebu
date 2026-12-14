package adapter

import "testing"

func TestSupportsExplicitCompactionByVariant(t *testing.T) {
	cases := []struct {
		tool, variant string
		want          bool
	}{
		{"pi", "native", true},
		{"pi", "docker", true},
		{"claude", "native", true},
		{"claude", "docker", true},
		{"codex", "native", true},
		{"codex", "docker", true},
		{"opencode", "native", true},
		{"opencode", "docker", false},
		{"unknown", "native", false},
	}
	for _, c := range cases {
		if got := SupportsExplicitCompaction(c.tool, c.variant); got != c.want {
			t.Errorf("SupportsExplicitCompaction(%q, %q) = %t, want %t", c.tool, c.variant, got, c.want)
		}
	}
}
