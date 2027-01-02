package app

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
)

func telemetryKeySet(reg *status.Registry) []string {
	keys := make([]string, 0, reg.TotalCount())
	for _, typed := range []struct {
		prefix string
		keys   []string
	}{
		{"bool:", reg.Bools.Keys()},
		{"float:", reg.Floats.Keys()},
		{"int:", reg.Ints.Keys()},
		{"string:", reg.Strings.Keys()},
	} {
		for _, key := range typed.keys {
			keys = append(keys, typed.prefix+key)
		}
	}
	slices.Sort(keys)
	return keys
}

func TestTelemetryRegistryStaysFrozenAcrossTicksAndReset(t *testing.T) {
	t.Parallel()
	a, err := NewHeadless(scriptConfig(fixtureSeed))
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()

	reg := a.World().Resources.Status
	if !reg.Frozen() {
		t.Fatal("Scheduler.Prepare did not freeze the status registry")
	}
	want := telemetryKeySet(reg)

	a.Settle()
	a.Tick(4)
	a.Reset(false)
	a.Tick(2)

	if got := telemetryKeySet(reg); !slices.Equal(got, want) {
		t.Fatalf("metric key set changed after freeze:\nwant %v\n got %v", want, got)
	}
	if late := reg.Ints.Get("stat.late").Load(); late != 0 {
		t.Fatalf("stat.late = %d; a metric was registered after Freeze", late)
	}
}

const (
	telemetryResetIntSentinel    int64   = 31337
	telemetryResetFloatSentinel  float64 = 313.37
	telemetryResetStringSentinel string  = "telemetry-reset-sentinel"
)

func persistentTelemetryKey(kind, key string) bool {
	// snapshot.* is what a capture cost this process — the read, the encode, the
	// bytes, the install, the ticks a join had to catch up. It describes a transfer
	// rather than a game, and :new does not undo a join, so it survives a reset for
	// the same reason the corpus fingerprint and the recorder's own counters do.
	// prof.* and proc.* measure the process, which a reset does not restart.
	if strings.HasPrefix(key, "content.") || strings.HasPrefix(key, "rec.") ||
		strings.HasPrefix(key, "stat.") || strings.HasPrefix(key, "snapshot.") ||
		strings.HasPrefix(key, "prof.") || strings.HasPrefix(key, "proc.") {
		return true
	}
	// Who is authoring and under which generation is a property of the session
	// rather than of the run inside it. A reset starts a new run; it does not undo
	// a handoff, restore a lost authority or un-fork a local continuation, so the
	// whole authority card survives one for the same reason a join's counters do.
	if strings.HasPrefix(key, "network.term") || strings.HasPrefix(key, "network.handoff") {
		return true
	}
	switch key {
	case "network.authority", "network.migrations", "network.fork", "network.migrating", "network.evicted", "network.shed":
		return true
	// This instance's own listening port and the addresses it holds belong to the
	// session too: a reset starts a new run inside it and does not unbind a socket
	// or forget where the other participants are.
	case "network.listening", "network.chain":
		return true
	}
	switch kind {
	case "int":
		switch key {
		case "context.frame", "context.screen_h", "context.screen_w", "engine.fps", "engine.speed_pct":
			return true
		}
	case "bool":
		// Host loss changes this process into an explicit local continuation. A
		// game reset starts a new run inside that continuation; it does not restore
		// the missing authority or path, so the player-facing fact must survive.
		return key == "network.host_lost" || key == "network.relay_lost"
	case "string":
		switch key {
		case "context.mode", "engine.breakpoint", "engine.speed":
			return true
		}
	}
	return false
}

func resetBootstrapInt(key string) bool {
	switch key {
	case "audio.mask", "boost.lit",
		"energy.current", "energy.damage_multiplier", "heat.current",
		"event.dispatches", "event.settle_reset",
		"nav.buf_groups_hwm",
		"player.count",
		"spatial.cell_occupancy_hwm", "spatial.position_batch_hwm", "spatial.positions_hwm",
		"storm.buf_ellipse_offsets_hwm":
		return true
	}
	if !strings.HasPrefix(key, "player.") {
		return false
	}
	return strings.HasSuffix(key, ".control") || strings.HasSuffix(key, ".entity") || strings.HasSuffix(key, ".boost.lit") ||
		strings.HasSuffix(key, ".energy.current") || strings.HasSuffix(key, ".heat.current")
}

