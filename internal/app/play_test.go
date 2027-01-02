//go:build !vif_headless

package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	network "github.com/lixenwraith/vif/pkg/network/session"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/journal"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
)

// TestReplayViewStopsAtTheMapEdges is the scroll rule: a map the viewer's view holds
// is centered and does not move, a larger one is shown from the recorded view and
// scrolls no further than its edges, and pan pushed past an edge is not banked.
func TestReplayViewStopsAtTheMapEdges(t *testing.T) {
	t.Parallel()

	if cam, off, kept := viewAxis(0, 80, 100, 60, 7); cam != 0 || off != 20 || kept != 0 {
		t.Fatalf("a map the view holds: camera %d offset %d pan %d, want 0 20 0", cam, off, kept)
	}
	if cam, off, _ := viewAxis(50, 100, 100, 200, 0); cam != 50 || off != 0 {
		t.Fatalf("an unpanned view the recorded size: camera %d offset %d, want the recorded 50 0", cam, off)
	}
	// A 60-cell view on a 100-cell recording at camera 50 starts from its center, 70.
	cam, _, kept := viewAxis(50, 100, 60, 200, 1000)
	if cam != 140 || kept != 70 {
		t.Fatalf("panned past the far edge: camera %d pan %d, want 140 70", cam, kept)
	}
	if cam, _, _ = viewAxis(50, 100, 60, 200, kept-parameter.ReplayPanStep); cam != 140-parameter.ReplayPanStep {
		t.Fatalf("one step back from the far edge: camera %d, want %d", cam, 140-parameter.ReplayPanStep)
	}
	if cam, _, kept = viewAxis(50, 100, 60, 200, -1000); cam != 0 || kept != -70 {
		t.Fatalf("panned past the near edge: camera %d pan %d, want 0 -70", cam, kept)
	}
}

// TestAReplaysViewerKeyLeavesTheRecordedMode: a replay takes no mode ask its scenario
// makes, the change being its journal's, so a key its viewer presses mid-lesson, Ctrl+S
// cycling the audio, leaves the recorded mode be, and the tutorial's replay ends
// where its recording did.
func TestAReplaysViewerKeyLeavesTheRecordedMode(t *testing.T) {
	t.Parallel()
	opts := resource.Options{Dir: soakRoot, Scenario: "tutorial"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("tutorial scenario not present")
	}
	rec := journal.NewCapture()
	a, err := NewHeadless(Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: 100, Height: 30, Resources: opts,
		Journal: true, JournalSink: rec})
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	a.Tick(10)
	tutorialTo(t, a, "Append")
	tutorialKeys(t, a, "Ad\x1bIf\x1bao")
	a.Tick(300)
	state, insert := tutorialState(a), a.Context().IsInsertMode()
	a.Close()

	set := setOf(rec)
	soak := func(c *Config) { c.Resources.Dir = soakRoot }
	whole := replayPlayer(t, set, soak)
	playSteps(whole, 1<<20)
	settle(t, whole)
	p := replayPlayer(t, set, soak)
	playSteps(p, whole.rw.shown.steps-200)
	settle(t, p)
	if m, ok := p.a.ctx.TakeModeAsk(); ok {
		t.Fatalf("the replay holds an ask for %v, which its journal answers", m)
	}
	if !p.key(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyCtrlS}) {
		t.Fatal("Ctrl+S ended the replay")
	}
	playSteps(p, 1<<20)
	settle(t, p)
	if got := tutorialState(p.a); got != state || p.a.ctx.IsInsertMode() != insert || p.rw.divergedAt >= 0 {
		t.Fatalf("after the viewer's Ctrl+S the replay ends in %s (insert %v, diverged at step %d); the recording ends in %s (insert %v)",
			got, p.a.ctx.IsInsertMode(), p.rw.divergedAt, state, insert)
	}
}

