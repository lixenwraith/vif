package system

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vif/pkg/navigation"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// DropResult holds a single drop outcome
type DropResult struct {
	Loot  component.LootType
	Count int
}

// spawnOffsets defines deterministic scatter patterns by count
var spawnOffsets = [][]struct{ dx, dy int }{
	{},                                 // 0: unused
	{{0, 0}},                           // 1: center
	{{-1, 0}, {1, 0}},                  // 2: horizontal
	{{-1, 0}, {1, 0}, {0, -1}},         // 3: T-shape
	{{-1, 0}, {1, 0}, {0, -1}, {0, 1}}, // 4: cross
	{{-1, 0}, {1, 0}, {0, -1}, {0, 1}, {0, 0}}, // 5: cross + center
}

// pityState tracks consecutive misses per loot type for a drop table
type pityState struct {
	misses [component.LootMax]int
}

// pityKey scopes a pity streak to one table and cursor slot: every species naming a
// table rolls on its streaks, and local cursors roll independently
type pityKey struct {
	table string
	slot  uint8
}

// speciesTable is the drop table a species rolls and the name its pity goes by
type speciesTable struct {
	name string
	component.DropTable
}

type LootSystem struct {
	world *engine.World

	// Loot is player-domain, so it never advances the shared stream
	rng *vmath.FastRand

	// costs weight every owner route at the cell aspect
	costs navigation.Costs

	// The session's kinds, the code's then the scenario's, each one's homing, and
	// each species' table, a scenario's where it declares one (Resources.Loot)
	kinds  []component.LootKind
	homing []physics.HomingProfile
	tables [component.SpeciesMax]speciesTable

	// Pity tracking per drop table and roster slot, kept until the game starts over
	pity map[pityKey]*pityState

	loots []core.Entity // the tick's loot, detached: collectLoot destroys mid-iteration

	// Telemetry
	statDrops       *atomic.Int64
	statActive      *atomic.Int64
	statCollects    *atomic.Int64
	statUnreachable *atomic.Int64
	buffers         bufferTelemetry
	motion          bounceTelemetry

	toggle
}

func NewLootSystem(world *engine.World) engine.System {
	s := &LootSystem{
		world: world,
	}

	s.statDrops = world.Resources.Status.Ints.Get("loot.drops")
	s.statActive = world.Resources.Status.Ints.Get("loot.active")
	s.statCollects = world.Resources.Status.Ints.Get("loot.collects")
	// Owner routes: how many are live, how often they are rebuilt, and how many
	// drops are walled off from the cursor that owns them
	s.statUnreachable = world.Resources.Status.Ints.Get("loot.unreachable")
	s.buffers = newBufferTelemetry(world.Resources.Status, "loot", "pity")
	s.motion = newBounceTelemetry(world.Resources.Status, "loot")

	return s
}

func (s *LootSystem) Init() {
	s.costs = navigation.CostsFor(s.world.Resources.Config.CellAspect)
	s.rng = s.world.Rand(core.DomainPlayer, s.Name())
	s.resolve()
	s.pity = make(map[pityKey]*pityState)
	s.statDrops.Store(0)
	s.statActive.Store(0)
	s.statCollects.Store(0)
	s.statUnreachable.Store(0)
	s.buffers.Reset()
	s.motion.Reset()

	s.enabled = true
}

