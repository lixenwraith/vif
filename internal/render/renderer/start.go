package renderer

import (
	"fmt"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/terminal/tui"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// startPalette is the start screen's colors: lixen.com's in truecolor, console entries in
// 256 colors but for an emulator's mark and button, which keep the site's through xterm's cube
type startPalette struct {
	bg, button, buttonText, ghost, ghostText color.RGB
	ring, alarm                              color.RGB // the identity button's ring and its glyph
}

// StartScreenRenderer draws the start screen while the launch waits for its press on a
// host without one of its own: every row above the status bar in the site's colors, the
// mark centered two fifths of the shorter side, the prompt under it as the site's button,
// and the help button, where help opens, in the top right corner. The status bar stays,
// for commands.
type StartScreenRenderer struct {
	adapter *TUIAdapter
	logo    logoCells
	console *render.Console // a text console's, in whose entries the mark is drawn
	pal     startPalette
	round   tui.LineType // the corners a small button's frame takes: rounded, or a console's single
	frame   bool         // a console's fonts lack the half blocks that round the button
	exact   bool         // an emulator in 256 colors: the mark and the button keep the site's colors
}

// NewStartScreenRenderer creates the start screen renderer
func NewStartScreenRenderer(gameCtx *engine.GameContext) *StartScreenRenderer {
	return NewStartScreen(gameCtx.World.Resources.Config)
}

// NewStartScreen creates the start screen renderer for frames in cfg's colors, as the
// launch's boot page draws before its run has a context
func NewStartScreen(cfg *engine.ConfigResource) *StartScreenRenderer {
	r := &StartScreenRenderer{
		pal: startPalette{bg: visual.RgbStartBg, button: visual.RgbStartButton, buttonText: visual.RgbStartButtonText,
			ghost: visual.RgbStartGhost, ghostText: visual.RgbStartGhostText,
			ring: visual.RgbStartIdentityRing, alarm: visual.RgbStartIdentity},
		round: tui.LineRounded,
	}
	if cfg.ColorMode == terminal.ColorMode256 {
		c := render.ConsoleFor(cfg.ConsolePalette)
		r.frame, r.exact = cfg.TextConsole, !cfg.TextConsole
		r.pal.ghost, r.pal.ghostText = c.Color(visual.Start256Ghost), c.Color(visual.Start256GhostText)
		r.pal.ring, r.pal.alarm = c.Color(visual.Start256IdentityRing), c.Color(visual.Start256Identity)
		if r.frame {
			r.round = tui.LineSingle // a text console's font has no rounded corners
		}
		if r.frame {
			r.console = c
			r.pal.bg, r.pal.button, r.pal.buttonText = c.Color(visual.Start256Bg), c.Color(visual.Start256Button), c.Color(visual.Start256ButtonText)
		} else {
			// The page is the console's black, which an emulator gets as the theme background:
			// the mark and the button's caps blend into the same
			r.pal.bg = visual.RgbBackground
		}
	}
	return r
}

// Render implements SystemRenderer
func (r *StartScreenRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	w, h := ctx.ScreenWidth, min(ctx.GameYOffset+ctx.ViewportHeight+1, ctx.ScreenHeight)
	if !ctx.StartScreen || w < 1 || h < 1 {
		return
	}
	if r.adapter == nil {
		r.adapter = NewTUIAdapter(w, h)
	} else if r.adapter.Width() != w || r.adapter.Height() != h {
		r.adapter.Resize(w, h)
	}
	r.adapter.Clear(r.pal.bg)
	root := r.adapter.Region()

	label := tui.Truncate(ctx.Prompt, w-2*parameter.StartButtonPadX)
	lay := render.LayStart(w, h, ctx.CellAspect, tui.RuneLen(label), ctx.StartIdentity, ctx.StartAsk, askLines, len(ctx.StartSteps))

	// The mark centered, as the page's is, moved up or shrunk so what stands under it fits
	var mark, button tui.Region
	if !lay.Mark.Empty() {
		mark = root.Sub(lay.Mark.X0, lay.Mark.Y0, lay.Mark.Width(), lay.Mark.Height())
		for i, c := range r.logo.layout(mark.W, mark.H, ctx.CellAspect, r.pal.bg, r.console) {
			if c.Rune != 0 {
				mark.CellOpaque(i%mark.W, i/mark.W, c.Rune, c.Fg, c.Bg, terminal.AttrNone)
			}
		}
	}
	if !lay.Button.Empty() && !ctx.StartBoot {
		button = root.Sub(lay.Button.X0, lay.Button.Y0, lay.Button.Width(), lay.Button.Height())
		r.button(button, label)
	}
	bars := r.steps(root, lay.Steps, ctx.StartSteps)
	// The identity button: the page's round one, a ring of the warning color about its glyph
	if id := lay.Identity; !id.Empty() {
		box := root.Sub(id.X0, id.Y0, id.Width(), id.Height())
		box.Box(r.round, r.pal.ring)
		box.TextCenter(1, string(parameter.StartIdentityKey), r.pal.alarm, r.pal.bg, terminal.AttrBold)
	}

	if help := render.StartHelpRect(w, ctx.StartHelp); ctx.StartHelp != "" && help.X0 >= 0 && help.Y1 <= h {
		box := root.Sub(help.X0, help.Y0, help.Width(), help.Height())
		box.Box(tui.LineSingle, r.pal.ghost) // a text console's font has no rounded corners
		box.Text(2, 1, ctx.StartHelp, r.pal.ghostText, r.pal.bg, terminal.AttrNone)
	}

	if !lay.Ask.Empty() {
		r.ask(root, lay)
	}

	r.adapter.FlushTo(buf, 0, 0, visual.MaskUI)
	// An emulator in 256 colors draws 0-15 in its theme but xterm's cube as it is
	if r.exact {
		for _, kept := range [...]tui.Region{mark, button} {
			if x, y, kw, kh := kept.Bounds(); kw > 0 && kh > 0 {
				buf.KeepExact(render.RectWH(x, y, kw, kh))
			}
		}
		for _, kept := range append(bars, lay.Identity, lay.Ask) {
			buf.KeepExact(kept)
		}
	}
}

// steps draws each of the launch's steps on its row, centered: its text, and for one
// that counts, a bar of the button's color over the ring's and the share in percent,
// the bar left out where the row is too narrow. It returns the bars, which keep the
// site's colors as the button does.
func (r *StartScreenRenderer) steps(root tui.Region, at render.Rect, steps []render.StartStep) []render.Rect {
	var bars []render.Rect
	for i, s := range steps[:min(len(steps), at.Height())] {
		row := root.Sub(at.X0, at.Y0+i, at.Width(), 1)
		text, pct, bar := s.Text, "", parameter.StartStepBar
		if s.Share >= 0 {
			pct = fmt.Sprintf(" %4s", fmt.Sprintf("%d%%", int(min(s.Share, 1)*100)))
		}
		if s.Share < 0 || tui.RuneLen(text)+1+bar+len(pct) > row.W {
			row.TextCenter(0, tui.Truncate(text+pct, row.W), r.pal.ghostText, r.pal.bg, terminal.AttrNone)
			continue
		}
		x := (row.W - tui.RuneLen(text) - 1 - bar - len(pct)) / 2
		row.Text(x, 0, text, r.pal.ghostText, r.pal.bg, terminal.AttrNone)
		x += tui.RuneLen(text) + 1
		fill := int(max(s.Share, 0) * float64(bar))
		for j := range bar {
			track := r.pal.ghost
			if j < fill {
				track = r.pal.button
			}
			row.CellOpaque(x+j, 0, ' ', r.pal.ghostText, track, terminal.AttrNone)
		}
		row.Text(x+bar, 0, pct, r.pal.ghostText, r.pal.bg, terminal.AttrNone)
		bars = append(bars, render.RectWH(at.X0+x, at.Y0+i, bar, 1))
	}
	return bars
}

// askLines is the rows the identity window's text wraps to at width
func askLines(width int) int { return len(tui.WrapText(parameter.StartAskText, width)) }

// ask draws the window the identity button opens over the screen's middle: its title,
// what a reset does, and its two buttons, the one Enter presses filled
func (r *StartScreenRenderer) ask(root tui.Region, lay render.StartLayout) {
	a := lay.Ask
	win := root.Sub(a.X0, a.Y0, a.Width(), a.Height())
	win.Fill(r.pal.bg)
	win.Box(r.round, r.pal.ring)
	win.TextCenter(1, parameter.StartAskTitle, r.pal.buttonText, r.pal.bg, terminal.AttrBold)
	for i, line := range tui.WrapText(parameter.StartAskText, a.Width()-4) {
		win.Text(2, 3+i, line, r.pal.ghostText, r.pal.bg, terminal.AttrNone)
	}
	yes := root.Sub(lay.AskYes.X0, lay.AskYes.Y0, lay.AskYes.Width(), 1)
	yes.Fill(r.pal.button)
	yes.TextCenter(0, parameter.StartAskYes, r.pal.buttonText, r.pal.button, terminal.AttrBold)
	no := root.Sub(lay.AskNo.X0, lay.AskNo.Y0, lay.AskNo.Width(), 1)
	no.TextCenter(0, "["+parameter.StartAskNo+"]", r.pal.ghostText, r.pal.bg, terminal.AttrNone)
}

// button draws the prompt as the site's primary button: a filled row between half-block
// rows whose quadrant corners round it, or on a console a frame of lines every font has
func (r *StartScreenRenderer) button(region tui.Region, label string) {
	mid := region.H / 2
	if r.frame {
		if region.H >= 3 {
			region.Box(tui.LineDouble, r.pal.button)
		}
		region.TextCenter(mid, label, r.pal.buttonText, r.pal.bg, terminal.AttrNone)
		return
	}
	region.Sub(0, mid, region.W, 1).Fill(r.pal.button)
	region.TextCenter(mid, label, r.pal.buttonText, r.pal.button, terminal.AttrBold)
	if region.H < 3 {
		return
	}
	for x := range region.W {
		end := 1
		switch x {
		case 0:
			end = 0
		case region.W - 1:
			end = 2
		}
		region.CellOpaque(x, mid-1, visual.ButtonCapTop[end], r.pal.button, r.pal.bg, terminal.AttrNone)
		region.CellOpaque(x, mid+1, visual.ButtonCapBottom[end], r.pal.button, r.pal.bg, terminal.AttrNone)
	}
}