func TestTelemetrySessionCountersReset(t *testing.T) {
	t.Parallel()
	a, err := NewHeadless(scriptConfig(fixtureSeed))
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()

	// Capture the canonical post-reset values, including live gauges rebuilt by
	// reset bootstrap events. The first reset drains startup-only work; the
	// second establishes the steady reset baseline reproduced below.
	a.Reset(false)
	a.Tick(0)
	a.Reset(false)
	a.Tick(0)
	reg := a.World().Resources.Status
	baselineBools := make(map[string]bool)
	baselineFloats := make(map[string]float64)
	baselineStrings := make(map[string]string)
	reg.Bools.Range(func(key string, v *atomic.Bool) {
		if !persistentTelemetryKey("bool", key) {
			baselineBools[key] = v.Load()
		}
	})
	reg.Floats.Range(func(key string, v *status.AtomicFloat) {
		if !persistentTelemetryKey("float", key) {
			baselineFloats[key] = v.Get()
		}
	})
	reg.Strings.Range(func(key string, v *status.AtomicString) {
		if !persistentTelemetryKey("string", key) {
			baselineStrings[key] = v.Load()
		}
	})

	runScript(t, a)
	a.World().RunSafe(func() {
		reg.Ints.Range(func(key string, v *atomic.Int64) {
			if !persistentTelemetryKey("int", key) {
				v.Store(telemetryResetIntSentinel)
			}
		})
		reg.Bools.Range(func(key string, v *atomic.Bool) {
			if !persistentTelemetryKey("bool", key) {
				v.Store(!baselineBools[key])
			}
		})
		reg.Floats.Range(func(key string, v *status.AtomicFloat) {
			if !persistentTelemetryKey("float", key) {
				v.Set(telemetryResetFloatSentinel)
			}
		})
		reg.Strings.Range(func(key string, v *status.AtomicString) {
			if !persistentTelemetryKey("string", key) {
				v.Store(telemetryResetStringSentinel)
			}
		})
	})

	// Reset dispatches EventGameResetRequest through the system router; Tick(0)
	// services the scheduler reset without advancing the new session.
	a.Reset(false)
	a.Tick(0)

	var stale []string
	reg.Ints.Range(func(key string, v *atomic.Int64) {
		if persistentTelemetryKey("int", key) {
			return
		}
		got := v.Load()
		if got == telemetryResetIntSentinel {
			stale = append(stale, fmt.Sprintf("int:%s=%d (not reset)", key, got))
			return
		}
		if got != 0 && !resetBootstrapInt(key) {
			stale = append(stale, fmt.Sprintf("int:%s=%d, want 0", key, got))
		}
	})
	reg.Bools.Range(func(key string, v *atomic.Bool) {
		if persistentTelemetryKey("bool", key) {
			return
		}
		if got, want := v.Load(), baselineBools[key]; got != want {
			stale = append(stale, fmt.Sprintf("bool:%s=%t, want %t", key, got, want))
		}
	})
	reg.Floats.Range(func(key string, v *status.AtomicFloat) {
		if persistentTelemetryKey("float", key) {
			return
		}
		if got, want := v.Get(), baselineFloats[key]; got != want {
			stale = append(stale, fmt.Sprintf("float:%s=%g, want %g", key, got, want))
		}
	})
	reg.Strings.Range(func(key string, v *status.AtomicString) {
		if persistentTelemetryKey("string", key) {
			return
		}
		if got, want := v.Load(), baselineStrings[key]; got != want {
			stale = append(stale, fmt.Sprintf("string:%s=%q, want %q", key, got, want))
		}
	})
	if len(stale) != 0 {
		t.Fatalf("session metrics survived reset: %v", stale)
	}
}

