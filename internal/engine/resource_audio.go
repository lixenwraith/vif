//go:build !vif_headless && !vif_noaudio

package engine

import (
	"math"
	"sync/atomic"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/parameter"
)

type audioResources struct {
	Audio *AudioResource
}

// AudioResource exposes the audio engine contributed by AudioService. BankError is
// what a bank document on disk held that did not load, Pref the player's channel
// mask as the audio system keeps it, before the scenario's gates, Bed their
// binaural bed, none until it is first set, and Music their music volume, the
// bits of a float from 0 to 1, which the engine takes but does not report.
type AudioResource struct {
	Engine    *audio.AudioEngine
	BankError error
	Pref      atomic.Int32
	Bed       atomic.Pointer[parameter.BinauralSetting]
	Music     atomic.Uint64
}

// Binaural is the player's binaural bed: this machine's own setting, which no
// world's capture holds
func (r *Resource) Binaural() parameter.BinauralSetting {
	if r.Audio != nil {
		if b := r.Audio.Bed.Load(); b != nil {
			return *b
		}
	}
	return parameter.BinauralSetting{}
}

func (r *Resource) SfxVolume() float64 {
	if r.Audio == nil || r.Audio.Engine == nil {
		return 0
	}
	return r.Audio.Engine.SfxVolume()
}

func (r *Resource) SetSfxVolume(volume float64) {
	if r.Audio != nil && r.Audio.Engine != nil {
		r.Audio.Engine.SetSfxVolume(volume)
	}
}

func (r *Resource) MusicVolume() float64 {
	if r.Audio == nil {
		return 0
	}
	return math.Float64frombits(r.Audio.Music.Load())
}

func (r *Resource) SetMusicVolume(volume float64) {
	if r.Audio != nil && r.Audio.Engine != nil {
		volume = min(max(volume, 0), 1)
		r.Audio.Music.Store(math.Float64bits(volume))
		r.Audio.Engine.SetMusicVolume(volume)
	}
}

// AudioPref is the player's channel mask, what the menu's switches show and set:
// the audible mask lags it while the mixer starts the music, and a pause holds
// that lag until play resumes
func (r *Resource) AudioPref() uint8 {
	if r.Audio == nil {
		return 0
	}
	return uint8(r.Audio.Pref.Load())
}
