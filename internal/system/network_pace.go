package system

import (
	"slices"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// pacer keeps a guest's clock by its authority's epochs, or a viewer's by its feed. The world
// lock guards it.
type pacer struct {
	station
	barrier *barrier
	paceState
}

// paceState is what the pacer holds, as barrierState is the barrier's.
type paceState struct {
	// paceSamples holds the newest arrival offsets of the authority's epochs, or on
	// a viewer the closed ticks it had in hand (paceViewer), and paceCount how many
	// are live; paceSettled is the first local tick sampled after the last step is
	// served. See observeAuthorityEpoch.
	paceSamples [parameter.NetworkPaceWindow]int64
	paceCount   int
	paceLatest  int64
	paceKnown   bool
	// paceStale is pacing's verdict that this instance is out of step: its last
	// decision stepped, or the latest arrival was late beyond the band.
	paceStale   bool
	paceSettled uint64
}

// reset has the clock of a new run read from nothing.
func (s *pacer) reset() { s.paceState = paceState{} }

// playoutLead reads the lead this instance stamps its crossings with, off the age at which
// the authority commits its epochs. The world lock guards it.
type playoutLead struct {
	station
	barrier *barrier
	leadState
}

// leadState is what the lead is read from, as barrierState is the barrier's.
type leadState struct {
	// pathAge is the age at which the authority committed the newest of this
	// instance's own epochs, pathEpoch which one, and pathWorst the worst age a copy
	// returned since the lead last read one; see noteOwnCommit.
	pathAge   int64
	pathWorst int64
	pathEpoch uint64

	// leadWindow holds the own lead's reading at each of the last
	// NetworkBarrierRenegotiateTicks ticks, leadCount how many have been read, and
	// leadPushed the change already pushed and not yet dispatched.
	leadWindow [parameter.NetworkBarrierRenegotiateTicks]uint64
	leadCount  uint64
	leadPushed uint64
}

// reset has the lead of a new run read from its own epochs: pathWorst waits for the next
// reading, which drops it.
func (s *playoutLead) reset() { s.pathAge, s.pathEpoch, s.leadCount, s.leadPushed = 0, 0, 0, 0 }

// paceViewer trims a viewer's tick interval by the closed ticks it has in hand. The
// least over a window is its slack against a record that comes late: it runs faster
// with more than FeedSlackTicks and slower with less, and a tick not closed waits.
func (s *pacer) paceViewer(f engine.FollowingPort) {
	r := s.world.Resources.Network
	if r == nil {
		return
	}
	window := s.paceSamples[:parameter.FeedPaceWindow]
	window[s.paceCount%len(window)] = int64(f.Backlog())
	s.paceCount++
	over := slices.Min(window[:min(s.paceCount, len(window))]) - parameter.FeedSlackTicks
	trim := -int32(max(min(over*parameter.FeedPaceGainPermille, parameter.FeedPacePermilleMax), -parameter.FeedPacePermilleMax))
	s.statPaceTrim.Store(int64(trim))
	r.Pace.Store(trim)
}

// observeAuthorityEpoch paces a guest against the authority. The sample is how
// late the epoch landed: this instance's completed tick minus the epoch's. The
// latest of a window trims, the earliest steps, and a step clears the window it
// has answered. The scheduler takes a step at the next tick and waits it out before
// the one after; a sample read while it waits counts the lateness the step answers.
func (s *pacer) observeAuthorityEpoch(produced uint64) {
	r := s.world.Resources.Network
	tick := s.localTick()
	serving := tick < s.paceSettled && tick+parameter.NetworkPaceServedTicks >= s.paceSettled
	if r == nil || s.barrier.participantID() == s.authorityParticipant() || serving || s.world.Watches() {
		return // a viewer is paced by its feed's closed ticks (paceViewer)
	}
	s.paceSamples[s.paceCount%len(s.paceSamples)] = int64(tick) - int64(produced)
	s.paceCount++
	if s.paceCount < len(s.paceSamples) {
		return
	}
	latest, earliest := slices.Max(s.paceSamples[:]), slices.Min(s.paceSamples[:])
	trim, step := paceDecision(latest, earliest)
	s.paceLatest, s.paceKnown = latest-step, true
	s.paceStale = step != 0 || latest-parameter.NetworkAheadTicks > parameter.NetworkPaceBandTicks
	s.statPaceLate.Store(latest)
	s.statPaceTrim.Store(int64(trim))
	r.Pace.Store(trim)
	if step > 0 {
		step = s.standOut(step)
	}
	if step != 0 {
		r.PaceStep.Add(step)
		s.statPaceSteps.Add(1)
		s.paceCount, s.paceSettled = 0, tick+parameter.NetworkPaceServedTicks
	}
}

// standOut is how many of its own ticks a guest waits out for a step of so many: more where
// the window's readings rose, its authority under its rate and good for only that share of
// them. It is then the lateness the window closes at times the ticks this instance took over
// an epoch, both off the earliest arrivals in the window's first and last quarters, which a
// spike of the link does not move.
func (s *pacer) standOut(step int64) int64 {
	const end = parameter.NetworkPaceWindow / 4
	const across = int64(parameter.NetworkPaceWindow - end)
	at := s.paceCount % len(s.paceSamples)
	window := slices.Concat(s.paceSamples[at:], s.paceSamples[:at])
	gained := slices.Min(window[across:]) - slices.Min(window[:end])
	if gained <= 0 {
		return step
	}
	late := window[len(window)-1]
	for i, v := range window[across:] {
		late = min(late, v+gained*int64(end-1-i)/across)
	}
	return late * (across + gained) / across
}

// paceDecision turns a window's arrival offsets into a trim of the tick interval,
// in permille, and a whole-tick step; positive slows this instance down. Inside the
// band it rests. A step forward needs the earliest arrival past the threshold too:
// one jittered epoch is a trim, a whole window late is a clock to move at once. A
// step back is bounded by the debt the scheduler runs back to back.
func paceDecision(latest, earliest int64) (trimPermille int32, stepTicks int64) {
	late, lateAll := latest-parameter.NetworkAheadTicks, earliest-parameter.NetworkAheadTicks
	early := parameter.NetworkAheadTicks - parameter.NetworkPaceBandTicks - latest
	trim := func(ticks int64) int32 {
		return int32(min(ticks*parameter.NetworkPaceGainPermille, parameter.NetworkPacePermilleMax))
	}
	switch {
	case lateAll >= parameter.NetworkPaceStepTicks:
		return 0, lateAll
	case late > 0:
		return trim(late), 0
	case early >= parameter.NetworkPaceStepTicks:
		return 0, -min(early, parameter.NetworkPaceStepBackTicks)
	case early > 0:
		return -trim(early), 0
	}
	return 0, 0
}

// noteAge takes the age an own epoch was committed at: the newest one's, and the worst
// since the last reading.
func (s *playoutLead) noteAge(produced uint64, age int64) {
	if produced > s.pathEpoch {
		s.pathEpoch, s.pathAge = produced, age
	}
	s.pathWorst = max(s.pathWorst, age)
}

// noteAdopted has the change pushed last be dispatched: a session opened at the default
// again is read anew.
func (s *playoutLead) noteAdopted() { s.leadPushed = 0 }

// driveOwnLead re-derives the lead this instance stamps its crossings with and
// pushes a change as a journaled local event, so a reproduction switches on the
// same tick. A guest's is the worst reading of the window: it rises at once and
// falls as the higher readings age out, and with no peer there is no path to
// read. Nothing commits the authority's crossings late, so it holds no reading.
func (s *playoutLead) driveOwnLead(p engine.NetworkPort) {
	r := s.world.Resources.Network
	authors := s.barrier.isCoordinator()
	if r == nil || p == nil || !p.IsRunning() || s.world.Watches() || p.PeerCount() == 0 && !authors {
		return
	}
	target := s.ownLead()
	s.pathWorst = 0
	switch {
	case authors:
		s.leadCount = 0
	case s.leadCount == 0:
		s.leadOf(r.BarrierDelayTicks) // the lead in force is the window's first reading
	}
	next := s.leadOf(target)
	if next == r.BarrierDelayTicks || next == s.leadPushed {
		return
	}
	s.leadPushed = next
	s.world.PushEventFull(event.EventPlayoutLead,
		&event.PlayoutLeadPayload{Ticks: next}, event.OriginSession, core.DomainPlayer)
}

// ownLead is this tick's reading of the lead: the worst age, since the last reading,
// at which the authority committed this instance's epochs (the up path and clock
// offset, paid where measured; a spike returns a burst in one tick), plus a tick to
// relay. The default stands until an epoch returns, the authority waits one tick,
// and a participant behind a relay reads the same copy.
func (s *playoutLead) ownLead() uint64 {
	if s.barrier.participantID() == s.authorityParticipant() {
		return parameter.NetworkBarrierMinDelayTicks
	}
	if s.pathEpoch == 0 {
		return parameter.NetworkBarrierDelayTicks
	}
	ticks := max(s.pathAge, s.pathWorst) + parameter.NetworkRelaySlackTicks
	return uint64(min(max(ticks, parameter.NetworkBarrierMinDelayTicks), parameter.NetworkBarrierMaxDelayTicks))
}

// leadOf records this tick's reading and returns the worst of the window: a
// crossing that misses its lead costs a correction and one that clears it costs
// nothing, so a reading holds for NetworkBarrierRenegotiateTicks and the lead
// falls only as the higher readings age out, never a tick at a time.
func (s *playoutLead) leadOf(target uint64) uint64 {
	s.leadWindow[s.leadCount%uint64(len(s.leadWindow))] = target
	s.leadCount++
	return slices.Max(s.leadWindow[:min(s.leadCount, uint64(len(s.leadWindow)))])
}

// latest is how late the last window's latest epoch landed, less the step that answered it.
func (s *pacer) latest() int64 { return s.paceLatest }

// publishStaleness reports how far behind the newest peer tick this instance stands
// (network.lag_ticks: on a paced guest, the margin its pacing holds) and whether it
// is out of step (network.stale), pacing's own verdict off the window and band that
// pace it. Ahead beyond the band, committed crossings reach it late; behind by a
// step, its lead grows. Neither gates play.
func (s *pacer) publishStaleness(nextTick uint64) {
	newest := s.barrier.NewestPeerEpoch()
	lag := uint64(0)
	if local := nextTick; newest > local {
		lag = newest - local
	}
	s.statLag.Store(int64(lag))
	s.statStale.Store(s.paceKnown && s.paceStale)
}