func TestTelemetryHeadlessSessionReportsActivity(t *testing.T) {
	t.Parallel()
	a, err := NewHeadless(scriptConfig(fixtureSeed))
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()

	runScript(t, a)
	a.Tick(parameter.StatSnapshotTicks)

	reg := a.World().Resources.Status
	for _, key := range []string{
		"engine.ticks",
		"entity.created_total",
		"event.dispatches",
		"event.settle_pre",
		"spatial.positions_hwm",
	} {
		if got := reg.Ints.Get(key).Load(); got == 0 {
			t.Errorf("%s remained zero in an active headless session", key)
		}
	}
	if got := reg.Strings.Get("event.dispatch_by_type").Load(); got == "" || got == "-" {
		t.Errorf("event.dispatch_by_type was not published: %q", got)
	}
	if got, want := reg.Ints.Get("entity.count").Load(), int64(a.World().Positions.CountEntities()); got != want {
		t.Errorf("entity.count = %d, live position count = %d", got, want)
	}
	if got, want := reg.Ints.Get("event.queue_len").Load(), int64(a.World().Resources.Event.Queue.Len()); got != want {
		t.Errorf("event.queue_len = %d, live queue length = %d", got, want)
	}
	requests := reg.Ints.Get("death.batch_count").Load()
	entities := reg.Ints.Get("death.batch_entities_total").Load()
	entitiesPerRequest := float64(0)
	if requests != 0 {
		entitiesPerRequest = float64(entities) / float64(requests)
	}
	t.Logf("headless telemetry: ticks=%d dispatches=%d entities=%d created=%d typing=%d/%d",
		reg.Ints.Get("engine.ticks").Load(), reg.Ints.Get("event.dispatches").Load(),
		reg.Ints.Get("entity.count").Load(), reg.Ints.Get("entity.created_total").Load(),
		reg.Ints.Get("typing.correct").Load(), reg.Ints.Get("typing.errors").Load())
	t.Logf("death requests: count=%d entities=%d entities_per_request=%.2f silent=%d flash=%d blossom=%d decay=%d fadeout=%d dust=%d other=%d",
		requests, entities, entitiesPerRequest,
		reg.Ints.Get("death.batch_silent").Load(), reg.Ints.Get("death.batch_flash").Load(),
		reg.Ints.Get("death.batch_blossom").Load(), reg.Ints.Get("death.batch_decay").Load(),
		reg.Ints.Get("death.batch_fadeout").Load(), reg.Ints.Get("death.batch_dust").Load(),
		reg.Ints.Get("death.batch_other").Load())
}

func TestTelemetryGroupsFitOverlayCards(t *testing.T) {
	t.Parallel()
	a, err := NewHeadless(scriptConfig(fixtureSeed))
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()
	a.Settle()

	seen := make(map[string]bool)
	var kills []string
	for _, view := range a.World().Resources.Status.Views() {
		seen[view.Name()] = true
		if view.Len() > parameter.OverlayCardMaxEntries {
			t.Errorf("telemetry group %q has %d entries, max %d",
				view.Name(), view.Len(), parameter.OverlayCardMaxEntries)
		}
		for i := range view.Len() {
			if view.Name() == "kills" {
				kills = append(kills, view.MetricName(i))
			}
		}
	}
	for _, want := range []string{
		"adapt.buffers", "combat.absorbed.attacker", "combat.damage.defender",
		"combat.rejects", "death.batch", "event.settle", "eye.ga", "fsm.main",
		"network.session", "player.0", "player.0.roster", "player.0.weapon", "storm.protection",
		"behavior", "behavior.runner_gale", "behavior.runner_gale.state", "kills",
	} {
		if !seen[want] {
			t.Errorf("semantic telemetry group %q is missing", want)
		}
	}
	// The kills card is the code species' and the sums, a program's tally its own card's
	want := []string{"total", "uncredited"}
	for _, name := range component.SpeciesNames[component.SpeciesNone+1:] {
		want = append(want, name)
	}
	slices.Sort(want)
	if !slices.Equal(kills, want) {
		t.Errorf("the kills card holds %v, want %v", kills, want)
	}
	visiblePlayers := make(map[string]bool)
	for _, view := range a.World().Resources.Status.VisibleViews() {
		if strings.HasPrefix(view.Name(), "player.") && view.Name() != "player.0" &&
			view.Name() != "player.0.roster" && view.Name() != "player.0.weapon" {
			t.Errorf("inactive roster group %q is visible", view.Name())
		}
		if strings.HasPrefix(view.Name(), "player.0") {
			visiblePlayers[view.Name()] = true
		}
	}
	for _, want := range []string{"player.0", "player.0.roster", "player.0.weapon"} {
		if !visiblePlayers[want] {
			t.Errorf("active roster group %q is hidden", want)
		}
	}
}

