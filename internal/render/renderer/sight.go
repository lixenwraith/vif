package renderer

import (
	"cmp"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// SightRenderer is the dark a scenario lays over the map and the light the cursor
// carries through it (engine.SightLight): stone under the light, dimmer out to its
// reach, and walls that stop it, standing as blocks lit on the side it falls on. A
// cell the light leaves fades. An effect is light of its own, its glyph standing in
// the dark, and so is a body that glows, whole.
type SightRenderer struct {
	gameCtx *engine.GameContext
	solid   bool // a console blends nothing: a cell shows as drawn or not at all

	width, height int
	last          int64 // the frame's game time, which a new game sets back

	at    vmath.Point
	seen  bool
	trail []vmath.Point

	// A map cell's afterglow: when the light it last stood in has faded, and
	// whether that fell on it as a wall's lit side
	after []int64
	rims  []bool

	ground    [2][256]color.RGB // the ground's two tiles under each level of light
	dark, lit [2]color.RGB      // and with none on them, and lit whole
}

func NewSightRenderer(ctx *engine.GameContext) *SightRenderer {
	r := &SightRenderer{gameCtx: ctx, solid: ctx.World.Resources.Config.ColorMode == terminal.ColorMode256}
	for tile := range 2 {
		for level := range r.ground[tile] {
			r.ground[tile][level] = sightGround(tile, float64(level)/255)
		}
		r.dark[tile], r.lit[tile] = r.ground[tile][0], sightGround(tile, visual.SightLit)
	}
	return r
}

// sightGround is one of the ground's two tiles under light l, 0 to 1
func sightGround(tile int, l float64) color.RGB {
	c := color.Scale(visual.RgbSightFloor, visual.SightAmbient+(1-visual.SightAmbient)*l*l)
	c = c.Lerp(visual.RgbSightDark, visual.SightDusk*(1-l))
	if tile == 0 {
		c = color.Scale(c, visual.SightTileDim)
	}
	return c
}

func sightTile(x, y int) int { return (x/visual.SightTileW + y/visual.SightTileH) & 1 }

// Render follows the cursor's steps every frame, so a trail holds the walk begun in
// the dark, then lays the light over the map and draws the trail
func (r *SightRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	now := ctx.GameTime.UnixNano()
	r.follow(&ctx, now)
	sight := r.gameCtx.World.Resources.View.Sight
	switch {
	case sight.Lit && !r.solid:
		r.flood(&ctx, buf)
	case sight.Dark && !sight.Lit:
		r.shade(&ctx, buf, now, 1-sight.Dim)
	}
	if sight.Trail {
		r.drawTrail(&ctx, buf)
	}
}

// follow takes the cursor's cell: a step or a few along one axis carry the walk on,
// anything else, a spawn or a jump, starts a new one there with no light left behind
func (r *SightRenderer) follow(ctx *render.RenderContext, now int64) {
	if ctx.MapWidth != r.width || ctx.MapHeight != r.height || now < r.last {
		r.width, r.height = ctx.MapWidth, ctx.MapHeight
		r.seen = false
	}
	r.last = now
	if !ctx.CursorValid {
		return
	}
	at := vmath.Point{X: ctx.CursorX, Y: ctx.CursorY}
	dx, dy := at.X-r.at.X, at.Y-r.at.Y
	switch {
	case r.seen && dx == 0 && dy == 0:
		return
	case r.seen && (dx == 0 || dy == 0) && vmath.IntAbs(dx+dy) <= parameter.SightStepReach:
		for p := r.at; p != at; {
			p.X, p.Y = p.X+cmp.Compare(dx, 0), p.Y+cmp.Compare(dy, 0)
			r.trail = append(r.trail, p)
		}
	default:
		r.trail = append(r.trail[:0], at)
		clear(r.after)
	}
	r.at, r.seen = at, true
}

// shade shows each cell in sight under the light that reaches it, bright of it, or
// under what is left of the light that last did, which fades: a console, which
// blends nothing, shows such a cell as it was drawn and nothing else
func (r *SightRenderer) shade(ctx *render.RenderContext, buf *render.RenderBuffer, now int64, bright float64) {
	light := &r.gameCtx.World.Resources.View.Light
	if n := r.width * r.height; len(r.after) != n {
		r.after, r.rims = make([]int64, n), make([]bool, n)
	}
	fade := float64(visual.SightFade)
	buf.SetWriteMask(visual.MaskWall)
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	for y := minY; y <= maxY && y < r.height; y++ {
		for x := minX; x <= maxX && x < r.width; x++ {
			sx, sy, ok := ctx.MapToScreen(x, y)
			if !ok {
				continue
			}
			l, rim := light.On(x, y)
			l *= bright
			cell := y*r.width + x
			if end := now + int64(l*fade); l > 0 && end >= r.after[cell] {
				r.after[cell], r.rims[cell] = end, rim
			}
			if glow := float64(r.after[cell]-now) / fade; glow > l {
				l, rim = min(glow, 1), r.rims[cell]
			}
			tile := sightTile(x, y)
			dark := r.dark[tile]
			// An effect is light of its own: its glyph stands as drawn on what the
			// light leaves of its cell, and a glowing body's cell whole
			var glyph terminal.Cell
			mask := buf.MaskAt(sx, sy)
			own := mask&visual.MaskTransient != 0
			if own && mask&visual.MaskComposite != 0 {
				continue
			}
			if own {
				glyph = buf.CellAt(sx, sy)
			}
			switch {
			case r.solid && l < visual.Effect256Threshold:
				buf.Shade(sx, sy, 0, visual.RgbBackground)
			case r.solid:
			case l <= 0:
				buf.Light(sx, sy, dark, 0, 1)
			case mask&visual.MaskWall != 0:
				gain := visual.SightWallBase + visual.SightWallTop*l
				if rim {
					gain += visual.SightWallRim * l
				}
				buf.Light(sx, sy, dark, min(3*l, 1), gain)
			default:
				buf.Light(sx, sy, r.ground[tile][int(l*255+0.5)], min(2*l, 1), 1)
			}
			if own {
				buf.SetFgOnly(sx, sy, glyph.Rune, glyph.Fg, glyph.Attrs&^terminal.AttrBg256)
			}
		}
	}
}

// flood shows the whole map under one even light, its walls' tops as lit as its ground
func (r *SightRenderer) flood(ctx *render.RenderContext, buf *render.RenderBuffer) {
	buf.SetWriteMask(visual.MaskWall)
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	for y := minY; y <= maxY && y < r.height; y++ {
		for x := minX; x <= maxX && x < r.width; x++ {
			sx, sy, ok := ctx.MapToScreen(x, y)
			switch {
			case !ok:
			case buf.MaskAt(sx, sy)&visual.MaskWall != 0:
				buf.Light(sx, sy, r.dark[sightTile(x, y)], 1, visual.SightWallBase+visual.SightWallTop*visual.SightLit)
			default:
				buf.Light(sx, sy, r.lit[sightTile(x, y)], 1, 1)
			}
		}
	}
}

// drawTrail draws the cells the cursor walked, where it began marked
func (r *SightRenderer) drawTrail(ctx *render.RenderContext, buf *render.RenderBuffer) {
	for i, p := range r.trail {
		mark, rgb := visual.SightTrailRune, visual.RgbSightTrail
		if i == 0 {
			mark, rgb = visual.SightStartRune, visual.RgbSightStart
		}
		if sx, sy, ok := ctx.MapToScreen(p.X, p.Y); ok {
			buf.SetFgOnly(sx, sy, mark, rgb, terminal.AttrNone)
		}
	}
}
