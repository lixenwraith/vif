package system

import (
	"cmp"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// CombatSystem manages interaction logic with combat entities
type CombatSystem struct {
	world *engine.World

	// Knockback impulse streams, selected by the impulse recipient's domain
	rngShared *vmath.FastRand
	rngPlayer *vmath.FastRand

	// rngArtifact is reseeded per crossing rather than carried, so a knockback the
	// artifact determines costs no allocation and no stream position
	rngArtifact vmath.FastRand

	// dataRows are each data species' own profiles, by program index
	dataRows [][component.CombatAttackTypeCount][component.CombatEntityCount]*profile.AttackProfile

	// Telemetry
	statActive        *atomic.Bool
	statCount         *atomic.Int64
	statDirect        *atomic.Int64
	statArea          *atomic.Int64
	statKnock         *atomic.Int64
	statDamage        *atomic.Int64
	statImmune        *atomic.Int64
	statUnprofiled    *atomic.Int64
	statDisabled      *atomic.Int64
	statAttacker      *atomic.Int64
	statTarget        *atomic.Int64
	statContainer     *atomic.Int64
	statRelation      *atomic.Int64
	statCursor        *atomic.Int64
	statKineticImmune *atomic.Int64

	statLive              [component.CombatEntityCount]*atomic.Int64
	statDamageFamily      [component.CombatAttackTypeCount]*atomic.Int64
	statDamageAttacker    [component.CombatEntityCount]*atomic.Int64
	statDamageDefender    [component.CombatEntityCount]*atomic.Int64
	statAbsorbAttacker    [component.CombatEntityCount]*atomic.Int64
	statAbsorbDefender    [component.CombatEntityCount]*atomic.Int64
	statEffectEnergyDrain *atomic.Int64
	statEffectKinetic     *atomic.Int64
	statChainFollowups    *atomic.Int64
	statChainDepthTotal   *atomic.Int64
	statChainDepthMax     *atomic.Int64

	// Each status's landings, refusals and ticks
	statStatus, statRefused, statTicks [component.StatusCount]*atomic.Int64

	toggle
}

func NewCombatSystem(world *engine.World) engine.System {
	s := &CombatSystem{
		world: world,
	}

	reg := world.Resources.Status
	s.statActive = reg.Bools.Get("combat.active")
	s.statCount = reg.Ints.Get("combat.count")
	s.statDirect = reg.Ints.Get("combat.hits_direct")
	s.statArea = reg.Ints.Get("combat.hits_area")
	s.statKnock = reg.Ints.Get("combat.knockbacks")
	s.statDamage = reg.Ints.Get("combat.damage_dealt")
	s.statImmune = reg.Ints.Get("combat.immune_rejects")
	s.statUnprofiled = reg.Ints.Get("combat.unprofiled")
	s.statDisabled = reg.Ints.Get("combat.disabled_rejects")
	s.statAttacker = reg.Ints.Get("combat.attacker_rejects")
	s.statTarget = reg.Ints.Get("combat.target_rejects")
	s.statContainer = reg.Ints.Get("combat.container_rejects")
	s.statRelation = reg.Ints.Get("combat.relation_rejects")
	s.statCursor = reg.Ints.Get("combat.cursor_rejects")
	s.statKineticImmune = reg.Ints.Get("combat.kinetic_immune_rejects")
	s.statEffectEnergyDrain = reg.Ints.Get("combat.effect_energy_drain")
	s.statEffectKinetic = reg.Ints.Get("combat.effect_kinetic")
	for kind, spec := range component.StatusSpecs {
		s.statStatus[kind] = reg.Ints.Get("combat.effect_" + spec.Name)
		s.statRefused[kind] = reg.Ints.Get("combat.refused_" + spec.Name)
		s.statTicks[kind] = reg.Ints.Get("combat.ticks_" + spec.Name)
	}
	s.statChainFollowups = reg.Ints.Get("combat.chain_followups")
	s.statChainDepthTotal = reg.Ints.Get("combat.chain_depth_total")
	s.statChainDepthMax = reg.Ints.Get("combat.chain_depth_max")
	// A family no profile deals damage with, a throw or a confuse, has no damage to count
	for i, name := range component.CombatAttackNames {
		if profile.Deals(component.CombatAttackType(i)) {
			s.statDamageFamily[i] = reg.Ints.Get("combat.damage_family_" + name)
		}
	}
	for i, name := range component.CombatEntityNames {
		s.statLive[i] = reg.Ints.Get("combat.live_" + name)
		s.statDamageAttacker[i] = reg.Ints.Get("combat.damage_attacker_" + name)
		s.statDamageDefender[i] = reg.Ints.Get("combat.damage_defender_" + name)
		s.statAbsorbAttacker[i] = reg.Ints.Get("combat.absorbed_attacker_" + name)
		s.statAbsorbDefender[i] = reg.Ints.Get("combat.absorbed_defender_" + name)
	}
	for i := range world.Resources.Behaviors {
		s.dataRows = append(s.dataRows, profile.DataRow(&world.Resources.Behaviors[i]))
	}

	return s
}

func (s *CombatSystem) Init() {
	s.rngShared = s.world.Rand(core.DomainShared, s.Name())
	s.rngPlayer = s.world.Rand(core.DomainPlayer, s.Name())
	s.statActive.Store(false)
	s.statCount.Store(0)
	s.statDirect.Store(0)
	s.statArea.Store(0)
	s.statKnock.Store(0)
	s.statDamage.Store(0)
	s.statImmune.Store(0)
	s.statUnprofiled.Store(0)
	for _, stat := range []*atomic.Int64{
		s.statDisabled,
		s.statAttacker,
		s.statTarget,
		s.statContainer,
		s.statRelation,
		s.statCursor,
		s.statKineticImmune,
		s.statEffectEnergyDrain,
		s.statEffectKinetic,
		s.statChainFollowups,
		s.statChainDepthTotal,
		s.statChainDepthMax,
	} {
		stat.Store(0)
	}
	for _, stat := range s.statDamageFamily {
		if stat != nil {
			stat.Store(0)
		}
	}
	for kind := range component.StatusCount {
		s.statStatus[kind].Store(0)
		s.statRefused[kind].Store(0)
		s.statTicks[kind].Store(0)
	}
	for i := range component.CombatEntityCount {
		s.statLive[i].Store(0)
		s.statDamageAttacker[i].Store(0)
		s.statDamageDefender[i].Store(0)
		s.statAbsorbAttacker[i].Store(0)
		s.statAbsorbDefender[i].Store(0)
	}
	s.enabled = true
}

// Name returns system's name
func (s *CombatSystem) Name() string {
	return "combat"
}

func (s *CombatSystem) Priority() int {
	return parameter.PriorityCombat
}

func (s *CombatSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventCombatAttackDirectRequest,
		event.EventCombatAttackAreaRequest,
		event.EventCombatAttackAreaCrossingRequest,
		event.EventCombatHealRequest,
		event.EventMetaSystemCommandRequest,
	}
}

