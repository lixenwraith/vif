//go:build !vif_headless

package app

import (
	"fmt"
	"os"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/journal"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/system"
	"github.com/lixenwraith/vif/internal/vlog"
)

// PlayJournal replays a recorded run on the platform's Host, as a watched run plays,
// or the terminal where it names no presentation; several paths reassemble a rotated
// set. The anchor decides everything simulated; viewer supplies what is the
// watcher's (watched).
func PlayJournal(viewer Config, host Host, paths ...string) error {
	set, err := loadJournal(paths)
	if err != nil {
		return err
	}
	an := set.Anchors[0]
	cfg, err := watched(viewer, an)
	if err != nil {
		return err
	}
	if err := set.CheckDense(); err != nil {
		vlog.Warn("journal", "msg", "journal incomplete", "error", err.Error())
	}
	// A replay's clock opens at the rate its journal did, and its records move it as
	// the run's moved, which is the rate it is presented at.
	rate := parseSpeed(an.Speed)
	newReplay := func(cfg runConfig) (*App, error) {
		cfg.Mode = ModeReplay
		r, err := newDriven(cfg)
		if err == nil {
			r.ctx.TimeCtl.SetScale(rate)
		}
		return r, err
	}
	a, err := newReplay(runConfig{Config: cfg, host: host}) // its copies borrow its presentation
	if err != nil {
		return err
	}
	var rw *rewinder
	defer func() {
		// The crash flushes first: closing the rewinder leaves the lender an empty recorder
		if r := recover(); r != nil {
			core.HandleCrash(r) // does not return under unix
		}
		if rw != nil {
			rw.close()
		}
		a.Close()
	}()

	if err := a.VerifyAnchor(an); err != nil {
		return err
	}
	a.audioStarted()
	stream := set.Stream() // every copy replays this one
	d, err := newReplayDriver(a, stream)
	if err != nil {
		return err
	}
	a.log.Info("journal", "msg", "replay opened",
		"records", len(set.Records), "digests", len(set.Digests), "seed", an.Seed, "speed", an.Speed)
	shown := &replayCopy{a: a, src: journalSource{d, a.log, a.world.TickInterval()}}
	p := &player{a: a, src: shown.src, interval: time.Duration(an.TickInterval), scale: engine.ScaleNormal}
	rw = newRewinder(shown, a, replayCopies(a, cfg, stream, newReplay))
	p.rw = rw
	a.ctx.ReplaySeek = p.seekLater
	return p.run()
}

// watched is the Config the run an anchors replays under, with what is its viewer's:
// the roots the scenario it names is found in, as the run's -config-dir did, the
// keymap and audio configs, the speakers, color and music recording, [play] and the
// settings a change to it is written to, and what its start changed (Notice).
func watched(viewer Config, an event.JournalAnchor) (Config, error) {
	cfg, err := ConfigFromAnchor(an)
	cfg.Play, cfg.Settings, cfg.AudioBackend, cfg.AudioBuffer = viewer.Play, viewer.Settings, viewer.AudioBackend, viewer.AudioBuffer
	cfg.MusicWAV, cfg.ColorMode, cfg.ColorModeSet = viewer.MusicWAV, viewer.ColorMode, viewer.ColorModeSet
	cfg.NoTmuxFrameCap, cfg.Notice = viewer.NoTmuxFrameCap, viewer.Notice
	res := viewer.Resources // the anchor's scenario and corpus, the viewer's all else
	res.Scenario, res.Content, res.Embedded = cfg.Resources.Scenario, cfg.Resources.Content, cfg.Resources.Embedded
	cfg.Resources = res
	return cfg, err
}

