package render

import (
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// backgroundOverlay holds deferred background effect state
type backgroundOverlay struct {
	active    bool
	bgColor   color.RGB
	intensity float64
}

// voidRegion is the part of the play frame no map cell covers: the margin a map
// smaller than the viewport is centered in, and the gutter cells beside it. Left at
// the theme background it reads as playable space, so finalize paints it separately.
type voidRegion struct {
	active    bool
	area      Rect
	playfield Rect
	bgColor   color.RGB
}

// RenderBuffer is a compositor backed by terminal.Cell array with dirty tracking
type RenderBuffer struct {
	colorMode    terminal.ColorMode
	cells        []terminal.Cell
	touched      []bool
	coarse       []bool // the cell's background was last written while coarseBg held
	masks        []uint8
	currentMask  uint8
	coarseBg     bool
	occlusionDim bool // finalize darkens the background under a foreground rune
	width        int
	height       int
	clip         Rect
	bgOverlay    backgroundOverlay
	void         voidRegion
	finalizeFunc func(*RenderBuffer)
	console      *Console // quantizes each frame for a text console; nil keeps xterm's 256
	emulator     bool     // the console's entries go to an emulator, whose theme draws 0-15
	exact        []Rect   // cells the console pass leaves as drawn this frame
}

// NewRenderBuffer creates a buffer with the specified dimensions
func NewRenderBuffer(colorMode terminal.ColorMode, width, height int) *RenderBuffer {
	size := width * height
	b := &RenderBuffer{
		colorMode:   colorMode,
		cells:       make([]terminal.Cell, size),
		touched:     make([]bool, size),
		coarse:      make([]bool, size),
		masks:       make([]uint8, size),
		currentMask: visual.MaskNone,
		width:       width,
		height:      height,
		clip:        RectWH(0, 0, width, height),
	}
	if colorMode == terminal.ColorModeTrueColor {
		b.finalizeFunc = finalizeTrueColor
		coarseIndex() // built here, so the first glow costs no frame
	} else {
		b.finalizeFunc = finalizeSimple
	}
	return b
}

// SetConsole makes every frame finish on a text console's palette; nil turns that off.
// emulator says the frame goes to a 256-color emulator rather than a console: its theme
// draws entries 0-15, so the console's black leaves as the background's RGB.
func (b *RenderBuffer) SetConsole(c *Console, emulator bool) { b.console, b.emulator = c, emulator }

// KeepExact keeps r out of this frame's console pass: its RGB goes out as xterm's cube,
// which a 256-color emulator shows as it is, and its palette entries as they are
func (b *RenderBuffer) KeepExact(r Rect) {
	if r = r.Intersect(b.Bounds()); !r.Empty() {
		b.exact = append(b.exact, r)
	}
}

// isExact reports whether a renderer kept the cell at x, y out of the console pass
func (b *RenderBuffer) isExact(x, y int) bool {
	for _, r := range b.exact {
		if r.Contains(x, y) {
			return true
		}
	}
	return false
}

// Resize adjusts buffer dimensions, reallocates only if capacity insufficient
func (b *RenderBuffer) Resize(width, height int) {
	size := width * height
	if cap(b.cells) < size {
		b.cells = make([]terminal.Cell, size)
		b.touched = make([]bool, size)
		b.coarse = make([]bool, size)
		b.masks = make([]uint8, size)
	} else {
		b.cells = b.cells[:size]
		b.touched = b.touched[:size]
		b.coarse = b.coarse[:size]
		b.masks = b.masks[:size]
	}
	b.width = width
	b.height = height
	b.Clear()
}

// Clear resets all cells to empty and zero-initializes metadata.
// The write clip is reopened to the whole buffer: a frame starts with no layer
// selected, so no layer's restriction may outlive the frame that set it.
func (b *RenderBuffer) Clear() {
	b.clip = b.Bounds()
	b.void = voidRegion{}
	b.exact = b.exact[:0]

	if len(b.cells) == 0 {
		return
	}

	clear(b.cells)
	clear(b.touched)
	clear(b.coarse)
	clear(b.masks)
	b.currentMask = visual.MaskNone
	b.coarseBg = false
	b.bgOverlay = backgroundOverlay{}
}

// Bounds returns the whole buffer as a rectangle in buffer coordinates
func (b *RenderBuffer) Bounds() Rect { return RectWH(0, 0, b.width, b.height) }

// SetClip restricts every subsequent write to the intersection of r with the
// buffer. It is how the orchestrator confines simulation layers to the cells the
// map covers, so a renderer drawing a shape around an entity near the map edge
// cannot spill into the non-playable margin without knowing the margin exists.
func (b *RenderBuffer) SetClip(r Rect) {
	b.clip = r.Intersect(b.Bounds())
}

// ClearClip reopens the whole buffer for writing, for layers that address the
// screen rather than the map: post-processing, UI, and debug projections
func (b *RenderBuffer) ClearClip() { b.clip = b.Bounds() }

// Clip returns the currently writable rectangle in buffer coordinates
func (b *RenderBuffer) Clip() Rect { return b.clip }

// SetVoidRegion declares the part of area outside playfield as non-playable, so
// finalize fills the cells nothing drew with c rather than the theme background.
// An area the playfield already covers clears the declaration.
func (b *RenderBuffer) SetVoidRegion(area, playfield Rect, c color.RGB) {
	area = area.Intersect(b.Bounds())
	if area.Empty() || playfield.Intersect(area) == area {
		b.void = voidRegion{}
		return
	}
	b.void = voidRegion{active: true, area: area, playfield: playfield, bgColor: c}
}

// CellAt reads one composited cell, or the zero cell when the coordinate is
// outside the buffer. It is the read half of the write API: a renderer composes
// through Set, and a test or a diagnostic reads back what it composed without
// needing a terminal to flush to.
func (b *RenderBuffer) CellAt(x, y int) terminal.Cell {
	// Buffer bounds rather than the write clip: reading back is not drawing, and
	// a caller checking that a layer stayed inside its clip must be able to read
	// the cells outside it.
	if !b.Bounds().Contains(x, y) {
		return terminal.Cell{}
	}
	return b.cells[y*b.width+x]
}

// MaskAt reads one cell's mask, none outside the buffer: what drew it, for a layer
// that gives way to some of it
func (b *RenderBuffer) MaskAt(x, y int) uint8 {
	if !b.Bounds().Contains(x, y) {
		return visual.MaskNone
	}
	return b.masks[y*b.width+x]
}

// BackgroundAt returns the composed background, substituting fallback for an
// untouched cell whose staging value remains zero until finalization.
func (b *RenderBuffer) BackgroundAt(x, y int, fallback color.RGB) color.RGB {
	if !b.Bounds().Contains(x, y) {
		return fallback
	}
	return b.composedBg(y*b.width+x, fallback)
}

// composedBg is the background the cell at idx shows, fallback where nothing painted it
func (b *RenderBuffer) composedBg(idx int, fallback color.RGB) color.RGB {
	if !b.touched[idx] {
		return fallback
	}
	cell := &b.cells[idx]
	if cell.Attrs&terminal.AttrBg256 != 0 {
		return b.paletteRGB(cell.Bg.R)
	}
	return cell.Bg
}

// GroundBlock reports a cell still showing a block glyph the ground drew, a vision's or
// rock's: half its picture, and no letter to read
func (b *RenderBuffer) GroundBlock(x, y int) bool {
	return b.Bounds().Contains(x, y) && b.groundBlock(y*b.width+x)
}

func (b *RenderBuffer) groundBlock(i int) bool {
	r := b.cells[i].Rune
	return b.masks[i]&visual.MaskWall != 0 && r >= '▀' && r <= '▟'
}

// SetWriteMask sets the mask for subsequent draw operations
func (b *RenderBuffer) SetWriteMask(mask uint8) {
	b.currentMask = mask
}

// SetCoarseBg lets the backgrounds written next leave a true color frame rounded
// (coarsen): a glow that steps a few levels a cell then goes out in runs of one
// SGR. The orchestrator turns it off before each renderer.
func (b *RenderBuffer) SetCoarseBg(on bool) { b.coarseBg = on }

// SetOcclusionDim has the frame's finalize darken the background under a glyph or
// an effect, as the player's display switch says
func (b *RenderBuffer) SetOcclusionDim(on bool) { b.occlusionDim = on }

// ResetMask replaces a cell's mask with the current write mask, discarding
// tags left by lower layers so post-processing treats the cell as this layer only
func (b *RenderBuffer) ResetMask(x, y int) {
	if !b.inBounds(x, y) {
		return
	}
	b.masks[y*b.width+x] = b.currentMask
}

// SetBackgroundOverlay configures overlay for untouched cells applied in finalize()
// Intensity is pre-computed by caller (envelope already applied)
func (b *RenderBuffer) SetBackgroundOverlay(c color.RGB, intensity float64) {
	b.bgOverlay = backgroundOverlay{
		active:    true,
		bgColor:   c,
		intensity: intensity,
	}
}

// inBounds returns true if coordinates are writable: inside the buffer and
// inside the active clip, which SetClip keeps intersected with the buffer so
// this stays one range test rather than two
func (b *RenderBuffer) inBounds(x, y int) bool {
	return b.clip.Contains(x, y)
}

// === COMPOSITOR API ===

// Set composites a cell with specified blend mode
func (b *RenderBuffer) Set(x, y int, mainRune rune, fg, bg color.RGB, mode BlendMode, alpha float64, attrs terminal.Attr) {
	if !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x
	dst := &b.cells[idx]

	op := uint8(mode) & 0x0F
	flags := uint8(mode) & 0xF0

	b.masks[idx] |= b.currentMask
	b.resolvePalette(dst, flags&flagFg != 0, flags&flagBg != 0)

	if mainRune != 0 {
		dst.Rune = mainRune
		// Preserve 256-color attr for unaffected channel
		switch flags {
		case flagFg:
			// Fg-only blend: preserve bg attrs
			dst.Attrs = (dst.Attrs & terminal.AttrBg256) | attrs
		case flagBg:
			// Bg-only blend: preserve fg attrs
			dst.Attrs = (dst.Attrs & terminal.AttrFg256) | attrs
		default:
			// Both channels: use provided attrs
			dst.Attrs = attrs
		}
	}

	if flags&flagBg != 0 {
		switch op {
		case opReplace:
			dst.Bg = bg
		case opAlpha:
			// A cell nothing painted shows through as the background it would leave with
			if !b.touched[idx] {
				dst.Bg = b.untouchedBg()
			}
			dst.Bg = color.Blend(dst.Bg, bg, alpha)
		case opAdd:
			dst.Bg = color.Add(dst.Bg, bg, alpha)
		case opMax:
			dst.Bg = color.Max(dst.Bg, bg, alpha)
		case opSoftLight:
			dst.Bg = color.SoftLight(dst.Bg, bg, alpha)
		case opScreen:
			dst.Bg = color.Screen(dst.Bg, bg, alpha)
		case opOverlay:
			dst.Bg = color.Overlay(dst.Bg, bg, alpha)
		}
		b.touched[idx] = true
		b.coarse[idx] = b.coarseBg
	}

	if flags&flagFg != 0 {
		switch op {
		case opReplace:
			dst.Fg = fg
		case opAlpha:
			dst.Fg = color.Blend(dst.Fg, fg, alpha)
		case opAdd:
			dst.Fg = color.Add(dst.Fg, fg, alpha)
		case opMax:
			dst.Fg = color.Max(dst.Fg, fg, alpha)
		case opSoftLight:
			dst.Fg = color.SoftLight(dst.Fg, fg, alpha)
		case opScreen:
			dst.Fg = color.Screen(dst.Fg, fg, alpha)
		case opOverlay:
			dst.Fg = color.Overlay(dst.Fg, fg, alpha)
		}
	}
}

// SetFgOnly writes rune, foreground, and attrs while preserving existing background and bg attrs
func (b *RenderBuffer) SetFgOnly(x, y int, r rune, fg color.RGB, attrs terminal.Attr) {
	if !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x
	dst := &b.cells[idx]

	dst.Rune = r
	dst.Fg = fg
	// Preserve bg-related attrs (AttrBg256), combine with new fg attrs
	dst.Attrs = (dst.Attrs & terminal.AttrBg256) | attrs
	b.masks[idx] |= b.currentMask
}

// SetFgAlpha draws a glyph at alpha over what its cell shows without it, the glyph
// standing there or else the background, so one fading out ends in that and not
// in black; the background stays
func (b *RenderBuffer) SetFgAlpha(x, y int, r rune, fg color.RGB, alpha float64, attrs terminal.Attr) {
	if !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x
	dst := &b.cells[idx]

	b.resolvePalette(dst, true, false)
	under := dst.Fg
	if dst.Rune == 0 || dst.Rune == ' ' {
		under = b.composedBg(idx, b.untouchedBg())
	}
	dst.Rune = r
	dst.Fg = color.Blend(under, fg, alpha)
	dst.Attrs = (dst.Attrs & terminal.AttrBg256) | attrs
	b.masks[idx] |= b.currentMask
}

// SetBgOnly updates background color while preserving existing rune/foreground
func (b *RenderBuffer) SetBgOnly(x, y int, bg color.RGB) {
	if !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x

	b.cells[idx].Bg = bg
	b.cells[idx].Attrs &^= terminal.AttrBg256
	b.touched[idx] = true
	b.coarse[idx] = b.coarseBg
	b.masks[idx] |= b.currentMask
}

// SetBgScreen screen-blends a background, using base only when no lower
// renderer has supplied the cell's background yet.
func (b *RenderBuffer) SetBgScreen(x, y int, bg, base color.RGB, alpha float64) {
	if alpha <= 0 || !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x
	dst := &b.cells[idx]
	if !b.touched[idx] {
		dst.Bg = base
	} else {
		b.resolvePalette(dst, false, true)
	}

	dst.Bg = color.Screen(dst.Bg, bg, alpha)
	b.touched[idx] = true
	b.coarse[idx] = b.coarseBg
	b.masks[idx] |= b.currentMask
}

// SetBgAlphaOwned lays bg over the cell's background at alpha, blanks its glyph
// and tags it with the write mask alone: a translucent panel whose cells
// post-processing treats as this layer rather than as whatever it covers
func (b *RenderBuffer) SetBgAlphaOwned(x, y int, bg color.RGB, alpha float64) {
	if !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x
	dst := &b.cells[idx]
	b.resolvePalette(dst, false, true)
	dst.Rune = ' '
	dst.Attrs &= terminal.AttrFg256
	dst.Bg = color.Blend(dst.Bg, bg, alpha)
	b.touched[idx] = true
	b.coarse[idx] = b.coarseBg
	b.masks[idx] = b.currentMask
}

// SetWithBg writes a cell with explicit fg and bg colors (opaque replace)
func (b *RenderBuffer) SetWithBg(x, y int, r rune, fg, bg color.RGB) {
	if !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x
	dst := &b.cells[idx]

	dst.Rune = r
	dst.Fg = fg
	dst.Bg = bg
	dst.Attrs = terminal.AttrNone
	b.touched[idx] = true
	b.coarse[idx] = b.coarseBg
	// An opaque write owns the cell: lower layers' tags must not reach post-processing
	b.masks[idx] = b.currentMask
}

// SetRunWithBg writes cells along a row from x, y rightward, each an opaque replace
// as SetWithBg's; the cells carry no attributes
func (b *RenderBuffer) SetRunWithBg(x, y int, cells []terminal.Cell) {
	lo, hi := max(x, b.clip.X0), min(x+len(cells), b.clip.X1)
	if y < b.clip.Y0 || y >= b.clip.Y1 || lo >= hi {
		return
	}
	at, end := y*b.width+lo, y*b.width+hi
	copy(b.cells[at:end], cells[lo-x:])
	touched, coarse, masks := b.touched[at:end], b.coarse[at:end], b.masks[at:end]
	for i := range touched {
		touched[i], coarse[i], masks[i] = true, b.coarseBg, b.currentMask
	}
}

// SetBg256 sets background using 256-color palette index directly
// Preserves fg-related attrs (AttrFg256) for layered rendering
func (b *RenderBuffer) SetBg256(x, y int, paletteIdx uint8) {
	if !b.inBounds(x, y) {
		return
	}
	idx := y*b.width + x
	b.cells[idx].Bg = color.RGB{R: paletteIdx, G: 0, B: 0}
	// Preserve fg-related attrs, add bg256
	b.cells[idx].Attrs = (b.cells[idx].Attrs & terminal.AttrFg256) | terminal.AttrBg256
	b.touched[idx] = true
	b.coarse[idx] = b.coarseBg
	b.masks[idx] |= b.currentMask
}

// resolvePalette turns a cell's palette-indexed channels into RGB, so an RGB write
// composes over the color rather than over the index its R byte holds
func (b *RenderBuffer) resolvePalette(dst *terminal.Cell, fg, bg bool) {
	if fg && dst.Attrs&terminal.AttrFg256 != 0 {
		dst.Fg = b.paletteRGB(dst.Fg.R)
		dst.Attrs &^= terminal.AttrFg256
	}
	if bg && dst.Attrs&terminal.AttrBg256 != 0 {
		dst.Bg = b.paletteRGB(dst.Bg.R)
		dst.Attrs &^= terminal.AttrBg256
	}
}

// paletteRGB is the color an index shows: a console entry is the console's own color
func (b *RenderBuffer) paletteRGB(i uint8) color.RGB {
	if b.console != nil && i < 16 {
		return b.console.Color(i)
	}
	return visual.Palette256RGB(i)
}

// === POST-PROCESSING ===

// MutateDim multiplies colors by factor for cells matching targetMask
// Touched cells get both channels mutated, untouched cells Fg only
func (b *RenderBuffer) MutateDim(factor float64, targetMask uint8) {
	if factor >= 1.0 {
		return
	}
	for y := b.clip.Y0; y < b.clip.Y1; y++ {
		row := y * b.width
		for x := b.clip.X0; x < b.clip.X1; x++ {
			i := row + x
			if b.masks[i]&targetMask == 0 {
				continue
			}
			cell := &b.cells[i]
			b.resolvePalette(cell, true, b.touched[i])
			cell.Fg = color.Scale(cell.Fg, factor)
			if b.touched[i] {
				cell.Bg = color.Scale(cell.Bg, factor)
			}
		}
	}
}

// MutateGrayscale desaturates cells matching targetMask
// intensity: 0.0 = no change, 1.0 = full grayscale
// Touched cells get both channels mutated, untouched cells Fg only
func (b *RenderBuffer) MutateGrayscale(intensity float64, targetMask, excludeMask uint8) {
	if intensity <= 0.0 {
		return
	}
	fullGray := intensity >= 1.0

	for y := b.clip.Y0; y < b.clip.Y1; y++ {
		row := y * b.width
		for x := b.clip.X0; x < b.clip.X1; x++ {
			i := row + x
			if b.masks[i]&targetMask == 0 {
				continue
			}
			if excludeMask != 0 && b.masks[i]&excludeMask != 0 {
				continue
			}
			cell := &b.cells[i]
			b.resolvePalette(cell, true, b.touched[i])

			fgGray := color.Grayscale(cell.Fg)
			if fullGray {
				cell.Fg = fgGray
			} else {
				cell.Fg = color.Lerp(cell.Fg, fgGray, intensity)
			}

			if b.touched[i] {
				bgGray := color.Grayscale(cell.Bg)
				if fullGray {
					cell.Bg = bgGray
				} else {
					cell.Bg = color.Lerp(cell.Bg, bgGray, intensity)
				}
			}
		}
	}
}

// Shade keeps keep of a cell's colors, the rest going to base, and at none kept
// leaves it a cell nothing painted: darkness the light has not reached
func (b *RenderBuffer) Shade(x, y int, keep float64, base color.RGB) {
	if keep >= 1 || !b.inBounds(x, y) {
		return
	}
	i := y*b.width + x
	if keep <= 0 {
		b.cells[i], b.touched[i], b.coarse[i], b.masks[i] = terminal.Cell{}, false, false, visual.MaskNone
		return
	}
	cell := &b.cells[i]
	b.resolvePalette(cell, true, b.touched[i])
	cell.Fg = color.Lerp(base, cell.Fg, keep)
	if b.touched[i] {
		cell.Bg = color.Lerp(base, cell.Bg, keep)
	}
}

// Light shows a cell under light: gain scales its colors, keep of them stands over
// ground and the rest is ground, which a cell nothing painted takes whole. A cell
// left with ground alone is the write mask's, as one no layer tagged is.
func (b *RenderBuffer) Light(x, y int, ground color.RGB, keep, gain float64) {
	if !b.inBounds(x, y) {
		return
	}
	i := y*b.width + x
	cell := &b.cells[i]
	switch {
	case keep <= 0:
		*cell, b.masks[i] = terminal.Cell{Bg: ground}, b.currentMask
	case b.touched[i]:
		b.resolvePalette(cell, true, true)
		cell.Fg = color.Lerp(ground, color.Scale(cell.Fg, gain), keep)
		cell.Bg = color.Lerp(ground, color.Scale(cell.Bg, gain), keep)
	default:
		b.resolvePalette(cell, true, false)
		cell.Fg, cell.Bg = color.Lerp(ground, color.Scale(cell.Fg, gain), keep), ground
	}
	if b.masks[i] == visual.MaskNone {
		b.masks[i] = b.currentMask
	}
	b.touched[i], b.coarse[i] = true, b.coarseBg
}

// === OUTPUT ===

// finalize gives every cell nothing painted its region's background: the theme
// background (or strobe overlay) on the map, the void color around it. Every cell
// also leaves with a glyph: after a resize the terminal records its screen as blank
// black cells, so a blank black cell would match that record and never be sent.
func (b *RenderBuffer) finalize() {
	b.finalizeFunc(b)
	b.fillVoid()
	if b.console != nil {
		b.quantize()
	}
}

// fillVoid paints the declared non-playable margin. Only cells nothing drew are
// repainted, so a UI or debug layer that legitimately reaches into the margin —
// an overlay panel, a pinned readout — keeps the colors it composed. The four
// bands are walked rather than the whole area so the playfield, which is most of
// the game area, is never visited.
func (b *RenderBuffer) fillVoid() {
	if !b.void.active {
		return
	}
	a, p := b.void.area, b.void.playfield

	// Rows entirely above and below the playfield, then the left and right
	// margins of the rows that cross it.
	b.fillVoidBand(a.X0, a.X1, a.Y0, min(p.Y0, a.Y1))
	b.fillVoidBand(a.X0, a.X1, max(p.Y1, a.Y0), a.Y1)
	midY0, midY1 := max(p.Y0, a.Y0), min(p.Y1, a.Y1)
	b.fillVoidBand(a.X0, min(p.X0, a.X1), midY0, midY1)
	b.fillVoidBand(max(p.X1, a.X0), a.X1, midY0, midY1)
}

// fillVoidBand fills one half-open span of untouched cells with the void color
func (b *RenderBuffer) fillVoidBand(x0, x1, y0, y1 int) {
	for y := y0; y < y1; y++ {
		row := y * b.width
		for x := x0; x < x1; x++ {
			if b.touched[row+x] {
				continue
			}
			b.cells[row+x].Bg = b.void.bgColor
		}
	}
}

// finalizeTrueColor resolves untouched backgrounds, dims occluded ones, and rounds
// those a renderer let go coarse
func finalizeTrueColor(b *RenderBuffer) {
	untouchedBg := b.untouchedBg()
	for i := range b.cells {
		cell := &b.cells[i]
		switch {
		case !b.touched[i]:
			cell.Bg = untouchedBg
		case cell.Attrs&terminal.AttrBg256 != 0:
			// An index is no RGB to dim or round
		default:
			if b.occlusionDim && cell.Rune != 0 && b.masks[i]&visual.OcclusionDimMask != 0 && !b.groundBlock(i) {
				cell.Bg = color.Scale(cell.Bg, visual.OcclusionDimFactor)
			}
			if b.coarse[i] {
				coarsen(cell)
			}
		}
		if cell.Rune == 0 {
			cell.Rune = ' '
		}
	}
}

// finalizeSimple resolves untouched backgrounds only (256-color)
func finalizeSimple(b *RenderBuffer) {
	untouchedBg := b.untouchedBg()
	for i := range b.cells {
		cell := &b.cells[i]
		if !b.touched[i] {
			cell.Bg = untouchedBg
		}
		if cell.Rune == 0 {
			cell.Rune = ' '
		}
	}
}

// untouchedBg is what a cell nothing painted shows this frame, outside the void
func (b *RenderBuffer) untouchedBg() color.RGB {
	if b.bgOverlay.active {
		return color.Scale(b.bgOverlay.bgColor, b.bgOverlay.intensity)
	}
	return visual.RgbBackground
}

// FlushToTerminal finalizes the frame and hands it to the surface
func (b *RenderBuffer) FlushToTerminal(s Surface) {
	b.finalize()
	s.Flush(b.cells, b.width, b.height)
}