// TestReplayViewerCommandLineReturnsTheRecordedState is the rule the viewer's command
// line keeps: it inspects the recording and changes none of it, so the world neither
// pauses nor hears of the mode it borrowed, which is the recording's again once it closes.
func TestReplayViewerCommandLineReturnsTheRecordedState(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, fixtureSeed, 100, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	if !a.Inject(intentModeSwitch(input.ModeTargetInsert)) {
		t.Fatal("insert quit the game")
	}

	p := &player{a: a}
	press := func(ev terminal.Event) {
		t.Helper()
		ev.Type = terminal.EventKey
		if !p.key(ev) {
			t.Fatalf("key %+v quit the replay", ev)
		}
	}
	energy := func() (v int64) {
		a.World().RunSafe(func() {
			if e, ok := a.World().Components.Energy.GetPtr(a.World().Resources.Player.Entity); ok {
				v = e.Current
			}
		})
		return v
	}

	// An untouched twin of the recording, which the viewer's run must keep matching
	twin := mustHeadless(t, fixtureSeed, 100, 40)
	defer twin.Close()
	tickUntilCursor(t, twin)
	if !twin.Inject(intentModeSwitch(input.ModeTargetInsert)) {
		t.Fatal("insert quit the twin")
	}
	press(terminal.Event{Key: terminal.KeyRune, Rune: ':'})
	if p.cmd == nil || !a.Context().IsCommandMode() || a.Context().TimeCtl.IsPaused() {
		t.Fatal("':' did not open a command line that leaves the recorded clock alone")
	}
	before := energy()
	for _, r := range "energy 12345" {
		press(terminal.Event{Key: terminal.KeyRune, Rune: r})
	}
	press(terminal.Event{Key: terminal.KeyEnter})
	if energy() != before || !strings.Contains(a.Context().GetStatusMessage(), "replay") {
		t.Fatalf("a viewer's :energy ran: energy %d, was %d; bar %q", energy(), before, a.Context().GetStatusMessage())
	}
	if p.cmd != nil || a.Context().Viewer.Load() {
		t.Fatal("the command line stayed the viewer's after it closed")
	}
	if a.Context().GetMode() != core.ModeInsert || a.Context().TimeCtl.IsPaused() {
		t.Fatalf("closed into mode %d paused %t, want the recorded INSERT, running",
			a.Context().GetMode(), a.Context().TimeCtl.IsPaused())
	}
	press(terminal.Event{Key: terminal.KeyCtrlG})
	if p.cmd == nil || !a.ctx.Viewer.Load() || a.ctx.GetOverlayContent().Menu == nil {
		t.Fatal("Ctrl-G did not open the viewer's menu")
	}
	press(terminal.Event{Key: terminal.KeyF10})
	if p.cmd != nil || a.ctx.Viewer.Load() || a.ctx.GetMode() != core.ModeInsert || a.ctx.TimeCtl.IsPaused() {
		t.Fatal("closing the menu failed to return the recorded mode and pause")
	}
	a.Tick(60)
	twin.Tick(60)
	if i, _, _, ok := snapshot.FirstDiff(twin.SnapshotSimulation(), a.SnapshotSimulation()); ok {
		t.Fatalf("the viewer's command line and menu changed the recorded run, at line %d:\n%s", i,
			strings.Join(snapshot.Diff(twin.SnapshotSimulation(), a.SnapshotSimulation(), 8), "\n"))
	}
	// Help is the viewer's too; its ask is a local dispatch the twin never counts
	press(terminal.Event{Key: terminal.KeyF1})
	if p.cmd == nil || !a.ctx.Viewer.Load() || a.ctx.GetOverlayTitle() != core.OverlayHelpTitle {
		t.Fatal("F1 did not open the viewer's help")
	}
	press(terminal.Event{Key: terminal.KeyF1})
	if p.cmd != nil || a.ctx.Viewer.Load() || a.ctx.GetMode() != core.ModeInsert || a.ctx.TimeCtl.IsPaused() {
		t.Fatal("closing help failed to return the recorded mode and pause")
	}
}

// TestAWatchedRunKeepsWhatItsViewerChangesOfItsSettings: a setting is its
// operator's whatever the run presents, so one changed while watching a bot is
// written back as a player's is. What the bot's own stream changes is the run's
// and is never written.
func TestAWatchedRunKeepsWhatItsViewerChangesOfItsSettings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	dir := t.TempDir()
	a, err := NewHeadless(Config{Seed: fixtureSeed, Width: 120, Height: 40, Resources: resource.Options{Embedded: true},
		Play: paths.DefaultPlay(), Settings: settingsAt(t, filepath.Join(dir, paths.SettingsFile))})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	tickUntilCursor(t, a)
	graph, err := membership.LoadBotGraph(a.cfg.Resources, a.scenario, DefaultBotGraph)
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	p := &player{a: a, src: botSource{d}, driven: true, interactive: true, interval: parameter.GameUpdateInterval,
		scale: engine.ScaleNormal}
	// As a graph's own intent turns it: no doing of the viewer's
	a.Inject(&input.Intent{Type: input.IntentToggleSpecialAutoFire})
	for _, key := range ":fps 24\r" {
		ev := terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: key}
		if key == '\r' {
			ev = terminal.Event{Type: terminal.EventKey, Key: terminal.KeyEnter}
		}
		if !p.key(ev) {
			t.Fatal("the viewer quit")
		}
	}
	a.cfg.Settings.Flush()
	kept, _, err := paths.LoadSettings(dir, nil)
	if err != nil || kept.Play.MaxFPS != 24 || kept.Play.AutoSpecial != paths.DefaultPlay().AutoSpecial {
		t.Fatalf("kept max_fps %d and auto_special %v, %v: want the 24 its viewer set written back, and the auto-fire the stream turned left as it was",
			kept.Play.MaxFPS, kept.Play.AutoSpecial, err)
	}
}

