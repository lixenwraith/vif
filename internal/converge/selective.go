package converge

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// retainedCapture is one published capture and its index, kept so the host can
// answer a request naming it: the guest compared against the manifest for tick T,
// so the answer must come from the capture at tick T rather than from whatever is
// held when the request lands. A tick out of the ring is answered with a keyframe.
type retainedCapture struct {
	tick  uint64
	term  network.AuthorityTerm
	root  uint64
	index *snapshot.Manifest

	// authored marks a record this instance produced rather than adopted. An
	// authority's retention is authored; a receiver's — and therefore a relay's —
	// is not, and the difference is what the relay role rests on: an adopted record
	// may be served only because its root is provably the authority's, so a
	// substituted page fails the same check that catches a corrupt wire.
	authored bool
}

// awaitingRepair is what a receiver keeps between sending a request and the repair
// arriving: the capture it compared, the index over it, and the manifest it answers.
// A bounded few are outstanding, because a round trip longer than one cadence is
// about a fifth of them. They never combine: a repair matches exactly one entry by
// tick, and applying it drops that entry and everything older.
type awaitingRepair struct {
	tick     uint64
	capture  snapshot.SharedCapture
	index    *snapshot.Manifest
	manifest snapshot.CorrectionManifest
	from     uint32
}

// readWorld is this instance's world as one tick closed: a whole capture an index
// is built over later, or the index built in place as the tick closed beside a
// capture without rows, which proves a root and repairs nothing.
type readWorld struct {
	capture snapshot.SharedCapture
	index   *snapshot.Manifest // nil over a whole capture
}

// selectiveState is the exchange half of the correction protocol, on whichever side
// this run turns out to be. selectiveMu rather than publishMu covers it, and that is
// a lock-order rule: the order here is publishMu then the world lock, and inbound
// frames arrive the other way round, so a queue they append to may not sit behind
// publishMu. selectiveMu is never taken while acquiring the world lock.
type selectiveState struct {
	// Host: the retention ring, and the receivers' answers to its manifests waiting to
	// be served, which hashes and compresses and so runs off the world lock.
	retained []retainedCapture
	requests []received
	// The index of the hold this authority last said it has, nil once it is over (HoldEnded).
	heldIndex *snapshot.CorrectionManifest

	// Guest: the newest manifest that has arrived and not been answered, the
	// baselines whose repairs are outstanding, the repair arriving in chunks and
	// those that have arrived, and the cannot-serve answers a relaying neighbor
	// returned instead of one.
	manifests [][]byte
	shards    link.SnapshotAssembly
	shardSets [][]byte
	unserved  [][]byte
	awaiting  []*awaitingRepair

	// forward is the newest manifest this instance has answered and not yet passed
	// on, held until it can serve the tick that manifest names. Forwarding earlier
	// would forward a question this instance cannot answer, and the participant
	// behind would degrade for no reason; waiting one exchange buys it the whole
	// selective path for a cadence of freshness.
	forward     []byte
	forwardTick uint64
	forwardFrom uint32

	// heldManifest is one that arrived ahead of this instance's clock, or of its reset, kept
	// until it stands at the tick it describes, and heldRun the run it is of; a newer arrival
	// replaces it.
	heldManifest []byte
	heldRun      uint64

	// want holds the ticks an index has named or promised this instance, and at the
	// worlds TickClosed read as each closed; answerManifest takes the one its index
	// describes. Both hold the newest two. newest is the last manifest to arrive,
	// decoded, which a tick closing under it is indexed against in place, and came how
	// many have.
	want   []uint64
	at     []readWorld
	newest snapshot.CorrectionManifest
	came   uint64

	// wantKeyframe records that this receiver wants a whole world, asked for or not, so a
	// manifest arriving in the meantime is answered with a request for one rather than
	// starting a repair that cannot help. askedHeld is the index a hold's ask named last
	// (askHeld), until a whole world is installed.
	wantKeyframe bool
	askedHeld    heldAsk

	// source is the participant this receiver's manifests arrive from, which is
	// where its answers go. It is the authority on a direct link and the relaying
	// neighbor otherwise — a receiver answers whoever asked it, and the protocol
	// stays honest about not knowing the topology.
	source uint32
}

// === host: publishing the index ===

// silenceLimit is how many unanswered manifests make a peer silent: the ones its
// round trip and the backlog queued ahead of them keep in flight, plus
// SnapshotManifestSilenceCorrections.
func silenceLimit(p *peerPublisher, tick time.Duration) int {
	m, inFlight := p.metrics, 0
	trip := m.RTT
	if m.Throughput > 0 {
		trip += time.Duration(float64(m.Backlog) / m.Throughput * float64(time.Second))
	}
	if cadence := time.Duration(p.plan.CadenceTicks) * tick; cadence > 0 {
		inFlight = int(trip / cadence)
	}
	return parameter.SnapshotManifestSilenceCorrections + inFlight
}

