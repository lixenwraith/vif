package renderer

import (
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath/physics"
)

// trailBed draws one decay particle at a time in truecolor, its frame and its tick set
// by hand
type trailBed struct {
	w    *engine.World
	r    *SigilRenderer
	at   time.Time
	last *render.RenderBuffer
}

func newTrailBed() *trailBed {
	w := engine.NewWorld()
	game := engine.NewGameContextWithClock(w, 60, 30, engine.NewManualClock())
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	w.Resources.Time.DeltaTime = 50 * time.Millisecond
	w.Resources.Game.State.SetGameTicks(100)
	return &trailBed{w: w, r: NewSigilRenderer(game), at: time.Unix(1000, 0)}
}

func (b *trailBed) decay(k physics.Kinetic, orbiting bool) core.Entity {
	e := b.w.CreateEntity(core.DomainPlayer)
	b.w.Components.Particle.SetComponent(e, component.ParticleComponent{Behavior: component.ParticleDecay, Rune: 'd', Orbiting: orbiting})
	b.w.Components.Kinetic.SetComponent(e, component.KineticComponent{Kinetic: k})
	return e
}

// tick starts a tick, and frame draws since past it, returning the cells drawn
func (b *trailBed) tick() {
	b.at = b.at.Add(50 * time.Millisecond)
	b.w.Resources.Time.PaceTime = b.at
	b.w.Resources.Game.State.SetGameTicks(b.w.Resources.Game.State.GetGameTicks() + 1)
}

func (b *trailBed) frame(since time.Duration) (drawn []component.PositionComponent) {
	config := b.w.Resources.Config
	b.last = render.NewRenderBuffer(terminal.ColorModeTrueColor, config.MapWidth, config.MapHeight)
	b.r.Render(render.RenderContext{MapWidth: config.MapWidth, MapHeight: config.MapHeight, GameTime: b.at.Add(since),
		ViewportWidth: config.MapWidth, ViewportHeight: config.MapHeight}, b.last)
	for y := range config.MapHeight {
		for x := range config.MapWidth {
			if b.last.CellAt(x, y).Rune != 0 {
				drawn = append(drawn, component.PositionComponent{X: x, Y: y})
			}
		}
	}
	return drawn
}

// fall drops particles down column x until one leaves a trail, since some are bare
func (b *trailBed) fall(t *testing.T, x int) {
	for range 40 {
		e := b.decay(physics.Kinetic{PreciseX: float64(x) + 0.5, PreciseY: 4.5, VelY: 20}, false)
		for range 8 {
			b.tick()
			b.frame(0)
			k, _ := b.w.Components.Kinetic.GetPtr(e)
			k.PreciseY++
		}
		b.w.DestroyEntity(e)
		if len(b.frame(0)) > 2 {
			return
		}
	}
	t.Fatal("no particle left a trail")
}

// TestATrailOutlivesItsHeadAndFades: the cells a particle passed show past its end and
// go dark in time
func TestATrailOutlivesItsHeadAndFades(t *testing.T) {
	b := newTrailBed()
	b.fall(t, 20)
	for range 60 {
		b.tick()
		b.frame(0)
	}
	if left := b.frame(0); len(left) != 0 {
		t.Fatalf("%d cells still lit three seconds on", len(left))
	}
}

// TestANewGameStartsWithNoTrail: the pacing clock runs on through a new game, whose
// ticks start over
func TestANewGameStartsWithNoTrail(t *testing.T) {
	b := newTrailBed()
	b.fall(t, 20)
	b.w.Resources.Game.State.SetGameTicks(0)
	if left := b.frame(0); len(left) != 0 {
		t.Fatalf("%d cells of the last game's trails drawn", len(left))
	}
}

// TestATrailKeepsOffText: no trail draws in a typeable glyph's cell, where it would
// tag the glyph as its own layer, or beside one, where it would read as its letter
func TestATrailKeepsOffText(t *testing.T) {
	for _, dx := range []int{-1, 0, 1} {
		b := newTrailBed()
		for y := range 30 {
			e := b.w.CreateEntity(core.DomainPlayer)
			b.w.Positions.SetPosition(e, component.PositionComponent{X: 20 + dx, Y: y})
			b.w.Components.Glyph.SetComponent(e, component.GlyphComponent{Rune: 'g', Type: component.GlyphBlue})
		}
		for range 20 {
			e := b.decay(physics.Kinetic{PreciseX: 20.5, PreciseY: 4.5, VelY: 20}, false)
			for range 8 {
				b.tick()
				if drawn := b.frame(0); len(drawn) > 1 {
					t.Fatalf("text %d columns off: %d cells drawn, want the head alone", dx, len(drawn))
				}
				k, _ := b.w.Components.Kinetic.GetPtr(e)
				k.PreciseY++
			}
			b.w.DestroyEntity(e)
		}
	}
}

// TestATrailRidesTheCave: the scroll carries a trail with the rock and off the map's
// left edge, never round to its right
func TestATrailRidesTheCave(t *testing.T) {
	b := newTrailBed()
	width := b.w.Resources.Config.MapWidth
	cols := make([]engine.RockColumn, width)
	for x := range cols {
		cols[x] = engine.RockColumn{Floor: b.w.Resources.Config.MapHeight}
	}
	origin := int64(width - 3)
	b.w.Positions.SetRock(component.WallBlockAll, origin, cols)
	b.fall(t, 2)
	for step := 1; step <= 4; step++ {
		b.w.Positions.SetRock(component.WallBlockAll, origin+int64(step), cols)
		drawn := b.frame(0)
		if step > 2 && len(drawn) != 0 {
			t.Fatalf("%d cells drawn once the trail scrolled off, the first at %v", len(drawn), drawn[0])
		}
		for _, at := range drawn {
			if at.X != 2-step {
				t.Fatalf("%d columns on, a cell drawn at %v, want column %d", step, at, 2-step)
			}
		}
	}
}

// TestAnOrbitingHeadStaysOnItsPath: a head round an orbit is drawn along the tick just
// run, never past where it stands, as its velocity turns before the next
func TestAnOrbitingHeadStaysOnItsPath(t *testing.T) {
	b := newTrailBed()
	b.decay(physics.Kinetic{PreciseX: 30.5, PreciseY: 10.5, VelX: 160}, true)
	b.tick()
	for since, want := range map[time.Duration]int{0: 22, 25 * time.Millisecond: 26, 50 * time.Millisecond: 30} {
		b.frame(since)
		if b.last.CellAt(want, 10).Rune != 'd' {
			t.Errorf("no head in column %d %v past the tick", want, since)
		}
	}
}
