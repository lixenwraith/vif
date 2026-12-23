package render

import (
	"testing"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// TestRGBWritesComposeOverPaletteColor: an RGB write or blend onto a cell drawn with
// a palette index composes over that index's color and clears the palette flag, so the
// terminal never reads a blended R byte as an index.
func TestRGBWritesComposeOverPaletteColor(t *testing.T) {
	t.Parallel()
	rim := visual.Palette256RGB(color.P256Yellow)
	flash := color.RGB{R: 200, G: 60, B: 25}
	tests := []struct {
		name  string
		fg    bool
		write func(b *RenderBuffer)
		want  color.RGB
	}{
		{"screen overlay", false, func(b *RenderBuffer) { b.SetBgScreen(0, 0, flash, visual.RgbBackground, 0.5) }, color.Screen(rim, flash, 0.5)},
		{"blend", false, func(b *RenderBuffer) { b.Set(0, 0, 0, visual.RgbBlack, flash, BlendScreen, 0.5, terminal.AttrNone) }, color.Screen(rim, flash, 0.5)},
		{"overwrite", false, func(b *RenderBuffer) { b.SetBgOnly(0, 0, flash) }, flash},
		{"dim", false, func(b *RenderBuffer) { b.MutateDim(0.5, visual.MaskField) }, color.Scale(rim, 0.5)},
		{"fg blend", true, func(b *RenderBuffer) { b.Set(0, 0, 'x', flash, visual.RgbBlack, BlendAddFg, 1, terminal.AttrNone) }, color.Add(rim, flash, 1)},
	}
	for _, tt := range tests {
		b := NewRenderBuffer(terminal.ColorMode256, 1, 1)
		b.SetWriteMask(visual.MaskField)
		b.SetBg256(0, 0, color.P256Yellow)
		b.SetFgOnly(0, 0, 'x', color.RGB{R: color.P256Yellow}, terminal.AttrFg256)
		tt.write(b)

		cell := b.CellAt(0, 0)
		got, flag := cell.Bg, terminal.AttrBg256
		if tt.fg {
			got, flag = cell.Fg, terminal.AttrFg256
		}
		if cell.Attrs&flag != 0 || got != tt.want {
			t.Errorf("%s: got %v with palette flag %v, want %v", tt.name, got, cell.Attrs&flag != 0, tt.want)
		}
	}
}

// TestTheOcclusionDimSparesTheGroundsBlocks: the dim darkens the cell of a letter under
// a transient, so it reads, one on the ground's picture too, and leaves a block glyph the
// ground drew as lit as it was, since that is half the picture and no letter
func TestTheOcclusionDimSparesTheGroundsBlocks(t *testing.T) {
	t.Parallel()
	lit := color.RGB{R: 200, G: 180, B: 160}
	b := NewRenderBuffer(terminal.ColorModeTrueColor, 2, 1)
	b.SetOcclusionDim(true)
	b.SetWriteMask(visual.MaskWall)
	b.SetWithBg(0, 0, '▚', visual.RgbBlack, visual.RgbBlack)
	b.SetWithBg(1, 0, '▚', visual.RgbBlack, visual.RgbBlack)
	b.SetWriteMask(visual.MaskTransient)
	b.SetBgOnly(0, 0, lit)
	b.SetBgOnly(1, 0, lit)
	b.SetFgOnly(1, 0, '7', visual.RgbBlack, terminal.AttrNone)
	b.finalize()
	if ground, letter := b.CellAt(0, 0).Bg, b.CellAt(1, 0).Bg; ground != lit || letter != color.Scale(lit, visual.OcclusionDimFactor) {
		t.Fatalf("under a transient the ground's block stands on %v and a letter on %v, want %v and its dim", ground, letter, lit)
	}
}

// TestNoCellLeavesBlank: after a resize the terminal records its screen as zero
// cells, so a frame cell left as one, no glyph on black, would never be sent and
// the terminal's own background would show there instead.
func TestNoCellLeavesBlank(t *testing.T) {
	t.Parallel()
	ctx := centeredContext()
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		b := NewRenderBuffer(mode, 30, 16)
		b.SetVoidRegion(ctx.FrameRect(), ctx.PlayfieldRect(), visual.RgbVoid)
		b.SetBgOnly(0, 0, visual.RgbBlack)
		b.finalize()
		for i, c := range b.cells {
			if c.Rune == 0 {
				t.Fatalf("mode %d: cell (%d,%d) left without a glyph: %+v", mode, i%30, i/30, c)
			}
		}
	}
}
