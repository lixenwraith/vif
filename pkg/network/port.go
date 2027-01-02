package network

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/pkg/linkpace"
)

// Port is one end of a session's links as a simulation drives it: a send goes out at
// once, and what arrived waits for a Drain a tick, so that no goroutine of the network's
// enters the simulation. SocketPort is one over sockets, MeshPort one in memory and
// FeedPort the receiving end of a feed.
type Port interface {
	Send(peerID uint32, msgType uint8, payload []byte) bool
	Broadcast(msgType uint8, payload []byte)
	// BroadcastExcept sends to every connected participant but one. It is how a
	// relayed artifact reaches the rest of a mesh without going back down the link
	// it arrived on, where the sender already holds it.
	BroadcastExcept(exclude uint32, msgType uint8, payload []byte)
	PeerCount() int
	IsRunning() bool
	// Drain fills dst with pending inbound notifications, returns count
	Drain(dst []Inbound) int
}

// A port is asked for each ability below as a run needs it, and one that lacks it is
// taken to go without: what these are written to have, they are held to here.
var (
	_ interface {
		Port
		SessionPort
		BundlingPort
		PeerDialingPort
		PeerDroppingPort
		LinkMeasuringPort
	} = (*SocketPort)(nil)
	_ interface {
		Port
		SessionPort
		OffTickDrainPort
		PeerDroppingPort
		LinkMeasuringPort
	} = (*MeshPort)(nil)
	_ interface {
		Port
		FollowingPort
	} = (*FeedPort)(nil)
	_ FeedSink = (*FeedWriter)(nil)
)

// OffTickDrainPort is a transport that can be polled between two ticks without the
// poll counting as one: a virtual link's clock, shaping credit and probe interval
// are denominated in Drains, and a correction exchange must read what arrived
// without moving them. A socket need not implement it; the caller falls back to
// Drain, which for it is the same operation.
type OffTickDrainPort interface {
	DrainOffTick(dst []Inbound) int
}

// BundlingPort holds what a link is sent of the kinds that travel bundled
// (MessageType.Bundles) until Release sends it as one frame, or a frame of another
// kind follows it on that link and sends it first: a link reads its frames in the
// order they were sent. A port without it sends a frame per artifact.
type BundlingPort interface {
	Release()
}

// PeerDialingPort is a transport a participant may open its own links on, which is
// what makes a session more than a star around its host; one on a transport that
// cannot dial is simply that star. A dial names whom it expects at addr, and links
// nobody else that answers there.
type PeerDialingPort interface {
	Connected(peerID uint32) bool
	DialPeer(peerID uint32, addr string) error
}

// PeerDroppingPort is a transport the session may close one link on, rather than
// waiting for the peer to close it, and reads when that link last carried a frame.
type PeerDroppingPort interface {
	Disconnect(peerID uint32) bool
	Heard(peerID uint32) (time.Time, bool)
}

// SessionPort exposes the identity negotiated before simulation starts.
type SessionPort interface {
	ParticipantID() uint32
}

// FollowingPort is a viewer's transport: it delivers the ticks its session's host
// closed, whole. Ready reports that all the host committed by tick has arrived,
// and releases it to Drain: what lets that tick run with nothing late. Backlog is
// how many closed ticks wait behind the one last released.
type FollowingPort interface {
	Ready(tick uint64) bool
	Backlog() int
}

// FeedSink takes what the authority commits, in the order it commits it, and the
// close of each tick's intake, for an audience that follows the session without a
// link of its own (FeedWriter). No two calls of it overlap.
type FeedSink interface {
	Frame(kind MessageType, payload []byte)
	Mark(tick uint64)
}

