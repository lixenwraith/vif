package renderer

import (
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

const bodyMapW, bodyMapH = 80, 24

// bodyStage is a world of one body of the craft's look, flown by hand a tick at a time
type bodyStage struct {
	t      *testing.T
	w      *engine.World
	game   *engine.GameContext
	r      *BehaviorRenderer
	header core.Entity
	mode   terminal.ColorMode
	now    time.Time
}

func newBodyStage(t *testing.T, mode terminal.ColorMode) *bodyStage {
	t.Helper()
	w := engine.NewWorld()
	game := engine.NewGameContextWithClock(w, bodyMapW, bodyMapH, engine.NewManualClock())
	w.Resources.Config.ColorMode = mode
	frame := visual.LookFrame{Glyphs: []string{"#####", "##G##", "#####"}, Bg: []string{"00000", "00000", "00000"}}
	look, err := visual.CompileLook(5, 3, visual.LookArt{
		Fg: []color.RGB{{R: 255, G: 220, B: 150}, {R: 40}, {R: 255, G: 128, B: 78}, {R: 242, G: 60, B: 36}},
		Bg: []color.RGB{{R: 78, G: 14, B: 12}}, Color: color.White, Body: "craft", Frames: []visual.LookFrame{frame},
	})
	if err != nil {
		t.Fatal(err)
	}
	foot := vmath.Footprint{Width: 5, Height: 3, HeaderX: 2, HeaderY: 1}
	proto := component.BehaviorPrototype{Name: "craft", Footprint: foot, HitPoints: 40, Look: look}
	proto.Homing.BaseSpeed = 8
	w.Resources.Behaviors = []component.BehaviorPrototype{proto}

	s := &bodyStage{t: t, w: w, game: game, r: NewBehaviorRenderer(game), mode: mode, header: w.CreateEntity(core.DomainShared), now: engine.SimEpoch}
	var h component.HeaderComponent
	for row := range foot.Height {
		for col := range foot.Width {
			h.MemberEntries = append(h.MemberEntries, component.MemberEntry{Entity: w.CreateEntity(core.DomainShared), OffsetX: col - foot.HeaderX, OffsetY: row - foot.HeaderY})
		}
	}
	w.Components.Header.SetComponent(s.header, h)
	w.Components.Behavior.SetComponent(s.header, component.BehaviorComponent{})
	w.Components.Combat.SetComponent(s.header, component.CombatComponent{HitPoints: 40})
	w.Components.Kinetic.SetComponent(s.header, component.KineticComponent{})
	return s
}

// put stands the body at a point of the map, flying at vx, vy
func (s *bodyStage) put(x, y, vx, vy float64) {
	k, _ := s.w.Components.Kinetic.GetPtr(s.header)
	k.PreciseX, k.PreciseY, k.VelX, k.VelY = x, y, vx, vy
	h, _ := s.w.Components.Header.GetPtr(s.header)
	at := vmath.PointAt(x, y)
	s.w.Positions.SetPosition(s.header, component.PositionComponent{X: at.X, Y: at.Y})
	for _, m := range h.MemberEntries {
		s.w.Positions.SetPosition(m.Entity, component.PositionComponent{X: at.X + m.OffsetX, Y: at.Y + m.OffsetY})
	}
}

// clock sets the world at a tick's time
func (s *bodyStage) clock(at time.Time) {
	s.now = at
	s.w.Resources.Time.Update(at, at, parameter.GameUpdateInterval)
	s.w.Resources.Time.PaceTime = at
}

// fly takes the body on n ticks the way it flies, drawing each
func (s *bodyStage) fly(n int) {
	dt := parameter.GameUpdateInterval
	for range n {
		k, _ := s.w.Components.Kinetic.GetPtr(s.header)
		s.put(k.PreciseX+k.VelX*dt.Seconds(), k.PreciseY+k.VelY*dt.Seconds(), k.VelX, k.VelY)
		s.clock(s.now.Add(dt))
		s.frame(0)
	}
}

// frame draws the world a share of a tick past its tick, text under the body as given
func (s *bodyStage) frame(share float64, text ...component.PositionComponent) *render.RenderBuffer {
	buf := render.NewRenderBuffer(s.mode, bodyMapW, bodyMapH)
	for _, at := range text {
		buf.SetFgOnly(at.X, at.Y, 'x', color.White, terminal.AttrNone)
	}
	s.r.Render(s.context(share), buf)
	return buf
}

func (s *bodyStage) context(share float64) render.RenderContext {
	return render.RenderContext{
		GameTime: s.now.Add(time.Duration(share * float64(parameter.GameUpdateInterval))),
		MapWidth: bodyMapW, MapHeight: bodyMapH, ViewportWidth: bodyMapW, ViewportHeight: bodyMapH, CellAspect: vmath.RefAspect,
	}
}

// mark is the cell the body's glyph shows in
func (s *bodyStage) mark(buf *render.RenderBuffer) (at component.PositionComponent) {
	s.t.Helper()
	shown := 0
	for y := range bodyMapH {
		for x := range bodyMapW {
			if buf.CellAt(x, y).Rune == 'G' {
				at, shown = component.PositionComponent{X: x, Y: y}, shown+1
			}
		}
	}
	if shown != 1 {
		s.t.Fatalf("the body's glyph shows in %d cells, want one", shown)
	}
	return at
}

// lit counts the cells of a row the body's light reaches over the columns from to to
func lit(buf *render.RenderBuffer, y, from, to int) (n int) {
	for x := from; x < to; x++ {
		if buf.CellAt(x, y).Bg != (color.RGB{}) {
			n++
		}
	}
	return n
}

// TestTheBodyALookNamesIsRenderedInTruecolorAlone: truecolor draws a look's body in
// place of its frames, the glyph at a frame's middle on its core, and a console the
// frames, on the body's own cells
func TestTheBodyALookNamesIsRenderedInTruecolorAlone(t *testing.T) {
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		s := newBodyStage(t, mode)
		s.put(20.5, 10.5, 0, 0)
		s.fly(1)
		buf := s.frame(0)
		if at := s.mark(buf); at != (component.PositionComponent{X: 20, Y: 10}) {
			t.Fatalf("color mode %v: the glyph stands at %+v, want the header's cell", mode, at)
		}
		framed := 0
		for y := range bodyMapH {
			for x := range bodyMapW {
				if buf.CellAt(x, y).Rune == '#' {
					framed++
				}
			}
		}
		rendered := buf.CellAt(19, 10).Bg != (color.RGB{}) && framed == 0
		if want := mode == terminal.ColorModeTrueColor; rendered != want || !want && framed != 14 {
			t.Fatalf("color mode %v: %d cells of the frame drawn and the body rendered %v, want it %v", mode, framed, rendered, want)
		}
		if core := s.w.Resources.Behaviors[0].Look.Fg[visual.BodyCore]; rendered && !halfAlike(buf.CellAt(20, 10).Bg, core) {
			t.Fatalf("the glyph stands on %v, want the core's %v", buf.CellAt(20, 10).Bg, core)
		}
	}
}