// replayCopies builds copies of lender's run for going back. A copy replays ticks
// the log already holds, so it writes once presented, and holds no flight recorder:
// the process has one, and adopt hands it to the copy presented.
func replayCopies(lender *App, cfg Config, stream *journal.Stream, build func(runConfig) (*App, error)) func() (*App, pacedSource, error) {
	return func() (*App, pacedSource, error) {
		rc := runConfig{Config: cfg}
		rc.wiring.borrow, rc.wiring.log, rc.wiring.keys, rc.RecTicks = &lender.presentationState, vlog.NewLog(""), lender.keys, -1
		rc.wiring.log.Mute(true)
		twin, err := build(rc)
		if err != nil {
			return nil, nil, err
		}
		td, err := newReplayDriver(twin, stream)
		if err != nil {
			twin.Close()
			return nil, nil, err
		}
		return twin, journalSource{td, twin.log, twin.world.TickInterval()}, nil
	}
}

// runPresented presents a driven run, a script or a bot. Pacing is the run's own: a
// paced tick occupies the game interval at its clock's rate, and an unpaced run is
// presented as fast as the frame loop can render it.
func runPresented(a *App, src pacedSource, kind, name string, paced bool, signals <-chan os.Signal) error {
	live := a.membership.SessionTransport() != nil
	interval := a.world.TickInterval()
	if !paced {
		interval = time.Millisecond // the floor perTick already clamps to
	}
	a.log.Info("app", "msg", kind+" opened", "name", name, "paced", paced, "live", live)
	p := &player{
		a: a, src: src, interval: interval, scale: engine.ScaleNormal,
		driven: true, live: live, interactive: kind == "bot", signals: signals,
	}
	return p.run()
}

// begin sizes the run to the viewer's screen and opens the bar with what the start
// changed (Config.Notice), as a played run does, then the stream's own line, which
// takes the bar once the notice has been up for its kind's Min
func (p *player) begin() {
	p.termW, p.termH = p.a.pres.Size()
	p.a.ctx.SetPresentationSize(p.termW, p.termH)
	if p.a.cfg.Notice != "" {
		p.a.ctx.SetStatusMessage(p.a.cfg.Notice, parameter.StatusAlert)
	}
	p.report()
}

// parseSpeed resolves the recorded rate, defaulting to real time
func parseSpeed(tok string) engine.TimeScale {
	if s, ok := engine.ParseScale(tok); ok {
		return s
	}
	return engine.ScaleNormal
}

// player paces a driven stream against wall time and presents each frame
type player struct {
	a   *App
	src pacedSource

	interval time.Duration    // stream game time per tick, at the rate its clock runs
	scale    engine.TimeScale // viewer rate, relative to the produced one

	driven      bool // a script or a bot rather than a replay
	interactive bool // live bot control, separate from journal inspection
	// A driven run in a session is live: playback controls cannot stop one
	// participant's clock, so the viewer keeps pan and quit.
	live    bool
	signals <-chan os.Signal

	budget       time.Duration // wall time owed to the simulation
	stand        int64         // ticks a guest ahead of its host has yet to stand out
	step         int           // ticks granted while paused
	panX, panY   int           // view offset from the recorded one, as the map edges allow
	termW, termH int           // the viewer's terminal, which the recording need not fit
	paused       bool
	done         bool
	cmd          *viewerCommand // open while the viewer holds the command line or an overlay
	err          error          // the stream's own failure, returned by run
	pending      func()         // a :replay the router took, applied once it has returned
	redraw       bool           // a batch returned; draw it now rather than at the next tick

	// rw goes back in a journal replay, where a world cannot be rewound; nil for a
	// stream that cannot be rebuilt.
	rw    *rewinder
	seek  *seekState // where the viewer asked to go and the presented run has not reached
	backs int        // step backs pressed and not yet presented
}

// seekState is where the viewer asked to go: a step the run has reached, or a
// position past it, which the presented copy plays to or a move off it reaches.
type seekState struct {
	step   int          // -1 when to names it
	to     *event.Stamp // a position past the steps the run has reached
	resume bool         // play on once there, as a restart does
	hidden bool         // a copy off the frame loop is being moved there
}

// viewerCommand is the recorded player's operator state a viewer's command line
// borrows, handed back when it closes: the mode the bar and ping bounds show, and
// the pause APM admission and the mixer follow.
type viewerCommand struct {
	mode   core.GameMode
	paused bool
}

