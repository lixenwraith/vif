package membership

import (
	"cmp"
	"errors"
	"slices"
	"syscall"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/system"
	link "github.com/lixenwraith/vif/pkg/network"
)

func (m *Membership) Position() event.Stamp  { return m.run.Position() }
func (m *Membership) Driven() bool           { return m.run.Mode().Driven() }
func (m *Membership) Held() bool             { return m.ctx.TimeCtl.Held() }
func (m *Membership) Rate() engine.TimeScale { return m.ctx.TimeCtl.Scale() }

func (m *Membership) TickInterval() time.Duration { return m.world.TickInterval() }

// Superseding is a run in a place it took back: over the live cursor of the run before it, or
// off a Wraith, no arrival of its scheduled here. One that played on drives its slot still.
func (m *Membership) Superseding() (waits bool) {
	m.onNetwork(func(n networkSystem) {
		waits = m.world.Resources.Player.LocalSlot() == parameter.NoPlayerSlot && n.Waits(m.world.LocalParticipant())
	})
	return waits || m.world.Session().Superseding
}

func (m *Membership) LocalParticipant() uint32 { return m.localParticipant() }

func (m *Membership) Seated() bool {
	var seated bool
	m.world.RunSafe(func() { seated = m.wiring.Holder != 0 })
	return seated
}

// TakesOver is whether this run's player lets a session move to it: the switch as it
// stands now, or -listen, which asked for the whole run.
func (m *Membership) TakesOver() bool {
	var pinned bool
	m.world.RunSafe(func() { pinned = m.cfg.ListenAddress != "" })
	return pinned || m.ctx.Takeover.Load()
}

func (m *Membership) Arriving() (in []network.RosterEntry) {
	m.onNetwork(func(n networkSystem) {
		in = slices.DeleteFunc(m.withArrivingLocked(nil), func(p network.RosterEntry) bool { return n.Gone(uint32(p.ID)) })
	})
	return in
}

// WorldRoster reads the roster off the cursors rather than off the lobby the offer
// described: arrivals and departures are barrier-bound crossings, so this is the
// same list on every instance.
func (m *Membership) WorldRoster() []network.RosterEntry {
	var out []network.RosterEntry
	m.world.RunSafe(func() { out = m.worldRosterLocked() })
	return out
}

// worldRosterLocked is WorldRoster for a caller that holds the world lock.
// Caller MUST hold updateMutex.
func (m *Membership) worldRosterLocked() []network.RosterEntry {
	var out []network.RosterEntry
	w := m.world
	for slot := range parameter.MaxPlayers {
		e := w.Resources.Player.Slot(uint8(slot))
		if e == 0 {
			continue
		}
		c, ok := w.Components.Cursor.GetComponent(e)
		if !ok || c.PeerID == 0 {
			continue
		}
		out = append(out, network.RosterEntry{
			ID: link.PeerID(c.PeerID), Slot: uint8(slot), Holder: link.PeerID(c.Holder), Bot: c.Bot,
			Away: w.Components.Wraith.HasEntity(e), Key: c.Key, Name: c.Name,
		})
	}
	slices.SortFunc(out, func(a, b network.RosterEntry) int { return int(a.ID) - int(b.ID) })
	return out
}

// Alone reports a run whose game is its own: in no session, or in one where no
// cursor but its own holds a place, a Wraith's counted. A bot's round is then its
// own to learn from, since only its own defeat ends it.
func (m *Membership) Alone() bool {
	alone := true
	m.world.RunSafe(func() {
		w := m.world
		if m.sessionTransportLocked() == nil {
			return
		}
		for slot := range parameter.MaxPlayers {
			c, ok := w.Components.Cursor.GetComponent(w.Resources.Player.Slot(uint8(slot)))
			if ok && c.PeerID != 0 && c.PeerID != w.LocalParticipant() {
				alone = false
			}
		}
	})
	return alone
}

func (m *Membership) Transport() engine.NetworkPort {
	if m.dismissed.Load() {
		return nil
	}
	return m.SessionTransport()
}

// Downstream reads the barrier's view of who is behind this instance.
func (m *Membership) Downstream() (out []uint32) {
	m.onNetwork(func(n networkSystem) { out = n.Downstream() })
	return out
}

