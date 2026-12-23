package renderer

import (
	"math"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// splashLarge is the face a button's key is drawn in
var splashLarge = &asset.SplashFaces[component.SplashLarge]

// SplashRenderer draws large block characters as background effect
type SplashRenderer struct {
	gameCtx *engine.GameContext
	palette bool // 256 colors, where a turn steps between the entries it names
}

func NewSplashRenderer(gameCtx *engine.GameContext) *SplashRenderer {
	return &SplashRenderer{
		gameCtx: gameCtx,
		palette: gameCtx.World.Resources.Config.ColorMode == terminal.ColorMode256,
	}
}

// splashInk is what a splash is drawn in: a color, or past zero a console entry
type splashInk struct {
	color color.RGB
	entry uint8
}

func (r *SplashRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	splashes := r.gameCtx.World.Components.Splash
	if splashes.CountEntities() == 0 {
		return
	}

	buf.SetWriteMask(visual.MaskTransient)
	console := r.gameCtx.World.Resources.Config.TextConsole
	since, _ := sinceTick(ctx, r.gameCtx.World.Resources.Time)

	splashes.Each(func(e core.Entity, splash *component.SplashComponent) bool {
		length := min(max(splash.Length, 0), len(splash.Content))
		if length == 0 || int(splash.Font) >= len(asset.SplashFaces) {
			return true
		}

		anchorX, anchorY, ok := r.resolveAnchor(splash)
		if !ok {
			return true
		}

		ink := r.inkOf(e, splash, since)
		face := &asset.SplashFaces[splash.Font]
		pack := face.Packed(console)
		for i := range length {
			r.renderChar(ctx, buf, face, pack, splash.Content[i], anchorX+i*face.Width, anchorY, ink)
		}
		return true
	})
}

// inkOf is what a splash is drawn in at the frame's moment: its own color, or where its
// effect has turned it, easing from the turn's first color to its second and back. A
// turn with a period follows the countdown's clock; one asked for runs on from the tick.
func (r *SplashRenderer) inkOf(e core.Entity, splash *component.SplashComponent, since time.Duration) splashInk {
	if int(splash.Effect) >= len(visual.SplashTurns) {
		return splashInk{color: splash.Color}
	}
	turn := &visual.SplashTurns[splash.Effect]
	var run float64
	switch {
	case turn.Period > 0:
		if timer, ok := r.gameCtx.World.Components.Timer.GetPtr(e); ok {
			run = float64(timer.Elapsed(component.TimerLifetime)%turn.Period) / float64(turn.Period)
		}
	case splash.Rate > 0:
		run = splash.Turned + splash.Rate*since.Seconds()
	default:
		return splashInk{color: splash.Color}
	}
	far := 0.5 - 0.5*math.Cos(2*math.Pi*run)
	ink := splashInk{color: color.Lerp(turn.From, turn.To, far)}
	if r.palette {
		ink.entry = turn.Palette256[0]
		if far >= 0.5 {
			ink.entry = turn.Palette256[1]
		}
	}
	return ink
}

// resolveAnchor returns the splash's origin in map coordinates, its offset from
// AnchorX/Y or from its anchor entity. An anchored splash follows its anchor and has
// no origin once that entity has no cell: it is leaving with its anchor
func (r *SplashRenderer) resolveAnchor(splashComp *component.SplashComponent) (int, int, bool) {
	if splashComp.AnchorEntity == 0 {
		return splashComp.AnchorX + splashComp.OffsetX, splashComp.AnchorY + splashComp.OffsetY, true
	}
	anchorPos, ok := r.gameCtx.World.AnchorCell(splashComp.AnchorEntity)
	if !ok {
		return 0, 0, false
	}
	return anchorPos.X + splashComp.OffsetX, anchorPos.Y + splashComp.OffsetY, true
}

// renderChar draws char's glyph from the cell at gameX, gameY, pack pixel rows a
// cell: a cell inked whole as its background, under whatever glyph it shows, and one
// inked in one of its two rows as a half block in the ink over the background it had
func (r *SplashRenderer) renderChar(ctx render.RenderContext, buf *render.RenderBuffer, face *asset.Face, pack int, char rune, gameX, gameY int, ink splashInk) {
	bitmap, _ := face.Glyph(char)
	_, rows := face.Cells(pack)

	for row := range rows {
		mapY := gameY + row

		for col := range face.Width {
			top := face.Ink(bitmap, col, row*pack)
			bottom := pack > 1 && face.Ink(bitmap, col, row*pack+1)
			if !top && !bottom {
				continue
			}

			screenX, screenY, visible := ctx.MapToScreen(gameX+col, mapY)
			if !visible {
				continue
			}

			switch {
			case top && (bottom || pack == 1):
				inkWhole(buf, screenX, screenY, ink)
			case top:
				inkHalf(buf, screenX, screenY, '▀', ink)
			default:
				inkHalf(buf, screenX, screenY, '▄', ink)
			}
		}
	}
}

// inkWhole draws a cell in the ink. Eight backgrounds cannot show a console's bright
// entry, so where no glyph stands a foreground block does.
func inkWhole(buf *render.RenderBuffer, x, y int, ink splashInk) {
	if ink.entry == 0 {
		buf.SetBgOnly(x, y, ink.color)
		return
	}
	buf.SetBg256(x, y, ink.entry)
	if buf.CellAt(x, y).Rune <= ' ' {
		buf.SetFgOnly(x, y, '█', color.RGB{R: ink.entry}, terminal.AttrFg256)
	}
}

func inkHalf(buf *render.RenderBuffer, x, y int, half rune, ink splashInk) {
	buf.SetWithBg(x, y, half, ink.color, buf.BackgroundAt(x, y, visual.RgbBackground))
	if ink.entry != 0 {
		buf.SetFgOnly(x, y, half, color.RGB{R: ink.entry}, terminal.AttrFg256)
	}
}
