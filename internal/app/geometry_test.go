package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/resource"
	network "github.com/lixenwraith/vif/pkg/network/session"
	"github.com/lixenwraith/vmath"
)

func geometryServer(t *testing.T, w, h int) *App {
	t.Helper()
	a, err := newApp(runConfig{Config: Config{
		Mode: ModeServer, Membership: Membership{HostAddress: "127.0.0.1:0"}, Width: w, Height: h,
		Resources: resource.Options{Embedded: true}, Seed: 0x6E01,
	}})
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	t.Cleanup(a.Close)
	return a
}

// sizingLobby is a dedicated host of w by h, none for zero, serving its lobby on res
// as Serve does: guests dial the address returned.
func sizingLobby(t *testing.T, w, h int, res resource.Options) (*App, string) {
	t.Helper()
	a, addr, _ := lobbyHost(t, Config{Mode: ModeServer, Width: w, Height: h, Resources: res, Seed: 0x6E01})
	return a, addr
}

// sizedBy has a guest whose terminal is report's join the lobby at addr, and returns
// the start the lobby closes on: the session's bounds are settled from there.
func sizedBy(t *testing.T, addr string, report network.JoinerReport) network.SessionOffer {
	t.Helper()
	pending, _ := rawJoiner(t, addr, report)
	start, err := pending.WaitStart()
	if err != nil {
		t.Fatalf("the lobby never closed on a guest of %dx%d: %v", report.Width, report.Height, err)
	}
	return start
}

// reported has a guest whose terminal is report's join the lobby at addr and waits
// for the host to have admitted it, guests on its link; the lobby closes on the
// scenario's quorum, and the start comes on the pending join returned.
func reported(t *testing.T, a *App, addr string, guests int, report network.JoinerReport) *network.PendingJoin {
	t.Helper()
	pending, _ := rawJoiner(t, addr, report)
	port := portOf(t, a)
	waitUntil(t, func() bool { return port.PeerCount() >= guests }, "the guest's admission")
	return pending
}

// pairScenario writes a scenario whose lobby waits for two players and returns the
// options that load it: a server's closes on its second guest.
func pairScenario(t *testing.T) resource.Options {
	t.Helper()
	root := t.TempDir()
	dir := writeScenario(t, root, "pair", "A game of two at least.")
	path := filepath.Join(dir, "scenario.toml")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte("min_players = 2\n"), body...), 0o600); err != nil {
		t.Fatal(err)
	}
	return resource.Options{Dir: root, Scenario: "pair"}
}

func mapSize(a *App) (int, int) {
	var w, h int
	a.World().RunSafe(func() {
		cfg := a.World().Resources.Config
		w, h = cfg.MapWidth, cfg.MapHeight
	})
	return w, h
}

// Without an operator size, the first admitted person supplies the real geometry.
func TestAServerWithNoSizeTakesItsMapFromItsFirstPerson(t *testing.T) {
	// Not parallel: this binds a real socket.
	a, addr := sizingLobby(t, 0, 0, resource.Options{Embedded: true})

	beforeW, beforeH := mapSize(a)
	if beforeW > BotWidth {
		t.Fatalf("a server with no -size started on a %dx%d map, expected a bot's screen", beforeW, beforeH)
	}

	sizedBy(t, addr, network.JoinerReport{Width: 160, Height: 45})

	w, h := mapSize(a)
	if w <= beforeW || h <= beforeH {
		t.Fatalf("map stayed at %dx%d after a 160x45 guest reported", w, h)
	}
	if w >= 160 || h >= 45 {
		t.Fatalf("map %dx%d did not subtract the margins from the guest's 160x45", w, h)
	}
	if a.Context().Width != 160 || a.Context().Height != 45 {
		t.Fatalf("the run's geometry is %dx%d, want the guest's 160x45",
			a.Context().Width, a.Context().Height)
	}
}

// TestABotAlonePlaysOneMapWatchedOrNot: a bot's own run that names no size plays a
// bot's screen headless and on a screen of any size, which only shows it.
func TestABotAlonePlaysOneMapWatchedOrNot(t *testing.T) {
	// Not parallel: a presented run is built on a presentation of its own.
	sized := errors.New("sized")
	wantW, wantH := BotWidth-parameter.LeftMargin, BotHeight-parameter.TopMargin-parameter.BottomMargin
	for name, run := range map[string]runConfig{
		"headless":                    {},
		"watched on a larger screen":  {Config: Config{Mode: ModeScript, AudioBackend: "null"}, host: Host{Presentation: &framePresentation{w: 200, h: 60}}},
		"watched on a smaller screen": {Config: Config{Mode: ModeScript, AudioBackend: "null"}, host: Host{Presentation: &framePresentation{w: 80, h: 24}}},
	} {
		run.Resources, run.Seed = resource.Options{Embedded: true}, fixtureSeed
		var w, h int
		if _, err := drive(run, "bot", name, nil, nil, func(a *App) (pacedSource, error) {
			w, h = mapSize(a)
			return nil, sized
		}); !errors.Is(err, sized) {
			t.Fatalf("%s: %v", name, err)
		}
		if w != wantW || h != wantH {
			t.Errorf("%s plays a %dx%d map, want a bot's %dx%d", name, w, h, wantW, wantH)
		}
	}
}

// TestSizeFitTakesTheRunsOwnScreen: a run asked to fit takes the screen that shows
// it, or the terminal it was started in, and a bot's screen with neither or with one
// that leaves no game area, and its seats play in what it took; a size it names
// stands, and a server asked to fit still waits for its first person's.
func TestSizeFitTakesTheRunsOwnScreen(t *testing.T) {
	// Not parallel: it stands in for the process's terminal and binds a socket.
	real := startedIn
	t.Cleanup(func() { startedIn = real })
	sized := errors.New("sized")
	shown := Host{Presentation: &framePresentation{w: 200, h: 60}}
	for name, c := range map[string]struct {
		run            runConfig
		terminal, want screen
	}{
		"watched":                {runConfig{Config: Config{Mode: ModeScript, AudioBackend: "null"}, host: shown}, screen{150, 50}, screen{200, 60}},
		"watched with no area":   {runConfig{Config: Config{Mode: ModeScript, AudioBackend: "null"}, host: Host{Presentation: &framePresentation{w: 10, h: 3}}}, screen{150, 50}, screen{BotWidth, BotHeight}},
		"headless in a terminal": {runConfig{}, screen{150, 50}, screen{150, 50}},
		"headless with none":     {runConfig{}, screen{}, screen{BotWidth, BotHeight}},
		"a size named":           {runConfig{Config: Config{Width: 90, Height: 28}}, screen{150, 50}, screen{90, 28}},
	} {
		startedIn = func() (int, int, bool) { return c.terminal.w, c.terminal.h, c.terminal != screen{} }
		c.run.FitSize, c.run.Resources, c.run.Seed = true, resource.Options{Embedded: true}, fixtureSeed
		var got, seat screen
		if _, err := drive(c.run, "bot", name, nil, nil, func(a *App) (pacedSource, error) {
			got = screen{a.ctx.Width, a.ctx.Height}
			a.world.RunSafe(func() { seat.w, seat.h = membershipRun{a}.SeatScreenLocked() })
			return nil, sized
		}); !errors.Is(err, sized) {
			t.Fatalf("%s: %v", name, err)
		}
		if got != c.want || seat != c.want {
			t.Errorf("%s plays %v and seats its bots on %v, want %v", name, got, seat, c.want)
		}
	}

	startedIn = func() (int, int, bool) { return 150, 50, true }
	server, addr, _ := lobbyHost(t, Config{Mode: ModeServer, FitSize: true, Resources: resource.Options{Embedded: true}, Seed: 0x6E01})
	if w := server.Context().Width; w != BotWidth {
		t.Fatalf("a server asked to fit starts %d wide, want a bot's %d until its first person", w, BotWidth)
	}
	sizedBy(t, addr, network.JoinerReport{Width: 160, Height: 45})
	if w, h := server.Context().Width, server.Context().Height; w != 160 || h != 45 {
		t.Fatalf("a server asked to fit plays %dx%d, want its first person's 160x45", w, h)
	}
}

