package system

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// lostChange is what a reset interrupted of one participant's place: an arrival the
// barrier still held (arrived), a departure it held (crossed), a lost link noticed
// while the reset had cleared its cursor (marked), and how the departure has it leave.
type lostChange struct {
	arrival                  event.ParticipantJoinedPayload
	how                      event.ParticipantDepartedPayload
	arrived, marked, crossed bool
}

// keepLost keeps, across the reset about to clear the barrier, each roster change
// it would have applied: an arrival or a departure still scheduled, or a departure
// applied whose participant no arrival since has cleared the mark of. The new game
// announces them again (announceLost); until then the departed alone stay marked,
// so a notice for one is a repeat. An arrival stands for a departure ahead of it.
func (s *NetworkSystem) keepLost() {
	keep := func(artifacts []barrierArtifact, applied bool) {
		for _, a := range artifacts {
			et := a.frame.Event
			if et != event.EventParticipantDeparted && et != event.EventParticipantJoined ||
				!s.admissibleFromSource(et, a.frame.Domain, nil, a.source, a.authored) {
				continue
			}
			switch v, _ := a.frame.Decode(); p := v.(type) {
			case *event.ParticipantJoinedPayload: // one applied is in the roster the reset rebuilds
				if int(p.Participant) >= 0 && int(p.Participant) < len(s.lost) && !applied {
					l := &s.lost[p.Participant]
					l.arrival, l.arrived, l.crossed = *p, true, false
				}
			case *event.ParticipantDepartedPayload:
				if int(p.Participant) >= 0 && int(p.Participant) < len(s.lost) && (!applied || s.departed[p.Participant]) {
					s.lost[p.Participant].how, s.lost[p.Participant].crossed = *p, true
				}
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	keep(s.applied, true)
	keep(s.scheduled, false)
	for id, d := range s.lost {
		s.departed[id] = d.marked || d.crossed
	}
}

// addParticipant applies the arrival crossing. Every instance runs it at one apply
// tick, so the cursor it creates takes the same shared entity everywhere (D-11): a
// mid-run arrival cannot be a local reaction to a connect. The instance it names
// simulates it, unless a departure behind it makes it an earlier run's. An arrival
// into a slot its participant's own cursor holds, Wraith or not, is that one back.
func (s *NetworkSystem) addParticipant(p *event.ParticipantJoinedPayload) {
	if int(p.Slot) >= parameter.MaxPlayers {
		return
	}
	e := s.world.Resources.Player.Slot(p.Slot)
	if e != 0 {
		if c, _ := s.world.Components.Cursor.GetComponent(e); c.PeerID != p.Participant {
			return
		}
	}
	if id := p.Participant; int(id) >= 0 && int(id) < participantSlots &&
		(e == 0 || id == s.participantID() || s.places[id].parted || s.world.Components.Wraith.HasEntity(e)) {
		s.mu.Lock()
		if s.startOverLocked(id, s.changeTick(id)); id != s.localSource { // one of its own numbers on
			s.dropFencesLocked(func(source uint32) bool { return source == id })
		}
		s.mu.Unlock()
	}
	control := component.ControlRemote
	if _, left := s.rosterBehind(p.Participant); p.Participant == s.participantID() && !left {
		control = component.ControlLocal
		s.world.TakePlace()
	}
	t := s.world.Resources.Player.Template()
	s.world.PushEvent(event.EventCursorSpawnRequest, &event.CursorSpawnRequestPayload{
		Slot: p.Slot, Origin: t.Origin, X: t.X, Y: t.Y, Control: uint8(control), PeerID: p.Participant, Holder: p.Holder,
		Bot: p.Bot, Heat: t.Heat, Energy: t.Energy, Key: p.Key, Record: p.Record,
		Name: link.PlainLine(p.Name, parameter.ParticipantNameMax), // shown on every screen
	})
	if control == component.ControlLocal {
		s.world.PushEvent(event.EventCursorSetLocalRequest, &event.CursorSetLocalPayload{Slot: p.Slot})
	}
	d := s.dueFor(p.Participant)
	d.spawning, d.slot, d.holder, d.left = true, p.Slot, p.Holder, false
	s.openSlot(p.Slot, s.changeTick(p.Participant))
	if int(p.Participant) >= 0 && int(p.Participant) < len(s.departed) {
		s.departed[p.Participant], s.expiring[p.Participant], s.search.letGo[p.Participant] = false, false, false
		s.places[p.Participant].holder, s.places[p.Participant].was, s.places[p.Participant].parted = p.Holder, 0, false
	}
	if gone, dismissed := s.holderGone(p.Holder); gone { // which took its group before this one stood
		left := event.ParticipantDepartedPayload{Participant: p.Participant, Slot: p.Slot, Dismissed: dismissed}
		s.noteDismissal(&left)
		s.retire(&left, s.changeTick(p.Participant))
	}
}

// holderGone reports a seat's holder away, or dismissed, by Shared state alone: a seat
// arriving behind its departure waits with it, or goes. A holder's arrival is crossed
// ahead of its seats', one a new game is rebuilding is here, and the first host may hold
// seats and no cursor.
func (s *NetworkSystem) holderGone(holder uint32) (gone, dismissed bool) {
	d := s.dueFor(holder)
	switch {
	case d.left:
		return true, d.dismissed
	case holder == 0 || d.spawning || s.world.Resources.Player.Restores(holder):
		return false, false
	}
	dismissed = holder != engine.CoordinatorParticipant
	s.world.Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
		if c.PeerID == holder {
			gone, dismissed = s.world.Components.Wraith.HasEntity(e), false
			return false
		}
		return true
	})
	return gone || dismissed, dismissed
}

// removeParticipant applies the departure crossing. It arrives at the same apply
// tick on every instance, so the change it derives does too (D-5) — which is the
// whole reason a disconnect is not acted on where it is observed. A dismissal
// despawns the cursor; any other departure turns it Wraith, keeping its slot.
func (s *NetworkSystem) removeParticipant(p *event.ParticipantDepartedPayload) {
	if p.Participant == 0 {
		return
	}
	s.noteDismissal(p)
	// One crossing retires the whole holder group at the same simulation boundary,
	// in the same way: a holder's bots wait with it, or go with it. A group is one deep,
	// whomever its cursors name, since who is held holds nobody.
	var children []event.ParticipantDepartedPayload
	for _, e := range s.world.Components.Cursor.Entities() {
		c, ok := s.world.Components.Cursor.GetComponent(e)
		if ok && c.Holder == p.Participant && c.PeerID != p.Participant {
			children = append(children, event.ParticipantDepartedPayload{Participant: c.PeerID, Slot: c.Slot, Dismissed: p.Dismissed, Dropped: p.Dropped})
		}
	}
	// A seat whose arrival applied in this tick has its cursor still to make
	for id, d := range s.rosterDue {
		if d.spawning && !d.left && d.holder == p.Participant && uint32(id) != p.Participant && s.world.Resources.Player.Slot(d.slot) == 0 {
			children = append(children, event.ParticipantDepartedPayload{Participant: uint32(id), Slot: d.slot, Dismissed: p.Dismissed, Dropped: p.Dropped})
		}
	}
	at := s.changeTick(p.Participant)
	for i := range children {
		s.noteDismissal(&children[i])
		s.retire(&children[i], at)
	}
	s.retire(p, at)
}

// noteDismissal tells the session layer of this instance's own dismissal. A dismissed
// instance must not relay its closing links as fresh departures.
func (s *NetworkSystem) noteDismissal(p *event.ParticipantDepartedPayload) {
	if r := s.world.Resources.Network; r != nil && p.Dismissed && p.Participant == r.ParticipantID && r.OnDismissed != nil {
		s.enabled = false
		r.OnDismissed(p.Shed, p.Dropped)
	}
}

// retire is one participant's part in a departure that applies at tick at: its records
// here, its place, its link and its cursor.
func (s *NetworkSystem) retire(p *event.ParticipantDepartedPayload, at uint64) {
	d := s.dueFor(p.Participant)
	d.left, d.dismissed = true, p.Dismissed
	if id := p.Participant; int(id) > 0 && int(id) < len(s.departed) {
		s.departed[id], s.expiring[id], s.downAt[id] = true, false, 0
		s.mu.Lock()
		s.settleOwed += s.departLocked(id, at)
		s.dropFencesLocked(func(source uint32) bool { return source == id })
		s.mu.Unlock()
	}
	var cursor core.Entity
	slotted := int(p.Slot) < parameter.MaxPlayers
	if slotted {
		cursor = s.world.Resources.Player.Slot(p.Slot)
	}
	c, held := s.world.Components.Cursor.GetComponent(cursor)
	// An arrival applied in this tick has its cursor still to make: what this asks
	// of it is handled behind the spawn
	held = held && c.PeerID == p.Participant || cursor == 0 && d.spawning && slotted
	if (p.Shed || p.Dropped) && held && p.Participant != s.world.Session().Participant {
		who := "player"
		if c.Bot {
			who = "bot"
		}
		why, by := "", "The host dropped"
		if p.Shed {
			why = " to keep its tick"
		}
		if s.isCoordinator() {
			by = "Dropped"
		}
		s.world.PushLocal(event.EventMetaStatusMessageRequest, &event.MetaStatusMessagePayload{
			Message: fmt.Sprintf("%s the %s in slot %X%s", by, who, p.Slot, why), Kind: parameter.StatusAlert})
	}
	if r := s.world.Resources.Network; r != nil && r.OnDropped != nil && p.Dropped && held && c.Key != "" {
		r.OnDropped(c.Key, p.Slot)
	}
	// A participant with no cursor has nothing to wait in, so it leaves for good. One
	// a reset at this tick is rebuilding has left nothing yet: the session layer hears
	// when the new game's announcement applies, and takes nobody back ahead of it.
	// One whose arrival stands behind this departure is not away to anyone, and the
	// link of a place a dial is taking back is that dial's: neither is let go.
	back, _ := s.rosterBehind(p.Participant)
	if r := s.world.Resources.Network; r != nil && r.OnDeparture != nil && !back && !s.world.Resources.Player.Restores(p.Participant) {
		back = r.OnDeparture(p.Participant, p.Dismissed || !held)
	}
	if int(p.Participant) >= 0 && int(p.Participant) < len(s.carriers) {
		if c := &s.carriers[p.Participant]; back || c.ahead {
			c.ahead = false // of whoever has the place next
		} else {
			*c = carrierRecord{}
		}
		if !back {
			// Its identity may be another's next, whose link leads to nobody this one's did, is
			// not this run's way up and brought no later term
			for id := range s.carriers {
				if s.carriers[id].via == p.Participant {
					s.carriers[id] = carrierRecord{left: true}
				}
			}
			s.search.letGo[p.Participant] = false
			s.leaveRelay(p.Participant)
		}
	}
	if port, ok := s.port().(engine.PeerDroppingPort); ok && !back && port.Disconnect(p.Participant) &&
		int(p.Participant) >= 0 && int(p.Participant) < len(s.closed) {
		s.closed[p.Participant] = true // the loss it reports is this departure's, and no other
	}
	if !held || s.world.SimulatesLocally(cursor) {
		return
	}
	if p.Dismissed {
		s.world.PushEvent(event.EventCursorDespawnRequest, &event.CursorDespawnRequestPayload{Slot: p.Slot})
	} else {
		s.world.PushEvent(event.EventCursorWraithRequest, &event.CursorWraithRequestPayload{Slot: p.Slot})
	}
	s.lastSync[p.Slot], s.stateSeen[p.Slot], s.rawStateSeen[p.Slot] = 0, 0, 0
}

// rosterDue is the ticks one participant's roster changes the barrier pushed for this tick
// were for, those no handler has taken yet: what stands behind the one applying, which was
// for at, a tick one applied late is past. spawning marks an arrival applied in it, whose
// cursor the tick's next pass makes in slot, held by holder, and left a departure applied
// since, which dismissed it or not.
type rosterDue struct {
	arrivals, departures []uint64
	at                   uint64
	spawning             bool
	slot                 uint8
	holder               uint32
	left, dismissed      bool
}

// taken is the first of the ticks due, zero for none, and the rest.
func taken(due []uint64) (uint64, []uint64) {
	if len(due) == 0 {
		return 0, nil
	}
	return due[0], due[1:]
}

// changeTick is the tick the roster change of participant's a handler is applying was for:
// this one, for one no barrier pushed.
func (s *NetworkSystem) changeTick(participant uint32) uint64 {
	return cmp.Or(s.dueFor(participant).at, s.localTick()+1)
}

// dueFor is participant's changes due, or scratch ones for an identity out of range.
func (s *NetworkSystem) dueFor(participant uint32) *rosterDue {
	if int(participant) < 0 || int(participant) >= len(s.rosterDue) {
		return &rosterDue{}
	}
	return &s.rosterDue[participant]
}

// rosterBehind reports an arrival and a departure of participant's still to apply
// behind the roster change a handler is applying: pushed for this tick, or scheduled.
func (s *NetworkSystem) rosterBehind(participant uint32) (arrival, departure bool) {
	d := s.dueFor(participant)
	arrival, departure = len(d.arrivals) > 0, len(d.departures) > 0
	s.eachRosterScheduled(func(c scheduledChange) {
		if c.participant == participant {
			arrival, departure = arrival || c.arrives, departure || !c.arrives
		}
	})
	return arrival, departure
}

// Gone reports a participant whose place waits, or is about to: away, or its departure
// still to apply here, with no arrival of its behind. Caller holds the world lock.
func (s *NetworkSystem) Gone(participant uint32) bool {
	if _, back := s.arrivalScheduled(participant); back {
		return false
	}
	if arrives, departs, _ := s.kept(participant); arrives || departs {
		return departs
	}
	_, leaving := s.rosterBehind(participant)
	return leaving || s.away(participant)
}

// kept is the last roster change of participant's a reset interrupted, for the new game to
// cross again as it first closes a tick, which one that waits for its host's press does late.
func (s *NetworkSystem) kept(participant uint32) (arrives, departs, dismissed bool) {
	if int(participant) < 0 || int(participant) >= len(s.lost) {
		return false, false, false
	}
	l := s.lost[participant]
	return l.arrived && !l.crossed, l.crossed, l.crossed && l.how.Dismissed
}

// Waits reports a participant whose place waits for it, or will once the departure
// scheduled for it applies: none of its roster changes still to apply is its arrival, or
// a dismissal. Caller holds the world lock.
func (s *NetworkSystem) Waits(participant uint32) bool {
	arrival, departure := s.rosterBehind(participant)
	if arrives, departs, dismissed := s.kept(participant); !arrival && !departure && (arrives || departs) {
		return departs && !dismissed
	}
	return !arrival && !departure && s.away(participant) || slices.Contains(s.Departing(), participant)
}

// seat reports a participant another holds, its cursor here or its arrival still to
// apply, a new game's to cross again included.
func (s *NetworkSystem) seat(participant uint32) bool {
	if slot, ok := s.participantSlot(participant); ok {
		c, _ := s.world.Components.Cursor.GetComponent(s.world.Resources.Player.Slot(slot))
		return c.Holder != 0
	}
	if arrival, ok := s.arrivalScheduled(participant); ok {
		return arrival.holder != 0
	}
	return int(participant) >= 0 && int(participant) < len(s.lost) && s.lost[participant].arrived && s.lost[participant].arrival.Holder != 0
}

// forgetLocked clears the sources gone names and drops the artifacts drop names,
// scheduled or retained, whenever they were committed. Caller holds s.mu.
func (s *NetworkSystem) forgetLocked(gone func(uint32) bool, drop func(barrierArtifact) bool) {
	for id := uint32(1); id < participantSlots; id++ {
		if gone(id) {
			s.appliedPeerSeq[id], s.downAt[id], s.seqs[id] = 0, 0, window{}
		}
	}
	s.dropFencesLocked(gone)
	s.scheduled = slices.DeleteFunc(s.scheduled, drop)
	s.scheduledBytes = 0
	for _, a := range s.scheduled {
		s.scheduledBytes += frameBytes(a.frame)
	}
	s.applied = slices.DeleteFunc(s.applied, drop)
}

// passLocked takes a roster change the world installed holds, which never applies here, as an
// instance it applies on does: refused off anyone but the authority, a departure drops the
// crossings of its participant and of each seat it held, and an arrival starts over the slot's
// syncs and the windows of one that was gone, whose crossings due by then applied ahead of it.
// Reports the own placements among what went. Caller holds s.mu.
func (s *NetworkSystem) passLocked(a barrierArtifact) (settled uint64) {
	if !s.admissibleFromSource(a.frame.Event, a.frame.Domain, nil, a.source, a.authored) {
		return 0
	}
	switch v, _ := a.frame.Decode(); p := v.(type) {
	case *event.ParticipantDepartedPayload:
		for id := uint32(1); id < participantSlots; id++ {
			if id == p.Participant || p.Participant != 0 && (s.places[id].holder == p.Participant || s.places[id].was == p.Participant) {
				settled += s.departLocked(id, a.applyTick)
			}
		}
	case *event.ParticipantJoinedPayload:
		id := p.Participant
		if int(id) <= 0 || int(id) >= len(s.places) {
			break
		}
		if id == s.localSource || s.places[id].parted {
			// What applied ahead of the arrival, whose fence it clears, is in that world too
			settled = s.dropPassedLocked(id, func(was barrierArtifact) bool { return max(was.applyTick, was.committed) <= a.applyTick })
			s.startOverLocked(id, a.applyTick)
			s.places[id].back = max(s.places[id].back, a.applyTick)
		}
		s.places[id].holder, s.places[id].was, s.places[id].parted = p.Holder, 0, false
		if int(p.Slot) < parameter.MaxPlayers {
			s.openSlot(p.Slot, a.applyTick)
		}
	}
	return settled
}

// settleArrival ends a supersession no dispatch will: a world installed at or past
// the tick this run's own arrival applies at holds it, and the cursor it took back
// is the run's to drive. Caller MUST hold updateMutex.
func (s *NetworkSystem) settleArrival() {
	s.mu.Lock()
	held := s.arriveAt != 0 && s.snapshotFloor >= s.arriveAt
	s.mu.Unlock()
	if held && s.superseding() {
		s.world.Log().Info("session", "msg", "place taken with a world past this run's arrival")
		s.ForgetSuperseded()
		s.world.Supersede(false)
	}
}

// ForgetSuperseded drops all that the run this one took its place back from crossed,
// whose departure this one no longer waits for. Caller MUST hold updateMutex.
func (s *NetworkSystem) ForgetSuperseded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.numberOnLocked()
	s.forgetLocked(func(source uint32) bool { return source == s.localSource }, func(a barrierArtifact) bool {
		return a.source == s.localSource && !barrierBound(a.frame.Event)
	})
}

