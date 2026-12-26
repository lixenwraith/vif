package system

import (
	"math"
	"sync/atomic"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/status"
)

// EnergySystem owns EnergyComponent mutations; every cursor carries its own energy
type EnergySystem struct {
	world *engine.World

	// Per-cursor state
	statCurrent *status.PlayerInt
	statOwed    *status.PlayerInt

	// Cycle difficulty scaling is world state MetaSystem owns and carries (D-19);
	// this reads it to scale penalties
	statDamageMultiplier *atomic.Int64

	// Roster-wide occurrence counters
	statPenaltyCount     *atomic.Int64
	statRewardCount      *atomic.Int64
	statSpendCount       *atomic.Int64
	statPassiveCount     *atomic.Int64
	statPassiveDrained   *atomic.Int64
	statCrossedZeroCount *atomic.Int64
	statPenaltyRejects   *atomic.Int64
	statCursorRejects    *atomic.Int64
	statMissingEnergy    *atomic.Int64
	statDisabled         *atomic.Int64

	toggle
}

// NewEnergySystem creates a new energy system
func NewEnergySystem(world *engine.World) engine.System {
	s := &EnergySystem{world: world}

	reg := world.Resources.Status
	s.statCurrent = status.NewPlayerInt(reg, parameter.MaxPlayers, "energy.current", "energy.current")
	s.statOwed = status.NewPlayerInt(reg, parameter.MaxPlayers, "energy.owed", "energy.owed")
	s.statDamageMultiplier = reg.Ints.Get("energy.damage_multiplier")
	s.statPenaltyCount = reg.Ints.Get("energy.penalty_count")
	s.statRewardCount = reg.Ints.Get("energy.reward_count")
	s.statSpendCount = reg.Ints.Get("energy.spend_count")
	s.statPassiveCount = reg.Ints.Get("energy.passive_count")
	s.statPassiveDrained = reg.Ints.Get("energy.passive_drained")
	s.statCrossedZeroCount = reg.Ints.Get("energy.crossed_zero_count")
	s.statPenaltyRejects = reg.Ints.Get("energy.penalty_rejects")
	s.statCursorRejects = reg.Ints.Get("energy.cursor_rejects")
	s.statMissingEnergy = reg.Ints.Get("energy.missing_energy_rejects")
	s.statDisabled = reg.Ints.Get("energy.disabled_rejects")

	return s
}

// Init resets session state for a new game
func (s *EnergySystem) Init() {
	s.statCurrent.Reset()
	s.statOwed.Reset()
	s.statPenaltyCount.Store(0)
	s.statRewardCount.Store(0)
	s.statSpendCount.Store(0)
	s.statPassiveCount.Store(0)
	s.statPassiveDrained.Store(0)
	s.statCrossedZeroCount.Store(0)
	s.statPenaltyRejects.Store(0)
	s.statCursorRejects.Store(0)
	s.statMissingEnergy.Store(0)
	s.statDisabled.Store(0)

	s.enabled = true
}

// Name returns system's name
func (s *EnergySystem) Name() string { return "energy" }

// Priority returns the system's priority
func (s *EnergySystem) Priority() int { return parameter.PriorityEnergy }