// publishManifest sends the index for one capture to the due peers in the selective
// protocol and returns the ones owed a body too: it did not reach them, or they answer
// none, and the index alone would leave them holding nothing they can act on. Naming them
// here keeps the skip recorded where it is made.
// Caller MUST hold publishMu, and MUST NOT hold the world lock.
func (c *Corrections) publishManifest(port engine.NetworkPort, index *snapshot.Manifest, due []uint32) ([]uint32, error) {
	started := time.Now() // [wall] telemetry only; outside the world lock
	summary := index.Summary()
	tick := summary.Header.Tick
	// One body per promised next tick: peers on one cadence share it.
	bodies := make(map[uint64][]byte, 1)
	body := func(next uint64) ([]byte, error) {
		if b, ok := bodies[next]; ok {
			return b, nil
		}
		summary.Next = next
		b, err := snapshot.EncodeManifest(summary)
		if err != nil {
			return nil, fmt.Errorf("correction manifest encode: %w", err)
		}
		if len(b) > link.MaxPayloadSize {
			// A header and partition outgrowing a frame would mean a section vector
			// no descent could be cheap over; fall back rather than chunk it.
			return nil, fmt.Errorf("correction manifest is %d bytes, past one frame", len(b))
		}
		bodies[next] = b
		return b, nil
	}

	var owed []uint32
	sent, bytes := 0, 0
	for _, id := range due {
		p := c.peers[id]
		if p == nil {
			continue
		}
		b, err := body(p.nextDue(tick))
		if err != nil {
			return due, err
		}
		silent := p.silence >= silenceLimit(p, c.bounds.TickInterval)
		if p.wholeTick != c.lastKeyTick {
			p.wide = 0 // a world made for another link moved the baseline a body names
		}
		switch {
		case p.wide > 0 && (p.owed == nil || !p.owed.whole):
			// Diverged too widely to repair last time; owed a body instead, once the whole
			// world it names has left: nothing partial is owed beside that.
			p.wide--
		case !port.Send(id, uint8(network.MsgStateManifest), b):
			p.refused++
		default:
			p.manifestTick = tick
			p.silence++
			sent++
			bytes += len(b)
			if !silent {
				continue
			}
			// Answering nothing, so owed a body too. The index goes on beside it: a body names a
			// baseline this peer may not hold, and the first index it answers ends the silence.
		}
		owed = append(owed, id)
	}
	m := c.tel
	m.HashUS.Store(time.Since(started).Microseconds())
	if sent > 0 {
		m.ManifestSent.Add(1)
		m.ManifestBytesSent.Add(int64(bytes))
		c.recordSelectiveSizeLocked(bytes / sent)
	}
	return owed, nil
}

// retainLocked adds one capture and its index to the bounded ring.
// Caller MUST hold publishMu.
func (c *Corrections) retainLocked(cap snapshot.SharedCapture, index *snapshot.Manifest, authored bool) {
	c.selective.retained = keepNewest(append(c.selective.retained, retainedCapture{
		tick: cap.Header.Tick, term: cap.Header.Term, root: index.Root(),
		index: index, authored: authored,
	}), parameter.SnapshotManifestRetention)
	c.tel.RelayRetained.Store(int64(len(c.selective.retained)))
}

// retain is retainLocked for a caller that holds no lock, which is every receiver
// path: a receiver retains what it has just proved it holds, and it does so
// outside the publication schedule because it is not publishing.
func (c *Corrections) retain(cap snapshot.SharedCapture, index *snapshot.Manifest, authored bool) {
	c.publishMu.Lock()
	c.retainLocked(cap, index, authored)
	c.publishMu.Unlock()
}

// retentionEvidence is what this instance can prove it holds: the newest
// authoritative tick it has an index over, and how many such records. It reads the
// ring rather than taking a capture because a fresh capture proves only what the
// candidate believes — a record is in the ring only because its root was the
// authority's, so the ring is evidence about the session.
func (c *Corrections) retentionEvidence() (uint64, int) {
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	newest := uint64(0)
	for _, r := range c.selective.retained {
		newest = max(newest, r.tick)
	}
	return newest, len(c.selective.retained)
}

// retainInstalled indexes a capture installed whole, so this instance can answer
// for the authority: a successor proves its world current and a relay serves those
// behind it. The capture is the authority's byte for byte, so the index carries the
// authority's root. A keyframe retained as baseline and again on commit is indexed once.
func (c *Corrections) retainInstalled(cap snapshot.SharedCapture) {
	if cap.Header.Term == 0 || c.holdsRetention(cap.Header.Tick) {
		return // not an authoritative artifact, or already answered for
	}
	index, err := c.inst.Encoder().Build(cap, cap.Header.Authority)
	if err != nil {
		return
	}
	c.retain(cap, index, false)
}

// retainedAtLocked finds the capture a request names. Caller MUST hold publishMu.
func (c *Corrections) retainedAtLocked(tick uint64) (retainedCapture, bool) {
	for i := len(c.selective.retained) - 1; i >= 0; i-- {
		if c.selective.retained[i].tick == tick {
			return c.selective.retained[i], true
		}
	}
	return retainedCapture{}, false
}

// === host: serving a repair ===

// serveRequests answers every queued request, between two ticks, on whatever drives
// this instance. Nothing here holds the world lock: the captures being compared were
// read on the cadence and hashed then.
func (c *Corrections) serveRequests() {
	c.selectiveMu.Lock()
	pending := c.selective.requests
	c.selective.requests = nil
	c.selectiveMu.Unlock()
	if len(pending) == 0 {
		return
	}
	port := c.inst.Transport()
	for _, req := range pending {
		c.serveOne(port, req)
	}
}