// LinkMeasuringPort is a transport that measures its own links. SetLinkReport is the
// one hint a simulation gives it and LinkMetric the one reading it gives back, for the
// pace of what is sent alone: a round trip, a rate or a jitter that decided an outcome
// would decide another on every instance.
type LinkMeasuringPort interface {
	// Peers lists the directly connected participants in a stable order.
	Peers() []uint32

	// SetLinkReport publishes what this instance tells a probing peer about its
	// own picture: the tick it stands on, how far behind it believes it is, how
	// much the last correction had to move, and where its cursor is.
	SetLinkReport(LinkReport)

	// LinkMetric returns one link's estimate. The zero value is an unmeasured
	// link, which a controller must read as "no evidence" rather than as a slow
	// one.
	LinkMetric(peer uint32) linkpace.Metrics

	// ObserveTransfer folds a completed bulk transfer into a link's estimate —
	// the join's own capture, which is the only throughput measurement available
	// before a probe has completed a round trip.
	ObserveTransfer(peer uint32, bytes int64, elapsed time.Duration)

	// Ingress is the frame bytes one link has delivered, counted as they are decoded
	// and zero with no such link: what the authority budgets a link by.
	Ingress(peer uint32) uint64

	// ObserveHold records whether this instance's frames for a peer are waiting on
	// its link now, or would: the link stands past the bound the sender paces to.
	// A paced sender never shows a backlog near the meter's own threshold; frames
	// that wait are its evidence that the link is the limit.
	ObserveHold(peer uint32, held bool)
}

// SocketPort owns stream goroutines and exposes only a tick-drained inbound queue.
type SocketPort struct {
	config    Config
	transport *Transport
	inbound   inbox
	changes   chan struct{}
	errors    chan error

	dropped  atomic.Uint64
	refused  atomic.Uint64
	received atomic.Uint64
	ever     atomic.Bool
	routed   atomic.Bool // takes joins at a door a router publishes for it (Route)

	// confirmed names the peers that passed a start gate, rather than counting the
	// confirmations: one peer confirming twice would satisfy a gate waiting on two,
	// and a released identity that dials back has to be able to confirm again.
	readyMu   sync.Mutex
	confirmed map[PeerID]bool

	// pending is what each link is owed of the kinds that travel bundled, until
	// Release sends it or a frame of another kind, which follows it, sends it first.
	pendMu  sync.Mutex
	pending map[PeerID]*Bundle

	// The link measurement is entirely the port's. Probes leave on a timer of
	// their own rather than on a tick, because a stalled or paused instance still
	// has a link and a link that has gone quiet is exactly what a probe is for;
	// echoes are answered inside onMessage, before the frame could reach a tick,
	// so what the round trip measures is the wire.
	meterMu sync.Mutex
	meters  map[PeerID]*linkMeter
	report  atomic.Pointer[LinkReport]

	probeOnce sync.Once
	closeOnce sync.Once
	probeStop chan struct{}
	probeDone chan struct{}

	onError func(error)
}

// inbox is what a port's links delivered and no tick has drained: a queue a
// participant, its links' connects and disconnects among its frames as they came, so
// that no notice overtakes a frame and a new link is read after the one before it.
type inbox struct {
	mu    sync.Mutex
	share int // the frames of its own a participant may leave waiting, within inboxBytes
	from  map[PeerID]*inboxQueue
	turn  []*inboxQueue // those with something waiting, the next to drain first
}

type inboxQueue struct {
	waiting    []inboxItem
	own, bytes int // how many of waiting are in the share, and their frames' bytes
}

type inboxItem struct {
	Inbound
	own int // its frame's bytes where that is in the share
}

// inboxBytes is the most a participant's share holds, two of the largest transfers: the
// frames of a share may each be MaxPayloadSize long, which a few deflated bytes make.
const inboxBytes = 2 * MaxSnapshotBytes

// put queues in behind what its participant has waiting. own says in is a frame a link
// delivered, which counts in the share and is refused where that is spent.
func (b *inbox) put(in Inbound, own bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.from[in.Peer]
	if q == nil {
		q = &inboxQueue{}
		b.from[in.Peer] = q
	}
	size := 0
	if own {
		if size = HeaderSize + len(in.Msg.Payload); q.own >= b.share || q.bytes+size > inboxBytes {
			return false
		}
		q.own, q.bytes = q.own+1, q.bytes+size
	}
	if q.waiting = append(q.waiting, inboxItem{in, size}); len(q.waiting) == 1 {
		b.turn = append(b.turn, q)
	}
	return true
}

