package system

import (
	"cmp"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// barrier is every crossing this instance holds: made and yet to be sent, scheduled for its
// tick, applied and kept for a projection, with the windows and the fences that take each
// once. A crossing is pushed on the world lock or off it, so mu guards what a push touches,
// and nothing is locked under it; the world lock guards the rest.
type barrier struct {
	station

	mu            sync.Mutex
	barrierActive atomic.Bool
	barrierState

	// settling holds an own cursor's defeat until the crossings its owner made by the close
	// of its tick have applied here, and drops it if its undoing comes first: a hit already
	// on its way pays its energy back before anyone hears of the defeat it undoes, as one
	// tick settles both in solo play. A run that follows a journal settles none (Cross).
	settling []settlingDefeat

	// due is takeDue's per-tick scratch, reused: one tick runs at a time, and what a
	// tick applied is dead by the next.
	due []barrierArtifact

	// tickLoad is a commit's scratch: its source's scheduled crossings by apply tick.
	tickLoad map[uint64]int
}

// barrierState is what the barrier holds from one tick to the next, a plain value: a new run
// starts it over (reset) and a replay copy takes it whole (clone), and neither its wiring,
// its lock nor a tick's scratch, which stand beside it.
type barrierState struct {
	crossings []event.ScheduledWireFrame
	// scheduled holds artifacts not yet admitted, applied (below) the admitted ones:
	// admissibleFromSource runs as each applies, so code acting on what is scheduled
	// checks admission itself (crossedRoster). Each source's stand in the order it made
	// them, which is the order they apply in.
	scheduled      []barrierArtifact
	scheduledBytes int
	epochs         [participantSlots]window
	// rawEpochs dedupes the raw epochs this instance only passes on toward the
	// authority; the committed copy shares their key and must still be admitted.
	// seqs takes each source's crossing sequences once, whatever epoch carries
	// them; ownCommitted is the own epochs returned committed, for the handoff.
	rawEpochs       [participantSlots]window
	seqs            [participantSlots]window
	ownCommitted    window
	productionEpoch uint64
	crossSeq        uint64
	// appliedCrossSeq is the contiguous source-local sequence through which every
	// ordinary local crossing has completed dispatch, or an install discarded as
	// held by the world it wrote. Barrier-bound sequences are closed when scheduled
	// because snapshots classify those by their agreed ApplyTick. appliedAhead holds
	// completions that raced an earlier publisher; a capture exposes the prefix.
	appliedCrossSeq uint64
	appliedAhead    map[uint64]struct{}
	localSource     uint32
	delayTicks      uint64

	// lastApplyTick is the newest apply tick this source has assigned, held until the
	// production epoch catches it: a shrinking lead would otherwise number the next
	// artifact below one already scheduled, and a receiver orders by (ApplyTick,
	// Source, Seq), so two of its crossings would arrive in the other order.
	// lastApplyCount is how many it has assigned that tick, of its share of one.
	lastApplyTick  uint64
	lastApplyCount int
	encodeErr      int64

	// appliedPeerSeq is each remote source's highest applied sequence. Unlike the
	// local contiguous prefix, a remote fence advances past refused frames because
	// they will not arrive again; relay reordering is repaired by correction.
	appliedPeerSeq [participantSlots]uint64

	// snapshotFloor and snapshotFences are the tick and fences the last installed
	// capture was read at, which a projection may have carried the world past.
	// Barrier-bound membership uses ApplyTick; ordinary crossings use source
	// sequence because the authority may have applied them late.
	snapshotFloor     uint64
	snapshotAuthority uint32
	snapshotFences    link.CrossingFences

	arriveAt   uint64 // the tick this run's own arrival applies at, once it is scheduled
	placeAt    uint64 // the tick the last change to its own place applies at, that arrival or a departure
	settleOwed uint64 // own placements dropped with no install to report them, which the next settles

	// suffix retains ordinary crossings for projection; barrier-bound artifacts
	// are retained in applied instead. lostSeq marks the newest evicted sequence:
	// a suffix with a gap beyond the correction fence must never be replayed.
	suffix        []localCrossing
	suffixBytes   int
	lostSeq       uint64
	suffixDropped int64

	// applied is the bounded set of peer and barrier-bound artifacts this instance
	// has applied that a correction may still predate. The suffix above answers
	// "what did this participant do that the authority has not described yet"; this
	// answers it for everything else this instance applied, which nothing replays.
	// retained counts what it ever took, which numbers each (barrierArtifact.nth).
	applied  []barrierArtifact
	retained uint64

	// places is, per participant, what each roster change here and each world installed said
	// of its place, which a world past the next change no longer shows (passLocked).
	places [participantSlots]placeRecord
}

// reset starts the barrier over for a new run, whose crossings and epochs count from one
// again: a record kept from the last would compare wrong against a fence of this one, in
// both directions. What stands is named, and the rest starts from zero. Reports the epoch the
// last run ended in, still open here.
func (s *barrier) reset() (ended uint64) {
	s.barrierActive.Store(false)
	s.mu.Lock()
	defer s.mu.Unlock()
	ended = s.productionEpoch
	for i := range s.places { // who holds whom stands; the ticks are the last game's
		s.places[i].left, s.places[i].back = 0, 0
	}
	s.barrierState = barrierState{
		crossings: s.crossings[:0], scheduled: s.scheduled[:0], applied: s.applied[:0], suffix: s.suffix[:0],
		appliedAhead: make(map[uint64]struct{}),
		retained:     s.retained,
		places:       s.places,
		delayTicks:   parameter.NetworkBarrierDelayTicks,
		// A run's first tick is 1. A reset's settle re-based the tick counter ahead of this,
		// and the epoch held the replaced run's count until here.
		productionEpoch: 1,
	}
	s.readSessionLocked()
	s.settling = s.settling[:0]
	return ended
}

// copyOut and copyIn are the barrier's part of a replay copy (networkState).
func (s *barrier) copyOut() (held barrierState, active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.barrierState.clone(), s.barrierActive.Load()
}

func (s *barrier) copyIn(held barrierState, active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.barrierState = held.clone()
	s.barrierActive.Store(active)
}

// refresh re-reads who this instance is and the lead it stamps by, and says whether the
// barrier owns what is crossed from here on.
func (s *barrier) refresh(active bool) {
	s.mu.Lock()
	s.readSessionLocked()
	s.mu.Unlock()
	s.barrierActive.Store(active)
}

// readSessionLocked reads this instance's identity off the latched session, and the lead off
// the resource, where there is one. Caller holds s.mu.
func (s *barrier) readSessionLocked() {
	s.localSource = s.world.Session().Participant
	if r := s.world.Resources.Network; r != nil {
		s.delayTicks = r.BarrierDelayTicks
	}
}

// setDelay installs the lead own crossings are stamped by, and reports it in force already.
func (s *barrier) setDelay(ticks uint64) (same bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	same, s.delayTicks = s.delayTicks == ticks, ticks
	return same
}

// clone is c with storage of its own.
func (c barrierState) clone() barrierState {
	c.crossings, c.scheduled, c.applied = slices.Clone(c.crossings), slices.Clone(c.scheduled), slices.Clone(c.applied)
	c.suffix, c.snapshotFences = slices.Clone(c.suffix), slices.Clone(c.snapshotFences)
	c.appliedAhead = maps.Clone(c.appliedAhead)
	return c
}

// localCrossing retains the wire representation so projection, authority
// application and journaling use identical payloads and apply ticks.
type localCrossing struct {
	frame event.ScheduledWireFrame

	// produced is the tick this instance published the artifact on, or again at a
	// handoff: the epoch it belongs to, not the tick the session applies it at. The
	// frame's source-local sequence, compared against the capture's fence for this
	// source, decides whether a particular correction already contains it.
	produced uint64
	// committed is barrierArtifact's, zero until that epoch comes back.
	committed uint64
	origin    event.Origin
	bytes     int
}

// window admits each of a source's epochs or crossing sequences once, within the
// width its caller names. A bitmap preserves out-of-order arrivals over unequal mesh
// paths; a single high-water mark would silently discard them as duplicates.
type window struct {
	high uint64                                       // newest admitted; zero means nothing yet
	seen [parameter.NetworkSequenceWindow / 64]uint64 // bit i set: high-1-i was admitted
}

// admit reports whether n is new within width of the newest and records it. Zero
// is neither a production epoch nor a sequence, so it is refused rather than
// treated as "nothing seen yet".
func (w *window) admit(n, width uint64) bool {
	switch {
	case n == 0:
		return false
	case w.high == 0:
		w.high = n
		return true
	case n > w.high:
		// The old high joins the backlog, shifted by the gap it now sits behind.
		shift := n - w.high
		w.shift(shift)
		w.high = n
		if i, bit, ok := w.bit(n-shift, uint64(len(w.seen))*64); ok {
			w.seen[i] |= bit
		}
		return true
	case n == w.high:
		return false
	}
	i, bit, ok := w.bit(n, width)
	if !ok || w.seen[i]&bit != 0 {
		return false
	}
	w.seen[i] |= bit
	return true
}

// shift moves the backlog by further behind the newest.
func (w *window) shift(by uint64) {
	if by >= uint64(len(w.seen))*64 {
		w.seen = [len(w.seen)]uint64{}
		return
	}
	words, bits := int(by/64), by%64
	for i := len(w.seen) - 1; i >= 0; i-- {
		var v uint64
		if j := i - words; j >= 0 {
			v = w.seen[j] << bits
			if bits != 0 && j > 0 {
				v |= w.seen[j-1] >> (64 - bits)
			}
		}
		w.seen[i] = v
	}
}

// bit locates n in the backlog: its word and bit, if it is within width.
func (w *window) bit(n, width uint64) (int, uint64, bool) {
	behind := w.high - n
	if behind == 0 || behind > width {
		return 0, 0, false
	}
	return int((behind - 1) / 64), 1 << ((behind - 1) % 64), true
}

// has reports whether n was admitted, without admitting it.
func (w *window) has(n, width uint64) bool {
	switch {
	case n == 0 || w.high == 0 || n > w.high:
		return false
	case n == w.high:
		return true
	}
	i, bit, ok := w.bit(n, width)
	return ok && w.seen[i]&bit != 0
}

// newest reports the highest number admitted: how far a peer's production has come.
func (w *window) newest() uint64 { return w.high }

// settlingDefeat is a defeat held until settleAt, the apply tick of the newest
// crossing its owner had made when the defeat's tick closed; zero until then.
type settlingDefeat struct {
	ev       event.GameEvent
	entity   core.Entity
	settleAt uint64
}

// placeRecord is whose seat a participant is, zero for nobody's, whose it was where a world gave
// the identity to another first, and whether it is gone, or has yet to come in: its next arrival
// starts its windows over. left is the tick of the last departure here, applied or carried past
// by a world, and back of the last arrival a world carried this instance past, zero for none of
// this game and term: a copy that comes behind is held to them (passedLocked).
type placeRecord struct {
	holder, was uint32
	parted      bool
	left, back  uint64
}

// barrierArtifact is one encoded local or peer crossing waiting for its apply tick,
// and the epoch its source produced it in.
type barrierArtifact struct {
	frame     event.WireFrame
	applyTick uint64
	produced  uint64
	source    uint32
	origin    event.Origin
	// void marks a crossing the authority refused as too late: it applies nothing
	// and only closes its source's fence, so its producer stops replaying it.
	void bool
	// authored marks a frame its source sent while it held the authority, which a
	// roster artifact keeps across a handoff that lands before its apply tick.
	authored bool
	// committed is the tick its authority committed it for, as the copy says or an own one's
	// epoch comes back with; zero while that is yet to be. A change of its source's place
	// parts by it what came before from what a run heard again, or the next, crossed since.
	committed uint64
	// nth is its place among all ever retained, from one: what one feed of a projection
	// ends at, and the next goes on past.
	nth uint64
}

// frameBytes is what one artifact costs a bounded buffer: its payload, the only
// part of it that grows. The schedule and the replay suffix measure the same thing
// the same way, so their two ceilings stay comparable rather than drifting into
// two ideas of a frame's size.
func frameBytes(f event.WireFrame) int { return len(f.Payload) }

// participantID is this instance's canonical identity in the session.
func (s *barrier) participantID() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localSource
}

