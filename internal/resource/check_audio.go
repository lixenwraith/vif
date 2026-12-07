//go:build !vif_headless && !vif_noaudio

package resource

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/lixenwraith/audio"
)

// checkAudio loads each audio document found on disk as play does, the bank's then
// the player's, and stops at the first that fails.
func checkAudio(o Options, w io.Writer) error {
	src, err := Audio(o)
	if err != nil {
		return err
	}
	sounds := func(p string) error {
		_, err := audio.LoadSoundsFS(os.DirFS(filepath.Dir(p)), filepath.Base(p))
		return err
	}
	music := func(p string) error {
		data, err := os.ReadFile(p)
		if err == nil {
			_, err = audio.LoadPatternsTOML(data)
		}
		return err
	}
	type document struct {
		what, path string
		load       func(string) error
	}
	var found []document
	for _, p := range src.BankSounds {
		found = append(found, document{"bank", p, sounds})
	}
	found = append(found, document{"bank", src.BankMusic, music},
		document{"music", src.MusicPath, music}, document{"sounds", src.SoundPath, sounds})
	embedded := true
	for _, d := range found {
		if d.path == "" {
			continue
		}
		if err := d.load(d.path); err != nil {
			return fmt.Errorf("%s %s: %w", d.what, d.path, err)
		}
		fmt.Fprintln(w, d.what+" ok:", d.path)
		embedded = false
	}
	if embedded {
		fmt.Fprintln(w, "audio ok: embedded defaults")
	}
	return nil
}
