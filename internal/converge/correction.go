package converge

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/vlog"
	"github.com/lixenwraith/vif/pkg/linkpace"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Corrections is one instance's half of the correction protocol. A run is a host or
// a guest, not both, so the two field sets are never both live; one object makes
// "this run is in a session" one lifetime rather than two that can disagree.
type Corrections struct {
	inst Instance
	tel  snapshot.Telemetry
	log  *vlog.Log

	// authority is the term gate and the succession. It decides whether an
	// artifact may be acted on and whether this instance is the one publishing;
	// this decides what is published and what is installed.
	authority *Authority

	// run is the game run every tick below was read in; see followRun.
	run atomic.Uint64

	// publishMu serializes every world read a capture makes, so a join re-uses a
	// keyframe fresh enough and two joins arriving together share one read. It also
	// owns the per-peer schedule, so a peer's plan and the capture it is planned
	// against cannot be read a decision apart. Both encodings of the baseline are
	// replaced with it; a nil one is encoded on first use.
	publishMu   sync.Mutex
	baseline    snapshot.SharedCapture // last keyframe published; every delta names its tick
	keyBody     []byte                 // that keyframe encoded, which a join and a fallback send alike
	haveKey     bool
	lastKeyTick uint64 // the tick that keyframe describes

	// sizes is the measured wire cost of each shape. At the storm high water a
	// keyframe is ~15.4 KiB against ~7.1 KiB for a delta, far enough apart that one
	// number would misprice the operating point.
	sizes     linkpace.Sizes
	haveSizes bool

	// bounds is the envelope every peer's controller moves inside, resolved once
	// so a session cannot hold two ideas of where its floor is.
	bounds linkpace.Bounds

	// peers is one publisher per directly linked participant: its controller, its
	// operating point, and the tick it is next due. A relayed participant has no
	// entry; it rides the schedule of whichever neighbor forwards to it.
	peers map[uint32]*peerPublisher

	// The operating point as last decided. base is the publication timeline's
	// granularity — the fastest peer's cadence — and keyPeriod the ticks between
	// whole worlds, session-wide because every guest holds the keyframe a delta names.
	base          uint64
	keyPeriod     uint64
	breached      bool
	saidFloor     bool
	saidUnrelayed bool
	nextBroadcast uint64
	heldRound     bool // a round went out for the hold standing at heldTick; see publishRound
	heldTick      uint64

	// driven marks a run whose caller paces the cadence itself. Two publishers on one
	// cadence leave the receiver holding a world newer than the one the driver was
	// describing, so the first driven publish retires the pump.
	driven atomic.Bool

	// inbox holds reassembled correction bodies a guest has not applied yet: written as a
	// tick drains the last chunk or a viewer's feed brings one, read between two ticks by
	// whatever drives this instance. It holds nothing but bytes and their link.
	inboxMu sync.Mutex
	inbox   []received
	dropped int64

	// installed is the guest's baseline: the last capture that reached it whole; a delta
	// naming any other tick is counted rather than applied. keyTick is the receiving end of
	// the convergence floor, the last whole authoritative world installed or proved here, so
	// the distance from it to now is whether the floor is met; refusedAt is the tick a
	// failed install last had a whole world asked for at.
	installedMu    sync.Mutex
	installed      snapshot.SharedCapture
	haveBase       bool
	lastInstalled  uint64
	keyTick        uint64
	haveKeyTick    bool
	refusedAt      uint64
	haveRefused    bool
	guestBreached  bool
	saidGuestFloor bool

	// held is the playout buffer: a resolved correction whose authority tick this
	// instance has not reached yet, kept until it has. At most one waits.
	held       snapshot.SharedCapture
	haveHeld   bool
	heldProved bool // a repair, whose index is answered: its install meets the floor

	// lastProved is the whole world this instance proved the authority's last, kept
	// while a hold stands, no tick closing, for a join arriving once the held tick has
	// been proved.
	lastProved snapshot.SharedCapture
	haveProved bool

	// proving are the joins through this instance waiting for a world it proves
	// the authority's at or past a tick; see ProvedWorld.
	proving []provedWait

	// selective is the manifest exchange's state on whichever side this run is.
	// selectiveMu covers the receiver's half, written by the tick that drained a
	// frame; publishMu covers the host's, which belongs to the publication schedule.
	selectiveMu sync.Mutex
	selective   selectiveState

	// authorityMu covers the succession queue: frames and departures arrive under
	// the world lock and are acted on between two ticks. Same lock-order rule as
	// selectiveMu: a queue an inbound frame appends to may not sit behind
	// publishMu.
	authorityMu sync.Mutex
	authorityIn []authorityFrame
	peersLost   []uint32

	applyMu sync.Mutex
	stop    chan struct{}
	wake    chan struct{}

	// The pump and the corrector are separate lifetimes because one run can be
	// both: a guest that becomes the authority keeps its apply loop and gains a
	// publication cadence. One shared Once would retire whichever started second.
	pumpDone    chan struct{}
	correctDone chan struct{}
	pumpOnce    sync.Once
	correctOnce sync.Once
	closeOnce   sync.Once
}

// peerPublisher is one direct link's schedule. The controller is per peer because
// the link is: two participants on one host can be a LAN cable and a phone, and a
// cadence chosen for the pair is wrong for both.
type peerPublisher struct {
	ctrl    *linkpace.Controller
	plan    linkpace.Plan
	demand  linkpace.Demand
	metrics linkpace.Metrics

	// nextTick is the tick this peer is next due a correction. Keyframes ignore
	// it: a guest that missed one refuses every delta that follows until the next,
	// so one goes to every link that drains it and resets everyone's schedule.
	nextTick uint64

	// saidAt is when this peer was last owed a round it asked for; see sayAgain.
	saidAt time.Time // [wall]

	// near is how many entities the last correction moved stood within the relevance
	// radius of this participant's cursor, share how far that stands above the
	// session's mean in percent. magEWMA is the far end's own recent magnitude, which
	// is what makes a *rise* detectable: a level says how busy the world is, only a
	// rise says the cadence is falling behind it.
	near    int
	share   int
	magEWMA float64
	haveMag bool

	sent    int64
	refused int64

	// The manifest exchange's per-peer standing: the last index sent, the last
	// answered, the newest answer that needed no state — the hash-only correction
	// from the publishing side, which stands as the peer's proof until the floor —
	// and how many have gone unanswered, which decides whether the peer can still be
	// repaired selectively or is owed a whole body.
	manifestTick uint64
	answeredTick uint64
	provedTick   uint64
	silence      int

	// relayed names the participants this peer forwards the index to and holds
	// retention for, with their proofs. The authority cannot see past its own links;
	// the neighbor that can is the one that says so.
	relayed []snapshot.RelayedLeaf

	// wide counts the publications this peer is owed a whole body for because its
	// last repair would have been wider than the world it was repairing toward.
	// It is a property of how far this participant's prediction has drifted rather
	// than of its link, so it decays on its own and the index is tried again.
	wide int

	// capacity is the delivery rate this link showed while it was the limit, which an
	// idle link's rate understates: what a whole body would drain at, and what the
	// plan is priced on (priced); capacityTick is the decision that last read or
	// raised it.
	capacity     float64
	capacityTick uint64

	// flight is the transfer going out to this peer, a frame at a time while its
	// link drains; owed is what it is owed behind that, newest first. Nothing owed is
	// dropped for a busy link: it leaves when the link drains, whatever drives the
	// next round, so a lost or late frame costs a round trip rather than a stall.
	flight owedSend
	owed   *owedSend

	// worldTick is the newest tick this peer had been sent, a whole world's or an index's,
	// as the last frame of its last whole world left, if worldLeft; see answered. wholeTick
	// is the tick of the newest whole world it was owed, the one baseline it is known to hold.
	worldTick, wholeTick uint64
	worldLeft            bool
}

// owedSend is one thing a peer is owed: a correction body in chunks, or one answer
// frame. tick orders it against what else is owed, and whole marks a world a
// partial one may need as its baseline.
type owedSend struct {
	typ    link.MessageType
	frames [][]byte
	tick   uint64
	whole  bool
}

// owe queues s for this peer unless something already going to it supersedes it:
// a whole world in flight no older than s, or anything owed that is newer. Nothing
// partial replaces an owed whole world, which it may need as its baseline.
func (p *peerPublisher) owe(s owedSend) {
	if f := p.flight; f.whole && len(f.frames) > 0 && s.tick <= f.tick {
		return
	}
	if o := p.owed; o != nil && (o.whole && !s.whole || s.tick < o.tick) {
		return
	}
	if p.owed = &s; s.whole {
		p.wholeTick = s.tick
	}
}

// answered reports a whole world on its way to this peer that a request naming tick was
// made without: one owed, one leaving, or one that left behind the index of that tick,
// which the peer reads after it.
func (p *peerPublisher) answered(tick uint64) bool {
	return p.flight.whole && len(p.flight.frames) > 0 || p.owed != nil && p.owed.whole || p.worldLeft && tick <= p.worldTick
}

// drains reports whether this peer's link delivers size bytes within
// SnapshotKeyframeDrain, or has never been measured under a queue.
func (p *peerPublisher) drains(size int64) bool {
	return p.capacity <= 0 || float64(size) <= p.capacity*parameter.SnapshotKeyframeDrain.Seconds()
}