// run drives the presentation loop until the viewer quits. PlayJournal has already
// started the replay's services through newDriven.
func (p *player) run() error {
	defer func() { p.a.persistCell() }() // the zoom left since the last frame, by the run presented at the end
	interval := p.a.frameInterval()
	frameTicker := time.NewTicker(interval)
	defer frameTicker.Stop()

	events := p.a.pres.Events()
	sigChan := p.signals
	if sigChan == nil {
		var stopSignals func()
		sigChan, stopSignals = notifySignals()
		defer stopSignals()
	}
	var results chan func()
	if p.rw != nil {
		results = p.rw.results
	}

	p.begin()
	last := time.Now()

	for {
		if p.a.membership.Dismissed() {
			return p.failure()
		}
		p.a.scribe.ServeJournal()
		// A batch holds the presented copy: keys wait for it, and so does the frame
		lent := p.rw != nil && p.rw.lent
		evs := events
		if lent {
			evs = nil
		}
		select {
		case <-sigChan:
			return p.failure()

		case ev := <-evs:
			if !p.event(ev) {
				return p.failure()
			}

		case apply := <-results:
			apply()
			if p.redraw && !p.rw.lent {
				p.redraw = false
				p.frame()
			}

		case now := <-frameTicker.C:
			if lent {
				continue // last stays, so the time the batch took is owed
			}
			p.advance(now.Sub(last))
			last = now
			if p.rw == nil || !p.rw.lent {
				p.frame()
			}
			p.a.persistCell() // the zoom is its viewer's, whatever the run presents
			p.a.sayLogFailure()
			if p.done && p.err != nil {
				return p.err
			}
			if d := p.a.frameInterval(); d != interval { // :fps changed it
				interval = d
				frameTicker.Reset(d)
			}
		}
	}
}

// failure is why a replay's stream stopped, which quitting reports; a bot's or a
// script's ends the presentation where it happens instead.
func (p *player) failure() error {
	if p.rw != nil {
		return p.rw.fail
	}
	return nil
}

// event applies one terminal event; false ends the presentation.
func (p *player) event(ev terminal.Event) bool {
	switch ev.Type {
	case terminal.EventResize:
		// Presentation only: the simulation keeps its recorded geometry
		p.termW, p.termH = ev.Width, ev.Height
		p.a.orchestrator.Resize(ev.Width, ev.Height)
		p.a.ctx.SetPresentationSize(ev.Width, ev.Height)
	case terminal.EventClosed, terminal.EventError:
		return false
	case terminal.EventKey:
		return p.key(ev)
	case terminal.EventPaste:
		// Typed into the viewer's command line; a key a paste carries controls no replay
		return pasteKeys(ev.Text, func(k terminal.Event) bool { return p.cmd == nil || p.key(k) })
	}
	return true
}

