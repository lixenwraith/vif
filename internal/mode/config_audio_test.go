//go:build !vif_headless && !vif_noaudio

package mode

import (
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// TestAnAudioSwitchSetsThePreferenceWhole: a switch reads the player's channel
// preference, not the music the mixer has yet to start, and asks for it whole with
// its channel turned over; once the audio system took that, the same word asked
// again, as a second tap before the snapshot shows the first, asks nothing.
func TestAnAudioSwitchSetsThePreferenceWhole(t *testing.T) {
	ctx, r, _ := nativeMenu(t)
	res := ctx.World.Resources
	res.Audio = &engine.AudioResource{}
	res.Audio.Pref.Store(int32(parameter.AudioChanAll))
	res.Status.Ints.Get("audio.mask").Store(int64(parameter.AudioChanSfx))
	if got := snapshot(t, r).node("settings/#Audio/music").Value; got != "on" {
		t.Fatalf("music preferred on and not yet sounding reads %q", got)
	}
	asked := func() (masks []uint8) {
		for _, ev := range res.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.AudioMuteTogglePayload); ok && ev.Type == event.EventAudioMuteToggle && p.Mode == event.MuteSet {
				masks = append(masks, p.Mask)
			}
		}
		return masks
	}
	asked()
	r.MenuOp(MenuOp{"set", "settings/#Audio/music", "off"})
	if got := asked(); !slices.Equal(got, []uint8{parameter.AudioChanSfx}) {
		t.Fatalf("turning music off asked for masks %v, want the sound effects alone", got)
	}
	res.Audio.Pref.Store(int32(parameter.AudioChanSfx)) // as the audio system takes it
	r.MenuOp(MenuOp{"set", "settings/#Audio/music", "off"})
	if got := asked(); len(got) != 0 {
		t.Fatalf("a second off asked for masks %v", got)
	}
}
