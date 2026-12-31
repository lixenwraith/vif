package renderer

import (
	"cmp"
	"math"
	"slices"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// SightRenderer is the dark a scenario lays over the map and the light the cursor
// carries through it: stone under the light, dimmer out to its reach, and walls
// that stop it, standing as blocks lit on the side it falls on. It reads the light
// off the cursor's own cell, so a replay and a spectator see it as its player did.
type SightRenderer struct {
	gameCtx *engine.GameContext
	solid   bool // a console blends nothing: a cell shows as drawn or not at all

	width, height int
	last          int64 // the frame's game time, which a new game sets back

	at    vmath.Point
	seen  bool
	trail []vmath.Point

	field     sightField
	dark, lit [2]color.RGB // the ground's two tiles with no light on them, and lit whole
}

// sightField is the light on the cells about the cursor, kept while the cursor and
// the walls stand: 0 to 1, a wall's what its lit side catches of it
type sightField struct {
	key          sightKey
	x0, y0, w, h int
	wall, rim    []bool
	light, depth []float32   // depth is how much of a lit side's light a wall cell keeps
	ground       []color.RGB // the ground as a cell's light shows it
}

type sightKey struct {
	at           vmath.Point
	seen         bool
	walls, moves uint64
	mapW, mapH   int
	aspect       vmath.Aspect
}

func NewSightRenderer(ctx *engine.GameContext) *SightRenderer {
	r := &SightRenderer{gameCtx: ctx, solid: ctx.World.Resources.Config.ColorMode == terminal.ColorMode256}
	for tile := range 2 {
		r.dark[tile], r.lit[tile] = sightGround(tile, 0), sightGround(tile, visual.SightLit)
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
		r.cast(&ctx)
		r.shade(&ctx, buf)
	}
	if sight.Trail {
		r.drawTrail(&ctx, buf)
	}
}

// follow takes the cursor's cell: a step or a few along one axis carry the walk on,
// anything else, a spawn or a jump, starts a new one there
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
	case r.seen && (dx == 0 || dy == 0) && vmath.IntAbs(dx+dy) <= visual.SightStepReach:
		for p := r.at; p != at; {
			p.X, p.Y = p.X+cmp.Compare(dx, 0), p.Y+cmp.Compare(dy, 0)
			r.trail = append(r.trail, p)
		}
	default:
		r.trail = append(r.trail[:0], at)
	}
	r.at, r.seen = at, true
}

// cast lights what the cursor's light reaches: round on the screen whatever the
// cell's shape, falling off to nothing at its reach, stopped by the walls it lights
func (r *SightRenderer) cast(ctx *render.RenderContext) {
	world := r.gameCtx.World
	positions := world.Positions
	aspect := ctx.CellAspect
	if aspect <= 0 {
		aspect = vmath.RefAspect
	}
	key := sightKey{r.at, r.seen, world.Components.Wall.Version(), positions.WallMoves(), r.width, r.height, aspect}
	f := &r.field
	if f.key == key && positions.Rock() == nil {
		return
	}
	across, down := visual.SightReach, int(math.Ceil(visual.SightReach*float64(aspect)))
	f.key, f.x0, f.y0, f.w, f.h = key, r.at.X-across, r.at.Y-down, 2*across+1, 2*down+1
	n := f.w * f.h
	f.wall, f.rim = slices.Grow(f.wall[:0], n)[:n], slices.Grow(f.rim[:0], n)[:n]
	f.light, f.depth = slices.Grow(f.light[:0], n)[:n], slices.Grow(f.depth[:0], n)[:n]
	f.ground = slices.Grow(f.ground[:0], n)[:n]
	clear(f.rim)
	clear(f.light)
	clear(f.depth)
	if !r.seen {
		return
	}
	for i := range f.wall {
		x, y := f.x0+i%f.w, f.y0+i/f.w
		f.wall[i] = x < 0 || y < 0 || x >= r.width || y >= r.height ||
			positions.IsBlocked(vmath.Point{X: x, Y: y}, component.WallBlockCursor)
	}
	fall := func(x, y int) float32 {
		d := math.Hypot(float64(x-r.at.X), float64(y-r.at.Y)/float64(aspect))
		return float32(max(1-d/visual.SightReach, 0))
	}
	opaque := func(x, y int) bool { i, in := f.index(x, y); return !in || f.wall[i] }
	lit := func(x, y int) {
		if i, in := f.index(x, y); in {
			f.light[i], f.rim[i] = fall(x, y), f.wall[i]
		}
	}
	lit(r.at.X, r.at.Y)
	for _, way := range [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
		spread, reach := float64(aspect), across
		if way[0] == 0 {
			spread, reach = 1/float64(aspect), down
		}
		vmath.ShadowCast(r.at.X, r.at.Y, way[0], way[1], spread, reach, opaque, lit)
	}
	f.soak(fall)
	for i, l := range f.light {
		if l > 0 {
			f.ground[i] = sightGround(sightTile(f.x0+i%f.w, f.y0+i/f.w), float64(l))
		}
	}
}