func (s *CombatSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
	}

	if !s.enabled {
		if ev.Type == event.EventCombatAttackDirectRequest ||
			ev.Type == event.EventCombatAttackAreaRequest ||
			ev.Type == event.EventCombatAttackAreaCrossingRequest ||
			ev.Type == event.EventCombatHealRequest {
			s.statDisabled.Add(1)
		}
		return
	}
	if !holdsYet(s.world, ev) {
		s.statTarget.Add(1)
		return
	}

	switch ev.Type {
	case event.EventCombatAttackDirectRequest:
		if payload, ok := ev.Payload.(*event.CombatAttackDirectRequestPayload); ok {
			s.applyHitDirect(payload)
		}

	case event.EventCombatAttackAreaRequest, event.EventCombatAttackAreaCrossingRequest:
		if payload, ok := ev.Payload.(*event.CombatAttackAreaRequestPayload); ok {
			s.applyHitArea(payload)
		}

	case event.EventCombatHealRequest:
		if payload, ok := ev.Payload.(*event.CombatHealRequestPayload); ok {
			s.applyHeal(payload)
		}
	}
}

// applyHeal adds uncapped HP only while the target is still alive. This keeps
// lifecycle ownership with the species system and prevents a late bus event
// from resurrecting an entity already committed to death.
func (s *CombatSystem) applyHeal(payload *event.CombatHealRequestPayload) {
	if payload.Amount <= 0 {
		return
	}

	combatComp, ok := s.world.Components.Combat.GetPtr(payload.TargetEntity)
	if !ok || combatComp.HitPoints <= 0 {
		return
	}
	combatComp.HitPoints += payload.Amount
}

// feeds reports whether a crossed heal is a drain's, its hit points going to the swarm
// or quasar it met, or to one gone since
func feeds(w *engine.World, _ uint32, p *event.CombatHealRequestPayload) bool {
	return p.Amount > 0 && p.Amount <= parameter.CombatInitialHPDrain &&
		(w.Components.Swarm.HasEntity(p.TargetEntity) || w.Components.Quasar.HasEntity(p.TargetEntity) || gone(w, p.TargetEntity))
}

// strikesBody reports whether a crossed hit is one a weapon or a boost lands: on what
// ofBody admits, scaled no higher than a boost scales.
func strikesBody(w *engine.World, _ uint32, p *event.CombatAttackDirectRequestPayload) bool {
	return p.Scale <= parameter.BoostScaleMax && ofBody(w, p.OwnerEntity, p.TargetEntity, p.HitEntity)
}

// strikesArea is strikesBody for a hit over an area: of a family an owner lands on a
// body itself, scaled no higher than a boost scales a full ray, through members each
// named once and no more of them than the map has cells.
func strikesArea(w *engine.World, _ uint32, p *event.CombatAttackAreaRequestPayload) bool {
	family := component.AttackMaskOf(component.CombatAttackShield, component.CombatAttackRay, component.CombatAttackBlade, component.CombatAttackSweep)
	ray := component.WeaponSpecs[component.WeaponEmitter].MaxCharges
	if !family.Has(p.AttackType) || int(p.Scale) > ray*parameter.BoostScaleMax ||
		len(p.HitEntities) > w.Resources.Config.MapWidth*w.Resources.Config.MapHeight {
		return false
	}
	once := slices.Compact(slices.Sorted(slices.Values(p.HitEntities)))
	return len(once) == len(p.HitEntities) && ofBody(w, p.OwnerEntity, p.TargetEntity, p.HitEntities...)
}

// ofBody reports whether a crossed hit names what its producer's targeting picks: a
// Shared body not on its owner's side, struck through itself or members of it. An
// instance that applied an arrival late may hold a cursor under such a number, or
// another body's member, until a correction.
func ofBody(w *engine.World, owner, target core.Entity, hits ...core.Entity) bool {
	if target.Domain() != core.DomainShared || isPlayerSide(w, target, owner) {
		return false
	}
	for _, hit := range hits {
		if member, ok := w.Components.Member.GetPtr(hit); hit != target && !gone(w, hit) && (!ok || member.HeaderEntity != target) {
			return false
		}
	}
	return true
}

// gone reports a Shared number nothing stands under, as a crossing names what died
// inside its lead, or what an instance behind its producer's has yet to make: it is no
// claim to refuse, and reaches nothing, whatever its tick makes there (holdsYet)
func gone(w *engine.World, e core.Entity) bool {
	return e.Domain() == core.DomainShared && !w.HasEntity(e)
}