// barrierDelayTicks returns this instance's own lead.
func (s *barrier) barrierDelayTicks() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.delayTicks
}

// arrivalScheduled reports that the last roster change scheduled for participant is
// its arrival, and that arrival: a link it loses from here on is a departure of its
// own, from the slot it arrives in while its cursor is still to make.
func (s *barrier) arrivalScheduled(participant uint32) (arrival scheduledChange, last bool) {
	s.eachRosterScheduled(func(c scheduledChange) {
		if c.participant == participant {
			arrival, last = c, c.arrives
		}
	})
	return arrival, last
}

// Departing is each participant whose last roster change scheduled here is a
// departure that keeps its place: away already to a door that takes its key back,
// since a held session reaches no tick to apply it at. One a dismissal is scheduled
// for is not coming back. Caller MUST hold updateMutex.
func (s *barrier) Departing() (out []uint32) {
	var dismissed []uint32
	s.eachRosterScheduled(func(c scheduledChange) {
		out = slices.DeleteFunc(out, func(was uint32) bool { return was == c.participant })
		switch {
		case c.dismissed:
			dismissed = append(dismissed, c.participant)
		case !c.arrives && !slices.Contains(dismissed, c.participant):
			out = append(out, c.participant)
		}
	})
	return out
}

// Arriving is each arrival scheduled here, in the order they crossed. Caller MUST hold
// updateMutex.
func (s *barrier) Arriving() (out []event.ParticipantJoinedPayload) {
	s.eachRosterScheduled(func(c scheduledChange) {
		if c.arrival != nil {
			out = append(out, *c.arrival)
		}
	})
	return out
}

// scheduledChange is one roster change the barrier holds: an arrival, into a slot and
// another's seat where it has a holder, or a departure, and whether that dismisses.
type scheduledChange struct {
	participant, holder uint32
	slot                uint8
	arrives, dismissed  bool
	arrival             *event.ParticipantJoinedPayload // nil for a departure
}

// eachRosterScheduled visits, in the order they crossed, the roster changes this
// barrier holds for a later tick: the authority's alone.
func (s *barrier) eachRosterScheduled(visit func(scheduledChange)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.scheduled {
		if a.void || !s.crossedRoster(a) {
			continue
		}
		switch v, _ := a.frame.Decode(); p := v.(type) {
		case *event.ParticipantJoinedPayload:
			visit(scheduledChange{participant: p.Participant, holder: p.Holder, slot: p.Slot, arrives: true, arrival: p})
		case *event.ParticipantDepartedPayload:
			visit(scheduledChange{participant: p.Participant, slot: p.Slot, dismissed: p.Dismissed})
		}
	}
}

