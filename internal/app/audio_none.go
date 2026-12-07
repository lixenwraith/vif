//go:build vif_headless || vif_noaudio

package app

import "github.com/lixenwraith/vif/internal/paths"

func (a *App) initAudioService() error { return nil }

func (a *App) audioStarted() {}

func prepareAudio(Config) {}

func launchSounds() (float64, bool) { return 1, false }

func (a *App) holdMixer(bool) {}

func (a *App) audioPlay(*paths.Play) {}