// take fills dst with a participant's oldest in turn, so that one with its share
// waiting holds back nobody else's.
func (b *inbox) take(dst []Inbound) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for ; n < len(dst) && len(b.turn) > 0; n++ {
		q := b.turn[0]
		dst[n] = q.waiting[0].Inbound
		if size := q.waiting[0].own; size > 0 {
			q.own, q.bytes = q.own-1, q.bytes-size
		}
		q.waiting[0] = inboxItem{} // or its frame is kept as long as the slice
		q.waiting = q.waiting[1:]
		b.turn = append(b.turn[:0], b.turn[1:]...)
		if len(q.waiting) > 0 {
			b.turn = append(b.turn, q)
		}
	}
	return n
}

// NewSocketPort creates a poll endpoint without starting network I/O.
func NewSocketPort(cfg *Config) *SocketPort {
	base := DefaultConfig()
	if cfg != nil {
		copy := *cfg
		base = &copy
	}
	base.RecvQueueSize = orDefault(base.RecvQueueSize, DefaultConfig().RecvQueueSize)
	p := &SocketPort{
		config:  *base,
		inbound: inbox{share: base.RecvQueueSize, from: make(map[PeerID]*inboxQueue)},
		changes: make(chan struct{}, 1),
		errors:  make(chan error, 8),
		onError: base.OnError,
	}
	p.config.OnError = p.reportError
	p.meters = make(map[PeerID]*linkMeter)
	p.confirmed = make(map[PeerID]bool)
	p.pending = make(map[PeerID]*Bundle)
	p.probeStop = make(chan struct{})
	p.probeDone = make(chan struct{})
	p.transport = NewTransport(&p.config)
	p.transport.SetHandlers(p.onConnect, p.onDisconnect, p.onMessage)
	return p
}

// Start begins the configured listener or client connection, and the link
// measurement that runs beside it where the configuration probes.
func (p *SocketPort) Start() error {
	if err := p.transport.Start(); err != nil {
		return err
	}
	if p.config.ProbeInterval > 0 {
		p.probeOnce.Do(func() { go p.probeLoop() })
	}
	return nil
}

// Close stops all socket I/O and the probe loop with it. A port closed twice —
// a failed startup unwinding over a deferred close — is the ordinary case, and a
// port that never started has no loop to wait for.
func (p *SocketPort) Close() error {
	p.closeOnce.Do(func() {
		neverStarted := false
		p.probeOnce.Do(func() { neverStarted = true })
		close(p.probeStop)
		if !neverStarted {
			<-p.probeDone
		}
	})
	return p.transport.Stop()
}

// Serve opens this port to joiners on ln, which it then owns: a session that held
// only this process's own streams takes dials from here, and a participant that
// already listens takes them at a second door. A door opened where nobody could dial
// starts the link's history over: it waits for its first joiner as a fresh host's
// does, whatever streams the port held, a stream linking meanwhile counted (whileEmpty).
func (p *SocketPort) Serve(ln net.Listener) error {
	p.opening()
	return p.transport.serve(ln, nil)
}

// Route says this port takes joins at a door a router publishes for it, on streams
// handed to ServeConn, so it waits for joiners as a port at a door of its own does.
func (p *SocketPort) Route() {
	p.opening()
	p.routed.Store(true)
}

// Unroute says the door a router published for this port is gone for good, so a host
// at no other door waits for nobody again (unreachable).
func (p *SocketPort) Unroute() { p.routed.Store(false) }

// opening starts the link's history over for a door opened where nobody could dial.
func (p *SocketPort) opening() {
	if p.IsRunning() && p.unreachable() {
		p.transport.peers.whileEmpty(func() { p.ever.Store(false) })
	}
}

// unreachable reports a host's port at no door, which only this process's own
// streams can link to.
func (p *SocketPort) unreachable() bool {
	return p.config.Role == RoleHost && p.Addr() == nil && !p.routed.Load()
}

// ListensOn reports whether the port this participant bound for its peers, which
// takes joins too, answers at addr already: a TCP address on that port with no host,
// any host where it bound every interface, or the one it bound. A door opened there
// would only collide with it.
func (p *SocketPort) ListensOn(addr string) bool {
	bound, ok := p.transport.Addr().(*net.TCPAddr)
	e, err := ParseEndpoint(addr)
	if p.config.AcceptPeer == nil || !ok || err != nil || e.Scheme != SchemeTCP {
		return false
	}
	host, port, err := net.SplitHostPort(e.Addr)
	if err != nil || port != strconv.Itoa(bound.Port) {
		return false
	}
	ip := net.ParseIP(host)
	return host == "" || bound.IP.IsUnspecified() || ip != nil && (ip.IsUnspecified() || ip.Equal(bound.IP))
}