// resolve reads the session's loot from what the scenario declares: every kind,
// and each species' table, a code species' by its name and a data species' by the
// name its program's drops gives
func (s *LootSystem) resolve() {
	declared := &s.world.Resources.Loot
	s.kinds = s.kinds[:0]
	for t := range component.LootCount {
		s.kinds = append(s.kinds, component.LootKind{LootSpec: component.LootSpecs[t], Look: visual.LootVisuals[t]})
	}
	s.kinds = append(s.kinds, declared.Kinds...)
	// A kind's Speed is how many times as fast its drops fly a route of turns, where
	// the acceleration a turn takes sets the pace and grows with the speed squared
	s.homing = s.homing[:0]
	for i := range s.kinds {
		homing := profile.LootHoming
		if speed := s.kinds[i].Speed; speed > 0 {
			homing.BaseSpeed, homing.HomingAccel = homing.BaseSpeed*speed, homing.HomingAccel*speed*speed
		}
		s.homing = append(s.homing, homing)
	}
	s.tables = [component.SpeciesMax]speciesTable{}
	for sp := component.SpeciesNone + 1; sp < component.SpeciesCount; sp++ {
		table, _ := profile.DropTableNamed(declared, component.SpeciesNames[sp])
		s.tables[sp] = speciesTable{name: component.SpeciesNames[sp], DropTable: table}
	}
	for i, p := range s.world.Resources.Behaviors {
		if p.Drops != "" && int(component.SpeciesDataFirst)+i < len(s.tables) {
			table, _ := profile.DropTableNamed(declared, p.Drops)
			s.tables[int(component.SpeciesDataFirst)+i] = speciesTable{name: p.Drops, DropTable: table}
		}
	}
}

func (s *LootSystem) Name() string {
	return "loot"
}

func (s *LootSystem) Priority() int {
	return parameter.PriorityLoot
}

func (s *LootSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventSpeciesKilled,
		event.EventSpeciesKillConfirmed,
		event.EventLootSpawnRequest,
		event.EventMetaSystemCommandRequest,
	}
}

func (s *LootSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
		return
	}

	if !s.enabled {
		return
	}

	switch ev.Type {
	case event.EventSpeciesKilled, event.EventSpeciesKillConfirmed:
		// A drop is player-domain and no correction can take it back, so a death
		// this instance is only predicting waits: the ledger raises the confirmed
		// form once an authoritative world proves the species gone.
		if ev.Phase == event.PhasePredicted {
			return
		}
		if payload, ok := ev.Payload.(*event.SpeciesKilledPayload); ok {
			s.onSpeciesKilled(payload)
		}

	case event.EventLootSpawnRequest:
		if payload, ok := ev.Payload.(*event.LootSpawnRequestPayload); ok {
			s.onEventDrop(payload)
		}
	}
}

