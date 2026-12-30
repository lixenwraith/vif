package app

import (
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	link "github.com/lixenwraith/vif/pkg/network"
)

func TestConfigMenuChangesStayAppliedAfterClose(t *testing.T) {
	a, err := NewHeadless(scriptConfig(fixtureSeed))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	key := func(k terminal.Key, ch rune) {
		t.Helper()
		intent := a.inputMachine.Process(terminal.Event{Type: terminal.EventKey, Key: k, Rune: ch})
		if intent == nil || !a.Inject(intent) {
			t.Fatalf("key %v %q was not routed", k, ch)
		}
	}
	key(terminal.KeyCtrlG, 0)
	ctx := a.Context()
	if ctx.GetMode() != core.ModeOverlay || !ctx.TimeCtl.IsPaused() {
		t.Fatal("menu did not pause solo play in overlay mode")
	}
	ctx.SetOverlaySelection("settings")
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("settings/#Controls/auto_weapon")
	key(terminal.KeyEnter, 0)
	if ctx.AutoFire.Load() != engine.AutoFireSpecial || !ctx.TimeCtl.IsPaused() {
		t.Fatal("auto-fire change did not apply while paused")
	}
	key(terminal.KeyEscape, 0)
	if ctx.GetOverlaySelection() != "settings" {
		t.Fatal("back lost the page selection")
	}
	key(terminal.KeyEscape, 0)
	if ctx.GetMode() != core.ModeNormal || ctx.IsOverlayActive() || ctx.TimeCtl.IsPaused() || ctx.AutoFire.Load() != engine.AutoFireSpecial {
		t.Fatal("closing the menu failed to resume with changed settings")
	}
	key(terminal.KeyRune, ':')
	key(terminal.KeyRune, 'g')
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("game")
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("game/speed")
	key(terminal.KeyRight, 0)
	a.World().RunSafe(a.router.RefreshConfigMenu)
	m := ctx.GetOverlayContent().Menu
	if i := slices.IndexFunc(m.Rows, func(r core.OverlayMenuRow) bool { return r.Key == "game/speed" }); i < 0 || m.Rows[i].Value != "2x" || !ctx.TimeCtl.IsPaused() {
		t.Fatalf("queued speed change was not reflected: %+v", m)
	}
	key(terminal.KeyEscape, 0)
	ctx.SetOverlaySelection("developer")
	ctx.World.Resources.Status.SetSnapshotInterval(77)
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("developer/#Logging/stat")
	key(terminal.KeyRight, 0)
	if got := ctx.World.Resources.Status.SnapshotInterval(); got != 200 {
		t.Fatalf("numeric preset should increase a custom value, got %d", got)
	}
	key(terminal.KeyCtrlG, 0)
	if ctx.GetMode() != core.ModeNormal || ctx.TimeCtl.IsPaused() {
		t.Fatal("Ctrl-G did not close from a settings page")
	}
}

// TestASoloPauseStandsUntilTheNextPause: the Game page's Pause row holds a solo run
// at once and closes the menu, and a tick asked of it takes none. Closing the menu or
// the command line ends only the pause each made; p runs the game on, and so does a
// step after :pause, and p's pause takes a step's place, so its resume runs the game.
func TestASoloPauseStandsUntilTheNextPause(t *testing.T) {
	t.Parallel()
	a, err := NewHeadless(scriptConfig(fixtureSeed))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	key := func(k terminal.Key, ch rune) {
		t.Helper()
		intent := a.inputMachine.Process(terminal.Event{Type: terminal.EventKey, Key: k, Rune: ch})
		if intent == nil || !a.Inject(intent) {
			t.Fatalf("key %v %q was not routed", k, ch)
		}
	}
	command := func(text string) {
		t.Helper()
		key(terminal.KeyRune, ':')
		for _, ch := range text {
			key(terminal.KeyRune, ch)
		}
		key(terminal.KeyEnter, 0)
	}
	ctx := a.Context()
	a.Tick(1)
	key(terminal.KeyCtrlG, 0)
	ctx.SetOverlaySelection("game")
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("game/pause")
	key(terminal.KeyEnter, 0)
	at := a.Position().Tick
	a.Tick(3)
	if !ctx.TimeCtl.Held() || ctx.GetMode() != core.ModeNormal || a.Position().Tick != at {
		t.Fatalf("after the Pause row and the menu closing: held %v, mode %v, tick %d from %d",
			ctx.TimeCtl.Held(), ctx.GetMode(), a.Position().Tick, at)
	}
	key(terminal.KeyRune, ':')
	key(terminal.KeyEscape, 0)
	if !ctx.TimeCtl.Held() {
		t.Fatal("closing the command line ended the hold")
	}
	key(terminal.KeyRune, 'p')
	a.Tick(1)
	if ctx.TimeCtl.IsPaused() || a.Position().Tick != at+1 {
		t.Fatalf("p left paused %v at tick %d, want running at %d", ctx.TimeCtl.IsPaused(), a.Position().Tick, at+1)
	}
	command("pause")
	command("step")
	if ctx.TimeCtl.Held() {
		t.Fatal("a step left the hold standing")
	}
	key(terminal.KeyRune, 'p')
	key(terminal.KeyRune, 'p')
	if ctx.TimeCtl.IsPaused() {
		t.Fatalf("p's pause and resume after a step left held %v, own pause %v", ctx.TimeCtl.Held(), ctx.TimeCtl.OwnPause())
	}
}

func TestNetworkSessionConfigValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cfg      Config
		scripted bool // the run is a script's or a bot's (wiring.scriptedSession)
		want     string
	}{
		{name: "host", cfg: Config{Membership: Membership{HostAddress: ":7777"}}},
		{name: "join", cfg: Config{Membership: Membership{JoinAddress: "127.0.0.1:7777"}}},
		{name: "later host cap", cfg: Config{Membership: Membership{Participants: 4}}},
		{
			name: "guest cannot set host cap",
			cfg:  Config{Membership: Membership{JoinAddress: "127.0.0.1:7777", Participants: 4}},
			want: "not a joining guest",
		},
		{
			name: "headless without script runner",
			cfg:  Config{Mode: ModeHeadless, Membership: Membership{HostAddress: ":7777"}, Width: 80, Height: 24},
			want: "RunScript",
		},
		{
			name:     "headless script host",
			cfg:      Config{Mode: ModeHeadless, Membership: Membership{HostAddress: ":7777"}, Width: 80, Height: 24},
			scripted: true,
		},
		{
			name: "exclusive",
			cfg:  Config{Membership: Membership{HostAddress: ":7777", JoinAddress: "127.0.0.1:7777"}},
			want: "mutually exclusive",
		},
		{
			name: "a player's size with no game area",
			cfg:  Config{Width: 100, Height: 2},
			want: "no game area",
		},
		{
			name: "settings built in code",
			cfg:  Config{Play: func() paths.Play { p := paths.DefaultPlay(); p.MaxFPS = 5000; return p }()},
			want: "play.max_fps: 5000 is not 0 or between",
		},
		{
			name: "a mixer period built in code",
			cfg:  Config{AudioBuffer: 15 * time.Millisecond},
			want: "audio.buffer_ms: 15 is not 0 or a multiple of",
		},
		{
			name: "replay cannot network",
			cfg:  Config{Mode: ModeReplay, Membership: Membership{HostAddress: ":7777"}, Width: 80, Height: 24},
			want: "playback cannot join",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := runConfig{Config: tt.cfg}
			run.wiring.scriptedSession = tt.scripted
			err := run.Validate()
			if tt.want == "" && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestARunBuiltInNoSessionKeepsItsRelayAddress: a run that joined with -relay is built
// again in no session, by a scenario change once it leads the session or has left it, and
// as the run a :join that fails falls back to; each keeps the address for its next :join.
func TestARunBuiltInNoSessionKeepsItsRelayAddress(t *testing.T) {
	t.Parallel()
	const door = "127.0.0.1:7001"
	line := runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true},
		Membership: Membership{JoinAddress: "10.0.0.1:7777", RelayAddress: door}}}
	leads, _ := line.restarted(&restartRequest{RestartAsk: membership.RestartAsk{Scenario: "duel", Host: ":7777"}})
	left, _ := line.restarted(&restartRequest{RestartAsk: membership.RestartAsk{Scenario: "duel"}})
	joins, fallback := line.restarted(&restartRequest{RestartAsk: membership.RestartAsk{Join: "10.0.0.2:7777", Dialed: &membership.JoinDial{}}})
	for name, run := range map[string]runConfig{"a scenario change of the session it leads": leads,
		"a scenario change once it left": left, "a :join": joins, "the run a failed :join falls back to": *fallback} {
		if err := run.Validate(); err != nil || run.Membership.RelayAddress != door {
			t.Errorf("%s keeps %q, %v; want %q in a run that is built", name, run.Membership.RelayAddress, err, door)
		}
	}
}