// TestAReplaysViewerKeepsWhatItBrings: what a replay's viewer brings is the replay's,
// as a player's is the run's: its keymap reads its keys, its sounds and music are the
// replay's, and a [play] change they make is written to its settings.
func TestAReplaysViewerKeepsWhatItBrings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	dir := t.TempDir()
	keymap := filepath.Join(dir, paths.KeymapConfigFile)
	if err := os.WriteFile(keymap, []byte("[normal]\nh = \"motion_right\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	viewer := Config{Play: paths.DefaultPlay(), Settings: settingsAt(t, filepath.Join(dir, paths.SettingsFile)),
		Resources: resource.Options{Keymap: keymap, Sounds: "sounds.toml", Music: "music.toml"}}
	set := botJournalSet(t)
	cfg, err := watched(viewer, set.Anchors[0])
	if err != nil || cfg.Resources.Sounds != viewer.Resources.Sounds || cfg.Resources.Music != viewer.Resources.Music {
		t.Fatalf("the replay plays sounds %q and music %q, not the viewer's: %v", cfg.Resources.Sounds, cfg.Resources.Music, err)
	}
	cfg.Resources.Sounds, cfg.Resources.Music = "", "" // a headless copy has no audio to take them
	p := replayPlayer(t, set, func(c *Config) { *c = cfg })
	if right, _ := input.ActionEntry("motion_right"); p.a.ctx.KeyTable.NormalRunes['h'] != right {
		t.Errorf("the replay reads h as %+v, not the viewer's -k motion_right", p.a.ctx.KeyTable.NormalRunes['h'])
	}
	for _, key := range ":fps 30\r" {
		ev := terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: key}
		if key == '\r' {
			ev.Key = terminal.KeyEnter
		}
		if !p.key(ev) {
			t.Fatal("the viewer quit")
		}
	}
	p.a.cfg.Settings.Flush()
	if kept, _, err := paths.LoadSettings(dir, nil); err != nil || kept.Play.MaxFPS != 30 {
		t.Errorf("kept max_fps %d, %v: want the 30 the replay's viewer set", kept.Play.MaxFPS, err)
	}
}

// TestAReplayPresentsOnItsHost: a replay draws on the screen its platform hands it,
// as a watched run does, not on a terminal of its own.
func TestAReplayPresentsOnItsHost(t *testing.T) {
	if !vlog.Linked {
		t.Skip("this build carries no logger")
	}
	// Not parallel: the journal directory is the process's.
	dir, level := t.TempDir(), vlog.LevelName()
	vlog.Configure(vlog.Config{JournalDir: dir, Level: level})
	t.Cleanup(func() { vlog.Configure(vlog.Config{Level: level}) })
	cfg := scriptConfig(fixtureSeed)
	cfg.Journal = true
	source, err := NewHeadless(cfg)
	if err != nil {
		t.Fatal(err)
	}
	source.Tick(parameter.DigestIntervalTicks)
	path := source.scribe.Recorder().Path()
	source.Close()

	screen := &pressPresentation{framePresentation: framePresentation{w: 100, h: 30}, events: make(chan terminal.Event, 1)}
	done := make(chan error, 1)
	go func() { done <- PlayJournal(Config{AudioBackend: "null"}, Host{Presentation: screen}, path) }()
	for deadline := time.Now().Add(5 * time.Second); screen.drawn.Load() == 0; time.Sleep(10 * time.Millisecond) { // [wall] a bound
		if time.Now().After(deadline) {
			t.Fatal("the replay drew nothing on the screen its host handed it")
		}
	}
	screen.events <- terminal.Event{Type: terminal.EventClosed}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the replay did not end on the closed event")
	}
}