func (s *LootSystem) Update() {
	if !s.enabled {
		return
	}

	s.loots = append(s.loots[:0], s.world.Components.Loot.Entities()...)
	if len(s.loots) == 0 {
		s.statActive.Store(0)
		s.statUnreachable.Store(0)
		return
	}

	config := s.world.Resources.Config
	dtSec := min(s.world.Resources.Time.DeltaTime.Seconds(), parameter.MaxSimulationDeltaSeconds)

	var activeCount int64
	var unreachable int64
	for _, lootEntity := range s.loots {
		lootComp, ok := s.world.Components.Loot.GetPtr(lootEntity)
		if !ok {
			continue
		}

		kineticComp, ok := s.world.Components.Kinetic.GetPtr(lootEntity)
		if !ok {
			continue
		}

		curX, curY := physics.GridPos(&kineticComp.Kinetic)
		if lootComp.Away > 0 {
			// A returning drop is collectible again from the tick after it is back
			if lootComp.Away -= s.world.Resources.Time.DeltaTime; lootComp.Away <= 0 {
				lootComp.Away = 0
				s.world.Positions.SetPosition(lootEntity, component.PositionComponent{X: curX, Y: curY})
			}
			continue
		}
		// A transition or correction can shrink the shared map under private loot.
		if !s.world.Positions.InBounds(vmath.Point{X: curX, Y: curY}) {
			curX, curY = min(max(curX, 0), config.MapWidth-1), min(max(curY, 0), config.MapHeight-1)
			kineticComp.PreciseX, kineticComp.PreciseY = (vmath.Point{X: curX, Y: curY}).Center()
			kineticComp.VelX, kineticComp.VelY = 0, 0
			s.world.Positions.SetPosition(lootEntity, component.PositionComponent{X: curX, Y: curY})
		}
		// A wall that arrived without displacing the drop — a correction installs
		// shared walls under player-domain loot — claims the cell as a spawn would;
		// a drop with no free cell to go to is lost rather than left in the wall
		if s.world.Positions.IsBlocked(vmath.Point{X: curX, Y: curY}, component.WallBlockKinetic) {
			x, y, moved := s.world.PushEntityFromBlocked(lootEntity, component.WallBlockKinetic)
			if !moved {
				s.world.DestroyEntity(lootEntity)
				continue
			}
			curX, curY = x, y
		}
		owner := lootComp.Owner
		ownerPos, hasOwner := s.world.Positions.GetPosition(owner)

		if hasOwner && vmath.IntAbs(curX-ownerPos.X) <= parameter.LootCollectRadius &&
			vmath.IntAbs(curY-ownerPos.Y) <= parameter.LootCollectRadius {
			s.collectLoot(owner, lootEntity, lootComp)
			continue
		}
		// After the collection, so a drop still grants on its life's last tick
		if timer, ok := s.world.Components.Timer.GetPtr(lootEntity); ok && timer.Expired(component.TimerDeadline) {
			blastLoot(s.world, lootEntity)
			continue
		}
		if lootComp.Still {
			activeCount++
			continue
		}

		targetX, targetY, routed := s.homingTarget(lootComp, kineticComp, curX, curY, ownerPos, hasOwner)
		if routed {
			// Cornering brake, as drains, swarms, quasars and eyes apply it:
			// acceleration alone conserves the sideways component of an approach,
			// which leaves a drop circling its own cursor until something else moves it.
			turnSeverity := physics.TurnSeverity(&kineticComp.Kinetic, targetX, targetY,
				parameter.NavCorneringBase, 1.0)
			homing := &profile.LootHoming
			if int(lootComp.Type) < len(s.homing) {
				homing = &s.homing[lootComp.Type]
			}
			physics.ApplyHoming(&kineticComp.Kinetic, targetX, targetY, homing, dtSec)
			if turnSeverity > 0 {
				physics.ApplyLinearDrag(&kineticComp.Kinetic,
					turnSeverity*parameter.NavCorneringBrake, dtSec)
			}
		} else {
			// Owner gone, or walled off from every route: bleed to rest rather than
			// press against whatever is in the way.
			unreachable++
			physics.ApplyLinearDrag(&kineticComp.Kinetic, parameter.LootVelocityBleed, dtSec)
			if math.Abs(kineticComp.VelX) < parameter.LootStopSpeed &&
				math.Abs(kineticComp.VelY) < parameter.LootStopSpeed {
				kineticComp.VelX, kineticComp.VelY = 0, 0
			}
		}

		newGridX, newGridY, motion := physics.IntegrateWithBounce(
			&kineticComp.Kinetic,
			dtSec,
			0, 0,
			0, config.MapWidth-1,
			0, config.MapHeight-1,
			parameter.LootRestitution,
			func(tx, ty int) bool {
				return s.world.Positions.IsBlocked(vmath.Point{X: tx, Y: ty}, component.WallBlockKinetic)
			},
		)
		s.motion.Record(motion)

		if newGridX != curX || newGridY != curY {
			s.world.Positions.SetPosition(lootEntity, component.PositionComponent{X: newGridX, Y: newGridY})
			if int(lootComp.Type) < len(s.kinds) && s.kinds[lootComp.Type].Twinkle {
				s.twinkle(lootComp, curX, curY, newGridX, newGridY)
			}
		}
		if int(lootComp.Type) < len(s.kinds) && s.kinds[lootComp.Type].Sound != "" {
			s.sound(lootComp, s.kinds[lootComp.Type].Sound, newGridX, newGridY)
		}

		activeCount++
	}
	s.statActive.Store(activeCount)
	s.statUnreachable.Store(unreachable)
}