// TestAPlayersSizeFixesItsMap: a person's run that names its size plays a map fixed
// at it on a screen of any size, and one asked to fit, at its screen's as it is
// built. A resize moves its screen and neither crops the map nor starts a waiting
// game over, a new game keeps the bounds, and a run built from its anchor keeps
// them through both as it did.
func TestAPlayersSizeFixesItsMap(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	area := func(w, h int) screen {
		return screen{w - parameter.LeftMargin, h - parameter.TopMargin - parameter.BottomMargin}
	}
	for name, c := range map[string]struct {
		cfg                Config
		want, says, fitted screen // its map on a 160x50 screen, the size it names and the one it fitted
	}{
		"named":  {Config{Width: 100, Height: 30}, area(100, 30), screen{100, 30}, screen{}},
		"to fit": {Config{FitSize: true}, area(160, 50), screen{}, screen{160, 50}},
	} {
		c.cfg.Mode, c.cfg.Resources, c.cfg.Seed = ModePlay, resource.Options{Embedded: true}, fixtureSeed
		a, err := newApp(runConfig{Config: c.cfg, host: Host{Presentation: &framePresentation{w: 160, h: 50}}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Cleanup(a.Close)
		a.holdFirstGame(nil)
		plays := func(run *App, when string) {
			t.Helper()
			if w, h := mapSize(run); (screen{w, h}) != c.want {
				t.Fatalf("%s: the map is %dx%d %s, want %v", name, w, h, when, c.want)
			}
		}
		plays(a, "as built")
		if w, h := a.namedSize(); (screen{w, h}) != c.says || a.ctx.Width != 160 || a.ctx.Height != 50 {
			t.Fatalf("%s: names %dx%d on a screen of %dx%d, want %v on its 160x50", name, w, h, a.ctx.Width, a.ctx.Height, c.says)
		}
		a.handleResize(80, 24)
		a.scheduler.RunTicks(0)
		plays(a, "after its screen shrank")
		if pos := a.Position(); pos.Run != 0 || a.ctx.Width != 80 || a.ctx.Height != 24 {
			t.Fatalf("%s: at run %d on a screen of %dx%d after the resize, want its waiting game on 80x24", name, pos.Run, a.ctx.Width, a.ctx.Height)
		}
		a.Reset(false)
		a.scheduler.RunTicks(0)
		plays(a, "after a new game")
		if got := a.fitted(); got != c.fitted {
			t.Fatalf("%s: hands the run replacing it %v as fitted, want %v", name, got, c.fitted)
		}

		an := a.JoinAnchor().Anchor
		if !an.MapFixed {
			t.Fatalf("%s: its anchor names no fixed map", name)
		}
		cfg, err := ConfigFromAnchor(an)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		again, err := NewHeadless(cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Cleanup(again.Close)
		again.Resize(60, 20)
		again.Reset(false)
		plays(again, "in a run built from its anchor, resized and started over")
	}
}

// TestAJoinersNamedSizeSizesItsSession: a person who names a size reports it, not
// their screen's, so a dedicated host they are the first to join plays on it.
func TestAJoinersNamedSizeSizesItsSession(t *testing.T) {
	// Not parallel: this binds a real socket.
	host, addr, gate := lobbyHost(t, Config{Mode: ModeServer, Resources: resource.Options{Embedded: true}, Seed: 0x6E06})
	guest, err := newSessionApp(runConfig{Config: Config{Mode: ModePlay, Width: 100, Height: 30,
		Membership: Membership{JoinAddress: addr}, Resources: resource.Options{Embedded: true}},
		host: Host{Presentation: &framePresentation{w: 160, h: 45}}})
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	t.Cleanup(guest.Close)
	if err := guest.membership.StartJoinSession(nil); err != nil {
		t.Fatalf("join gate: %v", err)
	}
	if err := <-gate; err != nil {
		t.Fatalf("server gate: %v", err)
	}
	if w, h := host.Context().Width, host.Context().Height; w != 100 || h != 30 {
		t.Fatalf("the session plays %dx%d, want the 100x30 its first person named", w, h)
	}
}

// TestAWaitingRunTakesAResizeAsItWouldPlaying: a resize that reaches a run waiting
// in its lobby sizes a person's run, whose screen is its size, and only the view of a
// watched one, whose screen shows it.
func TestAWaitingRunTakesAResizeAsItWouldPlaying(t *testing.T) {
	// Not parallel: a presenting run is built on a presentation of its own.
	for name, c := range map[string]struct {
		mode Mode
		want screen
	}{
		"a person's": {ModePlay, screen{150, 50}},
		"a watched":  {ModeScript, screen{BotWidth, BotHeight}},
	} {
		a, err := newApp(runConfig{Config: Config{Mode: c.mode, Resources: resource.Options{Embedded: true}, Seed: fixtureSeed},
			host: Host{Presentation: &framePresentation{w: 200, h: 60}}})
		if err != nil {
			t.Fatalf("%s run: %v", name, err)
		}
		t.Cleanup(a.Close)
		a.scheduler.Prepare()
		if a.lobbyEventCancels(terminal.Event{Type: terminal.EventResize, Width: 150, Height: 50}) {
			t.Fatalf("%s run's resize ended its wait", name)
		}
		if got := (screen{a.ctx.Width, a.ctx.Height}); got != c.want {
			t.Errorf("%s run plays %v after its screen became 150x50, want %v", name, got, c.want)
		}
		if w, h := a.orchestrator.Size(); w != 150 || h != 50 {
			t.Errorf("%s run draws on %dx%d, want its screen's 150x50", name, w, h)
		}
	}
}

// framePresentation is a screen of a fixed size that keeps every frame flushed to it.
type framePresentation struct {
	w, h   int
	frames [][]terminal.Cell
	drawn  atomic.Int64 // frames flushed, read off the loop's goroutine
}

func (p *framePresentation) Name() string                  { return "frames" }
func (p *framePresentation) Dependencies() []string        { return nil }
func (p *framePresentation) Init() error                   { return nil }
func (p *framePresentation) Start() error                  { return nil }
func (p *framePresentation) Stop() error                   { return nil }
func (p *framePresentation) Surface() render.Surface       { return p }
func (p *framePresentation) Size() (int, int)              { return p.w, p.h }
func (p *framePresentation) Blocked() time.Duration        { return 0 }
func (p *framePresentation) CellAspect() vmath.Aspect      { return vmath.RefAspect }
func (p *framePresentation) Events() <-chan terminal.Event { return nil }
func (p *framePresentation) SetPointerMode(bool, bool)     {}
func (p *framePresentation) ColorMode() terminal.ColorMode { return terminal.ColorModeTrueColor }
func (p *framePresentation) Sync()                         {}
func (p *framePresentation) Flush(cells []terminal.Cell, _, _ int) {
	p.frames = append(p.frames, slices.Clone(cells))
	p.drawn.Add(1)
}

// TestAJoinerDrawsNoWorldBeforeItsSessions: a joiner builds its world on the map its
// dial was offered, which a server sized by its first person changes at the gate.
// Until the gate installs the session's world, the start screen stands in its
// place, so the stand-in's smaller map, void around it, never shows; the session's
// then fills the game area.
func TestAJoinerDrawsNoWorldBeforeItsSessions(t *testing.T) {
	// Not parallel: this binds a real socket.
	host, err := newSessionApp(runConfig{Config: Config{Mode: ModeServer, Membership: Membership{HostAddress: "127.0.0.1:0"},
		Resources: resource.Options{Embedded: true}, Seed: 0x6E04}})
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	t.Cleanup(host.Close)
	if err := host.hub.StartAll(); err != nil {
		t.Fatalf("server services: %v", err)
	}
	host.life.Start(time.Now())
	port := portOf(t, host)
	gate := make(chan error, 1)
	go func() { gate <- host.membership.StartHostSession(nil) }()

	const w, h = 160, 45
	screen := &framePresentation{w: w, h: h}
	guest, err := newSessionApp(runConfig{Config: Config{Mode: ModePlay, Membership: Membership{JoinAddress: port.Addr().String()},
		Resources: resource.Options{Embedded: true}}, host: Host{Presentation: screen}})
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	t.Cleanup(guest.Close)
	area := render.RectWH(parameter.LeftMargin, parameter.TopMargin,
		w-parameter.LeftMargin, h-parameter.TopMargin-parameter.BottomMargin)
	if mw, mh := mapSize(guest); mw >= area.Width() && mh >= area.Height() {
		t.Fatalf("the joiner built on a %dx%d map, not the smaller one a sizing server offers", mw, mh)
	}
	mark := guest.startLayout().Mark // where the start screen draws its mark, its strokes black
	if err := guest.membership.StartJoinSession(nil); err != nil {
		t.Fatalf("join gate: %v", err)
	}
	if err := <-gate; err != nil {
		t.Fatalf("server gate: %v", err)
	}

	for i, f := range screen.frames {
		installed := i == len(screen.frames)-1
		for y := area.Y0; y < area.Y1; y++ {
			for x := area.X0; x < area.X1; x++ {
				switch bg := f[y*w+x].Bg; {
				case installed && bg == visual.RgbVoid:
					t.Fatalf("frame %d of %d: cell (%d,%d) void after the install; want the session's world over the area",
						i+1, len(screen.frames), x, y)
				case !installed && !mark.Contains(x, y) && bg != visual.RgbStartBg:
					t.Fatalf("frame %d of %d: cell (%d,%d) on %v before the install; want the start screen's background",
						i+1, len(screen.frames), x, y, bg)
				}
			}
		}
	}
}

// TestAWatchedRunWaitsOnItsWholeScreen: a watched run that hosts or joins waits laid
// out for the screen it is watched on, as each frame after the wait is, not at its
// own smaller size in the screen's corner: the wait's line is the screen's last row.
func TestAWatchedRunWaitsOnItsWholeScreen(t *testing.T) {
	// Not parallel: this binds a real socket.
	const w, h = 200, 60
	watched := func(m Membership, screen *framePresentation) runConfig {
		return runConfig{Config: Config{Mode: ModeScript, AudioBackend: "null", Seed: fixtureSeed,
			Resources: resource.Options{Embedded: true}, Membership: m}, host: Host{Presentation: screen},
			wiring: wiring{scriptedSession: true}}
	}
	hostScreen, guestScreen := &framePresentation{w: w, h: h}, &framePresentation{w: w, h: h}
	host, addr, gate := lobbyRun(t, watched(Membership{Participants: 2}, hostScreen))
	guest, err := newSessionApp(watched(Membership{JoinAddress: addr}, guestScreen))
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	t.Cleanup(guest.Close)
	if err := guest.membership.StartJoinSession(nil); err != nil {
		t.Fatalf("join gate: %v", err)
	}
	if err := <-gate; err != nil {
		t.Fatalf("host gate: %v", err)
	}
	if host.ctx.Height >= h || guest.ctx.Height >= h {
		t.Fatalf("the runs are %d and %d high, not smaller than the %d-row screen", host.ctx.Height, guest.ctx.Height, h)
	}
	for name, wait := range map[string]struct {
		screen *framePresentation
		says   string
	}{"the host": {hostScreen, "Hosting on "}, "the joiner": {guestScreen, "Join accepted"}} {
		if len(wait.screen.frames) == 0 {
			t.Fatalf("%s drew no wait", name)
		}
		var said []int
		for y := range h {
			var row strings.Builder
			for _, c := range wait.screen.frames[0][y*w : (y+1)*w] {
				row.WriteRune(c.Rune)
			}
			if strings.Contains(row.String(), wait.says) {
				said = append(said, y)
			}
		}
		if !slices.Equal(said, []int{h - 1}) {
			t.Errorf("%s's wait says %q on rows %v, want the screen's last, %d", name, wait.says, said, h-1)
		}
	}
}

// TestASizingHostIsNotRefusedByItsOwnLiveSession: the guest a host sizes from is on
// the link, so the session is live when the map setup is pushed. That push is the
// host authoring the bounds before the roster closes, not an operator request, and
// the refusal a live session answers operators with must not reach it.
func TestASizingHostIsNotRefusedByItsOwnLiveSession(t *testing.T) {
	// Not parallel: this binds a real socket.
	a, addr := sizingLobby(t, 0, 0, resource.Options{Embedded: true})
	sizedBy(t, addr, network.JoinerReport{Width: 160, Height: 45})
	if !a.World().LiveSession() {
		t.Fatal("the session is not live, so the refusal is not exercised")
	}

	wantW, wantH := 160-parameter.LeftMargin, 45-parameter.TopMargin-parameter.BottomMargin
	if w, h := mapSize(a); w != wantW || h != wantH {
		t.Fatalf("map is %dx%d with the guest on the link, want its %dx%d", w, h, wantW, wantH)
	}
	if an := a.JoinAnchor().Anchor; an.MapWidth != wantW || an.MapHeight != wantH {
		t.Fatalf("guests are offered %dx%d, want %dx%d", an.MapWidth, an.MapHeight, wantW, wantH)
	}
}

// TestTheFirstPersonWins holds the choice still. Guests arrive throughout the run
// through the mid-run gate, so sizing from the smallest would mean shrinking the
// map under participants already playing on it, which D-14 forbids as it forbids a
// terminal cropping a shared map. A bot's own run ahead of the person sizes nothing.
func TestTheFirstPersonWins(t *testing.T) {
	// Not parallel: this binds a real socket.
	person := network.JoinerReport{Width: 160, Height: 45}
	for name, order := range map[string][]network.JoinerReport{
		"a smaller person after": {person, {Width: 80, Height: 24}},
		"a bot's own run before": {{Width: 100, Height: 30, Bot: true}, person},
	} {
		a, addr := sizingLobby(t, 0, 0, pairScenario(t))
		first := reported(t, a, addr, 1, order[0])
		reported(t, a, addr, 2, order[1])
		if _, err := first.WaitStart(); err != nil {
			t.Fatalf("%s: the lobby never closed on its two guests: %v", name, err)
		}
		if got := a.Context().Width; got != 160 {
			t.Fatalf("%s: geometry = %d, want the first person's 160", name, got)
		}
	}
}

// TestAnOperatorSizeIsNotOverridden: -size is a statement, and a guest's terminal
// does not get to contradict it.
func TestAnOperatorSizeIsNotOverridden(t *testing.T) {
	// Not parallel: this binds a real socket.
	a, addr := sizingLobby(t, 100, 30, resource.Options{Embedded: true})

	beforeW, beforeH := mapSize(a)
	sizedBy(t, addr, network.JoinerReport{Width: 200, Height: 60})

	if w, h := mapSize(a); w != beforeW || h != beforeH {
		t.Fatalf("an explicit -size was overridden: %dx%d became %dx%d", beforeW, beforeH, w, h)
	}
}

// TestAnUnreportedOrUnusableGeometryChangesNothing keeps the adoption advisory: a
// guest that says nothing, or says something a viewport could not fit in, leaves
// the session sized as it was rather than breaking it.
func TestAnUnreportedOrUnusableGeometryChangesNothing(t *testing.T) {
	// Not parallel: this binds real sockets.
	for _, report := range []network.JoinerReport{
		{},
		{Width: 160},
		{Width: 2, Height: 2},
		{Width: -5, Height: -5},
	} {
		a, addr := sizingLobby(t, 0, 0, resource.Options{Embedded: true})
		beforeW, beforeH := mapSize(a)
		sizedBy(t, addr, report)
		if w, h := mapSize(a); w != beforeW || h != beforeH {
			t.Fatalf("report %+v moved the map from %dx%d to %dx%d", report, beforeW, beforeH, w, h)
		}
	}
}

// TestTheCellAspectIsPartOfTheGeometry: the run's aspect reaches the simulation
// and the anchor a guest or a replay rebuilds its configuration from; a host that
// reports none plays at the reference.
func TestTheCellAspectIsPartOfTheGeometry(t *testing.T) {
	t.Parallel()
	for _, set := range []vmath.Aspect{0, 1} {
		a, err := NewHeadless(Config{
			Width: 80, Height: 24, Resources: resource.Options{Embedded: true}, Seed: 0x6E03, CellAspect: set,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		want := set
		if want == 0 {
			want = vmath.RefAspect
		}
		var got vmath.Aspect
		a.World().RunSafe(func() { got = a.World().Resources.Config.CellAspect })
		if got != want {
			t.Fatalf("aspect %v: simulation runs at %v", set, got)
		}
		an := a.JoinAnchor().Anchor
		cfg, err := ConfigFromAnchor(an)
		if err != nil || an.CellAspect != float64(want) || cfg.CellAspect != want {
			t.Fatalf("aspect %v: anchor carries %v, rebuilt as %v (%v)", set, an.CellAspect, cfg.CellAspect, err)
		}
	}
}

// TestAScenarioThatSetsItsOwnMapIsServedOnIt: a dedicated host offers the map its
// scenario's boot sets up, as td does, rather than -size's, and its first guest does
// not resize it. Read before the boot settled, the lobby gave every guest the
// operator's size and the first run played on it.
func TestAScenarioThatSetsItsOwnMapIsServedOnIt(t *testing.T) {
	// Not parallel: this binds real sockets.
	root := fixedMapScenario(t)
	for _, size := range [][2]int{{120, 40}, {0, 0}} {
		a, addr := sizingLobby(t, size[0], size[1], resource.Options{Dir: root, Scenario: "fixed"})
		sizedBy(t, addr, network.JoinerReport{Width: 190, Height: 44})
		if w, h := mapSize(a); w != 90 || h != 30 {
			t.Fatalf("-size %dx%d: map %dx%d, want the scenario's 90x30", size[0], size[1], w, h)
		}
		if an := a.JoinAnchor().Anchor; an.MapWidth != 90 || an.MapHeight != 30 || an.CropOnResize {
			t.Fatalf("-size %dx%d: guests are offered %dx%d crop=%v, want 90x30 uncropped",
				size[0], size[1], an.MapWidth, an.MapHeight, an.CropOnResize)
		}
	}
}

// fixedMapScenario writes a scenario whose boot sets up a map of its own, 90x30 and
// uncropped as td's is, and returns the root holding it.
func fixedMapScenario(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := writeScenario(t, root, "fixed", "A map of its own size.")
	main := "[states]\nMainStart = { parent = \"Root\", on_enter = [{ action = \"EmitEvent\", " +
		"event = \"EventMapSetup\", payload = { width = 90, height = 30, crop_on_resize = false } }] }\n"
	if err := os.WriteFile(filepath.Join(dir, "main.toml"), []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// serveWithBots runs a dedicated host as Serve does up to its lobby: one bot of its
// own seated first, then the lobby waiting in the background, its outcome sent on
// the channel returned.
func serveWithBots(t *testing.T, cfg Config) (*App, <-chan error) {
	t.Helper()
	cfg.Mode, cfg.Seed, cfg.Membership.Bots = ModeServer, 0x6E05, []string{"default"}
	a, _, gate := lobbyHost(t, cfg)
	return a, gate
}

// TestALobbyOfBotsAlonePlaysOnABotsScreen: a server whose lobby closes with no person in
// it plays on the screen a bot is given, whatever the bots' own runs report.
func TestALobbyOfBotsAlonePlaysOnABotsScreen(t *testing.T) {
	// Not parallel: this binds a real socket.
	a, addr := sizingLobby(t, 0, 0, resource.Options{Embedded: true})
	sizedBy(t, addr, network.JoinerReport{Bot: true, Width: 200, Height: 60})
	if got := a.Context().Width; got != BotWidth {
		t.Fatalf("geometry = %d after a 200-wide bot alone, want a bot's %d", got, BotWidth)
	}
}

// TestAServersOwnBotsStartItsGameAtOnce: a server seats its own bots before its
// lobby and they close it at once, first-join window or not, on the map -size or its
// scenario sets, or else on the screen a bot is given.
func TestAServersOwnBotsStartItsGameAtOnce(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	root := fixedMapScenario(t)
	botW, botH := BotWidth-parameter.LeftMargin, BotHeight-parameter.TopMargin-parameter.BottomMargin
	for _, tt := range []struct {
		name string
		cfg  Config
		w, h int
	}{
		{"no size", Config{Resources: resource.Options{Embedded: true}}, botW, botH},
		{"size", Config{Width: 100, Height: 30, Resources: resource.Options{Embedded: true}},
			100 - parameter.LeftMargin, 30 - parameter.TopMargin - parameter.BottomMargin},
		{"fixed map", Config{Resources: resource.Options{Dir: root, Scenario: "fixed"}}, 90, 30},
	} {
		tt.cfg.Lifetime = lifecycle.Policy{FirstJoin: time.Minute}
		host, gate := serveWithBots(t, tt.cfg)
		select {
		case err := <-gate:
			if err != nil {
				t.Fatalf("%s: server gate: %v", tt.name, err)
			}
		case <-time.After(socketWait):
			t.Fatalf("%s: the server's bot did not start its game", tt.name)
		}
		if mw, mh := mapSize(host); mw != tt.w || mh != tt.h {
			t.Fatalf("%s: the bots play on %dx%d, want %dx%d", tt.name, mw, mh, tt.w, tt.h)
		}
	}
}

// TestASeatPlaysInItsHoldersScreen: a seat takes the screen of the run holding it, a
// person's terminal or a run's -size, and a bot's when the run names none; a person's
// run publishes its terminal as it resizes, and its seats take it between steps.
func TestASeatPlaysInItsHoldersScreen(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	person, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}},
		host: Host{Presentation: &framePresentation{w: 160, h: 45}}})
	if err != nil {
		t.Fatalf("person: %v", err)
	}
	t.Cleanup(person.Close)
	headless, err := NewHeadless(Config{Resources: resource.Options{Embedded: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(headless.Close)
	sized := mustHeadless(t, fixtureSeed, 90, 28)
	t.Cleanup(sized.Close)
	for _, tt := range []struct {
		name string
		a    *App
		w, h int
	}{
		{"a person", person, 160, 45},
		{"a server", geometryServer(t, 0, 0), BotWidth, BotHeight},
		{"a sized server", geometryServer(t, 100, 30), 100, 30},
		{"a headless run", headless, BotWidth, BotHeight},
		{"a sized headless run", sized, 90, 28},
	} {
		var w, h int
		tt.a.World().RunSafe(func() { w, h = membershipRun{tt.a}.SeatScreenLocked() })
		if w != tt.w || h != tt.h {
			t.Errorf("%s seats its bots on %dx%d, want %dx%d", tt.name, w, h, tt.w, tt.h)
		}
	}

	person.handleResize(170, 50)
	seated := mustHeadless(t, fixtureSeed, 160, 45)
	t.Cleanup(seated.Close)
	graph, err := membership.LoadBotGraph(resource.Options{Embedded: true}, resource.Scenario{}, "default")
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(seated, seated.ctx, graph, seated.Seed(), seated.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	src := &seatSource{botSource: botSource{d}, screen: &person.seatScreen,
		run: seated, shown: screen{160, 45}}
	if _, err := src.Step(); err != nil {
		t.Fatal(err)
	}
	var w, h int
	seated.World().RunSafe(func() { w, h = seated.ctx.Width, seated.ctx.Height })
	if w != 170 || h != 50 {
		t.Fatalf("the seat plays on %dx%d after its holder's terminal became 170x50", w, h)
	}
}

// awayScreen is a framePresentation its player can leave, as Android's view is
type awayScreen struct {
	framePresentation
	away   chan bool
	events chan terminal.Event
}

func (s *awayScreen) Away() <-chan bool             { return s.away }
func (s *awayScreen) Events() <-chan terminal.Event { return s.events }

// TestAPausedRunItsPlayerLeftDrawsNothingUntilTheyReturn: the loop draws one frame
// of the world as its player left it, then none while they are away and the run
// stands paused, and draws again when they return.
func TestAPausedRunItsPlayerLeftDrawsNothingUntilTheyReturn(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	screen := &awayScreen{framePresentation: framePresentation{w: 80, h: 24},
		away: make(chan bool, 1), events: make(chan terminal.Event, 1)}
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5746,
		AudioBackend: "null"}, host: Host{Presentation: screen}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	done := make(chan error, 1)
	go func() {
		_, err := a.Loop()
		done <- err
	}()
	drawnPast := func(n int64, what string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); screen.drawn.Load() <= n; { // [wall] a bound
			if time.Now().After(deadline) {
				t.Fatalf("no frame drawn %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	drawnPast(0, "at the start")

	screen.away <- true
	time.Sleep(200 * time.Millisecond) // the frame of the world as left, and any tick already due
	before := screen.drawn.Load()
	time.Sleep(400 * time.Millisecond)
	if n := screen.drawn.Load(); n != before || !a.ctx.TimeCtl.IsPaused() {
		t.Fatalf("drew %d frames while away, paused %v; want none of a paused run", n-before, a.ctx.TimeCtl.IsPaused())
	}

	screen.away <- false
	drawnPast(before, "once the player came back")

	screen.events <- terminal.Event{Type: terminal.EventClosed}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not end on the closed event")
	}
}

// TestARunThatSleepsTakesUpWhatItsSessionLatched: a paused run its player left, drawing
// nothing, is replaced by the run a door admitted in its place inside that door's wait, and
// not once its player returns. That one has its player away too, until they do, and then
// asks for the press a new game asks for.
func TestARunThatSleepsTakesUpWhatItsSessionLatched(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	screen := &awayScreen{framePresentation: framePresentation{w: 80, h: 24}, away: make(chan bool, 1)}
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5746,
		AudioBackend: "null"}, host: Host{Presentation: screen}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	next := make(chan *restartRequest, 1)
	go func() {
		req, _ := a.Loop()
		next <- req
	}()
	waitUntil(t, func() bool { return screen.drawn.Load() > 0 }, "the run's first frame")
	screen.away <- true
	waitUntil(t, func() bool { return a.ctx.TimeCtl.IsPaused() }, "the run pausing for its player")
	time.Sleep(200 * time.Millisecond) // the frame of the world as left, and any tick already due
	if !(membershipRun{a}).ReplaceWith(&membership.RestartAsk{Notice: "back"}) {
		t.Fatal("the run took no ask to replace it")
	}
	var req *restartRequest
	select {
	case req = <-next:
		if req == nil || req.Notice != "back" {
			t.Fatalf("the loop ended on %+v, want the run in its place", req)
		}
	case <-time.After(4 * time.Second): // under the five a door waits for the run it admitted
		t.Fatal("a run asleep left the door that admitted the next one waiting past its time")
	}

	req.left = a.left // as runScenario hands it on
	a.Close()
	for _, wait := range []bool{false, true} { // whether a new game asks for its player's press
		cfg, _ := a.cfg.restarted(req)
		cfg.Play = paths.DefaultPlay()
		cfg.Play.Wait = wait
		b, err := newApp(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { defer close(ended); _, _ = b.Loop() }()
		paused := func() bool { return b.ctx.TimeCtl.IsPaused() }
		time.Sleep(500 * time.Millisecond) // its first frames, and any tick already due
		before := screen.drawn.Load()
		time.Sleep(400 * time.Millisecond)
		if n := screen.drawn.Load(); n != before || !paused() {
			t.Fatalf("the run in place of one asleep drew %d frames with its player still away, paused %t; want none, paused", n-before, paused())
		}
		screen.away <- false
		waitUntil(t, func() bool { return screen.drawn.Load() > before+1 && paused() == wait }, "the run going on once its player came back, or waiting for their press")
		time.Sleep(200 * time.Millisecond)
		if paused() != wait {
			t.Fatalf("its player's return left a game that asks for their press %t paused %t", wait, paused())
		}
		if !(membershipRun{b}).ReplaceWith(&membership.RestartAsk{}) {
			t.Fatal("the run took no ask to replace it")
		}
		<-ended
		b.Close()
	}
}

// TestAWaitingGameStartsOverAtTheScreensNewSize: a player away before the clock
// starts, as behind Android's start screen, finds the game waiting at its first
// tick, drawn undimmed. A screen that changes size before the start starts that game
// over as one opened at the new size would be, still waiting; their return starts
// it, and from then a resize crops the game in play instead.
func TestAWaitingGameStartsOverAtTheScreensNewSize(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	const pw, ph, lw, lh = 60, 100, 100, 60 // a phone held upright, then turned
	open := func(p Presentation) *App {
		t.Helper()
		a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5743},
			host: Host{Presentation: p}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		a.scheduler.Prepare()
		return a
	}
	cursor := func(a *App) (at [2]int) {
		a.World().RunSafe(func() {
			if pos, ok := a.World().LocalCursor(); ok {
				at = [2]int{pos.X, pos.Y}
			}
		})
		return at
	}

	screen := &awayScreen{framePresentation: framePresentation{w: pw, h: ph}, away: make(chan bool, 1)}
	a := open(screen)
	screen.away <- true
	a.holdFirstGame(screen.away)
	if !a.ctx.TimeCtl.Holds(engine.HoldStart) || !a.unseen || a.Position().Tick != 0 {
		t.Fatalf("waiting %v, unseen %v at tick %d; want an unseen game waiting at its first tick",
			a.ctx.TimeCtl.Holds(engine.HoldStart), a.unseen, a.Position().Tick)
	}
	if a.renderContext().IsPaused {
		t.Fatal("the waiting game is drawn dimmed, as a pause the player made")
	}

	a.handleResize(lw, lh)
	a.scheduler.RunTicks(0) // the reset's half the clock runs between ticks
	turned := open(&framePresentation{w: lw, h: lh})
	turned.Settle()
	if !a.ctx.TimeCtl.Holds(engine.HoldStart) || a.Position().Run != 1 || a.Position().Tick != 0 {
		t.Fatalf("after the turn: waiting %v at %+v; want a new game waiting at its first tick",
			a.ctx.TimeCtl.Holds(engine.HoldStart), a.Position())
	}
	w, h := mapSize(a)
	if tw, th := mapSize(turned); w != tw || h != th || cursor(a) != cursor(turned) {
		t.Fatalf("the turned game is %dx%d with its cursor at %v, want one opened turned: %dx%d at %v",
			w, h, cursor(a), tw, th, cursor(turned))
	}

	a.setAway(false)
	if a.ctx.TimeCtl.IsPaused() || a.unseen {
		t.Fatalf("paused %v, unseen %v once the player came", a.ctx.TimeCtl.IsPaused(), a.unseen)
	}
	a.handleResize(pw, ph)
	a.scheduler.RunTicks(0)
	if pos := a.Position(); pos.Run != 1 {
		t.Fatalf("a game in play started over on a resize: %+v", pos)
	}
	if w2, h2 := mapSize(a); h2 <= h || w2 >= w {
		t.Fatalf("the map is %dx%d after turning back, want it cropped upright from %dx%d", w2, h2, w, h)
	}
}

// TestAFirstGameWaitsForItsPlayersPress: a run a person plays stands at its first
// tick, drawn undimmed and asking for a key or click, until a press the held game
// would ignore, a key or a click on the map. Help, Escape and a press on the status
// bar keep their meaning and leave it waiting, and the press that starts the game
// does nothing else in it: the cursor stays where the game put it.
func TestAFirstGameWaitsForItsPlayersPress(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	const w, h = 120, 40
	click := func(y int, action terminal.MouseAction) terminal.Event {
		return terminal.Event{Type: terminal.EventMouse, MouseBtn: terminal.MouseBtnLeft, MouseAction: action, MouseX: w / 4, MouseY: y}
	}
	kept := []terminal.Event{
		{Type: terminal.EventKey, Key: terminal.KeyF1},
		{Type: terminal.EventKey, Key: terminal.KeyEscape},
		click(h-1, terminal.MouseActionPress),
		click(h-1, terminal.MouseActionRelease),
	}
	for name, start := range map[string]terminal.Event{
		"key":   {Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'j'},
		"click": click(h/4, terminal.MouseActionPress),
	} {
		a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5744},
			host: Host{Presentation: &framePresentation{w: w, h: h}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		a.holdFirstGame(nil)
		cursor := func() (at [2]int) {
			a.World().RunSafe(func() {
				if pos, ok := a.World().LocalCursor(); ok {
					at = [2]int{pos.X, pos.Y}
				}
			})
			return at
		}
		at := cursor()
		if rc := a.renderContext(); !a.ctx.TimeCtl.Holds(engine.HoldStart) || rc.IsPaused || rc.Prompt != "Click or press a key to start" {
			t.Fatalf("%s: waiting %v, dimmed %v, asking %q at launch", name, a.ctx.TimeCtl.Holds(engine.HoldStart), rc.IsPaused, rc.Prompt)
		}
		for i, ev := range kept {
			if !a.takeEvent(ev) || !a.ctx.TimeCtl.Holds(engine.HoldStart) {
				t.Fatalf("%s: press %d of the kept keys started the game", name, i)
			}
		}
		a.takeEvent(start)
		if rc := a.renderContext(); a.ctx.TimeCtl.IsPaused() || rc.Prompt != "" || cursor() != at {
			t.Fatalf("%s: paused %v, asking %q, cursor at %v from %v after the press; want the game started as it stood",
				name, a.ctx.TimeCtl.IsPaused(), rc.Prompt, cursor(), at)
		}
	}
}

// TestTheLaunchWaitsBehindTheStartScreen: the launch on a host without a start screen
// of its own shows its first game's wait as the game's start screen, asking as the
// status line would; a click on its help button opens help over the waiting game, and
// the press that starts the game lifts the screen.
func TestTheLaunchWaitsBehindTheStartScreen(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	const w, h = 120, 40
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5745},
		host: Host{Presentation: &framePresentation{w: w, h: h}}, wiring: wiring{startScreen: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.holdFirstGame(nil)
	rc := a.renderContext()
	if !rc.StartScreen || rc.StartHelp != "F1 help" || rc.Prompt != "Click or press a key to start" {
		t.Fatalf("at launch the start screen is up %v with help %q, asking %q", rc.StartScreen, rc.StartHelp, rc.Prompt)
	}

	help := render.StartHelpRect(w, rc.StartHelp)
	a.takeEvent(terminal.Event{Type: terminal.EventMouse, MouseBtn: terminal.MouseBtnLeft,
		MouseAction: terminal.MouseActionPress, MouseX: help.X0 + 1, MouseY: help.Y0 + 1})
	if !a.ctx.TimeCtl.Holds(engine.HoldStart) || a.ctx.GetOverlayTitle() != core.OverlayHelpTitle {
		t.Fatalf("after a click on help: waiting %v, overlay %q; want help over the waiting game",
			a.ctx.TimeCtl.Holds(engine.HoldStart), a.ctx.GetOverlayTitle())
	}
	a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyEscape})
	a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'j'})
	if rc := a.renderContext(); a.ctx.TimeCtl.Holds(engine.HoldStart) || rc.StartScreen || rc.StartHelp != "" {
		t.Fatalf("after the start: waiting %v, start screen up %v", a.ctx.TimeCtl.Holds(engine.HoldStart), rc.StartScreen)
	}
}

// TestAPressBeforeTheSoundsStartsTheGameOnceTheyAreIn: a press made while the run's
// sounds still render is kept, the game waiting behind the start screen, which says
// it is starting, until the first frame after they are in; a click on help still
// opens help. Android's tap, the return to the game its screen covered, is kept so.
func TestAPressBeforeTheSoundsStartsTheGameOnceTheyAreIn(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	const w, h = 120, 40
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5748},
		host: Host{Presentation: &framePresentation{w: w, h: h}}, wiring: wiring{startScreen: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.holdFirstGame(nil)
	sounds := make(chan struct{})
	a.sounds = sounds
	help := render.StartHelpRect(w, a.renderContext().StartHelp)
	a.takeEvent(terminal.Event{Type: terminal.EventMouse, MouseBtn: terminal.MouseBtnLeft,
		MouseAction: terminal.MouseActionPress, MouseX: help.X0 + 1, MouseY: help.Y0 + 1})
	if a.startKept != nil || a.ctx.GetOverlayTitle() != core.OverlayHelpTitle {
		t.Fatalf("a click on help before the sounds kept a start %v, overlay %q", a.startKept != nil, a.ctx.GetOverlayTitle())
	}
	a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyEscape})
	a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'j'})
	a.startOnceIn()
	if rc := a.renderContext(); !a.ctx.TimeCtl.Holds(engine.HoldStart) || !rc.StartScreen || rc.Prompt != parameter.StartWaiting {
		t.Fatalf("a press before the sounds: waiting %v, start screen up %v, asking %q; want it waiting, saying %q",
			a.ctx.TimeCtl.Holds(engine.HoldStart), rc.StartScreen, rc.Prompt, parameter.StartWaiting)
	}
	close(sounds)
	a.startOnceIn()
	if rc := a.renderContext(); a.ctx.TimeCtl.Holds(engine.HoldStart) || rc.StartScreen || a.startKept != nil {
		t.Fatalf("once the sounds are in: waiting %v, start screen up %v", a.ctx.TimeCtl.Holds(engine.HoldStart), rc.StartScreen)
	}

	screen := &awayScreen{framePresentation: framePresentation{w: w, h: h}, away: make(chan bool, 1)}
	b, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5749},
		host: Host{Presentation: screen}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	screen.away <- true
	b.holdFirstGame(screen.away)
	sounds = make(chan struct{})
	b.sounds = sounds
	b.setAway(false)
	b.startOnceIn()
	if !b.ctx.TimeCtl.Holds(engine.HoldStart) || b.unseen {
		t.Fatalf("a tap before the sounds: waiting %v, unseen %v; want the game seen and waiting",
			b.ctx.TimeCtl.Holds(engine.HoldStart), b.unseen)
	}
	close(sounds)
	b.startOnceIn()
	if b.ctx.TimeCtl.IsPaused() {
		t.Fatal("the tapped game did not start once the sounds were in")
	}
}

