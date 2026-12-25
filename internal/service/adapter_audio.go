//go:build !vif_headless && !vif_noaudio

package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/audio/bank"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/vlog"
)

type AudioService struct {
	audioEngine *audio.AudioEngine

	sfx, music  bool                      // the channels open at start
	sfxVolume   float64                   // the sfx volume at start
	musicVolume float64                   // the music volume at start
	bed         parameter.BinauralSetting // the binaural bed at start
	initBackend string
	initBuffer  time.Duration
	src         AudioSource
	bankErr     error          // what a bank document on disk held that did not load
	sink        io.WriteCloser // the host's speakers; nil finds a backend by name
}

func NewAudioService(sfx, music bool, sfxVolume, musicVolume float64, bed parameter.BinauralSetting, forceBackend string, buffer time.Duration, src AudioSource, sink io.WriteCloser) *AudioService {
	return &AudioService{
		sfx:         sfx,
		music:       music,
		sfxVolume:   sfxVolume,
		musicVolume: musicVolume,
		bed:         bed,
		initBackend: forceBackend,
		initBuffer:  buffer,
		src:         src,
		sink:        sink,
	}
}

// leftOut names the kit's drums the game neither renders nor plays: the ride and its
// bell, a quarter of a start's render for hits no pattern of the bank makes. The crash
// is the music's cymbal.
var leftOut = []string{"ride", "ridebell"}

// instruments holds the audio module's tonal voices and its drum kit but leftOut,
// parsed once a process
var instruments = sync.OnceValues(func() (*audio.SoundSpecFile, error) { return bank.Sounds(leftOut...) })

// shipped holds what the binary plays, parsed once a process: the embedded bank's
// sound effects, the instruments after them, and the bank's patterns; a pattern it
// drops is a broken build
var shipped = sync.OnceValues(func() (*audio.AudioConfig, error) {
	files := asset.AudioBank()
	sounds, err := audio.LoadSoundsFS(files, asset.BankSounds)
	if err != nil {
		return nil, fmt.Errorf("built-in sounds: %w", err)
	}
	played, err := instruments()
	if err != nil {
		return nil, fmt.Errorf("built-in instruments: %w", err)
	}
	patterns, err := loadPatterns(files, asset.BankMusic)
	if err != nil {
		return nil, fmt.Errorf("built-in patterns: %w", err)
	}
	return &audio.AudioConfig{
		BaseSounds:   append(sounds.Sound, played.Sound...),
		BaseVoices:   append(sounds.Voice, played.Voice...),
		BasePatterns: patterns,
	}, nil
})

func loadPatterns(files fs.FS, name string) ([]*audio.Pattern, error) {
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return nil, err
	}
	return audio.LoadPatternsTOML(data)
}

// layBank appends the bank documents found on disk to the binary's: the engine
// registers by name, so an entry takes the place of the binary's of its name and a
// new name joins. The instruments follow once more, in place, so none is a bank
// document's to retune. What does not load is returned, the binary's standing.
func (src AudioSource) layBank(config *audio.AudioConfig) error {
	var errs []error
	if p := src.BankSounds; p != "" {
		f, err := audio.LoadSoundsFS(os.DirFS(filepath.Dir(p)), filepath.Base(p))
		if err != nil {
			errs = append(errs, fmt.Errorf("bank %s: %w", p, err))
		}
		if played, _ := instruments(); f != nil && played != nil {
			config.BaseSounds = append(config.BaseSounds, f.Sound...)
			config.BaseVoices = append(config.BaseVoices, f.Voice...)
			for _, d := range played.Sound {
				config.BaseSounds = append(config.BaseSounds, d.Clone())
			}
			for _, v := range played.Voice {
				config.BaseVoices = append(config.BaseVoices, v.Clone())
			}
		}
	}
	if p := src.BankMusic; p != "" {
		patterns, err := loadPatterns(os.DirFS(filepath.Dir(p)), filepath.Base(p))
		if err != nil {
			errs = append(errs, fmt.Errorf("bank %s: %w", p, err))
		}
		config.BasePatterns = append(config.BasePatterns, patterns...)
	}
	return errors.Join(errs...)
}

func (s *AudioService) Name() string           { return "audio" }
func (s *AudioService) Dependencies() []string { return nil }

// renders keeps the sounds' takes for the process: an engine starts on those an
// earlier one rendered, or PrepareAudio began, rather than rendering them again
var renders audio.Renders

// prepared is the render PrepareAudio began, nil before one
var prepared atomic.Pointer[audio.Rendering]