// A drop follows its owner directly when visible, otherwise its private field, read
// as often as navigation lets a reader out of sight and held between: a drop that
// went out of sight since the last read homes on its owner meanwhile.
func (s *LootSystem) homingTarget(
	lootComp *component.LootComponent,
	kineticComp *component.KineticComponent,
	curX, curY int,
	ownerPos component.PositionComponent,
	hasOwner bool,
) (float64, float64, bool) {
	if !hasOwner {
		return 0, 0, false
	}

	ownerCenterX, ownerCenterY := vmath.Point{X: ownerPos.X, Y: ownerPos.Y}.Center()
	if s.world.Positions.HasLineOfSight(vmath.Point{X: curX, Y: curY}, ownerPos, component.WallBlockKinetic) {
		lootComp.FlowX, lootComp.FlowY = 0, 0
		return ownerCenterX, ownerCenterY, true
	}

	slot, ok := s.world.CursorSlot(lootComp.Owner)
	if !ok {
		return 0, 0, false
	}
	if pursuit := s.world.Resources.Pursuit; pursuit.Fresh() {
		lootComp.FlowX, lootComp.FlowY = 0, 0
		field := pursuit.Field(slot)
		if field == nil {
			return 0, 0, false
		}
		lootComp.FlowX, lootComp.FlowY = s.costs.InterpolatedDirection(field, kineticComp.PreciseX, kineticComp.PreciseY)
		if lootComp.FlowX == 0 && lootComp.FlowY == 0 {
			return 0, 0, false
		}
	}
	flowX, flowY := lootComp.FlowX, lootComp.FlowY
	if flowX == 0 && flowY == 0 {
		return ownerCenterX, ownerCenterY, true
	}

	lookahead := vmath.Clamp(
		vmath.Magnitude(ownerCenterX-kineticComp.PreciseX, ownerCenterY-kineticComp.PreciseY),
		1.0, parameter.LootFlowLookahead)
	return kineticComp.PreciseX + flowX*lookahead, kineticComp.PreciseY + flowY*lookahead, true
}

// twinkle shows a tick of a drop's flight in flashes: a spark where it has come,
// and its rune where it was when its way turned. A way is the side the screen
// shows it fly to, and holds through a tick that flies to no side clearly.
func (s *LootSystem) twinkle(drop *component.LootComponent, fromX, fromY, x, y int) {
	across := float64(vmath.IntAbs(x-fromX)) * float64(s.world.Resources.Config.CellAspect)
	down := float64(vmath.IntAbs(y - fromY))
	wayX, wayY := drop.WayX, drop.WayY
	switch {
	case across >= parameter.LootWayClear*down:
		wayX, wayY = cmp.Compare(x, fromX), 0
	case down >= parameter.LootWayClear*across:
		wayX, wayY = 0, cmp.Compare(y, fromY)
	}
	if (drop.WayX != 0 || drop.WayY != 0) && (drop.WayX != wayX || drop.WayY != wayY) {
		s.world.PushLocal(event.EventFlashSpawnOneRequest, &event.FlashRequestPayload{X: fromX, Y: fromY, Char: drop.Look.Rune})
	}
	drop.WayX, drop.WayY = wayX, wayY
	s.world.PushLocal(event.EventFlashSpawnOneRequest, &event.FlashRequestPayload{X: x, Y: y, Char: parameter.LootTwinkleRune})
}

// sound sounds a drop once a LootSoundPeriod of its flight, the first as it sets
// out, from the way to where it set out and pitched up by the share of its owner's
// route it has covered: where it came from is heard, and how far it has come
func (s *LootSystem) sound(drop *component.LootComponent, name string, x, y int) {
	if drop.Route > 0 {
		if drop.Sounded += s.world.Resources.Time.DeltaTime; drop.Sounded < parameter.LootSoundPeriod {
			return
		}
	}
	drop.Sounded = 0
	if slot, ok := s.world.CursorSlot(drop.Owner); ok {
		if field := s.world.Resources.Pursuit.Field(slot); field != nil {
			if left := field.GetDistance(x, y); left >= 0 {
				drop.Left, drop.Route = left, max(drop.Route, left, 1)
			}
		}
	}
	s.world.PushLocal(event.EventSoundRequest, &event.SoundRequestPayload{
		Name: name, X: drop.FromX, Y: drop.FromY, Placed: true, Bearing: true, Pitch: drop.Rise(),
	})
}

