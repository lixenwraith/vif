package mode

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/terminal/tui"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/siteapi"
	link "github.com/lixenwraith/vif/pkg/network"
)

func TestSelectedCardScrollDeltaTraversesClippedCard(t *testing.T) {
	cards := []engine.OverlayCardRef{
		{Key: "before", Y: 0, H: 4},
		{Key: "tall", Y: 10, H: 25},
		{Key: "after", Y: 36, H: 4},
	}
	tests := []struct {
		name      string
		selected  string
		offset    int
		viewportH int
		motion    input.MotionOp
		want      int
	}{
		{"down reveals next row", "tall", 10, 10, input.MotionDown, 1},
		{"down stops at card bottom", "tall", 25, 10, input.MotionDown, 0},
		{"up reveals previous row", "tall", 25, 10, input.MotionUp, -1},
		{"up stops at card top", "tall", 10, 10, input.MotionUp, 0},
		{"horizontal motion selects", "tall", 10, 10, input.MotionRight, 0},
		{"missing selection", "missing", 10, 10, input.MotionDown, 0},
		{"empty viewport", "tall", 10, 0, input.MotionDown, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectedCardScrollDelta(cards, tt.selected, tt.offset, tt.viewportH, tt.motion)
			if got != tt.want {
				t.Fatalf("delta = %d, want %d", got, tt.want)
			}
		})
	}
}

type menuSession struct {
	Session
	bots   []parameter.BotSeat
	graphs []parameter.BotGraph
	near   []link.Found
	sites  []siteapi.SiteScenario // what every site offers a requested session
	asked  []string               // the sites asked for what they offer
	calls  []string
	err    error
	botErr error // why it refuses any bot, as a scenario seating one player does
	// identityErr is why no identity is this run's to reset, as with no join waiting
	identityErr error
}

func (s *menuSession) Nearby() []link.Found { return s.near }

// NearbyError refuses a game that names its build: one of the tests' own names none
func (s *menuSession) NearbyError(f link.Found) error {
	if f.Build == "" {
		return nil
	}
	return errors.New("another build, " + f.Build)
}
func (s *menuSession) SiteScenarios(string) ([]siteapi.SiteScenario, string) {
	return s.sites, ""
}
func (s *menuSession) AskSiteScenarios(site string) { s.asked = append(s.asked, site) }
func (s *menuSession) Announce()                    { s.calls = append(s.calls, "announce") }

func (s *menuSession) HostError() error  { return nil }
func (s *menuSession) JoinError() error  { return nil }
func (s *menuSession) LeaveError() error { return nil }
func (s *menuSession) ResetIdentity() error {
	s.calls = append(s.calls, "identity")
	return s.identityErr
}
func (s *menuSession) ResetIdentityError() error     { return s.identityErr }
func (s *menuSession) BotError() error               { return s.botErr }
func (s *menuSession) SessionSummary() string        { return "Test session" }
func (s *menuSession) Bots() []parameter.BotSeat     { return s.bots }
func (s *menuSession) Scenarios() ([]string, string) { return []string{"fighter", "tower"}, "fighter" }
func (s *menuSession) Journaling() bool              { return false }
func (s *menuSession) JournalError() error           { return nil }
func (s *menuSession) ChangeScenario(name string) (bool, error) {
	if !slices.Contains([]string{"fighter", "tower"}, name) {
		return false, fmt.Errorf("scenario %q not found", name)
	}
	s.calls = append(s.calls, "scenario "+name)
	return true, nil
}
func (s *menuSession) BeginHosting(addr, authority, listing string) error {
	if s.err != nil {
		return s.err
	}
	s.calls = append(s.calls, "host "+addr+" "+authority+" "+listing)
	return nil
}
func (s *menuSession) Join(target, _ string) error {
	s.calls = append(s.calls, "join "+target)
	return nil
}
func (s *menuSession) Login(site, name, _ string) error {
	s.calls = append(s.calls, "login "+site+" "+name)
	return nil
}
func (s *menuSession) Spectate(target string, slot uint8) error {
	s.calls = append(s.calls, fmt.Sprintf("spectate %s %d", target, slot))
	return nil
}
func (s *menuSession) RequestSession(site string, players, bots int, scenario string) error {
	s.calls = append(s.calls, fmt.Sprintf("request %s %d %d %s", site, players, bots, scenario))
	return nil
}
func (s *menuSession) AddBot(spec string) error {
	s.calls = append(s.calls, "add "+spec)
	return nil
}
func (s *menuSession) RemoveBot(id uint64) error {
	s.calls = append(s.calls, fmt.Sprintf("remove %d", id))
	return nil
}
func (s *menuSession) DropBot(slot int) error {
	s.calls = append(s.calls, fmt.Sprintf("drop %d", slot))
	return nil
}
func (s *menuSession) BotGraphs() []parameter.BotGraph { return s.graphs }
func (s *menuSession) BotFiles(words []string) ([]string, error) {
	s.calls = append(s.calls, "files "+strings.Join(words, "|"))
	return []string{"first", "last"}, nil
}

// seated puts another participant's cursor on its slot, a Wraith on it where away
func seated(w *engine.World, p component.CursorComponent, away bool) core.Entity {
	e := w.CreateEntity(core.DomainShared)
	p.Control = component.ControlRemote
	w.Components.Cursor.SetComponent(e, p)
	w.Resources.Player.Bind(p.Slot, e)
	if away {
		w.Components.Wraith.SetComponent(e, component.WraithComponent{})
	}
	return e
}

// TestABotIsListedAsABotWhoeverHoldsIt: `:player` and the menu's drop rows tell a
// bot by what drives it, a seat its holder brought and a run a bot plays itself
// alike, and only a seat names a holder.
func TestABotIsListedAsABotWhoeverHoldsIt(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	for _, p := range []component.CursorComponent{{PeerID: 2, Slot: 1}, {PeerID: 3, Slot: 2, Bot: true}, {PeerID: 4, Slot: 3, Holder: 3, Bot: true}, {PeerID: 5, Slot: 4, Holder: 9, Bot: true}} {
		seated(w, p, false)
	}
	r := NewRouter(ctx, input.NewMachine(), &menuSession{})
	r.Execute("player")
	if got, want := ctx.GetStatusMessage(), "Players: 1 player, 2 bot, 3 bot of 2, 4 bot;"; !strings.HasPrefix(got, want) {
		t.Fatalf(":player reads %q, want it to open %q", got, want)
	}
	var labels []string
	for _, o := range r.participantConfigOptions() {
		labels = append(labels, o.label)
	}
	if want := []string{"Drop 1: player", "Drop 2: bot", "Drop 3: bot", "Drop 4: bot"}; !slices.Equal(labels, want) {
		t.Fatalf("the menu lists %q, want %q", labels, want)
	}
	// A solo run's participant is 0, which is also the holder of a bot nobody holds
	w = engine.NewWorld()
	ctx = engine.NewGameContext(w, 80, 24)
	seated(w, component.CursorComponent{Bot: true}, false)
	NewRouter(ctx, input.NewMachine(), &menuSession{}).Execute("player")
	if got, want := ctx.GetStatusMessage(), "Players: 0 bot;"; !strings.HasPrefix(got, want) {
		t.Fatalf("a solo run its bot plays reads %q, want it to open %q", got, want)
	}
}