// releaseUnplaced tells the session layer that a participant gone in the tick it arrived
// in is gone for good where the map had no cell for its cursor: no Wraith holds its place,
// which would otherwise wait for one with nothing to time it out.
func (s *NetworkSystem) releaseUnplaced() {
	r := s.world.Resources.Network
	if r == nil || r.OnDeparture == nil {
		return
	}
	for id := range s.rosterDue {
		if d := &s.rosterDue[id]; d.spawning && d.left && !d.dismissed && s.world.Resources.Player.Slot(d.slot) == 0 &&
			!s.world.Resources.Player.Restores(uint32(id)) {
			if back, _ := s.rosterBehind(uint32(id)); !back {
				d.dismissed = true
				r.OnDeparture(uint32(id), true)
			}
		}
	}
}

// announceLost announces again each roster change a reset interrupted: an arrival,
// then a departure, to the cursor the arrival fills or the new game has rebuilt for
// its participant, a live one, or any for a dismissal. The authority crosses again
// what the barrier held, as it was; a link lost while its cursor was cleared is
// announced by whoever saw it go.
func (s *NetworkSystem) announceLost(p engine.NetworkPort) {
	if s.lost == ([participantSlots]lostChange{}) {
		return // nearly every tick, which so makes no copy: it escapes to the heap
	}
	lost := s.lost
	s.lost = [participantSlots]lostChange{}
	if p == nil || !p.IsRunning() {
		return
	}
	for _, seats := range []bool{false, true} { // a holder first, which its seats look for as they arrive
		for id := range lost {
			if d := &lost[id]; d.arrival.Holder != 0 == seats {
				s.announceChange(uint32(id), d)
			}
		}
	}
}