// --- Drop Resolution ---

// onEventDrop is a scenario's reward rather than a roll: one drop of the named kind
// for every cursor this instance simulates, as each instance rolls a kill for its own
func (s *LootSystem) onEventDrop(payload *event.LootSpawnRequestPayload) {
	drop := component.LootComponent{Still: payload.Still, Return: time.Duration(max(payload.ReturnMs, 0)) * time.Millisecond}
	for i := range parameter.MaxPlayers {
		cursor := s.world.Resources.Player.Slot(uint8(i))
		if cursor != 0 && s.world.SimulatesLocally(cursor) {
			s.spawnLootMulti([]component.LootType{payload.Type}, payload.X, payload.Y, cursor, drop)
		}
	}
}

// onSpeciesKilled rolls the drop table once per locally simulated cursor; a kill
// produces this instance's drops only, so ownership is never read across instances.
// A table only a player's kill rolls drops nothing for a kill no cursor dealt.
func (s *LootSystem) onSpeciesKilled(payload *event.SpeciesKilledPayload) {
	// A negative coordinate marks a death with no position; nothing to drop onto
	if payload.X < 0 || payload.Y < 0 || payload.Species >= component.SpeciesMax {
		return
	}
	if s.tables[payload.Species].Killer == component.DropKillerPlayer && payload.KillerEntity == 0 {
		return
	}

	for i := range parameter.MaxPlayers {
		cursor := s.world.Resources.Player.Slot(uint8(i))
		if cursor == 0 || !s.world.SimulatesLocally(cursor) {
			continue
		}

		results := s.rollDropTable(payload.Species, cursor, uint8(i))
		if len(results) == 0 {
			continue
		}

		var spawns []component.LootType
		for _, r := range results {
			for range r.Count {
				spawns = append(spawns, r.Loot)
			}
		}
		if len(spawns) == 0 {
			continue
		}

		s.spawnLootMulti(spawns, payload.X, payload.Y, cursor, component.LootComponent{Still: s.tables[payload.Species].Still})
	}
}

// --- Spawn ---

// spawnLootMulti scatters drops in a fixed pattern, each bursting away from the
// center and staying or returning as drop says
func (s *LootSystem) spawnLootMulti(loots []component.LootType, cx, cy int, owner core.Entity, drop component.LootComponent) {
	count := len(loots)
	if count == 0 {
		return
	}

	patternIdx := count
	if patternIdx >= len(spawnOffsets) {
		patternIdx = len(spawnOffsets) - 1
	}
	pattern := spawnOffsets[patternIdx]
	// A still drop lands off a body that would take it, which one flying home passes over
	lands := func(x, y int) bool {
		return s.isValidSpawnPos(x, y) && !(drop.Still && s.world.Positions.Devoured(vmath.CellFootprint.At(x, y)))
	}

	for i, lootType := range loots {
		offset := pattern[i%len(pattern)]
		spawnX, spawnY := cx+offset.dx, cy+offset.dy

		// The burst follows the pattern offset, before validation can move the drop
		burstDirX, burstDirY := offset.dx, offset.dy

		if !lands(spawnX, spawnY) {
			spawnX, spawnY = cx, cy
			if !lands(spawnX, spawnY) {
				if free, found := s.world.Positions.FindFreeFromPattern(
					vmath.Point{X: cx, Y: cy}, 1, 1,
					position.PatternCardinalFirst,
					1, s.world.Positions.MapSearchRadius(), true,
					component.WallBlockKinetic, func(at vmath.Point, _, _ int) bool { return lands(at.X, at.Y) },
				); found {
					spawnX, spawnY = free.X, free.Y
					burstDirX, burstDirY = free.X-cx, free.Y-cy
				} else {
					continue
				}
			}
		}

		s.spawnLootWithBurst(lootType, spawnX, spawnY, burstDirX, burstDirY, owner, drop)
		s.statDrops.Add(1)
	}
}

