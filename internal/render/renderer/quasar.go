package renderer

import (
	"math"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// QuasarRenderer draws a quasar's zap range and its body: a disk across its middle
// row and jets up and down its middle column, glowing past it in true color
type QuasarRenderer struct {
	gameCtx *engine.GameContext
	zapCell quasarZapCellRenderer
	console bool
}

// quasarZapCellRenderer draws one zap range border cell in the color mode chosen at construction
type quasarZapCellRenderer func(buf *render.RenderBuffer, screenX, screenY int, armed bool)

// NewQuasarRenderer creates the renderer
func NewQuasarRenderer(gameCtx *engine.GameContext) *QuasarRenderer {
	r := &QuasarRenderer{gameCtx: gameCtx, zapCell: zapCellTrueColor}
	if gameCtx.World.Resources.Config.ColorMode == terminal.ColorMode256 {
		r.zapCell, r.console = zapCell256, true
	}
	return r
}

func zapCellTrueColor(buf *render.RenderBuffer, screenX, screenY int, armed bool) {
	c := visual.RgbDrain
	if armed {
		c = visual.RgbCombatEnraged
	}
	buf.Set(screenX, screenY, 0, visual.RgbBlack, c, render.BlendScreen, 0.4, terminal.AttrNone)
}

// zapCell256 draws the border solid: the console shows its 40% blend as black
func zapCell256(buf *render.RenderBuffer, screenX, screenY int, armed bool) {
	c := visual.QuasarZap256Idle
	if armed {
		c = visual.QuasarZap256Armed
	}
	buf.SetBg256(screenX, screenY, c)
}

// Render draws each quasar's zap range, its glow and its body
func (r *QuasarRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	quasars := r.gameCtx.World.Components.Quasar
	if quasars.CountEntities() == 0 {
		return
	}

	buf.SetWriteMask(visual.MaskComposite)
	since, _ := sinceTick(ctx, r.gameCtx.World.Resources.Time)

	quasars.Each(func(headerEntity core.Entity, quasarComp *component.QuasarComponent) bool {
		headerComp, ok := r.gameCtx.World.Components.Header.GetPtr(headerEntity)
		if !ok {
			return true
		}

		headerPos, ok := r.gameCtx.World.Positions.GetPosition(headerEntity)
		if !ok {
			return true
		}

		combatComp, ok := r.gameCtx.World.Components.Combat.GetPtr(headerEntity)
		if !ok {
			return true
		}

		r.renderZapRange(ctx, buf, headerPos.X, headerPos.Y, quasarComp)
		look := lookAt(ctx, since, quasarComp, combatComp)
		if x, y, ok := r.bodyAt(headerComp); ok && !r.console {
			look.renderGlow(ctx, buf, x, y)
		}
		r.renderMembers(ctx, buf, headerComp, &look)
		return true
	})
}

// renderZapRange renders zap range ellipse boundary
func (r *QuasarRenderer) renderZapRange(ctx render.RenderContext, buf *render.RenderBuffer, headerX, headerY int, quasar *component.QuasarComponent) {
	// Same state color as the quasar itself
	armed := quasar.Machine.State != component.QuasarHoming

	// Adaptive threshold calculation for consistent visual border width, target visual width in cells
	borderHalfWidth := float64(parameter.QuasarZapBorderWidthCells) / 2.0

	// Calculate delta in normalized space: visual_width / radius
	if quasar.ZapRadius == 0.0 {
		return
	}
	borderDelta := borderHalfWidth / quasar.ZapRadius

	innerThreshold := 1.0 - borderDelta
	outerThreshold := 1.0 + borderDelta

	// Dynamic bounding box in grid cells
	rVisual := quasar.ZapRadius
	radiusCells := int(math.Floor(rVisual))
	rxCells := radiusCells + parameter.QuasarBorderPaddingCells
	ryCells := radiusCells/2 + parameter.QuasarBorderPaddingCells

	// Bounding box in map coords
	mapMinX := headerX - rxCells
	mapMaxX := headerX + rxCells
	mapMinY := headerY - ryCells
	mapMaxY := headerY + ryCells
	visibleMinX, visibleMinY, visibleMaxX, visibleMaxY := ctx.VisibleMapBounds()
	mapMinX = max(mapMinX, visibleMinX)
	mapMaxX = min(mapMaxX, visibleMaxX)
	mapMinY = max(mapMinY, visibleMinY)
	mapMaxY = min(mapMaxY, visibleMaxY)
	if mapMinX > mapMaxX || mapMinY > mapMaxY {
		return
	}

	// The radius spans the map and the band is two cells wide, so each row walks
	// only the cells the band test admits rather than every cell of the box
	for mapY := mapMinY; mapY <= mapMaxY; mapY++ {
		dyCirc := ctx.CellAspect.Circular(float64(mapY - headerY))
		lo, hi, ok := zapBand(dyCirc, quasar.ZapRadius, innerThreshold, outerThreshold)
		if !ok {
			continue
		}
		if lo == 0 {
			r.zapRow(ctx, buf, mapY, max(headerX-hi, mapMinX), min(headerX+hi, mapMaxX), armed)
			continue
		}
		r.zapRow(ctx, buf, mapY, max(headerX-hi, mapMinX), min(headerX-lo, mapMaxX), armed)
		r.zapRow(ctx, buf, mapY, max(headerX+lo, mapMinX), min(headerX+hi, mapMaxX), armed)
	}
}

// zapBand is the range of |dx| the band test admits on a row dyCirc from the
// center. The test is monotone in |dx|, so the ellipse's crossing, taken as an
// estimate, is corrected a step at a time against the test itself.
func zapBand(dyCirc, radius, inner, outer float64) (lo, hi int, ok bool) {
	norm := func(dx int) float64 { return vmath.Magnitude(float64(dx), dyCirc) / radius }
	hi = int(math.Sqrt(max(outer*outer*radius*radius-dyCirc*dyCirc, 0)))
	for hi >= 0 && norm(hi) > outer {
		hi--
	}
	for norm(hi+1) <= outer {
		hi++
	}
	if hi < 0 {
		return 0, -1, false
	}
	if in := inner * radius; in*in > dyCirc*dyCirc {
		lo = int(math.Sqrt(in*in - dyCirc*dyCirc))
	}
	for lo > 0 && norm(lo-1) >= inner {
		lo--
	}
	for lo <= hi && norm(lo) < inner {
		lo++
	}
	return lo, hi, lo <= hi
}

// zapRow draws the band's cells of one row from x0 to x1 inclusive
func (r *QuasarRenderer) zapRow(ctx render.RenderContext, buf *render.RenderBuffer, mapY, x0, x1 int, armed bool) {
	for mapX := x0; mapX <= x1; mapX++ {
		if screenX, screenY, visible := ctx.MapToScreen(mapX, mapY); visible {
			r.zapCell(buf, screenX, screenY, armed)
		}
	}
}

// quasarLook is what a quasar shows in a frame: how far a charge has heated it,
// how far its disk, jets and core have turned, and its hit flash
type quasarLook struct {
	aspect          vmath.Aspect
	front           float64 // the heat front's distance from the core, cool past it
	armed           bool    // hot through, as it zaps
	disk, jet, core float64 // turns
	hit             time.Duration
}

// lookAt reads a quasar's look off its machine. A charge runs its motion up to
// visual.QuasarArmedRate times as fast and a zap holds it there; the phase is the
// rate's integral, so the motion never leaps forward.
func lookAt(ctx render.RenderContext, since time.Duration, q *component.QuasarComponent, combat *component.CombatComponent) quasarLook {
	l := quasarLook{aspect: ctx.CellAspect, hit: combat.RemainingHitFlash}
	k, run, ahead := visual.QuasarArmedRate-1, (q.Machine.Elapsed + since).Seconds(), 0.0
	switch q.Machine.State {
	case component.QuasarCharging:
		if charge := q.Machine.Duration.Seconds(); charge > 0 {
			run = min(run, charge)
			ahead = k * run * run / (2 * charge)
			l.front = run / charge * (quasarReach(ctx.CellAspect) + 1)
		}
	case component.QuasarZapping:
		ahead, l.armed = k*(parameter.QuasarChargeDuration.Seconds()/2+run), true
	}
	ns := ctx.GameTime.UnixNano()
	turns := func(period time.Duration) float64 {
		return float64(ns%int64(period))/float64(period) + ahead/period.Seconds()
	}
	l.disk, l.jet, l.core = turns(visual.QuasarDiskPeriod), turns(visual.QuasarJetPeriod), turns(visual.QuasarCoreBeat)
	return l
}

// quasarReach is how far a body's corner stands from its core, in column units
func quasarReach(aspect vmath.Aspect) float64 {
	return math.Hypot(parameter.QuasarHeaderOffsetX, aspect.Circular(parameter.QuasarHeaderOffsetY))
}

// heat is how hot the plasma d column units from the core burns, 0 homing to 1 armed
func (l *quasarLook) heat(d float64) float64 {
	if l.armed {
		return 1
	}
	return min(max(l.front-d, 0), 1)
}

// quasarRamp is the plasma's color at v, 0 its void to 1 its core, heat of the way
// from the homing ramp to the armed one
func quasarRamp(v, heat float64) color.RGB {
	last := len(visual.RgbQuasarCool) - 1
	v = min(max(v, 0), 1) * float64(last)
	i := min(int(v), last-1)
	f := v - float64(i)
	cool := visual.RgbQuasarCool[i].Lerp(visual.RgbQuasarCool[i+1], f)
	return cool.Lerp(visual.RgbQuasarHot[i].Lerp(visual.RgbQuasarHot[i+1], f), heat)
}

// beat is how lit a jet's beat leaves it d column units out, 0 to 1
func (l *quasarLook) beat(d float64) float64 {
	return 0.5 + 0.5*math.Sin(vmath.TwoPi*(l.jet-d/visual.QuasarJetWave))
}

// clump is how lit the clump running round the disk leaves a disk cell dx columns
// off the core: it crosses the near side left to right, the side turning toward the
// eye and brighter, and passes behind the core
func (l *quasarLook) clump(dx int) float64 {
	sin, cos := math.Sincos(vmath.TwoPi * l.disk)
	if sin >= 0 {
		return 0
	}
	return max(1-math.Abs(float64(dx)-(parameter.QuasarHeaderOffsetX+0.4)*cos)/1.2, 0)
}

// renderGlow screens the disk's and the jets' glow past the body along its middle
// row and column, as far in column units each way, and a halo round it
func (l *quasarLook) renderGlow(ctx render.RenderContext, buf *render.RenderBuffer, headerX, headerY int) {
	edge := parameter.QuasarHeaderOffsetX + 0.5
	fade := func(d, reach float64) float64 { return min(max((reach-d)/(reach-edge), 0), 1) }
	cols, rows := int(math.Floor(visual.QuasarGlowReach)), int(l.aspect.FromCircular(visual.QuasarGlowReach))
	for dy := -rows; dy <= rows; dy++ {
		for dx := -cols; dx <= cols; dx++ {
			if vmath.IntAbs(dx) <= parameter.QuasarHeaderOffsetX && vmath.IntAbs(dy) <= parameter.QuasarHeaderOffsetY {
				continue
			}
			d := math.Hypot(float64(dx), l.aspect.Circular(float64(dy)))
			h := l.heat(d)
			c, alpha := quasarRamp(0.5, h), visual.QuasarHaloAlpha*fade(d, visual.QuasarHaloReach)
			switch {
			case dy == 0:
				alpha = visual.QuasarGlowAlpha * fade(d, visual.QuasarGlowReach)
			case dx == 0:
				c, alpha = quasarRamp(0.75, h), visual.QuasarGlowAlpha*fade(d, visual.QuasarGlowReach)*(0.6+0.4*l.beat(d))
			}
			if alpha <= 0 {
				continue
			}
			if screenX, screenY, visible := ctx.MapToScreen(headerX+dx, headerY+dy); visible {
				buf.SetBgScreen(screenX, screenY, c, visual.RgbBackground, alpha)
			}
		}
	}
}

// bodyAt is the core's cell as the members stand: the composite system moves them
// before the quasar system moves the header, so while it moves they trail it a tick
func (r *QuasarRenderer) bodyAt(header *component.HeaderComponent) (x, y int, ok bool) {
	for _, m := range header.MemberEntries {
		if m.Entity == 0 {
			continue
		}
		if pos, found := r.gameCtx.World.Positions.GetPosition(m.Entity); found {
			return pos.X - int(m.OffsetX), pos.Y - int(m.OffsetY), true
		}
	}
	return 0, 0, false
}

// renderMembers draws the body over its members' cells
func (r *QuasarRenderer) renderMembers(ctx render.RenderContext, buf *render.RenderBuffer, headerComp *component.HeaderComponent, l *quasarLook) {
	for _, member := range headerComp.MemberEntries {
		if member.Entity == 0 {
			continue
		}
		pos, ok := r.gameCtx.World.Positions.GetPosition(member.Entity)
		if !ok {
			continue
		}
		screenX, screenY, visible := ctx.MapToScreen(pos.X, pos.Y)
		if !visible {
			continue
		}
		dx, dy := int(member.OffsetX), int(member.OffsetY)
		ch := visual.QuasarChars[dy+parameter.QuasarHeaderOffsetY][dx+parameter.QuasarHeaderOffsetX]
		if r.console {
			l.cell256(buf, screenX, screenY, dx, dy, ch)
			continue
		}
		fg, bg := l.cellTrueColor(dx, dy)
		if ch == 0 {
			ch = ' '
		}
		buf.SetWithBg(screenX, screenY, ch, fg, bg)
	}
}

// cellTrueColor is the colors of the body's cell dx, dy off the core
func (l *quasarLook) cellTrueColor(dx, dy int) (fg, bg color.RGB) {
	d := math.Hypot(float64(dx), l.aspect.Circular(float64(dy)))
	h := l.heat(d)
	core := quasarRamp(1, h)
	switch {
	case dx == 0 && dy == 0:
		fg, bg = visual.RgbWhite, quasarRamp(0.86*(0.9+0.1*math.Sin(vmath.TwoPi*l.core)), h)
	case dy == 0:
		lit := l.clump(dx)
		bg = quasarRamp(0.66-0.1*float64(vmath.IntAbs(dx))-0.08*float64(dx), h).Lerp(core, 0.55*lit)
		fg = core.Lerp(quasarRamp(0.75, h), 0.3+0.1*float64(dx)).Lerp(visual.RgbWhite, lit)
	case dx == 0:
		w := l.beat(d)
		fg, bg = core.Lerp(visual.RgbWhite, w), quasarRamp(0.42+0.22*w, h)
	default:
		bg = quasarRamp(0.2-0.04*float64(vmath.IntAbs(dx)), h)
	}
	if l.hit > 0 {
		flash := hitFlashColor(l.hit)
		fg, bg = flash, bg.Lerp(flash, visual.QuasarHitTint)
	}
	return fg, bg
}

// cell256 draws the body's cell dx, dy off the core in a console pair: the cross's
// lines lit where the clump or a beat passes, and reversed by a hit
func (l *quasarLook) cell256(buf *render.RenderBuffer, x, y, dx, dy int, ch rune) {
	d := math.Hypot(float64(dx), l.aspect.Circular(float64(dy)))
	pair := &visual.Quasar256[0]
	if l.heat(d) >= 0.5 {
		pair = &visual.Quasar256[1]
	}
	ground, line := pair.Arm, pair.Line
	switch {
	case dx == 0 && dy == 0, dy == 0 && l.clump(dx) > 0.5, dx == 0 && l.beat(d) > 0.6:
		line = pair.Lit
	case ch == 0:
		ground, ch = pair.Corner, ' '
	}
	attr := terminal.AttrFg256
	if l.hit > 0 {
		attr |= terminal.AttrReverse
	}
	buf.SetBg256(x, y, ground)
	buf.SetFgOnly(x, y, ch, color.RGB{R: line}, attr)
}