// announceChange is one participant's part in announceLost.
func (s *NetworkSystem) announceChange(id uint32, d *lostChange) {
	if d.arrived && s.isCoordinator() {
		s.world.Log().Info("session", "msg", "arrival crossed again after a reset",
			"participant", id, "slot", int(d.arrival.Slot))
		s.crossSession(event.EventParticipantJoined, &d.arrival)
	}
	if !d.marked && !d.crossed {
		return
	}
	_, rebuilt := s.participantSlot(id)
	switch {
	case !d.arrived && (!rebuilt || !d.how.Dismissed && s.away(id)):
	case d.crossed && s.isCoordinator():
		s.world.Log().Info("session", "msg", "departure crossed again after a reset",
			"participant", id, "slot", int(d.how.Slot), "dismissed", d.how.Dismissed)
		s.expiring[id] = d.how.Dismissed
		s.crossSession(event.EventParticipantDeparted, &d.how)
	case d.marked:
		s.departed[id] = false // marked when there was no cursor to announce it for
		s.announceDeparture(id, 0, d.how.Dismissed)
	}
}

// expireWraiths dismisses each participant away for parameter.WraithTimeout of game
// time, and the one the session layer gives a newcomer the place of, once each: the
// authority decides it as it decides every roster change, a bot whose holder waits
// too goes in its holder's crossing, and one on its way back waits for its arrival.
func (s *NetworkSystem) expireWraiths() {
	var yield uint32
	kept := func(uint32) bool { return false }
	held := s.restart != restartNone
	if r := s.world.Resources.Network; r != nil {
		if r.DismissWraith != nil {
			yield = r.DismissWraith()
		}
		if r.WraithKept != nil {
			kept = r.WraithKept
		}
	}
	if s.restart == restartDue {
		s.restart = restartCrossed
		s.crossSession(event.EventWraithWaitRestart, nil)
	}
	cursors := s.world.Components.Cursor
	var due []event.ParticipantDepartedPayload
	s.world.Components.Wraith.Each(func(e core.Entity, w *component.WraithComponent) bool {
		c, ok := cursors.GetComponent(e)
		waited := w.Waited >= parameter.WraithTimeout && (!held || c.Holder != 0)
		if !ok || c.PeerID == 0 || int(c.PeerID) < 0 || int(c.PeerID) >= len(s.expiring) || s.expiring[c.PeerID] ||
			!waited && c.PeerID != yield || c.Holder != 0 && s.away(c.Holder) || kept(c.PeerID) {
			return true
		}
		s.expiring[c.PeerID] = true
		due = append(due, event.ParticipantDepartedPayload{Participant: c.PeerID, Slot: c.Slot, Dismissed: true})
		return true
	})
	for i := range due {
		s.world.Log().Info("session", "msg", "wraith dropped", "participant", due[i].Participant,
			"slot", int(due[i].Slot), "yielded", due[i].Participant == yield)
		s.crossSession(event.EventParticipantDeparted, &due[i])
	}
}