// networkSystem is the network system as the session layer asks it, found among the
// world's systems by this interface (onNetworkLocked).
type networkSystem interface {
	// The paths: whether this run reaches its authority and on which link, how late a
	// tick what that sends may describe, whose artifacts it carries there, and on which
	// link one it holds none to is carried here; and what that authority's headers say.
	Reaches() bool
	Up() uint32
	WayUp(from uint32) bool
	Horizon() uint64
	HearAuthority(h snapshot.CaptureHeader, clock *engine.TimeControl) (landed, parted bool)
	Carries(id uint32) bool
	Carrier(id uint32) uint32
	Relays(id uint32) bool
	Carry(id uint32)
	CarriedOn(id, on uint32)
	RelayReturned(relay uint32)
	LeftBehind(id uint32) bool
	LetGo(id uint32)
	Gone(id uint32) bool
	Waits(id uint32) bool
	Downstream() []uint32

	// The roster changes the barrier holds or has applied
	Arriving() []event.ParticipantJoinedPayload
	Departing() []uint32
	CrossedIn(id uint32) bool
	RestartWraithWaits()
	ForgetSuperseded()

	// The barrier: what was crossed past a tick, the newest epoch a peer closed, and
	// what it drains between ticks
	BarrierActive() bool
	PendingAfter(tick uint64) []event.WireBatch
	PendingStates(tick uint64) []event.WireBatch
	AuthorityStandsAt(tick uint64) bool
	NewestPeerEpoch() uint64
	DrainPeers()
	DrainOffTick() (landed bool)

	// A session's start, its move to another authority and its end
	ActivateSession()
	ReportJoinLag(ticks uint64)
	FollowThrough(id uint32)
	ResendUncommitted()
	LeaveSession()
}

// One method short, the system would answer nothing above, and nothing would say so.
var _ networkSystem = (*system.NetworkSystem)(nil)

// onNetwork runs fn on the network system under the world lock; a run without one
// has nothing to ask.
func (m *Membership) onNetwork(fn func(networkSystem)) {
	m.world.RunSafe(func() { m.onNetworkLocked(fn) })
}

// onNetworkLocked is onNetwork for a caller that holds the world lock.
func (m *Membership) onNetworkLocked(fn func(networkSystem)) {
	for _, sys := range m.world.Systems() {
		if n, ok := sys.(networkSystem); ok {
			fn(n)
			return
		}
	}
}

// Reaches reports a path to the authority; a run with no network system has
// nothing that could lose one.
func (m *Membership) Reaches() bool {
	reaches := true
	m.onNetwork(func(n networkSystem) { reaches = n.Reaches() })
	return reaches
}

func (m *Membership) Carries(id uint32) (carries bool) {
	m.onNetwork(func(n networkSystem) { carries = n.Carries(id) })
	return carries
}

func (m *Membership) Carry(id uint32) { m.onNetwork(func(n networkSystem) { n.Carry(id) }) }

// CarriedOn is a survivor's own word of whom it is behind. It is of the run that has its
// place now, so for a place that waits, or is about to, it names nobody.
func (m *Membership) CarriedOn(id, on uint32) {
	m.onNetwork(func(n networkSystem) {
		if !n.Gone(id) {
			n.CarriedOn(id, on)
		}
	})
}

func (m *Membership) LetGo(id uint32) { m.onNetwork(func(n networkSystem) { n.LetGo(id) }) }

func (m *Membership) WayUp(from uint32) (up bool) {
	m.onNetwork(func(n networkSystem) { up = n.WayUp(from) })
	return up
}

func (m *Membership) Horizon() (tick uint64) {
	m.onNetwork(func(n networkSystem) { tick = n.Horizon() })
	return tick
}

// HearAuthority takes what a header of its authority's says of the run and the clock to a
// run that lost the crossing which said it first, as a drain would have taken that one.
func (m *Membership) HearAuthority(h snapshot.CaptureHeader) (parted bool) {
	m.onNetwork(func(n networkSystem) {
		var landed bool
		landed, parted = n.HearAuthority(h, m.ctx.TimeCtl)
		m.settleHoldLocked(landed)
	})
	return parted
}

// settleHoldLocked settles a hold landed between two ticks, and ends one its host went on
// from, as what said so is taken. Caller MUST hold updateMutex, between two ticks.
func (m *Membership) settleHoldLocked(landed bool) {
	if landed {
		m.scheduler.SettleLocked()
	}
	if m.hostResumed {
		m.hostResumed = false
		m.releaseHold("Resumed by the host")
	}
}

// DrainOffTick translates whatever the endpoint holds without advancing a tick, so
// a manifest, a request or a repair is acted on the moment it lands, and a resume
// once the drain that carried it is done. A hold come late lands here, settled at
// once as its end is. A viewer's feed is read beside its ticks.
func (m *Membership) DrainOffTick() {
	var feed *link.FeedPort
	m.world.RunSafe(func() {
		landed := false
		m.onNetworkLocked(func(n networkSystem) { landed = n.DrainOffTick() })
		m.settleHoldLocked(landed)
		if m.ctx.TimeCtl.Held() && m.world.IsSessionCoordinator() {
			m.retireRelayedLocked() // no tick of a held session's does (nextDismissal)
		}
		feed, _ = m.sessionTransportLocked().(*link.FeedPort)
	})
	if feed != nil {
		m.followFeed(feed)
	}
}

// DropParticipant closes one participant's link; a direct neighbor observes the
// loss and the authority turns it into one departure at one agreed tick.
func (m *Membership) DropParticipant(id uint32) bool {
	p, ok := m.SessionTransport().(engine.PeerDroppingPort)
	return ok && p.Disconnect(id)
}