// ServeSession attaches an ordinary join gate to this port's existing peer set.
func (p *SocketPort) ServeSession(addr string, accept func(net.Conn) (PeerID, error), admitted func(PeerID)) (string, error) {
	return p.transport.serveSession(addr, accept, admitted)
}

// CloseSession shuts the join gate ServeSession opened, at the address it returned,
// and leaves every link standing: another port can then serve that address before
// this one closes the links the gate admitted.
func (p *SocketPort) CloseSession(bound string) bool { return p.transport.closeSession(bound) }

// ServeConn runs a join handshake on one end of a stream this process opened, the
// other end of which is a participant joining through this one, or, given watch, a
// dial that only watches, told from a join by its first frame as at a door.
func (p *SocketPort) ServeConn(conn net.Conn, accept func(net.Conn) (PeerID, error), watch func(net.Conn) error, admitted func(PeerID)) error {
	return p.transport.serveConn(conn, door{join: accept, watch: watch, admitted: admitted})
}

// ParticipantID is the canonical source order used by the barrier, zero for a
// joiner's port its seat has not named yet.
func (p *SocketPort) ParticipantID() uint32 { return uint32(p.config.ParticipantID) }

// Preconnect hands a port built before its stream was dialed that stream and the
// identities at its two ends, this one's and the peer's. Before Start only, since a
// running port has its stream.
func (p *SocketPort) Preconnect(conn net.Conn, local, peer PeerID) error {
	if p.IsRunning() {
		return errors.New("a running port already holds its stream")
	}
	p.config.ParticipantID = local
	p.config.Preconnected, p.config.PreconnectedPeer = conn, peer
	return nil
}

// ListenAddr is what this participant actually bound, empty when it bound nothing.
// A guest declares this to the coordinator rather than the address it was asked
// for: the default is the coordinator's own port and a machine already using it
// falls back to an OS-assigned one, so what was requested and what answers are
// routinely different.
func (p *SocketPort) ListenAddr() string {
	if a := p.transport.Addr(); a != nil {
		return a.String()
	}
	return ""
}

// DialPeer opens a link to a participant already in this session, from the
// succession chain rather than from an operator's -join, and to no other at addr.
func (p *SocketPort) DialPeer(peerID uint32, addr string) error {
	return p.transport.DialPeer(addr, p.config.ParticipantID, PeerID(peerID))
}

// Send queues one framed message for a canonical participant: a kind that bundles
// waits for the link's next Release, any other releases the link before it.
func (p *SocketPort) Send(peerID uint32, msgType uint8, payload []byte) bool {
	id, kind := PeerID(peerID), MessageType(msgType)
	p.pendMu.Lock()
	defer p.pendMu.Unlock()
	if p.config.Kinds.Traits(kind).Bundles {
		if !p.transport.Connected(id) {
			return false
		}
		p.pend(id).Add(kind, payload)
		return true
	}
	p.releaseLocked(id)
	return p.transport.Send(id, NewMessage(kind, payload))
}

// Broadcast queues one independently sequenced frame per peer. A peer whose send
// queue is full refuses the frame; the count is retained rather than discarded,
// because a refused crossing is a divergence the session must be able to see.
func (p *SocketPort) Broadcast(msgType uint8, payload []byte) {
	p.BroadcastExcept(0, msgType, payload)
}

// BroadcastExcept queues one frame per peer but one, for relaying an artifact onward
// without returning it to the link it arrived on; it bundles as Send does.
func (p *SocketPort) BroadcastExcept(exclude uint32, msgType uint8, payload []byte) {
	kind := MessageType(msgType)
	p.pendMu.Lock()
	defer p.pendMu.Unlock()
	if p.config.Kinds.Traits(kind).Bundles {
		for _, id := range p.transport.Peers() {
			if uint32(id) != exclude {
				p.pend(id).Add(kind, payload)
			}
		}
		return
	}
	for id := range p.pending {
		if uint32(id) != exclude {
			p.releaseLocked(id)
		}
	}
	refused := p.transport.BroadcastExcept(PeerID(exclude), NewMessage(kind, payload))
	if refused > 0 {
		p.refused.Add(uint64(refused))
	}
}