// EventTypes returns the event types EnergySystem handles
func (s *EnergySystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventEnergyAddRequest,
		event.EventEnergySetRequest,
		event.EventCursorArmRequest,
		event.EventEnergyGlyphConsumed,
		event.EventEnergyBlinkStart,
		event.EventEnergyBlinkStop,
		event.EventCursorDespawned,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent processes energy events; each command names the cursor it acts on
func (s *EnergySystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
	}

	if !s.enabled {
		switch ev.Type {
		case event.EventEnergyAddRequest, event.EventEnergySetRequest, event.EventEnergyGlyphConsumed,
			event.EventEnergyBlinkStart, event.EventEnergyBlinkStop:
			s.statDisabled.Add(1)
		}
		return
	}

	// World-scoped events resolve no cursor of their own
	switch ev.Type {
	case event.EventCursorDespawned:
		if p, ok := ev.Payload.(*event.CursorDespawnedPayload); ok {
			s.statCurrent.Store(p.Slot, 0)
			s.statOwed.Store(p.Slot, 0)
		}
		return
	}

	switch ev.Type {
	case event.EventEnergyAddRequest:
		if payload, ok := ev.Payload.(*event.EnergyAddPayload); ok {
			cursor := s.world.ResolveOwnedCursor(payload.Entity)
			if cursor == 0 {
				s.statCursorRejects.Add(1)
				return
			}
			s.addEnergy(cursor, int64(payload.Delta), payload.Percentage, payload.Type)
		}

	case event.EventEnergySetRequest:
		if payload, ok := ev.Payload.(*event.EnergySetPayload); ok {
			cursor := s.world.ResolveOwnedCursor(payload.Entity)
			if cursor == 0 {
				s.statCursorRejects.Add(1)
				return
			}
			value := int64(payload.Value)
			if energyComp, ok := s.world.Components.Energy.GetPtr(cursor); ok && payload.Flip {
				value = -energyComp.Current
			}
			s.setEnergy(cursor, value)
			if payload.Weapons {
				for wt := range component.WeaponCount {
					s.world.PushLocal(event.EventWeaponAddRequest, &event.WeaponAddRequestPayload{Entity: cursor, Weapon: wt})
				}
			}
			if payload.Charges > 0 {
				s.world.PushLocal(event.EventWeaponSetRequest, &event.WeaponSetRequestPayload{
					Entity: cursor, Weapon: payload.Weapon, Charges: payload.Charges,
				})
			}
		}
	case event.EventCursorArmRequest:
		if p, ok := ev.Payload.(*event.CursorArmRequestPayload); ok {
			if cursor := s.world.Resources.Player.Entity; cursor != 0 {
				s.setEnergy(cursor, int64(p.Energy))
			}
		}

	case event.EventEnergyGlyphConsumed:
		if payload, ok := ev.Payload.(*event.EnergyGlyphConsumedPayload); ok {
			cursor := s.world.ResolveOwnedCursor(payload.Entity)
			if cursor == 0 {
				s.statCursorRejects.Add(1)
				return
			}
			s.handleGlyphConsumed(cursor, payload.Type, payload.Level)
		}

	case event.EventEnergyBlinkStart:
		if payload, ok := ev.Payload.(*event.EnergyBlinkPayload); ok {
			cursor := s.world.ResolveOwnedCursor(payload.Entity)
			if cursor == 0 {
				s.statCursorRejects.Add(1)
				return
			}
			s.startBlink(cursor, payload.Type, payload.Level)
		}

	case event.EventEnergyBlinkStop:
		if payload, ok := ev.Payload.(*event.EnergyBlinkStopPayload); ok {
			if cursor := s.world.ResolveOwnedCursor(payload.Entity); cursor != 0 {
				s.stopBlink(cursor)
			} else {
				s.statCursorRejects.Add(1)
			}
		}
	}
}

// Update ages blink and error flash and reconciles shield state, per cursor
func (s *EnergySystem) Update() {
	if !s.enabled {
		return
	}

	s.publishSlots()

	dt := s.world.Resources.Time.DeltaTime

	s.world.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
		// D-2: a remote cursor's energy, view timers and shield state all arrive as
		// transported values, so writing them here would be a second authority
		if !s.world.SimulatesLocally(e) {
			return true
		}

		// Local view timers; neither reaches shared simulation
		if view, ok := s.world.Components.CursorView.GetPtr(e); ok {
			if view.ErrorFlashRemaining > 0 {
				view.ErrorFlashRemaining = max(view.ErrorFlashRemaining-dt, 0)
			}
			if view.BlinkActive {
				view.BlinkRemaining -= dt
				if view.BlinkRemaining <= 0 {
					view.BlinkRemaining = 0
					view.BlinkActive = false
				}
			}
		}

		var energy int64
		if energyComp, ok := s.world.Components.Energy.GetPtr(e); ok {
			energy = energyComp.Current
			// A cursor its heat still stands for leaves what it owed with its tick;
			// a defeated one keeps it for the gains its defeat waits on
			if energyComp.Owed != 0 && !cursorDefeated(s.world, e) {
				energyComp.Owed = 0
				s.publishOwed(e, 0)
			}
		}

		// Evaluate shield activation state for this cursor alone
		if shieldComp, ok := s.world.Components.Shield.GetPtr(e); ok {
			if up := energy != 0 || shieldComp.Raised; up && !shieldComp.Active {
				s.world.PushLocal(event.EventShieldActivate, &event.ShieldActivatePayload{Entity: e})
			} else if !up && shieldComp.Active {
				s.world.PushLocal(event.EventShieldDeactivate, &event.ShieldDeactivatePayload{Entity: e})
			}
		}
		return true
	})
}

