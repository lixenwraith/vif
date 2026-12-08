//go:build vif_headless || vif_noaudio

package system

import (
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// unavailableAudioSystem absorbs local audio events without linking the audio
// engine. Keeping the system identity makes audio-free builds preserve event
// telemetry and runtime system controls.
type unavailableAudioSystem struct {
	world *engine.World
}

func NewAudioSystem(world *engine.World) engine.System {
	s := &unavailableAudioSystem{world: world}
	return s
}

func (s *unavailableAudioSystem) Init() {
	s.world.Resources.Status.Ints.Get("audio.mask").Store(-1)
}

func (*unavailableAudioSystem) Name() string  { return "audio" }
func (*unavailableAudioSystem) Priority() int { return parameter.PriorityUI }
func (*unavailableAudioSystem) Update()       {}

func (*unavailableAudioSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventSoundRequest,
		event.EventDroneRequest,
		event.EventGamePauseChanged,
		event.EventAudioMuteToggle,
		event.EventMetaSystemCommandRequest,
	}
}

func (*unavailableAudioSystem) HandleEvent(event.GameEvent) {}

// HandOverAudio has no speakers to move.
func HandOverAudio(to, from *engine.World) {}

type unavailableMusicSystem struct{}

func NewMusicSystem(*engine.World) engine.System { return &unavailableMusicSystem{} }

func (*unavailableMusicSystem) Init()         {}
func (*unavailableMusicSystem) Name() string  { return "music" }
func (*unavailableMusicSystem) Priority() int { return parameter.PriorityUI + 1 }
func (*unavailableMusicSystem) Update()       {}

func (*unavailableMusicSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventMusicStart,
		event.EventMusicStop,
		event.EventAudioMuteChanged,
		event.EventBeatPatternRequest,
		event.EventMelodyNoteRequest,
		event.EventMelodyPatternRequest,
		event.EventMusicIntensityChange,
		event.EventMusicTempoChange,
		event.EventMusicSeedRequest,
		event.EventMusicSwingRequest,
		event.EventMusicBinauralRequest,
		event.EventMetaSystemCommandRequest,
	}
}

func (*unavailableMusicSystem) HandleEvent(event.GameEvent) {}
