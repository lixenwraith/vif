package membership

import (
	"slices"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// nextDismissal hands the authority's tick whose Wraith goes next: one whose player gave its
// place up, else the one a full session gives a newcomer the place of, at each tick until it
// has gone, since a bot whose holder is on its way back is passed over (expireWraiths). The
// tick retires the relayed joins out of time too. Caller MUST hold updateMutex.
func (m *Membership) nextDismissal() uint32 {
	m.retireRelayedLocked()
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return uint32(m.nextToGoLocked())
}

// keepOutKey keeps out a player the host dropped, as the departure applies here
// (NetworkResource.OnDropped).
func (m *Membership) keepOutKey(key string, slot uint8) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	m.dropLocked(key, slot)
}

// giveBack returns a place a dial took back to its Wraith, for a join that did not
// complete, and reports whether id was one.
func (m *Membership) giveBack(id link.PeerID) bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.giveBackLocked(id)
}

// participantDeparted is the departure hook the network resource calls when a
// participant leaves.
func (m *Membership) participantDeparted(id uint32, final bool) bool {
	if final && link.PeerID(id) == m.joinedThrough {
		m.joinedThrough = 0 // its identity may be another's next, whose door is not its own
	}
	return m.leaveRoster(link.PeerID(id), final)
}

// releaseParticipant returns an identity whose handshake did not complete, or whose
// participant has left for good; a place taken back goes back to its Wraith. Nobody speaks
// for it from before that, as its next holder's record may be named at once. Called off
// the world lock, on a door's accept goroutine.
func (m *Membership) releaseParticipant(id link.PeerID) {
	m.world.RunSafe(func() { m.carriedOnLocked(id, 0) })
	if !m.giveBack(id) {
		m.leaveRoster(id, true)
	}
}

// leaveRoster forgets the links a departed participant held. A final departure
// returns its identity and slot to the pool, with its bots'; any other keeps both
// for the Wraith that waits in the slot, and marks the entry away. It reports a
// place a dial is taking back, whose links are that dial's and are kept.
func (m *Membership) leaveRoster(id link.PeerID, final bool) (back bool) {
	if id == 0 || id == m.authorityID() {
		return false
	}
	m.sessionMu.Lock()
	back = m.returningLocked(id)
	m.sessionMu.Unlock()
	if back = (back || m.relaying(id)) && !final; !back {
		m.reach.Forget(id)
		if m.authority != nil {
			m.authority.ForgetReachable(id)
		}
	}
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if final {
		m.freeLocked(id)
		return false
	}
	m.waitLocked(id)
	return back
}

// crossPredecessorDeparture removes the authority that was lost from the roster. A
// departure is a shared entity's destruction, so exactly one instance may produce it
// (D-11), the authority, which is the one that went: its successor is the first that may.
// One that drove no cursor, a dedicated host, has no place to wait in, so it leaves for
// good and its bots with it, as the session layer has it (NetworkSystem.retire).
func (m *Membership) crossPredecessorDeparture(rec network.HandoffRecord) {
	if rec.Predecessor == 0 {
		return
	}
	p := event.ParticipantDepartedPayload{Participant: uint32(rec.Predecessor), Slot: parameter.NoPlayerSlot, Dismissed: true}
	if i := slices.IndexFunc(rec.Roster, func(e network.RosterEntry) bool { return e.ID == rec.Predecessor }); i >= 0 {
		p.Slot, p.Dismissed = rec.Roster[i].Slot, false
	}
	m.pushDeparture(p, core.DomainPlayer)
}

// dropAbandonedCursors removes the participants an instance left alone will never
// hear from again: every cursor it does not simulate belongs to someone nothing will
// move again. Having no link is what makes the removal local rather than a crossing
// — a departure is produced once at one agreed tick because two instances must
// destroy a shared entity together, and here there is no second instance.
func (m *Membership) dropAbandonedCursors(roster []network.RosterEntry, local link.PeerID) {
	m.world.RunSafe(func() { m.dropAbandonedLocked(roster, nil, local) })
}

// dropAbandonedLocked is dropAbandonedCursors under the world lock, which a run
// leaving its session holds. A place it kept is not removed but waits as a Wraith,
// as it would for any departure. Caller MUST hold updateMutex.
func (m *Membership) dropAbandonedLocked(roster, kept []network.RosterEntry, local link.PeerID) {
	if p := m.sessionTransportLocked(); p != nil && p.IsRunning() && p.PeerCount() > 0 {
		return
	}
	for _, p := range roster {
		keep := slices.ContainsFunc(kept, func(k network.RosterEntry) bool { return k.ID == p.ID })
		if p.ID == local || p.Slot == parameter.NoPlayerSlot || keep && p.Away {
			continue
		}
		m.pushDepartureLocked(event.ParticipantDepartedPayload{Participant: uint32(p.ID), Slot: p.Slot, Dismissed: !keep},
			core.DomainShared)
	}
}

// crossDeparture produces one participant's departure as the D-11 crossing it is.
func (m *Membership) crossDeparture(id link.PeerID, slot uint8) {
	m.pushDeparture(event.ParticipantDepartedPayload{Participant: uint32(id), Slot: slot}, core.DomainPlayer)
}

// pushDeparture emits one participant's departure: player puts the artifact on the
// wire for every instance to apply at one agreed tick, shared keeps it here, and
// both are recorded. The identity returns to the pool when a dismissal applies
// (OnDeparture), never here: a dial assigned it in between would be the
// participant the crossing removes.
func (m *Membership) pushDeparture(p event.ParticipantDepartedPayload, domain core.Domain) {
	m.world.RunSafe(func() { m.pushDepartureLocked(p, domain) })
}

// pushDepartureLocked is pushDeparture under the world lock. Caller MUST hold
// updateMutex.
func (m *Membership) pushDepartureLocked(p event.ParticipantDepartedPayload, domain core.Domain) {
	m.world.PushEventFull(event.EventParticipantDeparted, &p, event.OriginSession, domain)
}
