package mode

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
)

// cheatMenu opens the menu on its Game page, keys driving it, the events opening it
// pushed already taken
func cheatMenu(t *testing.T) (*engine.GameContext, *Router, func(terminal.Key, rune)) {
	t.Helper()
	event.EnsureRegistry()
	ctx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, engine.NewManualClock())
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	key := menuKeys(t, machine, r)
	key(terminal.KeyCtrlG, 0)
	ctx.SetOverlaySelection("game")
	key(terminal.KeyEnter, 0)
	ctx.World.Resources.Event.Queue.Consume()
	return ctx, r, key
}

// TestACheatSetsWhatItNamesAndTheMenuStays: Energy, typed in on its row, sets the
// energy, echoes its command line and leaves the menu open on its row with the box
// blank again; a blank box sets nothing, and a word stays in it with the error.
func TestACheatSetsWhatItNamesAndTheMenuStays(t *testing.T) {
	ctx, r, key := cheatMenu(t)
	const row = "game/#Cheats/energy"
	queue := ctx.World.Resources.Event.Queue
	ctx.SetOverlaySelection(row)
	key(terminal.KeyEnter, 0)
	key(terminal.KeyEnter, 0)
	if events := queue.Consume(); len(events) != 0 || !ctx.IsOverlayActive() || r.configForm != nil {
		t.Fatalf("a blank box pushed %+v; the menu open %v, the box %v", events, ctx.IsOverlayActive(), r.configForm != nil)
	}
	key(terminal.KeyEnter, 0)
	for _, ch := range "many" {
		key(terminal.KeyRune, ch)
	}
	key(terminal.KeyEnter, 0)
	if got := menuRow(ctx, row); len(queue.Consume()) != 0 || !got.Typing || got.Value != "many" || !strings.HasPrefix(got.Description, "Error: Energy must be a whole number.") {
		t.Fatalf("a word in the box: %+v", got)
	}
	key(terminal.KeyEscape, 0)
	key(terminal.KeyEnter, 0)
	for _, ch := range "-500" {
		key(terminal.KeyRune, ch)
	}
	key(terminal.KeyEnter, 0)
	events := queue.Consume()
	want := event.EnergySetPayload{Entity: ctx.World.Resources.Player.Entity, Value: -500}
	if len(events) != 1 || *events[0].Payload.(*event.EnergySetPayload) != want {
		t.Fatalf("-500 pushed %+v, want %+v", events, want)
	}
	if got := menuRow(ctx, row); !ctx.IsOverlayActive() || r.configForm != nil || ctx.GetOverlaySelection() != row || got.Typing || got.Value != "" {
		t.Fatalf("after the cheat the menu is open %v on %q, its row %+v", ctx.IsOverlayActive(), ctx.GetOverlaySelection(), got)
	}
	if got := ctx.GetStatusMessage(); got != ":energy -500" {
		t.Fatalf("the cheat echoed %q", got)
	}
}

// TestAHostsCheatSaysItsFormDoneOnce: a host's submit of a cheat sets what it names
// and the next snapshot alone says that form is done, the menu staying open; blank
// charges fill the weapon, seconds want the boost they are for, and heat past
// overheat is refused on the form.
func TestAHostsCheatSaysItsFormDoneOnce(t *testing.T) {
	ctx, r, _ := cheatMenu(t)
	queue := ctx.World.Resources.Event.Queue
	snapshot := func() menuSnapshot {
		t.Helper()
		var s menuSnapshot
		if err := json.Unmarshal(r.MenuSnapshot(), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	submit := func(id string, values ...string) {
		arg, _ := json.Marshal(values)
		r.MenuOp(MenuOp{Op: "submit", ID: id, Arg: string(arg)})
	}

	submit("game/#Cheats/weapon", "ROD", "")
	events := queue.Consume()
	want := event.WeaponSetRequestPayload{Entity: ctx.World.Resources.Player.Entity, Weapon: component.WeaponRod,
		Charges: component.WeaponSpecs[component.WeaponRod].MaxCharges}
	if len(events) != 1 || *events[0].Payload.(*event.WeaponSetRequestPayload) != want {
		t.Fatalf("ROD with blank charges pushed %+v, want %+v", events, want)
	}
	if s := snapshot(); s.Done != "game/#Cheats/weapon" || s.Form != nil || !ctx.IsOverlayActive() {
		t.Fatalf("after the weapon the snapshot says done %q, form %+v; the menu open %v", s.Done, s.Form, ctx.IsOverlayActive())
	}
	if s := snapshot(); s.Done != "" {
		t.Fatalf("the next snapshot says done %q again", s.Done)
	}

	for _, c := range []struct {
		id     string
		values []string
		err    string
	}{
		{"game/#Cheats/boost", []string{"", "30"}, "Name the boost the seconds are for"},
		{"game/#Cheats/boost", []string{"wind", ""}, "Name a boost: surge, guard, gale, blade, quad, chain, sweep"},
		{"game/#Cheats/heat", []string{"201"}, "Heat must be a whole number from 0 to 200"},
	} {
		submit(c.id, c.values...)
		if s := snapshot(); len(queue.Consume()) != 0 || s.Done != "" || s.Form == nil || *s.Form != (menuError{ID: c.id, Error: c.err}) {
			t.Fatalf("%s %q left done %q and form %+v, want %q", c.id, c.values, s.Done, s.Form, c.err)
		}
	}
}

// TestNoCheatsGraysEveryCheat: a run started with -no-cheats shows each cheat row
// disabled with the reason its command gives, and a host's submit sets nothing.
func TestNoCheatsGraysEveryCheat(t *testing.T) {
	ctx, r, _ := cheatMenu(t)
	ctx.NoCheats.Store(true)
	r.RefreshConfigMenu()
	for _, key := range []string{"god", "demon", "energy", "heat", "weapon", "boost"} {
		if got := menuRow(ctx, "game/#Cheats/"+key).Disabled; got != "Cheats unavailable in this run" {
			t.Fatalf("%s reads disabled %q", key, got)
		}
	}
	r.MenuOp(MenuOp{Op: "submit", ID: "game/#Cheats/energy", Arg: `["5"]`})
	if events := ctx.World.Resources.Event.Queue.Consume(); len(events) != 0 {
		t.Fatalf("a refused cheat pushed %+v", events)
	}
}
