package renderer

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// TestEveryLitBoostDrawsAboutItsCursorInBothColorModes: with none lit nothing is
// drawn, and a kind lit draws in truecolor and on a console alike: one with a field
// inside its field's reach, a sweep's rays past the shield, a chain its length
func TestEveryLitBoostDrawsAboutItsCursorInBothColorModes(t *testing.T) {
	t.Parallel()
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		gameCtx, cursors := peerWorld(t, 1)
		w := gameCtx.World
		w.Resources.Config.ColorMode = mode
		at := component.PositionComponent{X: 40, Y: 10}
		w.Positions.SetPosition(cursors[0], at)
		w.Components.Boost.SetComponent(cursors[0], component.BoostComponent{})
		b, _ := w.Components.Boost.GetPtr(cursors[0])
		rc, r := peerContext(gameCtx), NewBoostRenderer(gameCtx)
		blank := render.NewRenderBuffer(mode, 80, 24)
		// drawn is the cells a frame changed and how far the farthest lies from the cursor, in columns
		drawn := func() (n int, far float64) {
			buf := render.NewRenderBuffer(mode, 80, 24)
			r.Render(rc, buf)
			sx, sy, _ := rc.MapToScreen(at.X, at.Y)
			for y := range 24 {
				for x := range 80 {
					if buf.CellAt(x, y) != blank.CellAt(x, y) {
						n, far = n+1, max(far, math.Hypot(float64(x-sx), rc.CellAspect.Circular(float64(y-sy))))
					}
				}
			}
			return n, far
		}
		if n, _ := drawn(); n != 0 {
			t.Fatalf("mode %d: with no boost lit a frame drew %d cells", mode, n)
		}

		for kind := range component.BoostKindCount {
			name, fielded := component.BoostSpecs[kind].Name, boostFielded[kind]
			if !fielded && kind != component.BoostSweep {
				continue
			}
			b.Remaining[kind], b.Total[kind] = time.Second, 2*time.Second
			n, far := drawn()
			b.Remaining[kind] = 0
			if n == 0 {
				t.Fatalf("mode %d: a lit %s drew nothing", mode, name)
			}
			if reach := parameter.PlayerShieldRadius; fielded && far > 2*reach+4 || !fielded && far <= reach {
				t.Fatalf("mode %d: a lit %s drew %d cells as far as %.1f columns out, off its reach", mode, name, n, far)
			}
		}

		chain := w.CreateEntity(core.DomainPlayer)
		w.Components.Chain.SetComponent(chain, component.ChainComponent{Owner: cursors[0], ToX: at.X + 20, ToY: at.Y})
		var timer component.TimerComponent
		timer.Slots[component.TimerDeadline] = component.Countdown{Remaining: parameter.BoostChainHaul / 2, Duration: parameter.BoostChainLife}
		w.Components.Timer.SetComponent(chain, timer)
		if n, far := drawn(); n != 20 || far != 20 {
			t.Fatalf("mode %d: a chain thrown 20 columns drew %d links as far as %.1f, want 20 to its end", mode, n, far)
		}
	}
}

