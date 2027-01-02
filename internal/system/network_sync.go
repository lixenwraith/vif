package system

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// ownerSync is the owner-authored state of the cursors (D-13): what this instance says of its
// own, and what others said of theirs, each waiting for its tick. The world lock guards it.
type ownerSync struct {
	station
	barrier   *barrier
	relayTree *relayTree
	syncState

	dueStates []pendingState // writeDueStates' per-tick scratch, reused as the barrier's due is
}

// syncState is what the owner syncs hold, as barrierState is the barrier's.
type syncState struct {
	syncSeq  uint64
	lastSync [parameter.MaxPlayers]uint64 // last applied sync per slot, for reordering
	// states are owner-authored syncs waiting for the tick the authority committed
	// them to, and stateSeen the newest sequence scheduled per slot, which is what
	// stops a flood from scheduling one twice.
	states       []pendingState
	stateSeen    [parameter.MaxPlayers]uint64
	rawStateSeen [parameter.MaxPlayers]uint64
}

// reset starts the owner syncs over for a new run, whose cursors count theirs from one.
func (s *ownerSync) reset() { s.syncState = syncState{states: s.states[:0]} }

// clone is c with storage of its own.
func (c syncState) clone() syncState {
	c.states = slices.Clone(c.states)
	for i := range c.states {
		if p := c.states[i].payload; p != nil {
			cp := *p
			cp.WeaponCharges, cp.WeaponCooldown = slices.Clone(p.WeaponCharges), slices.Clone(p.WeaponCooldown)
			c.states[i].payload = &cp
		}
	}
	return c
}

// leave is LeaveSession's part here: owner syncs are other participants', as an own one is
// only forwarded.
func (s *ownerSync) leave() { s.states = s.states[:0] }

// closeSlot has a slot's owner syncs count from one again, for whoever has it next.
func (s *ownerSync) closeSlot(slot uint8) {
	s.lastSync[slot], s.stateSeen[slot], s.rawStateSeen[slot] = 0, 0, 0
}

// openSlot starts a slot's owner syncs over for the run an arrival at tick at gives it, whose
// own count from one, and drops what waits of the last run's by then.
func (s *ownerSync) openSlot(slot uint8, at uint64) {
	s.closeSlot(slot)
	s.states = slices.DeleteFunc(s.states, func(st pendingState) bool { return st.payload.Slot == slot && st.applyTick <= at })
}

// PendingStates is PendingAfter for the owner-authored syncs committed and not yet
// written. Caller MUST hold updateMutex.
func (s *ownerSync) PendingStates(tick uint64) []event.WireBatch {
	run, term, authority := s.localRun(), s.term(), s.authorityParticipant()
	var out []event.WireBatch
	for _, st := range s.states {
		if st.applyTick > tick {
			out = append(out, event.WireBatch{Source: st.source, Run: run, Term: term, Authority: authority, Committed: true,
				Frames: []event.ScheduledWireFrame{{Frame: stateFrame(st.payload), ApplyTick: st.applyTick}}})
		}
	}
	return out
}

// sendCursorState broadcasts the owner-authored state of every cursor this
// instance simulates (D-13). One message per cursor keeps a late arrival from
// holding up the others.
func (s *ownerSync) sendCursorState(p link.Port) {
	s.syncSeq++
	for i := range parameter.MaxPlayers {
		cursor := s.world.Resources.Player.Slot(uint8(i))
		if cursor == 0 || !s.world.SimulatesLocally(cursor) {
			continue
		}
		state := s.readCursorState(cursor, uint8(i))
		// The authority's own sync is committed as sent, to its next tick; a guest's
		// goes raw, for the authority to commit.
		f := event.ScheduledWireFrame{Frame: stateFrame(state)}
		if s.barrier.isCoordinator() {
			f.ApplyTick = s.localTick() + 1
		}
		body, err := event.EncodeWireBatch(event.WireBatch{
			Source: s.barrier.participantID(), Run: s.localRun(), Term: s.term(), Authority: s.authorityParticipant(),
			Frames: []event.ScheduledWireFrame{f}, Leaf: s.relayTree.leaf(),
		})
		if err != nil {
			s.statDrop.Add(1)
			continue
		}
		s.relayTree.sendOwn(p, network.MsgStateSync, body, s.localTick())
	}
}