// TestABodyGlidesBetweenTicksOnItsOwnCells: a body in flight is drawn on its way from
// tick to tick, never a cell off the header's either way, and one at rest anywhere in
// its cell comes to stand on that cell's middle
func TestABodyGlidesBetweenTicksOnItsOwnCells(t *testing.T) {
	s := newBodyStage(t, terminal.ColorModeTrueColor)
	s.put(12.5, 5.5, 16, 6)
	glided := false
	for range 30 {
		s.fly(1)
		header, _ := s.w.Positions.GetPosition(s.header)
		start := s.frame(0)
		for _, share := range []float64{0, 0.3, 0.6, 1} {
			buf := s.frame(share)
			if at := s.mark(buf); vmath.IntAbs(at.X-header.X) > 1 || vmath.IntAbs(at.Y-header.Y) > 1 {
				t.Fatalf("the glyph stands at %+v with the header at %+v, %v of the way through a tick", at, header, share)
			}
			for y := range bodyMapH {
				for x := range bodyMapW {
					glided = glided || share < 1 && buf.CellAt(x, y) != start.CellAt(x, y)
				}
			}
		}
	}
	if !glided {
		t.Fatal("no frame between two ticks drew the body anywhere but where the tick left it")
	}

	s = newBodyStage(t, terminal.ColorModeTrueColor)
	s.put(20.5, 10.5, 0, 0)
	s.fly(1)
	s.put(20.05, 10.95, 0, 0)
	s.fly(int(4*visual.BodySettle/parameter.GameUpdateInterval) + 1)
	if f := s.r.body.flights[0].is; vmath.Magnitude(f.x-20.5, f.y-10.5) > 0.05 {
		t.Fatalf("at rest off its cell's middle it stands at %.2f, %.2f, want 20.5, 10.5", f.x, f.y)
	}
}

