//go:build !vif_headless && !vif_noaudio

package engine

import (
	"sync/atomic"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/parameter"
)

type audioResources struct {
	Audio *AudioResource
}

// AudioResource exposes the audio engine contributed by AudioService. BankError is
// what a bank document on disk held that did not load, Pref the player's channel
// mask as the audio system keeps it, before the scenario's gates, and Bed their
// binaural bed, none until it is first set.
type AudioResource struct {
	Engine    *audio.AudioEngine
	BankError error
	Pref      atomic.Int32
	Bed       atomic.Pointer[parameter.BinauralSetting]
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
