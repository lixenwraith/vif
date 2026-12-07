//go:build !vif_headless && !vif_noaudio

package asset

import (
	"bytes"
	"flag"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/audio/bank"
)

var resave = flag.Bool("resave", false, "write the bank's music.toml and sfx.toml as a save writes them")

func bankSounds(t *testing.T) []*audio.SoundDef {
	t.Helper()
	effects, err := audio.LoadSoundsFS(AudioBank(), BankSounds)
	if err != nil {
		t.Fatalf("sounds: %v", err)
	}
	if len(effects.Sound) == 0 {
		t.Fatal("the bank is missing its sounds")
	}
	return effects.Sound
}

// The instruments register after the bank's sound effects, so an effect of an
// instrument's name would never play.
func TestBankNamesNoInstrument(t *testing.T) {
	played, err := bank.Sounds()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range bankSounds(t) {
		if slices.ContainsFunc(played.Sound, func(p *audio.SoundDef) bool { return p.Name == d.Name }) {
			t.Errorf("%s is the name of an instrument's sound", d.Name)
		}
	}
}

// A group draws both slots at every tier, with a second member each to vary to, so a
// tier change or a group change never leaves a slot silent or stuck on one pattern.
func TestBankGroupsCoverEveryTier(t *testing.T) {
	data, err := fs.ReadFile(AudioBank(), BankMusic)
	if err != nil {
		t.Fatal(err)
	}
	pats, err := audio.LoadPatternsTOML(data)
	if err != nil {
		t.Fatalf("patterns: %v", err)
	}
	groups := map[string]bool{}
	for _, p := range pats {
		for _, g := range p.Groups {
			groups[g] = true
		}
	}
	if len(groups) < 2 {
		t.Fatalf("the bank names %d groups, want several to move between", len(groups))
	}
	for g := range groups {
		for tier := range audio.IntensityCount {
			var n [2]int
			for _, p := range pats {
				in := len(p.Groups) == 0 || slices.Contains(p.Groups, g)
				if in && p.Tiers&(1<<tier) != 0 && (p.Role == audio.RoleRhythm || p.Role == audio.RoleMelody) {
					n[p.Role-audio.RoleRhythm]++
				}
			}
			if n[0] < 2 || n[1] < 2 {
				t.Errorf("group %s at %s draws from %d rhythms and %d melodies, want two of each",
					g, tier, n[0], n[1])
			}
		}
	}
}

func TestBankSoundsRender(t *testing.T) {
	for _, d := range bankSounds(t) {
		buf, err := audio.RenderPreview(d, audio.SoundShape{})
		if err != nil {
			t.Fatalf("%s: %v", d.Name, err)
		}
		var peak float64
		for _, v := range buf {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("%s: non-finite sample", d.Name)
			}
			peak = max(peak, math.Abs(v))
		}
		if peak < 0.01 {
			t.Errorf("%s: renders silent (peak %g)", d.Name, peak)
		}
		if peak > 1.0 {
			t.Errorf("%s: peak %g exceeds unity", d.Name, peak)
		}
	}
}

// A failure here usually means the encoder lost float precision, not that the
// spec model is wrong.
func TestBankSoundsRoundTrip(t *testing.T) {
	defs := bankSounds(t)
	data, err := audio.MarshalSounds(defs)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	reloaded, err := audio.LoadSoundsTOML(data)
	if err != nil {
		t.Fatalf("reload: %v\n%s", err, data)
	}
	back := reloaded.Sound
	if len(back) != len(defs) {
		t.Fatalf("round trip produced %d sounds, want %d", len(back), len(defs))
	}
	for i := range defs {
		a, err := audio.RenderPreview(defs[i], audio.SoundShape{})
		if err != nil {
			t.Fatal(err)
		}
		b, err := audio.RenderPreview(back[i], audio.SoundShape{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(a, b) {
			t.Errorf("%s: audio differs after round trip", defs[i].Name)
		}
	}
}

// TestBankIsAsASaveWritesIt holds the two documents that define macros to the
// save's own spelling, so that a save of one, stapes' included, moves only what was
// edited. After a hand edit, go test ./internal/asset -resave writes them so.
func TestBankIsAsASaveWritesIt(t *testing.T) {
	saves := map[string]func([]byte) ([]byte, error){
		BankMusic: func(src []byte) ([]byte, error) {
			f, err := audio.LoadPatternFile(src)
			if err != nil {
				return nil, err
			}
			return audio.SavePatternFile(src, f)
		},
		BankSounds: func(src []byte) ([]byte, error) {
			f, err := audio.LoadSoundsTOML(src)
			if err != nil {
				return nil, err
			}
			return audio.SaveSoundsFile(src, f)
		},
	}
	for name, save := range saves {
		src, err := fs.ReadFile(AudioBank(), name)
		if err != nil {
			t.Fatal(err)
		}
		out, err := save(src)
		switch {
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case *resave:
			if err := os.WriteFile(filepath.Join("audio", "bank", name), out, 0o644); err != nil {
				t.Error(err)
			}
		case !bytes.Equal(out, src):
			t.Errorf("%s is not as a save writes it: go test ./internal/asset -resave", name)
		}
	}
}
