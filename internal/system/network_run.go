package system

import (
	"slices"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
)

// runEdge is what passes between one run and the next: what came ahead of this instance's
// reset, the authority's word that this run is over, and how far that one's clock is known to
// have come. The world lock guards it.
type runEdge struct {
	station
	barrier *barrier

	// ahead is the epochs and syncs of the run after this one that came before this
	// instance's own reset, kept for aheadRun in the order they came, from tick
	// aheadSince. aheadAt is the tick the authority's first one came at, zero with
	// none: its word that this run has ended, whatever became of the reset (leaveRun).
	ahead      []aheadMessage
	aheadRun   uint64
	aheadSince uint64
	aheadAt    uint64

	// What the authority's headers are held against (HearAuthority): startRun is the run one
	// named as waiting for its host's start, zero for none, rateAt the tick the last rate
	// to apply here crossed for, and ended the last tick known of an earlier run than this one,
	// the one it left as it entered this.
	startRun uint64
	rateAt   uint64
	ended    event.Stamp

	// authorityTick is the newest tick of this run the authority is known to have
	// closed, by its epochs, and farTick what the last one past the apply window named;
	// see noteAuthorityTick.
	authorityTick, farTick uint64
}

// reset starts the edge over for a new run, the last one having ended in its epoch ended.
func (s *runEdge) reset(ended uint64) {
	run := s.localRun()
	s.aheadAt = 0 // the run before's: what waited for this one is taken at its first drain
	if s.startRun > run {
		s.aheadAt = 1 // a game on the way to the one that waits, which nothing says again
	}
	s.ended, s.rateAt = event.Stamp{Run: run - 1, Tick: ended}, 0
	s.authorityTick, s.farTick = 0, 0 // the chunk assembly orders by run: the new one's first world may be half here
}

// leave is LeaveSession's part here: no run of that session's is on its way any more.
func (s *runEdge) leave() { s.ahead, s.aheadAt, s.startRun = nil, 0, 0 }

// aheadMessage is one epoch or sync of the next run, as its link carried it.
type aheadMessage struct {
	from, source uint32
	kind         link.MessageType
	body         []byte
}

// otherRun takes a batch of another run than this instance's and reports whether it did. A
// reset applies at one agreed tick, so the next run's first epochs can come before a late
// one has landed: they are kept for it, each source's within its share of the schedule, so
// a link fills those of whom it speaks for alone. Any other run's is refused, as what a
// guest sent a round trip before the reset reaches its authority after, but its authority's
// of any later one ends this run too: one that missed games ends each in turn.
func (s *runEdge) otherRun(from uint32, kind link.MessageType, body []byte, batch event.WireBatch) bool {
	run := s.localRun()
	if batch.Run == run {
		return false
	}
	held, bytes := 0, len(body)
	for _, m := range s.ahead {
		if m.source == batch.Source {
			held, bytes = held+1, bytes+len(m.body)
		}
	}
	if batch.Run != run+1 || held >= parameter.NetworkScheduledPerSource || bytes > parameter.NetworkScheduledBytes/parameter.MaxPlayers {
		s.statRefusedTick.Add(int64(max(1, len(batch.Frames))))
	} else {
		if len(s.ahead) == 0 {
			s.aheadSince = s.localTick()
		}
		s.ahead = append(s.ahead, aheadMessage{from: from, source: batch.Source, kind: kind, body: slices.Clone(body)})
		s.aheadRun = batch.Run
	}
	if authority := s.authorityParticipant(); batch.Run > run && batch.Source == authority && s.barrier.participantID() != authority {
		s.runLeft()
	}
	return true
}

// runLeft takes the authority's word that a later run than this one is under way: this one
// ends by it (leaveRun), and a held instance goes on from it, as from any epoch its host
// produced past it.
func (s *runEdge) runLeft() {
	if s.aheadAt == 0 {
		s.aheadAt = max(1, s.localTick())
	}
	if r := s.world.Resources.Network; r != nil && r.OnAuthorityAhead != nil {
		r.OnAuthorityAhead()
	}
}

// takeKept takes what was kept for the run this instance has now entered, if any was.
func (s *runEdge) takeKept() (kept []aheadMessage) {
	if len(s.ahead) != 0 && s.localRun() >= s.aheadRun {
		kept, s.ahead, s.aheadAt = s.ahead, nil, 0
	}
	return kept
}