// ShedParticipant dismisses one participant, with its bots, for the load it costs:
// the host's drop, the dismissal saying why.
func (m *Membership) ShedParticipant(id uint32) (shed bool) {
	m.world.RunSafe(func() {
		for _, e := range m.worldRosterLocked() {
			if uint32(e.ID) == id {
				m.world.PushEventFull(event.EventParticipantDeparted,
					&event.ParticipantDepartedPayload{Participant: id, Slot: e.Slot, Dismissed: true, Shed: true},
					event.OriginSession, core.DomainPlayer)
				shed = true
				return
			}
		}
	})
	return shed
}

func (m *Membership) CommitLate(id uint32) (n uint64) {
	m.world.RunSafe(func() {
		if r := m.world.Resources.Network; r != nil && int(id) >= 0 && int(id) < len(r.CommitLate) {
			n = r.CommitLate[id].Load()
		}
	})
	return n
}

func (m *Membership) Heard(id uint32) (n uint64) {
	m.world.RunSafe(func() {
		if r := m.world.Resources.Network; r != nil && int(id) >= 0 && int(id) < len(r.Heard) {
			n = r.Heard[id].Load()
		}
	})
	return n
}

func (m *Membership) AuthorityChanged(rec network.HandoffRecord, mine bool, via link.PeerID) {
	m.applyAuthorityChange(rec, mine, via)
}

// KeepOut is the keys and accounts this session keeps out, as its doors hold them,
// for the record this run authors should it take the session over.
func (m *Membership) KeepOut() []string {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return slices.Clone(m.keepOut)
}

// CrossDepartures keeps the places of the participants the authority retires on its
// own word, those a new host's group does not hold and a person it no longer hears:
// each departs as a Wraith, as any departure does.
func (m *Membership) CrossDepartures(away []network.RosterEntry) {
	for _, p := range away {
		m.crossDeparture(p.ID, p.Slot)
	}
}

// CrossReturn gives back the place of a survivor whose run plays on, and its seats',
// each crossed as a key's return is, behind any departure still to apply. A place a dial
// holds is that dial's, one a dismissal takes nobody's. One superseding is a run its host
// took back and told nobody of: the run it replaces departs here, for everyone to forget
// its sequence, and its seats wait with it.
func (m *Membership) CrossReturn(id link.PeerID, superseding bool) (back bool) {
	m.world.RunSafe(func() { back = m.crossReturnLocked(id, superseding) })
	return back
}

// participantHeard gives a participant whose place waits that place back on the epoch it
// was heard by. Caller holds the world lock (NetworkResource.OnReturn).
func (m *Membership) participantHeard(id uint32) {
	if m.crossReturnLocked(link.PeerID(id), false) && m.authority != nil {
		m.authority.RestoreReachable(link.PeerID(id))
	}
}

// crossReturnLocked is CrossReturn for a caller that holds the world lock.
func (m *Membership) crossReturnLocked(id link.PeerID, superseding bool) (back bool) {
	m.onNetworkLocked(func(n networkSystem) {
		roster := m.worldRosterLocked()
		i := slices.IndexFunc(roster, func(p network.RosterEntry) bool { return p.ID == id && p.Holder == 0 })
		m.sessionMu.Lock()
		_, dialed := m.returning[id]
		promised := m.yielding == id // to a newcomer, its dismissal on the way
		m.sessionMu.Unlock()
		if i < 0 || dialed || promised {
			return
		}
		if superseding && !n.Gone(uint32(id)) {
			m.pushDepartureLocked(event.ParticipantDepartedPayload{Participant: uint32(id), Slot: roster[i].Slot}, core.DomainPlayer)
		}
		if back = n.Waits(uint32(id)); !back {
			return
		}
		m.crossArrivalLocked(id, roster[i].Slot)
		for _, p := range roster {
			if !superseding && p.Holder == id && m.wentWithLocked(p, roster[i]) && n.Waits(uint32(p.ID)) == p.Away && n.Gone(uint32(p.ID)) == p.Away {
				m.crossArrivalLocked(p.ID, p.Slot)
			}
		}
	})
	return back
}

// wentWithLocked reports a seat its holder's departure took, or is about to, and not one
// that left before it, whose run ended: that one has waited longer. Caller holds the
// world lock.
func (m *Membership) wentWithLocked(seat, holder network.RosterEntry) bool {
	waited := func(p network.RosterEntry) time.Duration {
		w, _ := m.world.Components.Wraith.GetComponent(m.world.Resources.Player.Slot(p.Slot))
		return w.Waited
	}
	return waited(seat) <= waited(holder)
}

func (m *Membership) Redial(lost link.PeerID) bool { return m.redial(lost) }

func (m *Membership) Redials() bool {
	var redials bool
	m.world.RunSafe(func() { redials = m.redialsLocked() })
	return redials
}

// redialsLocked reports a run that redials a path it loses (redial): a person's, in
// play, that joined at a door. Caller MUST hold updateMutex.
func (m *Membership) redialsLocked() bool {
	return m.run.Mode() == config.ModePlay && m.wiring.Holder == 0 && m.cfg.JoinAddress != ""
}

func (m *Membership) Forked(roster []network.RosterEntry, local link.PeerID) {
	m.forked(roster, local)
}

