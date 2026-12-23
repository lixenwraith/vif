package system

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// PickupSystem is the player's side of a gold sequence. Each cursor this instance
// simulates works on the members it covers, a tick of its time split among them
// and crossed as work off their time left (D-3); while the cursor this instance
// looks from covers one, the sequence resonates and its countdown flashes.
type PickupSystem struct {
	world *engine.World

	// owed is the work crossed for a member and not yet applied: the next split
	// leaves out a member that work already takes, and one whose crossing went
	// void lapses
	owed []owedWork

	members []core.Entity // the sequence's members this tick
	covered []core.Entity // those one cursor covers and still owes work
	sounds  bool          // the resonance was asked for last tick

	toggle
}

// owedWork is the work in flight for one member and the tick it last grew
type owedWork struct {
	Member core.Entity   `json:"member"`
	Work   time.Duration `json:"work"`
	At     uint64        `json:"at"`
}

func NewPickupSystem(world *engine.World) engine.System {
	return &PickupSystem{world: world}
}

func (s *PickupSystem) Init() {
	s.owed = s.owed[:0]
	s.sounds = false
	s.enabled = true
}

func (s *PickupSystem) Name() string { return "pickup" }

func (s *PickupSystem) Priority() int { return parameter.PriorityPickup }

func (s *PickupSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventGoldPickup,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent settles the work of this instance's own that has applied
func (s *PickupSystem) HandleEvent(ev event.GameEvent) {
	switch p := ev.Payload.(type) {
	case *event.MetaSystemCommandPayload:
		if ev.Type == event.EventMetaSystemCommandRequest && p.SystemName == s.Name() {
			s.enabled = p.Enabled
		}
	case *event.GoldPickupPayload:
		if !s.world.SimulatesLocally(p.Entity) {
			return
		}
		for _, m := range p.Members {
			if i := s.owedAt(m); i >= 0 {
				s.owed[i].Work -= p.Work
			}
		}
	}
}

func (s *PickupSystem) Update() {
	if !s.enabled {
		return
	}
	gold := s.world.Components.Gold
	now := s.world.Resources.Game.State.GetGameTicks()
	s.owed = slices.DeleteFunc(s.owed, func(o owedWork) bool {
		return o.Work <= 0 || now > o.At+parameter.NetworkApplyHorizonTicks || !gold.HasEntity(o.Member)
	})
	s.members = append(s.members[:0], gold.Entities()...)
	s.cue()
	// A viewer's world has no player to pick anything up
	if len(s.members) == 0 || s.world.Watches() {
		return
	}
	dt := s.world.Resources.Time.DeltaTime
	s.world.Components.Cursor.Each(func(cursor core.Entity, _ *component.CursorComponent) bool {
		if s.world.SimulatesLocally(cursor) {
			s.work(cursor, dt, now)
		}
		return true
	})
}

// work crosses one tick of a cursor's time, split among the members of one
// sequence it covers that the work in flight leaves time on. It reads the cell
// the player sees the shield round (D-18), as a nugget's collection does.
func (s *PickupSystem) work(cursor core.Entity, dt time.Duration, now uint64) {
	cell, ok := s.world.CursorCell(cursor)
	if !ok {
		return
	}
	var header core.Entity
	s.covered = s.covered[:0]
	for _, m := range s.members {
		g, _ := s.world.Components.Gold.GetComponent(m)
		member, _ := s.world.Components.Member.GetComponent(m)
		pos, ok := s.world.Positions.GetPosition(m)
		if !ok || header != 0 && member.HeaderEntity != header || g.Left <= s.owedOf(m) ||
			!cursorCollects(s.world, cursor, cell.X, cell.Y, pos.X, pos.Y) {
			continue
		}
		header = member.HeaderEntity
		s.covered = append(s.covered, m)
	}
	if len(s.covered) == 0 {
		return
	}
	work := dt / time.Duration(len(s.covered))
	for _, m := range s.covered {
		i := s.owedAt(m)
		if i < 0 {
			i, s.owed = len(s.owed), append(s.owed, owedWork{Member: m})
		}
		s.owed[i].Work, s.owed[i].At = s.owed[i].Work+work, now
	}
	s.world.PushCrossing(event.EventGoldPickup, &event.GoldPickupPayload{
		HeaderEntity: header, Entity: cursor, Members: slices.Clone(s.covered), Work: work,
	})
}

func (s *PickupSystem) owedAt(member core.Entity) int {
	return slices.IndexFunc(s.owed, func(o owedWork) bool { return o.Member == member })
}

func (s *PickupSystem) owedOf(member core.Entity) time.Duration {
	if i := s.owedAt(member); i >= 0 {
		return s.owed[i].Work
	}
	return 0
}

// cue is what a player hears and sees of its own pickup. While the cursor this instance
// looks from covers a member it asks each tick for the hum and its twins, at one level
// and from the nearest member, rising as the least time left under it runs out, and for
// the countdown's flash, faster the less time the whole sequence has left. As that
// cursor leaves it lets both drones go at once.
func (s *PickupSystem) cue() {
	viewed := s.world.Resources.Player.Viewed()
	cell, ok := s.world.CursorCell(viewed)
	config := s.world.Resources.Config
	var header core.Entity
	var left time.Duration
	nearest, least, at := math.MaxFloat64, parameter.GoldPickupTime, 0
	for _, m := range s.members {
		g, _ := s.world.Components.Gold.GetComponent(m)
		if g.Left <= 0 {
			continue
		}
		left += g.Left
		pos, placed := s.world.Positions.GetPosition(m)
		if !ok || !placed || !cursorCollects(s.world, viewed, cell.X, cell.Y, pos.X, pos.Y) {
			continue
		}
		member, _ := s.world.Components.Member.GetComponent(m)
		header, least = member.HeaderEntity, min(least, g.Left)
		if d := math.Hypot(float64(pos.X-cell.X), config.CellAspect.Circular(float64(pos.Y-cell.Y))); d < nearest {
			nearest, at = d, pos.X
		}
	}
	if header == 0 {
		if s.sounds {
			s.drone(parameter.DroneGoldHum, parameter.SoundHum, 0, 0, 0)
			s.drone(parameter.DroneGoldResonance, parameter.SoundResonance, 0, 0, 0)
		}
		s.sounds = false
		return
	}
	s.sounds = true
	pan := parameter.GoldResonancePan * max(-1, min(float64(at-cell.X)/float64(max(config.ViewportWidth/2, 1)), 1))
	rise := parameter.GoldResonanceRise * (1 - float64(least)/float64(parameter.GoldPickupTime))
	s.drone(parameter.DroneGoldHum, parameter.SoundHum, parameter.GoldResonanceLevel, pan, rise)
	s.drone(parameter.DroneGoldResonance, parameter.SoundResonance, parameter.GoldResonanceLevel, pan, rise)
	s.world.PushLocal(event.EventSplashTimerFlash, &event.SplashTimerFlashPayload{
		AnchorEntity: header,
		Done:         1 - float64(left)/float64(parameter.GoldPickupTime*parameter.GoldSequenceLength),
	})
}

func (s *PickupSystem) drone(slot uint8, sound string, level, pan, pitch float64) {
	s.world.PushLocal(event.EventDroneRequest, &event.DroneRequestPayload{
		Name: sound, Slot: slot, Level: level, Pan: pan, Pitch: pitch,
	})
}

type pickupLocal struct {
	Owed   []owedWork `json:"owed,omitempty"`
	Sounds bool       `json:"sounds"`
}

func (s *PickupSystem) SaveLocal() ([]byte, error) {
	return json.Marshal(pickupLocal{Owed: s.owed, Sounds: s.sounds})
}

func (s *PickupSystem) LoadLocal(data []byte) error {
	var l pickupLocal
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("pickup: %w", err)
	}
	s.owed, s.sounds = l.Owed, l.Sounds
	return nil
}
