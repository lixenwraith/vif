package pattern

import (
	"bytes"
	"testing"

	"github.com/lixenwraith/ascimage"
	"github.com/lixenwraith/color"
)

// picture writes cells as an .aimg of that width and reads it back as a vision does
func picture(t *testing.T, width int, cells ...ascimage.DualCell) (*Picture, error) {
	t.Helper()
	var file bytes.Buffer
	img := &ascimage.DualModeImage{Width: width, Height: len(cells) / width, RenderMode: ascimage.ModeQuadrant, Cells: cells}
	if err := ascimage.WriteDualMode(&file, img); err != nil {
		t.Fatal(err)
	}
	return ReadPicture(&file)
}

// TestAPicturesSamplesAreItsCellsQuadrants: each cell gives four samples, its glyph's
// quadrants in its foreground and the rest in its background, and a transparent one
// four open ones; a rectangle over several is their mean by the share it covers, the
// open ones thinning it and coloring nothing
func TestAPicturesSamplesAreItsCellsQuadrants(t *testing.T) {
	red, blue := color.RGB{R: 200}, color.RGB{B: 100}
	p, err := picture(t, 2, ascimage.DualCell{Rune: '▚', TrueFg: red, TrueBg: blue}, ascimage.DualCell{Transparent: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name           string
		x0, y0, x1, y1 float64
		mean           color.RGB
		opaque         float64
	}{
		{"the upper left sample", 0, 0, 1, 1, red, 1},
		{"the upper right", 1, 0, 2, 1, blue, 1},
		{"the lower right", 1, 1, 2, 2, red, 1},
		{"halfway between two", 0.5, 0, 1.5, 1, color.RGB{R: 100, B: 50}, 1},
		{"the whole cell", 0, 0, 2, 2, color.RGB{R: 100, B: 50}, 1},
		{"half over the open cell", 1, 0, 3, 1, blue, 0.5},
		{"the open cell", 2, 0, 4, 2, color.RGB{}, 0},
		{"past the picture", 4, 0, 5, 1, color.RGB{}, 0},
	} {
		if mean, opaque := p.Over(c.x0, c.y0, c.x1, c.y1); mean != c.mean || opaque != c.opaque {
			t.Errorf("%s reads %v, %v opaque, want %v and %v", c.name, mean, opaque, c.mean, c.opaque)
		}
	}
}

// TestAnImagePastAPicturesSizeIsRefused: one cell over PictureMaxCells is refused, as a
// scenario from a peer may name any image a player holds
func TestAnImagePastAPicturesSizeIsRefused(t *testing.T) {
	if _, err := picture(t, PictureMaxCells/64, make([]ascimage.DualCell, PictureMaxCells)...); err != nil {
		t.Fatalf("an image of %d cells is refused: %v", PictureMaxCells, err)
	}
	if _, err := picture(t, PictureMaxCells/64, make([]ascimage.DualCell, PictureMaxCells+PictureMaxCells/64)...); err == nil {
		t.Fatalf("an image past %d cells is taken", PictureMaxCells)
	}
}