// TestAWatchedBotsViewerSetsNothingTheBotPlaysUnder: a bot plays its run, so the
// command line its viewer opens refuses what the bot plays under, as its auto-fire,
// and keeps what runs the clock.
func TestAWatchedBotsViewerSetsNothingTheBotPlaysUnder(t *testing.T) {
	t.Parallel()
	stop := errors.New("stop")
	run := runConfig{Config: Config{Seed: fixtureSeed, Resources: resource.Options{Embedded: true}, Play: paths.DefaultPlay()}}
	_, err := drive(run, "bot", "viewer", nil, nil, func(a *App) (pacedSource, error) {
		p := &player{a: a, driven: true, interactive: true}
		press := func(ev terminal.Event) {
			ev.Type = terminal.EventKey
			if !p.key(ev) {
				t.Fatal("the viewer quit")
			}
		}
		command := func(line string) {
			press(terminal.Event{Key: terminal.KeyRune, Rune: ':'})
			for _, r := range line {
				press(terminal.Event{Key: terminal.KeyRune, Rune: r})
			}
			press(terminal.Event{Key: terminal.KeyEnter})
		}
		auto := a.ctx.AutoFire.Load()
		command("auto")
		if got := a.ctx.GetStatusMessage(); a.ctx.AutoFire.Load() != auto || got != "Unavailable while a bot plays: :auto" {
			t.Errorf("the viewer's :auto turned auto-fire %d to %d, told %q", auto, a.ctx.AutoFire.Load(), got)
		}
		double, _ := engine.ParseScale("2")
		command("speed 2")
		if got := a.ctx.TimeCtl.Scale(); got != double {
			t.Errorf("the viewer's :speed 2 left the rate at %sx, told %q", got, a.ctx.GetStatusMessage())
		}
		return nil, stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
}

func TestAWatchingBotOperatorCanResetAndSeatBotsWhileTheSessionKeepsTicking(t *testing.T) {
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	graph, err := membership.LoadBotGraph(a.cfg.Resources, a.scenario, DefaultBotGraph)
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	p := &player{a: a, src: botSource{d}, driven: true, interactive: true, interval: parameter.GameUpdateInterval,
		scale: engine.ScaleNormal}
	press := func(key terminal.Key, char rune) {
		t.Helper()
		if !p.key(terminal.Event{Type: terminal.EventKey, Key: key, Rune: char}) {
			t.Fatal("operator quit")
		}
	}
	command := func(s string) {
		press(terminal.KeyRune, ':')
		for _, char := range s {
			press(terminal.KeyRune, char)
		}
		press(terminal.KeyEnter, 0)
	}
	before := a.Position().Run
	command("n")
	p.advance(parameter.GameUpdateInterval)
	if a.Position().Run <= before || strings.Contains(a.ctx.GetStatusMessage(), "replay") {
		t.Fatalf("new game failed: %s, position %+v", a.ctx.GetStatusMessage(), a.Position())
	}
	command("bot add 1:default")
	if a.membership.SessionTransport() == nil {
		t.Fatalf("bot add opened no session: %s", a.ctx.GetStatusMessage())
	}
	press(terminal.KeyRune, ':')
	if p.cmd == nil || a.ctx.Viewer.Load() {
		t.Fatal("live bot controls are still a replay viewer")
	}
	beforeTick := a.Position().Tick
	for deadline := time.Now().Add(socketWait); a.world.Resources.Player.Count() != 2 && time.Now().Before(deadline); {
		p.advance(parameter.GameUpdateInterval)
		time.Sleep(parameter.GameUpdateInterval)
	}
	if a.Position().Tick <= beforeTick {
		t.Fatal("the command line stopped the session clock")
	}
	if a.world.Resources.Player.Count() != 2 {
		t.Fatalf("the requested bot did not join: %s", a.ctx.GetStatusMessage())
	}
	press(terminal.KeyEscape, 0)
}

// A watched script in a session is live as a watched bot is: Runtime §1.1 and
// Input and modes §9 leave it pan and quit, and the session clock runs on.
func TestAPresentedScriptInASessionKeepsOnlyPanAndQuit(t *testing.T) {
	script, err := journal.ParseScript([]byte("schema = 1\nticks = 4\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	d, err := journal.NewScriptDriver(scriptTarget{a: a}, script)
	if err != nil {
		t.Fatal(err)
	}
	a.AttachTransport(network.NewMesh().Node(1))
	p := &player{a: a, src: scriptSource{d}, driven: true, interval: parameter.GameUpdateInterval,
		scale: engine.ScaleNormal}
	for _, r := range "p.,+-" {
		p.key(terminal.Event{Key: terminal.KeyRune, Rune: r})
	}
	if p.paused || p.step != 0 || p.scale != engine.ScaleNormal || !p.live {
		t.Fatalf("playback keys reached a live script: paused=%v step=%d scale=%v live=%v",
			p.paused, p.step, p.scale, p.live)
	}
	p.key(terminal.Event{Key: terminal.KeyRune, Rune: 'l'})
	if p.panX != parameter.ReplayPanStep || !strings.HasPrefix(a.ctx.GetStatusMessage(), "LIVE") {
		t.Fatalf("pan %d, status %q; want a pan and a LIVE status", p.panX, a.ctx.GetStatusMessage())
	}
	if p.key(terminal.Event{Key: terminal.KeyRune, Rune: 'q'}) {
		t.Fatal("q did not quit the viewer")
	}
}

// A watched bot's pause key in a session asks as :pause does (Bots, Pause): its run
// hosting, the hold lands, and the next press ends it.
func TestAWatchedBotsPauseKeyHoldsTheSessionItHosts(t *testing.T) {
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	graph, err := membership.LoadBotGraph(a.cfg.Resources, a.scenario, DefaultBotGraph)
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	a.AttachTransport(network.NewMesh().Node(1))
	p := &player{a: a, src: botSource{d}, driven: true, interactive: true, interval: parameter.GameUpdateInterval,
		scale: engine.ScaleNormal}
	pause := terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'p'}
	p.key(pause)
	for range parameter.NetworkApplyHorizonTicks {
		p.advance(parameter.GameUpdateInterval)
	}
	if held := a.Position().Tick; !a.ctx.TimeCtl.Holds(engine.HoldPause) || p.paused {
		t.Fatalf("the pause key held nothing: %q", a.ctx.GetStatusMessage())
	} else if p.advance(parameter.GameUpdateInterval); a.Position().Tick != held {
		t.Fatalf("a held bot stepped from tick %d to %d", held, a.Position().Tick)
	}
	p.key(pause)
	if a.ctx.TimeCtl.Held() {
		t.Fatalf("the second press left the hold: %q", a.ctx.GetStatusMessage())
	}
}

// TestAWatchedGuestStandsOutWhatItsPaceOwes: a bot or a script under -watch paces against
// its host as a headless one does: it runs none of the ticks a step owes, taking what its
// link brings at each, and its frames' time buys fewer or more ticks as the trim says.
func TestAWatchedGuestStandsOutWhatItsPaceOwes(t *testing.T) {
	t.Parallel()
	script, err := journal.ParseScript([]byte("schema = 1\nticks = 400\n"))
	if err != nil {
		t.Fatal(err)
	}
	apps := meshSession(t, fixtureSeed, 2, [][2]int{{1, 2}})
	host, guest := apps[0], apps[1]
	tickAll(apps)
	guest.Tick(60) // ahead, as its host's stall leaves it
	d, err := journal.NewScriptDriver(scriptTarget{a: guest}, script)
	if err != nil {
		t.Fatal(err)
	}
	p := &player{a: guest, src: scriptSource{d}, driven: true, interval: parameter.GameUpdateInterval, scale: engine.ScaleNormal}
	pace := guest.World().Resources.Network
	pace.PaceStep.Add(50)
	p.advance(parameter.GameUpdateInterval) // the tick that reads the step
	at, heard := tickOf(guest), statOf(guest, "snapshot.manifests_received")
	for i := range 50 {
		host.Tick(1)
		_ = host.corrections.PublishDue()
		if p.advance(parameter.GameUpdateInterval); tickOf(guest) != at {
			t.Fatalf("a guest owing 50 ticks ran one after standing %d out", i)
		}
	}
	if statOf(guest, "snapshot.manifests_received") == heard {
		t.Error("a guest standing its step out took nothing its host sent")
	}

	for trim, want := range map[int32]int{0: 60, 200: 50, -200: 75} {
		pace.Pace.Store(trim)
		p.advance(parameter.GameUpdateInterval) // the tick that reads the trim
		p.budget, at = 0, tickOf(guest)
		p.advance(60 * parameter.GameUpdateInterval)
		if ran := int(tickOf(guest) - at); ran < want-1 || ran > want {
			t.Errorf("60 intervals bought a guest trimmed %d permille %d ticks, want %d", trim, ran, want)
		}
	}
}

// TestAPresentedRunOpensWithWhatTheStartChanged: a replay, script or bot on the
// screen opens its bar with the start's notice, such as a file brought up to date,
// as a played run does; the stream's own line waits while the notice is up.
func TestAPresentedRunOpensWithWhatTheStartChanged(t *testing.T) {
	t.Parallel()
	script, err := journal.ParseScript([]byte("schema = 1\nticks = 4\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	d, err := journal.NewScriptDriver(scriptTarget{a: a}, script)
	if err != nil {
		t.Fatal(err)
	}
	notice := "Settings brought up to date: added 3 keys"
	a.pres, a.cfg.Notice = &framePresentation{w: 120, h: 40}, notice
	p := &player{a: a, src: scriptSource{d}, driven: true, interval: parameter.GameUpdateInterval,
		scale: engine.ScaleNormal}
	p.begin()
	p.report()
	if got := a.ctx.GetStatusMessage(); got != notice {
		t.Fatalf("the bar opened with %q, want %q", got, notice)
	}
}

// TestALogThatStopsWritingIsSaidOnceAndByLog: a log whose directory goes mid-run is
// said on the status line at the next input tick, not again, and :log names why.
func TestALogThatStopsWritingIsSaidOnceAndByLog(t *testing.T) {
	if !vlog.Linked {
		t.Skip("this build carries no logger")
	}
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	dir := filepath.Join(t.TempDir(), "logs")
	vlog.Configure(vlog.Config{Dir: dir})
	if _, err := vlog.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlog.Shutdown(time.Second); vlog.Configure(vlog.Config{}) })
	if err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(2 * time.Second); vlog.LastError() == "" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		vlog.Info("app", "msg", "a record the path check meets")
	}
	a.inputTick()
	a.inputTick()
	a.takeEvent(terminal.Event{Type: terminal.EventPaste, Text: ":log\r"})
	lines, _ := a.ctx.ConsoleLines(nil)
	var said, shown []string
	for _, l := range lines {
		for range l.Count {
			if strings.HasPrefix(l.Text, "Logging failed: ") {
				said = append(said, l.Text)
			}
		}
		if strings.Contains(l.Text, " | failed: ") {
			shown = append(shown, l.Text)
		}
	}
	if len(said) != 1 || len(shown) != 1 {
		t.Fatalf("said %q; :log said %q", said, shown)
	}
}

func TestNetworkJournalPlaybackRemainsBoundedAndPausable(t *testing.T) {
	capture := journal.NewCapture()
	source, _ := playBot(t, "default", fixtureSeed, 20, capture)
	source.Close()
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	end := capture.End()
	d, err := newReplayDriver(a, journal.Set{Records: capture.Records(), End: &end}.Stream())
	if err != nil {
		t.Fatal(err)
	}
	a.AttachTransport(network.NewMesh().Node(1))
	p := &player{a: a, src: journalSource{d, a.log, parameter.GameUpdateInterval}, interval: parameter.GameUpdateInterval,
		scale: engine.ScaleNormal}
	p.key(terminal.Event{Key: terminal.KeyRune, Rune: 'p'})
	if !p.paused || p.live {
		t.Fatal("recorded network participant was treated as a live bot")
	}
	p.key(terminal.Event{Key: terminal.KeyRune, Rune: 'p'})
	p.advance(40 * parameter.GameUpdateInterval)
	if !p.done || p.err != nil || a.Position().Tick != capture.End().Tick {
		t.Fatalf("playback end: done=%v err=%v position=%v", p.done, p.err, a.Position())
	}
	p.advance(time.Second)
	if a.Position().Tick != capture.End().Tick || !strings.HasPrefix(a.ctx.GetStatusMessage(), "END") {
		t.Fatal("finished replay advanced or lost its END status")
	}
}

// botJournal is a default bot's run a checkpoint interval and more long, recorded
// once for every test that presents it.
var botJournal struct {
	once sync.Once
	set  journal.Set
}

func botJournalSet(t *testing.T) journal.Set {
	t.Helper()
	botJournal.once.Do(func() {
		rec := journal.NewCapture()
		source, _ := playBot(t, "default", fixtureSeed, parameter.ReplayCheckpointSteps+60, rec)
		source.Close()
		botJournal.set = setOf(rec)
	})
	if len(botJournal.set.Anchors) == 0 {
		t.Fatal("the shared bot journal did not record")
	}
	return botJournal.set
}

// setOf is what Load reads from the journal rec captured.
func setOf(rec *journal.Capture) journal.Set {
	end := rec.End()
	return journal.Set{Anchors: rec.Anchors(), Records: rec.Records(), Captures: rec.Captures(),
		Digests: rec.Digests(), End: &end}
}

// replayPlayer presents a journal as PlayJournal does, on headless copies; edit
// changes the configuration of the run that lends the terminal.
func replayPlayer(t *testing.T, set journal.Set, edit func(*Config)) *player {
	t.Helper()
	cfg, err := ConfigFromAnchor(set.Anchors[0])
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&cfg)
	}
	stream := set.Stream()
	a, err := NewHeadless(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d, err := newReplayDriver(a, stream)
	if err != nil {
		t.Fatal(err)
	}
	shown := &replayCopy{a: a, src: journalSource{d, a.log, parameter.GameUpdateInterval}}
	p := &player{a: a, src: shown.src, interval: parameter.GameUpdateInterval,
		scale: engine.ScaleNormal}
	p.rw = newRewinder(shown, a, replayCopies(a, cfg, stream, newDriven))
	t.Cleanup(func() {
		p.rw.close()
		a.Close()
	})
	return p
}

// playSteps plays the presented copy n steps on, as '.' grants them, taking each
// batch back as the frame loop does.
func playSteps(p *player, n int) {
	p.paused, p.step = true, n
	for p.rw.lent || p.step > 0 && !p.done {
		if p.rw.lent {
			(<-p.rw.results)()
			continue
		}
		p.advance(0)
	}
}

// settle runs frames until what the viewer asked for is presented and every job off
// the frame loop has returned.
func settle(t *testing.T, p *player) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); p.seek != nil || p.backs > 0 || p.rw.busy || p.rw.lent || p.rw.ready != nil; {
		if time.Now().After(deadline) {
			t.Fatalf("the replay never settled: seek %+v backs %d busy %t", p.seek, p.backs, p.rw.busy)
		}
		select {
		case apply := <-p.rw.results:
			apply()
		default:
			p.advance(0)
			time.Sleep(time.Millisecond)
		}
	}
}