func (s *CombatSystem) Update() {
	if !s.enabled {
		return
	}

	dt := s.world.Resources.Time.DeltaTime

	combats := s.world.Components.Combat
	combatCount := int64(combats.CountEntities())
	s.statCount.Store(combatCount)
	s.statActive.Store(combatCount > 0)

	// Population by type, so a count that outlives its species names the leak
	var live [component.CombatEntityCount]int64
	for _, combatEntity := range combats.Entities() {
		combatComp, ok := combats.GetPtr(combatEntity)
		if !ok {
			continue
		}
		if t := combatComp.CombatEntityType; t >= 0 && t < component.CombatEntityCount {
			live[t]++
		}

		for k := range combatComp.Status {
			slot := &combatComp.Status[k]
			if slot.Remaining <= 0 {
				continue
			}
			slot.Remaining -= dt
			if slot.Period >= parameter.GameUpdateInterval { // the shortest a status ticks at
				for slot.Timer -= dt; slot.Timer <= 0; slot.Timer += slot.Period {
					s.tickStatus(combatEntity, combatComp, component.StatusKind(k), slot)
				}
			}
			if slot.Remaining <= 0 {
				*slot = component.Status{}
			}
		}

		// Update kinetic immunity timer; a closed window holds no strength
		if combatComp.RemainingKineticImmunity > 0 {
			combatComp.RemainingKineticImmunity -= dt
			if combatComp.RemainingKineticImmunity <= 0 {
				combatComp.RemainingKineticImmunity = 0
				combatComp.KineticStrength = 0
			}
		}

		// Update damage immunity timer; a closed window owes nobody a budget
		if combatComp.RemainingDamageImmunity > 0 {
			combatComp.RemainingDamageImmunity -= dt
			if combatComp.RemainingDamageImmunity <= 0 {
				combatComp.RemainingDamageImmunity = 0
				clear(combatComp.DamageImmunitySpent[:])
			}
		}

		// Update hit flash timer
		if combatComp.RemainingHitFlash > 0 {
			combatComp.RemainingHitFlash -= dt
			if combatComp.RemainingHitFlash < 0 {
				combatComp.RemainingHitFlash = 0
			}
		}
	}

	for i := range component.CombatEntityCount {
		s.statLive[i].Store(live[i])
	}
}

// unownedAttacker is the immunity bit for an attack no cursor owns
const unownedAttacker = 1 << parameter.MaxPlayers

// attackerBit names the roster slot spending a target's immunity window, so one
// participant's hit does not consume another's budget (D-3, D-16).
func (s *CombatSystem) attackerBit(cursor core.Entity) uint32 {
	if slot, ok := s.world.CursorSlot(cursor); ok && int(slot) < parameter.MaxPlayers {
		return 1 << slot
	}
	return unownedAttacker
}

func damageImmuneTo(c *component.CombatComponent, attacker uint32, weapon component.CombatAttackType) bool {
	if uint(weapon) >= uint(component.CombatAttackTypeCount) || c.Status[component.StatusWard].Remaining > 0 {
		return true
	}
	return c.RemainingDamageImmunity != 0 && c.DamageImmunitySpent[weapon]&attacker != 0
}

// spendDamageImmunity records a landed hit, opening the window when it is closed.
// An attacker joining a window late may land twice inside one duration; the rate
// stays bounded at two hits per window and the alternative is a timer per slot.
func spendDamageImmunity(c *component.CombatComponent, attacker uint32, weapon component.CombatAttackType, d time.Duration) {
	if uint(weapon) >= uint(component.CombatAttackTypeCount) {
		return
	}
	if c.RemainingDamageImmunity == 0 {
		c.RemainingDamageImmunity = d
		clear(c.DamageImmunitySpent[:])
	}
	c.DamageImmunitySpent[weapon] |= attacker
}

// landKnockback opens the target's kinetic window with a knockback's strength,
// or resets it when the knockback is stronger than the one that opened it. The
// window covers every attacker and weapon; one a species or a soft push opened
// holds no strength and refuses every knockback.
func landKnockback(c *component.CombatComponent, impulseX, impulseY float64, d time.Duration) bool {
	strength := math.Hypot(impulseX, impulseY)
	if c.RemainingKineticImmunity > 0 && (c.KineticStrength == 0 || strength <= c.KineticStrength) {
		return false
	}
	c.RemainingKineticImmunity = d
	c.KineticStrength = strength
	return true
}

// knockbackImpulse draws a knockback on target along dir, blended toward the
// struck member's side of its header when the hit names an offset; a data species
// with a mass of its own is weighed by it rather than by its row's, and a wind throws
// at the speed its hit carries
func (s *CombatSystem) knockbackImpulse(target core.Entity, dirX, dirY float64, offsetX, offsetY int, attack *profile.AttackProfile, rng *vmath.FastRand) (float64, float64) {
	if dirX == 0 && dirY == 0 {
		dirX = 1.0
	}
	p, ratio := attack.Collision, attack.Collision.MassRatio
	if b, ok := s.world.Components.Behavior.GetComponent(target); ok && int(b.Program) < len(s.world.Resources.Behaviors) {
		if mass := s.world.Resources.Behaviors[b.Program].Mass; mass > 0 {
			ratio = attack.Reweigh(mass)
		}
	}
	if attack.Wind {
		ratio *= math.Hypot(dirX, dirY)
	}
	x, y := physics.OffsetCollisionImpulse(dirX, dirY, offsetX, offsetY, p.OffsetInfluence,
		ratio, p.AngleSpread, p.ImpulseMin, p.ImpulseMax, rng)
	return vmath.ClampMagnitude(x, y, bodySpeedMax)
}

// bodySpeedMax is the most a body is left flying at, whatever a program, a crossing or pushes
// that add up ask of it: half what its row may say, room to steer it before it moves.
const bodySpeedMax = component.SpeedMax / 2

// impel lands an impulse on a body, which flies no faster than bodySpeedMax for it: the
// system that would brake or bounce the body may be off, and what pushes it goes on.
func impel(k *physics.Kinetic, impulseX, impulseY float64, mode physics.ImpulseMode) {
	physics.ApplyImpulseMode(k, impulseX, impulseY, mode)
	k.VelX, k.VelY = vmath.ClampMagnitude(k.VelX, k.VelY, bodySpeedMax)
}

// attack is the profile an attack family from attacker lands on target with: a data
// species' own row, else the matrix's for its combat row
func (s *CombatSystem) attack(atk component.CombatAttackType, attacker component.CombatEntityType, target core.Entity, c *component.CombatComponent) *profile.AttackProfile {
	b, ok := s.world.Components.Behavior.GetPtr(target)
	if !ok || int(b.Program) >= len(s.dataRows) {
		return profile.Attack(atk, attacker, c.CombatEntityType)
	}
	if uint(atk) >= uint(component.CombatAttackTypeCount) || uint(attacker) >= uint(component.CombatEntityCount) {
		return nil
	}
	return s.dataRows[b.Program][atk][attacker]
}

