// The world these criteria drive the protocol against, and the captures it holds.

package converge

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/status"
	link "github.com/lixenwraith/vif/pkg/network"
)

// stub is the Instance a criterion drives: a world that answers with the capture
// it was handed and records what the protocol wrote to it. It exists so the
// protocol can be asserted without a composition root — a real one would bring a
// scheduler, an FSM and a corpus to a question about page hashes.
type stub struct {
	mu     sync.Mutex
	stamp  event.Stamp
	frozen bool
	held   bool
	local  uint32
	key    network.Key
	seated bool
	waits  bool // for its own arrival, in a place it took back
	// loopless is a person's run with no loop to take a redial on, a script's.
	loopless bool
	// declines is a player that turned taking over off: the zero stub takes its turn.
	declines bool
	roster   []network.RosterEntry
	arriving []network.RosterEntry // whose arrivals its barrier holds
	port     engine.NetworkPort
	u        *Authority // whose offer and records name this run's way up
	world    snapshot.SharedCapture
	enc      snapshot.Encoder
	stages   uint64 // the ticks its clock goes on while a capture is staged
	fails    error  // what every install ends in, nil for a run that can stage one

	installed []snapshot.SharedCapture
	adopted   []snapshot.CaptureHeader
	told      []snapshot.CaptureHeader // what its authority's headers said of the clock and the run
	parted    bool                     // that they are of a run this one saw end
	handoffs  []adopted
	departed  [][]network.RosterEntry
	returned  [][]network.RosterEntry
	forked    int
	forkedAs  []network.RosterEntry
	thawed    int
	said      []string

	// What a walk asks of the run: whether it redials the authority it lost and
	// which, whether it relays for others, whom it marked behind it and the link each
	// one it holds none to is carried on, whether it has lost every path to its
	// authority, and the relay it follows it through. dialing is a redial's first look
	// at its wait, made before Redial returns as a run's dial loop may make it.
	redial    bool
	redials   []link.PeerID
	dialing   func(lost link.PeerID)
	relaying  bool
	carried   []uint32
	carriedOn map[uint32]uint32
	cut       bool
	path      uint32
	letGo     []uint32 // who is no path since the last record
	horizon   uint64   // the last tick its authority's word may describe, none when zero
	// behind lists who sends this run its raw artifacts where its ways up stand and fall
	// with its links, as a network system's do: path is then the relay it follows, and
	// cut says nothing. Nil where a criterion says both.
	behind func() []uint32

	// What the eviction and silence policies read, and what eviction decided; a zero
	// rate is real time.
	late     map[uint32]uint64
	heard    map[uint32]uint64
	rate     engine.TimeScale
	interval time.Duration // of a tick, the default where unset
	dropped  []uint32
	shed     []uint32

	// How the world was read as ticks closed: captured whole, or indexed in place.
	captured, indexed int
}

// adopted is one call the succession made on the run: the record it moved to,
// whether this instance is the one that now authors, and the link it follows that
// one through.
type adopted struct {
	rec  network.HandoffRecord
	mine bool
	via  link.PeerID
}

func (s *stub) Position() event.Stamp {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stamp
}

// Driven is always true: a criterion paces its own publications, and a pump beside
// it would be a second thing deciding when a correction leaves.
func (s *stub) Driven() bool { return true }

// Held is a hold of either kind, the freeze its authority's loss takes included.
func (s *stub) Held() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held || s.frozen
}

func (s *stub) TickInterval() time.Duration {
	return cmp.Or(s.interval, parameter.GameUpdateInterval)
}

func (s *stub) Rate() engine.TimeScale {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cmp.Or(s.rate, engine.ScaleNormal)
}

func (s *stub) setHeld(held bool) {
	s.mu.Lock()
	s.held = held
	s.mu.Unlock()
}

func (s *stub) LocalParticipant() uint32 { return s.local }

func (s *stub) LocalKey() network.Key { return s.key }

func (s *stub) KeepOut() []string { return nil }

func (s *stub) Seated() bool { return s.seated }

func (s *stub) Redials() bool { return !s.seated && !s.loopless }

func (s *stub) TakesOver() bool { return !s.declines }

func (s *stub) Superseding() bool { return s.waits }

func (s *stub) Arriving() []network.RosterEntry { return s.arriving }

func (s *stub) WorldRoster() []network.RosterEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]network.RosterEntry(nil), s.roster...)
}

func (s *stub) Transport() engine.NetworkPort { return s.port }

