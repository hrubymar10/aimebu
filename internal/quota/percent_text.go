package quota

import (
	"math"
	"strconv"
)

// PercentNumber is the server's usage or quota percent as a number: the same rule as the web formatter (web/js/percent-text.js). A whole
// value has no decimal; any other value has one, rounded to the tenth first (42.04 is 42, 42.7 is 42.7). A value under 100 never reads
// as 100: it tops out at 99.9, because 100 reads as the limit reached. 100 and above keep their value. The value must be finite.
func PercentNumber(value float64) string {
	tenth := math.Round(value*10) / 10
	if value < 100 && tenth > 99.9 {
		tenth = 99.9
	}
	if tenth == 0 {
		tenth = 0 // -0 reads as 0
	}
	return strconv.FormatFloat(tenth, 'f', -1, 64)
}

// PercentText is PercentNumber with the percent sign, for a sentence.
func PercentText(value float64) string {
	return PercentNumber(value) + "%"
}