// Release sends each link what it is owed, as one frame.
func (p *SocketPort) Release() {
	p.pendMu.Lock()
	defer p.pendMu.Unlock()
	for id := range p.pending {
		p.releaseLocked(id)
	}
}

// pend is one link's bundle. Caller holds pendMu.
func (p *SocketPort) pend(id PeerID) *Bundle {
	b, ok := p.pending[id]
	if !ok {
		b = &Bundle{}
		p.pending[id] = b
	}
	return b
}

// releaseLocked sends one link what it is owed; a link that is gone is owed nothing.
// Caller holds pendMu.
func (p *SocketPort) releaseLocked(id PeerID) {
	b := p.pending[id]
	if b == nil || len(b.out) == 0 {
		return
	}
	frames := b.Take()
	if !p.transport.Connected(id) {
		return
	}
	for i := range frames {
		if !p.transport.Send(id, &frames[i]) {
			p.refused.Add(1)
		}
	}
}

// Connected reports whether one participant's stream is still attached. It answers
// about that participant rather than about the session, which is what a join
// waiting on one joiner needs: a peer count says nothing when others are present.
func (p *SocketPort) Connected(peerID uint32) bool {
	return p.transport.Connected(PeerID(peerID))
}

// Disconnect drops one participant's stream, reporting whether it was connected.
// It is how a coordinator refuses a join that got as far as being admitted: a
// participant left holding a handshake it could not finish would otherwise stay in
// the session receiving crossings for a world it never installed.
func (p *SocketPort) Disconnect(peerID uint32) bool {
	return p.transport.Disconnect(PeerID(peerID))
}

// Heard is when one participant's last frame arrived, false with no link to it: the
// far end answers each probe on receipt, so a link quiet past a probe interval has
// lost its far end.
func (p *SocketPort) Heard(peerID uint32) (time.Time, bool) {
	return p.transport.Heard(PeerID(peerID))
}

// PeerCount reports the currently connected participants.
func (p *SocketPort) PeerCount() int { return p.transport.PeerCount() }

// IsRunning reports whether the listener or client transport is active.
func (p *SocketPort) IsRunning() bool { return p.transport.IsRunning() }

// ConnectionState distinguishes initial wait from a lost established peer, and both
// from a host nobody can dial, which waits for nobody. ownOnly says every peer is on a
// stream of this process's own, so the port waits as one that never had any.
func (p *SocketPort) ConnectionState(ownOnly bool) ConnState {
	if !p.IsRunning() {
		return StateDisconnected
	}
	if p.PeerCount() > 0 && !ownOnly {
		return StateConnected
	}
	if p.unreachable() {
		return StateIdle
	}
	if p.ever.Load() && !ownOnly {
		return StateDisconnected
	}
	return StateConnecting
}

// Addr returns the bound address, nil for a client or before Start.
func (p *SocketPort) Addr() net.Addr { return p.transport.Addr() }

// Doors are every address this port takes joins at, the one Addr names first.
func (p *SocketPort) Doors() []net.Addr { return p.transport.Addrs() }

// Peers returns the connected participants in a stable order, for a caller that
// schedules per link rather than per session.
func (p *SocketPort) Peers() []uint32 {
	ids := p.transport.Peers()
	out := make([]uint32, len(ids))
	for i, id := range ids {
		out[i] = uint32(id)
	}
	return out
}

// SetLinkReport publishes what this instance tells a probing peer about its own
// picture. It is called from the tick and read from the read goroutine, so it is
// stored whole and replaced rather than mutated.
func (p *SocketPort) SetLinkReport(r LinkReport) { p.report.Store(&r) }

// LinkMetric returns one peer's link estimate. The zero value is an unmeasured
// link, which a controller reads as "no evidence" rather than as a slow link.
func (p *SocketPort) LinkMetric(peer uint32) linkpace.Metrics {
	_, out, live := p.transport.Bytes(PeerID(peer))
	p.meterMu.Lock()
	defer p.meterMu.Unlock()
	m, ok := p.meters[PeerID(peer)]
	if !ok {
		return linkpace.Metrics{}
	}
	metrics := m.link.Metrics()
	if live {
		metrics.Backlog = m.backlog(out)
	}
	return metrics
}

