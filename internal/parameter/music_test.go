//go:build !vif_headless && !vif_noaudio

package parameter

import (
	"math"
	"testing"
	"time"

	"github.com/lixenwraith/audio"
)

// TestTierTrackerHoldsAndSteps is the hysteresis rule: a burst waits out the rise
// hold and then reaches its tier in one move, a dip inside the margin moves nothing,
// and a lull steps down one tier per fall hold.
func TestTierTrackerHoldsAndSteps(t *testing.T) {
	var tr TierTracker
	tick := 50 * time.Millisecond
	run := func(apm uint64, d time.Duration) (moves int) {
		for ; d > 0; d -= tick {
			if tr.Observe(apm, tick) {
				moves++
			}
		}
		return moves
	}
	if n := run(TierPeakAPM, TierRiseHold-tick); n != 0 || tr.Tier != audio.IntensityCalm {
		t.Fatalf("rose to %v within the rise hold", tr.Tier)
	}
	if n := run(TierPeakAPM, 2*tick); n != 1 || tr.Tier != audio.IntensityPeak {
		t.Fatalf("after the rise hold: %d moves to %v, want one to peak", n, tr.Tier)
	}
	if n := run(TierPeakAPM-TierFallMargin, 2*TierFallHold); n != 0 {
		t.Fatalf("a dip inside the margin moved the tier %d times", n)
	}
	if n := run(0, TierFallHold-tick); n != 0 {
		t.Fatalf("fell within the fall hold")
	}
	if n := run(0, 2*tick); n != 1 || tr.Tier != audio.IntensityIntense {
		t.Fatalf("after the fall hold: %d moves to %v, want one step to intense", n, tr.Tier)
	}
}

// TestADynamicBeatIsLockedToTheTempo is the dynamic mapping: eight beats of the bed
// to one of the music, so it rises with the conductor's tempo from 13.3 Hz at rest
// to 26.7 at the tempo's ceiling, inside what the engine's bed plays.
func TestADynamicBeatIsLockedToTheTempo(t *testing.T) {
	rest, top := BinauralBeat(RestBPM), BinauralBeat(audio.MaxBPM)
	if math.Abs(rest-13.333) > 0.001 || math.Abs(top-26.667) > 0.001 || top > audio.MaxBinauralBeat {
		t.Fatalf("a dynamic bed beats at %.3f Hz at rest and %.3f at the ceiling, want 13.333 and 26.667 within the engine's %g", rest, top, audio.MaxBinauralBeat)
	}
	for bpm := float64(RestBPM); bpm < audio.MaxBPM; bpm++ {
		if got := BinauralBeat(bpm+1) / BinauralBeat(bpm); math.Abs(got-(bpm+1)/bpm) > 1e-12 {
			t.Fatalf("from %g to %g BPM the beat grows by %g, the tempo by %g", bpm, bpm+1, got, (bpm+1)/bpm)
		}
	}
}

// TestABedIsWhatTheEnginePlays: every preset's beat and the level at full volume
// lie within what the engine's bed takes, so none is clamped, and the carrier is
// the player's note moved with the music's key by the nearest interval to it:
// E3's 164.814 Hz for E3 under the conductor's own E, A3's 220 under A.
func TestABedIsWhatTheEnginePlays(t *testing.T) {
	for _, p := range BinauralPresets {
		if p.Beat <= 0 || p.Beat > audio.MaxBinauralBeat {
			t.Errorf("preset %s beats at %g Hz, outside the engine's %g", p.Name, p.Beat, audio.MaxBinauralBeat)
		}
	}
	for pitch := BinauralPitchLowest; pitch <= BinauralPitchHighest; pitch++ {
		for root := range 128 {
			moved := 12 * math.Log2(BinauralCarrier(pitch, root)/audio.NoteFreq(pitch))
			if k := math.Round(moved); math.Abs(moved-k) > 1e-9 || k < -6 || k > 5 || (int(k)-(root-DefaultRootNote))%12 != 0 {
				t.Fatalf("under root %d the note %s is carried %g semitones from it, want the key's nearest move", root, NoteName(pitch), moved)
			}
		}
	}
	e3 := DefaultRootNote + 12
	if hz, a, most := BinauralCarrier(e3, DefaultRootNote), BinauralCarrier(e3, DefaultRootNote+5), BinauralLevel(100); math.Abs(hz-164.814) > 0.001 ||
		math.Abs(a-220) > 1e-9 || most <= 0 || most > 1 {
		t.Errorf("E3 is carried at %g Hz under E and %g under A, at a level of %g at full volume: want 164.814, 220 and a level within full scale", hz, a, most)
	}
}