// TestAQuadsPiecesReachItsRingAsOne: the pieces run their bands outside the
// ring, light the ring alone as they reach the crossing, and show nowhere while
// they pass behind the sphere
func TestAQuadsPiecesReachItsRingAsOne(t *testing.T) {
	t.Parallel()
	gameCtx, cursors := peerWorld(t, 1)
	w := gameCtx.World
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	at := component.PositionComponent{X: 40, Y: 10}
	w.Positions.SetPosition(cursors[0], at)
	total := component.BoostSpecs[component.BoostQuad].Duration
	w.Components.Boost.SetComponent(cursors[0], component.BoostComponent{})
	b, _ := w.Components.Boost.GetPtr(cursors[0])
	b.Total[component.BoostQuad] = total
	rc, r := peerContext(gameCtx), NewBoostRenderer(gameCtx)
	ring := visual.BoostQuadRingOut * (parameter.PlayerShieldRadius + visual.BoostQuadMargin)
	// lit is the cells in the piece's color where the pieces stand at an angle, and
	// the nearest and the farthest of them from the cursor in columns
	lit := func(angle float64) (n int, near, far float64) {
		progress := 0.0
		for ; math.Abs(quadPiece(progress, total)-angle) > 0.02; progress += 1e-5 {
			if progress > 1 {
				t.Fatalf("the pieces never stand at %.2f", angle)
			}
		}
		b.Remaining[component.BoostQuad] = total - time.Duration(progress*float64(total))
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		r.Render(rc, buf)
		sx, sy, _ := rc.MapToScreen(at.X, at.Y)
		steps := float64(visual.BoostQuadSteps - 1)
		piece := visual.RgbBoostQuadPieceDeep.Lerp(visual.RgbBoostQuadPiece, float64(int(progress*steps))/steps)
		near = math.Inf(1)
		for y := range 24 {
			for x := range 80 {
				if c := buf.CellAt(x, y); c.Bg == piece || c.Rune != 0 && c.Fg == piece {
					d := math.Hypot(float64(x-sx), rc.CellAspect.Circular(float64(y-sy)))
					n, near, far = n+1, min(near, d), max(far, d)
				}
			}
		}
		return n, near, far
	}
	if n, _, far := lit(0); n == 0 || far > ring+1 {
		t.Fatalf("at the crossing the pieces light %d cells as far as %.1f columns out, want the ring's alone within %.1f", n, far, ring)
	}
	if n, near, _ := lit(1); n == 0 || near < ring-1 {
		t.Fatalf("out on their bands the pieces light %d cells as near as %.1f columns, want some and none within the ring's %.1f", n, near, ring)
	}
	if n, _, _ := lit(2.6); n != 0 {
		t.Fatalf("behind the sphere the pieces light %d cells, want none", n)
	}
}

// TestAGuardsCracksRunFromItsMiddleToItsRimAllRound: a guard shows no crack until
// soon after it lights and all of them as it ends; each time it lights its cracks
// start at its middle, keep to the dome and reach its rim, leaving no third of it
// whole, and branch, a branch reaching samples well after a crack straight out
// would; they stay one pattern while it burns and differ for another cursor
func TestAGuardsCracksRunFromItsMiddleToItsRimAllRound(t *testing.T) {
	t.Parallel()
	total := component.BoostSpecs[component.BoostGuard].Duration
	delay := float64(visual.BoostGuardCrackDelay) / float64(total)
	if c := guardCracked(delay-0.01, total); c != 0 {
		t.Fatalf("just before its delay a guard's cracks have run %d of 255, want none", c)
	}
	if c := guardCracked(delay+0.05, total); c == 0 {
		t.Fatal("soon after its delay a guard's cracks have not started")
	}
	if c := guardCracked(1, total); c != 255 {
		t.Fatalf("as a guard ends its cracks have run %d of 255, want all", c)
	}

	f := newBoostField(parameter.PlayerShieldRadius, vmath.RefAspect)
	rg := f.radius + visual.BoostGuardMargin
	edge := rg * visual.BoostGuardCrackRim
	var r BoostRenderer
	var first []uint8
	late := 0.0
	for lit := range 20 {
		r.frame++
		cracks := r.cracksFor(1, f, 0.05)
		if lit == 0 {
			first = slices.Clone(cracks)
		} else if slices.Equal(cracks, first) {
			t.Fatalf("lit again %d times, a guard cracked as it first did", lit)
		}
		crossed, rim, started := 0, false, false
		var out []float64
		for at, c := range cracks {
			if c == 0 {
				continue
			}
			d := float64(f.rad[at]) / rg
			if d >= 1 {
				t.Fatalf("a crack left the dome at %.2f of its radius", d)
			}
			if c == 1 && f.rad[at] > 1 {
				t.Fatalf("a crack started %.1f columns from the dome's middle", f.rad[at])
			}
			if d >= visual.BoostGuardCrackRim-0.1 {
				out = append(out, math.Atan2(float64(f.dy[at]), float64(f.dx[at])))
			}
			late = max(late, float64(c)-255*float64(f.rad[at])/edge)
			crossed, rim, started = crossed+1, rim || c >= 230 && d >= visual.BoostGuardCrackRim-0.08, started || c == 1
		}
		if want := visual.BoostGuardCracksMin * int(rg/2); crossed < want || !rim || !started {
			t.Fatalf("a guard's cracks cross %d samples, starting at its middle %v and reaching the rim %v; want %d or more, both", crossed, started, rim, want)
		}
		slices.Sort(out)
		for i, a := range out {
			if gap := out[(i+1)%len(out)] - a + vmath.TwoPi*float64((i+1)/len(out)); gap > vmath.TwoPi/3 {
				t.Fatalf("a guard's cracks reach its rim with %.0f degrees between them", gap*180/math.Pi)
			}
		}
		r.frame++
		if later := r.cracksFor(1, f, 0.6); !slices.Equal(later, cracks) {
			t.Fatal("a burning guard's cracks changed between frames")
		}
	}
	if late < 60 {
		t.Fatalf("no crack branched: none reached a sample over %.0f of 255 after a straight crack would", late)
	}
	if other := r.cracksFor(2, f, 0.6); slices.Equal(other, r.cracksFor(1, f, 0.6)) {
		t.Fatal("two cursors' guards cracked alike")
	}
}

