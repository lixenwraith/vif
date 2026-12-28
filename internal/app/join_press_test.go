package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// pressPresentation is a screen with a keyboard: what a test sends on events is what
// its player pressed.
type pressPresentation struct {
	framePresentation
	events chan terminal.Event
}

func (p *pressPresentation) Events() <-chan terminal.Event { return p.events }

// press is the key a player reaches for to join.
var press = terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'j'}

// waitingJoiner builds the run its player's join opens, as Loop finds it: prepared on
// its session, its world built and checked, waiting for their press, with bots to
// seat once it is in.
func waitingJoiner(t *testing.T, addr string, bots ...string) (*App, *pressPresentation) {
	t.Helper()
	cfg := joinerConfig(addr, true, bots...)
	guest, err := newSessionApp(cfg)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	t.Cleanup(guest.Close)
	if guest.membership.HoldsPlace() || guest.membership.LocalParticipant() != 0 {
		t.Fatalf("a join waiting for its press is seated as participant %d", guest.membership.LocalParticipant())
	}
	return guest, cfg.host.Presentation.(*pressPresentation)
}

// joinerConfig is the run a player's join of addr opens on a screen with a keyboard,
// waiting for their press or not.
func joinerConfig(addr string, press bool, bots ...string) runConfig {
	screen := &pressPresentation{framePresentation: framePresentation{w: 120, h: 40}, events: make(chan terminal.Event, 1)}
	return runConfig{Config: Config{Mode: ModePlay, Membership: Membership{JoinAddress: addr, Bots: bots},
		Resources: resource.Options{Embedded: true}}, host: Host{Presentation: screen},
		wiring: wiring{membership: membership.Wiring{JoinPress: press}}}
}

// hostingRun is a run with a player that opened its session to cap participants,
// ticking until the test is done with it.
func hostingRun(t *testing.T, seed uint64, cap int) *App {
	t.Helper()
	host := mustHeadless(t, seed, 120, 40)
	t.Cleanup(host.Close)
	host.cfg.Membership.Participants = cap
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatalf("begin hosting: %v", err)
	}
	t.Cleanup(tickInBackground(host))
	return host
}

// TestAJoinWaitingForItsPressHoldsNoPlace: a join its player started holds nothing in
// its session until the press, so a dial that seats at once takes the session's last
// place first, and the press is refused as a full session's dial would be. A place
// assigned at the dial would have been held for a player who might never come.
func TestAJoinWaitingForItsPressHoldsNoPlace(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3031
	host := hostingRun(t, seed, 2)
	waiting, screen := waitingJoiner(t, host.HostAddr())
	if n := host.membership.GuestCount(); n != 0 {
		t.Fatalf("the host holds %d guest(s) for a join that has not pressed", n)
	}

	mustSocketJoiner(t, host.HostAddr(), seed, 120, 40)
	gate := pressGate(waiting, screen)
	gate.refused(t, "session is full", "the press into a session filled meanwhile")
	if next, err := gate.quit(t); next != nil || waiting.membership.HoldsPlace() {
		t.Fatalf("the refused press was answered %v, %v at its quit, its run seated %t", next, err, waiting.membership.HoldsPlace())
	}
}

// TestAPressRefusedAsAnotherRunsPlaceStandsAtTheGate: a press under the key of a place
// another run of its player's plays in, as a build without place locks proves it, is
// refused at once, that run kept on its link, and no retry of it dials; the gate stands
// with why, takes the next press, refused the same, and a quit.
func TestAPressRefusedAsAnotherRunsPlaceStandsAtTheGate(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3035
	host := hostingRun(t, seed, 0)
	user := &keptPlaces{}
	playing, _ := mustSocketJoiner(t, host.HostAddr(), seed, 120, 40, func(c *Config) { c.Membership.PlaceStore = user })
	id, _ := arrival(t, host, playing)
	waiting, screen := waitingJoinerOn(t, host.HostAddr(), user.older())

	gate := pressGate(waiting, screen)
	for _, what := range []string{"a press under a key another run plays in", "the press after it"} {
		gate.refused(t, "in use by another of their runs", what)
		if !portOf(t, host).Connected(uint32(id)) || waiting.membership.HoldsPlace() {
			t.Fatalf("after %s the run playing there is linked %t, the pressing run seated %t; want it linked, nobody seated",
				what, portOf(t, host).Connected(uint32(id)), waiting.membership.HoldsPlace())
		}
		waiting.ctx.SetStatusMessage("", parameter.StatusNotice)
		screen.events <- press
	}
	if next, err := gate.quit(t); next != nil || !errors.Is(err, membership.ErrSessionSignaled) {
		t.Fatalf("the quit at a standing gate was answered %v, %v; want the run's end", next, err)
	}
}

// TestAPressRefusedForAMomentBacksOffInsideTheJoinBudget: a press whose place another
// dial of its player's is taking back is refused for a moment and dials again after a
// second, then two, so the few seconds that dial holds the place cost its address as
// many dials, inside its join budget, and it takes the place once that dial is gone.
func TestAPressRefusedForAMomentBacksOffInsideTheJoinBudget(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3036
	host := hostingRun(t, seed, 0)
	user := &keptPlaces{}
	left, port := mustSocketJoiner(t, host.HostAddr(), seed, 120, 40, func(c *Config) { c.Membership.PlaceStore = user })
	id, slot := arrival(t, host, left)
	key := user.key(t)
	_ = port.Close()
	left.Close()
	user.end()
	waitUntil(t, func() bool { return wraithIn(host, slot) }, "the player's departure")
	taking, _ := dialSession(t, host.HostAddr(), key) // seated, its world building
	waiting, screen := waitingJoinerOn(t, host.HostAddr(), user.process())

	gate := pressGate(waiting, screen)
	time.Sleep(2 * parameter.SessionRedialBackoff) // [wall] the other dial holding the place
	_ = taking.Close()
	if next, err := gate.answer(t); next != nil || err != nil || waiting.membership.LocalParticipant() != uint32(id) {
		t.Fatalf("the press was answered %v, %v, seated as %d; want participant %d's place",
			next, err, waiting.membership.LocalParticipant(), id)
	}
}

