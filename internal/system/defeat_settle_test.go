package system

import (
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/profile"
)

// handler is a system as a settle dispatches to it
type handler interface {
	HandleEvent(event.GameEvent)
	EventTypes() []event.EventType
}

// settleWith dispatches what the queue holds to the systems that take it, pass by
// pass, breadth first, as a tick's settle does
func settleWith(w *engine.World, systems ...handler) {
	routes := map[event.EventType][]handler{}
	for _, s := range systems {
		for _, et := range s.EventTypes() {
			routes[et] = append(routes[et], s)
		}
	}
	for range parameter.EventLoopIterations {
		evs := w.Resources.Event.Queue.Consume()
		if len(evs) == 0 {
			return
		}
		for _, ev := range evs {
			for _, s := range routes[ev.Type] {
				s.HandleEvent(ev)
			}
		}
	}
}

// stormRig plays one cursor's ticks in a storm's contact as Scheduler.processTick
// does: the crossings due, the systems' Update, a main volley's four tracer hits on
// Shared swarms and the storm's strike, then the settle, the tick and FlushWire.
type stormRig struct {
	w       *engine.World
	net     *NetworkSystem // nil in solo play
	cursor  core.Entity
	targets []core.Entity
	shield  *ShieldSystem
	heat    *HeatSystem
	energy  *EnergySystem
	systems []handler
	lost    func() bool
}

// newStormRig builds the rig: participant 0 plays solo, 1 is a session's authority
// and 2 a guest, either stamping its crossings a lead of ticks on
func newStormRig(t *testing.T, participant uint32, lead uint64, energy int64, heat int) *stormRig {
	t.Helper()
	event.EnsureRegistry()
	w := engine.NewWorld()
	ctx := engine.NewGameContextWithClock(w, 80, 40, engine.NewManualClock())
	r := &stormRig{w: w}
	const start = 100
	if participant != 0 {
		peer := uint32(1)
		if participant == 1 {
			peer = 2
		}
		r.net = ready(NewNetworkSystem(w)).(*NetworkSystem)
		res := engine.NewNetworkResource(&linkedPort{peers: []uint32{peer}})
		res.ParticipantID, res.BarrierDelayTicks = participant, lead
		w.Resources.Network = res
		w.RunSafe(w.LatchSession)
		w.Resources.Event.Queue.RebaseStamp(0, start)
	}
	w.Resources.Game.State.SetGameTicks(start)
	if r.net != nil {
		r.net.Init()
		r.net.Flush(start)
	}

	cursors := ready(NewCursorSystem(w)).(*CursorSystem)
	cursors.HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: 40, Y: 20, Control: uint8(component.ControlLocal), PeerID: participant}})
	r.cursor = w.Resources.Player.Slot(0)
	w.Resources.Event.Queue.Consume()
	for i := range 4 {
		target := w.CreateEntity(core.DomainShared)
		w.Positions.SetPosition(target, component.PositionComponent{X: 30 + 6*i, Y: 10})
		w.Components.Combat.SetComponent(target, component.CombatComponent{
			OwnerEntity: target, CombatEntityType: component.CombatEntitySwarm, HitPoints: 1 << 30,
		})
		r.targets = append(r.targets, target)
	}

	r.shield = ready(NewShieldSystem(w)).(*ShieldSystem)
	r.heat = ready(NewHeatSystem(w)).(*HeatSystem)
	r.energy = ready(NewEnergySystem(w)).(*EnergySystem)
	r.systems = []handler{r.shield, r.heat, r.energy,
		ready(NewMetaSystem(ctx)).(*MetaSystem), ready(NewCombatSystem(w)).(*CombatSystem)}
	r.lost = w.Resources.Status.Bools.Get("session.any_defeated").Load

	e, _ := w.Components.Energy.GetPtr(r.cursor)
	h, _ := w.Components.Heat.GetPtr(r.cursor)
	s, _ := w.Components.Shield.GetPtr(r.cursor)
	e.Current, h.Current, s.Active = energy, heat, energy != 0
	return r
}

// step plays one tick, with a volley whose every hit chains a lightning that pays
// LightningEnergyDrainReward back when fire
func (r *stormRig) step(fire bool) {
	w, q := r.w, r.w.Resources.Event.Queue
	tick := w.Resources.Game.State.GetGameTicks() + 1
	now := engine.SimTime(tick, parameter.GameUpdateInterval)
	w.Resources.Time.Update(now, now, parameter.GameUpdateInterval)
	q.ReceiveWire(tick)
	if r.net != nil {
		r.net.Update()
	}
	r.shield.Update()
	r.heat.Update()
	r.energy.Update()
	if fire {
		q.SetOwn(true) // WeaponSystem is a player-profile system
		for _, target := range r.targets {
			pos, _ := w.Positions.GetPosition(target)
			w.PushEventDomain(event.EventCombatAttackDirectRequest, &event.CombatAttackDirectRequestPayload{
				AttackType: component.CombatAttackTracer, OwnerEntity: r.cursor, OriginEntity: r.cursor,
				TargetEntity: target, HitEntity: target, HasOrigin: true, OriginX: pos.X, OriginY: pos.Y, Scale: 1,
			}, target.Domain())
		}
		q.SetOwn(false)
	}
	strikeCursor(w, r.cursor, profile.Contact[component.SpeciesStorm])
	settleWith(w, r.systems...)
	w.Resources.Game.State.IncrementGameTicks()
	q.FlushWire(tick)
}