// readCursorState reads one cursor's D-13 set into a payload, the view's
// presentation aside: only the local cursor's is ever read.
// Caller MUST hold updateMutex — Update runs inside the tick.
func (s *ownerSync) readCursorState(cursor core.Entity, slot uint8) *event.CursorStatePayload {
	p := &event.CursorStatePayload{Entity: cursor, Slot: slot, Seq: s.syncSeq}

	if c, ok := s.world.Components.Energy.GetComponent(cursor); ok {
		p.Energy = c.Current
	}
	if c, ok := s.world.Components.Heat.GetComponent(cursor); ok {
		p.Heat, p.Overheat, p.Burst, p.EmberActive = c.Current, c.Overheat, c.Burst, c.EmberActive
	}
	if c, ok := s.world.Components.Shield.GetComponent(cursor); ok {
		p.ShieldActive, p.ShieldRadius, p.ShieldColor = c.Active, c.Radius, c.Color
	}
	if c, ok := s.world.Components.Boost.GetComponent(cursor); ok {
		p.BoostRemaining = make([]int64, component.BoostKindCount)
		p.BoostTotal = make([]int64, component.BoostKindCount)
		for kind := range component.BoostKindCount {
			p.BoostRemaining[kind], p.BoostTotal[kind] = int64(c.Remaining[kind]), int64(c.Total[kind])
		}
		p.BoostScale, p.BoostScaled = c.Scale, c.Scaled
	}
	if c, ok := s.world.Components.Weapon.GetComponent(cursor); ok {
		p.WeaponCharges = make([]int, component.WeaponCount)
		p.WeaponCooldown = make([]int64, component.WeaponCount)
		for wt := range component.WeaponCount {
			p.WeaponCharges[wt] = c.Charges[wt]
			p.WeaponCooldown[wt] = int64(c.Cooldown[wt])
		}
		p.MainFireCooldown = int64(c.MainFireCooldown)
	}
	if c, ok := s.world.Components.Combat.GetComponent(cursor); ok {
		p.HitPoints, p.DamageImmunity = c.HitPoints, int64(c.RemainingDamageImmunity)
		p.DamageImmunitySpent = c.DamageImmunitySpent
	}
	return p
}

// pendingState is one owner-authored sync and the tick it is written at.
type pendingState struct {
	applyTick uint64
	source    uint32
	payload   *event.CursorStatePayload
}

// ownsSlot reports whether a slot's syncs are source's to make: its cursor stands there,
// or no participant's, or its arrival there is scheduled, which a guest behind its
// session applies after it hears the first of them. Caller MUST hold updateMutex.
func (s *ownerSync) ownsSlot(source uint32, slot uint8) bool {
	if s.actsAsOwn(source, s.world.Resources.Player.Slot(slot)) {
		return true
	}
	into, arriving := s.barrier.arrivalScheduled(source)
	return arriving && into.slot == slot
}

// waitingFor counts the syncs waiting for their tick in one slot.
func (s *ownerSync) waitingFor(slot uint8) (n int) {
	for i := range s.states {
		if s.states[i].payload.Slot == slot {
			n++
		}
	}
	return n
}

// admitStates takes what of a batch's syncs is news here, each to wait for the tick it is
// written at: the one it was committed for, or a committing authority's next. Only one its
// slot's owner made, inside the apply window and the slot's share, moves that slot's sequence on.
func (s *ownerSync) admitStates(batch event.WireBatch, raw, committing bool) (fresh []event.ScheduledWireFrame) {
	waits := (!raw || committing) && batch.Source != s.barrier.participantID() // an own sync is only forwarded
	horizon := s.localTick() + parameter.NetworkApplyWindowTicks
	fresh = batch.Frames[:0]
	for _, f := range batch.Frames {
		payload, err := f.Frame.Decode()
		p, ok := payload.(*event.CursorStatePayload)
		if err != nil || f.Frame.Event != event.EventCursorStateSync || !ok || int(p.Slot) >= parameter.MaxPlayers {
			s.statDrop.Add(1)
			continue
		}
		// A raw sync only passed on has its own filter: its committed copy follows.
		seen := &s.stateSeen[p.Slot]
		if raw && !committing {
			seen = &s.rawStateSeen[p.Slot]
		}
		switch {
		case !s.ownsSlot(batch.Source, p.Slot):
			s.statForged.Add(1)
			continue
		case p.Seq <= *seen:
			s.statDuplicates.Add(1) // reordered, replayed, or back round the mesh
			continue
		case !raw && f.ApplyTick > horizon:
			s.statRefusedTick.Add(1)
			continue
		case waits && s.waitingFor(p.Slot) >= parameter.NetworkStatesPerSlot:
			s.statScheduleFull.Add(1)
			continue
		}
		*seen = p.Seq
		if committing {
			f.ApplyTick = s.localTick() + 1
		}
		if waits {
			s.states = append(s.states, pendingState{applyTick: f.ApplyTick, source: batch.Source, payload: p})
		}
		fresh = append(fresh, f)
	}
	return fresh
}