// serveOne answers one request, falling back to a keyframe whenever a repair
// cannot be built or would not be worth building.
func (c *Corrections) serveOne(port engine.NetworkPort, pending received) {
	m := c.tel
	req, err := func() (req snapshot.CorrectionRequest, err error) {
		defer c.refusePanic("correction request", pending.from, &err)
		return snapshot.DecodeCorrectionRequest(pending.body)
	}()
	if err != nil {
		m.ShardsRefused.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "correction request refused",
				"peer", pending.from, "error", err.Error())
		}
		return
	}

	// It answers an index that left here, so one past the clock answers none.
	at := c.followRun()
	if !c.authority.admit(req.Term, pending.from) || req.Run != at.Run || req.Tick > at.Tick {
		m.ShardsRefused.Add(1)
		return
	}
	// Recorded on a relay too, for a leaf's: its own answer is the proof it reports.
	c.publishMu.Lock()
	p := c.peerLocked(pending.from)
	if p != nil {
		p.silence = 0
		p.answeredTick = req.Tick
		p.relayed = slices.Clone(req.Relayed)
		for i := range p.relayed {
			if leaf := &p.relayed[i]; leaf.Proved > at.Tick {
				leaf.Proved = 0 // no proof, and no reason to refuse its relay
			}
		}
		if req.Converged() {
			p.provedTick = max(p.provedTick, req.Tick)
			// A partial answer owed for an older tick repairs a world the peer has
			// since proved it holds; a whole one stays, since a delta may name it.
			if o := p.owed; o != nil && !o.whole && o.tick < req.Tick {
				p.owed = nil
			}
		}
	}
	if req.Version != snapshot.ManifestVersion || req.Schema != snapshot.Schema {
		c.publishMu.Unlock()
		m.ShardsRefused.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "correction request refused",
				"peer", pending.from, "version", req.Version, "schema", req.Schema)
		}
		return
	}
	if req.Converged() {
		c.publishMu.Unlock()
		return // the cheapest correction there is: the receiver already agrees
	}
	if p != nil && p.answered(req.Tick) {
		// By the whole world on its way, which drops whatever the receiver waits for. A hold
		// brings no later index to ask again at, so there the held tick's follows an earlier.
		short := p.wholeTick < req.Tick && c.inst.Held()
		c.publishMu.Unlock()
		if short {
			c.sendKeyframeTo(port, pending.from, req.Tick)
		}
		return
	}
	// A repair for a tick the peer has since proved it holds would be refused on
	// arrival as outgrown; only a whole world is still worth sending.
	var proved uint64
	if p != nil {
		proved = p.provedTick
	}
	held, ok := c.retainedAtLocked(req.Tick)
	authored := ok && held.authored
	c.publishMu.Unlock()

	// A tick this authority has let go of was superseded by an index already sent
	// to the peer; only a peer that asks for a whole world is sent one.
	if !ok && c.authority.isAuthority() {
		if req.Keyframe {
			c.sendKeyframeTo(port, pending.from, req.Tick)
		}
		return
	}
	if ok && req.Tick < proved && !req.Keyframe {
		m.ShardsRefused.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "correction request outgrown",
				"peer", pending.from, "tick", req.Tick, "proved", proved)
		}
		return
	}
	// A request this instance did not author the answer to is a relayed one: served
	// from retention if that holds the tick, refused in words if not — never with a
	// body from another baseline, never forwarded, which would be the routing layer
	// this protocol deliberately lacks. A whole world it cannot author it asks its
	// own source for, as a receiver does; the one it is sent reaches the leaf through it.
	if !authored {
		if req.Keyframe {
			c.sendUnserved(port, pending.from, req, "a relay cannot author a whole world")
			c.wantWholeWorld()
			if c.inst.Held() {
				c.askHeld()
			}
			return
		}
		if c.serveRelayed(port, pending, req) {
			return
		}
		c.sendUnserved(port, pending.from, req, "this participant retains no index for that tick")
		return
	}

	c.publishMu.Lock()
	held, ok = c.retainedAtLocked(req.Tick)
	if !ok || req.Keyframe {
		c.publishMu.Unlock()
		c.sendKeyframeTo(port, pending.from, req.Tick)
		return
	}
	m.ShardsRequested.Add(int64(countRequestedPages(req)))
	set, pages, err := func() (snapshot.CorrectionShardSet, int, error) {
		defer c.publishMu.Unlock()
		return c.buildRepair(held.index, req, pending.from)
	}()
	if err == nil && pages == 0 {
		// The roots differed and no page did: the two hold different sections or
		// identities, which no page repairs.
		err = errors.New("no page differs under the receiver's partition")
	}
	if err != nil {
		m.ShardsRefused.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "repair not built",
				"peer", pending.from, "tick", req.Tick, "error", err.Error())
		}
		c.sendKeyframeTo(port, pending.from, req.Tick)
		return
	}

	body, err := snapshot.EncodeShardSet(set)
	var chunks [][]byte
	if err == nil && c.repairIsWorthSending(len(body)) {
		chunks, err = link.EncodeSnapshotChunksOf(set.Header.Run, req.Tick, uint64(set.Header.Term), false, body, parameter.SnapshotCorrectionChunkBytes)
	}
	if err != nil || chunks == nil {
		// A repair wider than the world it stands in for is not repairing anything.
		// The peer is dropped out of the exchange for a few publications and served
		// whole bodies, then tried again: the condition is the world's rather than
		// the peer's and it ends when the storm does.
		if c.sendKeyframeTo(port, pending.from, req.Tick) {
			c.widen(pending.from)
		}
		return
	}
	c.sendOwed(port, pending.from, owedSend{typ: network.MsgStateShard, frames: chunks, tick: req.Tick})
	m.ShardsSent.Add(int64(pages))
	m.ShardBytesSent.Add(int64(len(body)))
	c.publishMu.Lock()
	c.recordSelectiveSizeLocked(len(body))
	c.publishMu.Unlock()
	if c.log.On("converge", vlog.LevelDebug) {
		c.log.Debug("converge", "msg", "repair sent",
			"peer", pending.from, "tick", req.Tick, "pages", pages, "bytes", len(body),
			"sections", requestedSections(req))
	}
}

// buildRepair is the repair req, off from, asks of a retained index; a panic over what it
// names is its refusal.
func (c *Corrections) buildRepair(index *snapshot.Manifest, req snapshot.CorrectionRequest, from uint32) (set snapshot.CorrectionShardSet, pages int, err error) {
	defer c.refusePanic("correction request", from, &err)
	return snapshot.BuildShardSet(index, req)
}

// widen drops one peer out of the selective exchange for the next few
// publications, so it is served the ordinary correction body instead.
func (c *Corrections) widen(id uint32) {
	c.publishMu.Lock()
	if p := c.peers[id]; p != nil {
		p.wide = parameter.SnapshotManifestSilenceCorrections
	}
	c.publishMu.Unlock()
}

// wantWholeWorld makes this instance's next answer to its source ask for a whole
// world: a relay asked for one it cannot author passes the need up this way, since
// the keyframe it is sent goes down to the participants behind it.
func (c *Corrections) wantWholeWorld() {
	c.selectiveMu.Lock()
	c.selective.wantKeyframe = true
	c.selectiveMu.Unlock()
}

// heldAsk names the index a hold's ask was made of.
type heldAsk struct {
	run, tick uint64
	term      network.AuthorityTerm
	asked     bool
}

