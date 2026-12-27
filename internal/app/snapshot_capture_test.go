package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
)

// TestCaptureReconstructsTheSharedWorld is the construction proof at its simplest: a
// capture encoded, decoded and installed into a run that had reached a different
// state leaves that run's shared surface equal to the sender's. Equality is asserted
// on SnapshotShared rather than on bytes — two worlds holding the same state through
// different insertion histories are the same world.
func TestCaptureReconstructsTheSharedWorld(t *testing.T) {
	t.Parallel()
	origin := mustHeadless(t, 0x5A4E, 120, 40)
	defer origin.Close()
	receiver := mustHeadless(t, 0x5A4E, 120, 40)
	defer receiver.Close()

	tickUntilCursor(t, origin)
	tickUntilCursor(t, receiver)

	// Drive the two apart, so an install that did nothing would be visible.
	origin.Tick(180)
	receiver.Tick(40)
	if !sharedSurfacesDiffer(origin, receiver) {
		t.Fatal("the two runs already agree; the install would prove nothing")
	}

	cap, err := origin.CaptureShared()
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	encoded, err := snapshot.EncodeCapture(cap)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := snapshot.DecodeCapture(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := receiver.InstallShared(decoded); err != nil {
		t.Fatalf("install: %v", err)
	}

	if idx, lx, ly, differs := snapshot.FirstDiff(origin.SnapshotShared(), receiver.SnapshotShared()); differs {
		t.Fatalf("installed world differs at line %d\n  origin:   %s\n  receiver: %s", idx, lx, ly)
	}
}

// TestCaptureStagingIgnoresLocalRuntimeOptions reproduces the join failure caused
// by copying a presenting guest's whole Config into its internal headless staging
// world. Presentation, input, audio and operator/session options describe the live
// process; only simulation resources and identity may reach capture resolution.
func TestCaptureStagingIgnoresLocalRuntimeOptions(t *testing.T) {
	t.Parallel()
	const seed = 0xC0104
	source := mustHeadless(t, seed, 120, 40)
	t.Cleanup(source.Close)
	tickUntilCursor(t, source)
	cap := mustCaptureShared(t, source)

	for _, tc := range []struct {
		name string
		mode terminal.ColorMode
	}{
		{name: "true color", mode: terminal.ColorModeTrueColor},
		{name: "256 color", mode: terminal.ColorMode256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receiver := mustHeadless(t, seed, 120, 40)
			t.Cleanup(receiver.Close)

			// These values stand in for valid options already consumed by a live
			// ModePlay guest. Their paths need not exist here: a staging world must
			// neither validate nor open any of them.
			receiver.cfg.ColorMode = tc.mode
			receiver.cfg.ColorModeSet = true
			receiver.cfg.AudioBackend = "local-audio"
			receiver.cfg.Play.Sfx, receiver.cfg.Play.SfxVolume = false, 0.125
			receiver.cfg.Resources.Keymap = "local-keymap.toml"
			receiver.cfg.Resources.Music = "local-music.toml"
			receiver.cfg.Resources.Sounds = "local-sounds.toml"
			receiver.cfg.Membership.SessionName = "local-session"
			receiver.cfg.Membership.ListenAddress = "127.0.0.1:7777"
			receiver.cfg.Membership.Migrate = true

			staged, err := receiver.StageShared(cap)
			if err != nil {
				t.Fatalf("stage with explicit local options: %v", err)
			}
			stageCfg := stagingOf(staged).cfg
			if stageCfg.ColorModeSet || stageCfg.AudioBackend != "" || stageCfg.Play != paths.DefaultPlay() ||
				stageCfg.Resources.Keymap != "" ||
				stageCfg.Resources.Music != "" || stageCfg.Resources.Sounds != "" ||
				stageCfg.Membership.SessionName != "" || stageCfg.Membership.ListenAddress != "" ||
				stageCfg.Membership.Migrate {
				t.Fatalf("staging inherited local runtime options: %+v", stageCfg)
			}
			if stageCfg.Seed != receiver.cfg.Seed || stageCfg.Session != cap.Header.Session ||
				stageCfg.Resources.Embedded != receiver.cfg.Resources.Embedded {
				t.Fatalf("staging lost simulation identity: %+v", stageCfg)
			}
			if err := staged.Commit(); err != nil {
				t.Fatalf("commit: %v", err)
			}
		})
	}
}

// TestAStagingWorldPlaysItsRunsTick: a projection re-runs ticks on the staging
// world, so it is built on its run's tick, which an install does not write.
func TestAStagingWorldPlaysItsRunsTick(t *testing.T) {
	t.Parallel()
	const seed, tick = 0x71C5, 20 * time.Millisecond
	run := func() *App {
		a, err := NewHeadless(Config{Seed: seed, Width: 120, Height: 40, TickInterval: tick,
			Resources: resource.Options{Embedded: true}})
		if err != nil {
			t.Fatalf("headless: %v", err)
		}
		t.Cleanup(a.Close)
		return a
	}
	source, receiver := run(), run()
	tickUntilCursor(t, source)
	staged, err := receiver.StageShared(mustCaptureShared(t, source))
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	defer staged.Discard()
	if got := stagingOf(staged).world.TickInterval(); got != tick {
		t.Fatalf("the staging world of a run ticking at %s ticks at %s", tick, got)
	}
}