// writeDueStates publishes the owner-authored syncs due by nextTick, in the order
// every instance writes them, ahead of the crossings due with them. A published sync
// is a journal record, which is what lets a participant's run replay; the write is
// the dispatch. Caller holds the world lock.
func (s *ownerSync) writeDueStates(nextTick uint64) {
	if len(s.states) == 0 {
		return
	}
	due := s.dueStates[:0]
	keep := s.states[:0]
	for _, st := range s.states {
		if st.applyTick <= nextTick {
			due = append(due, st)
		} else {
			keep = append(keep, st)
		}
	}
	s.states = keep
	slices.SortFunc(due, func(a, b pendingState) int {
		if n := cmp.Compare(a.applyTick, b.applyTick); n != 0 {
			return n
		}
		if n := cmp.Compare(a.source, b.source); n != 0 {
			return n
		}
		return cmp.Compare(a.payload.Seq, b.payload.Seq)
	})
	queue := s.world.Resources.Event.Queue
	for _, st := range due {
		if !s.actsAsOwn(st.source, st.payload.Entity) {
			s.statForged.Add(1)
			continue
		}
		queue.PushReady(event.GameEvent{
			Type: event.EventCursorStateSync, Payload: st.payload,
			Origin: event.OriginNetwork, Domain: core.DomainPlayer,
		})
	}
	clear(due)
	s.dueStates = due[:0]
}

// writeCursorState applies one sync, dropping a stale, misaddressed or out-of-range
// one. The entity it names selects the cells written and its slot keys the sequence
// that decides whether to write them, so the two must agree: a disagreement would
// age one participant's state under another's sequence, and is dropped, not mended.
func (s *ownerSync) writeCursorState(p *event.CursorStatePayload) bool {
	cursor := s.world.ResolveCursor(p.Entity)
	if cursor == 0 || s.world.SimulatesLocally(cursor) || int(p.Slot) >= parameter.MaxPlayers ||
		s.world.Components.Wraith.HasEntity(cursor) {
		s.statDrop.Add(1)
		return false
	}
	if slot, ok := s.world.CursorSlot(cursor); !ok || slot != p.Slot {
		s.statDrop.Add(1)
		return false
	}
	if p.Seq <= s.lastSync[p.Slot] {
		s.statDrop.Add(1) // reordered or replayed; the newer value already landed
		return false
	}
	if !s.stateInRange(p) {
		s.statDrop.Add(1) // counted, never clamped, so a bug or a hostile peer shows
		return false
	}
	s.lastSync[p.Slot] = p.Seq

	if c, ok := s.world.Components.Energy.GetPtr(cursor); ok {
		c.Current = p.Energy
	}
	if c, ok := s.world.Components.Heat.GetPtr(cursor); ok {
		c.Current, c.Overheat, c.Burst, c.EmberActive = p.Heat, p.Overheat, p.Burst, p.EmberActive
	}
	if c, ok := s.world.Components.Shield.GetPtr(cursor); ok {
		c.Active, c.Radius, c.Color = p.ShieldActive, p.ShieldRadius, p.ShieldColor
	}
	if c, ok := s.world.Components.Boost.GetPtr(cursor); ok {
		*c = component.BoostComponent{Scale: p.BoostScale, Scaled: p.BoostScaled}
		for kind := range min(component.BoostKindCount, component.BoostKind(len(p.BoostRemaining))) {
			c.Remaining[kind] = time.Duration(p.BoostRemaining[kind])
		}
		for kind := range min(component.BoostKindCount, component.BoostKind(len(p.BoostTotal))) {
			c.Total[kind] = time.Duration(p.BoostTotal[kind])
		}
	}
	if c, ok := s.world.Components.Weapon.GetPtr(cursor); ok {
		for wt := range min(component.WeaponCount, component.WeaponType(len(p.WeaponCharges))) {
			c.Charges[wt] = p.WeaponCharges[wt]
		}
		for wt := range min(component.WeaponCount, component.WeaponType(len(p.WeaponCooldown))) {
			c.Cooldown[wt] = time.Duration(p.WeaponCooldown[wt])
		}
		c.MainFireCooldown = time.Duration(p.MainFireCooldown)
	}
	if c, ok := s.world.Components.Combat.GetPtr(cursor); ok {
		c.HitPoints = p.HitPoints
		c.RemainingDamageImmunity = time.Duration(p.DamageImmunity)
		c.DamageImmunitySpent = p.DamageImmunitySpent
	}
	s.statState.Add(1)
	return true
}