// advance plays the wall time elapsed since the last frame at the presented pace, or
// the steps granted while paused. An open command line holds the run, but a live
// bot's borrows its input without stopping the session clock.
func (p *player) advance(elapsed time.Duration) {
	if p.rw != nil && p.rw.lent {
		return // a batch holds the presented copy
	}
	p.live = p.driven && p.a.membership.SessionTransport() != nil
	if p.live {
		p.paused, p.scale, p.interval = false, engine.ScaleNormal, p.a.world.TickInterval()
	}
	commandHeld := p.cmd != nil && !(p.interactive && p.live)
	held := p.driven && p.a.ctx.TimeCtl.Held()
	if p.done || commandHeld || p.paused || held {
		p.a.world.Resources.Prof.Hold() // a profiler window spans played time only
	}
	if commandHeld {
		return
	}
	if p.rw != nil {
		p.advanceReplay(elapsed)
		return
	}
	if p.done {
		return
	}
	// A held run takes no step, as a headless one does not, and owes no time for
	// the hold; it still drains its link, since the host's resume is an epoch
	if held {
		p.a.ApplyPendingCorrections()
		p.budget, p.stand = 0, 0
		return
	}
	if p.paused {
		stepped := p.step > 0
		for p.step > 0 && p.tickOnce() {
			p.step--
		}
		if stepped {
			p.holdMixer() // a recorded unpause inside the step released it
			p.report()    // the key reported the tick before the step
		}
		return
	}
	p.budget += elapsed
	per := p.perTick()
	for p.budget >= per {
		p.budget -= per
		if p.stand > 0 {
			// Its link is drained at each tick stood out, until a correction puts its
			// clock on the host's, as a headless run does (drive)
			at := p.a.Position().Tick
			p.stand--
			if p.a.ApplyPendingCorrections(); p.a.Position().Tick != at {
				p.stand = 0
			}
			continue
		}
		if !p.tickOnce() {
			return
		}
		if p.live {
			trim, step := p.a.scheduler.TakePace()
			p.stand = max(step, 0)
			p.budget += per - engine.PacedInterval(per, trim, min(step, 0))
		}
	}
}

// perTick converts one tick into the wall interval it should occupy: at the rate the
// presented run's clock holds, which a session's host or a replay's records move,
// and at the viewer's on top.
func (p *player) perTick() time.Duration {
	return max(p.scale.Wall(p.a.ctx.TimeCtl.Scale().Wall(p.interval)), time.Millisecond)
}

// tickOnce advances a bot's or script's stream, latching its end
func (p *player) tickOnce() bool {
	// Keep the session clock running while the operator borrows the bot's router.
	if p.cmd != nil && p.interactive {
		p.a.Tick(1)
		return true
	}
	more, err := p.src.Step()
	if err != nil {
		p.a.log.Error("app", "msg", "presented run failed", "error", err.Error())
		p.done = true
		p.err = err
		p.a.ctx.SetStatusMessage("ERROR: "+err.Error(), parameter.StatusAlert)
		return false
	}
	if !more {
		p.done = true
		p.holdMixer()
		p.report()
		return false
	}
	return true
}

// advanceReplay presents a move's copy once it stands where the viewer asked, else
// plays the presented copy: to a seek's target unpaced for most of a frame, the
// steps granted while paused, or at the run's pace.
func (p *player) advanceReplay(elapsed time.Duration) {
	rw := p.rw
	if c := rw.ready; c != nil {
		rw.ready = nil
		p.adopt(c)
		return
	}
	pl := rw.plan(rw.shown)
	pl.deadline = time.Now().Add(parameter.FrameUpdateInterval * 3 / 4)
	switch s := p.seek; {
	case s != nil && s.hidden:
		if rw.build == nil {
			p.seek, p.backs = nil, 0
			p.a.ctx.SetStatusMessage("Step back failed: "+rw.lost.Error(), parameter.StatusAlert)
		}
	case s != nil:
		pl.step, pl.to = s.step, s.to
		p.play(pl, func(b batch) {
			if (b.reached || p.done) && p.seek == s {
				p.seek, p.paused = nil, !s.resume
				p.holdMixer()
				p.report()
			}
		})
	case p.done:
	case p.paused:
		if p.step > 0 {
			pl.n, pl.ringAll = p.step, true
			p.play(pl, func(b batch) {
				p.step -= len(b.stamps)
				p.holdMixer() // a recorded unpause inside the step released it
				p.report()    // the key reported the tick before the step
			})
		}
	default:
		p.budget += elapsed
		per := p.perTick()
		if n := int(p.budget / per); n > 0 {
			// Owed time a frame could not play is not banked: a run slower than its
			// rate plays as fast as it can rather than in bursts.
			pl.n, pl.ringAll = n, true
			p.play(pl, func(b batch) {
				p.budget = min(p.budget-time.Duration(len(b.stamps))*per, per)
			})
		}
	}
}

