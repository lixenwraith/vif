package mode_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/vlog"

	"github.com/lixenwraith/vif/internal/help"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/mode"
)

// TestCommandsDocumented asserts every documented command exists. The reverse
// direction is not asserted: aliases are deliberately undocumented.
func TestCommandsDocumented(t *testing.T) {
	known := make(map[string]struct{}, len(mode.CommandNames()))
	for _, n := range mode.CommandNames() {
		known[n] = struct{}{}
	}

	for _, topic := range help.Topics(input.DefaultKeyTable()) {
		for _, e := range topic.Entries {
			for tok := range strings.FieldsSeq(e.Keys) {
				name, ok := strings.CutPrefix(tok, ":")
				if !ok || name == "" {
					continue // Bare ':' is the mode-switch key, not a command
				}
				if strings.ContainsAny(name, "{<") {
					continue // Placeholder, e.g. :{command}
				}
				if _, exists := known[name]; !exists {
					t.Errorf("%s: documented command %q does not exist", topic.Title, tok)
				}
			}
		}
	}

}

// TestAutoFireFiresWhatEachSwitchHasOn: a turns weapon auto-fire over and s special
// auto-fire, neither changing the mode, and each auto-fire tick asks for what is on
// alone; :auto names a kind and turns it on, off or over, any other form changing
// nothing, and in Insert both keys type.
func TestAutoFireFiresWhatEachSwitchHasOn(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	machine := input.NewMachine()
	router := mode.NewRouter(ctx, machine, nil)
	if _, ok := input.ActionEntry("append"); ok {
		t.Fatal("deprecated append action is still registered")
	}
	for _, tc := range []struct {
		key             rune
		state           uint32
		weapon, special bool
	}{
		{0, engine.AutoFireBoth, true, true},
		{'a', engine.AutoFireSpecial, false, true},
		{'s', 0, false, false},
		{'a', engine.AutoFireWeapon, true, false},
		{'s', engine.AutoFireBoth, true, true},
	} {
		if tc.key != 0 {
			intent := machine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: tc.key})
			if intent == nil {
				t.Fatalf("%c made no intent", tc.key)
			}
			router.Handle(intent)
			if !ctx.IsNormalMode() || len(w.Resources.Event.Queue.Consume()) != 0 {
				t.Fatalf("%c changed mode or emitted", tc.key)
			}
		}
		if ctx.AutoFire.Load() != tc.state {
			t.Fatalf("after %q auto-fire = %d, want %d", tc.key, ctx.AutoFire.Load(), tc.state)
		}
		ctx.TimeCtl.Step(parameter.AutoFireInterval)
		router.ProcessInputTick()
		var weapon, special int
		for _, ev := range w.Resources.Event.Queue.Consume() {
			switch ev.Type {
			case event.EventWeaponFireRequest:
				weapon++
			case event.EventFireSpecialRequest:
				special++
			}
		}
		if (weapon == 1) != tc.weapon || (special == 1) != tc.special || weapon > 1 || special > 1 {
			t.Fatalf("auto-fire %d: weapon=%d special=%d", tc.state, weapon, special)
		}
	}
	for _, tc := range []struct {
		command string
		state   uint32
	}{
		{"auto weapon off", engine.AutoFireSpecial}, {"auto special", 0}, {"auto Special on", engine.AutoFireSpecial},
		{"auto weapon", engine.AutoFireBoth}, {"auto", engine.AutoFireBoth}, {"auto main", engine.AutoFireBoth},
		{"auto weapon sideways", engine.AutoFireBoth}, {"auto special off extra", engine.AutoFireBoth},
	} {
		router.Execute(tc.command)
		if ctx.AutoFire.Load() != tc.state {
			t.Fatalf("%q left %d, want %d", tc.command, ctx.AutoFire.Load(), tc.state)
		}
	}
	machine.SetMode(input.ModeInsert)
	for _, key := range []rune{'a', 's'} {
		if intent := machine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: key}); intent == nil || intent.Type != input.IntentTextChar || intent.Char != key {
			t.Fatalf("insert-mode %c = %+v, want text", key, intent)
		}
	}
}

// TestACaptureLandsInTheLogDirectory: :d heap writes where the process's log directory
// was set, with a logger in the build or none, and nowhere of its own choosing.
func TestACaptureLandsInTheLogDirectory(t *testing.T) {
	if !paths.ExternalFiles() {
		t.Skip("a browser writes no file")
	}
	dir := t.TempDir()
	vlog.Configure(vlog.Config{Dir: dir})
	t.Cleanup(func() { vlog.Configure(vlog.Config{}) })
	ctx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, engine.NewManualClock())
	mode.NewRouter(ctx, input.NewMachine(), nil).Execute("d heap")
	for end := time.Now().Add(5 * time.Second); !strings.HasPrefix(ctx.GetStatusMessage(), "Heap profile ") && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond) // written off the command's goroutine
	}
	if want := "Heap profile saved to " + dir + string(filepath.Separator); !strings.HasPrefix(ctx.GetStatusMessage(), want) {
		t.Fatalf("the bar reads %q; want %q and its file", ctx.GetStatusMessage(), want)
	}
}