func (m *Membership) Freeze() { m.freeze() }
func (m *Membership) Thaw()   { m.thaw() }

func (m *Membership) SetStatusMessage(msg string, kind parameter.StatusKind) {
	m.ctx.SetStatusMessage(msg, kind)
}

// === the run's side ===

// receiveCorrection queues one reassembled correction. It is the seam every
// transport binds to, so a correction reaches the same queue however this run came
// to be in a session. Caller holds the world lock: take the bytes and nothing else.
func (m *Membership) receiveCorrection(from uint32, body []byte) {
	if m.corrections != nil {
		m.corrections.Receive(from, body)
	}
}

// receiveSelective queues one manifest, request or repair. Same rule as
// receiveCorrection: the caller holds the world lock, so this takes the bytes and
// decides nothing.
func (m *Membership) receiveSelective(kind uint8, from uint32, body []byte) {
	if m.corrections != nil {
		m.corrections.ReceiveSelective(kind, from, body)
	}
}

// tickClosed runs under the world lock after every tick; see Corrections.TickClosed.
func (m *Membership) tickClosed(tick uint64) {
	if m.corrections != nil {
		m.corrections.TickClosed(tick)
	}
	if p := m.place.Load(); p != nil {
		m.places.keep(p, m.sessionChain)
	}
	m.showPlayer()
	m.takeShown()
}

// holdEnded has an authority say at once that its hold is over; see Corrections.HoldEnded.
func (m *Membership) holdEnded() {
	if m.corrections != nil {
		m.corrections.HoldEnded(m.world.Resources.Network.Port)
	}
}

// receiveAuthorityFrame queues one succession frame, under the same rule: the
// decode and the decision happen between two ticks, in the correction loop's drain.
func (m *Membership) receiveAuthorityFrame(kind uint8, from uint32, body []byte) {
	if m.corrections != nil {
		m.corrections.ReceiveAuthorityFrame(kind, from, body)
	}
}

// reportPeerLost hands a departure to the succession and says whether this run
// asked for it by dropping the seat. A run with no loop sees its seats end on its
// fork, after the drop it made with them still linked, so the last link to go leaves
// it with none, when it drops every cursor it does not simulate (dropAbandonedLocked);
// a play run's loop takes its fork into its own session instead. Caller holds the world lock.
func (m *Membership) reportPeerLost(id uint32) bool {
	if m.corrections != nil {
		m.corrections.QueuePeerLost(id)
	}
	halted := m.seatHalted(id)
	if m.run.Mode() != config.ModePlay && ForkCell(m.world).Load() {
		m.dropAbandonedLocked(m.worldRosterLocked(), nil, link.PeerID(m.world.LocalParticipant()))
	}
	return halted
}

// ApplyPendingCorrections installs whatever authority has arrived, between two
// ticks. A caller-driven run reaches it from Tick; an interactive one has a
// goroutine of its own, because nothing on its side calls Tick.
func (m *Membership) ApplyPendingCorrections() {
	if m.corrections == nil {
		return
	}
	m.corrections.Apply()
}

// adoptCorrectionBaseline records the capture a join installed, so the deltas that
// follow it have the keyframe they name. It is the same object from both ends: the
// host sent a keyframe and this is the instance that installed it.
func (m *Membership) adoptCorrectionBaseline(cap snapshot.SharedCapture, bytes int) {
	if m.corrections != nil {
		m.corrections.SetBaseline(cap, bytes)
	}
}

// === authority ===

// AuthorityStamp is the term and participant a capture read now is authoritative
// under. Zero on a solo run, which is what makes a capture saved from one carry no
// authority claim at all.
func (m *Membership) AuthorityStamp() (network.AuthorityTerm, uint32) {
	if m.authority == nil {
		return 0, 0
	}
	return m.authority.Term(), uint32(m.authority.Holder())
}

// authorityTerm is the generation this instance is part of.
func (m *Membership) authorityTerm() network.AuthorityTerm {
	if m.authority == nil {
		return 0
	}
	return m.authority.Term()
}

// authorityID is the participant currently authoring, which every admission
// artifact names. It falls back to the session's first identity so a run that has
// not opened a session yet still offers a valid one.
func (m *Membership) authorityID() link.PeerID {
	if m.authority == nil {
		return engine.CoordinatorParticipant
	}
	if id := m.authority.Holder(); id != 0 {
		return id
	}
	return engine.CoordinatorParticipant
}

// openAuthority records the term and membership this run enters a session under,
// and the relay it joined through, which is its path to the authority.
func (m *Membership) openAuthority(o network.SessionOffer, local link.PeerID) {
	if m.authority == nil {
		return
	}
	m.joinedThrough = o.Relay
	m.authority.Open(o, local)
	m.world.RunSafe(func() {
		m.nameRelayLocked()
		m.publishAuthorityResourceLocked()
	})
}

// openAuthorityLocked is openAuthority for a caller that already holds the world
// lock, which the operator `:host` path does.
// Caller MUST hold updateMutex.
func (m *Membership) openAuthorityLocked(o network.SessionOffer, local link.PeerID) {
	if m.authority == nil {
		return
	}
	m.joinedThrough = o.Relay
	m.authority.Open(o, local)
	m.nameRelayLocked()
	m.publishAuthorityResourceLocked()
}

