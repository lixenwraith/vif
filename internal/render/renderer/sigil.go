package renderer

import (
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// SigilRenderer draws non-typeable moving entities, including particles; in truecolor
// decay and blossom draw as trails under the rest.
type SigilRenderer struct {
	gameCtx *engine.GameContext
	trail   *trailPainter // nil in 256 colors
}

// NewSigilRenderer creates a new sigil renderer
func NewSigilRenderer(gameCtx *engine.GameContext) *SigilRenderer {
	r := &SigilRenderer{gameCtx: gameCtx}
	if gameCtx.World.Resources.Config.ColorMode == terminal.ColorModeTrueColor {
		r.trail = &trailPainter{}
	}
	return r
}

// Render draws all sigil entities. Rock and walls draw first, and a sigil in them,
// as a particle passing through may be, would print over them, so it is not shown.
func (r *SigilRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	buf.SetWriteMask(visual.MaskTransient)
	if r.trail != nil {
		r.trail.draw(&ctx, buf, r.gameCtx.World)
	}
	sigils, particles := r.gameCtx.World.Components.Sigil, r.gameCtx.World.Components.Particle
	if sigils.CountEntities() == 0 {
		return
	}

	positions, carry := r.gameCtx.World.Positions, rockCarry(ctx, r.gameCtx.World)
	sigils.Each(func(entity core.Entity, sigilComp *component.SigilComponent) bool {
		if r.trail != nil {
			if p, ok := particles.GetPtr(entity); ok && visual.TrailLooks[p.Behavior].Life > 0 {
				return true // drawn with its trail
			}
		}
		sigilPos, ok := positions.GetPosition(entity)
		if !ok || positions.BlocksCarried(sigilPos, carry, component.WallBlockSpawn) {
			return true
		}
		screenX, screenY, visible := ctx.MapToScreen(sigilPos.X, sigilPos.Y)
		if !visible {
			return true
		}
		buf.SetFgOnly(screenX, screenY, sigilComp.Rune, sigilComp.Color, terminal.AttrNone)
		return true
	})
}