// play lends the presented copy to a batch of steps as pl says, and takes what it
// found once it is back: a copy that left the run is replaced, from the start, at
// the last step it agreed on; then sees the batch after that.
func (p *player) play(pl stepPlan, then func(batch)) {
	c := p.rw.shown
	p.rw.lend(pl, func(b batch) {
		p.took(c, b)
		then(b)
		p.redraw = true
	})
}

// took is the run's own handling of what a batch of the presented copy's steps found.
func (p *player) took(c *replayCopy, b batch) {
	switch {
	case b.mismatch != nil:
		p.cancelSeek()
		p.paused = true
		p.moveOff(c.steps, false)
	case c.err != nil:
		// The stream ends where it failed: the viewer stays there and can go back
		p.a.log.Error("app", "msg", "presented run failed", "step", c.steps, "error", c.err.Error())
		p.rw.fail, p.rw.failedAt = c.err, c.steps
		p.cancelSeek()
		p.done, p.paused = true, true
		p.holdMixer()
		p.report()
	case c.end:
		p.done = true
		p.holdMixer()
		p.report()
	}
}

// adopt presents a copy a move positioned, carrying the viewer's HUD, state
// labels, frame rate, camera edge, console, speakers and flight recorder over so
// they continue from it; the log follows the presented copy.
func (p *player) adopt(c *replayCopy) {
	rw, old, twin := p.rw, p.a, c.a
	from := old.Position()
	twin.ctx.ClearOverlayPins()
	for _, key := range old.ctx.OverlayPins() {
		twin.ctx.ToggleOverlayPin(key)
	}
	twin.ctx.OverlayHUD.Store(old.ctx.OverlayHUD.Load())
	twin.ctx.OverlayMachine.Store(old.ctx.OverlayMachine.Load())
	twin.ctx.MaxFPS.Store(old.ctx.MaxFPS.Load())
	twin.world.SetCameraEdge(old.world.CameraEdge())
	lines, _ := old.ctx.ConsoleLines(nil)
	twin.ctx.ClearConsole() // a copy presented before lists what it showed then
	twin.ctx.AdoptConsole(lines)
	twin.ctx.SetPresentationSize(p.termW, p.termH)
	if o := twin.orchestrator; o != nil {
		if w, h := o.Size(); w != p.termW || h != p.termH {
			o.Resize(p.termW, p.termH) // a full repaint; only for a size it was not built for
		}
	}
	system.HandOverAudio(twin.world, old.world)
	twin.world.Resources.Status.TakeRecorder(old.world.Resources.Status)
	twin.ctx.ReplaySeek = p.seekLater
	old.log.Mute(true)
	twin.log.Mute(false)
	p.a, p.src, rw.shown = twin, c.src, c
	if old != rw.lender {
		rw.retired = append(rw.retired, old)
	}
	resume := p.seek != nil && p.seek.resume
	p.seek, p.paused = nil, !resume
	p.done, p.step, p.budget = c.end || c.err != nil, 0, 0
	if c.err != nil && rw.fail == nil {
		rw.fail, rw.failedAt = c.err, c.steps
	}
	p.logSeek(from, twin.Position())
	if p.backs > 0 {
		if p.backs--; p.backs > 0 {
			p.back()
		}
	}
	p.holdMixer()
	p.report()
	rw.pump()
}

// logSeek records a jump of the presented tick, so ticks a log restates after
// going back read as the replay they are.
func (p *player) logSeek(from, to event.Stamp) {
	p.a.log.Info("journal", "msg", "replay moved", "run", to.Run, "tick", to.Tick,
		"from_run", from.Run, "from_tick", from.Tick, "delta", int64(to.Tick)-int64(from.Tick))
}

// seekLater takes :replay from the router, which holds the world lock a move would
// swap out, so the move runs once the command line has closed.
func (p *player) seekLater(tick uint64, restart bool) {
	p.pending = func() {
		if restart {
			p.restart()
		} else {
			p.goTo(tick)
		}
	}
}

// restart plays the recording again from its start.
func (p *player) restart() {
	p.backs = 0
	p.toStep(0, true)
}