func (f *sightField) index(x, y int) (int, bool) {
	x, y = x-f.x0, y-f.y0
	return y*f.w + x, x >= 0 && y >= 0 && x < f.w && y < f.h
}

// soak carries the light from a wall's lit side into its block, a share of it a
// cell, so the block's top shows lit from that side
func (f *sightField) soak(fall func(x, y int) float32) {
	const lost = 0.3 // a share of the light too faint to carry on
	depth := f.depth
	for i, rim := range f.rim {
		if rim {
			depth[i] = 1
		}
	}
	for share := float32(visual.SightWallDepth); share >= lost; share *= visual.SightWallDepth {
		for i := range depth {
			if !f.wall[i] || depth[i] != 0 {
				continue
			}
			x, y := i%f.w, i/f.w
			if x > 0 && depth[i-1] > share || x < f.w-1 && depth[i+1] > share ||
				y > 0 && depth[i-f.w] > share || y < f.h-1 && depth[i+f.w] > share {
				depth[i] = share
				f.light[i] = share * fall(f.x0+x, f.y0+y)
			}
		}
	}
}

// shade shows each cell in sight under the light that reaches it: a console, which
// blends nothing, shows what the light reaches as it was drawn and nothing else
func (r *SightRenderer) shade(ctx *render.RenderContext, buf *render.RenderBuffer) {
	f := &r.field
	buf.SetWriteMask(visual.MaskWall)
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	for y := minY; y <= maxY && y < r.height; y++ {
		for x := minX; x <= maxX && x < r.width; x++ {
			sx, sy, ok := ctx.MapToScreen(x, y)
			if !ok {
				continue
			}
			var l float64
			i, in := f.index(x, y)
			if in {
				l = float64(f.light[i])
			}
			dark := r.dark[sightTile(x, y)]
			// An effect is light of its own: its glyph stands as drawn on what the
			// light leaves of its cell
			var glyph terminal.Cell
			own := buf.MaskAt(sx, sy)&visual.MaskTransient != 0
			if own {
				glyph = buf.CellAt(sx, sy)
			}
			switch {
			case r.solid && l < visual.Effect256Threshold:
				buf.Shade(sx, sy, 0, visual.RgbBackground)
			case r.solid:
			case l <= 0:
				buf.Light(sx, sy, dark, 0, 1)
			case buf.MaskAt(sx, sy)&visual.MaskWall != 0:
				gain := visual.SightWallBase + visual.SightWallTop*l
				if f.rim[i] {
					gain += visual.SightWallRim * l
				}
				buf.Light(sx, sy, dark, min(3*l, 1), gain)
			default:
				buf.Light(sx, sy, f.ground[i], min(2*l, 1), 1)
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