// waitingJoinerOn is waitingJoiner for a player whose places store keeps.
func waitingJoinerOn(t *testing.T, addr string, store *keptPlaces) (*App, *pressPresentation) {
	t.Helper()
	cfg := joinerConfig(addr, true)
	cfg.Membership.PlaceStore = store
	waiting, err := newSessionApp(cfg)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	t.Cleanup(waiting.Close)
	return waiting, cfg.host.Presentation.(*pressPresentation)
}

// gateRun is a waiting join's gate running on a goroutine of its own, pressed at once.
type gateRun struct {
	run     *App
	signals chan os.Signal
	ended   chan gateEnd
}

type gateEnd struct {
	next *restartRequest
	err  error
}

func pressGate(run *App, screen *pressPresentation, key ...rune) *gateRun {
	g := &gateRun{run: run, signals: make(chan os.Signal, 1), ended: make(chan gateEnd, 1)}
	go func() {
		next, err := run.awaitJoinPress(g.signals)
		g.ended <- gateEnd{next, err}
	}()
	pressed := press
	if len(key) > 0 {
		pressed.Rune = key[0]
	}
	screen.events <- pressed
	return g
}

// leftPlace is a place a run of a user's left in a session: who waits there, on
// which slot.
type leftPlace struct {
	id   link.PeerID
	slot uint8
}

// leavePlaces has n runs of user join host's session together and then end, each
// leaving its place to a Wraith; the places come back lowest slot first.
func leavePlaces(t *testing.T, host *App, seed uint64, user *keptPlaces, n int) []leftPlace {
	t.Helper()
	left := make([]leftPlace, n)
	ends := make([]func(), n)
	for i := range left {
		process := user.process()
		guest, port := mustSocketJoiner(t, host.HostAddr(), seed, 120, 40, func(c *Config) { c.Membership.PlaceStore = process })
		left[i].id, left[i].slot = arrival(t, host, guest)
		ends[i] = func() {
			_ = port.Close()
			guest.Close()
			process.end()
		}
	}
	for i, end := range ends {
		end()
		waitUntil(t, func() bool { return wraithIn(host, left[i].slot) }, "a run that ended waiting as a Wraith")
	}
	slices.SortFunc(left, func(a, b leftPlace) int { return int(a.slot) - int(b.slot) })
	return left
}

// TestAPressAtTheGateChoosesAmongTheKeptPlaces: with two places of its user's waiting
// in the session the gate asks which, by their slots, and the press of a slot's digit
// seats the run in that place, where any other key takes the first.
func TestAPressAtTheGateChoosesAmongTheKeptPlaces(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3041
	host := hostingRun(t, seed, 4)
	user := &keptPlaces{}
	left := leavePlaces(t, host, seed, user, 2)
	waiting, screen := waitingJoinerOn(t, host.HostAddr(), user.process())
	want := fmt.Sprintf("Press %X or %X to rejoin %s on that slot",
		left[0].slot, left[1].slot, link.Shown(waiting.cfg.Membership.JoinAddress))
	if got := waiting.joinPrompt(); got != want {
		t.Fatalf("the gate asks %q, want %q", got, want)
	}
	gate := pressGate(waiting, screen, rune(fmt.Sprintf("%x", left[1].slot)[0]))
	if next, err := gate.answer(t); next != nil || err != nil {
		t.Fatalf("the press of a kept slot was answered %v, %v", next, err)
	}
	if got := link.PeerID(waiting.membership.LocalParticipant()); got != left[1].id {
		t.Fatalf("the press of slot %X seated participant %d, want %d, who waited there", left[1].slot, got, left[1].id)
	}
}

// TestAPlaceKeptAtAnotherHostIsItsPlayersToAskFor: a join that reaches the session at
// another host's name than its user's place was kept under shows that door no key of
// it: the gate waits though the start wait is off, says the slot and where the place
// was kept, and the press of its digit seats the run back there, any other key anew.
func TestAPlaceKeptAtAnotherHostIsItsPlayersToAskFor(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3045
	for _, back := range []bool{false, true} {
		host := hostingRun(t, seed, 4)
		user := &keptPlaces{}
		left := leavePlaces(t, host, seed, user, 1)[0]
		at := strings.Replace(host.HostAddr(), "127.0.0.1", "localhost", 1)
		cfg := joinerConfig(at, true)
		cfg.Membership.PlaceStore, cfg.Play = user.process(), paths.DefaultPlay()
		cfg.Play.Wait = false
		waiting, err := newSessionApp(cfg)
		if err != nil {
			t.Fatalf("join: %v", err)
		}
		t.Cleanup(waiting.Close)
		want := fmt.Sprintf("Click or press a key to join %s; %X takes back your place from %s", at, left.slot, host.HostAddr())
		if got := waiting.joinPrompt(); got != want {
			t.Fatalf("the gate asks %q, want %q", got, want)
		}
		key := press.Rune
		if back {
			key = rune(fmt.Sprintf("%x", left.slot)[0])
		}
		if next, err := pressGate(waiting, cfg.host.Presentation.(*pressPresentation), key).answer(t); next != nil || err != nil {
			t.Fatalf("the press of %q was answered %v, %v", key, next, err)
		}
		if got := link.PeerID(waiting.membership.LocalParticipant()); (got == left.id) != back {
			t.Fatalf("the press of %q seated participant %d, the place kept was %d's; want it taken back %t", key, got, left.id, back)
		}
	}
}

