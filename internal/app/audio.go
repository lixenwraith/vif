//go:build !vif_headless && !vif_noaudio

package app

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/service"
	"github.com/lixenwraith/vif/internal/vlog"
)

func (a *App) initAudioService() error {
	if !a.cfg.Mode.Audio() || a.cfg.wiring.borrow != nil {
		return nil
	}
	src, err := resource.Audio(a.cfg.Resources)
	if err != nil {
		return err
	}
	p := a.cfg.Play
	// a [play] no settings file checked, as a test's, starts with no bed
	mode := max(slices.Index(parameter.BinauralModeNames[:], p.Binaural), 0)
	preset := max(slices.Index(parameter.BinauralPresetNames(), p.BinauralPreset), 0)
	pitch, _ := parameter.ParseNote(p.BinauralPitch)
	bed := parameter.BinauralSetting{Mode: parameter.BinauralMode(mode), Preset: parameter.BinauralPreset(preset),
		Volume: volumePercent(p.BinauralVolume), Pitch: uint8(pitch), Slowest: uint8(p.BinauralSlowest), Fastest: uint8(p.BinauralFastest)}
	return a.hub.Register(service.NewAudioService(p.Sfx, p.Music, p.SfxVolume, p.MusicVolume, bed, a.cfg.AudioBackend, a.cfg.AudioBuffer, src, a.cfg.host.Audio))
}

// audioPlay reads the channels, their volumes and the binaural bed as the player
// left them
func (a *App) audioPlay(p *paths.Play) {
	r := a.world.Resources.Audio
	if r == nil || r.Engine == nil {
		return
	}
	pref := uint8(r.Pref.Load())
	p.Sfx, p.Music = pref&parameter.AudioChanSfx != 0, pref&parameter.AudioChanMusic != 0
	p.SfxVolume, p.MusicVolume = r.Engine.SfxVolume(), a.world.Resources.MusicVolume()
	bed := a.world.Resources.Binaural()
	p.Binaural, p.BinauralPreset = parameter.BinauralModeNames[bed.Mode], parameter.BinauralPresets[bed.Preset].Name
	// a volume written finer than a percent, or a note spelled with a flat, stays as
	// written until the player moves it
	if volumePercent(p.BinauralVolume) != bed.Volume {
		p.BinauralVolume = float64(bed.Volume) / 100
	}
	if pitch, _ := parameter.ParseNote(p.BinauralPitch); pitch != int(bed.Pitch) {
		p.BinauralPitch = parameter.NoteName(int(bed.Pitch))
	}
	p.BinauralSlowest, p.BinauralFastest = int(bed.Slowest), int(bed.Fastest)
}

// volumePercent is a volume from 0 to 1 as the binaural bed holds it
func volumePercent(volume float64) uint8 {
	return uint8(math.Round(volume * 100))
}

// prepareAudio begins rendering the sounds the launch's run starts on, beside its
// scenario's fetch and its world's build; a source that does not resolve is the
// run's to report
func prepareAudio(c Config) {
	if !c.Mode.Audio() {
		return
	}
	if src, err := resource.Audio(c.Resources); err == nil {
		service.PrepareAudio(src)
	}
}

// launchSounds is how far the sounds the launch began have rendered, from 0 to 1,
// and whether they still render
func launchSounds() (float64, bool) { return service.SoundsRendered() }

// audioStarted follows the services' start in every run that presents: what a
// played run is told and records, a replay and a watched script or bot are too.
func (a *App) audioStarted() {
	if r := a.world.Resources.Audio; r != nil && r.Engine != nil {
		a.sounds = r.Engine.Ready()
	}
	a.reportAudioSpec()
	a.recordMusic()
}

// reportAudioSpec says in play that a malformed document on disk, the bank's or the
// player's sounds.toml or music.toml, fell back to the embedded bank, which otherwise
// only -check reports. Fallback stays non-fatal.
func (a *App) reportAudioSpec() {
	r := a.world.Resources.Audio
	if r == nil || r.Engine == nil {
		return
	}
	err := errors.Join(r.BankError, r.Engine.SpecError())
	if err == nil {
		return
	}
	first, _, _ := strings.Cut(err.Error(), "\n")
	a.ctx.SetStatusMessage("Audio config: "+first+" (built-in used; -check lists all)", parameter.StatusAlert)
}

// recordMusic starts the MusicWAV recording once the mixer runs. A failure costs
// the recording, not the run, so it is reported rather than returned.
func (a *App) recordMusic() {
	r := a.world.Resources.Audio
	if a.cfg.MusicWAV == "" || r == nil || r.Engine == nil {
		return
	}
	path := filepath.Join(a.cfg.MusicWAV, "vif-mus-"+vlog.FileStamp()+".wav")
	err := os.MkdirAll(a.cfg.MusicWAV, 0o755)
	if err == nil {
		err = r.Engine.RecordMusic(path)
	}
	if err != nil {
		a.log.Warn("app", "msg", "music not recorded", "path", path, "error", err.Error())
		a.ctx.SetStatusMessage("Music not recorded: "+err.Error(), parameter.StatusAlert)
		return
	}
	a.log.Info("app", "msg", "music recording started", "path", path)
}

// holdMixer pauses the mixer with a replay viewer's pause, which stops ticks but not
// the music; a pause the recording itself holds keeps it held.
func (a *App) holdMixer(viewer bool) {
	if r := a.world.Resources.Audio; r != nil && r.Engine != nil {
		r.Engine.SetPaused(viewer || a.ctx.TimeCtl.IsPaused())
	}
}