// spawnLootWithBurst creates one owned drop moving in its burst direction
func (s *LootSystem) spawnLootWithBurst(lootType component.LootType, x, y, burstDirX, burstDirY int, owner core.Entity, drop component.LootComponent) {
	if int(lootType) >= len(s.kinds) {
		return
	}

	entity := s.world.CreateEntity(core.DomainPlayer)
	preciseX, preciseY := vmath.Point{X: x, Y: y}.Center()

	var velX, velY float64
	if (burstDirX != 0 || burstDirY != 0) && !drop.Still {
		dirX, dirY := vmath.Normalize2D(float64(burstDirX), float64(burstDirY))
		velX = dirX * parameter.LootBurstSpeed
		velY = dirY * parameter.LootBurstSpeed
	}

	drop.Type, drop.Look, drop.Owner, drop.FromX, drop.FromY = lootType, s.kinds[lootType].Look, owner, x, y
	s.world.Components.Loot.SetComponent(entity, drop)

	s.world.Components.Kinetic.SetComponent(entity, component.KineticComponent{
		Kinetic: physics.Kinetic{
			PreciseX: preciseX,
			PreciseY: preciseY,
			VelX:     velX,
			VelY:     velY,
		},
	})

	// A hidden kind's drop wears no shield, which is what draws a drop
	if !s.kinds[lootType].Hidden {
		s.world.Components.Shield.SetComponent(entity, component.ShieldComponent{
			Active: true,
			Type:   component.ShieldTypeLoot,
			Radius: parameter.LootShieldRadius,
		})
	}

	s.world.Positions.SetPosition(entity, component.PositionComponent{X: x, Y: y})

	s.world.Components.Protection.SetComponent(entity, component.ProtectionComponent{
		Mask: component.ProtectFromSpecies | component.ProtectFromParticle,
	})

	// One flying home is no drop left lying, and one that comes back is there for good
	if life := s.kinds[lootType].Life; life > 0 && drop.Still && drop.Return == 0 {
		armTimer(s.world, entity, component.TimerDeadline, life)
	}
}

func (s *LootSystem) isValidSpawnPos(x, y int) bool {
	config := s.world.Resources.Config
	if x < 0 || x >= config.MapWidth || y < 0 || y >= config.MapHeight {
		return false
	}
	return !s.world.Positions.IsBlocked(vmath.Point{X: x, Y: y}, component.WallBlockKinetic)
}

// rollDropTable rolls a species' tiers for one cursor with pity and fallback
// accumulation; a data species rolls the table its program names, on the pity of
// every species naming it
func (s *LootSystem) rollDropTable(speciesType component.SpeciesType, cursor core.Entity, slot uint8) []DropResult {
	if speciesType >= component.SpeciesMax {
		return nil
	}
	tiers := s.tables[speciesType].Tiers
	if len(tiers) == 0 {
		return nil
	}

	key := pityKey{table: s.tables[speciesType].name, slot: slot}
	state := s.pity[key]
	if state == nil {
		state = &pityState{}
		s.pity[key] = state
		s.buffers.Observe(0, len(s.pity))
	}

	activeLoot := s.activeLootTypes(cursor)

	isOwned := func(lt component.LootType) bool {
		if activeLoot[lt] {
			return true
		}
		spec := &s.kinds[lt].LootSpec
		if spec.Reward != component.RewardWeapon {
			return false
		}

		// Max-charge check, repeats drops until this cursor is capped; the weapon
		// system holds a gun on a scenario's path to a charge per level
		weapons, ok := s.world.Components.Weapon.GetPtr(cursor)
		if !ok {
			return false
		}
		return weapons.Charges[spec.Weapon] >= weapons.ChargeCap(spec.Weapon)
	}

	var results []DropResult
	fallbackBonus := 0

	for _, tier := range tiers {
		if tier.Unique {
			allOwned := true
			for _, entry := range tier.Entries {
				if !isOwned(entry.Loot) {
					allOwned = false
					break
				}
			}
			if allOwned {
				for _, entry := range tier.Entries {
					fallbackBonus += entry.FallbackCount
				}
				continue
			}
		}

		var buf [component.LootMax]candidate
		candidates := buf[:0]
		var totalRate float64

		for i := range tier.Entries {
			entry := &tier.Entries[i]
			if tier.Unique && isOwned(entry.Loot) {
				continue
			}
			rate := entry.BaseRate * float64(1+state.misses[entry.Loot])
			candidates = append(candidates, candidate{entry, rate})
			totalRate += rate
		}

		if len(candidates) == 0 {
			continue
		}

		if totalRate >= 1.0 {
			for i := range candidates {
				candidates[i].rate /= totalRate
			}
		}

		roll := s.rng.Float64()
		var cumulative float64
		var dropped *component.DropEntry

		for _, c := range candidates {
			cumulative += c.rate
			if roll < cumulative {
				dropped = c.entry
				break
			}
		}

		for _, c := range candidates {
			if dropped != nil && c.entry.Loot == dropped.Loot {
				state.misses[c.entry.Loot] = 0
			} else {
				state.misses[c.entry.Loot]++
			}
		}

		// A miss adds no fallback: that stands in only for loot the tier skipped
		if dropped != nil {
			count := max(dropped.Count, 1)
			// Every non-unique tier after a skipped weapon carries its fallback
			if !tier.Unique {
				count += fallbackBonus
			}
			results = append(results, DropResult{Loot: dropped.Loot, Count: count})
		}
	}

	return results
}

