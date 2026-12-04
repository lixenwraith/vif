//go:build !vif_headless && !vif_noaudio

package parameter

import (
	"testing"
	"time"

	"github.com/lixenwraith/audio"
)

// TestAudioBufferBoundsAreTheMixers: [audio] buffer_ms takes the periods the mixer
// runs at, which a build without audio cannot ask it, so the bounds kept here are
// the mixer's own.
func TestAudioBufferBoundsAreTheMixers(t *testing.T) {
	for _, c := range []struct {
		name  string
		ms    int
		mixer time.Duration
	}{
		{"min", AudioBufferMsMin, audio.AudioBufferMin},
		{"max", AudioBufferMsMax, audio.AudioBufferMax},
		{"step", AudioBufferMsStep, audio.AudioBufferStep},
	} {
		if time.Duration(c.ms)*time.Millisecond != c.mixer {
			t.Errorf("AudioBufferMs %s is %d ms, the mixer's %v", c.name, c.ms, c.mixer)
		}
	}
}

// TestTheBedsBoundsAreTheEngines: [play] binaural_pitch takes the notes within the
// carriers the engine's bed plays and the dynamic beat its beats, which a build
// without audio cannot ask it, so the bounds kept here hold every such note and
// beat and no other.
func TestTheBedsBoundsAreTheEngines(t *testing.T) {
	low, high := BinauralPitchLowest, BinauralPitchHighest
	if audio.NoteFreq(low) < audio.MinBinauralCarrier || audio.NoteFreq(low-1) >= audio.MinBinauralCarrier ||
		audio.NoteFreq(high) > audio.MaxBinauralCarrier || audio.NoteFreq(high+1) <= audio.MaxBinauralCarrier {
		t.Errorf("the bed takes %s to %s, %g to %g Hz, against the engine's %g to %g", NoteName(low), NoteName(high),
			audio.NoteFreq(low), audio.NoteFreq(high), audio.MinBinauralCarrier, audio.MaxBinauralCarrier)
	}
	if BinauralBeatMost != audio.MaxBinauralBeat {
		t.Errorf("the bed beats up to %d Hz, the engine's up to %g", BinauralBeatMost, audio.MaxBinauralBeat)
	}
}

// TestANoteReadsAsItIsSpelled: every MIDI note reads back as NoteName spells it, a
// flat and either case read as the note they name, and no other word is a note.
func TestANoteReadsAsItIsSpelled(t *testing.T) {
	for note := range 128 {
		if got, ok := ParseNote(NoteName(note)); !ok || got != note {
			t.Errorf("%s reads as %d (%v), want %d", NoteName(note), got, ok, note)
		}
	}
	for word, want := range map[string]int{"E3": 52, "e3": 52, "Db4": 61, "bb3": 58, "B#3": 60, "Cb4": 59, "C-1": 0} {
		if got, ok := ParseNote(word); !ok || got != want {
			t.Errorf("%s reads as %d (%v), want %d", word, got, ok, want)
		}
	}
	for _, word := range []string{"", "E", "Eb", "E#", "H3", "3", "E 3", "relax", "dynamic", "50%"} {
		if got, ok := ParseNote(word); ok {
			t.Errorf("%q reads as the note %d", word, got)
		}
	}
}
