//go:build !vif_headless && !vif_noaudio

package system

import (
	"math"
	"testing"
	"time"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

func TestAudioAvailabilityGatesMuteResetAndMusicWithoutLosingPreferences(t *testing.T) {
	audio.ResetRegistries()
	t.Cleanup(audio.ResetRegistries)
	cfg := audio.DefaultAudioConfig()
	cfg.Enabled, cfg.ForceBackend = true, audio.BackendNameNull
	player, err := audio.NewAudioEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := player.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(player.Stop)
	w, _, _ := testCursorWorld(t)
	w.Resources.Audio = &engine.AudioResource{Engine: player}
	a, m := ready(NewAudioSystem(w)).(*AudioSystem), ready(NewMusicSystem(w)).(*MusicSystem)
	dispatch := func(ev event.GameEvent) {
		a.HandleEvent(ev)
		m.HandleEvent(ev)
		for _, next := range w.Resources.Event.Queue.Consume() {
			a.HandleEvent(next)
			m.HandleEvent(next)
		}
	}
	command := func(name string, enabled bool) {
		dispatch(event.GameEvent{Type: event.EventMetaSystemCommandRequest, Payload: &event.MetaSystemCommandPayload{SystemName: name, Enabled: enabled}})
	}
	setMask := func(mask uint8) {
		dispatch(event.GameEvent{Type: event.EventAudioMuteToggle, Payload: &event.AudioMuteTogglePayload{Mode: event.MuteSet, Mask: mask}})
	}
	assertMask := func(want uint8) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for {
			a.Update()
			m.Update()
			if got := w.Resources.Status.Ints.Get("audio.mask").Load(); got == int64(want) {
				break
			} else if time.Now().After(deadline) {
				t.Fatalf("audio mask=%d, want %d", got, want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	// Scenario gates settle before the first music update, even with -mute=false.
	command("audio", false)
	command("music", false)
	for range 8 {
		dispatch(event.GameEvent{Type: event.EventAudioMuteToggle})
		assertMask(parameter.AudioChanNone)
		if !player.IsSfxMuted() || !player.IsMusicMuted() || player.IsMusicPlaying() {
			t.Fatal("mute cycle started a disabled channel")
		}
	}
	setMask(parameter.AudioChanAll)
	dispatch(event.GameEvent{Type: event.EventMusicStart})
	assertMask(parameter.AudioChanNone)
	command("audio", true)
	assertMask(parameter.AudioChanSfx)
	command("music", true)
	assertMask(parameter.AudioChanAll)
	w.Resources.Time.DeltaTime = 50 * time.Millisecond
	w.Resources.Game.State.MusicAPM.Store(240)
	before := m.bpmF
	m.Update()
	if m.bpmF <= before {
		t.Fatal("resumed music did not track APM")
	}
	command("audio", false)
	assertMask(parameter.AudioChanNone)
	if !player.IsMusicMuted() {
		t.Fatal("audio disable left the music bus open")
	}
	command("audio", true)
	assertMask(parameter.AudioChanAll)
	dispatch(event.GameEvent{Type: event.EventGamePauseChanged, Payload: &event.GamePausePayload{Paused: true}})
	setMask(parameter.AudioChanNone)
	assertMask(parameter.AudioChanNone)
	setMask(parameter.AudioChanAll)
	assertMask(parameter.AudioChanAll)
	dispatch(event.GameEvent{Type: event.EventGamePauseChanged, Payload: &event.GamePausePayload{Paused: false}})
	dispatch(event.GameEvent{Type: event.EventMusicStop})
	assertMask(parameter.AudioChanSfx)
	setMask(parameter.AudioChanNone)
	setMask(parameter.AudioChanAll)
	assertMask(parameter.AudioChanSfx)
	dispatch(event.GameEvent{Type: event.EventMusicStart})
	assertMask(parameter.AudioChanAll)
	command("audio", false)
	command("music", false)
	a.Init()
	m.Init()
	command("audio", false)
	command("music", false)
	assertMask(parameter.AudioChanNone)
	command("audio", true)
	command("music", true)
	assertMask(parameter.AudioChanAll)
}

// A copy rebuilt to replace a presented world replayed without speakers; on taking
// them it sounds what its own replayed gates allow, and the replaced world goes quiet.
func TestARebuiltCopyTakesOverTheSpeakers(t *testing.T) {
	audio.ResetRegistries()
	t.Cleanup(audio.ResetRegistries)
	cfg := audio.DefaultAudioConfig()
	cfg.Enabled, cfg.ForceBackend = true, audio.BackendNameNull
	player, err := audio.NewAudioEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := player.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(player.Stop)
	world := func(r *engine.AudioResource) (*engine.World, *MusicSystem, func(event.GameEvent)) {
		w := engine.NewWorld()
		engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
		w.Resources.Audio = r
		a, m := ready(NewAudioSystem(w)).(*AudioSystem), ready(NewMusicSystem(w)).(*MusicSystem)
		w.AddSystem(a, engine.SystemProfile{})
		w.AddSystem(m, engine.SystemProfile{})
		return w, m, func(ev event.GameEvent) {
			for evs := []event.GameEvent{ev}; len(evs) > 0; evs = w.Resources.Event.Queue.Consume() {
				for _, e := range evs {
					a.HandleEvent(e)
					m.HandleEvent(e)
				}
			}
		}
	}
	mask := func(w *engine.World) int64 { return w.Resources.Status.Ints.Get("audio.mask").Load() }
	settle := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	gate := func(enabled bool) event.GameEvent {
		return event.GameEvent{Type: event.EventMetaSystemCommandRequest, Payload: &event.MetaSystemCommandPayload{SystemName: "music", Enabled: enabled}}
	}
	from, _, play := world(&engine.AudioResource{Engine: player})
	to, music, dispatch := world(nil)
	play(event.GameEvent{Type: event.EventAudioMuteToggle, Payload: &event.AudioMuteTogglePayload{Mode: event.MuteSet, Mask: parameter.AudioChanAll}})
	play(event.GameEvent{Type: event.EventMusicStart})
	play(event.GameEvent{Type: event.EventMusicBinauralRequest, Payload: &event.MusicBinauralPayload{Mode: parameter.BinauralFixed, Preset: 1, Pitch: parameter.BinauralPitchLowest, Slowest: 1, Fastest: 1}})
	settle("presented world's music did not start", player.IsMusicPlaying)
	dispatch(gate(false)) // the copy stands before a region opened the music gate

	HandOverAudio(to, from)
	if to.Resources.Audio == nil || from.Resources.Audio != nil || !player.IsMusicMuted() || mask(to) != int64(parameter.AudioChanSfx) {
		t.Fatalf("handed over: copy mask %d, music muted %v", mask(to), player.IsMusicMuted())
	}
	// the viewer's binaural beat goes with the speakers, already sent
	if bed := to.Resources.Binaural(); bed.Mode != parameter.BinauralFixed || bed.Preset != 1 || music.bed.Beat != parameter.BinauralPresets[1].Beat {
		t.Fatalf("handed over: the copy's bed is %+v, sent as %+v", bed, music.bed)
	}
	dispatch(gate(true))
	settle("the copy's gate did not resume the music", func() bool {
		music.Update()
		return mask(to) == int64(parameter.AudioChanAll)
	})
}

// TestTheConductorSendsTheBedThePlayersSettingAsks: the music system keeps the
// engine's bed at what the setting asks, none while off, a preset's beat while
// fixed, and while dynamic the tempo's within its range, which a bed already
// sounding glides to, each at its volume's level on its note moved with the key;
// the card says the mode and beat, and a note or range the bed does not play is
// refused.
func TestTheConductorSendsTheBedThePlayersSettingAsks(t *testing.T) {
	audio.ResetRegistries()
	t.Cleanup(audio.ResetRegistries)
	cfg := audio.DefaultAudioConfig()
	cfg.Enabled, cfg.ForceBackend = true, audio.BackendNameNull
	player, err := audio.NewAudioEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := player.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(player.Stop)
	w, _, _ := testCursorWorld(t)
	w.Resources.Audio = &engine.AudioResource{Engine: player}
	w.Resources.Time.DeltaTime = 50 * time.Millisecond
	ready(NewAudioSystem(w))
	m := ready(NewMusicSystem(w)).(*MusicSystem)
	card := w.Resources.Status.Strings.Get("music.binaural")
	e3, e4 := uint8(parameter.DefaultRootNote+12), uint8(parameter.DefaultRootNote+24)
	const slowest, fastest = 7, 27
	send := func(mode parameter.BinauralMode, volume, pitch, slowest, fastest uint8) {
		m.HandleEvent(event.GameEvent{Type: event.EventMusicBinauralRequest,
			Payload: &event.MusicBinauralPayload{Mode: mode, Preset: 1, Volume: volume, Pitch: pitch, Slowest: slowest, Fastest: fastest}})
	}
	set := func(mode parameter.BinauralMode, volume uint8) { send(mode, volume, e3, slowest, fastest) }
	m.HandleEvent(event.GameEvent{Type: event.EventMusicStart})
	for deadline := time.Now().Add(5 * time.Second); !player.IsMusicPlaying(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the music did not start")
		}
	}
	m.Update()
	if m.bed != (audio.Binaural{}) || card.Load() != "off" {
		t.Fatalf("with the setting off the conductor sent %+v and the card reads %q", m.bed, card.Load())
	}

	focus := parameter.BinauralPresets[1].Beat
	set(parameter.BinauralFixed, 50)
	if want := (audio.Binaural{Carrier: audio.NoteFreq(int(e3)), Beat: focus, Level: parameter.BinauralLevel(50)}); m.bed != want || card.Load() != "fixed 15.0 Hz" {
		t.Fatalf("fixed on the second preset at 50%%: sent %+v, want %+v; the card reads %q", m.bed, want, card.Load())
	}
	if set(parameter.BinauralFixed, 100); m.bed.Level != parameter.BinauralLevelMost || m.bed.Beat != focus {
		t.Fatalf("at full volume the bed is sent as %+v, want the same beat at level %g", m.bed, parameter.BinauralLevelMost)
	}
	if send(parameter.BinauralFixed, 100, e4, slowest, fastest); m.bed.Carrier != audio.NoteFreq(int(e4)) {
		t.Fatalf("on E4 the bed is carried at %g Hz, want %g", m.bed.Carrier, audio.NoteFreq(int(e4)))
	}
	if send(parameter.BinauralFixed, 100, parameter.BinauralPitchHighest+1, slowest, fastest); m.bed.Carrier != audio.NoteFreq(int(e4)) {
		t.Fatalf("a note above the bed's moved it to %g Hz", m.bed.Carrier)
	}
	if send(parameter.BinauralDynamic, 100, e4, fastest, slowest); m.world.Resources.Binaural().Mode != parameter.BinauralFixed {
		t.Fatalf("a range slowest last was taken")
	}
	m.HandleEvent(event.GameEvent{Type: event.EventMelodyPatternRequest, Payload: &event.MelodyPatternRequestPayload{RootNote: 45}})
	if m.Update(); m.bed.Carrier != 440 {
		t.Fatalf("E4 under a key of A is carried at %g Hz, want A4's 440", m.bed.Carrier)
	}

	// from a bed sounding at 15 Hz the tempo's beat is glided to, a step an update
	tempo, step := parameter.BinauralBeat(m.bpmF, slowest, fastest), parameter.BinauralGlide*0.05
	if set(parameter.BinauralDynamic, 100); math.Abs(m.bed.Beat-(focus-step)) > 1e-9 || tempo >= focus-step {
		t.Fatalf("dynamic after fixed: the beat stands at %g, want a step of %g from %g toward the tempo's %g", m.bed.Beat, step, focus, tempo)
	}
	for range int((focus-tempo)/step) + 2 {
		m.Update()
	}
	if m.bed.Beat != tempo || card.Load() != "dynamic 7.0 Hz" {
		t.Fatalf("the glide ended at %g Hz, the card reading %q: want the tempo's %g", m.bed.Beat, card.Load(), tempo)
	}
	// from no bed it starts on the tempo's
	set(parameter.BinauralOff, 100)
	if set(parameter.BinauralDynamic, 100); m.bed.Beat != tempo {
		t.Fatalf("dynamic from off starts at %g Hz, want the tempo's %g", m.bed.Beat, tempo)
	}
}

// TestAPlacedSoundIsHeardFromTheCursor: a sound placed left of the cursor pans left,
// one below it is muffled and one above it open, the further quieter, its pitch kept.
func TestAPlacedSoundIsHeardFromTheCursor(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	s := NewAudioSystem(w).(*AudioSystem)
	cursor, ok := w.LocalCursor()
	if !ok {
		t.Fatal("no local cursor")
	}
	at := func(dx, dy int) audio.Placement {
		return s.placement(&event.SoundRequestPayload{X: cursor.X + dx, Y: cursor.Y + dy, Placed: true, Pitch: 3})
	}
	near, leftBelow, rightAbove := at(1, 0), at(-10, 4), at(10, -4)
	if leftBelow.Pan >= 0 || rightAbove.Pan <= 0 {
		t.Errorf("pans %.2f left and %.2f right, want them either side of the middle", leftBelow.Pan, rightAbove.Pan)
	}
	if leftBelow.Cutoff == 0 || rightAbove.Cutoff != 0 {
		t.Errorf("cutoffs %.0f below and %.0f above, want a low-pass below alone", leftBelow.Cutoff, rightAbove.Cutoff)
	}
	if leftBelow.Gain >= near.Gain || near.Pitch != 3 {
		t.Errorf("far gain %.1f against near %.1f, pitch %.1f: want the far quieter and the pitch kept", leftBelow.Gain, near.Gain, near.Pitch)
	}

	// By its bearing a sound is heard from the way to its cell alone, however far
	toward := func(dx, dy int) audio.Placement {
		return s.placement(&event.SoundRequestPayload{X: cursor.X + dx, Y: cursor.Y + dy, Placed: true, Bearing: true, Pitch: 3})
	}
	right, farRight, below, above := toward(3, 0), toward(300, 0), toward(0, 200), toward(0, -200)
	if right.Pan != 1 || farRight != right || toward(-40, 0).Pan != -1 || toward(40, -40).Pan <= 0 || toward(40, -40).Pan >= 1 {
		t.Errorf("placements %+v near and %+v far to the right: want both whole to the right at one level, and a sound up and to the right between", right, farRight)
	}
	if below.Pan != 0 || below.Cutoff != parameter.PlacedDeepCutoff || above.Cutoff != 0 || below.Gain != 0 || below.Pitch != 3 {
		t.Errorf("placements %+v straight below and %+v above: want the one below in the middle and muffled whole, neither quieter, the pitch kept", below, above)
	}
}

// TestASoundAskedForByNameIsPlayed: what Go and a scenario ask for by a sound's name plays
// that sound, and a name nothing is registered under is rejected and plays none.
func TestASoundAskedForByNameIsPlayed(t *testing.T) {
	audio.ResetRegistries()
	t.Cleanup(audio.ResetRegistries)
	cfg := audio.DefaultAudioConfig()
	cfg.Enabled, cfg.ForceBackend = true, audio.BackendNameNull
	cfg.BaseSounds = []*audio.SoundDef{{Name: parameter.SoundCoin, Duration: 0.05,
		Layer: []audio.Layer{{Source: audio.Source{Kind: "osc", Wave: "sine", Freq: 100}}}}}
	player, err := audio.NewAudioEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := player.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(player.Stop)
	w, _, _ := testCursorWorld(t)
	w.Resources.Audio = &engine.AudioResource{Engine: player}
	a := ready(NewAudioSystem(w)).(*AudioSystem)
	for _, name := range []string{parameter.SoundCoin, "none"} {
		a.HandleEvent(event.GameEvent{Type: event.EventSoundRequest, Payload: &event.SoundRequestPayload{Name: name}})
	}
	rejected := func() (n uint64) {
		for _, r := range player.Rejections() {
			n += r
		}
		return n
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) { // [wall] the mixer's own goroutine
		played, _ := player.Stats()
		if played == 1 && rejected() == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("asked for one sound there is and one there is not, %d played and %d were rejected; want one of each", played, rejected())
		}
	}
}

// TestADroneNobodyAsksForAgainIsLetGo: a drone request holds its slot at the level
// and placement asked while it is asked again within its lease; let alone past it,
// asked for at no level, or after a reset, the slot is let go. A placed one is
// heard from its cell, and the loudest of a tick's holds a slot several ask for.
func TestADroneNobodyAsksForAgainIsLetGo(t *testing.T) {
	audio.ResetRegistries()
	t.Cleanup(audio.ResetRegistries)
	cfg := audio.DefaultAudioConfig()
	cfg.Enabled, cfg.ForceBackend = true, audio.BackendNameNull
	cfg.BaseSounds = []*audio.SoundDef{{Name: "hum", Duration: 0.5, Loop: true,
		Layer: []audio.Layer{{Source: audio.Source{Kind: "osc", Wave: "sine", Freq: 100}}}}}
	player, err := audio.NewAudioEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := player.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(player.Stop)
	w, _, _ := testCursorWorld(t)
	w.Resources.Audio = &engine.AudioResource{Engine: player}
	a := ready(NewAudioSystem(w)).(*AudioSystem)
	ask := func(level float64) {
		a.HandleEvent(event.GameEvent{Type: event.EventDroneRequest,
			Payload: &event.DroneRequestPayload{Name: "hum", Slot: 2, Level: level, Pan: 0.5, Pitch: 3}})
	}
	tick := func() audio.Drone {
		w.Resources.Game.State.IncrementGameTicks()
		a.Update()
		return a.drones[2].held
	}
	held := audio.Drone{Sound: player.SoundID("hum"), Level: 0.3, At: audio.Placement{Pan: 0.5, Pitch: 3}}

	ask(0.3)
	for i := range parameter.DroneLeaseTicks {
		if got := tick(); got != held {
			t.Fatalf("%d ticks into its lease the slot holds %+v, want %+v", i+1, got, held)
		}
	}
	if got := tick(); got != (audio.Drone{}) {
		t.Fatalf("past its lease the slot still holds %+v", got)
	}
	for range 3 * parameter.DroneLeaseTicks {
		ask(0.3)
		if got := tick(); got != held {
			t.Fatalf("asked for every tick, the slot holds %+v, want %+v", got, held)
		}
	}
	if ask(0); tick() != (audio.Drone{}) {
		t.Fatal("asked for at no level, the slot still holds its drone")
	}
	ask(0.3)
	tick()
	if a.Init(); tick() != (audio.Drone{}) {
		t.Fatal("a new game left the slot holding its drone")
	}

	// A placed drone sounds from its cell as a placed sound does, louder the nearer,
	// and of those asking for one slot on a tick the one heard loudest holds it
	cursor, _ := w.LocalCursor()
	from := func(dx int) {
		a.HandleEvent(event.GameEvent{Type: event.EventDroneRequest,
			Payload: &event.DroneRequestPayload{Name: "hum", Slot: 2, Level: 0.3, Pan: -1, Pitch: 3, X: cursor.X + dx, Y: cursor.Y, Placed: true}})
	}
	placed := func(dx int) audio.Drone {
		return audio.Drone{Sound: player.SoundID("hum"), Level: 0.3,
			At: a.placement(&event.SoundRequestPayload{X: cursor.X + dx, Y: cursor.Y, Placed: true, Pitch: 3})}
	}
	near, far := placed(2), placed(15)
	if !(heard(near) > heard(far)) || near.At.Pan <= 0 || parameter.DroneSlots != audio.DroneSlots {
		t.Fatalf("drones %+v near and %+v far, of %d slots for the engine's %d: want the near one louder and to its side", near, far, parameter.DroneSlots, audio.DroneSlots)
	}
	for _, order := range [][2]int{{2, 15}, {15, 2}} {
		from(order[0])
		from(order[1])
		if got := tick(); got != near {
			t.Fatalf("asked from %v cells off on one tick, the slot holds %+v, want the nearer's %+v", order, got, near)
		}
	}
	if from(15); tick() != far {
		t.Fatal("the far one asking alone on the next tick does not hold the slot")
	}
}