// A join capture measures throughput before ordinary probes have enough data.
func (p *SocketPort) ObserveTransfer(peer uint32, bytes int64, elapsed time.Duration) {
	p.meterMu.Lock()
	defer p.meterMu.Unlock()
	p.meterLocked(PeerID(peer)).link.ObserveTransfer(bytes, elapsed)
}

// ObserveHold records whether the sender's frames for peer are waiting on its link.
func (p *SocketPort) ObserveHold(peer uint32, held bool) {
	p.meterMu.Lock()
	defer p.meterMu.Unlock()
	p.meterLocked(PeerID(peer)).hold(time.Now(), held) // [wall] the link, not the game
}

// meterLocked returns one peer's measurement state, creating it on first use.
// Caller MUST hold meterMu.
func (p *SocketPort) meterLocked(id PeerID) *linkMeter {
	m, ok := p.meters[id]
	if !ok {
		m = newLinkMeter(p.config.ProbeInterval, p.config.ProbeLostAfter)
		p.meters[id] = m
	}
	return m
}

// Probe off the simulation clock so a stalled game still notices a lost link.
func (p *SocketPort) probeLoop() {
	defer close(p.probeDone)
	ticker := time.NewTicker(p.config.ProbeInterval) // [wall] the link, not the game
	defer ticker.Stop()
	for {
		select {
		case <-p.probeStop:
			return
		case <-ticker.C:
		}
		p.probePeers()
	}
}

// probePeers sends one probe to each connected participant and retires the
// meters of the ones that have gone.
func (p *SocketPort) probePeers() {
	peers := p.transport.Peers()
	now := time.Now() // [wall] the round trip's own origin

	p.meterMu.Lock()
	live := make(map[PeerID]struct{}, len(peers))
	seqs := make([]uint32, len(peers))
	for i, id := range peers {
		live[id] = struct{}{}
		seqs[i] = p.meterLocked(id).nextProbe(now)
	}
	for id := range p.meters {
		if _, ok := live[id]; !ok {
			delete(p.meters, id)
		}
	}
	p.meterMu.Unlock()

	for i, id := range peers {
		p.transport.Send(id, NewMessage(MsgLinkProbe, encodeProbe(seqs[i])))
	}
}

// answerProbe replies to one probe on the goroutine that read it, which is what
// keeps the measurement a wire round trip rather than a statement about how
// often this instance runs a tick.
func (p *SocketPort) answerProbe(id PeerID, payload []byte) {
	in, _, ok := p.transport.Bytes(id)
	if !ok {
		return
	}
	var report LinkReport
	if r := p.report.Load(); r != nil {
		report = *r
	}
	if echo := encodeEcho(payload, in, report, time.Since(probeEpoch)); echo != nil {
		p.transport.Send(id, NewMessage(MsgLinkEcho, echo))
	}
}

// observeEcho folds one answered probe into that link's estimate.
func (p *SocketPort) observeEcho(id PeerID, payload []byte) {
	seq, delivered, answered, report, ok := decodeEcho(payload)
	if !ok {
		return
	}
	_, out, live := p.transport.Bytes(id)
	if !live {
		return
	}
	p.meterMu.Lock()
	p.meterLocked(id).observe(time.Now(), seq, delivered, out, answered, report) // [wall]
	p.meterMu.Unlock()
}

// Drain implements the game-side poll contract without blocking a tick.
func (p *SocketPort) Drain(dst []Inbound) int { return p.inbound.take(dst) }

// Ingress is the frame bytes peer's link has delivered, counted as they are decoded
// whatever became of the frames; zero with no such link.
func (p *SocketPort) Ingress(peer uint32) uint64 {
	in, _, _ := p.transport.Bytes(PeerID(peer))
	return in
}

// Inject replays a frame the join handshake read off the stream before this port
// owned it. A mid-run joiner reads its start gate and its capture from the raw
// connection, and the host's crossings of the meantime arrive on the same stream, so
// they are held and handed to the port here. They are in no share of its queue: the
// gate bounded them.
func (p *SocketPort) Inject(peer uint32, msgType uint8, payload []byte) {
	p.receive(PeerID(peer), NewMessage(MessageType(msgType), payload), false)
}