// priced is the measurement the controller prices this peer's plan on at tick: the
// rate the link delivered while it held the frames, read anew whenever it does, and
// doubled each SnapshotLinkCapacityTicks a constrained plan has gone without that,
// so a plan that fits stays instead of creeping back to nominal, and a link that
// improved is offered more until it holds the frames again. Never held: as it is.
func (p *peerPublisher) priced(m linkpace.Metrics, tick uint64) linkpace.Metrics {
	switch {
	case m.Saturated && m.Throughput > 0:
		p.capacity, p.capacityTick = m.Throughput, tick
	case p.capacity <= 0:
		return m
	case p.plan.Constrained && tick-p.capacityTick > parameter.SnapshotLinkCapacityTicks:
		p.capacity, p.capacityTick = 2*p.capacity, tick
	}
	m.Saturated, m.Throughput = true, p.capacity
	return m
}

// newCorrections builds the correction half of a session. It starts nothing: a
// pump belongs to a host and a corrector to a guest, and which this run is only
// becomes true when a transport is attached.
func newCorrections(inst Instance, tel snapshot.Telemetry) *Corrections {
	return &Corrections{
		inst:   inst,
		tel:    tel,
		bounds: cadenceBounds(inst.TickInterval()),
		peers:  make(map[uint32]*peerPublisher),
		base:   parameter.SnapshotCorrectionTicks,
		keyPeriod: parameter.SnapshotCorrectionTicks *
			parameter.SnapshotKeyframeCorrections,
		stop:        make(chan struct{}),
		wake:        make(chan struct{}, 1),
		pumpDone:    make(chan struct{}),
		correctDone: make(chan struct{}),
	}
}

// errRunEnded ends a wait for a world at a tick of a run this instance has left.
var errRunEnded = errors.New("the session started another game")

// provedPoll is how often ProvedWorld looks for a hold or a new game that landed as
// it waited.
const provedPoll = 10 * time.Millisecond

// keyframePoll is how often KeyframeAt looks at a clock that has not yet reached
// the tick a join asked to be described a world at.
const keyframePoll = time.Millisecond

// cadenceBounds is the envelope the correction controller may move inside. It is
// assembled here because the envelope is a linkpace value and pkg may not see
// internal: this is the one place the game's numbers and the controller's contract
// meet, and the one place a test can check they still agree.
func cadenceBounds(tick time.Duration) linkpace.Bounds {
	return linkpace.Bounds{
		TickInterval:        tick,
		MinCadenceTicks:     parameter.SnapshotCadenceMinTicks,
		NominalCadenceTicks: parameter.SnapshotCorrectionTicks,
		MaxCadenceTicks:     parameter.SnapshotCadenceMaxTicks,
		MinKeyframe:         parameter.SnapshotKeyframeMinCorrections,
		NominalKeyframe:     parameter.SnapshotKeyframeCorrections,
		MaxKeyframe:         parameter.SnapshotKeyframeMaxCorrections,
		FloorKeyframeTicks:  parameter.SnapshotFloorKeyframeTicks,
		Utilization:         parameter.SnapshotLinkUtilization,
		UrgentDrift:         parameter.SnapshotUrgentDriftPercent,
		UrgentRelevance:     parameter.SnapshotUrgentRelevancePercent,
		QuietCadence:        parameter.SnapshotCadenceQuietTicks,
		RecoverStepTicks:    parameter.SnapshotCadenceRecoverTicks,
		RecoverStepKeyframe: parameter.SnapshotCadenceRecoverKeyframe,
	}
}

// === host: publication ===

// StartPump runs the host's cadence. Ticks are the unit rather than seconds because
// the cadence is a property of the simulation: a paused or slowed run should not
// keep publishing a world that is not moving.
func (c *Corrections) StartPump() {
	c.pumpOnce.Do(func() { core.Go(c.pump) })
}

// pump publishes on the cadence and whenever a join asks for a keyframe. It runs
// on its own goroutine because the encode, diff and chunking hold no lock and
// would otherwise charge the simulation. The ticker runs at the fastest cadence
// the bounds allow rather than the one in force, and a wake with nothing due reads
// no world — so a peer whose link improved does not wait out the old cadence.
func (c *Corrections) pump() {
	defer close(c.pumpDone)
	interval := parameter.SnapshotCadenceMinTicks * c.bounds.TickInterval
	ticker := time.NewTicker(interval) // [wall] a publication cadence, not a game clock
	defer ticker.Stop()

	for {
		select {
		case <-c.stop:
			return
		case <-c.wake:
		case <-ticker.C:
		}
		if c.driven.Load() {
			continue // this run's caller paces its own corrections
		}
		// The authority's half of the selective exchange. Both halves belong between
		// two ticks — serving hashes and compresses, answering reads a world — and
		// on an interactive host this goroutine is the only thing that is.
		c.Apply()
		if err := c.PublishDue(); err != nil {
			c.log.Warn("converge", "msg", "correction not published", "error", err.Error())
		}
	}
}

// Publish sends the next correction to every peer, whatever their schedule says.
// It is the driven form — a caller that paces its own cadence — and the immediacy
// is the point: a caller that asked for a correction now means now. It also
// retires the pump, so the run has one thing deciding when a correction leaves.
func (c *Corrections) Publish() error {
	c.driven.Store(true)
	return c.publishRound(true)
}

// PublishDue sends to the peers the adaptive schedule has made due. It is what the
// pump calls, and the counterpart of Publish for a driven run: Publish means now,
// this means when the schedule says.
func (c *Corrections) PublishDue() error { return c.publishRound(false) }

// publishRound is one decision and at most one world read. Each peer's controller
// decides from its own link and demand; the session composes those into one
// timeline, base cadence the fastest peer's and keyframe period the longest any
// peer planned, because every peer must hold the keyframe a delta names. One
// capture, one encode, one chunking; what is per peer is who receives it and when.
func (c *Corrections) publishRound(force bool) error {
	port := c.inst.Transport()
	if port == nil || !port.IsRunning() || port.PeerCount() == 0 {
		c.retirePlan()
		return nil
	}

	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	tick := c.followRunLocked().Tick
	// A hold's tick goes out whatever the schedule says, once per hold: a relay
	// proves the held world from it and serves a join through it there (ProvedWorld).
	held := c.inst.Held()
	force = force || held && !(c.heldRound && c.heldTick == tick)
	c.heldRound, c.heldTick = held, tick

	meter, _ := port.(engine.LinkMeasuringPort)
	ids := c.peerIDs(meter)
	if meter == nil {
		// A transport that cannot name its links cannot be scheduled per peer, so
		// the session keeps the nominal operating point and broadcasts. Adaptation
		// improves a measured link; it is not a requirement for a working one.
		return c.publishBroadcast(port, tick, force)
	}
	if len(ids) == 0 {
		c.retirePlanLocked()
		return nil
	}
	c.decideLocked(ids, meter, tick)
	c.releaseLocked(port)

	keyframe := (!c.haveKey || tick >= c.lastKeyTick+c.keyPeriod) && !c.allProvedLocked(ids, tick)
	// A body owed to a link still delivering waits behind it. A keyframe the link
	// could not deliver within SnapshotKeyframeDrain is not sent on schedule: the
	// index and its pages lead it, and a whole world goes on request. A keyframe no
	// due link takes now waits. The round that opens a held game goes whole to all: no
	// epoch waits behind it, and a guest whose own reset is on its way keeps a body alone.
	keySize := c.sizesLocked().Keyframe
	drains := func(id uint32) bool { return held && !c.haveKey || c.peers[id].drains(keySize) }
	due := c.dueLocked(ids, tick, force, keyframe)
	if keyframe && !slices.ContainsFunc(due, func(id uint32) bool { return drains(id) && !c.busyLocked(port, id) }) {
		keyframe, due = false, c.dueLocked(ids, tick, force, false)
	}
	if len(due) == 0 {
		c.publishPlanTelemetryLocked(ids)
		return nil
	}

	cap, err := c.readWorld()
	if err != nil {
		return err
	}

	// One index per publication, whether or not it leads the correction. A keyframe
	// does not carry it, but retention answers a request naming that tick and is this
	// instance's evidence that its world is current if it is ever elected.
	index, err := c.inst.Encoder().Build(cap, c.inst.LocalParticipant())
	if err != nil {
		return fmt.Errorf("correction manifest: %w", err)
	}
	c.retainLocked(cap, index, true)

	// The index leads rather than the body. A peer still answering manifests is repaired
	// selectively, which on a converged link moves no state at all; only the peers the
	// index did not reach, or that answer none, are owed the whole difference. A keyframe,
	// which is the convergence floor, goes alone to the links that drain one; it resets
	// every peer's standing, since the next difference names it.
	indexed, bodyPeers := due, due
	if keyframe {
		indexed = slices.DeleteFunc(slices.Clone(due), drains)
		bodyPeers = slices.DeleteFunc(slices.Clone(due), func(id uint32) bool { return !drains(id) })
		for _, p := range c.peers {
			p.silence, p.wide = 0, 0
		}
	}
	if len(indexed) > 0 {
		owed, mErr := c.publishManifest(port, index, indexed)
		switch {
		case mErr != nil:
			c.log.Warn("converge", "msg", "correction index not published", "error", mErr.Error())
		case !keyframe && c.canAnswerEveryParticipantLocked(ids):
			bodyPeers = owed
		default:
			// A participant nobody can answer is still owed an authority, and the
			// only thing that reaches it is the flood. The index still goes to the
			// direct peers — it is what a relaying neighbor answers, and its answer
			// is how this instance learns the session has become answerable — but
			// the whole body goes out beside it until that is true.
		}
	}

	// No difference is made until a whole world was read in this run for it to name
	body, encodeDur, err := c.encodeBodyLocked(cap, keyframe, keyframe || c.haveKey && len(bodyPeers) > 0)
	if err != nil {
		return err
	}
	var chunks [][]byte
	if len(body) > 0 {
		if chunks, err = link.EncodeSnapshotChunksOf(cap.Header.Run, cap.Header.Tick, uint64(cap.Header.Term), keyframe, body, parameter.SnapshotCorrectionChunkBytes); err != nil {
			return fmt.Errorf("correction chunk: %w", err)
		}
	}

	// Relevance is measured against what this correction actually moves, so it
	// steers the *next* decision rather than this one. A one-cycle loop is the
	// honest shape: the alternative is scoring a delta before computing it.
	near := c.relevanceLocked(cap, keyframe, meter, ids)

	c.scoreRelevanceLocked(ids, near)

	sent := 0
	for _, id := range due {
		p := c.peers[id]
		if slices.Contains(bodyPeers, id) && len(chunks) > 0 {
			p.owe(owedSend{typ: network.MsgStateCorrection, frames: chunks, tick: cap.Header.Tick, whole: keyframe})
			sent++
		}
		p.sent++
		p.nextTick = p.nextDue(tick)
	}
	c.releaseLocked(port)

	var says *snapshot.CorrectionManifest
	if summary := index.Summary(); cap.Header.Held {
		says = &summary
	}
	c.selectiveMu.Lock()
	c.selective.heldIndex = says
	c.selectiveMu.Unlock()
	if !c.inst.Held() {
		c.HoldEnded(port) // as this round was made or went out, and said ahead of it then
	}

	c.recordPublicationLocked(cap, keyframe, body, encodeDur, sent)
	c.publishPlanTelemetryLocked(ids)
	if c.log.On("converge", vlog.LevelDebug) {
		c.log.Debug("converge", "msg", "correction published",
			"tick", cap.Header.Tick, "keyframe", keyframe, "bytes", len(body),
			"chunks", len(chunks), "whole_bodies", sent, "peers", len(due), "of", len(ids),
			"cadence_ticks", c.base, "keyframe_period_ticks", c.keyPeriod,
			"encode_us", encodeDur.Microseconds())
	}
	return nil
}