// TestAWaitingJoinTakesTheOperatorsKeysAsAHeldGameDoes: over a join waiting for its
// press, the command line opens on `:` and takes what is typed, the menu opens on
// Ctrl+G and is drawn over the start screen, Escape closes either, `:q` leaves, and
// none of them seats; a key that types does.
func TestAWaitingJoinTakesTheOperatorsKeysAsAHeldGameDoes(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	const w, h = 120, 40
	screen := &framePresentation{w: w, h: h}
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5747},
		host: Host{Presentation: screen}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	press := func(k terminal.Key, r rune) (pressed, on bool) {
		t.Helper()
		ev := terminal.Event{Type: terminal.EventKey, Action: terminal.KeyPress, Key: k, Rune: r}
		on = a.takeEventWith(ev, func(ev terminal.Event, intent *input.Intent) bool {
			pressed = a.joinPressed(ev, intent)
			return pressed
		})
		a.showJoinAsk()
		return pressed, on
	}
	ctx := a.Context()
	if pressed, _ := press(terminal.KeyRune, ':'); pressed || !ctx.IsCommandMode() {
		t.Fatalf("':' seated %v, command line open %v; want it to open the command line", pressed, ctx.IsCommandMode())
	}
	if pressed, _ := press(terminal.KeyRune, 'h'); pressed || !ctx.IsCommandMode() {
		t.Fatalf("a key typed on the command line seated %v, line open %v", pressed, ctx.IsCommandMode())
	}
	if pressed, _ := press(terminal.KeyEscape, 0); pressed || ctx.IsCommandMode() {
		t.Fatalf("Escape seated %v, command line open %v; want it closed", pressed, ctx.IsCommandMode())
	}
	if pressed, _ := press(terminal.KeyCtrlG, 0); pressed || !ctx.IsOverlayMode() {
		t.Fatalf("Ctrl+G seated %v, overlay open %v; want the menu", pressed, ctx.IsOverlayMode())
	}
	// The menu is drawn over the start screen a joiner's world is kept out of
	drawn := false
	last := screen.frames[len(screen.frames)-1]
	for y := parameter.TopMargin; y < h-parameter.BottomMargin && !drawn; y++ {
		for x := parameter.LeftMargin; x < w; x++ {
			if last[y*w+x].Bg == visual.RgbOverlayBg {
				drawn = true
				break
			}
		}
	}
	if !drawn {
		t.Fatal("the menu opened over the wait was not drawn")
	}
	if pressed, _ := press(terminal.KeyEscape, 0); pressed || ctx.IsOverlayMode() {
		t.Fatalf("Escape seated %v, overlay open %v; want the menu closed", pressed, ctx.IsOverlayMode())
	}
	if pressed, _ := press(terminal.KeyRune, 'j'); !pressed {
		t.Fatal("a key that types did not seat the join")
	}
	press(terminal.KeyRune, ':')
	press(terminal.KeyRune, 'q')
	if _, on := press(terminal.KeyEnter, 0); on {
		t.Fatal(":q over the wait did not leave")
	}
}