// TestAnAwayPlayerIsListedAsAway: `:player` and the menu's drop rows tell a player
// whose cursor waits as a Wraith from one in play.
func TestAnAwayPlayerIsListedAsAway(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	seated(w, component.CursorComponent{PeerID: 2, Slot: 1}, false)
	seated(w, component.CursorComponent{PeerID: 3, Slot: 2}, true)
	r := NewRouter(ctx, input.NewMachine(), &menuSession{})
	r.Execute("player")
	if got, want := ctx.GetStatusMessage(), "Players: 1 player, 2 player (away)"; !strings.HasPrefix(got, want) {
		t.Fatalf(":player reads %q, want it to open %q", got, want)
	}
	var labels []string
	for _, o := range r.participantConfigOptions() {
		labels = append(labels, o.label)
	}
	if want := []string{"Drop 1: player", "Drop 2: player, away"}; !slices.Equal(labels, want) {
		t.Fatalf("the menu's drop rows read %q, want %q", labels, want)
	}
	// A spectator can drop nobody: the same rows pick whom it looks from
	w.Watch()
	labels = labels[:0]
	for _, o := range r.participantConfigOptions() {
		labels = append(labels, o.label)
	}
	if want := []string{"Follow 1: player", "Follow 2: player, away"}; !slices.Equal(labels, want) {
		t.Fatalf("a spectator's player rows read %q, want %q", labels, want)
	}
}

// TestAHeldPressOnTheStatusBarSummonsTheMenu: a left press on the status bar
// neither moves the cursor nor fires; held for MenuHoldDuration it opens the
// configuration menu, while a release or a drift past MenuHoldSlack first is nothing.
func TestAHeldPressOnTheStatusBarSummonsTheMenu(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	mouse := func(action terminal.MouseAction, x, y int) {
		t.Helper()
		ev := terminal.Event{Type: terminal.EventMouse, MouseBtn: terminal.MouseBtnLeft, MouseAction: action, MouseX: x, MouseY: y}
		if intent := machine.Process(ev); intent != nil {
			r.Handle(intent)
		}
	}
	statusY := ctx.GameYOffset + ctx.World.Resources.Config.ViewportHeight
	pushed := ctx.World.Resources.Event.Queue.Pushed()

	mouse(terminal.MouseActionPress, 10, statusY)
	if !r.menuHold || r.mouseLeftHeld || ctx.World.Resources.Event.Queue.Pushed() != pushed {
		t.Fatalf("a press on the status bar: hold %v, fire held %v, events %d", r.menuHold, r.mouseLeftHeld, ctx.World.Resources.Event.Queue.Pushed()-pushed)
	}
	mouse(terminal.MouseActionRelease, 10, statusY)
	mouse(terminal.MouseActionPress, 10, statusY)
	mouse(terminal.MouseActionDrag, 11, statusY)
	if !r.menuHold {
		t.Fatal("a drift within the slack ended the hold")
	}
	mouse(terminal.MouseActionDrag, 13, statusY)
	if r.menuHold {
		t.Fatal("a drift past the slack kept the hold")
	}
	mouse(terminal.MouseActionRelease, 13, statusY)
	mouse(terminal.MouseActionPress, 10, statusY-1)
	if r.menuHold || !r.mouseLeftHeld {
		t.Fatal("a press on the ruler row above the status bar is a map press")
	}
	mouse(terminal.MouseActionRelease, 10, statusY-1)

	mouse(terminal.MouseActionPress, 10, statusY)
	r.ProcessInputTick()
	if ctx.IsOverlayMode() {
		t.Fatal("the menu opened before the hold lasted")
	}
	r.menuSince = r.menuSince.Add(-parameter.MenuHoldDuration)
	r.ProcessInputTick()
	if !ctx.IsOverlayMode() || configMenu(ctx) == nil || r.menuHold {
		t.Fatalf("after the hold: overlay %v, menu %v, hold %v", ctx.IsOverlayMode(), configMenu(ctx) != nil, r.menuHold)
	}
}

// TestAPressDrivesTheMenu: a left press selects the row under it and acts on the
// row already selected, as Enter, or as Left on a setting's left half; it focuses
// a form field, and outside the window goes back as Escape does.
func TestAPressDrivesTheMenu(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 32)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	g := ctx.OverlayGeometry()
	press := func(x, y int) {
		t.Helper()
		ev := terminal.Event{Type: terminal.EventMouse, MouseBtn: terminal.MouseBtnLeft, MouseAction: terminal.MouseActionPress, MouseX: x, MouseY: y}
		if intent := machine.Process(ev); intent != nil {
			r.Handle(intent)
		}
	}
	left, right := g.X+g.ContentX, g.X+g.ContentX+g.ContentW-1
	row := func(i int) int { return g.Y + g.ContentY + i }
	r.handleConfigMenu()

	press(left, row(3))
	if m := configMenu(ctx); m.Page != "" || ctx.GetOverlaySelection() != "settings" {
		t.Fatalf("a press on an unselected row: page %q, selection %q", m.Page, ctx.GetOverlaySelection())
	}
	press(left, row(3))
	if m := configMenu(ctx); m.Page != "settings" || ctx.GetOverlaySelection() != "settings/#Audio/sfx" {
		t.Fatalf("a press on the selected page: page %q, selection %q", m.Page, ctx.GetOverlaySelection())
	}
	// Back, Audio's title and its rows, then Controls' title and auto-fire, which a
	// screen of 32 rows shows unscrolled
	audio, _ := r.configNodeFor("settings/#Audio")
	controls := 2 + len(audio.children(r))
	press(left, row(controls))
	if got := ctx.GetOverlaySelection(); got != "settings/#Audio/sfx" {
		t.Fatalf("a press on a section title selected %q", got)
	}
	auto := ctx.AutoFire.Load()
	press(right, row(controls+1))
	if got := ctx.AutoFire.Load(); got != auto || ctx.GetOverlaySelection() != "settings/#Controls/auto_weapon" {
		t.Fatalf("a press on an unselected setting: auto-fire %d to %d, selection %q", auto, got, ctx.GetOverlaySelection())
	}
	press(right, row(controls+1))
	if got := ctx.AutoFire.Load(); got != auto^engine.AutoFireWeapon {
		t.Fatalf("the right half of a setting turned auto-fire %d to %d", auto, got)
	}
	press(left, row(controls+1))
	if got := ctx.AutoFire.Load(); got != auto {
		t.Fatalf("the left half of a setting turned auto-fire back to %d, want %d", got, auto)
	}
	press(g.X-1, row(controls+1))
	if m := configMenu(ctx); m.Page != "" || ctx.GetOverlaySelection() != "settings" {
		t.Fatalf("a press outside the window: page %q, selection %q", m.Page, ctx.GetOverlaySelection())
	}

	r.showConfigMenu("multiplayer")
	ctx.SetOverlaySelection("multiplayer/#Session/host")
	r.handleOverlayActivate()
	press(left, row(1))
	if r.configForm == nil || r.configForm.state.Focus != 1 {
		t.Fatal("a press on a form field did not focus it")
	}
	press(left, g.Y+g.H)
	if r.configForm != nil || ctx.GetOverlaySelection() != "multiplayer/#Session/host" {
		t.Fatal("a press outside the window did not cancel the form")
	}
	press(left, g.Y-1)
	press(left, g.Y-1)
	if ctx.IsOverlayActive() {
		t.Fatal("presses outside the window did not close the menu")
	}
}