// TestTelemetryFilterNarrowsCardsUntilTheOverlayCloses drives the filter through
// the router: every card left matches the query, a new pin turns the HUD on, and
// closing the overlay drops the query so the next open is unfiltered.
func TestTelemetryFilterNarrowsCardsUntilTheOverlayCloses(t *testing.T) {
	t.Parallel()
	a, err := NewHeadless(scriptConfig(fixtureSeed))
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()
	ctx := a.Context()
	r := newScriptRunner(t, a)

	r.step(1, intentModeSwitch(input.ModeTargetCommand))
	r.step(1, intentCommandBody("t")...)
	all := len(ctx.GetOverlayContent().Cards())

	edit := []*input.Intent{{Type: input.IntentOverlayFilter}}
	for _, c := range "ENGINE" {
		edit = append(edit, intentTextChar(c))
	}
	r.step(1, append(edit, &input.Intent{Type: input.IntentTextConfirm})...)
	cards := ctx.GetOverlayContent().Cards()
	if len(cards) == 0 || len(cards) >= all || ctx.IsOverlayFilterEditing() {
		t.Fatalf("filter kept %d of %d cards, editing=%v", len(cards), all, ctx.IsOverlayFilterEditing())
	}
	for _, c := range cards {
		if !strings.Contains(c.Key, "engine") && !slices.ContainsFunc(c.Entries, func(e core.CardEntry) bool {
			return strings.Contains(e.Key, "engine")
		}) {
			t.Errorf("card %q does not match the filter", c.Key)
		}
	}

	r.step(1, &input.Intent{Type: input.IntentOverlayActivate})
	if !ctx.OverlayHUD.Load() || len(ctx.OverlayPins()) != 1 {
		t.Fatalf("pin %v left the HUD off", ctx.OverlayPins())
	}

	r.step(1, intentOverlayClose())
	if ctx.OverlayFilter() != "" || ctx.GetMode() != core.ModeNormal {
		t.Fatalf("close left filter %q in mode %d", ctx.OverlayFilter(), ctx.GetMode())
	}
}

// TestAPurgeReturnsTheOperatorSettingsToTheirDefaults: a plain reset keeps free
// mouse, auto-fire and the rate as the player set them; :new! returns all three to
// what the run started with.
func TestAPurgeReturnsTheOperatorSettingsToTheirDefaults(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x0A51, 120, 40)
	defer a.Close()
	ctx := a.Context()
	r := newScriptRunner(t, a)
	for _, cmd := range []string{"auto weapon off", "auto special off", "free off", "speed 2", "new"} {
		r.step(1, intentModeSwitch(input.ModeTargetCommand))
		r.step(2, intentCommandBody(cmd)...)
	}
	if ctx.AutoFire.Load() != 0 || ctx.MouseFreeMode.Load() == parameter.DefaultMouseFreeMode ||
		ctx.TimeCtl.Scale() == engine.ScaleNormal {
		t.Fatal("a plain reset touched the player's settings")
	}
	r.step(1, intentModeSwitch(input.ModeTargetCommand))
	r.step(2, intentCommandBody("new!")...)
	if ctx.AutoFire.Load() != engine.AutoFireBoth || ctx.MouseFreeMode.Load() != parameter.DefaultMouseFreeMode ||
		ctx.TimeCtl.Scale() != engine.ScaleNormal {
		t.Fatalf("the purge left auto-fire %d, free mouse %v, rate %s",
			ctx.AutoFire.Load(), ctx.MouseFreeMode.Load(), ctx.TimeCtl.Scale())
	}
}