// TestHelpOverTheStartScreenTakesThePointer: help opened from the start screen
// scrolls by the wheel and its scrollbar, even where the window covers the help
// button, and a press outside it closes it as Escape does, the game still waiting.
func TestHelpOverTheStartScreenTakesThePointer(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	const w, h = 80, 18 // short enough that the scrollbar's top cell lies under the button
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5746},
		host: Host{Presentation: &framePresentation{w: w, h: h}}, wiring: wiring{startScreen: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.holdFirstGame(nil)
	mouse := func(btn terminal.MouseButton, action terminal.MouseAction, x, y int) {
		t.Helper()
		if !a.takeEvent(terminal.Event{Type: terminal.EventMouse, MouseBtn: btn, MouseAction: action, MouseX: x, MouseY: y}) {
			t.Fatal("the run quit")
		}
	}
	help := render.StartHelpRect(w, a.renderContext().StartHelp)
	mouse(terminal.MouseBtnLeft, terminal.MouseActionPress, help.X0+1, help.Y0+1)
	mouse(terminal.MouseBtnLeft, terminal.MouseActionRelease, help.X0+1, help.Y0+1)
	if a.ctx.GetOverlayTitle() != core.OverlayHelpTitle {
		t.Fatalf("a click on the help button opened %q", a.ctx.GetOverlayTitle())
	}
	a.frame(false) // lays help out, publishing the rows it scrolls through

	mouse(terminal.MouseBtnWheelDown, terminal.MouseActionPress, w/2, h/2)
	if got := a.ctx.GetOverlayScroll(); got != parameter.OverlayWheelRows {
		t.Fatalf("a wheel step scrolled help to %d, want %d", got, parameter.OverlayWheelRows)
	}
	g := a.ctx.OverlayGeometry()
	barX, top, foot := g.X+g.ScrollX, g.Y+g.ContentY, g.Y+g.ContentY+g.ContentH-1
	if g.ScrollW == 0 || !help.Contains(barX, top) {
		t.Fatalf("the scrollbar's top cell %d,%d is not under the help button %+v", barX, top, help)
	}
	mouse(terminal.MouseBtnLeft, terminal.MouseActionPress, barX, foot)
	mouse(terminal.MouseBtnLeft, terminal.MouseActionRelease, barX, foot)
	if got, want := a.ctx.GetOverlayScroll(), a.ctx.GetOverlayContentH()-g.ContentH; got != want {
		t.Fatalf("a press at the foot of the scrollbar scrolled help to %d, want its end %d", got, want)
	}
	mouse(terminal.MouseBtnLeft, terminal.MouseActionPress, barX, top)
	mouse(terminal.MouseBtnLeft, terminal.MouseActionRelease, barX, top)
	if a.ctx.GetOverlayTitle() != core.OverlayHelpTitle || a.ctx.GetOverlayScroll() != 0 {
		t.Fatalf("a press on the scrollbar's top cell: overlay %q at row %d; want help at its top",
			a.ctx.GetOverlayTitle(), a.ctx.GetOverlayScroll())
	}

	mouse(terminal.MouseBtnLeft, terminal.MouseActionPress, 0, h/2)
	mouse(terminal.MouseBtnLeft, terminal.MouseActionRelease, 0, h/2)
	if a.ctx.IsOverlayMode() || !a.ctx.TimeCtl.Holds(engine.HoldStart) {
		t.Fatalf("a press outside help: overlay open %v, waiting %v; want help closed and the game waiting",
			a.ctx.IsOverlayMode(), a.ctx.TimeCtl.Holds(engine.HoldStart))
	}
}