// identityGate is a join of host's session waiting behind the start screen, its user
// having left one place there, with the gate running and nothing pressed yet.
func identityGate(t *testing.T, seed uint64) (host, waiting *App, screen *pressPresentation, gate *gateRun, left leftPlace, user *keptPlaces) {
	t.Helper()
	host = hostingRun(t, seed, 3)
	user = &keptPlaces{}
	left = leavePlaces(t, host, seed, user, 1)[0]
	cfg := joinerConfig(host.HostAddr(), true)
	cfg.Membership.PlaceStore = user.process()
	waiting, err := newSessionApp(cfg)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	t.Cleanup(waiting.Close)
	want := fmt.Sprintf("Click or press a key to rejoin %s on slot %X", link.Shown(waiting.cfg.Membership.JoinAddress), left.slot)
	if got := waiting.joinPrompt(); got != want {
		t.Fatalf("the gate asks %q, want %q", got, want)
	}
	gate = &gateRun{run: waiting, signals: make(chan os.Signal, 1), ended: make(chan gateEnd, 1)}
	go func() {
		next, err := waiting.awaitJoinPress(gate.signals)
		gate.ended <- gateEnd{next, err}
	}()
	waitUntil(t, waiting.gate.Load, "the gate standing")
	return host, waiting, cfg.host.Presentation.(*pressPresentation), gate, left, user
}

// stands sends the gate an event and fails if that seats or ends the join.
func (g *gateRun) stands(t *testing.T, screen *pressPresentation, ev terminal.Event, what string) {
	t.Helper()
	screen.events <- ev
	select {
	case e := <-g.ended:
		t.Fatalf("%s ended the gate, answered %v, %v; want it standing", what, e.next, e.err)
	case <-time.After(300 * time.Millisecond): // [wall] long enough for a seat to have been taken
	}
}

func keyOf(k terminal.Key, r rune) terminal.Event {
	return terminal.Event{Type: terminal.EventKey, Key: k, Rune: r}
}