// eachRosterHeld visits every roster change the barrier still holds, those applied here ahead
// of those scheduled.
func (s *barrier) eachRosterHeld(visit func(change any, applied bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, kept := range [][]barrierArtifact{s.applied, s.scheduled} {
		for _, a := range kept {
			if s.crossedRoster(a) {
				change, _ := a.frame.Decode()
				visit(change, i == 0)
			}
		}
	}
}

// crossedRoster reports a roster change, of the authority's alone.
func (s *barrier) crossedRoster(a barrierArtifact) bool {
	et := a.frame.Event
	return (et == event.EventParticipantDeparted || et == event.EventParticipantJoined) &&
		s.admissibleFromSource(et, a.frame.Domain, nil, a.source, a.authored)
}

// numberOnLocked has a superseding run number on from the one it replaced, whose fence a
// capture read before now still names. Caller holds s.mu, its own identity in range.
func (s *barrier) numberOnLocked() {
	if s.superseding() {
		s.crossSeq = max(s.crossSeq, s.seqs[s.localSource].newest(), s.snapshotFences.Seq(link.PeerID(s.localSource)))
		s.appliedCrossSeq = max(s.appliedCrossSeq, s.crossSeq)
	}
}

// startOverLocked starts a participant's windows over for the run its arrival, due at tick
// at, brings: one that numbers from one, where the last may have left them ahead of the
// session. What waits here committed past that tick is that run's, and is admitted again, or
// a second path's copy would be scheduled twice; what a run heard again had committed ahead
// of it stays scheduled under numbers the next may use. Caller holds s.mu.
func (s *barrier) startOverLocked(id uint32, at uint64) {
	if id == s.localSource {
		s.numberOnLocked()
	}
	s.epochs[id], s.rawEpochs[id], s.seqs[id], s.appliedPeerSeq[id] = window{}, window{}, window{}, 0
	for _, a := range s.scheduled {
		if a.source == id && a.committed > at {
			s.epochs[id].admit(a.produced, parameter.NetworkEpochWindow)
			s.seqs[id].admit(a.frame.Seq, parameter.NetworkSequenceWindow)
		}
	}
	s.unretainLocked(id)
}

// arrive takes participant id's arrival applying here at tick at, into a seat holder holds
// where it names one. The windows of one gone from here, parted or this instance itself
// start over for the run it brings.
func (s *barrier) arrive(id, holder uint32, at uint64, gone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := &s.places[id]
	if gone || p.parted || id == s.localSource {
		if s.startOverLocked(id, at); id != s.localSource { // one of its own numbers on
			s.dropFencesLocked(func(source uint32) bool { return source == id })
		}
	}
	p.holder, p.was, p.parted = holder, 0, false
}

// unsentLocked reports an own crossing no epoch has carried yet. Caller holds s.mu.
func (s *barrier) unsentLocked(seq uint64) bool {
	return slices.ContainsFunc(s.crossings, func(f event.ScheduledWireFrame) bool { return f.Frame.Seq == seq })
}

// unretainLocked keeps of a participant's ordinary crossings those still to apply, or to be
// sent, alone: every instance starts its fence over as its arrival applies, so a capture
// read from there on holds what applied and names no fence for it, and a projection would
// apply it again. Caller holds s.mu.
func (s *barrier) unretainLocked(participant uint32) {
	s.applied = slices.DeleteFunc(s.applied, func(a barrierArtifact) bool {
		return a.source == participant && !barrierBound(a.frame.Event)
	})
	if participant != s.localSource {
		return
	}
	s.suffixBytes, s.lostSeq = 0, 0
	s.suffix = slices.DeleteFunc(s.suffix, func(rec localCrossing) bool {
		if !s.unsentLocked(rec.frame.Frame.Seq) && !slices.ContainsFunc(s.scheduled, func(a barrierArtifact) bool {
			return a.source == participant && a.frame.Seq == rec.frame.Frame.Seq
		}) {
			return true
		}
		s.suffixBytes += rec.bytes
		return false
	})
}

// dropFencesLocked drops what the last capture named of the sources gone names, whose next
// crossings number from one or were made since. Caller holds s.mu.
func (s *barrier) dropFencesLocked(gone func(uint32) bool) {
	// The list is shared with the capture header
	s.snapshotFences = slices.DeleteFunc(slices.Clone(s.snapshotFences), func(f link.CrossingFence) bool { return gone(uint32(f.Source)) })
}

// departLocked is a participant's departure at tick at, where it applies and where a world is
// past it: its ordinary crossings its authority had committed by then go, scheduled or
// retained, and its sequences and fence start over. What a run heard again crossed since
// stays, as does an own one yet to be committed, or one a projection is fed, which applied on
// its run. Reports the own placements in flight among what went. Caller holds s.mu.
func (s *barrier) departLocked(id uint32, at uint64) (settled uint64) {
	if id == s.localSource {
		s.numberOnLocked()
	}
	s.places[id].parted, s.places[id].left = true, max(s.places[id].left, at)
	s.seqs[id], s.appliedPeerSeq[id] = window{}, 0
	for _, kept := range [][]barrierArtifact{s.applied, s.scheduled} {
		for _, a := range kept {
			if a.source == id && a.committed > at {
				s.seqs[id].admit(a.frame.Seq, parameter.NetworkSequenceWindow)
			}
		}
	}
	gone := func(a barrierArtifact) bool { return a.committed <= at }
	s.applied = slices.DeleteFunc(s.applied, func(a barrierArtifact) bool {
		return a.source == id && a.committed != 0 && !barrierBound(a.frame.Event) && gone(a)
	})
	return s.dropPassedLocked(id, gone)
}

// depart takes participant id's departure applying here at tick at, whose own placements in
// flight the next install reports.
func (s *barrier) depart(id uint32, at uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settleOwed += s.departLocked(id, at)
	s.dropFencesLocked(func(source uint32) bool { return source == id })
}

// passLocked takes a roster change the world installed holds, which never applies here, as an
// instance it applies on does: refused off anyone but the authority, a departure drops the
// crossings of its participant and of each seat it held, and an arrival starts over the slot's
// syncs and the windows of one that was gone, whose crossings due by then applied ahead of it.
// Reports the own placements among what went; open starts over the slot's. Caller holds s.mu.
func (s *barrier) passLocked(a barrierArtifact, open func(slot uint8, at uint64)) (settled uint64) {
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
			open(p.Slot, a.applyTick)
		}
	}
	return settled
}

// dropPassedLocked drops the scheduled ordinary crossings of a participant that gone names of
// those its authority has committed, an own one's fence closed over it and none kept for a
// projection. Reports the own placements in flight among them. Caller holds s.mu.
func (s *barrier) dropPassedLocked(id uint32, gone func(barrierArtifact) bool) (settled uint64) {
	own := id == s.localSource && !s.superseding()
	s.scheduled = slices.DeleteFunc(s.scheduled, func(a barrierArtifact) bool {
		if a.source != id || a.committed == 0 || barrierBound(a.frame.Event) || !gone(a) {
			return false
		}
		s.scheduledBytes -= frameBytes(a.frame)
		if own {
			s.closeAppliedCrossingLocked(a.frame.Seq) // it never dispatches, and its sequence goes on
			s.suffix = slices.DeleteFunc(s.suffix, func(rec localCrossing) bool {
				if rec.frame.Frame.Seq != a.frame.Seq {
					return false
				}
				s.suffixBytes -= rec.bytes
				return true
			})
			if a.frame.Event == event.EventCursorMoveRequest {
				settled++
			}
		}
		return true
	})
	return settled
}

// forgetLocked clears the sources gone names and drops the artifacts drop names,
// scheduled or retained, whenever they were committed. Caller holds s.mu.
func (s *barrier) forgetLocked(gone func(uint32) bool, drop func(barrierArtifact) bool) {
	for id := uint32(1); id < participantSlots; id++ {
		if gone(id) {
			s.appliedPeerSeq[id], s.seqs[id] = 0, window{}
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

// ForgetSuperseded drops all that the run this one took its place back from crossed,
// whose departure this one no longer waits for. Caller MUST hold updateMutex.
func (s *barrier) ForgetSuperseded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.numberOnLocked()
	s.forgetLocked(func(source uint32) bool { return source == s.localSource }, func(a barrierArtifact) bool {
		return a.source == s.localSource && !barrierBound(a.frame.Event)
	})
}

// leave is LeaveSession's part here: what its others sent, and every roster change.
func (s *barrier) leave() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetLocked(func(source uint32) bool { return source != s.localSource }, func(a barrierArtifact) bool {
		et := a.frame.Event
		return a.source != s.localSource || et == event.EventParticipantJoined || et == event.EventParticipantDeparted
	})
	s.places = [participantSlots]placeRecord{}
	s.settleOwed = 0 // what the next session's own first world did not settle already
}

// passedLocked reports a committed crossing that comes behind its source's departure, or a
// world past its arrival, which every instance dropped at the one or applied ahead of the
// other. Caller holds s.mu.
func (s *barrier) passedLocked(a barrierArtifact) bool {
	p := &s.places[a.source]
	return !barrierBound(a.frame.Event) && (a.committed <= p.left || p.back != 0 && max(a.applyTick, a.committed) <= p.back)
}

// admitRaw reports the first copy of a raw epoch only passed on here.
func (s *barrier) admitRaw(source uint32, produced uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rawEpochs[source].admit(produced, parameter.NetworkEpochWindow)
}

// taken reports an epoch this instance has had already: passed on raw, come back to it as
// its own, or admitted.
func (s *barrier) taken(source uint32, produced uint64, passed bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case passed:
		return s.rawEpochs[source].has(produced, parameter.NetworkEpochWindow)
	case source == s.localSource && !s.superseding():
		return s.ownCommitted.has(produced, parameter.NetworkSequenceWindow)
	}
	return s.epochs[source].has(produced, parameter.NetworkEpochWindow)
}

