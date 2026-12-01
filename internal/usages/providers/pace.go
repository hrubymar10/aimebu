package providers

import "time"

const (
	PaceStateReserve     = "reserve"
	PaceStateDeficit     = "deficit"
	PaceStateOnTrack     = "on_track"
	paceOnTrackThreshold = 2.0
	paceMinElapsedPct    = 3.0
)

// computeWindowPace returns the linear-spend pace for w at now,
// or nil when no pace can be computed (no duration, no reset, window not started).
func computeWindowPace(w Window, now time.Time) *Pace {
	if w.WindowDurationSeconds <= 0 || w.ResetAt == nil {
		return nil
	}
	if w.PercentUsed >= 100 {
		return nil
	}
	duration := float64(w.WindowDurationSeconds)
	secondsToReset := w.ResetAt.Sub(now).Seconds()
	if secondsToReset <= 0 || secondsToReset > duration {
		return nil
	}
	elapsed := duration - secondsToReset
	expectedPct := elapsed / duration * 100
	if expectedPct < paceMinElapsedPct && w.PercentUsed == 0 {
		return nil
	}
	delta := w.PercentUsed - expectedPct
	state := PaceStateOnTrack
	if delta > paceOnTrackThreshold {
		state = PaceStateDeficit
	} else if delta < -paceOnTrackThreshold {
		state = PaceStateReserve
	}
	p := &Pace{
		ExpectedPercent: expectedPct,
		DeltaPercent:    delta,
		State:           state,
	}
	if elapsed > 0 && w.PercentUsed > 0 {
		burnRate := w.PercentUsed / elapsed
		remaining := 100 - w.PercentUsed
		secondsTillFull := remaining / burnRate
		if secondsTillFull >= secondsToReset {
			p.LastsToReset = true
		} else {
			p.EtaSeconds = &secondsTillFull
		}
	} else {
		p.LastsToReset = true
	}
	return p
}

// monthlyWindowDuration approximates the length of the monthly window that ends
// at reset: one month back from the reset instant, with the day clamped to the
// previous month's length. AddDate(0, -1, 0) alone normalizes an overflow day
// into the following month (a reset on March 31 steps back to March 3 in a
// non-leap year), which would report a 28-day window for a 31-day month.
func monthlyWindowDuration(reset time.Time) int64 {
	reset = reset.UTC()
	year, month, _ := reset.Date()
	prevYear, prevMonth := year, int(month)-1
	if prevMonth < 1 {
		prevMonth = 12
		prevYear--
	}
	day := reset.Day()
	if lastDay := time.Date(prevYear, time.Month(prevMonth)+1, 0, 0, 0, 0, 0, time.UTC).Day(); day > lastDay {
		day = lastDay
	}
	prev := time.Date(prevYear, time.Month(prevMonth), day, reset.Hour(), reset.Minute(), reset.Second(), reset.Nanosecond(), time.UTC)
	return int64(reset.Sub(prev).Seconds())
}
