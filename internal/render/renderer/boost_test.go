package renderer

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// TestEveryLitBoostDrawsAboutItsCursorInBothColorModes: with none lit nothing is
// drawn, and a kind lit draws in truecolor and on a console alike, within its reach: a
// gale off its shield, a sweep's rays past it, a chain its length
func TestEveryLitBoostDrawsAboutItsCursorInBothColorModes(t *testing.T) {
	t.Parallel()
	shield, blade := parameter.PlayerShieldRadius, &component.BoostSpecs[component.BoostBlade]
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
		// drawn is the cells a frame changed and how far the nearest and the farthest lie
		// from the cursor, in columns
		drawn := func() (n int, near, far float64) {
			buf := render.NewRenderBuffer(mode, 80, 24)
			r.Render(rc, buf)
			sx, sy, _ := rc.MapToScreen(at.X, at.Y)
			near = math.Inf(1)
			for y := range 24 {
				for x := range 80 {
					if buf.CellAt(x, y) != blank.CellAt(x, y) {
						d := math.Hypot(float64(x-sx), rc.CellAspect.Circular(float64(y-sy)))
						n, near, far = n+1, min(near, d), max(far, d)
					}
				}
			}
			return n, near, far
		}
		if n, _, _ := drawn(); n != 0 {
			t.Fatalf("mode %d: with no boost lit a frame drew %d cells", mode, n)
		}

		for kind, within := range [component.BoostKindCount][2]float64{
			component.BoostGuard: {0, shield + 3},
			component.BoostGale:  {shield + 1, component.WindReach(rc.MapWidth, rc.MapHeight) + 1},
			component.BoostBlade: {0, (blade.Orbit+blade.Width)*shield + 1},
			component.BoostQuad:  {0, shield + 3},
			component.BoostChain: {shield, shield + 3},
			component.BoostSweep: {0, math.Inf(1)},
		} {
			if kind == int(component.BoostSurge) {
				continue // the shield's own turning glow
			}
			b.Remaining[kind], b.Total[kind] = 6*time.Second, 7*time.Second
			n, near, far := drawn()
			b.Remaining[kind] = 0
			if name := component.BoostSpecs[kind].Name; n == 0 || near < within[0] || far > within[1] || kind == int(component.BoostSweep) && far <= shield {
				t.Fatalf("mode %d: a lit %s drew %d cells %.1f to %.1f columns out, want some between %.1f and %.1f", mode, name, n, near, far, within[0], within[1])
			}
		}

		chain := w.CreateEntity(core.DomainPlayer)
		w.Components.Chain.SetComponent(chain, component.ChainComponent{Owner: cursors[0], ToX: at.X + 20, ToY: at.Y})
		var timer component.TimerComponent
		timer.Slots[component.TimerDeadline] = component.Countdown{Remaining: parameter.BoostChainHaul / 2, Duration: parameter.BoostChainLife}
		w.Components.Timer.SetComponent(chain, timer)
		if n, _, far := drawn(); n != 20 || far != 20 {
			t.Fatalf("mode %d: a chain thrown 20 columns drew %d links as far as %.1f, want 20 to its end", mode, n, far)
		}
	}
}