// addEnergy applies a delta to one cursor's energy
func (s *EnergySystem) addEnergy(cursor core.Entity, delta int64, percentage bool, deltaType component.EnergyDeltaType) {
	energyComp, ok := s.world.Components.Energy.GetPtr(cursor)
	if !ok {
		s.statMissingEnergy.Add(1)
		return
	}
	wasDefeated := cursorDefeated(s.world, cursor)

	currentEnergy := energyComp.Current

	if percentage {
		// A share of no energy is none, not the one a share of a little rounds up to,
		// which would move energy off zero
		if currentEnergy == 0 {
			return
		}
		delta = (delta * currentEnergy) / 100
		if delta == 0 {
			delta = 1 // Min value clamp
		}
	}

	if delta == 0 {
		return
	}

	// Defensive absolute magnitude; the delta type carries the direction
	absDelta := absI64(delta)

	// Apply cycle damage multiplier to penalties
	if deltaType == component.EnergyDeltaPenalty {
		absDelta *= max(s.statDamageMultiplier.Load(), 1)
	}

	var newEnergy int64
	var crossedZero bool
	switch deltaType {
	case component.EnergyDeltaReward:
		// A stepped shield's energy only runs down
		if shield, ok := s.world.Components.Shield.GetComponent(cursor); ok && shield.Step > 0 {
			return
		}
		s.statRewardCount.Add(1)
		// What damage left owed is paid first: a gain lifts no defeat a larger hit
		// in the same settle stands behind
		if absDelta = s.payOwed(cursor, energyComp, absDelta); absDelta == 0 {
			return
		}
		// Absolute value increase, can't cross zero
		if currentEnergy < 0 {
			newEnergy = currentEnergy - absDelta
		} else {
			newEnergy = currentEnergy + absDelta
		}

	case component.EnergyDeltaPenalty:
		// A sheltering boost protects from penalties
		if boostEffects(s.world, cursor)&component.BoostShelters != 0 {
			s.statPenaltyRejects.Add(1)
			return
		}
		// A shield raised over no energy has none to lose, and falls no second time
		if shield, ok := s.world.Components.Shield.GetComponent(cursor); ok && shield.Raised && currentEnergy == 0 {
			s.statPenaltyRejects.Add(1)
			return
		}
		// Ember protects from penalties
		if heatComp, ok := s.world.Components.Heat.GetPtr(cursor); ok && heatComp.EmberActive {
			s.statPenaltyRejects.Add(1)
			return
		}
		s.statPenaltyCount.Add(1)
		newEnergy, crossedZero = convergeToZero(currentEnergy, absDelta, true)
		// What the energy could not pay is owed, not dropped at the clamp
		if over := absDelta - absI64(currentEnergy); over > 0 {
			energyComp.Owed += over
			s.publishOwed(cursor, energyComp.Owed)
		}

	case component.EnergyDeltaPassive:
		// Bypasses ember/boost, convergent clamp to zero. Counted because it is the
		// one delta class no player action produces: without a counter "the drain
		// has stopped" and "the drain is working and something else is paying for
		// it" read the same on a status bar.
		s.statPassiveCount.Add(1)
		s.statPassiveDrained.Add(absDelta)
		newEnergy, crossedZero = convergeToZero(currentEnergy, absDelta, true)

	case component.EnergyDeltaSpend:
		// A spend takes from the energy there is; at zero there is none to take
		if currentEnergy == 0 {
			return
		}
		s.statSpendCount.Add(1)
		// Convergent to zero, can cross zero
		newEnergy, crossedZero = convergeToZero(currentEnergy, absDelta, false)
	}

	energyComp.Current = newEnergy
	s.publish(cursor, newEnergy)
	s.pushDefeatTransition(cursor, wasDefeated)

	// The shield follows energy within the settle, so a later system's hit next
	// tick reads what the last change left, not a zero a gain since undid
	if newEnergy == 0 {
		// A hit at zero changed nothing to signal; one taking energy to zero did
		if currentEnergy != 0 {
			s.world.PushLocal(event.EventShieldDeactivate, &event.ShieldDeactivatePayload{Entity: cursor})
			s.world.PushLocal(event.EventEnergyCrossedZero, &event.EnergyCrossedZeroPayload{Entity: cursor})
			s.statCrossedZeroCount.Add(1)
		}
		return
	}
	if currentEnergy == 0 {
		s.world.PushLocal(event.EventShieldActivate, &event.ShieldActivatePayload{Entity: cursor})
	}

	// Signal to remove buffs
	if crossedZero {
		s.world.PushLocal(event.EventEnergyCrossedZero, &event.EnergyCrossedZeroPayload{Entity: cursor})
		s.statCrossedZeroCount.Add(1)
	}
}