// TestThePointerScrollsAnOverlay: a wheel step scrolls an overlay's view by
// OverlayWheelRows; a press on the scrollbar's track jumps the thumb there and a
// drag carries it until the release; a menu's selection stays as its view moves,
// and a press on a row picks the row the view shows there.
func TestThePointerScrollsAnOverlay(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	g := ctx.OverlayGeometry()
	mouse := func(btn terminal.MouseButton, action terminal.MouseAction, x, y int) {
		t.Helper()
		ev := terminal.Event{Type: terminal.EventMouse, MouseBtn: btn, MouseAction: action, MouseX: x, MouseY: y}
		if intent := machine.Process(ev); intent != nil {
			r.Handle(intent)
		}
	}
	bar, top, foot := g.X+g.ScrollX, g.Y+g.ContentY, g.Y+g.ContentY+g.ContentH-1

	r.handleHelp()
	ctx.SetOverlayContent(&core.OverlayContent{Title: core.OverlayHelpTitle, Layout: core.OverlayLayoutDoc})
	ctx.SetOverlayContentH(10 * g.ContentH) // as the renderer lays it out
	mouse(terminal.MouseBtnWheelDown, terminal.MouseActionPress, 0, 0)
	if got := ctx.GetOverlayScroll(); got != parameter.OverlayWheelRows {
		t.Fatalf("a wheel step scrolled help to %d, want %d", got, parameter.OverlayWheelRows)
	}
	mouse(terminal.MouseBtnLeft, terminal.MouseActionPress, bar, foot)
	if got, want := ctx.GetOverlayScroll(), 9*g.ContentH; got != want {
		t.Fatalf("a press at the track's foot scrolled help to %d, want its end %d", got, want)
	}
	mouse(terminal.MouseBtnLeft, terminal.MouseActionDrag, bar, top)
	if got := ctx.GetOverlayScroll(); got != 0 {
		t.Fatalf("the thumb dragged to the track's top scrolled help to %d", got)
	}
	mouse(terminal.MouseBtnLeft, terminal.MouseActionRelease, bar, top)
	mouse(terminal.MouseBtnLeft, terminal.MouseActionDrag, bar, foot)
	if got := ctx.GetOverlayScroll(); got != 0 {
		t.Fatalf("a drag after the release scrolled help to %d", got)
	}

	r.handleConfigMenu()
	r.showConfigMenu("developer")
	m := configMenu(ctx)
	if len(m.Rows) <= g.ListH()+parameter.OverlayWheelRows {
		t.Fatalf("the page's %d rows fit a list of %d", len(m.Rows), g.ListH())
	}
	selected := ctx.GetOverlaySelection()
	mouse(terminal.MouseBtnWheelDown, terminal.MouseActionPress, 0, 0)
	if ctx.GetOverlayScroll() != parameter.OverlayWheelRows || ctx.GetOverlaySelection() != selected {
		t.Fatalf("a wheel step in the menu: view at %d, selection %q", ctx.GetOverlayScroll(), ctx.GetOverlaySelection())
	}
	mouse(terminal.MouseBtnLeft, terminal.MouseActionPress, g.X+g.ContentX, top)
	if got, want := ctx.GetOverlaySelection(), m.Rows[parameter.OverlayWheelRows].Key; got != want {
		t.Fatalf("a press on the view's first row selected %q, want %q", got, want)
	}
	mouse(terminal.MouseBtnLeft, terminal.MouseActionRelease, g.X+g.ContentX, top)
	mouse(terminal.MouseBtnLeft, terminal.MouseActionPress, bar, top+g.ListH()-1)
	if got, want := ctx.GetOverlayScroll(), len(m.Rows)-g.ListH(); got != want {
		t.Fatalf("a press at the foot of the menu's track scrolled it to %d, want %d", got, want)
	}
}

// TestAPressPicksACardAndOutsideActsAsEscape: in telemetry a press selects the card
// under it and pins the card already selected, as Enter does; a press in a row
// below the cards in view picks nothing, and one outside the window is Escape,
// which closes it and leaves nothing of it drawn.
func TestAPressPicksACardAndOutsideActsAsEscape(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	g := ctx.OverlayGeometry()
	press := func(x, y int) {
		t.Helper()
		ev := terminal.Event{Type: terminal.EventMouse, MouseBtn: terminal.MouseBtnLeft, MouseAction: terminal.MouseActionPress, MouseX: x, MouseY: y}
		if intent := machine.Process(ev); intent != nil {
			r.Handle(intent)
		}
	}
	r.enterOverlay()
	r.Execute("t")
	ctx.SetOverlayContent(&core.OverlayContent{Title: "TELEMETRY", Items: []core.OverlayItem{
		core.OverlayCard{Key: "a", Title: "A"}, core.OverlayCard{Key: "b", Title: "B"}, core.OverlayCard{Key: "c", Title: "C"},
	}})
	// As the renderer lays them out: c starts below the rows in view
	ctx.SetOverlayCards([]engine.OverlayCardRef{{Key: "a", W: 20, H: 4}, {Key: "b", X: 22, W: 20, H: 4}, {Key: "c", Y: g.ContentH, W: 20, H: 4}})
	left, row := g.X+g.ContentX, g.Y+g.ContentY

	press(left+25, row+1)
	if got := ctx.GetOverlaySelection(); got != "b" || len(ctx.OverlayPins()) != 0 {
		t.Fatalf("a press on a card: selection %q, pins %q", got, ctx.OverlayPins())
	}
	press(left+25, row+3)
	if got := ctx.OverlayPins(); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("a press on the selected card pinned %q", got)
	}
	press(left+1, g.Y+g.H-2)
	if got := ctx.GetOverlaySelection(); got != "b" || !ctx.IsOverlayMode() {
		t.Fatalf("a press on the hint row: selection %q, overlay %v", got, ctx.IsOverlayMode())
	}
	press(g.X+g.W, row)
	if ctx.IsOverlayMode() || ctx.IsOverlayActive() {
		t.Fatalf("a press outside the window left telemetry: mode %v, drawn %v", ctx.GetMode(), ctx.IsOverlayActive())
	}
}

func TestConfigFormsPreserveEditsOnFailureAndCancelWithoutSubmitting(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	session := &menuSession{err: errors.New("address in use")}
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, session)
	key := func(k terminal.Key, ch rune) {
		t.Helper()
		intent := machine.Process(terminal.Event{Type: terminal.EventKey, Key: k, Rune: ch})
		if intent == nil || !r.Handle(intent) {
			t.Fatalf("unhandled key %v %q", k, ch)
		}
	}
	key(terminal.KeyCtrlG, 0)
	ctx.SetOverlaySelection("multiplayer")
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("multiplayer/#Session/host")
	key(terminal.KeyRight, 0)
	if r.configForm != nil {
		t.Fatal("arrow key opened an action")
	}
	key(terminal.KeyEnter, 0)
	key(terminal.KeyHome, 0)
	key(terminal.KeyDelete, 0)
	key(terminal.KeyRune, ':')
	key(terminal.KeyEnd, 0)
	key(terminal.KeyBackspace, 0)
	key(terminal.KeyRune, '3')
	key(terminal.KeyDown, 0)
	for _, ch := range "host" {
		key(terminal.KeyRune, ch)
	}
	key(terminal.KeyEnter, 0)
	view := configMenu(ctx).Form
	if view.Error != "Address in use" || view.Fields[0].Value != ":4243" || view.Fields[1].Value != "host" {
		t.Fatalf("failed submission lost edits: %+v", view)
	}
	r.RefreshConfigMenu()
	if configMenu(ctx).Form != view {
		t.Fatal("refresh replaced a form in progress")
	}
	key(terminal.KeyEscape, 0)
	if r.configForm != nil || configMenu(ctx).Form != nil || ctx.GetOverlaySelection() != "multiplayer/#Session/host" || len(session.calls) != 0 {
		t.Fatal("cancel submitted or lost the parent selection")
	}
	key(terminal.KeyEnter, 0)
	key(terminal.KeyCtrlG, 0)
	if ctx.GetMode() != core.ModeNormal || ctx.TimeCtl.IsPaused() || r.configForm != nil {
		t.Fatal("closing a form failed to resume")
	}
}