// TestCorrectionReconcilesPersistentLocalFSMEffects covers the multiplayer stall
// that a shared-world comparison could not see. The authoritative capture can
// jump over the transition that released a player-local drain/grayout hold; the
// shared FSM then looks correct while that participant can no longer spawn drains
// and therefore cannot advance the encounter again.
func TestCorrectionReconcilesPersistentLocalFSMEffects(t *testing.T) {
	t.Parallel()
	const seed = 0xC011EC7
	source := mustHeadless(t, seed, 120, 40)
	defer source.Close()
	receiver := mustHeadless(t, seed, 120, 40)
	defer receiver.Close()
	tickUntilCursor(t, source)
	tickUntilCursor(t, receiver)

	var cursor core.Entity
	source.World().RunSafe(func() {
		cursor = source.World().Resources.Player.Slot(0)
		source.World().Resources.Status.Ints.Get("kills.drain").Store(9)
	})
	source.Context().PushCrossing(event.EventDrainDefeated,
		&event.DrainDefeatedPayload{Entity: cursor})
	source.Settle()
	source.Tick(1) // publishes DrainSystem's local hold telemetry
	if quasarState(source) == "-" || !grayedOut(source) || !drainsPaused(source) {
		t.Fatalf("source did not enter the quasar hold: state=%s grayout=%v paused=%v",
			quasarState(source), grayedOut(source), drainsPaused(source))
	}

	active, err := source.CaptureShared()
	if err != nil {
		t.Fatalf("capture active quasar: %v", err)
	}
	staged, err := receiver.StageShared(active)
	if err != nil {
		t.Fatalf("stage active quasar: %v", err)
	}
	if grayedOut(receiver) || drainsPaused(receiver) {
		t.Fatal("staging changed the live participant before commit")
	}
	if err := staged.Commit(); err != nil {
		t.Fatalf("commit active quasar: %v", err)
	}
	receiver.Settle()
	receiver.Tick(1)
	if quasarState(receiver) == "-" || !grayedOut(receiver) || !drainsPaused(receiver) {
		t.Fatalf("active correction did not establish local holds: state=%s grayout=%v paused=%v",
			quasarState(receiver), grayedOut(receiver), drainsPaused(receiver))
	}

	// Retire the region authoritatively. The receiver never observes this state
	// transition; its next capture simply has no quasar region.
	for range 20 {
		if quasarState(source) != "QuasarFuse" {
			break
		}
		source.Tick(1)
	}
	if state := quasarState(source); state == "-" || state == "QuasarFuse" {
		t.Fatalf("source quasar never reached its killable cycle: %s", state)
	}
	source.Context().PushEventDomain(event.EventSpeciesKilled, &event.SpeciesKilledPayload{
		KillerEntity: cursor,
		Species:      component.SpeciesQuasar,
	}, core.DomainShared)
	source.Settle()
	source.Tick(1)
	if quasarState(source) != "-" || grayedOut(source) || drainsPaused(source) {
		t.Fatalf("source did not leave the quasar hold: state=%s grayout=%v paused=%v",
			quasarState(source), grayedOut(source), drainsPaused(source))
	}

	recovered, err := source.CaptureShared()
	if err != nil {
		t.Fatalf("capture retired quasar: %v", err)
	}
	staged, err = receiver.StageShared(recovered)
	if err != nil {
		t.Fatalf("stage retired quasar: %v", err)
	}
	if !grayedOut(receiver) || !drainsPaused(receiver) {
		t.Fatal("staging released the live participant's holds before commit")
	}
	if err := staged.Commit(); err != nil {
		t.Fatalf("commit retired quasar: %v", err)
	}
	receiver.Settle()
	receiver.Tick(1)
	if quasarState(receiver) != "-" || grayedOut(receiver) || drainsPaused(receiver) {
		t.Fatalf("retirement correction stranded local holds: state=%s grayout=%v paused=%v",
			quasarState(receiver), grayedOut(receiver), drainsPaused(receiver))
	}
}

// TestCaptureCarriesEveryDeclaredSystem asserts the capture actually contains
// what the manifest declares. A capture that quietly omitted a carrier would
// install a world whose learned routing or maze generator is this instance's
// rather than the sender's, and nothing in the shared digest hashes either.
func TestCaptureCarriesEveryDeclaredSystem(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x5A4E, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	a.Tick(20)

	cap, err := a.CaptureShared()
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	present := make(map[string]bool, len(cap.Systems))
	for _, rec := range cap.Systems {
		present[rec.System] = true
		if len(rec.Data) == 0 {
			t.Errorf("%s: capture carries an empty record", rec.System)
		}
	}

	declared := 0
	for name, profile := range manifest.SnapshotDeclarations() {
		if profile != engine.SnapshotState {
			continue
		}
		declared++
		if !present[name] {
			t.Errorf("%s declares snapshot state but is missing from the capture", name)
		}
	}
	if declared == 0 {
		t.Fatal("no system declares snapshot state; the check passed vacuously")
	}

	// A floor rather than a count: streams are issued lazily, but a Shared draw
	// that moved to a system's Player stream would silently stop being restorable
	// and drop below it. Which domain a capture may carry is D-8's rule, pinned in
	// TestCorrectionLeavesPlayerStreamsAlone.
	if len(cap.Streams) < 8 {
		t.Errorf("capture carries %d shared RNG streams; the run issues more", len(cap.Streams))
	}
}