// nameRelayLocked names the relay this run joined through to the network system, as its
// session opens and not as its authority changes, since that system forgets one it knows
// for no way up (NetworkSystem.LetGo). Caller MUST hold updateMutex.
func (m *Membership) nameRelayLocked() {
	if r := m.world.Resources.Network; r != nil {
		r.Relay = uint32(m.joinedThrough)
	}
}

// applyAuthorityChange adopts the membership a handoff carries exactly, which keeps
// roster, slots and anchor identical on every survivor, and switches this instance's
// role. Who is away is ordered by their Wraiths' waits. A place a dial was taking back,
// or a relay was bringing a joiner in to, is the predecessor's to have crossed (withArrivingLocked).
// via is the link this run follows the new host through, zero for a link of its own.
func (m *Membership) applyAuthorityChange(rec network.HandoffRecord, mine bool, via link.PeerID) {
	var roster []network.RosterEntry
	var away []link.PeerID
	m.world.RunSafe(func() {
		roster = m.withArrivingLocked(rec.Roster)
		away = m.awayOrderLocked(roster)
	})
	m.sessionMu.Lock()
	m.sessionRoster = roster
	m.awayOrder, m.yielding, m.returning, m.relayed = away, 0, nil, nil
	m.sessionOffer.Host = rec.Authority
	m.sessionOffer.Term = rec.Term
	m.sessionOffer.Anchor = rec.Anchor
	m.sessionOffer.Roster = slices.Clone(rec.Roster)
	m.sessionOffer.TermKeys = slices.Clone(rec.TermKeys)
	m.adoptKeepOutLocked(rec.KeepOut)
	m.sessionOffer.KeepOut = slices.Clone(m.keepOut)
	m.sessionMu.Unlock()

	m.world.RunSafe(func() {
		m.publishAuthorityResourceLocked()
		// Nobody speaks for a place that waits, or one the predecessor gave and did not finish
		for id := link.PeerID(1); id <= parameter.MaxPlayers+1; id++ {
			if !slices.ContainsFunc(rec.Roster, func(p network.RosterEntry) bool { return p.ID == id && !p.Away }) {
				m.carriedOnLocked(id, 0)
			}
		}
	})
	if m.corrections == nil {
		return
	}
	// What the lost authority never returned committed goes to its successor,
	// this instance's own when it is the successor, by the path the record came.
	m.onNetwork(func(n networkSystem) {
		n.FollowThrough(uint32(via))
		n.ResendUncommitted()
	})
	if mine {
		m.corrections.BecomeAuthority(rec)
		// Live scripts and bots advance their clock, but need the same publication
		// pump as their original host; only harnesses publish corrections by hand.
		if m.run.Scripted() {
			m.corrections.StartPump()
		}
		m.crossPredecessorDeparture(rec)
		return
	}
	m.corrections.FollowAuthority(rec)
}

// withArrivingLocked is roster, a record's, which is read off the cursors, with the place
// each arrival still scheduled here takes: that applies behind the handoff, and brings its
// participant's cursor and no entry. Caller MUST hold updateMutex.
func (m *Membership) withArrivingLocked(roster []network.RosterEntry) []network.RosterEntry {
	out := slices.Clone(roster)
	m.onNetworkLocked(func(n networkSystem) {
		for _, p := range n.Arriving() {
			out = slices.DeleteFunc(out, func(e network.RosterEntry) bool { return e.ID == link.PeerID(p.Participant) })
			out = append(out, network.RosterEntry{ID: link.PeerID(p.Participant), Slot: p.Slot,
				Holder: link.PeerID(p.Holder), Bot: p.Bot, Key: p.Key,
				Name: link.PlainLine(p.Name, parameter.ParticipantNameMax)}) // as its cursor will have it
		}
	})
	return out
}

// awayOrderLocked is who of roster is away, longest first, as their Wraiths wait.
// Caller MUST hold updateMutex.
func (m *Membership) awayOrderLocked(roster []network.RosterEntry) []link.PeerID {
	waited := make(map[link.PeerID]time.Duration)
	var out []link.PeerID
	for _, p := range roster {
		if !p.Away || p.Slot == parameter.NoPlayerSlot {
			continue
		}
		if w, ok := m.world.Components.Wraith.GetComponent(m.world.Resources.Player.Slot(p.Slot)); ok {
			waited[p.ID] = w.Waited
			out = append(out, p.ID)
		}
	}
	slices.SortStableFunc(out, func(x, y link.PeerID) int { return cmp.Compare(waited[y], waited[x]) })
	return out
}