// goTo moves the presented run to the first step at or past a tick of the run it shows.
func (p *player) goTo(tick uint64) {
	p.backs = 0
	p.seekTo(event.Stamp{Run: p.a.Position().Run, Tick: tick}, false)
	p.holdMixer()
}

// seekTo moves to the first step standing at or past to: through toStep when the
// run has reached it; when it has not, by playing on from the latest checkpoint off
// the frame loop when that stands more than a ring past the presented copy, else by
// playing the presented copy on.
func (p *player) seekTo(to event.Stamp, resume bool) {
	rw := p.rw
	if m, known := rw.stepAt(to); known {
		p.toStep(m, resume)
		return
	}
	p.cancelSeek()
	p.paused = true
	c := rw.shown
	if ck := rw.nearest(len(rw.trail) - 1); ck != nil && ck.Steps > c.steps+parameter.ReplayRing && rw.build != nil {
		p.seek = &seekState{step: -1, to: &to, resume: resume, hidden: true}
		rw.want = &move{step: -1, to: &to}
		rw.pump()
		return
	}
	if !c.end && c.err == nil {
		p.seek = &seekState{step: -1, to: &to, resume: resume}
		p.logSeek(p.a.Position(), to)
	}
}

// toStep moves the presented run to step count m. The presented copy plays there
// when it stands before m and no checkpoint is more than a ring nearer; otherwise a
// copy off the frame loop restores the nearest checkpoint and replays there.
func (p *player) toStep(m int, resume bool) {
	rw, c := p.rw, p.rw.shown
	p.cancelSeek()
	p.paused = true
	switch ck := rw.nearest(m); {
	case m == c.steps && c.err == nil:
		p.paused = !resume
	case m > c.steps && !c.end && c.err == nil && (ck == nil || ck.Steps <= c.steps+parameter.ReplayRing):
		p.seek = &seekState{step: m, resume: resume}
		p.logSeek(p.a.Position(), rw.trail[m])
	default:
		p.moveOff(m, resume)
	}
}

// moveOff positions a copy off the frame loop at step count m, presented once there.
func (p *player) moveOff(m int, resume bool) {
	rw := p.rw
	if rw.build == nil {
		p.backs = 0
		p.a.ctx.SetStatusMessage("Step back failed: "+rw.lost.Error(), parameter.StatusAlert)
		return
	}
	p.seek = &seekState{step: m, resume: resume, hidden: true}
	rw.want = &move{step: m}
	rw.pump()
}

// back presents the step before the one shown; from a step that failed, the last one
// that did not.
func (p *player) back() {
	m := p.rw.shown.steps - 1
	if p.rw.shown.err != nil {
		m++
	}
	if m >= 0 {
		p.toStep(m, false)
		return
	}
	p.backs = 0
}

// cancelSeek drops a move the viewer asked for and has not reached.
func (p *player) cancelSeek() {
	p.seek = nil
	if p.rw != nil {
		p.rw.cancel()
	}
}

// frame renders one presented frame, laid out for the viewer's terminal rather than
// the recorded one: the simulation keeps its geometry and only the view moves.
func (p *player) frame() {
	a := p.a
	a.ctx.IncrementFrameNumber()
	rc := a.renderContext()
	p.panX, p.panY = viewOn(&rc, p.termW, p.termH, p.panX, p.panY)
	a.orchestrator.RenderFrame(rc, a.world)
}

// viewOn lays rc out for the viewer's screen of w by h cells, which the run's own
// need not fit, as the game would at that size; pan moves a larger map's view, and
// what the map's edges kept of it is returned.
func viewOn(rc *render.RenderContext, w, h, panX, panY int) (int, int) {
	vw, vh := max(w-rc.GameXOffset, 1), max(h-rc.GameYOffset-parameter.BottomMargin, 1)
	rc.CameraX, rc.MapOffsetX, panX = viewAxis(rc.CameraX, rc.ViewportWidth, vw, rc.MapWidth, panX)
	rc.CameraY, rc.MapOffsetY, panY = viewAxis(rc.CameraY, rc.ViewportHeight, vh, rc.MapHeight, panY)
	rc.ViewportWidth, rc.ViewportHeight, rc.ScreenWidth, rc.ScreenHeight = vw, vh, w, h
	return panX, panY
}

