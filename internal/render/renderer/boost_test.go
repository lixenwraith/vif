package renderer

import (
	"math"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/render"
)

// TestEveryLitBoostDrawsAboutItsCursorInBothColorModes: with none lit nothing is
// drawn, and a kind lit draws in truecolor and on a console alike: one with a field
// inside its reach of the cursor, a sweep's rays past the shield, a chain its length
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
			paint, name := &boostPaints[kind], component.BoostSpecs[kind].Name
			if paint.reach == nil && paint.over == nil {
				continue
			}
			b.Remaining[kind], b.Total[kind] = time.Second, 2*time.Second
			n, far := drawn()
			b.Remaining[kind] = 0
			if n == 0 {
				t.Fatalf("mode %d: a lit %s drew nothing", mode, name)
			}
			if reach := parameter.PlayerShieldRadius; paint.reach != nil && far > paint.reach(reach)+1 || paint.reach == nil && far <= reach {
				t.Fatalf("mode %d: a lit %s drew %d cells as far as %.1f columns out, off its reach", mode, name, n, far)
			}
		}

		chain := w.CreateEntity(core.DomainPlayer)
		w.Components.Chain.SetComponent(chain, component.ChainComponent{Owner: cursors[0], ToX: at.X + 20, ToY: at.Y})
		var timer component.TimerComponent
		timer.Slots[component.TimerDeadline] = component.Countdown{Remaining: parameter.BoostChainHaul / 2, Duration: parameter.BoostChainDuration}
		w.Components.Timer.SetComponent(chain, timer)
		if n, far := drawn(); n != 20 || far != 20 {
			t.Fatalf("mode %d: a chain thrown 20 columns drew %d links as far as %.1f, want 20 to its end", mode, n, far)
		}
	}
}