// stateInRange reports whether a sync holds only values its owner's systems produce,
// read off the tables and parameters they write with. Energy has no bound there, nor
// a shield's color, nor a boost's durations above zero, which each kill extends and
// a tune sets; a game sizes a shield, up to the map's diagonal, which reaches corner
// to corner.
func (s *ownerSync) stateInRange(p *event.CursorStatePayload) bool {
	cfg := s.world.Resources.Config
	span := math.Hypot(float64(cfg.MapWidth), cfg.CellAspect.Circular(float64(cfg.MapHeight)))
	if !heldInRange(p.Heat, p.HitPoints, p.WeaponCharges) || !upTo(p.Overheat, parameter.HeatMaxOverheat) ||
		!upTo(p.Burst, parameter.BurstFull) ||
		!upTo(p.ShieldRadius, span) ||
		p.BoostScale > parameter.BoostScaleMax || p.BoostScaled >= 1<<component.CombatAttackTypeCount ||
		!upTo(time.Duration(p.MainFireCooldown), parameter.WeaponCooldownMain) ||
		!upTo(time.Duration(p.DamageImmunity), parameter.CombatDamageImmunityDuration) {
		return false
	}
	for _, left := range [...][]int64{p.BoostRemaining, p.BoostTotal} {
		if len(left) > int(component.BoostKindCount) || slices.ContainsFunc(left, func(d int64) bool { return d < 0 }) {
			return false
		}
	}
	for wt := range min(component.WeaponCount, component.WeaponType(len(p.WeaponCooldown))) {
		spec := &component.WeaponSpecs[wt]
		if !upTo(time.Duration(p.WeaponCooldown[wt]), max(spec.Cooldown, spec.MaxedCooldown)) {
			return false
		}
	}
	for _, spent := range p.DamageImmunitySpent {
		if spent >= unownedAttacker<<1 { // a bit per slot, then the unowned attacker's
			return false
		}
	}
	return true
}

// heldInRange reports whether a cursor's heat, health and charges are values play
// produces: the part of a sync its Wraith keeps, which the record of its return is
// held to as the sync was (CursorSystem.restore).
func heldInRange(heat, hitPoints int, charges []int) bool {
	if !upTo(heat, parameter.HeatMax) || !upTo(hitPoints, parameter.CombatInitialHPCursor) {
		return false
	}
	for wt := range min(component.WeaponCount, component.WeaponType(len(charges))) {
		spec := &component.WeaponSpecs[wt]
		most := spec.MaxCharges
		if spec.Delivery == component.DeliveryTracer {
			most = max(most, parameter.GunPathMax) // a scenario's path, which the sync omits
		}
		if !upTo(charges[wt], most) {
			return false
		}
	}
	return true
}

// upTo reports whether v lies in [0, most]; a NaN does not
func upTo[T ~int | ~int64 | ~float64](v, most T) bool { return v >= 0 && v <= most }

// stateFrame wraps one cursor sync in the frame the codec already carries, so
// state and crossings share one encoder
func stateFrame(p *event.CursorStatePayload) event.WireFrame {
	f, _ := event.NewWireFrame(event.GameEvent{
		Type: event.EventCursorStateSync, Payload: p, Domain: core.DomainShared,
	})
	return f
}