// askHeld asks for the whole world of the newest index this instance was sent, for a hold,
// which brings no later one to carry the need: the authority where it has a link to it, since
// the source may be hearing it from this instance, and else that source. An index is asked
// of once, whatever wanted a whole world before, until one is installed.
func (c *Corrections) askHeld() {
	run := c.inst.Position().Run
	c.selectiveMu.Lock()
	newest, from := c.selective.newest, c.selective.source
	ask := heldAsk{newest.Header.Run, newest.Header.Tick, newest.Header.Term, true}
	if ask == c.selective.askedHeld || ask.run != run {
		c.selectiveMu.Unlock()
		return
	}
	c.selective.askedHeld = ask
	c.selectiveMu.Unlock()
	if host := c.authority.Holder(); c.authority.linked(host) {
		from = uint32(host)
	}
	c.requestKeyframe(from, newest)
}

// repairIsWorthSending reports whether a repair of this size is still cheaper than
// the whole world it stands in for: the keyframe this instance has measured, or the
// transfer ceiling where it has none. A relay serving from retention bounds by the
// ceiling alone (serveRelayed): it has no whole world to send instead.
func (c *Corrections) repairIsWorthSending(bytes int) bool {
	c.publishMu.Lock()
	keyframe := c.sizes.Keyframe
	c.publishMu.Unlock()
	if keyframe == 0 {
		return bytes <= link.MaxSnapshotBytes
	}
	return int64(bytes) < keyframe
}

// countRequestedPages is how many pages a request put in play, which is the unit
// the shard counters are reported in.
func countRequestedPages(req snapshot.CorrectionRequest) int {
	n := 0
	for _, s := range req.Sections {
		n += len(s.Hash)
	}
	return n
}

// requestedSections names the sections a request put in play, for the log.
func requestedSections(req snapshot.CorrectionRequest) string {
	ids := make([]string, 0, len(req.Sections))
	for _, s := range req.Sections {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, ",")
}

// sendKeyframeTo pushes a whole compressed capture at one peer and reports whether it did:
// the bounded fallback of what a repair cannot answer. minTick is what the receiver
// asked about, so a staler baseline is refreshed by reading the world, once a cadence for
// every link together: a request that needs another sooner is left for the peer's next
// answer. A held clock passes no cadence, and its one world answers every request.
func (c *Corrections) sendKeyframeTo(port engine.NetworkPort, id uint32, minTick uint64) bool {
	if port == nil {
		return false
	}
	c.publishMu.Lock()
	at := c.followRunLocked()
	made := c.keyReadLocked()
	if !made || c.baseline.Header.Tick < minTick {
		if made && at.Tick < c.lastKeyTick+parameter.SnapshotCadenceMinTicks && !c.inst.Held() {
			c.publishMu.Unlock()
			return false
		}
		if _, _, err := c.takeKeyframe(); err != nil {
			c.publishMu.Unlock()
			c.log.Warn("converge", "msg", "keyframe fallback not captured", "error", err.Error())
			return false
		}
	}
	cap, body := c.baseline, c.keyBody
	if body == nil {
		var err error
		body, err = c.inst.Encoder().EncodeCapture(cap)
		if err != nil {
			c.publishMu.Unlock()
			c.log.Warn("converge", "msg", "keyframe fallback not encoded", "error", err.Error())
			return false
		}
		c.keyBody = body
	}
	// The peer is being served a whole world, so its standing in the selective
	// exchange starts again from the state it is about to hold.
	chunks, err := link.EncodeSnapshotChunksOf(cap.Header.Run, cap.Header.Tick, uint64(cap.Header.Term), true, body, parameter.SnapshotCorrectionChunkBytes)
	if p := c.peerLocked(id); p != nil && err == nil {
		p.silence = 0
		p.owe(owedSend{typ: network.MsgStateCorrection, frames: chunks, tick: cap.Header.Tick, whole: true})
	}
	c.releaseLocked(port)
	c.publishMu.Unlock()
	if err != nil {
		c.log.Warn("converge", "msg", "keyframe fallback not chunked", "error", err.Error())
		return false
	}
	// Counted where every other correction body is: a fallback is not free, and a
	// wire total that omitted it would flatter the protocol that provoked it.
	c.tel.SentBytes.Add(int64(len(body)))
	c.tel.KeyframeFallback.Add(1)
	if c.log.On("converge", vlog.LevelDebug) {
		c.log.Debug("converge", "msg", "keyframe fallback sent",
			"peer", id, "tick", cap.Header.Tick, "bytes", len(body))
	}
	return true
}

// === guest: answering the index ===

// applyAnswers drains whatever selective traffic has arrived, applies the repairs and the
// refusals, and returns the manifests and the link they came on for answerNewest. The order
// is deliberate: a repair is state and a manifest only a question, and a newer manifest
// then supersedes the awaited repair, so nothing older lands after something newer.
func (c *Corrections) applyAnswers() (manifests [][]byte, from uint32) {
	c.selectiveMu.Lock()
	manifests = c.selective.manifests
	if len(manifests) == 0 && c.selective.heldManifest != nil {
		manifests = [][]byte{c.selective.heldManifest}
	}
	c.selective.heldManifest = nil
	shardSets := c.selective.shardSets
	unserved := c.selective.unserved
	from = c.selective.source
	c.selective.manifests, c.selective.shardSets, c.selective.unserved = nil, nil, nil
	c.selectiveMu.Unlock()

	for _, body := range shardSets {
		c.applyRepair(body)
	}
	for _, body := range unserved {
		c.applyUnserved(body)
	}
	return manifests, from
}

// answerNewest answers the newest of the manifests one drain brought.
func (c *Corrections) answerNewest(manifests [][]byte, from uint32) {
	if len(manifests) == 0 {
		return
	}
	// Only the newest manifest opens an exchange: an older one describes a state
	// the authority has moved past, and answering it would spend a round trip
	// repairing this instance onto a world nobody holds any more.
	newest := manifests[len(manifests)-1]
	want, ok := c.readIndex(newest, from)
	if !ok {
		return
	}
	c.hear(want.Header, from)
	// Compared at the tick it describes, for the reason a correction is applied
	// there: this instance's world moves, and an index over a tick it has not
	// reached would name every page different and buy a repair of nothing. Past
	// the hold window it is answered now; the repair then jumps the clock.
	if ahead, ok := c.manifestAhead(want); ok && ahead <= c.holdWindow() {
		c.selectiveMu.Lock()
		c.selective.heldManifest, c.selective.heldRun = newest, want.Header.Run
		c.selectiveMu.Unlock()
		return
	}
	tick, ok := c.answerManifest(newest, from, int64(len(manifests)))
	if !ok {
		return // refused; there is nothing worth passing on
	}
	c.holdForward(newest, from, tick)
	c.flushForward()
}