// candidate holds entry with pity-adjusted rate
type candidate struct {
	entry *component.DropEntry
	rate  float64
}

// activeLootTypes reports the loot types this cursor already has on the map
func (s *LootSystem) activeLootTypes(cursor core.Entity) (active [component.LootMax]bool) {
	for _, entity := range s.world.Components.Loot.Entities() {
		lootComp, ok := s.world.Components.Loot.GetPtr(entity)
		if ok && lootComp.Owner == cursor && lootComp.Type < component.LootMax && lootComp.Away == 0 {
			active[lootComp.Type] = true
		}
	}
	return active
}

// --- Collection ---

// collectLoot grants a drop's reward to its owner, then destroys the drop, or takes
// it off the map until it returns
func (s *LootSystem) collectLoot(cursor, entity core.Entity, lootComp *component.LootComponent) {
	lootType := lootComp.Type
	if int(lootType) >= len(s.kinds) {
		s.world.DestroyEntity(entity)
		return
	}

	switch spec := &s.kinds[lootType].LootSpec; spec.Reward {
	case component.RewardWeapon:
		s.world.PushLocal(event.EventWeaponAddRequest, &event.WeaponAddRequestPayload{
			Entity: cursor,
			Weapon: spec.Weapon,
		})

	case component.RewardEnergy:
		s.world.PushLocal(event.EventEnergyAddRequest, &event.EnergyAddPayload{
			Entity: cursor,
			Delta:  spec.Delta,
			Type:   component.EnergyDeltaReward,
		})

	case component.RewardHeat:
		s.world.PushLocal(event.EventHeatAddRequest, &event.HeatAddRequestPayload{
			Entity: cursor,
			Delta:  spec.Delta,
		})

	case component.RewardBoost:
		s.world.PushLocal(event.EventBoostActivate, &event.BoostActivatePayload{
			Entity: cursor,
			Kind:   spec.Boost,
		})
	}

	pos, placed := s.world.Positions.GetPosition(entity)
	if placed {
		// A twinkling drop's last flash stands on its cursor's row or column, the one
		// it came in by, and beside the cursor, which would hide it
		flash := pos
		if at, ok := s.world.Positions.GetPosition(cursor); ok && s.kinds[lootType].Twinkle {
			if vmath.IntAbs(pos.X-at.X) >= vmath.IntAbs(pos.Y-at.Y) {
				flash.Y = at.Y
			} else {
				flash.X = at.X
			}
			if flash.X == at.X && flash.Y == at.Y {
				flash.X, flash.Y = at.X-lootComp.WayX, at.Y-lootComp.WayY
			}
		}
		s.world.PushLocal(event.EventFlashSpawnOneRequest, &event.FlashRequestPayload{
			X: flash.X, Y: flash.Y, Char: s.kinds[lootType].Look.Rune,
		})
		if sound := s.kinds[lootType].Sound; sound != "" {
			s.world.PushLocal(event.EventSoundRequest, &event.SoundRequestPayload{
				Name: sound, X: lootComp.FromX, Y: lootComp.FromY, Placed: true, Bearing: true, Pitch: parameter.LootSoundRise,
			})
		}
	}

	s.statCollects.Add(1)
	if lootComp.Return > 0 {
		lootComp.Away = lootComp.Return
		s.world.Positions.RemoveEntity(entity)
		// A countdown in the drop's color stands by its cell until it is back, small
		// so that drops laid in rows keep theirs clear of each other
		if placed {
			s.world.PushLocal(event.EventSplashTimerRequest, &event.SplashTimerRequestPayload{
				Color: lootComp.Look.Color, Font: component.SplashSmall,
				OriginX: pos.X, OriginY: pos.Y, Duration: lootComp.Return,
			})
		}
		return
	}
	s.world.DestroyEntity(entity)
}

