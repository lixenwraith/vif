//go:build wasm

package app

import "errors"

// startProbe refuses an endpoint: a page has no port a supervisor could reach it on.
func (a *App) startProbe() error {
	if a.cfg.ProbeAddress == "" {
		return nil
	}
	return errors.New("Probe unavailable in a browser")
}

func (a *App) closeProbe() {}
