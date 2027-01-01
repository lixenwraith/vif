package system

import (
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// relayTree is this instance's place among its relays: the link that leads to the authority,
// and the participants behind it, whose artifacts it carries up and to whom it passes the
// authority's down. The world lock guards it.
type relayTree struct {
	station
	barrier *barrier
	relayState
}

// relayState is what the relay tree holds, as barrierState is the barrier's.
type relayState struct {
	// downAt is, per link, the tick a raw artifact was last taken on it or the
	// participant on it joined through this instance: the links behind this one.
	// relay is the participant this instance reaches the authority through when no
	// link to it exists: the one it joined through, the one a record came through,
	// or the one an epoch of its search went out on.
	downAt [participantSlots]uint64
	relay  uint32
	search search

	// served marks, per link, a participant that joined through this instance: one
	// it carries toward the authority whatever its player chose. Any other it
	// carries only once its player turned relaying on; see carries.
	served [participantSlots]bool

	// carriers is, per participant with no link here, whom it is behind: the one the
	// session layer named, or whose link its last raw epoch was taken on (lead).
	carriers [participantSlots]carrierRecord
}

// reset starts over the ticks the links and the carriers were heard at, for a new run, the
// last one having ended in its epoch ended: who is behind whom stands.
func (s *relayTree) reset(ended uint64) {
	for i := range s.carriers {
		stood := s.behind(uint32(i), ended) // as the last game ended
		if s.carriers[i].at, s.downAt[i] = 1, 0; stood {
			s.downAt[i] = 1
		}
	}
}

// leave is LeaveSession's part here: every path was that session's.
func (s *relayTree) leave() { s.relayState = relayState{} }

// carrierRecord is the participant another is behind, and the tick that was named or an
// epoch of the other's last taken. ahead marks one named with a departure of the other's
// still to apply here: it is of whoever has the place next. left marks one whose relay
// left, or came back on another run, with nobody named since.
type carrierRecord struct {
	via         uint32
	at          uint64
	ahead, left bool
}

// search is how an instance looks for a way up where it has none: the link each of its
// last epochs was offered on, by number, none for one a relay that stood took, and the
// links let go of, which are no way up until a record moves this run.
type search struct {
	offers [parameter.NetworkEpochWindow]offer
	letGo  [participantSlots]bool
}

type offer struct {
	epoch uint64
	on    uint32
}

// tried reports a link one of those epochs was offered on, not let go of since.
func (r *search) tried(link uint32) bool {
	return link != 0 && !r.letGo[link] && slices.ContainsFunc(r.offers[:], func(o offer) bool { return o.on == link })
}

// on is the link an epoch was offered on, zero for none.
func (r *search) on(epoch uint64) uint32 {
	if o := r.offers[epoch%uint64(len(r.offers))]; o.epoch == epoch {
		return o.on
	}
	return 0
}

// feed is where this instance copies what it commits, the authority's alone and
// only while an audience watches.
func (s *relayTree) feed() engine.FeedSink {
	if r := s.world.Resources.Network; r != nil && r.Feed != nil && s.barrier.isCoordinator() {
		return r.Feed
	}
	return nil
}

// publishFeed exposes the feed this run serves its audience, its records counted once
// beside every copy its subscribers were written, and the feed a viewer follows. A
// feed nobody watches is detached: its viewers are none and its bytes stand.
func (s *relayTree) publishFeed(p engine.NetworkPort) {
	if w, ok := s.feed().(interface{ Hub() *link.FeedHub }); ok {
		h := w.Hub()
		t := h.Totals()
		s.statFeedViewers.Store(int64(h.Subscribers()))
		s.statFeedPlayers.Store(int64(h.Extras()))
		s.statFeedData.Store(int64(t.Stream))
		s.statFeedExtra.Store(int64(t.Extra))
		s.statFeedStart.Store(int64(t.Heads))
		s.statFeedPlain.Store(int64(t.Plain + t.ExtraPlain))
		s.statFeedOut.Store(int64(t.Out))
		s.statFeedDropped.Store(int64(t.Dropped))
		s.statFeedRefused.Store(int64(t.Refused))
	} else {
		s.statFeedViewers.Store(0)
		s.statFeedPlayers.Store(0)
	}
	if f, ok := p.(interface {
		Received() uint64
		Backlog() int
	}); ok {
		s.statFeedIn.Store(int64(f.Received()))
		s.statFeedBacklog.Store(int64(f.Backlog()))
	}
}

// relayCommitted passes a committed copy down. The authority that commits one is
// its origin: the hop count restarts and every link takes it, the producer's
// included, which is how a producer learns what was committed.
func (s *relayTree) relayCommitted(from uint32, committing bool, kind link.MessageType, batch event.WireBatch) {
	batch.Committed = true
	if committing {
		from, batch.Hops = 0, 0
	}
	s.forwardDown(from, kind, batch)
}

// noteDown records that a raw artifact was taken on from, or a participant joined
// through it: it is behind this instance until the epoch window passes in silence.
func (s *relayTree) noteDown(from uint32) {
	if from != 0 && int(from) >= 0 && int(from) < len(s.downAt) {
		s.downAt[from] = max(1, s.localTick())
	}
}

// dropDown has the link to id be behind this instance no more.
func (s *relayTree) dropDown(id uint32) {
	if int(id) >= 0 && int(id) < len(s.downAt) {
		s.downAt[id] = 0
	}
}

// serve marks a participant whose link opened as one that joined through this instance,
// and unserve has the link that closed serve nobody. Callers hold id in range.
func (s *relayTree) serve(id uint32) {
	s.served[id] = true
	s.noteDown(id)
}

func (s *relayTree) unserve(id uint32) { s.served[id] = false }

// noteArrived has the link to one that arrived be a way up again (LetGo): another run has
// the place.
func (s *relayTree) noteArrived(id uint32) { s.search.letGo[id] = false }

// noteDeparted forgets whom a participant that departed was behind, which one named for
// whoever has its place next outlives, as it does where a dial is taking the place back.
func (s *relayTree) noteDeparted(id uint32, back bool) {
	if int(id) < 0 || int(id) >= len(s.carriers) {
		return
	}
	if c := &s.carriers[id]; back || c.ahead {
		c.ahead = false // of whoever has the place next
	} else {
		*c = carrierRecord{}
	}
	if back {
		return
	}
	// Its identity may be another's next, whose link leads to nobody this one's did, is
	// not this run's way up and brought no later term
	for i := range s.carriers {
		if s.carriers[i].via == id {
			s.carriers[i] = carrierRecord{left: true}
		}
	}
	s.search.letGo[id] = false
	s.leaveRelay(id)
}

// carriedOn is CarriedOn's part here, leaving a departure of id's on its way here.
func (s *relayTree) carriedOn(id, on uint32, leaving bool) {
	if id == s.barrier.participantID() || id == on || int(id) < 0 || int(id) >= len(s.carriers) {
		return
	}
	switch {
	case on == 0:
		s.carriers[id] = carrierRecord{}
	case s.lead(on, 0) != 0:
		s.carriers[id] = carrierRecord{via: on, at: s.localTick(), ahead: leaving}
	}
}

// behind reports whether a link is behind this instance at tick.
func (s *relayTree) behind(id uint32, tick uint64) bool {
	at := s.downAt[id]
	return at != 0 && tick <= at+parameter.NetworkEpochWindow
}

// down reports a down link: every link at the authority, else one that joined
// through this instance or is behind it.
func (s *relayTree) down(id uint32) bool {
	return s.barrier.isCoordinator() || int(id) >= 0 && int(id) < len(s.served) && (s.served[id] || s.behind(id, s.localTick()))
}

// carries reports whether this instance passes a participant's raw artifacts on
// toward the authority: one that joined through it or is behind it already, or any
// once its player turned relaying on, so nobody's traffic lands on a participant
// that did not offer to carry it.
func (s *relayTree) carries(from uint32) bool {
	if from == 0 || int(from) < 0 || int(from) >= len(s.served) {
		return false
	}
	r := s.world.Resources.Network
	return s.served[from] || s.behind(from, s.localTick()) || r != nil && r.Relaying != nil && r.Relaying()
}

// Carries is carries for the session layer, which answers a walking survivor with
// the record it follows only when it would carry that survivor's artifacts.
// Caller holds the world lock.
func (s *relayTree) Carries(id uint32) bool { return s.carries(id) }

// Carry marks a participant that follows its host through this instance behind it,
// so the host's artifacts flow down to it before it has sent any of its own.
// Caller holds the world lock.
func (s *relayTree) Carry(id uint32) { s.noteDown(id) }

// Reaches reports a path to the authority. Caller holds the world lock.
func (s *relayTree) Reaches() bool { return s.up() != 0 }

// Up is up for the session layer, whose relayed joins ask the authority on it.
// Caller holds the world lock.
func (s *relayTree) Up() uint32 { return s.up() }

// FollowThrough takes the link a handoff came through as this instance's path to
// the host it names, zero for a link of its own to that host. Either way the record moved
// this run: its search is over, and no link let go of any more. Caller holds the world lock.
func (s *relayTree) FollowThrough(id uint32) {
	s.search = search{}
	if id != 0 {
		s.relay = id
	}
}

// LetGo has the link to id be no way up, the relay's or another's, dialed again or not,
// until a record moves this run (FollowThrough): its participant follows a host this run
// does not. Caller holds the world lock.
func (s *relayTree) LetGo(id uint32) {
	if int(id) >= 0 && int(id) < len(s.search.letGo) {
		s.search.letGo[id] = true
	}
	s.leaveRelay(id)
}

// followNamed follows the relay the session layer names, where this instance follows none.
func (s *relayTree) followNamed() {
	if r := s.world.Resources.Network; r != nil && s.relay == 0 {
		s.relay = r.Relay
	}
}

// leaveRelay has the relay this instance follows, where it is id, be its way up no more.
func (s *relayTree) leaveRelay(id uint32) {
	if s.relay == id {
		s.relay = 0
	}
	if r := s.world.Resources.Network; r != nil && r.Relay == id {
		r.Relay = 0 // which followNamed reads a relay of none back from
	}
}

// wentRound takes an own raw artifact come back on link from: off the relay this run follows,
// or off any while none of its epochs comes back committed, it went round runs that each
// follow the next, and none of them has a way up.
func (s *relayTree) wentRound(from uint32) {
	if from == s.relay || s.barrier.unheard() {
		s.leaveRelay(s.relay)
	}
}

// up is the link toward the authority: the authority itself, else the relay this
// instance joined through or adopted. Zero is no path.
func (s *relayTree) up() uint32 {
	if authority := s.authorityParticipant(); authority != s.barrier.participantID() && s.linked(authority) {
		return authority
	}
	if s.relay != 0 && s.linked(s.relay) {
		return s.relay
	}
	return 0
}

// WayUp reports a link this instance hears its authority on: the authority's own, or
// the relay's it follows, and none at the authority. By identity, whether it stands or
// not: a drain reads what a link brought before it closed, and a relay's copies are
// still on their way as a link to the authority opens. Caller holds the world lock.
func (s *relayTree) WayUp(from uint32) bool {
	return from != 0 && !s.barrier.isCoordinator() && (from == s.authorityParticipant() || from == s.relay)
}

// adoptRelay follows the link this instance's epoch, come back committed, was offered on,
// whichever brought the copy: the authority took it there. The newest to come back
// decides, since of two relays in one line the nearer hears this instance on its own link
// alone once it has. One whose link is gone or let go of, or offered on none, names none.
func (s *relayTree) adoptRelay(produced uint64) {
	on := s.search.on(produced)
	if on == 0 || s.search.letGo[on] || !s.linked(on) {
		return
	}
	for i := range s.search.offers {
		if s.search.offers[i].epoch <= produced {
			s.search.offers[i].on = 0
		}
	}
	if on != s.relay {
		s.relay = on
		s.world.Log().Info("net", "msg", "relay adopted", "relay", on)
	}
}

// tried reports a link this run, with no way up, has offered one of its last epochs on.
func (s *relayTree) tried(from uint32) bool { return s.up() == 0 && s.search.tried(from) }

// mayReturn reports whether link from, no way up itself, may bring an own epoch back: one
// this run offered to find a way by (adoptRelay), on any link it has not let go of.
func (s *relayTree) mayReturn(from uint32, epoch uint64) bool {
	return s.search.on(epoch) != 0 && !s.search.letGo[from]
}

// offered is the link an instance with no way up sends a tick's artifacts on, so all the
// authority takes of one tick came by one: each not behind it nor let go of in its turn, the
// lowest identity first. That one joined first, so of two relays in one line it is mostly
// the nearer, which then hears those behind this instance on its link too.
func (s *relayTree) offered(tick uint64) uint32 {
	meter, ok := s.port().(engine.LinkMeasuringPort)
	if !ok {
		return 0
	}
	now, last := s.localTick(), s.search.on(tick-1)
	links := slices.DeleteFunc(slices.Clone(meter.Peers()), func(id uint32) bool { return s.behind(id, now) || s.search.letGo[id] })
	if len(links) == 0 {
		return 0
	}
	return links[max(0, slices.IndexFunc(links, func(id uint32) bool { return id > last }))]
}

// Downstream lists the linked participants behind this instance: every link at
// the authority, else the ones it serves or that send it raw artifacts.
func (s *relayTree) Downstream() []uint32 {
	meter, ok := s.port().(engine.LinkMeasuringPort)
	if !ok {
		return nil
	}
	peers := meter.Peers()
	if s.barrier.isCoordinator() {
		return peers
	}
	tick := s.localTick()
	return slices.DeleteFunc(slices.Clone(peers), func(id uint32) bool { return !s.behind(id, tick) })
}

// relayRaw passes a raw artifact on toward the authority, one hop further, with the
// epoch this instance has open.
func (s *relayTree) relayRaw(kind link.MessageType, batch event.WireBatch) {
	batch.Hops++
	if batch.Hops >= parameter.NetworkRelayHopLimit {
		s.statDrop.Add(1)
		s.world.Log().Warn("net", "msg", "relay hop limit reached",
			"source", batch.Source, "produced_tick", batch.ProducedTick)
		return
	}
	body, err := event.EncodeWireBatch(batch)
	if err != nil {
		s.statDrop.Add(int64(max(1, len(batch.Frames))))
		return
	}
	s.sendUp(kind, body, s.localTick()+1)
}

// sendEpoch sends this instance's own epoch, and notes the link it was offered on.
func (s *relayTree) sendEpoch(p engine.NetworkPort, body []byte, epoch uint64) {
	s.search.offers[epoch%uint64(len(s.search.offers))] = offer{epoch: epoch, on: s.sendOwn(p, network.MsgEvent, body, epoch)}
}

// sendUp carries one raw artifact of a tick's toward the authority on the link to it.
// With no such link and the authority alive this instance is behind a relay that left:
// it tries the others in turn (offered), and returns which, until one of its epochs comes
// back (adoptRelay). With the authority lost it holds its own for the handoff to resend.
func (s *relayTree) sendUp(kind link.MessageType, body []byte, tick uint64) (tried uint32) {
	p, to := s.port(), s.up()
	if to == 0 && !s.statHostLost.Load() {
		tried = s.offered(tick)
		to = tried
	}
	if p == nil || to == 0 || !p.Send(to, uint8(kind), body) {
		s.statDrop.Add(1)
	}
	return tried
}

// sendDown passes one artifact to the participants behind this instance but the
// link it arrived on, every link at the authority; the link of source, when one is
// named, takes own in its place, or nothing when own is nil. Reports whether any
// took it. The port bundles epochs and syncs a link until a release (BundlingPort).
func (s *relayTree) sendDown(except uint32, kind link.MessageType, body []byte, source uint32, own []byte) bool {
	p := s.port()
	if p == nil || !p.IsRunning() || p.PeerCount() == 0 {
		return false
	}
	meter, ok := p.(engine.LinkMeasuringPort)
	if !ok {
		p.BroadcastExcept(except, uint8(kind), body)
		return true
	}
	tick, sent := s.localTick(), false
	for _, id := range meter.Peers() {
		if id == except || !(s.barrier.isCoordinator() || s.behind(id, tick)) {
			continue
		}
		b := body
		if id == source {
			if b = own; b == nil {
				continue
			}
		}
		sent = p.Send(id, uint8(kind), b) || sent
	}
	return sent
}

// sendOwn sends one of this instance's own artifacts of a tick: the authority's are
// committed as sent and go down every link, a guest's go up raw, or where sendUp tries.
func (s *relayTree) sendOwn(p engine.NetworkPort, kind link.MessageType, body []byte, tick uint64) (tried uint32) {
	if s.barrier.isCoordinator() {
		p.Broadcast(uint8(kind), body)
		if f := s.feed(); f != nil {
			f.Frame(kind, body)
		}
		return 0
	}
	return s.sendUp(kind, body, tick)
}

// carrier is the link that speaks for a participant here, zero for none, and whether it
// has of late: its own while that is down, another within the epoch window of the last
// epoch taken there. A bot goes with its holder, where that leads anywhere. from is a link
// that brought something, zero for none; see lead. Caller MUST hold updateMutex.
func (s *relayTree) carrier(id, from uint32) (on uint32, heard bool) {
	if on = s.lead(id, from); on != id {
		var holder uint32
		s.world.Components.Cursor.Each(func(_ core.Entity, c *component.CursorComponent) bool {
			if c.PeerID == id {
				holder = c.Holder
				return false
			}
			return true
		})
		if with := s.lead(holder, from); with != 0 {
			id, on = holder, with
		}
	}
	switch on {
	case 0:
		return 0, false
	case id:
		return on, s.down(on)
	}
	return on, s.localTick() <= s.carriers[id].at+parameter.NetworkEpochWindow
}

// lead follows whom a participant is behind to a link here: the first of its own and
// theirs that is down or is from, which one that turns to its peer link brings its first
// on. Another peer link is the last resort, where no record leads past it. Two may name
// each other, which leads nowhere. Caller MUST hold updateMutex.
func (s *relayTree) lead(id, from uint32) (on uint32) {
	for range s.carriers {
		if int(id) <= 0 || int(id) >= len(s.carriers) {
			break
		}
		if s.linked(id) {
			if on = id; id == from || s.down(id) {
				break
			}
		}
		id = s.carriers[id].via
	}
	return on
}

// Carrier is carrier for the session layer, zero for nobody carried here. Caller holds
// the world lock.
func (s *relayTree) Carrier(id uint32) uint32 {
	on, _ := s.carrier(id, 0)
	return on
}

// carried reports a participant a relay was named for here, that one gone since included.
func (s *relayTree) carried(id uint32) bool {
	return int(id) >= 0 && int(id) < len(s.carriers) && (s.carriers[id].left || s.carriers[id].via != 0)
}

// speaksFor reports whether a notice that id left is link from's to give: its carrier's, or
// its record's where that link closed behind the notice. Callers hold id in range.
func (s *relayTree) speaksFor(from, id uint32) bool {
	return from == s.Carrier(id) || !s.linked(from) && from == s.carriers[id].via
}

// noteCarrier records that an epoch of source's was just taken on from: it is behind
// whoever it was while that leads there, else behind from, and nobody on its own link.
func (s *relayTree) noteCarrier(source, from uint32) {
	c := &s.carriers[source]
	switch {
	case source == from:
		*c = carrierRecord{}
		return
	case s.lead(c.via, from) != from:
		c.via = from
	}
	c.at = s.localTick()
}

// RelayReturned has a relay back in its place on another run, which carries nobody the one
// before it did, as its departure says once it applies, past a hold's end. Caller holds the
// world lock.
func (s *relayTree) RelayReturned(relay uint32) {
	for i := range s.carriers {
		if s.carriers[i].via == relay {
			s.carriers[i] = carrierRecord{left: true}
		}
	}
}

// forwardDown passes one admitted committed epoch down unchanged but for the hop
// count: Source, ProducedTick and each frame's ApplyTick and sequence make the
// artifact identical everywhere, so a relay never restamps them. A leaf's own copy
// returns to it as its age alone, and its own sync not at all.
func (s *relayTree) forwardDown(from uint32, kind link.MessageType, batch event.WireBatch) {
	if s.world.Watches() {
		return // nobody is behind a viewer
	}
	if batch.Hops >= parameter.NetworkRelayHopLimit {
		s.statDrop.Add(1)
		s.world.Log().Warn("net", "msg", "relay hop limit reached",
			"source", batch.Source, "produced_tick", batch.ProducedTick)
		return
	}
	batch.Hops++
	body, err := event.EncodeWireBatch(batch)
	var own []byte
	if err == nil && batch.Leaf && batch.Committed && kind == network.MsgEvent {
		batch.Frames = nil
		own, err = event.EncodeWireBatch(batch)
	}
	if err != nil {
		s.statDrop.Add(int64(max(1, len(batch.Frames))))
		s.world.Log().Warn("net", "msg", "relay not encoded", "error", err.Error())
		return
	}
	source := uint32(0)
	if batch.Leaf && batch.Committed {
		source = batch.Source
	}
	if f := s.feed(); f != nil {
		f.Frame(kind, body)
	}
	if s.sendDown(from, kind, body, source, own) {
		s.statRelayed.Add(1)
	}
}

// leaf reports that nobody is behind this instance, so a committed copy of its own
// need not bring its frames back.
func (s *relayTree) leaf() bool { return len(s.Downstream()) == 0 }
