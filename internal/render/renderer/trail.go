package renderer

import (
	"math"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// trailCell is one cell a falling particle passed, glowing until its life is out
type trailCell struct {
	born, life float32 // seconds on the painter's clock
	seed       uint32
	column     int32                      // in the cave's frame, which scrolls under the map
	behavior   component.ParticleBehavior // ParticleNone is dark
	upright    bool                       // crossed more up or down than along
	asked      bool                       // crowded holds since the last tick
	crowded    bool                       // text stands in it or beside it, so it keeps dark
}

// trailHead is a particle at the frame's moment, drawn over every trail
type trailHead struct {
	at   vmath.Point
	r    rune
	look *visual.TrailLook
}

// trailPainter draws decay and blossom in truecolor: a head at the frame's moment and
// the cells it passed fading behind it, which outlive the head. The lit cells live on
// the renderer, as nothing in the simulation reads them.
type trailPainter struct {
	cells         []trailCell // a row a map row, a column at its cave column modulo the width
	lit           []int32
	heads         []trailHead
	looks         [component.ParticleBehaviorCount]*visual.TrailLook
	width, height int
	start, last   time.Time
	tick          uint64 // the tick last drawn, as text moves on ticks alone
	rock          bool
	origin        int64 // the rock field's, carried on to the frame's moment
}

// draw lights the cells the heads passed since the last frame, then draws every lit
// cell and the heads over them
func (p *trailPainter) draw(ctx *render.RenderContext, buf *render.RenderBuffer, w *engine.World) {
	for b := range p.looks {
		p.looks[b] = visual.TrailLookOf(component.ParticleBehavior(b))
	}
	elapsed, tick := ctx.GameTime.Sub(p.last), w.Resources.Game.State.GetGameTicks()
	carry, rock, origin := rockCarry(*ctx, w), w.Positions.Rock(), int64(0)
	if rock != nil {
		origin = rock.Origin + int64(carry)
	}
	// Another map, another game or a clock that jumped has no trail to go on with
	if p.width != ctx.MapWidth || p.height != ctx.MapHeight || elapsed < 0 || elapsed > time.Second ||
		tick < p.tick || (rock != nil) != p.rock || origin < p.origin {
		p.width, p.height, p.start = ctx.MapWidth, ctx.MapHeight, ctx.GameTime
		p.cells, p.lit, elapsed = nil, p.lit[:0], 0
	}
	ticked := tick != p.tick
	p.last, p.tick, p.rock, p.origin = ctx.GameTime, tick, rock != nil, origin
	now := float32(ctx.GameTime.Sub(p.start).Seconds())
	p.advance(ctx, w, now, elapsed, carry)

	kept := p.lit[:0]
	for _, i := range p.lit {
		c := &p.cells[i]
		look, age := p.looks[c.behavior], now-c.born
		x, y := int(int64(c.column)-origin), int(i)/p.width
		if look == nil || age >= c.life || x < 0 {
			c.behavior = component.ParticleNone
			continue
		}
		kept = append(kept, i)
		if look.Sway != 0 {
			phase := float64(c.seed&1023) / 1023 * vmath.TwoPi
			x += int(math.Round(look.Sway * float64(age) * vmath.Sin(phase+float64(age)*look.SwayRate)))
			y += int(look.Sink * float64(age))
		}
		if ticked || !c.asked || look.Sway != 0 {
			c.asked, c.crowded = true, crowded(w, x, y)
		}
		if c.crowded || w.Positions.BlocksCarried(component.PositionComponent{X: x, Y: y}, carry, component.WallBlockSpawn) {
			continue
		}
		if sx, sy, visible := ctx.MapToScreen(x, y); visible {
			step := min(max(int(age/c.life*visual.TrailSteps), 0), visual.TrailSteps-1)
			r, fg := look.Cell(step, c.seed, c.upright)
			buf.SetFgOnly(sx, sy, r, fg, terminal.AttrNone)
		}
	}
	p.lit = kept

	for i := range p.heads {
		h := &p.heads[i]
		if w.Positions.BlocksCarried(h.at, carry, component.WallBlockSpawn) {
			continue
		}
		if sx, sy, visible := ctx.MapToScreen(h.at.X, h.at.Y); visible {
			buf.SetFgOnly(sx, sy, h.r, h.look.HeadFg, terminal.AttrBold)
		}
	}
}

// advance takes each particle to the frame's moment and lights the cells it crossed
// since the last frame. A falling one is carried on from its tick, with the rock; an
// orbiting one, whose velocity turns every tick, is drawn along the tick just run.
func (p *trailPainter) advance(ctx *render.RenderContext, w *engine.World, now float32, elapsed time.Duration, carry int) {
	p.heads = p.heads[:0]
	kinetics, dt := w.Components.Kinetic, w.Resources.Time.DeltaTime
	since, _ := sinceTick(*ctx, w.Resources.Time)
	// A frame long late fills back no further than a new particle can have come
	back := min(elapsed, 2*dt).Seconds()
	w.Components.Particle.Each(func(e core.Entity, c *component.ParticleComponent) bool {
		look := p.looks[c.Behavior]
		if look == nil {
			return true
		}
		k, ok := kinetics.GetPtr(e)
		if !ok {
			return true
		}
		if p.cells == nil {
			p.cells = make([]trailCell, p.width*p.height)
		}
		id := visual.TrailHash(uint32(e))
		dx, dy := math.Abs(k.VelX), math.Abs(k.VelY)
		x, y, on, speed := k.PreciseX-float64(carry), k.PreciseY, since.Seconds(), max(dx, dy, 1)
		if c.Orbiting {
			// One life round an orbit, whatever the pull: a cell lit fast would go dark
			// before the one behind it
			x, on, speed = k.PreciseX, (since - dt).Seconds(), parameter.DecayOrbitSpeed
		}
		x, y = x+k.VelX*on, y+k.VelY*on
		life := min(look.Life, look.Length/speed) * (1 - look.Ragged*float64(id&255)/255)
		for n, i := int(max(dx, dy)*back)+1, 0; i <= n; i++ {
			ago := back * float64(n-i) / float64(n)
			p.light(vmath.PointAt(x-k.VelX*ago, y-k.VelY*ago), id, look,
				trailCell{born: now - float32(ago), life: float32(life), behavior: c.Behavior, upright: dy >= dx})
		}
		h := trailHead{at: vmath.PointAt(x, y), r: c.Rune, look: look}
		if len(look.Head) > 0 {
			h.r = look.Head[id%uint32(len(look.Head))]
		}
		p.heads = append(p.heads, h)
		return true
	})
}

// light lights the cell at a map point for the particle hashed as id
func (p *trailPainter) light(at vmath.Point, id uint32, look *visual.TrailLook, lit trailCell) {
	if at.X < 0 || at.X >= p.width || at.Y < 0 || at.Y >= p.height {
		return
	}
	column := p.origin + int64(at.X)
	i := at.Y*p.width + int(column%int64(p.width))
	c := &p.cells[i]
	lit.column, lit.seed = int32(column), visual.TrailHash(uint32(i)*2654435761^id)
	if !look.Lights(lit.seed, id) {
		return
	}
	if c.behavior == component.ParticleNone {
		p.lit = append(p.lit, int32(i))
	} else if c.seed == lit.seed {
		lit.asked, lit.crowded = c.asked, c.crowded
	}
	*c = lit
}

// crowded reports typeable text in a trail's cell or either side of it, where the
// trail's rune would read as a letter of its word
func crowded(w *engine.World, x, y int) bool {
	for at := x - 1; at <= x+1; at++ {
		if _, ok := w.Positions.TopGlyphAt(at, y); ok {
			return true
		}
	}
	return false
}