// readIndex decodes an index off from, and compareIndex is this instance's answer to one, mine
// being its own index of the world it answers from. Either reports whether it read: one that
// does not, a panic over it included, is refused and counted.
func (c *Corrections) readIndex(body []byte, from uint32) (want snapshot.CorrectionManifest, ok bool) {
	want, err := func() (want snapshot.CorrectionManifest, err error) {
		defer c.refusePanic("correction index", from, &err)
		return snapshot.DecodeManifest(body)
	}()
	return want, c.indexRead(from, err)
}

func (c *Corrections) compareIndex(mine *snapshot.Manifest, want snapshot.CorrectionManifest, from uint32) (req snapshot.CorrectionRequest, sections, pages int, ok bool) {
	err := func() (err error) {
		defer c.refusePanic("correction index", from, &err)
		req, sections, pages = snapshot.CompareRequest(mine, want)
		return nil
	}()
	return req, sections, pages, c.indexRead(from, err)
}

// indexRead reports that an index off from was read, counting one that err refuses.
func (c *Corrections) indexRead(from uint32, err error) bool {
	if err == nil {
		return true
	}
	c.tel.BaselineRefusals.Add(1)
	if c.log.On("converge", vlog.LevelDebug) {
		c.log.Debug("converge", "msg", "manifest refused", "peer", from, "error", err.Error())
	}
	return false
}

// manifestAhead reports how far ahead of this instance's clock a manifest's tick is, and
// whether it is ahead at all, as one of the next run is that is held or at its first tick: a
// hold sends it once, to a guest whose own reset may be on its way.
func (c *Corrections) manifestAhead(want snapshot.CorrectionManifest) (uint64, bool) {
	at := c.inst.Position()
	switch {
	case want.Header.Run == at.Run+1 && (want.Header.Held || want.Header.Tick == 0):
		return 0, true
	case want.Header.Run != at.Run || want.Header.Tick <= at.Tick:
		return 0, false
	}
	return want.Header.Tick - at.Tick, true
}

// holdForward records the newest manifest this instance has answered, replacing
// whatever it was holding: an older one describes a state the authority has moved
// past, and passing it on would send the participants behind this one to repair
// themselves onto a world nobody holds.
func (c *Corrections) holdForward(body []byte, from uint32, tick uint64) {
	c.selectiveMu.Lock()
	c.selective.forward, c.selective.forwardTick, c.selective.forwardFrom = body, tick, from
	c.selectiveMu.Unlock()
}

// flushForward passes the held manifest on once this instance can answer for the
// tick it names, and never behind its own notice that its author went: whoever is
// behind would read it as that one's word since (Authority.holdsSince).
func (c *Corrections) flushForward() {
	c.selectiveMu.Lock()
	body, tick, from := c.selective.forward, c.selective.forwardTick, c.selective.forwardFrom
	c.selectiveMu.Unlock()
	if body == nil || c.authority.awaitsNone() || !c.holdsRetention(tick) {
		return
	}
	c.selectiveMu.Lock()
	c.selective.forward, c.selective.forwardTick = nil, 0
	c.selectiveMu.Unlock()
	c.forwardManifest(body, from, tick)
}

// holdsRetention reports whether this instance can answer a request naming tick.
func (c *Corrections) holdsRetention(tick uint64) bool {
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	_, ok := c.retainedAtLocked(tick)
	return ok
}

// worldAt is this instance's world at the tick want names: the reading TickClosed
// took there, with its index when one was built in place against want, or the
// present when neither stands, which is counted where the clock is past the tick.
func (c *Corrections) worldAt(want snapshot.CorrectionManifest) (snapshot.SharedCapture, *snapshot.Manifest, error) {
	var (
		at    readWorld
		found bool
	)
	c.selectiveMu.Lock()
	kept := c.selective.at[:0]
	for _, r := range c.selective.at {
		switch tick := r.capture.Header.Tick; {
		case tick == want.Header.Tick:
			at, found = r, true
		case tick > want.Header.Tick:
			kept = append(kept, r)
		}
	}
	c.selective.at = kept
	c.selectiveMu.Unlock()
	if found && at.index == nil {
		return at.capture, nil, nil
	}
	if found && at.index.Root() == want.Root && at.index.Summary().Authority == want.Authority &&
		at.capture.Header.Term == want.Header.Term {
		return at.capture, at.index, nil
	}
	// An index built against another manifest proves nothing about this one, and
	// its capture holds no rows to repair: the present answers, off its tick unless an
	// install took the reading of the tick that stands.
	cap, err := c.inst.CaptureShared()
	if cap.Header.Tick != want.Header.Tick {
		c.tel.ManifestsOffTick.Add(1)
	}
	return cap, nil, err
}