// TestAWakeRunsBackAlongTheFlightUnderItsText: the wake lies behind the body, the
// longer the faster it flew, and text standing in it stays, whole, in its color
func TestAWakeRunsBackAlongTheFlightUnderItsText(t *testing.T) {
	var text []component.PositionComponent
	for y := 8; y <= 12; y++ {
		for x := 30; x < 54; x++ {
			text = append(text, component.PositionComponent{X: x, Y: y})
		}
	}
	var long [2]int
	for i, speed := range []float64{8, 16} {
		s := newBodyStage(t, terminal.ColorModeTrueColor)
		s.put(60.5-speed*2, 10.5, speed, 0)
		s.fly(40)
		buf := s.frame(1, text...)
		if long[i] = lit(buf, 10, 0, 54); long[i] == 0 || lit(buf, 10, 69, bodyMapW) != 0 {
			t.Fatalf("at %v cells a second the light of a body at column 60 lies over %d columns to 54 and %d from 69", speed, long[i], lit(buf, 10, 69, bodyMapW))
		}
		for _, at := range text {
			if cell := buf.CellAt(at.X, at.Y); cell.Rune != 'x' || cell.Fg != color.White {
				t.Fatalf("the text at %+v shows %q in %v under the wake", at, cell.Rune, cell.Fg)
			}
		}
	}
	if long[1] <= long[0] {
		t.Fatalf("the wake lights %d columns at twice the speed, want more than %d", long[1], long[0])
	}
}

// TestAWakeStartsOverWhereNoFlightLeads: a body put elsewhere between two ticks, or
// drawn at an earlier time as a seek does, is drawn where it stands and leaves no
// wake across the way between
func TestAWakeStartsOverWhereNoFlightLeads(t *testing.T) {
	for name, to := range map[string]struct {
		x    float64
		back time.Duration
	}{"put elsewhere": {x: 64.5}, "sought back": {x: 14.5, back: time.Minute}} {
		s := newBodyStage(t, terminal.ColorModeTrueColor)
		s.put(10.5, 10.5, 8, 0)
		s.fly(20)
		s.put(to.x, 10.5, 8, 0)
		s.clock(s.now.Add(-to.back))
		s.fly(1)
		buf := s.frame(1)
		header, _ := s.w.Positions.GetPosition(s.header)
		if at := s.mark(buf); at != header || lit(buf, 10, 26, 40) != 0 {
			t.Errorf("%s: drawn at %+v with the header at %+v, %d cells of the way between lit", name, at, header, lit(buf, 10, 26, 40))
		}
	}
}

