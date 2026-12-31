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
// that stop it, standing as blocks lit on the side it falls on. The light flows
// ahead of a walking cursor as far as it is focused, and a cell it leaves fades.
// It reads the light off the cursor's own cell, so a replay and a spectator see it
// as its player did.
type SightRenderer struct {
	gameCtx *engine.GameContext
	solid   bool // a console blends nothing: a cell shows as drawn or not at all

	width, height int
	last          int64 // the frame's game time, which a new game sets back

	at    vmath.Point
	seen  bool
	trail []vmath.Point

	// The walk: the way of the cursor's last step as the screen shows it, when it
	// was taken, and the way the light leans, eased after it, whole at length 1
	way, lean [2]float64
	stepped   int64

	field sightField
	// A map cell's afterglow: when the light it last stood in has faded, and
	// whether that fell on it as a wall's lit side
	after []int64
	rims  []bool

	ground    [2][256]color.RGB // the ground's two tiles under each level of light
	dark, lit [2]color.RGB      // and with none on them, and lit whole
}

// sightField is the light on the cells about the cursor, kept while the cursor, the
// walls and the light's shape stand: 0 to 1, a wall's what its lit side catches of it
type sightField struct {
	key          sightKey
	x0, y0, w, h int
	wall, rim    []bool
	light, depth []float32 // depth is how much of a lit side's light a wall cell keeps
}

type sightKey struct {
	at           vmath.Point
	seen         bool
	walls, moves uint64
	mapW, mapH   int
	aspect       vmath.Aspect
	reach        float64
	lean         [2]float64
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
	passed := max(now-r.last, 0)
	r.follow(&ctx, now)
	sight := r.gameCtx.World.Resources.View.Sight
	switch {
	case sight.Lit && !r.solid:
		r.flood(&ctx, buf)
	case sight.Dark && !sight.Lit:
		r.walk(now, passed)
		r.cast(&ctx, &sight)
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
	case r.seen && (dx == 0 || dy == 0) && vmath.IntAbs(dx+dy) <= visual.SightStepReach:
		for p := r.at; p != at; {
			p.X, p.Y = p.X+cmp.Compare(dx, 0), p.Y+cmp.Compare(dy, 0)
			r.trail = append(r.trail, p)
		}
		r.way, r.stepped = [2]float64{float64(cmp.Compare(dx, 0)), float64(cmp.Compare(dy, 0))}, now
	default:
		r.trail = append(r.trail[:0], at)
		r.way, r.lean = [2]float64{}, [2]float64{}
		clear(r.after)
	}
	r.at, r.seen = at, true
}

// walk eases the light's lean after the cursor's walk: to the way of a step taken
// within SightWalkHold, and back to none once it stands
func (r *SightRenderer) walk(now, passed int64) {
	var to [2]float64
	if now-r.stepped < int64(visual.SightWalkHold) {
		to = r.way
	}
	ease := 1 - math.Exp(-float64(passed)/float64(visual.SightLeanEase))
	for i := range r.lean {
		r.lean[i] += (to[i] - r.lean[i]) * ease
	}
	if math.Hypot(r.lean[0]-to[0], r.lean[1]-to[1]) < visual.SightLeanStill {
		r.lean = to
	}
}

// cast lights what the cursor's light reaches: round on the screen whatever the
// cell's shape, falling off to nothing at its reach, stopped by the walls it
// lights. Leaning, it keeps a pool round the cursor and reaches further the way it
// leans, by as much as holds its area.
func (r *SightRenderer) cast(ctx *render.RenderContext, sight *engine.SightState) {
	world := r.gameCtx.World
	positions := world.Positions
	aspect := ctx.CellAspect
	if aspect <= 0 {
		aspect = vmath.RefAspect
	}
	reach := visual.SightReach * (1 - sight.Shrink)
	lean := [2]float64{r.lean[0] * sight.Focus, r.lean[1] * sight.Focus}
	key := sightKey{r.at, r.seen, world.Components.Wall.Version(), positions.WallMoves(), r.width, r.height, aspect, reach, lean}
	f := &r.field
	if f.key == key && positions.Rock() == nil {
		return
	}
	focus := math.Hypot(lean[0], lean[1])
	far := reach * (1 + focus*(visual.SightLeanAhead-1))
	across, down := int(math.Ceil(far)), int(math.Ceil(far*float64(aspect)))
	f.key, f.x0, f.y0, f.w, f.h = key, r.at.X-across, r.at.Y-down, 2*across+1, 2*down+1
	n := f.w * f.h
	f.wall, f.rim = slices.Grow(f.wall[:0], n)[:n], slices.Grow(f.rim[:0], n)[:n]
	f.light, f.depth = slices.Grow(f.light[:0], n)[:n], slices.Grow(f.depth[:0], n)[:n]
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
		dx, dy := float64(x-r.at.X), float64(y-r.at.Y)/float64(aspect)
		d, to := math.Hypot(dx, dy), reach
		if focus > 0 && d > 0 {
			// How far round from the lean's way the cell lies, as a cosine
			ahead := (dx*lean[0] + dy*lean[1]) / (d * focus)
			t := min(max((ahead-visual.SightLeanSoft)/(visual.SightLeanFull-visual.SightLeanSoft), 0), 1)
			shape := visual.SightLeanPool + (visual.SightLeanAhead-visual.SightLeanPool)*t*t*(3-2*t)
			to *= 1 - focus + focus*shape
		}
		if to <= 0 {
			return 0
		}
		return float32(max(1-d/to, 0))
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

// shade shows each cell in sight under the light that reaches it, bright of it, or
// under what is left of the light that last did, which fades: a console, which
// blends nothing, shows such a cell as it was drawn and nothing else
func (r *SightRenderer) shade(ctx *render.RenderContext, buf *render.RenderBuffer, now int64, bright float64) {
	f := &r.field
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
			var l float64
			var rim bool
			if i, in := f.index(x, y); in {
				l, rim = float64(f.light[i])*bright, f.rim[i]
			}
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
