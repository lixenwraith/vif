package status

import (
	"strconv"
	"strings"
	"time"
)

// Integer metric encoding is carried by the key suffix; no metadata is stored and
// the log emits raw values. The overlay's cards resolve a key through here; vif-log
// reads a record's projected field names by their last segment instead.
var intUnits = []struct {
	suffix string
	scale  time.Duration
}{
	{".timer", time.Nanosecond},
	{".duration", time.Nanosecond},
	{"_duration", time.Nanosecond}, // fsm.max_duration and the per-region ones
	{".elapsed", time.Nanosecond},
	{".remaining", time.Nanosecond},
	{"_ns", time.Nanosecond},
	{"_us", time.Microsecond},
	{"_ms", time.Millisecond},
}

// IntUnit returns the duration scale a key encodes, 0 for a plain count
func IntUnit(key string) time.Duration {
	for _, u := range intUnits {
		if strings.HasSuffix(key, u.suffix) {
			return u.scale
		}
	}
	return 0
}

// FormatInt renders an int metric for display
func FormatInt(key string, v int64) string {
	if scale := IntUnit(key); scale != 0 {
		return (time.Duration(v) * scale).String()
	}
	return strconv.FormatInt(v, 10)
}

// FormatCount renders a count for a display that has no room for its digits:
// under ten thousand it is itself, above it one thousandfold suffix per step.
func FormatCount(v int64) string {
	if v > -10000 && v < 10000 {
		return strconv.FormatInt(v, 10)
	}
	f, suffix := float64(v), "K"
	for _, s := range countSuffixes {
		f, suffix = f/1000, s
		if f > -1000 && f < 1000 {
			break
		}
	}
	prec := 0
	if f > -100 && f < 100 {
		prec = 1
	}
	return strconv.FormatFloat(f, 'f', prec, 64) + suffix
}

// countSuffixes name a count's thousandfold steps
var countSuffixes = []string{"K", "M", "B", "T", "Q"}

// FormatTicker renders a count read as it climbs, as the game's ticks: whole with
// its thousands grouped under a billion, and from there three figures of its
// magnitude, cut so they never run ahead, beside its last three digits, which move.
func FormatTicker(v int64) string {
	sign, u := "", uint64(v)
	if v < 0 {
		sign, u = "-", -u
	}
	if u < 1_000_000_000 {
		return sign + grouped(u)
	}
	scale, step := uint64(1000), 0
	for u/scale >= 1000 && step < len(countSuffixes)-1 {
		scale, step = scale*1000, step+1
	}
	lead, rest := u/scale, u%scale
	head := strconv.FormatUint(lead, 10)
	switch {
	case lead < 10:
		head += "." + zeroPadded(rest/(scale/100), 2)
	case lead < 100:
		head += "." + strconv.FormatUint(rest/(scale/10), 10)
	}
	return sign + head + countSuffixes[step] + "…" + zeroPadded(u%1000, 3)
}

func grouped(u uint64) string {
	digits := strconv.FormatUint(u, 10)
	var b strings.Builder
	for i := range len(digits) {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(digits[i])
	}
	return b.String()
}

func zeroPadded(u uint64, width int) string {
	digits := strconv.FormatUint(u, 10)
	return strings.Repeat("0", max(width-len(digits), 0)) + digits
}

// FormatLatency renders a round trip in milliseconds in five columns at most: a
// working link in whole milliseconds, a failing one in seconds.
func FormatLatency(ms int64) string {
	switch {
	case ms <= 0:
		return "--"
	case ms < 1000:
		return strconv.FormatInt(ms, 10) + "ms"
	default:
		return strconv.FormatFloat(float64(ms)/1000, 'f', 1, 64) + "s"
	}
}
