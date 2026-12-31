package parameter

import (
	"strconv"
	"strings"
)

// Audio channel mask: a set bit means the channel is audible. The engine's
// per-channel mute flags stay authoritative; this is the composed view.
const (
	AudioChanSfx   uint8 = 1 << 0
	AudioChanMusic uint8 = 1 << 1
	AudioChanAll         = AudioChanSfx | AudioChanMusic
	AudioChanNone  uint8 = 0
)

// AudioBufferMsMin, Max and Step bound [audio] buffer_ms, the mixer period in
// milliseconds, 0 being the mixer's own: audio.AudioBufferMin to Max in Step, which
// a build without audio does not link, so these hold them and a test keeps them equal
const (
	AudioBufferMsMin  = 10
	AudioBufferMsMax  = 200
	AudioBufferMsStep = 10
)

// BinauralMode is how the binaural bed under the music takes its beat: no bed, a
// preset's beat, or the music's tempo's
type BinauralMode uint8

const (
	BinauralOff BinauralMode = iota
	BinauralFixed
	BinauralDynamic
)

// BinauralModeNames spells the modes as [play] binaural and :binaural do
var BinauralModeNames = [...]string{BinauralOff: "off", BinauralFixed: "fixed", BinauralDynamic: "dynamic"}

// BinauralPreset is a row of BinauralPresets
type BinauralPreset uint8

// BinauralPresets are the beats a fixed bed plays, in Hz, a row a preset, which
// [play] binaural_preset and :binaural name
var BinauralPresets = [...]struct {
	Name string
	Beat float64
}{
	{"relax", 10},
	{"focus", 15},
	{"hyper", 25},
}

// BinauralSetting is a player's binaural bed, this machine's own: its mode, the
// preset a fixed bed plays, its volume in percent, the MIDI note its tone sits on
// under the conductor's own key, and the beats in Hz a dynamic bed spans
type BinauralSetting struct {
	Mode             BinauralMode
	Preset           BinauralPreset
	Volume, Pitch    uint8
	Slowest, Fastest uint8
}

// BinauralPitchLowest and Highest bound the note the bed sits on, B1 and B5, and
// BinauralBeatMost its beat in Hz: what audio.MinBinauralCarrier,
// MaxBinauralCarrier and MaxBinauralBeat allow, which a build without audio does
// not link, so these hold them and a test keeps them equal
const (
	BinauralPitchLowest  = 35
	BinauralPitchHighest = 83
	BinauralBeatMost     = 40
)

// BinauralLevelMost is the bed's level in each ear, of full scale, at a binaural
// volume of 100%, whatever its mode and preset: about the music's own loudness, so
// the default 50% stands clear of the music in its band and under it overall
const BinauralLevelMost = 0.2

// VolumeStep is the percent one step of a volume row moves
const VolumeStep = 5

// BinauralLevel is the bed's level in each ear at a binaural volume, in percent
func BinauralLevel(volume int) float64 {
	return BinauralLevelMost * float64(volume) / 100
}

// BinauralPresetNames lists the presets' names in the table's order
func BinauralPresetNames() []string {
	names := make([]string, len(BinauralPresets))
	for i, p := range BinauralPresets {
		names[i] = p.Name
	}
	return names
}

// noteNames spell the pitch classes from C, as NoteName writes them
var noteNames = [12]string{"C", "C#", "D", "D#", "E", "F", "F#", "G", "G#", "A", "A#", "B"}

// NoteName spells a MIDI note with its octave, 60 being C4
func NoteName(note int) string {
	return noteNames[note%12] + strconv.Itoa(note/12-1)
}

// ParseNote reads a note as NoteName spells it, in either case and with a flat
// as b, and reports whether it was one
func ParseNote(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	class := strings.IndexByte("C D EF G A B", s[0]&^0x20) // a letter's capital
	if class < 0 {
		return 0, false
	}
	rest := s[1:]
	switch {
	case strings.HasPrefix(rest, "#"):
		class, rest = class+1, rest[1:]
	case strings.HasPrefix(rest, "b"):
		class, rest = class-1, rest[1:]
	}
	octave, err := strconv.Atoi(rest)
	if err != nil {
		return 0, false
	}
	return 12*(octave+1) + class, true
}

// A placed sound is heard from the cursor: panned by its column against half the
// view's width, quieter with distance down to PlacedFarGain dB at the view's
// corner, and low-passed as it lies below, from PlacedBelowCutoff Hz a row down to
// PlacedDeepCutoff at the view's bottom edge, as stereo has no ahead and behind.
// One placed by its bearing is panned whole to the side it lies straight to, and
// low-passed to PlacedDeepCutoff straight below.
const (
	PlacedFarGain     = -18.0
	PlacedBelowCutoff = 6000.0
	PlacedDeepCutoff  = 700.0
)

// AudioMaskCycle advances the rotation: silence -> sound effects -> music -> all -> silence
func AudioMaskCycle(m uint8) uint8 {
	return (m + 1) & AudioChanAll
}
