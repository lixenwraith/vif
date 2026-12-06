package renderer

import (
	"testing"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// TestHeatNotchesCloseEachTenth: at every width a level of 10k lights exactly
// through the k-th notch, so a lit notch with a dark cell after it reads 10k,
// and a full level lights the whole bar.
func TestHeatNotchesCloseEachTenth(t *testing.T) {
	t.Parallel()
	for width := 10; width <= 2000; width++ {
		k := 0
		for x := range width {
			if !heatNotch(x, width) {
				continue
			}
			k++
			if lit := heatBarLit(10*k, width); lit-1 != x {
				t.Fatalf("width %d: notch %d at column %d, but level %d lights %d cells", width, k, x, 10*k, lit)
			}
		}
		if k != 9 {
			t.Fatalf("width %d: %d notches, want 9", width, k)
		}
		if lit := heatBarLit(100, width); lit != width {
			t.Fatalf("width %d: full level lights %d cells", width, lit)
		}
	}
}

// TestASpectatorsHeatBarIsTheFollowedCursors: a viewer drives no cursor, so its
// bar lights the heat of the one it follows.
func TestASpectatorsHeatBarIsTheFollowedCursors(t *testing.T) {
	t.Parallel()
	w := engine.NewWorld()
	game := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	w.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	w.Resources.Player.SetLocal(parameter.NoPlayerSlot)
	w.Watch()
	for slot, heat := range []int{0, 50} {
		e := w.CreateEntity(core.DomainShared)
		w.Components.Heat.SetComponent(e, component.HeatComponent{Current: heat})
		w.Resources.Player.Bind(uint8(slot), e)
	}
	w.Follow(1, 0)

	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 40, 24)
	NewHeatRenderer(game).Render(render.RenderContext{ScreenWidth: 40}, buf)
	if lit, unlit := buf.CellAt(19, 0).Bg, buf.CellAt(20, 0).Bg; lit == visual.RgbBlack || unlit != visual.RgbBlack {
		t.Fatalf("half heat on the followed cursor lights to %v, then %v; want the gradient, then black", lit, unlit)
	}
}