// waitRestart is where the restart of every Wraith's wait stands, which the
// authority owes a door opened on a session that had none: no person could come
// back while those waits ran, so no person's runs out until the restart has applied.
type waitRestart uint8

const (
	restartNone    waitRestart = iota
	restartDue                 // owed: crossed as the authority closes its next tick
	restartCrossed             // crossed, and still to apply
)

// RestartWraithWaits has this authority start every Wraith's wait over, as a
// crossing: the wait is shared state. Caller MUST hold updateMutex.
func (s *NetworkSystem) RestartWraithWaits() { s.restart = restartDue }

// away reports whether a participant's cursor is a Wraith.
func (s *NetworkSystem) away(participant uint32) bool {
	slot, ok := s.participantSlot(participant)
	return ok && s.world.Components.Wraith.HasEntity(s.world.Resources.Player.Slot(slot))
}

// reportDisconnect names link loss when it happens, a guest's own path to its authority
// apart. It reports whether the link was a seat this run dropped.
func (s *NetworkSystem) reportDisconnect(peerID uint32, remaining int) (dropped bool) {
	// A host that drops this run closes its link as it applies the drop, ahead of
	// this run applying it: the loss is the dismissal's, nothing to redial for.
	if s.dismissalScheduled() {
		s.world.Log().Info("net", "msg", "link closed ahead of this run's dismissal", "peer", peerID)
		return false
	}
	authorityLost := peerID == s.authorityParticipant() && !s.isCoordinator()
	message := fmt.Sprintf("Participant %d disconnected", peerID)
	if peerID == s.relay && !authorityLost {
		message = "Relay connection lost; looking for another path to the host"
	}
	if authorityLost {
		// The loss alone: whether it ends in the host's return, a next host or a fork is
		// the session layer's to find out and to say.
		s.statHostLost.Store(true)
		s.statHostLosses.Add(1)
		message = "Host connection lost"
	}
	// Every departure reaches the session layer, not only the authority's: a
	// survivor's own reach is what the succession rule counts, and it changes
	// whenever any link does. A seat this run dropped leaves as it was told to, and
	// a participant whose departure applied already was told so then.
	if r := s.world.Resources.Network; r != nil && r.OnPeerLost != nil {
		dropped = r.OnPeerLost(peerID)
	}
	if dropped || int(peerID) >= 0 && int(peerID) < len(s.departed) && s.departed[peerID] {
		s.world.Log().Info("net", "msg", "departed link closed", "peer", peerID, "remaining_peers", remaining)
		return dropped
	}
	s.world.PushLocal(event.EventMetaStatusMessageRequest, &event.MetaStatusMessagePayload{Message: message, Kind: parameter.StatusAlert})
	s.world.Log().Warn("net", "msg", "peer link lost", "peer", peerID,
		"authority_lost", authorityLost, "remaining_peers", remaining)
	return false
}