// publishBroadcast is the unmeasured path: one correction to everyone on the
// nominal schedule, so a transport without link measurement keeps a working
// authority rather than a silent one. Caller MUST hold publishMu.
func (c *Corrections) publishBroadcast(port engine.NetworkPort, tick uint64, force bool) error {
	keyframe := !c.haveKey || tick >= c.lastKeyTick+c.keyPeriod
	if !force && !keyframe && tick < c.nextBroadcast {
		return nil
	}
	cap, err := c.readWorld()
	if err != nil {
		return err
	}
	body, encodeDur, err := c.encodeBodyLocked(cap, keyframe, true)
	if err != nil {
		return err
	}
	chunks, err := link.EncodeSnapshotChunksOf(cap.Header.Run, cap.Header.Tick, uint64(cap.Header.Term), keyframe, body, link.SnapshotChunkBody)
	if err != nil {
		return fmt.Errorf("correction chunk: %w", err)
	}
	for _, chunk := range chunks {
		port.Broadcast(uint8(network.MsgStateCorrection), chunk)
	}
	c.nextBroadcast = tick + c.base
	c.recordPublicationLocked(cap, keyframe, body, encodeDur, 1)
	c.publishPlanTelemetryLocked(nil)
	return nil
}

// encodeBodyLocked encodes one capture into the shape the schedule asked for and
// returns what it cost. A keyframe's bare form, which a join sends, is encoded when a
// join first asks for it. want is false when nobody is owed a body, which the
// selective exchange makes the ordinary case. Caller MUST hold publishMu.
func (c *Corrections) encodeBodyLocked(
	cap snapshot.SharedCapture, keyframe, want bool,
) (body []byte, took time.Duration, err error) {
	if !want {
		return nil, 0, nil
	}
	start := time.Now() // [wall] telemetry only; outside the world lock
	if keyframe {
		body, err = c.inst.Encoder().EncodeCapture(cap)
	} else {
		body, err = snapshot.EncodeCorrectionDelta(snapshot.DiffCapture(c.baseline, cap))
	}
	if err != nil {
		return nil, 0, fmt.Errorf("correction encode: %w", err)
	}
	return body, time.Since(start), nil
}

// recordPublicationLocked folds one publication into the cost model, the baseline
// and the telemetry. bodies is how many peers were sent the whole body, which is
// what the wire total is priced from.
//
// Caller MUST hold publishMu.
func (c *Corrections) recordPublicationLocked(
	cap snapshot.SharedCapture, keyframe bool, body []byte, took time.Duration, bodies int,
) {
	if len(body) > 0 {
		c.recordSizeLocked(keyframe, len(body))
	}
	if keyframe {
		c.baseline, c.keyBody, c.haveKey, c.lastKeyTick = cap, body, true, cap.Header.Tick
	}
	m := c.tel
	m.EncodeUS.Store(took.Microseconds())
	m.Bytes.Store(int64(len(body)))
	m.Sent.Add(1)
	m.SentBytes.Add(int64(len(body)) * int64(bodies))
	if keyframe {
		m.Keyframes.Add(1)
	}
}

// bulkHeld reports whether id's link holds more undelivered bytes than it drains
// within SnapshotBulkQueue past its least round trip and a probe interval, floored
// by SnapshotBulkQueueBytes. Bulk queued behind them delays every epoch after it.
func bulkHeld(port engine.NetworkPort, id uint32) bool {
	meter, ok := port.(engine.LinkMeasuringPort)
	if !ok {
		return false
	}
	m := meter.LinkMetric(id)
	limit := float64(parameter.SnapshotBulkQueueBytes)
	if m.Ready {
		window := m.MinRTT + parameter.NetworkProbeInterval + parameter.SnapshotBulkQueue
		limit = max(limit, m.Throughput*window.Seconds())
	}
	return float64(m.Backlog) > limit
}

// busyLocked reports whether id's link is still delivering a transfer or a backlog.
// Caller MUST hold publishMu.
func (c *Corrections) busyLocked(port engine.NetworkPort, id uint32) bool {
	p := c.peers[id]
	return p != nil && len(p.flight.frames) > 0 || bulkHeld(port, id)
}

// sendOwed queues s for one peer and sends what that peer's link takes now.
func (c *Corrections) sendOwed(port engine.NetworkPort, id uint32, s owedSend) {
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	if p := c.peerLocked(id); p != nil && port != nil {
		p.owe(s)
		c.releaseLocked(port)
	}
}

// release sends every peer what its link takes now; it runs between every two ticks,
// so what a busy link was owed leaves once it drains without waiting on a publication.
func (c *Corrections) release() {
	port := c.inst.Transport()
	if port == nil {
		return
	}
	c.publishMu.Lock()
	c.releaseLocked(port)
	c.publishMu.Unlock()
}

// releaseLocked sends every peer as much of what it is owed as its link takes now,
// a frame at a time while no backlog stands. A refused frame ends that transfer
// rather than continuing into a body that can only reassemble truncated; what is
// owed behind it still goes. Caller MUST hold publishMu.
func (c *Corrections) releaseLocked(port engine.NetworkPort) {
	for id, p := range c.peers {
		for !bulkHeld(port, id) {
			if len(p.flight.frames) == 0 {
				if p.owed == nil {
					break
				}
				p.flight, p.owed = *p.owed, nil
			}
			if !port.Send(id, uint8(p.flight.typ), p.flight.frames[0]) {
				if p.flight.typ == network.MsgStateShard {
					c.tel.ShardsRefused.Add(1)
				}
				if p.flight.whole && p.wholeTick == p.flight.tick {
					p.wholeTick = 0 // cut short, it is no world this peer holds
				}
				p.flight.frames = nil
				p.refused++
				break
			}
			if p.flight.frames = p.flight.frames[1:]; len(p.flight.frames) == 0 && p.flight.whole {
				p.worldTick, p.worldLeft = max(p.flight.tick, p.manifestTick), true
			}
		}
		// What the link did not take waits on it, and a link past the bound would hold
		// the next frame: the session's other frames share it and can keep it there
		// while nothing is owed. The meter reads how long.
		if meter, ok := port.(engine.LinkMeasuringPort); ok {
			meter.ObserveHold(id, len(p.flight.frames) > 0 || p.owed != nil || bulkHeld(port, id))
		}
	}
}

// peerIDs is the participants this instance sends corrections to directly, and
// retires the publishers of the ones that have gone.
func (c *Corrections) peerIDs(meter engine.LinkMeasuringPort) []uint32 {
	if meter == nil {
		return nil
	}
	ids := meter.Peers()
	if len(ids) == 0 {
		return nil
	}
	for id := range c.peers {
		if !slices.Contains(ids, id) {
			delete(c.peers, id)
		}
	}
	return ids
}