// admit takes an epoch onto the schedule, once: a crossing applies at the tick it was
// committed for, and a guest's at the one a committing authority gives it. What is refused is
// counted here, and blanked in batch where it is not to go on. Reports the first copy, and
// how much of it the world installed holds.
func (s *barrier) admit(batch event.WireBatch, committing bool, open func(slot uint8, at uint64)) (fresh bool, installed int) {
	horizon := s.localTick() + parameter.NetworkApplyWindowTicks
	next := s.localTick() + 1 // the tick a committing authority applies a late crossing at
	s.mu.Lock()
	if !s.epochs[batch.Source].admit(batch.ProducedTick, parameter.NetworkEpochWindow) {
		s.mu.Unlock()
		s.statDuplicates.Add(1)
		return false, 0
	}
	superseded, refused, overflowed, late, void, repeated := 0, 0, 0, 0, 0, 0
	sourceFence := s.snapshotFences.Seq(link.PeerID(batch.Source))
	held, heldBytes, arrivedLate := 0, 0, false
	clear(s.tickLoad)
	for _, a := range s.scheduled {
		if a.source != batch.Source {
			continue
		}
		held, heldBytes = held+1, heldBytes+frameBytes(a.frame)
		if committing && !a.void {
			s.tickLoad[a.applyTick]++
		}
	}
	for i := range batch.Frames {
		f := &batch.Frames[i]
		// A batch inside the window may still carry a frame outside it: the
		// apply tick is per frame and is not derived from the epoch's.
		if f.ApplyTick > horizon {
			refused++
			continue
		}
		a := barrierArtifact{
			frame: f.Frame, applyTick: f.ApplyTick, produced: batch.ProducedTick, source: batch.Source,
			origin: event.OriginNetwork, authored: batch.Source == s.authorityParticipant(),
			committed: batch.ProducedTick + uint64(batch.Age),
		}
		if !committing && s.passedLocked(a) {
			installed++ // its number stays free, as the change it is behind left it
			continue
		}
		// A sequence this instance took already is a copy whatever epoch
		// carries it: a resend after a handoff, or a second path. It leaves
		// the committed copy with the void frames.
		if f.Frame.Seq != 0 && !s.seqs[batch.Source].admit(f.Frame.Seq, parameter.NetworkSequenceWindow) {
			repeated++
			f.Frame.Event = event.EventNone
			continue
		}
		if committing {
			a.committed = next
			// Its own tick, or the authority's next when late, and from there the
			// first with room in its source's share: a source's crossings keep their
			// order, and no tick takes more of them than the event queue leaves room for.
			at := max(a.applyTick, next)
			for s.tickLoad[at] >= parameter.NetworkScheduledPerTick {
				at++
			}
			if at != a.applyTick {
				late++
				arrivedLate = arrivedLate || a.applyTick < next
				if at-a.applyTick > parameter.NetworkCommitLateTicks {
					a.void, f.Frame.Event = true, event.EventNone
					void++
				}
				a.applyTick, f.ApplyTick = at, at
			}
		}
		// The epoch is still admitted when its artifact is already in the
		// installed world, so relay and duplicate suppression stay coherent for
		// peers that did not install that capture.
		contained, bySequence := s.snapshotContainsLocked(a)
		if contained {
			installed++
			if bySequence {
				superseded++
			}
			if et := f.Frame.Event; et == event.EventParticipantDeparted || et == event.EventParticipantJoined {
				s.settleOwed += s.passLocked(a, open) // no capture goes in the journal with it
			}
			continue
		}
		n := frameBytes(a.frame)
		if held >= parameter.NetworkScheduledPerSource || heldBytes+n > parameter.NetworkScheduledBytes/parameter.MaxPlayers ||
			len(s.scheduled) >= parameter.NetworkScheduledMax || s.scheduledBytes+n > parameter.NetworkScheduledBytes {
			overflowed++
			if committing {
				f.Frame.Event = event.EventNone // refused here, so committed to nobody
			}
			continue
		}
		s.scheduled = append(s.scheduled, a)
		s.scheduledBytes += n
		held, heldBytes = held+1, heldBytes+n
		if committing && !a.void {
			s.tickLoad[a.applyTick]++
		}
	}
	s.mu.Unlock()
	if late > 0 {
		s.statCommitLate.Add(int64(late))
		s.statCommitVoid.Add(int64(void))
		// One per epoch that arrived late: a link is slow by how often its ticks
		// land late, not by how much its player did in each of them
		if r := s.world.Resources.Network; r != nil && arrivedLate {
			r.CommitLate[batch.Source].Add(1)
		}
	}
	if installed > 0 {
		s.statPreInstall.Add(int64(installed))
	}
	if refused > 0 {
		s.statRefusedTick.Add(int64(refused))
	}
	if repeated > 0 {
		s.statDuplicates.Add(int64(repeated))
	}
	if overflowed > 0 {
		s.statScheduleFull.Add(int64(overflowed))
		s.world.Log().Warn("net", "msg", "barrier schedule full",
			"source", batch.Source, "produced_tick", batch.ProducedTick,
			"dropped", overflowed, "held", held, "bytes", heldBytes)
	}
	if superseded > 0 {
		s.statSuperseded.Add(int64(superseded))
		if s.world.Log().On("converge", vlog.LevelDebug) {
			s.world.Log().Debug("converge", "msg", "snapshot refused crossings the installed world holds",
				"source", batch.Source, "produced_tick", batch.ProducedTick,
				"source_fence", sourceFence, "superseded", superseded)
		}
	}
	return true, installed
}

// takeDue takes off the schedule what is due by tick, in the order it applies, and names the
// source that is this instance. Of holds alone it takes those their host has yet to produce
// past: one it has is over, and goes. The slice is good until the next call.
func (s *barrier) takeDue(tick uint64, holds bool) (due []barrierArtifact, local uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	due = s.due[:0]
	keep := s.scheduled[:0]
	held := 0
	for _, a := range s.scheduled {
		switch {
		case a.applyTick > tick || holds && a.frame.Event != event.EventGameHold:
			keep = append(keep, a)
			held += frameBytes(a.frame)
		case !holds || !s.holdEndedLocked(a):
			due = append(due, a)
		}
	}
	slices.SortFunc(due, applyOrder)
	if !holds {
		// A source's share of the tick, as the commit holds it to: what an instance
		// behind its session holds past it waits for the next tick, ahead of what is
		// not yet due, so each source's still stand in the order it made them.
		var landed [participantSlots]int
		var over []barrierArtifact
		n := 0
		for _, a := range due {
			if !a.void && int(a.source) >= 0 && int(a.source) < len(landed) {
				if landed[a.source] >= parameter.NetworkScheduledPerTick {
					over = append(over, a)
					held += frameBytes(a.frame)
					continue
				}
				landed[a.source]++
			}
			due[n] = a
			n++
		}
		due, keep = due[:n], slices.Insert(keep, 0, over...)
	}
	s.scheduled, s.scheduledBytes, s.due = keep, held, due[:0]
	return due, s.localSource
}

// noteOwnRoster keeps the tick this run's own arrival applies at: the last among the
// authority's frames with no departure of its identity behind it.
func (s *barrier) noteOwnRoster(frames []event.ScheduledWireFrame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range frames {
		if et := f.Frame.Event; et != event.EventParticipantJoined && et != event.EventParticipantDeparted {
			continue
		}
		switch v, _ := f.Frame.Decode(); p := v.(type) {
		case *event.ParticipantJoinedPayload:
			if p.Participant == s.localSource {
				s.arriveAt, s.placeAt = f.ApplyTick, f.ApplyTick
			}
		case *event.ParticipantDepartedPayload:
			if p.Participant == s.localSource {
				s.arriveAt, s.placeAt = 0, f.ApplyTick
			}
		}
	}
}