// TestAJoinWaitsBehindTheStartScreen: a join its player started on a run that is not
// the launch waits for its press behind the start screen, its button asking, and
// under it what the session plays and how many play it and where its scenario came
// from; once pressed the screen stands without its button, the status line saying
// what the join is at, until the session's world is in.
func TestAJoinWaitsBehindTheStartScreen(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	root := t.TempDir()
	writeScenario(t, root, "duel", "The session's duel.")
	host, err := NewHeadless(Config{Seed: 0x3048, Width: 120, Height: 40, Resources: resource.Options{Dir: root, Scenario: "duel"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatalf("begin hosting: %v", err)
	}
	t.Cleanup(tickInBackground(host))
	served, err := resource.LoadScenario(host.cfg.Resources)
	if err != nil {
		t.Fatal(err)
	}

	waiting, screen := waitingJoiner(t, host.HostAddr()) // its own scenario is the embedded one
	if waiting.cfg.wiring.startScreen {
		t.Fatal("the join is the launch's, whose start screen was drawn before")
	}
	gate := &gateRun{run: waiting, signals: make(chan os.Signal, 1), ended: make(chan gateEnd, 1)}
	go func() {
		next, err := waiting.awaitJoinPress(gate.signals)
		gate.ended <- gateEnd{next, err}
	}()
	waitUntil(t, func() bool { return screen.drawn.Load() > 0 }, "the gate drawn")
	const w = 120
	row := func(frame []terminal.Cell, y int) string {
		var text strings.Builder
		for _, c := range frame[y*w : (y+1)*w] {
			text.WriteRune(max(c.Rune, ' '))
		}
		return strings.TrimSpace(text.String())
	}
	lay := waiting.startLayout()
	ask := screen.frames[len(screen.frames)-1]
	came := fmt.Sprintf("Scenario duel came from the host: %d files, ", served.Files())
	if lay.Mark.Empty() || row(ask, lay.Button.Y0+1) != waiting.joinPrompt() || row(ask, lay.Steps.Y0) != "duel · 1 playing" ||
		!strings.HasPrefix(row(ask, lay.Steps.Y0+1), came) {
		t.Fatalf("the gate's start screen reads %q on its button, %q and %q under it; want %q, then %q and %q...",
			row(ask, lay.Button.Y0+1), row(ask, lay.Steps.Y0), row(ask, lay.Steps.Y0+1), waiting.joinPrompt(), "duel · 1 playing", came)
	}

	screen.events <- press
	if next, err := gate.answer(t); next != nil || err != nil {
		t.Fatalf("the press was answered %v, %v", next, err)
	}
	pressed := screen.frames[len(screen.frames)-1]
	if row(pressed, lay.Button.Y0+1) != "" || row(pressed, lay.Steps.Y0) != "duel · 1 playing" ||
		!strings.Contains(row(pressed, 39), "Joining "+link.Shown(host.HostAddr())) {
		t.Fatalf("once pressed the screen reads %q on its button, %q under it and %q on its status line; want no button, the session, joining",
			row(pressed, lay.Button.Y0+1), row(pressed, lay.Steps.Y0), row(pressed, 39))
	}
}

// TestTheIdentityButtonAsksBeforeItResets: with a place of its user's waiting, a join's
// start screen offers to reset its identity, by the button's key; the window that
// opens takes Escape as no, nothing changed, and the press after it comes back to the
// place, N being a press like any other.
func TestTheIdentityButtonAsksBeforeItResets(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	_, waiting, screen, gate, left, _ := identityGate(t, 0x3042)
	gate.stands(t, screen, keyOf(terminal.KeyRune, parameter.StartIdentityKey), "the identity button's key")
	gate.stands(t, screen, keyOf(terminal.KeyRune, 'j'), "a key under the window")
	gate.stands(t, screen, keyOf(terminal.KeyEscape, 0), "Escape in the window")
	screen.events <- keyOf(terminal.KeyRune, 'n')
	if next, err := gate.answer(t); next != nil || err != nil {
		t.Fatalf("the press of N was answered %v, %v", next, err)
	}
	if got := link.PeerID(waiting.membership.LocalParticipant()); got != left.id {
		t.Fatalf("the press after a reset declined seated participant %d, want %d back in its place", got, left.id)
	}
}

// TestAResetIdentityJoinsInAPlaceOfItsOwn: the identity button's click opens its
// window and Enter there gives the kept place up; the gate then asks for a join under
// a new identity and offers no reset, and its press seats the run in a place of its
// own, the one left losing its Wraith and the user keeping it no longer.
func TestAResetIdentityJoinsInAPlaceOfItsOwn(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	host, waiting, screen, gate, left, user := identityGate(t, 0x3043)
	old := user.key(t)
	button := waiting.startLayout().Identity
	if button.Empty() {
		t.Fatal("the start screen of a join with a place kept has no identity button")
	}
	click := terminal.Event{Type: terminal.EventMouse, MouseAction: terminal.MouseActionPress, MouseBtn: terminal.MouseBtnLeft,
		MouseX: button.X0 + button.Width()/2, MouseY: button.Y0 + 1}
	gate.stands(t, screen, click, "a click on the identity button")
	gate.stands(t, screen, keyOf(terminal.KeyEnter, 0), "Enter in the window")
	// An idle gate orders nothing: its state is read under the world lock its reset took
	var got string
	waiting.World().RunSafe(func() { got = waiting.joinPrompt() })
	if want := "under a new identity"; !strings.Contains(got, want) || !waiting.startLayout().Identity.Empty() {
		t.Fatalf("after its reset the gate asks %q, its button still there %t; want %q and no button",
			got, !waiting.startLayout().Identity.Empty(), want)
	}
	// With nothing left to reset the button's key is a press like any other
	screen.events <- keyOf(terminal.KeyRune, parameter.StartIdentityKey)
	if next, err := gate.answer(t); next != nil || err != nil {
		t.Fatalf("the press after a reset was answered %v, %v", next, err)
	}
	if got := link.PeerID(waiting.membership.LocalParticipant()); got == 0 || got == left.id {
		t.Fatalf("a new identity was seated as participant %d; the place given up was %d's", got, left.id)
	}
	waitUntil(t, func() bool { return !wraithIn(host, left.slot) }, "the place given up losing its Wraith")
	u := user.users()
	u.mu.Lock()
	defer u.mu.Unlock()
	for name, doc := range u.docs {
		var kept struct {
			Key network.Key `json:"key"`
		}
		if json.Unmarshal(doc, &kept) == nil && kept.Key.ID() == old.ID() {
			t.Fatalf("the user still keeps the place it gave up, as %s", name)
		}
	}
}

// TestANewIdentityGivesUpEveryPlaceKept: with two places of its user's waiting in the
// session, a join that takes a new identity is seated in neither, both lose their
// Wraith and the user keeps one place there, the new one, which names the link joined.
func TestANewIdentityGivesUpEveryPlaceKept(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3044
	host := hostingRun(t, seed, 4)
	user := &keptPlaces{}
	left := leavePlaces(t, host, seed, user, 2)
	waiting, screen := waitingJoinerOn(t, host.HostAddr(), user.process())
	waiting.cfg.Membership.JoinPlace = JoinPlace{New: true}
	if next, err := pressGate(waiting, screen).answer(t); next != nil || err != nil {
		t.Fatalf("the press was answered %v, %v", next, err)
	}
	seated := link.PeerID(waiting.membership.LocalParticipant())
	if seated == 0 || seated == left[0].id || seated == left[1].id {
		t.Fatalf("a new identity was seated as participant %d; the places given up were %d's and %d's", seated, left[0].id, left[1].id)
	}
	waitUntil(t, func() bool { return !wraithIn(host, left[0].slot) && !wraithIn(host, left[1].slot) },
		"both places given up losing their Wraiths")
	u := user.users()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.docs) != 1 {
		t.Fatalf("the user keeps %d place(s) after its reset, want the new one alone", len(u.docs))
	}
	for name, doc := range u.docs {
		var kept struct {
			Link string `json:"link"`
		}
		if err := json.Unmarshal(doc, &kept); err != nil || kept.Link != waiting.cfg.Membership.JoinAddress {
			t.Fatalf("the place %s names the link %q (%v), want the one joined, %q", name, kept.Link, err, waiting.cfg.Membership.JoinAddress)
		}
	}
}

// refused waits for the gate to say why its press seated nobody, failing if it ends.
func (g *gateRun) refused(t *testing.T, why, what string) {
	t.Helper()
	waitUntil(t, func() bool {
		select {
		case e := <-g.ended:
			t.Fatalf("the gate ended at %s, answered %v, %v; want it standing", what, e.next, e.err)
		default:
		}
		return strings.Contains(g.run.ctx.GetStatusMessage(), why)
	}, what+" refused: "+why)
}

// answer is what the gate ended with, a socket deadline away.
func (g *gateRun) answer(t *testing.T) (*restartRequest, error) {
	t.Helper()
	select {
	case e := <-g.ended:
		return e.next, e.err
	case <-time.After(socketWait): // [wall] a link bound
		t.Fatalf("the gate did not end within %s; it reads %q", socketWait, g.run.ctx.GetStatusMessage())
		return nil, nil
	}
}

// quit ends a standing gate as a signal does.
func (g *gateRun) quit(t *testing.T) (*restartRequest, error) {
	t.Helper()
	g.signals <- os.Interrupt
	return g.answer(t)
}

// TestALatePressDialsAgainIntoTheSameGame: the host keeps a prepared join's handshake
// for its ready period and no longer, holding nothing for it meanwhile. A press after
// that dials again and seats the world this run already built, which the gate then
// admits as any joiner's.
func TestALatePressDialsAgainIntoTheSameGame(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	host := mustHeadless(t, 0x3032, 120, 40)
	t.Cleanup(host.Close)
	host.cfg.wiring.membership.ReadyPeriod = refusedPause // a person's is half a minute
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatalf("begin hosting: %v", err)
	}
	t.Cleanup(tickInBackground(host))
	guest, screen := waitingJoiner(t, host.HostAddr())
	world := guest.World()

	time.Sleep(2 * refusedPause) // [wall] the player away past the ready period
	if n := host.membership.GuestCount(); n != 0 {
		t.Fatalf("the host holds %d guest(s) for a join whose ready period ran out", n)
	}
	screen.events <- press
	if next, err := guest.awaitJoinPress(nil); next != nil || err != nil {
		t.Fatalf("a late press was answered %v, %v; want a seat", next, err)
	}
	if !guest.membership.HoldsPlace() || guest.World() != world {
		t.Fatal("a late press did not seat the run it came to, on the world it built")
	}
	id := guest.membership.LocalParticipant()
	if id == 0 {
		t.Fatal("the seated run is no participant")
	}
	if err := guest.membership.StartJoinSession(nil); err != nil {
		t.Fatalf("join gate: %v", err)
	}
	// The host links the participant its offer assigned, so a run that took another
	// identity than its offer's is not the one linked.
	if linked := portOf(t, host).Connected(id); !linked || host.membership.GuestCount() != 1 {
		t.Fatalf("after its gate the host holds %d guest(s), linked to participant %d %v", host.membership.GuestCount(), id, linked)
	}
}