// TestAQuadsPiecesReachItsRingAsOne: the cyan pieces run their bands outside the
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
		run := time.Duration(0)
		for ; math.Abs(quadPiece(run, total)-angle) > 0.02; run += 100 * time.Microsecond {
			if run > total {
				t.Fatalf("the pieces never stand at %.2f", angle)
			}
		}
		b.Remaining[component.BoostQuad] = total - run
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		r.Render(rc, buf)
		sx, sy, _ := rc.MapToScreen(at.X, at.Y)
		near = math.Inf(1)
		for y := range 24 {
			for x := range 80 {
				if c := buf.CellAt(x, y); c.Bg == visual.RgbBoostQuadPiece || c.Rune != 0 && c.Fg == visual.RgbBoostQuadPiece {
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

// TestABoostsLookComesAndGoesAlikeHoweverLongItBurns: a kind's look comes in over the
// same time from its lighting and goes out over the same time to its end in its own
// burn and in a hundred seconds, steady between, and a burn shorter than the two
// shows both, whole where one meets the other
func TestABoostsLookComesAndGoesAlikeHoweverLongItBurns(t *testing.T) {
	t.Parallel()
	for kind, look := range visual.BoostLooks {
		if look.In == 0 {
			continue
		}
		spec := &component.BoostSpecs[kind]
		phase := func(run, total time.Duration) (in, left float64) {
			var b component.BoostComponent
			b.Remaining[kind], b.Total[kind] = total-run, total
			f := boostFrame{b: &b}
			return f.phase(component.BoostKind(kind))
		}
		for _, total := range []time.Duration{spec.Duration, 100 * time.Second, (look.In + look.Out) / 4} {
			short := time.Duration(max(int64((look.In+look.Out)/total), 1))
			for quarter := range time.Duration(5) {
				share := float64(quarter) / 4
				if in, _ := phase(quarter*look.In/4/short, total); math.Abs(in-share) > 1e-6 {
					t.Fatalf("a %s of %v, %v on, is %.2f in, want %.2f", spec.Name, total, quarter*look.In/4/short, in, share)
				}
				if _, left := phase(total-quarter*look.Out/4/short, total); math.Abs(left-share) > 1e-6 {
					t.Fatalf("a %s of %v with %v left has %.2f of its way out left, want %.2f", spec.Name, total, quarter*look.Out/4/short, left, share)
				}
			}
			if in, left := phase(look.In/short, total); in < 1 || left < 1 {
				t.Fatalf("a %s of %v come in is %.2f in with %.2f left, want it whole", spec.Name, total, in, left)
			}
		}
	}
}

// TestAChainsRingHoldsALinkForEachThrowItHasLeft: a chain's ring shows the throws it
// has yet to make of a burn of any length, a throw each BoostChainEvery but as it
// ends, and at most the links the ring holds
func TestAChainsRingHoldsALinkForEachThrowItHasLeft(t *testing.T) {
	t.Parallel()
	gameCtx, cursors := peerWorld(t, 1)
	w := gameCtx.World
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	at := component.PositionComponent{X: 40, Y: 10}
	w.Positions.SetPosition(cursors[0], at)
	w.Components.Boost.SetComponent(cursors[0], component.BoostComponent{})
	b, _ := w.Components.Boost.GetPtr(cursors[0])
	rc, r := peerContext(gameCtx), NewBoostRenderer(gameCtx)
	out := parameter.PlayerShieldRadius + (visual.BoostChainRingIn+visual.BoostChainRingOut)/2
	const every = parameter.BoostChainEvery
	for _, burn := range []struct {
		run, total time.Duration
		links      int
	}{
		{0, parameter.BoostChainDuration, 5}, {every, parameter.BoostChainDuration, 4}, {5 * every, parameter.BoostChainDuration, 0},
		{0, 100 * time.Second, 6}, {13 * every, 100 * time.Second, 6}, {14 * every, 100 * time.Second, 5}, {0, 2 * every, 1},
	} {
		b.Remaining[component.BoostChain], b.Total[component.BoostChain] = burn.total-burn.run, burn.total
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		r.Render(rc, buf)
		links := 0
		for link := range parameter.BoostChainThrows {
			// The middle of the link, which takes the first BoostChainLink of its share of the ring
			angle := (float64(link) + visual.BoostChainLink/2) / parameter.BoostChainThrows * vmath.TwoPi
			sx, sy, _ := rc.MapToScreen(at.X+int(math.Round(out*math.Cos(angle))), at.Y+int(math.Round(rc.CellAspect.FromCircular(out*math.Sin(angle)))))
			if buf.CellAt(sx, sy) != (terminal.Cell{}) {
				links++
			}
		}
		if links != burn.links {
			t.Fatalf("a chain boost of %v, %v on, rings its shield with %d links, want %d", burn.total, burn.run, links, burn.links)
		}
	}
}

// TestAFaintSweepDarkensNothing: a ray coming in tints what it crosses, however faint
// it is, and nothing it draws is darker than the bare map
func TestAFaintSweepDarkensNothing(t *testing.T) {
	t.Parallel()
	gameCtx, cursors := peerWorld(t, 1)
	w := gameCtx.World
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	w.Positions.SetPosition(cursors[0], component.PositionComponent{X: 40, Y: 10})
	w.Components.Boost.SetComponent(cursors[0], component.BoostComponent{})
	b, _ := w.Components.Boost.GetPtr(cursors[0])
	rc, r := peerContext(gameCtx), NewBoostRenderer(gameCtx)
	bare := color.Luma(visual.RgbBackground)
	for run := 10 * time.Millisecond; run <= visual.BoostLooks[component.BoostSweep].In; run += 20 * time.Millisecond {
		b.Remaining[component.BoostSweep], b.Total[component.BoostSweep] = 100*time.Second-run, 100*time.Second
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		r.Render(rc, buf)
		drawn := 0
		for y := range 24 {
			for x := range 80 {
				if c := buf.CellAt(x, y); c != (terminal.Cell{}) {
					if drawn++; color.Luma(c.Bg) < bare {
						t.Fatalf("%v on, a ray drew %v over the bare map's %v", run, c.Bg, visual.RgbBackground)
					}
				}
			}
		}
		if drawn == 0 {
			t.Fatalf("%v on, a sweep drew nothing", run)
		}
	}
}

// TestAGalesWindIsDrawnAlikeAtOneMoment: the wind is a closed form of the game time, so
// a moment drawn again after others, as a replay or a pause draws one, and by another
// renderer shows the same cells
func TestAGalesWindIsDrawnAlikeAtOneMoment(t *testing.T) {
	t.Parallel()
	gameCtx, cursors := peerWorld(t, 1)
	w := gameCtx.World
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	w.Positions.SetPosition(cursors[0], component.PositionComponent{X: 40, Y: 10})
	var lit component.BoostComponent
	lit.Remaining[component.BoostGale], lit.Total[component.BoostGale] = 5*time.Second, 10*time.Second
	w.Components.Boost.SetComponent(cursors[0], lit)
	rc, first := peerContext(gameCtx), NewBoostRenderer(gameCtx)
	frame := func(r *BoostRenderer, at time.Duration) (cells []terminal.Cell) {
		now := engine.SimEpoch.Add(at)
		w.Resources.Time.Update(now, now, parameter.GameUpdateInterval)
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		r.Render(rc, buf)
		for y := range 24 {
			for x := range 80 {
				cells = append(cells, buf.CellAt(x, y))
			}
		}
		return cells
	}
	const moment = 77 * time.Second
	was := frame(first, moment)
	if slices.Equal(was, frame(first, moment+500*time.Millisecond)) {
		t.Fatal("half a second on, the wind stands where it stood")
	}
	if !slices.Equal(was, frame(first, moment)) || !slices.Equal(was, frame(NewBoostRenderer(gameCtx), moment)) {
		t.Fatal("one moment of a gale was drawn two ways")
	}
}

// airWorld is a world whose cursor burns a gale and a blade half through, and a frame of
// their air over what under draws
func airWorld(t *testing.T) (w *engine.World, frame func(under func(*render.RenderBuffer)) *render.RenderBuffer) {
	t.Helper()
	gameCtx, cursors := peerWorld(t, 1)
	w = gameCtx.World
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	w.Positions.SetPosition(cursors[0], component.PositionComponent{X: 40, Y: 10})
	var lit component.BoostComponent
	for _, kind := range []component.BoostKind{component.BoostGale, component.BoostBlade} {
		lit.Total[kind] = component.BoostSpecs[kind].Duration
		lit.Remaining[kind] = lit.Total[kind] / 2
	}
	w.Components.Boost.SetComponent(cursors[0], lit)
	return w, func(under func(*render.RenderBuffer)) *render.RenderBuffer {
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		if under != nil {
			under(buf)
		}
		NewBoostRenderer(gameCtx).Render(peerContext(gameCtx), buf)
		return buf
	}
}

// TestABoostsAirLiesOnAStrobesLight: a strobe fills the cells nothing drew on, so the
// air of a gale and a blade lies on its light, and stands in a flash as no dark shape
func TestABoostsAirLiesOnAStrobesLight(t *testing.T) {
	t.Parallel()
	w, frame := airWorld(t)
	w.Resources.View.Strobe = engine.StrobeState{Active: true, Color: color.White, Intensity: 1}
	buf, drawn := frame(nil), 0
	for y := range 24 {
		for x := range 80 {
			c := buf.CellAt(x, y)
			if c == (terminal.Cell{}) {
				continue
			}
			drawn++
			if color.Luma(c.Bg) < color.Luma(color.White)/2 || c.Rune == '▀' && color.Luma(c.Fg) < color.Luma(color.White)/2 {
				t.Fatalf("in a white flash the air at (%d, %d) is %+v, want it light", x, y, c)
			}
		}
	}
	if drawn == 0 {
		t.Fatal("no air was drawn, so this proves nothing")
	}
}

// TestALetterInABoostsAirStaysTheGrayouts: the air of a gale and a blade tints a letter's
// cell and takes no part of its mask, which a grayout reads
func TestALetterInABoostsAirStaysTheGrayouts(t *testing.T) {
	t.Parallel()
	_, frame := airWorld(t)
	buf := frame(func(buf *render.RenderBuffer) {
		buf.SetWriteMask(visual.GrayoutMask)
		for y := range 24 {
			for x := range 80 {
				buf.SetFgOnly(x, y, 'e', color.White, terminal.AttrNone)
			}
		}
	})
	tinted := 0
	for y := range 24 {
		for x := range 80 {
			if c := buf.CellAt(x, y); c.Rune == 'e' && c.Bg != (color.RGB{}) {
				tinted++
				if mask := buf.MaskAt(x, y); mask != visual.GrayoutMask {
					t.Fatalf("a letter tinted at (%d, %d) carries mask %08b, want its own %08b", x, y, mask, visual.GrayoutMask)
				}
			}
		}
	}
	if tinted == 0 {
		t.Fatal("no letter was tinted, so this proves nothing")
	}
}

// TestAGuardsCracksRunFromItsMiddleToItsRimAllRound: each time a guard lights its
// cracks start at its middle, keep to the dome and reach its rim, leaving no third of
// it whole, and branch, a branch reaching samples well after a crack straight out
// would; they stay one pattern while it burns and differ for another cursor
func TestAGuardsCracksRunFromItsMiddleToItsRimAllRound(t *testing.T) {
	t.Parallel()
	f := newBoostField(parameter.PlayerShieldRadius, vmath.RefAspect, 80, 24)
	rg := f.radius + visual.BoostGuardMargin
	edge := rg * visual.BoostGuardCrackRim
	var r BoostRenderer
	var first []uint8
	late := 0.0
	for lit := range 20 {
		r.frame++
		cracks := r.cracksFor(1, f, 100*time.Millisecond)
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
		if later := r.cracksFor(1, f, 2*time.Second); !slices.Equal(later, cracks) {
			t.Fatal("a burning guard's cracks changed between frames")
		}
	}
	if late < 60 {
		t.Fatalf("no crack branched: none reached a sample over %.0f of 255 after a straight crack would", late)
	}
	if other := r.cracksFor(2, f, 2*time.Second); slices.Equal(other, r.cracksFor(1, f, 2*time.Second)) {
		t.Fatal("two cursors' guards cracked alike")
	}
}

// TestABoostsFieldEndsWithItsMap: a field reaches no sample past the map from any cell
// of it, however wide the shield, and one map's field serves no other
func TestABoostsFieldEndsWithItsMap(t *testing.T) {
	t.Parallel()
	gameCtx, _ := peerWorld(t, 1)
	rc, r := peerContext(gameCtx), NewBoostRenderer(gameCtx)
	for _, size := range [][2]int{{rc.MapWidth, rc.MapHeight}, {rc.MapWidth + 20, rc.MapHeight}, {rc.MapWidth + 20, rc.MapHeight + 5}} {
		rc.MapWidth, rc.MapHeight = size[0], size[1]
		if f := r.fieldFor(parameter.ShieldRadiusMax, &rc); f.spanX != size[0] || f.spanY != size[1] {
			t.Fatalf("on a map of %v a field spans %d by %d cells each way", size, f.spanX, f.spanY)
		}
	}
}

// TestABoostOfNoTotalKeepsItsPhases: a kind lit with no length of burn to measure by
// is still a share of the way in and out
func TestABoostOfNoTotalKeepsItsPhases(t *testing.T) {
	t.Parallel()
	var b component.BoostComponent
	f := boostFrame{b: &b}
	for kind, look := range visual.BoostLooks {
		for _, left := range []time.Duration{0, 1, time.Second} {
			if b.Remaining[kind] = left; look.In == 0 {
				continue // drawn alike its whole burn
			}
			if in, out := f.phase(component.BoostKind(kind)); !(in >= 0 && in <= 1) || !(out >= 0 && out <= 1) {
				t.Errorf("%s with %v left is %g in and has %g of its way out", component.BoostSpecs[kind].Name, left, in, out)
			}
		}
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
			if kind == component.BoostSurge {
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