// TestACursorInTheStormDiesAtEveryLead: a cursor in a storm's contact firing main
// as often as it may, its volley paying 400 to the storm's 1,000 a tick, is defeated
// solo and at every lead, though a guest's defeat waits on the volley on its way.
func TestACursorInTheStormDiesAtEveryLead(t *testing.T) {
	cooldown := int(parameter.WeaponCooldownMain / parameter.GameUpdateInterval)
	for _, c := range []struct {
		participant uint32
		lead        uint64
	}{{0, 0}, {1, 1}, {2, 2}, {2, 3}, {2, 4}, {2, 6}} {
		r := newStormRig(t, c.participant, c.lead, 50, 10)
		var at int
		for i := range 60 {
			if r.step(i%cooldown == 0); r.lost() {
				at = i + 1
				break
			}
		}
		if at == 0 {
			e, _ := r.w.Components.Energy.GetComponent(r.cursor)
			h, _ := r.w.Components.Heat.GetComponent(r.cursor)
			t.Errorf("participant %d at lead %d stood 60 ticks of the storm, at energy %d owing %d, heat %d owing %d",
				c.participant, c.lead, e.Current, e.Owed, h.Current, h.Owed)
		}
	}
}

// TestASettlesHitsAndGainsSumInEitherOrder: energy and what it owes are the two parts
// of the settle's sum, whichever of a drain and a gain applies first, so a gain lifts
// a defeat only by more than the drain took past zero, and keeps only that much.
func TestASettlesHitsAndGainsSumInEitherOrder(t *testing.T) {
	for _, c := range []struct {
		gain, energy, owed int64
	}{{400, 0, 550}, {1200, 250, 0}} {
		for _, drainFirst := range []bool{true, false} {
			w, cursor, _ := testCursorWorld(t)
			s := ready(NewEnergySystem(w)).(*EnergySystem)
			ready(NewHeatSystem(w)).(*HeatSystem).setHeat(cursor, 0)
			s.setEnergy(cursor, 50)
			w.Resources.Event.Queue.Consume()

			drain := func() { s.addEnergy(cursor, 1000, false, component.EnergyDeltaPenalty) }
			gain := func() { s.addEnergy(cursor, c.gain, false, component.EnergyDeltaReward) }
			if drainFirst {
				drain()
				gain()
			} else {
				gain()
				drain()
			}
			var defeated bool
			for _, ev := range w.Resources.Event.Queue.Consume() {
				if p, ok := ev.Payload.(*event.CursorDefeatStatePayload); ok {
					defeated = p.Defeated
				}
			}
			e, _ := w.Components.Energy.GetComponent(cursor)
			if e.Current != c.energy || e.Owed != c.owed || defeated != (c.energy == 0) {
				t.Errorf("50 drained 1000 and gaining %d, drain first %t: energy %d owing %d, defeated %t; want %d owing %d",
					c.gain, drainFirst, e.Current, e.Owed, defeated, c.energy, c.owed)
			}
		}
	}
}

// TestAHitsHeatPastZeroIsOwedAsHeatAndAtItsDrain: a bare hit's heat past zero is
// owed as heat and as energy at the hit's drain, so neither a heat nor an energy
// gain short of it lifts the defeat; heat no hit takes is owed nowhere.
func TestAHitsHeatPastZeroIsOwedAsHeatAndAtItsDrain(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	shield := ready(NewShieldSystem(w)).(*ShieldSystem)
	heat := ready(NewHeatSystem(w)).(*HeatSystem)
	energy := ready(NewEnergySystem(w)).(*EnergySystem)
	energy.setEnergy(cursor, 0)
	heat.setHeat(cursor, 10)
	settleWith(w, shield, heat, energy)

	strikeCursor(w, cursor, profile.Contact[component.SpeciesStorm]) // 1,000 or 100 heat
	settleWith(w, shield, heat, energy)
	for _, push := range []event.GameEvent{
		{Type: event.EventHeatAddRequest, Payload: &event.HeatAddRequestPayload{Entity: cursor, Delta: 2}},
		{Type: event.EventEnergyAddRequest, Payload: &event.EnergyAddPayload{Entity: cursor, Delta: 400, Type: component.EnergyDeltaReward}},
	} {
		w.Resources.Event.Queue.Push(push)
	}
	settleWith(w, shield, heat, energy)
	e, _ := w.Components.Energy.GetComponent(cursor)
	h, _ := w.Components.Heat.GetComponent(cursor)
	if !cursorDefeated(w, cursor) || h.Owed != 88 || e.Owed != 500 {
		t.Fatalf("struck bare at heat 10, then gaining 2 heat and 400 energy: defeated %t owing %d heat and %d energy, want 88 and 500",
			cursorDefeated(w, cursor), h.Owed, e.Owed)
	}

	heat.setHeat(cursor, 3)
	heat.addHeat(cursor, -parameter.HeatTypingErrorPenalty, 0)
	if h, _ := w.Components.Heat.GetComponent(cursor); h.Owed != 0 {
		t.Fatalf("a typing error past zero heat is owed %d", h.Owed)
	}
}

