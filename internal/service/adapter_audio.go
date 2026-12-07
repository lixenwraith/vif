//go:build !vif_headless && !vif_noaudio

package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/vlog"
)

type AudioService struct {
	audioEngine *audio.AudioEngine

	sfx, music  bool                      // the channels open at start
	sfxVolume   float64                   // the sfx volume at start
	bed         parameter.BinauralSetting // the binaural bed at start
	initBackend string
	initBuffer  time.Duration
	src         AudioSource
	bankErr     error          // what a bank document on disk held that did not load
	sink        io.WriteCloser // the host's speakers; nil finds a backend by name
}

func NewAudioService(sfx, music bool, sfxVolume float64, bed parameter.BinauralSetting, forceBackend string, buffer time.Duration, src AudioSource, sink io.WriteCloser) *AudioService {
	return &AudioService{
		sfx:         sfx,
		music:       music,
		sfxVolume:   sfxVolume,
		bed:         bed,
		initBackend: forceBackend,
		initBuffer:  buffer,
		src:         src,
		sink:        sink,
	}
}

// shipped holds the embedded bank's sounds, voices and patterns, parsed once a
// process; a pattern it drops is a broken build
var shipped = sync.OnceValues(func() (*audio.AudioConfig, error) {
	bank := asset.AudioBank()
	sounds, err := audio.LoadSoundsFS(bank, asset.BankSounds...)
	if err != nil {
		return nil, fmt.Errorf("built-in sounds: %w", err)
	}
	patterns, err := loadPatterns(bank, asset.BankMusic)
	if err != nil {
		return nil, fmt.Errorf("built-in patterns: %w", err)
	}
	return &audio.AudioConfig{BaseSounds: sounds.Sound, BaseVoices: sounds.Voice, BasePatterns: patterns}, nil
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
// new name joins. What does not load is returned, and leaves the binary's standing.
func (src AudioSource) layBank(config *audio.AudioConfig) error {
	var errs []error
	for _, p := range src.BankSounds {
		f, err := audio.LoadSoundsFS(os.DirFS(filepath.Dir(p)), filepath.Base(p))
		if err != nil {
			errs = append(errs, fmt.Errorf("bank %s: %w", p, err))
		}
		if f != nil {
			config.BaseSounds = append(config.BaseSounds, f.Sound...)
			config.BaseVoices = append(config.BaseVoices, f.Voice...)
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

func (s *AudioService) Init() error {
	config := audio.DefaultAudioConfig()
	config.Enabled = s.sfx || s.music
	config.SfxVolume = s.sfxVolume
	config.ForceBackend = s.initBackend
	config.Buffer = s.initBuffer
	config.Sink = s.sink

	// The game's sfx mix, injected so the audio module stays free of it
	config.SfxLevels = parameter.SfxLevels
	config.SoundShapes = parameter.SfxShapes

	// The engine ships no specs, voices or authored patterns: the bank holds the ones
	// vif ships. An engine keeps and rewrites what it registers, so each takes copies.
	base, err := shipped()
	if err != nil {
		return err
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
	s.bankErr = s.src.layBank(config)

	if s.src.MusicPath != "" {
		data, err := os.ReadFile(s.src.MusicPath)
		if err != nil {
			return fmt.Errorf("audio music %s: %w", s.src.MusicPath, err)
		}
		config.PatternTOML = data
	}
	if p := s.src.SoundPath; p != "" {
		// Includes resolve inside the document's directory, as stapes' do
		config.SoundFS, config.SoundFile = os.DirFS(filepath.Dir(p)), filepath.Base(p)
	}

	eng, err := audio.NewAudioEngine(config)
	if err != nil {
		return fmt.Errorf("audio: %w", err) // a configuration the player wrote
	}
	eng.SetSfxMuted(!s.sfx)
	eng.SetMusicMuted(!s.music)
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

	// Registration, freeze and preload completed inside audioEngine.Start, on the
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
}