// decideLocked takes one decision per peer and composes them into the session's
// timeline. Caller MUST hold publishMu.
func (c *Corrections) decideLocked(ids []uint32, meter engine.LinkMeasuringPort, tick uint64) {
	sizes := c.sizesLocked()
	base, keyPeriod, breached := uint64(0), uint64(0), false

	for _, id := range ids {
		p := c.peerLocked(id)
		if p == nil {
			return
		}
		var m linkpace.Metrics
		if meter != nil {
			m = meter.LinkMetric(id)
		}
		p.metrics = m
		// The magnitude comes back on the peer's own echo: it is how far *that*
		// participant's prediction had drifted when the last correction reached
		// it. What is fed to the controller is the rise rather than the level —
		// see driftPercent — and the relevance beside it is this participant's
		// share of the last correction measured against the session's mean.
		if m.Samples > 0 {
			p.demand = linkpace.Demand{
				Known:     true,
				Drift:     p.driftPercent(m.Magnitude),
				Relevance: p.share,
				Idle:      p.near == 0 && m.Magnitude == 0,
			}
		}
		p.plan = p.ctrl.Update(p.priced(m, tick), sizes, p.demand)
		p.plan.Constrained = p.plan.Constrained || !p.drains(sizes.Keyframe)
		// A long round trip spaces this peer's indexes, so each descent stays retained;
		// spaced past the quiet cadence, the link made the plan worse than any demand.
		if spaced := min(answerSpacing(m.RTT, c.bounds.TickInterval), c.bounds.MaxCadenceTicks); spaced > p.plan.CadenceTicks {
			p.plan.CadenceTicks = spaced
			p.plan.Constrained = p.plan.Constrained || spaced > max(c.bounds.NominalCadenceTicks, c.bounds.QuietCadence)
		}
		p.plan.CadenceTicks = alignedCadence(p.plan.CadenceTicks, c.bounds.MaxCadenceTicks)

		if base == 0 || p.plan.CadenceTicks < base {
			base = p.plan.CadenceTicks
		}
		if period := p.plan.KeyframePeriodTicks(); period > keyPeriod {
			keyPeriod = period
		}
		breached = breached || p.plan.FloorBreached
	}
	if base == 0 {
		base = c.bounds.NominalCadenceTicks
	}
	if keyPeriod == 0 || keyPeriod > c.bounds.FloorKeyframeTicks {
		keyPeriod = c.bounds.FloorKeyframeTicks
	}
	c.base, c.keyPeriod, c.breached = base, keyPeriod, breached
}

// retirePlan clears the operating point once no link is left to plan for, so
// nothing reads the last peer's figures as this session's. A floor breach goes
// with its link rather than recovering, so it is not announced as a recovery.
func (c *Corrections) retirePlan() {
	if c.tel.Links.Load() == 0 && !c.tel.FloorBreached.Load() {
		return
	}
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	c.retirePlanLocked()
}

// retirePlanLocked is retirePlan for a caller that holds publishMu.
func (c *Corrections) retirePlanLocked() {
	c.breached, c.saidFloor = false, false
	c.publishPlanTelemetryLocked(nil)
}

// alignedCadence is cadence raised to a power of two, capped at limit: with every
// peer due at a multiple of its cadence, peers on different cadences share rounds and
// the host's round rate is its fastest peer's rather than the union of them all.
func alignedCadence(cadence, limit uint64) uint64 {
	aligned := uint64(1)
	for aligned < cadence {
		aligned *= 2
	}
	return min(aligned, limit)
}

// nextDue is the first multiple of this peer's cadence after tick.
func (p *peerPublisher) nextDue(tick uint64) uint64 {
	return (tick/p.plan.CadenceTicks + 1) * p.plan.CadenceTicks
}

// answerSpacing is the fewest ticks between two indexes to one peer that keeps the
// tick its page request names retained: a descent crosses the link twice, and the
// ring spans SnapshotManifestRetention-1 of this peer's publications.
func answerSpacing(rtt, tick time.Duration) uint64 {
	trip := uint64((rtt + tick - 1) / tick)
	return (2*trip + parameter.SnapshotManifestRetention - 2) / (parameter.SnapshotManifestRetention - 1)
}

// peerLocked is id's schedule, started at the nominal point on first use; nil only
// when the cadence bounds refuse a controller. Caller MUST hold publishMu.
func (c *Corrections) peerLocked(id uint32) *peerPublisher {
	if p, ok := c.peers[id]; ok {
		return p
	}
	ctrl, err := linkpace.NewController(c.bounds)
	if err != nil {
		// The envelope is a build constant; a controller that will not build is a
		// programming error rather than a link condition, and the session keeps its
		// nominal cadence rather than stopping.
		c.log.Error("converge", "msg", "cadence bounds refused", "error", err.Error())
		return nil
	}
	p := &peerPublisher{ctrl: ctrl, plan: ctrl.Plan()}
	c.peers[id] = p
	return p
}

// sayAgain has id, behind this instance, hear its authority's word though its schedule or a
// hold brings no other: this one, authoring, owes it a round, and a relay sends the newest
// index it can serve. It reports whether id was due an answer: whoever asks does once a pass,
// so half of one bounds what a link costs.
func (c *Corrections) sayAgain(id uint32) (due bool) {
	port, behind := c.links()
	if port == nil || !slices.Contains(behind, id) {
		return false
	}
	now := time.Now() // [wall]
	c.publishMu.Lock()
	p := c.peerLocked(id)
	if due = p != nil && now.Sub(p.saidAt) >= parameter.NetworkRejoinPassInterval/2; due {
		p.saidAt, p.nextTick = now, 0
	}
	c.publishMu.Unlock()
	if c.authority.isAuthority() {
		c.signal()
		return due
	}
	if due {
		c.sayNewest(port, false, id)
	}
	return due
}

// sayNewest sends each of ids, behind this relay, the newest index of its authority's: where
// it can serve what one asks of it, or for its word of a hold, which stands or is over.
func (c *Corrections) sayNewest(port engine.NetworkPort, over bool, ids ...uint32) {
	c.selectiveMu.Lock()
	newest := c.selective.newest
	c.selectiveMu.Unlock()
	if !c.authority.wrote(newest.Header) || !newest.Header.Held && !over && !c.holdsRetention(newest.Header.Tick) {
		return
	}
	if body, err := snapshot.EncodeManifest(newest); err == nil {
		for _, id := range ids {
			port.Send(id, uint8(network.MsgStateManifest), body)
		}
	}
}

// HoldEnded says on every link that the hold this authority's last round named is over, ahead
// of the epoch that has its guests play on: should that tick never close, each leaves it as
// one whose ticks stopped (Authority.standing). It is called under the world lock, by a run
// that may not let go of it again, so it is the index said before and reads no world.
func (c *Corrections) HoldEnded(port engine.NetworkPort) {
	c.selectiveMu.Lock()
	index := c.selective.heldIndex
	c.selective.heldIndex = nil
	c.selectiveMu.Unlock()
	if index == nil || port == nil || !c.authority.isAuthority() {
		return
	}
	index.Header.Held, index.Header.Start = false, false
	if body, err := snapshot.EncodeManifest(*index); err == nil {
		port.Broadcast(uint8(network.MsgStateManifest), body)
	}
}

// dueLocked returns the peers to serve, in priority order: highest demand first,
// then whoever has waited longest, so priority is a preference and never a
// starvation. A keyframe's round is every peer's whatever their cadence — a guest that
// missed one refuses every delta after it. Caller MUST hold publishMu.
func (c *Corrections) dueLocked(ids []uint32, tick uint64, force, keyframe bool) []uint32 {
	due := make([]uint32, 0, len(ids))
	for _, id := range ids {
		p := c.peers[id]
		if p == nil {
			continue
		}
		if force || keyframe || tick >= p.nextTick {
			due = append(due, id)
		}
	}
	slices.SortFunc(due, func(a, b uint32) int {
		pa, pb := c.peers[a], c.peers[b]
		if n := cmp.Compare(urgency(pb.demand), urgency(pa.demand)); n != 0 {
			return n
		}
		if n := cmp.Compare(pa.nextTick, pb.nextTick); n != 0 {
			return n
		}
		return cmp.Compare(a, b)
	})
	return due
}

// urgency scores a participant's claim on the next correction. It orders peers
// against each other and decides nothing on its own — what a peer actually
// receives is still its controller's plan, which the link bounds.
func urgency(d linkpace.Demand) int {
	if !d.Known {
		return 0
	}
	return d.Drift + d.Relevance
}

// driftPercent folds the far end's reported correction magnitude into a running
// level and returns how far this one stands above it. The rise rather than the
// level: on the storm scenario a correction moves the whole shared population every
// cadence, so any threshold on the level fires permanently.
func (p *peerPublisher) driftPercent(magnitude int) int {
	const smoothing = 0.25
	cur := float64(magnitude)
	out := 0
	if p.haveMag && p.magEWMA >= 1 {
		if rise := cur - p.magEWMA; rise > 0 {
			out = int(100 * rise / p.magEWMA)
		}
	}
	if !p.haveMag {
		p.magEWMA, p.haveMag = cur, true
	} else {
		p.magEWMA += smoothing * (cur - p.magEWMA)
	}
	return out
}

// sizesLocked is what a correction currently costs, falling back to the nominal
// world until one has been sent. Caller MUST hold publishMu.
func (c *Corrections) sizesLocked() linkpace.Sizes {
	if c.haveSizes {
		return c.sizes
	}
	return linkpace.Sizes{}
}