// TestAPasteTypesWhole: a host's paste, one event, types a key at a time into the
// command line, all of it however much longer than a presentation's queue, with
// each key let go as it presses where releases are reported; a control character
// types nothing.
func TestAPasteTypesWhole(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5745},
		host: Host{Presentation: &framePresentation{w: 120, h: 40}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.takeEvent(terminal.Event{Type: terminal.EventKeyReport, Report: terminal.KeyReportReleases, Source: terminal.KeySourceHost})
	a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: ':'})
	link := "join https://lixen.com/vif/play/?arg=-join%3Dwss%3A%2F%2Flixen.com%2Fvif%2Fs%2F" + strings.Repeat("0123456789abcdef", 20)
	if !a.takeEvent(terminal.Event{Type: terminal.EventPaste, Text: "join\a https://lixen.com" + link[len("join https://lixen.com"):]}) {
		t.Fatal("the paste quit")
	}
	if got := a.ctx.GetLine().Text; !a.ctx.IsCommandMode() || got != link {
		t.Fatalf("the command line holds %q, want the paste whole, %d characters", got, len(link))
	}
}

// TestAResetLeavesTheOperatorsMode: the mode is the operator's, so a reset, as a
// session's defeat brings while the host types, leaves the command line open with
// what was typed, and the next key goes on editing it.
func TestAResetLeavesTheOperatorsMode(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5745},
		host: Host{Presentation: &framePresentation{w: 120, h: 40}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	for _, r := range ":lo" {
		a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: r})
	}
	run := a.Position().Run
	a.ctx.PushEventOrigin(event.EventGameResetRequest, &event.GameResetPayload{}, event.OriginDebug)
	a.Settle()
	if a.Position().Run == run {
		t.Fatal("the reset did not start a new run")
	}
	a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'g'})
	if got := a.ctx.GetLine().Text; !a.ctx.IsCommandMode() || got != "log" {
		t.Fatalf("after the reset the command line is open %t holding %q, want open holding %q",
			a.ctx.IsCommandMode(), got, "log")
	}
}

