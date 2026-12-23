package renderer

import (
	"math"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// RayRenderer draws every ray in flight from its RayComponent: a white core with
// palette-colored sides where the ray widens, brighter the more charges fired it
// and fading over its last quarter. A warning is the core line alone. Walls stay clear.
type RayRenderer struct {
	gameCtx  *engine.GameContext
	drawCell rayCellRenderer
}

// rayLook is the colors a ray draws in: its core, and its sides where it widens,
// which a warning's line takes too, and the piece that runs along it, if any. A
// console draws no piece: on its few reds one read as a hole in the ray.
type rayLook struct {
	core, sides, piece color.RGB
	core256, sides256  uint8
}

// rayBeads are the pieces running out along a ray: each lit full at its middle and
// half at half columns either side, fading out at twice that, gap columns from the
// next, the first ran columns out, a step along the ray covering pace columns; with
// no gap none runs
type rayBeads struct{ gap, half, ran, pace float64 }

// from is how far a step stands past the middle of the bead behind it
func (b *rayBeads) from(step int) float64 {
	if b.gap <= 0 {
		return 0
	}
	return math.Mod(float64(step)*b.pace-b.ran+b.gap, b.gap)
}

// next is from for the step after one standing away past its bead: a pace on, as a
// modulo each step would cost the sweep a tenth of its frame
func (b *rayBeads) next(away float64) float64 {
	if away += b.pace; away >= b.gap {
		away -= b.gap
	}
	return away
}

// lit is how lit a step standing away past a bead's middle is, 0 to 1
func (b *rayBeads) lit(away float64) float64 {
	if b.gap <= 0 {
		return 0
	}
	t := min(away, b.gap-away) / (2 * b.half)
	if t >= 1 {
		return 0
	}
	return 1 - t*t*(3-2*t)
}

// rayCellRenderer draws one ray cell in the color mode chosen at construction: c at
// alpha where colors blend, the console entry where they do not
type rayCellRenderer func(buf *render.RenderBuffer, screenX, screenY int, alpha float64, c color.RGB, entry uint8)

var rayLooks = [component.PaletteCount]rayLook{
	component.PalettePositive: {core: visual.RgbRayCore, sides: visual.RgbRayPositive, core256: visual.Ray256Core, sides256: visual.Ray256Positive},
	component.PaletteNegative: {core: visual.RgbRayCore, sides: visual.RgbRayNegative, core256: visual.Ray256Core, sides256: visual.Ray256Negative},
	component.PaletteHostile:  {core: visual.RgbRayCore, sides: visual.RgbRayHostile, core256: visual.Ray256Core, sides256: visual.Ray256Hostile},
}

func NewRayRenderer(gameCtx *engine.GameContext) *RayRenderer {
	return &RayRenderer{gameCtx: gameCtx, drawCell: rayCellFor(gameCtx.World.Resources.Config.ColorMode)}
}

// rayCellFor is the ray cell drawn in a color mode
func rayCellFor(mode terminal.ColorMode) rayCellRenderer {
	if mode == terminal.ColorMode256 {
		return rayCell256
	}
	return rayCellTrueColor
}

func rayCellTrueColor(buf *render.RenderBuffer, screenX, screenY int, alpha float64, c color.RGB, _ uint8) {
	// The ground's block glyph would keep its own color over the ray, so its cell goes to
	// one tone
	if buf.GroundBlock(screenX, screenY) {
		cell := buf.CellAt(screenX, screenY)
		buf.SetWithBg(screenX, screenY, 0, cell.Fg, color.Lerp(cell.Bg, cell.Fg, 0.5))
	}
	buf.Set(screenX, screenY, 0, visual.RgbBlack, c, render.BlendScreen, alpha, terminal.AttrNone)
}

// rayCell256 fills a cell solid where its blend would show
func rayCell256(buf *render.RenderBuffer, screenX, screenY int, alpha float64, _ color.RGB, entry uint8) {
	if alpha >= visual.Effect256Threshold {
		buf.SetBg256(screenX, screenY, entry)
	}
}

// Render draws every ray this instance holds: its own cursors' and every mount's
func (r *RayRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	rays := r.gameCtx.World.Components.Ray
	if rays.CountEntities() == 0 {
		return
	}

	buf.SetWriteMask(visual.MaskTransient)
	gameTimeMs := r.gameCtx.World.Resources.Time.GameTime.UnixMilli()
	flicker := 0.85 + 0.15*vmath.Sin(float64(gameTimeMs%120)/120*vmath.TwoPi)
	rays.Each(func(_ core.Entity, b *component.RayComponent) bool {
		if b.Duration <= 0 || b.Palette >= component.PaletteCount {
			return true
		}
		left := float64(b.Remaining) / float64(b.Duration)
		look := &rayLooks[b.Palette]
		if b.Phase == component.RayWarning {
			// Brightens toward the strike so the lane reads as a countdown
			drawRay(ctx, buf, r.gameCtx.World, r.drawCell, &b.Ray, b.Stemless, look, rayBeads{}, (0.7-0.4*left)*flicker, 0, true)
			return true
		}
		sides := min(0.55+0.15*float64(b.Scale-1), 1)
		drawRay(ctx, buf, r.gameCtx.World, r.drawCell, &b.Ray, b.Stemless, look, rayBeads{}, min(4*left, 1)*flicker, sides, false)
		return true
	})
}

// drawRay draws a ray's cells in a look, from its knee out when stemless: a warning's
// core only, its sides at sides of the core's alpha, and the beads blended into it
// in the look's piece color
func drawRay(ctx render.RenderContext, buf *render.RenderBuffer, world *engine.World, cell rayCellRenderer,
	ray *vmath.Ray, stemless bool, look *rayLook, beads rayBeads, alpha, sides float64, warning bool) {
	positions, carry := world.Positions, rockCarry(ctx, world)
	first := 1
	if stemless {
		first = max(ray.Knee, 1)
	}
	sideX, sideY := ray.Across()
	away := beads.from(first)
	for i := first; i <= ray.Length; i, away = i+1, beads.next(away) {
		half := ray.Half(i)
		if warning {
			half = 0
		}
		bead := beads.lit(away)
		lineX, lineY := ray.Center(i)
		for across := -half; across <= half; across++ {
			// The ray's own line was traced clear to its length, but for rock carried since
			x, y := lineX+across*sideX, lineY+across*sideY
			if x < 0 || y < 0 || x >= ctx.MapWidth || y >= ctx.MapHeight || (across != 0 || carry != 0) &&
				positions.BlocksCarried(vmath.Point{X: x, Y: y}, carry, component.WallBlockKinetic) {
				continue
			}
			screenX, screenY, visible := ctx.MapToScreen(x, y)
			if !visible {
				continue
			}
			a, c, entry := alpha, look.core, look.core256
			switch {
			case warning:
				c, entry = look.sides, visual.Ray256Warning
			case across != 0:
				a, c, entry = a*sides, look.sides, look.sides256
			}
			if bead > 0 {
				c = c.Lerp(look.piece, bead)
			}
			cell(buf, screenX, screenY, a, c, entry)
		}
	}
}