// Downstream is every link at the authority, else the ones this stub serves, which in a
// tree built from the host outward is everyone behind it.
func (s *stub) Downstream() []uint32 {
	if s.behind != nil {
		return s.behind()
	}
	if port, ok := s.port.(interface{ Served() []uint32 }); ok && !s.u.isAuthority() {
		return port.Served()
	}
	return s.u.peers()
}

func (s *stub) DrainOffTick() {}

// Reaches is true unless a criterion cuts this instance off, or it is the authority,
// which has no link to itself.
func (s *stub) Reaches() bool {
	hosts, host := s.u.isAuthority(), uint32(s.u.Holder())
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.port.(interface{ Peers() []uint32 }); ok && s.behind != nil {
		up := p.Peers()
		return !hosts && (slices.Contains(up, host) || slices.Contains(up, s.path))
	}
	return !s.cut && !hosts
}

// WayUp is the link of the authority the run follows, or of the relay it follows it
// through: the one its offer or its record named, or a path was found through since.
func (s *stub) WayUp(from uint32) bool {
	s.u.mu.Lock()
	host, local := s.u.holder, s.u.local
	s.u.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return from != 0 && host != local && (from == uint32(host) || from == s.path)
}

// Horizon stands past every tick a criterion names unless it sets one.
func (s *stub) Horizon() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cmp.Or(s.horizon, math.MaxUint64)
}

// LetGo marks from as no path, the relay the run follows or not: as that relay it leaves
// the run no way up but a link to its host.
func (s *stub) LetGo(from uint32) {
	linked := s.u.linked(s.u.Holder())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.letGo = append(s.letGo, from)
	if from != 0 && from == s.path {
		s.path, s.cut = 0, !linked
	}
}

// Carries is a link served here, or any once relaying is on.
func (s *stub) Carries(id uint32) bool {
	s.mu.Lock()
	relaying := s.relaying
	s.mu.Unlock()
	return relaying || slices.Contains(s.Downstream(), id)
}

func (s *stub) Carry(id uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.carried = append(s.carried, id)
}

// CarriedOn resolves on as a network system does: its own link, or the one it is
// carried on itself. This run named to itself is kept, for a criterion to see.
func (s *stub) CarriedOn(id, on uint32) {
	p, ok := s.port.(interface{ Peers() []uint32 })
	s.mu.Lock()
	defer s.mu.Unlock()
	if on != s.local && (!ok || !slices.Contains(p.Peers(), on)) {
		on = s.carriedOn[on]
	}
	if on != 0 {
		s.carriedOn[id] = on
	}
}

func (s *stub) Redial(lost link.PeerID) bool {
	s.mu.Lock()
	s.redials = append(s.redials, lost)
	redial, dialing := s.redial, s.dialing
	s.mu.Unlock()
	if redial && dialing != nil {
		dialing(lost)
	}
	return redial
}

// CaptureShared is the stub's world under the term and authority its run holds and the
// hold standing on it, as a run's capture is stamped.
func (s *stub) CaptureShared() (snapshot.SharedCapture, error) {
	term, host := s.u.Term(), uint32(s.u.Holder())
	s.mu.Lock()
	defer s.mu.Unlock()
	world := s.world
	if world.Header.Held = s.held; term > world.Header.Term {
		world.Header.Term, world.Header.Authority = term, host
	} else if !s.held {
		return s.world, nil
	}
	return seal(world), nil
}

func (s *stub) CaptureSharedLocked() (snapshot.SharedCapture, error) {
	s.captured++
	return s.world, nil
}

// IndexSharedLocked indexes the stub's capture as a live world would be, counting
// the answers that needed no capture.
func (s *stub) IndexSharedLocked(authority uint32, term network.AuthorityTerm) (*snapshot.Manifest, snapshot.SharedCapture, error) {
	s.indexed++
	light := s.world
	light.World = engine.SharedWorldState{NextEntity: light.World.NextEntity, Created: light.World.Created, Destroyed: light.World.Destroyed}
	light.Header.Term = term
	whole := s.world
	whole.Header.Term = term
	index, err := s.enc.Build(whole, authority)
	return index, light, err
}

func (s *stub) InstallCapture(cap snapshot.SharedCapture) (engine.WorldDifference, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails != nil {
		return engine.WorldDifference{}, s.fails
	}
	s.stamp.Tick += s.stages
	if err := cap.Header.Outrun(s.stamp.Tick); err != nil {
		return engine.WorldDifference{}, fmt.Errorf("commit a staged capture: %w", err)
	}
	s.installed = append(s.installed, cap)
	// Forward only, as App projects a capture behind the clock to the present.
	if cap.Header.Tick >= s.stamp.Tick {
		s.stamp.Tick = cap.Header.Tick
	} else {
		cap.Header.Tick = s.stamp.Tick
		cap = seal(cap)
	}
	s.world = cap
	return engine.WorldDifference{Entries: 1, Entities: 1}, nil
}