// TestARestartKeepsTheCommandLineAndTakesWhatItNames: the next run is the command
// line with what the restart named, keeping a pinned seed and the console's lines.
// A :join drops the -players and -authority of a session it no longer hosts and
// falls back to that run alone; a run following nobody keeps its session's ceiling,
// a door reopens under its session's policy, and a size fitted is kept as named.
func TestARestartKeepsTheCommandLineAndTakesWhatItNames(t *testing.T) {
	t.Parallel()
	line := runConfig{Config: Config{Seed: 7, Resources: resource.Options{Scenario: "fighter", Embedded: true},
		Membership: Membership{HostAddress: "127.0.0.1:7000", JoinAddress: "10.0.0.1:7777", SessionName: "old",
			Participants: 4, Migrate: true}}, wiring: wiring{membership: membership.Wiring{SessionPlayers: 3}}}
	dialed := &membership.JoinDial{}
	console := []engine.ConsoleLine{{Text: ":join 10.0.0.2:7777/abc", Kind: parameter.StatusInput, At: 1, Count: 1}}
	next, solo := line.restarted(&restartRequest{Notice: "n", Scenario: "duel", Host: "127.0.0.1:7001",
		Join: "10.0.0.2:7777/abc", Dialed: dialed, Bots: []string{"default"}, Journal: true, Console: console})
	if next.Seed != 7 || next.Resources.Scenario != "duel" || next.Resources.Embedded || next.Notice != "n" ||
		!slices.Equal(next.Membership.Bots, []string{"default"}) || !next.Journal || !next.wiring.journalCarried {
		t.Fatalf("next run %+v; want the command line with what the restart named", next)
	}
	if !slices.Equal(next.wiring.console, console) || solo == nil || !slices.Equal(solo.wiring.console, console) {
		t.Fatal("the next run, or the one a failed join falls back to, does not list the console's lines on")
	}
	if next.Membership.HostAddress != "" || next.wiring.resumeHost != "127.0.0.1:7001" {
		t.Fatalf("hosting opens %q before the clock and %q after it; want only after",
			next.Membership.HostAddress, next.wiring.resumeHost)
	}
	if next.Membership.JoinAddress != "10.0.0.2:7777" || next.Membership.SessionName != "abc" ||
		next.wiring.dialed != dialed {
		t.Fatalf("a :join builds %q/%q on %p; want the target on its own dial",
			next.Membership.JoinAddress, next.Membership.SessionName, next.wiring.dialed)
	}
	if next.Membership.Participants != 0 || next.Membership.Migrate {
		t.Fatalf("a :join keeps -players %d and a migrating authority %t; want neither, its session's coming with its offer",
			next.Membership.Participants, next.Membership.Migrate)
	}
	if solo == nil || solo.Seed != 7 || solo.Membership.JoinAddress != "" || solo.Membership.SessionName != "" ||
		solo.wiring.membership.SessionPlayers != 0 || solo.wiring.dialed != nil {
		t.Fatalf("a :join falls back to %+v; want the same run on its own", solo)
	}
	moved, _ := line.restarted(&restartRequest{Rejoin: true, Join: "10.0.0.3:7777"})
	if moved.Membership.JoinAddress != "10.0.0.3:7777" || moved.Membership.SessionName != "old" {
		t.Fatalf("a rejoin dials %q/%q; want the session's moved door",
			moved.Membership.JoinAddress, moved.Membership.SessionName)
	}
	if alone, solo := line.restarted(&restartRequest{}); alone.Membership.JoinAddress != "" || solo != nil ||
		alone.wiring.membership.SessionPlayers != 3 || !alone.Membership.Migrate {
		t.Fatalf("a run following nobody dials %q under a ceiling of %d, migrating %t; want nothing dialed, the session's 3 and the command line's policy kept",
			alone.Membership.JoinAddress, alone.wiring.membership.SessionPlayers, alone.Membership.Migrate)
	}
	if pinned, _ := line.restarted(&restartRequest{Scenario: "duel", Host: "127.0.0.1:7001"}); pinned.Membership.Migrate {
		t.Fatal("a door reopened for a session that ends with its host migrates, as the command line asked of another")
	}
	line.FitSize = true
	if kept, _ := line.restarted(&restartRequest{Fitted: screen{160, 50}}); kept.Width != 160 || kept.Height != 50 || kept.FitSize {
		t.Fatalf("a run replacing one that fitted 160x50 plays %dx%d, fitting again %t; want that size kept", kept.Width, kept.Height, kept.FitSize)
	}
	line.Membership.Migrate = false
	if moving, _ := line.restarted(&restartRequest{Scenario: "duel", Host: "127.0.0.1:7001", Migrate: true}); !moving.Membership.Migrate {
		t.Fatal("a door reopened for a migrating session ends with its host, as the command line's default would")
	}
}

// TestAPlaceAskedForIsItsJoinsAlone: the place -place names is asked of the session that
// join is of, and none of the next one its run is brought to.
func TestAPlaceAskedForIsItsJoinsAlone(t *testing.T) {
	t.Parallel()
	line := runConfig{Config: Config{Membership: Membership{JoinAddress: "10.0.0.1:7777", JoinPlace: JoinPlace{Named: true, Slot: 3}}}}
	if next, _ := line.restarted(&restartRequest{RestartAsk: membership.RestartAsk{Rejoin: true}, Seated: true}); next.Membership.JoinPlace != (JoinPlace{}) {
		t.Fatalf("a run asks the next session it is brought to for %+v; want nothing", next.Membership.JoinPlace)
	}
}

