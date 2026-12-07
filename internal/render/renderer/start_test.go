package renderer

import (
	"strings"
	"testing"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// TestStartScreenAsksOnItsButton: the start screen covers every row above the status bar
// with the prompt on its button, adds the help button only where help opens, draws
// nothing once it is down, on a console uses only glyphs every console font has, and in
// a 256-color emulator sends the mark and the button in the site's colors past the console
// pass, on the theme background the page gets.
func TestStartScreenAsksOnItsButton(t *testing.T) {
	t.Parallel()
	const w, h, prompt = 80, 24, "Click or press a key to start"
	for _, tier := range []struct {
		mode    terminal.ColorMode
		console bool
	}{{terminal.ColorModeTrueColor, false}, {terminal.ColorMode256, true}, {terminal.ColorMode256, false}} {
		mode := tier.mode
		ctx := engine.NewGameContext(engine.NewWorld(), w, h)
		ctx.World.Resources.Config.ColorMode, ctx.World.Resources.Config.TextConsole = mode, tier.console
		r := NewStartScreenRenderer(ctx)
		rc := render.RenderContext{CellAspect: vmath.RefAspect, ScreenWidth: w, ScreenHeight: h,
			GameXOffset: 1, GameYOffset: 1, ViewportWidth: w - 1, ViewportHeight: h - 4, Prompt: prompt}
		page := rc.GameYOffset + rc.ViewportHeight + 1
		var buf *render.RenderBuffer
		draw := func(rc render.RenderContext) string {
			buf = render.NewRenderBuffer(mode, w, h)
			buf.Clear()
			r.Render(rc, buf)
			var text strings.Builder
			for y := range h {
				for x := range w {
					c := buf.CellAt(x, y)
					if y >= page && c.Rune != 0 {
						t.Errorf("%v: drew %q on the status bar at %d,%d", mode, c.Rune, x, y)
					}
					if tier.console && c.Rune > '~' && !strings.ContainsRune(consoleGlyphs, c.Rune) {
						t.Errorf("%v: %q is missing from some console font", mode, c.Rune)
					}
					text.WriteRune(max(c.Rune, ' '))
				}
				text.WriteByte('\n')
			}
			return text.String()
		}

		if text := draw(rc); strings.TrimSpace(text) != "" {
			t.Fatalf("%v: drew with the start screen down:\n%s", mode, text)
		}
		rc.StartScreen = true
		if text := draw(rc); !strings.Contains(text, prompt) || strings.Contains(text, parameter.StartHelpWord) {
			t.Fatalf("%v: a join's wait shows the prompt and no help button:\n%s", mode, text)
		}
		rc.StartHelp = "F1 " + parameter.StartHelpWord
		text := draw(rc)
		help := render.StartHelpRect(w, rc.StartHelp)
		if row := []rune(strings.Split(text, "\n")[help.Y0+1]); !strings.Contains(string(row[help.X0:help.X1]), rc.StartHelp) {
			t.Fatalf("%v: the help button is not where a click opens help:\n%s", mode, text)
		}

		if mode == terminal.ColorMode256 && !tier.console {
			buf.SetConsole(render.ConsoleFor(engine.ConsolePalette{}), true)
			var frame frameSurface
			buf.FlushToTerminal(&frame)
			var x, y int
			for y = range h {
				if row := strings.Split(text, "\n")[y]; strings.Contains(row, prompt) {
					x = len([]rune(row[:strings.Index(row, prompt)]))
					break
				}
			}
			label, cap := frame.cells[y*w+x], frame.cells[(y-1)*w+w/2]
			if label.Fg != visual.RgbStartButtonText || label.Bg != visual.RgbStartButton || label.Attrs != terminal.AttrNone ||
				cap.Fg != visual.RgbStartButton || cap.Attrs != terminal.AttrNone || cap.Bg != visual.RgbBackground {
				t.Fatalf("an emulator's button left the console pass as %+v under %+v", label, cap)
			}
			wedge := false
			for _, c := range frame.cells {
				for _, rgb := range visual.RgbLogoWedges {
					wedge = wedge || c.Attrs == terminal.AttrNone && (c.Fg == rgb || c.Bg == rgb)
				}
			}
			if corner := frame.cells[0]; !wedge || corner.Bg != visual.RgbBackground || corner.Attrs&terminal.AttrBg256 != 0 {
				t.Fatalf("an emulator's mark left in its own colors %v, on a page of %+v", wedge, corner)
			}
		}
	}
}

// TestStartScreenOffersToResetAnIdentity: a join's start screen whose game keeps a
// place for the run shows the identity button under the prompt's, its glyph where a
// click finds it, and nothing of it otherwise; asked, it draws the window over the
// middle, titled, saying what a reset does, with its two buttons where a click finds
// them, on a console in glyphs every console font has.
func TestStartScreenOffersToResetAnIdentity(t *testing.T) {
	t.Parallel()
	const w, h, prompt = 80, 24, "Click or press a key to rejoin lixen.com on slot 2"
	for _, console := range []bool{false, true} {
		ctx := engine.NewGameContext(engine.NewWorld(), w, h)
		mode := terminal.ColorModeTrueColor
		if console {
			mode = terminal.ColorMode256
		}
		ctx.World.Resources.Config.ColorMode, ctx.World.Resources.Config.TextConsole = mode, console
		r := NewStartScreenRenderer(ctx)
		rc := render.RenderContext{CellAspect: vmath.RefAspect, ScreenWidth: w, ScreenHeight: h, GameXOffset: 1, GameYOffset: 1,
			ViewportWidth: w - 1, ViewportHeight: h - 4, Prompt: prompt, StartScreen: true}
		page := rc.GameYOffset + rc.ViewportHeight + 1
		draw := func(rc render.RenderContext) (rows []string, at func(x, y int) terminal.Cell) {
			buf := render.NewRenderBuffer(mode, w, h)
			buf.Clear()
			r.Render(rc, buf)
			for y := range h {
				var row strings.Builder
				for x := range w {
					c := buf.CellAt(x, y)
					if console && c.Rune > '~' && !strings.ContainsRune(consoleGlyphs, c.Rune) {
						t.Errorf("console %t: %q is missing from some console font", console, c.Rune)
					}
					row.WriteRune(max(c.Rune, ' '))
				}
				rows = append(rows, row.String())
			}
			return rows, buf.CellAt
		}
		key := string(parameter.StartIdentityKey)

		rows, _ := draw(rc)
		if text := strings.Join(rows, "\n"); strings.Contains(text, key) || strings.Contains(text, parameter.StartAskTitle) {
			t.Fatalf("console %t: a start with nothing to reset shows the button or its window:\n%s", console, text)
		}
		rc.StartIdentity = true
		lay := render.LayStart(w, page, rc.CellAspect, len(prompt), true, false, askLines, 0)
		rows, at := draw(rc)
		id := lay.Identity
		if id.Empty() || id.Y0 != lay.Button.Y1 || id.X0 != (w-id.Width())/2 || lay.Mark.Empty() {
			t.Fatalf("console %t: the identity button is laid at %+v under the prompt's %+v", console, id, lay.Button)
		}
		if glyph := at(id.X0+id.Width()/2, id.Y0+1); glyph.Rune != parameter.StartIdentityKey || glyph.Fg != r.pal.alarm ||
			at(id.X0, id.Y0).Fg != r.pal.ring || strings.Count(strings.Join(rows, ""), key) != 1 {
			t.Fatalf("console %t: the identity button reads %q in %v, ringed %v:\n%s", console, glyph.Rune, glyph.Fg,
				at(id.X0, id.Y0).Fg, strings.Join(rows, "\n"))
		}

		rc.StartAsk = true
		lay = render.LayStart(w, page, rc.CellAspect, len(prompt), true, true, askLines, 0)
		rows, _ = draw(rc)
		ask := lay.Ask
		if ask.Empty() || ask.Y1 > page || !ask.Contains(lay.AskYes.X0, lay.AskYes.Y0) || !ask.Contains(lay.AskNo.X1-1, lay.AskNo.Y0) {
			t.Fatalf("console %t: the window is laid at %+v with its buttons at %+v and %+v", console, ask, lay.AskYes, lay.AskNo)
		}
		inside := func(rect render.Rect) string {
			var text strings.Builder
			for y := rect.Y0; y < rect.Y1; y++ {
				text.WriteString(strings.TrimSpace(string([]rune(rows[y])[rect.X0:rect.X1])) + " ")
			}
			return text.String()
		}
		body := inside(render.Rect{X0: ask.X0 + 1, Y0: ask.Y0 + 1, X1: ask.X1 - 1, Y1: ask.Y1 - 1})
		if !strings.Contains(body, parameter.StartAskTitle) || !strings.Contains(body, parameter.StartAskText) ||
			!strings.Contains(inside(lay.AskYes), parameter.StartAskYes) || !strings.Contains(inside(lay.AskNo), parameter.StartAskNo) {
			t.Fatalf("console %t: the window reads %q, its buttons %q and %q", console, body, inside(lay.AskYes), inside(lay.AskNo))
		}
	}
}

// frameSurface keeps the last frame flushed to it
type frameSurface struct{ cells []terminal.Cell }

func (s *frameSurface) ColorMode() terminal.ColorMode { return terminal.ColorMode256 }
func (s *frameSurface) Flush(cells []terminal.Cell, _, _ int) {
	s.cells = append(s.cells[:0], cells...)
}
func (s *frameSurface) Sync() {}

// TestStartScreenShowsTheLaunchsSteps: the launch's steps still running stand a row
// each under the prompt's button after a gap, a share's bar filled for it beside its
// percent and a step of no share as its text alone; a screen too narrow for the bar
// shows the text and percent alone. The boot page draws the same, the mark in the
// same cells, but no button.
func TestStartScreenShowsTheLaunchsSteps(t *testing.T) {
	t.Parallel()
	const w, h, prompt, fetched = 80, 24, "Click or press a key to start", "Fetching dune… 3 files, 2.0 kB"
	ctx := engine.NewGameContext(engine.NewWorld(), w, h)
	r := NewStartScreenRenderer(ctx)
	rc := render.RenderContext{CellAspect: vmath.RefAspect, ScreenWidth: w, ScreenHeight: h, GameXOffset: 1, GameYOffset: 1,
		ViewportWidth: w - 1, ViewportHeight: h - 4, Prompt: prompt, StartScreen: true,
		StartSteps: []render.StartStep{{Text: fetched, Share: -1}, {Text: parameter.StartSoundsStep, Share: 0.5}}}
	page := rc.GameYOffset + rc.ViewportHeight + 1
	draw := func(rc render.RenderContext) (rows []string, at func(x, y int) terminal.Cell) {
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, rc.ScreenWidth, h)
		buf.Clear()
		r.Render(rc, buf)
		for y := range h {
			var row strings.Builder
			for x := range rc.ScreenWidth {
				row.WriteRune(max(buf.CellAt(x, y).Rune, ' '))
			}
			rows = append(rows, row.String())
		}
		return rows, buf.CellAt
	}

	lay := render.LayStart(w, page, rc.CellAspect, len(prompt), false, false, askLines, 2)
	rows, at := draw(rc)
	if lay.Steps.Empty() || lay.Steps.Y0 != lay.Button.Y1+1 || lay.Steps.Y1 > page || lay.Mark.Empty() {
		t.Fatalf("the steps are laid at %+v under the button's %+v", lay.Steps, lay.Button)
	}
	sounds := rows[lay.Steps.Y0+1]
	if !strings.Contains(rows[lay.Steps.Y0], fetched) || !strings.Contains(sounds, parameter.StartSoundsStep) ||
		!strings.Contains(sounds, " 50%") {
		t.Fatalf("the steps read %q and %q", rows[lay.Steps.Y0], sounds)
	}
	x := strings.Index(sounds, parameter.StartSoundsStep) + len(parameter.StartSoundsStep) + 1
	filled := 0
	for j := range parameter.StartStepBar {
		switch bg := at(x+j, lay.Steps.Y0+1).Bg; bg {
		case r.pal.button:
			filled++
		case r.pal.ghost:
		default:
			t.Fatalf("the bar's cell %d is %v", j, bg)
		}
	}
	if filled != parameter.StartStepBar/2 {
		t.Fatalf("half rendered fills %d of the bar's %d cells", filled, parameter.StartStepBar)
	}

	rc.StartBoot = true
	boot, bootAt := draw(rc)
	if text := strings.Join(boot, "\n"); strings.Contains(text, prompt) || boot[lay.Steps.Y0] != rows[lay.Steps.Y0] ||
		boot[lay.Steps.Y0+1] != rows[lay.Steps.Y0+1] {
		t.Fatalf("the boot page drew the button, or its steps elsewhere:\n%s", text)
	}
	for y := lay.Mark.Y0; y < lay.Mark.Y1; y++ {
		for x := lay.Mark.X0; x < lay.Mark.X1; x++ {
			if bootAt(x, y) != at(x, y) {
				t.Fatalf("the boot page's mark differs at %d,%d: %+v, the start screen's %+v", x, y, bootAt(x, y), at(x, y))
			}
		}
	}

	rc.StartBoot, rc.ScreenWidth, rc.ViewportWidth = false, 24, 23
	lay = render.LayStart(rc.ScreenWidth, page, rc.CellAspect, len(prompt), false, false, askLines, 2)
	rows, at = draw(rc)
	sounds = rows[lay.Steps.Y0+1]
	if !strings.Contains(sounds, parameter.StartSoundsStep+"  50%") {
		t.Fatalf("a narrow screen's sounds step reads %q", sounds)
	}
	for x := range rc.ScreenWidth {
		if at(x, lay.Steps.Y0+1).Bg == r.pal.button {
			t.Fatalf("a narrow screen drew the bar at %d:\n%s", x, strings.Join(rows, "\n"))
		}
	}
}