// arrivalInstalled reports a world installed at or past the tick this run's own arrival
// applies at.
func (s *barrier) arrivalInstalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.arriveAt != 0 && s.snapshotFloor >= s.arriveAt
}

// stampOwn encodes one own crossing into the open epoch and the schedule, at the apply tick
// this instance's lead gives it.
func (s *barrier) stampOwn(ev event.GameEvent) {
	s.mu.Lock()
	// Named before it is encoded, so this instance's own copy and every peer's
	// carry one identity: a payload whose shared outcome needs a value no receiver
	// can re-derive takes it from the artifact rather than from a stream position
	// the two consume at different ticks. The sequence is given back if the encode
	// fails: a number that is never dispatched would stall the applied prefix.
	s.crossSeq++
	event.StampCrossing(ev.Payload, s.localSource, s.crossSeq)
	frame, encErr := event.NewWireFrame(ev)
	if encErr != "" {
		s.crossSeq--
		s.encodeErr++
		s.mu.Unlock()
		event.ReleaseDeferredPayload(ev.Payload)
		return
	}
	frame.Seq = s.crossSeq
	applyTick := max(s.productionEpoch+s.delayTicks, s.lastApplyTick)
	if applyTick == s.lastApplyTick && s.lastApplyCount >= parameter.NetworkScheduledPerTick {
		applyTick++ // its share of that tick is stamped, and the commit would move it on
	}
	if applyTick != s.lastApplyTick {
		s.lastApplyTick, s.lastApplyCount = applyTick, 0
	}
	s.lastApplyCount++
	s.crossings = append(s.crossings, event.ScheduledWireFrame{Frame: frame, ApplyTick: applyTick})
	// Counted, never capped. The cap is on what a peer can make this instance hold;
	// this artifact is this instance's own and is in the epoch its peers are sent, so
	// refusing it here would be a divergence rather than a defense.
	s.scheduled = append(s.scheduled, barrierArtifact{
		frame: frame, applyTick: applyTick, produced: s.productionEpoch, source: s.localSource, origin: ev.Origin,
	})
	s.scheduledBytes += frameBytes(frame)
	if barrierBound(ev.Type) {
		// A barrier-bound sequence is contained by tick, never by its source's
		// fence. Close its position now so it cannot leave a permanent hole in the
		// ordinary sequence prefix; its effect remains classified by ApplyTick on
		// every instance.
		s.closeAppliedCrossingLocked(frame.Seq)
	} else {
		// Retained for the projection a correction runs, at the agreed tick.
		s.retainLocked(frame, s.productionEpoch, applyTick, ev.Origin)
	}
	s.mu.Unlock()
	event.ReleaseDeferredPayload(ev.Payload)
	s.statDeferred.Add(1)
}

// settles holds a defeat and drops a held one its undoing reaches first, reporting
// whether it took the event; an undoing with nothing held crosses as it is.
func (s *barrier) settles(ev event.GameEvent) bool {
	p, ok := ev.Payload.(*event.CursorDefeatStatePayload)
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.settling, func(d settlingDefeat) bool { return d.entity == p.Entity })
	switch {
	case p.Defeated && i < 0:
		s.settling = append(s.settling, settlingDefeat{ev: ev, entity: p.Entity})
		return true
	case !p.Defeated && i >= 0:
		event.ReleaseDeferredPayload(s.settling[i].ev.Payload)
		s.settling = slices.Delete(s.settling, i, i+1)
	case !p.Defeated:
		return false
	}
	event.ReleaseDeferredPayload(ev.Payload)
	return true
}

// settled takes each held defeat whose owner's crossings by the close of its tick have
// applied by completedTick, and with the barrier gone every one.
func (s *barrier) settled(completedTick uint64, active bool) (due []event.GameEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.settling[:0]
	for _, d := range s.settling {
		if d.settleAt == 0 {
			d.settleAt = s.lastApplyTick
		}
		if active && d.settleAt > completedTick {
			held = append(held, d)
			continue
		}
		due = append(due, d.ev)
	}
	s.settling = held
	return due
}

// closeEpoch freezes the open epoch under the producer lock, so concurrent crossings belong
// wholly to one marker, and opens the next. After an install moved it past completedTick, a
// sent epoch's frames would be discarded as duplicates, so they wait for the next unsent one;
// a returning run's wait for its authority, last heard at tick heard, to close the tick its
// place last changes at, or would be forgotten with what came before.
func (s *barrier) closeEpoch(completedTick uint64, active bool, heard uint64) (batch event.WireBatch, closed bool) {
	early := active && heard < s.placeAt && !s.isCoordinator()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.encodeErr != 0 {
		s.statDrop.Add(s.encodeErr)
		s.encodeErr = 0
	}
	if active && completedTick < s.productionEpoch {
		return batch, false
	}
	epoch := s.productionEpoch
	batch = event.WireBatch{Source: s.localSource, ProducedTick: epoch}
	s.productionEpoch = max(epoch, completedTick+1)
	if !early {
		batch.Frames, s.crossings = s.crossings, nil
		return batch, true
	}
	// The epoch each is to go out in, which says whether an authority returned it
	for i := range s.suffix {
		if rec := &s.suffix[i]; rec.produced == epoch {
			rec.produced = s.productionEpoch
		}
	}
	for i := range s.scheduled {
		if a := &s.scheduled[i]; a.source == s.localSource && a.produced == epoch {
			a.produced = s.productionEpoch
		}
	}
	return batch, true
}

// markCommitted marks an own epoch's artifacts as its committed copy came back, reporting
// whether that is the first, and whether this instance has closed the epoch at all.
func (s *barrier) markCommitted(batch event.WireBatch) (fresh, made bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	made = batch.ProducedTick < s.productionEpoch
	fresh = made && s.ownCommitted.admit(batch.ProducedTick, parameter.NetworkSequenceWindow)
	committed := batch.ProducedTick + uint64(batch.Age)
	for _, kept := range [][]barrierArtifact{s.scheduled, s.applied} {
		for i := range kept {
			if a := &kept[i]; fresh && a.source == batch.Source && a.produced == batch.ProducedTick {
				a.committed = committed
			}
		}
	}
	for i := range s.suffix {
		if rec := &s.suffix[i]; fresh && rec.produced == batch.ProducedTick {
			rec.committed = committed
		}
	}
	s.settleOwed += s.dropPassedLocked(batch.Source, s.passedLocked) // committed ahead of a departure since
	return fresh, made
}

// ResendUncommitted puts this instance's own retained crossings that no authority
// returned committed back into the open epoch, at a handoff: the authority they
// went to is gone and its successor never saw them. The successor commits them
// late and refuses by sequence what it already holds. A successor itself settles what the
// next install would have, by a record of that alone. Caller MUST hold updateMutex.
func (s *barrier) ResendUncommitted() {
	owed, hosts := uint64(0), s.isCoordinator()
	s.mu.Lock()
	if hosts {
		owed, s.settleOwed = s.settleOwed, 0
	}
	resent, dropped, bytes := 0, 0, 0
	for i := range s.suffix {
		rec := &s.suffix[i]
		if rec.produced >= s.productionEpoch || s.ownCommitted.has(rec.produced, parameter.NetworkSequenceWindow) {
			continue
		}
		if bytes += rec.bytes; bytes > link.MaxPayloadSize/2 {
			dropped++ // more than one frame carries; the next correction takes the rest back
			continue
		}
		rec.produced = s.productionEpoch
		s.crossings = append(s.crossings, rec.frame)
		resent++
	}
	for i := range s.places { // ticks of the authority that went, which the next may stand behind
		s.places[i].left, s.places[i].back = 0, 0
	}
	for i := range s.scheduled { // what waits here is of the epoch it goes out in, whose commit it takes
		if a := &s.scheduled[i]; a.source == s.localSource && s.unsentLocked(a.frame.Seq) {
			a.produced = s.productionEpoch
		}
	}
	s.mu.Unlock()
	if owed != 0 {
		s.world.Resources.Player.SettleHeld(owed)
		q := s.world.Resources.Event.Queue
		q.Journal().Settled(q.Stamp(), owed)
	}
	if dropped > 0 {
		s.statDrop.Add(int64(dropped))
	}
	if resent > 0 {
		s.world.Log().Info("session", "msg", "uncommitted crossings resent at handoff",
			"crossings", resent, "dropped", dropped)
	}
}