// blendSize folds one measurement into the cost model. An exponential average
// rather than the last value: the two shapes alternate, and a controller repriced
// from whichever went out last would swing sixfold every keyframe on this world.
func blendSize(cur int64, bytes int) int64 {
	const smoothing = 0.25
	if cur == 0 {
		return int64(bytes)
	}
	return cur + int64(smoothing*float64(int64(bytes)-cur))
}

// recordSizeLocked folds the correction just encoded into the cost model.
// Caller MUST hold publishMu.
func (c *Corrections) recordSizeLocked(keyframe bool, bytes int) {
	if keyframe {
		c.sizes.Keyframe = blendSize(c.sizes.Keyframe, bytes)
	} else {
		c.sizes.Delta = blendSize(c.sizes.Delta, bytes)
	}
	// A delta is only priceable once one has been produced. Until then the
	// keyframe stands in for both, which overprices a schedule and therefore
	// errs toward a slower cadence — the safe direction for a link nobody has
	// measured a delta over yet.
	if c.sizes.Delta == 0 {
		c.sizes.Delta = c.sizes.Keyframe
	}
	c.haveSizes = c.sizes.Keyframe > 0
}

// readWorld takes one capture and publishes what the read cost.
//
// Deliberately not named *Locked: that suffix means the caller holds the *world*
// lock, and here the caller must hold publishMu and must NOT hold the world lock,
// because this acquires it.
func (c *Corrections) readWorld() (snapshot.SharedCapture, error) {
	started := time.Now() // [wall] measures the stall this instance takes
	cap, err := c.inst.CaptureShared()
	dur := time.Since(started)
	if err != nil {
		return snapshot.SharedCapture{}, fmt.Errorf("session capture: %w", err)
	}
	c.tel.CaptureUS.Store(dur.Microseconds())
	return cap, nil
}

// followRun is the one run check, made by every entry that reads a tick, and
// returns the position it checked. A reset restarts the tick count, so a tick read
// in the run before would compare as arbitrarily far ahead: every field keyed by one
// is dropped when the run changes, and an artifact naming another run is refused.
func (c *Corrections) followRun() event.Stamp {
	if at := c.inst.Position(); c.run.Load() == at.Run {
		return at
	}
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	return c.followRunLocked()
}

// followRunLocked is followRun for a caller that holds publishMu, which also
// serializes the drop. The links' measurements and plans are kept: a reset moves
// the game, not the wire. Caller MUST hold publishMu.
func (c *Corrections) followRunLocked() event.Stamp {
	at := c.inst.Position()
	if c.run.Load() == at.Run {
		return at
	}
	c.log.Info("converge", "msg", "tick-keyed state dropped for a new run",
		"from_run", c.run.Load(), "run", at.Run)
	c.baseline, c.keyBody, c.haveKey, c.lastKeyTick = snapshot.SharedCapture{}, nil, false, 0
	c.nextBroadcast = 0
	for _, p := range c.peers {
		p.nextTick, p.manifestTick, p.answeredTick, p.provedTick = 0, 0, 0, 0
		p.flight, p.owed, p.worldTick, p.worldLeft, p.wholeTick = owedSend{}, nil, 0, false, 0
		p.silence, p.wide, p.capacityTick = 0, 0, 0
		for i := range p.relayed {
			p.relayed[i].Proved = 0
		}
	}
	c.selective.retained = nil
	c.tel.RelayRetained.Store(0)

	// The floor restarts at the run's first tick. The delta baseline stays, marking
	// this instance a receiver: a delta resolves against it only by reproducing an
	// integrity hash, which a world from another run cannot, and a successor seeds
	// from it only within its run (BecomeAuthority).
	c.installedMu.Lock()
	c.lastInstalled, c.keyTick, c.haveKeyTick, c.haveRefused = 0, 0, false, false
	c.held, c.haveHeld = snapshot.SharedCapture{}, false
	c.lastProved, c.haveProved = snapshot.SharedCapture{}, false
	c.installedMu.Unlock()

	c.selectiveMu.Lock()
	s := &c.selective
	s.want, s.at, s.awaiting = nil, nil, nil
	if s.heldRun != at.Run {
		s.heldManifest = nil
	}
	s.forward, s.forwardTick, s.wantKeyframe = nil, 0, false
	c.selectiveMu.Unlock()

	c.authority.restartRun(at.Tick)
	c.run.Store(at.Run)
	return at
}

// KeyframeAt returns a keyframe describing the world at or after minTick of run,
// the run its caller counted it in, taking one if the newest is older. minTick is
// not a preference: an epoch flushed just before the admission is in no capture
// taken at the admission tick, so the caller asks far enough ahead that every such
// artifact has applied. A new game, under the wait or before it, ends it (errRunEnded).
func (c *Corrections) KeyframeAt(run, minTick uint64, deadline time.Time) ([]byte, uint64, error) {
	poll := time.NewTimer(keyframePoll)
	defer poll.Stop()
	for {
		c.publishMu.Lock()
		at := c.followRunLocked()
		if at.Run != run {
			c.publishMu.Unlock()
			return nil, 0, errRunEnded
		}
		// A held session reaches no lead past its tick: its world is the held tick's.
		if minTick > at.Tick && c.inst.Held() {
			minTick = at.Tick
		}
		if c.keyReadLocked() && c.baseline.Header.Tick >= minTick {
			var err error
			if c.keyBody == nil {
				c.keyBody, err = c.inst.Encoder().EncodeCapture(c.baseline)
			}
			body, tick := c.keyBody, c.baseline.Header.Tick
			c.publishMu.Unlock()
			return body, tick, err
		}
		if at.Tick >= minTick {
			body, tick, err := c.takeKeyframe()
			c.publishMu.Unlock()
			return body, tick, err
		}
		c.publishMu.Unlock()

		if !time.Now().Before(deadline) { // [wall] a link bound, not a game one
			return nil, 0, fmt.Errorf(
				"session did not reach tick %d before the join deadline", minTick)
		}
		// Waiting for a tick the clock will never reach, if the run is closing. The
		// deadline alone would answer eventually; selecting on the stop is what
		// keeps a join arriving as the process shuts down from adding its whole
		// length to the time between SIGTERM and exit.
		poll.Reset(keyframePoll)
		select {
		case <-c.stop:
			return nil, 0, errors.New("session is shutting down")
		case <-poll.C:
		}
	}
}

// keyReadLocked reports whether the baseline is a world read under the term held: the one
// a successor is seeded with was not, and is refused as stale. Caller MUST hold publishMu.
func (c *Corrections) keyReadLocked() bool {
	return c.haveKey && c.baseline.Header.Term == c.authority.Term()
}

// takeKeyframe reads the world and makes the result this host's baseline.
// Caller MUST hold publishMu, and MUST NOT hold the world lock.
func (c *Corrections) takeKeyframe() ([]byte, uint64, error) {
	cap, err := c.readWorld()
	if err != nil {
		return nil, 0, err
	}
	body, err := c.inst.Encoder().EncodeCapture(cap)
	if err != nil {
		return nil, 0, fmt.Errorf("capture encode: %w", err)
	}
	c.baseline, c.keyBody, c.haveKey, c.lastKeyTick = cap, body, true, cap.Header.Tick
	c.recordSizeLocked(true, len(body))
	c.tel.Bytes.Store(int64(len(body)))
	c.tel.Keyframes.Add(1)
	c.log.Info("converge", "msg", "session captured",
		"tick", cap.Header.Tick, "bytes", len(body),
		"streams", len(cap.Streams), "systems", len(cap.Systems))
	return body, cap.Header.Tick, nil
}

// === guest: reception ===

// received is one body and the link it came on, zero for none, as a viewer's feed has:
// queued as bytes and decoded between two ticks.
type received struct {
	from uint32
	body []byte
}

