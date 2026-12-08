package renderer

import (
	"testing"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// TestAWindowOpenDimsByItsSwitchAndAPauseByItsOwn: with a window open over the game
// Dim in menus alone decides, paused or not; with none open a pause dims where Dim
// on pause is on, and a game running never dims.
func TestAWindowOpenDimsByItsSwitchAndAPauseByItsOwn(t *testing.T) {
	r := NewDimRenderer(engine.NewGameContext(engine.NewWorld(), 20, 10))
	lit := color.RGB{R: 220, G: 120, B: 40} // a hue, which either dim, by half or to gray, changes
	for _, c := range []struct {
		ctx  render.RenderContext
		dims bool
	}{
		{render.RenderContext{WindowOpen: true, DimMenu: true}, true},
		{render.RenderContext{WindowOpen: true, IsPaused: true, DimPause: true}, false},
		{render.RenderContext{IsPaused: true, DimPause: true}, true},
		{render.RenderContext{IsPaused: true, DimMenu: true}, false},
		{render.RenderContext{DimPause: true, DimMenu: true}, false},
	} {
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 20, 10)
		buf.ClearClip() // as the orchestrator opens it for a layer that is not clipped
		buf.SetWriteMask(visual.MaskGlyph)
		buf.SetWithBg(1, 1, 'x', lit, color.RGB{R: 90, G: 90, B: 90})
		r.Render(c.ctx, buf)
		if dimmed := buf.CellAt(1, 1).Fg != lit; dimmed != c.dims {
			t.Errorf("%+v dimmed %v, want %v", c.ctx, dimmed, c.dims)
		}
	}
}
