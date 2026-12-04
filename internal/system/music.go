//go:build !vif_headless && !vif_noaudio

package system

import (
	"cmp"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/pkg/vmath"
)

const (
	slotRhythm = 0
	slotMelody = 1
)

// MusicSystem is the conductor: maps game state to arrangement commands
type MusicSystem struct {
	world  *engine.World
	player *audio.AudioEngine

	rng *vmath.FastRand

	bpmF         float64 // slewed tempo state; drifts toward APM target
	lastBPM      int
	tier         parameter.TierTracker
	manualTier   bool
	arranged     bool // first auto-arrangement applied; slots start silent otherwise
	stopped      bool // the run stopped its music, so an unmute does not start it
	startPending bool // Defer startup until scenario enable/disable events settle.
	resume       bool // Music was playing at the reset; the next Init starts it again

	root int            // the key the conductor asked for, which the bed's carrier follows
	bed  audio.Binaural // the binaural bed last sent; its beat is where a dynamic bed's glide stands

	// What the sequencer sounds, for the telemetry HUD's music card; a slot's name is
	// looked up only when its pattern changes
	statGroup, statTier, statBed *status.AtomicString
	statSlot                     [audio.MusicSlots]*status.AtomicString
	statBPM                      *atomic.Int64
	lastSlot                     [audio.MusicSlots]audio.PatternID
	lastBed                      int // the bed's mode and beat in tenths of a hertz as published, -1 for none

	toggle
	audioEnabled bool
}

func NewMusicSystem(world *engine.World) engine.System {
	s := &MusicSystem{world: world}
	if world.Resources.Audio != nil {
		s.player = world.Resources.Audio.Engine
	}
	reg := world.Resources.Status
	s.statGroup, s.statTier = reg.Strings.Get("music.group"), reg.Strings.Get("music.tier")
	for slot, key := range [...]string{"music.rhythm", "music.melody", "music.fill", "music.bass"} {
		s.statSlot[slot] = reg.Strings.Get(key)
	}
	s.statBPM, s.statBed = reg.Ints.Get("music.bpm"), reg.Strings.Get("music.binaural")
	// The first update starts audible runs after scenario disable events settle.
	s.startPending = true
	return s
}

// Init resets session state
func (s *MusicSystem) Init() {
	s.rng = s.world.Rand(core.DomainPlayer, s.Name())
	s.bpmF = float64(parameter.APMToBPM(0))
	s.lastBPM = 0
	s.tier.Set(audio.IntensityCalm)
	s.manualTier = false
	s.arranged = false
	s.stopped = false
	s.startPending, s.resume = s.resume, false
	s.enabled = true
	s.audioEnabled = true
	s.root = parameter.DefaultRootNote
	s.statGroup.Store("")
	s.statTier.Store("")
	s.statBed.Store("")
	s.lastBed = -1
	s.statBPM.Store(0)
	for slot, stat := range s.statSlot {
		stat.Store("")
		s.lastSlot[slot] = -1 // next publish names every slot
	}
	if s.player != nil {
		s.player.ResetMusic()
		// Pool draws, variation and fills follow the run's seed: a run opens on its
		// own music and a replay of it on the same
		s.player.SetMusicSeed(int64(s.rng.Next()))
	}
}

func (s *MusicSystem) Name() string {
	return "music"
}

func (s *MusicSystem) Priority() int {
	return parameter.PriorityUI + 1
}

func (s *MusicSystem) EventTypes() []event.EventType {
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
		event.EventGameResetRequest,
	}
}