// TestACaptureExcludesThePlayerDomainByStoreAndByReference pins the boundary at both
// levels it can be crossed. Every store loop skips player-domain entities by
// construction, which is the first assertion; the second is on the *reference*, since
// a shared component field is free to hold whatever entity its writer put there. It
// is made by reflection, so a new field on any shared component is covered.
func TestACaptureExcludesThePlayerDomainByStoreAndByReference(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x5A4E, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	a.Tick(120)

	// The cursor is armed because the reference check needs a shared entity that
	// *has* something player-domain to point at: an unarmed run holds no orbs and the
	// walk would pass over an empty array.
	var cursor core.Entity
	a.World().RunSafe(func() { cursor = a.World().Resources.Player.Slot(0) })
	for _, wt := range []component.WeaponType{component.WeaponRod, component.WeaponLauncher, component.WeaponDisruptor} {
		a.Context().PushLocal(event.EventWeaponAddRequest,
			&event.WeaponAddRequestPayload{Entity: cursor, Weapon: wt})
	}
	a.Settle()
	a.Tick(2)
	if got := orbsPerWeapon(a, cursor); got != [component.WeaponCount]int{1, 1, 1} {
		t.Fatalf("orbs = %v; the reference walk would have no player entity to find", got)
	}

	cap, err := a.CaptureShared()
	if err != nil {
		t.Fatalf("capture: %v", err)
	}

	var player int
	for _, e := range cap.World.Positions {
		if e.Entity.Domain() != core.DomainShared {
			player++
		}
	}
	if player > 0 {
		t.Fatalf("%d player-domain placements reached the capture", player)
	}
	if found := namedPlayerEntities(reflect.ValueOf(cap.World), "world"); len(found) > 0 {
		sort.Strings(found)
		t.Fatalf("a capture names player-domain entities:\n  %s", strings.Join(found, "\n  "))
	}

	// Non-vacuous: the run must actually hold player-domain entities.
	var live int
	a.World().RunSafe(func() {
		for _, e := range a.World().Positions.Entities() {
			if e.Domain() != core.DomainShared {
				live++
			}
		}
	})
	if live == 0 {
		t.Fatal("the run holds no player-domain entities; the exclusion proves nothing")
	}
}

// namedPlayerEntities walks a value and returns the path of every core.Entity in it
// that names a player-domain entity. Zero is not one: it is the absence of a
// reference, which several shared components use as a sentinel.
func namedPlayerEntities(v reflect.Value, path string) []string {
	if v.Type() == reflect.TypeOf(core.Entity(0)) {
		if e := core.Entity(v.Uint()); e != 0 && e.Domain() != core.DomainShared {
			return []string{path + " = " + strconv.FormatUint(uint64(e), 10) +
				" (domain " + strconv.Itoa(int(e.Domain())) + ")"}
		}
		return nil
	}
	var out []string
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			out = append(out, namedPlayerEntities(v.Field(i), path+"."+v.Type().Field(i).Name)...)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			out = append(out, namedPlayerEntities(v.Index(i), path+"["+strconv.Itoa(i)+"]")...)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			out = append(out, namedPlayerEntities(k, path+"<key>")...)
			out = append(out, namedPlayerEntities(v.MapIndex(k), path+"["+k.String()+"]")...)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			out = append(out, namedPlayerEntities(v.Elem(), path)...)
		}
	}
	return out
}

// TestVerifyCaptureRejectsATamperedBody keeps a corrupted or truncated transfer
// from being installed as if it were intact. Integrity and identity answer
// different questions and a capture has to pass both before anything is written.
func TestVerifyCaptureRejectsATamperedBody(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x5A4E, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	a.Tick(30)

	cap, err := a.CaptureShared()
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if err := a.VerifyCapture(cap); err != nil {
		t.Fatalf("a fresh capture failed its own verification: %v", err)
	}

	tampered := cap
	tampered.World.NextEntity += 7
	if err := a.VerifyCapture(tampered); err == nil {
		t.Fatal("a modified body passed the integrity check")
	}

	wrongSeed := cap
	wrongSeed.Header.Seed ^= 1
	// The seed is inside the integrity hash, so restore it there before asserting
	// the identity check is what rejects this one.
	wrongSeed.Header.Integrity, _ = snapshot.Integrity(wrongSeed)
	err = a.VerifyCapture(wrongSeed)
	if err == nil {
		t.Fatal("a capture from a different seed was accepted")
	}
	if !strings.Contains(err.Error(), "seed") {
		t.Fatalf("expected the seed mismatch to be named, got: %v", err)
	}
}