// TestAPressIntoAGameItsSessionReplacedJoinsTheNewOne: a press that finds its session
// playing another game than the one this run built gives back the place its seat was
// assigned, and the run that follows joins that game seated at once, the press taken,
// with the bots this run was to seat.
func TestAPressIntoAGameItsSessionReplacedJoinsTheNewOne(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	host := hostingRun(t, 0x3034, 0)
	guest, screen := waitingJoiner(t, host.HostAddr(), "default")
	// The session's next game, crossing at the playout lead while this run waits.
	was := host.JoinAnchor().Anchor.Session
	host.World().RunSafe(func() { mode.ExecuteCommand(host.Context(), "n") })
	waitUntil(t, func() bool { return host.JoinAnchor().Anchor.Session != was }, "the host's next game")

	screen.events <- press
	next, err := guest.awaitJoinPress(nil)
	if err != nil || next == nil || !next.Rejoin || next.Press || !slices.Equal(next.Bots, []string{"default"}) {
		t.Fatalf("a press into a replaced game was answered %+v, %v; want a rejoin, pressed, with its bot", next, err)
	}
	if guest.membership.HoldsPlace() {
		t.Fatal("a press into a replaced game seated its run")
	}
	deadline := time.Now().Add(parameter.NetworkJoinReadyTimeout) // [wall] the host's handshake ends off this goroutine
	for host.membership.GuestCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(refusedPause) // [wall]
	}
	if n := host.membership.GuestCount(); n != 0 {
		t.Fatalf("the host holds %d guest(s) for a seat its joiner turned down", n)
	}
}

// TestAPlaceAPressNamedIsAskedForInTheNextGame: the slot a press named, of the places of
// its user's that wait, is what the run that follows asks for where that press found its
// session playing another game.
func TestAPlaceAPressNamedIsAskedForInTheNextGame(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3042
	host := hostingRun(t, seed, 4)
	user := &keptPlaces{}
	left := leavePlaces(t, host, seed, user, 2)
	waiting, screen := waitingJoinerOn(t, host.HostAddr(), user.process())
	was := host.JoinAnchor().Anchor.Session
	host.World().RunSafe(func() { mode.ExecuteCommand(host.Context(), "n") })
	waitUntil(t, func() bool { return host.JoinAnchor().Anchor.Session != was }, "the host's next game")
	next, err := pressGate(waiting, screen, rune(fmt.Sprintf("%x", left[1].slot)[0])).answer(t)
	if err != nil || next == nil {
		t.Fatalf("a press into a replaced game was answered %+v, %v; want a rejoin", next, err)
	}
	if again, _ := waiting.cfg.restarted(next); again.Membership.JoinPlace != (JoinPlace{Named: true, Slot: left[1].slot}) {
		t.Fatalf("the run that follows asks for %+v; want the place on slot %X", again.Membership.JoinPlace, left[1].slot)
	}
}