// TestABoostFramePaintsWithoutAllocating: once a cursor's field is built, a frame of
// every kind lit together takes nothing from the heap
func TestABoostFramePaintsWithoutAllocating(t *testing.T) {
	gameCtx, cursors := peerWorld(t, 1)
	w := gameCtx.World
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	w.Positions.SetPosition(cursors[0], component.PositionComponent{X: 40, Y: 10})
	var lit component.BoostComponent
	for kind := range lit.Remaining {
		lit.Remaining[kind], lit.Total[kind] = time.Second, 2*time.Second
	}
	w.Components.Boost.SetComponent(cursors[0], lit)
	rc, r := peerContext(gameCtx), NewBoostRenderer(gameCtx)
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
	r.Render(rc, buf)
	if n := testing.AllocsPerRun(50, func() {
		buf.Clear()
		r.Render(rc, buf)
	}); n != 0 {
		t.Fatalf("a frame of every boost allocated %v times, want none", n)
	}
}

// BenchmarkBoostRender paints a frame of one lit boost about a cursor on a cleared
// buffer, in true color and on a console, a frame's time further into its burn each
// iteration so the turning kinds turn
func BenchmarkBoostRender(b *testing.B) {
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		for kind := range component.BoostKindCount {
			if !boostFielded[kind] && kind != component.BoostSweep {
				continue
			}
			name := component.BoostSpecs[kind].Name
			if mode == terminal.ColorMode256 {
				name += "-256"
			}
			b.Run(name, func(b *testing.B) {
				gameCtx, cursors := peerWorld(b, 1)
				w := gameCtx.World
				w.Resources.Config.ColorMode = mode
				w.Positions.SetPosition(cursors[0], component.PositionComponent{X: 40, Y: 10})
				total := component.BoostSpecs[kind].Duration
				var lit component.BoostComponent
				lit.Total[kind] = total
				w.Components.Boost.SetComponent(cursors[0], lit)
				boost, _ := w.Components.Boost.GetPtr(cursors[0])
				rc, r := peerContext(gameCtx), NewBoostRenderer(gameCtx)
				buf := render.NewRenderBuffer(mode, 80, 24)
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					at := time.Duration(i) * 40 * time.Millisecond % total
					now := engine.SimEpoch.Add(at)
					w.Resources.Time.Update(now, now, parameter.GameUpdateInterval)
					boost.Remaining[kind] = total - at
					buf.Clear()
					r.Render(rc, buf)
				}
			})
		}
	}
}