// sharedSurfacesDiffer reports whether two runs disagree on the compared shared
// surface.
func sharedSurfacesDiffer(a, b *App) bool {
	_, _, _, differs := snapshot.FirstDiff(a.SnapshotShared(), b.SnapshotShared())
	return differs
}

// TestInstalledWorldStaysIdenticalForFiveHundredTicks is the continuation proof: not
// that a capture reproduces a world, but that it reproduces a world whose future is
// the same. Everything hidden at the install tick — RNG positions, the maze generator,
// route weights, genetic populations, the recompute phase — decides what follows. The
// player domain is stopped first: crossings are the correction protocol's subject.
func TestInstalledWorldStaysIdenticalForFiveHundredTicks(t *testing.T) {
	t.Parallel()
	for _, seed := range []uint64{0x5A4E, 0xC0FFEE, 0x1234ABCD} {
		t.Run(seedName(seed), func(t *testing.T) {
			origin := mustHeadless(t, seed, 120, 40)
			defer origin.Close()
			receiver := mustHeadless(t, seed, 120, 40)
			defer receiver.Close()

			tickUntilCursor(t, origin)
			tickUntilCursor(t, receiver)

			// Far enough in that species, gold and the escalation FSM are all live,
			// and the two runs are driven apart first so an install that did
			// nothing cannot pass.
			origin.Tick(400)
			receiver.Tick(90)
			if !sharedSurfacesDiffer(origin, receiver) {
				t.Fatal("the two runs already agree; the install would prove nothing")
			}
			quiescePlayerDomain(t, origin)
			quiescePlayerDomain(t, receiver)

			// Shared species draw the shared streams and exercise the navigation
			// phase, the genetic populations and the route learning; without them the
			// 500 ticks are quiet. The capture is taken on a status-cadence boundary,
			// where two instances agree on the gauges. The species are spawned after
			// that advance — the escalation FSM sweeps during it — and asserted alive.
			tickToStatBoundary(origin)
			spawnSharedSpecies(t, origin)
			origin.Tick(1)
			var swarms int
			origin.World().RunSafe(func() { swarms = origin.World().Components.Swarm.CountEntities() })
			if swarms == 0 {
				t.Fatal("the captured world holds no shared species; the 500 ticks would be quiet")
			}

			cap, err := origin.CaptureShared()
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			encoded, err := snapshot.EncodeCapture(cap)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			decoded, err := snapshot.DecodeCapture(encoded)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if err := receiver.InstallShared(decoded); err != nil {
				t.Fatalf("install: %v", err)
			}
			if idx, lx, ly, differs := snapshot.FirstDiff(origin.SnapshotShared(), receiver.SnapshotShared()); differs {
				t.Fatalf("install tick differs at line %d\n  origin:   %s\n  receiver: %s", idx, lx, ly)
			}

			// The part that matters.
			for step := range 10 {
				origin.Tick(50)
				receiver.Tick(50)
				if idx, lx, ly, differs := snapshot.FirstDiff(origin.SnapshotShared(), receiver.SnapshotShared()); differs {
					t.Fatalf("diverged %d ticks after install, at line %d\n  origin:   %s\n  receiver: %s\n%s",
						(step+1)*50, idx, lx, ly,
						strings.Join(diffSharedWorld(origin, receiver, 8), "\n"))
				}
			}
			t.Logf("capture %d bytes; %d streams, %d system records, %d regions",
				len(encoded), len(cap.Streams), len(cap.Systems), len(cap.FSM.Regions))
		})
	}
}

// TestACaptureAfterATickCarriesWhatItsSystemsEnded: a swarm that ends at its
// charge limit or at zero HP queues its despawn in Update. The tick settles that
// before it closes, so a capture read after it already lacks the swarm and a
// receiver does not end it, count it or credit its kill a second time.
func TestACaptureAfterATickCarriesWhatItsSystemsEnded(t *testing.T) {
	for _, end := range []string{"charges", "hp"} {
		t.Run(end, func(t *testing.T) {
			origin := mustHeadless(t, 0x5A4E, 120, 40)
			defer origin.Close()
			receiver := mustHeadless(t, 0x5A4E, 120, 40)
			defer receiver.Close()
			tickUntilCursor(t, origin)
			tickUntilCursor(t, receiver)
			quiescePlayerDomain(t, origin)
			quiescePlayerDomain(t, receiver)
			origin.World().RunSafe(func() {
				origin.World().PushEventDomain(event.EventSwarmSpawnRequest,
					&event.SwarmSpawnRequestPayload{X: 30, Y: 12}, core.DomainShared)
			})
			origin.Settle()
			origin.Tick(1)

			var header core.Entity
			origin.World().RunSafe(func() {
				w := origin.World()
				swarms := w.Components.Swarm.Entities()
				if len(swarms) == 0 {
					return
				}
				header = swarms[0]
				if end == "charges" {
					sc, _ := w.Components.Swarm.GetPtr(header)
					sc.ChargesCompleted = parameter.SwarmMaxCharges
					return
				}
				c, _ := w.Components.Combat.GetPtr(header)
				c.HitPoints, c.LastDamagedBy = 0, w.Resources.Player.Slot(0)
			})
			if header == 0 {
				t.Fatal("no swarm spawned")
			}
			origin.Tick(1)
			if err := receiver.InstallShared(mustRoundTrip(t, origin)); err != nil {
				t.Fatalf("install: %v", err)
			}
			var held bool
			receiver.World().RunSafe(func() { held = receiver.World().Components.Swarm.HasEntity(header) })
			if held {
				t.Fatal("the capture holds a swarm its tick already ended")
			}

			counters := []string{"swarm.killed_by_lifecycle", "kills.swarm"}
			before := make([][2]int64, len(counters))
			for i, key := range counters {
				before[i] = [2]int64{statOf(origin, key), statOf(receiver, key)}
			}
			origin.Tick(2)
			receiver.Tick(2)
			for i, key := range counters {
				o, r := statOf(origin, key)-before[i][0], statOf(receiver, key)-before[i][1]
				if o != r {
					t.Errorf("%s moved %d on the receiver after the install, %d on the origin", key, r, o)
				}
			}
		})
	}
}