// TestANewGameLandingInAGateJoinsTheNewOne: a game that starts inside a join's start
// gate is not the one its run was built on. The host refuses the gate it landed in
// at once, the gate waiting behind hands over the new game, which its run reads as
// that, and the run that follows joins the new game seated, with this one's bots and
// the passphrase it shows.
func TestANewGameLandingInAGateJoinsTheNewOne(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	host := mustHeadless(t, 0x3035, 120, 40)
	t.Cleanup(host.Close)
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatalf("begin hosting: %v", err)
	}
	host.Tick(60) // an older game than the ticks its next one is given below
	// The host stands still: the first gate waits for its lead, the second behind it.
	first, offered := dialSession(t, host.HostAddr())
	if err := first.Complete(nil, network.JoinerReport{Width: 120, Height: 40, Identity: offered.Identity}); err != nil {
		t.Fatalf("the first joiner's reply: %v", err)
	}
	waitUntil(t, func() bool { return portOf(t, host).Connected(uint32(offered.Assigned)) }, "the first joiner in its gate")
	joiner := joinerConfig(host.HostAddr(), false, "default")
	joiner.Membership.Passphrase = doorPhrase
	guest, err := newSessionApp(joiner)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	leave := sync.OnceFunc(guest.Close)
	t.Cleanup(leave)

	was := host.JoinAnchor().Anchor.Session
	host.World().RunSafe(func() { mode.ExecuteCommand(host.Context(), "n") })
	host.Tick(10)
	if host.JoinAnchor().Anchor.Session == was {
		t.Fatal("the host started no new game")
	}
	refused := make(chan error, 1)
	go func() {
		_, err := first.WaitStart()
		refused <- err
	}()
	select {
	case err := <-refused:
		if !errors.Is(err, membership.ErrSessionMoved) {
			t.Fatalf("the gate a new game landed in ended with %v, want the session moved", err)
		}
	case <-time.After(parameter.NetworkJoinReadyTimeout / 2): // [wall] well short of the gate's own bound
		t.Fatal("the host held the gate its new game landed in for the ended game's lead")
	}

	t.Cleanup(tickInBackground(host))
	next, err := guest.Loop()
	if err != nil || next == nil || !next.Rejoin || next.Press || !slices.Equal(next.Bots, []string{"default"}) || next.Passphrase != doorPhrase ||
		next.PhraseKeys == nil || next.PhraseKeys != guest.cfg.Membership.PhraseKeys {
		t.Fatalf("a gate handing over another game ended its run with %+v, %v; want a rejoin, unpressed, with its bot, its passphrase and the keys kept of it", next, err)
	}
	leave()
	again, _ := guest.cfg.restarted(next)
	back, err := openRun(again, true)
	if err != nil {
		t.Fatalf("the run that follows: %v", err)
	}
	t.Cleanup(back.Close)
	if err := back.membership.StartJoinSession(nil); err != nil {
		t.Fatalf("the following run's gate: %v", err)
	}
	id := back.membership.LocalParticipant()
	waitUntil(t, func() bool { return portOf(t, host).Connected(id) && host.membership.GuestCount() == 1 },
		"the following run seated alone in the new game")
}

// TestARelayRefusesAGateItsSessionsNewGameOutran: a relay gates on the offer the
// authority gave at the seat, so a new game between that seat and its gate leaves the
// offer naming a game the session has left, and the relay refuses as the host does.
func TestARelayRefusesAGateItsSessionsNewGameOutran(t *testing.T) {
	// Not parallel: this drives real sockets against wall-clock deadlines.
	addr, relayAddr := freeAddress(t), freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr}}, "default", nil)
	waitForCursors(t, host, 3)
	waitListening(t, relayAddr)
	pending, offered := dialSession(t, relayAddr)
	host.World().RunSafe(func() { mode.ExecuteCommand(host.Context(), "n") })
	waitUntil(t, func() bool { return relay.JoinAnchor().Anchor.Session != offered.Anchor.Anchor.Session }, "the relay's next game")
	if err := pending.Complete(nil, network.JoinerReport{Width: 120, Height: 40, Identity: offered.Identity}); err != nil {
		t.Fatalf("the joiner's reply: %v", err)
	}
	if _, err := pending.WaitStart(); !errors.Is(err, membership.ErrSessionMoved) {
		t.Fatalf("the gate of a seat given in the game before ended with %v, want the session moved", err)
	}
	// The refusal ends the gate: no world follows it down the link.
	if _, err := pending.WaitStart(); err == nil {
		t.Fatal("the relay sent a start gate after refusing it")
	}
}

// TestAJoinRefusedForAMomentWaitsLongerBeforeEachDial: a first join dials a refusal
// for a moment again as every loop does (network.Redial), a backoff after the first
// dial and twice that after the second, so a refusal that lasts leaves its address's
// join budget to whoever else is behind it.
func TestAJoinRefusedForAMomentWaitsLongerBeforeEachDial(t *testing.T) {
	// Not parallel: this reads wall-clock gaps between real dials.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	dialed := make(chan time.Time, 8)
	go func() {
		for n := 0; ; n++ {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			dialed <- time.Now() // [wall] a link's pace
			refusal := &network.Refusal{Code: network.RefusalStarting, Reason: "session is starting"}
			if n == 2 {
				refusal = &network.Refusal{Code: network.RefusalEnding, Reason: "session is ending"}
			}
			_, _ = network.ReadSessionRoute(conn)
			network.RefuseJoin(conn, refusal, time.Second)
			_ = conn.Close()
		}
	}()
	if _, err := openRun(joinerConfig(ln.Addr().String(), false), false); !errors.Is(err, &network.Refusal{Code: network.RefusalEnding}) {
		t.Fatalf("the join ended with %v; want the refusal no retry helps", err)
	}
	first, second, third := <-dialed, <-dialed, <-dialed
	if gap := second.Sub(first); gap < parameter.SessionRedialBackoff {
		t.Fatalf("the second dial came %s after the first; want %s at least", gap, parameter.SessionRedialBackoff)
	}
	if gap := third.Sub(second); gap < 2*parameter.SessionRedialBackoff {
		t.Fatalf("the third dial came %s after the second; want %s at least", gap, 2*parameter.SessionRedialBackoff)
	}
}