// Shared crossings draw from their artifact so playout order cannot change impulses.
// Local targets and re-derived events use their domain streams. Salt separates
// multiple impulses produced by the same artifact.
func (s *CombatSystem) knockbackStream(id event.CrossingID, e core.Entity, salt uint64) *vmath.FastRand {
	if e.Domain() == core.DomainPlayer {
		return s.rngPlayer
	}
	if seed, ok := id.Seed(salt); ok {
		s.rngArtifact.Reseed(seed)
		return &s.rngArtifact
	}
	return s.rngShared
}

// applyHitDirect applies combat hit to a target.
// Combat pointers stay valid: no path below inserts into or removes from the store.
func (s *CombatSystem) applyHitDirect(payload *event.CombatAttackDirectRequestPayload) {
	// Resolve attacker type: prefer OriginEntity, fallback to OwnerEntity
	var attackerType component.CombatEntityType
	if attackerCombatComp, ok := s.world.Components.Combat.GetPtr(payload.OriginEntity); ok {
		attackerType = attackerCombatComp.CombatEntityType
	} else if ownerCombatComp, ok := s.world.Components.Combat.GetPtr(payload.OwnerEntity); ok {
		attackerType = ownerCombatComp.CombatEntityType
	} else {
		s.statAttacker.Add(1)
		return
	}

	targetEntity := payload.TargetEntity
	hitEntity := payload.HitEntity

	targetCombatComp, ok := s.world.Components.Combat.GetPtr(targetEntity)
	if !ok {
		s.statTarget.Add(1)
		return
	}

	// Composite type check for damage routing
	headerComp, isComposite := s.world.Components.Header.GetPtr(targetEntity)

	// Reject containers
	if isComposite && headerComp.Type == component.CompositeTypeContainer {
		s.statContainer.Add(1)
		return
	}

	// Validate hit-to-target relationship for composites
	if isComposite && hitEntity != targetEntity {
		memberComp, isMember := s.world.Components.Member.GetPtr(hitEntity)
		if !isMember || memberComp.HeaderEntity != targetEntity {
			s.statRelation.Add(1)
			return
		}
	}

	attack := s.attack(payload.AttackType, attackerType, targetEntity, targetCombatComp)
	if attack == nil {
		s.statUnprofiled.Add(1)
		return
	}
	if attack.DamageType == component.CombatDamageOverTime {
		if attack.EffectMask&component.CombatEffectStatus != 0 &&
			s.applyStatus(targetEntity, hitEntity, targetCombatComp, headerComp, isComposite, attack, payload.OwnerEntity) {
			s.statDirect.Add(1)
		}
		return
	}
	if attack.DamageType != component.CombatDamageDirect {
		s.statUnprofiled.Add(1)
		return
	}

	// Emitter geometry is carried by the payload: a direct request never resolves it
	// from an entity, so a player emitter never names itself in a crossing payload.
	originX, originY, hasOriginPos := payload.OriginX, payload.OriginY, payload.HasOrigin
	resolved := false
	damageCursor := s.world.ResolveCursor(payload.OwnerEntity)
	if damageCursor == 0 {
		s.statCursor.Add(1)
	}
	attacker := s.attackerBit(damageCursor)
	weapon := payload.AttackType
	if payload.ChainDepth > 0 {
		weapon = payload.RootAttackType
	}
	damage := attack.DamageValue * max(int(payload.Scale), 1)

	// Damage routing based on CompositeType
	var damageTargetDead bool

	if isComposite && headerComp.Type == component.CompositeTypeAblative {
		// Ablative: damage the HitEntity (member)
		if memberCombat, ok := s.world.Components.Combat.GetPtr(hitEntity); ok && hitEntity != targetEntity {
			if damage != 0 {
				if damageImmuneTo(memberCombat, attacker, weapon) {
					s.statImmune.Add(1)
					s.recordDamage(attack.AttackType, attackerType, memberCombat.CombatEntityType, 0, damage)
				} else {
					dealt := min(memberCombat.HitPoints, damage)
					memberCombat.HitPoints -= dealt
					s.recordDamage(attack.AttackType, attackerType, memberCombat.CombatEntityType, dealt, 0)
					resolved = true

					memberCombat.RemainingHitFlash = parameter.CombatHitFlashDuration
					spendDamageImmunity(memberCombat, attacker, weapon, parameter.CombatDamageImmunityDuration)
					memberCombat.LastDamagedBy, memberCombat.LastAttack = damageCursor, attack.AttackType
					targetCombatComp.LastDamagedBy, targetCombatComp.LastAttack = damageCursor, attack.AttackType
					damageTargetDead = memberCombat.HitPoints == 0
				}
			}
		} else {
			s.statTarget.Add(1)
		}
	} else {
		// Unit or Simple: damage the TargetEntity
		if damage != 0 {
			if damageImmuneTo(targetCombatComp, attacker, weapon) {
				s.statImmune.Add(1)
				s.recordDamage(attack.AttackType, attackerType, targetCombatComp.CombatEntityType, 0, damage)
			} else {
				dealt := min(targetCombatComp.HitPoints, damage)
				targetCombatComp.HitPoints -= dealt
				s.recordDamage(attack.AttackType, attackerType, targetCombatComp.CombatEntityType, dealt, 0)
				resolved = true

				targetCombatComp.RemainingHitFlash, targetCombatComp.HitEntity = parameter.CombatHitFlashDuration, hitEntity
				spendDamageImmunity(targetCombatComp, attacker, weapon, parameter.CombatDamageImmunityDuration)
				targetCombatComp.LastDamagedBy, targetCombatComp.LastAttack = damageCursor, attack.AttackType
				damageTargetDead = targetCombatComp.HitPoints == 0
			}
		}
	}

	// Emit chain attack if present
	if chainAttack := attack.Chain; chainAttack != nil {
		depth := payload.ChainDepth + 1
		chainX, chainY, chainHasOrigin := s.chainOrigin(payload.HitEntity, originX, originY, hasOriginPos)
		// The class is per-event: a hit on a shared target is shared simulation, one
		// on a player target is this instance's alone (D-10).
		s.world.PushEventDomain(event.EventCombatAttackDirectRequest, &event.CombatAttackDirectRequestPayload{
			// The chain is the same artifact seen one step on (D-5), so it carries
			// the same identity; ChainDepth is what keeps its draws its own.
			CrossingID:     payload.CrossingID,
			AttackType:     chainAttack.AttackType,
			OwnerEntity:    payload.OwnerEntity,
			OriginEntity:   payload.OwnerEntity,
			TargetEntity:   payload.TargetEntity,
			HitEntity:      payload.HitEntity,
			HasOrigin:      chainHasOrigin,
			OriginX:        chainX,
			OriginY:        chainY,
			ChainDepth:     depth,
			RootAttackType: weapon,
			Scale:          payload.Scale,
		}, payload.TargetEntity.Domain())
		s.recordChain(depth, 1)
		resolved = true
	}

	// Apply effects
	if attack.EffectMask&component.CombatEffectEnergyDrain != 0 {
		if s.applyEnergyDrain(payload.OwnerEntity, payload.HitEntity, payload.ChainDepth > 0) {
			s.statEffectEnergyDrain.Add(1)
			resolved = true
		}
	}
	if attack.EffectMask&component.CombatEffectKinetic != 0 && attack.Collision != nil && !damageTargetDead {
		// Kinetic applies to header (composite moves as unit); its window covers every attacker
		if targetCombatComp.IsEnraged {
			s.statKineticImmune.Add(1)
		} else if payload.HasVelocity &&
			s.applyCollision(payload.CrossingID, uint64(payload.ChainDepth), targetCombatComp,
				payload.OriginVelX, payload.OriginVelY,
				payload.TargetEntity, payload.HitEntity, attack) {
			s.statEffectKinetic.Add(1)
			resolved = true
			// A member's window is the displacement flag its spring reads (snake
			// body), not a budget: the header's gate decided the hit lands
			if payload.HitEntity != payload.TargetEntity {
				if hitCombat, ok := s.world.Components.Combat.GetPtr(payload.HitEntity); ok {
					hitCombat.RemainingKineticImmunity = max(
						hitCombat.RemainingKineticImmunity, attack.KineticImmunity)
				}
			}
		}
	}
	if attack.EffectMask&component.CombatEffectStatus != 0 && !damageTargetDead &&
		s.applyStatus(targetEntity, hitEntity, targetCombatComp, headerComp, isComposite, attack, payload.OwnerEntity) {
		resolved = true
	}
	if resolved {
		s.statDirect.Add(1)
	}
}