func seedName(seed uint64) string {
	return "seed_" + strconv.FormatUint(seed, 16)
}

// quiescePlayerDomain stops the player-domain systems whose output crosses into the
// shared world (D-3), so two instances evolve it the same way; without it the
// comparison measures crossing delivery instead. Drains are load-bearing: their
// defeat crosses as EventDrainDefeated and drives the shared escalation FSM, so two
// runs with different drain populations reach MainSpawnGold on different ticks.
func quiescePlayerDomain(t *testing.T, a *App) {
	t.Helper()
	for _, name := range []string{"drain", "fuse", "typing", "nugget", "weapon", "glyph"} {
		a.World().RunSafe(func() {
			a.World().PushEventDomain(event.EventMetaSystemCommandRequest,
				&event.MetaSystemCommandPayload{SystemName: name, Enabled: false},
				core.DomainShared)
		})
	}
	a.Settle()
}

// spawnSharedSpecies puts moving shared entities in the world, so the ticks after
// an install actually draw from the shared streams rather than idling. It is
// applied to the origin only: the capture then carries the species, and an
// install that reconstructs them is what the comparison is measuring.
func spawnSharedSpecies(t *testing.T, a *App) {
	t.Helper()
	a.World().RunSafe(func() {
		w := a.World()
		for i := range 3 {
			w.PushEventDomain(event.EventSwarmSpawnRequest,
				&event.SwarmSpawnRequestPayload{X: 20 + i*12, Y: 8 + i*6}, core.DomainShared)
		}
	})
	a.Settle()
}

// tickToStatBoundary advances until the next status-snapshot boundary, so the
// cadenced gauges in the compared surface have just been published.
func tickToStatBoundary(a *App) {
	for range parameter.StatSnapshotTicks + 1 {
		var ticks uint64
		a.World().RunSafe(func() { ticks = a.World().Resources.Game.State.GetGameTicks() })
		if ticks%uint64(parameter.StatSnapshotTicks) == 0 && ticks > 0 {
			return
		}
		a.Tick(1)
	}
}

// A refusal has to arrive before the world is written, and the staging pass cannot
// always make it. StageShared asks whether this build can load the capture, which is
// the whole question for most carriers but not for one whose acceptance depends on
// state the staging world lacks: the genetic registry's species set grows in a
// region a staging world has never entered. The pre-flight below is for that.

// TestACarrierRefusalLeavesTheLiveWorldUntouched drives the refusal through the
// live install path and asserts the world is exactly what it was.
func TestACarrierRefusalLeavesTheLiveWorldUntouched(t *testing.T) {
	t.Parallel()
	author := mustHeadless(t, 0x5EEDBEEF, 120, 40)
	defer author.Close()
	tickUntilCursor(t, author)
	author.Tick(40)

	receiver := mustHeadless(t, 0x5EEDBEEF, 120, 40)
	defer receiver.Close()
	tickUntilCursor(t, receiver)
	receiver.Tick(55)

	cap, err := author.CaptureShared()
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	unloadable := withUnregisterableGeneticState(t, cap)

	before := receiver.Snapshot()
	err = receiver.InstallShared(unloadable)
	if err == nil {
		t.Fatal("a capture no carrier could load was installed")
	}
	if !strings.Contains(err.Error(), "genetic") {
		t.Fatalf("the refusal does not name the carrier that made it: %v", err)
	}
	after := receiver.Snapshot()
	if idx, want, got, differs := snapshot.FirstDiff(before, after); differs {
		t.Fatalf("a refused capture changed the live world, line %d\n  before: %s\n  after:  %s",
			idx, want, got)
	}
}