// viewAxis places the viewer's view on one axis as the game would at its size: a
// map the view holds is centered and does not scroll; a larger one is shown from the
// recorded view's center, moved by pan and stopped at the map's edges. The pan kept
// is what the edges allowed, so a key back the other way moves the view at once.
func viewAxis(camera, recorded, size, mapSize, pan int) (cam, offset, kept int) {
	if mapSize <= size {
		return 0, (size - mapSize) / 2, 0
	}
	from := camera + (recorded-size)/2
	cam = max(0, min(from+pan, mapSize-size))
	return cam, 0, cam - from
}

// key applies one viewer key; false quits. Playback bindings are fixed rather than
// routed through the keymap: these drive the viewer, not the game. Any other key is
// offered to the keymap for the game bindings a viewer owns.
func (p *player) key(ev terminal.Event) bool {
	p.live = p.driven && p.a.membership.SessionTransport() != nil
	if p.cmd != nil {
		// The viewer's command line or overlay, parsed as the game parses it
		if intent := p.a.inputMachine.Process(ev); intent != nil {
			return p.command(intent)
		}
		return true
	}
	if ev.Key != terminal.KeyRune {
		return p.offer(ev)
	}
	switch ev.Rune {
	case 'q':
		return false
	case 'h':
		p.panX -= parameter.ReplayPanStep
	case 'l':
		p.panX += parameter.ReplayPanStep
	case 'k':
		p.panY -= parameter.ReplayPanStep
	case 'j':
		p.panY += parameter.ReplayPanStep
	case '0':
		p.panX, p.panY = 0, 0
	case 'p', '.', ',', '+', '=', '-', '_':
		// Step and rate are instance-local, and a session stops only as a whole: a
		// live bot's pause key asks as :pause does, and its host's holds everyone.
		if p.live {
			if ev.Rune == 'p' && p.interactive {
				return p.route(&input.Intent{Type: input.IntentPause})
			}
			return true
		}
		p.control(ev.Rune)
	default:
		return p.offer(ev)
	}
	p.report()
	return true
}

// control applies one pause, step or rate key
func (p *player) control(r rune) {
	switch r {
	case 'p':
		if p.done && p.rw != nil && p.rw.build != nil {
			p.restart()
			break
		}
		p.cancelSeek()
		p.paused = !p.paused
		p.budget, p.backs = 0, 0
		p.holdMixer()
	case '.':
		p.cancelSeek()
		p.paused, p.step, p.backs = true, p.step+1, 0
		p.holdMixer()
	case ',':
		// Each press is one tick a frame presents, as '.' is, once a copy stands there
		p.paused, p.step = true, 0
		switch {
		case p.rw == nil:
		case p.backs > 0:
			if p.backs < p.rw.shown.steps {
				p.backs++
			}
		default:
			p.backs = 1
			p.back()
		}
		p.holdMixer()
	case '+', '=':
		p.scale = engine.ScaleStep(p.scale, 1)
	case '-', '_':
		p.scale = engine.ScaleStep(p.scale, -1)
	}
}