// TickClosed runs under the world lock after every tick. A guest reads its world
// here when an index names or promises this tick, in place when that index is in
// hand and its root agrees, so the answer the design is for copies nothing; a host
// wakes its pump, so a publication describes the tick that just closed rather than
// a timer's phase.
func (c *Corrections) TickClosed(tick uint64) {
	if c.authority.isAuthority() {
		c.signal()
		return
	}
	c.installedMu.Lock()
	if c.haveProved { // under a hold, which this tick says has ended
		c.lastProved, c.haveProved = snapshot.SharedCapture{}, false
	}
	c.installedMu.Unlock()
	c.selectiveMu.Lock()
	wanted := slices.Contains(c.selective.want, tick)
	if wanted {
		c.selective.want = slices.DeleteFunc(c.selective.want, func(t uint64) bool { return t <= tick })
	}
	newest, wantKeyframe := c.selective.newest, c.selective.wantKeyframe
	c.selectiveMu.Unlock()
	if !wanted {
		if c.holdingThrough(tick) {
			c.signal()
		}
		return
	}
	var read readWorld
	if at := c.inst.Position(); newest.Header.Tick == tick && newest.Header.Run == at.Run && !wantKeyframe {
		index, light, err := c.inst.IndexSharedLocked(newest.Authority, newest.Header.Term)
		if err != nil {
			c.log.Warn("converge", "msg", "manifest tick not indexed", "tick", tick, "error", err.Error())
		} else if index.Root() == newest.Root && !c.provingWorld() && !c.inst.Held() {
			read = readWorld{capture: light, index: index}
			c.tel.InPlace.Add(1)
		}
	}
	if read.index == nil {
		// The root differs, so a repair needs the rows, or a join waits for a whole
		// world, as one may yet under the hold this tick lands, which no other proof
		// follows: the capture, whose rows the index just encoded are reused by.
		at, err := c.inst.CaptureSharedLocked()
		if err != nil {
			c.log.Warn("converge", "msg", "manifest tick not captured", "tick", tick, "error", err.Error())
			return
		}
		read.capture = at
	}
	c.selectiveMu.Lock()
	c.selective.at = keepNewest(append(c.selective.at, read), 2)
	c.selectiveMu.Unlock()
	c.signal()
}

// provingWorld reports a join waiting on this instance for a world it proves,
// which an index alone cannot hand over.
func (c *Corrections) provingWorld() bool {
	c.installedMu.Lock()
	defer c.installedMu.Unlock()
	return len(c.proving) > 0
}

// signal wakes whichever loop this run drives without blocking the tick.
func (c *Corrections) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// answerManifest indexes this instance's own world against one manifest, which came on
// from, and answers it there. It returns the tick answered, and whether any was.
func (c *Corrections) answerManifest(body []byte, from uint32, arrived int64) (tick uint64, ok bool) {
	m := c.tel
	m.ManifestRecv.Add(arrived)
	m.ManifestBytesRecv.Add(int64(len(body)))

	want, ok := c.readIndex(body, from)
	if !ok {
		return 0, false
	}
	// A body goes on through a relay unread, an index once that relay has taken it: one of
	// another authority of the term held came by one that follows it, and is no way up here.
	if u := c.authority; want.Header.Term == u.Term() && !u.wrote(want.Header) {
		c.inst.LetGo(from)
	}
	// An index of the term held is its authority's word, so it is answered where that
	// is heard alone, and names no tick that authority is not known to be near.
	if !c.authority.admitWritten(want.Header, from) || !c.inst.WayUp(from) ||
		want.Header.Run != c.followRun().Run || want.Header.Tick > c.inst.Horizon() {
		m.BaselineRefusals.Add(1)
		return 0, false
	}
	if want.Version != snapshot.ManifestVersion || want.Header.Schema != snapshot.Schema {
		m.BaselineRefusals.Add(1)
		c.requestKeyframe(from, want)
		return 0, false
	}
	if err := c.inst.VerifyCaptureIdentity(want.Header); err != nil {
		m.BaselineRefusals.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "manifest describes another session", "error", err.Error())
		}
		return 0, false
	}
	// A manifest or index no newer than the world this instance has proved buys
	// nothing: compared off its tick, it would ask for a repair refused on arrival.
	if proved, ok := c.provedTick(); ok && want.Header.Tick <= proved {
		m.BaselineRefusals.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "manifest names a tick this instance has proved past",
				"tick", want.Header.Tick, "proved", proved)
		}
		return 0, false
	}

	// No repair of a tick outrun could be installed, so an answer would cost the authority a
	// whole world a cadence for nothing. The first index short of that asks for the one needed.
	if want.Header.Outrun(c.inst.Position().Tick) != nil {
		m.BaselineRefusals.Add(1)
		c.wantWholeWorld()
		return 0, false
	}

	// A copy, by a second way up, of an index another link was asked about: two repairs of
	// one tick would share the one assembly.
	c.selectiveMu.Lock()
	awaited := slices.ContainsFunc(c.selective.awaiting, func(a *awaitingRepair) bool {
		return a.tick == want.Header.Tick && a.manifest.Root == want.Root
	})
	c.selectiveMu.Unlock()
	if awaited {
		return 0, false
	}

	started := time.Now() // [wall] telemetry only; outside the world lock
	mine, index, err := c.worldAt(want)
	if err != nil {
		c.log.Warn("converge", "msg", "manifest comparison not captured", "error", err.Error())
		return 0, false
	}
	whole := index == nil
	if whole {
		// Compared under the authority's term, so a capture stamped just before a
		// handoff was adopted does not differ from the index for that reason alone.
		mine.Header.Term = want.Header.Term
		if index, err = c.inst.Encoder().Build(mine, want.Authority); err != nil {
			c.log.Warn("converge", "msg", "manifest comparison not indexed", "error", err.Error())
			return 0, false
		}
	}
	req, sections, pages, ok := c.compareIndex(index, want, from)
	if !ok {
		return 0, false
	}
	req.Term = want.Header.Term
	m.HashUS.Store(time.Since(started).Microseconds())
	m.SectionsCompared.Add(int64(sections))
	m.PagesCompared.Add(int64(pages))

	c.selectiveMu.Lock()
	wantKeyframe := c.selective.wantKeyframe
	c.selectiveMu.Unlock()
	if wantKeyframe {
		req.Keyframe = true
		req.Sections = nil
	}
	// What this instance can answer for, stated where the authority will read it.
	req.Relayed = c.relayedParticipants()
	if !req.Converged() { // ahead of its request, whose answer a tick may read at once
		c.selectiveMu.Lock()
		c.selective.awaiting = keepNewest(append(c.selective.awaiting, &awaitingRepair{
			tick: want.Header.Tick, capture: mine, index: index,
			manifest: want, from: from,
		}), parameter.SnapshotCorrectionQueue)
		c.selectiveMu.Unlock()
	}
	c.sendRequest(from, req)

	if req.Converged() {
		// The whole point of the protocol: the roots agree, so no state travels
		// and nothing is written. The header still counts — its fences are what the
		// barrier prunes by, and its tick is proof this instance's own predictions
		// can be settled against. A header behind the clock proves the same about
		// a world this instance has already moved past, so it is not adopted.
		m.HashOnly.Add(1)
		c.proved(want.Header.Tick)
		mine.Header = want.Header
		if whole {
			c.offerProved(mine) // an index's capture holds no rows to hand a join
		}
		if at := c.inst.Position(); at.Run == want.Header.Run && at.Tick <= want.Header.Tick {
			c.adoptAuthority(mine, index)
		}
		c.selectiveMu.Lock()
		c.selective.awaiting = nil
		c.selectiveMu.Unlock()
	}
	return want.Header.Tick, true
}