func (s *stub) VerifyCaptureIdentity(snapshot.CaptureHeader) error { return nil }

func (s *stub) Encoder() *snapshot.Encoder { return &s.enc }

// AdoptAuthority records a header this instance's world already equals.
func (s *stub) AdoptAuthority(h snapshot.CaptureHeader) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adopted = append(s.adopted, h)
}

// HearAuthority records what a header said and answers as the criterion has it.
func (s *stub) HearAuthority(h snapshot.CaptureHeader) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.told = append(s.told, h)
	return s.parted
}

func (s *stub) CommitLate(id uint32) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.late[id]
}

func (s *stub) Heard(id uint32) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heard[id]
}

// hears takes an epoch its authority id closed at tick, which ends a hold here once past
// this run's own.
func (s *stub) hears(id uint32, tick uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.heard[id]++
	if tick > s.stamp.Tick {
		s.held, s.frozen = false, false
	}
}

func (s *stub) DropParticipant(id uint32) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := !slices.Contains(s.dropped, id)
	s.dropped = append(s.dropped, id)
	return first
}

// ShedParticipant records the dismissal and applies it, the participant leaving the
// roster with its bots as its departure does.
func (s *stub) ShedParticipant(id uint32) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shed = append(s.shed, id)
	s.roster = slices.DeleteFunc(s.roster, func(e network.RosterEntry) bool {
		return uint32(e.ID) == id || uint32(e.Holder) == id
	})
	return true
}

// AuthorityChanged records the move, which gives the run a way up again, the link the
// record came on, and turns its corrections to it as a run does.
func (s *stub) AuthorityChanged(rec network.HandoffRecord, mine bool, via link.PeerID) {
	s.mu.Lock()
	s.handoffs = append(s.handoffs, adopted{rec: rec, mine: mine, via: via})
	s.cut, s.letGo = false, nil
	if via != 0 {
		s.path = uint32(via)
	}
	s.mu.Unlock()
	if mine {
		s.u.corrections.BecomeAuthority(rec)
	} else {
		s.u.corrections.FollowAuthority(rec)
	}
}

func (s *stub) CrossDepartures(away []network.RosterEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.departed = append(s.departed, away)
	s.markAwayLocked(away, true)
}

func (s *stub) CrossReturn(id link.PeerID, superseding bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	back := slices.DeleteFunc(slices.Clone(s.roster), func(p network.RosterEntry) bool {
		return p.ID != id && (p.Holder != id || superseding) || !p.Away && !superseding
	})
	if len(back) == 0 {
		return false
	}
	s.returned = append(s.returned, back)
	s.markAwayLocked(back, false)
	return true
}

// markAwayLocked marks each place as a departure, or a return, leaves it on the run.
func (s *stub) markAwayLocked(who []network.RosterEntry, away bool) {
	for i := range s.roster {
		if slices.ContainsFunc(who, func(p network.RosterEntry) bool { return p.ID == s.roster[i].ID }) {
			s.roster[i].Away = away
		}
	}
}

func (s *stub) Forked(roster []network.RosterEntry, _ link.PeerID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forked++
	s.forkedAs = roster
	s.frozen = false
}

func (s *stub) Freeze() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frozen = true
}

func (s *stub) Thaw() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.thawed++
	s.frozen = false
}

func (s *stub) SetStatusMessage(msg string, _ parameter.StatusKind) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.said = append(s.said, msg)
}

// setWorld replaces what the next capture reads, which is how a criterion makes
// two instances disagree.
func (s *stub) setWorld(cap snapshot.SharedCapture) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.world = cap
	s.stamp.Tick = cap.Header.Tick
}

// advance moves the tick the schedule and every containment rule read.
func (s *stub) advance(ticks uint64) {
	s.mu.Lock()
	s.stamp.Tick += ticks
	tick := s.stamp.Tick
	world := s.world
	s.mu.Unlock()
	world.Header.Tick = tick
	s.setWorld(seal(world))
}

func (s *stub) installs() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.installed)
}

// installedTick is the tick of the last world installed, zero before any.
func (s *stub) installedTick() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.installed) == 0 {
		return 0
	}
	return s.installed[len(s.installed)-1].Header.Tick
}