func TestConfigSessionActionsRevalidateAndForwardFormValues(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	session := &menuSession{bots: []parameter.BotSeat{{ID: 10, Slot: 2, Graph: "default"}}}
	r := NewRouter(ctx, input.NewMachine(), session)
	for _, tt := range []struct {
		page, key string
		values    []string
		want      string
	}{
		{"multiplayer", "multiplayer/#Bots/add", []string{"2", "default"}, "add 2:default"},
		{"multiplayer", "multiplayer/#Bots/files", []string{"create mine import cave"}, "files create|mine|import|cave"},
		{"multiplayer", "multiplayer/#Session/host", []string{"vifs://lixen.com:7777", "host", "public"}, "host vifs://lixen.com:7777 host public"},
		{"multiplayer", "multiplayer/#Session/join", []string{"vif://example.test:4242/run"}, "join vif://example.test:4242/run"},
		{"multiplayer", "multiplayer/#Session/spectate", []string{"vif://example.test:4242/run"}, "spectate vif://example.test:4242/run 0"},
		{"multiplayer", "multiplayer/#Session/request", []string{"https://example.test", "3", "1", "tower"}, "request https://example.test 3 1 tower"},
	} {
		r.handleConfigMenu()
		r.showConfigMenu(tt.page)
		ctx.SetOverlaySelection(tt.key)
		r.handleOverlayActivate()
		for i, v := range tt.values {
			r.configForm.state.SetValue(i, v)
		}
		ctx.Viewer.Store(true)
		r.Handle(&input.Intent{Type: input.IntentTextConfirm})
		if r.configForm == nil || r.configForm.err == "" || slices.Contains(session.calls, tt.want) {
			t.Fatal("stale form bypassed replay guard")
		}
		ctx.Viewer.Store(false)
		r.Handle(&input.Intent{Type: input.IntentTextConfirm})
		if r.configForm != nil || ctx.GetMode() != core.ModeNormal || session.calls[len(session.calls)-1] != tt.want {
			t.Fatalf("%s did not submit: %v", tt.key, session.calls)
		}
	}
	r.handleConfigMenu()
	r.showConfigMenu("multiplayer")
	ctx.SetOverlaySelection("multiplayer/#Bots/drop/10")
	r.moveConfigMenu(input.MotionRight, 0)
	if len(session.calls) != 6 {
		t.Fatal("arrow key removed a bot")
	}
	session.bots[0].ID = 11
	r.handleOverlayActivate()
	if len(session.calls) != 6 {
		t.Fatal("stale selection removed a replacement on the same slot")
	}
	r.RefreshConfigMenu()
	ctx.SetOverlaySelection("multiplayer/#Bots/drop/11")
	r.handleOverlayActivate()
	if session.calls[len(session.calls)-1] != "remove 11" || ctx.IsOverlayActive() {
		t.Fatal("bot removal failed to submit and resume")
	}
}

// TestTheBotCommandReadsOneGrammar: a count or a graph alone seats bots as add
// does, and no word one of the scenario's own; drop unseats, and any other verb
// keeps bot files, what stands between quotes one word of it, each line it says
// a message of its own.
func TestTheBotCommandReadsOneGrammar(t *testing.T) {
	ctx := engine.NewGameContext(engine.NewWorld(), 80, 24)
	session := &menuSession{}
	r := NewRouter(ctx, input.NewMachine(), session)
	for _, tt := range [][2]string{
		{"bot", "add "}, {"bot 2", "add 2"}, {"bot add 2:cave", "add 2:cave"}, {"bot cave", "add cave"}, {"bot drop A", "drop 10"},
		{"bot list", "files list"}, {"bot create mine import cave.kraken", "files create|mine|import|cave.kraken"},
		{`bot export cave "my model.toml"`, "files export|cave|my model.toml"},
	} {
		if r.Execute(tt[0]); len(session.calls) == 0 || session.calls[len(session.calls)-1] != tt[1] {
			t.Fatalf(":%s asked the session for %v; want %q", tt[0], session.calls, tt[1])
		}
	}
	lines, _ := ctx.ConsoleLines(nil)
	if n := len(lines); n < 2 || lines[n-2].Text != "first" || lines[n-1].Text != "last" || ctx.GetStatusMessage() != "last" {
		t.Fatalf("a verb's lines were posted as %+v", lines)
	}
	for _, refused := range []string{"bot add 1 2", "bot drop"} {
		if r.Execute(refused); len(session.calls) != 8 || !strings.HasPrefix(ctx.GetStatusMessage(), "Usage: :bot ") {
			t.Fatalf(":%s was taken: %v, %q", refused, session.calls, ctx.GetStatusMessage())
		}
	}
}

// TestABotIsSeatedFromItsGraphsRow: the Multiplayer page lists each graph a seat of
// the run can play, the player's, the scenario's and the shipped, with what it
// has learned in the run's scenario, and a graph's row seats one bot playing it
// and leaves the menu.
func TestABotIsSeatedFromItsGraphsRow(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	const learned = "raid 814 rounds, recent 51440, fields 140138 over 12"
	session := &menuSession{graphs: []parameter.BotGraph{{Name: "mine", Owner: "yours"}, {Name: "cave", Owner: "scenario cave's", Learned: learned}, {Name: "default", Owner: "shipped"}}}
	r := NewRouter(ctx, input.NewMachine(), session)
	r.handleConfigMenu()
	r.showConfigMenu("multiplayer")
	for _, name := range []string{"mine", "cave", "default"} {
		if row := menuRow(ctx, "multiplayer/#Bots/seat/"+name); row.Label != "Add "+name || row.Disabled != "" {
			t.Fatalf("the graph %s reads %q, disabled %q", name, row.Label, row.Disabled)
		}
	}
	if row := menuRow(ctx, "multiplayer/#Bots/seat/cave"); !strings.Contains(row.Description, "Learned here: "+learned) {
		t.Fatalf("cave's row says %q, want what it has learned", row.Description)
	}
	ctx.SetOverlaySelection("multiplayer/#Bots/seat/cave")
	r.handleOverlayActivate()
	if !slices.Equal(session.calls, []string{"add 1:cave"}) || ctx.IsOverlayActive() {
		t.Fatalf("a graph's row did not seat one bot of it and leave the menu: %v", session.calls)
	}
}

// TestABotRowSaysWhyTheRunTakesNoBot: where the run refuses any bot, as a scenario
// seating one player does, Add bots and every graph's row are disabled with the
// sentence :bot answers, and a graph's row seats nothing.
func TestABotRowSaysWhyTheRunTakesNoBot(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	session := &menuSession{graphs: []parameter.BotGraph{{Name: "default", Owner: "shipped"}},
		botErr: errors.New("scenario tutorial seats one player, so no bot joins it")}
	r := NewRouter(ctx, input.NewMachine(), session)
	r.handleConfigMenu()
	r.showConfigMenu("multiplayer")
	const why = "Scenario tutorial seats one player, so no bot joins it"
	for _, id := range []string{"multiplayer/#Bots/add", "multiplayer/#Bots/seat/default"} {
		if row := menuRow(ctx, id); row.Disabled != why {
			t.Fatalf("%s is disabled %q, want %q", id, row.Disabled, why)
		}
	}
	ctx.SetOverlaySelection("multiplayer/#Bots/seat/default")
	r.handleOverlayActivate()
	if len(session.calls) != 0 {
		t.Fatalf("a disabled bot row seated one: %v", session.calls)
	}
}

// found is a game announced from at, its one door on port 7777
func found(at string, b link.Beacon) link.Found {
	b.Doors = []link.BeaconDoor{{Scheme: "tcp", Port: 7777}}
	return link.Found{Beacon: b, Source: netip.MustParseAddr(at)}
}