// TestABodyGoesOutWithItsLifetime: a body dims over the last of its lifetime and at
// its end draws nothing
func TestABodyGoesOutWithItsLifetime(t *testing.T) {
	s := newBodyStage(t, terminal.ColorModeTrueColor)
	s.put(20.5, 10.5, 0, 0)
	light := func(left time.Duration) (sum int) {
		var timer component.TimerComponent
		timer.Slots[component.TimerDeadline] = component.Countdown{Remaining: left, Duration: time.Minute}
		s.w.Components.Timer.SetComponent(s.header, timer)
		s.clock(s.now.Add(parameter.GameUpdateInterval))
		buf := s.frame(0)
		for x := range bodyMapW {
			c := buf.CellAt(x, 10)
			if c.Bg != (color.RGB{}) {
				sum += int(color.Luma(c.Bg)) - int(color.Luma(visual.RgbBackground))
			}
		}
		return sum
	}
	whole, dim, out := light(visual.BodyFade), light(visual.BodyFade/3), light(0)
	if !(whole > dim && dim > 0 && out == 0) {
		t.Fatalf("a body sheds %d, then %d as it goes out and %d at its end, want ever less and none", whole, dim, out)
	}
}

// TestABodysBarGoesAsItBeginsToGoOut: the health bar over a rendered body is gone while
// the body goes out with its lifetime, and stands over a console's, whose frames show to
// the end
func TestABodysBarGoesAsItBeginsToGoOut(t *testing.T) {
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		s := newBodyStage(t, mode)
		s.put(40.5, 12.5, 0, 0)
		bar := func(left time.Duration) bool {
			var timer component.TimerComponent
			timer.Slots[component.TimerDeadline] = component.Countdown{Remaining: left, Duration: time.Minute}
			s.w.Components.Timer.SetComponent(s.header, timer)
			buf := render.NewRenderBuffer(mode, bodyMapW, bodyMapH)
			NewHealthBarRenderer(s.game).Render(s.context(0), buf)
			for y := range bodyMapH {
				for x := range bodyMapW {
					if buf.CellAt(x, y) != (terminal.Cell{}) {
						return true
					}
				}
			}
			return false
		}
		if whole, going := bar(visual.BodyFade), bar(visual.BodyFade/2); !whole || going != (mode == terminal.ColorMode256) {
			t.Fatalf("color mode %v: a bar over the whole body %v and as it goes out %v", mode, whole, going)
		}
	}
}

// TestABodyPaintsWithoutAllocating: once a body's canvas is as large as its flight
// takes, a frame of it takes nothing from the heap
func TestABodyPaintsWithoutAllocating(t *testing.T) {
	s := newBodyStage(t, terminal.ColorModeTrueColor)
	s.put(10.5, 10.5, 16, 0)
	s.fly(40)
	rc, buf := s.context(0.5), render.NewRenderBuffer(s.mode, bodyMapW, bodyMapH)
	if n := testing.AllocsPerRun(50, func() {
		buf.Clear()
		s.r.Render(rc, buf)
	}); n != 0 {
		t.Fatalf("a frame of a body allocated %v times, want none", n)
	}
}

// TestABodyFitsEachBlockGlyphItDraws: a cell split as a glyph of bodySplits splits it
// comes out as that glyph in the two colors, and one lit across its middle, which
// none splits, as a space, or it would jump from half to half as the light moved
func TestABodyFitsEachBlockGlyphItDraws(t *testing.T) {
	fore, back := bodyRGB{200, 40, 10}, bodyRGB{20, 30, 90}
	fit := func(lit uint8) (rune, color.RGB, color.RGB) {
		var samples [bodySamples]bodyRGB
		var sum bodyRGB
		for i := range samples {
			samples[i] = back
			if lit>>i&1 != 0 {
				samples[i] = fore
			}
			for ch := range sum {
				sum[ch] += samples[i][ch]
			}
		}
		glyph, fg, bg := bodyFit(&samples, &sum)
		return glyph, fg.rgb(), bg.rgb()
	}
	for _, split := range bodySplits {
		if glyph, fg, bg := fit(split.fg); glyph != split.r || fg != fore.rgb() || bg != back.rgb() {
			t.Errorf("samples %08b come out as %q in %v on %v, want %q in %v on %v", split.fg, glyph, fg, bg, split.r, fore, back)
		}
	}
	if glyph, _, _ := fit(0x3c); glyph != ' ' {
		t.Errorf("a cell lit across its middle comes out as %q, want a space", glyph)
	}
}
