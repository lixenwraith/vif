package system

import (
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/status"
)

// HeatSystem owns HeatComponent mutations; every cursor carries its own heat
type HeatSystem struct {
	world *engine.World

	statCurrent  *status.PlayerInt
	statOverheat *status.PlayerInt
	statBurst    *status.PlayerInt
	statOwed     *status.PlayerInt
	statAtMax    *status.PlayerBool
	statEmber    *status.PlayerBool
	rejects      rejectionTelemetry

	toggle
}

func NewHeatSystem(world *engine.World) engine.System {
	s := &HeatSystem{world: world}

	reg := world.Resources.Status
	s.statCurrent = status.NewPlayerInt(reg, parameter.MaxPlayers, "heat.current", "heat.current")
	s.statOverheat = status.NewPlayerInt(reg, parameter.MaxPlayers, "heat.overheat", "heat.overheat")
	s.statBurst = status.NewPlayerInt(reg, parameter.MaxPlayers, "heat.burst", "heat.burst")
	s.statOwed = status.NewPlayerInt(reg, parameter.MaxPlayers, "heat.owed", "heat.owed")
	s.statAtMax = status.NewPlayerBool(reg, parameter.MaxPlayers, "heat.at_max", "heat.at_max")
	s.statEmber = status.NewPlayerBool(reg, parameter.MaxPlayers, "heat.ember", "heat.ember")
	s.rejects = newRejectionTelemetry(reg, "heat")

	return s
}

// Init resets session state for a new game
func (s *HeatSystem) Init() {
	s.statCurrent.Reset()
	s.statOverheat.Reset()
	s.statBurst.Reset()
	s.statOwed.Reset()
	s.statAtMax.Reset()
	s.statEmber.Reset()
	s.rejects.Reset()
	s.enabled = true
}

func (s *HeatSystem) Name() string { return "heat" }

func (s *HeatSystem) Priority() int { return parameter.PriorityHeat }

// Update advances burst flash and ember decay for every cursor
func (s *HeatSystem) Update() {
	if !s.enabled {
		return
	}

	s.publishSlots()

	dt := s.world.Resources.Time.DeltaTime

	s.world.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
		// D-2: a remote cursor's heat and burst flash are transported, not aged here
		if !s.world.SimulatesLocally(e) {
			return true
		}

		// Burst flash is local view state and ages even without a heat component
		if view, ok := s.world.Components.CursorView.GetPtr(e); ok && view.BurstFlashRemaining > 0 {
			view.BurstFlashRemaining = max(view.BurstFlashRemaining-dt, 0)
		}

		heatComp, ok := s.world.Components.Heat.GetPtr(e)
		if !ok {
			return true
		}
		// A cursor still standing leaves what it owed with its tick, as its energy does
		if heatComp.Owed != 0 && !cursorDefeated(s.world, e) {
			heatComp.Owed = 0
			s.publish(e, heatComp)
		}
		if !heatComp.EmberActive {
			return true
		}

		heatComp.EmberElapsed += dt
		if heatComp.EmberElapsed >= parameter.EmberDecayInterval {
			wasDefeated := cursorDefeated(s.world, e)
			heatComp.Current -= parameter.EmberDecayAmount
			heatComp.EmberElapsed = 0

			// Crossed, so a scenario timing a turn by the ember ends it on every instance
			if heatComp.Current <= 0 {
				heatComp.Current = 0
				heatComp.EmberActive = false
				s.world.PushCrossing(event.EventEmberSpent, &event.HeatBurstPayload{Entity: e})
			}
			// Enforce invariant: heat < max → no overheat
			if heatComp.Current < parameter.HeatMax {
				heatComp.Overheat = 0
			}
			s.publish(e, heatComp)
			s.pushDefeatTransition(e, wasDefeated)
		}
		return true
	})
}