// run is one instance of the protocol over a stub world.
type run struct {
	world *stub
	c     *Corrections
	u     *Authority
	r     *Reach
	reg   *status.Registry

	// chunks reassembles a correction the way NetworkSystem does on a run that has
	// one, kept past a completed transfer to know a copy of it by and passed on to those
	// behind: a capture is the one message whose size is a function of the world, so it
	// arrives in pieces.
	chunks link.SnapshotAssembly
}

// newRun builds one participant: a world at tick 1 holding a capture nobody has
// diverged from yet, and the three halves of the protocol over it.
func newRun(t *testing.T, local uint32, port engine.NetworkPort, roster []network.RosterEntry) *run {
	t.Helper()
	reg := status.NewRegistry()
	w := &stub{
		stamp:  event.Stamp{Run: 1, Tick: 1},
		local:  local,
		key:    keyOf(link.PeerID(local)),
		roster: roster,
		port:   port,
		world:  firstWorld(),

		carriedOn: make(map[uint32]uint32),
	}
	w.world.World.Positions = slices.Clone(w.world.World.Positions) // a repair writes them in place
	c, u, r := New(w, snapshot.NewTelemetry(reg), reg)
	w.u = u
	t.Cleanup(c.Close)
	return &run{world: w, c: c, u: u, r: r, reg: reg}
}

// open puts this run in a session under the first term, with the given coordinator.
func (r *run) open(host link.PeerID, chain network.SuccessionChain, fixed bool) {
	r.openThrough(0, host, chain, fixed)
}

// openThrough is open for a run that joined through relay, zero for its host's own door.
func (r *run) openThrough(relay, host link.PeerID, chain network.SuccessionChain, fixed bool) {
	r.world.path = uint32(relay)
	r.u.Open(network.SessionOffer{
		Host: host, Assigned: link.PeerID(r.world.local), Relay: relay, Term: network.FirstTerm,
		Roster: r.world.WorldRoster(), Chain: chain, FixedAuthority: fixed,
	}, link.PeerID(r.world.local))
}

func (r *run) stat(key string) int64 { return r.reg.Ints.Get(key).Load() }

// roster is the closed membership every participant in these criteria holds, each
// under the key keyOf gives its identity.
func roster(n int) []network.RosterEntry {
	out := make([]network.RosterEntry, 0, n)
	for i := range n {
		out = append(out, network.RosterEntry{ID: link.PeerID(i + 1), Slot: uint8(i), Key: keyOf(link.PeerID(i + 1)).ID()})
	}
	return out
}

// keyOf is participant id's key in every criterion, derived from its identity so
// a run and the rosters naming it agree without passing keys around; read back
// through the keeper's form, a 32-byte seed.
func keyOf(id link.PeerID) network.Key {
	seed := bytes.Repeat([]byte{byte(id), byte(id >> 8)}, 16)
	var k network.Key
	if err := json.Unmarshal(fmt.Appendf(nil, "%q", base64.StdEncoding.EncodeToString(seed)), &k); err != nil {
		panic(err)
	}
	return k
}

// signed is one report as participant rep.From would flood it.
func signed(rep network.AuthorityReport) []byte {
	body, err := network.EncodeAuthorityReport(rep.Sign(keyOf(rep.From)))
	if err != nil {
		panic(err)
	}
	return body
}

// handoff is one record as the successor it names would flood it.
func handoff(rec network.HandoffRecord) []byte {
	body, err := network.EncodeHandoff(rec.Sign(keyOf(rec.Authority)))
	if err != nil {
		panic(err)
	}
	return body
}

// firstWorld is the capture every run boots on, sealed once.
var firstWorld = sync.OnceValue(func() snapshot.SharedCapture { return capture(1, 0) })

// captureRows is how many placements the fixture world holds. It is many manifest
// pages' worth on purpose: a one-page repair has to be cheaper than the whole
// world, or every repair reaches the keyframe fallback and no criterion below is
// about what it says it is; a page's rows deflate to twenty bytes each as JSON, a
// world's to under two in columns.
const captureRows = parameter.SnapshotManifestPageRows * 64