// convergeToZero moves value toward zero by mag; clamp stops it at zero
func convergeToZero(value, mag int64, clamp bool) (result int64, crossed bool) {
	if value < 0 {
		result = value + mag
		if result > 0 {
			crossed = true
			if clamp {
				result = 0
			}
		}
		return result, crossed
	}
	result = value - mag
	if result < 0 {
		crossed = true
		if clamp {
			result = 0
		}
	}
	return result, crossed
}

// payOwed pays what one cursor owes out of a gain of mag, returning what is left of
// the gain to raise its energy with
func (s *EnergySystem) payOwed(cursor core.Entity, energyComp *component.EnergyComponent, mag int64) int64 {
	paid := min(energyComp.Owed, mag)
	if paid <= 0 {
		return mag
	}
	energyComp.Owed -= paid
	s.publishOwed(cursor, energyComp.Owed)
	return mag - paid
}

// setEnergy writes an absolute value to one cursor
func (s *EnergySystem) setEnergy(cursor core.Entity, value int64) {
	energyComp, ok := s.world.Components.Energy.GetPtr(cursor)
	if !ok {
		return
	}
	wasDefeated := cursorDefeated(s.world, cursor)

	currentEnergy := energyComp.Current
	if (currentEnergy < 0 && value > 0) || (currentEnergy >= 0 && value < 0) {
		s.world.PushLocal(event.EventEnergyCrossedZero, &event.EnergyCrossedZeroPayload{Entity: cursor})
		s.statCrossedZeroCount.Add(1)
	}
	if value == 0 {
		s.world.PushLocal(event.EventShieldDeactivate, &event.ShieldDeactivatePayload{Entity: cursor})
		s.world.PushLocal(event.EventEnergyCrossedZero, &event.EnergyCrossedZeroPayload{Entity: cursor})
	}

	// A set, an arm's or a reset's, starts the cursor over owing nothing
	energyComp.Current, energyComp.Owed = value, 0
	s.publish(cursor, value)
	s.publishOwed(cursor, 0)
	s.pushDefeatTransition(cursor, wasDefeated)
}

