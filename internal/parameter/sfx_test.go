//go:build !vif_headless && !vif_noaudio

package parameter

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"github.com/lixenwraith/audio"
	"github.com/lixenwraith/vif/internal/asset"
)

// A sound Go names with no sfxTable row plays at the engine's default level and shape,
// and startup never checks that the bank has it.
func TestSfxTableCoversTheSoundsGoNames(t *testing.T) {
	rows := make(map[string]bool, len(sfxTable))
	for i := range sfxTable {
		rows[sfxTable[i].name] = true
	}
	f, err := parser.ParseFile(token.NewFileSet(), "sfx.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || !strings.HasPrefix(spec.Names[0].Name, "Sound") {
			return true
		}
		named++
		if name, err := strconv.Unquote(spec.Values[0].(*ast.BasicLit).Value); err != nil || !rows[name] {
			t.Errorf("%s has no sfxTable row", spec.Names[0].Name)
		}
		return true
	})
	if named != len(sfxTable) {
		t.Errorf("sfx.go names %d sounds, sfxTable %d", named, len(sfxTable))
	}
}

// The game's names must exist in the embedded bank, which stands under every
// document on disk: a name absent here fails CheckSfx and aborts startup.
func TestSfxTableNamesAreBuiltin(t *testing.T) {
	shipped, err := audio.LoadSoundsFS(asset.AudioBank(), asset.BankSounds)
	if err != nil {
		t.Fatalf("bank sounds: %v", err)
	}
	known := make(map[string]bool, len(shipped.Sound))
	for _, d := range shipped.Sound {
		known[d.Name] = true
	}
	for i := range sfxTable {
		if !known[sfxTable[i].name] {
			t.Errorf("sound %q has no built-in spec", sfxTable[i].name)
		}
	}
}

// Two rows for one name silently collapse the volume and shape maps to the
// last writer.
func TestSoundTableNamesUnique(t *testing.T) {
	seen := make(map[string]int, len(sfxTable))
	for i := range sfxTable {
		if j, dup := seen[sfxTable[i].name]; dup {
			t.Errorf("sound %q duplicated at rows %d and %d", sfxTable[i].name, j, i)
			continue
		}
		seen[sfxTable[i].name] = i
	}
}