// applyHitArea resolves an area attack against one target.
// An empty payload.HitEntities is the implicit single-hit form; see the payload doc.
func (s *CombatSystem) applyHitArea(payload *event.CombatAttackAreaRequestPayload) {
	// Normalize before anything reads the hit set
	var hitBuf [1]core.Entity
	hits := payload.HitEntities
	if len(hits) == 0 {
		if payload.TargetEntity == 0 {
			s.statTarget.Add(1)
			return
		}
		hitBuf[0] = payload.TargetEntity
		hits = hitBuf[:]
	}

	targetEntity := payload.TargetEntity
	targetCombatComp, ok := s.world.Components.Combat.GetPtr(targetEntity)
	if !ok {
		s.statTarget.Add(1)
		return
	}

	// Resolve attacker type; any cursor on the roster attacks as a cursor
	var attackerType component.CombatEntityType
	if s.world.Components.Cursor.HasEntity(payload.OriginEntity) {
		attackerType = component.CombatEntityCursor
	} else if attackerComp, ok := s.world.Components.Combat.GetPtr(payload.OriginEntity); ok {
		attackerType = attackerComp.CombatEntityType
	} else {
		s.statAttacker.Add(1)
		return
	}

	// Resolve header if target is a member
	headerComp, isComposite := s.world.Components.Header.GetPtr(targetEntity)
	if !isComposite {
		if memberComp, isMember := s.world.Components.Member.GetPtr(targetEntity); isMember {
			headerEntity := memberComp.HeaderEntity
			if hc, ok := s.world.Components.Header.GetPtr(headerEntity); ok {
				headerComp = hc
				isComposite = true
				targetEntity = headerEntity
				targetCombatComp, ok = s.world.Components.Combat.GetPtr(headerEntity)
				if !ok {
					s.statTarget.Add(1)
					return
				}
			}
		}
	}

	// Reject containers
	if isComposite && headerComp.Type == component.CompositeTypeContainer {
		s.statContainer.Add(1)
		return
	}

	attack := s.attack(payload.AttackType, attackerType, targetEntity, targetCombatComp)
	if attack == nil || attack.DamageType != component.CombatDamageArea {
		s.statUnprofiled.Add(1)
		return
	}
	resolved := false
	damageCursor := s.world.ResolveCursor(payload.OwnerEntity)
	if damageCursor == 0 {
		s.statCursor.Add(1)
	}
	attacker := s.attackerBit(damageCursor)
	weapon := payload.AttackType
	if payload.ChainDepth > 0 {
		weapon = payload.RootAttackType
	}
	perHit := attack.DamageValue * max(int(payload.Scale), 1)

	// Damage routing
	var targetDead bool
	damageApplied := false

	if isComposite && headerComp.Type == component.CompositeTypeAblative {
		if perHit != 0 {
			for _, hitEntity := range hits {
				if hitEntity == targetEntity {
					continue
				}
				memberCombat, ok := s.world.Components.Combat.GetPtr(hitEntity)
				if !ok {
					continue
				}
				if damageImmuneTo(memberCombat, attacker, weapon) {
					s.statImmune.Add(1)
					s.recordDamage(attack.AttackType, attackerType, memberCombat.CombatEntityType, 0, perHit)
					continue
				}
				dealt := min(memberCombat.HitPoints, perHit)
				memberCombat.HitPoints -= dealt
				s.recordDamage(attack.AttackType, attackerType, memberCombat.CombatEntityType, dealt, 0)
				memberCombat.RemainingHitFlash = parameter.CombatHitFlashDuration
				spendDamageImmunity(memberCombat, attacker, weapon, parameter.CombatDamageImmunityDuration)
				memberCombat.LastDamagedBy, memberCombat.LastAttack = damageCursor, attack.AttackType
				damageApplied = true
				resolved = true
			}
		}
	} else {
		if perHit == 0 {
			// Zero-damage area profile (shield); effects below still apply
		} else {
			validHitCount := 0
			var struck core.Entity
			for i, hitEntity := range hits {
				if hitEntity != targetEntity {
					if !isComposite {
						continue
					}
					if member, ok := s.world.Components.Member.GetPtr(hitEntity); !ok || member.HeaderEntity != targetEntity {
						continue
					}
				}
				validHitCount++
				if struck == 0 || i <= len(hits)/2 {
					struck = hitEntity
				}
			}
			damageValue := perHit * validHitCount
			if damageImmuneTo(targetCombatComp, attacker, weapon) {
				s.statImmune.Add(1)
				s.recordDamage(attack.AttackType, attackerType, targetCombatComp.CombatEntityType, 0, damageValue)
			} else if validHitCount > 0 {
				dealt := min(targetCombatComp.HitPoints, damageValue)
				targetCombatComp.HitPoints -= dealt
				s.recordDamage(attack.AttackType, attackerType, targetCombatComp.CombatEntityType, dealt, 0)
				targetCombatComp.RemainingHitFlash, targetCombatComp.HitEntity = parameter.CombatHitFlashDuration, struck
				spendDamageImmunity(targetCombatComp, attacker, weapon, parameter.CombatDamageImmunityDuration)
				damageApplied = true
				resolved = true
				if targetCombatComp.HitPoints == 0 {
					targetDead = true
				}
			}
		}
	}
	if damageApplied {
		resolved = true
		// Ablative species credit a whole-species kill from the header
		targetCombatComp.LastDamagedBy, targetCombatComp.LastAttack = damageCursor, attack.AttackType
	}

	// Apply kinetic effect
	if attack.EffectMask&component.CombatEffectKinetic != 0 && attack.Collision != nil && !targetDead {
		if targetCombatComp.IsEnraged {
			s.statKineticImmune.Add(1)
		} else if s.applyAreaKnockback(payload, targetEntity, targetCombatComp, hits, attack) {
			s.statEffectKinetic.Add(1)
			resolved = true
		}
	}

	if attack.EffectMask&component.CombatEffectStatus != 0 && !targetDead &&
		s.applyStatus(targetEntity, struckOf(hits, targetEntity), targetCombatComp, headerComp, isComposite, attack, payload.OwnerEntity) {
		resolved = true
	}

	// Follow-ups go to every hit entity as direct attacks; a charged hit adds its own
	if attack.Chain != nil {
		s.chainArea(payload, targetEntity, hits, attack.Chain, weapon)
		resolved = len(hits) != 0 || resolved
	}
	if attack.Charged != nil && payload.Charged {
		s.chainArea(payload, targetEntity, hits, attack.Charged, weapon)
		resolved = len(hits) != 0 || resolved
	}
	if resolved {
		s.statArea.Add(1)
	}
}