// freeze stops this run while its session's host changes, or while it redials a host
// it is pinned to, which :leave ends sooner (LeaveSession), through the request the
// session makes, settled at once as releaseHold settles its end, so a replay stands
// still in the pass the run did. A hold standing already stays the host's.
func (m *Membership) freeze() {
	switch {
	case !m.fixedAuthority():
		m.hold(noticeNextHost)
	case m.lent.Load() != nil:
		// A redial of the host it is pinned to (lent): the run plays on meanwhile,
		// predicting alone, as it does from the loss to here. A hold would stop a game
		// whose server ended, or whose link is only gone a while, for nothing a later
		// fork or the run that is admitted back needs.
		m.world.RunSafe(func() { m.ctx.SetStatusMessage(m.waitNotice(), parameter.StatusAlert) })
	default:
		m.hold(noticeReconnecting)
	}
}

// hold stands the run still under notice, through the request the session makes,
// settled at once as releaseHold settles its end, so a replay stands still in the
// pass the run did. A hold standing already stays the host's.
func (m *Membership) hold(notice string) {
	m.world.RunSafe(func() {
		if !m.ctx.TimeCtl.Held() {
			m.ctx.PushLocalOrigin(event.EventGameHoldRequest, &event.GamePausePayload{Paused: true}, event.OriginSession)
			m.scheduler.SettleLocked()
		}
		m.ctx.SetStatusMessage(notice, parameter.StatusAlert)
	})
}

// noticeNextHost is what a run says that stands still while its session's host changes,
// and noticeReconnecting one that does for its pinned host's return, as one a relay carries.
// noticePlayingOn is what one says that redials that host itself and plays on: an alert as
// the loss lands, and once that may be replaced, what the run waits on for as long as it
// does, since an alert lasts seconds and the redial the away window.
const (
	noticeNextHost     = "Host lost; waiting for the next host"
	noticeReconnecting = "Host lost; reconnecting; :leave plays on alone"
	noticePlayingOn    = "Host lost; playing on while reconnecting; :leave gives the session up"
	noticeCutOff       = "Relay connection lost; looking for another path to the host" // as NetworkSystem.reportDisconnect says it
)

// waitNotice is which of them a run that lost its host says, and :session gives it, by whether
// its clock stands, under a hold of that host's too. Caller MUST hold updateMutex.
func (m *Membership) waitNotice() string {
	switch {
	case !m.fixedAuthority():
		return noticeNextHost
	case m.ctx.TimeCtl.Held():
		return noticeReconnecting
	}
	return noticePlayingOn
}

// thaw resumes the session this run took over.
func (m *Membership) thaw() {
	m.world.RunSafe(func() {
		if m.thawLocked() {
			m.ctx.SetStatusMessage("Paused; this run hosts the session now", parameter.StatusNotice)
		}
	})
}

// thawLocked ends a freeze, and reports whether a hold the lost host set still
// stands: it stays for this run's own :pause, unless a script or bot drives the run
// or it hosts no session, and nobody here can end it. Caller MUST hold updateMutex,
// between two ticks.
func (m *Membership) thawLocked() (held bool) {
	if m.ctx.TimeCtl.Holds(engine.HoldFreeze) || m.run.Scripted() || !m.world.IsSessionCoordinator() {
		m.releaseHold("Resumed")
		return false
	}
	return m.ctx.TimeCtl.Held()
}

// forked goes on with a run its session gave up. The place it was in that session
// under stays that session's, whatever links it still holds. A play run's loop takes it
// into a session of its own (LeaveSession), with the places it keeps there (keptLocked);
// a run with no loop drops every one and plays on as the fork, its doors turning away for
// good whoever dials.
func (m *Membership) forked(roster []network.RosterEntry, local link.PeerID) {
	if m.run.Mode() == config.ModePlay {
		// Leaving before the place goes, as a redial holds its place again before it
		// reads leaving: whichever of the two runs second lets the place go.
		m.leaving.Store(true)
		m.LeavePlace()
		return
	}
	m.LeavePlace()
	m.world.RunSafe(m.takeOwnPlaceLocked)
	m.dropAbandonedCursors(roster, local)
	m.world.RunSafe(func() { m.thawLocked() })
}

// takeOwnPlaceLocked ends a supersession the session this run is leaving never
// will: the cursor in its place is its own to drive from here, and nothing the run
// it took the place back from crossed applies. Caller MUST hold updateMutex.
func (m *Membership) takeOwnPlaceLocked() {
	if !m.world.Session().Superseding {
		return
	}
	m.onNetworkLocked(networkSystem.ForgetSuperseded)
	m.world.Supersede(false)
}

// errRedialEnded turns down an admission the redialing run no longer takes.
var errRedialEnded = errors.New("the run went on without this host")

// redialEnds reports whether err ends a run's redial of its own place for good: a
// refusal no retry helps, or a door nothing answers at where gone says that is its host
// gone. A place read as in use is the link this run lost, which its host has yet to see
// stop, and is dialed again.
func redialEnds(err error, gone bool) bool {
	if errors.Is(err, errPlaceInUse) {
		return false
	}
	return network.RetryOf(err) == network.RetryNever || gone && errors.Is(err, syscall.ECONNREFUSED)
}