// capture is a shared world at one tick. spread moves one placement, which is the
// one thing these criteria need two worlds to disagree about: a page hash covers
// the value, so one differing row is a differing page, section and root.
func capture(tick uint64, spread int) snapshot.SharedCapture {
	cap := snapshot.SharedCapture{
		Header: snapshot.CaptureHeader{
			Schema: snapshot.Schema, Run: 1, Tick: tick, Seed: 0x5EEDBEEF, Session: 1,
			Term: network.FirstTerm, Authority: 1, TickInterval: 50 * time.Millisecond,
			MapWidth: 120, MapHeight: 40, Rate: engine.ScaleNormal,
		},
		World: engine.SharedWorldState{NextEntity: uint64(captureRows) + 1},
	}
	// Placements scattered rather than cycled: a cycle's columns deflate to less
	// than one page of its rows, and a world cheaper than a page is sent whole.
	for i := range captureRows {
		h := uint32(i+1) * 2654435761
		x := int(h>>24) % 100
		if i == 0 {
			x += spread
		}
		cap.World.Positions = append(cap.World.Positions,
			engine.StoreEntry[component.PositionComponent]{
				Entity: core.Entity(i + 1),
				Value:  component.PositionComponent{X: x, Y: int(h>>16) % 40},
			})
	}
	return seal(cap)
}

// seal stamps the integrity hash a receiver re-checks, which is what makes a
// synthesized capture installable rather than merely well-formed.
func seal(cap snapshot.SharedCapture) snapshot.SharedCapture {
	cap.Header.Integrity = 0
	h, err := snapshot.Integrity(cap)
	if err != nil {
		panic("fixture capture: " + err.Error())
	}
	cap.Header.Integrity = h
	return cap
}

// session links n participants into a mesh and returns their runs, every one
// already in the first term under coordinator 1, through the far end of its first
// link, and every guest on the chain in identity order, as guests that each declared a
// port are.
func session(t *testing.T, n int, links [][2]int) []*run {
	t.Helper()
	mesh := network.NewMesh()
	through := make(map[int]link.PeerID, n)
	for _, l := range slices.Backward(links) {
		if through[l[1]] = link.PeerID(l[0]); l[0] == 1 {
			through[l[1]] = 0
		}
	}
	for _, l := range links {
		mesh.Link(link.PeerID(l[0]), link.PeerID(l[1]))
	}
	var chain network.SuccessionChain
	for id := 2; id <= n; id++ {
		chain = append(chain, network.ChainEntry{ID: link.PeerID(id), Addr: "mesh:7777"})
	}
	runs := make([]*run, n)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(n))
		runs[i].openThrough(through[i+1], 1, chain, false)
	}
	return runs
}

// deliver drains every node once and hands what arrived to the protocol, which is
// what NetworkSystem does inside a tick on a run that has one. Repeating it is how
// a criterion lets an exchange complete: a manifest out, a request back, a repair
// out again is three rounds.
func deliver(runs []*run, rounds int) {
	buf := make([]link.Inbound, 64)
	for range rounds {
		for _, r := range runs {
			port, ok := r.world.port.(interface{ Drain([]link.Inbound) int })
			if !ok {
				continue
			}
			for {
				n := port.Drain(buf)
				for _, in := range buf[:n] {
					if in.Kind != link.InboundMessage || in.Msg == nil {
						continue
					}
					route(r, in)
				}
				if n < len(buf) {
					break
				}
			}
		}
		for _, r := range runs {
			r.c.Apply()
		}
	}
}

// route is the seam NetworkResource binds: every frame the protocol owns, taken as
// bytes and decided on between two ticks.
func route(r *run, in link.Inbound) {
	switch in.Msg.Type {
	case network.MsgStateCorrection:
		if admitted, done, err := r.chunks.AddChunk(in.Msg.Payload, math.MaxUint64, math.MaxUint64); err != nil {
			r.chunks = link.SnapshotAssembly{}
		} else if admitted {
			if _, peers := r.c.links(); r.c.canRelay(peers) {
				for _, id := range behindLinks(peers, uint32(in.Peer)) {
					r.world.port.Send(id, uint8(in.Msg.Type), in.Msg.Payload)
				}
			}
			if done {
				_, body := r.chunks.Result()
				r.c.Receive(uint32(in.Peer), body)
			}
		}
	case network.MsgStateManifest, network.MsgStateRequest,
		network.MsgStateShard, network.MsgStateUnserved:
		r.c.ReceiveSelective(uint8(in.Msg.Type), uint32(in.Peer), in.Msg.Payload)
	case network.MsgAuthorityReport, network.MsgAuthorityHandoff, network.MsgPeerList:
		r.c.ReceiveAuthorityFrame(uint8(in.Msg.Type), uint32(in.Peer), in.Msg.Payload)
	}
}
