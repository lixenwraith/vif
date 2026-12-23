package app

import (
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath"
)

// TestFighterSendsARunnerEachMinuteAndItsKillDropsItsBoost: the bonus region stands
// one runner on an edge within the game's first minute and none beside it; the
// runner runs from a cursor that comes near; a player's kill drops the cursor its
// boost, still, where it fell; and the clock starts over, the next runner coming
// within the minute after and fading out uncaught 30 s on, dropping nothing.
func TestFighterSendsARunnerEachMinuteAndItsKillDropsItsBoost(t *testing.T) {
	a, err := NewHeadless(towerScenario(t, fixtureSeed))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.Tick(1)
	// Drains would wear the idle cursor down to a new game within the minutes run
	for _, name := range []string{"drain", "fuse"} {
		a.Context().PushEventOrigin(event.EventMetaSystemCommandRequest,
			&event.MetaSystemCommandPayload{SystemName: name, Enabled: false}, event.OriginDebug)
	}
	a.Settle()
	w := a.World()
	cursor := w.Resources.Player.Slot(0)
	width, height := w.Resources.Config.MapWidth, w.Resources.Config.MapHeight

	boosts := map[string]component.LootType{
		"runner_blade": component.LootBlade, "runner_chain": component.LootChain, "runner_gale": component.LootGale,
		"runner_quad": component.LootQuad, "runner_sweep": component.LootSweep,
	}
	var created []*event.SpeciesCreatedPayload
	var killed []*event.SpeciesKilledPayload
	a.SetDispatchTap(func(ev event.GameEvent) {
		switch p := ev.Payload.(type) {
		case *event.SpeciesCreatedPayload:
			if p.Species >= component.SpeciesDataFirst {
				created = append(created, p)
			}
		case *event.SpeciesKilledPayload:
			if p.Species >= component.SpeciesDataFirst {
				killed = append(killed, p)
			}
		}
	})
	minute := int(time.Minute / parameter.GameUpdateInterval)
	// waits for the next runner within a minute and a tick, none standing beside it
	waitRunner := func() *event.SpeciesCreatedPayload {
		t.Helper()
		before := len(created)
		for range minute + 1 {
			a.Tick(1)
			if n := w.Components.Behavior.CountEntities(); n > 1 {
				t.Fatalf("%d runners stand at once, want one at a time", n)
			}
			if len(created) > before {
				return created[before]
			}
		}
		t.Fatalf("no runner within a minute of the clock starting")
		return nil
	}
	at := func(e core.Entity) (float64, float64) {
		k, ok := w.Components.Kinetic.GetComponent(e)
		if !ok {
			t.Fatalf("runner %v has no body", e)
		}
		return k.PreciseX, k.PreciseY
	}
	moveCursor := func(x, y int) {
		a.Context().PushEventOrigin(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{Entity: cursor, X: x, Y: y}, event.OriginDebug)
		a.Settle()
	}

	first := waitRunner()
	name := w.Resources.Behaviors[first.Species-component.SpeciesDataFirst].Name
	boost, ok := boosts[name]
	if !ok {
		t.Fatalf("the bonus region sent %q, not a runner", name)
	}
	edge := min(first.X, first.Y, width-1-first.X, height-1-first.Y)
	if edge > 4 {
		t.Errorf("runner stood at (%d, %d), %d cells off the nearest edge, want it on one", first.X, first.Y, edge)
	}

	// Past its dash in, a cursor six cells off it toward the nearer side is run from
	a.Tick(20)
	rx, ry := at(first.Entity)
	cx := int(rx) + 6
	if rx < float64(width)/2 {
		cx = int(rx) - 6
	}
	moveCursor(max(0, min(width-1, cx)), int(ry))
	pos, _ := w.Positions.GetPosition(cursor)
	gap := func() float64 {
		x, y := at(first.Entity)
		return math.Hypot(x-float64(pos.X), vmath.RefAspect.Circular(y-float64(pos.Y)))
	}
	near := gap()
	a.Tick(40)
	if far := gap(); far < near+10 {
		t.Errorf("runner kept %.1f cells from a cursor %.1f off two seconds before, want it gone 10 farther", far, near)
	}

	// A player's kill, a blade's edge over its body, drops its boost for the cursor,
	// standing where the runner fell
	header, ok := w.Components.Header.GetComponent(first.Entity)
	if !ok || len(header.MemberEntries) == 0 {
		t.Fatalf("runner %v has no body to cut", first.Entity)
	}
	hits := make([]core.Entity, 0, len(header.MemberEntries))
	for _, m := range header.MemberEntries {
		hits = append(hits, m.Entity)
	}
	a.Context().PushEventOrigin(event.EventCombatAttackAreaRequest, &event.CombatAttackAreaRequestPayload{
		HitEntities: hits, AttackType: component.CombatAttackBlade,
		OwnerEntity: cursor, OriginEntity: cursor, TargetEntity: first.Entity,
	}, event.OriginDebug)
	a.Tick(1)
	if len(killed) != 1 || killed[0].Entity != first.Entity || killed[0].KillerEntity != cursor {
		t.Fatalf("kills %+v, want the runner by the cursor", killed)
	}
	var drops []component.LootComponent
	var dropAt []component.PositionComponent
	for _, e := range w.Components.Loot.GetAllEntities() {
		if c, ok := w.Components.Loot.GetComponent(e); ok {
			drops = append(drops, c)
			p, _ := w.Positions.GetPosition(e)
			dropAt = append(dropAt, p)
		}
	}
	if len(drops) != 1 || drops[0].Type != boost || drops[0].Owner != cursor || !drops[0].Still {
		t.Fatalf("drops %+v, want one still %q drop for the cursor", drops, name)
	}
	a.Tick(20)
	if p, ok := w.Positions.GetPosition(w.Components.Loot.GetAllEntities()[0]); !ok || p != dropAt[0] {
		t.Errorf("the drop moved from %v to %v, want it still", dropAt[0], p)
	}

	// The clock starts over: the next runner comes within the minute and, uncaught,
	// fades out 30 s on with no drop
	second := waitRunner()
	loot := w.Components.Loot.CountEntities()
	moveCursor(0, 0)
	a.Tick(int(30 * time.Second / parameter.GameUpdateInterval))
	if w.Components.Behavior.CountEntities() != 0 {
		t.Errorf("runner %v still stands 30 s on, want it gone", second.Entity)
	}
	if len(killed) != 1 {
		t.Errorf("an escaped runner counted as a kill: %+v", killed[1:])
	}
	if n := w.Components.Loot.CountEntities(); n > loot {
		t.Errorf("an escaped runner dropped %d", n-loot)
	}
}

