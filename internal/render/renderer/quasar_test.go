package renderer

import (
	"math"
	"testing"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

func TestQuasarZapRangeIsClippedToMapBounds(t *testing.T) {
	ctx := render.RenderContext{
		ViewportWidth:  20,
		ViewportHeight: 12,
		MapOffsetX:     5,
		MapOffsetY:     3,
		MapWidth:       10,
		MapHeight:      6,
		CellAspect:     vmath.RefAspect,
	}
	minX, minY, _ := ctx.MapToScreen(0, 0)
	maxX, maxY, _ := ctx.MapToScreen(ctx.MapWidth-1, ctx.MapHeight-1)
	tests := []struct {
		name string
		x    int
		y    int
	}{
		{name: "left", x: 0, y: 3},
		{name: "right", x: ctx.MapWidth - 1, y: 3},
		{name: "top", x: 5, y: 0},
		{name: "bottom", x: 5, y: ctx.MapHeight - 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 20, 12)
			(&QuasarRenderer{zapCell: zapCellTrueColor}).renderZapRange(ctx, buf, tt.x, tt.y, &component.QuasarComponent{ZapRadius: 5})

			var zero color.RGB
			drawnInside := false
			for y := range ctx.ViewportHeight {
				for x := range ctx.ViewportWidth {
					drawn := buf.CellAt(x, y).Bg != zero
					insideMap := x >= minX && x <= maxX && y >= minY && y <= maxY
					if drawn && !insideMap {
						t.Fatalf("zap range drew outside map at screen (%d,%d)", x, y)
					}
					drawnInside = drawnInside || drawn
				}
			}
			if !drawnInside {
				t.Fatal("zap range did not draw its visible in-map arc")
			}
		})
	}
}

func TestQuasarZapRangeRespectsCameraViewport(t *testing.T) {
	ctx := render.RenderContext{
		GameXOffset:    2,
		GameYOffset:    1,
		ViewportWidth:  10,
		ViewportHeight: 6,
		CameraX:        6,
		CameraY:        4,
		MapWidth:       20,
		MapHeight:      14,
		CellAspect:     vmath.RefAspect,
	}
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 14, 8)
	(&QuasarRenderer{zapCell: zapCellTrueColor}).renderZapRange(ctx, buf, ctx.CameraX, ctx.CameraY+3, &component.QuasarComponent{ZapRadius: 5})

	var zero color.RGB
	drawnInside := false
	for y := range 8 {
		for x := range 14 {
			drawn := buf.CellAt(x, y).Bg != zero
			insideViewport := x >= ctx.GameXOffset && x < ctx.GameXOffset+ctx.ViewportWidth &&
				y >= ctx.GameYOffset && y < ctx.GameYOffset+ctx.ViewportHeight
			if drawn && !insideViewport {
				t.Fatalf("zap range drew outside camera viewport at screen (%d,%d)", x, y)
			}
			drawnInside = drawnInside || drawn
		}
	}
	if !drawnInside {
		t.Fatal("zap range did not draw its visible camera-cropped arc")
	}
}

// TestAQuasarsJetsReachAsFarAsItsDisk: the jets' glow up and down the middle column
// reaches as far in column units as the disk's along the middle row, so square cells
// draw them as many rows long as the disk is columns
func TestAQuasarsJetsReachAsFarAsItsDisk(t *testing.T) {
	for _, aspect := range []vmath.Aspect{vmath.RefAspect, 1} {
		ctx := render.RenderContext{ViewportWidth: 40, ViewportHeight: 30, MapWidth: 40, MapHeight: 30, CellAspect: aspect}
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 40, 30)
		look := quasarLook{aspect: aspect}
		look.renderGlow(ctx, buf, 20, 15)
		lit := func(x, y int) bool { return buf.CellAt(x, y).Bg != color.RGB{} }
		cols, rows := parameter.QuasarHeaderOffsetX, parameter.QuasarHeaderOffsetY
		for lit(20+cols+1, 15) {
			cols++
		}
		for lit(20, 15+rows+1) {
			rows++
		}
		if got := aspect.Circular(float64(rows)); math.Abs(got-float64(cols)) >= aspect.Circular(1) {
			t.Errorf("aspect %v: jets %d rows (%.1f columns) against a disk %d columns", aspect, rows, got, cols)
		}
	}
}