// adoptAuthority takes a capture this instance's own world already equals: fences,
// ledger and retention move, and no store is written. The index that proved the
// root is retained under the authority's header rather than built again.
func (c *Corrections) adoptAuthority(cap snapshot.SharedCapture, index *snapshot.Manifest) {
	c.installedMu.Lock()
	stale := c.lastInstalled > 0 && cap.Header.Tick <= c.lastInstalled
	if !stale {
		c.lastInstalled = cap.Header.Tick
	}
	c.installedMu.Unlock()
	if stale {
		c.tel.Superseded.Add(1)
		return
	}
	c.inst.AdoptAuthority(cap.Header)
	index.Adopt(cap.Header)
	c.retain(cap, index, false)
	c.tel.Applied.Add(1)
	c.tel.CorrectionTick.Store(int64(cap.Header.Tick))
}

// takeAwaiting claims the outstanding baseline a repair answers, dropping it and
// every older one. A repair matching nothing outstanding is one this instance has
// already moved past.
func (c *Corrections) takeAwaiting(tick uint64) *awaitingRepair {
	c.selectiveMu.Lock()
	defer c.selectiveMu.Unlock()
	for i, a := range c.selective.awaiting {
		if a.tick != tick {
			continue
		}
		c.selective.awaiting = append(c.selective.awaiting[:0], c.selective.awaiting[i+1:]...)
		return a
	}
	return nil
}

// applyRepair validates and installs one shard set. Nothing is written until the
// whole set has passed validation and the repaired capture has reproduced the set's
// root; a failure at either point, a panic over it included, asks for a keyframe, the
// one answer that cannot fail the same way.
func (c *Corrections) applyRepair(body []byte) {
	m := c.tel
	m.ShardBytesRecv.Add(int64(len(body)))

	set, err := func() (set snapshot.CorrectionShardSet, err error) {
		defer c.refusePanic("repair", 0, &err)
		return snapshot.DecodeShardSet(body)
	}()
	if err != nil {
		m.ShardsRefused.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "repair refused", "error", err.Error())
		}
		return
	}
	m.ShardsRecv.Add(int64(len(set.Shards)))

	// From nobody: it answers a request made under the held term, and only says who served it
	if !c.authority.admitWritten(set.Header, 0) {
		m.ShardsRefused.Add(1)
		return
	}
	awaiting := c.takeAwaiting(set.Header.Tick)
	if awaiting == nil || c.superseded(awaiting.tick) {
		m.BaselineRefusals.Add(1)
		m.ShardsRefused.Add(1)
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "repair names a baseline this instance has moved past",
				"repair_tick", set.Header.Tick)
		}
		return
	}

	// The splice runs on a copy, so a failure leaves the awaited capture as it was. The index
	// is rebuilt in place, so one a failure leaves half rebuilt goes with this entry, which
	// alone holds it.
	repaired := awaiting.capture
	index := awaiting.index
	rep, err := func() (rep snapshot.ShardRepair, err error) {
		defer c.refusePanic("repair", awaiting.from, &err)
		if err := snapshot.ValidateShardSet(set, awaiting.tick, awaiting.manifest.Authority, awaiting.manifest.Root, awaiting.manifest.Header); err != nil {
			return rep, err
		}
		return snapshot.ApplyShardSet(&repaired, index, set)
	}()
	if err != nil {
		m.ProofFailures.Add(1)
		m.ShardsRefused.Add(1)
		c.log.Warn("converge", "msg", "repair failed its proof", "error", err.Error())
		c.requestKeyframe(awaiting.from, awaiting.manifest)
		return
	}

	// The rebuilt index reproduced the authority's root, so it is retained as is
	// and the commit does not index the same capture again.
	c.retain(repaired, index, false)
	if err := c.install(repaired, true); err != nil {
		if c.refuse("repair not installed", repaired.Header.Tick, err) {
			c.requestKeyframe(awaiting.from, awaiting.manifest)
		}
		return
	}
	// Installing may be what finally lets this instance answer for the tick it is
	// holding a manifest to forward for.
	c.flushForward()
	m.ShardsApplied.Add(int64(rep.Pages))
	m.PagesRepaired.Add(int64(rep.Pages))
	m.RepairSections.Store(strings.Join(rep.Sections, ","))
	m.EntitiesRepaired.Add(int64(rep.Entities))
	m.CellsRepaired.Add(int64(rep.Rows))
	if c.log.On("converge", vlog.LevelDebug) {
		c.log.Debug("converge", "msg", "repair applied",
			"tick", repaired.Header.Tick, "pages", rep.Pages,
			"sections", strings.Join(rep.Sections, ","), "cells", rep.Rows)
		c.log.Debug("converge", "msg", "repair rows", "tick", repaired.Header.Tick,
			"rows", strings.Join(snapshot.RepairRows(awaiting.capture, repaired, 12), " | "))
	}
}

// requestKeyframe asks the peer its manifest came from for a whole world and
// remembers that it is waiting for one, so the next manifest does not start a
// repair instead. A relay answers it with MsgStateUnserved.
func (c *Corrections) requestKeyframe(from uint32, want snapshot.CorrectionManifest) {
	c.selectiveMu.Lock()
	c.selective.wantKeyframe = true
	c.selective.awaiting = nil
	c.selectiveMu.Unlock()
	c.tel.KeyframeFallback.Add(1)
	c.sendRequest(from, snapshot.CorrectionRequest{
		Version: snapshot.ManifestVersion, Schema: snapshot.Schema,
		Tick: want.Header.Tick, Run: want.Header.Run,
		Session: want.Header.Session, Term: want.Header.Term, Keyframe: true,
		Relayed: c.relayedParticipants(),
	})
}