func (s *MusicSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventGameResetRequest {
		s.resume = s.player != nil && s.player.IsMusicPlaying()
		return
	}

	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			} else if payload.SystemName == "audio" {
				s.audioEnabled = payload.Enabled
			}
			if s.player != nil && (!s.enabled || !s.audioEnabled) {
				s.applyMusicAudible(false)
			}
		}
		return
	}

	if s.player == nil {
		return
	}

	// Device synchronization stays active; disabled systems can only mute the bus.
	switch ev.Type {
	case event.EventAudioMuteChanged:
		if p, ok := ev.Payload.(*event.AudioMuteChangedPayload); ok {
			s.applyMusicAudible(p.Mask&parameter.AudioChanMusic != 0)
		}
		return
	case event.EventMusicBinauralRequest:
		if p, ok := ev.Payload.(*event.MusicBinauralPayload); ok && int(p.Mode) < len(parameter.BinauralModeNames) && int(p.Preset) < len(parameter.BinauralPresets) &&
			p.Volume <= 100 && p.Pitch >= parameter.BinauralPitchLowest && p.Pitch <= parameter.BinauralPitchHighest &&
			p.Slowest >= 1 && p.Slowest <= p.Fastest && p.Fastest <= parameter.BinauralBeatMost {
			bed := parameter.BinauralSetting(*p)
			s.world.Resources.Audio.Bed.Store(&bed)
			s.syncBinaural()
			s.publish() // a pause stops Update, not the menu
		}
		return
	}

	if !s.enabled || !s.audioEnabled {
		return
	}

	// A muted engine is sent only what outlasts the mute; an unmute starts from here.
	muted := s.player.IsMusicMuted()
	switch ev.Type {
	case event.EventMusicStart:
		s.stopped = false
		if p, ok := ev.Payload.(*event.MusicStartPayload); ok && p != nil {
			if p.BPM > 0 {
				s.player.SetMusicBPM(p.BPM)
				s.lastBPM = p.BPM
				s.bpmF = float64(p.BPM) // slew departs from manual tempo
			}
			// > 0 only: IntensityCalm is indistinguishable from the zero value
			if p.Intensity > 0 && p.Intensity < audio.IntensityCount {
				s.tier.Set(p.Intensity)
				s.manualTier = true
			}
			if !muted {
				s.startMusic()
			}
			// explicit slots applied after the tier, not before
			if p.BeatPattern != audio.PatternSilence {
				s.player.SetPattern(slotRhythm, p.BeatPattern, 0, false)
				s.manualTier = true
			}
			if p.MelodyPattern != audio.PatternSilence {
				s.player.SetPattern(slotMelody, p.MelodyPattern, 0, false)
				s.manualTier = true
			}
			return
		}
		if !muted {
			s.startMusic()
		}

	case event.EventMusicStop:
		s.stopped = true
		s.player.StopMusic()
		s.publish()

	case event.EventBeatPatternRequest:
		if payload, ok := ev.Payload.(*event.BeatPatternRequestPayload); ok {
			s.player.SetPattern(slotRhythm, payload.Pattern, s.fadeSamples(payload.TransitionTime, false), payload.Quantize)
			s.manualTier = true
		}

	case event.EventMelodyPatternRequest:
		if payload, ok := ev.Payload.(*event.MelodyPatternRequestPayload); ok {
			if payload.RootNote > 0 {
				s.player.SetHarmony(payload.RootNote, -1, nil) // keep scale/progression
				s.root = payload.RootNote
			}
			s.player.SetPattern(slotMelody, payload.Pattern, s.fadeSamples(payload.TransitionTime, false), payload.Quantize)
			s.manualTier = true
		}

	case event.EventMelodyNoteRequest:
		if payload, ok := ev.Payload.(*event.MelodyNoteRequestPayload); ok && !muted {
			duration := int(payload.Duration.Seconds() * float64(audio.AudioSampleRate))
			if duration == 0 {
				duration = audio.SamplesPerStep(audio.DefaultBPM) * 2
			}
			instr := payload.Instrument
			if instr == 0 {
				instr = audio.InstrPiano
			}
			s.player.TriggerMelodyNote(payload.Note, payload.Velocity, duration, instr)
		}

	case event.EventMusicIntensityChange:
		if p, ok := ev.Payload.(*event.MusicIntensityPayload); ok {
			// negative tier releases the manual hold, resuming APM tracking
			if p.Intensity < 0 {
				s.manualTier = false
				return
			}
			if p.Intensity < audio.IntensityCount {
				rising := p.Intensity > s.tier.Tier
				s.tier.Set(p.Intensity)
				s.manualTier = true
				if s.player.IsMusicPlaying() {
					// As automatic shifts do: a calmer tier swaps in whole, never rebuilt track by track
					s.applyArrangement(true, s.fadeSamples(p.TransitionTime, rising), rising)
				}
			}
		}

	case event.EventMusicTempoChange:
		if payload, ok := ev.Payload.(*event.MusicTempoPayload); ok {
			s.player.SetMusicBPM(payload.BPM)
			s.lastBPM = payload.BPM
			s.bpmF = float64(payload.BPM)
		}

	case event.EventMusicSeedRequest:
		if p, ok := ev.Payload.(*event.MusicSeedPayload); ok {
			seed := p.Seed
			if seed == 0 {
				seed = int64(s.rng.Next())
			}
			s.player.SetMusicSeed(seed)
		}

	case event.EventMusicSwingRequest:
		if p, ok := ev.Payload.(*event.MusicSwingPayload); ok {
			s.player.SetMusicSwing(p.Amount) // sequencer clamps to [0, MaxSwing]
		}
	}
}