// CrossingApplied closes the source-local sequence of an ordinary crossing once
// its local copy has run through every handler. A correction capture reads only
// the contiguous prefix: a producer that assigned an earlier sequence but has
// not published it yet cannot make the capture claim that event's effect.
func (s *barrier) CrossingApplied(sequence uint64) {
	if sequence == 0 {
		return
	}
	s.mu.Lock()
	s.closeAppliedCrossingLocked(sequence)
	s.mu.Unlock()
}

// closeAppliedCrossingLocked advances the contiguous applied prefix, retaining
// completions that arrived ahead of a lower sequence until the gap closes.
// Caller MUST hold mu.
func (s *barrier) closeAppliedCrossingLocked(sequence uint64) {
	if sequence <= s.appliedCrossSeq {
		return
	}
	if sequence != s.appliedCrossSeq+1 {
		if s.appliedAhead == nil {
			s.appliedAhead = make(map[uint64]struct{})
		}
		s.appliedAhead[sequence] = struct{}{}
		return
	}
	s.appliedCrossSeq = sequence
	for {
		next := s.appliedCrossSeq + 1
		if _, ok := s.appliedAhead[next]; !ok {
			return
		}
		delete(s.appliedAhead, next)
		s.appliedCrossSeq = next
	}
}

// Remote fences use a maximum so a refused frame cannot stall replay forever.
// A lower frame overtaken across a relay is recovered by the next correction.
func (s *barrier) noteAppliedFrom(source uint32, seq uint64) {
	if seq == 0 || source == 0 || int(source) < 0 || int(source) >= len(s.appliedPeerSeq) {
		return
	}
	s.mu.Lock()
	if seq > s.appliedPeerSeq[source] {
		s.appliedPeerSeq[source] = seq
	}
	s.mu.Unlock()
}

// AppliedCrossingFences reads the local contiguous prefix and remote maxima
// under the world lock, so world changes and their containment evidence agree.
func (s *barrier) AppliedCrossingFences() link.CrossingFences {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(link.CrossingFences, 0, len(s.appliedPeerSeq))
	for source, seq := range s.appliedPeerSeq {
		if seq != 0 {
			out = append(out, link.CrossingFence{Source: link.PeerID(source), Seq: seq})
		}
	}
	if s.localSource != 0 && s.appliedCrossSeq != 0 {
		out = append(out, link.CrossingFence{
			Source: link.PeerID(s.localSource), Seq: s.appliedCrossSeq,
		})
	}
	return out.Normalize()
}

// barrierBound names the artifacts that apply at one agreed tick on every instance,
// the producer included: the ones deciding what the world *is* — roster, run, shared
// identity, a region's spawn progression, the defeat that rebuilds the map, the
// hold every clock stops at and the rate they run at — not what happens in a world
// both already hold, whose gap a correction repairs. See multi-player.md §3.1.
func barrierBound(et event.EventType) bool {
	switch et {
	case event.EventParticipantJoined, event.EventParticipantDeparted, event.EventWraithWaitRestart,
		event.EventGameResetRequest, event.EventSwarmSpawnRequest, event.EventQuasarSpawnRequest, event.EventBehaviorSpawnRequest,
		event.EventSpeciesLandRequest, event.EventDrainDefeated, event.EventCursorDefeatState,
		event.EventGameHold, event.EventGameSpeed:
		return true
	default:
		return false
	}
}

// retainLocked keeps an own crossing for projection. Ticks, from the one it is due at
// or went out again on, hold the suffix inside what a correction can rebase onto,
// records bound a fast producer and bytes a pathological payload. lostSeq refuses a
// suffix with a hole past the correction fence: that is a different history, not a
// shorter one. Caller holds mu.
func (s *barrier) retainLocked(frame event.WireFrame, produced, applyTick uint64, origin event.Origin) {
	rec := localCrossing{
		frame:    event.ScheduledWireFrame{Frame: frame, ApplyTick: applyTick},
		produced: produced,
		origin:   origin,
		bytes:    frameBytes(frame),
	}
	s.suffix = append(s.suffix, rec)
	s.suffixBytes += rec.bytes

	cut, bytes := 0, s.suffixBytes
	drop := func() { bytes -= s.suffix[cut].bytes; cut++ }
	for max(s.suffix[cut].produced, s.suffix[cut].frame.ApplyTick)+parameter.SnapshotReplayTicks < produced {
		drop()
	}
	for len(s.suffix)-cut > parameter.SnapshotReplayRecords {
		drop()
	}
	for bytes > parameter.SnapshotReplayBytes && len(s.suffix)-cut > 1 {
		drop()
	}
	if cut == 0 {
		return
	}
	for _, old := range s.suffix[:cut] {
		s.lostSeq = max(s.lostSeq, old.frame.Frame.Seq)
	}
	s.suffixDropped += int64(cut)
	s.suffix = append(s.suffix[:0], s.suffix[cut:]...)
	s.suffixBytes = bytes
}

// retainApplied keeps a tick's applied peer and barrier-bound artifacts, in apply
// order, so a projection over a capture that lacks one can re-apply it. Each source's
// are bounded as the local suffix is, by age, count and bytes, its oldest going first; a
// peer frame the next capture holds is pruned by its fence.
func (s *barrier) retainApplied(batch []barrierArtifact) {
	if len(batch) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range batch {
		s.retained++
		batch[i].nth = s.retained
	}
	s.applied = append(s.applied, batch...)
	newest := batch[len(batch)-1].applyTick
	var records, bytes [participantSlots]int
	first := len(s.applied) // what is kept gathers from the end, in its order
	for i := len(s.applied) - 1; i >= 0; i-- {
		a := &s.applied[i]
		records[a.source], bytes[a.source] = records[a.source]+1, bytes[a.source]+frameBytes(a.frame)
		if a.applyTick+parameter.SnapshotReplayTicks >= newest && records[a.source] <= parameter.SnapshotReplayRecords && bytes[a.source] <= parameter.SnapshotReplayBytes {
			if first--; first != i {
				s.applied[first] = *a
			}
		}
	}
	clear(s.applied[:first]) // cut off the front, the rest moving only as an append outgrows it
	s.applied = s.applied[first:]
}

// RetainedAfter returns the applied artifacts a capture at tick with these fences
// lacks, in session order: barrier-bound ones due after its tick, and peer frames
// past their source's fence. A projection re-applies each at its own tick, those past
// the last one an earlier selection for it reached, fed, alone.
func (s *barrier) RetainedAfter(tick uint64, fences link.CrossingFences, fed uint64) (frames []event.ScheduledWireFrame, sources []uint32, origins []event.Origin, last uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fences = s.standingLocked(tick, fences)
	for _, a := range s.applied {
		if held, _ := capturedBy(a, tick, fences); held || a.nth <= fed {
			continue
		}
		frames = append(frames, event.ScheduledWireFrame{Frame: a.frame, ApplyTick: a.applyTick})
		sources = append(sources, a.source)
		origins = append(origins, a.origin)
	}
	return frames, sources, origins, s.retained
}