// noticeDeparture changes no shared cursor: only a direct neighbor sees a lost
// link, at a moment its transport chose, so the coordinator crosses the departure
// and a neighbor the participant was behind floods a notice. The identity returns
// to the pool when that crossing applies, or here for a participant never crossed
// in. dismissed is a seat this run dropped, which leaves for good.
func (s *NetworkSystem) noticeDeparture(peerID uint32, dismissed bool) {
	if !s.CrossedIn(peerID) {
		if r := s.world.Resources.Network; r != nil && r.OnDeparture != nil {
			r.OnDeparture(peerID, true)
		}
	}
	s.announceDeparture(peerID, 0, dismissed)
}

// CrossedIn reports a participant whose arrival this instance has applied, still
// holds to apply, or is bringing into a new game: a departure of it has a cursor to
// remove. Caller MUST hold updateMutex.
func (s *NetworkSystem) CrossedIn(participant uint32) bool {
	_, in := s.participantSlot(participant)
	_, arriving := s.arrivalScheduled(participant)
	return in || arriving || s.rebuilds(participant)
}

// rebuilds reports a participant a reset is bringing into its new game with no
// cursor yet: one it is about to rebuild, or whose arrival it kept to cross again.
func (s *NetworkSystem) rebuilds(participant uint32) bool {
	return s.world.Resources.Player.Restores(participant) ||
		int(participant) >= 0 && int(participant) < len(s.lost) && s.lost[participant].arrived
}