// TestANearbyGameIsJoinedFromItsRow: the Multiplayer page lists each game found on
// the network; its row joins at the game's link and leaves the menu, and a game of
// another build is listed with why its row joins nothing.
func TestANearbyGameIsJoinedFromItsRow(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	session := &menuSession{near: []link.Found{
		found("10.0.0.5", link.Beacon{Nonce: "aa", Scenario: "fighter", Players: 2, Ceiling: 8, Waiting: true}),
		found("10.0.0.6", link.Beacon{Nonce: "bb", Name: "friday", Scenario: "td", Players: 1, Ceiling: 4, Build: "vif 9"}),
	}}
	r := NewRouter(ctx, input.NewMachine(), session)
	r.handleConfigMenu()
	r.showConfigMenu("multiplayer")
	const open, other = "multiplayer/#Nearby games/near/aa/10.0.0.5", "multiplayer/#Nearby games/near/bb/10.0.0.6"
	if row := menuRow(ctx, open); row.Label != "Join 10.0.0.5:7777 (fighter, 2/8)" || row.Disabled != "" {
		t.Fatalf("a game found reads %q, disabled %q", row.Label, row.Disabled)
	}
	if row := menuRow(ctx, other); row.Label != "Join friday (td, 1/4)" || row.Disabled != "Another build, vif 9" {
		t.Fatalf("a game of another build reads %q, disabled %q", row.Label, row.Disabled)
	}
	ctx.SetOverlaySelection(other)
	r.handleOverlayActivate()
	if len(session.calls) != 0 || !ctx.IsOverlayActive() {
		t.Fatalf("a game of another build was joined: %v", session.calls)
	}
	ctx.SetOverlaySelection(open)
	r.handleOverlayActivate()
	if !slices.Equal(session.calls, []string{"join vif://10.0.0.5:7777"}) || ctx.IsOverlayActive() {
		t.Fatalf("a game's row did not join it and leave the menu: %v", session.calls)
	}
}

// TestLanSetsVisibilityAndTellsTheSession: :lan on and off set the switch [play]
// lan keeps, and the session is told to read it again at once.
func TestLanSetsVisibilityAndTellsTheSession(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	session := &menuSession{}
	r := NewRouter(ctx, input.NewMachine(), session)
	for i, on := range []bool{true, false} {
		r.Execute("lan " + toggleWord(on))
		if ctx.Lan.Load() != on || len(session.calls) != i+1 || session.calls[i] != "announce" {
			t.Fatalf(":lan %s left the switch %v and told the session %v", toggleWord(on), ctx.Lan.Load(), session.calls)
		}
	}
}

// TestTakeoverSetsWhetherASessionMayMoveHere: a run lets no session move to it until
// its player says so; :takeover on and off set the switch [play] takeover keeps,
// which the Multiplayer page's row reads.
func TestTakeoverSetsWhetherASessionMayMoveHere(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	r := NewRouter(ctx, input.NewMachine(), &menuSession{})
	r.handleConfigMenu()
	r.showConfigMenu("multiplayer")
	const row = "multiplayer/#Session/takeover"
	if got := menuRow(ctx, row); ctx.Takeover.Load() || got.Label != "Take over as host" || got.Value != "off" {
		t.Fatalf("a run nobody asked reads %q %q, the switch %v; want it off", got.Label, got.Value, ctx.Takeover.Load())
	}
	for _, on := range []bool{true, false} {
		r.Execute("takeover " + toggleWord(on))
		r.showConfigMenu("multiplayer")
		if got := menuRow(ctx, row).Value; ctx.Takeover.Load() != on || got != toggleWord(on) {
			t.Fatalf(":takeover %s left the switch %v and its row %q", toggleWord(on), ctx.Takeover.Load(), got)
		}
	}
}

// TestSpectateDomainSetsWhatSpectatorsAreShown: a run shows its spectators the
// shared domain until its player says otherwise; :domain with a word sets the
// domain [play] spectate_domain keeps and alone turns to the other, a word that is
// no domain changes nothing, and the Multiplayer page's row reads it and sets it.
func TestSpectateDomainSetsWhatSpectatorsAreShown(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	r := NewRouter(ctx, input.NewMachine(), &menuSession{})
	r.handleConfigMenu()
	r.showConfigMenu("multiplayer")
	const row = "multiplayer/#Session/domain"
	if got := menuRow(ctx, row); ctx.SpectatePlayer.Load() || got.Label != "Spectate domain" || got.Value != parameter.SpectateDomainShared {
		t.Fatalf("a run nobody asked reads %q %q, the player domain %v; want shared", got.Label, got.Value, ctx.SpectatePlayer.Load())
	}
	for _, c := range []struct {
		command string
		player  bool
	}{{"domain player", true}, {"domain all", true}, {"domain shared player", true}, {"domain shared", false}, {"domain", true}, {"domain", false}} {
		r.Execute(c.command)
		r.showConfigMenu("multiplayer")
		if got := menuRow(ctx, row).Value; ctx.SpectatePlayer.Load() != c.player || got != ctx.SpectateDomain() {
			t.Fatalf(":%s left the player domain %v and its row %q", c.command, ctx.SpectatePlayer.Load(), got)
		}
	}
	r.MenuOp(MenuOp{"set", row, parameter.SpectateDomainPlayer})
	if !ctx.SpectatePlayer.Load() {
		t.Fatal("the row set to player left the shared domain")
	}
}

// menuRow is the menu's row keyed key, a zero row when it shows none
func menuRow(ctx *engine.GameContext, key string) core.OverlayMenuRow {
	m := configMenu(ctx)
	if i := slices.IndexFunc(m.Rows, func(row core.OverlayMenuRow) bool { return row.Key == key }); i >= 0 {
		return m.Rows[i]
	}
	return core.OverlayMenuRow{}
}

type menuPeers struct{ link.Port }

func (menuPeers) PeerCount() int  { return 1 }
func (menuPeers) IsRunning() bool { return true }

func TestConfigMenuHonorsCommandRestrictionsAtActivation(t *testing.T) {
	for _, viewer := range []bool{false, true} {
		w := engine.NewWorld()
		ctx := engine.NewGameContextWithClock(w, 80, 24, engine.NewManualClock())
		if viewer {
			ctx.Viewer.Store(true)
		} else {
			w.Resources.Network = &engine.NetworkResource{Port: menuPeers{}}
		}
		r := NewRouter(ctx, input.NewMachine(), &menuSession{})
		r.Execute("g")
		ctx.SetOverlaySelection("game")
		r.handleOverlayActivate()
		ctx.SetOverlaySelection("game/speed")
		w.Resources.Event.Queue.Consume()
		if menuRow(ctx, "game/speed").Disabled == "" {
			t.Fatalf("viewer=%v: speed appears editable", viewer)
		}
		r.handleOverlayActivate()
		if len(w.Resources.Event.Queue.Consume()) != 0 {
			t.Fatal("disabled menu entry emitted an event")
		}
		ctx.Viewer.Store(false)
		w.Resources.Network = nil
		r.RefreshConfigMenu()
		if menuRow(ctx, "game/speed").Disabled != "" || ctx.GetOverlaySelection() != "game/speed" {
			t.Fatal("refresh failed to unlock speed or lost selection")
		}
	}
}