// TestAReplayStepsBackOneTickAPressFromItsRing: each step back presents the tick
// before the one shown. The last ring of steps restores without replaying, and one
// further back replays from the ladder and refills the ring as it goes. The copy
// presented lists the console its viewer left.
func TestAReplayStepsBackOneTickAPressFromItsRing(t *testing.T) {
	t.Parallel()
	p := replayPlayer(t, botJournalSet(t), nil)
	const shown = parameter.ReplayCheckpointSteps + 40
	playSteps(p, shown)
	settle(t, p)
	p.a.ctx.SetStatusMessage("the viewer's line", parameter.StatusNotice)
	for i := 1; i <= 2*parameter.ReplayRing+2; i++ {
		p.control(',')
		settle(t, p)
		if got, want := p.rw.shown.steps, shown-i; got != want || p.a.Position() != p.rw.trail[want] {
			t.Fatalf("press %d presents step %d at %+v, want step %d at %+v", i, got, p.a.Position(), want, p.rw.trail[want])
		}
	}
	if p.rw.every == 0 || len(p.rw.trail) != shown+1 {
		t.Fatalf("stepping back dropped the checkpoints (every %d) or rewrote the run (%d steps)", p.rw.every, len(p.rw.trail)-1)
	}
	lines, _ := p.a.ctx.ConsoleLines(nil)
	if !slices.ContainsFunc(lines, func(l engine.ConsoleLine) bool { return l.Text == "the viewer's line" }) {
		t.Fatalf("the copy presented lists %d console lines, none the viewer left", len(lines))
	}
}

