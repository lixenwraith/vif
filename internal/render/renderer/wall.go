package renderer

import (
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

type wallCellRenderer func(buf *render.RenderBuffer, screenX, screenY int,
	char rune, fg, bg color.RGB, renderFg, renderBg bool, attrs terminal.Attr)

// WallRenderer draws wall entities with fg/bg support, and the rock field
type WallRenderer struct {
	gameCtx    *engine.GameContext
	renderCell wallCellRenderer
	runs       bool // a wall drawing both channels is an opaque cell, so its row's go as one run
	stone      stoneColumns
	drawn      []engine.RockColumn // the rock's columns and those ahead of it, this frame
	shown      wallFrame
	walked     wallKey // what the last walk's cells followed from
}

// wallFrame is the walls' cells as the last walk of the store drew them, in its
// order: a draw is n cells from x, y, a run of opaque cells or one drawn as its
// wall asked, fg and bg its channels. While its key holds a walk draws the same.
type wallFrame struct {
	key   wallKey
	valid bool
	draws []wallDraw
	cells []terminal.Cell
}

type wallDraw struct {
	x, y, n int32
	run     bool
	fg, bg  bool
}

// wallKey is what a walk's cells follow from: the store's writes and its walls'
// moves, the scroll's carry and where the view puts the map
type wallKey struct {
	version, moves               uint64
	carry                        int
	mapW, mapH, viewW, viewH     int
	cameraX, cameraY, offX, offY int
	gameX, gameY                 int
}

func NewWallRenderer(ctx *engine.GameContext) *WallRenderer {
	r := &WallRenderer{
		gameCtx: ctx,
	}

	if ctx.World.Resources.Config.ColorMode == terminal.ColorMode256 {
		r.renderCell = r.renderCell256
		r.stone.index256 = true
	} else {
		r.renderCell = r.renderCellTrueColor
		r.runs = true
	}

	return r
}

// Render draws the rock and the walls where the cave's scroll stands at the frame's
// moment: rock and shared walls ride it, carried on from their cells by the part of a
// tick since, as the drift's layers are. The walls are drawn again as a walk kept
// them while nothing they follow changed, and walked while a maze fades in.
func (r *WallRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	walls := world.Components.Wall
	rock := world.Positions.Rock()
	if walls.CountEntities() == 0 && rock == nil {
		return
	}
	buf.SetWriteMask(visual.MaskWall)
	carry := rockCarry(ctx, world)
	if rock != nil {
		r.renderRock(&ctx, buf, rock, carry)
	}
	if fade, risen := wallFadeIn(ctx, world); fade != (component.WallFadeIn{}) {
		r.shown.valid = false
		r.walk(ctx, buf, carry, fade, risen, false)
		return
	}
	key := wallKey{walls.Version(), world.Positions.WallMoves(), carry,
		ctx.MapWidth, ctx.MapHeight, ctx.ViewportWidth, ctx.ViewportHeight,
		ctx.CameraX, ctx.CameraY, ctx.MapOffsetX, ctx.MapOffsetY, ctx.GameXOffset, ctx.GameYOffset}
	if r.shown.valid && r.shown.key == key {
		r.replay(buf)
		return
	}
	// Cells are kept once a key holds a second frame: a view moving every frame
	// costs the walk alone
	keep := key == r.walked
	if r.walked = key; keep {
		r.shown = wallFrame{key: key, valid: true, draws: r.shown.draws[:0], cells: r.shown.cells[:0]}
	}
	r.walk(ctx, buf, carry, component.WallFadeIn{}, 1, keep)
}

// walk draws each wall the view shows, those of the fade risen this far over what
// lies under them, and keeps the others' cells in r.shown when keep
func (r *WallRenderer) walk(ctx render.RenderContext, buf *render.RenderBuffer, carry int, fade component.WallFadeIn, risen float64, keep bool) {
	positions := r.gameCtx.World.Positions
	r.gameCtx.World.Components.Wall.Each(func(wallEntity core.Entity, wallComp *component.WallComponent) bool {
		if !(wallComp.RenderFg || wallComp.RenderBg) {
			return true
		}

		pos, ok := positions.GetPosition(wallEntity)
		if !ok {
			return true
		}
		if wallEntity.Domain() == core.DomainShared {
			pos.X -= carry
		}

		screenX, screenY, visible := ctx.MapToScreen(pos.X, pos.Y)
		switch {
		case !visible:
		case wallEntity >= fade.First && wallEntity <= fade.Last:
			r.renderRising(buf, screenX, screenY, wallComp, risen)
		default:
			r.renderCell(buf, screenX, screenY, wallComp.Rune, wallComp.FgColor, wallComp.BgColor,
				wallComp.RenderFg, wallComp.RenderBg, wallComp.Attrs)
			if keep {
				r.shown.add(screenX, screenY, wallComp, r.runs)
			}
		}
		return true
	})
}

// add keeps a wall's cell, joining an opaque one to the run it extends
func (f *wallFrame) add(x, y int, wall *component.WallComponent, runs bool) {
	if runs && wall.RenderFg && wall.RenderBg {
		f.cells = append(f.cells, terminal.Cell{Rune: wall.Rune, Fg: wall.FgColor, Bg: wall.BgColor})
		if n := len(f.draws); n > 0 {
			if last := &f.draws[n-1]; last.run && last.y == int32(y) && last.x+last.n == int32(x) {
				last.n++
				return
			}
		}
		f.draws = append(f.draws, wallDraw{x: int32(x), y: int32(y), n: 1, run: true})
		return
	}
	f.cells = append(f.cells, terminal.Cell{Rune: wall.Rune, Fg: wall.FgColor, Bg: wall.BgColor, Attrs: wall.Attrs})
	f.draws = append(f.draws, wallDraw{x: int32(x), y: int32(y), n: 1, fg: wall.RenderFg, bg: wall.RenderBg})
}

// replay draws the walls' cells the last walk kept, in its order
func (r *WallRenderer) replay(buf *render.RenderBuffer) {
	cells := r.shown.cells
	for _, d := range r.shown.draws {
		run := cells[:d.n]
		cells = cells[d.n:]
		if d.run {
			buf.SetRunWithBg(int(d.x), int(d.y), run)
			continue
		}
		c := &run[0]
		r.renderCell(buf, int(d.x), int(d.y), c.Rune, c.Fg, c.Bg, d.fg, d.bg, c.Attrs)
	}
}

// renderRising draws a wall risen this far from the ground already drawn under it
func (r *WallRenderer) renderRising(buf *render.RenderBuffer, screenX, screenY int, wall *component.WallComponent, risen float64) {
	under := buf.BackgroundAt(screenX, screenY, visual.RgbBackground)
	fg, bg := visual.WallRGB(wall)
	r.renderCell(buf, screenX, screenY, wall.Rune, color.Blend(under, fg, risen), color.Blend(under, bg, risen),
		wall.RenderFg, wall.RenderBg, wall.Attrs&^(terminal.AttrFg256|terminal.AttrBg256))
}

// wallFadeIn is the walls fading in at the frame's moment and how far they have
// risen from the ground under them; the zero run, once they stand, names no wall
func wallFadeIn(ctx render.RenderContext, world *engine.World) (component.WallFadeIn, float64) {
	fade := world.Resources.Transient.WallFadeIn
	if fade.Duration <= 0 {
		return component.WallFadeIn{}, 1
	}
	since, _ := sinceTick(ctx, world.Resources.Time)
	risen := float64(fade.Elapsed+since) / float64(fade.Duration)
	if risen >= 1 {
		return component.WallFadeIn{}, 1
	}
	return fade, risen
}

// rockCarry is how many columns the cave's scroll stands past its tick at the frame's
// moment, as far as the columns ahead of the rock reach
func rockCarry(ctx render.RenderContext, world *engine.World) int {
	rock := world.Positions.Rock()
	since, ok := sinceTick(ctx, world.Resources.Time)
	if rock == nil || !ok {
		return 0
	}
	return min(world.Resources.Cave.Carry(since), len(rock.Ahead()))
}

func (r *WallRenderer) renderCellTrueColor(buf *render.RenderBuffer, screenX, screenY int,
	char rune, fg, bg color.RGB, renderFg, renderBg bool, attrs terminal.Attr) {

	if renderFg && renderBg {
		buf.SetWithBg(screenX, screenY, char, fg, bg)
	} else if renderFg {
		buf.SetFgOnly(screenX, screenY, char, fg, terminal.AttrNone)
	} else if renderBg {
		buf.SetBgOnly(screenX, screenY, bg)
	}
}

// renderCell256 draws a wall cell from its palette indices, taking the nearest where it has RGB
func (r *WallRenderer) renderCell256(buf *render.RenderBuffer, screenX, screenY int,
	char rune, fg, bg color.RGB, renderFg, renderBg bool, attrs terminal.Attr) {

	fgIdx, bgIdx := wallIndex256(fg, attrs&terminal.AttrFg256 != 0), wallIndex256(bg, attrs&terminal.AttrBg256 != 0)
	char, swap := wallShade256(char)
	if swap {
		if renderFg && renderBg {
			fgIdx, bgIdx = bgIdx, fgIdx
		} else {
			char = '▒'
		}
	}

	if renderBg {
		buf.SetBg256(screenX, screenY, bgIdx)
	}
	if renderFg && char != 0 {
		buf.SetFgOnly(screenX, screenY, char, color.RGB{R: fgIdx}, terminal.AttrFg256)
	}
}

func wallIndex256(c color.RGB, index bool) uint8 {
	if index {
		return c.R
	}
	return color.RGBTo256(c)
}

// wallShade256 is the shade mixing a quadrant block's two colors in the share it fills, since
// console fonts lack quadrants: a quarter ░, a half ▒, three quarters ░ with the colors swapped
func wallShade256(char rune) (shade rune, swap bool) {
	switch char {
	case '▘', '▝', '▖', '▗':
		return '░', false
	case '▀', '▄', '▌', '▐', '▚', '▞':
		return '▒', false
	case '▛', '▜', '▙', '▟', '▓':
		return '░', true
	}
	return char, false
}
