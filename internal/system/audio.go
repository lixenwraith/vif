//go:build !vif_headless && !vif_noaudio

package system

import (
	"math"
	"sync/atomic"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/status"
)

// AudioSystem plays requested sound effects, so no game system calls the engine,
// and owns what the speakers sound, music included: the channel mask, the pause
// and the audio telemetry. MusicSystem conducts the music itself.
type AudioSystem struct {
	world  *engine.World
	player *audio.AudioEngine

	mask uint8 // Player preference, retained while scenario channels are disabled.
	toggle
	musicEnabled bool
	initialized  bool

	drones [audio.DroneSlots]droneHold

	// Cached registry pointers + telemetry
	statBackend *status.AtomicString
	statSilent  *atomic.Bool
	statPlayed  *atomic.Int64
	statDropped *atomic.Int64
	statReject  [audio.RejectCount]*atomic.Int64
	basePlayed  uint64
	baseDropped uint64
	baseReject  [audio.RejectCount]uint64
}

// droneHold is a drone slot: what its last request asks it to hold and the tick it
// asked, and what the engine was last given
type droneHold struct {
	want, held audio.Drone
	at         uint64
}

// NewAudioSystem plays through the world's audio engine, which is nil in a run that
// registers no audio service
func NewAudioSystem(world *engine.World) engine.System {
	s := &AudioSystem{world: world}
	if r := world.Resources.Audio; r != nil {
		s.player = r.Engine // nil resource or nil engine = audio unavailable
	}

	reg := world.Resources.Status
	s.statBackend = reg.Strings.Get("audio.backend")
	s.statSilent = reg.Bools.Get("audio.silent")
	s.statPlayed = reg.Ints.Get("audio.played")
	s.statDropped = reg.Ints.Get("audio.dropped")
	reg.Ints.Get("audio.mask")
	reg.Bools.Get("audio.sfx_muted")
	reg.Bools.Get("audio.music_muted")
	for i, n := range audio.RejectNames() {
		s.statReject[i] = reg.Ints.Get("audio.rej_" + n)
	}

	return s
}

// Init keeps the player's preference across resets, even where scenario gates muted
// the engine.
func (s *AudioSystem) Init() {
	s.enabled = true
	s.musicEnabled = true
	for i := range s.drones {
		s.drones[i].want = audio.Drone{}
	}
	s.statBackend.Store("-")
	s.statSilent.Store(true)
	s.statPlayed.Store(0)
	s.statDropped.Store(0)
	for _, stat := range s.statReject {
		stat.Store(0)
	}
	if s.player == nil {
		publishAudioMask(s.world, nil)
		return
	}
	s.basePlayed, s.baseDropped = s.player.Stats()
	s.baseReject = s.player.Rejections()
	if !s.initialized {
		if !s.player.IsSfxMuted() {
			s.mask |= parameter.AudioChanSfx
		}
		if !s.player.IsMusicMuted() {
			s.mask |= parameter.AudioChanMusic
		}
		s.initialized = true
	}
	s.world.Resources.Audio.Pref.Store(int32(s.mask))
	// Initial playback waits for MusicSystem's update after scenario gates settle.
	s.player.SetSfxMuted(s.mask&parameter.AudioChanSfx == 0)
	s.player.SetMusicMuted(s.mask&parameter.AudioChanMusic == 0)
	publishAudioMask(s.world, s.player)
}

func (s *AudioSystem) Name() string {
	return "audio"
}

func (s *AudioSystem) Priority() int {
	return parameter.PriorityUI
}

func (s *AudioSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventSoundRequest,
		event.EventDroneRequest,
		event.EventGamePauseChanged,
		event.EventAudioMuteToggle,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent plays sfx requests, holds drones and applies pause and mute changes
func (s *AudioSystem) HandleEvent(ev event.GameEvent) {
	switch ev.Type {

	case event.EventMetaSystemCommandRequest:
		if p, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			switch p.SystemName {
			case s.Name():
				s.enabled = p.Enabled
			case "music":
				s.musicEnabled = p.Enabled
			default:
				return
			}
			s.applyMask(s.mask)
		}
		return
	}

	if s.player == nil {
		return
	}

	// Pause and preferences remain responsive while scenario gates silence playback.
	switch ev.Type {
	case event.EventGamePauseChanged:
		if p, ok := ev.Payload.(*event.GamePausePayload); ok {
			s.player.SetPaused(p.Paused)
		}
		return

	case event.EventAudioMuteToggle:
		next := parameter.AudioMaskCycle(s.mask)
		if p, ok := ev.Payload.(*event.AudioMuteTogglePayload); ok {
			switch p.Mode {
			case event.MuteToggle:
				next = s.mask ^ (p.Mask & parameter.AudioChanAll)
			case event.MuteSet:
				next = p.Mask & parameter.AudioChanAll
			}
		}
		s.applyMask(next)
		return
	}

	if !s.enabled {
		return
	}

	if ev.Type == event.EventSoundRequest {
		if p, ok := ev.Payload.(*event.SoundRequestPayload); ok {
			// A configured payload is shared by every emit, so the name resolves into a local
			id := p.ID
			if id == audio.SoundNone && p.Name != "" {
				id = audio.SoundIDByName(p.Name)
			}
			s.player.PlayAt(id, s.placement(p))
		}
	}

	if p, ok := ev.Payload.(*event.DroneRequestPayload); ok && ev.Type == event.EventDroneRequest && int(p.Slot) < len(s.drones) {
		want := audio.Drone{Sound: audio.SoundIDByName(p.Name), Level: p.Level, At: audio.Placement{Pan: p.Pan, Pitch: p.Pitch}}
		d, now := &s.drones[p.Slot], s.world.Resources.Game.State.GetGameTicks()
		if p.Placed {
			want.At = s.placement(&event.SoundRequestPayload{X: p.X, Y: p.Y, Placed: true, Pitch: p.Pitch})
			// Several bodies may hold one slot: the one heard loudest this tick has it
			if d.at == now && heard(d.want) >= heard(want) {
				return
			}
		}
		d.want, d.at = want, now
	}
}