// TestASitesPinHoldsForTheSessionItJoined: a run restarted into a site's session holds
// the pin that came with it through a rejoin, by a successor's address too, and a
// redial; the run that follows nobody, the next :join, though at the same door, and the
// run that join falls back to hold none. What -ca names is the run's, and each holds it.
func TestASitesPinHoldsForTheSessionItJoined(t *testing.T) {
	t.Parallel()
	const door, successor = "vifs://site.example:7777", "vifs://next.example:7777"
	pin := link.DoorPin{Addr: door, TLS: &tls.Config{}}
	line := runConfig{Config: Config{Membership: Membership{Trust: new(tls.Config)}}}
	ask := func(a membership.RestartAsk) *restartRequest { return &restartRequest{RestartAsk: a} }
	joined, _ := line.restarted(ask(membership.RestartAsk{Join: door + "/7f3c1a", DoorPin: pin}))
	rejoined, _ := joined.restarted(ask(membership.RestartAsk{Rejoin: true}))
	moved, _ := joined.restarted(ask(membership.RestartAsk{Rejoin: true, Join: successor}))
	redialed, _ := joined.restarted(ask(membership.RestartAsk{Dialed: &membership.JoinDial{}}))
	alone, _ := joined.restarted(ask(membership.RestartAsk{}))
	next, solo := joined.restarted(ask(membership.RestartAsk{Join: door + "/0cd5aa"}))
	for _, tt := range []struct {
		name string
		run  runConfig
		want link.DoorPin
	}{
		{"the run joined", joined, pin},
		{"its rejoin", rejoined, pin},
		{"its rejoin at a successor's host", moved, pin},
		{"its redial", redialed, pin},
		{"the run that follows nobody", alone, link.DoorPin{}},
		{"the next :join", next, link.DoorPin{}},
		{"the run that join falls back to", *solo, link.DoorPin{}},
	} {
		if got := tt.run.Membership; got.DoorPin != tt.want || got.Trust != line.Membership.Trust {
			t.Errorf("%s holds the pin of %q, and -ca's trust %t; want the pin of %q, and -ca's", tt.name, got.DoorPin.Addr, got.Trust == line.Membership.Trust, tt.want.Addr)
		}
	}
}

// TestSignInsNotReadAreSaidOnceAProcess: a sign-ins file the process cannot read is
// said at its first run's start, and not again by a run restarted from it, which
// holds the same sign-ins.
func TestSignInsNotReadAreSaidOnceAProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows' files keep no such modes")
	}
	file := paths.PrivateFile{Path: filepath.Join(t.TempDir(), paths.SignInsFileName)}
	if err := os.WriteFile(file.Path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	line := runConfig{Config: Config{Membership: Membership{SignInStore: file}}}
	line.keepSignIns() // as Run does
	first := line
	first.Normalize()
	next, _ := line.restarted(&restartRequest{Notice: "Removed by the host"})
	next.Normalize()
	if want := "Sign-ins not read: " + file.Path + ": "; strings.Count(first.Notice, want) != 1 || strings.Contains(next.Notice, "Sign-ins") {
		t.Fatalf("the first run says %q and the next %q; want the first alone to say %q", first.Notice, next.Notice, want)
	}
}