// chainArea emits one direct follow-up per hit entity of an area attack
func (s *CombatSystem) chainArea(payload *event.CombatAttackAreaRequestPayload, targetEntity core.Entity, hits []core.Entity, chain *profile.AttackProfile, weapon component.CombatAttackType) {
	depth := payload.ChainDepth + 1
	for _, hitEntity := range hits {
		chainX, chainY, chainHasOrigin := s.chainOrigin(hitEntity, payload.OriginX, payload.OriginY, payload.HasOrigin)
		s.world.PushEventDomain(event.EventCombatAttackDirectRequest, &event.CombatAttackDirectRequestPayload{
			CrossingID:     payload.CrossingID,
			AttackType:     chain.AttackType,
			OwnerEntity:    payload.OwnerEntity,
			OriginEntity:   payload.OwnerEntity,
			TargetEntity:   targetEntity,
			HitEntity:      hitEntity,
			HasOrigin:      chainHasOrigin,
			OriginX:        chainX,
			OriginY:        chainY,
			ChainDepth:     depth,
			RootAttackType: weapon,
			Scale:          payload.Scale,
		}, targetEntity.Domain())
	}
	s.recordChain(depth, len(hits))
}

// applyStatus leaves a profile's status on what its hit names: the member struck,
// for a status that lands on one of an ablative composite, the target otherwise. A
// running status that no hit refreshes stands, a body shielded from being moved
// refuses one that moves it, and a closed window one that deals damage; the last
// to land is credited. Reports whether it landed.
func (s *CombatSystem) applyStatus(target, hit core.Entity, victim *component.CombatComponent, header *component.HeaderComponent, composite bool, attack *profile.AttackProfile, owner core.Entity) bool {
	kind := attack.Status
	spec := &component.StatusSpecs[kind]
	if spec.Member && composite && header.Type == component.CompositeTypeAblative && hit != target {
		member, ok := s.world.Components.Combat.GetPtr(hit)
		if !ok {
			s.statTarget.Add(1)
			return false
		}
		victim = member
	}
	source := s.world.ResolveCursor(owner)
	slot := &victim.Status[kind]
	if victim.HitPoints <= 0 || slot.Remaining > 0 && !spec.Refresh || spec.Moves && unmovable(s.world, target) ||
		spec.Tick == component.StatusTickDamage && damageImmuneTo(victim, s.attackerBit(source), attack.AttackType) {
		s.statRefused[kind].Add(1)
		return false
	}
	d, period := cmp.Or(attack.Duration, spec.Duration), cmp.Or(attack.Period, spec.Period)
	slot.Remaining = max(slot.Remaining, d)
	magnitude := spec.Magnitude
	if spec.Tick == component.StatusTickDamage {
		magnitude = attack.DamageValue
	}
	slot.Magnitude = max(slot.Magnitude, magnitude)
	if slot.Period <= 0 {
		slot.Period, slot.Timer = period, period
	}
	slot.Source, slot.Attack = source, attack.AttackType
	if spec.Holds {
		victim.IsEnraged = false
		if k, ok := s.world.Components.Kinetic.GetPtr(target); ok {
			k.VelX, k.VelY = 0, 0
		}
	}
	s.statStatus[kind].Add(1)
	return true
}