// heard is a drone's level as its placement leaves it
func heard(d audio.Drone) float64 { return d.Level * math.Pow(10, d.At.Gain/20) }

// holdDrones gives the engine each slot whose request moved, and lets go of one
// nobody asked for again within its lease or asked for at no level. A slot the
// engine did not take is given again next tick.
func (s *AudioSystem) holdDrones() {
	now := s.world.Resources.Game.State.GetGameTicks()
	for i := range s.drones {
		d := &s.drones[i]
		if !(d.want.Level > 0) || d.want.Sound == audio.SoundNone || now > d.at+parameter.DroneLeaseTicks {
			d.want = audio.Drone{}
		}
		if d.want != d.held && s.player.SetDrone(i, d.want) {
			d.held = d.want
		}
	}
}

// placement is where a sound sounds from the cursor this instance looks from, its
// cell read against half the view each way, or by its bearing the way to it as the
// screen shows that, at no distance; a sound placed with no cursor to hear it, or
// not placed, sounds in the middle
func (s *AudioSystem) placement(p *event.SoundRequestPayload) audio.Placement {
	at := audio.Placement{Pitch: p.Pitch}
	cursor, ok := s.world.CursorCell(s.world.Resources.Player.Viewed())
	if !p.Placed || !ok {
		return at
	}
	config := s.world.Resources.Config
	if p.Bearing {
		dx, dy := float64(p.X-cursor.X)*float64(config.CellAspect), float64(p.Y-cursor.Y)
		if far := math.Hypot(dx, dy); far > 0 {
			at.Pan = dx / far
			if dy > 0 {
				at.Cutoff = parameter.PlacedBelowCutoff * math.Pow(parameter.PlacedDeepCutoff/parameter.PlacedBelowCutoff, dy/far)
			}
		}
		return at
	}
	dx := float64(p.X-cursor.X) / float64(max(config.ViewportWidth/2, 1))
	dy := float64(p.Y-cursor.Y) / float64(max(config.ViewportHeight/2, 1))
	at.Pan = max(-1, min(dx, 1))
	at.Gain = parameter.PlacedFarGain * min(math.Hypot(dx, dy)/math.Sqrt2, 1)
	if dy > 0 {
		at.Cutoff = parameter.PlacedBelowCutoff * math.Pow(parameter.PlacedDeepCutoff/parameter.PlacedBelowCutoff, min(dy, 1))
	}
	return at
}

// Apply the preference through scenario gates; MusicSystem owns sequencer control.
func (s *AudioSystem) applyMask(m uint8) {
	s.mask = m
	if s.player == nil {
		return
	}
	s.world.Resources.Audio.Pref.Store(int32(m))
	m = s.gated()
	s.player.SetSfxMuted(m&parameter.AudioChanSfx == 0)
	// Close the music bus immediately; MusicSystem owns sequencer start and resume.
	if m&parameter.AudioChanMusic == 0 {
		s.player.SetMusicMuted(true)
	}
	publishAudioMask(s.world, s.player)
	s.world.PushEvent(event.EventAudioMuteChanged, &event.AudioMuteChangedPayload{Mask: m})
}

// gated is the player's preference through the scenario's system gates.
func (s *AudioSystem) gated() uint8 {
	m := s.mask
	if !s.enabled {
		m = parameter.AudioChanNone
	}
	if !s.musicEnabled {
		m &^= parameter.AudioChanMusic
	}
	return m
}

// takeOver moves the speakers and the viewer's preference from the audio system of
// the world this one replaces, and returns the gated mask the music bus follows;
// ok is false when the old world held no speakers.
func (s *AudioSystem) takeOver(from *AudioSystem) (m uint8, ok bool) {
	if from.player == nil {
		return 0, false
	}
	s.world.Resources.Audio, from.world.Resources.Audio = from.world.Resources.Audio, nil
	s.player, s.mask, s.initialized, s.drones = from.player, from.mask, from.initialized, from.drones
	s.basePlayed, s.baseDropped, s.baseReject = from.basePlayed, from.baseDropped, from.baseReject
	from.player = nil
	s.world.Resources.Audio.Pref.Store(int32(s.mask))
	m = s.gated()
	s.player.SetSfxMuted(m&parameter.AudioChanSfx == 0)
	publishAudioMask(s.world, s.player)
	return m, true
}

// Mixer commands settle asynchronously, so refresh the audible mask with telemetry.
func (s *AudioSystem) Update() {
	publishAudioMask(s.world, s.player)
	if s.player == nil {
		return
	}
	s.holdDrones()
	p, d := s.player.Stats()
	s.statPlayed.Store(int64(counterDelta(p, s.basePlayed)))
	s.statDropped.Store(int64(counterDelta(d, s.baseDropped)))
	r := s.player.Rejections()
	for i := range r {
		s.statReject[i].Store(int64(counterDelta(r[i], s.baseReject[i])))
	}
	silent := s.player.IsSilent()
	if silent && !s.statSilent.Load() {
		s.world.Log().Warn("app", "msg", "audio silent: its backend ended and no other played", "backend", s.statBackend.Load())
	}
	s.statBackend.Store(s.player.BackendName())
	s.statSilent.Store(silent)
}

// counterDelta reports a session delta and tolerates a backend counter reset.
func counterDelta(current, baseline uint64) uint64 {
	if current < baseline {
		return current
	}
	return current - baseline
}
