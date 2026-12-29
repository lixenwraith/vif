package system

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/status"
)

// ShieldSystem owns shield activation and drain; every cursor carries its own shield
type ShieldSystem struct {
	world *engine.World

	statActive    *status.PlayerBool
	statShieldHit *atomic.Int64
	rejects       rejectionTelemetry

	lastHitSound time.Time // game time of the last hit sound; local audio only
	toggle
}

// NewShieldSystem creates a new shield system
func NewShieldSystem(world *engine.World) engine.System {
	s := &ShieldSystem{world: world}

	reg := world.Resources.Status
	s.statActive = status.NewPlayerBool(reg, parameter.MaxPlayers, "shield.active", "shield.active")
	s.statShieldHit = reg.Ints.Get("shield.shield_hit")
	s.rejects = newRejectionTelemetry(reg, "shield")

	return s
}

// Init resets session state for a new game
func (s *ShieldSystem) Init() {
	s.statActive.Reset()
	s.statShieldHit.Store(0)
	s.rejects.Reset()
	s.lastHitSound = time.Time{}
	s.enabled = true
}

// Name returns system's name
func (s *ShieldSystem) Name() string { return "shield" }

// Priority returns the system's priority
func (s *ShieldSystem) Priority() int { return parameter.PriorityShield }

// EventTypes returns the event types ShieldSystem handles
func (s *ShieldSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventShieldActivate,
		event.EventShieldDeactivate,
		event.EventShieldDrainRequest,
		event.EventCursorDespawned,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent processes shield commands, each naming the cursor it acts on
func (s *ShieldSystem) HandleEvent(ev event.GameEvent) {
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
			s.statActive.Store(p.Slot, false)
		}
		return
	}

	switch ev.Type {
	case event.EventShieldActivate:
		if payload, ok := ev.Payload.(*event.ShieldActivatePayload); ok {
			if cursor := s.world.ResolveOwnedCursor(payload.Entity); cursor != 0 {
				s.setActive(cursor, true)
			} else {
				s.rejects.cursor.Add(1)
			}
		}

	case event.EventShieldDeactivate:
		if payload, ok := ev.Payload.(*event.ShieldDeactivatePayload); ok {
			if cursor := s.world.ResolveOwnedCursor(payload.Entity); cursor != 0 {
				s.setActive(cursor, false)
			} else {
				s.rejects.cursor.Add(1)
			}
		}

	case event.EventShieldDrainRequest:
		if payload, ok := ev.Payload.(*event.ShieldDrainRequestPayload); ok {
			cursor := s.world.ResolveOwnedCursor(payload.Entity)
			if cursor == 0 {
				s.rejects.cursor.Add(1)
				return
			}
			s.world.PushLocal(event.EventEnergyAddRequest, &event.EnergyAddPayload{
				Entity:     cursor,
				Delta:      payload.Value,
				Percentage: false,
				Type:       component.EnergyDeltaPenalty,
			})
			if now := s.world.Resources.Time.GameTime; now.Sub(s.lastHitSound) >= parameter.ShieldHitSoundInterval {
				s.lastHitSound = now
				s.world.PushLocal(event.EventSoundRequest, &event.SoundRequestPayload{Name: parameter.SoundShield})
			}

			s.statShieldHit.Add(1)
		}
	}
}

// setActive raises or drops one cursor's shield at the reach it holds and refreshes its ping bounds
func (s *ShieldSystem) setActive(cursor core.Entity, active bool) {
	shield, ok := s.world.Components.Shield.GetPtr(cursor)
	if !ok {
		return
	}

	if active && !shield.Active {
		// The drain interval starts when the shield does. Inheriting whatever age the
		// component was carrying makes the first period of every activation either
		// instant or arbitrary; a shield already up keeps its interval.
		shield.DrainElapsed = 0
	}
	shield.Active = active
	s.world.UpdateBoundsRadius()

	if slot, ok := s.world.CursorSlot(cursor); ok {
		s.statActive.Store(slot, active)
	}
}

// publishSlots mirrors every rostered cursor's shield state, a peer's included.
// See eachRosterSlot.
func (s *ShieldSystem) publishSlots() {
	eachRosterSlot(s.world, func(slot uint8, cursor core.Entity) {
		shield, ok := s.world.Components.Shield.GetPtr(cursor)
		s.statActive.Store(slot, ok && shield.Active)
	})
}

// Update handles passive shield drain for every shielded cursor
func (s *ShieldSystem) Update() {
	if !s.enabled {
		return
	}

	dt := s.world.Resources.Time.DeltaTime
	s.publishSlots()

	s.world.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
		// D-2: the owner drains its own shield and transports the result
		if !s.world.SimulatesLocally(e) {
			return true
		}

		shieldComp, ok := s.world.Components.Shield.GetPtr(e)
		if !ok || !shieldComp.Active {
			return true
		}
		// A stepped shield shows the steps of energy it holds and drains none of it
		if shieldComp.Step > 0 {
			if energy, ok := s.world.Components.Energy.GetComponent(e); ok {
				steps := min(absI64(energy.Current)/shieldComp.Step, int64(len(visual.ShieldRamp)-1))
				shieldComp.Color = visual.ShieldRamp[steps]
			}
			return true
		}

		shieldComp.DrainElapsed += dt
		if shieldComp.DrainElapsed >= parameter.ShieldPassiveDrainInterval {
			s.world.PushLocal(event.EventEnergyAddRequest, &event.EnergyAddPayload{
				Entity:     e,
				Delta:      parameter.ShieldPassiveEnergyPercentDrain,
				Percentage: true,
				Type:       component.EnergyDeltaPassive,
			})
			shieldComp.DrainElapsed = 0
		}
		return true
	})
}

func (s *ShieldSystem) SaveLocal() ([]byte, error) { return json.Marshal(s.lastHitSound) }

func (s *ShieldSystem) LoadLocal(data []byte) error {
	if err := json.Unmarshal(data, &s.lastHitSound); err != nil {
		return fmt.Errorf("shield: %w", err)
	}
	return nil
}