// blastLoot ends a drop in a fireball of its own colors where it lies, landing its
// owner's special-fire hit LootBlastScale times over on what it covers, a quad's scale
// on top; it costs no heat and hurts no cursor. One whose owner is gone hits nothing.
// Its geometry crosses (D-3), so only a player-profile system may call it.
func blastLoot(w *engine.World, e core.Entity) {
	drop, ok := w.Components.Loot.GetPtr(e)
	pos, placed := w.Positions.GetPosition(e)
	if ok && placed {
		w.PushLocal(event.EventExplosionVisualRequest, &event.ExplosionVisualRequestPayload{
			X: pos.X, Y: pos.Y, Radius: parameter.LootBlastRadius,
			Type: event.ExplosionTypeFireball, Color: drop.Look.Color, Glow: drop.Look.Glow,
		})
		w.PushLocal(event.EventSoundRequest, &event.SoundRequestPayload{
			Name: parameter.SoundExplosion, X: pos.X, Y: pos.Y, Placed: true,
		})
		if owner := w.ResolveOwnedCursor(drop.Owner); owner != 0 {
			const attack = component.CombatAttackExplosion
			scale := uint8(min(parameter.LootBlastScale*int(damageScale(w, owner, attack)), math.MaxUint8))
			var area blastArea
			area.resetOne(pos.X, pos.Y, parameter.LootBlastRadius, w.Resources.Config.CellAspect)
			strikePlayerTargets(w, owner, &area, attack, false, scale)
			w.PushCrossing(event.EventExplosionRequest, &event.ExplosionRequestPayload{
				Entity: owner, X: pos.X, Y: pos.Y, Radius: parameter.LootBlastRadius, Attack: attack, Scale: scale,
			})
		}
	}
	w.DestroyEntity(e)
}

type lootPityLocal struct {
	Table  string                 `json:"table"`
	Slot   uint8                  `json:"slot"`
	Misses [component.LootMax]int `json:"misses"`
}

func (s *LootSystem) SaveLocal() ([]byte, error) {
	rows := make([]lootPityLocal, 0, len(s.pity))
	for k, p := range s.pity {
		rows = append(rows, lootPityLocal{Table: k.table, Slot: k.slot, Misses: p.misses})
	}
	slices.SortFunc(rows, func(a, b lootPityLocal) int {
		return cmp.Or(cmp.Compare(a.Table, b.Table), cmp.Compare(a.Slot, b.Slot))
	})
	return json.Marshal(rows)
}

func (s *LootSystem) LoadLocal(data []byte) error {
	var rows []lootPityLocal
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("loot: %w", err)
	}
	clear(s.pity)
	for _, p := range rows {
		s.pity[pityKey{table: p.Table, slot: p.Slot}] = &pityState{misses: p.Misses}
	}
	return nil
}
