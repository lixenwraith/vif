//go:build !vif_headless && !vif_noaudio

package parameter

import (
	"fmt"
	"strings"

	"github.com/lixenwraith/audio"
)

// sfxSpec is one sound effect: the sound it plays, its level and its render shape.
type sfxSpec struct {
	name  string
	level float64
	shape audio.SoundShape
}

var sfxTable = []sfxSpec{
	{SoundError, 0.7, audio.SoundShape{}},
	{SoundBell, 0.9, audio.SoundShape{Length: 0.85}},
	{SoundWhoosh, 0.4, audio.SoundShape{Length: 0.8}},
	{SoundCoin, 0.5, audio.SoundShape{}},
	{SoundShield, 0.7, audio.SoundShape{}},
	{SoundZap, 0.45, audio.SoundShape{}},
	{SoundCrackle, 0.55, audio.SoundShape{}},
	{SoundMetalHit, 0.6, audio.SoundShape{}},
	{SoundExplosion, 0.6, audio.SoundShape{}},
	{SoundBullet, 0.25, audio.SoundShape{}},
	{SoundRing, 0.6, audio.SoundShape{}},
	{SoundHum, 1, audio.SoundShape{}},
	{SoundResonance, 1, audio.SoundShape{}},
}

var (
	SfxLevels = make(map[string]float64, len(sfxTable))
	SfxShapes = make(map[string]audio.SoundShape, len(sfxTable))
)

func init() {
	for i := range sfxTable {
		e := &sfxTable[i]
		SfxLevels[e.name] = e.level
		if e.shape != (audio.SoundShape{}) {
			SfxShapes[e.name] = e.shape
		}
	}
}

// CheckSfx reports each name of the table no registered sound has. The registry is
// complete once an audio engine has started.
func CheckSfx() error {
	var missing []string
	for i := range sfxTable {
		if audio.SoundIDByName(sfxTable[i].name) == audio.SoundNone {
			missing = append(missing, sfxTable[i].name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("sfx naming no sound: %s", strings.Join(missing, ", "))
	}
	return nil
}