func (s *HeatSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventHeatAddRequest,
		event.EventHeatSetRequest,
		event.EventHeatSpendRequest,
		event.EventHeatEmberRequest,
		event.EventBurstSpendRequest,
		event.EventShieldDrainRequest,
		event.EventCursorArmRequest,
		event.EventCursorDespawned,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent processes heat commands, each naming the cursor it acts on
func (s *HeatSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
	}

	if !s.enabled {
		if ev.Type != event.EventMetaSystemCommandRequest {
			s.rejects.disabled.Add(1)
		}
		return
	}

	if ev.Type == event.EventCursorDespawned {
		if p, ok := ev.Payload.(*event.CursorDespawnedPayload); ok {
			s.clearSlot(p.Slot)
		}
		return
	}

	switch ev.Type {
	case event.EventHeatAddRequest:
		if payload, ok := ev.Payload.(*event.HeatAddRequestPayload); ok {
			cursor := s.world.ResolveOwnedCursor(payload.Entity)
			if cursor == 0 {
				s.rejects.cursor.Add(1)
				return
			}
			s.addHeat(cursor, payload.Delta, payload.Drain)
		}
	case event.EventHeatSetRequest:
		if payload, ok := ev.Payload.(*event.HeatSetRequestPayload); ok {
			cursor := s.world.ResolveOwnedCursor(payload.Entity)
			if cursor == 0 {
				s.rejects.cursor.Add(1)
				return
			}
			s.setHeat(cursor, payload.Value)
		}
	case event.EventHeatSpendRequest:
		if p, ok := ev.Payload.(*event.HeatSpendRequestPayload); ok && p.Amount > 0 {
			cursor := s.world.ResolveOwnedCursor(p.Entity)
			if cursor == 0 {
				s.rejects.cursor.Add(1)
				return
			}
			if heat, ok := s.world.Components.Heat.GetPtr(cursor); ok {
				s.setHeat(cursor, heat.Current+heat.Overheat-p.Amount)
			}
		}
	case event.EventHeatEmberRequest:
		if p, ok := ev.Payload.(*event.HeatEmberRequestPayload); ok {
			cursor := s.world.ResolveOwnedCursor(p.Entity)
			if cursor == 0 {
				s.rejects.cursor.Add(1)
				return
			}
			if heat, ok := s.world.Components.Heat.GetPtr(cursor); ok && heat.EmberActive != p.Lit {
				heat.EmberActive, heat.EmberElapsed = p.Lit, 0
				s.publish(cursor, heat)
			}
		}
	case event.EventBurstSpendRequest:
		if p, ok := ev.Payload.(*event.BurstSpendRequestPayload); ok {
			cursor := s.world.ResolveOwnedCursor(p.Entity)
			if cursor == 0 {
				s.rejects.cursor.Add(1)
				return
			}
			if heat, ok := s.world.Components.Heat.GetPtr(cursor); ok {
				heat.Burst = 0
				s.publish(cursor, heat)
			}
		}
	case event.EventShieldDrainRequest:
		if p, ok := ev.Payload.(*event.ShieldDrainRequestPayload); ok {
			if cursor := s.world.ResolveOwnedCursor(p.Entity); cursor != 0 {
				s.chargeBurst(cursor, parameter.BurstPerShieldHit)
			}
		}
	case event.EventCursorArmRequest:
		if p, ok := ev.Payload.(*event.CursorArmRequestPayload); ok {
			if cursor := s.world.Resources.Player.Entity; cursor != 0 {
				// An ember already lit keeps its decay phase
				if heat, ok := s.world.Components.Heat.GetPtr(cursor); ok && heat.EmberActive != p.Ember {
					heat.EmberActive, heat.EmberElapsed = p.Ember, 0
				}
				s.setHeat(cursor, p.Heat)
			}
		}
	}
}

