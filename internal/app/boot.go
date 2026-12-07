//go:build !vif_headless

package app

import (
	"fmt"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/render/renderer"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// boot is the launch's start screen while its run is built, on a host with none of
// its own: the mark and under it the launch's steps, laid out as the run's start
// screen, whose button no press reaches yet. It draws as it opens and at each file a
// scenario link fetches, on the goroutine building the run, whose frames follow it.
type boot struct {
	pres    Presentation
	cfg     *engine.ConfigResource // the frames' colors
	start   *renderer.StartScreenRenderer
	aspect  vmath.Aspect
	fetched string            // the scenario link's row, "" before its first file
	inner   resource.Progress // what heard the files before, told too
}

// bootShown says the launch waits behind its start screen, for the first game's
// press or a join's, on a host with none of its own
func bootShown(cfg runConfig) bool {
	return cfg.wiring.startScreen && (cfg.Play.Wait || cfg.Membership.JoinAddress != "" && !cfg.Membership.Watch)
}

// openBoot opens the presentation and draws the boot page on it; nil where it does
// not open, which the run's own start then reports
func openBoot(pres Presentation, c Config) *boot {
	if err := pres.Init(); err != nil {
		return nil
	}
	if f, ok := pres.(interface{ Fini() }); ok {
		core.SetCrashTerminal(f) // the tty is taken from here
	}
	mode := pres.Surface().ColorMode()
	cfg := &engine.ConfigResource{ColorMode: mode}
	if mode == terminal.ColorMode16 || mode == terminal.ColorMode256 {
		cfg.ColorMode, cfg.ConsolePalette, cfg.TextConsole = terminal.ColorMode256, render.DetectConsolePalette(), mode == terminal.ColorMode16
	}
	b := &boot{pres: pres, cfg: cfg, start: renderer.NewStartScreen(cfg), aspect: c.CellAspect, inner: c.Resources.Progress}
	if b.aspect == 0 {
		b.aspect = pres.CellAspect()
	}
	b.draw()
	return b
}

// Fetched shows a scenario link's files as they arrive (resource.Progress)
func (b *boot) Fetched(scenario string, files, bytes int) {
	b.fetched = fetchedLine(scenario, files, bytes)
	b.draw()
	if b.inner != nil {
		b.inner.Fetched(scenario, files, bytes)
	}
}

func (b *boot) draw() {
	w, h := b.pres.Size()
	if !engine.ViewportFits(w, h) {
		return
	}
	vw, vh := engine.Viewport(w, h)
	var steps []render.StartStep
	if b.fetched != "" {
		steps = append(steps, render.StartStep{Text: b.fetched, Share: -1})
	}
	// Laid out with a button, which it does not draw, so the mark stands where the
	// run's start screen draws it
	rc := render.RenderContext{CellAspect: b.aspect, ScreenWidth: w, ScreenHeight: h,
		GameXOffset: parameter.LeftMargin, GameYOffset: parameter.TopMargin, ViewportWidth: vw, ViewportHeight: vh,
		StartScreen: true, StartBoot: true, Prompt: parameter.StartWaiting, StartSteps: append(steps, launchSteps()...)}
	buf := render.NewRenderBuffer(b.cfg.ColorMode, w, h)
	if b.cfg.ColorMode == terminal.ColorMode256 {
		buf.SetConsole(render.ConsoleFor(b.cfg.ConsolePalette), !b.cfg.TextConsole)
	}
	buf.Clear()
	b.start.Render(rc, buf)
	buf.FlushToTerminal(b.pres.Surface())
}

// launchSteps is the launch's steps still running that the run's start screen shows:
// the sounds' render
func launchSteps() []render.StartStep {
	if share, rendering := launchSounds(); rendering {
		return []render.StartStep{{Text: parameter.StartSoundsStep, Share: share}}
	}
	return nil
}

// fetchedLine is a scenario link's files so far as the launch shows them, worded as
// the page's loading line words them
func fetchedLine(scenario string, files, bytes int) string {
	unit, size := "files", fmt.Sprintf("%.1f kB", float64(bytes)/1024)
	if files == 1 {
		unit = "file"
	}
	if bytes >= 1<<20 {
		size = fmt.Sprintf("%.1f MB", float64(bytes)/(1<<20))
	}
	return fmt.Sprintf("Fetching %s… %d %s, %s", scenario, files, unit, size)
}