// TestACapturePastWhatRetentionHoldsIsRefused: a capture is projected over the ticks what
// this instance kept can feed and no further, read as the projection starts, since the
// clock went on while the capture was staged. At the span it is written at the present; a
// tick past it the live world, its clock and the deaths it holds unproved stand as they
// were, which an install settles before it projects.
func TestACapturePastWhatRetentionHoldsIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		behind  uint64
		refused bool
	}{{parameter.SnapshotProjectTicks, false}, {parameter.SnapshotProjectTicks + 1, true}} {
		host, guest, advance := selectivePair(t, 0x5EEDBEEF)
		deliverCorrection(t, host, []*App{guest}, advance)
		staged, err := guest.StageShared(mustCaptureShared(t, host))
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		if at := guest.Position().Tick; at != staged.Tick() {
			t.Fatalf("the guest stands at tick %d as the capture of %d is staged", at, staged.Tick())
		}
		guest.World().RunSafe(func() {
			w := guest.World() // a death this guest alone derived, which any install settles
			w.PushEventFull(event.EventSpeciesKilled, &event.SpeciesKilledPayload{Entity: w.CreateEntity(core.DomainShared)},
				event.OriginSystem, core.DomainShared)
		})
		guest.Settle()
		guest.Tick(int(tc.behind))
		before, at := guest.Snapshot(), guest.Position()
		if held := statOf(guest, "snapshot.predictions_pending"); held != 1 {
			t.Fatalf("the guest holds %d predicted deaths, want the one", held)
		}

		err = staged.Commit()
		if refused := errors.Is(err, snapshot.ErrOutrun); refused != tc.refused {
			t.Fatalf("a capture %d ticks behind the clock was refused as outrun %t (%v), want %t", tc.behind, refused, err, tc.refused)
		}
		if got := guest.Position(); got != at {
			t.Fatalf("a capture %d ticks behind moved the clock from %+v to %+v", tc.behind, at, got)
		}
		if !tc.refused {
			if got, held := statOf(guest, "snapshot.projected_ticks"), statOf(guest, "snapshot.predictions_pending"); got != int64(tc.behind) || held != 0 {
				t.Fatalf("a capture %d ticks behind was projected over %d and left %d deaths unproved, want its distance and none", tc.behind, got, held)
			}
			continue
		}
		if idx, want, got, differs := snapshot.FirstDiff(before, guest.Snapshot()); differs {
			t.Fatalf("the refused capture changed the live world, line %d\n  before: %s\n  after:  %s", idx, want, got)
		}
	}
}

// TestACaptureOfAGameThatEndedIsRefused: a capture is staged off the live lock, so a reset
// may land before its commit, whole or by the half that clears the world and counts the run
// on, the session's name to follow. The game it describes is over either way: the new one's
// world and clock stand as they were, and so do its fences under a header of the old one's.
func TestACaptureOfAGameThatEndedIsRefused(t *testing.T) {
	t.Parallel()
	for what, reset := range map[string]func(*App){
		"a reset": func(a *App) {
			if !a.Reset(false) {
				t.Fatal("the reset was refused")
			}
			a.Tick(4)
		},
		"half a reset": func(a *App) {
			for _, sys := range a.World().Systems() {
				if h, ok := sys.(event.Handler); ok && sys.Name() == "meta" {
					a.World().RunSafe(func() {
						h.HandleEvent(event.GameEvent{Type: event.EventGameResetRequest, Payload: &event.GameResetPayload{}})
					})
				}
			}
		},
	} {
		a := mustHeadless(t, 0x5EEDBEEF, 120, 40)
		defer a.Close()
		tickUntilCursor(t, a)
		cap := mustCaptureShared(t, a)
		staged, err := a.StageShared(cap)
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		reset(a)
		if a.Position().Run != cap.Header.Run+1 {
			t.Fatalf("after %s the run is %d, want the next", what, a.Position().Run)
		}
		before, at, installed := a.Snapshot(), a.Position(), statOf(a, "snapshot.install_tick")
		if err := staged.Commit(); err == nil {
			t.Fatalf("a capture of the game before was written past %s", what)
		}
		a.glue.AdoptAuthority(cap.Header)
		if got := a.Position(); got != at || statOf(a, "snapshot.install_tick") != installed {
			t.Fatalf("past %s a capture of the game before moved the clock from %+v to %+v, or its header was adopted", what, at, got)
		}
		if idx, want, got, differs := snapshot.FirstDiff(before, a.Snapshot()); differs {
			t.Fatalf("past %s a capture of the game before changed the world, line %d\n  before: %s\n  after:  %s", what, idx, want, got)
		}
	}
}

// TestAResetLeavesNoRowOfTheGameItEnded: a session's game over is a crossing, dispatched
// ahead of what a gateway sends that tick, so an eye may be made in the world that ends and
// be announced once it is cleared. The next game holds no row of it, which no guest could
// install: its allocator has issued no such entity.
func TestAResetLeavesNoRowOfTheGameItEnded(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x5EEDBEEF, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	a.Tick(200) // past the ids a new game's first ticks issue
	run, announced := a.Position().Run, false
	a.SetDispatchTap(func(ev event.GameEvent) {
		if p, ok := ev.Payload.(*event.SpeciesCreatedPayload); ok && p.EvalID == 7 {
			announced = a.Position().Run == run+1
		}
	})
	a.World().RunSafe(func() {
		w := a.World()
		w.PushEventDomain(event.EventEyeSpawnRequest, &event.EyeSpawnRequestPayload{
			X: 20, Y: 10, RouteID: -1, EvalID: 7, Genes: []float64{0.5}}, core.DomainShared)
		w.PushEventDomain(event.EventGameResetRequest, &event.GameResetPayload{}, core.DomainShared)
	})
	a.Settle()
	a.Tick(4)
	if !announced {
		t.Fatal("no eye of the game that ended was announced past its reset")
	}
	staged, err := a.StageShared(mustRoundTrip(t, a))
	if err != nil {
		t.Fatalf("the next game is one no guest installs: %v", err)
	}
	staged.Discard()
}

