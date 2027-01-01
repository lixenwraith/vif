package system

import (
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// A peer's artifact is of a type a producer sends (crossingRules) in the shape it sends
// it (event.Crosses), never a Shared or Local event made to look applied, from one who
// may author it, the authority, a participant that plays (plays) or any, as no cursor but
// its own (actsAsOwn), and says what its producer sends (holds), read off Shared state
// alone, so every instance answers alike at its tick.
func (s *station) admissibleFromSource(et event.EventType, domain core.Domain, payload any, source uint32, authored bool) bool {
	rule, sent := crossingRules[et]
	if !sent || !event.Crosses(et, domain, payload) {
		return false
	}
	switch rule.by {
	case byAuthority:
		return authored || source == s.authorityParticipant()
	case byPlayer:
		if !s.plays(source) {
			return false
		}
	}
	if rule.actor != nil {
		if actor, sound := rule.actor(s.world, payload); !sound || !s.actsAsOwn(source, actor) {
			return false
		}
	}
	return rule.holds == nil || rule.holds(s.world, source, payload)
}

// plays reports whether source holds a cursor, as a dedicated host and a viewer do
// not. Ownership is shared state, so every instance answers alike at one tick.
// Caller MUST hold updateMutex.
func (s *station) plays(source uint32) bool {
	found := false
	s.world.Components.Cursor.Each(func(_ core.Entity, c *component.CursorComponent) bool {
		found = source != 0 && c.PeerID == source
		return !found
	})
	return found
}

// actsAsOwn reports whether e is no other participant's cursor: source's own, or
// one no participant owns. Ownership is shared state, so every instance refuses the
// same artifacts at the same tick. Caller MUST hold updateMutex.
func (s *station) actsAsOwn(source uint32, e core.Entity) bool {
	c, ok := s.world.Components.Cursor.GetComponent(e)
	return !ok || c.PeerID == 0 || c.PeerID == source
}

// crossingAuthor is who may author a type that crosses.
type crossingAuthor uint8

const (
	byParticipant crossingAuthor = iota // any participant
	byPlayer                            // one that holds a cursor
	byAuthority                         // the session's authority alone
)

// crossingRule is a crossing type's author; where its payload names the cursor it
// acts as, by entity or by roster slot, the reader of that cursor, which also says
// whether the payload is one its producer could have made; and where it names more
// of the world, what holds that to what its producer sends.
type crossingRule struct {
	by    crossingAuthor
	actor func(*engine.World, any) (core.Entity, bool)
	holds func(w *engine.World, source uint32, payload any) bool
}

// crossingRules holds every type a producer sends. One with no row is refused from
// any peer: no participant's simulation crosses it, as the species events every
// instance derives, which move a scenario's machine. The authority's rows are the
// roster's, the clock's, the machine's and the spawns only its script crosses.
var crossingRules = map[event.EventType]crossingRule{
	event.EventParticipantJoined:    {by: byAuthority},
	event.EventParticipantDeparted:  {by: byAuthority},
	event.EventWraithWaitRestart:    {by: byAuthority},
	event.EventGameResetRequest:     {by: byAuthority},
	event.EventGameHold:             {by: byAuthority},
	event.EventGameSpeed:            {by: byAuthority},
	event.EventSessionAnnounce:      {by: byAuthority},
	event.EventFSMTransition:        {by: byAuthority},
	event.EventSwarmSpawnRequest:    {by: byAuthority},
	event.EventQuasarSpawnRequest:   {by: byAuthority},
	event.EventBehaviorSpawnRequest: {by: byAuthority},

	event.EventFSMTransitionRequest: {by: byPlayer},

	event.EventCursorMoveRequest:     {actor: actorEntity(func(p *event.CursorMoveRequestPayload) core.Entity { return p.Entity })},
	event.EventGoldJumpRequest:       {actor: actorEntity(func(p *event.GoldJumpRequestPayload) core.Entity { return p.Entity })},
	event.EventGoldPickup:            {actor: actorEntity(func(p *event.GoldPickupPayload) core.Entity { return p.Entity })},
	event.EventCursorDefeatState:     {actor: actorEntity(func(p *event.CursorDefeatStatePayload) core.Entity { return p.Entity })},
	event.EventEmberSpent:            {actor: actorEntity(func(p *event.HeatBurstPayload) core.Entity { return p.Entity })},
	event.EventSquareHit:             {actor: actorEntity(func(p *event.SquareHitPayload) core.Entity { return p.Entity })},
	event.EventSquareShieldFell:      {actor: actorEntity(func(p *event.SquareHitPayload) core.Entity { return p.Entity })},
	event.EventExplosionRequest:      {actor: actorEntity(func(p *event.ExplosionRequestPayload) core.Entity { return p.Entity }), holds: held(blasts)},
	event.EventExplosionBatchRequest: {actor: actorEntity(func(p *event.ExplosionBatchRequestPayload) core.Entity { return p.Entity }), holds: held(blastsBatch)},
	event.EventCombatAttackAreaCrossingRequest: {actor: actorAttacker(func(p *event.CombatAttackAreaRequestPayload) (owner, emitter core.Entity) {
		return p.OwnerEntity, p.OriginEntity
	}), holds: held(strikesArea)},
	event.EventCombatAttackDirectRequest: {actor: actorAttacker(func(p *event.CombatAttackDirectRequestPayload) (owner, emitter core.Entity) {
		return p.OwnerEntity, p.OriginEntity
	}), holds: held(strikesBody)},
	event.EventCompositeMemberDestroyed: {actor: actorEntity(func(p *event.CompositeMemberDestroyedPayload) core.Entity { return p.Entity })},
	event.EventDrainDefeated:            {actor: actorEntity(func(p *event.DrainDefeatedPayload) core.Entity { return p.Entity })},
	event.EventInputPressed:             {actor: actorSlot(func(p *event.InputPayload) uint8 { return p.Slot })},
	event.EventInputReleased:            {actor: actorSlot(func(p *event.InputPayload) uint8 { return p.Slot })},
	event.EventInputReport:              {actor: actorSlot(func(p *event.InputReportPayload) uint8 { return p.Slot })},

	event.EventDeathBatch:         {by: byPlayer, holds: held(endsGold)},
	event.EventSpeciesLandRequest: {by: byPlayer, actor: actorEntity(func(p *event.SpeciesLandRequestPayload) core.Entity { return p.Cursor }), holds: held(landsFusion)},
	event.EventCombatHealRequest:  {by: byPlayer, holds: held(feeds)},
}

// held reads a payload for the check of what it names; one with none is no producer's
func held[T any](check func(*engine.World, uint32, *T) bool) func(*engine.World, uint32, any) bool {
	return func(w *engine.World, source uint32, p any) bool {
		v, ok := p.(*T)
		return ok && check(w, source, v)
	}
}

// holdsYet reports whether a crossing its handler takes, or an event none crossed, names
// what its rule took it for: one ahead of it in its tick may have made another thing under
// a number nothing stood under as the rule read it.
func holdsYet(w *engine.World, ev event.GameEvent) bool {
	if ev.CrossingSeq == 0 && ev.Origin != event.OriginNetwork {
		return true
	}
	rule := crossingRules[ev.Type]
	return rule.holds == nil || rule.holds(w, 0, ev.Payload)
}

func actorEntity[T any](field func(*T) core.Entity) func(*engine.World, any) (core.Entity, bool) {
	return func(_ *engine.World, p any) (core.Entity, bool) {
		if v, ok := p.(*T); ok {
			return field(v), true
		}
		return 0, true
	}
}

func actorSlot[T any](field func(*T) uint8) func(*engine.World, any) (core.Entity, bool) {
	return func(w *engine.World, p any) (core.Entity, bool) {
		if v, ok := p.(*T); ok {
			slot := field(v)
			return w.Resources.Player.Slot(slot), int(slot) < parameter.MaxPlayers
		}
		return 0, true
	}
}

// actorAttacker reads a combat crossing's owner, which is a cursor, and holds its
// emitter to that cursor or none: a hit's profile is resolved from its emitter, and
// every producer names its own cursor as both, a Shared emitter's hit never crossing.
func actorAttacker[T any](fields func(*T) (owner, emitter core.Entity)) func(*engine.World, any) (core.Entity, bool) {
	return func(w *engine.World, p any) (core.Entity, bool) {
		v, ok := p.(*T)
		if !ok {
			return 0, false
		}
		owner, emitter := fields(v)
		return owner, w.Components.Cursor.HasEntity(owner) && (emitter == 0 || emitter == owner)
	}
}