// tickStatus lands one periodic tick of a status: damage credited to its source,
// which spends no window, so a player's own burn never blocks their direct hits, or
// a kick
func (s *CombatSystem) tickStatus(e core.Entity, c *component.CombatComponent, kind component.StatusKind, slot *component.Status) {
	switch component.StatusSpecs[kind].Tick {
	case component.StatusTickKick:
		s.kick(e)
		s.statTicks[kind].Add(1)
		return
	case component.StatusTickHaul:
		s.haul(e, slot)
		s.statTicks[kind].Add(1)
		return
	case component.StatusTickDamage:
	default:
		return
	}
	if c.HitPoints <= 0 || slot.Magnitude <= 0 {
		return
	}
	if damageImmuneTo(c, s.attackerBit(slot.Source), slot.Attack) {
		s.statImmune.Add(1)
		s.recordDamage(slot.Attack, component.CombatEntityCursor, c.CombatEntityType, 0, slot.Magnitude)
		return
	}
	dealt := min(c.HitPoints, slot.Magnitude)
	c.HitPoints -= dealt
	s.recordDamage(slot.Attack, component.CombatEntityCursor, c.CombatEntityType, dealt, 0)
	c.RemainingHitFlash = parameter.CombatHitFlashDuration
	c.LastDamagedBy, c.LastAttack = slot.Source, slot.Attack
	if member, ok := s.world.Components.Member.GetPtr(e); ok {
		if header, ok := s.world.Components.Combat.GetPtr(member.HeaderEntity); ok {
			header.LastDamagedBy, header.LastAttack = slot.Source, slot.Attack
		}
	}
	s.statTicks[kind].Add(1)
}

// kick throws a body ConfuseKick cells a second a way its tick and entity draw,
// the same on every instance
func (s *CombatSystem) kick(e core.Entity) {
	k, ok := s.world.Components.Kinetic.GetPtr(e)
	if !ok {
		return
	}
	draw := vmath.MixChain(s.world.Resources.Game.State.GetGameTicks(), uint64(e), s.world.Resources.Rand.DomainRoot(e.Domain()))
	angle := float64(draw>>11) / (1 << 53) * vmath.TwoPi
	impel(&k.Kinetic, vmath.Cos(angle)*parameter.ConfuseKick, vmath.Sin(angle)*parameter.ConfuseKick, physics.ImpulseAdditive)
}

// haul draws a body a step toward the ring its status's magnitude in columns round
// the cursor hauling it, the same on every instance, to stand on the ring as the
// status ends; the map's edge bounds the ring and a wall in the body's way stops it
func (s *CombatSystem) haul(e core.Entity, slot *component.Status) {
	k, ok := s.world.Components.Kinetic.GetPtr(e)
	center, placed := s.world.Positions.GetPosition(slot.Source)
	if !ok || !placed || slot.Period <= 0 {
		return
	}
	cfg := s.world.Resources.Config
	cx, cy := vmath.Point{X: center.X, Y: center.Y}.Center()
	outX, outY := vmath.Normalize2D(k.PreciseX-cx, cfg.CellAspect.Circular(k.PreciseY-cy))
	if outX == 0 && outY == 0 {
		outX = 1
	}
	ring := float64(slot.Magnitude)
	steps := float64(max(slot.Remaining, 0)/slot.Period) + 1
	x := k.PreciseX + (cx+outX*ring-k.PreciseX)/steps
	y := k.PreciseY + (cy+cfg.CellAspect.FromCircular(outY*ring)-k.PreciseY)/steps

	// The body's cells about its header, which the step keeps on the map and off walls
	body := vmath.Area{Width: 1, Height: 1}
	if header, ok := s.world.Components.Header.GetPtr(e); ok {
		left, top, right, bottom := 0, 0, 0, 0
		for _, m := range header.MemberEntries {
			if m.Entity != 0 {
				left, right = min(left, m.OffsetX), max(right, m.OffsetX)
				top, bottom = min(top, m.OffsetY), max(bottom, m.OffsetY)
			}
		}
		body = vmath.Area{X: left, Y: top, Width: right - left + 1, Height: bottom - top + 1}
	}
	cell := vmath.PointAt(x, y)
	if bx := max(-body.X, min(cell.X, cfg.MapWidth-body.X-body.Width)); bx != cell.X {
		cell.X, x = bx, float64(bx)+vmath.CellCenter
	}
	if by := max(-body.Y, min(cell.Y, cfg.MapHeight-body.Y-body.Height)); by != cell.Y {
		cell.Y, y = by, float64(by)+vmath.CellCenter
	}
	body.X, body.Y = body.X+cell.X, body.Y+cell.Y
	if s.world.Positions.BlocksArea(body, component.WallBlockKinetic) {
		return
	}
	k.PreciseX, k.PreciseY, k.VelX, k.VelY = x, y, 0, 0
	s.world.Positions.SetPosition(e, component.PositionComponent{X: cell.X, Y: cell.Y})
}

// struckOf is the member an area's hits name for a status that lands on one: the
// first that is not the target itself, the target when none is
func struckOf(hits []core.Entity, target core.Entity) core.Entity {
	for _, hit := range hits {
		if hit != target {
			return hit
		}
	}
	return target
}

// chainOrigin is where a chained attack starts: the cell its hit landed on, read
// as the hit resolves, else the parent's origin. A chain is the hit seen one step on
// (D-5), so what it does starts at the impact, never at the owner or the emitter.
func (s *CombatSystem) chainOrigin(hit core.Entity, x, y int, has bool) (int, int, bool) {
	if pos, ok := s.world.Positions.GetPosition(hit); ok {
		return pos.X, pos.Y, true
	}
	return x, y, has
}

