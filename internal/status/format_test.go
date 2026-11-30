package status

import "testing"

// TestFormatCountKeepsDisplayWidthBounded is the whole point of the suffixes: a
// metric a status bar shares a row with cannot spend a column per digit.
func TestFormatCountKeepsDisplayWidthBounded(t *testing.T) {
	tests := []struct {
		v    int64
		want string
	}{
		{0, "0"},
		{-1234, "-1234"},
		{9999, "9999"},
		{10_000, "10.0K"},
		{123_456, "123K"},
		{-1_500_000, "-1.5M"},
		{7_300_000_000, "7.3B"},
		{4_000_000_000_000, "4.0T"},
		{-9_223_372_036_854_775_808, "-9223Q"},
	}
	for _, tt := range tests {
		if got := FormatCount(tt.v); got != tt.want {
			t.Errorf("FormatCount(%d) = %q, want %q", tt.v, got, tt.want)
		}
	}
}

// TestFormatTickerKeepsItsLastDigitsMoving: a count read as it climbs shows the
// digits that move, grouped while it fits a dozen columns and beside its magnitude
// past them, that magnitude cut so it never reads ahead of the count.
func TestFormatTickerKeepsItsLastDigitsMoving(t *testing.T) {
	tests := []struct {
		v    int64
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1_000, "1,000"},
		{36_288_123, "36,288,123"},
		{999_999_999, "999,999,999"},
		{1_000_000_000, "1.00B…000"},
		{1_999_999_999, "1.99B…999"},
		{12_345_678_901, "12.3B…901"},
		{123_456_789_012, "123B…012"},
		{4_000_000_000_007, "4.00T…007"},
		{-1_234, "-1,234"},
		{-9_223_372_036_854_775_808, "-9223Q…808"},
	}
	for _, tt := range tests {
		if got := FormatTicker(tt.v); got != tt.want {
			t.Errorf("FormatTicker(%d) = %q, want %q", tt.v, got, tt.want)
		}
	}
}

// TestFormatLatencyChangesUnitRatherThanWidth pins the reading a player takes
// from the session badge: a link is milliseconds until it is seconds.
func TestFormatLatencyChangesUnitRatherThanWidth(t *testing.T) {
	tests := []struct {
		ms   int64
		want string
	}{
		{0, "--"},
		{1, "1ms"},
		{42, "42ms"},
		{999, "999ms"},
		{1500, "1.5s"},
	}
	for _, tt := range tests {
		if got := FormatLatency(tt.ms); got != tt.want {
			t.Errorf("FormatLatency(%d) = %q, want %q", tt.ms, got, tt.want)
		}
	}
}

// TestIntUnitReadsTheTrailingDurationSegment: the overlay must scale a key whose
// last segment is a duration whether a '.' or a '_' introduces it.
func TestIntUnitReadsTheTrailingDurationSegment(t *testing.T) {
	for _, key := range []string{"fsm.max_duration", "fsm.main.max_duration", "tick.duration"} {
		if IntUnit(key) == 0 {
			t.Errorf("IntUnit(%q) = 0, want nanoseconds", key)
		}
	}
	if IntUnit("fsm.populations") != 0 {
		t.Errorf("IntUnit(fsm.populations) scaled a plain count")
	}
}