// TestTheRosterCardsFollowARebindWithoutALifecycleEvent: an installed capture and a
// join's owner binding rewrite the roster without a spawn, despawn or rebind event,
// and the roster cards still follow within a tick. A Wraith reads as one.
func TestTheRosterCardsFollowARebindWithoutALifecycleEvent(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	var e core.Entity
	a.World().RunSafe(func() { e = a.World().Resources.Player.Entity })
	cards := func() [4]int64 {
		return [4]int64{statOf(a, "player.slot"), statOf(a, "player.entity"),
			statOf(a, "player.0.entity"), statOf(a, status.PlayerKey(0, "control"))}
	}
	if got, want := cards(), [4]int64{0, int64(e), int64(e), int64(component.ControlLocal)}; got != want {
		t.Fatalf("player.{slot,entity,0.entity,0.control} = %v, want %v", got, want)
	}

	a.World().RunSafe(a.World().DisownCursors)
	a.Tick(1)
	if got, want := cards(), [4]int64{-1, 0, int64(e), int64(component.ControlRemote)}; got != want {
		t.Fatalf("after the rebind, player.{slot,entity,0.entity,0.control} = %v, want %v", got, want)
	}

	a.Context().PushEventOrigin(event.EventCursorWraithRequest, &event.CursorWraithRequestPayload{Slot: 0}, event.OriginDebug)
	a.Settle()
	var wraith bool
	a.World().RunSafe(func() { wraith = a.World().Resources.Status.Bools.Get("player.0.wraith").Load() })
	if !wraith {
		t.Fatal("player.0.wraith is false for a Wraith")
	}
}

// TestEveryParticipantsResourcesAreReported is the multi-cursor half of the resource
// telemetry. Every owner-authored publisher wrote only the cursor it authored, so a
// peer's player.<slot>.* keys were published by nobody and the bare keys were empty
// on every guest. Both halves are checked: each instance reports every slot, and its
// bare key names the cursor it drives rather than slot zero's.
func TestEveryParticipantsResourcesAreReported(t *testing.T) {
	t.Parallel()
	host, guest := pair(t, 11, 0)
	hostCursor, _ := mirrorCursors(t, host, guest)
	var guestCursor core.Entity
	guest.World().RunSafe(func() { guestCursor = guest.World().Resources.Player.Entity })

	for _, p := range []struct {
		app    *App
		cursor core.Entity
		energy int
	}{{host, hostCursor, 10000}, {guest, guestCursor, 7000}} {
		p.app.Context().PushEventOrigin(event.EventEnergySetRequest,
			&event.EnergySetPayload{Entity: p.cursor, Value: p.energy}, event.OriginDebug)
		p.app.Settle()
	}
	for range 60 {
		tickAll([]*App{host, guest})
	}
	// A sync lands in its receiver's tick body after the systems published, so the
	// receiver reports it a tick on, and the host commits a guest's to the tick after
	// the one it arrives in: each value is read where its owner published it
	slot0 := status.PlayerKey(0, "energy.current")
	slot1 := status.PlayerKey(1, "energy.current")
	hostOwn, guestOwn := statOf(host, slot0), statOf(guest, slot1)
	guest.Tick(1)
	host.Tick(2)
	if got := statOf(guest, slot0); hostOwn == 0 || got != hostOwn {
		t.Fatalf("%s = %d on the host and %d on the guest, want one non-zero value", slot0, hostOwn, got)
	}
	if got := statOf(host, slot1); guestOwn == 0 || got != guestOwn {
		t.Fatalf("%s = %d on the guest and %d on the host, want one non-zero value", slot1, guestOwn, got)
	}
	if got, want := statOf(host, "energy.current"), statOf(host, slot0); got != want {
		t.Fatalf("the host's bare energy.current = %d, want its own slot's %d", got, want)
	}
	if got, want := statOf(guest, "energy.current"), statOf(guest, slot1); got != want {
		t.Fatalf("the guest's bare energy.current = %d, want its own slot's %d", got, want)
	}
	if statOf(guest, "energy.current") == statOf(guest, slot0) {
		t.Fatal("the guest's bare energy.current still names the coordinator's cursor")
	}

	// The drain is the reason the keys matter: it is the one delta class no player
	// action produces, so a counter is what separates "stopped" from "working".
	for _, p := range []struct {
		name string
		app  *App
	}{{"host", host}, {"guest", guest}} {
		if statOf(p.app, "energy.passive_count") == 0 {
			t.Fatalf("%s reported no passive drain across 60 ticks", p.name)
		}
	}
}

