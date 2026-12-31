package renderer

import (
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// TestASteppedCursorShowsAsAWalker: on a map that steps its cursor the cursor is a
// figure about its cell, head over body over legs. A move sets it striding at once,
// the stride's steps trading places to the left; stopped, it takes the stride it is
// in to its end before it stands. Standing, its chest swells and falls with no
// jump, and it shows a breath in only from the breath's start. A console draws it
// in glyphs.
func TestASteppedCursorShowsAsAWalker(t *testing.T) {
	w, game := glyphWorld()
	w.Resources.Config.CursorStepX, w.Resources.Config.CursorStepY = 5, 3
	r := NewCursorRenderer(game)
	breath := visual.WalkerBreath
	// The first frame a quarter of a breath in, the cursor at (10, 5)
	start := engine.SimEpoch.Truncate(breath).Add(breath + breath/4)
	frame := func(at time.Duration, x int) *render.RenderBuffer {
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 40, 24)
		r.Render(render.RenderContext{GameTime: start.Add(at), CursorX: x, CursorY: 5, CursorValid: true,
			MapWidth: 40, MapHeight: 24, ViewportWidth: 40, ViewportHeight: 24}, buf)
		return buf
	}
	shape := func(buf *render.RenderBuffer, x int) (s string) {
		for y := 4; y <= 6; y++ {
			for dx := -1; dx <= 1; dx++ {
				if c := buf.CellAt(x+dx, y).Rune; c != 0 {
					s += string(c)
				} else {
					s += " "
				}
			}
		}
		return s
	}
	const stands, breathes, strides = " ▄ ▝█▘ █ ", " ▄ ▐█▌ █ ", " ▄ ▞█▚▗▀▖"

	buf := frame(0, 10)
	if got := shape(buf, 10); got != stands {
		t.Fatalf("come to rest mid-breath the cursor shows %q, want it standing %q", got, stands)
	}
	if head, legs := buf.CellAt(10, 4).Fg, buf.CellAt(10, 6).Fg; head != visual.RgbWalkerHead || legs != visual.RgbWalkerLegs {
		t.Fatalf("its head is %v and its legs %v, want the walker's", head, legs)
	}

	// A step right, then left, then standing still through the stride's end
	step := 40 * time.Millisecond
	if got, want := shape(frame(step, 11), 11), " ▄ ▐█▘▗▛ "; got != want {
		t.Fatalf("a step right shows %q, want the stride's first step %q", got, want)
	}
	if got, want := shape(frame(2*step, 10), 10), " ▄ ▝█▌ ▜▖"; got != want {
		t.Fatalf("a step left shows %q, want the stride's other step %q", got, want)
	}
	var seen []string
	for i := 3; i <= 12; i++ {
		if got := shape(frame(time.Duration(i)*step, 10), 10); len(seen) == 0 || seen[len(seen)-1] != got {
			seen = append(seen, got)
		}
	}
	if len(seen) != 3 || seen[0] != strides || seen[1] != " ▄ ▐█▘▗▛ " || seen[2] != stands {
		t.Fatalf("stopped, the cursor showed %q: want the stride, the step after it and then standing", seen)
	}

	// A breath: no breath in shows until the next begins, and the chest's color
	// moves by little from frame to frame, up to the cursor's own
	luma := func(buf *render.RenderBuffer) float64 { return float64(color.Luma(buf.CellAt(10, 5).Fg)) }
	last, top := luma(frame(12*step, 10)), 0.0
	for at := 13 * step; at < breath+breath/2; at += step {
		buf := frame(at, 10)
		in := at >= breath*3/4 && at < breath*5/4
		if got := shape(buf, 10); (got == breathes) != in || got != breathes && got != stands {
			t.Fatalf("%v in, standing shows %q, a breath in %t: want one from the next breath's start to its middle alone", at, got, in)
		}
		l := luma(buf)
		if d := l - last; d > 0.02*top+2 || d < -0.02*top-2 {
			t.Fatalf("%v in, the chest's luma jumped from %.1f to %.1f", at, last, l)
		}
		last, top = l, max(top, l)
	}
	if whole := float64(color.Luma(visual.RgbCursorNormal)); top > whole || top < 0.98*whole {
		t.Fatalf("the chest's luma peaks at %.1f, want the cursor's own %.1f", top, whole)
	}

	w.Resources.Config.ColorMode = terminal.ColorMode256
	r = NewCursorRenderer(game)
	if got, want := shape(frame(0, 10), 10), " o  |  | "; got != want {
		t.Fatalf("a console's walker stands as %q, want %q", got, want)
	}
}