// TestARetriedOpenDialsAfresh: a :join whose seat is refused for a moment once its
// world is built opens again on a dial of its own, as the dial the run before handed
// over went with the attempt refused on it.
func TestARetriedOpenDialsAfresh(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	// A full session a player left: the seat finds the Wraith giving up its place,
	// and a retry a moment later finds that place free.
	host := awayGuest(t).host
	cfg := joinerConfig(host.HostAddr(), false)
	cfg.Normalize()
	d, err := membership.DialJoin(cfg.Membership, cfg.wiring.membership, cfg, vlog.Default())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	cfg.wiring.dialed = d

	a, err := openRun(cfg, false)
	if err != nil {
		t.Fatalf("a :join refused for a moment at its seat did not open: %v", err)
	}
	t.Cleanup(a.Close)
	if !a.membership.HoldsPlace() || a.membership.LocalParticipant() == 0 {
		t.Fatalf("the reopened run is seated %v as participant %d", a.membership.HoldsPlace(), a.membership.LocalParticipant())
	}
}

// TestARejoinLetsGoOfASlotThatWaitsNoMore: a slot named for a place that has run out is
// refused to the join its player started, and a run brought back to its session with that
// word takes a new place there.
func TestARejoinLetsGoOfASlotThatWaitsNoMore(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	host := hostingRun(t, 0x3043, 4)
	cfg := joinerConfig(host.HostAddr(), false)
	cfg.Membership.JoinPlace = JoinPlace{Named: true, Slot: 9}
	if a, err := openRun(cfg, false); !errors.Is(err, membership.ErrPlaceGone) {
		if a != nil {
			a.Close()
		}
		t.Fatalf("a join naming a slot nobody waits on was answered %v; want it refused", err)
	}
	a, err := openRun(cfg, true)
	if err != nil {
		t.Fatalf("a rejoin naming a slot nobody waits on: %v; want a new place", err)
	}
	t.Cleanup(a.Close)
	if !a.membership.HoldsPlace() {
		t.Fatal("the rejoined run holds no place")
	}
}

// TestAJoinerLandsInAGameWaitingForItsHostsStart: a joiner arriving while its host's
// new game waits for the host's press waits for it too, as that rather than as a
// pause, and starts at the host's press with nothing said.
func TestAJoinerLandsInAGameWaitingForItsHostsStart(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	const seed = 0x3033
	host := mustHeadless(t, seed, 120, 40)
	defer host.Close()
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatalf("begin hosting: %v", err)
	}
	host.Context().WaitStart.Store(true)
	mode.ExecuteCommand(host.Context(), "n")
	host.Settle()
	for range parameter.NetworkBarrierMaxDelayTicks + 4 {
		host.Tick(1) // a session's new game crosses at the playout lead
	}
	if !host.Context().TimeCtl.Holds(engine.HoldStart) {
		t.Fatal("the host's new game does not wait for its press")
	}
	at := host.Position()

	stopTicking := tickInBackground(host)
	guest, _ := mustSocketJoiner(t, host.HostAddr(), seed, 120, 40)
	stopTicking()
	if p := guest.Position(); !guest.Context().TimeCtl.Holds(engine.HoldStart) || p.Run != at.Run || p.Tick != at.Tick {
		t.Fatalf("the joiner waits %v at %+v, want waiting at the host's %+v",
			guest.Context().TimeCtl.Holds(engine.HoldStart), p, at)
	}
	if got := guest.Context().GetStatusMessage(); got == "Paused by the host" {
		t.Fatalf("the joiner of a game waiting to start was told %q", got)
	}
	assertSharedParity(t, host, guest, 0)

	if !startPress(host) {
		t.Fatal("the host's press did not start its game")
	}
	waitForRosterPair(t, host, guest)
	if guest.Context().TimeCtl.Held() || guest.Position().Tick <= at.Tick {
		t.Fatalf("after the host's press the joiner holds %v at tick %d", guest.Context().TimeCtl.Held(), guest.Position().Tick)
	}
	if got := guest.Context().GetStatusMessage(); got == "Resumed by the host" || got == "Paused by the host" {
		t.Fatalf("the joiner was told %q of a start", got)
	}
	settleCorrections(t, host, guest)
	alignTicks(t, host, guest)
	assertSharedParity(t, host, guest, 1)
}

