package renderer

import (
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// TestWallsDrawnAgainMatchAWalk: walls drawn again from the last walk are what a
// walk draws, through each change a wall's cell follows: the view, a wall rewritten,
// moved, shifted, removed, its component or its placement gone, one laid, the
// scroll's carry and a fade, walls of one cell in their order; while none changes
// no walk runs, as a write it cannot see shows
func TestWallsDrawnAgainMatchAWalk(t *testing.T) {
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		w := engine.NewWorld()
		game := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
		w.Resources.Config.ColorMode = mode
		config := w.Resources.Config
		lay := func(x, y int, wall component.WallComponent) core.Entity {
			e := w.CreateEntity(core.DomainShared)
			w.Positions.SetPosition(e, component.PositionComponent{X: x, Y: y})
			w.Components.Wall.SetComponent(e, wall)
			return e
		}
		gray, dark, red := color.RGB{R: 200, G: 200, B: 200}, color.RGB{R: 40, G: 40, B: 45}, color.RGB{R: 220, G: 40, B: 30}
		opaque := component.WallComponent{Rune: '▒', FgColor: gray, RenderFg: true, BgColor: dark, RenderBg: true}
		lay(7, 5, component.WallComponent{Rune: 'x', FgColor: red, RenderFg: true})
		var row []core.Entity
		for x := 3; x < 18; x++ {
			row = append(row, lay(x, 5, opaque))
		}
		fg := lay(4, 8, component.WallComponent{Rune: '#', FgColor: red, RenderFg: true})
		bg := lay(6, 8, component.WallComponent{BgColor: red, RenderBg: true})
		lay(8, 5, component.WallComponent{BgColor: red, RenderBg: true})

		kept := NewWallRenderer(game)
		ctx := render.RenderContext{MapWidth: config.MapWidth, MapHeight: config.MapHeight,
			ViewportWidth: 20, ViewportHeight: 12, GameXOffset: 1, GameYOffset: 1}
		// Each step draws three frames: the first after a change walks, the next walks
		// and keeps the cells, and the last draws them again
		frame := func(step string) {
			t.Helper()
			want := wallsUnder(mode, &ctx)
			fade, risen := wallFadeIn(ctx, w)
			want.SetWriteMask(visual.MaskWall)
			NewWallRenderer(game).walk(ctx, want, rockCarry(ctx, w), fade, risen, false)
			for range 3 {
				got := wallsUnder(mode, &ctx)
				kept.Render(ctx, got)
				for y := range config.MapHeight {
					for x := range config.MapWidth {
						if a, b := want.CellAt(x, y), got.CellAt(x, y); a != b {
							t.Fatalf("%v, %s: cell %d,%d drawn again is %+v, a walk draws %+v", mode, step, x, y, b, a)
						}
						if a, b := want.BackgroundAt(x, y, red), got.BackgroundAt(x, y, red); a != b {
							t.Fatalf("%v, %s: cell %d,%d shows %v drawn again, %v walked", mode, step, x, y, b, a)
						}
					}
				}
			}
		}

		frame("first")
		unseen, _ := w.Components.Wall.GetPtr(row[0])
		unseen.Rune = 'Z'
		again := wallsUnder(mode, &ctx)
		kept.Render(ctx, again)
		if c := again.CellAt(3+ctx.GameXOffset, 5+ctx.GameYOffset); c.Rune != opaque.Rune {
			t.Fatalf("%v: drew %q where nothing it follows changed, want %q drawn again", mode, c.Rune, opaque.Rune)
		}
		unseen.Rune = opaque.Rune
		ctx.CameraX, ctx.CameraY = 2, 1
		frame("view moved")
		recolored := opaque
		recolored.BgColor = red
		w.Components.Wall.SetComponent(row[2], recolored)
		frame("rewritten")
		w.Positions.Move(fg, component.PositionComponent{X: 9, Y: 9})
		frame("moved")
		w.Positions.Shift(row[:3], 0, 1, nil)
		frame("shifted")
		w.DestroyEntity(bg)
		frame("removed")
		w.Components.Wall.RemoveEntity(row[5])
		frame("no longer a wall")
		w.Positions.RemoveEntity(row[6])
		frame("unplaced")
		lay(10, 10, opaque)
		frame("laid")

		// Half a column carried and 20 columns a second, then 30 and 80 ms on
		cols := make([]engine.RockColumn, config.MapWidth)
		for x := range cols {
			cols[x] = engine.RockColumn{Floor: config.MapHeight}
		}
		w.Positions.SetRock(component.WallBlockAll, 0, cols)
		w.Positions.SetRockAhead(cols[:3])
		tick := time.Unix(1000, 0)
		w.Resources.Time.PaceTime, w.Resources.Time.DeltaTime = tick, 100*time.Millisecond
		w.Resources.Cave.Phase, w.Resources.Cave.Rate = vmath.CellSpan/2, 20*vmath.MicroRate
		ctx.GameTime = tick.Add(30 * time.Millisecond)
		frame("carried")
		ctx.GameTime = tick.Add(80 * time.Millisecond)
		frame("carried on")

		w.Resources.Transient.WallFadeIn = component.WallFadeIn{First: row[0], Last: row[len(row)-1], Elapsed: 300 * time.Millisecond, Duration: time.Second}
		frame("fading in")
		w.Resources.Transient.WallFadeIn.Elapsed = time.Second
		frame("faded in")
	}
}

// wallsUnder is a frame clipped to ctx's playfield whose cells hold what layers
// under the walls leave: a cell drawn whole, a palette background, a glyph alone
// and nothing, in turn
func wallsUnder(mode terminal.ColorMode, ctx *render.RenderContext) *render.RenderBuffer {
	buf := render.NewRenderBuffer(mode, ctx.MapWidth+2, ctx.MapHeight+2)
	for y := range ctx.MapHeight + 2 {
		for x := range ctx.MapWidth + 2 {
			switch (x + 2*y) % 4 {
			case 0:
				buf.SetWithBg(x, y, '.', color.RGB{R: uint8(x * 5)}, color.RGB{G: uint8(y * 9)})
			case 1:
				buf.SetBg256(x, y, uint8(16+x+y))
			case 2:
				buf.SetFgOnly(x, y, '+', color.RGB{B: uint8(x * 7)}, terminal.AttrNone)
			}
		}
	}
	buf.SetClip(ctx.PlayfieldRect())
	return buf
}