// Receive takes one reassembled correction body, off the wire under the world lock from
// the tick that drained its last chunk, so it does exactly one thing. A full queue drops
// the oldest: a correction supersedes every earlier one, so a guest that cannot keep up
// should lose the stale ones rather than the fresh.
func (c *Corrections) Receive(from uint32, body []byte) {
	if c.authority.isAuthority() {
		return // this instance's own publication, back round a mesh flood with cycles
	}
	c.inboxMu.Lock()
	c.inbox = append(c.inbox, received{from, body})
	if n := len(c.inbox); n > parameter.SnapshotCorrectionQueue {
		c.inbox = keepNewest(c.inbox, parameter.SnapshotCorrectionQueue)
		c.dropped += int64(n - len(c.inbox))
	}
	c.inboxMu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// keepNewest bounds one of the protocol's queues in place, dropping the oldest. A
// correction supersedes every earlier one and so does a manifest, so an instance
// that cannot keep up should lose the stale end rather than the fresh.
func keepNewest[T any](q []T, n int) []T {
	if len(q) <= n {
		return q
	}
	return append(q[:0], q[len(q)-n:]...)
}

// StartCorrector runs the guest's apply loop. A tick runs entirely inside one acquisition
// of the update mutex, and so does a commit's write, which is then between two ticks by
// construction — which is why this can be its own goroutine.
func (c *Corrections) StartCorrector() {
	c.correctOnce.Do(func() { core.Go(c.correct) })
}

func (c *Corrections) correct() {
	defer close(c.correctDone)
	backstop := time.NewTimer(time.Hour)
	defer backstop.Stop()
	for {
		// A wake accompanies every arrival; the timer is the backstop for a wake
		// lost to a full channel, and costs one queue check per cadence when idle.
		// A held correction is released by the clock and nothing wakes on that, so
		// while one is waiting the backstop runs at the tick instead.
		wait := parameter.SnapshotCadenceMinTicks * c.bounds.TickInterval // [wall]
		if c.holding() {
			wait = c.bounds.TickInterval
		}
		backstop.Reset(wait)
		select {
		case <-c.stop:
			return
		case <-c.wake:
		case <-backstop.C:
		}
		c.Apply()
	}
}

// Apply drains every correction waiting and installs the newest one that resolves;
// the rest are counted as superseded. It is serialized against itself, because two
// installs would share one staging world. The queue is walked in order because a
// delta is only meaningful against the baseline the entries before it left.
func (c *Corrections) Apply() {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.followRun()

	// Whatever the transport holds is translated first, without advancing a tick, so
	// the exchange completes inside one cadence rather than paying a tick per leg.
	// It is also what keeps the comparison tick-aligned: a receiver that saw a
	// manifest only as part of a tick would index a world one tick past the one it
	// describes, and never agree with the authority about anything.
	c.drainTransport()

	// The succession runs here for the same reason both halves of the selective
	// exchange do: it belongs between two ticks, and this is the one loop every
	// instance runs whichever half of the protocol it is.
	c.driveAuthority()

	// The playout buffer is released before anything new is resolved, so a
	// correction whose tick this instance has now reached is installed before a
	// fresher one can supersede it.
	c.releaseHeld()

	c.observeFloor()

	// Both halves of the manifest exchange belong between two ticks: serving a
	// request means hashing and compressing, answering one means reading this
	// instance's own world. A host reaches this from its pump or driver and serves
	// requests; a guest reaches it the same way and answers manifests, the newest index
	// last, since a body the same drain brought may be the world it would ask for.
	c.serveRequests()
	indexes, from := c.applyAnswers()
	c.release()
	c.applyBodies()
	c.answerNewest(indexes, from)
}

// applyBodies resolves the bodies waiting, in order, and installs the newest.
func (c *Corrections) applyBodies() {
	c.inboxMu.Lock()
	pending := c.inbox
	c.inbox = nil
	dropped := c.dropped
	c.dropped = 0
	c.inboxMu.Unlock()

	if len(pending) == 0 {
		if dropped > 0 {
			c.tel.Superseded.Add(dropped)
		}
		return
	}
	c.tel.Superseded.Add(dropped)

	var (
		newest snapshot.SharedCapture
		found  bool
		ahead  []received
	)
	for _, r := range pending {
		cap, err := c.resolve(r)
		if errors.Is(err, errRunAhead) {
			ahead = append(ahead, r)
			continue
		}
		if err != nil {
			c.tel.Refused.Add(1)
			if errors.Is(err, errPanicked) {
				c.wantAnother()
			}
			if c.log.On("converge", vlog.LevelDebug) {
				c.log.Debug("converge", "msg", "correction refused", "error", err.Error())
			}
			continue
		}
		if found && cap.Header.Tick <= newest.Header.Tick {
			c.tel.Superseded.Add(1)
			continue
		}
		if found {
			c.tel.Superseded.Add(1)
		}
		newest, found = cap, true
	}
	// The next run's world is the one this instance will want first once its own
	// reset lands, a tick or a round trip from now; it waits at the head of the queue.
	if len(ahead) > 0 {
		c.inboxMu.Lock()
		c.inbox = keepNewest(append(ahead, c.inbox...), parameter.SnapshotCorrectionQueue)
		c.inboxMu.Unlock()
	}
	if !found {
		return
	}
	if err := c.install(newest, false); err != nil {
		c.refuse("correction not applied", newest.Header.Tick, err)
	}
}

// refuse counts and says a correction that resolved and was not installed, and reports
// whether a whole world is asked for in its place, as where its install failed
// (wantAnother), its pages answering the indexes between. One outrun asks none: the next
// index is as far behind and left unanswered, or near enough to compare.
func (c *Corrections) refuse(msg string, tick uint64, err error) (asks bool) {
	c.tel.Refused.Add(1)
	if errors.Is(err, snapshot.ErrOutrun) {
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", msg, "tick", tick, "error", err.Error())
		}
		return false
	}
	c.log.Warn("converge", "msg", msg, "tick", tick, "error", err.Error())
	return c.wantAnother()
}

// wantAnother asks for a whole world in place of what this instance was sent and could not
// take, and reports whether it did: once a convergence floor, since the next may fail
// alike. The need that brought this one is met either way.
func (c *Corrections) wantAnother() (asks bool) {
	at := c.inst.Position().Tick
	c.installedMu.Lock()
	if asks = !c.haveRefused || at >= c.refusedAt+parameter.SnapshotFloorKeyframeTicks; asks {
		c.refusedAt, c.haveRefused = at, true
	}
	c.installedMu.Unlock()
	c.selectiveMu.Lock()
	c.selective.wantKeyframe = asks
	c.selectiveMu.Unlock()
	return asks
}

// drainTransport translates whatever the endpoint is holding without advancing a
// tick, so a manifest, a request or a repair is acted on the moment it lands
// rather than one tick later.
func (c *Corrections) drainTransport() { c.inst.DrainOffTick() }

// errRunAhead marks a correction of the run after this one: the reset that opens
// it is on its way, so the body waits rather than being refused.
var errRunAhead = errors.New("correction describes the run after this one")

// errPanicked marks what a peer sent that panicked its reader rather than failing a check.
var errPanicked = errors.New("panicked its reader")