// applyEnergyDrain pays the drain's reward. A chained drain's zap runs from the
// owner to the hit, drawn on the owner's instance; a direct hit's bolt is its
// weapon's, drawn as it fired, since on a guest the hit lands a playout lead later.
func (s *CombatSystem) applyEnergyDrain(ownerEntity, targetEntity core.Entity, chained bool) bool {
	if !s.world.Components.Energy.HasEntity(ownerEntity) {
		return false
	}
	s.world.PushLocal(event.EventEnergyAddRequest, &event.EnergyAddPayload{
		Entity:     ownerEntity,
		Delta:      parameter.LightningEnergyDrainReward,
		Percentage: false,
		Type:       component.EnergyDeltaReward,
	})
	if !chained || !s.world.Resources.Player.IsLocal(ownerEntity) {
		return true
	}
	if pos, ok := s.world.Positions.GetPosition(ownerEntity); ok {
		pushDrainBolt(s.world, ownerEntity, ownerEntity, pos.X, pos.Y, targetEntity)
	}
	return true
}

// applyCollision lands a direct hit's knockback: on the hit member's own kinetic
// when it has one (a snake body segment), else on the target's, pushed from the
// struck member's side of the header. False when the window refused it, nothing
// kinetic was there to push, or the velocity its sender gave is no number.
func (s *CombatSystem) applyCollision(id event.CrossingID, salt uint64, target *component.CombatComponent, originVelX, originVelY float64, targetEntity, hitEntity core.Entity, attack *profile.AttackProfile) bool {
	if !engine.Finite(originVelX) || !engine.Finite(originVelY) {
		return false
	}
	body := targetEntity
	offsetX, offsetY := 0, 0
	if hitEntity != targetEntity {
		if s.world.Components.Kinetic.HasEntity(hitEntity) {
			body = hitEntity
		} else {
			headerPos, ok := s.world.Positions.GetPosition(targetEntity)
			hitPos, hitOK := s.world.Positions.GetPosition(hitEntity)
			if !ok || !hitOK {
				return false
			}
			offsetX, offsetY = hitPos.X-headerPos.X, hitPos.Y-headerPos.Y
		}
	}
	kinetic, ok := s.world.Components.Kinetic.GetPtr(body)
	if !ok {
		return false
	}
	impulseX, impulseY := s.knockbackImpulse(targetEntity, originVelX, originVelY, offsetX, offsetY, attack,
		s.knockbackStream(id, body, salt^uint64(body)))
	if !landKnockback(target, impulseX, impulseY, attack.KineticImmunity) {
		s.statKineticImmune.Add(1)
		return false
	}
	impel(&kinetic.Kinetic, impulseX, impulseY, attack.Collision.Mode)
	s.statKnock.Add(1)
	return true
}

// applyAreaKnockback lands an area attack's radial knockback on the resolved
// header, pushed from the centroid of the members it hit.
func (s *CombatSystem) applyAreaKnockback(payload *event.CombatAttackAreaRequestPayload, targetEntity core.Entity, target *component.CombatComponent, hits []core.Entity, attack *profile.AttackProfile) bool {
	targetPos, ok := s.world.Positions.GetPosition(targetEntity)
	if !ok {
		return false
	}
	kinetic, ok := s.world.Components.Kinetic.GetPtr(targetEntity)
	if !ok {
		return false
	}

	// Determine origin position for radial direction
	var originX, originY int
	if payload.HasOrigin {
		// Explicit coordinates (explosion center)
		originX = payload.OriginX
		originY = payload.OriginY
	} else {
		// Fall back to entity position; every producer taking this path names a
		// shared cursor or species header, never a player emitter.
		originPos, ok := s.world.Positions.GetPosition(payload.OriginEntity)
		if !ok {
			return false
		}
		originX = originPos.X
		originY = originPos.Y
	}

	// One artifact resolves one request per center per composite, so the center
	// joins the salt: two centers of one batch reaching the same body would
	// otherwise seed both impulses identically.
	rng := s.knockbackStream(payload.CrossingID, targetEntity,
		uint64(payload.ChainDepth)^uint64(targetEntity)^uint64(originX)<<20^uint64(originY))

	// Radial direction: origin → target (pushes outward), angled by the centroid
	// of the hit members of a composite
	radialX := float64(targetPos.X - originX)
	radialY := float64(targetPos.Y - originY)
	offsetX, offsetY := 0, 0
	if header, ok := s.world.Components.Header.GetPtr(targetEntity); ok && (len(hits) != 1 || hits[0] != targetEntity) {
		var held [16]vmath.Point
		offsets := held[:0]
		for _, hitEntity := range hits {
			for _, member := range header.MemberEntries {
				if hitEntity == member.Entity {
					offsets = append(offsets, vmath.Point{X: member.OffsetX, Y: member.OffsetY})
					break
				}
			}
		}
		if len(offsets) > 0 {
			c := vmath.PointAt(vmath.Centroid(offsets))
			offsetX, offsetY = c.X, c.Y
		}
	}

	impulseX, impulseY := s.knockbackImpulse(targetEntity, radialX, radialY, offsetX, offsetY, attack, rng)
	if !landKnockback(target, impulseX, impulseY, attack.KineticImmunity) {
		s.statKineticImmune.Add(1)
		return false
	}
	impel(&kinetic.Kinetic, impulseX, impulseY, attack.Collision.Mode)
	s.statKnock.Add(1)
	return true
}

// recordDamage records resolved damage and absorption by both sides of an attack and its family.
func (s *CombatSystem) recordDamage(family component.CombatAttackType, attackerType, defenderType component.CombatEntityType, dealt, absorbed int) {
	if attackerType < 0 || attackerType >= component.CombatEntityCount || defenderType < 0 || defenderType >= component.CombatEntityCount {
		return
	}
	if dealt > 0 {
		s.statDamage.Add(int64(dealt))
		if stat := s.statDamageFamily[family]; stat != nil {
			stat.Add(int64(dealt))
		}
		s.statDamageAttacker[attackerType].Add(int64(dealt))
		s.statDamageDefender[defenderType].Add(int64(dealt))
	}
	if absorbed > 0 {
		s.statAbsorbAttacker[attackerType].Add(int64(absorbed))
		s.statAbsorbDefender[defenderType].Add(int64(absorbed))
	}
}

// recordChain records the number and depth of emitted follow-up attacks.
func (s *CombatSystem) recordChain(depth uint8, count int) {
	if count <= 0 {
		return
	}
	s.statChainFollowups.Add(int64(count))
	s.statChainDepthTotal.Add(int64(depth) * int64(count))
	storeMax(s.statChainDepthMax, int64(depth))
}