// redialPause is how long a redial that err did not end waits: pace's next wait, or its
// first again where nothing answered, a dial that spends no budget of the door's, which a
// relay on its way back may open at any moment of the redial's window.
func redialPause(pace *network.Redial, err error) time.Duration {
	if errors.Is(err, syscall.ECONNREFUSED) {
		pace = new(network.Redial)
	}
	return pace.Next()
}

// redial takes this run back to the host it lost, which it had a link of its own
// to: a link that dropped on this side alone leaves a place that host's Wraith gives
// back, under the key the run joined with. The chain names where each host but the
// first is dialed; the first is at the door this run came in by. Only a person's run
// redials. The place is let go for the dial to prove.
func (m *Membership) redial(lost link.PeerID) bool {
	var (
		cfg  config.Membership
		wire Wiring
		base JoinBase
	)
	door, relay := false, false
	m.world.RunSafe(func() {
		cfg, wire, base = *m.cfg, *m.wiring, m.run.JoinBase()
		cfg.JoinPlace = config.JoinPlace{} // its player's word was for the join
		door = m.redialsLocked() && !m.leaving.Load() && !m.run.Replacing()
		relay = lost == m.joinedThrough
	})
	if !door || !relay && lost != m.authority.Holder() {
		return false
	}
	// The relay this run joined through answers at the door it joined at; a host
	// where the chain says, else at the door this run joined at.
	addr, chain := cfg.JoinAddress, m.authority.Chain()
	if a, ok := chain.Lookup(lost); ok && !relay {
		addr = a
	}
	c := m.place.Swap(nil)
	if c == nil {
		return false
	}
	m.lent.Store(c)
	m.places.found(c, chain)
	m.places.lend(c)
	if relay {
		m.log.Info("session", "msg", "redialing the lost relay", "relay", uint64(lost), "dial", link.Shown(addr))
	} else {
		m.log.Info("session", "msg", "redialing the lost host", "authority", uint64(lost), "dial", link.Shown(addr))
	}
	core.Go(func() { m.redialDoor(cfg, wire, base, addr, lost, c, relay) })
	return true
}

// letGo gives up the place of a session this run left: the one held, or the one its
// redial still has on loan, which ends some wait later.
func (m *Membership) letGo(held *place) {
	if held != nil {
		m.places.release(held)
	} else if c := m.lent.Load(); c != nil {
		m.places.unlend(c)
	}
}

// redialDoor dials the lost host, or relay, at addr while this run waits on it, each
// dial after a wait that grows (network.Redial). Admitted back into its own place, the
// run is replaced by the one admitted; a refusal no retry helps, a host's door nothing
// answers at, or another place begins the walk, which a lost host's run rejoins through
// (rejoinThrough). A run that stays in its session holds its place again.
func (m *Membership) redialDoor(cfg config.Membership, wire Wiring, base JoinBase, addr string, lost link.PeerID, c *place, relay bool) {
	defer m.lent.Store(nil) // after the place is held again, where it is
	defer m.places.unlend(c)
	dial := cfg
	dial.JoinAddress = addr
	notice := "Host connection restored"
	if relay {
		// One whose own host is gone keeps a door that asks no phrase (reopenRelayDoor).
		notice, dial.PassphraseForJoin = "Relay connection restored", false
	}
	if !relay && m.authority.Fixed() {
		said := time.AfterFunc(parameter.StatusKinds[parameter.StatusAlert].Min, func() { // [wall] the status line's
			// A new game waiting for its start keeps the prompt that asks for it.
			if m.authority.Redialing(lost) && !m.ctx.TimeCtl.Holds(engine.HoldStart) {
				m.world.RunSafe(func() { m.ctx.SetStatusMessage(m.waitNotice(), parameter.StatusProgress) })
			}
		})
		defer said.Stop()
	}
	var pace network.Redial
	for m.authority.Redialing(lost) {
		d, err := DialJoin(dial, wire, base, m.log)
		if err == nil {
			// Seated at once: which place the host offers is what the redial asks.
			err = d.seat(wire.Holder != 0)
		}
		if err != nil {
			// A relay's door nothing answers at may be its run on the way back to a
			// relay of its own, and is dialed again; a host's is that host gone.
			if m.turnedAway(d, err, !relay) {
				m.log.Info("session", "msg", "the redial was refused", "peer", uint64(lost), "error", err.Error())
				m.authority.RedialRefused(lost)
			} else {
				time.Sleep(redialPause(&pace, err)) // [wall] a link wait, not a game one
			}
			continue
		}
		back := &RestartAsk{Notice: notice, Dialed: d}
		if relay && d.Offer().Host != m.authority.Holder() && m.authority.Fixed() {
			// A relay above forked a session of its own, which kept this run's place: in
			// a pinned session nobody else takes the host's place over.
			back.Notice, back.Unasked = "Host connection lost; playing on in your relay's session", true
		}
		if d.place == c && m.authority.RedialAdmitted(lost) && m.run.ReplaceWith(back) {
			m.log.Info("session", "msg", "the redial admitted this run back", "peer", uint64(lost))
			return
		}
		if m.turnDown(d, c) {
			m.log.Info("session", "msg", "the redial found no place for this run", "peer", uint64(lost))
			m.authority.RedialRefused(lost)
		}
	}
	if !relay && m.rejoinThrough(cfg, wire, base, lost, c) {
		return
	}
	m.world.RunSafe(func() {
		if m.cfg.JoinAddress != cfg.JoinAddress || !m.places.hold(c) {
			return
		}
		// Held before leaving is read, the other way round from forked.
		if !m.place.CompareAndSwap(nil, c) ||
			(m.leaving.Load() || m.run.Replacing()) && m.place.CompareAndSwap(c, nil) {
			m.places.release(c)
		}
	})
}