// TestARunLeavingItsSessionWaitsForAnAwayPlayer: a run plays on in a live session while
// its player is away, and stands paused, until they return, once it goes on in a session
// of its own, as a fork or on :leave.
func TestARunLeavingItsSessionWaitsForAnAwayPlayer(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	screen := &awayScreen{framePresentation: framePresentation{w: 120, h: 40},
		away: make(chan bool, 1), events: make(chan terminal.Event, 1)}
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x574a,
		AudioBackend: "null", Membership: Membership{PlaceStore: &keptPlaces{}}}, host: Host{Presentation: screen, Pressed: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	done := make(chan error, 1)
	go func() {
		_, err := a.Loop()
		done <- err
	}()
	paused := a.ctx.TimeCtl.IsPaused
	waitUntil(t, func() bool { return a.Position().Tick > 0 }, "the game running")
	if err := a.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	mustSocketJoiner(t, a.HostAddr(), 0x574a, 120, 40)
	waitUntil(t, func() bool { return !a.world.Session().Pausable() }, "the guest's link on its host")

	screen.away <- true
	waitUntil(t, func() bool { return len(screen.away) == 0 }, "the loop taking its player's leaving")
	at := a.Position().Tick
	waitUntil(t, func() bool { return a.Position().Tick > at+1 }, "the session playing on without its player")
	askLeave(t, a)
	waitUntil(t, func() bool { return !a.membership.Leaving() && paused() }, "the run paused in the session of its own")
	screen.away <- false
	waitUntil(t, func() bool { return !paused() }, "the run going on as its player returns")

	screen.events <- terminal.Event{Type: terminal.EventClosed}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// menuScreen is a screen that draws the menu itself: it keeps each snapshot it is
// handed and carries its player's ops
type menuScreen struct {
	awayScreen
	ops   chan mode.MenuOp
	mu    sync.Mutex
	menus [][]byte
}

func (s *menuScreen) MenuOps() <-chan mode.MenuOp { return s.ops }

func (s *menuScreen) Menu(snapshot []byte) {
	s.mu.Lock()
	s.menus = append(s.menus, snapshot)
	s.mu.Unlock()
}

// handed is how many snapshots the screen was handed, and the last
func (s *menuScreen) handed() (int, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.menus) == 0 {
		return 0, nil
	}
	return len(s.menus), s.menus[len(s.menus)-1]
}