// TestAReplaySeekLandsOnTheFirstStepAtOrPastItsTick: a seek names a tick of the run
// shown and lands on the first step there or after, behind, ahead, and past what the
// replay has reached; a tick past its run's end lands on the next run's start.
func TestAReplaySeekLandsOnTheFirstStepAtOrPastItsTick(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(asset.DefaultBots, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	graph, err := bot.ParseGraph("default", data)
	if err != nil {
		t.Fatal(err)
	}
	rec := journal.NewCapture()
	a, err := NewHeadless(Config{Seed: 0xC1, Width: 120, Height: 40,
		Resources: resource.Options{Embedded: true}, Journal: true, JournalSink: rec})
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if i == 150 {
			a.Reset(false)
		}
		if more, err := d.Step(); !more || err != nil {
			t.Fatalf("bot: more %v, err %v", more, err)
		}
	}
	a.Close()

	p := replayPlayer(t, setOf(rec), nil)
	lands := func(tick uint64, want event.Stamp) {
		t.Helper()
		p.goTo(tick)
		settle(t, p)
		if at := p.a.Position(); tickOrder(at, want) != 0 || !p.paused {
			t.Fatalf(":r tick %d presents %+v (paused %t), want run %d tick %d", tick, at, p.paused, want.Run, want.Tick)
		}
	}
	lands(80, event.Stamp{Tick: 80}) // ahead, past what the replay reached
	lands(30, event.Stamp{Tick: 30}) // behind
	lands(60, event.Stamp{Tick: 60}) // ahead, inside what it reached
	p.goTo(1 << 20)                  // past run 0's end
	settle(t, p)
	first := p.rw.trail[slices.IndexFunc(p.rw.trail, func(s event.Stamp) bool { return s.Run == 1 })]
	if at := p.a.Position(); tickOrder(at, first) != 0 {
		t.Fatalf("a tick past run 0's end presents %+v, want run 1's first step %+v", at, first)
	}
	lands(first.Tick+40, event.Stamp{Run: 1, Tick: first.Tick + 40})
	lands(first.Tick+10, event.Stamp{Run: 1, Tick: first.Tick + 10})
}

