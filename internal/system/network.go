package system

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
	"github.com/lixenwraith/vif/pkg/linkpace"
	link "github.com/lixenwraith/vif/pkg/network"
)

// NetworkSystem is this instance's only crossing to its peers: the event queue's
// wire sink (D-3, D-10) and the owner-state sync outbound, and inbound it replays
// each crossing in the domain its producer stamped. It is the sole writer of a
// remote cursor's owner-authored cells, which makes the synced value their single
// authority (D-13).
type NetworkSystem struct {
	toggle
	station

	// The parts, each with the state it owns. What is left below is the roster's changes,
	// which reach into all of them, and the tick's.
	barrier
	relayTree
	ownerSync
	pacer
	playoutLead
	runEdge

	buf [parameter.NetworkDrainWindow]link.Inbound // per-tick drain window

	departed  [participantSlots]bool       // participants already announced or noticed
	expiring  [participantSlots]bool       // Wraiths whose dismissal this authority has crossed
	lost      [participantSlots]lostChange // roster changes a reset interrupted, for the new game to announce again
	rosterDue [participantSlots]rosterDue  // roster changes pushed for this tick that no handler has taken
	closed    [participantSlots]bool       // links this instance closed as their departure applied, their loss unnoticed yet
	restart   waitRestart                  // the restart of every Wraith's wait this authority owes a door's opening
	ticks     uint64

	// snapshot reassembles the authority's correction, which is the only message
	// whose size is a function of the world and so the only one that arrives in
	// pieces. One per node rather than one per peer: the flood terminates because a
	// node relays only chunks it admitted, and an assembly per peer admits the same
	// chunk once per path instead, which is a cycle the mesh closes.
	snapshot link.SnapshotAssembly

	// Last reported transport loss, so a new one is logged once rather than per tick.
	lastLostIn  uint64
	lastLostOut uint64
}

// station is where this run stands in its session, read off the world: its tick, run and
// term, the authority it follows and its port. Every part of the network system embeds
// it, and it holds nothing of its own to change.
type station struct {
	*netCells
	world *engine.World
}

// netCells is every status cell the network system publishes, and what Init clears of them.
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

	// Every counter this system publishes, collected as it is registered. Init
	// clears the session by ranging these rather than by restating each name, so a
	// counter added to the constructor cannot be left carrying the previous run.
	resetInts    []*atomic.Int64
	resetBools   []*atomic.Bool
	resetStrings []*status.AtomicString
}

// barrier is every crossing this instance holds: made and yet to be sent, scheduled for its
// tick, applied and kept for a projection, with the windows and the fences that take each
// once. A crossing is pushed on the world lock or off it, so mu guards what a push touches,
// and nothing is locked under it; the world lock guards the rest.
type barrier struct {
	station

	mu        sync.Mutex
	crossings []event.ScheduledWireFrame
	// scheduled holds artifacts not yet admitted, applied (below) the admitted ones:
	// admissibleFromSource runs as each applies, so code acting on what is scheduled
	// checks admission itself (keepLost). Each source's stand in the order it made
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
	barrierActive  atomic.Bool

	// settling holds an own cursor's defeat until the crossings its owner made by the
	// close of its tick have applied here, and drops it if its undoing comes first: a
	// hit already on its way pays its energy back before anyone hears of the defeat it
	// undoes, as one tick settles both in solo play.
	settling []settlingDefeat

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

	// due and retain are applyDue's per-tick scratch, reused: one tick runs at a
	// time, and what a tick applied is dead by the next.
	due, retain []barrierArtifact

	// tickLoad is a commit's scratch: its source's scheduled crossings by apply tick.
	tickLoad map[uint64]int

	// places is, per participant, what each roster change here and each world installed said
	// of its place, which a world past the next change no longer shows (passLocked).
	places [participantSlots]placeRecord
}

