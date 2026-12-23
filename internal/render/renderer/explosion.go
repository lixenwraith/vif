package renderer

import (
	"math"
	"sync"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// explosionLook is how one explosion type draws: its colors from the edge in, a
// console's entries for them, and how its light joins the background, over Base where
// nothing has drawn. A Sharp one falls off as the square, for a harder edge, and one
// with Glyphs breaks into blocks. A Ball draws each center apart, Mid cooling to Edge
// where a center brings no colors of its own.
type explosionLook struct {
	Edge, Mid, Core     color.RGB
	Entries             [3]uint8
	Mix                 func(dst, src color.RGB, alpha float64) color.RGB
	Base                color.RGB
	Sharp, Glyphs, Ball bool
}

// explosionLooks is indexed by ExplosionType. A missile's screens for a brighter
// flash; dust's adds, for the glow to build.
var explosionLooks = [event.ExplosionTypeCount]explosionLook{
	event.ExplosionTypeDust: {
		Edge: visual.RgbExplosionEdge, Mid: visual.RgbExplosionMid, Core: visual.RgbExplosionCore,
		Entries: visual.Explosion256[event.ExplosionTypeDust], Mix: color.Add, Base: visual.RgbBackground,
	},
	event.ExplosionTypeMissile: {
		Edge: visual.RgbMissileExplosionEdge, Mid: visual.RgbMissileExplosionMid, Core: visual.RgbMissileExplosionCore,
		Entries: visual.Explosion256[event.ExplosionTypeMissile], Mix: color.Screen, Base: visual.RgbBackground, Sharp: true,
	},
	event.ExplosionTypeEye: {
		Edge: visual.RgbEyeExplosionEdge, Mid: visual.RgbEyeExplosionMid, Core: visual.RgbEyeExplosionCore,
		Entries: visual.Explosion256[event.ExplosionTypeEye], Mix: color.Screen, Glyphs: true,
	},
	event.ExplosionTypeFireball: {
		Edge: visual.RgbMissileExplosionEdge, Mid: visual.RgbMissileExplosionMid, Ball: true,
	},
}

// Block element characters ordered by visual density for intensity-based selection
var eyeBlockChars = [4]rune{'░', '▒', '▓', '█'}

// explosionField is one type's light over the viewport, summed over its centers, and
// the rect of it the last frame lit, which is all the next has to clear
type explosionField struct {
	acc                    []float64
	w, h                   int
	minX, maxX, minY, maxY int
}

// open clears the field for a frame, whole when the viewport's size moved its cells
func (f *explosionField) open(w, h int) {
	if w != f.w || h != f.h {
		f.acc, f.w, f.h = resized(f.acc, w*h), w, h
		clear(f.acc)
	} else {
		for y := f.minY; y <= f.maxY; y++ {
			clear(f.acc[y*w+f.minX : y*w+f.maxX+1])
		}
	}
	f.minX, f.minY, f.maxX, f.maxY = w, h, -1, -1
}

// add lays a center's light on the field, dying with its age. A center off the
// viewport is projected all the same, as its radius can still reach in.
func (f *explosionField) add(ctx *render.RenderContext, c *engine.ExplosionCenter, sharp bool) {
	cx, cy, _ := ctx.MapToViewport(c.X, c.Y)
	spanX, spanY := int(c.Radius), int(ctx.CellAspect.FromCircular(c.Radius))
	x0, x1 := max(cx-spanX, 0), min(cx+spanX, f.w-1)
	y0, y1 := max(cy-spanY, 0), min(cy+spanY, f.h-1)
	if x0 > x1 || y0 > y1 || !(c.Radius > 0) {
		return
	}
	f.minX, f.maxX = min(f.minX, x0), max(f.maxX, x1)
	f.minY, f.maxY = min(f.minY, y0), max(f.maxY, y1)

	light := c.Intensity * vmath.ExpDecay(min(int(c.Age*100/max(c.DurNano, 1)), 100))
	radiusSq := c.Radius * c.Radius
	for y := y0; y <= y1; y++ {
		dy := ctx.CellAspect.Circular(float64(y - cy))
		row := f.acc[y*f.w : (y+1)*f.w]
		for x := x0; x <= x1; x++ {
			dx := float64(x - cx)
			fall := 1 - (dx*dx+dy*dy)/radiusSq
			if fall < 0 {
				continue
			}
			if sharp {
				fall *= fall
			}
			row[x] += light * fall
		}
	}
}

// ExplosionRenderer draws the explosions this instance shows: a type's centers as one
// field of light, or each a fireball of its own
type ExplosionRenderer struct {
	gameCtx *engine.GameContext
	console bool
	fields  [event.ExplosionTypeCount]explosionField // a Ball type's stays unlit
}

func NewExplosionRenderer(ctx *engine.GameContext) *ExplosionRenderer {
	ballTurbulence() // laid here, so the first fireball costs no frame
	return &ExplosionRenderer{gameCtx: ctx, console: ctx.World.Resources.Config.ColorMode == terminal.ColorMode256}
}

// Render sums the centers into their types' fields and draws those, then the balls
func (r *ExplosionRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	centers := world.Resources.Transient.ExplosionCenters()
	if len(centers) == 0 {
		return
	}
	for t := range r.fields {
		r.fields[t].open(ctx.ViewportWidth, ctx.ViewportHeight)
	}
	for i := range centers {
		if look := &explosionLooks[centers[i].Type]; !look.Ball {
			r.fields[centers[i].Type].add(&ctx, &centers[i], look.Sharp)
		}
	}

	buf.SetWriteMask(visual.MaskTransient)
	buf.SetCoarseBg(true)
	for t := range r.fields {
		r.drawField(&ctx, buf, &r.fields[t], &explosionLooks[t])
	}

	// The frame's end darkens the background under a transient's glyph and rounds a
	// coarse one, either of which would part a half block's lower half from its upper,
	// and a vision draws again over what a field alone drew
	buf.SetWriteMask(visual.MaskComposite)
	buf.SetCoarseBg(false)
	since, _ := sinceTick(ctx, world.Resources.Time)
	for i := range centers {
		if explosionLooks[centers[i].Type].Ball {
			r.drawBall(&ctx, buf, &centers[i], since)
		}
	}
}

// drawField draws the cells a type's field lights
func (r *ExplosionRenderer) drawField(ctx *render.RenderContext, buf *render.RenderBuffer, f *explosionField, look *explosionLook) {
	for vy := f.minY; vy <= f.maxY; vy++ {
		y := ctx.GameYOffset + vy
		for vx := f.minX; vx <= f.maxX; vx++ {
			val := min(f.acc[vy*f.w+vx], 1)
			if val < parameter.ExplosionEdgeThreshold {
				continue
			}
			x := ctx.GameXOffset + vx
			if r.console {
				r.drawDensity(buf, x, y, val, look.Entries[min(int(val*3), 2)])
				continue
			}

			var c color.RGB
			if val < parameter.ExplosionGradientMidpoint {
				c = look.Edge.Lerp(look.Mid, val*parameter.ExplosionGradientFactor)
			} else {
				c = look.Mid.Lerp(look.Core, (val-parameter.ExplosionGradientMidpoint)*parameter.ExplosionGradientFactor)
			}
			alpha := max(val*parameter.ExplosionAlphaMax, parameter.ExplosionAlphaMin)
			buf.SetBgOnly(x, y, look.Mix(buf.BackgroundAt(x, y, look.Base), c, alpha))
			if !look.Glyphs {
				continue
			}

			// The brighter the cell the likelier a block and the denser, a step either way
			hash := uint32(vx*7919+vy*104729) ^ uint32(val*4096.0)
			if hash%8 < 1+min(uint32(val*7.0), 6) {
				band := min(int(val*4.0), 3) + int(hash/8%3) - 1
				buf.SetFgOnly(x, y, eyeBlockChars[min(max(band, 0), 3)], color.Scale(look.Core, alpha), terminal.AttrNone)
			}
		}
	}
}

// drawDensity draws a console's cell of an explosion as a glyph as dense as val in an
// entry, where the console shows a blended background only at the core; a cell already
// holding a glyph keeps it, but for one a vision's picture is made of
func (r *ExplosionRenderer) drawDensity(buf *render.RenderBuffer, x, y int, val float64, entry uint8) {
	if under := buf.CellAt(x, y).Rune; under != 0 && under != ' ' && !visionAlone(r.gameCtx.World, buf, x, y) {
		return
	}
	buf.SetFgOnly(x, y, visual.Density256Chars[min(int(val*4), 3)], color.RGB{R: entry}, terminal.AttrFg256)
}

// The turbulence that eats fireballs: ballTile samples a side, ballGrain of them a
// knot, of which a ball reads under ballReach either side of its middle
const (
	ballTile  = 128
	ballGrain = 8
	ballReach = (1 + visual.FireballRagged) * visual.FireballKnots * ballGrain
)

var ballTurbulence = sync.OnceValue(func() *[ballTile * ballTile]float32 {
	tile := new([ballTile * ballTile]float32)
	for i := range tile {
		tile[i] = float32(component.DevourerField(0, float64(i%ballTile)/ballGrain, float64(i/ballTile)/ballGrain, 0, 3))
	}
	return tile
})

// ballSmoke is the tone past a fireball's burning ones
const ballSmoke = visual.FireballTones + 1

// ballFrame is a fireball at a frame's moment: its radius in columns, the share of its
// heat left, how far its smoke has broken up, and where its middle lies in the
// turbulence, scale samples a column
type ballFrame struct {
	radius, heat, thin float64
	tile               *[ballTile * ballTile]float32
	x, y, scale        float64
}

func newBallFrame(c *engine.ExplosionCenter, since time.Duration) ballFrame {
	u := min(max(float64(c.Age+int64(since))/float64(max(c.DurNano, 1)), 0), 1)
	burnt := min(u/visual.FireballBurn, 1)
	f := ballFrame{
		radius: c.Radius - max(c.Radius-visual.FireballSeed, 0)*math.Exp(-visual.FireballSwell*burnt),
		heat:   1 - math.Pow(burnt, visual.FireballCool),
		thin:   max(u-visual.FireballThin, 0) / (1 - visual.FireballThin),
		tile:   ballTurbulence(),
	}
	// Each ball reads about a place of its own, clear of the tile's sides, and on down
	// from it, so the turbulence rises
	const room, rise = ballTile - 2*ballReach, visual.FireballRise * ballGrain
	place := vmath.MixChain(uint64(c.X), uint64(c.Y))
	f.scale = visual.FireballKnots * ballGrain / f.radius
	f.x = ballReach + room*float64(uint32(place))/(1<<32)
	f.y = ballReach + (room-rise)*float64(place>>32)/(1<<32) + rise*u
	return f
}

// at is the ball's tone at an offset from its middle in columns, 0 past its edge, and
// how solid it is there
func (f *ballFrame) at(dx, dy float64) (tone int, solid float64) {
	distSq := (dx*dx + dy*dy) / (f.radius * f.radius)
	in := 1 - math.Sqrt(distSq)
	if !(in > -visual.FireballRagged) {
		return 0, 0
	}
	noise := float64(f.tile[int(f.y+dy*f.scale)*ballTile+int(f.x+dx*f.scale)])
	rough := noise * visual.FireballRagged
	if in+rough <= 0 {
		return 0, 0
	}
	solid = min((in+rough)/visual.FireballRim, 1)
	heat := f.heat * solid * vmath.Lerp(visual.FireballMantle, visual.FireballHeart, 1-distSq+rough)
	if tone = min(int(heat*visual.FireballTones), visual.FireballTones); tone > 0 {
		return tone, solid * vmath.Lerp(visual.FireballEmber, 1, f.heat)
	}
	if in+rough+noise*f.thin < visual.FireballWisp*f.thin {
		return 0, 0
	}
	return ballSmoke, solid * visual.FireballEmber * (1 - f.thin)
}

// drawBall draws a fireball at the frame's moment in flat tones, a sample a half cell,
// so a cell changes only as a tone's edge crosses it. They are screened over what lies
// under them, which darkens nothing, and a cell of one tone keeps its glyph.
func (r *ExplosionRenderer) drawBall(ctx *render.RenderContext, buf *render.RenderBuffer, c *engine.ExplosionCenter, since time.Duration) {
	if !(c.Radius > 0) {
		return
	}
	hot, glow := c.Color, c.Glow
	if hot == (color.RGB{}) {
		hot, glow = explosionLooks[c.Type].Mid, explosionLooks[c.Type].Edge
	}
	tones, entries := ballTones(hot, glow, r.console)

	f := newBallFrame(c, since)
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	reach := f.radius * (1 + visual.FireballRagged)
	spanX, spanY := int(math.Ceil(reach)), int(math.Ceil(ctx.CellAspect.FromCircular(reach)))
	offX := ctx.GameXOffset + ctx.MapOffsetX - ctx.CameraX
	offY := ctx.GameYOffset + ctx.MapOffsetY - ctx.CameraY
	quarter := ctx.CellAspect.Circular(0.25)
	for y := max(minY, c.Y-spanY); y <= min(maxY, c.Y+spanY); y++ {
		dy := ctx.CellAspect.Circular(float64(y - c.Y))
		for x := max(minX, c.X-spanX); x <= min(maxX, c.X+spanX); x++ {
			dx, screenX, screenY := float64(x-c.X), x+offX, y+offY
			if r.console {
				if tone, solid := f.at(dx, dy); tone > 0 {
					r.drawDensity(buf, screenX, screenY, solid, entries[tone])
				}
				continue
			}
			top, _ := f.at(dx, dy-quarter)
			bottom, _ := f.at(dx, dy+quarter)
			if top == 0 && bottom == 0 {
				continue
			}
			under := buf.BackgroundAt(screenX, screenY, visual.RgbBackground)
			upper := color.Screen(under, tones[top], 1)
			if top == bottom {
				buf.SetBgOnly(screenX, screenY, upper)
			} else {
				buf.SetWithBg(screenX, screenY, '▀', upper, color.Screen(under, tones[bottom], 1))
			}
		}
	}
}

// ballTones is a fireball's flat tones from the darkest up, through its glow deepened
// and its glow to its color and white, then its smoke's. A console takes for each the
// entry nearest the last of those colors it has reached, the deepened glow at least.
func ballTones(hot, glow color.RGB, console bool) (tones [ballSmoke + 1]color.RGB, entries [ballSmoke + 1]uint8) {
	square := func(v uint8) uint8 { return uint8(int(v) * int(v) / 255) }
	deep := color.RGB{R: square(glow.R), G: square(glow.G), B: square(glow.B)}
	stops := [...]struct {
		tone int
		c    color.RGB
	}{{}, {visual.FireballDeep, deep}, {visual.FireballGlow, glow}, {visual.FireballHot, hot}, {visual.FireballTones, color.White}}
	for i, to := range stops[1:] {
		from := stops[i]
		for t := from.tone + 1; t <= to.tone; t++ {
			tones[t] = from.c.Lerp(to.c, float64(t-from.tone)/float64(to.tone-from.tone))
		}
	}
	for t := 1; console && t <= visual.FireballTones; t++ {
		reached := deep
		for _, stop := range stops[1:] {
			if stop.tone <= t {
				reached = stop.c
			}
		}
		entries[t] = color.RGBTo16(reached)
	}
	tones[ballSmoke], entries[ballSmoke] = visual.RgbFireballSmoke, visual.Fireball256Smoke
	return tones, entries
}
