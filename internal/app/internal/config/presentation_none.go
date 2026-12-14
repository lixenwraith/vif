//go:build vif_headless

package config

import "errors"

// unpresented is why a build with no presentation refuses each mode that presents,
// in the words its player knows the run by.
var unpresented = [...]string{
	ModePlay:   "interactive play unavailable in this build; use -serve",
	ModeReplay: "journal presentation unavailable in this build",
	ModeScript: "watching a bot or script unavailable in this build",
}

func validateBuildConfig(cfg Config) error {
	if cfg.Mode.Presents() {
		return errors.New(unpresented[cfg.Mode])
	}
	return nil
}