// TestABreakpointPausesOnTheCommandLineEveryRun: a standing breakpoint pauses the
// run where it matches and opens the command line, leaving the line resumes play,
// and it holds across a new game.
func TestABreakpointPausesOnTheCommandLineEveryRun(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, fixtureSeed, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	injectExCommand(t, a, "d break stat engine.ticks ge 60")
	injectExCommand(t, a, "d break region MAIN")
	hit := func(what string) {
		t.Helper()
		for i := range 80 {
			if i > 0 && a.ctx.TimeCtl.IsPaused() {
				break
			}
			a.Tick(1) // the first also runs a pending reset
		}
		a.processInputTick()
		if !a.ctx.TimeCtl.IsPaused() || a.ctx.GetMode() != core.ModeCommand {
			t.Fatalf("the %s breakpoint left the run paused %t in mode %d", what, a.ctx.TimeCtl.IsPaused(), a.ctx.GetMode())
		}
		inject(t, a, intentEscape())
		if a.ctx.TimeCtl.IsPaused() {
			t.Fatalf("leaving the command line after the %s breakpoint did not resume", what)
		}
	}
	hit("stat")
	a.Reset(false)
	hit("region")
	hit("stat")
}

// TestASteadyRunWritesNoRecordATickAtInfo: a run logging at INFO, its status
// snapshot at the default period, writes what changed and its periodic groups alone:
// over twenty periods of play a record a tick, or every snapshot group at INFO, would
// write thousands, where the run's own records stay a few each period.
func TestASteadyRunWritesNoRecordATickAtInfo(t *testing.T) {
	// Not parallel: it runs the process's one log sink.
	vlog.Configure(vlog.Config{Dir: t.TempDir(), Level: "info", Scope: "all"})
	path, err := vlog.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlog.Shutdown(time.Second); vlog.Configure(vlog.Config{}) })
	const periods = 20
	// In a bubble, whose clock stands while the run computes: by a busy machine's own a lock is
	// held too long, and the flight recorder writes the window around it, over a hundred records.
	synctest.Test(t, func(t *testing.T) {
		a, err := newDriven(runConfig{Config: Config{Mode: ModeHeadless, Seed: 42, Width: 160, Height: 50,
			Resources: resource.Options{Embedded: true}}, wiring: wiring{log: vlog.NewLog("steady")}})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		a.Tick(periods * parameter.StatSnapshotTicks)
	})
	vlog.Shutdown(time.Second)

	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	written, total := map[string]int{}, 0
	for _, line := range strings.Split(string(text), "\n") {
		if strings.Contains(line, `"level":"INFO"`) && strings.Contains(line, `"instance":"steady"`) {
			var r struct {
				Sub    string         `json:"sub"`
				Fields map[string]any `json:"fields"`
			}
			_ = json.Unmarshal([]byte(line), &r)
			written[fmt.Sprint(r.Sub, " ", r.Fields["msg"])]++
			total++
		}
	}
	if total > periods*10 {
		t.Fatalf("%d INFO records over %d snapshot periods, past %d: %v", total, periods, periods*10, written)
	}
}