// TestAHostDrawingTheMenuIsHandedItAsItChanges: a screen with a menu of its own is
// handed the closed menu on the run's first frame, the menu when a key opens it and
// nothing more while it stands unchanged, and the closed menu again once an op of
// its own, carried by the loop, closes it.
func TestAHostDrawingTheMenuIsHandedItAsItChanges(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	screen := &menuScreen{awayScreen: awayScreen{framePresentation: framePresentation{w: 80, h: 24},
		away: make(chan bool, 1), events: make(chan terminal.Event, 1)}, ops: make(chan mode.MenuOp, 1)}
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5747,
		AudioBackend: "null"}, host: Host{Presentation: screen}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	done := make(chan error, 1)
	go func() {
		_, err := a.Loop()
		done <- err
	}()
	wait := func(what string, ok func(n int, last []byte) bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) { // [wall] a bound
			if n, last := screen.handed(); ok(n, last) {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("%s: handed %d, the last %s", what, n, last)
			}
		}
	}
	wait("the first frame hands over the closed menu", func(n int, last []byte) bool { return n == 1 && last == nil })
	screen.events <- terminal.Event{Type: terminal.EventKey, Key: terminal.KeyCtrlG}
	wait("Ctrl-G hands over the menu", func(n int, last []byte) bool { return n == 2 && bytes.Contains(last, []byte(`"id":"game"`)) })
	time.Sleep(300 * time.Millisecond) // frames of a menu standing unchanged
	if n, _ := screen.handed(); n != 2 {
		t.Fatalf("handed %d snapshots of a menu that stood unchanged", n)
	}
	screen.ops <- mode.MenuOp{Op: "close"}
	wait("close hands over the closed menu", func(n int, last []byte) bool { return n == 3 && last == nil })
	if a.ctx.IsOverlayActive() {
		t.Fatal("the close op left the menu open")
	}
	screen.events <- terminal.Event{Type: terminal.EventClosed}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not end on the closed event")
	}
}