// announceDeparture crosses or forwards one departure, once for each time its participant
// is in: an arrival scheduled since the last starts another, and one whose cursor is still
// to make is left from the slot it arrives in. from is the link a notice arrived on, the
// participant's carrier's, or its record's where that closed behind the notice; zero is a
// disconnect observed here. It reports false for one announced already.
func (s *NetworkSystem) announceDeparture(peerID uint32, from uint32, dismissed bool) bool {
	into, arriving := s.arrivalScheduled(peerID)
	if peerID == 0 || int(peerID) < 0 || int(peerID) >= len(s.departed) || s.departed[peerID] && !arriving {
		return false
	}
	if from != 0 && from != s.Carrier(peerID) && (s.linked(from) || from != s.carriers[peerID].via) {
		s.statUncarried.Add(1)
		return true
	}
	s.departed[peerID] = true

	slot, ok := s.participantSlot(peerID)
	switch {
	case ok:
	case s.rebuilds(peerID):
		// Announced once the new game has its cursor, or has crossed its arrival again
		s.lost[peerID].how, s.lost[peerID].marked = event.ParticipantDepartedPayload{Dismissed: dismissed}, true
		return true
	case arriving:
		slot = into.slot
	case s.isCoordinator():
		return true // never crossed in: nothing to cross out
	}
	if s.isCoordinator() {
		s.crossSession(event.EventParticipantDeparted,
			&event.ParticipantDepartedPayload{Participant: peerID, Slot: slot, Dismissed: dismissed})
		return true
	}
	p := s.port()
	if p == nil || !p.IsRunning() || p.PeerCount() == 0 {
		return true
	}
	body, err := json.Marshal(event.ParticipantDepartedPayload{Participant: peerID, Slot: slot, Dismissed: dismissed})
	if err != nil {
		s.statDrop.Add(1)
		return true
	}
	p.BroadcastExcept(from, uint8(network.MsgDisconnect), body)
	s.statRelayed.Add(1)
	return true
}