// addHeat applies a delta to one cursor with clamping and overheat rollover. A hit's
// heat past zero is owed rather than dropped at the clamp, as heat and as energy at
// the hit's drain to its heat, rounded up; a gain of either pays its own first, so
// one in the same settle, or one a held defeat waits on, sums with the hit.
func (s *HeatSystem) addHeat(cursor core.Entity, delta, drain int) {
	heatComp, ok := s.world.Components.Heat.GetPtr(cursor)
	if !ok {
		return
	}
	wasDefeated := cursorDefeated(s.world, cursor)

	if past := -(heatComp.Current + delta); past > 0 && drain > 0 {
		heatComp.Owed += past
		s.world.PushLocal(event.EventEnergyAddRequest, &event.EnergyAddPayload{
			Entity: cursor,
			Delta:  (past*drain - delta - 1) / -delta,
			Type:   component.EnergyDeltaPenalty,
		})
	}
	if paid := min(heatComp.Owed, max(delta, 0)); paid > 0 {
		heatComp.Owed -= paid
		if delta -= paid; delta == 0 {
			s.publish(cursor, heatComp)
			return
		}
	}

	// A penalty resets overheat; a gain fills the burst meter
	if delta < 0 {
		heatComp.Overheat = 0
		s.world.PushLocal(event.EventSoundRequest, &event.SoundRequestPayload{Name: parameter.SoundMetalHit})
	} else {
		heatComp.Burst = min(heatComp.Burst+delta*parameter.BurstPerHeat, parameter.BurstFull)
	}

	// Update heat, clamp to bounds, accumulate overheat
	newVal := max(0, heatComp.Current+delta)
	if newVal > parameter.HeatMax {
		heatComp.Overheat += newVal - parameter.HeatMax
		newVal = parameter.HeatMax
	}
	heatComp.Current = newVal

	// Trigger and reset overheat if at or above max
	if heatComp.Overheat >= parameter.HeatMaxOverheat {
		heatComp.Overheat = 0
		if view, ok := s.world.Components.CursorView.GetPtr(cursor); ok {
			view.BurstFlashRemaining = parameter.HeatBurstFlashDuration
		}
		heatComp.EmberActive = true
		heatComp.EmberElapsed = 0
		s.world.PushLocal(event.EventHeatBurst, &event.HeatBurstPayload{Entity: cursor})
	}

	s.publish(cursor, heatComp)
	s.pushDefeatTransition(cursor, wasDefeated)
}

// chargeBurst fills one cursor's burst meter by n, up to full
func (s *HeatSystem) chargeBurst(cursor core.Entity, n int) {
	if heat, ok := s.world.Components.Heat.GetPtr(cursor); ok && heat.Burst < parameter.BurstFull {
		heat.Burst = min(heat.Burst+n, parameter.BurstFull)
		s.publish(cursor, heat)
	}
}

// setHeat writes an absolute value to one cursor, what passes the meter spilling
// into overheat up to overheat's own; a set never bursts, the gain that fills it does
func (s *HeatSystem) setHeat(cursor core.Entity, value int) {
	heatComp, ok := s.world.Components.Heat.GetPtr(cursor)
	if !ok {
		return
	}
	wasDefeated := cursorDefeated(s.world, cursor)

	value = max(0, min(value, parameter.HeatMax+parameter.HeatMaxOverheat))
	heatComp.Current = min(value, parameter.HeatMax)
	heatComp.Overheat = value - heatComp.Current
	heatComp.Owed = 0

	s.publish(cursor, heatComp)
	s.pushDefeatTransition(cursor, wasDefeated)
}

// publish mirrors one cursor's heat into its roster slot
func (s *HeatSystem) publish(cursor core.Entity, heatComp *component.HeatComponent) {
	slot, ok := s.world.CursorSlot(cursor)
	if !ok {
		return
	}
	s.statCurrent.Store(slot, int64(heatComp.Current))
	s.statOverheat.Store(slot, int64(heatComp.Overheat))
	s.statBurst.Store(slot, int64(heatComp.Burst))
	s.statOwed.Store(slot, int64(heatComp.Owed))
	s.statAtMax.Store(slot, heatComp.Current >= parameter.HeatMax)
	s.statEmber.Store(slot, heatComp.EmberActive)
}

// publishSlots mirrors every rostered cursor's heat, a peer's included. See
// eachRosterSlot.
func (s *HeatSystem) publishSlots() {
	eachRosterSlot(s.world, func(slot uint8, cursor core.Entity) {
		heat, ok := s.world.Components.Heat.GetPtr(cursor)
		if !ok {
			s.clearSlot(slot)
			return
		}
		s.publish(cursor, heat)
	})
}

// clearSlot zeroes a retired slot's cells
func (s *HeatSystem) clearSlot(slot uint8) {
	s.statCurrent.Store(slot, 0)
	s.statOverheat.Store(slot, 0)
	s.statBurst.Store(slot, 0)
	s.statOwed.Store(slot, 0)
	s.statAtMax.Store(slot, false)
	s.statEmber.Store(slot, false)
}

// pushDefeatTransition crosses only changes to the combined lifecycle predicate.
func (s *HeatSystem) pushDefeatTransition(cursor core.Entity, was bool) {
	now := cursorDefeated(s.world, cursor)
	if now == was {
		return
	}
	s.world.PushCrossing(event.EventCursorDefeatState, &event.CursorDefeatStatePayload{
		Entity: cursor, Defeated: now, ProducedTick: s.world.Resources.Game.State.GetGameTicks(),
	})
}