// TestAReplaySeekPastWhereItReachedPlaysOnFromTheLatestCheckpoint: a viewer who went
// back and seeks past the furthest step the replay reached is moved there from the
// checkpoint nearest that step, not replayed all the way from the step presented.
func TestAReplaySeekPastWhereItReachedPlaysOnFromTheLatestCheckpoint(t *testing.T) {
	t.Parallel()
	p := replayPlayer(t, botJournalSet(t), nil)
	const reached = parameter.ReplayCheckpointSteps + 40
	playSteps(p, reached)
	settle(t, p)
	p.goTo(p.rw.trail[10].Tick)
	settle(t, p)
	target := p.rw.trail[reached].Tick + 10
	p.goTo(target)
	if p.seek == nil || !p.seek.hidden {
		t.Fatal("the seek plays on from the step presented, not from the latest checkpoint")
	}
	settle(t, p)
	if at, steps := p.a.Position(), p.rw.shown.steps; at.Tick < target || p.rw.trail[steps-1].Tick >= target || at != p.rw.trail[steps] {
		t.Fatalf("the seek to tick %d presents step %d at %+v", target, steps, at)
	}
}

// TestACopyThatLeftTheRunIsNeverPresented: a copy restored from a checkpoint that
// does not reproduce its world, or that stands where the run did not, is replaced by
// one replayed from the start; no checkpoint is trusted after, and the bar does not
// claim a divergence the recording does not have.
func TestACopyThatLeftTheRunIsNeverPresented(t *testing.T) {
	t.Parallel()
	const shown = parameter.ReplayCheckpointSteps + 40
	for name, spoil := range map[string]func(p *player) int{
		"digest": func(p *player) int {
			p.rw.ring[(shown-1)%parameter.ReplayRing].Digest.Positions ^= 1
			p.control(',')
			return shown - 1
		},
		"trail": func(p *player) int {
			p.rw.trail[parameter.ReplayCheckpointSteps+10].Tick += 1000
			p.goTo(p.rw.trail[parameter.ReplayCheckpointSteps+20].Tick)
			return parameter.ReplayCheckpointSteps + 20
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := replayPlayer(t, botJournalSet(t), nil)
			playSteps(p, shown)
			settle(t, p)
			trail := slices.Clone(p.rw.trail)
			want := spoil(p)
			settle(t, p)
			if got := p.a.Position(); p.rw.shown.steps != want || got != trail[want] {
				t.Fatalf("presents step %d at %+v, want step %d at %+v", p.rw.shown.steps, got, want, trail[want])
			}
			if p.rw.every != 0 || p.rw.ladder != nil || p.rw.nearest(shown) != nil {
				t.Fatal("checkpoints are still trusted after one left the run")
			}
			p.report()
			if bar := p.a.ctx.GetStatusMessage(); strings.Contains(bar, "diverged") {
				t.Fatalf("the bar claims a divergence the recording does not have: %q", bar)
			}
		})
	}
}