// takeOver moves the speakers and the conductor's state from the music system of
// the world this one replaces; audible is the audio system's gated music channel.
func (s *MusicSystem) takeOver(from *MusicSystem, audible bool) {
	s.player, s.bpmF, s.lastBPM, s.tier = from.player, from.bpmF, from.lastBPM, from.tier
	s.root, s.bed = from.root, from.bed
	s.manualTier, s.arranged, s.stopped, s.startPending = from.manualTier, from.arranged, from.stopped, from.startPending
	from.player = nil
	s.applyMusicAudible(audible)
}

// applyMusicAudible gates the music bus. The sequencer is frozen, not stopped,
// so position and phrase survive the mute; start covers a run that began muted.
func (s *MusicSystem) applyMusicAudible(audible bool) {
	audible = audible && s.enabled && s.audioEnabled
	if audible == s.player.IsMusicMuted() {
		s.player.SetMusicMuted(!audible)
		if audible && !s.stopped {
			s.startMusic()
		}
	}
	s.publish() // a pause stops Update, not the mute key
}

func (s *MusicSystem) Update() {
	if s.player == nil {
		return
	}
	if s.startPending && s.enabled && s.audioEnabled && !s.stopped && !s.player.IsMusicMuted() {
		s.startMusic()
	}
	s.syncBinaural()
	s.publish()
	// The sequencer is frozen while muted; a slew would queue commands it cannot play
	if !s.enabled || !s.audioEnabled || !s.audible() {
		return
	}
	s.syncToAPM()
}

// syncBinaural sends the engine the bed the player's setting asks, when it moved:
// none, a preset's beat, or the tempo's, which a dynamic bed already sounding
// glides to. The engine sounds it with the music, so a mute needs no word here.
func (s *MusicSystem) syncBinaural() {
	bed := s.world.Resources.Binaural()
	var want audio.Binaural
	if bed.Mode != parameter.BinauralOff {
		want = audio.Binaural{Carrier: parameter.BinauralCarrier(int(bed.Pitch), s.root), Beat: parameter.BinauralPresets[bed.Preset].Beat,
			Level: parameter.BinauralLevel(int(bed.Volume))}
	}
	if bed.Mode == parameter.BinauralDynamic {
		want.Beat = parameter.BinauralBeat(s.bpmF, int(bed.Slowest), int(bed.Fastest))
		if step := parameter.BinauralGlide * s.world.Resources.Time.DeltaTime.Seconds(); s.bed.Level > 0 {
			want.Beat = min(max(want.Beat, s.bed.Beat-step), s.bed.Beat+step)
		}
	}
	if want != s.bed {
		s.player.SetBinaural(want)
		s.bed = want
	}
}

func (s *MusicSystem) audible() bool {
	return s.enabled && s.audioEnabled && !s.stopped && !s.player.IsMusicMuted() && s.player.IsMusicPlaying()
}