// offer parses a key as the game would, in NORMAL, and keeps only what a viewer
// owns: its speakers, its exit and, off a live session, the command line, the menu,
// help and the console. Everything else the keymap makes of a key is the recorded player's to do.
func (p *player) offer(ev terminal.Event) bool {
	p.a.inputMachine.SetMode(input.ModeNormal)
	intent := p.a.inputMachine.Process(ev)
	if intent == nil {
		return true
	}
	if intent.Type == input.IntentEscape {
		intent.Type = input.IntentConfigMenu // a menu key in NORMAL, whatever mode was recorded
	}
	switch intent.Type {
	case input.IntentQuit:
		return false
	case input.IntentToggleAudioCycle:
		return p.route(intent)
	case input.IntentModeSwitch, input.IntentConfigMenu, input.IntentHelp, input.IntentConsole:
		if (intent.Type != input.IntentModeSwitch || intent.ModeTarget == input.ModeTargetCommand) && (p.interactive || !p.live) {
			a := p.a
			p.cmd = &viewerCommand{mode: a.ctx.GetMode(), paused: a.ctx.TimeCtl.IsPaused()}
			a.ctx.Viewer.Store(!p.interactive)
			return p.command(intent)
		}
	}
	return true
}

// command routes one intent of the viewer's command session and hands the borrowed
// state back once the router has returned to NORMAL, so playback resumes in the
// mode and pause it recorded.
func (p *player) command(intent *input.Intent) bool {
	a := p.a
	if !p.route(intent) {
		return false
	}
	if a.ctx.IsCommandMode() || a.ctx.IsOverlayMode() {
		return true
	}
	c := p.cmd
	p.cmd = nil
	// Handed back as the viewer, so it announces nothing the recording did not
	a.world.RunSafe(func() {
		if a.ctx.GetMode() != c.mode {
			a.ctx.RequestMode(c.mode)
		}
		if a.ctx.TimeCtl.IsPaused() != c.paused {
			a.ctx.SetPaused(c.paused)
		}
	})
	a.ctx.Viewer.Store(false)
	a.Settle()
	p.holdMixer()
	if move := p.pending; move != nil {
		p.pending = nil
		move()
	}
	return true
}

// holdMixer fades the mixer out while the viewer pauses, steps or seeks and once the
// stream has ended, whatever the recording's own pause says.
func (p *player) holdMixer() { p.a.holdMixer(p.paused || p.done || p.seek != nil) }

// route applies one viewer intent through the game's router and settles it at
// once, since nothing else dispatches between a replay's ticks. The viewer is
// out-of-band control rather than the recorded player, so none of it is effort.
func (p *player) route(intent *input.Intent) bool {
	a := p.a
	a.ctx.Chosen.Store(0) // what was chosen before this intent is not its viewer's
	was, cont := a.livePlay(), true
	if p.interactive {
		cont = a.Inject(intent)
	} else {
		a.world.RunSafe(func() {
			a.world.WithOrigin(event.OriginDebug, func() { cont = a.router.Handle(intent) })
		})
		a.Settle()
	}
	// What its viewer's own input changed of [play] is theirs to keep, as a player's
	// is; what the stream presented changes is the run's and is never written
	if now := a.livePlay(); now != was || a.ctx.Chosen.Load() != 0 {
		a.sayUnsaved(a.cfg.Settings.SetPlay(a.chosen(was, now)))
	}
	return cont
}

// report publishes playback state through the status bar the renderer already draws
func (p *player) report() {
	state := "PLAY"
	switch {
	case p.backs > 0:
		state = "BACK" // a copy is being moved to the step before
	case p.seek != nil:
		state = "SEEK"
	case p.done:
		state = "END"
	case p.paused:
		state = "PAUSE"
	}
	progress := p.src.progress()
	if rw := p.rw; rw != nil && rw.divergedAt >= 0 && rw.shown.steps >= rw.divergedAt {
		progress += fmt.Sprintf(" | diverged by tick %d", rw.diverged.At.Tick)
	}
	// The keys are on :help rather than on a bar the recording's messages share
	keys := ":h for keys"
	if rw := p.rw; rw != nil && rw.fail != nil {
		keys = "ERROR: " + rw.fail.Error()
	}
	if p.live && !p.done {
		state, keys = "LIVE", "hjkl 0 q"
		if p.interactive {
			keys = ":h for keys"
		}
	}
	p.a.ctx.SetStatusMessage(fmt.Sprintf("%s %sx | %s | %s", state, p.scale.String(), progress, keys), parameter.StatusNotice)
}