// TestAKeymapBrokenMidGameKeepsTheLastOne: each run of a process reads its keymap
// again, and one edited into an error while the game ran leaves the run before's in
// force, said as the next opens, and in a world the run builds, as a journal's; a
// first run has none to keep, and is refused.
func TestAKeymapBrokenMidGameKeepsTheLastOne(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	root := t.TempDir()
	keymap := filepath.Join(root, paths.InputDirName, paths.KeymapConfigFile)
	writeScenario(t, root, "other", "A scenario to change to.")
	if err := errors.Join(os.MkdirAll(filepath.Dir(keymap), 0o755), os.WriteFile(keymap, []byte("[normal]\nh = \"motion_right\"\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	start := paths.DefaultPlay()
	start.Wait = false
	screen := &pressPresentation{framePresentation: framePresentation{w: 120, h: 40}, events: make(chan terminal.Event, 1)}
	screen.events <- terminal.Event{Type: terminal.EventPaste, Text: ":n other\r"}
	line := runConfig{Config: Config{Mode: ModePlay, Seed: 1, Play: start, AudioBackend: "null",
		Resources: resource.Options{Embedded: true, Dir: root}}, host: Host{Presentation: screen}}
	next, err := runScenario(line, false)
	if err != nil || next == nil {
		t.Fatalf("the first run asked for %+v, %v; want the restart :n asked for", next, err)
	}
	if err := os.WriteFile(keymap, []byte("[normal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	again, _ := line.restarted(next)
	a, err := openRun(again, false)
	if err != nil {
		t.Fatalf("a keymap broken mid-game ended the game: %v", err)
	}
	defer a.Close()
	right, _ := input.ActionEntry("motion_right")
	if a.ctx.KeyTable.NormalRunes['h'] != right || !strings.HasPrefix(a.cfg.Notice, "Keymap "+keymap+": ") ||
		!strings.HasSuffix(a.cfg.Notice, "; the last one read is kept") {
		t.Errorf("the next run reads h as %+v and opens with %q; want the last keymap kept and said", a.ctx.KeyTable.NormalRunes['h'], a.cfg.Notice)
	}
	var an event.JournalAnchor
	a.world.RunSafe(func() { an = a.buildAnchor() })
	if twin, err := a.journalTwin(an); err != nil {
		t.Errorf("a journal started after the keymap broke: %v", err)
	} else {
		twin.Close()
	}
	if stage, err := a.newStagingApp(mustCaptureShared(t, a)); err != nil {
		t.Errorf("a staging world built after the keymap broke: %v", err)
	} else {
		stage.Close()
	}
	var built error
	stop := errors.New("built")
	_, _, _ = replayCopies(a, a.cfg.Config, nil, func(rc runConfig) (*App, error) {
		c, err := newDriven(rc)
		if built = err; err == nil {
			c.Close()
		}
		return nil, stop
	})()
	if built != nil {
		t.Errorf("a replay copy built after the keymap broke: %v", built)
	}
	if b, err := NewHeadless(Config{Seed: 1, Resources: resource.Options{Embedded: true, Dir: root}}); err == nil {
		b.Close()
		t.Error("a first run read a broken keymap")
	}
}

func TestHeadlessSessionRequiresTheScriptGate(t *testing.T) {
	t.Parallel()
	_, err := NewHeadless(Config{Membership: Membership{HostAddress: ":7777"}})
	if err == nil || !strings.Contains(err.Error(), "RunScript") {
		t.Fatalf("NewHeadless() error = %v, want RunScript gate", err)
	}
}

// TestARunBindsItsKeymapUpToDateAndWritesNothing: a run binds an installed keymap
// as this build brings it up to date, a retired binding as its successor and one it
// refuses at the embedded one's, keeping custom bindings and unbindings, and leaves
// the file as it is: the process writes the player's own back once, at its start.
func TestARunBindsItsKeymapUpToDateAndWritesNothing(t *testing.T) {
	t.Parallel()
	cfg := scriptConfig(fixtureSeed)
	cfg.Resources.Dir = t.TempDir()
	path := filepath.Join(cfg.Resources.Dir, paths.InputDirName, paths.KeymapConfigFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "[normal]\na = \"append\"\nh = \"motion_right\"\nv = \"none\"\nq = \"unknown_action\"\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewHeadless(cfg)
	if err != nil {
		t.Fatalf("installed keymap: %v", err)
	}
	defer a.Close()
	tickUntilCursor(t, a)
	before, _ := a.World().LocalCursor()
	a.Inject(a.inputMachine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'a'}))
	after, _ := a.World().LocalCursor()
	if a.Context().AutoFire.Load() != engine.AutoFireSpecial || a.Context().IsInsertMode() || after != before {
		t.Fatal("retired append binding did not turn weapon auto-fire off without moving or entering Insert")
	}
	kt := a.Context().KeyTable
	if kt.NormalRunes['h'].Motion != input.MotionRight || kt.NormalRunes['l'].Motion != input.MotionRight {
		t.Fatal("custom binding or default fallback was lost")
	}
	if _, bound := kt.NormalRunes['v']; bound {
		t.Fatal("explicit unbinding was lost")
	}
	if record, _ := input.ActionEntry("macro_record_toggle"); kt.NormalRunes['q'] != record {
		t.Fatalf("a refused binding binds %+v; want the embedded one's", kt.NormalRunes['q'])
	}
	if got, _ := os.ReadFile(path); string(got) != doc || a.cfg.Notice != "" {
		t.Fatalf("the run wrote, saying %q:\n%s", a.cfg.Notice, got)
	}
}

// TestPlaySettingsStartTheRunAndAreWrittenBackAsLeft: [play] sets auto-fire, the
// mouse, the HUD, the camera's edge and the spectate domain before the first tick;
// an unchanged run writes no file, each value changed is written to the settings
// file and nothing else, and a purge returns to the run's start.
func TestPlaySettingsStartTheRunAndAreWrittenBackAsLeft(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	dir := t.TempDir()
	file := filepath.Join(dir, paths.SettingsFile)
	play := paths.DefaultPlay()
	play.AutoWeapon, play.AutoSpecial, play.Mouse, play.FollowMouse = false, false, false, false
	play.HUD, play.SfxVolume, play.CameraEdge, play.SpectateDomain = true, 0.5, 20, parameter.SpectateDomainPlayer
	a, err := NewHeadless(Config{Seed: 1, Width: 120, Height: 40, Resources: resource.Options{Embedded: true},
		Play: play, Settings: settingsAt(t, file)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx := a.ctx
	if ctx.AutoFire.Load() != 0 || !ctx.MouseDisabled.Load() || ctx.MouseFreeMode.Load() || !ctx.OverlayHUD.Load() ||
		a.world.CameraEdge() != 20 || !ctx.SpectatePlayer.Load() {
		t.Fatalf("the run did not start as [play] says: auto %d mouse off %v free %v hud %v camera edge %d spectate domain %s",
			ctx.AutoFire.Load(), ctx.MouseDisabled.Load(), ctx.MouseFreeMode.Load(), ctx.OverlayHUD.Load(), a.world.CameraEdge(), ctx.SpectateDomain())
	}
	a.persistPlay()
	a.cfg.Settings.Flush()
	if _, err := os.Stat(file); err == nil {
		t.Fatal("nothing changed, yet the settings file was written")
	}
	if ctx.Takeover.Load() {
		t.Fatal("a run whose [play] says nothing of it lets a session move to it")
	}
	ctx.AutoFire.Store(engine.AutoFireWeapon) // no choice of its player's: the run's until the purge below
	ctx.MouseDisabled.Store(false)
	ctx.MaxFPS.Store(24)
	ctx.PauseCommand.Store(true)
	ctx.Takeover.Store(true)
	ctx.SpectatePlayer.Store(false)
	a.world.SetCameraEdge(25)
	a.persistPlay()
	a.cfg.Settings.Flush()
	if got := a.cfg.Play.SpectateDomain; got != parameter.SpectateDomainShared {
		t.Fatalf("the domain its player turned to shared is kept as %q", got)
	}
	s, h, err := paths.LoadSettings(dir, nil)
	if err != nil || h.File != file || !s.Play.Mouse || s.Play.MaxFPS != 24 || s.Play.HUD != paths.DefaultPlay().HUD ||
		!s.Play.PauseCommand || !s.Play.Takeover || s.Play.CameraEdge != 25 {
		t.Fatalf("written back: %+v from %q, %v", s.Play, h.File, err)
	}
	ctx.ResetSessionState()
	if ctx.AutoFire.Load() != 0 || ctx.MouseFreeMode.Load() {
		t.Fatal("a purge did not return to the values the run started with")
	}
}

// zoomed is a presentation the player zooms, and nothing else
type zoomed struct {
	Presentation
	cell float64
}

func (z *zoomed) Cell() float64 { return z.cell }

// TestAZoomIsWrittenBackAsLeft: the cell a presentation opened at is never written;
// one the player zoomed to is, into [presentation], and the next run reads it.
func TestAZoomIsWrittenBackAsLeft(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	dir := t.TempDir()
	file := filepath.Join(dir, paths.SettingsFile)
	a, err := NewHeadless(Config{Seed: 1, Width: 120, Height: 40, Resources: resource.Options{Embedded: true},
		Play: paths.DefaultPlay(), Settings: settingsAt(t, file)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	z := &zoomed{cell: 12}
	a.pres, a.cell = z, z.cell
	a.persistCell()
	a.cfg.Settings.Flush()
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the zoom did not move, yet the settings file was written")
	}
	z.cell = 9.5
	a.persistCell()
	a.cfg.Settings.Flush()
	if s, _, err := paths.LoadSettings(dir, nil); err != nil || s.Presentation.Cell != 9.5 || s.Play != paths.DefaultPlay() {
		t.Fatalf("written back: cell %g, play %+v, %v", s.Presentation.Cell, s.Play, err)
	}
}

// TestAPlayersChangeIsWrittenOnceTheStoreTakesIt: what the player changes of their
// settings is written off the loop that took it, once the store takes it: after
// another writer frees it, through a run that ends before its next input tick, and
// past a failure said once; what they left alone is never written, nor what a pin
// or a purge set, which the run keeps, unless they chose it.
func TestAPlayersChangeIsWrittenOnceTheStoreTakesIt(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	start := paths.DefaultPlay()
	start.Wait, start.MaxFPS, start.HUD, start.AutoWeapon, start.AutoSpecial = false, 0, false, true, true
	headless := func(t *testing.T, store *paths.SettingsStore, play paths.Play) *App {
		a, err := NewHeadless(Config{Seed: 1, Width: 120, Height: 40, Resources: resource.Options{Embedded: true},
			Play: play, Settings: store})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		return a
	}
	typed := func(t *testing.T, store *paths.SettingsStore, text string) *restartRequest { // its player's paste, played to the run's end
		root := t.TempDir()
		writeScenario(t, root, "other", "A scenario to change to.")
		screen := &pressPresentation{framePresentation: framePresentation{w: 120, h: 40}, events: make(chan terminal.Event, 1)}
		screen.events <- terminal.Event{Type: terminal.EventPaste, Text: text}
		next, err := runScenario(runConfig{Config: Config{Mode: ModePlay, Seed: 1, Resources: resource.Options{Embedded: true, Dir: root},
			Play: start, Settings: store, AudioBackend: "null"}, host: Host{Presentation: screen}}, false)
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	text := func(file string) string { got, _ := os.ReadFile(file); return string(got) }
	keys := func(a *App, pastes ...string) { // its player's, each taken in an input tick of its own
		for _, paste := range pastes {
			a.takeEvent(terminal.Event{Type: terminal.EventPaste, Text: paste})
			a.persistPlay()
		}
	}
	for _, row := range []struct {
		name, doc string // the file the run starts with, none where ""
		play      func(t *testing.T, store *paths.SettingsStore, file string)
		want      string // what the file holds after, a line of it where doc is ""
	}{
		{"a store another writer holds at the first save", "[play]\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			const wait = 200 * time.Millisecond
			_, store, err := paths.LoadSettings("", config.FileStore{Path: file, Mode: 0o644, LockWait: wait})
			if err != nil {
				t.Fatal(err)
			}
			unlock, err := config.FileStore{Path: file}.Lock()
			if err != nil {
				t.Fatal(err)
			}
			a := headless(t, store, start)
			a.ctx.MaxFPS.Store(24)
			begun := time.Now()
			a.persistPlay() // as an input tick does: no wait for the store
			if held := time.Since(begun); held > wait/4 {
				t.Fatalf("a held store held the input tick %v", held)
			}
			begun = time.Now()
			store.Flush() // as a run's end waits, no longer than the store waits for its lock
			if held := time.Since(begun); held > wait+wait/2 {
				t.Fatalf("a held store held the run's end %v", held)
			}
			time.Sleep(wait) // past its first try's last look, which finds it busy
			unlock()
			waitUntil(t, func() bool { return strings.Contains(text(file), "max_fps") }, "the change written")
			if err := store.Unsaved(); err != nil {
				t.Fatalf("a held store said: %v", err)
			}
		}, "[play]\nmax_fps = 24\n"},
		{"a run's end, another writer holding the store a moment", "[play]\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			unlock, err := config.FileStore{Path: file}.Lock()
			if err != nil {
				t.Fatal(err)
			}
			a, err := NewHeadless(Config{Seed: 1, Width: 120, Height: 40, Resources: resource.Options{Embedded: true},
				Play: start, Settings: store})
			if err != nil {
				t.Fatal(err)
			}
			a.ctx.MaxFPS.Store(24)
			a.persistPlay()
			time.AfterFunc(100*time.Millisecond, unlock)
			a.Close()
		}, "[play]\nmax_fps = 24\n"},
		{"a change made while the last is written", "[play]\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			slow := &slowOnce{FileStore: config.FileStore{Path: file, Mode: 0o644}, in: make(chan struct{}), out: make(chan struct{})}
			_, store, err := paths.LoadSettings("", slow)
			if err != nil {
				t.Fatal(err)
			}
			a := headless(t, store, start)
			a.ctx.MaxFPS.Store(24)
			a.persistPlay()
			<-slow.in
			a.ctx.MaxFPS.Store(30)
			a.persistPlay()
			close(slow.out)
			store.Flush()
		}, "[play]\nmax_fps = 30\n"},
		{"a run that ends before its next input tick", "", func(t *testing.T, store *paths.SettingsStore, file string) {
			if next := typed(t, store, ":fps 24\r:n other\r"); next == nil || next.Scenario != "other" || next.Play.MaxFPS != 24 {
				t.Fatalf("the run was replaced by %+v", next)
			}
		}, "\nmax_fps = 24\n"},
		{"a value the player left alone", "[play]\nsfx = true # mine\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			muted := start
			muted.Sfx = false // as -mute starts one run
			a := headless(t, store, muted)
			a.ctx.MaxFPS.Store(24)
			a.persistPlay()
			store.Flush()
		}, "[play]\nsfx = true # mine\nmax_fps = 24\n"},
		{"a pin and a purge", "[play]\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			a := headless(t, store, start)
			ctx := a.ctx
			keys(a, ":auto weapon off\r:auto special off\r:free off\r", ":new!\r")
			ctx.ToggleOverlayPin("fps")
			a.persistPlay()
			store.Flush()
			if want := "[play]\nauto_special = false\nauto_weapon = false\nfollow_mouse = false\n"; ctx.AutoFire.Load() != engine.AutoFireBoth ||
				!ctx.MouseFreeMode.Load() || !ctx.OverlayHUD.Load() || text(file) != want {
				t.Fatalf("the run left auto-fire %d, the free mouse %v, the HUD %v, writing:\n%s", ctx.AutoFire.Load(),
					ctx.MouseFreeMode.Load(), ctx.OverlayHUD.Load(), text(file))
			}
			keys(a, ":hud off\r")
			viewer := &player{a: a, interval: parameter.GameUpdateInterval, scale: engine.ScaleNormal} // a watched run's
			pinned := pasteKeys(":d prof on\r", viewer.key) && ctx.OverlayHUD.Load()
			if store.Flush(); !pinned || !strings.HasSuffix(text(file), "hud = false\n") {
				t.Fatalf("the viewer's :d prof on pinned %v, writing:\n%s", pinned, text(file))
			}
			if !pasteKeys(":hud on\r", viewer.key) { // as its pin left it, chosen
				t.Fatal("the viewer quit")
			}
			store.Flush()
		}, "[play]\nauto_special = false\nauto_weapon = false\nfollow_mouse = false\nhud = true\n"},
		{"a choice a purge or a pin had made already", "[play]\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			keys(headless(t, store, start), ":auto weapon off\r", ":new!\r", ":auto weapon on\r", ":d prof on\r", ":hud on\r")
			store.Flush()
		}, "[play]\nauto_weapon = true\nhud = true\n"},
		{"a choice and a pin in one paste", "[play]\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			keys(headless(t, store, start), ":hud on\r:d prof on\r")
			store.Flush()
		}, "[play]\nhud = true\n"},
		{"a failure that stays, said once", "[play]\n", func(t *testing.T, store *paths.SettingsStore, file string) {
			a := headless(t, store, start)
			step := func(change func()) {
				change()
				a.persistPlay()
				store.Flush()
				a.persistCell() // where a presenting loop says what the save goroutine could not write
			}
			if err := os.Chmod(file, 0o444); err != nil {
				t.Fatal(err)
			}
			step(func() { a.ctx.MaxFPS.Store(24) })
			step(func() { a.world.SetCameraEdge(25) })
			if err := errors.Join(os.Chmod(file, 0o644), os.WriteFile(file, []byte("[play]\nhud = 3\n"), 0o644)); err != nil {
				t.Fatal(err)
			}
			step(func() { a.ctx.Takeover.Store(true) })
			if err := os.WriteFile(file, []byte("[play]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			store.Flush() // as a run's end does, a write that failed tried again
			lines, _ := a.ctx.ConsoleLines(nil)
			var said []string
			for _, line := range lines {
				for range line.Count {
					if strings.HasPrefix(line.Text, "Settings not saved") {
						said = append(said, line.Text)
					}
				}
			}
			if lead := "Settings not saved: " + file + ": "; len(said) != 2 || !strings.HasPrefix(said[0], lead) ||
				strings.Count(said[0], file) != 1 || said[1] != lead+"play.hud, line 2: takes true or false" {
				t.Fatalf("said %q; want two lines, each naming the file once, then why", said)
			}
		}, "[play]\ncamera_edge = 25\nmax_fps = 24\ntakeover = true\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), paths.SettingsFile)
			if row.doc != "" {
				if err := os.WriteFile(file, []byte(row.doc), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			row.play(t, settingsAt(t, file), file)
			if got := text(file); row.doc == "" && !strings.Contains(got, row.want) || row.doc != "" && got != row.want {
				t.Fatalf("the file holds:\n%s\nwant:\n%s", got, row.want)
			}
		})
	}
}

// slowOnce is a file store whose first write waits until out closes, in closed as it starts
type slowOnce struct {
	config.FileStore
	in, out chan struct{}
	once    sync.Once
}

func (s *slowOnce) Store(data []byte) error {
	s.once.Do(func() { close(s.in); <-s.out })
	return s.FileStore.Store(data)
}

// settingsAt is the settings a run writes to the vif.toml at file, as a run that
// read it would
func settingsAt(t *testing.T, file string) *paths.SettingsStore {
	t.Helper()
	_, store, err := paths.LoadSettings("", config.FileStore{Path: file, Mode: 0o644})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// TestEveryHostTakesItsStoresFromTheSettings: a terminal's and Android's run take
// [play], where a change to it goes, the mixer's period, the frame cap in tmux and
// the files [paths] names, foreign where the file is not the player's own, alike,
// removing nothing; sign-ins past the process, refused with no home; places and the
// doors beside them only while [session] keeps them, a dedicated host none.
func TestEveryHostTakesItsStoresFromTheSettings(t *testing.T) {
	if !paths.ExternalFiles() {
		t.Skip("a page keeps its own")
	}
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("HOME", t.TempDir())
	old := filepath.Join(state, paths.AppDirName, "places.json") // what the start's write removes
	if err := errors.Join(os.MkdirAll(filepath.Dir(old), 0o700), os.WriteFile(old, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	var s paths.Settings
	s.Play, s.Audio.BufferMs, s.Paths.Keymap = paths.DefaultPlay(), 20, "vim"
	s.Play.HUD = !s.Play.HUD
	own := settingsAt(t, filepath.Join(t.TempDir(), paths.SettingsFile))
	for _, tt := range []struct {
		name   string
		mode   Mode
		store  *paths.SettingsStore
		resume bool
		places bool
	}{
		{"a run keeping its places", ModePlay, own, true, true},
		{"a run keeping none", ModePlay, own, false, false},
		{"a dedicated host", ModeServer, own, true, false},
		{"a run reading another's file", ModePlay, &paths.SettingsStore{}, true, true},
	} {
		s.Session.ResumeAfterRestart = tt.resume
		cfg := Config{Mode: tt.mode}
		ApplySettings(&cfg, s, tt.store)
		if cfg.Play != s.Play || cfg.Settings != tt.store || cfg.AudioBuffer != 20*time.Millisecond || !cfg.NoTmuxFrameCap ||
			cfg.Resources.Keymap != "vim" || cfg.Resources.ForeignKeymap == tt.store.Own || cfg.Membership.SignInStore == nil ||
			(cfg.Membership.PlaceStore != nil) != tt.places || (cfg.Membership.DoorStore != nil) != tt.places {
			t.Errorf("%s: play %v, settings %v, buffer %v, no tmux cap %v, keymap %q foreign %v, sign-ins %v, places %v, doors %v",
				tt.name, cfg.Play == s.Play, cfg.Settings == tt.store, cfg.AudioBuffer, cfg.NoTmuxFrameCap, cfg.Resources.Keymap,
				cfg.Resources.ForeignKeymap, cfg.Membership.SignInStore, cfg.Membership.PlaceStore, cfg.Membership.DoorStore)
		}
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("building a run's stores, before its invocation is validated, removed %s: %v", old, err)
	}
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "")
	var cfg Config
	ApplySettings(&cfg, s, own)
	if store := cfg.Membership.SignInStore; store == nil {
		t.Error("with no home a sign-in is kept for the run, saying nothing")
	} else if err := store.Update(func([]byte) ([]byte, error) { return nil, nil }); err == nil || err.Error() != "no home directory to keep it in" {
		t.Errorf("with no home a sign-in is refused its file with %v", err)
	}
}
