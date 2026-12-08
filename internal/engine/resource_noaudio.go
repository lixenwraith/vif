//go:build vif_headless || vif_noaudio

package engine

import "github.com/lixenwraith/vif/internal/parameter"

type audioResources struct{}

func (*Resource) SfxVolume() float64     { return 0 }
func (*Resource) SetSfxVolume(float64)   {}
func (*Resource) MusicVolume() float64   { return 0 }
func (*Resource) SetMusicVolume(float64) {}
func (*Resource) AudioPref() uint8       { return 0 }

// Binaural is off in a build with no audio
func (*Resource) Binaural() parameter.BinauralSetting { return parameter.BinauralSetting{} }