// handleGlyphConsumed applies energy from a glyph destroyed by one cursor
func (s *EnergySystem) handleGlyphConsumed(cursor core.Entity, glyphType component.GlyphType, _ component.GlyphLevel) {
	heatComp, ok := s.world.Components.Heat.GetPtr(cursor)
	if !ok {
		return
	}

	energyComp, ok := s.world.Components.Energy.GetPtr(cursor)
	if !ok {
		return
	}
	wasDefeated := cursorDefeated(s.world, cursor)

	heat := heatComp.Current
	var delta int
	switch glyphType {
	case component.GlyphBlue:
		delta = parameter.EnergyBaseBlue * heat
	case component.GlyphGreen:
		delta = parameter.EnergyBaseGreen * heat
	case component.GlyphRed:
		delta = parameter.EnergyBaseRed * heat
	default:
		return
	}

	currentEnergy := energyComp.Current
	change := int64(delta)
	// Off zero a glyph is a gain of either sign, which pays what is owed first
	if currentEnergy == 0 && change != 0 {
		paid := absI64(change) - s.payOwed(cursor, energyComp, absI64(change))
		if change > 0 {
			change -= paid
		} else {
			change += paid
		}
	}
	newEnergy := currentEnergy + change

	energyComp.Current = newEnergy
	s.publish(cursor, newEnergy)
	s.pushDefeatTransition(cursor, wasDefeated)

	if newEnergy == 0 {
		if currentEnergy != 0 {
			s.world.PushLocal(event.EventShieldDeactivate, &event.ShieldDeactivatePayload{Entity: cursor})
			s.world.PushLocal(event.EventEnergyCrossedZero, &event.EnergyCrossedZeroPayload{Entity: cursor})
		}
		return
	}
	if currentEnergy == 0 {
		s.world.PushLocal(event.EventShieldActivate, &event.ShieldActivatePayload{Entity: cursor})
	}

	if (newEnergy > 0 && currentEnergy < 0) || (newEnergy < 0 && currentEnergy > 0) {
		s.world.PushLocal(event.EventEnergyCrossedZero, &event.EnergyCrossedZeroPayload{Entity: cursor})
	}
}

// startBlink activates blink state on one cursor's view
func (s *EnergySystem) startBlink(cursor core.Entity, blinkType, blinkLevel int) {
	view, ok := s.world.Components.CursorView.GetPtr(cursor)
	if !ok {
		return
	}
	view.BlinkActive = true
	view.BlinkType = blinkType
	view.BlinkLevel = blinkLevel
	view.BlinkRemaining = parameter.EnergyBlinkTimeout
}

// stopBlink clears blink state on one cursor's view
func (s *EnergySystem) stopBlink(cursor core.Entity) {
	view, ok := s.world.Components.CursorView.GetPtr(cursor)
	if !ok {
		return
	}
	view.BlinkActive = false
	view.BlinkRemaining = 0
}

// publish mirrors one cursor's energy into its roster slot
func (s *EnergySystem) publish(cursor core.Entity, value int64) {
	if slot, ok := s.world.CursorSlot(cursor); ok {
		s.statCurrent.Store(slot, value)
	}
}

// publishOwed mirrors what one cursor owes into its roster slot
func (s *EnergySystem) publishOwed(cursor core.Entity, owed int64) {
	if slot, ok := s.world.CursorSlot(cursor); ok {
		s.statOwed.Store(slot, owed)
	}
}

// publishSlots mirrors every rostered cursor's energy, a peer's included. See
// eachRosterSlot for why reporting is not gated by D-2 the way writing is.
func (s *EnergySystem) publishSlots() {
	eachRosterSlot(s.world, func(slot uint8, cursor core.Entity) {
		var v, owed int64
		if c, ok := s.world.Components.Energy.GetPtr(cursor); ok {
			v, owed = c.Current, c.Owed
		}
		s.statCurrent.Store(slot, v)
		s.statOwed.Store(slot, owed)
	})
}

// pushDefeatTransition crosses only changes to the combined lifecycle predicate.
func (s *EnergySystem) pushDefeatTransition(cursor core.Entity, was bool) {
	now := cursorDefeated(s.world, cursor)
	if now == was {
		return
	}
	s.world.PushCrossing(event.EventCursorDefeatState, &event.CursorDefeatStatePayload{
		Entity: cursor, Defeated: now, ProducedTick: s.world.Resources.Game.State.GetGameTicks(),
	})
}

// absI64 returns the magnitude of v, the least value's the greatest there is
func absI64(v int64) int64 {
	if v < 0 {
		return -max(v, -math.MaxInt64)
	}
	return v
}
