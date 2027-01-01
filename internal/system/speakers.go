//go:build !vif_headless && !vif_noaudio

package system

import (
	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
)

// HandOverAudio moves the speakers from a presented world to a copy rebuilt to
// replace it, which replayed without them. The engine plays on rather than
// rewinding, so the viewer's preference and the conductor's state go with it; the
// gates the copy replayed then decide what sounds.
func HandOverAudio(to, from *engine.World) {
	ta, fa := engine.SystemOf[*AudioSystem](to), engine.SystemOf[*AudioSystem](from)
	if ta == nil || fa == nil {
		return
	}
	m, ok := ta.takeOver(fa)
	if !ok {
		return
	}
	if tm, fm := engine.SystemOf[*MusicSystem](to), engine.SystemOf[*MusicSystem](from); tm != nil && fm != nil {
		tm.takeOver(fm, m&parameter.AudioChanMusic != 0)
	}
}

// publishAudioMask writes what the device sounds to the status registry. Audio and
// music both publish after device changes, including while gameplay is paused.
func publishAudioMask(world *engine.World, player *audio.AudioEngine) {
	m := parameter.AudioChanNone
	if player != nil && player.IsEnabled() {
		if !player.IsSfxMuted() {
			m |= parameter.AudioChanSfx
		}
		if !player.IsMusicMuted() && player.IsMusicPlaying() {
			m |= parameter.AudioChanMusic
		}
	}
	reg := world.Resources.Status
	mask := int64(m)
	if player == nil {
		mask = -1
	}
	reg.Ints.Get("audio.mask").Store(mask)
	reg.Bools.Get("audio.sfx_muted").Store(m&parameter.AudioChanSfx == 0)
	reg.Bools.Get("audio.music_muted").Store(m&parameter.AudioChanMusic == 0)
}
