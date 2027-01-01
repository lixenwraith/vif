package system

import (
	"slices"

	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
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

// Horizon is the last tick a correction or an index may describe here: the apply window
// past the newest the authority is known to have closed, or past this run's own clock,
// which a join sets ahead of any epoch it hears. Caller holds the world lock.
func (s *runEdge) Horizon() uint64 {
	return max(s.localTick(), s.authorityTick) + parameter.NetworkApplyWindowTicks
}