// sendRequest returns one answer to the peer the manifest came from.
func (c *Corrections) sendRequest(from uint32, req snapshot.CorrectionRequest) {
	port := c.inst.Transport()
	if port == nil || from == 0 {
		return
	}
	body, err := snapshot.EncodeCorrectionRequest(req)
	if err != nil {
		c.log.Warn("converge", "msg", "correction request not encoded", "error", err.Error())
		return
	}
	if len(body) > link.MaxPayloadSize && !req.Keyframe {
		// A page vector this wide means the disagreement is not page-shaped. Ask
		// for the whole world instead of describing the difference; without the
		// vector the same request is a header, so this recurses once.
		req.Sections, req.Keyframe = nil, true
		c.sendRequest(from, req)
		return
	}
	if !port.Send(from, uint8(network.MsgStateRequest), body) {
		return
	}
	c.tel.RequestBytes.Add(int64(len(body)))
}

// selectiveSource is the participant a receiver answers: the peer its manifests
// arrive from, which is the authority or the neighbor relaying for it.
func (c *Corrections) selectiveSource() uint32 {
	c.selectiveMu.Lock()
	defer c.selectiveMu.Unlock()
	return c.selective.source
}

// newestIndex is the header of the last index to reach this instance, the link it came on,
// and how many had by then.
func (c *Corrections) newestIndex() (h snapshot.CaptureHeader, from uint32, came uint64) {
	c.selectiveMu.Lock()
	defer c.selectiveMu.Unlock()
	return c.selective.newest.Header, c.selective.source, c.selective.came
}

// asked is the newest repair awaited off one link, nil for none. Caller holds selectiveMu.
func (s *selectiveState) asked(from uint32) *awaitingRepair {
	for _, a := range slices.Backward(s.awaiting) {
		if a.from == from {
			return a
		}
	}
	return nil
}

// ReceiveSelective queues one selective frame. Caller holds the world lock, so it
// takes the bytes, and decodes a manifest alone, for the ticks to read the world at. A
// repair and a refusal answer what this instance asked, so they are taken off a link it
// asked alone, and no repair describes a tick past the newest it asked that one about.
func (c *Corrections) ReceiveSelective(kind uint8, from uint32, body []byte) {
	frame := link.MessageType(kind)
	// A request is this instance's own half to serve; the other three are a
	// receiver's, and while this instance authors they are its own index and the
	// repairs answering it, come back round a mesh flood with cycles.
	if frame != network.MsgStateRequest && c.authority.isAuthority() {
		return
	}
	c.selectiveMu.Lock()
	asked := c.selective.asked(from)
	if (frame == network.MsgStateShard || frame == network.MsgStateUnserved) && asked == nil {
		c.selectiveMu.Unlock()
		c.tel.ShardsRefused.Add(1)
		return
	}
	switch frame {
	case network.MsgStateManifest:
		m, ok := c.readIndex(body, from)
		if !ok {
			break // not kept to be read again, nor its link taken for the source
		}
		at := c.inst.Position()
		c.selective.source, c.selective.newest = from, m
		c.selective.came++
		c.selective.manifests = keepNewest(
			append(c.selective.manifests, body), parameter.SnapshotCorrectionQueue)
		for _, t := range []uint64{m.Header.Tick, m.Next} {
			if m.Header.Run == at.Run && t > at.Tick && !slices.Contains(c.selective.want, t) {
				c.selective.want = keepNewest(append(c.selective.want, t), 2)
			}
		}
	case network.MsgStateShard:
		// Chunked as a body is, one transfer at a time: a repair is never forwarded,
		// so no second path brings a copy of a chunk.
		admitted, done, err := c.selective.shards.AddChunk(body, asked.manifest.Header.Run, asked.tick)
		switch {
		case err != nil:
			c.selective.shards = link.SnapshotAssembly{}
			c.tel.ShardsRefused.Add(1)
		case admitted && done:
			_, set := c.selective.shards.Result()
			c.selective.shards = link.SnapshotAssembly{}
			c.selective.shardSets = keepNewest(
				append(c.selective.shardSets, set), parameter.SnapshotCorrectionQueue)
		}
	case network.MsgStateUnserved:
		if len(c.selective.unserved) < parameter.SnapshotCorrectionQueue {
			c.selective.unserved = append(c.selective.unserved, body)
		}
	case network.MsgStateRequest:
		// A share a link, its oldest giving way, since a newer answer supersedes it
		mine, held := -1, 0
		for i, r := range slices.Backward(c.selective.requests) {
			if r.from == from {
				mine, held = i, held+1
			}
		}
		if held >= parameter.SnapshotCorrectionQueue {
			c.selective.requests = slices.Delete(c.selective.requests, mine, mine+1)
		}
		c.selective.requests = append(c.selective.requests, received{from, body})
	}
	c.selectiveMu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// clearKeyframeWait is called when a whole capture is installed, which is the
// answer a keyframe request was waiting for.
func (c *Corrections) clearKeyframeWait() {
	c.selectiveMu.Lock()
	c.selective.wantKeyframe, c.selective.askedHeld = false, heldAsk{}
	c.selective.awaiting = nil
	c.selectiveMu.Unlock()
}

// recordSelectiveSizeLocked prices the schedule from what the selective protocol
// puts on the wire: a non-keyframe correction is a manifest plus whatever repair it
// provoked, blended into the controller's Delta figure rather than added beside it.
// Its cost model is "keyframe, and the other thing". Caller MUST hold publishMu.
func (c *Corrections) recordSelectiveSizeLocked(bytes int) {
	const smoothing = 0.25
	if bytes <= 0 {
		return
	}
	if c.sizes.Delta == 0 {
		c.sizes.Delta = int64(bytes)
	} else {
		c.sizes.Delta += int64(smoothing * float64(int64(bytes)-c.sizes.Delta))
	}
	if c.sizes.Keyframe > 0 {
		c.haveSizes = true
	}
	c.tel.SelectiveBytes.Store(c.sizes.Delta)
}