// TestAWorldNoRunLeavesIsRefusedBeforeItIsWritten: a decoded world is held to what this one
// could run before a row of it is written anywhere, by the join's path and the correction's:
// the live world stands as it was, the correction is counted refused, a whole world is
// asked for once, and the staging world serves the next, which is installed.
func TestAWorldNoRunLeavesIsRefusedBeforeItIsWritten(t *testing.T) {
	t.Parallel()
	host, guest, advance := selectivePair(t, 0x5EEDBEEF)
	deliverCorrection(t, host, []*App{guest}, advance)
	advance()
	staged, err := guest.StageShared(mustCaptureShared(t, host))
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	staging, asked := stagingOf(staged), 0
	staged.Discard()
	for what, spoil := range map[string]func(*engine.SharedWorldState){
		"a cursor of no slot":            func(w *engine.SharedWorldState) { w.Cursor[0].Value.Slot = parameter.MaxPlayers },
		"a cursor in its store twice":    func(w *engine.SharedWorldState) { w.Cursor = append(w.Cursor, w.Cursor[0]) },
		"an entity past the allocator's": func(w *engine.SharedWorldState) { w.NextEntity = w.Cursor[0].Entity.ID() },
	} {
		cap := mustCaptureShared(t, host)
		spoil(&cap.World)
		if cap.Header.Integrity, err = snapshot.Integrity(cap); err != nil {
			t.Fatal(err)
		}
		if _, err := guest.StageShared(cap); err == nil {
			t.Errorf("%s was staged", what)
		}
		before, at, refused := guest.SnapshotShared(), guest.Position(), statOf(guest, "snapshot.corrections_refused")
		guest.corrections.Receive(1, mustEncodeCorrection(t, cap))
		guest.ApplyPendingCorrections()
		if got := statOf(guest, "snapshot.corrections_refused") - refused; got != 1 {
			t.Errorf("a correction of %s was refused %d times, want once", what, got)
		}
		if guest.corrections.Selective().Keyframe {
			asked++
		}
		if idx, want, got, differs := snapshot.FirstDiff(before, guest.SnapshotShared()); differs || guest.Position() != at {
			t.Errorf("a correction of %s moved the live world, line %d\n  before: %s\n  after:  %s", what, idx, want, got)
		}
	}

	if asked != 1 {
		t.Errorf("a whole world was wanted after %d of the refusals, want the first of one convergence floor", asked)
	}

	advance()
	if staged, err = guest.StageShared(mustCaptureShared(t, host)); err != nil || stagingOf(staged) != staging {
		t.Fatalf("the capture after them was staged in another world, or not: %v", err)
	}
	if err := staged.Commit(); err != nil {
		t.Fatal(err)
	}
}

// TestACaptureThatBreaksItsStagingIsRefused: a panic as a capture is proved or staged is
// that capture's refusal, by the join's path and the correction's: the world it was half
// written into goes, the live one stands as it was, and the correction is counted refused and
// a whole world asked for. The next is staged in a world of its own and installed.
func TestACaptureThatBreaksItsStagingIsRefused(t *testing.T) {
	t.Parallel()
	host, guest, advance := selectivePair(t, 0x5EEDBEEF)
	deliverCorrection(t, host, []*App{guest}, advance)
	advance()
	cap := mustCaptureShared(t, host)
	broken := func() *App {
		staged, err := guest.StageShared(cap)
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		staging := stagingOf(staged)
		staged.Discard()
		staging.world.Resources.Rand = nil // what an install reads once the stores are written
		return staging
	}

	live := guest.World().Resources.Rand
	guest.World().Resources.Rand = nil // what a capture's identity is proved against
	_, err := guest.StageShared(cap)
	if guest.World().Resources.Rand = live; err == nil {
		t.Fatal("a capture whose proof panicked was staged")
	}

	first := broken()
	if _, err := guest.StageShared(cap); err == nil {
		t.Fatal("a capture whose staging panicked was staged")
	}
	second := broken()
	if second == first {
		t.Fatal("the staging world a capture broke was used again")
	}
	before, at, refused := guest.SnapshotShared(), guest.Position(), statOf(guest, "snapshot.corrections_refused")
	guest.corrections.Receive(1, mustEncodeCorrection(t, cap))
	guest.ApplyPendingCorrections()
	if got := statOf(guest, "snapshot.corrections_refused") - refused; got != 1 || !guest.corrections.Selective().Keyframe {
		t.Fatalf("a correction whose staging panicked was refused %d times, a whole world wanted %t, want once and so", got, guest.corrections.Selective().Keyframe)
	}
	if idx, want, got, differs := snapshot.FirstDiff(before, guest.SnapshotShared()); differs || guest.Position() != at {
		t.Fatalf("a correction whose staging panicked moved the live world, line %d\n  before: %s\n  after:  %s", idx, want, got)
	}

	advance()
	installCorrection(t, guest, mustCaptureShared(t, host))
}