// TestAStandingCursorLeavesWhatItOwedWithItsTick: a cursor its heat or energy still
// stands for owes nothing at its next tick; a defeated one owes on, so the gains its
// defeat waits on pay it first.
func TestAStandingCursorLeavesWhatItOwedWithItsTick(t *testing.T) {
	for _, heatLeft := range []int{10, 0} {
		w, cursor, _ := testCursorWorld(t)
		heat := ready(NewHeatSystem(w)).(*HeatSystem)
		energy := ready(NewEnergySystem(w)).(*EnergySystem)
		energy.setEnergy(cursor, 50)
		heat.setHeat(cursor, heatLeft)
		energy.addEnergy(cursor, 1000, false, component.EnergyDeltaPenalty)
		if h, _ := w.Components.Heat.GetPtr(cursor); heatLeft == 0 {
			h.Owed = 90 // as a bare hit leaves it
		}
		heat.Update()
		energy.Update()
		e, _ := w.Components.Energy.GetComponent(cursor)
		h, _ := w.Components.Heat.GetComponent(cursor)
		if standing := heatLeft > 0; standing != (e.Owed == 0 && h.Owed == 0) {
			t.Errorf("heat %d: owing %d energy and %d heat after the next Update", heatLeft, e.Owed, h.Owed)
		}
	}
}

// TestTheShieldFollowsEnergyWithinTheSettle: the shield stands at a settle's close
// as its energy does, so a zero a later gain undid drops no shield the next tick's
// hits would find down, and a gain a later drain spent raises none.
func TestTheShieldFollowsEnergyWithinTheSettle(t *testing.T) {
	for _, drainFirst := range []bool{true, false} {
		w, cursor, _ := testCursorWorld(t)
		shield := ready(NewShieldSystem(w)).(*ShieldSystem)
		energy := ready(NewEnergySystem(w)).(*EnergySystem)
		energy.setEnergy(cursor, 50)
		energy.Update() // raises the shield, as the tick after a set does
		settleWith(w, shield, energy)

		// Drained to zero then paid past it, or paid then drained past what it holds
		changes := []event.EnergyAddPayload{{Delta: 100}, {Delta: 400, Type: component.EnergyDeltaReward}}
		if !drainFirst {
			changes = []event.EnergyAddPayload{{Delta: 400, Type: component.EnergyDeltaReward}, {Delta: 1000}}
		}
		for i := range changes {
			changes[i].Entity = cursor
			w.Resources.Event.Queue.Push(event.GameEvent{Type: event.EventEnergyAddRequest, Payload: &changes[i]})
		}
		settleWith(w, shield, energy)
		e, _ := w.Components.Energy.GetComponent(cursor)
		s, _ := w.Components.Shield.GetComponent(cursor)
		if s.Active != (e.Current != 0) {
			t.Errorf("drain first %t: energy %d under a shield up %t", drainFirst, e.Current, s.Active)
		}
	}
}

// TestNothingButAGainTakesEnergyOffZero: a share of no energy is none and a spend at
// zero takes nothing, so no jump raises a shield or lifts a defeat
func TestNothingButAGainTakesEnergyOffZero(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	energy := ready(NewEnergySystem(w)).(*EnergySystem)
	energy.setEnergy(cursor, 0)
	for _, c := range []struct {
		delta      int64
		percentage bool
		kind       component.EnergyDeltaType
	}{
		{parameter.GoldJumpCostPercent, true, component.EnergyDeltaSpend},
		{500, false, component.EnergyDeltaSpend},
		{10, true, component.EnergyDeltaReward},
	} {
		energy.addEnergy(cursor, c.delta, c.percentage, c.kind)
		if e, _ := w.Components.Energy.GetComponent(cursor); e.Current != 0 || e.Owed != 0 {
			t.Errorf("%s of %d (share %t) at zero left energy %d owing %d",
				component.EnergyDeltaNames[c.kind], c.delta, c.percentage, e.Current, e.Owed)
		}
	}
}