// TestMaxFPSStepsInTheMenuAndTakesRatesInRange: the Display row steps through
// parameter.FrameRateSteps around to auto, a value between steps moves to the
// step on that side, and :fps takes auto or a rate in range and refuses others.
func TestMaxFPSStepsInTheMenuAndTakesRatesInRange(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContextWithClock(w, 80, 24, engine.NewManualClock())
	r := NewRouter(ctx, input.NewMachine(), &menuSession{})
	r.Execute("g")
	ctx.SetOverlaySelection("settings")
	r.handleOverlayActivate()
	step := func(d int) int32 {
		ctx.SetOverlaySelection("settings/#Display/fps")
		r.changeConfigMenu(d, false)
		return ctx.MaxFPS.Load()
	}
	steps := parameter.FrameRateSteps
	for i := range steps {
		want := steps[(i+1)%len(steps)]
		if got := step(1); got != int32(want) {
			t.Fatalf("step %d up: max fps %d, want %d", i, got, want)
		}
	}
	if got := step(-1); got != int32(steps[len(steps)-1]) {
		t.Fatalf("down from auto: max fps %d, want %d", got, steps[len(steps)-1])
	}
	for _, c := range []struct{ from, d, want int32 }{{45, 1, 60}, {45, -1, 30}} {
		ctx.MaxFPS.Store(c.from)
		if got := step(int(c.d)); got != c.want {
			t.Errorf("%d stepped %d: max fps %d, want %d", c.from, c.d, got, c.want)
		}
	}
	ctx.MaxFPS.Store(0)
	for _, c := range []struct {
		command string
		want    int32
	}{
		{"fps 24", 24}, {"fps", 24}, {"fps 9", 24}, {"fps 121", 24}, {"fps x", 24},
		{"fps 10", 10}, {"fps AUTO", 0}, {"fps 120", 120}, {"fps 0", 0},
	} {
		r.Execute(c.command)
		if got := ctx.MaxFPS.Load(); got != c.want {
			t.Errorf("%q: max fps %d, want %d", c.command, got, c.want)
		}
	}
}

// TestCameraEdgeStepsInTheMenuAndTakesPercentsInRange: the Display row steps the
// edge by parameter.CameraEdgeStep within 0 and CameraEdgeMost, a value between
// steps moving to the step on that side, and :edge takes a percent in range and
// refuses others.
func TestCameraEdgeStepsInTheMenuAndTakesPercentsInRange(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContextWithClock(w, 80, 24, engine.NewManualClock())
	r := NewRouter(ctx, input.NewMachine(), &menuSession{})
	r.Execute("g")
	ctx.SetOverlaySelection("settings")
	r.handleOverlayActivate()
	for _, c := range []struct{ from, d, want int }{
		{0, -1, 0}, {0, 1, 5}, {15, 1, 20}, {15, -1, 10}, {17, 1, 20}, {17, -1, 15},
		{parameter.CameraEdgeMost, 1, parameter.CameraEdgeMost},
	} {
		w.SetCameraEdge(c.from)
		ctx.SetOverlaySelection("settings/#Display/edge")
		r.changeConfigMenu(c.d, false)
		if got := w.CameraEdge(); got != c.want {
			t.Errorf("%d stepped %d: edge %d, want %d", c.from, c.d, got, c.want)
		}
	}
	w.SetCameraEdge(15)
	for _, c := range []struct {
		command string
		want    int
	}{
		{"edge 20", 20}, {"edge", 20}, {"edge 51", 20}, {"edge -1", 20}, {"edge x", 20}, {"edge 1 2", 20},
		{"edge 0", 0}, {"edge 35%", 35}, {"edge 50", 50},
	} {
		r.Execute(c.command)
		if got := w.CameraEdge(); got != c.want {
			t.Errorf("%q: edge %d, want %d", c.command, got, c.want)
		}
	}
}

// TestTheHelpKeyOpensHelpOverAnyModeAndClosesIt: F1 asks for help from NORMAL and
// from a text mode, takes the place of the menu and drops its form, and closes help
// where help is shown; F10 opens the menu over help as Ctrl-G does.
func TestTheHelpKeyOpensHelpOverAnyModeAndClosesIt(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	key := func(k terminal.Key, ch rune) {
		t.Helper()
		intent := machine.Process(terminal.Event{Type: terminal.EventKey, Key: k, Rune: ch})
		if intent == nil || !r.Handle(intent) {
			t.Fatalf("unhandled key %v %q", k, ch)
		}
	}
	asked := func() bool {
		return slices.ContainsFunc(w.Resources.Event.Queue.Consume(), func(ev event.GameEvent) bool {
			return ev.Type == event.EventMetaHelpRequest
		})
	}
	// What MetaSystem shows for the ask
	shown := func() {
		ctx.SetOverlayContent(&core.OverlayContent{Title: core.OverlayHelpTitle, Layout: core.OverlayLayoutDoc})
	}

	key(terminal.KeyF1, 0)
	if !ctx.IsOverlayMode() || !asked() {
		t.Fatal("F1 in NORMAL did not ask for help")
	}
	shown()
	key(terminal.KeyF1, 0)
	if !ctx.IsNormalMode() || ctx.IsOverlayActive() {
		t.Fatal("F1 did not close the help shown")
	}
	key(terminal.KeyRune, 'i')
	key(terminal.KeyF1, 0)
	if !ctx.IsOverlayMode() || !asked() {
		t.Fatal("F1 in INSERT did not ask for help")
	}
	shown()
	key(terminal.KeyF10, 0)
	if configMenu(ctx) == nil {
		t.Fatal("F10 did not open the menu over help")
	}
	ctx.SetOverlaySelection("multiplayer")
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("multiplayer/#Session/host")
	key(terminal.KeyEnter, 0)
	if r.configForm == nil {
		t.Fatal("Enter did not open the host form")
	}
	key(terminal.KeyF1, 0)
	if r.configForm != nil || configMenu(ctx) != nil || !ctx.IsOverlayMode() || !asked() {
		t.Fatal("F1 did not take the place of the menu and its form")
	}
}

// TestEscapeInNormalOpensTheMenuAndAHoldOutlastsIt: Escape with no key pending
// opens the menu as Ctrl-G does, asking a solo game to pause, and Escape closes it,
// asking to resume; neither asks a hold made with p to end. Escape over a pending
// key only drops it.
func TestEscapeInNormalOpensTheMenuAndAHoldOutlastsIt(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	key := menuKeys(t, machine, r)
	// asked is the pause and hold requests made since the last call
	asked := func() (pauses, holds []bool) {
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.GamePausePayload); ok {
				switch ev.Type {
				case event.EventGamePauseRequest:
					pauses = append(pauses, p.Paused)
				case event.EventGameHoldRequest:
					holds = append(holds, p.Paused)
				}
			}
		}
		return pauses, holds
	}

	key(terminal.KeyRune, 'd')
	key(terminal.KeyEscape, 0)
	if configMenu(ctx) != nil || !ctx.IsNormalMode() {
		t.Fatal("Escape over a pending d opened the menu")
	}
	ctx.TimeCtl.SetHeld(true) // as p leaves the game
	asked()
	key(terminal.KeyEscape, 0)
	if pauses, holds := asked(); configMenu(ctx) == nil || !slices.Equal(pauses, []bool{true}) || len(holds) != 0 {
		t.Fatalf("Escape in Normal: menu %v, pauses asked %v, holds asked %v", configMenu(ctx) != nil, pauses, holds)
	}
	key(terminal.KeyEscape, 0)
	if pauses, holds := asked(); configMenu(ctx) != nil || !ctx.IsNormalMode() || !slices.Equal(pauses, []bool{false}) || len(holds) != 0 {
		t.Fatalf("Escape in the menu: menu %v, pauses asked %v, holds asked %v", configMenu(ctx) != nil, pauses, holds)
	}
}