// PendingAfter is what crossed to apply past tick, as the committed epochs it went out in,
// each with its age: a joiner given the world at that tick heard none of it. A relay that
// ran past it has some of it applied, which it retains as a projection needs it. An own
// crossing not yet sent, or whose committed copy is still to come, comes to the joiner so, and
// a void one applies nothing. Caller MUST hold updateMutex.
func (s *barrier) PendingAfter(tick uint64) []event.WireBatch {
	run, term, authority := s.localRun(), s.term(), s.authorityParticipant()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []event.WireBatch
	add := func(source uint32, produced, committed uint64, f event.ScheduledWireFrame) {
		if f.ApplyTick <= tick || source == s.localSource && produced >= s.productionEpoch || committed == 0 && source != authority {
			return
		}
		committed = cmp.Or(committed, produced) // the authority's own is committed as it is made
		i := slices.IndexFunc(out, func(b event.WireBatch) bool {
			return b.Source == source && b.ProducedTick == produced
		})
		if i < 0 {
			i = len(out)
			out = append(out, event.WireBatch{Run: run, Term: term, Authority: authority, ProducedTick: produced, Source: source, Committed: true,
				Age: int64(committed) - int64(produced)})
		}
		out[i].Frames = append(out[i].Frames, f)
	}
	for _, a := range s.applied {
		add(a.source, a.produced, a.committed, event.ScheduledWireFrame{Frame: a.frame, ApplyTick: a.applyTick})
	}
	own := make(map[uint64]bool) // still scheduled, which the suffix has too
	for _, a := range s.scheduled {
		if a.void {
			continue
		}
		add(a.source, a.produced, a.committed, event.ScheduledWireFrame{Frame: a.frame, ApplyTick: a.applyTick})
		if a.source == s.localSource {
			own[a.frame.Seq] = true
		}
	}
	for _, rec := range s.suffix {
		if !own[rec.frame.Frame.Seq] {
			add(s.localSource, rec.produced, rec.committed, rec.frame)
		}
	}
	return out
}

// AuthorityStandsAt reports an authority known to have closed no tick of this run past
// tick, as one that holds there has not. Caller MUST hold updateMutex.
func (s *barrier) AuthorityStandsAt(tick uint64) bool {
	return !s.isCoordinator() && s.authorityLast() <= tick
}

// capturedBy reports whether a capture read at tick with these fences holds a: a
// barrier-bound artifact by its apply tick, which is exact, any other by its
// source's fence. A source the capture names no fence for is kept: a duplicate is
// repaired by the next correction, a discarded action is not. bySequence reports a
// fence decided.
func capturedBy(a barrierArtifact, tick uint64, fences link.CrossingFences) (held, bySequence bool) {
	if barrierBound(a.frame.Event) {
		return a.applyTick <= tick, false
	}
	fence := fences.Seq(link.PeerID(a.source))
	held = fence != 0 && a.frame.Seq <= fence
	return held, held
}

// adopt is AdoptSnapshot's part here; open starts over the slot of an arrival it is past.
func (s *barrier) adopt(captured uint64, authority uint32, fences link.CrossingFences, open func(slot uint8, at uint64)) (settled uint64) {
	at := s.localTick()
	s.mu.Lock()
	defer s.mu.Unlock()
	fences = s.standingLocked(captured, fences)
	s.snapshotFloor = captured
	s.snapshotAuthority = authority
	s.snapshotFences = fences
	localFence := fences.Seq(link.PeerID(s.localSource))
	// A local crossing may have been accepted between the last tick close and this
	// install. One the captured world does not contain is still outstanding, and
	// dropping it would leave only a local replay for a later correction to erase
	// permanently — which is the whole failure this fence exists to prevent.
	pending := s.crossings[:0]
	pendingDropped := 0
	for _, f := range s.crossings {
		if f.Frame.Seq != 0 && f.Frame.Seq <= localFence {
			pendingDropped++
			s.closeAppliedCrossingLocked(f.Frame.Seq)
			continue
		}
		pending = append(pending, f)
	}
	s.crossings = pending
	if pendingDropped > 0 {
		s.statDrop.Add(int64(pendingDropped))
	}
	settled, s.settleOwed = s.settleOwed, 0
	keep := s.scheduled[:0]
	var past []barrierArtifact // the roster changes among it
	dropped, superseded := 0, 0
	held := 0
	for _, a := range s.scheduled {
		contained, bySequence := s.snapshotContainsLocked(a)
		if contained {
			dropped++
			if et := a.frame.Event; et == event.EventParticipantDeparted || et == event.EventParticipantJoined {
				past = append(past, a)
			}
			if bySequence {
				superseded++
			}
			if a.source == s.localSource {
				// The pruned copy never dispatches, and the world holds its effect:
				// the local fence closes over it here, or every later sequence
				// would wait behind it. An own placement lands in the installed
				// world rather than through CursorSystem, so its D-18 prediction
				// settles here too.
				s.closeAppliedCrossingLocked(a.frame.Seq)
				if a.frame.Event == event.EventCursorMoveRequest {
					settled++
				}
			}
			continue
		}
		keep = append(keep, a)
		held += frameBytes(a.frame)
	}
	s.scheduled = keep
	s.scheduledBytes = held
	slices.SortFunc(past, applyOrder) // two paths may bring a later one first
	for _, a := range past {
		settled += s.passLocked(a, open)
	}
	var stands [participantSlots]bool // whom that world has playing
	s.world.Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
		if id := c.PeerID; int(id) >= 0 && int(id) < len(s.places) {
			if q := &s.places[id]; q.holder != c.Holder {
				q.was, q.holder = q.holder, c.Holder
			}
			stands[id] = !s.world.Components.Wraith.HasEntity(e)
		}
		return true
	})
	for id := range s.places {
		s.places[id].parted = s.places[id].parted || !stands[id]
	}
	// The retained local suffix is pruned by this instance's own fence, never by
	// tick, for the same reason the schedule is: a record the captured world does not
	// contain is still this participant's action, whatever its apply tick says.
	pruned := s.suffix[:0]
	s.suffixBytes = 0
	for _, rec := range s.suffix {
		if rec.frame.Frame.Seq != 0 && rec.frame.Frame.Seq <= localFence {
			continue
		}
		pruned = append(pruned, rec)
		s.suffixBytes += rec.bytes
	}
	s.suffix = pruned
	// Retention keeps what the capture lacks, which every projection of a capture
	// read before it applies again: the world this one wrote holds it already.
	s.applied = slices.DeleteFunc(s.applied, func(a barrierArtifact) bool {
		in, _ := capturedBy(a, captured, fences)
		return in
	})
	// Production epochs are source-local replay keys, not captured world state.
	// Moving this high-water mark backwards makes the receiver discard a genuinely
	// new batch as a duplicate. A forward install can skip empty unsent epochs, but
	// an epoch holding a pending crossing must retain its original key and deadline;
	// closeEpoch closes it once, then catches the high-water mark up to the world.
	if len(s.crossings) == 0 {
		s.productionEpoch = max(s.productionEpoch, at+1)
	}
	s.readSessionLocked()
	if dropped > 0 {
		s.statPreInstall.Add(int64(dropped))
	}
	if superseded > 0 {
		s.statSuperseded.Add(int64(superseded))
	}
	if dropped > 0 || pendingDropped > 0 {
		if s.world.Log().On("converge", vlog.LevelDebug) {
			s.world.Log().Debug("converge", "msg", "snapshot pruned crossings",
				"captured", captured, "tick", at, "authority", authority, "local_fence", localFence,
				"fences", len(fences), "scheduled", dropped, "sequence_superseded", superseded,
				"pending_local", pendingDropped)
		}
	}
	return settled
}

// standingLocked is the fences of a capture read at tick, less each peer's that departed here
// past it: what that one counted, which went as it left, says nothing of who has its identity
// since. Caller holds s.mu.
func (s *barrier) standingLocked(tick uint64, fences link.CrossingFences) link.CrossingFences {
	return slices.DeleteFunc(slices.Clone(fences), func(f link.CrossingFence) bool {
		id := uint32(f.Source)
		return id != s.localSource && int(id) >= 0 && int(id) < len(s.places) && s.places[id].left > tick
	})
}