// TestOnlyThePresentedReplayCopyHoldsTheFlightRecorder: a crash or race flush
// reaches the one process-wide recorder, so it belongs to the copy presented. A copy
// built off the frame loop holds none, and the run that lent the terminal gets it back.
func TestOnlyThePresentedReplayCopyHoldsTheFlightRecorder(t *testing.T) {
	const depth = 50
	capture := journal.NewCapture()
	source, _ := playBot(t, "default", fixtureSeed, 60, capture)
	source.Close()
	p := replayPlayer(t, setOf(capture), func(c *Config) { c.RecTicks = depth })
	lender := p.a
	playSteps(p, 20)
	p.control(',')
	settle(t, p)
	depthOf := func(x *App) int { return x.world.Resources.Status.RecorderDepth() }
	if p.a == lender || depthOf(p.a) != depth || depthOf(lender) != 0 || !status.RecorderActive() {
		t.Fatalf("after a step back the presented copy records %d ticks, the lender %d", depthOf(p.a), depthOf(lender))
	}
	if depthOf(p.rw.idle.a) != 0 {
		t.Fatalf("the idle copy records %d ticks", depthOf(p.rw.idle.a))
	}
	p.rw.close()
	if depthOf(lender) != depth {
		t.Fatalf("the lender records %d ticks after the copies closed, want %d", depthOf(lender), depth)
	}
}

// TestAReplayThatFailsPausesThereAndStepsBack: a stream that fails, as a written
// world does once the replay has left its run, ends where it failed. The viewer stays
// there with the error on the bar, can go back, and plays no further than it.
func TestAReplayThatFailsPausesThereAndStepsBack(t *testing.T) {
	t.Parallel()
	rec, _ := guestJournalPastItsHost(t)
	set := setOf(rec)
	set.Captures[len(set.Captures)-1].Body = []byte("{")
	p := replayPlayer(t, set, nil)
	rw := p.rw
	bar := func() string {
		p.report()
		return p.a.ctx.GetStatusMessage()
	}
	playSteps(p, 1<<20)
	settle(t, p)
	failed := rw.failedAt
	if !p.done || !p.paused || rw.fail == nil || !strings.Contains(bar(), "ERROR") {
		t.Fatalf("at the failure: done %t paused %t failure %v, bar %q", p.done, p.paused, rw.fail, bar())
	}
	p.control(',')
	settle(t, p)
	if rw.shown.steps != failed || p.a.Position() != rw.trail[failed] || !strings.Contains(bar(), "ERROR") {
		t.Fatalf("a step back from the failure presents step %d at %+v, want step %d at %+v; bar %q",
			rw.shown.steps, p.a.Position(), failed, rw.trail[failed], bar())
	}
	playSteps(p, 1)
	if rw.shown.steps != failed || !p.done {
		t.Fatalf("a step on from the last good step reached step %d (done %t), want to stop at %d", rw.shown.steps, p.done, failed)
	}
	p.control(',')
	settle(t, p)
	if rw.shown.steps != failed-1 {
		t.Fatalf("a step back from where it failed presents step %d, want %d", rw.shown.steps, failed-1)
	}
}

// TestAPresentedReplayStepIsOneRecordedTick: a correction a guest wrote between two
// ticks took none of the recorded run's time. Presented as a step of its own, it
// held the view a tick each time one was installed.
func TestAPresentedReplayStepIsOneRecordedTick(t *testing.T) {
	rec, _ := guestJournalPastItsHost(t)
	cfg, err := ConfigFromAnchor(rec.Anchors()[0])
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewHeadless(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	d, err := newReplayDriver(a, journal.Set{Records: rec.Records(), Captures: rec.Captures()}.Stream())
	if err != nil {
		t.Fatal(err)
	}
	src := journalSource{d, a.log, parameter.GameUpdateInterval}
	for {
		from := a.Position()
		more, err := src.Step()
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
		if at := a.Position(); at.Run == from.Run && at.Tick == from.Tick {
			t.Fatalf("a presented step stood at run %d tick %d", at.Run, at.Tick)
		}
	}
	if st := d.Stats(); st.Installed < 2 {
		t.Fatalf("the guest journal installed %d worlds; it exercised no correction", st.Installed)
	}
}