// relayTree is this instance's place among its relays: the link that leads to the authority,
// and the participants behind it, whose artifacts it carries up and to whom it passes the
// authority's down. The world lock guards it.
type relayTree struct {
	station
	barrier *barrier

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

// ownerSync is the owner-authored state of the cursors (D-13): what this instance says of its
// own, and what others said of theirs, each waiting for its tick. The world lock guards it.
type ownerSync struct {
	station
	barrier   *barrier
	relayTree *relayTree

	syncSeq  uint64
	lastSync [parameter.MaxPlayers]uint64 // last applied sync per slot, for reordering
	// states are owner-authored syncs waiting for the tick the authority committed
	// them to, and stateSeen the newest sequence scheduled per slot, which is what
	// stops a flood from scheduling one twice.
	states       []pendingState
	stateSeen    [parameter.MaxPlayers]uint64
	rawStateSeen [parameter.MaxPlayers]uint64

	dueStates []pendingState // writeDueStates' per-tick scratch, reused as the barrier's due is
}

// pacer keeps a guest's clock by its authority's epochs, or a viewer's by its feed. The world
// lock guards it.
type pacer struct {
	station
	barrier *barrier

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

// playoutLead reads the lead this instance stamps its crossings with, off the age at which
// the authority commits its epochs. The world lock guards it.
type playoutLead struct {
	station
	barrier *barrier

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

// intStat, boolStat and textStat register one counter and enroll it in the set Init
// clears, so registration and reset cannot drift apart.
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

// participantSlots sizes every array this system indexes by participant identity.
// The coordinator hands out 1..MaxPlayers+1 and never zero; one name for every
// declaration keeps a short array from silently dropping the epochs, corrections
// and departure of the identity at the top of the range. A peer's uint32 identity
// is negative as a 32-bit int, so a bound on one tests below zero too.
const participantSlots = parameter.MaxPlayers + 2

// settlingDefeat is a defeat held until settleAt, the apply tick of the newest
// crossing its owner had made when the defeat's tick closed; zero until then.
type settlingDefeat struct {
	ev       event.GameEvent
	entity   core.Entity
	settleAt uint64
}

// lostChange is what a reset interrupted of one participant's place: an arrival the
// barrier still held (arrived), a departure it held (crossed), a lost link noticed
// while the reset had cleared its cursor (marked), and how the departure has it leave.
type lostChange struct {
	arrival                  event.ParticipantJoinedPayload
	how                      event.ParticipantDepartedPayload
	arrived, marked, crossed bool
}

// carrierRecord is the participant another is behind, and the tick that was named or an
// epoch of the other's last taken. ahead marks one named with a departure of the other's
// still to apply here: it is of whoever has the place next. left marks one whose relay
// left, or came back on another run, with nobody named since.
type carrierRecord struct {
	via         uint32
	at          uint64
	ahead, left bool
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

// aheadMessage is one epoch or sync of the next run, as its link carried it.
type aheadMessage struct {
	from, source uint32
	kind         link.MessageType
	body         []byte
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

func NewNetworkSystem(world *engine.World) engine.System {
	at := station{world: world, netCells: &netCells{}}
	s := &NetworkSystem{station: at, barrier: barrier{station: at, tickLoad: map[uint64]int{}}}
	s.relayTree = relayTree{station: at, barrier: &s.barrier}
	s.ownerSync = ownerSync{station: at, barrier: &s.barrier, relayTree: &s.relayTree}
	s.pacer = pacer{station: at, barrier: &s.barrier}
	s.playoutLead = playoutLead{station: at, barrier: &s.barrier}
	s.runEdge = runEdge{station: at, barrier: &s.barrier}

	reg := world.Resources.Status
	s.statSent = s.intStat(reg, "network.crossings_sent")
	s.statRecv = s.intStat(reg, "network.crossings_received")
	s.statState = s.intStat(reg, "network.state_applied")
	s.statDrop = s.intStat(reg, "network.frames_dropped")
	s.statDeferred = s.intStat(reg, "network.barrier_deferred")
	s.statAppliedLocal = s.intStat(reg, "network.barrier_applied_local")
	s.statAppliedPeer = s.intStat(reg, "network.barrier_applied_peer")
	s.statLate = s.intStat(reg, "network.barrier_late")
	s.statDelayTicks = s.intStat(reg, "network.barrier_delay_ticks")
	s.statRanWithout = s.intStat(reg, "network.barrier_ran_without_peer")
	s.statPeerLag = s.intStat(reg, "network.barrier_peer_lag_ticks")
	s.statPeerArtifacts = s.intStat(reg, "network.barrier_peer_artifacts")
	s.statPeerApplied = s.boolStat(reg, "network.barrier_peer_applied")
	s.statPeers = s.intStat(reg, "network.peers")
	s.statConnected = s.boolStat(reg, "network.connected")
	s.statConnection = s.textStat(reg, "network.state")
	s.statMapLatched = s.boolStat(reg, "network.map_latched")
	// Host loss is a run-level fact, not a transient session counter. The guest
	// continues simulating its local fork and a game reset must not make that loss
	// disappear from the player-facing status surface.
	s.statHostLost = reg.Bools.Get("network.host_lost")
	s.statHostLosses = s.intStat(reg, "network.host_losses") // a count, which a new game starts over
	s.statLostIn = s.intStat(reg, "network.transport_lost_in")
	s.statLostOut = s.intStat(reg, "network.transport_lost_out")
	for k := range s.statSentKind {
		s.statSentKind[k] = s.intStat(reg, "network.sent_"+link.ByteKind(k).String()+"_bytes")
	}
	s.statWireOut = s.intStat(reg, "network.wire_bytes_out")
	s.statWireIn = s.intStat(reg, "network.wire_bytes_in")
	s.statRelayed = s.intStat(reg, "network.relay_forwarded")
	s.statDuplicates = s.intStat(reg, "network.relay_duplicates")
	s.statRefusedTick = s.intStat(reg, "network.artifacts_refused_tick")
	s.statScheduleFull = s.intStat(reg, "network.artifacts_schedule_full")
	s.statPreInstall = s.intStat(reg, "network.artifacts_pre_install")
	s.statSuperseded = s.intStat(reg, "network.artifacts_authority_superseded")
	s.statJoinLag = s.intStat(reg, "network.join_lag_ticks")
	s.statLag = s.intStat(reg, "network.lag_ticks")
	s.statStale = s.boolStat(reg, "network.stale")
	s.statCorrections = s.intStat(reg, "network.corrections_received")
	s.statForged = s.intStat(reg, "network.artifacts_refused")
	s.statCommitLate = s.intStat(reg, "network.commit_late")
	s.statCommitVoid = s.intStat(reg, "network.commit_void")
	s.statUncommitted = s.intStat(reg, "network.commit_refused_raw")
	s.statUncarried = s.intStat(reg, "network.relay_refused")
	s.statRTT = s.intStat(reg, "network.link_rtt_ms")
	s.statJitter = s.intStat(reg, "network.link_jitter_ms")
	s.statLinkBps = s.intStat(reg, "network.link_bps")
	s.statLinkLoss = s.intStat(reg, "network.link_loss_pct")
	s.statLinkPeer = s.intStat(reg, "network.link_peer")
	s.statSaturated = s.boolStat(reg, "network.link_saturated")
	// Not registered through intStat: this cell is App's and a session reset must
	// not clear the magnitude of a correction App has already published into it.
	s.statMagnitude = reg.Ints.Get("snapshot.correction_entities")
	s.statPaceLate = s.intStat(reg, "network.pace_late_ticks")
	s.statPaceTrim = s.intStat(reg, "network.pace_trim_permille")
	s.statPaceSteps = s.intStat(reg, "network.pace_steps")
	s.statFeedViewers = s.intStat(reg, "network.feed_viewers")
	s.statFeedPlayers = s.intStat(reg, "network.feed_players")
	s.statFeedData = s.intStat(reg, "network.feed_data_bytes")
	s.statFeedExtra = s.intStat(reg, "network.feed_extra_bytes")
	s.statFeedStart = s.intStat(reg, "network.feed_start_bytes")
	s.statFeedPlain = s.intStat(reg, "network.feed_plain_bytes")
	s.statFeedOut = s.intStat(reg, "network.feed_out_bytes")
	s.statFeedDropped = s.intStat(reg, "network.feed_dropped")
	s.statFeedRefused = s.intStat(reg, "network.feed_refused")
	s.statFeedIn = s.intStat(reg, "network.feed_in_bytes")
	s.statFeedBacklog = s.intStat(reg, "network.feed_backlog")

	return s
}

// Init resets the barrier and leaves its sink installed as a no-op without peers.
func (s *NetworkSystem) Init() {
	s.enabled = true
	s.ticks = 0
	s.syncSeq = 0
	s.lastSync = [parameter.MaxPlayers]uint64{}
	s.states, s.stateSeen, s.rawStateSeen = s.states[:0], [parameter.MaxPlayers]uint64{}, [parameter.MaxPlayers]uint64{}
	s.keepLost()
	s.aheadAt = 0 // the run before's: what waited for this one is taken at its first drain
	run := s.localRun()
	if s.startRun > run {
		s.aheadAt = 1 // a game on the way to the one that waits, which nothing says again
	}
	s.ended, s.rateAt = event.Stamp{Run: run - 1, Tick: s.productionEpoch}, 0 // its epoch still open here
	s.expiring = [participantSlots]bool{}
	for i := range s.places { // who holds whom stands; the ticks are the last game's
		s.places[i].left, s.places[i].back = 0, 0
	}
	if s.restart == restartCrossed {
		s.restart = restartDue // cleared with the barrier it stood on: the new game's to cross
	}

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
	s.lastLostIn, s.lastLostOut = 0, 0
	s.barrierActive.Store(false)
	s.paceCount, s.paceLatest, s.paceKnown, s.paceSettled, s.paceStale = 0, 0, false, 0, false
	s.pathAge, s.pathEpoch = 0, 0
	for i := range s.carriers { // who is behind whom stands; the ticks they were heard at start over
		stood := s.behind(uint32(i), s.productionEpoch) // as the last game ended, whose epoch this is still
		if s.carriers[i].at, s.downAt[i] = 1, 0; stood {
			s.downAt[i] = 1
		}
	}
	s.leadCount, s.leadPushed = 0, 0
	s.authorityTick, s.farTick = 0, 0 // the chunk assembly orders by run: the new one's first world may be half here

	// Held derivations go for the reason the replay suffix below does: a reward the
	// authority never proved belongs to the run that predicted it, and that run has
	// been replaced. Outside the barrier lock, which the ledger does not share.
	s.world.ResetPredictedDeaths()

	s.mu.Lock()
	s.crossings = s.crossings[:0]
	s.settling = s.settling[:0]
	s.scheduled = s.scheduled[:0]
	s.scheduledBytes = 0
	s.applied = s.applied[:0]
	// The replay suffix goes with them, and it has to: a reset restarts crossSeq at
	// zero, so a record retained from before it carries a sequence a post-reset
	// fence would compare against and get wrong in both directions.
	s.suffix = s.suffix[:0]
	s.suffixBytes = 0
	s.suffixDropped = 0
	s.lostSeq = 0
	s.epochs = [participantSlots]window{}
	s.rawEpochs = [participantSlots]window{}
	s.seqs = [participantSlots]window{}
	s.ownCommitted = window{}
	s.snapshotFloor, s.arriveAt, s.placeAt = 0, 0, 0
	s.snapshotAuthority = 0
	s.snapshotFences = nil
	s.appliedPeerSeq = [participantSlots]uint64{}
	// A run's first tick is 1. A reset's settle re-based the tick counter ahead of this,
	// and the epoch held the replaced run's count until here.
	s.productionEpoch = 1
	s.lastApplyTick, s.lastApplyCount = 0, 0
	s.crossSeq = 0
	s.appliedCrossSeq, s.settleOwed = 0, 0
	s.appliedAhead = make(map[uint64]struct{})
	s.localSource = s.world.Session().Participant
	s.delayTicks = parameter.NetworkBarrierDelayTicks
	if r := s.world.Resources.Network; r != nil {
		s.delayTicks = r.BarrierDelayTicks
	}
	s.encodeErr = 0
	s.mu.Unlock()

	s.world.Resources.Event.Queue.SetWireSink(s)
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

// port returns the live endpoint, nil when no transport is attached. Read per tick
// rather than cached at construction: an embedder or a harness may attach one after
// the system set is sealed.
func (s *station) port() engine.NetworkPort {
	if s.world.Resources.Network == nil {
		return nil
	}
	return s.world.Resources.Network.Port
}

// Name returns system's name
func (s *NetworkSystem) Name() string { return "network" }

// Priority: inbound translation runs before every consumer, so a peer's crossing
// is queued in time for the settle of the tick that drained it
func (s *NetworkSystem) Priority() int { return parameter.PriorityNetwork }

// EventTypes omits EventMetaSystemCommandRequest deliberately: a disabled bridge
// strands every peer, and only_systems must not do that by omission.
func (s *NetworkSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventParticipantJoined,
		event.EventParticipantDeparted,
		event.EventWraithWaitRestart,
		event.EventPlayoutLead,
		event.EventCursorStateSync,
	}
}

func (s *NetworkSystem) HandleEvent(ev event.GameEvent) {
	switch ev.Type {
	case event.EventParticipantJoined:
		if p, ok := ev.Payload.(*event.ParticipantJoinedPayload); ok {
			d := s.dueFor(p.Participant)
			d.at, d.arrivals = taken(d.arrivals)
			s.addParticipant(p)
		}
	case event.EventParticipantDeparted:
		if p, ok := ev.Payload.(*event.ParticipantDepartedPayload); ok {
			d := s.dueFor(p.Participant)
			d.at, d.departures = taken(d.departures)
			s.removeParticipant(p)
		}
	case event.EventWraithWaitRestart:
		s.restart = restartNone // every wait runs from this tick, the authority's reading of them too
	case event.EventPlayoutLead:
		if p, ok := ev.Payload.(*event.PlayoutLeadPayload); ok {
			s.adoptDelay(p.Ticks)
		}
	case event.EventCursorStateSync:
		if p, ok := ev.Payload.(*event.CursorStatePayload); ok {
			s.writeCursorState(p)
		}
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

// openSlot starts a slot's owner syncs over for the run an arrival at tick at gives it, whose
// own count from one, and drops what waits of the last run's by then.
func (s *ownerSync) openSlot(slot uint8, at uint64) {
	s.lastSync[slot], s.stateSeen[slot], s.rawStateSeen[slot] = 0, 0, 0
	s.states = slices.DeleteFunc(s.states, func(st pendingState) bool { return st.payload.Slot == slot && st.applyTick <= at })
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

// participantID is this instance's canonical identity in the session.
func (s *barrier) participantID() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localSource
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

// adoptDelay installs this instance's own lead at the tick its journaled event
// dispatches, so a reproduction switches on the same tick. The resource is the copy
// refreshLink re-reads; a replay holds none, and keeps the system's own.
// Caller holds the world lock.
func (s *NetworkSystem) adoptDelay(ticks uint64) {
	ticks = min(max(ticks, parameter.NetworkBarrierMinDelayTicks), parameter.NetworkBarrierMaxDelayTicks)
	s.mu.Lock()
	same := s.delayTicks == ticks
	s.delayTicks = ticks
	s.mu.Unlock()
	s.leadPushed = 0 // dispatched: a session opened at the default again is read anew
	if r := s.world.Resources.Network; r != nil {
		same = r.BarrierDelayTicks == ticks
		r.BarrierDelayTicks = ticks
	}
	if same {
		return
	}
	s.statDelayTicks.Store(int64(ticks))
	s.world.Log().Info("net", "msg", "playout lead adopted", "ticks", ticks, "tick", s.localTick(),
		"pace_latest", s.paceLatest)
}

// barrierDelayTicks returns this instance's own lead.
func (s *barrier) barrierDelayTicks() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.delayTicks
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
	if int(p.Slot) < parameter.MaxPlayers {
		cursor = s.world.Resources.Player.Slot(p.Slot)
	}
	c, held := s.world.Components.Cursor.GetComponent(cursor)
	// An arrival applied in this tick has its cursor still to make: what this asks
	// of it is handled behind the spawn
	held = held && c.PeerID == p.Participant || cursor == 0 && d.spawning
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
		et := a.frame.Event
		if a.void || et != event.EventParticipantDeparted && et != event.EventParticipantJoined ||
			!s.admissibleFromSource(et, a.frame.Domain, nil, a.source, a.authored) {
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

// LeaveSession forgets the session this instance has left, as every other
// participant's departure would and further: none of what they sent applies here
// any more, barrier-bound or not, and no roster change still scheduled is this
// session's. Its own crossings still apply. Caller holds the world lock.
func (s *NetworkSystem) LeaveSession() {
	// A run its host dropped left this off (removeParticipant), for the links then
	// closing; the session it plays on in, or joins next, has it on again.
	s.enabled = true
	s.states = s.states[:0] // owner syncs are other participants'; an own one is only forwarded
	s.lost = [participantSlots]lostChange{}
	s.ahead, s.aheadAt, s.startRun = nil, 0, 0
	s.mu.Lock()
	defer s.mu.Unlock()
	local := s.localSource
	s.forgetLocked(func(source uint32) bool { return source != local }, func(a barrierArtifact) bool {
		et := a.frame.Event
		return a.source != local || et == event.EventParticipantJoined || et == event.EventParticipantDeparted
	})
	s.relay, s.search = 0, search{}
	s.served, s.carriers, s.places = [participantSlots]bool{}, [participantSlots]carrierRecord{}, [participantSlots]placeRecord{}
	s.settleOwed = 0 // what the next session's own first world did not settle already
}

// dropFencesLocked drops what the last capture named of the sources gone names, whose next
// crossings number from one or were made since. Caller holds s.mu.
func (s *barrier) dropFencesLocked(gone func(uint32) bool) {
	// The list is shared with the capture header
	s.snapshotFences = slices.DeleteFunc(slices.Clone(s.snapshotFences), func(f link.CrossingFence) bool { return gone(uint32(f.Source)) })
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

// passedLocked reports a committed crossing that comes behind its source's departure, or a
// world past its arrival, which every instance dropped at the one or applied ahead of the
// other. Caller holds s.mu.
func (s *barrier) passedLocked(a barrierArtifact) bool {
	p := &s.places[a.source]
	return !barrierBound(a.frame.Event) && (a.committed <= p.left || p.back != 0 && max(a.applyTick, a.committed) <= p.back)
}

// Cross encodes and schedules a crossing when a peer is live, taking the event: the
// local copy is applied by the barrier at the artifact's agreed tick, in the order
// every other instance applies it, and the pooled original is released after
// encoding. There is no producer copy published sooner (multi-player.md §3.1), and
// a cursor's defeat settles first.
func (s *NetworkSystem) Cross(ev event.GameEvent) (taken bool) {
	if !s.barrierActive.Load() {
		return false
	}
	if s.world.FollowsJournal() || s.world.Watches() {
		// The recorded run's barrier applied this one where the journal records it,
		// and a viewer's crosses nothing: all it applies is its host's
		event.ReleaseDeferredPayload(ev.Payload)
		return true
	}
	if ev.Type == event.EventCursorDefeatState && s.settles(ev) {
		return true
	}
	// A superseding run's identity still counts its predecessor's sequence, which
	// every instance forgets only as that run's departure applies.
	if s.superseding() {
		event.ReleaseDeferredPayload(ev.Payload)
		return true
	}
	s.schedule(ev)
	return true
}

// superseding reports that this run's identity is still the run's it took its place
// back from: what that run crossed is a peer's here, and this one crosses nothing.
func (s *station) superseding() bool { return s.world.Session().Superseding }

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

// crossSettled crosses each held defeat once the crossings its owner made by the
// close of its tick have applied, by completedTick; with the barrier gone, at once
// and here, ahead of any undoing made from now on.
func (s *NetworkSystem) crossSettled(completedTick uint64, active bool) {
	s.mu.Lock()
	var due []event.GameEvent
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
	s.mu.Unlock()
	for _, ev := range due {
		if active {
			s.schedule(ev)
		} else {
			s.world.Resources.Event.Queue.Push(ev)
		}
	}
}

// heard counts this instance's news of a participant: an epoch of its admitted, by the
// authority or, its authority's, by a guest, or a roster change of its the authority
// crossed, which speaks for it until it applies.
func (s *NetworkSystem) heard(participant uint32) {
	if r := s.world.Resources.Network; r != nil && int(participant) >= 0 && int(participant) < len(r.Heard) {
		r.Heard[participant].Add(1)
	}
}

// schedule encodes one own crossing into the open epoch and onto this instance's
// barrier, at the apply tick its lead gives it.
func (s *NetworkSystem) schedule(ev event.GameEvent) {
	switch p := ev.Payload.(type) {
	case *event.ParticipantJoinedPayload:
		s.heard(p.Participant)
		if id := int(p.Participant); id >= 0 && id < len(s.lost) && !s.lost[id].how.Dismissed {
			s.lost[id] = lostChange{} // it stands for a departure the new game kept (keepLost)
		}
	case *event.ParticipantDepartedPayload:
		s.heard(p.Participant)
	}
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

// refreshLink re-reads the negotiated session identity and reports whether the
// barrier owns crossings this tick. Every entry point the system has — the startup
// gate, the update pass, tick open and tick close — needs the same answer, and the
// endpoint may be attached or lost between any two of them.
func (s *NetworkSystem) refreshLink(p engine.NetworkPort) bool {
	// The barrier belongs to the run, not to the link: a stretch with no peer — a
	// lobby, an emptied session, a replay — still stamps by the lead it last adopted,
	// because the tick an artifact applies at is what a reproduction has to reach.
	active := s.enabled && (s.world.SessionBarrier() ||
		(p != nil && p.IsRunning() && p.PeerCount() > 0))
	s.mu.Lock()
	s.localSource = s.world.Session().Participant
	if r := s.world.Resources.Network; r != nil {
		s.delayTicks = r.BarrierDelayTicks
		if s.relay == 0 {
			s.relay = r.Relay
		}
	}
	s.mu.Unlock()
	s.barrierActive.Store(active)
	s.statDelayTicks.Store(int64(s.barrierDelayTicks()))
	return active
}

// AdoptSnapshot rebases the barrier onto an installed world. captured is the tick its
// capture was read at, which a projection may have carried the world past: what it holds is
// judged by that and the fences alone (capturedBy), and all else stays to apply. settled is
// the own placements in flight that went since the last, which the caller journals. The
// production epoch never rewinds, since peers key duplicates by it. Caller holds updateMutex.
func (s *NetworkSystem) AdoptSnapshot(captured uint64, authority uint32, fences link.CrossingFences) (settled uint64) {
	defer s.settleArrival() // once the barrier stands on the installed capture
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
		settled += s.passLocked(a)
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
	s.world.Resources.Player.SettleHeld(settled)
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
	// flushCrossings closes it once, then catches the high-water mark up to the world.
	if len(s.crossings) == 0 {
		s.productionEpoch = max(s.productionEpoch, at+1)
	}
	s.localSource = s.world.Session().Participant
	if r := s.world.Resources.Network; r != nil {
		s.delayTicks = r.BarrierDelayTicks
	}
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

// DrainPeers translates inbound frames without advancing a tick, for a join that
// must learn the session's tick before deciding how many to run. Each artifact is
// scheduled at the tick it names and none applies early. Caller holds updateMutex.
func (s *NetworkSystem) DrainPeers() {
	p := s.port()
	if p == nil || !s.enabled {
		return
	}
	s.refreshLink(p)
	s.drain(p)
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

// ReportJoinLag publishes how far behind the session a joining participant landed,
// in ticks. It is telemetry rather than a gate: the gate is in App, which refuses a
// join whose lag exceeds the playout lead, because past that its own crossings
// would arrive after the tick they name.
func (s *NetworkSystem) ReportJoinLag(ticks uint64) { s.statJoinLag.Store(int64(ticks)) }

// BarrierActive reports whether the barrier owns this run's crossings, as the last
// refresh of the link left it.
func (s *barrier) BarrierActive() bool { return s.barrierActive.Load() }

// ActivateSession closes the pre-first-tick input window after startup gates.
// The regular tick path keeps the same state current after disconnects.
func (s *NetworkSystem) ActivateSession() {
	p := s.port()
	active := s.refreshLink(p)
	s.publishConnectionTelemetry(p)
	if active {
		peers := 0
		if p != nil {
			peers = p.PeerCount()
		}
		// The slot is named beside the identity because they answer different
		// questions: a dedicated host holds peer identity 1 and no slot, so its
		// first guest is peer 2 and the session's only participant.
		s.world.Log().Info("session", "msg", "network session active",
			"local", s.participantID(), "slot", s.world.Resources.Player.LocalSlot(),
			"coordinator", s.isCoordinator(),
			"barrier_delay_ticks", s.barrierDelayTicks(), "peers", peers)
	}
}

func (s *NetworkSystem) Update() {
	p := s.port()
	s.refreshLink(p)
	s.publishConnectionTelemetry(p)
	if r := s.world.Resources.Network; r != nil && s.isCoordinator() {
		r.Pace.Store(0) // the authority is the clock the others pace against
	}
	if s.enabled && p != nil && p.IsRunning() {
		s.ticks++
	}
}

// Receive drains transport state, publishes every artifact due before nextTick
// and reports whether a session is live. Caller holds the world lock.
func (s *NetworkSystem) Receive(nextTick uint64) (live bool) {
	p := s.port()
	s.refreshLink(p)
	s.publishConnectionTelemetry(p)
	if s.enabled && p != nil {
		s.drain(p)
		s.release(p)
	}
	s.follow(p, nextTick)
	if !s.leaveRun(nextTick) {
		s.applyDue(nextTick)
	}
	s.publishBarrierTelemetry(nextTick, p)
	return s.barrierActive.Load()
}

// otherAuthority refuses a batch made or committed under another authority than this
// instance follows, by its term or its host, and reports whether it did. Off the way up, a
// later term, or another host of this one, lets that link go, as an index does
// (Corrections.answerManifest), a cadence sooner. A raw one of a term this one left, off a
// link carried here, leaves it behind this one, whose next index has its sender ask (admit).
func (s *NetworkSystem) otherAuthority(from uint32, batch event.WireBatch) bool {
	term := s.term()
	if batch.Term == term && batch.Authority == s.authorityParticipant() {
		return false
	}
	s.statRefusedTick.Add(int64(max(1, len(batch.Frames))))
	switch {
	case batch.Term >= term && s.WayUp(from):
		s.LetGo(from)
	case batch.Term < term && !batch.Committed && batch.Source != batch.Authority && s.carries(from):
		s.noteDown(from)
	}
	return true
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

// HearAuthority takes what a header of the authority's says of its run and its clock, which
// no body holds and a crossing says once, against this run's clock: whoever lost that
// crossing hears it here. It reports a hold landed, for its caller to settle, and an
// authority parted from this run, playing on in an earlier one past where this one saw it
// end. Caller MUST hold updateMutex.
func (s *NetworkSystem) HearAuthority(h snapshot.CaptureHeader, clock *engine.TimeControl) (landed, parted bool) {
	if !s.enabled || s.isCoordinator() || s.world.Watches() {
		return false, false // the clock's own word, or a viewer's, which is its feed's
	}
	s.takeAhead() // of a run just entered, whose epochs say how far its authority went
	switch run := s.localRun(); {
	case h.Run > run:
		if h.Start {
			s.startRun = h.Run
		}
		s.runLeft()
		return false, false
	case h.Run < run:
		// One reset ends a run everywhere at one tick, so an authority that ends it too closes
		// none past it; of a run this one did not see end, the first tick named stands for it
		if s.ended.Run != h.Run {
			s.ended = event.Stamp{Run: h.Run, Tick: h.Tick}
		}
		return false, h.Tick > s.ended.Tick+parameter.NetworkCommitLateTicks
	}
	return h.Tick <= s.Horizon() && s.hearClock(h, clock), false
}

// hearClock puts back on the barrier, as the authority's own at the header's tick, a hold or
// a rate that is news here: a hold where none stands, is scheduled or was run past, a rate
// that is not played, nor crossed for since, nor scheduled by then. It reports a hold landed.
func (s *NetworkSystem) hearClock(h snapshot.CaptureHeader, clock *engine.TimeControl) (landed bool) {
	hold := h.Held && !clock.Held() && s.authorityLast() <= h.Tick
	rate := h.Rate != clock.Scale() && s.rateAt <= h.Tick
	s.mu.Lock()
	for _, a := range s.scheduled {
		hold = hold && a.frame.Event != event.EventGameHold
		rate = rate && (a.frame.Event != event.EventGameSpeed || a.applyTick > h.Tick)
	}
	s.mu.Unlock()
	if rate {
		s.putBack(event.EventGameSpeed, &event.GameSpeedPayload{Num: h.Rate.Num, Den: h.Rate.Den}, h.Tick)
	}
	if hold {
		s.putBack(event.EventGameHold, nil, h.Tick)
	}
	return hold && s.landLateHold()
}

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

// takeAhead admits what was kept for the run this instance has now entered.
func (s *NetworkSystem) takeAhead() {
	if len(s.ahead) == 0 || s.localRun() < s.aheadRun {
		return
	}
	kept := s.ahead
	s.ahead, s.aheadAt = nil, 0
	for _, m := range kept {
		s.dispatchMessage(m.from, &link.Message{Type: m.kind, Payload: m.body})
	}
}

// leaveRun ends a run its authority has left and reports whether it did. Only the
// authority ends one, and all it sent of this run came before its first batch of
// the next: a tick past that batch and past this run's last epoch, whatever would
// have ended the run here is lost, so it ends now, applying nothing more. The new game
// takes what was kept, waiting where its host's does, and its first correction the rest.
func (s *NetworkSystem) leaveRun(nextTick uint64) bool {
	if len(s.ahead) != 0 && nextTick > s.aheadSince+parameter.NetworkCommitLateTicks {
		// A reset this long after would commit none of what waited for it
		s.statRefusedTick.Add(int64(len(s.ahead)))
		s.ahead, s.aheadAt = nil, 0
	}
	if !s.enabled || s.aheadAt == 0 || nextTick <= s.aheadAt+1 {
		return false
	}
	last := s.authorityLast()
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

// follow closes nextTick's intake for an audience: all the authority committed
// since the last close is due by this tick, so a viewer that runs a tick from what
// its close gathered applies what the authority did. A viewer is paced here too.
func (s *NetworkSystem) follow(p engine.NetworkPort, nextTick uint64) {
	if f := s.feed(); f != nil {
		f.Mark(nextTick)
	}
	if f, ok := p.(engine.FollowingPort); ok {
		s.paceViewer(f)
	}
}

// feed is where this instance copies what it commits, the authority's alone and
// only while an audience watches.
func (s *relayTree) feed() engine.FeedSink {
	if r := s.world.Resources.Network; r != nil && r.Feed != nil && s.barrier.isCoordinator() {
		return r.Feed
	}
	return nil
}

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

// Flush closes completedTick's production epoch, including an empty marker.
// Caller holds the world lock.
func (s *NetworkSystem) Flush(completedTick uint64) {
	p := s.port()
	active := s.refreshLink(p)
	s.pushSessionRecords(p)
	s.crossSettled(completedTick, active)
	s.flushCrossings(p, completedTick, active)
	if s.enabled && p != nil && p.IsRunning() && s.ticks%parameter.NetworkSyncTicks == 0 {
		s.sendCursorState(p)
	}
	s.release(p)
	s.publishTransportLoss(p)
	s.publishLinkBytes(p)
	s.publishFeed(p)
	s.publishLinkMeasurement(p, completedTick)
	if r := s.world.Resources.Network; r != nil && r.OnTickClosed != nil && s.enabled {
		r.OnTickClosed(completedTick)
	}
}

// pushSessionRecords raises the journaled session events this instance derives
// from its own transport. They are pushed once the tick body has settled, so a
// reproduction, which injects a tick's records after the tick, dispatches them
// where this run does: between ticks.
func (s *NetworkSystem) pushSessionRecords(p engine.NetworkPort) {
	// An instance nothing will correct any more owns what it predicted, so the
	// rewards it is holding are due. Cheap and silent while the ledger is empty,
	// which is every tick of a host and of a run with no session.
	s.world.SettlePredictedDeaths()
	s.releaseUnplaced()
	if s.enabled {
		s.driveOwnLead(p)
		s.announceLost(p)
		if p != nil && p.IsRunning() && s.isCoordinator() {
			s.expireWraiths()
		}
	}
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

// publishLinkMeasurement hands the transport this instance's progress report and
// copies the link estimate into telemetry. It is the only seam between network
// timing and the simulation, and it only copies: timing may pace a transport but
// never enter shared state, an RNG stream, a replay or a game decision.
func (s *NetworkSystem) publishLinkMeasurement(p engine.NetworkPort, completedTick uint64) {
	meter, ok := p.(engine.LinkMeasuringPort)
	if !ok || !s.enabled || !p.IsRunning() {
		return
	}
	meter.SetLinkReport(s.linkReport(completedTick))

	// The worst link decides what a player is told: a session is as constrained as
	// its most constrained edge, and an average would hide the peer that needs
	// saying. Loss is its own worst, since a lossy link need not be the slow one. A
	// link that is gone is not measured, so the last one leaving clears the cells.
	var worst linkpace.Metrics
	var worstPeer uint32
	loss := 0.0
	for _, peer := range meter.Peers() {
		m := meter.LinkMetric(peer)
		if m.Samples == 0 {
			continue
		}
		if worstPeer == 0 || m.RTT > worst.RTT {
			worst, worstPeer = m, peer
		}
		loss = max(loss, m.Loss)
	}
	s.statRTT.Store(worst.RTTMillis())
	s.statJitter.Store(worst.JitterMillis())
	s.statLinkBps.Store(int64(worst.Throughput))
	s.statLinkLoss.Store(int64(loss * 100))
	s.statLinkPeer.Store(int64(worstPeer))
	s.statSaturated.Store(worst.Saturated)
}

// linkReport describes this instance's picture for the peers measuring it.
// Caller MUST hold updateMutex: it reads the cursor store.
func (s *NetworkSystem) linkReport(completedTick uint64) link.LinkReport {
	r := link.LinkReport{
		Tick:      completedTick,
		LagTicks:  uint32(min(s.statLag.Load(), math.MaxUint32)),
		Magnitude: uint32(min(max(s.statMagnitude.Load(), 0), math.MaxUint32)),
	}
	// The interest center is the shared position of a cursor this instance
	// simulates — the shared store's, not the D-18 prediction, which no
	// shared-profile read may reach and which would say nothing more here.
	for i := range parameter.MaxPlayers {
		cursor := s.world.Resources.Player.Slot(uint8(i))
		if cursor == 0 || !s.world.SimulatesLocally(cursor) {
			continue
		}
		if pos, ok := s.world.Positions.GetPosition(cursor); ok {
			r.CursorX, r.CursorY, r.HasCursor = int32(pos.X), int32(pos.Y), true
		}
		break
	}
	return r
}

// drain translates one tick's transport notifications into events: one poll, and a
// viewer's every one, since its tick runs from all its feed carried for it.
func (s *NetworkSystem) drain(p engine.NetworkPort) {
	_, follows := p.(engine.FollowingPort)
	for s.drainWith(p, p.Drain) == len(s.buf) && follows {
	}
}

// DrainOffTick translates what the endpoint already holds without the poll
// counting as a tick, so a manifest, request or repair is acted on at the tick it
// describes rather than at the next one, and reports a hold landed for its caller
// to settle. Caller MUST hold updateMutex.
func (s *NetworkSystem) DrainOffTick() (settle bool) {
	p := s.port()
	if p == nil || !s.enabled {
		return false
	}
	s.refreshLink(p)
	// A viewer's feed closing the tick past its own is its host going on, which a
	// held viewer hears nowhere else: its ticks, and so its feed's, are stopped
	if f, ok := p.(engine.FollowingPort); ok && f.Ready(s.localTick()+1) {
		if r := s.world.Resources.Network; r != nil && r.OnAuthorityAhead != nil {
			r.OnAuthorityAhead()
		}
	}
	poll := p.Drain
	if off, ok := p.(engine.OffTickDrainPort); ok {
		poll = off.DrainOffTick
	}
	s.drainWith(p, poll)
	s.release(p)
	return s.landLateHold()
}

// drainWith is one poll of the endpoint, whichever door it came through, and
// returns how many notifications it took.
func (s *NetworkSystem) drainWith(p engine.NetworkPort, poll func([]link.Inbound) int) int {
	s.takeAhead()
	n := poll(s.buf[:])
	for i := range n {
		if !s.enabled {
			return 0
		}
		in := &s.buf[i]
		switch in.Kind {
		case link.InboundConnect:
			if int(in.Peer) >= 0 && int(in.Peer) < participantSlots {
				if in.Served {
					s.served[in.Peer] = true
					s.noteDown(uint32(in.Peer))
				}
				// A mark no departure crossed for ends as its participant is back, and one of a
				// participant crossed out as its arrival applies, which a held authority sends
				// none of: a join through this guest is in again to it
				if in.Served && !s.isCoordinator() || !s.Gone(uint32(in.Peer)) {
					s.departed[in.Peer] = false
				}
				s.closed[in.Peer] = false
			}
			s.world.PushLocal(event.EventNetworkConnect, &event.NetworkConnectPayload{PeerID: uint32(in.Peer)})
			s.world.LatchSession()
		case link.InboundDisconnect:
			down := s.down(uint32(in.Peer)) // read before the link is forgotten
			if int(in.Peer) >= 0 && int(in.Peer) < len(s.served) {
				s.served[in.Peer] = false
			}
			s.world.LatchSession()
			s.world.PushLocal(event.EventNetworkDisconnect, &event.NetworkDisconnectPayload{PeerID: uint32(in.Peer)})
			dropped := s.reportDisconnect(uint32(in.Peer), p.PeerCount())
			if int(in.Peer) >= 0 && int(in.Peer) < len(s.closed) && s.closed[in.Peer] {
				continue // closed here as its departure applied: no departure of another
			}
			// Only the instance a participant is behind speaks for its link: another
			// link's loss leaves it carried, and a notice would close every link it has
			if down {
				s.noticeDeparture(uint32(in.Peer), dropped)
			}
		case link.InboundMessage:
			s.dispatchMessage(uint32(in.Peer), in.Msg)
		}
	}
	return n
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

// Coordinator-only artifacts are accepted from the current authority, including
// a successor after handoff.
func (s *barrier) isCoordinator() bool {
	s.mu.Lock()
	local := s.localSource
	s.mu.Unlock()
	return local != 0 && local == s.authorityParticipant()
}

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

// publishConnectionTelemetry exposes the poll endpoint and D-14 latch state.
func (s *NetworkSystem) publishConnectionTelemetry(p engine.NetworkPort) {
	peers, state := 0, "off"
	if session := s.world.Session(); p == nil && s.world.FollowsJournal() && s.world.SessionShared() {
		peers, state = int(session.Peers), session.Link
	} else if p != nil {
		peers, state = p.PeerCount(), engine.LinkState(p, session.SeatsOnly)
	}
	latched := s.world.SessionShared()
	s.statPeers.Store(int64(peers))
	s.statConnected.Store(peers > 0)
	s.statConnection.StoreIfChanged(state)
	s.statMapLatched.Store(latched)
	s.world.Resources.Status.Bools.Get("context.map_locked").Store(
		s.world.Resources.Config.CropOnResize && latched)
}

// dispatchMessage admits the steady-state message kinds the domain model defines:
// the D-3 artifact epoch and the D-13 owner-authored sync.
// Raw participant input is not one of them — a peer sends the resolved artifact,
// never the keystroke that produced it — so an unrecognized type is counted and
// discarded rather than translated.
func (s *NetworkSystem) dispatchMessage(from uint32, msg *link.Message) {
	if msg == nil {
		return
	}
	switch msg.Type {
	case network.MsgEvent:
		s.scheduleCrossings(from, msg.Payload)
	case network.MsgStateSync:
		s.scheduleCursorState(from, msg.Payload)
	case network.MsgPlayerDomain:
		// A feed's alone: nobody playing is sent another's player domain (D-2)
		if r := s.world.Resources.Network; r != nil && r.OnPlayerFrame != nil && s.world.Watches() {
			r.OnPlayerFrame(msg.Payload)
		} else {
			s.statDrop.Add(1)
		}
	case link.MsgBundle:
		err := link.Unbundle(msg.Payload, func(kind link.MessageType, body []byte) {
			if network.Bundles(kind) {
				s.dispatchMessage(from, &link.Message{Type: kind, Payload: body})
			} else {
				s.statDrop.Add(1)
			}
		})
		if err != nil {
			s.statDrop.Add(1)
		}
	case network.MsgDisconnect:
		s.receiveDeparture(from, msg.Payload)
	case network.MsgStateCorrection:
		s.receiveCorrection(from, msg.Payload)
	case network.MsgStateManifest, network.MsgStateRequest, network.MsgStateShard,
		network.MsgStateUnserved:
		s.receiveSelective(msg.Type, from, msg.Payload)
	case network.MsgSessionRestart:
		s.receiveSessionRestart(from, msg.Payload)
	case network.MsgRelayJoin, network.MsgRelayAdmit:
		// Neither floods: a relay asks on its own link and is answered on it.
		if r := s.world.Resources.Network; from != 0 && r != nil && r.OnRelayJoin != nil {
			r.OnRelayJoin(uint8(msg.Type), from, msg.Payload)
		}
	case network.MsgAuthorityReport, network.MsgAuthorityHandoff, network.MsgPeerList:
		// The address map travels with the succession it exists for: same term
		// gate, same flood, same session layer deduplicating by term and
		// participant. It says nothing about the world, so nothing here reads it.
		s.receiveAuthority(msg.Type, from, msg.Payload)
	default:
		s.statDrop.Add(1)
	}
}

// receiveCorrection queues a complete authoritative body for installation between
// ticks: draining holds the world lock an install takes itself. Its chunks come where
// exchanges says, so the authority takes none, and describe no tick past the horizon. A
// malformed transfer resets the assembly, because every keyframe is self-sufficient and
// the recovery is the next one.
func (s *NetworkSystem) receiveCorrection(from uint32, body []byte) {
	if !s.exchanges(network.MsgStateCorrection, from) {
		s.statForged.Add(1)
		return
	}
	asm := &s.snapshot
	admitted, done, err := asm.AddChunk(body, s.localRun()+1, s.Horizon())
	if errors.Is(err, link.ErrSnapshotAhead) {
		s.statRefusedTick.Add(1)
		return
	}
	if err != nil {
		*asm = link.SnapshotAssembly{}
		s.statDrop.Add(1)
		s.world.Log().Warn("converge", "msg", "correction chunk refused", "peer", from, "error", err.Error())
		return
	}
	if !admitted {
		s.statDuplicates.Add(1)
		return
	}
	// Passed on to the participants behind this instance, as every committed
	// artifact is: without it a relayed session would have crossings but no
	// corrections.
	if s.sendDown(from, network.MsgStateCorrection, body, 0, nil) {
		s.statRelayed.Add(1)
	}
	if !done {
		return
	}
	// The completed transfer is kept rather than cleared: it is what recognizes a
	// copy that still arrives by a second path.
	_, whole := asm.Result()
	s.statCorrections.Add(1)
	if r := s.world.Resources.Network; r != nil && r.OnCorrection != nil {
		r.OnCorrection(from, whole)
	}
}

// receiveSelective queues a manifest, request, repair or refusal for the session
// layer, outside the world lock. None is flooded: a repair reaching a peer that did
// not ask names pages it retains nothing for, so forwarding a manifest is a
// retention decision the session layer makes (Corrections.forwardManifest).
func (s *NetworkSystem) receiveSelective(kind link.MessageType, from uint32, body []byte) {
	if !s.exchanges(kind, from) {
		s.statForged.Add(1)
		return
	}
	if r := s.world.Resources.Network; r != nil && r.OnSelective != nil {
		r.OnSelective(uint8(kind), from, body)
	}
}

// exchanges reports whether the link from may bring one kind of correction artifact: a
// request where that link is behind this instance, all else on its way up, so never at
// the authority. With no way up an index and a body are read off any link, as a
// succession frame is: a later host's come beside its record, before that is adopted, or
// are how a run whose relay went over to it hears of its term.
func (s *NetworkSystem) exchanges(kind link.MessageType, from uint32) bool {
	switch {
	case from == 0 || kind != network.MsgStateRequest && s.isCoordinator():
		return false
	case kind == network.MsgStateRequest:
		return s.down(from)
	case kind == network.MsgStateManifest || kind == network.MsgStateCorrection:
		return s.WayUp(from) || s.up() == 0
	}
	return s.WayUp(from)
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

// receiveAuthority queues a succession frame for the session layer, which dedupes
// by term and participant and decides what to relay. These flood: a survivor two
// links from the lost authority learns of the loss only from reports crossing it.
// One crossed out is heard on a link that stands, opened since: a departure closes
// its participant's as it applies, and a survivor walks back on the next.
func (s *NetworkSystem) receiveAuthority(kind link.MessageType, from uint32, body []byte) {
	if from == 0 || int(from) < 0 || int(from) >= len(s.departed) || s.departed[from] && !s.linked(from) {
		s.statDrop.Add(1)
		return
	}
	if r := s.world.Resources.Network; r != nil && r.OnAuthority != nil {
		r.OnAuthority(uint8(kind), from, body)
	}
}

// receiveSessionRestart hands the authority's rebuild notice to the session layer.
// Only the authority's own is taken: a participant that could make its peers tear
// down and redial on demand is a participant that could empty a session, and the
// term already names which one of them speaks for it.
func (s *NetworkSystem) receiveSessionRestart(from uint32, addr []byte) {
	r := s.world.Resources.Network
	if r == nil || r.OnSessionRestart == nil {
		return
	}
	if from == 0 || from != r.Authority.Load() {
		s.statDrop.Add(1)
		return
	}
	to := string(addr)
	if link.PlainLine(to, link.PlainLineMax) != to {
		s.statDrop.Add(1) // a host's doors, which print on a line
		return
	}
	r.OnSessionRestart(from, to)
}

// publishTransportLoss exposes frames the link lost outside the barrier: inbound ones
// past a participant's share of the port's queue, each of which closed its link, and
// outbound ones a peer's send queue refused, which silently desynchronize two
// instances. A new loss is logged as well as counted.
func (s *NetworkSystem) publishTransportLoss(p engine.NetworkPort) {
	if p == nil {
		return
	}
	loss, ok := p.(interface {
		Dropped() uint64
		Refused() uint64
	})
	if !ok {
		return
	}
	in, out := loss.Dropped(), loss.Refused()
	s.statLostIn.Store(int64(in))
	s.statLostOut.Store(int64(out))
	if in == s.lastLostIn && out == s.lastLostOut {
		return
	}
	s.world.Log().Warn("net", "msg", "transport loss",
		"inbound_dropped", in, "outbound_refused", out)
	s.lastLostIn, s.lastLostOut = in, out
}

// publishLinkBytes exposes what the links carried, by kind before the stream's
// deflate and on the wire after it: the reading the netcode is planned by, which
// an in-process mesh, which deflates nothing, has no figures for.
func (s *NetworkSystem) publishLinkBytes(p engine.NetworkPort) {
	totals, ok := p.(interface{ LinkTotals() link.LinkTotals })
	if !ok {
		return
	}
	t := totals.LinkTotals()
	for k, stat := range s.statSentKind {
		stat.Store(int64(t.Framed[k]))
	}
	s.statWireOut.Store(int64(t.WireOut))
	s.statWireIn.Store(int64(t.WireIn))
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

// flushCrossings freezes the epoch under the producer lock, so concurrent crossings
// belong wholly to one marker. After an install moved the epoch past completedTick, a
// sent epoch's frames would be discarded as duplicates, so they wait for the next unsent
// one; a returning run's wait for its authority to close the tick its place last changes at,
// or would be forgotten with what came before.
func (s *NetworkSystem) flushCrossings(p engine.NetworkPort, completedTick uint64, active bool) {
	early := active && s.authorityTick < s.placeAt && !s.isCoordinator()
	s.mu.Lock()
	dropped := s.encodeErr
	s.encodeErr = 0
	if active && completedTick < s.productionEpoch {
		s.mu.Unlock()
		if dropped != 0 {
			s.statDrop.Add(dropped)
		}
		return
	}
	epoch := s.productionEpoch
	pending := s.crossings
	if early {
		pending = nil
		// The epoch each is to go out in, which says whether an authority returned it
		next := max(epoch, completedTick+1)
		for i := range s.suffix {
			if rec := &s.suffix[i]; rec.produced == epoch {
				rec.produced = next
			}
		}
		for i := range s.scheduled {
			if a := &s.scheduled[i]; a.source == s.localSource && a.produced == epoch {
				a.produced = next
			}
		}
	} else {
		s.crossings = nil
	}
	s.productionEpoch = max(epoch, completedTick+1)
	source := s.localSource
	s.mu.Unlock()

	if dropped != 0 {
		s.statDrop.Add(dropped)
	}
	if !active {
		if len(pending) != 0 {
			s.statDrop.Add(int64(len(pending)))
		}
		return
	}
	// The barrier can own a tick that has nobody to send it to: a lobby still
	// waiting with no audience, a session whose peers have all left, a viewer's or a
	// run being reproduced. The artifacts still apply locally at their own tick.
	if p == nil || !p.IsRunning() || s.world.Watches() || p.PeerCount() == 0 && s.feed() == nil {
		return
	}
	body, err := event.EncodeWireBatch(event.WireBatch{
		Source: source, Run: s.localRun(), Term: s.term(), Authority: s.authorityParticipant(), ProducedTick: epoch,
		Frames: pending, Leaf: s.leaf(),
	})
	if err != nil {
		s.statDrop.Add(int64(len(pending)))
		s.world.Log().Warn("net", "msg", "frames not encoded", "frames", len(pending), "error", err.Error())
		return
	}
	s.search.offers[epoch%uint64(len(s.search.offers))] = offer{epoch: epoch, on: s.sendOwn(p, network.MsgEvent, body, epoch)}
	s.statSent.Add(int64(len(pending)))
}

// scheduleCrossings admits one production epoch. The authority commits a guest's
// raw epoch — on time as stamped, late at its own next tick, past its share of a
// tick at the next with room, too late as void — and relays the committed copy;
// every other instance applies another's crossings only as committed and passes a
// raw epoch on toward the authority: nobody lands an action at a tick it did not choose.
func (s *NetworkSystem) scheduleCrossings(from uint32, body []byte) {
	batch, err := event.DecodeWireBatch(body)
	if err != nil {
		s.statDrop.Add(1)
		s.world.Log().Warn("net", "msg", "frame not decoded", "error", err.Error())
		return
	}
	if batch.Source == 0 || int(batch.Source) < 0 || int(batch.Source) >= len(s.epochs) {
		s.statDrop.Add(int64(max(1, len(batch.Frames))))
		return
	}
	if s.otherAuthority(from, batch) || !s.mayBring(from, network.MsgEvent, batch) {
		return
	}
	local, authority := s.participantID(), s.authorityParticipant()
	raw := !batch.Committed && batch.Source != authority
	committing := raw && local == authority
	if raw {
		s.noteDown(from) // one of the last game's too, whose sender is told of this one so
	}
	if s.otherRun(from, network.MsgEvent, body, batch) {
		return
	}
	if batch.Source == authority {
		s.noteOwnRoster(batch.Frames) // ahead of any window: a refused epoch's world still comes
		s.noteAuthorityTick(batch.ProducedTick)
	}
	if batch.Source == local && !s.superseding() {
		// Committed and returned: those behind this instance need it once, it
		// measures the path to the authority, and it names one where there is none.
		if s.noteOwnCommit(batch) {
			s.adoptRelay(batch.ProducedTick)
			if batch.Leaf && !s.leaf() { // made with nobody behind, it came back as its age alone
				own := func(b event.WireBatch) bool { return b.Source == local && b.ProducedTick == batch.ProducedTick }
				if held := s.PendingAfter(0); slices.ContainsFunc(held, own) {
					batch.Frames = held[slices.IndexFunc(held, own)].Frames
				}
			}
			s.forwardDown(from, network.MsgEvent, batch)
		}
		return
	}

	// The forward window, applied before the epoch window rather than after it. An
	// epoch from beyond the horizon is refused without being admitted, so it
	// neither reserves a schedule entry nor advances this source's high-water mark.
	horizon := s.localTick() + parameter.NetworkApplyWindowTicks
	if batch.ProducedTick > horizon {
		s.statRefusedTick.Add(int64(max(1, len(batch.Frames))))
		return
	}
	if raw && !committing {
		s.mu.Lock()
		fresh := s.rawEpochs[batch.Source].admit(batch.ProducedTick, parameter.NetworkEpochWindow)
		s.mu.Unlock()
		s.statUncommitted.Add(1)
		if fresh {
			s.noteCarrier(batch.Source, from)
			s.relayRaw(network.MsgEvent, batch)
		}
		return
	}

	next := s.localTick() + 1 // the tick a committing authority applies a late crossing at
	s.mu.Lock()
	admitted := s.epochs[batch.Source].admit(batch.ProducedTick, parameter.NetworkEpochWindow)
	installed, superseded, refused, overflowed, late, void, repeated := 0, 0, 0, 0, 0, 0, 0
	sourceFence := s.snapshotFences.Seq(link.PeerID(batch.Source))
	held, heldBytes, arrivedLate := 0, 0, false
	if admitted {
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
					s.settleOwed += s.passLocked(a) // no capture goes in the journal with it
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
	}
	s.mu.Unlock()
	if admitted && batch.Source == authority {
		s.observeAuthorityEpoch(batch.ProducedTick)
		s.heard(authority) // a guest's news of it, which one whose loop stalled sends none of
		if r := s.world.Resources.Network; r != nil && r.OnAuthorityAhead != nil && batch.ProducedTick > s.localTick() {
			r.OnAuthorityAhead()
		}
	}
	if committing && admitted {
		s.heard(batch.Source)
		s.noteCarrier(batch.Source, from)
		// A departure closes its participant's link as it applies, so one opened since, not
		// what that one had sent, brings a run that plays on, as one no relay carried did
		if r := s.world.Resources.Network; r != nil && r.OnReturn != nil && from == batch.Source && !s.closed[from] && s.away(from) && s.Waits(from) {
			r.OnReturn(from)
		}
	}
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
		s.settleArrival()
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

	if !admitted {
		s.statDuplicates.Add(1)
		return
	}
	// A void frame applies nowhere else, so it is not relayed; its fence closes here.
	batch.Frames = slices.DeleteFunc(batch.Frames, func(f event.ScheduledWireFrame) bool { return f.Frame.Event == event.EventNone })
	if committing {
		batch.Age = int64(next) - int64(batch.ProducedTick)
	}
	s.relayCommitted(from, committing, network.MsgEvent, batch)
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

// unheard reports that no epoch of this instance's came back committed for longer than
// one may stand uncommitted.
func (s *barrier) unheard() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.productionEpoch > s.ownCommitted.newest()+parameter.NetworkCommitLateTicks
}

// leaveRelay has the relay this instance follows, where it is id, be its way up no more.
func (s *relayTree) leaveRelay(id uint32) {
	if s.relay == id {
		s.relay = 0
	}
	if r := s.world.Resources.Network; r != nil && r.Relay == id {
		r.Relay = 0 // which refreshLink reads a relay of none back from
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

// release sends each link what a drain or the tick's close left it, as one frame.
func (s *NetworkSystem) release(p engine.NetworkPort) {
	if b, ok := p.(engine.BundlingPort); ok {
		b.Release()
	}
}

// mayBring reports whether link from may bring batch, which both intakes ask before
// reading anything else it says. What the authority made or committed comes on the way up;
// with none, so does the copy of an epoch this run offered (adoptRelay), and off a link it
// tried the next game's epoch. A raw artifact comes on its source's ingress, and to a guest
// on a link it carries. A refusal is counted, as claimed or as a second path's copy.
func (s *NetworkSystem) mayBring(from uint32, kind link.MessageType, batch event.WireBatch) bool {
	local, authority := s.participantID(), s.authorityParticipant()
	raw, own := !batch.Committed && batch.Source != authority, batch.Source == local
	taken, width := &s.epochs[batch.Source], uint64(parameter.NetworkEpochWindow)
	switch {
	case raw && own:
		// Back round the mesh, or the run's before in this one's place. Off the relay this run
		// follows, or off any while none of its epochs comes back committed, it went round
		// runs that each follow the next, and none of them has a way up
		if from == s.relay || s.unheard() {
			s.leaveRelay(s.relay)
		}
		return false
	case raw && local != authority && !s.carries(from):
		s.statUncarried.Add(1)
		return false
	case raw && from != 0 && from == s.ingress(batch.Source, from), !raw && s.WayUp(from):
		return true
	case raw && local != authority:
		taken = &s.rawEpochs[batch.Source]
	case batch.Source == authority && kind == network.MsgEvent && batch.Run > s.localRun() && s.up() == 0 && s.search.tried(from):
		return true // none of this game's epochs comes back to find a path by, once a later is under way
	case !raw && own && !s.superseding():
		if kind == network.MsgEvent && s.search.on(batch.ProducedTick) != 0 && !s.search.letGo[from] {
			return true
		}
		taken, width = &s.ownCommitted, parameter.NetworkSequenceWindow
	}
	s.mu.Lock()
	dup := taken.has(batch.ProducedTick, width)
	s.mu.Unlock()
	if dup {
		s.statDuplicates.Add(1)
	} else {
		s.statForged.Add(int64(max(1, len(batch.Frames))))
	}
	return false
}

// ingress is the link a raw artifact of source must come on: its own, else its
// carrier's, so a relay answers for its subtree and nobody else can speak for it. One
// gone, or quiet for an epoch window, gives way to the link from; an identity nobody
// holds, one away until its key is back included, has none. Caller MUST hold updateMutex.
func (s *NetworkSystem) ingress(source, from uint32) uint32 {
	on, heard := s.carrier(source, from)
	switch {
	case heard || on == from:
		return on
	case s.CrossedIn(source) && !s.away(source) && !s.world.Resources.Player.Restores(source):
		return from // one a new game is rebuilding may be away, which no cursor says yet
	}
	return 0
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

// CarriedOn names whom a participant with no link here is behind, who may be behind
// another in turn. One that leads nowhere here, itself included, leaves the record as it
// was; zero is a place given back. A departure of its already on its way here leaves the
// one named now. This instance is behind nobody. Caller holds the world lock.
func (s *NetworkSystem) CarriedOn(id, on uint32) {
	if id == s.participantID() || id == on || int(id) < 0 || int(id) >= len(s.carriers) {
		return
	}
	switch {
	case on == 0:
		s.carriers[id] = carrierRecord{}
	case s.lead(on, 0) != 0:
		_, leaving := s.rosterBehind(id)
		s.carriers[id] = carrierRecord{via: on, at: s.localTick(), ahead: leaving}
	}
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

// LeftBehind crosses the departure of a person in whom a relay carried and no link here
// leads to any more, and reports it: nobody else is left to say so, where the loss of a
// link of their own is on its way here (drainWith). Caller holds the world lock.
func (s *NetworkSystem) LeftBehind(id uint32) bool {
	if int(id) >= len(s.carriers) || !s.carriers[id].left && s.carriers[id].via == 0 {
		return false
	}
	return s.CrossedIn(id) && s.Carrier(id) == 0 && !s.seat(id) && !s.Gone(id) && s.announceDeparture(id, 0, false)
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

// noteOwnCommit records an own epoch returned committed, reporting whether this is
// its first copy, and takes the newest one's age at commit, and the worst since
// the last reading, as the lead's. A copy of one this instance has yet to close is
// claimed, and none of its own.
func (s *NetworkSystem) noteOwnCommit(batch event.WireBatch) bool {
	s.mu.Lock()
	made := batch.ProducedTick < s.productionEpoch
	fresh := made && s.ownCommitted.admit(batch.ProducedTick, parameter.NetworkSequenceWindow)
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
	s.mu.Unlock()
	if !made {
		s.statForged.Add(int64(max(1, len(batch.Frames))))
		return false
	}
	if batch.ProducedTick > s.pathEpoch {
		s.pathEpoch, s.pathAge = batch.ProducedTick, batch.Age
	}
	s.pathWorst = max(s.pathWorst, batch.Age)
	return fresh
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

// applyDue publishes due artifacts in the same source/sequence order everywhere.
func (s *NetworkSystem) applyDue(nextTick uint64) {
	s.writeDueStates(nextTick)
	s.rosterDue = [participantSlots]rosterDue{} // a change no handler took is no later tick's
	_, peer := s.dispatch(nextTick, false)
	s.statPeerArtifacts.Store(int64(peer))
	s.statPeerApplied.Store(peer != 0)
}

// landLateHold dispatches a hold whose tick this instance has reached, for its
// caller to settle between two ticks, so it stands where the crossing found it and
// not a tick on. One its host has produced past has ended, and goes. Caller MUST
// hold updateMutex.
func (s *NetworkSystem) landLateHold() bool {
	at := s.localTick()
	s.mu.Lock()
	s.scheduled = slices.DeleteFunc(s.scheduled, func(a barrierArtifact) bool {
		ended := a.frame.Event == event.EventGameHold && a.applyTick <= at && s.holdEndedLocked(a)
		if ended {
			s.scheduledBytes -= frameBytes(a.frame)
		}
		return ended
	})
	s.mu.Unlock()
	local, peer := s.dispatch(at, true)
	return local+peer > 0
}

// applyOrder is the order artifacts apply in on every instance.
func applyOrder(a, b barrierArtifact) int {
	return cmp.Or(cmp.Compare(a.applyTick, b.applyTick), cmp.Compare(a.source, b.source), cmp.Compare(a.frame.Seq, b.frame.Seq))
}

// dispatch pushes the artifacts scheduled at or before tick, or only the holds
// among them, which come late by then, and counts its own and its peers'.
func (s *NetworkSystem) dispatch(tick uint64, holds bool) (local, peer int) {
	s.mu.Lock()
	due := s.due[:0]
	keep := s.scheduled[:0]
	held := 0
	for _, a := range s.scheduled {
		if a.applyTick <= tick && (!holds || a.frame.Event == event.EventGameHold) {
			due = append(due, a)
		} else {
			keep = append(keep, a)
			held += frameBytes(a.frame)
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
	s.scheduled = keep
	s.scheduledBytes = held
	localSource := s.localSource
	s.mu.Unlock()

	retain := s.retain[:0]
	if s.superseding() {
		localSource = 0 // what its identity crossed is the run's it took its place back from
	}
	for _, a := range due {
		if a.void {
			s.noteAppliedFrom(a.source, a.frame.Seq)
			continue
		}
		et, domain := a.frame.Event, a.frame.Domain
		payload, err := a.frame.Decode()
		if err != nil {
			s.statDrop.Add(1)
			continue
		}
		if !s.admissibleFromSource(et, domain, payload, a.source, a.authored) {
			s.statForged.Add(1)
			s.world.Log().Warn("session", "msg", "artifact refused",
				"peer", a.source, "event", event.GetEventName(et), "apply_tick", a.applyTick)
			if a.source == localSource {
				// It never dispatches, and every later sequence would wait behind it
				s.CrossingApplied(a.frame.Seq)
			}
			continue
		}
		if a.applyTick < tick || holds {
			// Committed frames reach a paced guest before their tick, so this counts
			// a guest running ahead of its band; its next correction repairs it.
			s.statLate.Add(1)
		}
		switch p := payload.(type) {
		case *event.ParticipantJoinedPayload:
			d := s.dueFor(p.Participant)
			d.arrivals = append(d.arrivals, a.applyTick)
		case *event.ParticipantDepartedPayload:
			d := s.dueFor(p.Participant)
			d.departures = append(d.departures, a.applyTick)
		case *event.GameSpeedPayload:
			s.rateAt = max(s.rateAt, a.applyTick)
		}
		event.BoundTick(payload, a.applyTick)
		ev := event.GameEvent{Type: et, Payload: payload, Origin: a.origin, Domain: domain}
		if a.source == localSource {
			// The local fence closes at dispatch: a capture read between the
			// schedule and the handlers must not claim an effect the world does
			// not yet hold. The sequence also journals it, whatever produced it.
			ev.CrossingSeq = a.frame.Seq
		}
		s.world.Resources.Event.Queue.PushReady(ev)
		if barrierBound(et) || a.source != localSource {
			retain = append(retain, a)
		}
		if !barrierBound(et) && a.source != localSource {
			// The receive-side half of the capture fence. Recorded after the push
			// rather than before it, so a capture read between two of these cannot
			// claim an effect the world does not yet hold. The local source's half
			// is closed by CrossingApplied instead, once every handler has run.
			s.noteAppliedFrom(a.source, a.frame.Seq)
		}
		if a.source == localSource {
			local++
		} else {
			peer++
		}
	}
	s.retainApplied(retain)
	s.due, s.retain = due[:0], retain[:0]
	s.statAppliedLocal.Add(int64(local))
	s.statAppliedPeer.Add(int64(peer))
	s.statRecv.Add(int64(peer))
	return local, peer
}

// A peer's artifact is of a type a producer sends (crossingRules) in the shape it sends
// it (event.Crosses), never a Shared or Local event made to look applied, from one who
// may author it, the authority, a participant that plays (plays) or any, as no cursor but
// its own (actsAsOwn), and says what its producer sends (holds), read off Shared state
// alone, so every instance answers alike at its tick.
func (s *station) admissibleFromSource(et event.EventType, domain core.Domain, payload any, source uint32, authored bool) bool {
	rule, sent := crossingRules[et]
	if !sent || !event.Crosses(et, domain, payload) {
		return false
	}
	switch rule.by {
	case byAuthority:
		return authored || source == s.authorityParticipant()
	case byPlayer:
		if !s.plays(source) {
			return false
		}
	}
	if rule.actor != nil {
		if actor, sound := rule.actor(s.world, payload); !sound || !s.actsAsOwn(source, actor) {
			return false
		}
	}
	return rule.holds == nil || rule.holds(s.world, source, payload)
}

// plays reports whether source holds a cursor, as a dedicated host and a viewer do
// not. Ownership is shared state, so every instance answers alike at one tick.
// Caller MUST hold updateMutex.
func (s *station) plays(source uint32) bool {
	found := false
	s.world.Components.Cursor.Each(func(_ core.Entity, c *component.CursorComponent) bool {
		found = source != 0 && c.PeerID == source
		return !found
	})
	return found
}

// actsAsOwn reports whether e is no other participant's cursor: source's own, or
// one no participant owns. Ownership is shared state, so every instance refuses the
// same artifacts at the same tick. Caller MUST hold updateMutex.
func (s *station) actsAsOwn(source uint32, e core.Entity) bool {
	c, ok := s.world.Components.Cursor.GetComponent(e)
	return !ok || c.PeerID == 0 || c.PeerID == source
}

// crossingAuthor is who may author a type that crosses.
type crossingAuthor uint8

const (
	byParticipant crossingAuthor = iota // any participant
	byPlayer                            // one that holds a cursor
	byAuthority                         // the session's authority alone
)

// crossingRule is a crossing type's author; where its payload names the cursor it
// acts as, by entity or by roster slot, the reader of that cursor, which also says
// whether the payload is one its producer could have made; and where it names more
// of the world, what holds that to what its producer sends.
type crossingRule struct {
	by    crossingAuthor
	actor func(*engine.World, any) (core.Entity, bool)
	holds func(w *engine.World, source uint32, payload any) bool
}

// crossingRules holds every type a producer sends. One with no row is refused from
// any peer: no participant's simulation crosses it, as the species events every
// instance derives, which move a scenario's machine. The authority's rows are the
// roster's, the clock's, the machine's and the spawns only its script crosses.
var crossingRules = map[event.EventType]crossingRule{
	event.EventParticipantJoined:    {by: byAuthority},
	event.EventParticipantDeparted:  {by: byAuthority},
	event.EventWraithWaitRestart:    {by: byAuthority},
	event.EventGameResetRequest:     {by: byAuthority},
	event.EventGameHold:             {by: byAuthority},
	event.EventGameSpeed:            {by: byAuthority},
	event.EventSessionAnnounce:      {by: byAuthority},
	event.EventFSMTransition:        {by: byAuthority},
	event.EventSwarmSpawnRequest:    {by: byAuthority},
	event.EventQuasarSpawnRequest:   {by: byAuthority},
	event.EventBehaviorSpawnRequest: {by: byAuthority},

	event.EventFSMTransitionRequest: {by: byPlayer},

	event.EventCursorMoveRequest:     {actor: actorEntity(func(p *event.CursorMoveRequestPayload) core.Entity { return p.Entity })},
	event.EventGoldJumpRequest:       {actor: actorEntity(func(p *event.GoldJumpRequestPayload) core.Entity { return p.Entity })},
	event.EventGoldPickup:            {actor: actorEntity(func(p *event.GoldPickupPayload) core.Entity { return p.Entity })},
	event.EventCursorDefeatState:     {actor: actorEntity(func(p *event.CursorDefeatStatePayload) core.Entity { return p.Entity })},
	event.EventEmberSpent:            {actor: actorEntity(func(p *event.HeatBurstPayload) core.Entity { return p.Entity })},
	event.EventSquareHit:             {actor: actorEntity(func(p *event.SquareHitPayload) core.Entity { return p.Entity })},
	event.EventSquareShieldFell:      {actor: actorEntity(func(p *event.SquareHitPayload) core.Entity { return p.Entity })},
	event.EventExplosionRequest:      {actor: actorEntity(func(p *event.ExplosionRequestPayload) core.Entity { return p.Entity }), holds: held(blasts)},
	event.EventExplosionBatchRequest: {actor: actorEntity(func(p *event.ExplosionBatchRequestPayload) core.Entity { return p.Entity }), holds: held(blastsBatch)},
	event.EventCombatAttackAreaCrossingRequest: {actor: actorAttacker(func(p *event.CombatAttackAreaRequestPayload) (owner, emitter core.Entity) {
		return p.OwnerEntity, p.OriginEntity
	}), holds: held(strikesArea)},
	event.EventCombatAttackDirectRequest: {actor: actorAttacker(func(p *event.CombatAttackDirectRequestPayload) (owner, emitter core.Entity) {
		return p.OwnerEntity, p.OriginEntity
	}), holds: held(strikesBody)},
	event.EventCompositeMemberDestroyed: {actor: actorEntity(func(p *event.CompositeMemberDestroyedPayload) core.Entity { return p.Entity })},
	event.EventDrainDefeated:            {actor: actorEntity(func(p *event.DrainDefeatedPayload) core.Entity { return p.Entity })},
	event.EventInputPressed:             {actor: actorSlot(func(p *event.InputPayload) uint8 { return p.Slot })},
	event.EventInputReleased:            {actor: actorSlot(func(p *event.InputPayload) uint8 { return p.Slot })},
	event.EventInputReport:              {actor: actorSlot(func(p *event.InputReportPayload) uint8 { return p.Slot })},

	event.EventDeathBatch:         {by: byPlayer, holds: held(endsGold)},
	event.EventSpeciesLandRequest: {by: byPlayer, actor: actorEntity(func(p *event.SpeciesLandRequestPayload) core.Entity { return p.Cursor }), holds: held(landsFusion)},
	event.EventCombatHealRequest:  {by: byPlayer, holds: held(feeds)},
}

// held reads a payload for the check of what it names; one with none is no producer's
func held[T any](check func(*engine.World, uint32, *T) bool) func(*engine.World, uint32, any) bool {
	return func(w *engine.World, source uint32, p any) bool {
		v, ok := p.(*T)
		return ok && check(w, source, v)
	}
}

// holdsYet reports whether a crossing its handler takes, or an event none crossed, names
// what its rule took it for: one ahead of it in its tick may have made another thing under
// a number nothing stood under as the rule read it.
func holdsYet(w *engine.World, ev event.GameEvent) bool {
	if ev.CrossingSeq == 0 && ev.Origin != event.OriginNetwork {
		return true
	}
	rule := crossingRules[ev.Type]
	return rule.holds == nil || rule.holds(w, 0, ev.Payload)
}

func actorEntity[T any](field func(*T) core.Entity) func(*engine.World, any) (core.Entity, bool) {
	return func(_ *engine.World, p any) (core.Entity, bool) {
		if v, ok := p.(*T); ok {
			return field(v), true
		}
		return 0, true
	}
}

func actorSlot[T any](field func(*T) uint8) func(*engine.World, any) (core.Entity, bool) {
	return func(w *engine.World, p any) (core.Entity, bool) {
		if v, ok := p.(*T); ok {
			slot := field(v)
			return w.Resources.Player.Slot(slot), int(slot) < parameter.MaxPlayers
		}
		return 0, true
	}
}

// actorAttacker reads a combat crossing's owner, which is a cursor, and holds its
// emitter to that cursor or none: a hit's profile is resolved from its emitter, and
// every producer names its own cursor as both, a Shared emitter's hit never crossing.
func actorAttacker[T any](fields func(*T) (owner, emitter core.Entity)) func(*engine.World, any) (core.Entity, bool) {
	return func(w *engine.World, p any) (core.Entity, bool) {
		v, ok := p.(*T)
		if !ok {
			return 0, false
		}
		owner, emitter := fields(v)
		return owner, w.Components.Cursor.HasEntity(owner) && (emitter == 0 || emitter == owner)
	}
}

// publishBarrierTelemetry reports playout lead and epochs that ran before a marker.
func (s *NetworkSystem) publishBarrierTelemetry(nextTick uint64, p engine.NetworkPort) {
	if p == nil || !p.IsRunning() || p.PeerCount() == 0 {
		s.statPeerLag.Store(0)
		return
	}
	// The authority waits on nobody: it commits a late crossing at its next tick
	// (multi-player.md §3.5), so no peer epoch is required of it and it cannot fall
	// behind one.
	if s.isCoordinator() {
		s.statPeerLag.Store(0)
		s.statLag.Store(0)
		s.statStale.Store(false)
		return
	}
	var here [participantSlots]bool
	if a := s.authorityParticipant(); int(a) >= 0 && int(a) < len(here) {
		here[a] = true // it may hold no cursor
	}
	remote := 0
	s.world.Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
		if int(c.PeerID) >= 0 && int(c.PeerID) < len(here) && !s.world.Components.Wraith.HasEntity(e) {
			here[c.PeerID] = true
			if c.Control == component.ControlRemote {
				remote++
			}
		}
		return true
	})
	s.mu.Lock()
	delay := s.delayTicks
	local := s.localSource
	minPeer := uint64(0)
	seen := 0
	for source := 1; source < len(s.epochs); source++ {
		newest := s.epochs[source].newest()
		// A window keeps its source's last epoch, so one gone, whether its departure
		// applied here or a capture held it, would read as a peer falling further behind
		if uint32(source) == local || newest == 0 || !here[source] {
			continue
		}
		if seen == 0 || newest < minPeer {
			minPeer = newest
		}
		seen++
	}
	s.mu.Unlock()

	required := uint64(0)
	if nextTick > delay {
		required = nextTick - delay
	}
	lag := uint64(0)
	if required > minPeer {
		lag = required - minPeer
	}
	s.statPeerLag.Store(int64(lag))
	s.publishStaleness(nextTick)
	// Sources are participants, not links: in a mesh most of them arrive relayed, so
	// the count this instance should hear from is the remote half of the roster
	// rather than the number of peers it happens to be connected to.
	if required != 0 && (seen < remote || lag != 0) {
		s.statRanWithout.Add(1)
	}
}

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

// sendCursorState broadcasts the owner-authored state of every cursor this
// instance simulates (D-13). One message per cursor keeps a late arrival from
// holding up the others.
func (s *ownerSync) sendCursorState(p engine.NetworkPort) {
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

// scheduleCursorState takes an owner-authored sync the way scheduleCrossings takes
// an epoch: the authority commits a guest's raw one to its next tick and relays it,
// and every other instance writes one only as committed, at that tick, so a value
// a stalled owner sends late lands on one tick everywhere. Only one its slot's owner
// made, inside the apply window and the slot's share, moves that slot's sequence on.
func (s *NetworkSystem) scheduleCursorState(from uint32, body []byte) {
	batch, err := event.DecodeWireBatch(body)
	if err != nil || batch.Source == 0 || int(batch.Source) < 0 || int(batch.Source) >= participantSlots {
		s.statDrop.Add(1)
		return
	}
	if s.otherAuthority(from, batch) || !s.mayBring(from, network.MsgStateSync, batch) || s.otherRun(from, network.MsgStateSync, body, batch) {
		return
	}
	local, authority := s.participantID(), s.authorityParticipant()
	raw := !batch.Committed && batch.Source != authority
	committing := raw && local == authority
	own := batch.Source == local
	if raw {
		s.noteDown(from)
	}
	waits := (!raw || committing) && !own // an own sync is only forwarded
	fresh, horizon := batch.Frames[:0], s.localTick()+parameter.NetworkApplyWindowTicks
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
	if len(fresh) == 0 {
		return
	}
	batch.Frames = fresh
	if raw && !committing {
		s.relayRaw(network.MsgStateSync, batch)
		return
	}
	s.relayCommitted(from, committing, network.MsgStateSync, batch)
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

// networkState is the barrier and session bookkeeping a replay copy carries. The
// correction reassembly and the drain window belong to a transport, which a replay
// copy only stands in for.
type networkState struct {
	crossings                                  []event.ScheduledWireFrame
	scheduled, applied                         []barrierArtifact
	scheduledBytes, suffixBytes                int
	lastApplyCount                             int
	epochs, rawEpochs, seqs                    [participantSlots]window
	ownCommitted                               window
	productionEpoch, crossSeq, appliedCrossSeq uint64
	appliedAhead                               map[uint64]struct{}
	localSource, snapshotAuthority, relay      uint32
	delayTicks, lastApplyTick, snapshotFloor   uint64
	retained                                   uint64
	encodeErr, suffixDropped                   int64
	barrierActive                              bool
	appliedPeerSeq, downAt                     [participantSlots]uint64
	carriers                                   [participantSlots]carrierRecord
	places                                     [participantSlots]placeRecord
	snapshotFences                             link.CrossingFences
	syncSeq, ticks, lostSeq, settleOwed        uint64
	lastSync, stateSeen, rawStateSeen          [parameter.MaxPlayers]uint64
	states                                     []pendingState
	departed, expiring                         [participantSlots]bool
	lost                                       [participantSlots]lostChange
	suffix                                     []localCrossing
	paceSamples                                [parameter.NetworkPaceWindow]int64
	paceCount                                  int
	paceLatest, pathAge                        int64
	paceKnown, paceStale                       bool
	paceSettled, pathEpoch                     uint64
	leadWindow                                 [parameter.NetworkBarrierRenegotiateTicks]uint64
	leadCount, leadPushed                      uint64
	lastLostIn, lastLostOut                    uint64
}

func (s *NetworkSystem) CopyState() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := networkState{
		crossings: slices.Clone(s.crossings), scheduled: slices.Clone(s.scheduled), applied: slices.Clone(s.applied),
		scheduledBytes: s.scheduledBytes, suffixBytes: s.suffixBytes, epochs: s.epochs, rawEpochs: s.rawEpochs,
		seqs: s.seqs, ownCommitted: s.ownCommitted,
		productionEpoch: s.productionEpoch, crossSeq: s.crossSeq, appliedCrossSeq: s.appliedCrossSeq,
		appliedAhead: maps.Clone(s.appliedAhead), localSource: s.localSource, snapshotAuthority: s.snapshotAuthority,
		delayTicks: s.delayTicks, lastApplyTick: s.lastApplyTick, snapshotFloor: s.snapshotFloor,
		lastApplyCount: s.lastApplyCount, retained: s.retained,
		encodeErr: s.encodeErr, suffixDropped: s.suffixDropped, barrierActive: s.barrierActive.Load(),
		appliedPeerSeq: s.appliedPeerSeq, downAt: s.downAt, carriers: s.carriers, relay: s.relay, snapshotFences: slices.Clone(s.snapshotFences),
		syncSeq: s.syncSeq, ticks: s.ticks, lostSeq: s.lostSeq, lastSync: s.lastSync, stateSeen: s.stateSeen,
		rawStateSeen: s.rawStateSeen, states: clonePendingStates(s.states), departed: s.departed, expiring: s.expiring,
		lost: s.lost, places: s.places, settleOwed: s.settleOwed,
		suffix:      slices.Clone(s.suffix),
		paceSamples: s.paceSamples, paceCount: s.paceCount, pathAge: s.pathAge,
		paceLatest: s.paceLatest, paceKnown: s.paceKnown, paceStale: s.paceStale, paceSettled: s.paceSettled, pathEpoch: s.pathEpoch,
		leadWindow: s.leadWindow, leadCount: s.leadCount, leadPushed: s.leadPushed,
		lastLostIn: s.lastLostIn, lastLostOut: s.lastLostOut,
	}
	return c
}

func (s *NetworkSystem) RestoreState(v any) error {
	c := v.(networkState)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.crossings, s.scheduled, s.applied = slices.Clone(c.crossings), slices.Clone(c.scheduled), slices.Clone(c.applied)
	s.scheduledBytes, s.suffixBytes, s.epochs, s.rawEpochs = c.scheduledBytes, c.suffixBytes, c.epochs, c.rawEpochs
	s.seqs, s.ownCommitted = c.seqs, c.ownCommitted
	s.productionEpoch, s.crossSeq, s.appliedCrossSeq = c.productionEpoch, c.crossSeq, c.appliedCrossSeq
	s.appliedAhead, s.localSource, s.snapshotAuthority = maps.Clone(c.appliedAhead), c.localSource, c.snapshotAuthority
	if s.appliedAhead == nil {
		s.appliedAhead = make(map[uint64]struct{})
	}
	s.delayTicks, s.lastApplyTick, s.snapshotFloor = c.delayTicks, c.lastApplyTick, c.snapshotFloor
	s.lastApplyCount, s.retained = c.lastApplyCount, c.retained
	s.encodeErr, s.suffixDropped = c.encodeErr, c.suffixDropped
	s.barrierActive.Store(c.barrierActive)
	s.appliedPeerSeq, s.downAt, s.carriers = c.appliedPeerSeq, c.downAt, c.carriers
	s.relay, s.snapshotFences = c.relay, slices.Clone(c.snapshotFences)
	s.syncSeq, s.ticks, s.lostSeq, s.lastSync = c.syncSeq, c.ticks, c.lostSeq, c.lastSync
	s.stateSeen, s.rawStateSeen, s.states, s.departed = c.stateSeen, c.rawStateSeen, clonePendingStates(c.states), c.departed
	s.expiring, s.lost, s.places, s.settleOwed = c.expiring, c.lost, c.places, c.settleOwed
	s.suffix = slices.Clone(c.suffix)
	s.paceSamples, s.paceCount, s.pathAge = c.paceSamples, c.paceCount, c.pathAge
	s.paceLatest, s.paceKnown, s.paceStale, s.paceSettled, s.pathEpoch = c.paceLatest, c.paceKnown, c.paceStale, c.paceSettled, c.pathEpoch
	s.leadWindow, s.leadCount, s.leadPushed = c.leadWindow, c.leadCount, c.leadPushed
	s.lastLostIn, s.lastLostOut = c.lastLostIn, c.lastLostOut
	return nil
}

func clonePendingStates(states []pendingState) []pendingState {
	out := slices.Clone(states)
	for i := range out {
		if p := out[i].payload; p != nil {
			cp := *p
			cp.WeaponCharges, cp.WeaponCooldown = slices.Clone(p.WeaponCharges), slices.Clone(p.WeaponCooldown)
			out[i].payload = &cp
		}
	}
	return out
}
