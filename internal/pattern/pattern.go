// Package pattern turns an authored .aimg into wall cells or a vision's picture,
// the one path from image asset into the game, and holds the stone art presets rock
// draws in (Art). Nothing here draws to the terminal.
package pattern

import (
	"fmt"
	"io"
	"slices"

	"github.com/lixenwraith/ascimage"
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
)

// PatternCell holds visual data + offset for one cell
type PatternCell struct {
	OffsetX  int
	OffsetY  int
	Rune     rune
	Fg       color.RGB
	Bg       color.RGB
	Attrs    terminal.Attr // Preserves AttrFg256/AttrBg256 from ascimage
	RenderFg bool
	RenderBg bool
}

// PatternResult is one loaded image, in pattern-local coordinates.
type PatternResult struct {
	Cells   []PatternCell
	Width   int // Bounding width
	Height  int // Bounding height
	AnchorX int // Authored anchor X offset
	AnchorY int // Authored anchor Y offset
}

// ToWallCellDefs converts pattern cells to wall spawn payload format
func (p *PatternResult) ToWallCellDefs() []component.WallCellDef {
	defs := make([]component.WallCellDef, len(p.Cells))
	for i, cell := range p.Cells {
		defs[i] = component.WallCellDef{
			OffsetX: cell.OffsetX,
			OffsetY: cell.OffsetY,
			WallVisualConfig: component.WallVisualConfig{
				Char:     cell.Rune,
				FgColor:  cell.Fg,
				BgColor:  cell.Bg,
				RenderFg: cell.RenderFg,
				RenderBg: cell.RenderBg,
			},
			Attrs: cell.Attrs,
		}
	}
	return defs
}

func (p *PatternResult) Empty() bool {
	return len(p.Cells) == 0
}

// fromDualModeImage converts a dual-mode image using the given color mode.
func fromDualModeImage(img *ascimage.DualModeImage, colorMode terminal.ColorMode) PatternResult {
	if img == nil || len(img.Cells) == 0 {
		return PatternResult{}
	}

	cells := make([]PatternCell, 0, len(img.Cells))

	for y := range img.Height {
		for x := range img.Width {
			idx := y*img.Width + x
			src := img.Cells[idx]

			if src.Transparent {
				continue
			}

			renderFg := src.Rune != 0 && src.Rune != ' '
			renderBg := true

			var fg, bg color.RGB
			var attrs terminal.Attr

			if colorMode == terminal.ColorMode256 {
				fg = color.RGB{R: src.Palette256Fg}
				bg = color.RGB{R: src.Palette256Bg}
				attrs = terminal.AttrFg256 | terminal.AttrBg256
			} else {
				fg = src.TrueFg
				bg = src.TrueBg
			}

			cells = append(cells, PatternCell{
				OffsetX:  x,
				OffsetY:  y,
				Rune:     src.Rune,
				Fg:       fg,
				Bg:       bg,
				Attrs:    attrs,
				RenderFg: renderFg,
				RenderBg: renderBg,
			})
		}
	}

	return PatternResult{
		Cells:   cells,
		Width:   img.Width,
		Height:  img.Height,
		AnchorX: img.AnchorX,
		AnchorY: img.AnchorY,
	}
}

// ReadDualModePattern decodes an .aimg supplied by an external file
// capability. The pattern package does not discover or open host paths.
func ReadDualModePattern(r io.Reader, colorMode terminal.ColorMode) (PatternResult, error) {
	img, err := ascimage.ReadDualMode(r)
	if err != nil {
		return PatternResult{}, err
	}
	return fromDualModeImage(img, colorMode), nil
}

// PictureMaxCells is the largest image a Picture is made of, far past what a screen
// shows: its samples are kept a game long
const PictureMaxCells = 1 << 18

// Picture is an image as its samples, two by two a cell, which a vision scales
type Picture struct {
	Width, Height int // samples
	samples       []pictureSample
}

type pictureSample struct {
	c      color.RGB
	opaque bool
}

// ReadPicture decodes an .aimg supplied by an external file capability into its
// samples, refusing one past PictureMaxCells
func ReadPicture(r io.Reader) (*Picture, error) {
	img, err := ascimage.ReadDualMode(r)
	if err != nil {
		return nil, err
	}
	if len(img.Cells) > PictureMaxCells {
		return nil, fmt.Errorf("%dx%d cells, more than the %d a picture may hold", img.Width, img.Height, PictureMaxCells)
	}
	p := &Picture{Width: 2 * img.Width, Height: 2 * img.Height, samples: make([]pictureSample, 4*len(img.Cells))}
	for i, cell := range img.Cells {
		if cell.Transparent {
			continue
		}
		// A quadrant's bits name the samples its foreground covers; any other rune is
		// its background's
		quadrants := max(slices.Index(ascimage.QuadrantChars[:], cell.Rune), 0)
		at := 2*(i/img.Width)*p.Width + 2*(i%img.Width)
		for q, s := range [4]int{at, at + 1, at + p.Width, at + p.Width + 1} {
			p.samples[s] = pictureSample{c: cell.TrueBg, opaque: true}
			if quadrants>>q&1 != 0 {
				p.samples[s].c = cell.TrueFg
			}
		}
	}
	return p, nil
}

// Over is the mean color of the opaque samples a rectangle of the picture covers,
// each by the share covered, and the share of the rectangle they are. One a sample
// wide reads between the samples it lies across, bilinear; a wider one averages.
func (p *Picture) Over(x0, y0, x1, y1 float64) (color.RGB, float64) {
	x0, y0, x1, y1 = max(x0, 0), max(y0, 0), min(x1, float64(p.Width)), min(y1, float64(p.Height))
	if !(x0 < x1 && y0 < y1) {
		return color.RGB{}, 0
	}
	var r, g, b, opaque, open float64
	for y := int(y0); float64(y) < y1; y++ {
		high := min(float64(y+1), y1) - max(float64(y), y0)
		row := p.samples[y*p.Width:][:p.Width]
		for x := int(x0); float64(x) < x1; x++ {
			s, by := row[x], high*(min(float64(x+1), x1)-max(float64(x), x0))
			if !s.opaque {
				open += by
				continue
			}
			r, g, b, opaque = r+by*float64(s.c.R), g+by*float64(s.c.G), b+by*float64(s.c.B), opaque+by
		}
	}
	if opaque == 0 {
		return color.RGB{}, 0
	}
	mean := func(sum float64) uint8 { return uint8(min(sum/opaque+0.5, 255)) }
	return color.RGB{R: mean(r), G: mean(g), B: mean(b)}, opaque / (opaque + open)
}