// ScheduleReplay puts artifacts another instance retained on this barrier's
// schedule, for a projection world to apply at their ticks. One due at or before
// the next tick applies then: a record the capture missed because it reached the
// authority late is re-applied late, exactly as the authority did. fresh begins a
// projection: what the last left here, past its share of a tick, is not this one's.
func (s *barrier) ScheduleReplay(fresh bool, frames []event.ScheduledWireFrame, sources []uint32, origins []event.Origin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fresh {
		s.scheduled, s.scheduledBytes = s.scheduled[:0], 0
	}
	for i, f := range frames {
		a := barrierArtifact{frame: f.Frame, applyTick: f.ApplyTick, source: sources[i], origin: origins[i]}
		if crossingRules[f.Frame.Event].holds != nil || barrierBound(f.Frame.Event) {
			a.origin = event.OriginNetwork // or an own one's handler takes it for one nobody crossed (holdsYet)
		}
		s.scheduled = append(s.scheduled, a)
		s.scheduledBytes += frameBytes(f.Frame)
	}
}

// LocalReplaySuffix selects ordinary crossings by the capture's source fence,
// not its tick: a late crossing can be absent from a newer capture. If retention lost
// a needed record, refuse the whole suffix. fed is what an earlier selection for the
// same projection took.
func (s *barrier) LocalReplaySuffix(fence uint64, fed ...event.ScheduledWireFrame) ([]event.ScheduledWireFrame, []event.Origin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A record whose scheduled copy has not applied yet is not missing from the
	// world, it is pending in it; the schedule applies it at its tick.
	skip, held := make(map[uint64]struct{}, len(s.scheduled)+len(fed)), fence
	for _, a := range s.scheduled {
		if a.source == s.localSource {
			skip[a.frame.Seq] = struct{}{}
		}
	}
	for _, f := range fed {
		skip[f.Frame.Seq], held = struct{}{}, max(held, f.Frame.Seq)
	}
	if s.lostSeq > held {
		return nil, nil, false
	}
	selected := make([]localCrossing, 0, len(s.suffix))
	for _, rec := range s.suffix {
		if rec.frame.Frame.Seq != 0 && rec.frame.Frame.Seq <= fence {
			continue
		}
		if _, ok := skip[rec.frame.Frame.Seq]; ok {
			continue
		}
		selected = append(selected, rec)
	}
	slices.SortStableFunc(selected, func(a, b localCrossing) int {
		if n := cmp.Compare(a.frame.ApplyTick, b.frame.ApplyTick); n != 0 {
			return n
		}
		return cmp.Compare(a.frame.Frame.Seq, b.frame.Frame.Seq)
	})
	frames := make([]event.ScheduledWireFrame, len(selected))
	origins := make([]event.Origin, len(selected))
	for i, rec := range selected {
		frames[i], origins[i] = rec.frame, rec.origin
	}
	return frames, origins, true
}

// ReplaySuffixSize is how many records this instance is currently retaining, and
// how many retention has dropped, for the replay telemetry.
func (s *barrier) ReplaySuffixSize() (retained int, dropped int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.suffix), s.suffixDropped
}

// snapshotContainsLocked is capturedBy against the capture last installed, for
// what is scheduled or arrives. Caller holds mu.
func (s *barrier) snapshotContainsLocked(a barrierArtifact) (contained, bySequence bool) {
	switch a.frame.Event {
	// No capture holds the clock, nor the reset that ends the run it was read in: a
	// rate or a reset still applies, and a hold lands (landLateHold) unless it has
	// ended.
	case event.EventGameSpeed, event.EventGameResetRequest:
		return false, false
	case event.EventGameHold:
		return a.applyTick <= s.snapshotFloor && s.holdEndedLocked(a), false
	}
	return capturedBy(a, s.snapshotFloor, s.snapshotFences)
}

// holdEndedLocked reports a hold its host has produced past, which only that hold's
// end lets it: a held host closes no epoch. Caller MUST hold mu.
func (s *barrier) holdEndedLocked(a barrierArtifact) bool {
	return s.epochs[a.source].newest() > a.applyTick
}

// NewestPeerEpoch is the highest production epoch any peer has been seen closing.
// Every tick closes one, empty or not, so it is the session's tick as far as this
// instance can observe it — which is what a freshly installed participant measures
// its own lag against.
func (s *barrier) NewestPeerEpoch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var newest uint64
	for source, w := range s.epochs {
		if uint32(source) == s.localSource {
			continue
		}
		if n := w.newest(); n > newest {
			newest = n
		}
	}
	return newest
}

// BarrierActive reports whether the barrier owns this run's crossings, as the last
// refresh of the link left it.
func (s *barrier) BarrierActive() bool { return s.barrierActive.Load() }

// putBack schedules a crossing of the authority's this instance never took, at the tick it
// is known to have applied by. It has no sequence: the one it crossed under is unknown.
func (s *barrier) putBack(et event.EventType, payload any, at uint64) {
	frame, encErr := event.NewWireFrame(event.GameEvent{Type: et, Payload: payload, Domain: core.DomainPlayer})
	if encErr != "" {
		return
	}
	authority := s.authorityParticipant()
	s.world.Log().Info("session", "msg", "lost crossing heard from the authority's header",
		"event", event.GetEventName(et), "apply_tick", at, "tick", s.localTick())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scheduled = append(s.scheduled, barrierArtifact{frame: frame, applyTick: at, produced: at,
		source: authority, origin: event.OriginNetwork, authored: true})
	s.scheduledBytes += frameBytes(frame)
}

// clockScheduled reports a hold scheduled for any tick, and a rate for one by tick.
func (s *barrier) clockScheduled(tick uint64) (hold, rate bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.scheduled {
		hold = hold || a.frame.Event == event.EventGameHold
		rate = rate || a.frame.Event == event.EventGameSpeed && a.applyTick <= tick
	}
	return hold, rate
}

// slowest is the least of the newest epochs of the others here marks, and how many of them
// sent any. A window keeps its source's last epoch, so one gone, whether its departure applied
// here or a capture held it, would read as a peer falling further behind.
func (s *barrier) slowest(here *[participantSlots]bool) (oldest uint64, seen int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for source := 1; source < len(s.epochs); source++ {
		newest := s.epochs[source].newest()
		if uint32(source) == s.localSource || newest == 0 || !here[source] {
			continue
		}
		if seen == 0 || newest < oldest {
			oldest = newest
		}
		seen++
	}
	return oldest, seen
}

// authorityLast is the last epoch of this run taken from the authority, zero for none: a
// held one closes none past the tick it holds at.
func (s *barrier) authorityLast() uint64 {
	authority := s.authorityParticipant()
	if int(authority) < 0 || int(authority) >= len(s.epochs) {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epochs[authority].newest()
}

// dismissalScheduled reports a departure dismissing this instance among the
// crossings waiting for their tick.
func (s *barrier) dismissalScheduled() bool {
	local := s.participantID()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.scheduled {
		if a.frame.Event != event.EventParticipantDeparted || a.void {
			continue
		}
		if v, err := a.frame.Decode(); err == nil {
			if p, ok := v.(*event.ParticipantDepartedPayload); ok && p.Participant == local && p.Dismissed {
				return true
			}
		}
	}
	return false
}

// Coordinator-only artifacts are accepted from the current authority, including
// a successor after handoff.
func (s *barrier) isCoordinator() bool {
	s.mu.Lock()
	local := s.localSource
	s.mu.Unlock()
	return local != 0 && local == s.authorityParticipant()
}

// Relays reports a participant whose raw artifacts this instance passed on toward
// the authority within the epoch window: one behind it, on a link of its own or of
// any relay behind it. Caller holds the world lock.
func (s *barrier) Relays(id uint32) bool {
	if id == 0 || int(id) < 0 || int(id) >= len(s.rawEpochs) {
		return false
	}
	s.mu.Lock()
	high := s.rawEpochs[id].high
	s.mu.Unlock()
	return high != 0 && s.localTick() <= high+parameter.NetworkEpochWindow
}

// unheard reports that no epoch of this instance's came back committed for longer than
// one may stand uncommitted.
func (s *barrier) unheard() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.productionEpoch > s.ownCommitted.newest()+parameter.NetworkCommitLateTicks
}

// applyOrder is the order artifacts apply in on every instance.
func applyOrder(a, b barrierArtifact) int {
	return cmp.Or(cmp.Compare(a.applyTick, b.applyTick), cmp.Compare(a.source, b.source), cmp.Compare(a.frame.Seq, b.frame.Seq))
}
