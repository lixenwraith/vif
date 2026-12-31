package renderer

import (
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// BehaviorRenderer draws the data species, each body from its program's prototype
type BehaviorRenderer struct {
	gameCtx *engine.GameContext
	paint   lookPainter
	body    bodyPainter
}

func NewBehaviorRenderer(gameCtx *engine.GameContext) *BehaviorRenderer {
	return &BehaviorRenderer{
		gameCtx: gameCtx, paint: newLookPainter(gameCtx.World.Resources.Config.ColorMode), body: bodyPainter{gameCtx: gameCtx},
	}
}

// Render draws each instance's members from the frame it shows in its look, or in
// truecolor the body its look names in their place, the hit flash, then the enraged
// color, tinting it
func (r *BehaviorRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	if world.Components.Behavior.CountEntities() == 0 {
		return
	}
	prototypes := world.Resources.Behaviors

	buf.SetWriteMask(visual.MaskComposite)
	r.body.begin()

	world.Components.Behavior.Each(func(header core.Entity, b *component.BehaviorComponent) bool {
		h, hasHeader := world.Components.Header.GetPtr(header)
		combat, hasCombat := world.Components.Combat.GetPtr(header)
		if !hasHeader || !hasCombat || int(b.Program) >= len(prototypes) {
			return true
		}
		p := &prototypes[b.Program]

		var tint color.RGB
		hit := combat.RemainingHitFlash > 0
		switch {
		case hit:
			tint = hitFlashColor(combat.RemainingHitFlash)
		case combat.IsEnraged:
			tint = visual.RgbCombatEnraged
		}

		if p.Look.Body != 0 && !r.paint.console {
			buf.SetWriteMask(visual.MaskComposite)
			r.body.draw(&ctx, buf, header, b, p, tint, hit || combat.IsEnraged)
			return true
		}
		// A glowing body's frames are effects, light of their own: sight keeps a
		// glyph standing in the dark, and a cell with a background whole
		glyphs, filled := visual.MaskComposite, visual.MaskComposite
		if p.Glow {
			glyphs, filled = visual.MaskTransient, visual.MaskTransient|visual.MaskComposite
		}
		frame := p.Look.Frames[b.PatternIndex%len(p.Look.Frames)]
		for _, member := range h.MemberEntries {
			if member.Entity == 0 {
				continue
			}
			pos, ok := world.Positions.GetPosition(member.Entity)
			if !ok {
				continue
			}
			screenX, screenY, visible := ctx.MapToScreen(pos.X, pos.Y)
			if !visible {
				continue
			}
			row, col := member.OffsetY+p.Footprint.HeaderY, member.OffsetX+p.Footprint.HeaderX
			if row < 0 || row >= p.Footprint.Height || col < 0 || col >= p.Footprint.Width {
				continue
			}
			cell := &frame[row*p.Footprint.Width+col]
			if buf.SetWriteMask(glyphs); cell.Bg >= 0 {
				buf.SetWriteMask(filled)
			}
			r.paint.cell(buf, screenX, screenY, &p.Look, cell, tint, hit || combat.IsEnraged, hit)
		}
		return true
	})
	r.body.end()
}

// lookPainter draws a look's cells, a data species' and an eye's alike: a cell's
// background, then its glyph in its palette color or in tint where tinted. A
// 256-color host draws a look's console glyphs, in its console pair where it has
// one, which reads on every console palette, and shows a hit by reversing a glyph.
type lookPainter struct{ console bool }

func newLookPainter(mode terminal.ColorMode) lookPainter {
	return lookPainter{console: mode == terminal.ColorMode256}
}

func (p lookPainter) cell(buf *render.RenderBuffer, x, y int, look *component.Look, cell *component.LookCell, tint color.RGB, tinted, hit bool) {
	glyph := cell.Rune
	if p.console {
		glyph = cell.Rune256
	}
	if p.console && look.Console {
		if cell.Bg >= 0 {
			buf.SetBg256(x, y, look.Bg256)
		}
		if glyph == 0 {
			return
		}
		fg, attr := color.RGB{R: look.Fg256}, terminal.AttrFg256|cell.Attr
		switch {
		case hit:
			attr |= terminal.AttrReverse
		case tinted:
			fg, attr = tint, cell.Attr
		}
		buf.SetFgOnly(x, y, glyph, fg, attr)
		return
	}
	if cell.Bg >= 0 {
		buf.SetBgOnly(x, y, look.Bg[cell.Bg])
	}
	if glyph == 0 {
		return
	}
	fg := look.Color
	switch {
	case tinted:
		fg = tint
	case cell.Fg >= 0:
		fg = look.Fg[cell.Fg]
	}
	buf.SetFgOnly(x, y, glyph, fg, cell.Attr)
}