// receiveDeparture handles a neighbor's notice, taken for whom that neighbor carries:
// the coordinator turns it into the crossing, anyone else passes it on.
func (s *NetworkSystem) receiveDeparture(from uint32, body []byte) {
	if from == 0 || int(from) < 0 || int(from) >= len(s.departed) || s.departed[from] {
		return
	}
	var p event.ParticipantDepartedPayload
	if err := json.Unmarshal(body, &p); err != nil {
		s.statDrop.Add(1)
		return
	}
	// A neighbor losing its edge does not retire a participant still linked here.
	if s.linked(p.Participant) {
		return
	}
	// A notice dismisses only a seat, which its holder dropped and the relays between
	// pass on; a player leaves for good only by the authority's own word.
	p.Dismissed = p.Dismissed && s.seat(p.Participant)
	if !s.announceDeparture(p.Participant, from, p.Dismissed) {
		s.statDuplicates.Add(1)
	}
}

// crossSession pushes a roster change as a D-3 crossing carrying OriginSession, so
// the record enters the replay journal. Nothing else in the stream implies a roster
// change — it originates in a transport observation — and a participant catching up
// by replaying that stream has to see it.
func (s *NetworkSystem) crossSession(t event.EventType, payload any) {
	s.world.PushEventFull(t, payload, event.OriginSession, core.DomainPlayer)
}

// participantSlot finds the roster slot a peer-owned cursor occupies.
// Caller MUST hold updateMutex.
func (s *NetworkSystem) participantSlot(peerID uint32) (uint8, bool) {
	var slot uint8
	found := false
	s.world.Components.Cursor.Each(func(_ core.Entity, c *component.CursorComponent) bool {
		if c.Control == component.ControlRemote && c.PeerID == peerID {
			slot, found = c.Slot, true
			return false
		}
		return true
	})
	return slot, found
}

// LeftBehind crosses the departure of a person in whom a relay carried and no link here
// leads to any more, and reports it: nobody else is left to say so, where the loss of a
// link of their own is on its way here (drainWith). Caller holds the world lock.
func (s *NetworkSystem) LeftBehind(id uint32) bool {
	if int(id) >= len(s.carriers) || !s.carriers[id].left && s.carriers[id].via == 0 {
		return false
	}
	return s.CrossedIn(id) && s.Carrier(id) == 0 && !s.seat(id) && !s.Gone(id) && s.announceDeparture(id, 0, false)
}