// turnDown abandons an admission this run does not go back on, and reports one that is not
// into its own place, c: that session, still running, gave the place up while the run was
// away, as one the system froze is, which the run says of the fork it ends in (forkedFor).
func (m *Membership) turnDown(d *JoinDial, c *place) (gone bool) {
	if gone = d.place != c; gone {
		m.placeGone.Store(uint32(d.Offer().Host))
	}
	d.Abandon(errRedialEnded)
	return gone
}

// turnedAway is redialEnds, noting a session that holds this run's place no more, as
// turnDown does: one that dropped it while it was away, its host's word at every door, or
// one whose seat, d's, refused it for no pass, as only a newcomer to a relay's door is
// (errUnvouched). A door that asks before a seat, d nil, may ask nothing once it forks.
func (m *Membership) turnedAway(d *JoinDial, err error, gone bool) (ends bool) {
	none := d != nil && errors.Is(err, errUnvouched)
	if none || errors.Is(err, &network.Refusal{Code: network.RefusalDropped}) {
		m.placeGone.Store(uint32(m.authority.Holder()))
	}
	return none || redialEnds(err, gone)
}

// rejoinThrough dials, while this run walks for the host it lost, each candidate
// whose turn has come, for one that takes this run back into its place as a -relay
// door would: the host still runs, with this run's Wraith, and only this run's
// link went. Reports whether one took it, the run then replaced by the one
// admitted; one that refuses outright, or a host with no place, is not dialed again.
func (m *Membership) rejoinThrough(cfg config.Membership, wire Wiring, base JoinBase, lost link.PeerID, c *place) bool {
	done := make(map[link.PeerID]bool)
	for {
		targets, open := m.authority.Rejoins(lost)
		if !open {
			return false
		}
		chain := m.authority.Chain()
		m.places.found(c, chain)
		for _, id := range targets {
			// Its door, where it admits anyone, before its port, which takes a join only
			// while its player relays for others.
			addr, ok := chain.Door(id)
			if !ok {
				addr, ok = chain.Lookup(id)
			}
			if done[id] || !ok {
				continue
			}
			var d *JoinDial
			dial, err := rejoining(cfg, addr)
			if err == nil {
				d, err = DialJoin(dial, wire, base, m.log)
			}
			if err == nil {
				err = d.seat(wire.Holder != 0)
			}
			if err != nil {
				if m.turnedAway(d, err, true) {
					done[id] = true
					m.log.Info("session", "msg", "a candidate refused the rejoin", "candidate", uint64(id), "error", err.Error())
				}
				continue
			}
			back := &RestartAsk{Notice: "Host connection restored", Dialed: d}
			if d.place == c && m.authority.RedialAdmitted(lost) && m.run.ReplaceWith(back) {
				m.log.Info("session", "msg", "a candidate took this run back to its host", "candidate", uint64(id), "authority", uint64(lost))
				return true
			}
			if m.turnDown(d, c) {
				m.log.Info("session", "msg", "the host holds no place for this run", "candidate", uint64(id))
				return false
			}
		}
		time.Sleep(parameter.NetworkRejoinPassInterval) // [wall] a link wait, not a game one
	}
}

// rejoining is s pointed at a candidate's door, taken as a :join takes its target
// (Joining) but in the session s joined: under the phrase given for that join, where one
// was, with the keys kept of it, by the session's name where the door is an address and
// names none, and with the pin its site gave, which binds at that site's own door alone.
func rejoining(s config.Membership, door string) (config.Membership, error) {
	phrase := ""
	if s.PassphraseForJoin {
		phrase = s.Passphrase
	}
	dial, err := Joining(s, door, phrase)
	dial.SessionName, dial.DoorPin, dial.PhraseKeys = cmp.Or(dial.SessionName, s.SessionName), s.DoorPin, s.PhraseKeys
	return dial, err
}

// publishAuthorityResourceLocked hands the transport the two cells the barrier reads:
// which participant may produce a roster crossing, and under which generation.
// Caller MUST hold updateMutex.
func (m *Membership) publishAuthorityResourceLocked() {
	term, holder := m.AuthorityStamp()
	if r := m.world.Resources.Network; r != nil {
		r.Authority.Store(holder)
		r.Term.Store(uint64(term))
	}
	m.world.LatchSession()
}

// sessionChain is what an offer carries, read through the authority because a
// guest holds one too.
func (m *Membership) sessionChain() network.SuccessionChain {
	if m.authority == nil {
		return nil
	}
	return m.authority.Chain()
}