// TestABotsEscapeOnlyLeavesAMode: Escape in a run its bot plays leaves Insert and, in
// Normal, opens no menu, which the run's viewer opens by the menu's own intent.
func TestABotsEscapeOnlyLeavesAMode(t *testing.T) {
	w := engine.NewWorld()
	w.DriveByBot()
	ctx := engine.NewGameContext(w, 80, 24)
	r := NewRouter(ctx, input.NewMachine(), &menuSession{})
	r.Handle(&input.Intent{Type: input.IntentModeSwitch, ModeTarget: input.ModeTargetInsert, Count: 1})
	inserting := ctx.IsInsertMode()
	for range 2 {
		r.Handle(&input.Intent{Type: input.IntentEscape, Count: 1})
	}
	if !inserting || !ctx.IsNormalMode() || ctx.IsOverlayActive() {
		t.Fatalf("a bot's Escapes from Insert (%v) left mode %v, an overlay open %v", inserting, ctx.GetMode(), ctx.IsOverlayActive())
	}
	if r.Handle(&input.Intent{Type: input.IntentConfigMenu, Count: 1}); configMenu(ctx) == nil {
		t.Fatal("the menu is closed to a bot's viewer")
	}
}

func TestConfigMenuKeyCanBeRemapped(t *testing.T) {
	custom, err := input.LoadKeyConfig([]byte("[normal_keys]\nctrl_g = \"none\"\nf2 = \"config_menu\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	machine := input.NewMachine()
	machine.SetKeyTable(input.MergeKeyTable(input.DefaultKeyTable(), custom))
	if got := machine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyCtrlG}); got != nil && got.Type == input.IntentConfigMenu {
		t.Fatal("unbound Ctrl-G still opens the menu")
	}
	if got := machine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyF2}); got == nil || got.Type != input.IntentConfigMenu {
		t.Fatalf("remapped menu key = %+v", got)
	}
}

// menuKeys drives a router by keys, as a terminal sends them
func menuKeys(t *testing.T, machine *input.Machine, r *Router) func(terminal.Key, rune) {
	return func(k terminal.Key, ch rune) {
		t.Helper()
		if intent := machine.Process(terminal.Event{Type: terminal.EventKey, Key: k, Rune: ch}); intent != nil {
			r.Handle(intent)
		}
	}
}

// TestTheMenuSearchFindsRowsOnEveryPageAndActsInPlace: `/` lists the rows of every
// page matching all the words typed, a section's title included, each naming its
// page; Down selects while typing, Enter keeps the search and a setting changes in
// place; Escape clears the search, then closes the menu.
func TestTheMenuSearchFindsRowsOnEveryPageAndActsInPlace(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	key := menuKeys(t, machine, r)
	key(terminal.KeyCtrlG, 0)
	key(terminal.KeyRune, '/')
	for _, ch := range "pause" {
		key(terminal.KeyRune, ch)
	}
	var keys []string
	for _, row := range configMenu(ctx).Rows {
		keys = append(keys, row.Key)
	}
	if want := []string{"game/pause", "settings/#Display/dim_pause", "settings/#Display/dim_menu", "settings/#Pause/pause_menu", "settings/#Pause/pause_command"}; !slices.Equal(keys, want) {
		t.Fatalf("a search for pause listed %q, want %q", keys, want)
	}
	if got := menuRow(ctx, "settings/#Pause/pause_menu").Label; got != "Settings / Pause in menu" {
		t.Fatalf("a found row is labeled %q", got)
	}
	for range 3 {
		key(terminal.KeyDown, 0)
	}
	key(terminal.KeyEnter, 0)
	key(terminal.KeyRune, 'l')
	if ctx.PauseMenu.Load() || ctx.TimeCtl.IsPaused() || ctx.OverlayFilter() != "pause" {
		t.Fatalf("l on a found setting: pause in menu %v, paused %v, search %q", ctx.PauseMenu.Load(), ctx.TimeCtl.IsPaused(), ctx.OverlayFilter())
	}
	key(terminal.KeyEscape, 0)
	if m := configMenu(ctx); m == nil || m.Page != "" || ctx.OverlayFilter() != "" || m.Rows[0].Key != "game" {
		t.Fatal("Escape did not clear the search back to the pages")
	}
	key(terminal.KeyEscape, 0)
	if ctx.IsOverlayActive() {
		t.Fatal("Escape after the search did not close the menu")
	}
}

// requestForm opens Request a session on a run whose sites offer sites, its Scenario
// field focused, and types text into it
func requestForm(t *testing.T, sites []siteapi.SiteScenario, text string) (*engine.GameContext, *Router, *menuSession) {
	t.Helper()
	ctx := engine.NewGameContext(engine.NewWorld(), 80, 24)
	session := &menuSession{sites: sites}
	r := NewRouter(ctx, input.NewMachine(), session)
	r.handleConfigMenu()
	r.showConfigMenu("multiplayer")
	ctx.SetOverlaySelection("multiplayer/#Session/request")
	r.handleOverlayActivate()
	r.configForm.state.Focus = 3
	for _, c := range text {
		r.Handle(&input.Intent{Type: input.IntentTextChar, Char: c})
	}
	return ctx, r, session
}

// shownPick is the list a form's field has up, as the window draws it: the names its
// filter matches and the one chosen, nil while none is up
func shownPick(ctx *engine.GameContext) ([]string, string) {
	m := configMenu(ctx)
	if m == nil || m.Form == nil || m.Form.Pick == nil {
		return nil, ""
	}
	p := m.Form.Pick
	state := &tui.OptionListState{Cursor: p.Cursor}
	state.Filter.SetValue(p.Filter)
	for _, o := range p.Options {
		state.Options = append(state.Options, tui.Option{Name: o.Name})
	}
	var names []string
	for _, i := range state.Matches() {
		names = append(names, p.Options[i].Name)
	}
	i, _ := state.Chosen()
	return names, p.Options[i].Name
}

// TestAListFieldPicksANameFromWhatItOffers: opening the request asks its site for
// what it offers; Space puts the list up over the form, filtered by what the field
// holds in any case, typing filters it on, Down chooses and Enter takes the name
// into the field; Escape puts the list down and leaves the field as it was.
func TestAListFieldPicksANameFromWhatItOffers(t *testing.T) {
	ctx, r, session := requestForm(t, []siteapi.SiteScenario{{Name: "fighter"}, {Name: "cave", Description: "Tunnels"}, {Name: "arcade"}}, "A")
	if !slices.Equal(session.asked, []string{"https://lixen.com"}) {
		t.Fatalf("opening the request asked %q", session.asked)
	}
	r.Handle(&input.Intent{Type: input.IntentTextChar, Char: ' '})
	if names, chosen := shownPick(ctx); !slices.Equal(names, []string{"cave", "arcade"}) || chosen != "cave" {
		t.Fatalf("Space put up %q with %q chosen", names, chosen)
	}
	r.Handle(&input.Intent{Type: input.IntentTextChar, Char: 'r'})
	r.Handle(&input.Intent{Type: input.IntentTextNav, Motion: input.MotionDown})
	if names, chosen := shownPick(ctx); !slices.Equal(names, []string{"arcade"}) || chosen != "arcade" {
		t.Fatalf("typing filtered to %q with %q chosen", names, chosen)
	}
	r.Handle(&input.Intent{Type: input.IntentTextConfirm})
	if got := r.configForm.state.Value(3); configMenu(ctx).Form.Pick != nil || got != "arcade" {
		t.Fatalf("Enter took %q into the field", got)
	}
	r.Handle(&input.Intent{Type: input.IntentTextChar, Char: ' '})
	r.Handle(&input.Intent{Type: input.IntentTextChar, Char: 'x'})
	r.configMenuBack()
	if got := r.configForm.state.Value(3); r.configForm == nil || configMenu(ctx).Form.Pick != nil || got != "arcade" {
		t.Fatalf("Escape on the list left the form %v and the field %q", r.configForm != nil, got)
	}
}

