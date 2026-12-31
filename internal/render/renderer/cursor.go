package renderer

import (
	"math"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// cellContent resolves what a cell shows under a cursor or a marker: its top glyph,
// the one typing acts on, or failing that the first sigil.
func cellContent(gameCtx *engine.GameContext, x, y int) (glyph, sigil core.Entity) {
	if glyph, ok := gameCtx.World.Positions.TopGlyphAt(x, y); ok {
		return glyph, 0
	}
	var entities [parameter.MaxEntitiesPerCell]core.Entity
	count := copy(entities[:], gameCtx.World.Positions.EntitiesAt(position.Point{X: x, Y: y}, position.ScopeAll))
	for i := range count {
		if gameCtx.World.Components.Sigil.HasEntity(entities[i]) {
			return 0, entities[i]
		}
	}
	return 0, 0
}

// CursorRenderer draws the cursor with complex entity overlap handling, or as a
// walker on a map that steps it
type CursorRenderer struct {
	gameCtx *engine.GameContext
	walker  walker
}

// NewCursorRenderer creates a new cursor renderer
func NewCursorRenderer(gameCtx *engine.GameContext) *CursorRenderer {
	return &CursorRenderer{
		gameCtx: gameCtx,
		walker:  newWalker(gameCtx.World.Resources.Config.ColorMode == terminal.ColorMode256),
	}
}

// walker is the figure a stepped cursor shows as. It breathes where it stands and
// strides while its cursor moves, a stride begun always finished and a breath in
// begun only at rest, so it goes from one to the other and back with no jump.
type walker struct {
	rest   [len(visual.WalkerRest)][9]rune // a frame's nine cells, a space where it has none
	stride [len(visual.WalkerStride)][9]rune

	at                  vmath.Point
	seen                bool
	last, moved, rested int64   // game times: the last frame's, the cursor's last move, and when it last came to rest
	phase               float64 // how far through the stride, 0 at rest
	flip                bool    // walking left, the stride's two steps trade places
}

func newWalker(console bool) walker {
	var w walker
	if console {
		for i, frame := range visual.WalkerRest256 {
			copy(w.rest[i][:], []rune(frame[0]+frame[1]+frame[2]))
		}
		for i, frame := range visual.WalkerStride256 {
			copy(w.stride[i][:], []rune(frame[0]+frame[1]+frame[2]))
		}
		return w
	}
	// A cell is two pixels each way
	cells := func(frame [6]string) (out [9]rune) {
		for i := range out {
			x, y, bits := 2*(i%3), 2*(i/3), 0
			for q, at := range [4][2]int{{x, y}, {x + 1, y}, {x, y + 1}, {x + 1, y + 1}} {
				if frame[at[1]][at[0]] != ' ' {
					bits |= 1 << q
				}
			}
			out[i] = visual.QuadrantChars[bits]
		}
		return out
	}
	for i, frame := range visual.WalkerRest {
		w.rest[i] = cells(frame)
	}
	for i, frame := range visual.WalkerStride {
		w.stride[i] = cells(frame)
	}
	return w
}

// draw shows the figure about the cursor's cell at the frame's game time, its body
// in the color a cursor's cell would take
func (w *walker) draw(ctx *render.RenderContext, buf *render.RenderBuffer, body color.RGB) {
	now := ctx.GameTime.UnixNano()
	at := vmath.Point{X: ctx.CursorX, Y: ctx.CursorY}
	if !w.seen || now < w.last {
		w.at, w.seen, w.phase, w.rested, w.moved = at, true, 0, now, now-int64(visual.WalkerHold)
	}
	passed := now - w.last
	if w.last = now; at != w.at {
		if at.X != w.at.X {
			w.flip = at.X < w.at.X
		}
		w.at, w.moved = at, now
	}
	walking := now-w.moved < int64(visual.WalkerHold)
	switch {
	case w.phase == 0 && walking:
		w.phase = 1.0 / float64(len(w.stride))
	case w.phase > 0:
		if w.phase += float64(passed) / float64(visual.WalkerStrideTime); w.phase >= 1 {
			if w.phase = math.Mod(w.phase, 1); !walking {
				w.phase, w.rested = 0, now
			}
		}
	}

	breath := int64(visual.WalkerBreath)
	frame := &w.rest[0]
	if w.phase > 0 {
		i := int(w.phase * float64(len(w.stride)))
		if w.flip && i > 0 {
			i = len(w.stride) - i
		}
		frame = &w.stride[i]
	} else if begun := now - now%breath; w.rested <= begun && now-begun < breath/2 {
		frame = &w.rest[1]
	}
	// The chest swells with the breath whether it stands or walks, in steps too
	// small to see, so a standing figure sends a few cells a second and not a frame
	swell := math.Round(visual.WalkerSwellSteps*math.Sin(2*math.Pi*float64(now%breath)/float64(breath))) / visual.WalkerSwellSteps
	colors := [3]color.RGB{visual.RgbWalkerHead, color.Scale(body, 1-visual.WalkerSwell*(1-swell)/2), visual.RgbWalkerLegs}
	for i, glyph := range frame {
		if glyph == ' ' {
			continue
		}
		if x, y, visible := ctx.MapToScreen(at.X+i%3-1, at.Y+i/3-1); visible {
			buf.SetFgOnly(x, y, glyph, colors[i/3], terminal.AttrNone)
		}
	}
}

// IsVisible reports a cursor this run looks from, its own or the one a viewer
// follows, which the map and the mode draw
func (r *CursorRenderer) IsVisible() bool {
	return r.gameCtx.World.Resources.Player.Viewed() != 0 && !r.gameCtx.World.Resources.Config.CursorsFixed &&
		!r.gameCtx.IsSearchMode() && !r.gameCtx.IsCommandMode()
}

// Render draws the cursor at its cell; one with none, a followed Wraith's, keeps its mark
func (r *CursorRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	if !ctx.CursorValid {
		return
	}
	buf.SetWriteMask(visual.MaskUI)

	// Transform cursor position to screen coords
	screenX, screenY, visible := ctx.MapToScreen(ctx.CursorX, ctx.CursorY)
	if !visible {
		return
	}

	// 1. Determine default state (Empty Cell)
	var charAtCursor = ' '
	var cursorBgColor color.RGB

	// Default background based on mode
	if r.gameCtx.IsInsertMode() {
		cursorBgColor = visual.RgbCursorInsert
	} else {
		cursorBgColor = visual.RgbCursorNormal
	}

	var charFgColor = visual.RgbBlack

	if r.gameCtx.World.Resources.Config.Stepped() {
		if view, ok := r.gameCtx.World.Components.CursorView.GetPtr(r.gameCtx.World.Resources.Player.Viewed()); ok && view.ErrorFlashRemaining > 0 {
			cursorBgColor = visual.RgbCursorError
		}
		r.walker.draw(&ctx, buf, cursorBgColor)
		return
	}

	// 2. Scan entities at cursor position
	glyphEntity, sigilEntity := cellContent(r.gameCtx, ctx.CursorX, ctx.CursorY)

	// 3. Resolve Visuals
	if glyphEntity != 0 {
		if glyph, ok := r.gameCtx.World.Components.Glyph.GetPtr(glyphEntity); ok {
			charAtCursor = glyph.Rune
			fg := visual.GlyphColorLUT[glyph.Type][glyph.Level]

			// Cursor background takes the entity's foreground color
			cursorBgColor = fg

			// Check for Nugget (special coloring)
			if r.gameCtx.World.Components.Nugget.HasEntity(glyphEntity) {
				cursorBgColor = visual.RgbNuggetOrange
				charFgColor = visual.RgbNuggetDark
			} else {
				charFgColor = visual.RgbBlack
			}
		}
	} else if sigilEntity != 0 {
		if sigil, ok := r.gameCtx.World.Components.Sigil.GetPtr(sigilEntity); ok {
			charAtCursor = sigil.Rune
			// Cursor background takes the sigil's color
			cursorBgColor = sigil.Color
			charFgColor = visual.RgbBlack
		}
	}

	// 4. Error Flash Overlay
	cursorViewComp, ok := r.gameCtx.World.Components.CursorView.GetPtr(r.gameCtx.World.Resources.Player.Viewed())
	if ok && cursorViewComp.ErrorFlashRemaining > 0 {
		cursorBgColor = visual.RgbCursorError
		charFgColor = visual.RgbBlack
	}

	// 5. Render
	buf.SetWithBg(screenX, screenY, charAtCursor, charFgColor, cursorBgColor)
}