// publish reports the group, tier, requested tempo and each slot's pattern. Silent
// music reports none, since a muted sequencer holds the patterns it would resume on.
func (s *MusicSystem) publish() {
	publishAudioMask(s.world, s.player)
	if !s.audible() {
		s.statGroup.StoreIfChanged("-")
		s.statTier.StoreIfChanged("-")
		s.statBed.StoreIfChanged("-")
		s.lastBed = -1
		s.statBPM.Store(0)
		for slot, stat := range s.statSlot {
			stat.StoreIfChanged("-")
			s.lastSlot[slot] = -1
		}
		return
	}
	s.statGroup.StoreIfChanged(cmp.Or(s.player.MusicGroup(), "-"))
	s.statTier.StoreIfChanged(s.tier.Tier.String())
	// written only as its mode or its beat's tenth moves, not a tick
	mode := s.world.Resources.Binaural().Mode
	if key := int(mode)<<16 | int(s.bed.Beat*10+0.5); key != s.lastBed {
		s.lastBed = key
		word := parameter.BinauralModeNames[mode]
		if mode != parameter.BinauralOff {
			word = fmt.Sprintf("%s %.1f Hz", word, s.bed.Beat)
		}
		s.statBed.Store(word)
	}
	s.statBPM.Store(int64(s.lastBPM))
	for slot, stat := range s.statSlot {
		id := s.player.SlotPattern(slot)
		if id == s.lastSlot[slot] {
			continue
		}
		s.lastSlot[slot] = id
		name := "-"
		if p := audio.GetPattern(id); p != nil && p.Name != "" {
			name = p.Name
		}
		stat.Store(name)
	}
}

// applyArrangement draws the tier from the current group
// reveal requests the sequencer's per-bar track build-up
func (s *MusicSystem) applyArrangement(quantize bool, fade int, reveal bool) {
	s.player.SetIntensity(s.tier.Tier, fade, quantize, reveal)
}

// fadeSamples resolves a transition length: explicit request wins, else the
// rise/fall preset. Falling tiers swap without a build-up by design
func (s *MusicSystem) fadeSamples(t time.Duration, rising bool) int {
	if t == 0 {
		t = parameter.PatternTransitionDefault
		if rising {
			t = parameter.PatternTransitionRise
		}
	}
	return int(t.Seconds() * float64(audio.AudioSampleRate))
}

// startMusic seeds harmony and tempo, applies the current tier immediately,
// then runs the sequencer. The tier must not go through syncToAPM's
// bar-quantized path: the sequencer is stopped, so a pending transition would
// not resolve until bar 1 and the first bar would render silence
func (s *MusicSystem) startMusic() {
	if !s.enabled || !s.audioEnabled || s.stopped || s.player.IsMusicMuted() {
		return
	}
	s.startPending = false
	s.player.SetHarmony(parameter.DefaultRootNote, audio.ScalePhrygian, nil)
	s.root = parameter.DefaultRootNote
	apm := s.world.Resources.Game.State.GetMusicAPM()
	s.syncTempo(apm)
	if !s.manualTier {
		s.tier.Set(parameter.TierForAPM(apm))
	}
	s.arranged = true
	s.applyArrangement(false, 0, false) // silent source: immediate, no build-up
	s.player.StartMusic()
}

// syncToAPM slews tempo toward the APM target and applies auto-tier shifts under
// the tracker's hysteresis
func (s *MusicSystem) syncToAPM() {
	apm := s.world.Resources.Game.State.GetMusicAPM()
	s.syncTempo(apm)
	if s.manualTier {
		return
	}
	was := s.tier.Tier
	if !s.tier.Observe(apm, s.world.Resources.Time.DeltaTime) && s.arranged {
		return
	}
	rising := s.arranged && s.tier.Tier > was // first arrangement is not a build-up
	s.arranged = true
	s.applyArrangement(true, s.fadeSamples(0, rising), rising)
}

// syncTempo drifts the slewed tempo toward the APM target under hysteresis
func (s *MusicSystem) syncTempo(apm uint64) {
	target := float64(parameter.APMToBPM(apm))
	dt := s.world.Resources.Time.DeltaTime.Seconds()
	if target > s.bpmF {
		s.bpmF = min(target, s.bpmF+parameter.BPMRiseRate*dt)
	} else if target < s.bpmF {
		s.bpmF = max(target, s.bpmF-parameter.BPMFallRate*dt)
	}
	// Hysteresis stops chatter; a settled slew sends its target, or a step short of the
	// hysteresis would strand the tempo below it
	bpm := int(s.bpmF + 0.5)
	settled := s.bpmF == target && bpm != s.lastBPM
	if d := bpm - s.lastBPM; d >= parameter.BPMHysteresis || -d >= parameter.BPMHysteresis || settled {
		s.player.SetMusicBPM(bpm) // beat-quantized at the sequencer
		s.lastBPM = bpm
	}
}
