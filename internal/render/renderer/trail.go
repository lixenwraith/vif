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
	asked      bool                       // crowded holds since the last tick
	crowded    bool                       // text stands in it or beside it, so it keeps dark
}

// trailHead is a particle at the frame's moment, drawn over every trail
type trailHead struct {
	at       vmath.Point
	r        rune
	behavior component.ParticleBehavior
}

// trailPainter draws decay and blossom in truecolor: a head at the frame's moment and
// the cells it passed fading behind it, which outlive the head. The lit cells live on
// the renderer, as nothing in the simulation reads them.
type trailPainter struct {
	cells         []trailCell // a row a map row, a column at its cave column modulo the width
	lit           []int32
	heads         []trailHead
	width, height int
	start, last   time.Time
	tick          uint64 // the tick last drawn, as text moves on ticks alone
	rock          bool
	origin        int64 // the rock field's, carried on to the frame's moment
}

// draw lights the cells the heads passed since the last frame, then draws every lit
// cell and the heads over them
func (p *trailPainter) draw(ctx *render.RenderContext, buf *render.RenderBuffer, w *engine.World) {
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
		age := now - c.born
		x, y := int(int64(c.column)-origin), int(i)/p.width
		if age >= c.life || x < 0 {
			c.behavior = component.ParticleNone
			continue
		}
		kept = append(kept, i)
		if ticked || !c.asked {
			c.asked, c.crowded = true, crowded(w, x, y)
		}
		if c.crowded || w.Positions.BlocksCarried(component.PositionComponent{X: x, Y: y}, carry, component.WallBlockSpawn) {
			continue
		}
		if sx, sy, visible := ctx.MapToScreen(x, y); visible {
			step := min(max(int(age/c.life*visual.TrailSteps), 0), visual.TrailSteps-1)
			look := &visual.TrailLooks[c.behavior]
			runes := look.Runes[step]
			r := rune(runes[trailHash(uint64(c.seed)<<8|uint64(step))%uint32(len(runes))])
			buf.SetFgOnly(sx, sy, r, look.Fg[step], terminal.AttrNone)
		}
	}
	p.lit = kept

	for _, h := range p.heads {
		if w.Positions.BlocksCarried(h.at, carry, component.WallBlockSpawn) {
			continue
		}
		if sx, sy, visible := ctx.MapToScreen(h.at.X, h.at.Y); visible {
			buf.SetFgOnly(sx, sy, h.r, visual.TrailLooks[h.behavior].Head, terminal.AttrBold)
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
		look := &visual.TrailLooks[c.Behavior]
		if look.Life == 0 {
			return true
		}
		k, ok := kinetics.GetPtr(e)
		if !ok {
			return true
		}
		reach := max(math.Abs(k.VelX), math.Abs(k.VelY))
		x, on, speed := k.PreciseX-float64(carry), since.Seconds(), max(reach, 1)
		if c.Orbiting {
			// One life round an orbit, whatever the pull: a cell lit fast would go dark
			// before the one behind it
			x, on, speed = k.PreciseX, (since - dt).Seconds(), parameter.DecayOrbitSpeed
		}
		x, y := x+k.VelX*on, k.PreciseY+k.VelY*on
		p.heads = append(p.heads, trailHead{at: vmath.PointAt(x, y), r: c.Rune, behavior: c.Behavior})
		id := trailHash(uint64(e))
		if uint8(id>>8) < visual.TrailBare {
			return true
		}
		life := min(look.Life, visual.TrailLength/speed) * (1 - visual.TrailRagged*float64(uint8(id))/255)
		for n, i := int(reach*back)+1, 0; i <= n; i++ {
			ago := back * float64(n-i) / float64(n)
			p.light(vmath.PointAt(x-k.VelX*ago, y-k.VelY*ago), id,
				trailCell{born: now - float32(ago), life: float32(life), behavior: c.Behavior})
		}
		return true
	})
}

// light lights the cell at a map point for the particle hashed as id
func (p *trailPainter) light(at vmath.Point, id uint32, lit trailCell) {
	if at.X < 0 || at.X >= p.width || at.Y < 0 || at.Y >= p.height {
		return
	}
	if p.cells == nil {
		p.cells = make([]trailCell, p.width*p.height)
	}
	column := p.origin + int64(at.X)
	i := at.Y*p.width + int(column%int64(p.width))
	c := &p.cells[i]
	lit.column, lit.seed = int32(column), trailHash(uint64(i)<<32|uint64(id))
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

// trailHash scatters v, so what a trail draws by chance is the same every frame
func trailHash(v uint64) uint32 { return uint32(vmath.NewHash64().Word(v).Sum64()) }