// TestAPreviewRefusesOnlyWhatItsSeatWould: a preview allocates nothing and settles
// nothing a seat would. A full session refuses it at once, with no place to give; a
// full one a player left previews, for a seat to take that place back or have it
// given up, and neither is begun until then.
func TestAPreviewRefusesOnlyWhatItsSeatWould(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	preview := func(addr string, keys ...network.Key) (network.SessionOffer, error) {
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.Keys = keys
		pending, o, err := network.PreviewSession(addr, cfg)
		if err == nil {
			_ = pending.Close()
		}
		return o, err
	}
	full := mustHosting(t, Membership{Participants: 2})
	seated, _ := dialSession(t, full.HostAddr())
	defer seated.Close()
	if _, err := preview(full.HostAddr()); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
		t.Fatalf("a full session previewed a newcomer with %v, want a full session's refusal", err)
	}

	a := awayGuest(t)
	a.stop() // a yield begun is the next tick's to act on
	before := a.host.membership.GuestCount()
	for _, keys := range [][]network.Key{nil, {a.key}} {
		o, err := preview(a.host.HostAddr(), keys...)
		if err != nil || o.ValidatePreview() != nil {
			t.Fatalf("a full session a player left previewed %d kept keys with %+v, %v", len(keys), o, err)
		}
	}
	var dismiss uint32
	var kept bool
	a.host.World().RunSafe(func() {
		r := a.host.world.Resources.Network
		dismiss, kept = r.DismissWraith(), r.WraithKept(uint32(a.id))
	})
	if after := a.host.membership.GuestCount(); after != before || dismiss != 0 || kept {
		t.Fatalf("a preview began a seat's work: %d guests of %d, participant %d dismissed, the place held for a return %t",
			after, before, dismiss, kept)
	}
	if !wraithIn(a.host, a.slot) {
		t.Fatal("a preview moved the Wraith that keeps the player's place")
	}
}

// TestOnlyATypingOrMovingKeyOrAClickSeatsAJoin: the press that seats a join is one
// the page starts a game on; a key reached for out of habit, a chord, a release, a
// wheel or a click with the mouse off seats nobody.
func TestOnlyATypingOrMovingKeyOrAClickSeatsAJoin(t *testing.T) {
	t.Parallel()
	key := func(k terminal.Key, mods terminal.Modifier, action terminal.KeyAction) terminal.Event {
		return terminal.Event{Type: terminal.EventKey, Key: k, Rune: 'j', Modifiers: mods, Action: action}
	}
	click := func(b terminal.MouseButton) terminal.Event {
		return terminal.Event{Type: terminal.EventMouse, MouseBtn: b, MouseAction: terminal.MouseActionPress}
	}
	for _, c := range []struct {
		name     string
		ev       terminal.Event
		mouseOff bool
		want     bool
	}{
		{"a letter", key(terminal.KeyRune, 0, terminal.KeyPress), false, true},
		{"enter", key(terminal.KeyEnter, 0, terminal.KeyPress), false, true},
		{"space", terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: ' ', Action: terminal.KeyPress}, false, true},
		{"backspace", key(terminal.KeyBackspace, 0, terminal.KeyPress), false, true},
		{"an arrow", key(terminal.KeyLeft, 0, terminal.KeyPress), false, true},
		{"insert", key(terminal.KeyInsert, 0, terminal.KeyPress), false, true},
		{"a shifted letter", key(terminal.KeyRune, terminal.ModShift, terminal.KeyPress), false, true},
		{"escape", key(terminal.KeyEscape, 0, terminal.KeyPress), false, false},
		{"tab", key(terminal.KeyTab, 0, terminal.KeyPress), false, false},
		{"a function key", key(terminal.KeyF1, 0, terminal.KeyPress), false, false},
		{"a control key", key(terminal.KeyCtrlA, 0, terminal.KeyPress), false, false},
		{"a ctrl chord", key(terminal.KeyRune, terminal.ModCtrl, terminal.KeyPress), false, false},
		{"an alt chord", key(terminal.KeyRune, terminal.ModAlt, terminal.KeyPress), false, false},
		{"a repeat", key(terminal.KeyRune, 0, terminal.KeyRepeat), false, false},
		{"a release", key(terminal.KeyRune, 0, terminal.KeyRelease), false, false},
		{"a left click", click(terminal.MouseBtnLeft), false, true},
		{"a right click", click(terminal.MouseBtnRight), false, true},
		{"a click with the mouse off", click(terminal.MouseBtnLeft), true, false},
		{"a wheel", click(terminal.MouseBtnWheelUp), false, false},
		{"a resize", terminal.Event{Type: terminal.EventResize, Width: 80, Height: 24}, false, false},
	} {
		if got := joinPress(c.ev, c.mouseOff); got != c.want {
			t.Errorf("%s seats a join: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestOnlyAJoinItsPlayerStartedWaitsForTheirPress: the dial a player starts, a :join
// here, waits for their press; a run following its session to a new game, or one
// whose player already pressed, does not.
func TestOnlyAJoinItsPlayerStartedWaitsForTheirPress(t *testing.T) {
	t.Parallel()
	base := runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}}}
	joined, solo := base.restarted(&restartRequest{Join: "127.0.0.1:7777", Press: true})
	if !joined.wiring.membership.JoinPress || joined.Membership.JoinAddress == "" || solo == nil {
		t.Fatalf("a :join asks for its player's press %v, joining %q",
			joined.wiring.membership.JoinPress, joined.Membership.JoinAddress)
	}
	provided := &resource.Scenario{Name: "kept"}
	rejoined, _ := joined.restarted(&restartRequest{Rejoin: true, provided: provided})
	if rejoined.wiring.membership.JoinPress || rejoined.Resources.Provided != provided {
		t.Fatalf("a rejoin asks for a press %v and joins with scenario %v",
			rejoined.wiring.membership.JoinPress, rejoined.Resources.Provided)
	}
	if again, _ := rejoined.restarted(&restartRequest{Rejoin: true}); again.Resources.Provided != nil {
		t.Fatal("a scenario one join held outlived the run it was handed to")
	}
}