// expireAhead drops what waits for a reset that, this long after, would commit none of it.
func (s *runEdge) expireAhead(nextTick uint64) {
	if len(s.ahead) != 0 && nextTick > s.aheadSince+parameter.NetworkCommitLateTicks {
		s.statRefusedTick.Add(int64(len(s.ahead)))
		s.ahead, s.aheadAt = nil, 0
	}
}

// leaveRun ends a run its authority has left and reports whether it did. Only the
// authority ends one, and all it sent of this run came before its first batch of
// the next: a tick past that batch and past this run's last epoch, whatever would
// have ended the run here is lost, so it ends now, applying nothing more. The new game
// takes what was kept, waiting where its host's does, and its first correction the rest.
func (s *runEdge) leaveRun(nextTick uint64) bool {
	if s.aheadAt == 0 || nextTick <= s.aheadAt+1 {
		return false
	}
	last := s.barrier.authorityLast()
	if nextTick <= last+1 {
		return false
	}
	s.aheadAt = 0
	s.world.Log().Warn("session", "msg", "run ended on its authority's next", "tick", nextTick,
		"authority_last", last, "kept", len(s.ahead))
	s.world.Resources.Event.Queue.PushReady(event.GameEvent{
		Type: event.EventGameResetRequest, Payload: &event.GameResetPayload{Wait: s.startRun == s.localRun()+1},
		Origin: event.OriginNetwork, Domain: core.DomainPlayer,
	})
	return true
}

// hearRun takes what a header of the authority's says of another run than this one, and
// reports whether it did, and whether its authority plays on past where this one saw it end.
func (s *runEdge) hearRun(h snapshot.CaptureHeader) (other, parted bool) {
	switch run := s.localRun(); {
	case h.Run > run:
		if h.Start {
			s.startRun = h.Run
		}
		s.runLeft()
		return true, false
	case h.Run < run:
		// One reset ends a run everywhere at one tick, so an authority that ends it too closes
		// none past it; of a run this one did not see end, the first tick named stands for it
		if s.ended.Run != h.Run {
			s.ended = event.Stamp{Run: h.Run, Tick: h.Tick}
		}
		return true, h.Tick > s.ended.Tick+parameter.NetworkCommitLateTicks
	}
	return false, false
}

// hearClock puts back on the barrier, as the authority's own at the header's tick, a hold or
// a rate that is news here: a hold where none stands, is scheduled or was run past, a rate
// that is not played, nor crossed for since, nor scheduled by then. It reports a hold, which
// is still to land (landLateHold).
func (s *runEdge) hearClock(h snapshot.CaptureHeader, clock *engine.TimeControl) (hold bool) {
	held, rated := s.barrier.clockScheduled(h.Tick)
	hold = h.Held && !held && !clock.Held() && s.barrier.authorityLast() <= h.Tick
	if h.Rate != clock.Scale() && !rated && s.rateAt <= h.Tick {
		s.barrier.putBack(event.EventGameSpeed, &event.GameSpeedPayload{Num: h.Rate.Num, Den: h.Rate.Den}, h.Tick)
	}
	if hold {
		s.barrier.putBack(event.EventGameHold, nil, h.Tick)
	}
	return hold
}

// noteRate has a rate that applied here stand until a header of its tick or a later one says
// another.
func (s *runEdge) noteRate(at uint64) { s.rateAt = max(s.rateAt, at) }

// noteAuthorityTick takes what an epoch of the authority's says of its clock. One past
// the apply window is refused, and one alone could name any tick, so it is believed once
// another stands within a window of it: a run that stopped hears how far behind it is,
// whatever it missed, and no single epoch past that window moves the horizon.
func (s *runEdge) noteAuthorityTick(produced uint64) {
	const window = parameter.NetworkApplyWindowTicks
	produced = min(produced, parameter.SnapshotTickMax)
	if produced > s.localTick()+window {
		far := s.farTick
		if s.farTick = produced; far == produced || max(far, produced)-min(far, produced) > window {
			return
		}
	}
	s.authorityTick = max(s.authorityTick, produced)
}

// authorityClosed is the newest tick of this run the authority is known to have closed.
func (s *runEdge) authorityClosed() uint64 { return s.authorityTick }

// Horizon is the last tick a correction or an index may describe here: the apply window
// past the newest the authority is known to have closed, or past this run's own clock,
// which a join sets ahead of any epoch it hears. Caller holds the world lock.
func (s *runEdge) Horizon() uint64 {
	return max(s.localTick(), s.authorityTick) + parameter.NetworkApplyWindowTicks
}