// TestAListFieldTakesItsNamesInAnyCase: Enter on a field holding a name its list
// holds in another case submits that name as the list spells it, and on one it
// lacks puts the list up instead, filtered by it; with no list, what is typed goes.
func TestAListFieldTakesItsNamesInAnyCase(t *testing.T) {
	sites := []siteapi.SiteScenario{{Name: "fighter"}, {Name: "td"}}
	ctx, r, session := requestForm(t, sites, "TD")
	r.Handle(&input.Intent{Type: input.IntentTextConfirm})
	if got := session.calls; !slices.Equal(got, []string{"request https://lixen.com 0 0 td"}) || ctx.IsOverlayActive() {
		t.Fatalf("TD submitted %q", got)
	}
	ctx, r, session = requestForm(t, sites, "tower")
	r.Handle(&input.Intent{Type: input.IntentTextConfirm})
	if len(session.calls) != 0 || configMenu(ctx).Form.Pick == nil {
		t.Fatalf("a name the list lacks submitted %q, the list up %v", session.calls, configMenu(ctx).Form.Pick != nil)
	}
	_, r, session = requestForm(t, nil, "tower")
	r.Handle(&input.Intent{Type: input.IntentTextConfirm})
	if !slices.Equal(session.calls, []string{"request https://lixen.com 0 0 tower"}) {
		t.Fatalf("with no list, tower submitted %q", session.calls)
	}
}

// TestAOneFieldFormIsATextBoxOnItsRow: Other scenario is typed in on its row; a name
// that does not resolve keeps the text with the error beside it, Up leaves the box
// for the row above, and a name that does closes the menu.
func TestAOneFieldFormIsATextBoxOnItsRow(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	session := &menuSession{}
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, session)
	key := menuKeys(t, machine, r)
	key(terminal.KeyCtrlG, 0)
	ctx.SetOverlaySelection("scenarios")
	key(terminal.KeyEnter, 0)
	ctx.SetOverlaySelection("scenarios/#Other/scenario")
	key(terminal.KeyEnter, 0)
	for _, ch := range "nope" {
		key(terminal.KeyRune, ch)
	}
	key(terminal.KeyEnter, 0)
	row := menuRow(ctx, "scenarios/#Other/scenario")
	if configMenu(ctx).Form != nil || !row.Typing || row.Value != "nope" || !strings.HasPrefix(row.Description, "Error: ") {
		t.Fatalf("an unknown scenario in the box: %+v", row)
	}
	key(terminal.KeyUp, 0)
	if r.configForm != nil || menuRow(ctx, "scenarios/#Other/scenario").Typing || ctx.GetOverlaySelection() != "scenarios/start" {
		t.Fatalf("Up left the box to %q, typing %v", ctx.GetOverlaySelection(), menuRow(ctx, "scenarios/#Other/scenario").Typing)
	}
	key(terminal.KeyDown, 0)
	key(terminal.KeyEnter, 0)
	for _, ch := range "tower" {
		key(terminal.KeyRune, ch)
	}
	key(terminal.KeyEnter, 0)
	if ctx.IsOverlayActive() || !slices.Equal(session.calls, []string{"scenario tower"}) {
		t.Fatalf("a known scenario in the box: overlay %v, calls %q", ctx.IsOverlayActive(), session.calls)
	}
}

// TestThePauseFlagsGateTheMenuAndCommandLinePauses: Pause in menu and Pause in
// command line decide whether opening each asks to pause a solo game, the menu's
// change asking at once; p asks for the pause only another ends, and a game waiting
// for its first press refuses :pause and grays the Pause row.
func TestThePauseFlagsGateTheMenuAndCommandLinePauses(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContext(w, 80, 24)
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	key := menuKeys(t, machine, r)
	// asked is what the pause or hold requests of kind asked for since the last call
	asked := func(kind event.EventType) (out []bool) {
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.GamePausePayload); ok && ev.Type == kind {
				out = append(out, p.Paused)
			}
		}
		return out
	}
	r.Execute("pause menu off")
	key(terminal.KeyCtrlG, 0)
	if got := asked(event.EventGamePauseRequest); slices.Contains(got, true) {
		t.Fatalf("with pause in menu off the menu asked for pauses %v", got)
	}
	r.Execute("pause menu on")
	if got := asked(event.EventGamePauseRequest); !slices.Equal(got, []bool{true}) {
		t.Fatalf("turning pause in menu on with the menu open asked for pauses %v", got)
	}
	key(terminal.KeyCtrlG, 0)
	r.Execute("pause command off")
	asked(event.EventGamePauseRequest)
	key(terminal.KeyRune, ':')
	if got := asked(event.EventGamePauseRequest); !ctx.IsCommandMode() || slices.Contains(got, true) {
		t.Fatalf("with pause in command line off: command mode %v, pauses asked %v", ctx.IsCommandMode(), got)
	}
	key(terminal.KeyEscape, 0)
	asked(event.EventGameHoldRequest)

	key(terminal.KeyRune, 'p')
	if got := asked(event.EventGameHoldRequest); !slices.Equal(got, []bool{true}) {
		t.Fatalf("p asked for holds %v, want a pause", got)
	}
	ctx.TimeCtl.HoldAs(engine.HoldStart)
	r.Execute("pause")
	if got := asked(event.EventGameHoldRequest); len(got) != 0 {
		t.Fatalf(":pause while the game waits to start asked for holds %v", got)
	}
	r.Execute("g")
	ctx.SetOverlaySelection("game")
	r.handleOverlayActivate()
	if row := menuRow(ctx, "game/pause"); row.Label != "Pause" || !strings.Contains(row.Disabled, "first press") {
		t.Fatalf("the Pause row while the game waits to start: %+v", row)
	}
}

// TestTheIdentityCommandResetsWhatAWaitingJoinTakes: :identity reset asks the session
// to give up the place a waiting join's game kept, says so, and says why not where
// the session refuses; any other form reads its usage and asks nothing. The menu's
// row runs the same command behind a confirmation, in the start screen's words, and
// is refused with the session's reason.
func TestTheIdentityCommandResetsWhatAWaitingJoinTakes(t *testing.T) {
	ctx := engine.NewGameContext(engine.NewWorld(), 80, 24)
	session := &menuSession{}
	r := NewRouter(ctx, input.NewMachine(), session)

	r.Execute("identity reset")
	if !slices.Equal(session.calls, []string{"identity"}) || !strings.HasPrefix(ctx.GetStatusMessage(), "Identity reset") {
		t.Fatalf(":identity reset made the calls %v and said %q", session.calls, ctx.GetStatusMessage())
	}
	for _, bad := range []string{"identity", "identity new", "identity reset now"} {
		r.Execute(bad)
		if len(session.calls) != 1 || !strings.Contains(ctx.GetStatusMessage(), "Usage: :identity reset") {
			t.Fatalf(":%s made the calls %v and said %q", bad, session.calls, ctx.GetStatusMessage())
		}
	}
	session.identityErr = errors.New("no join is waiting for its press")
	r.Execute("identity reset")
	if got := ctx.GetStatusMessage(); !strings.Contains(got, "no join is waiting for its press") {
		t.Fatalf("a reset the session refuses says %q", got)
	}

	var row *configNode
	for _, section := range r.multiplayerConfigOptions() {
		for i, n := range section.nodes {
			if n.key == "identity" {
				row = &section.nodes[i]
			}
		}
	}
	if row == nil || row.command != "identity reset" || !row.confirm || row.description != parameter.StartAskText {
		t.Fatalf("the menu's identity row is %+v", row)
	}
	if why := row.disabled(ctx); !strings.Contains(why, "o join is waiting for its press") {
		t.Fatalf("with no join waiting the row is refused as %q", why)
	}
	session.identityErr = nil
	if why := row.disabled(ctx); why != "" {
		t.Fatalf("with a join waiting the row is refused as %q", why)
	}
}