// TestEachRegionSendsTheRunnersItsListNames: the runners sent while a region holds
// the map are its list's, every one of them in time: main's two, before an encounter
// and once it has the map back, the storm's and the Kraken's sweep, and all five with
// the quasar and the tower. As the Devourer's region starts the runner on the map and
// a swarm leave it, no kill and dropping nothing, and a clock run out there starts over.
func TestEachRegionSendsTheRunnersItsListNames(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, fixtureSeed, 160, 50)
	defer a.Close()
	tickUntilCursor(t, a)
	w := a.World()
	sent, kills := map[string]bool{}, 0
	a.SetDispatchTap(func(ev event.GameEvent) {
		switch p := ev.Payload.(type) {
		case *event.SpeciesCreatedPayload:
			if p.Species >= component.SpeciesDataFirst {
				sent[w.Resources.Behaviors[p.Species-component.SpeciesDataFirst].Name] = true
			}
		case *event.SpeciesKilledPayload:
			kills++
		}
	})
	// draws runs the clock out n times, a tick each, the runner sent taken off between
	draws := func(n int) []string {
		clear(sent)
		for range n {
			a.Context().PushEventOrigin(event.EventBehaviorCancelRequest, &event.BehaviorCancelRequestPayload{}, event.OriginDebug)
			a.Region(event.RegionTerminate, "bonus", "")
			a.Region(event.RegionSpawn, "bonus", "BonusDue")
			a.Tick(1)
		}
		return slices.Sorted(maps.Keys(sent))
	}
	all := []string{"runner_blade", "runner_chain", "runner_gale", "runner_quad", "runner_sweep"}
	mains, sweep := []string{"runner_chain", "runner_gale"}, []string{"runner_sweep"}
	for _, c := range []struct {
		region, setup string
		want          []string
	}{
		{"main", "", mains}, {"quasar", "QuasarFuse", all}, {"storm", "StormSetup", sweep},
		{"kraken", "KrakenSetup", sweep}, {"tower", "TowerSetup", all}, {"main", "", mains},
	} {
		if c.setup != "" {
			a.Region(event.RegionPause, "main", "")
			a.Region(event.RegionSpawn, c.region, c.setup)
		}
		if got := draws(40); !slices.Equal(got, c.want) {
			t.Errorf("%s sent %v, want its list %v", c.region, got, c.want)
		}
		if c.setup != "" {
			a.Region(event.RegionTerminate, c.region, "")
			a.Region(event.RegionResume, "main", "")
		}
	}

	a.Context().PushEventOrigin(event.EventSwarmSpawnRequest, &event.SwarmSpawnRequestPayload{X: 120, Y: 40}, event.OriginDebug)
	a.Tick(1)
	if w.Components.Behavior.CountEntities() != 1 || w.Components.Swarm.CountEntities() != 1 {
		t.Fatal("no runner and swarm stand for the Devourer's region to take off")
	}
	kills = 0
	a.Region(event.RegionPause, "main", "")
	a.Region(event.RegionSpawn, "devourer", "DevourerSetup")
	a.Tick(1)
	left, drops := w.Components.Behavior.CountEntities()+w.Components.Swarm.CountEntities(), w.Components.Loot.CountEntities()
	if left != 0 || kills != 0 || drops != 0 {
		t.Fatalf("the Devourer's region left %d of the two, %d killed, %d drops, want both gone alone", left, kills, drops)
	}
	if got := draws(10); len(got) != 0 {
		t.Fatalf("the Devourer's region sent %v", got)
	}
	if got := w.Resources.Status.Strings.Get("fsm.bonus.state").Load(); got != "BonusWait" {
		t.Fatalf("the clock run out under the Devourer stands in %s, want it started over", got)
	}
}
