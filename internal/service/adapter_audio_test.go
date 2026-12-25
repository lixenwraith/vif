//go:build !vif_headless && !vif_noaudio

package service

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/parameter"
)

// A bank document on disk takes the place of the binary's entry of its name and adds
// the name it alone holds; the rest of the bank, the entry of a name whose own does
// not load and an instrument stay the binary's, so every sound the game names still
// resolves.
func TestABankDocumentOnDiskIsLaidOverTheBinarysByName(t *testing.T) {
	audio.ResetRegistries()
	t.Cleanup(audio.ResetRegistries)
	tone := `
[[sound]]
name = "%s"
duration = %s
layer = [{ source = { kind = "osc", wave = "sine", freq = 440.0 } }]
`
	doc := filepath.Join(t.TempDir(), "sfx.toml")
	text := fmt.Sprintf(tone, "chime", "0.05") + fmt.Sprintf(tone, "mine", "0.05") + fmt.Sprintf(tone, "error", "-1.0") +
		fmt.Sprintf(tone, "kick", "0.05")
	if err := os.WriteFile(doc, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewAudioService(true, true, 1, 1, parameter.BinauralSetting{}, audio.BackendNameNull, 0,
		AudioSource{BankSounds: doc}, nil)
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatalf("start with a bank document on disk: %v", err)
	}
	t.Cleanup(func() { s.audioEngine.Stop() })

	if d := audio.SoundDefByName("chime"); d == nil || d.Duration != 0.05 {
		t.Errorf("chime = %+v, want the document's", d)
	}
	if audio.SoundDefByName("mine") == nil {
		t.Error("the name the document alone holds was not added")
	}
	if d := audio.SoundDefByName("error"); d == nil || d.Duration <= 0 {
		t.Errorf("error = %+v, want the binary's under an entry that does not load", d)
	}
	if audio.SoundDefByName("whoosh") == nil {
		t.Error("a sound the document lacks did not come from the binary")
	}
	if d := audio.SoundDefByName("kick"); d == nil || d.Duration == 0.05 {
		t.Errorf("kick = %+v, want the instrument's under a bank entry of its name", d)
	}
	if s.bankErr == nil {
		t.Error("the entry that does not load was not reported")
	}
}

// The sounds PrepareAudio begins render into the process's keep, none before it, and
// once they all have none still render.
func TestPreparedSoundsRenderToTheirEnd(t *testing.T) {
	if _, rendering := SoundsRendered(); rendering {
		t.Fatal("sounds render before any were prepared")
	}
	PrepareAudio(AudioSource{})
	g := prepared.Load()
	if g == nil {
		t.Fatal("the shipped sounds were not prepared")
	}
	<-g.Done()
	if share, rendering := SoundsRendered(); rendering || share != 1 {
		t.Fatalf("rendered %v, still rendering %v once done", share, rendering)
	}
}

// A drum left out is silent wherever it is hit, so no pattern of the bank hits one.
func TestTheBankHitsNoDrumLeftOut(t *testing.T) {
	base, err := shipped()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range base.BasePatterns {
		for _, track := range p.Tracks {
			if slices.Contains(leftOut, track.Instr.String()) {
				t.Errorf("%s hits the %s, which the game leaves out", p.Name, track.Instr)
			}
		}
	}
}