// TestBoostNamesAKindAndItsSeconds: :boost alone lights the surge at full heat; a
// kind named lights for its own time, or the seconds after it, and one unknown or a
// time out of range is refused; a tune's families are spelled by name
func TestBoostNamesAKindAndItsSeconds(t *testing.T) {
	event.EnsureRegistry()
	w := engine.NewWorld()
	ctx := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	router := mode.NewRouter(ctx, input.NewMachine(), nil)
	lit := func(command string) (grants []event.BoostActivatePayload, others int) {
		router.Execute(command)
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.BoostActivatePayload); ok {
				grants = append(grants, *p)
			} else {
				others++
			}
		}
		return grants, others
	}
	for command, want := range map[string]event.BoostActivatePayload{
		"boost":          {Kind: component.BoostSurge, Duration: parameter.BoostBaseDuration},
		"boost gale":     {Kind: component.BoostGale},
		"boost Quad 2.5": {Kind: component.BoostQuad, Duration: 2500 * time.Millisecond},
	} {
		if grants, others := lit(command); len(grants) != 1 || grants[0] != want || (others == 1) != (command == "boost") {
			t.Fatalf(":%s granted %+v beside %d other events, want %+v, and full heat with the surge alone", command, grants, others, want)
		}
	}
	for _, command := range []string{"boost wind", "boost gale 0", "boost gale 2 3"} {
		if grants, others := lit(command); len(grants)+others != 0 || !strings.Contains(ctx.GetStatusMessage(), "Usage: :boost") {
			t.Fatalf(":%s granted %+v and answered %q, want its usage alone", command, grants, ctx.GetStatusMessage())
		}
	}

	router.Execute(`emit BoostTuneRequest { kind = "quad", scale = 2, attacks = ["tracer", "lightning"] }`)
	want := event.BoostTunePayload{Kind: component.BoostQuad, Scale: 2,
		Attacks: component.AttackMaskOf(component.CombatAttackTracer, component.CombatAttackLightning)}
	if events := w.Resources.Event.Queue.Consume(); len(events) != 1 || *events[0].Payload.(*event.BoostTunePayload) != want {
		t.Fatalf("the tune pushed %+v, want %+v: %q", events, want, ctx.GetStatusMessage())
	}
}

// TestEmitSpellsAPayloadsEnumsByName: :emit decodes its payload as a scenario's
// EmitEvent does, so a loot kind takes its name, the code's or one the scenario
// declares, and a key no field takes is refused
func TestEmitSpellsAPayloadsEnumsByName(t *testing.T) {
	event.EnsureRegistry()
	w := engine.NewWorld()
	w.Resources.Loot = component.LootSet{Kinds: []component.LootKind{{LootSpec: component.LootSpec{Name: "upgrade"}}}}
	ctx := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	router := mode.NewRouter(ctx, input.NewMachine(), nil)
	for _, tc := range []struct {
		name string
		want event.LootSpawnRequestPayload
	}{
		{"gun", event.LootSpawnRequestPayload{Type: component.LootGun, X: 3, Y: 4}},
		{"upgrade", event.LootSpawnRequestPayload{Type: component.LootCount, X: 5, Y: 6}},
	} {
		router.Execute(fmt.Sprintf(`emit LootSpawnRequest { type = %q, x = %d, y = %d }`, tc.name, tc.want.X, tc.want.Y))
		events := w.Resources.Event.Queue.Consume()
		if len(events) != 1 {
			t.Fatalf(":emit %s pushed %d events, want one: %q", tc.name, len(events), ctx.GetStatusMessage())
		}
		if p, ok := events[0].Payload.(*event.LootSpawnRequestPayload); !ok || *p != tc.want {
			t.Fatalf(":emit %s pushed %+v, want %+v", tc.name, events[0].Payload, tc.want)
		}
	}

	router.Execute(`emit LootSpawnRequest { kind = "upgrade" }`)
	if n := len(w.Resources.Event.Queue.Consume()); n != 0 || !strings.Contains(ctx.GetStatusMessage(), `"kind"`) {
		t.Fatalf("an unknown key pushed %d events and answered %q", n, ctx.GetStatusMessage())
	}
}
