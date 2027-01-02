package system

import (
	"slices"
	"sync/atomic"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/status"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// station is where this run stands in its session, read off the world: its tick, run and
// term, the authority it follows and its port. Every part of the network system embeds
// it, and it holds nothing of its own to change.
type station struct {
	*netCells
	world *engine.World
}

// netCells is every status cell the network system publishes, and what a new run clears of
// them.
type netCells struct {
	statSent  *atomic.Int64
	statRecv  *atomic.Int64
	statState *atomic.Int64
	statDrop  *atomic.Int64

	statDeferred      *atomic.Int64
	statAppliedLocal  *atomic.Int64
	statAppliedPeer   *atomic.Int64
	statLate          *atomic.Int64
	statDelayTicks    *atomic.Int64
	statRanWithout    *atomic.Int64
	statPeerLag       *atomic.Int64
	statPeerArtifacts *atomic.Int64
	statPeerApplied   *atomic.Bool
	statPeers         *atomic.Int64
	statConnected     *atomic.Bool
	statConnection    *status.AtomicString
	statMapLatched    *atomic.Bool
	statHostLost      *atomic.Bool
	statHostLosses    *atomic.Int64 // each loss of the authority this run saw, for the bar's flash
	statLostIn        *atomic.Int64
	statLostOut       *atomic.Int64
	statSentKind      [link.KindCount]*atomic.Int64
	statWireOut       *atomic.Int64
	statWireIn        *atomic.Int64
	statRelayed       *atomic.Int64
	statDuplicates    *atomic.Int64

	statPreInstall *atomic.Int64
	statSuperseded *atomic.Int64

	// statRefusedTick and statScheduleFull count what the forward window, the run
	// and the schedule's ceilings turned away. They are separate from statDrop
	// because a drop is a frame this instance could not read and these are frames it
	// read and refused: past a reset's last epochs, a non-zero pair names a peer
	// whose ticks or whose volume are not those of a participant.
	statRefusedTick  *atomic.Int64
	statScheduleFull *atomic.Int64
	statJoinLag      *atomic.Int64
	statLag          *atomic.Int64
	statStale        *atomic.Bool
	statCorrections  *atomic.Int64
	statForged       *atomic.Int64

	// The authority's commit: crossings that reached it late (and the part of those
	// too late to apply), and on a guest, raw epochs refused for lacking a commit.
	statCommitLate  *atomic.Int64
	statCommitVoid  *atomic.Int64
	statUncommitted *atomic.Int64

	// statUncarried counts raw artifacts from a participant this instance does not
	// carry toward the authority, its player not relaying for others, and departure
	// notices from a link that does not carry the participant they name.
	statUncarried *atomic.Int64

	// The link measurement: the slowest link's round trip, variation, rate and
	// peer, and the highest loss any link reports. It is the transport's own
	// estimate, read and stored, so a network round trip never becomes a value a
	// tick could branch on; with no link measured every cell reads zero.
	statRTT       *atomic.Int64
	statJitter    *atomic.Int64
	statLinkBps   *atomic.Int64
	statLinkLoss  *atomic.Int64
	statLinkPeer  *atomic.Int64
	statSaturated *atomic.Bool

	// statMagnitude is App's correction magnitude, read rather than owned: it is
	// what this instance reports to whoever is publishing to it, and it is the
	// only reason the report says anything about the world at all.
	statMagnitude *atomic.Int64

	statPaceLate  *atomic.Int64
	statPaceTrim  *atomic.Int64
	statPaceSteps *atomic.Int64

	// The feed this run serves its audience, or follows as a viewer (publishFeed)
	statFeedViewers, statFeedPlayers, statFeedData, statFeedExtra, statFeedStart, statFeedPlain *atomic.Int64
	statFeedOut, statFeedDropped, statFeedRefused, statFeedIn, statFeedBacklog                  *atomic.Int64

	// Every counter this system publishes, collected as it is registered. reset
	// clears the session by ranging these rather than by restating each name, so a
	// counter added to the constructor cannot be left carrying the previous run.
	resetInts    []*atomic.Int64
	resetBools   []*atomic.Bool
	resetStrings []*status.AtomicString
}

// intStat, boolStat and textStat register one counter and enroll it in the set reset
// clears, so the two cannot drift apart.
func (s *netCells) intStat(reg *status.Registry, key string) *atomic.Int64 {
	c := reg.Ints.Get(key)
	s.resetInts = append(s.resetInts, c)
	return c
}

func (s *netCells) boolStat(reg *status.Registry, key string) *atomic.Bool {
	c := reg.Bools.Get(key)
	s.resetBools = append(s.resetBools, c)
	return c
}

func (s *netCells) textStat(reg *status.Registry, key string) *status.AtomicString {
	c := reg.Strings.Get(key)
	s.resetStrings = append(s.resetStrings, c)
	return c
}

// reset clears each counter enrolled.
func (s *netCells) reset() {
	for _, c := range s.resetInts {
		c.Store(0)
	}
	for _, c := range s.resetBools {
		c.Store(false)
	}
	for _, c := range s.resetStrings {
		c.Store("")
	}
	s.statConnection.Store("off") // the link has a resting value; the counters do not
}

// port returns the live endpoint, nil when no transport is attached. Read per tick
// rather than cached at construction: an embedder or a harness may attach one after
// the system set is sealed.
func (s *station) port() link.Port {
	if s.world.Resources.Network == nil {
		return nil
	}
	return s.world.Resources.Network.Port
}

// localTick is this instance's completed tick, which an arriving apply tick is
// judged against: the count a tick in progress has not advanced, so the two drain
// paths, a tick's body and a join's between ticks, read alike.
func (s *station) localTick() uint64 {
	return s.world.Resources.Game.State.GetGameTicks()
}

// localRun is the run this instance's ticks count in, which every batch it
// sends names and every batch it takes must name: a reset applies at one agreed
// tick, and what a guest sent a round trip before it arrives after.
func (s *station) localRun() uint64 {
	return s.world.Resources.Event.Queue.Stamp().Run
}

// term is the authority's generation this instance follows or authors, which every batch
// names beside its run and that authority.
func (s *station) term() uint64 {
	if r := s.world.Resources.Network; r != nil {
		return r.Term.Load()
	}
	return uint64(network.FirstTerm)
}

// superseding reports that this run's identity is still the run's it took its place
// back from: what that run crossed is a peer's here, and this one crosses nothing.
func (s *station) superseding() bool { return s.world.Session().Superseding }

// authorityParticipant is the participant currently authoring, defaulting to the
// session's first identity for a transport that carries no authority yet.
func (s *station) authorityParticipant() uint32 {
	if r := s.world.Resources.Network; r != nil {
		if id := r.Authority.Load(); id != 0 {
			return id
		}
	}
	return engine.CoordinatorParticipant
}

// linked reports whether a participant is on a direct link of this instance.
func (s *station) linked(id uint32) bool {
	switch p := s.port().(type) {
	case interface{ Connected(uint32) bool }:
		return p.Connected(id)
	case interface{ Peers() []uint32 }:
		return slices.Contains(p.Peers(), id)
	}
	return false
}