// refusePanic is deferred over one read of a peer's bytes, from being 0 where they no longer
// say whose: a panic in it is that input's refusal, said with its stack and left in err as
// the reader's own error would be.
func (c *Corrections) refusePanic(what string, from uint32, err *error) {
	if p := recover(); p != nil {
		c.log.Error("converge", "msg", what+" panicked its reader", "peer", from,
			"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		*err = fmt.Errorf("%s %w: %v", what, errPanicked, p)
	}
}

// hear takes what a header says of its authority's run and clock, whatever becomes of the
// index or the body it came with: that authority's word where its term is held and it came
// on the way up. One that plays on in a run this one saw end was handed the term behind it,
// and a run only counts up, so its link goes as a stalled one's does (watchStall), for this
// run to redial into its place; a seat's stays, its holder's to answer for.
func (c *Corrections) hear(h snapshot.CaptureHeader, from uint32) {
	u := c.authority
	if u.awaitsNone() || !u.wrote(h) || !c.inst.WayUp(from) {
		return
	}
	if u.hears(h) { // a relay passes on that its host's hold is over, its own epochs next
		if port, behind := c.links(); port != nil {
			c.sayNewest(port, true, behindLinks(behind, from)...)
		}
	}
	if !c.inst.HearAuthority(h) || c.inst.Seated() {
		return
	}
	on, holder := from, u.Holder()
	if u.linked(holder) {
		on = uint32(holder)
	}
	if c.inst.DropParticipant(on) {
		c.log.Warn("session", "msg", "link closed, its authority playing an earlier game", "peer", on,
			"authority", uint64(holder), "authority_run", h.Run, "run", c.inst.Position().Run)
	}
}

// resolve turns one correction body into a whole capture proved by its own integrity
// hash, reconstructing a delta against the baseline this instance holds, so a corrupt
// keyframe or a delta applied to the wrong baseline is refused rather than installed as a
// world nobody has. One that panics what reads it is refused too, with nothing written
// here yet.
func (c *Corrections) resolve(r received) (cap snapshot.SharedCapture, err error) {
	defer c.refusePanic("correction body", r.from, &err)
	kind, full, delta, err := snapshot.DecodeCorrection(r.body)
	if err != nil {
		return snapshot.SharedCapture{}, err
	}
	// The gate on its term and author, where the artifact is decoded rather than where it is
	// queued: an inbound frame arrives under the world lock and the queue may only
	// take bytes. A correction from a term this instance has left is in flight
	// across a handoff and is dropped; one from a term it was never handed is the
	// split-brain case and is refused loudly.
	header := full.Header
	if kind == snapshot.CorrectionDelta {
		header = delta.Header
	}
	if !c.authority.admitWritten(header, r.from) {
		return snapshot.SharedCapture{}, errors.New("correction is not of the authority and the term this instance holds")
	}
	// One read with no way up may be of the term held off any link, as an index may
	if r.from != 0 && !c.inst.WayUp(r.from) {
		return snapshot.SharedCapture{}, errors.New("correction came on a link that is not the way up")
	}
	c.hear(header, r.from)
	if at := c.followRun(); header.Run != at.Run {
		if header.Run == at.Run+1 {
			return snapshot.SharedCapture{}, errRunAhead
		}
		return snapshot.SharedCapture{}, errors.New("correction describes a run this instance is not in")
	}
	// Held to this run's horizon again, since a body that waited for its run came under the last
	// one's, and before it is a baseline, whose tick reads as proved. A viewer is never jumped.
	if header.Tick > c.inst.Horizon() && !c.authority.watching() {
		c.wantWholeWorld()
		return snapshot.SharedCapture{}, errors.New("correction describes a tick past this instance's horizon")
	}
	if kind == snapshot.CorrectionKeyframe {
		if !c.inst.Encoder().Verify(full) {
			return snapshot.SharedCapture{}, errors.New("correction keyframe does not match its integrity hash")
		}
		c.setBaseline(full, len(r.body))
		return full, nil
	}
	base, ok := c.baselineCapture()
	if !ok {
		return snapshot.SharedCapture{}, errors.New("correction delta arrived before any keyframe")
	}
	return c.inst.Encoder().ApplyCaptureDelta(base, delta)
}

// install stages a correction into the persistent staging world and commits it,
// publishing how far this instance had drifted. Two refusals: a correction the
// authority superseded, measured against the last one installed and never against
// this instance's own tick, which is itself a prediction; and one this instance has
// not yet reached, which is held rather than dropped. proved marks a repair (commit).
func (c *Corrections) install(cap snapshot.SharedCapture, proved bool) error {
	if c.superseded(cap.Header.Tick) || c.hold(cap, proved) {
		return nil
	}
	return c.commit(cap, proved)
}

// superseded reports, and counts, a correction no newer than the last installed.
func (c *Corrections) superseded(tick uint64) bool {
	c.installedMu.Lock()
	stale := c.lastInstalled > 0 && tick <= c.lastInstalled
	c.installedMu.Unlock()
	if stale {
		c.tel.Superseded.Add(1)
	}
	return stale
}

// commit installs one correction whose playout time has come. It meets the convergence
// floor at its own tick where proved says it answers its index, as a repair does, and at
// the whole world it was read from otherwise: the index beside a difference is unanswered.
func (c *Corrections) commit(cap snapshot.SharedCapture, proved bool) error {
	// Ahead of its staging, which costs a tick or more: the install asks again past it
	if err := cap.Header.Outrun(c.inst.Position().Tick); err != nil {
		return err
	}
	diff, err := c.inst.InstallCapture(cap)
	if err != nil {
		return err
	}
	// A hold this world carried the clock to lands before its proof is kept under it.
	c.drainTransport()
	c.installedMu.Lock()
	c.lastInstalled = cap.Header.Tick
	if at := cap.Header.Tick; proved {
		c.provedWorldLocked(at)
	} else {
		c.provedWorldLocked(min(at, c.installed.Header.Tick))
	}
	c.offerProvedLocked(cap)
	c.installedMu.Unlock()
	// What was read of this tick is of the world before a body, which an index of it would
	// have this guest ask for all over again: the present answers, that tick's as it stands.
	// A repair costs its few pages again, and may bring what went astray since.
	if at := c.inst.Position().Tick; !proved {
		c.selectiveMu.Lock()
		c.selective.at = slices.DeleteFunc(c.selective.at, func(r readWorld) bool { return r.capture.Header.Tick == at })
		c.selectiveMu.Unlock()
	}

	// What was just installed is provably the authority's world at that tick — a
	// whole correction re-checks its own integrity hash and a repair reproduces the
	// authority's root — so an index over it carries the authority's root and can
	// be served. That retention is a successor's evidence that its world is current
	// and a relay's ability to answer for a participant behind it.
	c.retainInstalled(cap)

	m := c.tel
	m.Applied.Add(1)
	m.CorrectionEntries.Store(int64(diff.Entries))
	m.CorrectionEntities.Store(int64(diff.Entities))
	m.CorrectionCells.Store(int64(diff.CellShift))
	m.CorrectionTick.Store(int64(cap.Header.Tick))
	return nil
}

// hold is the correction playout buffer: one ahead of the clock within
// parameter.NetworkHoldTicks waits for its tick, a newer arrival replacing an older
// one still waiting. One further ahead, inside the horizon it was read under, is a
// session this instance has fallen behind, adopted at once as the one step the clock
// takes forward; one behind is the commit's. Reports whether the capture was deferred.
func (c *Corrections) hold(cap snapshot.SharedCapture, proved bool) bool {
	at := c.inst.Position()
	if cap.Header.Run != at.Run || reached(cap, at.Tick) {
		return false
	}
	if cap.Header.Tick-at.Tick > c.holdWindow() {
		c.tel.Jumped.Add(1)
		return false
	}
	c.installedMu.Lock()
	c.held, c.haveHeld, c.heldProved = cap, true, proved
	c.installedMu.Unlock()
	c.tel.Held.Add(1)
	return true
}

// holdWindow is how far ahead of the clock a correction is worth waiting for. A
// viewer's is never jumped to: its feed carries every tick up to the one described.
func (c *Corrections) holdWindow() uint64 {
	if c.authority.watching() {
		return math.MaxUint64
	}
	return parameter.NetworkHoldTicks
}

// reached reports whether this instance's clock has arrived at the tick a
// correction describes. One predicate for both halves of the buffer, so deferring
// and releasing cannot disagree about what the buffer is for.
func reached(cap snapshot.SharedCapture, tick uint64) bool {
	return tick >= cap.Header.Tick
}

// releaseHeld installs the held correction once this instance has reached the tick
// it describes.
func (c *Corrections) releaseHeld() {
	c.installedMu.Lock()
	cap, have, proved := c.held, c.haveHeld, c.heldProved
	c.installedMu.Unlock()
	if !have || !reached(cap, c.inst.Position().Tick) {
		return
	}
	c.installedMu.Lock()
	c.held, c.haveHeld = snapshot.SharedCapture{}, false
	c.installedMu.Unlock()
	// A newer one may have jumped the clock past it since; installing this one then
	// rewinds the world, losing every crossing applied after its tick.
	if c.superseded(cap.Header.Tick) {
		return
	}
	if err := c.commit(cap, proved); err != nil {
		c.refuse("held correction not applied", cap.Header.Tick, err)
	}
}

// dropHeld discards the playout buffer, for an instance that has stopped being a
// receiver.
func (c *Corrections) dropHeld() {
	c.installedMu.Lock()
	c.held, c.haveHeld = snapshot.SharedCapture{}, false
	c.installedMu.Unlock()
}

// holding reports whether a correction is waiting on the clock, which is what makes
// the apply loop poll at the tick rather than at the cadence.
func (c *Corrections) holding() bool {
	c.installedMu.Lock()
	defer c.installedMu.Unlock()
	return c.haveHeld
}

// allProvedLocked reports whether every participant has proved it holds the
// authority's world recently — a hash-only answer is that proof, reported by its
// relay for one behind it — so a keyframe would carry nothing any of them lacks.
// Caller MUST hold publishMu.
func (c *Corrections) allProvedLocked(ids []uint32, tick uint64) bool {
	proved := c.provedLocked(ids)
	for _, id := range c.owedLocked(ids) {
		at, ok := proved[id]
		if !ok || at == 0 || tick >= at+parameter.SnapshotFloorKeyframeTicks/2 {
			return false
		}
	}
	return len(ids) > 0
}

// proved records that this instance holds the authority's world as of tick, which
// meets the convergence floor as a whole keyframe would.
func (c *Corrections) proved(tick uint64) {
	c.installedMu.Lock()
	c.provedWorldLocked(tick)
	c.installedMu.Unlock()
}

// provedWorldLocked is proved for a caller that holds installedMu.
func (c *Corrections) provedWorldLocked(tick uint64) {
	c.keyTick, c.haveKeyTick = max(c.keyTick, tick), true
}

// provedTick is the newest tick this instance has proved it holds the authority's world at,
// by a whole world, a repair or a matching root, and whether there is one in this run: a
// game's first is zero.
func (c *Corrections) provedTick() (uint64, bool) {
	c.installedMu.Lock()
	defer c.installedMu.Unlock()
	return c.keyTick, c.haveKeyTick
}

// provedWait is one join waiting for a proved world at or past tick.
type provedWait struct {
	tick uint64
	ch   chan snapshot.SharedCapture
}

// ProvedWorld encodes the first world this instance proves the authority's at or
// past minTick (installed whole, repaired, or matched by an index's root) and names
// its tick, waiting as KeyframeAt does, within run: it is what a relay serves a
// participant joining through it. The header is the authority's and the seal this
// instance's own, since owner-authored cursor cells sit outside the root.
func (c *Corrections) ProvedWorld(run, minTick uint64, deadline time.Time) ([]byte, uint64, error) {
	if c.inst.Position().Run != run {
		return nil, 0, errRunEnded
	}
	w := provedWait{tick: minTick, ch: make(chan snapshot.SharedCapture, 1)}
	c.installedMu.Lock()
	if cap, ok := c.lastProvedLocked(minTick); ok {
		c.installedMu.Unlock()
		return c.encodeProved(cap)
	}
	c.proving = append(c.proving, w)
	c.installedMu.Unlock()
	timer := time.NewTimer(time.Until(deadline)) // [wall] a link bound
	defer timer.Stop()
	poll := time.NewTicker(provedPoll)
	defer poll.Stop()
	ended := false
	for waiting := true; waiting; {
		select {
		case cap := <-w.ch:
			return c.encodeProved(cap)
		case <-poll.C:
			if ended = c.inst.Position().Run != run; ended {
				waiting = false
				continue
			}
			// A hold that landed since lowers what the join waits for: the session
			// reaches no further, and the held tick's world is what it is handed.
			if !c.inst.Held() {
				continue
			}
			at := c.inst.Position().Tick
			c.installedMu.Lock()
			i := slices.IndexFunc(c.proving, func(o provedWait) bool { return o.ch == w.ch })
			if i >= 0 && at < c.proving[i].tick {
				c.proving[i].tick = at
			}
			cap, ok := c.lastProvedLocked(at)
			if ok = ok && i >= 0; ok {
				c.proving = slices.Delete(c.proving, i, i+1)
			}
			c.installedMu.Unlock()
			if ok {
				return c.encodeProved(cap)
			}
		case <-timer.C:
			waiting = false
		case <-c.stop:
			waiting = false
		}
	}
	c.installedMu.Lock()
	c.proving = slices.DeleteFunc(c.proving, func(o provedWait) bool { return o.ch == w.ch })
	c.installedMu.Unlock()
	if ended {
		return nil, 0, errRunEnded
	}
	select {
	case cap := <-w.ch: // proved as the wait ran out
		return c.encodeProved(cap)
	default:
	}
	return nil, 0, fmt.Errorf("no world proved the authority's past tick %d in time", minTick)
}

// lastProvedLocked is the whole world this instance proved last, if it serves a join at
// tick: what one is handed once a held session's tick has been proved, the proof having
// come before the join. Caller MUST hold installedMu.
func (c *Corrections) lastProvedLocked(tick uint64) (snapshot.SharedCapture, bool) {
	if !c.haveProved || !c.serves(c.lastProved, tick) {
		return snapshot.SharedCapture{}, false
	}
	return c.lastProved, true
}

// serves reports a proved world a join may be handed for tick: one at or past it, or under
// a hold here one that says it stood held, however far past the hold's tick this instance
// ran before it heard of it: the session reaches no further.
func (c *Corrections) serves(cap snapshot.SharedCapture, tick uint64) bool {
	return cap.Header.Tick >= tick || cap.Header.Held && c.inst.Held()
}

// encodeProved reseals a proved world over this instance's cursor cells and encodes it.
func (c *Corrections) encodeProved(cap snapshot.SharedCapture) ([]byte, uint64, error) {
	if err := c.inst.Encoder().Seal(&cap); err != nil {
		return nil, 0, err
	}
	body, err := c.inst.Encoder().EncodeCapture(cap)
	return body, cap.Header.Tick, err
}

// offerProved hands a world whose root matched the authority's to the joins
// waiting; an installed one is handed over by commit.
func (c *Corrections) offerProved(cap snapshot.SharedCapture) {
	c.installedMu.Lock()
	c.offerProvedLocked(cap)
	c.installedMu.Unlock()
}

// offerProvedLocked hands a proved world to every join waiting for one this fresh,
// and keeps it for one arriving while a hold stands, which no newer proof follows;
// a running session keeps none, since its next proof is a cadence away. Caller MUST
// hold installedMu.
func (c *Corrections) offerProvedLocked(cap snapshot.SharedCapture) {
	c.proving = slices.DeleteFunc(c.proving, func(w provedWait) bool {
		if !c.serves(cap, w.tick) {
			return false
		}
		w.ch <- cap
		return true
	})
	c.haveProved = c.inst.Held()
	if c.haveProved {
		c.lastProved = cap
	} else {
		c.lastProved = snapshot.SharedCapture{}
	}
}

// holdingThrough reports whether a held correction has become due by tick.
func (c *Corrections) holdingThrough(tick uint64) bool {
	c.installedMu.Lock()
	defer c.installedMu.Unlock()
	return c.haveHeld && c.held.Header.Tick <= tick
}

// SetBaseline is setBaseline for the world a join installed, which the convergence floor
// is measured from.
func (c *Corrections) SetBaseline(cap snapshot.SharedCapture, bytes int) {
	c.setBaseline(cap, bytes)
	c.proved(cap.Header.Tick)
}

// setBaseline records the keyframe later deltas are computed against, installed or not.
func (c *Corrections) setBaseline(cap snapshot.SharedCapture, bytes int) {
	c.followRun()
	// Retained for the same reason an installed correction is: this capture came
	// off the gate as the authority's own world and is what a delta will be named
	// against. It is also what makes a guest electable from the moment it joins, since
	// a successor needs a baseline. First, so one that cannot be indexed is no baseline.
	c.retainInstalled(cap)
	c.installedMu.Lock()
	c.installed, c.haveBase = cap, true
	c.installedMu.Unlock()
	// What the whole world cost on the wire is what this instance, which measures none
	// of its own, bounds the repairs it serves by once it takes the term.
	if bytes > 0 {
		c.publishMu.Lock()
		c.recordSizeLocked(true, bytes)
		c.publishMu.Unlock()
	}
	// A whole world is the answer to every request the selective exchange can
	// make, so whatever this instance was waiting for it is no longer waiting.
	c.clearKeyframeWait()
}

// observeFloor is the guest's half of the convergence guarantee: the controller
// says whether the link can carry a whole world per floor window, this says whether
// one was installed or proved here. The grace is not slack — the floor is a publication guarantee and a
// receiver also pays transfer, reassembly and install, so reporting the instant the
// window elapses would fire on every ordinary slow keyframe.
func (c *Corrections) observeFloor() {
	c.installedMu.Lock()
	have, since := c.haveBase, c.keyTick
	c.installedMu.Unlock()
	if !have {
		c.authority.watchStall(false) // nothing installed here has no floor; a stand still ends
		return
	}

	tick := c.inst.Position().Tick
	age := uint64(0)
	if tick > since {
		age = tick - since
	}
	m := c.tel
	m.KeyframeAge.Store(int64(age))

	// The authoring instance is no receiver: a successor that installed until it took the
	// term would report its own publication as an absence. Nor is a viewer held to the
	// floor, whose worlds come on its feed's period, nor one whose authority is lost:
	// that is said already, and its end is another run's or this one's own term.
	lost := c.authority.awaitsNone()
	breached := !lost && !c.authority.isAuthority() && !c.authority.watching() &&
		age > parameter.SnapshotFloorKeyframeTicks+parameter.SnapshotFloorGraceTicks
	m.FloorBreached.Store(breached)
	if breached {
		m.Constrained.Store(true)
	}
	c.authority.watchStall(breached)

	c.installedMu.Lock()
	changed := breached != c.saidGuestFloor
	c.guestBreached, c.saidGuestFloor = breached, breached
	c.installedMu.Unlock()
	if !changed {
		return
	}
	if !breached {
		if lost || c.authority.isAuthority() {
			return // its authority went, or it took the term, here or in a fork: nothing arrived
		}
		c.log.Info("converge", "msg", "authoritative world arrived inside the convergence floor",
			"age_ticks", age)
		c.inst.SetStatusMessage("Link recovered; the authority is arriving again", parameter.StatusAlert)
		return
	}
	c.log.Warn("converge", "msg", "no authoritative world inside the convergence floor",
		"age_ticks", age, "floor_ticks", parameter.SnapshotFloorKeyframeTicks,
		"grace_ticks", parameter.SnapshotFloorGraceTicks)
	c.inst.SetStatusMessage(
		"No authoritative world within the convergence floor; this instance is predicting alone", parameter.StatusAlert)
}

func (c *Corrections) baselineCapture() (snapshot.SharedCapture, bool) {
	c.installedMu.Lock()
	defer c.installedMu.Unlock()
	return c.installed, c.haveBase
}

// Close stops whichever half was started and waits for it. Closing a session that
// started neither — a harness that attached a transport and published nothing — is
// the ordinary case rather than an error, so the wait is skipped when the Once
// fires here. The succession is driven no more, so what it held open ends with it.
func (c *Corrections) Close() {
	c.closeOnce.Do(func() {
		pumped, corrected := true, true
		c.pumpOnce.Do(func() { pumped = false })
		c.correctOnce.Do(func() { corrected = false })
		close(c.stop)
		if pumped {
			<-c.pumpDone
		}
		if corrected {
			<-c.correctDone
		}
		c.authority.close()
	})
}

// currentSizes is what a correction currently costs on this world, for a caller deciding
// whether a link can carry the convergence floor. Until one has been published the
// answer is the keyframe a join was cut for, which is the same object measured the
// same way.
func (c *Corrections) currentSizes() linkpace.Sizes {
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	return c.sizes
}

// AdmitLink refuses a participant whose link cannot carry the convergence floor: it
// would play, drift, and have nothing scheduled that repairs it. The measurement is
// the join's own transfer, the one rate available before a probe has completed a
// round trip. It includes the joiner's install, so it understates the link — which
// errs toward refusing a marginal one.
func (c *Corrections) AdmitLink(port *link.SocketPort, id link.PeerID, bytes int, elapsed time.Duration) error {
	if bytes <= 0 || elapsed <= 0 {
		return nil
	}
	port.ObserveTransfer(uint32(id), int64(bytes), elapsed)
	sizes := c.currentSizes()
	if sizes.Keyframe == 0 {
		sizes.Keyframe = int64(bytes)
	}
	rate := linkpace.TransferRate(int64(bytes), elapsed)
	if err := linkpace.Admit(c.bounds, rate, sizes); err != nil {
		return fmt.Errorf("participant %d: %w", id, err)
	}
	if c.log.On("converge", vlog.LevelDebug) {
		c.log.Debug("converge", "msg", "join link measured",
			"peer", id, "bytes", bytes, "us", elapsed.Microseconds(),
			"bytes_per_second", int64(rate))
	}
	return nil
}

// AdmitMeasuredLink is the same refusal against a link the probes have already
// measured, which is what a tick-zero lobby has: its port has been up for the
// whole wait, so several round trips have completed before the gate closes.
func (c *Corrections) AdmitMeasuredLink(port *link.SocketPort, id link.PeerID) error {
	sizes := c.currentSizes()
	if sizes.Keyframe == 0 {
		return nil
	}
	if err := linkpace.AdmitMetrics(c.bounds, port.LinkMetric(uint32(id)), sizes); err != nil {
		return fmt.Errorf("participant %d: %w", id, err)
	}
	return nil
}