// withUnregisterableGeneticState rewrites one carrier's record so that no build can
// install it: a population for a species with no declaration beside it.
//
// The integrity hash is recomputed, so the capture is intact and describes this
// session — the refusal under test is the carrier's, not the envelope's.
func withUnregisterableGeneticState(t *testing.T, cap snapshot.SharedCapture) snapshot.SharedCapture {
	t.Helper()
	out := cloneCapture(t, cap)
	replaced := false
	for i := range out.Systems {
		if out.Systems[i].System != "genetic" {
			continue
		}
		var snap map[string]any
		if err := json.Unmarshal(out.Systems[i].Data, &snap); err != nil {
			t.Fatalf("decode genetic record: %v", err)
		}
		snap["registrations"] = nil
		snap["registry"] = []map[string]any{{"id": 7, "name": "species_7"}}
		data, err := json.Marshal(snap)
		if err != nil {
			t.Fatalf("encode genetic record: %v", err)
		}
		out.Systems[i].Data = data
		replaced = true
	}
	if !replaced {
		t.Fatal("the capture carries no genetic record to make unloadable")
	}
	integrity, err := snapshot.Integrity(out)
	if err != nil {
		t.Fatalf("integrity: %v", err)
	}
	out.Header.Integrity = integrity
	return out
}

// TestAGAScenarioStagesAcrossAReset: td registers its species while a reset is
// dispatched, a joiner while it is constructed, and a staging world never resets.
// Every one of them must derive the same species seeds, or the install is refused.
func TestAGAScenarioStagesAcrossAReset(t *testing.T) {
	t.Parallel()
	td := resource.Options{Scenario: "../../wad/scenario/base/td"}
	if _, err := os.Stat(filepath.Join(td.Scenario, paths.ScenarioFile)); err != nil {
		t.Skipf("external scenario %s not present", td.Scenario)
	}
	reset := func(a *App) {
		a.Context().PushEventOrigin(event.EventGameResetRequest, &event.GameResetPayload{}, event.OriginDebug)
		a.Settle()
		a.Tick(1)
	}
	host, err := NewHeadless(Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: 160, Height: 50, Resources: td})
	if err != nil {
		t.Fatalf("host: %v", err)
	}
	defer host.Close()
	reset(host)

	cfg, err := configForJoin(runConfig{Config: Config{Mode: ModeHeadless, Width: 160, Height: 50, Resources: td}},
		sessionOfferFor(host.JoinAnchor(), 2))
	if err != nil {
		t.Fatalf("join config: %v", err)
	}
	cfg.Resources.Scenario = td.Scenario
	guest, err := newDriven(cfg)
	if err != nil {
		t.Fatalf("guest: %v", err)
	}
	defer guest.Close()

	if _, err := guest.StageShared(mustRoundTrip(t, host)); err != nil {
		t.Fatalf("a join after the host's reset: %v", err)
	}
	reset(host)
	reset(guest)
	if _, err := guest.StageShared(mustRoundTrip(t, host)); err != nil {
		t.Fatalf("an install after a reset both took: %v", err)
	}
}

// TestAnIndexReadInPlaceMatchesTheCaptures: the index built off the live world as
// a tick closes is the one a capture of that world indexes, root, sections and
// pages alike, normalization and the owner-authored exclusions included, on a
// first build and on one reusing the rows of the build before.
func TestAnIndexReadInPlaceMatchesTheCaptures(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x1DEC, 2, [][2]int{{1, 2}})
	localCursors(t, apps)
	guest := apps[1]
	for round := range 2 {
		for range 40 {
			tickAll(apps)
		}
		guest.World().RunSafe(func() {
			light, err := guest.glue.CaptureLightLocked()
			if err != nil || len(light.World.Positions) != 0 {
				t.Fatalf("round %d: light capture: err %v, %d position rows, want none", round, err, len(light.World.Positions))
			}
			live, err := guest.glue.Encoder().BuildLive(guest.world, light, 1)
			if err != nil {
				t.Fatalf("round %d: live index: %v", round, err)
			}
			cap, err := guest.glue.CaptureSharedLocked()
			if err != nil {
				t.Fatalf("round %d: capture: %v", round, err)
			}
			whole, err := snapshot.BuildManifest(cap, 1)
			if err != nil {
				t.Fatalf("round %d: index: %v", round, err)
			}
			rows := 0
			for _, s := range whole.Summaries() {
				rows += int(s.Rows)
			}
			if rows < 2*parameter.SnapshotManifestPageRows {
				t.Fatalf("round %d: %d rows prove too little", round, rows)
			}
			if live.Root() != whole.Root() || !reflect.DeepEqual(live.Summaries(), whole.Summaries()) {
				t.Fatalf("round %d: the index read in place differs from the capture's", round)
			}
		})
	}
}