// PrepareAudio begins rendering, into the process's keep, the sounds an audio service
// on src starts on, so a launch renders them beside its scenario's fetch and its
// world's build. What does not load is the service's to report.
func PrepareAudio(src AudioSource) {
	config := &audio.AudioConfig{}
	if _, err := src.lay(config); err == nil {
		prepared.Store(renders.Prepare(config))
	}
}

// SoundsRendered is how far the sounds PrepareAudio began have rendered, from 0 to 1,
// and whether they still render: false once they all have, or where none began
func SoundsRendered() (float64, bool) {
	g := prepared.Load()
	if g == nil {
		return 1, false
	}
	select {
	case <-g.Done():
		return 1, false
	default:
		return g.Rendered(), true
	}
}

// lay sets what an engine plays on config: the game's sfx mix, the binary's bank,
// the bank documents on disk over it and the player's own documents. What a bank
// document held that did not load is returned first, the binary's standing.
func (src AudioSource) lay(config *audio.AudioConfig) (bankErr, err error) {
	// The game's sfx mix, injected so the audio module stays free of it
	config.SfxLevels = parameter.SfxLevels
	config.SoundShapes = parameter.SfxShapes

	// The engine ships no specs, voices or authored patterns: its bank package holds the
	// instruments and vif's the rest. An engine keeps and rewrites what it registers, so
	// each takes copies.
	base, err := shipped()
	if err != nil {
		return nil, err
	}
	for _, d := range base.BaseSounds {
		config.BaseSounds = append(config.BaseSounds, d.Clone())
	}
	for _, d := range base.BaseVoices {
		config.BaseVoices = append(config.BaseVoices, d.Clone())
	}
	for _, p := range base.BasePatterns {
		config.BasePatterns = append(config.BasePatterns, p.Clone())
	}
	bankErr = src.layBank(config)

	if src.MusicPath != "" {
		data, err := os.ReadFile(src.MusicPath)
		if err != nil {
			return bankErr, fmt.Errorf("audio music %s: %w", src.MusicPath, err)
		}
		config.PatternTOML = data
	}
	if p := src.SoundPath; p != "" {
		// Includes resolve inside the document's directory, as stapes' do
		config.SoundFS, config.SoundFile = os.DirFS(filepath.Dir(p)), filepath.Base(p)
	}
	return bankErr, nil
}

func (s *AudioService) Init() error {
	config := audio.DefaultAudioConfig()
	config.Enabled = s.sfx || s.music
	config.SfxVolume = s.sfxVolume
	config.ForceBackend = s.initBackend
	config.Buffer = s.initBuffer
	config.Sink = s.sink
	// The sounds render behind Start, into the process's keep
	config.Renders, config.RenderBehind = &renders, true
	var err error
	if s.bankErr, err = s.src.lay(config); err != nil {
		return err
	}

	eng, err := audio.NewAudioEngine(config)
	if err != nil {
		return fmt.Errorf("audio: %w", err) // a configuration the player wrote
	}
	eng.SetSfxMuted(!s.sfx)
	eng.SetMusicMuted(!s.music)
	eng.SetMusicVolume(s.musicVolume)
	s.audioEngine = eng
	return nil
}

func (s *AudioService) Start() error {
	if s.audioEngine == nil {
		return nil // Sfx stays SoundNone: every Play is a no-op
	}

	// No backend is a degradation, not a failure: the engine has latched silent
	// mode, Play is a no-op, and the AudioResource bound in Contribute stays
	// valid. Only a broken subsystem (built-in sound registry) aborts startup.
	if err := s.audioEngine.Start(); errors.Is(err, audio.ErrNoAudioBackend) {
		vlog.Warn("app", "msg", "audio silent", "error", err.Error())
	} else if err != nil {
		return err
	}

	// Registration and freeze completed inside audioEngine.Start, on the
	// ErrNoAudioBackend path too, so the table resolves whether or not a device was
	// found, and Hub.StartAll precedes the first tick, so no sound was requested yet.
	// Fatal by design: a missing name means sfxTable and the shipped bank
	// disagree, and every Play of it would be a bad-ID rejection.
	if err := parameter.ResolveSfx(); err != nil {
		return fmt.Errorf("audio service: %w", err)
	}

	return nil
}

func (s *AudioService) Stop() error {
	if s.audioEngine != nil {
		s.audioEngine.FadeOut()
		s.audioEngine.Stop()
	}
	return nil
}

func (s *AudioService) Contribute(r *engine.Resource) {
	if s.audioEngine == nil {
		return
	}
	r.Audio = &engine.AudioResource{Engine: s.audioEngine, BankError: s.bankErr}
	bed := s.bed
	r.Audio.Bed.Store(&bed)
	r.Audio.Music.Store(math.Float64bits(s.musicVolume))
}
