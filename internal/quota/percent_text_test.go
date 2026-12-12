package quota

import "testing"

// The server's percent text follows the web formatter (web/js/percent-text.js): one decimal only when not whole, rounded to the tenth
// first, and a value under 100 never reads as 100.
func TestPercentTextRule(t *testing.T) {
	cases := []struct {
		value float64
		text  string
		bare  string
	}{
		{0, "0%", "0"},
		{-0.04, "0%", "0"},
		{0.04, "0%", "0"},
		{19, "19%", "19"},
		{19.04, "19%", "19"},
		{42.7, "42.7%", "42.7"},
		{99.9, "99.9%", "99.9"},
		{99.96, "99.9%", "99.9"},
		{99.99, "99.9%", "99.9"},
		{100, "100%", "100"},
		{100.4, "100.4%", "100.4"},
	}
	for _, c := range cases {
		if got := PercentText(c.value); got != c.text {
			t.Errorf("PercentText(%v) = %q, want %q", c.value, got, c.text)
		}
		if got := PercentNumber(c.value); got != c.bare {
			t.Errorf("PercentNumber(%v) = %q, want %q", c.value, got, c.bare)
		}
	}
}
