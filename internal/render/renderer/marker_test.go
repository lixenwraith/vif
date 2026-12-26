package renderer

import (
	"math"
	"testing"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/render"
)

// TestAMarkerIsWalkedOverTheViewAlone: a marker of any size is drawn on the cells of
// it the map shows and no others, and a frame walks only those
func TestAMarkerIsWalkedOverTheViewAlone(t *testing.T) {
	for _, shape := range []component.MarkerShape{component.MarkerShapeRectangle, component.MarkerShapeInvert} {
		w := engine.NewWorld()
		game := engine.NewGameContextWithClock(w, 80, 24, engine.NewManualClock())
		w.Components.Marker.SetComponent(w.CreateEntity(core.DomainShared), component.MarkerComponent{
			X: -math.MaxInt / 2, Y: 3, Width: math.MaxInt/2 + 5, Height: math.MaxInt / 2,
			Shape: shape, Color: color.White, Intensity: 1,
		})
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		NewMarkerRenderer(game).Render(render.RenderContext{MapWidth: 80, MapHeight: 24, ViewportWidth: 80, ViewportHeight: 24}, buf)
		var zero terminal.Cell
		for y := range 24 {
			for x := range 80 {
				if drawn := buf.CellAt(x, y) != zero; drawn != (x < 5 && y >= 3) {
					t.Fatalf("shape %d: cell %d,%d drawn %t", shape, x, y, drawn)
				}
			}
		}
	}
}