// Changes wakes startup coordination after connect, disconnect or ready.
func (p *SocketPort) Changes() <-chan struct{} { return p.changes }

// Confirmed reports whether this peer's current link passed its start gate.
func (p *SocketPort) Confirmed(peerID uint32) bool {
	p.readyMu.Lock()
	defer p.readyMu.Unlock()
	return p.confirmed[PeerID(peerID)]
}

// Errors exposes asynchronous accept and handshake failures, and the links closed for
// what they sent, a line each.
func (p *SocketPort) Errors() <-chan error { return p.errors }

// Dropped counts the frames past a link's share of the queue, each of which closed
// its link.
func (p *SocketPort) Dropped() uint64 { return p.dropped.Load() }

// LinkTotals are the bytes this port's links carried, framed by kind before their
// deflate and on the wire after it, over every link it has had.
func (p *SocketPort) LinkTotals() LinkTotals { return p.transport.Totals() }

// Refused reports outbound frames a peer's send queue could not take.
func (p *SocketPort) Refused() uint64 { return p.refused.Load() }

// Received reports complete non-control frames admitted by the read loop.
func (p *SocketPort) Received() uint64 { return p.received.Load() }

func (p *SocketPort) onConnect(id PeerID, served bool) {
	p.ever.Store(true)
	p.inbound.put(Inbound{Kind: InboundConnect, Peer: id, Served: served}, false)
	p.signal()
}

func (p *SocketPort) onDisconnect(id PeerID) {
	// A confirmation belongs to a link, not to an identity: this one returns to the
	// pool, and the participant that takes it next has its own world to install.
	p.readyMu.Lock()
	delete(p.confirmed, id)
	p.readyMu.Unlock()
	p.inbound.put(Inbound{Kind: InboundDisconnect, Peer: id}, false)
	p.signal()
}

func (p *SocketPort) onMessage(id PeerID, msg *Message) { p.receive(id, msg, true) }

// ErrPastShare is why a port closed a link that left more frames waiting than its
// share of the queue.
var ErrPastShare = errors.New("sent more than this run takes in at once")

// receive takes one frame, own where id's link delivered it to this port. A link with
// its share waiting is closed for the next: dropping it in silence would leave the
// two ends apart.
func (p *SocketPort) receive(id PeerID, msg *Message, own bool) {
	if msg == nil {
		return
	}
	switch msg.Type {
	case p.config.Kinds.Ready:
		// The joiner's port counts delivered bytes from zero from here on, and the
		// capture its gate read is in this end's sent count: a new origin.
		p.meterMu.Lock()
		p.meterLocked(id).rebase()
		p.meterMu.Unlock()
		p.readyMu.Lock()
		p.confirmed[id] = true
		p.readyMu.Unlock()
		p.signal()
		return
	// The round trip never reaches the game. Answering here rather than from a
	// tick is what makes the number a property of the link, and swallowing the
	// echo here is what keeps network timing out of the simulation: the world's
	// only view of it is the estimate it may schedule transport from.
	case MsgLinkProbe:
		p.answerProbe(id, msg.Payload)
		return
	case MsgLinkEcho:
		p.observeEcho(id, msg.Payload)
		return
	}
	p.received.Add(1)
	if !p.inbound.put(Inbound{Kind: InboundMessage, Peer: id, Msg: msg}, own) {
		p.dropped.Add(1)
		if p.transport.Disconnect(id) {
			p.reportError(fmt.Errorf("participant %d %w", id, ErrPastShare))
		}
	}
	p.signal()
}

func (p *SocketPort) signal() {
	select {
	case p.changes <- struct{}{}:
	default:
	}
}

func (p *SocketPort) reportError(err error) {
	if p.onError != nil {
		p.onError(err)
	}
	// What Errors shows is a line; the rest, a panic's stack, is the log's alone.
	if line, _, more := strings.Cut(err.Error(), "\n"); more {
		err = PlainError{line, err}
	}
	select {
	case p.errors <- err:
	default:
	}
	p.signal()
}