// TestAPageClosingItsMenuAsItsPlayerLeavesKeepsTheGamePaused: a page closes its menu
// on the way to its start screen, the close queued ahead of the away. The close is
// taken first, so the menu's pause ends before the away pauses the solo game, which
// waits behind the screen and goes on when its player comes back.
func TestAPageClosingItsMenuAsItsPlayerLeavesKeepsTheGamePaused(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	screen := &menuScreen{awayScreen: awayScreen{framePresentation: framePresentation{w: 80, h: 24},
		away: make(chan bool, 1), events: make(chan terminal.Event, 1)}, ops: make(chan mode.MenuOp, 1)}
	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x5748},
		host: Host{Presentation: screen}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.takeEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyEscape}) // Escape in Normal: the menu
	if !a.ctx.IsOverlayActive() || !a.ctx.TimeCtl.IsPaused() {
		t.Fatalf("after Escape the menu is open %v, the game paused %v; want both", a.ctx.IsOverlayActive(), a.ctx.TimeCtl.IsPaused())
	}

	screen.ops <- mode.MenuOp{Op: "close"}
	a.takeAway(true, screen.ops)
	if a.ctx.IsOverlayActive() || !a.ctx.TimeCtl.IsPaused() || !a.awayPaused {
		t.Fatalf("away: the menu is open %v, the game paused %v by the away %v; want it closed and the game paused by the away",
			a.ctx.IsOverlayActive(), a.ctx.TimeCtl.IsPaused(), a.awayPaused)
	}
	a.takeAway(false, screen.ops)
	if a.ctx.TimeCtl.IsPaused() {
		t.Fatal("the game stayed paused once its player came back")
	}
}
