# Audio Architecture

vif's audio is [`lixenwraith/audio`](https://github.com/lixenwraith/audio), a pure-Go synthesis, sound effect,
mixing and music-sequencing engine with no CGO dependency. Game policy is layered over it by the audio service and the
`AudioSystem`/`MusicSystem` pair. The engine's own design, from its stream
contract to the rip, is the [audio library's document](https://github.com/lixenwraith/audio/blob/main/doc/audio.md)
(cited below as "library §n"); this one is how vif drives it.

Three words name what it plays, in code and documents alike:

- **audio** is everything: the engine, its service and backend, and the
  speakers' channel mask, pause and telemetry;
- **music** is what the sequencer plays: patterns (beats, melodies, basses and
  fills) on the music bus, arranged by the conductor;
- **sfx**, a sound effect, is a sound played on a trigger outside the music, on
  the sfx bus.

A **sound** is the synthesized one-shot both draw on: an sfx plays one, and so
does each drum of the music's kit (library
[§5](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#5-sounds-and-sound-effects),
[§7](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#7-music-sequencer)).

## 1. Layered design

```mermaid
flowchart TD
    Events["game events and APM"] --> Systems["AudioSystem and MusicSystem"]
    Systems --> Engine["lixenwraith/audio AudioEngine"]
    Engine --> Mixer["single mixer goroutine"]
    Mixer --> PCM["44.1 kHz stereo PCM"]
    PCM --> Backend["host process, OSS, WAV, speakers, or null"]
```

- `internal/service.AudioService` configures, constructs, starts and stops the
  engine and contributes it as a capability. It parses the embedded bank once a
  process, each engine taking copies, and reads a root's bank documents over it
  (§3). Every sound's takes render over the machine's processors into the
  process's keep (library [§5](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#5-sounds-and-sound-effects)):
  - `app.Run` begins that first (`PrepareAudio`), beside a scenario link's fetch
    and the world's build, and every engine of the process starts on the keep.
  - The engine renders behind its start (`RenderBehind`), taking what the keep
    holds. Its sounds are in once that is done (`Ready`). Until then an sfx is
    silent, and music asked for waits and fades in with them.
  - The start screen shows the render's share (`SoundsRendered`) as a launch step
    under its button. A press before the sounds are in starts the first game once
    they are ([Multi-platform §8](multi-platform.md#8-adding-another-renderer-or-android-host)).
  - In tmux, 120x40 and 256 colors, on four cores (medians of seven), from exec:
    - idle: the logo shows at 0.11 s, the button at 0.24 s and the sounds are in
      at 0.45 s, where the start screen showed at 0.74 s;
    - beside eight busy loops: 0.17 s, 0.34 s and 0.82 s, from 1.13 s.
  - The page's program starts at its press, and its one thread renders the
    sounds as before: the first frame comes 3.49 s after the press, from 3.34 s,
    in headless Chromium on the same machine (medians of seven), the sounds'
    percent showing from 1.1 s.
  - The kit renders without its ride and the ride's bell (§3). Read again in
    that shape, the sounds are in at 0.15 s idle and 0.25 s beside the loops,
    from 0.19 s and 0.30 s with the two rendered, and 0.19 s and 0.39 s on audio
    v0.68.1, an idle reading falling on the mixer's period. The page's program
    under Node, in a stand-in for its Worker
    ([Development §13](development.md#the-browser-under-playwright)), draws its
    first frame 0.70 s after the press, from 0.83 s with the two and 1.15 s on
    v0.68.1: 0.26 s of that renders the takes and 0.2 s parses the bank
    ([todo](todo.md#parse-the-banks-music-behind-the-pages-start)).
- `internal/system.AudioSystem` plays requested sfx, holds requested drones,
  applies mute and pause, and publishes audio telemetry.
- `internal/system.MusicSystem` maps APM and explicit music events to tempo,
  intensity, harmony and patterns.
- `audio.AudioEngine` is the thread-safe control surface: the sound and pattern
  registries and the backend's lifecycle and failover.
- `audio.Mixer` owns every live voice and the sequencer, and renders the output
  buffers.
- The backend consumes signed 16-bit little-endian stereo frames.

The engine carries no ECS or APM concept. The app injects its sfx levels and
sound shapes, and `MusicSystem` interprets the game's five-second APM signal.

Runtime mode and build capability select whether this layer exists. In a full
build, `ModePlay`, `ModeReplay` and `ModeScript` register the audio service;
`ModeHeadless` and `ModeServer` do not. `vif_noaudio` and `vif_headless` omit the
service, engine resource, full audio systems, and the root `audio` package;
lightweight null systems still consume local audio events and publish audio as
unavailable, preserving telemetry and system controls. The browser build keeps
them all and streams to the page as a host's speakers (below, [platforms
§8](multi-platform.md#8-adding-another-renderer-or-android-host)). Event
payloads carry audio identifiers from the dependency-free `audio/model`
package, which every build compiles. Replay rebuilds simulation from recorded
events, including sound requests; the journal carries no mute state, so
`-mute`, `-ab` and `-mw` are the viewer's. The viewer's pause holds the mixer,
as the game's pause does, and so do a seek and the end of the stream. A copy
that takes over to go back keeps the speakers and the conductor's state, since
the engine does not rewind (`system.HandOverAudio`).

What vif sets of the engine:

- **Buffer.** `vif.toml` `[audio] buffer_ms`, 10–200 in steps of 10, is the
  mixer period (`AudioConfig.Buffer`), 50 ms when unset (library
  [§2](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#2-stream-contract)).
- **Backend.** `-ab <name>`, long form `-audio-backend <name>`, opens the one
  of the build's own speakers it names (`pulse`, `alsa`, `wasapi`) alone, or
  restricts selection to one backend (`ForceBackend`), `null` and
  `wav:path/to/out.wav` among them (library
  [§3](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#3-backend-detection-and-failover)). `-mw[=DIR]`
  (`-music-wav`, `paths.music`) records the music bus (`RecordMusic`) to
  `vif-mus-<stamp>.wav` in the state root's `music/` directory, a sibling of
  `log/` ([layout §5](filesystem-layout.md#5-logs-journals-and-runtime-output));
  `-ab null -mw` records on a machine with no device. Every run that presents
  records, and says where a malformed document fell back to the embedded bank
  (`App.audioStarted`): a played run, a replay, a watched script or bot. A run
  with no audio service refuses `-mw` as it does `-ab`. If no backend survives,
  at the start or after a failover, the log says why and the service keeps the
  silent engine: gameplay continues, sound requests become no-ops with rejection
  telemetry, and absence of a device is not an application-start failure.
- **Speakers.** A host that has its own hands them over as `app.Host.Audio`
  beside the run's `Config`, the engine's `Sink`, which a scenario change plays on
  through: Android's is its `AudioTrack`; the browser's posts each buffer that
  sounds to the page, which plays it through an AudioWorklet; a native build's
  are its own, tried in turn as a presenting run starts: a stream on PulseAudio
  or on PipeWire's pulse server, on Linux the sound card through the kernel, and
  on Windows a shared WASAPI stream on the default output device ([platforms
  §8](multi-platform.md#8-adding-another-renderer-or-android-host)). A sink
  stands in for detection, so a native build's speakers open their output again
  by themselves when it is lost.
- **Telemetry.** Played and dropped totals and rejection categories are surfaced
  through the game status registry.
- **Sfx.** A scenario requests an sfx by its sound's name, `EventSoundRequest {
  sound = "chime" }`, or gives a button one, and `AudioSystem` resolves the name
  as it plays; startup checks no such name, so a mistyped one is silent
  and counts only as a bad-ID rejection. The sfx volume is the player's `[play]
  sfx_volume`. `pitch` moves any sound that many semitones, and `placed = true`
  sounds it from its cell `x`, `y` as the cursor this instance drives hears it
  (`AudioSystem.placement`, the library's `PlayAt`): panned by its column against
  half the view's width, quieter with distance to 18 dB down at the view's corner,
  and low-passed as it lies below the cursor, the deeper the duller, since stereo
  has no ahead and behind. With `bearing = true` it is heard from the way to its
  cell alone, however far: whole to the side it lies straight to, in the middle
  straight above or below, as dull straight below as a placed sound gets, and no
  quieter.
- **Drones.** A sound that lasts while something is so is held, not played: its
  holder pushes `EventDroneRequest { sound, slot, level, pan, pitch }` every tick
  it should sound, and `AudioSystem` gives the engine's drone slot (library
  [§5](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#5-sounds-and-sound-effects))
  each request that moved, at that level of the sound's own under the sfx
  volume. A slot nobody asks for again within `parameter.DroneLeaseTicks` (4),
  or asked for at no level, is let go, as every slot is by a new game, so a
  drone ends with whatever held it: a system switched off, a region left, a
  world replaced. The engine glides each change over a few tenths of a second,
  silences drones under the sfx mute and holds them through a pause. A request
  with `placed`, `x` and `y` is heard from that cell as a placed sound is, whatever
  its `pan`, and of those asking for one slot on a tick the one heard loudest
  holds it: a species' program asks so from where its body stands with its `Drone`
  verb ([FSM reference](fsm-reference.md#behavior-programs)), as `shadows`'
  beholder holds the `hum` while it sees a cursor. Go's slots
  are named in `parameter` (`DroneGoldHum`, `DroneGoldResonance`) and a
  scenario's own start at `DroneScenario`, asked for from a state's `on_update`.
  The two shipped sound together while a cursor picks gold up
  ([Gameplay §6](gameplay.md#gold-sequences)): the bank's looped `hum`, and the
  `resonance` that beats with it. Two sounds that trade places share no partial,
  or the one coming in can cancel the one going out for as long as they cross.
- **Mute.** `Ctrl-S` cycles the composed audio mask through silence, sfx only,
  music only, and both. Every build starts with both on, as the embedded
  `vif.toml`'s `[play]` says, until the player's own settings say otherwise;
  `-mute` starts a run muted. Each change is written back for the next run.
  `EventAudioMuteToggle` cycles, flips or sets channels from a key, a system or
  the configuration menu, and `EventAudioMuteChanged` announces the mask
  applied. The menu's switches read the player's preference
  (`Resource.AudioPref`) and set it whole: the mask the status bar shows is what
  sounds, which waits on the mixer to start the music and, under a pause, on the
  next tick to report it. The game leaves every slot and track sounding.
- **Volumes.** `[play] sfx_volume` scales every sound effect (0.5 by default) and
  `music_volume` the sequencer (1, its full level), each a 5% step of its Audio
  row; the engine takes the music's but reports none, so the run keeps the level
  it set (`AudioResource.Music`). The binaural bed has a volume of its own.
- **Binaural beat.** `[play] binaural` lays the engine's binaural bed under the
  music (library
  [§6](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#6-mixer-buses-mute-and-pause),
  `SetBinaural`): a soft tone a little apart in each ear, which headphones give
  as a beat. `off`, the default, is the stream as it is without one, byte for
  byte; `fixed` plays the beat of `binaural_preset`, a row of
  `parameter.BinauralPresets` (`relax` 10 Hz, `focus` 15, `hyper` 25);
  `dynamic` follows the conductor's tempo (§2). Its loudness is
  `binaural_volume`, a share of `parameter.BinauralLevelMost` (0.2 of full
  scale, about the music's own loudness): at the default 0.5 the bed stands
  above the music in its auditory band in nine 100 ms frames of ten in every
  tier, and a level of 0.03 in half of them. Its tone sits on
  `binaural_pitch`, a note from B1 to B5 (`parameter.BinauralPitchLowest` and
  `Highest`, the notes within the engine's 60 Hz to 1 kHz), E3 by default, and a
  dynamic beat spans `binaural_slowest` to `binaural_fastest`, 7 to 27 Hz by
  default, each from 1 to 40 (§2). The Audio rows Binaural beat, Beat preset,
  Beat volume (5% a step), Beat pitch (a semitone a step), Slowest beat and
  Fastest beat (1 Hz a step) and `:binaural [off|fixed|dynamic] [preset]
  [volume%] [note] [slowest-fastest]` set it through
  `EventMusicBinauralRequest`, pushed as the mute is, this machine's own: the
  journal carries none, so a replay plays its viewer's setting, a dynamic one
  following the replayed pace, and each change is written back for the next
  run. The bed has no channel of its own: it sounds while the music does,
  under the music's bit of the mask and the `music` system's gate, so a
  scenario that plays no music plays no bed, and an sfx does not duck it;
  `-mw` records it with the music, in stereo. Through speakers both ears hear
  both tones and the beat is fainter, and a phone's one speaker loses it.
- **Pause.** The game's pause is the engine's (library
  [§6](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#6-mixer-buses-mute-and-pause)), applied even if
  `AudioSystem` is disabled, and a run that ends fades the same way before the
  engine stops. Muted, `MusicSystem` sends only what outlasts the mute
  (patterns, tempo): a start or a note waits for the unmute, and an unmute does
  not restart music the run stopped.
- **Disabled systems.** Disabling `audio` gates both channels; disabling `music`
  gates music alone. Mute keys still update the user's preference, but cannot
  open a disabled channel. Re-enabling restores that preference. The status bar
  reports effective playback, including a stopped sequencer or unavailable
  backend. Pause and telemetry remain connected while disabled, and
  startup/reset waits for scenario gates to settle.

## 2. Adaptive game conductor

`MusicSystem` is the conductor. Once per game update it observes five-second
music APM and maps it to an intensity tier: Calm below 60, Normal from 60,
Elevated from 140, Intense from 220 and Peak from 300.

The target tempo is `100 + 100·√(APM/480)` BPM: 100 at rest, 135 at 60 APM, 150
at 120, 168 at 220, 179 at 300, and the engine's 200 maximum only at the 480
ceiling, which a pointer alone (four gestures a second, 171 BPM) cannot reach. The
conductor slews rather than jumping (12 BPM/s upward, 6 downward), ignores
changes smaller than three BPM until the slew settles on its target, and the
sequencer applies each on the next beat.

The tier follows the APM under hysteresis (`parameter.TierTracker`): it holds
four seconds after any change before rising, then goes straight to the APM's
tier; it falls one tier at a time, each after the APM has sat 30 under the
tier's floor for five seconds. A burst reaches its tier in one or two swaps
instead of one a bar, and a lull steps down over a phrase or two instead of
collapsing inside the five-second window. A tier change draws from the current
group under quantization/crossfade/reveal policy (library
[§7](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#7-music-sequencer)), and a slot already sounding
its draw keeps playing. The conductor seeds the sequencer from the run's own
music stream, so each run draws its own pools. The `music.*` status group (the
telemetry HUD's music card, and the periodic stat log) names the group, tier,
requested tempo and the pattern in each slot, and reads `-` (tempo 0) while
music is muted, stopped or disabled.

The conductor also keeps the binaural bed (§1) at what the player's setting
asks, sending the engine its target whenever that moves. The carrier is the
player's note as set under the conductor's own E, moved by the nearest interval
to the key the music is in (`parameter.BinauralCarrier`: E3, 165 Hz, under E,
A3 under A), so it stays consonant with the harmony and glides on a key change.
A fixed bed beats at its preset's rate. A dynamic one rises straight with the
tempo from the player's slowest beat at 100 BPM to their fastest at 200
(`parameter.BinauralBeat`: 7 to 27 Hz as shipped, 14 at the normal tier's 135),
and moves at most 0.5 Hz a second (`BinauralGlide`), so it trails a burst's
tempo rather than jumping with it; a bed that starts dynamic starts on the
tempo's beat. It counts no whole beats to one of the music's, as the eight to
one it replaced did: no one count spans 7 to 27 Hz over 100 to 200 BPM. `music.binaural` on the
music card names the mode and the beat, as `fixed 15.0 Hz`.

Explicit music events can start/stop, set patterns, play a melody note, change
intensity, tempo, seed, swing, or harmony. A manually held intensity can later
be released so APM control resumes. APM policy stays under `internal/parameter`
and `internal/system`, leaving the engine reusable.

## 3. The bank, and authored music and sound overrides

The bank is what vif ships to play: its sound effects and its music, `sfx.toml`
and `music.toml` in `internal/asset/audio/bank`, embedded (`asset.AudioBank`).
They play on the audio module's instruments, the drum kit and the five tonal
voices (its `bank` package, `bank.Sounds`), which register after the sound
effects; the three are handed to the engine as `BaseSounds`, `BaseVoices` and
`BasePatterns`. The kit comes without its ride and the ride's bell
(`internal/service` `leftOut`), a quarter of a start's render, so a hit on either
is silent and the crash is the music's cymbal: a pattern that needs one of the
two takes its name off that list. No other module embeds or imports vif's bank.
It is shaped by hand: nothing trained or fitted is written into it.

An install copies the two documents to a root's `audio/bank/`
([layout §4](filesystem-layout.md#4-installation)), and a run reads each one it
finds, in the first root holding it, over the binary's by name: an entry takes
the place of the binary's of its name and keeps its place in the registry, a new
name joins, and what the file lacks is still the binary's, so every sound the
game names resolves whatever a file holds. A bank edited in a root plays the next
run. A root's copy left by an older install sounds over a newer binary until the
next install replaces it, and an edit to the checkout's bank is heard once it is
installed, or where no root holds a copy. A bank document's patterns name the
library's own instruments, the kit and the five tonal ones, since they are read
before a voice registers; a pattern on a voice of another name is
`audio/music.toml`'s. An instrument is no bank document's to retune: it
registers again after a root's bank, and `audio/sounds.toml` retunes it by name.

Over the bank, the service receives optional files resolved through the common
config-root hierarchy:

- `sounds.toml` supplies sound and voice definitions and name-based overrides;
- `music.toml` supplies pattern definitions.

The categorized locations are `audio/sounds.toml` and `audio/music.toml`.
`-config-sounds` and `-config-music` are strict individual overrides. See
[External filesystem layout](filesystem-layout.md).

An invalid definition on disk, a bank document's or a player's, leaves the
binary's in place; a document that does not parse or names an unknown key is
ignored whole. A `sounds.toml` or a bank's sound document may `include` files
inside its own directory, which the game, `-check` and stapes (formerly soundlab)
resolve alike, so a file stapes saves with its includes is what play loads.
Play reports the first line of what did not load on the status bar; `vif -check`
checks the bank's documents, then music, then sounds, before startup and stops at
the first document that fails, listing every invalid definition in it.

Every audio document may define `[macros]` and invoke them ([TOML
macros](toml-macros.md)); the bank writes each drum lane and note line through
one. Its `music.toml` and `sfx.toml` are kept as a save writes them, so that a
save of one, stapes' included, moves only what was edited: `go test
./internal/asset -resave` writes them so after a hand edit. `melody_gen` reserves
its fixed ID in code and takes its placement from the bank; the generator
rewrites its last track. Group pools are fixed at `Start`. Later same-name
registrations replace a definition while preserving its runtime ID, which allows
live tooling to update a playing registry.

The bank's music is written to the draw the conductor makes of it (library
[§7](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#7-music-sequencer)):

- a pattern is a phrase of two or four bars whose last bar turns it round, a
  ghost, a run or a glide into the one; only `beat_basic`, the generated
  lead's bed, the scripted drop and the fills are a bar;
- a melody pattern holds one line, its first track, and a higher rung of its
  ladder adds under it, in the order a reveal brings them in, a pad and at most
  one figure, quiet and an octave below the line, or a second voice on the
  line's own notes: nothing else moves in the line's register, where it would
  read as a second melody over the first (`melody_gen`'s line is its last
  track, the one the generator writes);
- a fill is drums alone: the melody rests under a fill only when the downbeat
  moves it, so a pitched fill would sound over it the rest of the time;
- a chord's root lifts a chord-following line a sixth on the VI, so a line
  above the bass writes its third and fourth bars an octave down and the pads
  invert there, the bass alone taking the roots: right while a four-bar
  pattern and the progression count bars together, as they do from a start;
- a snare, clap or kick fill plays between the steps the beat's own kick and
  backbeat land on, or ghosts them, and a hat ghosts the step its pattern's
  backbeat takes;
- the drums' norms and the voices' levels leave the mix its headroom: every
  rhythm, melody and bass a group's pools hold at a tier, played together and
  under each of the tier's fills at seed 1, peaks under the limiter's ceiling
  (-0.9 dBFS), the loudest at -1.4, and a group held at each tier in turn is
  louder at every step from calm to peak.

## 4. Stapes

Stapes is the authoring environment over the same engine: a module of its own,
`lixenwraith/stapes`, which vif does not import and which imports nothing of vif.
It takes the instruments from the audio module, as vif does, reads the bank as
files, the ones an install put in the user root's `audio/bank/` (§3), and opens
that root's `audio/` overrides as its documents, so what it saves there the game
plays next run; its settings and the rip's parameters
and model live in a root of its own. [Its design](https://github.com/lixenwraith/stapes/blob/main/doc/stapes.md) covers its verbs and files, [its
README](https://github.com/lixenwraith/stapes) its commands and keys, and [Rip
design](https://github.com/lixenwraith/stapes/blob/main/doc/rip-design.md) where the rip is going.

What the rip gained in November reaches the game through the library: a step
may glide (`bend`, the semitones its pitch reaches by its end), which the
sequencer plays and the MIDI files carry.

## 5. Extension checklist

For a new sound effect:

1. author and validate it as the [library's
   checklist](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#10-extension-checklist) says, in the
   bank (`internal/asset/audio/bank/sfx.toml`, which `internal/asset`'s tests
   render) or a tested override document;
2. for an sfx Go emits, name its sound in `parameter` (`SoundCoin` and its like)
   and add its row to the game's sfx table (`sfxTable`) with its level and shape,
   whose names startup checks against the bank (`CheckSfx`); an sfx only
   configuration names needs neither;
3. emit `EventSoundRequest` with that name from the mechanic rather than calling
   the engine from arbitrary systems.

For a sound to hold, author it with `loop` (no envelope, every rate fitting its
duration a whole number of times), add its row, its name and a drone slot in
`parameter`, and push `EventDroneRequest` naming it each
tick from the system that knows it should sound.

For a new instrument, author a `[[voice]]` in the audio module's
`bank/voices.toml` or in a user `sounds.toml` and name it in a pattern's track;
stapes auditions it with `note` and its keys.

For music, keep new APM/campaign decisions in `MusicSystem` or configuration
events and keep the sequencer unaware of gameplay concepts.

## 6. Source map

- The engine and its instruments: the `lixenwraith/audio` module, its README and
  its own source map (library
  [§11](https://github.com/lixenwraith/audio/blob/main/doc/audio.md#11-source-map))
- The bank: `internal/asset/audio/bank`, embedded by `internal/asset/asset.go`
  and held by `bank_test.go`; found on disk by `internal/resource/resolve.go`
  (`Audio`)
- Game service: `internal/service/adapter_audio.go`
- The build's own speakers: `cmd/vif/speakers.go`, which tries `pulse.go`, then
  `alsa.go`, and on Windows `wasapi.go` with its stand-in device in
  `wasapi_test.go`
- Game event adapters: `internal/system/audio.go`, `music.go`; `speakers.go`
  holds the mask both publish and the handover; `audio_none.go` the null systems
- Mode and build selection, replay default: `internal/app/internal/config`,
  `internal/app/audio.go`, `audio_none.go`, `play.go`
- Game policy: `internal/parameter/audio.go` (the channel mask, the binaural
  bed's setting, modes, presets, pitches and top level), `music.go` (the conductor's curves, the
  bed's carrier and dynamic beat), `sfx.go`, `sfx_audio.go`
- Authoring tool: the `lixenwraith/stapes` module (§4), with its command
  `cmd/stapes`, the rip's trainer `tool/rip-train` and its documents in `doc/`