// TestAQuasarsGlowStandsRoundItsBody: the glow centers on the cells the members
// stand on, which trail the header a tick while the quasar moves
func TestAQuasarsGlowStandsRoundItsBody(t *testing.T) {
	w := engine.NewWorld()
	gameCtx := engine.NewGameContextWithClock(w, 80, 24, engine.NewManualClock())
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	const bodyX, bodyY = 40, 12
	header := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(header, component.PositionComponent{X: bodyX + 1, Y: bodyY})
	w.Components.Quasar.SetComponent(header, component.QuasarComponent{})
	w.Components.Combat.SetComponent(header, component.CombatComponent{})
	var h component.HeaderComponent
	for dy := -parameter.QuasarHeaderOffsetY; dy <= parameter.QuasarHeaderOffsetY; dy++ {
		for dx := -parameter.QuasarHeaderOffsetX; dx <= parameter.QuasarHeaderOffsetX; dx++ {
			m := w.CreateEntity(core.DomainShared)
			w.Positions.SetPosition(m, component.PositionComponent{X: bodyX + dx, Y: bodyY + dy})
			h.MemberEntries = append(h.MemberEntries, component.MemberEntry{Entity: m, OffsetX: dx, OffsetY: dy})
		}
	}
	w.Components.Header.SetComponent(header, h)
	ctx := peerContext(gameCtx)
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, ctx.ScreenWidth, ctx.ScreenHeight)
	NewQuasarRenderer(gameCtx).Render(ctx, buf)
	sx, sy, _ := ctx.MapToScreen(bodyX, bodyY)
	left, right := 0, 0
	for buf.CellAt(sx-left-1, sy).Bg != (color.RGB{}) {
		left++
	}
	for buf.CellAt(sx+right+1, sy).Bg != (color.RGB{}) {
		right++
	}
	if left == 0 || left != right {
		t.Fatalf("the glow reaches %d columns left of the body's core and %d right, want as far each way", left, right)
	}
}

// TestAZapRangeUnderACellIsNone: a ring needs a cell of radius, and one of less,
// down to the least a number holds, draws nothing
func TestAZapRangeUnderACellIsNone(t *testing.T) {
	ctx := render.RenderContext{ViewportWidth: 20, ViewportHeight: 12, MapWidth: 20, MapHeight: 12, CellAspect: vmath.RefAspect}
	for _, radius := range []float64{math.SmallestNonzeroFloat64, 0.5, 0, -5} {
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 20, 12)
		(&QuasarRenderer{zapCell: zapCellTrueColor}).renderZapRange(ctx, buf, 10, 6, &component.QuasarComponent{ZapRadius: radius})
		for y := range 12 {
			for x := range 20 {
				if buf.CellAt(x, y).Bg != (color.RGB{}) {
					t.Fatalf("a range of %g columns drew cell %d,%d", radius, x, y)
				}
			}
		}
	}
}

// TestAQuasarDrawsTheMembersOfItsOwnBody: a member standing off the body's cells is
// none the quasar has a glyph for and is left undrawn
func TestAQuasarDrawsTheMembersOfItsOwnBody(t *testing.T) {
	w := engine.NewWorld()
	gameCtx := engine.NewGameContextWithClock(w, 80, 24, engine.NewManualClock())
	ctx := peerContext(gameCtx)
	r, l := NewQuasarRenderer(gameCtx), &quasarLook{aspect: ctx.CellAspect}
	for x, off := range [][2]int{{0, 0}, {parameter.QuasarHeaderOffsetX + 1, 0}, {-parameter.QuasarHeaderOffsetX - 1, 0},
		{0, parameter.QuasarHeaderOffsetY + 1}, {0, component.CellMin}} {
		m := w.CreateEntity(core.DomainShared)
		w.Positions.SetPosition(m, component.PositionComponent{X: 10 + x, Y: 5})
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		r.renderMembers(ctx, buf, &component.HeaderComponent{MemberEntries: []component.MemberEntry{{Entity: m, OffsetX: off[0], OffsetY: off[1]}}}, l)
		sx, sy, _ := ctx.MapToScreen(10+x, 5)
		if drawn := buf.CellAt(sx, sy) != (terminal.Cell{}); drawn != (x == 0) {
			t.Errorf("a member %v off the core is drawn %t", off, drawn)
		}
	}
}
