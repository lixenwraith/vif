package system

import (
	"cmp"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/journal"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/pkg/linkpace"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// linkedPort names its links and their measurements, which is all the commit and
// the lead read from one, and keeps what it floods and sends.
type linkedPort struct {
	peers   []uint32
	rtt     time.Duration
	flooded [][]byte
	sent    []sentFrame
}

// sentFrame is one frame a linkedPort was asked to send; to is zero for everyone.
type sentFrame struct {
	to   uint32
	kind link.MessageType
	body []byte
}

func (p *linkedPort) Send(to uint32, kind uint8, b []byte) bool {
	p.sent = append(p.sent, sentFrame{to, link.MessageType(kind), b})
	return true
}
func (p *linkedPort) Broadcast(kind uint8, b []byte) {
	p.sent = append(p.sent, sentFrame{0, link.MessageType(kind), b})
}
func (p *linkedPort) BroadcastExcept(_ uint32, _ uint8, b []byte) {
	p.flooded = append(p.flooded, b)
}
func (p *linkedPort) PeerCount() int                               { return len(p.peers) }
func (p *linkedPort) IsRunning() bool                              { return true }
func (p *linkedPort) Drain([]link.Inbound) int                     { return 0 }
func (p *linkedPort) Peers() []uint32                              { return p.peers }
func (p *linkedPort) SetLinkReport(link.LinkReport)                {}
func (p *linkedPort) ObserveTransfer(uint32, int64, time.Duration) {}
func (p *linkedPort) ObserveHold(uint32, bool)                     {}
func (p *linkedPort) Ingress(uint32) uint64                        { return 0 }
func (p *linkedPort) LinkMetric(uint32) linkpace.Metrics {
	return linkpace.Metrics{RTT: p.rtt, MinRTT: p.rtt, Ready: p.rtt > 0}
}

// sessionSystem is participant local in a session participant 1 authors, at tick.
func sessionSystem(t *testing.T, local uint32, tick uint64, port *linkedPort) *NetworkSystem {
	t.Helper()
	s := boundsSystem(t)
	r := engine.NewNetworkResource(port)
	r.ParticipantID = local
	s.world.Resources.Network = r
	s.world.RunSafe(s.world.LatchSession)
	s.world.Resources.Event.Queue.RebaseStamp(0, tick)
	s.world.Resources.Game.State.SetGameTicks(tick) // between ticks, where the two agree
	s.Init()
	return s
}

// rawBatch is one guest's epoch as it sends it to the authority.
func rawBatch(t *testing.T, source uint32, produced uint64, applyTicks ...uint64) []byte {
	t.Helper()
	frames := make([]event.ScheduledWireFrame, len(applyTicks))
	for i, at := range applyTicks {
		frames[i] = event.ScheduledWireFrame{ApplyTick: at, Frame: event.WireFrame{
			Event: event.EventGoldJumpRequest, Domain: core.DomainPlayer, Seq: uint64(i + 1),
		}}
	}
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: source, ProducedTick: produced, Frames: frames})
	if err != nil {
		t.Fatalf("encode batch: %v", err)
	}
	return body
}

// TestTheAuthorityChoosesTheTickALateCrossingApplies: on time as stamped, late at
// the authority's next tick, and past the commit bound void — it applies nowhere
// and only closes its source's fence.
func TestTheAuthorityChoosesTheTickALateCrossingApplies(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	stale := 100 - uint64(parameter.NetworkCommitLateTicks) - 1
	s.scheduleCrossings(2, rawBatch(t, 2, 95, 101, 99, stale))

	s.mu.Lock()
	got := append([]barrierArtifact(nil), s.scheduled...)
	s.mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("scheduled %d of the guest's crossings, want 3", len(got))
	}
	for i, a := range got {
		if a.applyTick != 101 {
			t.Fatalf("crossing %d applies at %d, want the authority's next tick 101", i, a.applyTick)
		}
		if a.void != (i == 2) {
			t.Fatalf("crossing %d void = %t", i, a.void)
		}
	}
	// Eviction weighs epochs, so the one epoch carrying both late crossings is one
	if late := s.world.Resources.Network.CommitLate[2].Load(); late != 1 {
		t.Fatalf("the authority counted %d late epochs from participant 2, want 1", late)
	}
	s.applyDue(101)
	if fence := s.AppliedCrossingFences().Seq(2); fence != 3 {
		t.Fatalf("participant 2's fence is %d after the void crossing, want 3", fence)
	}
}

// TestASourceLandsOnlyItsShareOnATick: the authority commits one tick's share of a
// source's crossings there and the rest at the ticks after, in the order made and
// whatever epochs carry them, and what its schedule refuses it commits to nobody.
func TestASourceLandsOnlyItsShareOnATick(t *testing.T) {
	t.Parallel()
	const share, held = parameter.NetworkScheduledPerTick, parameter.NetworkScheduledPerSource
	port := &linkedPort{peers: []uint32{2, 3}}
	s := sessionSystem(t, 1, 100, port)

	// Two epochs aimed at one tick, a share more than their source may hold
	half := (held + share) / 2
	stamps := slices.Repeat([]uint64{105}, half)
	second, err := event.DecodeWireBatch(rawBatch(t, 2, 101, stamps...))
	if err != nil {
		t.Fatal(err)
	}
	for i := range second.Frames {
		second.Frames[i].Frame.Seq += uint64(half)
	}
	body, err := event.EncodeWireBatch(second)
	if err != nil {
		t.Fatal(err)
	}
	s.scheduleCrossings(2, rawBatch(t, 2, 100, stamps...))
	s.scheduleCrossings(2, body)

	s.mu.Lock()
	got := append([]barrierArtifact(nil), s.scheduled...)
	s.mu.Unlock()
	committed := append(committedFrames(t, port.sent[0].body), committedFrames(t, port.sent[2].body)...)
	if len(got) != held || len(committed) != held {
		t.Fatalf("scheduled %d and committed %d of one source's crossings, want the %d it may hold", len(got), len(committed), held)
	}
	for i, a := range got {
		want := 105 + uint64(i/share)
		if a.applyTick != want || a.frame.Seq != uint64(i+1) || committed[i].ApplyTick != want {
			t.Fatalf("crossing %d applies at %d and is committed at %d, want %d for both",
				a.frame.Seq, a.applyTick, committed[i].ApplyTick, want)
		}
	}
}

// TestAnInstanceStampsOnlyItsShareOnATick: an instance stamps one tick's share of
// its own crossings for that tick and the rest for the ticks after, where the
// commit would move them.
func TestAnInstanceStampsOnlyItsShareOnATick(t *testing.T) {
	t.Parallel()
	const share = parameter.NetworkScheduledPerTick
	s := sessionSystem(t, 3, 100, &linkedPort{peers: []uint32{1}})
	for range 2*share + 1 {
		s.schedule(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer})
	}
	s.mu.Lock()
	frames := slices.Clone(s.crossings)
	s.mu.Unlock()
	if len(frames) != 2*share+1 {
		t.Fatalf("the epoch holds %d of the instance's crossings, want every one of %d", len(frames), 2*share+1)
	}
	for i, f := range frames {
		if want := frames[0].ApplyTick + uint64(i/share); f.ApplyTick != want {
			t.Fatalf("crossing %d is stamped for tick %d, want %d", f.Frame.Seq, f.ApplyTick, want)
		}
	}
}

// TestTheBarrierHoldsAnInputToTheTicksItCouldBeMadeAt: no receiver can check the
// tick a peer stamps its press with, so the tick it applies at bounds it: before that
// tick, and no earlier than the longest lead and the latest commit allow.
func TestTheBarrierHoldsAnInputToTheTicksItCouldBeMadeAt(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	claims := []uint64{0, 90, 500}
	frames := make([]event.ScheduledWireFrame, len(claims))
	for i, tick := range claims {
		f, msg := event.NewWireFrame(event.GameEvent{Type: event.EventInputPressed, Domain: core.DomainPlayer,
			Payload: &event.InputPayload{Key: "1", Tick: tick}})
		if msg != "" {
			t.Fatalf("encode press: %s", msg)
		}
		f.Seq = uint64(i + 1)
		frames[i] = event.ScheduledWireFrame{Frame: f, ApplyTick: 101}
	}
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 2, ProducedTick: 99, Frames: frames})
	if err != nil {
		t.Fatalf("encode batch: %v", err)
	}
	s.scheduleCrossings(2, body)
	s.applyDue(101)

	var got []uint64
	for _, ev := range s.world.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.InputPayload); ok {
			got = append(got, p.Tick)
		}
	}
	if want := []uint64{100 - parameter.NetworkApplyHorizonTicks, 90, 100}; !slices.Equal(got, want) {
		t.Fatalf("presses applied at 101 claiming ticks %v carry %v, want %v", claims, got, want)
	}
}

// TestADefeatSettlesBeforeItCrosses: a cursor's defeat waits on its owner's barrier
// for the crossings it made by the close of the defeat's tick, so one the energy a
// hit already on its way pays back undoes never crosses, as one tick settles both
// in solo play; with nothing on its way, a defeat crosses as it is made.
func TestADefeatSettlesBeforeItCrosses(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	s.Flush(100)
	defeat := func(down bool) {
		s.world.PushCrossing(event.EventCursorDefeatState, &event.CursorDefeatStatePayload{Entity: 7, Defeated: down})
	}
	hit := func() { s.world.PushCrossing(event.EventInputPressed, &event.InputPayload{Key: "1"}) }
	crossed := func() (ticks []uint64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, a := range s.scheduled {
			if a.frame.Event == event.EventCursorDefeatState {
				ticks = append(ticks, a.applyTick)
			}
		}
		return ticks
	}
	lead := uint64(parameter.NetworkBarrierDelayTicks)

	hit()
	defeat(true)
	for tick := uint64(101); tick < 101+lead; tick++ {
		s.Flush(tick)
	}
	defeat(false) // the energy the hit paid back as it applied
	s.Flush(101 + lead)
	if got := crossed(); len(got) != 0 {
		t.Fatalf("a defeat its hit undid crossed, at %v", got)
	}

	hit()
	defeat(true)
	for tick := 102 + lead; tick < 102+2*lead; tick++ {
		s.Flush(tick)
	}
	if got := crossed(); len(got) != 0 {
		t.Fatalf("a defeat crossed before its hit applied, at %v", got)
	}
	s.Flush(102 + 2*lead)
	if got := crossed(); len(got) != 1 || got[0] != 102+3*lead {
		t.Fatalf("a defeat that stood crossed at %v, want once at %d", got, 102+3*lead)
	}

	defeat(false)
	for tick := 103 + 2*lead; tick <= 103+3*lead; tick++ {
		s.Flush(tick)
	}
	defeat(true)
	s.Flush(104 + 3*lead)
	if got := crossed(); len(got) != 3 || got[2] != 104+4*lead {
		t.Fatalf("defeats crossed at %v, the last with nothing on its way want at %d", got, 104+4*lead)
	}
}

// TestACommittedCopyRestartsItsHopCount: the authority originates the copy it
// commits, so a raw path that spent most of the hop limit cannot strand it on the
// way back to the relays behind it.
func TestACommittedCopyRestartsItsHopCount(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{2}}
	s := sessionSystem(t, 1, 100, port)
	s.CarriedOn(3, 2)
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1,
		Source: 3, ProducedTick: 100, Hops: parameter.NetworkRelayHopLimit - 1,
		Frames: []event.ScheduledWireFrame{{ApplyTick: 104, Frame: event.WireFrame{
			Event: event.EventGoldJumpRequest, Domain: core.DomainPlayer, Seq: 1,
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.scheduleCrossings(2, body)
	if len(port.sent) != 1 {
		t.Fatalf("the authority sent %d copies, want the committed one", len(port.sent))
	}
	got, err := event.DecodeWireBatch(port.sent[0].body)
	if err != nil || !got.Committed || got.Hops != 1 {
		t.Fatalf("committed copy leaves with %d hops (committed %t, err %v), want 1", got.Hops, got.Committed, err)
	}
}

// TestAnEnvelopeIsTakenOnlyOnTheLinkThatMaySayIt: what says the authority made or
// committed it is taken on this instance's way up alone, and by the authority on none; a
// raw artifact on the link that carries its source alone, at a relay as at the authority.
// Another link's is read no further and marks nobody down: it counts as claimed, or as a
// duplicate once its epoch was taken, and the real one of its tick still is.
func TestAnEnvelopeIsTakenOnlyOnTheLinkThatMaySayIt(t *testing.T) {
	t.Parallel()
	type envelope struct {
		on, source uint32 // the link it comes on, and whose it says it is
		committed  bool
	}
	follows := func(relay uint32) func(*NetworkSystem) {
		return func(s *NetworkSystem) { s.FollowThrough(relay) }
	}
	carried := func(id, on uint32) func(*NetworkSystem) {
		return func(s *NetworkSystem) { s.CarriedOn(id, on) }
	}
	crossedIn := func(id, holder uint32) func(*NetworkSystem) {
		return func(s *NetworkSystem) {
			c, _ := s.world.Components.Cursor.GetPtr(spawnRemoteCursor(t, s.world, 3, 10, 10, id))
			c.Holder = holder
		}
	}
	for _, tc := range []struct {
		name          string
		local         uint32
		peers         []uint32
		given         func(*NetworkSystem)
		run           uint64
		refused, real envelope
	}{
		{name: "a committed copy at the authority", local: 1, peers: []uint32{2, 3},
			refused: envelope{3, 2, true}, real: envelope{2, 2, false}},
		{name: "a committed copy at the authority, on its source's own link", local: 1, peers: []uint32{2, 3},
			refused: envelope{2, 2, true}, real: envelope{2, 2, false}},
		{name: "the authority's own, at the authority", local: 1, peers: []uint32{2, 3},
			refused: envelope{2, 1, false}, real: envelope{2, 2, false}},
		{name: "the authority's own returned to it", local: 1, peers: []uint32{2, 3},
			refused: envelope{2, 1, true}, real: envelope{2, 2, false}},
		{name: "a committed copy at an authority, on the relay's link it followed before its term", local: 3, peers: []uint32{2, 4},
			given: func(s *NetworkSystem) {
				s.FollowThrough(2)
				s.world.Resources.Network.Authority.Store(3)
			}, refused: envelope{2, 4, true}, real: envelope{4, 4, false}},
		{name: "a committed copy beside the authority's link", local: 3, peers: []uint32{1, 2, 5},
			refused: envelope{2, 2, true}, real: envelope{1, 2, true}},
		{name: "a committed copy on no link", local: 3, peers: []uint32{1, 2, 5},
			refused: envelope{0, 2, true}, real: envelope{1, 2, true}},
		{name: "the authority's beside its link", local: 3, peers: []uint32{1, 2, 5},
			refused: envelope{2, 1, false}, real: envelope{1, 1, false}},
		{name: "the authority's of the next run, beside its link", local: 3, peers: []uint32{1, 2, 5}, run: 1,
			refused: envelope{2, 1, false}, real: envelope{1, 1, false}},
		{name: "its own returned beside the authority's link", local: 3, peers: []uint32{1, 2, 5},
			refused: envelope{2, 3, true}, real: envelope{1, 3, true}},
		{name: "a committed copy beside the relay's link", local: 3, peers: []uint32{2, 4, 5}, given: follows(2),
			refused: envelope{4, 4, true}, real: envelope{2, 4, true}},
		{name: "the authority's beside the relay's link", local: 3, peers: []uint32{2, 4, 5}, given: follows(2),
			refused: envelope{4, 1, false}, real: envelope{2, 1, false}},
		{name: "a relay's copy on its way as a link to the authority opened", local: 3, peers: []uint32{1, 2, 4, 5}, given: follows(2),
			refused: envelope{4, 4, true}, real: envelope{2, 4, true}},
		{name: "the authority's with no way up", local: 3, peers: []uint32{4, 5},
			refused: envelope{4, 1, false}, real: envelope{1, 1, false}},
		{name: "its own returned with no way up, by a link let go of", local: 3, peers: []uint32{4, 5},
			given:   func(s *NetworkSystem) { s.LetGo(5) },
			refused: envelope{5, 3, true}, real: envelope{1, 3, true}},
		{name: "the run's before in its place, returned with no way up", local: 3, peers: []uint32{4, 5},
			given:   func(s *NetworkSystem) { s.world.RunSafe(func() { s.world.Supersede(true) }) },
			refused: envelope{4, 3, true}, real: envelope{1, 3, true}},
		{name: "a raw one on no link", local: 1, peers: []uint32{2, 3},
			refused: envelope{0, 4, false}, real: envelope{3, 3, false}},
		{name: "a guest's raw one at the authority", local: 1, peers: []uint32{2, 3}, given: crossedIn(2, 0),
			refused: envelope{3, 2, false}, real: envelope{2, 2, false}},
		{name: "one of a person linked since a relay carried it", local: 1, peers: []uint32{2, 4}, given: carried(4, 2),
			refused: envelope{2, 4, false}, real: envelope{4, 4, false}},
		{name: "one of a person a relay carries", local: 1, peers: []uint32{2, 3}, given: carried(4, 2),
			refused: envelope{3, 4, false}, real: envelope{2, 4, false}},
		{name: "one of a joiner on its way in, its link long quiet", local: 1, peers: []uint32{2, 3},
			given: func(s *NetworkSystem) {
				s.CarriedOn(4, 2)
				s.world.Resources.Game.State.SetGameTicks(101 + parameter.NetworkEpochWindow)
			}, refused: envelope{3, 4, false}, real: envelope{2, 4, false}},
		{name: "one of a bot whose holder is linked", local: 1, peers: []uint32{2, 3}, given: crossedIn(4, 2),
			refused: envelope{3, 4, false}, real: envelope{2, 4, false}},
		{name: "one of a bot whose holder a relay carries", local: 1, peers: []uint32{2, 3},
			given: func(s *NetworkSystem) {
				crossedIn(4, 6)(s)
				s.CarriedOn(6, 2)
			}, refused: envelope{3, 4, false}, real: envelope{2, 4, false}},
		{name: "one of a bot heard ahead of its holder", local: 1, peers: []uint32{2, 3},
			given: func(s *NetworkSystem) {
				crossedIn(4, 6)(s)
				s.CarriedOn(4, 2)
			}, refused: envelope{3, 4, false}, real: envelope{2, 4, false}},
		{name: "one of nobody in the session", local: 1, peers: []uint32{2, 3},
			refused: envelope{3, 4, false}, real: envelope{3, 3, false}},
		{name: "one a link left behind it, closed as its participant was dismissed", local: 1, peers: []uint32{2, 3},
			refused: envelope{4, 4, false}, real: envelope{3, 3, false}},
		{name: "one of a participant still in, off its own link closed since", local: 1, peers: []uint32{2, 3}, given: crossedIn(4, 0),
			refused: envelope{3, 5, false}, real: envelope{4, 4, false}},
		{name: "one of a participant a new game may be rebuilding away", local: 1, peers: []uint32{2, 3},
			given: func(s *NetworkSystem) {
				s.world.Resources.Player.PrepareRestore([]engine.CursorRosterEntry{{Slot: 3, PeerID: 4, Wraith: true}})
			}, refused: envelope{3, 4, false}, real: envelope{3, 3, false}},
		{name: "a guest's raw one at its relay", local: 2, peers: []uint32{1, 3, 5}, given: crossedIn(5, 0),
			refused: envelope{3, 5, false}, real: envelope{5, 5, false}},
		{name: "one of a person behind another relay, at one it holds a peer link to", local: 2, peers: []uint32{1, 3, 4, 5}, given: carried(4, 5),
			refused: envelope{3, 4, false}, real: envelope{5, 4, false}},
		{name: "one of that person, turned to its peer link", local: 2, peers: []uint32{1, 3, 4, 5}, given: carried(4, 5),
			refused: envelope{3, 4, false}, real: envelope{4, 4, false}},
		{name: "one of a participant behind that person", local: 2, peers: []uint32{1, 3, 4, 5},
			given: func(s *NetworkSystem) {
				s.CarriedOn(4, 5)
				s.CarriedOn(6, 4)
			}, refused: envelope{3, 6, false}, real: envelope{5, 6, false}},
		{name: "one of nobody in the session, at a relay", local: 2, peers: []uint32{1, 3, 5},
			refused: envelope{3, 4, false}, real: envelope{3, 3, false}},
	} {
		for kind, what := range map[link.MessageType]string{network.MsgEvent: "epoch", network.MsgStateSync: "sync"} {
			port := &linkedPort{peers: tc.peers}
			s := sessionSystem(t, tc.local, 100, port)
			s.world.Resources.Network.Relaying = func() bool { return true }
			s.Carry(5) // who a guest passes on to what it takes
			resumed := 0
			s.world.Resources.Network.OnAuthorityAhead = func() { resumed++ }
			if tc.given != nil {
				tc.given(s)
			}
			s.Flush(99) // the epochs number from the tick after this one
			s.Flush(100)
			port.sent = nil
			send := func(e envelope) (held int) {
				body := stateBatch(t, e.source, 1, 104, e.committed)
				if kind == network.MsgEvent {
					if body = rawBatch(t, e.source, 100, 104); e.committed {
						body = boundsBatch(t, e.source, 100, 104, 1, 0)
					}
				}
				body = under(t, inRun(t, body, tc.run), s.term(), s.authorityParticipant())
				s.dispatchMessage(e.on, &link.Message{Type: kind, Payload: body})
				return scheduledCount(s) + len(s.states) + len(s.ahead) + len(port.sent) + resumed
			}
			was := s.downAt[tc.refused.on]
			held, claims, down := send(tc.refused), s.statForged.Load(), s.downAt[tc.refused.on] != was
			if held != 0 || claims != 1 || down {
				t.Errorf("%s: the %s on link %d left %d held or passed on, %d claims counted and the link down %t, want none, one and not",
					tc.name, what, tc.refused.on, held, claims, down)
				continue
			}
			if held, claims := send(tc.real), s.statForged.Load(); held == 0 || claims != 1 {
				t.Errorf("%s: the real %s on link %d was not taken, %d claims counted, want the one before it",
					tc.name, what, tc.real.on, claims)
				continue
			}
			if kind != network.MsgEvent || tc.run != 0 || tc.refused.source != tc.real.source {
				continue
			}
			send(tc.refused)
			if claims, dup := s.statForged.Load(), s.statDuplicates.Load(); claims != 1 || dup != 1 {
				t.Errorf("%s: a second path's copy of the epoch taken left %d claims and %d duplicates counted, want one of each",
					tc.name, claims, dup)
			}
		}
	}
}

// TestACorrectionIsTakenOffTheWayUpWhereThereIsOne: a correction's chunk is assembled, and passed to
// those behind this instance, off its way up, the authority's link or its relay's, and off
// no other link; with no way up off any, as a later host's comes beside its record. The
// authority takes none, so it passes none on. One describing a tick past the horizon, or a
// run past the next, is refused, and a transfer after it completes.
func TestACorrectionIsTakenOffTheWayUpWhereThereIsOne(t *testing.T) {
	t.Parallel()
	const tick = 100
	chunks := func(run, tick uint64) [][]byte {
		out, err := link.EncodeSnapshotChunksOf(run, tick, 1, true, []byte("a world"), 4)
		if err != nil || len(out) != 2 {
			t.Fatalf("%d chunks: %v", len(out), err)
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		local uint32
		peers []uint32
		relay uint32
		takes []uint32 // the links a correction is taken on
	}{
		{name: "at the authority", local: 1, peers: []uint32{2, 5}},
		{name: "with a link to the authority", local: 3, peers: []uint32{1, 2, 5}, takes: []uint32{1}},
		{name: "behind a relay", local: 3, peers: []uint32{2, 4, 5}, relay: 2, takes: []uint32{2}},
		{name: "with no way up", local: 3, peers: []uint32{4, 5}, takes: []uint32{4, 5}},
	} {
		port := &linkedPort{peers: tc.peers}
		s := sessionSystem(t, tc.local, tick, port)
		if tc.relay != 0 {
			s.FollowThrough(tc.relay)
		}
		s.Carry(5) // whom this instance passes the authority's word to
		var took []uint32
		s.world.Resources.Network.OnCorrection = func(from uint32, body []byte) {
			if took = append(took, from); string(body) != "a world" {
				t.Errorf("%s: assembled %q", tc.name, body)
			}
		}
		bring := func(from uint32, frames [][]byte) (sent int) {
			port.sent = nil
			for _, frame := range frames {
				s.dispatchMessage(from, &link.Message{Type: network.MsgStateCorrection, Payload: frame})
			}
			return len(port.sent)
		}
		beside := slices.DeleteFunc(append([]uint32{0}, tc.peers...), func(id uint32) bool { return slices.Contains(tc.takes, id) })
		for _, from := range beside {
			if sent := bring(from, chunks(0, tick)); sent != 0 || len(took) != 0 {
				t.Errorf("%s: a correction on link %d was assembled for %v and passed on %d times, want neither", tc.name, from, took, sent)
			}
		}
		if refused := s.statForged.Load(); refused != int64(2*len(beside)) {
			t.Errorf("%s: %d chunks counted refused, want both on each of links %v", tc.name, refused, beside)
		}
		if len(tc.takes) == 0 {
			continue
		}
		up := tc.takes[0]
		horizon := uint64(tick + parameter.NetworkApplyWindowTicks)
		for _, past := range [][][]byte{chunks(0, horizon+1), chunks(1, horizon+1), chunks(2, 1)} {
			if sent := bring(up, past); sent != 0 || len(took) != 0 {
				t.Errorf("%s: a correction past the horizon was taken for %v and passed on %d times, want neither", tc.name, took, sent)
			}
		}
		if refused := s.statRefusedTick.Load(); refused != 6 {
			t.Errorf("%s: %d chunks past the horizon counted, want all 6", tc.name, refused)
		}
		for i, frames := range [][][]byte{chunks(0, tick+4), chunks(0, horizon), chunks(1, 1)} { // the next run's first world too
			on := tc.takes[i%len(tc.takes)]
			if sent := bring(on, frames); on != 5 && sent != len(frames) || !slices.Equal(took, []uint32{on}) {
				t.Errorf("%s: a correction on link %d was taken for %v and passed on %d times, want once and in each chunk", tc.name, on, took, sent)
			}
			took = nil
		}
	}
}

// TestAResetKeepsTheFirstWorldOfTheRunItEnters: the next run's first world comes as a
// guest's own reset is on its way, which may land between two of its chunks: the transfer
// completes past it, behind a half of the last run's as ahead of it.
func TestAResetKeepsTheFirstWorldOfTheRunItEnters(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	var took []string
	s.world.Resources.Network.OnCorrection = func(_ uint32, body []byte) { took = append(took, string(body)) }
	chunk := func(run uint64, body string, i int) {
		t.Helper()
		chunks, err := link.EncodeSnapshotChunksOf(run, 100, 1, true, []byte(body), 4)
		if err != nil || len(chunks) != 2 {
			t.Fatalf("%d chunks: %v", len(chunks), err)
		}
		s.dispatchMessage(1, &link.Message{Type: network.MsgStateCorrection, Payload: chunks[i]})
	}
	chunk(0, "the old", 0)
	chunk(1, "the new", 0)
	s.world.Resources.Event.Queue.NextRun()
	s.Init()
	chunk(1, "the new", 1)
	if !slices.Equal(took, []string{"the new"}) {
		t.Errorf("a reset between two chunks of the next run's world left %q taken, want that world", took)
	}
}

// TestWhoeverIsBehindARunStaysSoOverAReset: a new game that waits for its host's press runs
// no tick, so one behind a guest says nothing there until its holder passes down the host's
// first epoch. Its last word of the game before keeps it behind its holder, and it starts as
// that does, heard within its window as that game ended. One whose window had closed is behind
// no more.
func TestWhoeverIsBehindARunStaysSoOverAReset(t *testing.T) {
	const end = 100
	port := &linkedPort{peers: []uint32{1, 3, 4}}
	s := sessionSystem(t, 2, end-parameter.NetworkEpochWindow-1, port)
	s.served[3], s.served[4] = true, true
	s.scheduleCrossings(4, rawBatch(t, 4, end-parameter.NetworkEpochWindow-1))
	s.world.Resources.Game.State.SetGameTicks(end)
	s.Flush(end)
	s.scheduleCrossings(3, rawBatch(t, 3, end))
	passed := func(kind link.MessageType, body []byte) (to [2]int) {
		port.sent = nil
		s.dispatchMessage(1, &link.Message{Type: kind, Payload: body})
		for _, f := range port.sent {
			if f.kind == kind && f.to >= 3 {
				to[f.to-3]++
			}
		}
		return to
	}
	world, err := link.EncodeSnapshotChunksOf(1, 0, 1, true, []byte("the game's first world"), 12)
	if err != nil {
		t.Fatal(err)
	}
	before := passed(network.MsgStateCorrection, world[0]) // ahead of this run's own reset
	s.world.Resources.Event.Queue.NextRun()
	s.world.Resources.Game.State.SetGameTicks(0)
	s.Init()
	after, epoch := passed(network.MsgStateCorrection, world[1]), passed(network.MsgEvent, inRun(t, rawBatch(t, 1, 1), 1))
	if once := [2]int{1, 0}; before != once || after != once || epoch != once {
		t.Fatalf("over a reset the one behind this run and the one no longer there were passed %v and %v chunks of the opening world and %v of the epoch that starts it, want one each and none",
			before, after, epoch)
	}
}

// TestTheSelectiveExchangeIsTakenWhereItMayBeSaid: an index, a repair and a refusal come on
// the way up, and a request on a link behind this instance, whom it answers; the authority,
// whom every link is behind, takes requests alone. A run with no way up still reads an
// index, whose term may be a later host's, and nothing else.
func TestTheSelectiveExchangeIsTakenWhereItMayBeSaid(t *testing.T) {
	t.Parallel()
	up := []link.MessageType{network.MsgStateManifest, network.MsgStateShard, network.MsgStateUnserved}
	request, index := []link.MessageType{network.MsgStateRequest}, up[:1]
	for _, tc := range []struct {
		name  string
		local uint32
		peers []uint32
		relay uint32
		takes map[uint32][]link.MessageType
	}{
		{name: "at the authority", local: 1, peers: []uint32{2, 5}, takes: map[uint32][]link.MessageType{2: request, 5: request}},
		{name: "with a link to the authority", local: 3, peers: []uint32{1, 2, 5}, takes: map[uint32][]link.MessageType{1: up, 5: request}},
		{name: "behind a relay", local: 3, peers: []uint32{2, 4, 5}, relay: 2, takes: map[uint32][]link.MessageType{2: up, 5: request}},
		{name: "with no way up", local: 3, peers: []uint32{4, 5},
			takes: map[uint32][]link.MessageType{4: index, 5: append(slices.Clone(index), request...)}},
	} {
		s := sessionSystem(t, tc.local, 100, &linkedPort{peers: tc.peers})
		if tc.relay != 0 {
			s.FollowThrough(tc.relay)
		}
		s.Carry(5)
		got, refused := map[uint32][]link.MessageType{}, int64(0)
		s.world.Resources.Network.OnSelective = func(kind uint8, from uint32, _ []byte) {
			got[from] = append(got[from], link.MessageType(kind))
		}
		for _, from := range append([]uint32{0}, tc.peers...) {
			for _, kind := range append(slices.Clone(up), request...) {
				s.dispatchMessage(from, &link.Message{Type: kind})
				refused++
			}
			refused -= int64(len(tc.takes[from]))
		}
		if !reflect.DeepEqual(got, tc.takes) || s.statForged.Load() != refused {
			t.Errorf("%s: took %v with %d refused, want %v and %d", tc.name, got, s.statForged.Load(), tc.takes, refused)
		}
	}
}

// TestAStoppedRunHearsHowFarItsAuthorityWent: an epoch past the apply window is refused, and
// believed of its authority's clock once another stands within a window of it, so a run that
// stopped learns which tick a correction may bring it to, whatever it missed meanwhile. One
// alone, a copy of it, or a participant's own moves nothing, and a new run starts over.
func TestAStoppedRunHearsHowFarItsAuthorityWent(t *testing.T) {
	t.Parallel()
	const tick, window, went = 100, parameter.NetworkApplyWindowTicks, 10 * parameter.NetworkApplyWindowTicks
	s := sessionSystem(t, 3, tick, &linkedPort{peers: []uint32{1}})
	s.scheduleCrossings(1, boundsBatch(t, 2, tick+window, tick+window, 1, 0))
	if got := s.Horizon(); got != tick+window {
		t.Fatalf("a run that heard no epoch of its authority's takes a correction up to %d, want its clock's window %d", got, tick+window)
	}
	for _, heard := range []struct {
		what      string
		at, takes uint64
	}{
		{"one in step", tick + 4, tick + 4 + window},
		{"one naming the last tick there is", math.MaxUint64, tick + 4 + window},
		{"a copy of it", math.MaxUint64, tick + 4 + window},
		{"the first after a stop", tick + went, tick + 4 + window},
		{"another, a window of epochs missed between them", tick + went + window, tick + went + 2*window},
		{"an earlier one by a second way up", tick + went + 1, tick + went + 2*window},
		{"the next", tick + went + window + 1, tick + went + 2*window + 1},
	} {
		s.scheduleCrossings(1, rawBatch(t, 1, heard.at))
		if got := s.Horizon(); got != heard.takes {
			t.Fatalf("after %s a correction may describe tick %d, want %d", heard.what, got, heard.takes)
		}
	}
	s.Init()
	s.scheduleCrossings(1, rawBatch(t, 1, tick+went+window+2)) // beside the last far one of the run before
	if got := s.Horizon(); got != tick+window {
		t.Fatalf("in a new run a correction may describe tick %d, want its clock's window %d", got, tick+window)
	}
}

// TestALinkGivesWayToAnotherOnlyOnceGoneOrQuiet: a participant with no link here is
// taken on the one it was named on, or its first epoch came on. Another takes that one's
// place once it is gone, or an epoch window after the last epoch taken there; until one
// does it stands however long quiet, over a reset too. A departure ends it, and the run's
// way up through that participant: away, it is taken on the link its return names alone.
func TestALinkGivesWayToAnotherOnlyOnceGoneOrQuiet(t *testing.T) {
	t.Parallel()
	const window = parameter.NetworkEpochWindow
	for name, local := range map[string]uint32{"at the authority": 1, "at a relay": 5} {
		links := slices.DeleteFunc([]uint32{1, 2, 3}, func(id uint32) bool { return id == local })
		port := &linkedPort{peers: links}
		s := sessionSystem(t, local, 100, port)
		r := s.world.Resources.Network
		r.Relaying = func() bool { return true }
		spawnRemoteCursor(t, s.world, 3, 10, 10, 4)
		r.Relay = 4 // the relay this run follows too, which the authority has none of
		follows := local != 1
		departs := func(id uint32, slot uint8, back bool) {
			r.OnDeparture = func(uint32, bool) bool { return back }
			s.removeParticipant(&event.ParticipantDepartedPayload{Participant: id, Slot: slot})
			cursors := ready(NewCursorSystem(s.world)).(*CursorSystem)
			for _, ev := range s.world.Resources.Event.Queue.Consume() {
				cursors.HandleEvent(ev) // it waits, a Wraith
			}
			follows = follows && (id != 4 || back)
		}
		for _, step := range []struct {
			name    string
			given   func()
			on      uint32
			tick    uint64
			taken   bool
			carrier uint32
		}{
			{name: "its first epoch", on: 3, tick: 100, taken: true, carrier: 3},
			{name: "one on another link", on: 2, tick: 101, carrier: 3},
			{name: "one where it came, another link named since", given: func() { s.CarriedOn(4, 2) }, on: 3, tick: 102, carrier: 2},
			{name: "one on the link named", on: 2, tick: 103, taken: true, carrier: 2},
			{name: "one on another a window after the last", given: func() {
				s.world.Resources.Game.State.SetGameTicks(103 + window)
				s.scheduleCrossings(2, rawBatch(t, 4, 103)) // a copy of that one is not another
			}, on: 3, tick: 103 + window, carrier: 2},
			{name: "one on another past it, somebody else departed", given: func() { departs(6, 5, false) },
				on: 3, tick: 104 + window, taken: true, carrier: 3},
			{name: "one where it is carried, long quiet", on: 3, tick: 1000, taken: true, carrier: 3},
			{name: "one on another, its link gone", given: func() {
				port.peers = slices.DeleteFunc(slices.Clone(links), func(id uint32) bool { return id == 3 })
			}, on: 2, tick: 1001, taken: true, carrier: 2},
			{name: "one on that link, back", given: func() { port.peers = links }, on: 3, tick: 1002, carrier: 2},
			{name: "one on another a window into a new game", given: func() {
				s.world.Resources.Game.State.SetGameTicks(0)
				s.Init()
			}, on: 3, tick: 1 + window, carrier: 2},
			{name: "one on another past that", on: 3, tick: 2 + window, taken: true, carrier: 3},
			{name: "one on another, its place taken back as it departed", given: func() { departs(4, 3, true) },
				on: 2, tick: 3 + window, carrier: 3},
			{name: "one where it came, departed", given: func() { departs(4, 3, false) }, on: 3, tick: 4 + window},
			{name: "one on the link its return named", given: func() { s.CarriedOn(4, 2) }, on: 2, tick: 5 + window, taken: true, carrier: 2},
			{name: "one there, that return given up", given: func() { s.CarriedOn(4, 0) }, on: 2, tick: 6 + window},
			{name: "one there again, named anew", given: func() { s.CarriedOn(4, 2) }, on: 2, tick: 7 + window, taken: true, carrier: 2},
		} {
			if step.given != nil {
				step.given()
			}
			s.world.Resources.Game.State.SetGameTicks(step.tick)
			port.sent = nil
			s.refreshLink(port)
			s.scheduleCrossings(step.on, rawBatch(t, 4, step.tick))
			if taken, carrier := len(port.sent) != 0, s.Carrier(4); taken != step.taken || carrier != step.carrier {
				t.Fatalf("%s, %s: taken %t and carried on link %d, want %t and %d", name, step.name, taken, carrier, step.taken, step.carrier)
			}
			if up := s.WayUp(4); up != follows {
				t.Fatalf("%s, %s: its participant is this run's way up %t, want %t", name, step.name, up, follows)
			}
		}

		// One behind another is carried where that one is; behind nobody here, or itself, as before.
		s.CarriedOn(6, 4)
		s.CarriedOn(6, 9)
		s.CarriedOn(6, 6)
		copied := sessionSystem(t, local, 100, port)
		if err := copied.RestoreState(s.CopyState()); err != nil {
			t.Fatal(err)
		}
		s.world.Resources.Game.State.SetGameTicks(10 * window) // both long quiet
		if got, kept := s.Carrier(6), copied.Carrier(6); got != 2 || kept != 2 {
			t.Fatalf("%s: one behind participant 4 is carried on link %d, on %d in a copy of the run; want 4's, 2", name, got, kept)
		}
	}
}

// TestACopyOfTheSystemSharesNoStorage: a checkpoint stands beside the run it was read from and
// is restored more than once (engine.StateCopier), so no slice, map or payload in what a part
// holds is another's, one added to it later included.
func TestACopyOfTheSystemSharesNoStorage(t *testing.T) {
	t.Parallel()
	held := func(s *NetworkSystem) (fields map[string]reflect.Value) {
		fields = make(map[string]reflect.Value)
		for _, state := range []any{&s.barrierState, &s.relayState, &s.syncState, &s.paceState, &s.leadState} {
			for f, v := range reflect.ValueOf(state).Elem().Fields() {
				if f.Type.Kind() == reflect.Slice || f.Type.Kind() == reflect.Map {
					fields[f.Name] = reflect.NewAt(f.Type, v.Addr().UnsafePointer()).Elem()
				}
			}
		}
		return fields
	}
	var run, once, again NetworkSystem
	for _, v := range held(&run) {
		if v.Kind() == reflect.Map {
			v.Set(reflect.MakeMap(v.Type()))
		} else {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
	}
	run.states[0].payload = &event.CursorStatePayload{WeaponCharges: make([]int, 1)}
	checkpoint := run.CopyState()
	for _, s := range []*NetworkSystem{&once, &again} {
		if err := s.RestoreState(checkpoint); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]*NetworkSystem{{&run, &once}, {&once, &again}} {
		other := held(pair[1])
		for name, v := range held(pair[0]) {
			if v.Pointer() == other[name].Pointer() || v.Len() != other[name].Len() {
				t.Errorf("%s is shared, or lost: %d and %d entries", name, v.Len(), other[name].Len())
			}
		}
		if a, b := pair[0].states[0].payload, pair[1].states[0].payload; a == b || &a.WeaponCharges[0] == &b.WeaponCharges[0] {
			t.Error("a waiting sync's payload is shared")
		}
	}
}

// TestARecordOutlivesADepartureAlreadyScheduled: a place is given to its next holder, the
// last come back or a newcomer, while the departure that freed it may still wait to apply
// here. The record of whom that one is behind stands through that one departure, so the
// link it names, and no other, is taken for the place; whoever was behind the last holder
// is not behind the next.
func TestARecordOutlivesADepartureAlreadyScheduled(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change rosterChange
		back   bool // whether a dial is taking the place back here
	}{"a return": {change: leaves}, "a return through this run": {change: leaves, back: true}, "a newcomer": {change: dropped}} {
		port := &linkedPort{peers: []uint32{1, 2, 3}}
		s := sessionSystem(t, 5, 100, port)
		r, back := s.world.Resources.Network, tc.back
		r.Relaying = func() bool { return true }
		r.OnDeparture = func(uint32, bool) bool { return back }
		departs := func() {
			t.Helper()
			if !applyRoster(s.world, s) {
				t.Fatalf("%s: no departure was due", name)
			}
		}
		spawnRemoteCursor(t, s.world, 2, 10, 10, 7)
		s.CarriedOn(7, 2)
		s.CarriedOn(8, 7)
		crossRoster(s, 1, tc.change)
		s.CarriedOn(7, 3)
		departs()
		s.scheduleCrossings(2, rawBatch(t, 7, 100))
		s.scheduleCrossings(3, rawBatch(t, 7, 101))
		if on, behind := s.Carrier(7), s.Carrier(8) != 0; on != 3 || len(port.sent) != 1 || behind != back {
			t.Fatalf("%s: participant 7 is carried on link %d, %d of its epochs on 2 and 3 were taken and 8 is behind it still %t, want 3, the one there and %t",
				name, on, len(port.sent), behind, back)
		}
		back = false
		crossRoster(s, 1, tc.change)
		if departs(); s.Carrier(7) != 0 {
			t.Fatalf("%s: departed again, participant 7 is carried on link %d", name, s.Carrier(7))
		}
		s.CarriedOn(7, 3) // with no departure ahead of it
		crossRoster(s, 1, tc.change)
		if departs(); s.Carrier(7) != 0 {
			t.Fatalf("%s: departed since it was named, participant 7 is carried on link %d", name, s.Carrier(7))
		}
	}
}

// TestAPersonNobodyCarriesDepartsAsItsKeyAsks: a person whose relay left, or came back on
// another run, which carries nobody the last one did and may be back under a hold before the
// departure of that one applies, departs as its key asks for its place, and one whose arrival
// waits does behind that; but nobody its relay carries, on a link of their own, or whose
// link's loss has yet to be read, heard behind another since or gone already, nor a seat,
// which goes with its holder.
func TestAPersonNobodyCarriesDepartsAsItsKeyAsks(t *testing.T) {
	t.Parallel()
	const relay, other, left, moved, linked, away, deep, bot, arriving, unlinked = 7, 3, 4, 5, 6, 8, 9, 10, 11, 12
	for name, held := range map[string]bool{"played": false, "held": true} {
		port := &linkedPort{peers: []uint32{relay, other}}
		s := sessionSystem(t, 1, 100, port)
		s.CarriedOn(arriving, relay)
		for i, id := range []uint32{relay, left, moved, linked, away, deep, bot, unlinked} {
			e := spawnRemoteCursor(t, s.world, uint8(i+2), 10, 10, id)
			if id != relay && id != unlinked {
				s.CarriedOn(id, relay)
			}
			switch id {
			case bot:
				c, _ := s.world.Components.Cursor.GetPtr(e)
				c.Holder = left
			case away:
				s.world.Components.Wraith.SetComponent(e, component.WraithComponent{})
			}
		}
		s.CarriedOn(deep, left)
		asks := func() (out []uint32) {
			s.world.Resources.Event.Queue.Consume()
			for id := range uint32(participantSlots) {
				if s.LeftBehind(id) {
					out = append(out, id)
				}
			}
			var crossed []uint32
			for _, ev := range s.world.Resources.Event.Queue.Consume() {
				if p, ok := ev.Payload.(*event.ParticipantDepartedPayload); ok && !p.Dismissed {
					crossed = append(crossed, p.Participant)
				}
			}
			if !slices.Equal(crossed, out) {
				t.Errorf("%s: the departures of %v crossed, those of %v reported", name, crossed, out)
			}
			return out
		}
		if out := asks(); len(out) != 0 {
			t.Errorf("%s: their relay carrying them, %v departed", name, out)
		}
		crossRoster(s, 1, leaves)
		if !held && !applyRoster(s.world, s) {
			t.Fatal("the relay's departure was not due")
		}
		s.schedule(event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession, Domain: core.DomainPlayer,
			Payload: &event.ParticipantJoinedPayload{Participant: arriving, Slot: 13}})
		port.peers = []uint32{relay, other, linked} // the relay's next run
		s.RelayReturned(relay)
		s.scheduleCrossings(other, rawBatch(t, moved, 100))
		if out, want := asks(), []uint32{left, deep, arriving}; !slices.Equal(out, want) {
			t.Errorf("%s: the relay back on another run, %v departed; want %v", name, out, want)
		}
	}
}

// TestWhoIsBehindAParticipantIsTakenWhereItIs: a record names whom a participant is
// behind, so those behind one, however deep and its bots, are taken where it is from the
// moment it has a link here or is heard on another, not after a window of their own, and
// no more where it was. A departed one leads nowhere, whoever has its identity next, and
// neither do two who name each other.
func TestWhoIsBehindAParticipantIsTakenWhereItIs(t *testing.T) {
	t.Parallel()
	const x, p, q, deep, bot, y = 2, 3, 4, 5, 6, 7 // p behind x, q behind p, deep behind q, and q's bot
	for name, local := range map[string]uint32{"at the authority": 1, "at a relay": 9} {
		port := &linkedPort{}
		links := func(on ...uint32) {
			if port.peers = on; local != 1 {
				port.peers = append([]uint32{1}, on...)
			}
		}
		links(x, y)
		s := sessionSystem(t, local, 100, port)
		s.world.Resources.Network.Relaying = func() bool { return true }
		for slot, id := range []uint32{p, q, deep, bot} {
			c, _ := s.world.Components.Cursor.GetPtr(spawnRemoteCursor(t, s.world, uint8(slot+2), 10, 10, id))
			if id == bot {
				c.Holder = q
			}
		}
		s.CarriedOn(p, x)
		s.CarriedOn(q, p)
		s.CarriedOn(deep, q)
		// taken sends one epoch of each on a link, the deepest first as a relay bundles
		// them, and lists whose went on from here
		taken := func(on uint32, tick uint64, of ...uint32) (out []uint32) {
			s.world.Resources.Game.State.SetGameTicks(tick)
			for _, id := range of {
				before := len(port.sent)
				if s.scheduleCrossings(on, rawBatch(t, id, tick)); len(port.sent) > before {
					out = append(out, id)
				}
			}
			return out
		}
		group := []uint32{deep, bot, q, p}
		for _, step := range []struct {
			name  string
			given func()
			on    uint32
			tick  uint64
			of    []uint32
			want  []uint32
		}{
			{name: "behind its relay", on: x, tick: 100, of: group, want: group},
			{name: "on a link of its own", given: func() { links(x, y, p) }, on: p, tick: 101, of: group, want: group},
			{name: "on its relay's since", on: x, tick: 102, of: group},
			{name: "behind another relay it was named on", given: func() {
				if links(x, y); s.Carrier(p) != 0 {
					t.Fatalf("%s: heard on its own link, closed since, participant %d is carried on link %d", name, p, s.Carrier(p))
				}
				s.CarriedOn(p, y)
			}, on: y, tick: 103, of: group, want: group},
			{name: "on that one's, itself quiet there", on: y, tick: 103 + parameter.NetworkEpochWindow, of: group[:3], want: group[:3]},
			{name: "on the first one's, where it is heard now", on: x, tick: 104 + parameter.NetworkEpochWindow, of: []uint32{p, q, bot, deep},
				want: []uint32{p, q, bot, deep}},
			{name: "on another's, it departed and its identity a newcomer's", given: func() {
				s.removeParticipant(&event.ParticipantDepartedPayload{Participant: p, Slot: 2, Dismissed: true})
				links(x, y, p)
			}, on: y, tick: 105 + parameter.NetworkEpochWindow, of: []uint32{q}, want: []uint32{q}},
			{name: "on a relay's, two naming each other", given: func() {
				s.CarriedOn(q, y)
				s.CarriedOn(deep, q)
				s.CarriedOn(q, deep)
				if on, on2 := s.Carrier(q), s.Carrier(deep); on != 0 || on2 != 0 {
					t.Fatalf("%s: two who name each other are carried on links %d and %d", name, on, on2)
				}
			}, on: y, tick: 106 + parameter.NetworkEpochWindow, of: []uint32{q, bot, deep}, want: []uint32{q, bot, deep}},
		} {
			if step.given != nil {
				step.given()
			}
			if got := taken(step.on, step.tick, step.of...); !slices.Equal(got, step.want) {
				t.Fatalf("%s, those behind participant %d %s: of %v taken %v, want %v", name, p, step.name, step.of, got, step.want)
			}
		}
	}
}

// TestAWraithIsNoPeerAGuestRunsBehind: a guest that took a participant's departure from a
// capture, and so never marked it, reads no lag off the last epoch it had of it, and counts
// no tick run without it; one still in play it does.
func TestAWraithIsNoPeerAGuestRunsBehind(t *testing.T) {
	t.Parallel()
	for _, away := range []bool{true, false} {
		port := &linkedPort{peers: []uint32{1}}
		s := sessionSystem(t, 3, 200, port)
		e := spawnRemoteCursor(t, s.world, 1, 12, 10, 2)
		s.scheduleCrossings(1, rawBatch(t, 1, 200))
		s.scheduleCrossings(1, boundsBatch(t, 2, 100, 0, 0, 0))
		if away {
			s.world.Components.Wraith.SetComponent(e, component.WraithComponent{})
		}
		s.publishBarrierTelemetry(201, port)
		if lag, without := s.statPeerLag.Load(), s.statRanWithout.Load(); (lag == 0) != away || (without == 0) != away {
			t.Errorf("a participant silent for 100 ticks, away %t: a lag of %d ticks and %d run without a peer", away, lag, without)
		}
	}
}

// TestAnAuthorityCountsItsNewsOfAParticipant: each epoch of a participant the
// authority commits is news of it, on whichever link carries one it holds no link
// to, and so is each roster change of its the authority crosses; a copy of an epoch
// is none, nor one claimed committed, nor one a guest passes on.
func TestAnAuthorityCountsItsNewsOfAParticipant(t *testing.T) {
	t.Parallel()
	news := func(of *NetworkSystem) uint64 { return of.world.Resources.Network.Heard[3].Load() }
	s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	s.barrierActive.Store(true) // what this authority crosses, its barrier schedules
	s.CarriedOn(3, 2)
	s.scheduleCrossings(2, rawBatch(t, 3, 99))
	s.scheduleCrossings(2, rawBatch(t, 3, 99))
	s.scheduleCrossings(2, boundsBatch(t, 3, 98, 105, 1, 0))
	if got := news(s); got != 1 {
		t.Fatalf("an epoch on its relay's link, a copy of it and one claimed committed counted %d times, want once", got)
	}
	s.world.RunSafe(func() {
		s.crossSession(event.EventParticipantDeparted, &event.ParticipantDepartedPayload{Participant: 3, Slot: 2})
		s.crossSession(event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: 3, Slot: 2})
	})
	if got := news(s); got != 3 {
		t.Fatalf("a departure and an arrival the authority crossed left the count at %d, want 3", got)
	}
	guest := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1, 3}})
	guest.Carry(3)
	guest.scheduleCrossings(3, rawBatch(t, 3, 99))
	if got := news(guest); got != 0 {
		t.Fatalf("a guest counted %d of the epochs it passes on", got)
	}
}

// TestAGuestSendsTheAuthorityWhatItCarriesThenItsOwn: a guest linked to the
// authority sends it alone the raw epochs it carries for the participants behind
// it, as they arrive, and its own when its tick closes; the link bundles them.
func TestAGuestSendsTheAuthorityWhatItCarriesThenItsOwn(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1, 3}}
	s := sessionSystem(t, 2, 100, port)
	s.Carry(3)
	s.scheduleCrossings(3, rawBatch(t, 3, 100, 104))
	s.Flush(100)
	if got := sentTo(port); !slices.Equal(got, []uint32{1, 1}) || sourcesOf(port) == nil {
		t.Fatalf("the guest sent %+v, want two epochs to the authority", port.sent)
	}
	if got := sourcesOf(port); !slices.Equal(got, []uint32{3, 2}) {
		t.Fatalf("the authority's link carries epochs of %v, want the leaf's then the guest's", got)
	}
}

// sourcesOf is the source of each epoch a linkedPort was asked to send, in order.
func sourcesOf(port *linkedPort) []uint32 {
	var out []uint32
	for _, f := range port.sent {
		if b, err := event.DecodeWireBatch(f.body); err == nil && f.kind == network.MsgEvent {
			out = append(out, b.Source)
		}
	}
	return out
}

// TestAGuestAppliesAPeerOnlyAsCommitted: another guest's raw epoch is passed on,
// never applied; the authority's committed copy is.
func TestAGuestAppliesAPeerOnlyAsCommitted(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1, 3}}
	s := sessionSystem(t, 2, 100, port)
	s.Carry(3)
	s.scheduleCrossings(3, rawBatch(t, 3, 95, 105))
	if got := scheduledCount(s); got != 0 || !slices.Equal(sentTo(port), []uint32{1}) {
		t.Fatalf("a raw peer epoch scheduled %d crossings and went to %v, want none and the authority", got, sentTo(port))
	}
	s.scheduleCrossings(1, boundsBatch(t, 3, 95, 105, 1, 0))
	if got := scheduledCount(s); got != 1 {
		t.Fatalf("the committed copy scheduled %d crossings, want 1", got)
	}
}

// TestAGuestPacesIntoItsBand: inside the band it rests, a little late or early it
// trims the tick interval toward it, and far outside it steps; a step forward
// waits for the whole window, since one jittered arrival would freeze the world.
func TestAGuestPacesIntoItsBand(t *testing.T) {
	t.Parallel()
	ahead, far := int64(parameter.NetworkAheadTicks), int64(parameter.NetworkPaceStepTicks)
	for _, c := range []struct {
		latest, earliest int64
		slower, faster   bool
		stepping         bool
	}{
		{latest: ahead, earliest: ahead},
		{latest: ahead - parameter.NetworkPaceBandTicks, earliest: ahead - parameter.NetworkPaceBandTicks},
		{latest: ahead + 1, earliest: ahead, slower: true},
		{latest: ahead + far, earliest: ahead, slower: true},
		{latest: ahead + far, earliest: ahead + far, slower: true, stepping: true},
		{latest: ahead - parameter.NetworkPaceBandTicks - 1, earliest: ahead - parameter.NetworkPaceBandTicks - 1, faster: true},
		{latest: ahead - parameter.NetworkPaceBandTicks - far, earliest: ahead - parameter.NetworkPaceBandTicks - far, faster: true, stepping: true},
	} {
		trim, step := paceDecision(c.latest, c.earliest)
		slower, faster := trim > 0 || step > 0, trim < 0 || step < 0
		if slower != c.slower || faster != c.faster || (step != 0) != c.stepping {
			t.Errorf("latest %d earliest %d: trim %d step %d", c.latest, c.earliest, trim, step)
		}
	}
}

// TestAGuestStepsOnceForOneLateness: epochs read while a step is still being
// served measure the lateness it already answers, so they order no second step;
// once it is served the next window decides again.
func TestAGuestStepsOnceForOneLateness(t *testing.T) {
	t.Parallel()
	guest := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	r := guest.world.Resources.Network
	window := func(from uint64) { // a window of epochs all this late, at a standing tick
		for range parameter.NetworkPaceWindow {
			guest.observeAuthorityEpoch(from)
		}
	}
	window(60)
	first := r.PaceStep.Load()
	if first < parameter.NetworkPaceStepTicks {
		t.Fatalf("a window 40 ticks late stepped %d", first)
	}
	window(70) // arrived while the guest waits the step out
	if got := r.PaceStep.Load(); got != first {
		t.Fatalf("the step owed grew to %d while %d was being served", got, first)
	}
	guest.world.Resources.Game.State.SetGameTicks(100 + parameter.NetworkPaceServedTicks)
	window(60)
	if got := r.PaceStep.Load(); got == first {
		t.Fatal("a late window after the step was served ordered none")
	}
}

// TestAStepIsScaledToItsAuthoritysRate: beside an authority at half its rate a guest stands
// out twice the lateness its window closes at, whether each epoch came as it was made or a
// spike of the link held some where the window's last quarter begins and where it closes.
// One whose authority is catching up stands out no more than its earliest reading.
func TestAStepIsScaledToItsAuthoritysRate(t *testing.T) {
	t.Parallel()
	const last, quarter = parameter.NetworkPaceWindow - 1, parameter.NetworkPaceWindow * 3 / 4
	stoodOut := func(late func(i int) int) int64 {
		guest := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
		for i := range parameter.NetworkPaceWindow {
			guest.world.Resources.Game.State.SetGameTicks(uint64(1000 + i + late(i)))
			guest.observeAuthorityEpoch(uint64(1000 + i))
		}
		return guest.world.Resources.Network.PaceStep.Load()
	}
	const closes = parameter.NetworkPaceStepTicks + last
	for spike := range 3 {
		got := stoodOut(func(i int) int {
			due := i
			if i >= quarter && i < quarter+spike {
				due = quarter + spike
			}
			if i == last {
				due += spike
			}
			return parameter.NetworkPaceStepTicks + 2*due - i
		})
		if got < 2*closes || got > 2*closes+3 {
			t.Errorf("a guest %d ticks late of an authority at half its rate, %d epochs held, stands out %d", closes, spike, got)
		}
	}
	if got := stoodOut(func(i int) int { return 10 + 2*(last-i) }); got != 10 {
		t.Errorf("a guest 10 ticks late of an authority catching up stands out %d", got)
	}
}

// TestALeadFallsAsItsHigherReadingsAgeOut: a higher reading is adopted at once and
// holds for the window; the lead then falls to the highest reading still in it
// rather than a tick at a time, since the window slides instead of restarting.
func TestALeadFallsAsItsHigherReadingsAgeOut(t *testing.T) {
	t.Parallel()
	s := boundsSystem(t)
	window := parameter.NetworkBarrierRenegotiateTicks
	read := func(n int, target, want uint64) {
		t.Helper()
		for range n {
			if got := s.leadOf(target); got != want {
				t.Fatalf("reading %d after %d readings: lead %d, want %d", target, s.leadCount, got, want)
			}
		}
	}
	read(1, 13, 13)        // adopted at once
	read(10, 9, 13)        // a lower reading waits
	read(window-11, 6, 13) // the 13 is the oldest reading still in the window
	read(10, 6, 9)         // it aged out; the 9s are the highest left
	read(1, 6, 6)          // and then they are
}

// TestAGuestStampsWithTheAgeItsEpochsCommitAt: a reading is the age the authority
// committed this guest's newest epoch at plus the relay tick, taken off the
// committed copy its way up returns; the authority's own is a tick, and a guest no
// copy has reached keeps the default.
func TestAGuestStampsWithTheAgeItsEpochsCommitAt(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1}}
	guest := sessionSystem(t, 3, 100, port)
	guest.Flush(100) // the copies below are of epochs it made
	if got := guest.ownLead(); got != parameter.NetworkBarrierDelayTicks {
		t.Fatalf("lead before any copy returned = %d, want the default %d", got, parameter.NetworkBarrierDelayTicks)
	}
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 3, ProducedTick: 88, Committed: true, Age: 4})
	if err != nil {
		t.Fatal(err)
	}
	guest.scheduleCrossings(1, body)
	if got, want := guest.ownLead(), uint64(4+parameter.NetworkRelaySlackTicks); got != want {
		t.Fatalf("lead with the newest epoch committed 4 ticks old = %d, want %d", got, want)
	}
	// A spike returns a burst in one tick: the reading is its worst age, not the
	// newest epoch's, and the next reading starts over from the newest.
	for _, c := range []struct {
		produced uint64
		age      int64
	}{{89, 9}, {90, 6}} {
		body, err = event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 3, ProducedTick: c.produced, Committed: true, Age: c.age})
		if err != nil {
			t.Fatal(err)
		}
		guest.scheduleCrossings(1, body)
	}
	if got, want := guest.ownLead(), uint64(9+parameter.NetworkRelaySlackTicks); got != want {
		t.Fatalf("lead after a burst committed 9 and 6 ticks old = %d, want the worst, %d", got, want)
	}
	guest.driveOwnLead(port)
	if got, want := guest.ownLead(), uint64(6+parameter.NetworkRelaySlackTicks); got != want {
		t.Fatalf("lead once the burst was read = %d, want the newest epoch's, %d", got, want)
	}
	authority := sessionSystem(t, 1, 100, port)
	if got := authority.ownLead(); got != parameter.NetworkBarrierMinDelayTicks {
		t.Fatalf("the authority's own lead is %d, want %d", got, parameter.NetworkBarrierMinDelayTicks)
	}
}

// TestACopyOfAnEpochNotMadeYetIsRefused: a copy that says it is of the epoch this run has
// open, or of a later one, is none of its own coming back: it is counted, and moves
// neither what came back, the path's age nor the relay, on the way up or with none.
func TestACopyOfAnEpochNotMadeYetIsRefused(t *testing.T) {
	t.Parallel()
	for name, peers := range map[string][]uint32{"on the way up": {1, 5}, "with no way up": {4, 5}} {
		port := &linkedPort{peers: peers}
		guest := sessionSystem(t, 3, 100, port)
		guest.Flush(99) // the epochs number from the tick after this one
		guest.Flush(100)
		guest.Carry(5) // who hears a copy that is this run's
		returned := func(produced uint64) int {
			body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 3, ProducedTick: produced, Committed: true, Age: 9})
			if err != nil {
				t.Fatal(err)
			}
			port.sent = nil
			guest.scheduleCrossings(peers[0], body)
			return len(port.sent)
		}
		for i, produced := range []uint64{101, 102, 1 << 40} {
			if on := returned(produced); on != 0 || guest.ownCommitted.newest() != 0 || guest.pathEpoch != 0 || guest.pathWorst != 0 ||
				guest.relay != 0 || guest.statForged.Load() != int64(i+1) {
				t.Fatalf("%s, a copy of epoch %d with 101 open: passed on %d, newest back %d, path read at %d aged %d, relay %d, %d counted; want none of it, and %d",
					name, produced, on, guest.ownCommitted.newest(), guest.pathEpoch, guest.pathWorst, guest.relay, guest.statForged.Load(), i+1)
			}
		}
		if on := returned(100); on != 1 || guest.pathEpoch != 100 {
			t.Fatalf("%s, the copy of the last epoch made was passed on %d times and the path read at %d, want once and 100", name, on, guest.pathEpoch)
		}
	}
}

// TestAnAuthorityStampsItsOneTickFromItsFirstReading: nothing commits the
// authority's crossings late, so it holds no reading: alone, with a peer, on
// taking the term with a guest's readings in its window, or in the session it
// leaves into, opened at the default again, it pushes its one tick at once. A
// guest alone, with no path to read, keeps the lead it has.
func TestAnAuthorityStampsItsOneTickFromItsFirstReading(t *testing.T) {
	t.Parallel()
	alone, linked := &linkedPort{}, &linkedPort{peers: []uint32{2}}
	pushed := func(s *NetworkSystem, port *linkedPort) (leads []uint64) {
		s.driveOwnLead(port)
		for _, ev := range s.world.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.PlayoutLeadPayload); ok {
				leads = append(leads, p.Ticks)
			}
		}
		return leads
	}
	one := []uint64{parameter.NetworkBarrierMinDelayTicks}
	for _, port := range []*linkedPort{alone, linked} {
		if got := pushed(sessionSystem(t, 1, 100, port), port); !slices.Equal(got, one) {
			t.Fatalf("an authority with %d peers pushed the leads %v at its first reading, want %v", port.PeerCount(), got, one)
		}
	}
	successor := sessionSystem(t, 3, 100, linked)
	successor.leadOf(9)
	successor.world.Resources.Network.BarrierDelayTicks = 9
	successor.world.Resources.Network.Authority.Store(3)
	if got := pushed(successor, linked); !slices.Equal(got, one) {
		t.Fatalf("a guest taking the term with a 9 in its window pushed the leads %v, want %v", got, one)
	}
	left := sessionSystem(t, 1, 100, alone)
	pushed(left, alone)
	left.adoptDelay(parameter.NetworkBarrierMinDelayTicks)
	left.world.Resources.Network.BarrierDelayTicks = parameter.NetworkBarrierDelayTicks
	if got := pushed(left, alone); !slices.Equal(got, one) {
		t.Fatalf("an authority whose lead went back to the default pushed the leads %v, want %v", got, one)
	}
	if got := pushed(sessionSystem(t, 3, 100, alone), alone); len(got) != 0 {
		t.Fatalf("a guest alone pushed the leads %v, want none", got)
	}
}

// seqBatch is one guest's epoch carrying the given sequences, all for one tick.
func seqBatch(t *testing.T, source uint32, produced, applyTick uint64, seqs ...uint64) []byte {
	t.Helper()
	frames := make([]event.ScheduledWireFrame, len(seqs))
	for i, seq := range seqs {
		frames[i] = event.ScheduledWireFrame{ApplyTick: applyTick, Frame: event.WireFrame{
			Event: event.EventGoldJumpRequest, Domain: core.DomainPlayer, Seq: seq,
		}}
	}
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: source, ProducedTick: produced, Frames: frames})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// sentSeqs lists the sequences of the epochs a linkedPort was asked to send, in order.
func sentSeqs(t *testing.T, port *linkedPort) []uint64 {
	t.Helper()
	var seqs []uint64
	for _, f := range port.sent {
		b, err := event.DecodeWireBatch(f.body)
		if err != nil || f.kind != network.MsgEvent {
			t.Fatalf("the guest sent %#x (%v), want epochs", f.kind, err)
		}
		for _, f := range b.Frames {
			seqs = append(seqs, f.Frame.Seq)
		}
	}
	return seqs
}

// TestAHandoffResendsWhatNoAuthorityCommitted: with the authority lost a guest's
// own epochs wait, and the handoff sends the successor the crossings the lost
// authority never returned committed, retained and scheduled as they were but for the epoch
// they go out in, by whose commit a departure drops them as it does on every instance.
func TestAHandoffResendsWhatNoAuthorityCommitted(t *testing.T) {
	t.Parallel()
	event.EnsureRegistry()
	port := &linkedPort{peers: []uint32{1, 3}}
	guest := sessionSystem(t, 2, 99, port)
	guest.Flush(99)
	cross := func(tick uint64) {
		guest.world.Resources.Event.Queue.RebaseStamp(0, tick)
		if !guest.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer}) {
			t.Fatal("the barrier did not take an own crossing")
		}
		guest.Flush(tick)
	}
	cross(100)
	cross(101)
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 2, ProducedTick: 100, Committed: true})
	if err != nil {
		t.Fatal(err)
	}
	guest.scheduleCrossings(1, body)
	guest.scheduleCrossings(1, numbered(t, 4, 98, 99, 140, event.EventGoldJumpRequest, 2)) // another's, under a number of its own

	// The authority goes with epoch 101 in flight; the successor link is all that
	// is left, and nothing is offered on it until the handoff names the successor.
	port.peers, port.sent = []uint32{3}, nil
	guest.statHostLost.Store(true)
	cross(102)
	if len(port.sent) != 0 {
		t.Fatalf("a guest whose authority is lost sent %v", sentTo(port))
	}
	guest.world.Resources.Network.Authority.Store(3)
	guest.statHostLost.Store(false)
	guest.ResendUncommitted()
	guest.world.Resources.Event.Queue.RebaseStamp(0, 103)
	guest.Flush(103)
	if got := sentTo(port); !slices.Equal(got, []uint32{3}) {
		t.Fatalf("after the handoff the guest sent %v, want the successor's link alone", got)
	}
	if got := sentSeqs(t, port); !slices.Equal(got, []uint64{2, 3}) {
		t.Fatalf("the successor was sent sequences %v, want the two the lost authority never committed", got)
	}
	guest.scheduled = slices.DeleteFunc(guest.scheduled, func(a barrierArtifact) bool { return a.source == 4 && a.produced == 98 })
	if len(guest.suffix) != 3 || len(guest.scheduled) != 3 {
		t.Fatalf("the handoff left %d retained and %d scheduled own crossings, want all 3 of each",
			len(guest.suffix), len(guest.scheduled))
	}
	guest.scheduleCrossings(3, under(t, numbered(t, 2, 103, 105, 0, 0), 1, 3))
	for _, a := range guest.scheduled[1:] {
		if a.committed != 105 {
			t.Errorf("own crossing %d, resent in the epoch come back committed for 105, holds that it was for %d", a.frame.Seq, a.committed)
		}
	}
	guest.world.Resources.Game.State.SetGameTicks(104)
	if guest.removeParticipant(&event.ParticipantDepartedPayload{Participant: 2, Slot: 5}); len(guest.scheduled) != 0 {
		t.Errorf("a departure behind that commit leaves %d of them on the run alone", len(guest.scheduled))
	}
}

// TestARunThatTakesTheTermSettlesWhatItOwes: own placements dropped with no install to report
// them settle with the next, so a run that takes the term over, which none reaches, settles
// them as it does and leaves its replay the count; one that follows another host waits for it.
func TestARunThatTakesTheTermSettlesWhatItOwes(t *testing.T) {
	t.Parallel()
	for host, takes := range map[uint32]bool{2: true, 3: false} {
		s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{3}})
		record, player := journal.NewCapture(), s.world.Resources.Player
		s.world.Resources.Event.Queue.SetJournal(event.NewJournal(record))
		for x := range 3 {
			player.Predict(component.PositionComponent{X: x})
		}
		s.settleOwed = 2
		s.world.Resources.Network.Authority.Store(host)
		s.ResendUncommitted()
		wrote, left := record.Captures(), len(player.Prediction().Cells)
		if takes && (len(wrote) != 1 || wrote[0].Settled != 2 || len(wrote[0].Body) != 0 || wrote[0].Tick != 100 || left != 1) {
			t.Errorf("a run that takes the term leaves %d placements in flight and %+v on record, want 1 and the 2 settled at tick 100", left, wrote)
		}
		if again := s.AdoptSnapshot(100, host, nil); !takes && (len(wrote) != 0 || left != 3 || again != 2) || takes && again != 0 {
			t.Errorf("host %d: %d placements in flight and %d records after the handoff, and the next install settles %d", host, left, len(wrote), again)
		}
	}
}

// TestARepeatedEpochWalksNoSchedule: what a source holds in the schedule, and its load
// tick by tick, is counted for an epoch the authority takes, not for one it took already.
func TestARepeatedEpochWalksNoSchedule(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	s.scheduleCrossings(2, seqBatch(t, 2, 99, 104, 1, 2))
	clear(s.tickLoad)
	if s.scheduleCrossings(2, seqBatch(t, 2, 99, 104, 1, 2)); len(s.tickLoad) != 0 {
		t.Fatalf("an epoch taken already had its source's load counted, %v", s.tickLoad)
	}
	if s.scheduleCrossings(2, seqBatch(t, 2, 100, 104, 3)); s.tickLoad[104] != 3 {
		t.Fatalf("a new epoch was committed beside a load of %v at its tick, want its source's 2 and its own", s.tickLoad)
	}
}

// TestAResentCrossingIsCommittedOnceAndAGapIsFilled: a crossing the authority
// already holds is refused by sequence whatever epoch carries it and leaves the
// committed copy, while one it never received is committed from the resend.
func TestAResentCrossingIsCommittedOnceAndAGapIsFilled(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{2}}
	authority := sessionSystem(t, 1, 100, port)
	authority.scheduleCrossings(2, seqBatch(t, 2, 99, 104, 1, 2))
	authority.scheduleCrossings(2, seqBatch(t, 2, 100, 104, 2, 3))
	authority.mu.Lock()
	var seqs []uint64
	for _, a := range authority.scheduled {
		seqs = append(seqs, a.frame.Seq)
	}
	authority.mu.Unlock()
	if !slices.Equal(seqs, []uint64{1, 2, 3}) {
		t.Fatalf("the authority scheduled sequences %v, want each once", seqs)
	}
	if len(port.sent) != 2 {
		t.Fatalf("the authority committed %d epochs, want both", len(port.sent))
	}
	copy, err := event.DecodeWireBatch(port.sent[1].body)
	if err != nil || len(copy.Frames) != 1 || copy.Frames[0].Frame.Seq != 3 {
		t.Fatalf("the resend's committed copy carries %+v (%v), want sequence 3 alone", copy.Frames, err)
	}
	if got := authority.statDuplicates.Load(); got != 1 {
		t.Fatalf("%d duplicates counted, want the repeated sequence", got)
	}
}

// stateBatch is one owner's cursor-state sync as the owner or the authority sends it.
func stateBatch(t *testing.T, source uint32, seq, applyTick uint64, committed bool) []byte {
	t.Helper()
	frame, encErr := event.NewWireFrame(event.GameEvent{
		Type: event.EventCursorStateSync, Domain: core.DomainShared,
		Payload: &event.CursorStatePayload{Entity: 7, Slot: 1, Seq: seq},
	})
	if encErr != "" {
		t.Fatal(encErr)
	}
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1,
		Source: source, Committed: committed,
		Frames: []event.ScheduledWireFrame{{Frame: frame, ApplyTick: applyTick}},
	})
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	return body
}

// TestAnOwnerSyncIsWrittenAtTheCommittedTick: the authority commits a guest's raw
// sync to its next tick, and another guest writes one only as committed, at that
// tick, so a late owner's value lands on one tick everywhere.
func TestAnOwnerSyncIsWrittenAtTheCommittedTick(t *testing.T) {
	t.Parallel()
	authority := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	authority.scheduleCursorState(2, stateBatch(t, 2, 1, 0, false))
	if len(authority.states) != 1 || authority.states[0].applyTick != 101 {
		t.Fatalf("the authority scheduled %+v, want one sync at its next tick 101", authority.states)
	}

	port := &linkedPort{peers: []uint32{1, 2}}
	guest := sessionSystem(t, 3, 100, port)
	guest.Carry(2)
	guest.scheduleCursorState(2, stateBatch(t, 2, 1, 0, false))
	if len(guest.states) != 0 || !slices.Equal(sentTo(port), []uint32{1}) {
		t.Fatalf("a guest scheduled a raw sync, %+v, and sent it to %v, want none and the authority", guest.states, sentTo(port))
	}
	guest.scheduleCursorState(1, stateBatch(t, 2, 1, 104, true))
	if len(guest.states) != 1 || guest.states[0].applyTick != 104 {
		t.Fatalf("the guest scheduled %+v, want the committed sync at 104", guest.states)
	}
}

// TestASyncIsItsSlotsOwners: a sync is taken for a slot its source's cursor or nobody's
// stands in, or one the source's scheduled arrival is into, whoever stands there yet, as
// a guest behind its session reads them; at the authority, a relay and a guest alike.
// Another's is dropped and counted ahead of the slot's sequence, so the owner's next lands.
func TestASyncIsItsSlotsOwners(t *testing.T) {
	t.Parallel()
	const owner, other = 4, 5
	for name, tc := range map[string]struct {
		local     uint32
		peers     []uint32
		committed bool // as a guest hears it, on its authority's link, or raw on its source's
	}{
		"at the authority": {1, []uint32{owner, other}, false},
		"at a relay":       {2, []uint32{1, owner, other}, false},
		"at a guest":       {3, []uint32{1}, true},
	} {
		port := &linkedPort{peers: tc.peers}
		s := sessionSystem(t, tc.local, 100, port)
		s.world.Resources.Network.Relaying = func() bool { return true }
		arrives := func(slot uint8) func() {
			return func() {
				s.schedule(event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession, Domain: core.DomainPlayer,
					Payload: &event.ParticipantJoinedPayload{Participant: other, Slot: slot}})
				s.scheduled[len(s.scheduled)-1].source = 1
			}
		}
		claims := int64(0)
		for _, step := range []struct {
			name   string
			given  func()
			source uint32
			seq    uint64
			taken  bool
		}{
			{name: "one for a slot nobody stands in", source: other, seq: 1, taken: true},
			{name: "another's than the owner's", given: func() { spawnRemoteCursor(t, s.world, 1, 10, 10, owner) }, source: other, seq: 9},
			{name: "the owner's after it", source: owner, seq: 2, taken: true},
			{name: "one whose source arrives in another slot", given: arrives(2), source: other, seq: 9},
			{name: "one whose source arrives in that slot", given: arrives(1), source: other, seq: 3, taken: true},
		} {
			if step.given != nil {
				step.given()
			}
			on := step.source
			if tc.committed {
				on = 1
			}
			before := len(s.states) + len(port.sent)
			s.scheduleCursorState(on, stateBatch(t, step.source, step.seq, 101, tc.committed))
			if !step.taken {
				claims++
			}
			if taken := len(s.states)+len(port.sent) > before; taken != step.taken || s.statForged.Load() != claims {
				t.Fatalf("%s, %s: taken %t with %d claims counted, want %t with %d", name, step.name, taken, s.statForged.Load(), step.taken, claims)
			}
		}
	}
}

// TestSyncsWaitInsideTheApplyWindowAFewASlot: a committed sync waits for a tick inside the
// window an epoch's frames are held to, and at most NetworkStatesPerSlot wait for a slot.
// One past either is dropped and counted ahead of its slot's sequence and costs no other
// slot its share; once those waiting are written there is room again.
func TestSyncsWaitInsideTheApplyWindowAFewASlot(t *testing.T) {
	t.Parallel()
	const few, horizon = parameter.NetworkStatesPerSlot, 100 + parameter.NetworkApplyWindowTicks
	s := sessionSystem(t, 3, 100, &linkedPort{peers: []uint32{1}})
	took := func(slot uint8, seq, at uint64) bool {
		t.Helper()
		body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 4, Committed: true,
			Frames: []event.ScheduledWireFrame{{Frame: stateFrame(syncFor(7, slot, seq, 40)), ApplyTick: at}}})
		if err != nil {
			t.Fatal(err)
		}
		before := len(s.states)
		s.scheduleCursorState(1, body)
		return len(s.states) > before
	}
	if took(1, 9, horizon+1) || s.statRefusedTick.Load() != 1 {
		t.Fatalf("a sync for a tick past the window was taken, or not counted (%d)", s.statRefusedTick.Load())
	}
	if !took(1, 1, horizon) {
		t.Fatal("a sync at the window's last tick was refused, after one past it")
	}
	for seq := uint64(2); seq <= few; seq++ {
		if !took(1, seq, 101) {
			t.Fatalf("sync %d of the %d a slot may have waiting was refused", seq, few)
		}
	}
	if took(1, few+1, 101) || s.statScheduleFull.Load() != 1 {
		t.Fatalf("a sync past its slot's %d was taken, or not counted (%d)", few, s.statScheduleFull.Load())
	}
	if !took(2, 1, 101) {
		t.Fatal("a slot's syncs filled another slot's share")
	}
	if s.writeDueStates(101); !took(1, few+1, 102) {
		t.Fatal("a sync refused while its slot was full was refused again once those waiting were written")
	}
}

// TestADepartedIdentityLeavesNoFence: an identity is handed out again and its next
// holder's sequence starts at one, so nothing of the departed holder may keep its fence
// up, a crossing it had committed for a tick after its departure and the last capture's
// among it, one read ahead of that departure and installed since the next holder's arrival
// too, nor its link a place behind this run, though its cursor was gone already.
func TestADepartedIdentityLeavesNoFence(t *testing.T) {
	t.Parallel()
	event.EnsureRegistry()
	s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	s.scheduleCrossings(2, rawBatch(t, 2, 99, 101, 108))
	s.applyDue(101)
	if got := s.AppliedCrossingFences().Seq(2); got != 1 {
		t.Fatalf("fence for participant 2 = %d after its first crossing, want 1", got)
	}

	s.removeParticipant(&event.ParticipantDepartedPayload{Participant: 2, Slot: 5})
	s.applyDue(108)
	if got := s.AppliedCrossingFences().Seq(2); got != 0 {
		t.Fatalf("fence for participant 2 = %d after it departed, want none", got)
	}

	guest := sessionSystem(t, 3, 100, &linkedPort{peers: []uint32{1, 2}})
	guest.Carry(2)
	guest.AdoptSnapshot(100, 1, link.CrossingFences{{Source: 2, Seq: 57}})
	guest.removeParticipant(&event.ParticipantDepartedPayload{Participant: 2, Slot: 5})
	guest.scheduleCrossings(1, numbered(t, 2, 103, 104, 105, event.EventGoldJumpRequest, 1))
	if behind := guest.Downstream(); len(guest.scheduled) != 1 || len(behind) != 0 {
		t.Fatalf("the next holder's first crossing is scheduled %d times and %v are behind this run, want once and nobody", len(guest.scheduled), behind)
	}

	last := link.CrossingFences{{Source: 2, Seq: 57}} // of a capture read ahead of the departure, or of the arrival
	for _, behind := range []bool{false, true} {
		guest.scheduled, guest.applied = nil, nil
		guest.removeParticipant(&event.ParticipantDepartedPayload{Participant: 2, Slot: 5})
		if !behind {
			guest.AdoptSnapshot(101, 1, last)
		}
		guest.addParticipant(&event.ParticipantJoinedPayload{Participant: 2, Slot: 5})
		guest.scheduleCrossings(1, numbered(t, 2, 102, 103, 101, event.EventGoldJumpRequest, 1))
		guest.applyDue(101)
		if behind {
			guest.AdoptSnapshot(100, 1, last)
		}
		guest.scheduleCrossings(1, numbered(t, 2, 103, 104, 105, event.EventGoldJumpRequest, 2))
		fed, _, _, _ := guest.RetainedAfter(100, last, 0)
		if len(guest.scheduled) != 1 || len(fed) != 1 {
			t.Fatalf("such a capture installed behind the arrival %t, the next holder's second crossing is scheduled %d times and %d that applied are fed a projection of one, want one and its first",
				behind, len(guest.scheduled), len(fed))
		}
	}
}

// TestARunGivenItsPlaceBackKeepsItsFenceWhole: the run whose own departure applies, its
// arrival behind it, plays on in its sequence, so what the departure drops of its schedule
// closes its place in the local fence, or every later crossing waits behind it. One that
// superseded the run before it closes nothing by that run's, which counted its own.
func TestARunGivenItsPlaceBackKeepsItsFenceWhole(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1}}
	s := sessionSystem(t, 2, 100, port)
	s.refreshLink(port)
	cross := func() {
		if !s.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer}) {
			t.Fatal("the barrier did not take an own crossing")
		}
	}
	cross()
	s.flushCrossings(port, 100, true)
	s.scheduleCrossings(1, numbered(t, 2, s.scheduled[0].produced, 101, 0, 0))
	s.removeParticipant(&event.ParticipantDepartedPayload{Participant: 2, Slot: 5})
	cross()
	s.CrossingApplied(2)
	if got := s.AppliedCrossingFences().Seq(2); got != 2 {
		t.Fatalf("the local fence is %d once the crossing past its departure applied, want 2", got)
	}

	back := sessionSystem(t, 2, 100, port)
	back.world.RunSafe(func() { back.world.Supersede(true) })
	back.scheduled = append(back.scheduled, barrierArtifact{frame: event.WireFrame{Event: event.EventGoldJumpRequest, Seq: 1}, source: 2})
	if back.ForgetSuperseded(); len(back.scheduled) != 0 || back.appliedCrossSeq != 0 {
		t.Fatalf("a run superseding another holds %d of its crossings and stands at its sequence %d, want neither", len(back.scheduled), back.appliedCrossSeq)
	}
}

// returning is one way a run comes back round a crossing it makes: apart ticks from its
// departure to its arrival, latency ticks each way to its authority.
type returning struct {
	at             uint64 // the tick the run crosses in
	settled        bool   // once that tick's roster changes have applied, not as it opens
	apart, latency uint64
	first          int  // which opens a tick first where neither waits: the authority, or the run
	replaces       bool // the run took the place back from another, which had crossed 57
	cut            bool // it hears its arrival and nothing of its departure
	older          bool // a capture read ahead of the return is installed behind the crossing
}

// comesBack plays r, the departure due at tick 105, and returns how often the crossing
// applied at the authority and on the run, how often a projection of what the authority
// then holds is fed it again, there or on a third run, and the run's barrier.
func comesBack(t *testing.T, r returning) (applied [2]int, fed int, run *NetworkSystem) {
	t.Helper()
	const start, crossed, old = 100, 104, 57
	type frame struct {
		at   uint64
		to   int
		body []byte
	}
	var wire []frame
	ports := [2]*linkedPort{{peers: []uint32{2}}, {peers: []uint32{1}}}
	var sides [2]*NetworkSystem
	for i := range sides {
		s := sessionSystem(t, uint32(i+1), start, ports[i])
		spawnRemoteCursor(t, s.world, 5, 10, 10, 2)
		s.world.RunSafe(func() {
			s.world.RebindCursorRoster(s.world.CaptureCursorControl())
			s.world.Supersede(r.replaces && i == 1)
		})
		if r.replaces {
			for n := range uint64(old) {
				s.seqs[2].admit(n+1, parameter.NetworkSequenceWindow)
			}
			s.noteAppliedFrom(2, old)
		}
		sides[i] = s
	}
	authority, run := sides[0], sides[1]
	authority.world.Resources.Network.BarrierDelayTicks = parameter.NetworkBarrierMinDelayTicks
	run.world.Resources.Network.BarrierDelayTicks = max(3, 2*r.latency+1)
	for i, s := range sides {
		s.AdoptSnapshot(start, 1, s.AppliedCrossingFences())
		s.refreshLink(ports[i])
	}
	before := authority.AppliedCrossingFences()
	cross := func() { run.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer}) }
	open := func(i int, tick, now uint64) {
		s := sides[i]
		wire = slices.DeleteFunc(wire, func(f frame) bool {
			if f.to != i || f.at > now {
				return false
			}
			s.scheduleCrossings(uint32(2-i), f.body)
			return true
		})
		s.applyDue(tick)
		due := slices.Clone(s.world.Resources.Event.Queue.Consume())
		if i == 1 && tick == r.at && !r.settled {
			cross()
		}
		change := func(at uint64, ev event.EventType, payload any) {
			if i == 0 && tick == at {
				s.schedule(event.GameEvent{Type: ev, Origin: event.OriginSession, Domain: core.DomainPlayer, Payload: payload})
			}
		}
		change(crossed, event.EventParticipantDeparted, &event.ParticipantDepartedPayload{Participant: 2, Slot: 5})
		change(crossed+r.apart, event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: 2, Slot: 5})
		for _, ev := range due {
			if s.HandleEvent(ev); ev.Type == event.EventGoldJumpRequest {
				applied[i]++
			}
			s.CrossingApplied(ev.CrossingSeq)
		}
		if i == 1 && tick == r.at && r.settled {
			if cross(); r.older {
				s.AdoptSnapshot(crossed, 1, before)
			}
		}
		s.world.Resources.Event.Queue.Consume()
		s.world.Resources.Game.State.SetGameTicks(tick)
		s.world.Resources.Event.Queue.RebaseStamp(0, tick)
		s.flushCrossings(ports[i], tick, true)
		if !r.cut || i == 1 || tick < crossed || tick >= crossed+r.apart {
			for _, f := range ports[i].sent {
				wire = append(wire, frame{at: now + r.latency, to: 1 - i, body: f.body})
			}
		}
		ports[i].sent = nil
	}
	for now := uint64(start + 1); now <= crossed+r.apart+40; now++ {
		for _, i := range [2]int{r.first, 1 - r.first} {
			if tick := now - uint64(i)*r.latency; tick > start { // the run paced to hear each epoch on its tick
				open(i, tick, now)
			}
		}
	}
	fences := authority.AppliedCrossingFences()
	own, _, _ := run.LocalReplaySuffix(fences.Seq(2))
	elsewhere, _, _, _ := authority.RetainedAfter(authority.localTick(), fences, 0) // as any third run retains it
	return applied, len(own) + len(elsewhere), run
}

// TestACrossingAroundAReturnAppliesOnce: every instance forgets an identity's sequence as
// its departure applies and as its arrival does, with crossings of the returning run's in
// flight. Whenever it makes one, it applies on that run as often as at its authority, once
// from its return on, and none is fed again to a projection of a later capture.
func TestACrossingAroundAReturnAppliesOnce(t *testing.T) {
	t.Parallel()
	const departs = 105
	check := func(r returning) {
		applied, fed, run := comesBack(t, r)
		back := departs + r.apart
		due := r.at > departs && !r.replaces || r.at > back || r.at == back && r.settled
		if applied[0] != applied[1] || applied[0] > 1 || due && applied[0] != 1 || fed != 0 {
			t.Errorf("%+v: applied %d time(s) at the authority and %d on the run, and fed %d time(s) again; want once in each at most, once from its return on, and none",
				r, applied[0], applied[1], fed)
		}
		if run.appliedCrossSeq != run.crossSeq {
			t.Errorf("%+v: the run's own fence stands at %d of %d", r, run.appliedCrossSeq, run.crossSeq)
		}
	}
	for _, apart := range []uint64{0, 4} {
		for _, latency := range []uint64{0, 3} {
			for at := uint64(departs - 4); at <= departs+apart+3; at++ {
				for i := range 8 {
					r := returning{at: at, settled: i&1 != 0, apart: apart, latency: latency, first: i >> 1 & 1, replaces: i&4 != 0}
					if check(r); apart > 0 && !r.replaces && at == departs-4 {
						r.cut = true // what it crossed had applied by then
						check(r)
					}
				}
			}
		}
	}
	check(returning{at: departs, settled: true, replaces: true, older: true})
}

// TestAWorldPastAReturnLetsGoOfWhatItHolds: a world installed at or past a participant's
// return holds what that one had crossed and names no fence for it, so nothing retained of
// it is fed to the next projection, on its own run or another, whether the frames of its
// departure and arrival came ahead of the world or behind it.
func TestAWorldPastAReturnLetsGoOfWhatItHolds(t *testing.T) {
	t.Parallel()
	whole := returnOf(t, 110, 121)
	alone := committedOf(t, 1, 120, 121, event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession, Domain: core.DomainPlayer,
		Payload: &event.ParticipantJoinedPayload{Participant: 2, Slot: 5}})
	for what, c := range map[string]struct {
		local  uint32
		roster []byte
	}{"its own run": {2, whole}, "its own run, which its departure never reached": {2, alone}, "another": {3, whole}} {
		for _, late := range []bool{false, true} {
			local, roster := c.local, c.roster
			port := &linkedPort{peers: []uint32{1}}
			s := sessionSystem(t, local, 99, port)
			spawnRemoteCursor(t, s.world, 5, 10, 10, 2)
			s.refreshLink(port)
			if local == 2 {
				s.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer})
			} else {
				s.scheduleCrossings(1, committedOf(t, 2, 100, 102, event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer}))
			}
			s.applyDue(103)
			for _, ev := range s.world.Resources.Event.Queue.Consume() {
				s.CrossingApplied(ev.CrossingSeq)
			}
			s.world.Resources.Game.State.SetGameTicks(103)
			s.flushCrossings(port, 103, true)
			if !late {
				s.scheduleCrossings(1, roster)
			}
			s.world.Resources.Game.State.SetGameTicks(130)
			s.lostSeq = uint64(3 - local) // its own oldest aged out while it was away
			if s.AdoptSnapshot(130, 1, nil); late {
				s.scheduleCrossings(1, roster)
			}
			own, _, whole := s.LocalReplaySuffix(0)
			others, _, _, _ := s.RetainedAfter(130, nil, 0)
			if len(own)+len(others) != 0 || !whole {
				t.Errorf("%s, the frames late %t: %d own crossings and %d of others' are fed again, its suffix usable %t; want none of either, and a usable one",
					what, late, len(own), len(others), whole)
			}
		}
	}
}

// returnOf is participant 2's departure and arrival as the authority crossed them.
func returnOf(t *testing.T, departs, arrives uint64) []byte {
	t.Helper()
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 1, ProducedTick: departs - 1, Committed: true, Frames: []event.ScheduledWireFrame{
		{ApplyTick: departs, Frame: mustFrame(t, event.GameEvent{Type: event.EventParticipantDeparted, Origin: event.OriginSession, Domain: core.DomainPlayer,
			Payload: &event.ParticipantDepartedPayload{Participant: 2, Slot: 5}}, 1)},
		{ApplyTick: arrives, Frame: mustFrame(t, event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession, Domain: core.DomainPlayer,
			Payload: &event.ParticipantJoinedPayload{Participant: 2, Slot: 5}}, 2)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestASlotsSyncsStartOverWithTheRunAWorldIsPast: a guest that takes a world past a player's
// departure and return, their frames ahead of it or behind, takes the owner syncs of the run
// that came back, which count from one, and passes them down, and writes none of the last
// run's that waited here over that world.
func TestASlotsSyncsStartOverWithTheRunAWorldIsPast(t *testing.T) {
	t.Parallel()
	for _, behind := range []bool{false, true} {
		port := &linkedPort{peers: []uint32{1, 5}}
		s := sessionSystem(t, 3, 100, port)
		s.Carry(5)
		cursor := spawnRemoteCursor(t, s.world, 5, 10, 10, 2)
		s.AdoptSnapshot(100, 1, nil)
		sync := func(seq, at uint64, energy int64) {
			body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 2, Committed: true,
				Frames: []event.ScheduledWireFrame{{Frame: stateFrame(syncFor(cursor, 5, seq, energy)), ApplyTick: at}}})
			if err != nil {
				t.Fatal(err)
			}
			s.scheduleCursorState(1, body)
		}
		holds := func(tick uint64, want int64) {
			t.Helper()
			s.applyDue(tick)
			for _, ev := range slices.Clone(s.world.Resources.Event.Queue.Consume()) {
				s.HandleEvent(ev)
			}
			s.world.Resources.Game.State.SetGameTicks(tick)
			if c, _ := s.world.Components.Energy.GetComponent(cursor); c.Current != want {
				t.Fatalf("the frames behind the world %t, at tick %d the cursor holds %d energy, want %d", behind, tick, c.Current, want)
			}
		}
		sync(50, 101, 40)
		holds(101, 40)
		sync(51, 105, 41)
		if !behind {
			s.scheduleCrossings(1, returnOf(t, 110, 120))
		}
		s.world.Resources.Game.State.SetGameTicks(130)
		s.world.Components.Energy.SetComponent(cursor, component.EnergyComponent{Current: 7}) // as the world installed has it
		s.AdoptSnapshot(130, 1, nil)
		if behind {
			s.scheduleCrossings(1, returnOf(t, 110, 120))
		}
		holds(131, 7)
		port.sent = nil
		sync(1, 132, 63)
		holds(132, 63)
		if len(port.sent) != 1 {
			t.Fatalf("the frames behind the world %t, %d of the new run's syncs went down, want one", behind, len(port.sent))
		}
	}
}

// numbered is one committed epoch of source's: the epoch it numbered it, the tick its
// authority committed it for, and a crossing a sequence, each due at apply.
func numbered(t *testing.T, source uint32, produced, committed, apply uint64, et event.EventType, seqs ...uint64) []byte {
	t.Helper()
	batch := event.WireBatch{Term: 1, Authority: 1, Source: source, ProducedTick: produced, Committed: true, Age: int64(committed) - int64(produced)}
	for _, seq := range seqs {
		batch.Frames = append(batch.Frames, event.ScheduledWireFrame{ApplyTick: apply,
			Frame: event.WireFrame{Event: et, Domain: core.DomainPlayer, Seq: seq, Payload: []byte("x")}})
	}
	body, err := event.EncodeWireBatch(batch)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestARosterChangeKeepsTheSameWhereItAppliesAndWhereAWorldIsPastIt: a participant's departures
// and arrivals leave waiting, retained and still to be taken of its crossings, and of its
// seat's, the same on an instance they apply on, at their ticks or late, and on one a world
// carries past them, their frames ahead of it or behind: a departure drops what they had
// committed by its tick, told since or not, and an arrival starts over the windows of one gone.
func TestARosterChangeKeepsTheSameWhereItAppliesAndWhereAWorldIsPastIt(t *testing.T) {
	t.Parallel()
	const guest, seat, nobody, world, due = 2, 6, 9, 130, 140
	const applied, overdue, ahead, behind, all = "applied here", "applied here late", "its frames ahead of the world", "its frames behind it", "its crossings' too, as one link brings them"
	const jump, land = event.EventGoldJumpRequest, event.EventSpeciesLandRequest
	type change struct {
		at                 uint64
		arrives, dismissed bool
		who, by            uint32 // the participant, and the authority, unless named
		anew               bool   // its seat's identity, into a place that is nobody's seat
	}
	type epoch struct {
		who                 uint32
		produced, committed uint64
		et                  event.EventType
		seq                 uint64
		due                 uint64 // past the world unless named
	}
	type crossing struct {
		who uint32
		et  event.EventType
		seq uint64
	}
	held := []epoch{{seat, 104, 105, jump, 2, 0}, {seat, 114, 115, jump, 9, 0}} // round its holder's departure
	for name, tc := range map[string]struct {
		away, absent bool   // the participant waits as a Wraith in the first world this instance has, or has no cursor
		here         uint64 // the tick it ran to ahead of the world installed, its first past that one unless named
		changes      []change
		epochs, then []epoch // committed by the world's tick, and what comes once it is installed
		taken        int     // how many of those are new here, and passed down
		want         []crossing
		stand        []uint32 // whose fence and retained crossings stand
	}{
		"a departure": {
			changes: []change{{at: 110}},
			epochs:  []epoch{{guest, 104, 110, jump, 2, 0}, {guest, 105, 110, land, 3, 0}, {guest, 114, 111, jump, 9, 0}},
			then: []epoch{{guest, 104, 131, jump, 2, 0}, {guest, 125, 131, jump, 2, 0}, {guest, 126, 131, jump, 9, 0}, // resent at a handoff
				{guest, 106, 110, jump, 4, 0}}, // committed as it left, and told since
			taken: 3, want: []crossing{{guest, land, 3}, {guest, jump, 9}, {guest, jump, 2}},
		},
		"a return": {
			changes: []change{{at: 110}, {at: 120, arrives: true}, {at: 125, arrives: true}}, // the last of one that stands again
			epochs: []epoch{{guest, 124, 110, jump, 1, 0}, {guest, 125, 110, land, 2, 0},
				{guest, 117, 118, jump, 8, 120}, // heard again ahead of its arrival, and applied by it
				{guest, 118, 119, jump, 9, 0},
				{guest, 126, 121, jump, 3, 0}}, // under a number the last run left free
			then: []epoch{{guest, 126, 121, jump, 3, 0}, // by a second path
				{guest, 127, 131, jump, 3, 0}, {guest, 124, 131, jump, 1, 0}, {guest, 125, 131, jump, 2, 0}},
			taken: 3, want: []crossing{{guest, land, 2}, {guest, jump, 9}, {guest, jump, 3}, {guest, jump, 1}, {guest, jump, 2}},
		},
		"a return whose departure applied": {
			here: 111, changes: []change{{at: 110}, {at: 120, arrives: true}},
			epochs: []epoch{{guest, 124, 110, jump, 2, 0}, {guest, 117, 118, jump, 8, 119}, {guest, 118, 119, jump, 9, 0}},
			then:   []epoch{{guest, 124, 131, jump, 1, 0}},
			taken:  1, want: []crossing{{guest, jump, 9}, {guest, jump, 1}},
		},
		"two returns": {
			changes: []change{{at: 105}, {at: 110, arrives: true}, {at: 115}, {at: 120, arrives: true}},
			epochs:  []epoch{{guest, 102, 104, jump, 2, 0}, {guest, 124, 112, jump, 3, 0}, {guest, 116, 118, jump, 9, 0}},
			then:    []epoch{{guest, 124, 131, jump, 3, 0}},
			taken:   1, want: []crossing{{guest, jump, 9}, {guest, jump, 3}},
		},
		"an arrival into its Wraith's place": {
			away: true, changes: []change{{at: 120, arrives: true}},
			epochs: []epoch{{guest, 124, 115, jump, 9, 0}},
			then:   []epoch{{guest, 124, 131, jump, 2, 0}},
			taken:  1, want: []crossing{{guest, jump, 9}, {guest, jump, 2}}, stand: []uint32{seat},
		},
		"an arrival into a new place": {
			absent: true, changes: []change{{at: 120, arrives: true}},
			epochs: []epoch{{guest, 124, 115, jump, 9, 0}}, // the last holder's, whose departure never came
			then:   []epoch{{guest, 124, 131, jump, 2, 0}},
			taken:  1, want: []crossing{{guest, jump, 9}, {guest, jump, 2}}, stand: []uint32{seat},
		},
		"an arrival of one that stood, crossed again after a reset": {
			changes: []change{{at: 120, arrives: true}},
			epochs:  []epoch{{guest, 114, 115, jump, 9, 0}},
			then:    []epoch{{guest, 114, 115, jump, 9, 0}, {guest, 125, 131, jump, 9, 0}},
			taken:   1, want: []crossing{{guest, jump, 9}}, stand: []uint32{guest, seat},
		},
		"a holder's departure": {changes: []change{{at: 110}}, epochs: held, want: []crossing{{seat, jump, 9}}},
		"a holder's dismissal": {changes: []change{{at: 110, dismissed: true}}, epochs: held, want: []crossing{{seat, jump, 9}}},
		"the dismissal of a seat's holder, the seat come in since": {
			changes: []change{{at: 103, arrives: true, who: seat}, {at: 110, dismissed: true}}, epochs: held, want: []crossing{{seat, jump, 9}}},
		"the dismissal of a seat's holder, the seat come in here": {
			here: 104, changes: []change{{at: 103, arrives: true, who: seat}, {at: 110, dismissed: true}}, epochs: held, want: []crossing{{seat, jump, 9}}},
		"a dismissal, the identity of a seat it took another's since": {
			changes: []change{{at: 110, dismissed: true}, {at: 120, arrives: true, who: seat, anew: true}},
			epochs:  []epoch{{seat, 124, 105, jump, 2, 0}},
			then:    []epoch{{seat, 124, 131, jump, 1, 0}, {seat, 125, 131, jump, 2, 0}},
			taken:   2, want: []crossing{{seat, jump, 1}, {seat, jump, 2}},
		},
		"a departure another crossed": {changes: []change{{at: 110, by: 4}}, epochs: held,
			want: []crossing{{seat, jump, 2}, {seat, jump, 9}}, stand: []uint32{guest, seat}},
		"a departure of nobody": {changes: []change{{at: 110, who: nobody}}, epochs: held,
			want: []crossing{{seat, jump, 2}, {seat, jump, 9}}, stand: []uint32{guest, seat}},
	} {
		for _, how := range []string{applied, overdue, ahead, behind, all} {
			port := &linkedPort{peers: []uint32{1, 5}}
			s := sessionSystem(t, 3, 99, port)
			s.Carry(5)
			cursors := []core.Entity{spawnRemoteCursor(t, s.world, 5, 10, 10, guest), spawnRemoteCursor(t, s.world, 6, 12, 10, seat)}
			seats := func() {
				c, _ := s.world.Components.Cursor.GetPtr(cursors[1])
				c.Holder = guest
			}
			if tc.changes[0].who != seat {
				seats()
			}
			if tc.away {
				s.world.Components.Wraith.SetComponent(cursors[0], component.WraithComponent{})
			}
			if tc.absent {
				s.world.Resources.Player.Unbind(5)
				s.world.DestroyEntity(cursors[0])
			}
			s.AdoptSnapshot(99, 1, nil)
			seats()
			take := func(e epoch) {
				s.scheduleCrossings(1, numbered(t, e.who, e.produced, e.committed, cmp.Or(e.due, due), e.et, e.seq))
			}
			cross := func(i int) {
				c := tc.changes[i]
				gone := &event.ParticipantDepartedPayload{Participant: guest, Slot: 5, Dismissed: c.dismissed}
				if c.who == nobody {
					gone.Participant = 0
				}
				ev := event.GameEvent{Type: event.EventParticipantDeparted, Origin: event.OriginSession, Domain: core.DomainPlayer, Payload: gone}
				if c.arrives {
					ev.Type, ev.Payload = event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: guest, Slot: 5}
					if c.who == seat {
						p := &event.ParticipantJoinedPayload{Participant: seat, Slot: 6, Holder: guest}
						if c.anew {
							p.Holder = 0
						}
						ev.Payload = p
					}
				}
				body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: max(c.by, 1), ProducedTick: 90 + uint64(i), Committed: true,
					Frames: []event.ScheduledWireFrame{{ApplyTick: c.at, Frame: mustFrame(t, ev, uint64(i+1))}}})
				if err != nil {
					t.Fatal(err)
				}
				s.scheduleCrossings(1, body)
			}
			ticks := func(tick uint64) {
				s.applyDue(tick)
				for _, ev := range slices.Clone(s.world.Resources.Event.Queue.Consume()) {
					s.HandleEvent(ev)
				}
				s.world.Resources.Event.Queue.Consume()
				s.world.Resources.Game.State.SetGameTicks(tick)
			}
			for _, who := range []uint32{guest, seat} {
				s.scheduleCrossings(1, committedOf(t, who, 99, 100, event.GameEvent{Type: jump, Domain: core.DomainPlayer}))
			}
			ticks(100)
			late := func(i int) bool { return how != applied && how != ahead && tc.changes[i].at > tc.here }
			for i := len(tc.changes) - 1; i >= 0; i-- { // the last first, as two paths may bring them
				if !late(i) {
					cross(i)
				}
			}
			for at, n := uint64(101), 0; at <= world; at++ {
				for ; n < len(tc.epochs) && tc.epochs[n].committed == at; n++ {
					if how != all || at <= tc.here {
						take(tc.epochs[n])
					}
				}
				if how == overdue && at == world {
					for i := range tc.changes {
						if late(i) {
							cross(i)
						}
					}
				}
				if how == applied || how == overdue || at <= tc.here {
					ticks(at)
				}
			}
			if how != applied && how != overdue {
				last := tc.changes[len(tc.changes)-1]
				for i, e := range cursors {
					if last.dismissed || last.anew && i == 0 {
						s.world.Components.Cursor.RemoveEntity(e)
					}
				}
				if last.anew {
					c, _ := s.world.Components.Cursor.GetPtr(cursors[1])
					c.Holder = 0
				}
				s.world.Resources.Game.State.SetGameTicks(world)
				s.AdoptSnapshot(world, 1, nil)
			}
			n := 0
			for i, c := range tc.changes {
				for ; how == all && n < len(tc.epochs) && tc.epochs[n].committed <= c.at-parameter.NetworkBarrierDelayTicks; n++ {
					if tc.epochs[n].committed > tc.here {
						take(tc.epochs[n]) // committed ahead of the change's own crossing
					}
				}
				if how != overdue && late(i) {
					cross(i)
				}
			}
			for ; how == all && n < len(tc.epochs); n++ {
				if tc.epochs[n].committed > tc.here {
					take(tc.epochs[n])
				}
			}
			port.sent = nil
			for _, e := range tc.then {
				take(e)
			}

			var got []crossing
			bytes := 0
			for _, a := range s.scheduled {
				got = append(got, crossing{a.source, a.frame.Event, a.frame.Seq})
				bytes += frameBytes(a.frame)
			}
			if !slices.Equal(got, tc.want) || len(port.sent) != tc.taken {
				t.Errorf("%s, %s: %v wait to apply, %d epochs of the last %d taken; want %v, and %d", name, how, got, len(port.sent), len(tc.then), tc.want, tc.taken)
			}
			if s.scheduledBytes != bytes {
				t.Errorf("%s, %s: the schedule counts %d bytes of %d", name, how, s.scheduledBytes, bytes)
			}
			var fenced []uint32
			for _, f := range s.AppliedCrossingFences() {
				fenced = append(fenced, uint32(f.Source))
			}
			if _, retained, _, _ := s.RetainedAfter(world, nil, 0); !slices.Equal(retained, tc.stand) || !slices.Equal(fenced, tc.stand) {
				t.Errorf("%s, %s: a fence stands for %v and a crossing is retained of %v, want both of %v", name, how, fenced, retained, tc.stand)
			}
		}
	}

	host := sessionSystem(t, 1, world, &linkedPort{peers: []uint32{guest}}) // passed the two ahead of its term
	host.places[guest] = placeRecord{left: 110, back: 120}
	if host.scheduleCrossings(guest, rawBatch(t, guest, 105, 106)); len(host.scheduled) != 1 {
		t.Error("an authority held a crossing to changes ahead of the tick it commits it for")
	}
	after := sessionSystem(t, 3, world, &linkedPort{peers: []uint32{1}})
	after.places[guest] = placeRecord{left: world, back: world}
	after.ResendUncommitted() // at a handoff, to a host that may stand behind those ticks
	if after.scheduleCrossings(1, numbered(t, guest, world-4, world-3, due, jump, 9)); len(after.scheduled) != 1 {
		t.Error("a crossing the next host committed was held to changes the last one crossed")
	}
}

// TestAProjectionKeepsWhatItsRunAppliedPastADeparture: a projection is fed what its run
// applied since the capture alone, so the departure among it drops none of the rest: a crossing
// of that participant's committed since, which applied on the run, applies there too.
func TestAProjectionKeepsWhatItsRunAppliedPastADeparture(t *testing.T) {
	t.Parallel()
	const captured, departs, due = 105, 110, 112
	jumps := func(s *NetworkSystem) (n int) {
		for tick := uint64(captured + 1); tick <= due; tick++ {
			s.applyDue(tick)
			for _, ev := range slices.Clone(s.world.Resources.Event.Queue.Consume()) {
				if s.HandleEvent(ev); ev.Type == event.EventGoldJumpRequest {
					n++
				}
			}
			s.world.Resources.Event.Queue.Consume()
			s.world.Resources.Game.State.SetGameTicks(tick)
		}
		return n
	}
	live, projected := sessionSystem(t, 3, captured, &linkedPort{peers: []uint32{1}}), sessionSystem(t, 0, captured, &linkedPort{})
	for _, s := range []*NetworkSystem{live, projected} {
		spawnRemoteCursor(t, s.world, 5, 10, 10, 2)
	}
	live.scheduleCrossings(1, committedOf(t, 1, departs-1, departs, event.GameEvent{Type: event.EventParticipantDeparted, Origin: event.OriginSession, Domain: core.DomainPlayer,
		Payload: &event.ParticipantDepartedPayload{Participant: 2, Slot: 5}}))
	live.scheduleCrossings(1, numbered(t, 2, departs-2, departs, due, event.EventGoldJumpRequest, 1))
	live.scheduleCrossings(1, numbered(t, 2, departs-1, departs+1, due, event.EventGoldJumpRequest, 2))
	on := jumps(live)
	frames, sources, origins, _ := live.RetainedAfter(captured, nil, 0)
	projected.ScheduleReplay(true, frames, sources, origins)
	if in := jumps(projected); on != 1 || in != 1 {
		t.Errorf("of two crossings round their run's departure %d applied on a third run and %d in its projection, want the one committed since in both", on, in)
	}
}

// TestARunsOwnReturnLetsGoOfWhatCameBefore: of its own crossings scheduled as its departure and
// arrival apply, or as a world past them is installed, a run lets go of what its authority had
// committed by its departure, told since or not, and of nothing else: its fence closes over
// that, no projection is fed it, and its placement settles once, as an install reports it for
// the journal. One that took the place of another numbers on from it.
func TestARunsOwnReturnLetsGoOfWhatCameBefore(t *testing.T) {
	t.Parallel()
	const departs, arrives, world = 110, 120, 130
	const applied, ahead, behind = "applied here", "ahead of the world", "behind it"
	for _, how := range []string{applied, ahead, behind} {
		port := &linkedPort{peers: []uint32{1}}
		s := sessionSystem(t, 2, 100, port)
		e := spawnRemoteCursor(t, s.world, 5, 10, 10, 2)
		s.refreshLink(port)
		s.productionEpoch, s.lastApplyTick = 101, world+1 // each due past the world
		for tick := uint64(101); tick <= 105; tick++ {
			s.world.Resources.Player.Predict(component.PositionComponent{X: int(tick), Y: 1})
			s.Cross(event.GameEvent{Type: event.EventCursorMoveRequest, Domain: core.DomainPlayer, Payload: &event.CursorMoveRequestPayload{Entity: e, X: int(tick), Y: 1}})
			s.world.Resources.Game.State.SetGameTicks(tick)
			if tick < 105 {
				s.flushCrossings(port, tick, true)
			}
		}
		// The first committed as it left, the second as it was heard again, the third since it
		// came back, the fourth on its way and the fifth unsent
		s.scheduleCrossings(1, numbered(t, 2, 101, departs, 0, 0))
		s.scheduleCrossings(1, numbered(t, 2, 102, departs+1, 0, 0))
		s.scheduleCrossings(1, numbered(t, 2, 103, arrives+1, 0, 0))
		inFlight := func() int { return len(s.world.Resources.Player.Prediction().Cells) }
		fed := func() int {
			own, _, _ := s.LocalReplaySuffix(0)
			return len(own)
		}
		if how != applied {
			s.scheduled[2].applyTick = arrives // due by the arrival as made, but too late there for its tick
		}
		if how != behind {
			s.scheduleCrossings(1, returnOf(t, departs, arrives))
		}
		var settled uint64
		if how == applied {
			for _, tick := range []uint64{departs, arrives} {
				s.applyDue(tick)
				for _, ev := range slices.Clone(s.world.Resources.Event.Queue.Consume()) {
					s.HandleEvent(ev)
				}
				if s.world.Resources.Game.State.SetGameTicks(tick); inFlight() != 5 || fed() != 0 {
					t.Errorf("at tick %d a change settled %d placement(s) that no install reports, and a projection is fed %d crossing(s) the departure dropped",
						tick, 5-inFlight(), fed())
				}
			}
			settled = s.AdoptSnapshot(departs-1, 1, nil) // read ahead of both
			s.world.Resources.Game.State.SetGameTicks(world)
		} else {
			s.world.Resources.Game.State.SetGameTicks(world)
			settled = s.AdoptSnapshot(world, 1, nil)
		}
		if how == behind {
			if s.scheduleCrossings(1, returnOf(t, departs, arrives)); inFlight() != 5 {
				t.Errorf("late frames settled %d placement(s) that no install reports", 5-inFlight())
			}
			settled += s.AdoptSnapshot(world, 1, nil)
		}
		if again := s.AdoptSnapshot(world, 1, nil); settled != 1 || again != 0 || inFlight() != 4 {
			t.Errorf("the return %s: %d placement(s) reported settled, then %d, and %d left in flight; want 1, none and 4", how, settled, again, inFlight())
		}
		var kept []uint64
		for _, a := range s.scheduled {
			kept = append(kept, a.frame.Seq)
		}
		if !slices.Equal(kept, []uint64{2, 3, 4, 5}) || len(s.suffix) != 4 || s.appliedCrossSeq != 1 {
			t.Errorf("the return %s: the run's crossings %v wait to apply, %d retained, its fence at %d; want 2 to 5, all four, and 1",
				how, kept, len(s.suffix), s.appliedCrossSeq)
		}
		s.scheduleCrossings(1, numbered(t, 2, 104, departs, 0, 0)) // word that the fourth was committed as it left, too
		if n, owed := len(s.scheduled), s.AdoptSnapshot(world, 1, nil); n != 3 || owed != 1 || fed() != 0 {
			t.Errorf("the return %s: a commit by the departure's tick told since leaves %d waiting, settles %d and feeds a projection %d; want 3, 1 and none", how, n, owed, fed())
		}

		back := sessionSystem(t, 2, 100, port)
		back.world.RunSafe(func() { back.world.Supersede(true) })
		back.refreshLink(port)
		back.scheduleCrossings(1, numbered(t, 2, 99, 101, world+1, event.EventGoldJumpRequest, 57))
		if how != behind {
			back.scheduleCrossings(1, returnOf(t, departs, arrives))
		}
		back.world.Resources.Game.State.SetGameTicks(world)
		if back.AdoptSnapshot(world, 1, nil); how == behind {
			back.scheduleCrossings(1, returnOf(t, departs, arrives))
		}
		back.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer})
		if len(back.scheduled) != 1 || back.scheduled[0].frame.Seq != 58 {
			t.Errorf("the return %s: a run past the one it replaced, which crossed 57, holds %+v, want its own 58 alone", how, back.scheduled)
		}
	}
	for name, ends := range map[string]func(*NetworkSystem){"session": (*NetworkSystem).LeaveSession, "game": (*NetworkSystem).Init} {
		s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
		s.settleOwed, s.places[3] = 1, placeRecord{left: 110, back: 120}
		if ends(s); s.AdoptSnapshot(100, 1, nil) != 0 {
			t.Errorf("a placement of the %s before is reported settled in the next", name)
		}
		if p := s.places[3]; p.left != 0 || p.back != 0 {
			t.Errorf("the next %s holds a participant's crossings to its ticks in the last: %+v", name, p)
		}
	}
}

// committedOf is one crossing of source's as its authority committed it for apply.
func committedOf(t *testing.T, source uint32, produced, apply uint64, ev event.GameEvent) []byte {
	t.Helper()
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: source, ProducedTick: produced, Committed: true,
		Frames: []event.ScheduledWireFrame{{Frame: mustFrame(t, ev, 1), ApplyTick: apply}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestACrossingHeldForAReturnGoesOutAsMadeLater: a returning run's crossing waits for its
// authority to close the tick its place changes at, in no epoch meanwhile, and stands as made
// in the epoch it goes out in: the empty one it was made in, come back committed, answers for
// it neither to the next host nor to another departure. A run that hosts waits for nobody.
func TestACrossingHeldForAReturnGoesOutAsMadeLater(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1, 3}}
	var s *NetworkSystem
	flush := func(tick uint64) []uint64 {
		port.sent = nil
		s.world.Resources.Game.State.SetGameTicks(tick)
		s.flushCrossings(port, tick, true)
		return sentSeqs(t, port)
	}
	held := func() { // crossed in epoch 101, which goes out empty and comes back so, and applied here
		port.peers = []uint32{1, 3}
		s = sessionSystem(t, 2, 100, port)
		s.refreshLink(port)
		flush(100)
		s.placeAt = 103
		s.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer})
		if sent := flush(101); len(sent) != 0 {
			t.Fatalf("a crossing left in epoch 101, ahead of the authority's 103: %v", sent)
		}
		empty, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 2, ProducedTick: 101, Committed: true})
		if err != nil {
			t.Fatal(err)
		}
		s.scheduleCrossings(1, empty)
	}

	held()
	s.world.Resources.Network.Authority.Store(2)
	if sent := flush(102); !slices.Equal(sent, []uint64{1}) {
		t.Errorf("a run that hosts sent %v, want what it held", sent)
	}

	held()
	s.authorityTick = 103
	if sent := flush(102); !slices.Equal(sent, []uint64{1}) {
		t.Errorf("once its authority closed that tick the run sent %v, want what it held", sent)
	}
	s.removeParticipant(&event.ParticipantDepartedPayload{Participant: 2, Slot: 5})
	if len(s.scheduled) != 1 {
		t.Error("another departure dropped a crossing its authority has yet to commit")
	}
	port.peers = []uint32{3}
	s.world.Resources.Network.Authority.Store(3)
	s.ResendUncommitted()
	if sent := flush(103); !slices.Equal(sent, []uint64{1}) {
		t.Errorf("the next host was sent %v, want the crossing the lost one never returned", sent)
	}

	held()
	s.applyDue(110)
	s.retainApplied([]barrierArtifact{{frame: event.WireFrame{Event: event.EventDrainDefeated, Seq: 9}, applyTick: 110, source: 2}})
	s.addParticipant(&event.ParticipantJoinedPayload{Participant: 2, Slot: 5})
	if fed, _, _ := s.LocalReplaySuffix(0); len(fed) != 1 {
		t.Errorf("a crossing applied here and still unsent, which no capture holds, is fed %d times, want once", len(fed))
	}
	if fed, _, _, _ := s.RetainedAfter(109, nil, 0); len(fed) != 1 {
		t.Errorf("a barrier-bound artifact, which a capture holds by its tick alone, is fed to one read before it %d times, want once", len(fed))
	}
}

// TestARunThatComesInStartsItsIdentitysWindowsOver: the last run under an identity may
// have left its epochs, raw or committed, its sequences and its fence ahead of the session,
// where the first of the next, which numbers from one, would read as repeats. An arrival
// starts all four over, into a new place, its own Wraith's, or its own as its departure
// applies in the same tick; one whose cursor stood all along goes on in them.
func TestARunThatComesInStartsItsIdentitysWindowsOver(t *testing.T) {
	t.Parallel()
	const ahead, late = 99 + parameter.NetworkApplyWindowTicks, 100 + parameter.NetworkApplyWindowTicks
	departs := func(t *testing.T, s *NetworkSystem) {
		s.removeParticipant(&event.ParticipantDepartedPayload{Participant: 4, Slot: 3})
	}
	copyOf := func(produced, committed uint64) []byte {
		return numbered(t, 4, produced, committed, 104, event.EventGoldJumpRequest, 2*produced, 2*produced+1)
	}
	for name, tc := range map[string]struct {
		stands bool // its cursor, before anything
		leaves func(*testing.T, *NetworkSystem)
		over   bool
	}{
		"into a new place": {over: true},
		"into its Wraith's": {stands: true, leaves: func(t *testing.T, s *NetworkSystem) {
			departs(t, s)
			s.world.Components.Wraith.SetComponent(s.world.Resources.Player.Slot(3), component.WraithComponent{})
			s.places[4].parted = false // as on a guest that joined since it left
		}, over: true},
		"as its departure applies":         {stands: true, leaves: departs, over: true},
		"where its cursor stood all along": {stands: true},
	} {
		port := &linkedPort{peers: []uint32{1, 3}}
		s := sessionSystem(t, 2, 100, port)
		s.Carry(3)
		s.CarriedOn(4, 3)
		if tc.stands {
			spawnRemoteCursor(t, s.world, 3, 10, 10, 4)
		}
		taken := func(produced, committed uint64) (raw, copied int) {
			port.sent = nil
			s.scheduleCrossings(3, rawBatch(t, 4, produced))
			raw, copied = len(port.sent), scheduledCount(s)
			s.scheduleCrossings(1, copyOf(produced, committed))
			return raw, scheduledCount(s) - copied
		}
		if raw, copied := taken(ahead, 101); raw != 1 || copied != 2 {
			t.Fatalf("%s: the last run's epoch ahead of the session: %d raw passed on and %d crossings scheduled, want 1 and 2", name, raw, copied)
		}
		if tc.leaves != nil {
			tc.leaves(t, s)
		}
		s.scheduleCrossings(1, copyOf(late, 101)) // read a moment after it left, by the arrival's tick
		s.noteAppliedFrom(4, 900)
		s.CarriedOn(4, 3) // as its return's join does
		s.addParticipant(&event.ParticipantJoinedPayload{Participant: 4, Slot: 3})
		s.world.Components.Wraith.RemoveEntity(s.world.Resources.Player.Slot(3))
		raw, copied := taken(101, 102)
		wantRaw, wantCopied, wantFence := 0, 0, uint64(900)
		if tc.over {
			wantRaw, wantCopied, wantFence = 1, 2, 0
		}
		if fence := s.AppliedCrossingFences().Seq(4); raw != wantRaw || copied != wantCopied || fence != wantFence {
			t.Fatalf("an arrival %s: the session's next epoch of its had %d raw passed on and %d crossings scheduled, its fence at %d; want %d, %d and %d",
				name, raw, copied, fence, wantRaw, wantCopied, wantFence)
		}
	}
}

// TestAnArrivalStartsOverFromTheTickItWasDue: what waits of the run an arrival brings,
// committed since the tick that was due at, is admitted again however late it applies here, so
// a second path's copy is not scheduled beside it.
func TestAnArrivalStartsOverFromTheTickItWasDue(t *testing.T) {
	t.Parallel()
	const arrives, due = 120, 140
	for _, late := range []uint64{0, 6} {
		s := sessionSystem(t, 3, arrives+late-1, &linkedPort{peers: []uint32{1}})
		s.world.Components.Wraith.SetComponent(spawnRemoteCursor(t, s.world, 5, 10, 10, 2), component.WraithComponent{})
		s.scheduleCrossings(1, committedOf(t, 1, arrives-1, arrives, event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession, Domain: core.DomainPlayer,
			Payload: &event.ParticipantJoinedPayload{Participant: 2, Slot: 5}}))
		first := numbered(t, 2, arrives+1, arrives+1, due, event.EventGoldJumpRequest, 1)
		s.scheduleCrossings(1, first)
		s.applyDue(arrives + late)
		for _, ev := range s.world.Resources.Event.Queue.Consume() {
			s.HandleEvent(ev)
		}
		if s.scheduleCrossings(1, first); len(s.scheduled) != 1 {
			t.Errorf("an arrival applied %d ticks late leaves %d copies of its run's first crossing to apply, want one", late, len(s.scheduled))
		}
	}
}

// TestALeftSessionAppliesNothingButTheRunsOwn: once this instance has left its
// session, nothing another participant sent applies, barrier-bound or not, nor any
// roster change still scheduled; no source keeps a fence, a sync or a carrier for
// the identity's next holder to trip on. Its own crossings still apply.
func TestALeftSessionAppliesNothingButTheRunsOwn(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	s.scheduleCrossings(1, boundsBatch(t, 1, 99, 101, 1, 0))
	s.scheduleCrossings(1, boundsBatch(t, 1, 100, 108, 1, 0))
	s.applyDue(101)
	if s.AppliedCrossingFences().Seq(1) == 0 {
		t.Fatal("the authority's first crossing raised no fence; the case below proves nothing")
	}
	own := barrierArtifact{frame: event.WireFrame{Event: event.EventGoldJumpRequest, Domain: core.DomainPlayer, Seq: 1}, applyTick: 108, source: 2}
	arrival := own
	arrival.frame.Event, arrival.frame.Seq, arrival.authored = event.EventParticipantJoined, 2, true
	s.mu.Lock()
	s.scheduled = append(s.scheduled, own, arrival)
	s.relay = 1
	s.mu.Unlock()
	s.states = append(s.states, pendingState{applyTick: 108, source: 1, payload: syncFor(0, 1, 1, 40)})
	s.lost[1].crossed = true
	s.CarriedOn(3, 1)
	s.places[3].parted = true

	s.LeaveSession()
	if got := s.AppliedCrossingFences().Seq(1); got != 0 {
		t.Errorf("participant 1 keeps fence %d after this instance left its session", got)
	}
	if len(s.scheduled) != 1 || s.scheduled[0].source != 2 || s.scheduled[0].frame.Seq != 1 {
		t.Errorf("scheduled %+v after leaving; want this instance's own crossing alone", s.scheduled)
	}
	if len(s.states) != 0 || s.relay != 0 || s.lost[1].crossed || s.Carrier(3) != 0 || s.places[3].parted {
		t.Errorf("the left session keeps %d syncs, relay %d, a departure to announce again %t and participant 3 carried on link %d, gone %t",
			len(s.states), s.relay, s.lost[1].crossed, s.Carrier(3), s.places[3].parted)
	}
}

// inRun re-stamps one encoded batch with the run it was produced in.
func inRun(t *testing.T, body []byte, run uint64) []byte {
	t.Helper()
	batch, err := event.DecodeWireBatch(body)
	if err != nil {
		t.Fatal(err)
	}
	batch.Run = run
	if body, err = event.EncodeWireBatch(batch); err != nil {
		t.Fatal(err)
	}
	return body
}

// TestABatchFromAnotherRunIsRefused: a guest's last epochs and syncs of the run
// before a reset reach the authority after it applied the reset, a round trip
// after they were produced. Neither may land in the new run: an old sync would
// hold the slot's sequence over the new run's, an old epoch its source's window.
func TestABatchFromAnotherRunIsRefused(t *testing.T) {
	t.Parallel()
	authority := sessionSystem(t, 1, 3, &linkedPort{peers: []uint32{2}})
	authority.world.Resources.Event.Queue.RebaseStamp(1, 3)

	authority.scheduleCursorState(2, inRun(t, stateBatch(t, 2, 300, 0, false), 0))
	authority.scheduleCursorState(2, inRun(t, stateBatch(t, 2, 1, 0, false), 1))
	if len(authority.states) != 1 || authority.states[0].payload.Seq != 1 {
		t.Fatalf("the authority scheduled %+v, want the new run's first sync alone", authority.states)
	}

	authority.scheduleCrossings(2, inRun(t, rawBatch(t, 2, 150, 153), 0))
	authority.scheduleCrossings(2, inRun(t, rawBatch(t, 2, 1, 4), 1))
	authority.mu.Lock()
	got := append([]barrierArtifact(nil), authority.scheduled...)
	authority.mu.Unlock()
	if len(got) != 1 || got[0].applyTick != 4 {
		t.Fatalf("the authority scheduled %+v, want the new run's crossing at tick 4 alone", got)
	}
}

// TestASourcePastTheRosterIsDropped: an epoch or a sync naming an identity no slot
// holds is dropped, one past 2^31 too, which a 32-bit int would read as negative, and
// no link carries one.
func TestASourcePastTheRosterIsDropped(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	for _, source := range []uint32{participantSlots, 1 << 31, math.MaxUint32} {
		dropped := s.statDrop.Load()
		s.scheduleCrossings(2, rawBatch(t, source, 95, 101))
		s.scheduleCursorState(2, stateBatch(t, source, 1, 0, false))
		s.CarriedOn(source, 2)
		if got, on := s.statDrop.Load()-dropped, s.Carrier(source); got != 2 || on != 0 {
			t.Errorf("from %d, %d of an epoch and a sync dropped, want both, and carried on link %d", source, got, on)
		}
	}
}

// TestAGuestFollowsItsAuthorityIntoTheNextRun: the next run's first epochs can reach
// a guest before its own reset lands, and wait for it. Where the reset never comes,
// the guest ends its run a tick after the first of them and once its clock is past
// the authority's last epoch of the run, then takes what waited. Nothing waits past
// the commit bound, and an authority ends no run on a guest's word.
func TestAGuestFollowsItsAuthorityIntoTheNextRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		last, ended uint64 // the authority's last epoch of the run, and the tick the guest ends it at
	}{
		{"its clock at the authority's", 100, 102},
		{"its clock past the authority's", 98, 102},
		{"its clock behind the authority's", 103, 105},
	} {
		port := &linkedPort{peers: []uint32{1}}
		guest := sessionSystem(t, 2, 100, port)
		queue := guest.world.Resources.Event.Queue
		guest.scheduleCrossings(1, inRun(t, rawBatch(t, 1, tc.last), 0))
		guest.scheduleCrossings(1, inRun(t, rawBatch(t, 1, 1, 2), 1))
		if got := scheduledCount(guest); got != 0 || len(guest.ahead) != 1 {
			t.Fatalf("%s: the next run's epoch left %d scheduled and %d kept, want it kept alone", tc.name, got, len(guest.ahead))
		}
		for next := uint64(101); next <= tc.ended; next++ {
			guest.Receive(next)
			resets := 0
			for _, ev := range queue.Consume() {
				if ev.Type == event.EventGameResetRequest && ev.Origin == event.OriginNetwork {
					resets++
				}
			}
			if want := next == tc.ended; (resets == 1) != want || resets > 1 {
				t.Fatalf("%s: %d reset(s) at tick %d, want the run ended at %d alone", tc.name, resets, next, tc.ended)
			}
		}
		queue.NextRun()
		guest.world.Resources.Game.State.SetGameTicks(0)
		guest.Init()
		guest.drain(port)
		guest.mu.Lock()
		got := append([]barrierArtifact(nil), guest.scheduled...)
		guest.mu.Unlock()
		if len(got) != 1 || got[0].applyTick != 2 || len(guest.ahead) != 0 {
			t.Fatalf("%s: the new run scheduled %+v with %d still kept, want the kept crossing at tick 2", tc.name, got, len(guest.ahead))
		}
	}
	// An authority keeps what a guest a tick ahead sent of the next run, for no
	// longer than a reset of its own would still commit any of it.
	authority := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	authority.scheduleCrossings(2, inRun(t, rawBatch(t, 2, 1, 4), 1))
	for next := uint64(101); next <= 101+parameter.NetworkCommitLateTicks; next++ {
		if kept, want := len(authority.ahead), 1; kept != want {
			t.Fatalf("the authority kept %d of a guest's next run by tick %d, want %d", kept, next, want)
		}
		authority.Receive(next)
	}
	if kept, reset := len(authority.ahead), len(authority.world.Resources.Event.Queue.Consume()); kept != 0 || reset != 0 {
		t.Fatalf("past the commit bound the authority keeps %d of a guest's next run and pushed %d event(s), want neither", kept, reset)
	}
}

// TestTheNextRunWaitsInItsSourcesShare: what comes of the run after this one waits within
// its source's share of the schedule, in count and in bytes, so a link fills the shares of
// those it speaks for and no other's. A share holds every epoch a source closes and every
// sync it sends before a run still waiting for its reset gives them up.
func TestTheNextRunWaitsInItsSourcesShare(t *testing.T) {
	t.Parallel()
	const share = parameter.NetworkScheduledPerSource
	for name, tc := range map[string]struct{ pad, sent, kept int }{
		"by count": {pad: 0, sent: share + 40, kept: share},
		"by bytes": {pad: 4 << 10, sent: 100, kept: parameter.NetworkScheduledBytes / parameter.MaxPlayers / (4<<10 + 24)},
	} {
		s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2, 3}})
		for i := range tc.sent {
			s.scheduleCrossings(2, inRun(t, uncommitted(t, boundsBatch(t, 2, uint64(i+1), uint64(i+1), 1, tc.pad)), 1))
		}
		if got := len(s.ahead); got > tc.kept || got < tc.kept-2 {
			t.Errorf("%s: %d of a source's %d epochs wait, want its share, %d", name, got, tc.sent, tc.kept)
		}
		filled := len(s.ahead)
		s.scheduleCrossings(3, inRun(t, rawBatch(t, 3, 1, 4), 1))
		if len(s.ahead) != filled+1 {
			t.Errorf("%s: with one source's share full another's epoch was refused", name)
		}
	}

	guest := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	for at := range uint64(parameter.NetworkCommitLateTicks) {
		for source := range uint32(parameter.MaxPlayers) {
			guest.scheduleCrossings(1, inRun(t, boundsBatch(t, source+1, at+1, at+1, 1, 0), 1))
			if at%parameter.NetworkSyncTicks == 0 {
				guest.scheduleCursorState(1, inRun(t, stateBatch(t, source+1, at+1, at+1, true), 1))
			}
		}
	}
	if refused := guest.statRefusedTick.Load(); refused != 0 {
		t.Errorf("a full roster's epochs and syncs up to the commit bound had %d refused, want every one kept", refused)
	}
}

// uncommitted is a batch as its producer sends it, no authority having committed it.
func uncommitted(t *testing.T, body []byte) []byte {
	t.Helper()
	batch, err := event.DecodeWireBatch(body)
	if err != nil {
		t.Fatal(err)
	}
	batch.Committed = false
	if body, err = event.EncodeWireBatch(batch); err != nil {
		t.Fatal(err)
	}
	return body
}

// TestWhatAProjectionAppliesAgainIsBounded: of the applied artifacts kept for a projection
// each source's keep to the replay suffix's records and to its bytes, its oldest going
// first and no other's with them, and all of them to its ticks.
func TestWhatAProjectionAppliesAgainIsBounded(t *testing.T) {
	t.Parallel()
	const applied, tick = 2 * parameter.SnapshotReplayRecords, 100
	for _, tc := range []struct{ pad, kept int }{
		{0, parameter.SnapshotReplayRecords},
		{1 << 10, parameter.SnapshotReplayBytes >> 10},
	} {
		s := sessionSystem(t, 3, tick, &linkedPort{peers: []uint32{1}})
		s.retainApplied([]barrierArtifact{{source: 1, applyTick: tick}})
		for i := range uint64(applied) {
			s.retainApplied([]barrierArtifact{{source: 2, applyTick: tick, frame: event.WireFrame{Seq: i + 1, Payload: make([]byte, tc.pad)}}})
		}
		if got := len(s.applied) - 1; got != tc.kept || s.applied[0].source != 1 || s.applied[1].frame.Seq != uint64(applied-tc.kept+1) {
			t.Errorf("of %d artifacts of %d bytes, %d are kept from number %d behind one of source %d, want the newest %d behind source 1's",
				applied, tc.pad, got, s.applied[1].frame.Seq, s.applied[0].source, tc.kept)
		}
		s.retainApplied([]barrierArtifact{{source: 1, applyTick: tick + parameter.SnapshotReplayTicks + 1}})
		if got := len(s.applied); got != 1 {
			t.Errorf("%d artifacts are kept past the replay suffix's ticks, want the newest alone", got)
		}
	}
}

// TestAnInstallThatHoldsAnOwnCrossingClosesItsFence: a capture installed past the
// tick an own crossing was stamped for holds it, the authority having committed it
// late. The pruned copy never dispatches, so the install closes its place in the
// local fence; otherwise every later sequence waits behind it for the whole run.
func TestAnInstallThatHoldsAnOwnCrossingClosesItsFence(t *testing.T) {
	t.Parallel()
	event.EnsureRegistry()
	port := &linkedPort{peers: []uint32{1}}
	guest := sessionSystem(t, 2, 100, port)
	guest.refreshLink(port)
	for range 2 {
		if !guest.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer}) {
			t.Fatal("the barrier did not take an own crossing")
		}
	}
	guest.AdoptSnapshot(110, 1, link.CrossingFences{{Source: 2, Seq: 1}})
	if got := guest.AppliedCrossingFences().Seq(2); got != 1 {
		t.Fatalf("the local fence is %d after an install holding sequence 1, want 1", got)
	}
	guest.CrossingApplied(2)
	if got := guest.AppliedCrossingFences().Seq(2); got != 2 {
		t.Fatalf("the local fence is %d after sequence 2 applied, want 2", got)
	}
}

// sentTo lists the participants a port was asked to send to, in order; zero is a
// broadcast to every link.
func sentTo(port *linkedPort) []uint32 {
	out := make([]uint32, 0, len(port.sent))
	for _, f := range port.sent {
		out = append(out, f.to)
	}
	return out
}

// TestAGuestForwardsDownOnlyToThoseBehindIt: a committed copy and a correction
// chunk from the authority go to the link that sends this guest raw artifacts,
// never back up and never across the successor link.
func TestAGuestForwardsDownOnlyToThoseBehindIt(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1, 3, 4}}
	guest := sessionSystem(t, 2, 100, port)
	guest.Carry(3)
	guest.scheduleCrossings(3, rawBatch(t, 3, 100, 104))
	port.sent = nil
	guest.scheduleCrossings(1, boundsBatch(t, 5, 100, 105, 1, 0))
	chunks, err := link.EncodeSnapshotChunks(0, 100, []byte("world"))
	if err != nil {
		t.Fatal(err)
	}
	guest.receiveCorrection(1, chunks[0])
	if got := sentTo(port); len(port.flooded) != 0 || !slices.Equal(got, []uint32{3, 3}) {
		t.Fatalf("the guest sent to %v and flooded %d frames, want the copy and the chunk to participant 3 alone",
			got, len(port.flooded))
	}
}

// TestAGuestCarriesOnlyWhomItRelaysFor: a raw epoch on a link this guest does not
// carry is dropped and counted, so nobody's traffic lands on a run that did not
// offer to carry it. One that joined through it is carried whatever its player
// chose, and any once its player relays for others.
func TestAGuestCarriesOnlyWhomItRelaysFor(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1, 3, 4}}
	s := sessionSystem(t, 2, 100, port)
	var relaying atomic.Bool
	s.world.Resources.Network.Relaying = relaying.Load
	carried := func(from uint32, produced uint64) bool {
		t.Helper()
		port.sent = nil
		s.scheduleCrossings(from, rawBatch(t, from, produced, produced+4))
		s.Flush(produced)
		if got := sentTo(port); slices.ContainsFunc(got, func(to uint32) bool { return to != 1 }) {
			t.Fatalf("the guest sent to %v, want the authority alone", got)
		}
		return slices.Contains(sourcesOf(port), from)
	}
	if carried(3, 100) || s.statUncarried.Load() != 1 {
		t.Fatalf("a link this guest does not carry was carried, %d refused", s.statUncarried.Load())
	}
	s.served[4] = true
	if !carried(4, 101) {
		t.Fatal("a participant that joined through this guest was not carried")
	}
	relaying.Store(true)
	if !carried(3, 102) || s.statUncarried.Load() != 1 {
		t.Fatal("a guest relaying for others did not carry a participant that reaches it")
	}
}

// TestTheAuthorityReturnsTheCommittedCopyToItsProducer: the commit goes down every
// link, the producer's included, which is how a guest learns what was committed;
// a leaf's own copy returns as its age alone, its frames being ones it holds.
func TestTheAuthorityReturnsTheCommittedCopyToItsProducer(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{2, 3}}
	s := sessionSystem(t, 1, 100, port)
	s.scheduleCrossings(2, rawBatch(t, 2, 100, 104))
	if got := sentTo(port); !slices.Equal(got, []uint32{2, 3}) {
		t.Fatalf("the authority sent to %v, want every link, the producer's included", got)
	}
	if got, err := event.DecodeWireBatch(port.sent[0].body); err != nil || !got.Committed || got.Age != 1 || len(got.Frames) != 1 {
		t.Fatalf("the producer's copy is not the committed epoch aged a tick (committed %t, age %d, %d frames, err %v)",
			got.Committed, got.Age, len(got.Frames), err)
	}
	port.sent = nil
	leaf, err := event.DecodeWireBatch(rawBatch(t, 3, 100, 104))
	if err != nil {
		t.Fatal(err)
	}
	leaf.Leaf = true
	body, err := event.EncodeWireBatch(leaf)
	if err != nil {
		t.Fatal(err)
	}
	s.scheduleCrossings(3, body)
	if got := sentTo(port); !slices.Equal(got, []uint32{2, 3}) || len(committedFrames(t, port.sent[0].body)) != 1 {
		t.Fatalf("the leaf's commit went to %v, want its frames on the other link and its age on its own", got)
	}
	if got, err := event.DecodeWireBatch(port.sent[1].body); err != nil || !got.Committed || got.Age != 1 || len(got.Frames) != 0 {
		t.Fatalf("the leaf's own copy carries %d frames (committed %t, age %d, err %v), want its age alone",
			len(got.Frames), got.Committed, got.Age, err)
	}
}

// committedFrames decodes one sent epoch's frames.
func committedFrames(t *testing.T, body []byte) []event.ScheduledWireFrame {
	t.Helper()
	b, err := event.DecodeWireBatch(body)
	if err != nil {
		t.Fatal(err)
	}
	return b.Frames
}

// TestAParticipantWithNoPathAdoptsTheLinkItsCommittedEpochWentOutOn: with neither the
// authority nor its relay on a link, a participant offers each tick's artifacts, its own
// and what it passes on, on one of the links not behind it in turn. The newest offered
// epoch to come back committed names its path: the link that one was offered on, whichever
// its copy came by and whatever else stands by then. A sync's copy names none.
func TestAParticipantWithNoPathAdoptsTheLinkItsCommittedEpochWentOutOn(t *testing.T) {
	t.Parallel()
	committed := func(b event.WireBatch) []byte {
		b.Source, b.Committed = 3, true
		body, err := event.EncodeWireBatch(b)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	port, far := &linkedPort{peers: []uint32{2, 4, 5}}, &linkedPort{peers: []uint32{2, 4}}
	s, authority := sessionSystem(t, 3, 99, port), sessionSystem(t, 1, 99, far)
	s.Flush(99) // the epochs number from the tick after this one
	s.Carry(5)
	own, _ := s.world.Components.Cursor.GetPtr(spawnRemoteCursor(t, s.world, 1, 10, 10, 3))
	own.Control = component.ControlLocal
	for slot, id := range []uint32{3, 5} {
		spawnRemoteCursor(t, authority.world, uint8(slot+1), 10, 10, id)
	}
	// tick passes on the epoch 5 sent in one tick, closes that tick with an epoch and a sync
	// of its own, and gives the authority each where it went, as the relay there does: the
	// links used, and how many of the three it took
	tick := func(n uint64) (on []uint32, taken int) {
		for _, of := range []*NetworkSystem{s, authority} {
			of.world.Resources.Game.State.SetGameTicks(n - 1)
		}
		port.sent = nil
		s.scheduleCrossings(5, rawBatch(t, 5, n))
		s.world.Resources.Game.State.SetGameTicks(n)
		s.Flush(n)
		for _, f := range port.sent {
			before := len(far.sent)
			if authority.dispatchMessage(f.to, &link.Message{Type: f.kind, Payload: f.body}); len(far.sent) > before {
				taken++
			}
		}
		return slices.Compact(sentTo(port)), taken
	}
	if on, taken := tick(100); !slices.Equal(on, []uint32{2}) || taken != 3 {
		t.Fatalf("with no path a tick's artifacts went out on %v and the authority took %d, want one link and all 3", on, taken)
	}
	if on, taken := tick(101); !slices.Equal(on, []uint32{4}) || taken != 0 {
		t.Fatalf("the next tick's went out on %v and the authority, which hears them on 2, took %d, want the next link and none", on, taken)
	}
	sync, err := event.DecodeWireBatch(stateBatch(t, 3, 1, 104, true))
	if err != nil {
		t.Fatal(err)
	}
	sync.ProducedTick, port.sent = 100, nil // as no sync names one
	s.scheduleCursorState(4, committed(sync))
	if len(port.sent) != 0 || s.up() != 0 {
		t.Fatalf("a sync's copy went on to %v or named a path, %d", sentTo(port), s.up())
	}
	s.scheduleCrossings(4, committed(event.WireBatch{Term: 1, Authority: 1, ProducedTick: 100}))
	for n := uint64(102); n < 104; n++ {
		if on, taken := tick(n); !slices.Equal(on, []uint32{2}) || taken != 3 {
			t.Fatalf("its epoch committed on link 2 and back by 4, tick %d's went out on %v and the authority took %d, want link 2 and all 3", n, on, taken)
		}
	}

	// Epoch 100 went to relay 7 while that stood, 101 was offered on link 2, 102 on 5 and 103 on 2
	type copied struct {
		epoch uint64
		taken bool
		up    uint32 // the way up after it
	}
	for name, tc := range map[string]struct {
		since  func(*NetworkSystem, *linkedPort) // what passed before the copies came
		by     uint32                            // the link they come by, 6 being behind this run
		copies []copied
	}{
		"one its relay took, behind that one's close": {by: 7, copies: []copied{{100, true, 0}}},
		"one its relay took, by another link":         {by: 6, copies: []copied{{100, false, 0}, {101, true, 2}}},
		"one an epoch window older":                   {by: 6, copies: []copied{{101 - parameter.NetworkEpochWindow, false, 0}}},
		"by a link closed since":                      {by: 8, copies: []copied{{101, true, 2}}},
		"in the order they were offered":              {by: 6, copies: []copied{{101, true, 2}, {102, true, 5}, {103, true, 2}}},
		"the later one first":                         {by: 6, copies: []copied{{102, true, 5}, {101, false, 5}}},
		"with another link open": {since: func(_ *NetworkSystem, p *linkedPort) { p.peers = []uint32{2, 4, 5, 6} },
			by: 6, copies: []copied{{101, true, 2}, {102, true, 5}}},
		"with the link two were offered on gone": {since: func(_ *NetworkSystem, p *linkedPort) { p.peers = []uint32{5, 6} },
			by: 6, copies: []copied{{101, true, 0}, {102, true, 5}, {103, true, 5}}},
		"with that link let go of": {since: func(s *NetworkSystem, _ *linkedPort) { s.LetGo(2) },
			by: 6, copies: []copied{{101, true, 0}, {102, true, 5}, {103, true, 5}}},
		"by a link let go of":       {since: func(s *NetworkSystem, _ *linkedPort) { s.LetGo(6) }, by: 6, copies: []copied{{101, false, 0}}},
		"after a record followed":   {since: func(s *NetworkSystem, _ *linkedPort) { s.FollowThrough(5) }, by: 6, copies: []copied{{101, false, 5}}},
		"after one on its own link": {since: func(s *NetworkSystem, _ *linkedPort) { s.FollowThrough(0) }, by: 6, copies: []copied{{101, false, 0}}},
		"after its session":         {since: func(s *NetworkSystem, _ *linkedPort) { s.LeaveSession() }, by: 6, copies: []copied{{101, false, 0}}},
	} {
		port := &linkedPort{peers: []uint32{2, 5, 6, 7}}
		s := sessionSystem(t, 3, 99, port)
		s.Carry(6)
		s.FollowThrough(7)
		for n := uint64(99); n <= 103; n++ {
			if n == 101 {
				port.peers = []uint32{2, 5, 6}
			}
			s.world.Resources.Game.State.SetGameTicks(n)
			s.Flush(n)
		}
		if got := sentTo(port); !slices.Equal(got, []uint32{7, 7, 2, 5, 2}) {
			t.Fatalf("a run's epochs went out on %v, want its relay's link while that stood, then each other not behind it in turn", got)
		}
		if tc.since != nil {
			tc.since(s, port)
		}
		for _, c := range tc.copies {
			s.scheduleCrossings(tc.by, committed(event.WireBatch{Term: 1, Authority: 1, ProducedTick: c.epoch}))
			if taken, up := s.ownCommitted.has(c.epoch, parameter.NetworkSequenceWindow), s.up(); taken != c.taken || up != c.up {
				t.Fatalf("epochs back %s: %d's copy was taken %t and the way up is %d, want %t and %d", name, c.epoch, taken, up, c.taken, c.up)
			}
		}
	}
}

// TestARunInARingOfRelaysHasNoWayUp: runs cut off together may each follow the next. One
// that hears its own raw epoch off the relay it follows looks for another path from then
// on, and so does one that hears it off any other link once none of its epochs came back
// committed for as long as one may take; before that it keeps the path it has.
func TestARunInARingOfRelaysHasNoWayUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		on     uint32
		silent uint64 // epochs made since the last one that came back
		up     uint32
	}{{5, parameter.NetworkCommitLateTicks, 4}, {5, parameter.NetworkCommitLateTicks + 1, 0}, {4, 2, 0}} {
		port := &linkedPort{peers: []uint32{2, 4, 5}}
		s := sessionSystem(t, 3, 99, port)
		s.world.Resources.Network.Relay = 4 // the relay it joined through
		s.refreshLink(port)
		s.Flush(99) // the epochs number from the tick after this one
		s.Flush(100)
		copied, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 3, ProducedTick: 100, Committed: true})
		if err != nil {
			t.Fatal(err)
		}
		s.scheduleCrossings(4, copied)
		for n := uint64(101); n < 100+tc.silent; n++ {
			s.Flush(n)
		}
		port.sent = nil
		s.scheduleCrossings(tc.on, rawBatch(t, 3, 101))
		if s.refreshLink(port); s.up() != tc.up || s.search.letGo[4] {
			t.Errorf("its own raw epoch heard off link %d, %d epochs after the last committed, a run that follows 4 has %d as its way up and let go of it %t, want %d and not",
				tc.on, tc.silent, s.up(), s.search.letGo[4], tc.up)
		}
		if s.ownCommitted.has(101, parameter.NetworkSequenceWindow) || len(port.sent) != 0 {
			t.Errorf("its own raw epoch heard off link %d was taken for one committed, or went on to %v", tc.on, sentTo(port))
		}
	}
}

// TestARunWithNoWayUpLeavesAGameItsHostLeft: once the next game is under way no epoch of
// the last comes back committed to find a path by. A relay in it counts whom a raw one of
// the last came from among those behind it, so the host's next goes down to them, and a run
// with no way up takes that alone, to end its own game by, off a link it offered an epoch
// on and has not let go of.
func TestARunWithNoWayUpLeavesAGameItsHostLeft(t *testing.T) {
	t.Parallel()
	port := &linkedPort{peers: []uint32{1, 3}}
	relay := sessionSystem(t, 2, 3, port)
	relay.world.Resources.Event.Queue.RebaseStamp(1, 3)
	relay.world.Resources.Network.Relaying = func() bool { return true }
	relay.scheduleCrossings(3, inRun(t, rawBatch(t, 3, 150, 153), 0))
	if got := relay.Downstream(); !slices.Equal(got, []uint32{3}) || len(port.sent) != 0 {
		t.Errorf("after a raw epoch of the last game off link 3 a relay has %v behind it and passed on %d, want 3 and none", got, len(port.sent))
	}

	for name, tc := range map[string]struct {
		on    uint32
		game  uint64
		sync  bool
		since func(*NetworkSystem)
		kept  int
	}{
		"off a link it offered an epoch on": {on: 4, game: 1, kept: 1},
		"off one beside the way up it found since": {on: 5, game: 1, since: func(s *NetworkSystem) {
			s.Flush(101) // on 5
			s.scheduleCrossings(6, boundsBatch(t, 3, 100, 104, 1, 0))
		}},
		"but for a sync":             {on: 4, game: 1, sync: true},
		"off one it offered none on": {on: 6, game: 1},
		"off one let go of":          {on: 4, game: 1, since: func(s *NetworkSystem) { s.LetGo(4) }},
		"of its own game":            {on: 4},
		"of the game after the next": {on: 4, game: 2},
	} {
		s := sessionSystem(t, 3, 99, &linkedPort{peers: []uint32{4, 5, 6}})
		s.Flush(99) // the epochs number from the tick after this one
		s.Flush(100)
		if tc.since != nil {
			tc.since(s)
		}
		if tc.sync {
			s.scheduleCursorState(tc.on, inRun(t, stateBatch(t, 1, 1, 104, false), tc.game))
		} else {
			s.scheduleCrossings(tc.on, inRun(t, rawBatch(t, 1, 100, 104), tc.game))
		}
		if kept, held := len(s.ahead), scheduledCount(s); kept != tc.kept || held != 0 {
			t.Errorf("the host's epoch %s: %d kept for the next game and %d scheduled, want %d and none", name, kept, held, tc.kept)
		}
	}
}

// under is a batch made or committed by a run that follows authority under term.
func under(t *testing.T, body []byte, term uint64, authority uint32) []byte {
	t.Helper()
	batch, err := event.DecodeWireBatch(body)
	if err != nil {
		t.Fatalf("decode batch: %v", err)
	}
	batch.Term, batch.Authority = term, authority
	if body, err = event.EncodeWireBatch(batch); err != nil {
		t.Fatalf("encode batch: %v", err)
	}
	return body
}

// TestABatchIsTakenUnderItsOwnAuthorityAlone: a run names the authority it follows and its
// term on every epoch and sync it sends, and takes one made or committed under those alone,
// whoever's link brings it. One of a later term, or of another host of this one, has it let
// go of its way up where that brought it, which follows a host the run does not; one of an
// earlier term does not, nor one off a link beside or from behind.
func TestABatchIsTakenUnderItsOwnAuthorityAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		local, from uint32
		term        uint64
		by          uint32 // the host named
		raw         bool   // made behind a relay, and not committed yet
		taken, up   bool
	}{
		"off its relay":                               {local: 3, from: 2, term: 2, by: 1, taken: true, up: true},
		"off its relay, of a term it left":            {local: 3, from: 2, term: 1, by: 1, up: true},
		"off its relay, of another host of that term": {local: 3, from: 2, term: 1, by: 4, up: true},
		"off its relay, of a later term":              {local: 3, from: 2, term: 3, by: 4},
		"off its relay, of another host of the term":  {local: 3, from: 2, term: 2, by: 4},
		"off a link beside, of a later term":          {local: 3, from: 4, term: 3, by: 4, up: true},
		"off a link beside, of another host":          {local: 3, from: 4, term: 2, by: 4, up: true},
		"from one behind it, of another host":         {local: 3, from: 4, term: 2, by: 5, raw: true, up: true},
		"off a guest's link to its host":              {local: 1, from: 2, term: 2, by: 1, raw: true, taken: true},
		"off a link to a host that split off":         {local: 1, from: 2, term: 3, by: 4, raw: true},
		"off a guest's of another host of the term":   {local: 1, from: 2, term: 2, by: 4, raw: true},
		"off a guest's of the term before its own":    {local: 1, from: 2, term: 1, by: 1, raw: true},
	} {
		port := &linkedPort{peers: []uint32{2, 4}}
		s := sessionSystem(t, tc.local, 100, port)
		r := s.world.Resources.Network
		r.Term.Store(2)
		own, _ := s.world.Components.Cursor.GetPtr(spawnRemoteCursor(t, s.world, 0, 10, 10, tc.local))
		own.Control = component.ControlLocal // whose sync goes out with the epoch
		source := uint32(2)
		if tc.local == 3 {
			source = 4 // another participant, behind this run or its relay
			r.Relay = 2
			s.refreshLink(port)
			s.Carry(4)
		}
		spawnRemoteCursor(t, s.world, 1, 12, 10, source)
		epoch, sync := boundsBatch(t, source, 99, 104, 1, 0), stateBatch(t, source, 1, 104, !tc.raw)
		if tc.raw {
			epoch = rawBatch(t, source, 99, 104)
		}
		s.scheduleCrossings(tc.from, under(t, epoch, tc.term, tc.by))
		s.scheduleCursorState(tc.from, under(t, sync, tc.term, tc.by))
		want := map[bool]int{true: 1}[tc.taken]
		if got, states := scheduledCount(s), len(s.states); got != want || states != want || (s.statRefusedTick.Load() == 2) == tc.taken {
			t.Errorf("%s: %d crossings and %d syncs scheduled, %d refused; want %d of each, the rest refused", name, got, states, s.statRefusedTick.Load(), want)
		}
		if got := s.WayUp(2) && s.up() == 2; got != tc.up || s.search.letGo[4] {
			t.Errorf("%s: its relay is its way up %t, the link beside let go %t; want %t and kept", name, got, s.search.letGo[4], tc.up)
		}
		if tc.taken != (len(port.sent) != 0) {
			t.Errorf("%s: %d copies went on, want them only of what was taken", name, len(port.sent))
		}
		s.Flush(100)
		for _, f := range port.sent {
			if b, err := event.DecodeWireBatch(f.body); err != nil || b.Term != 2 || b.Authority != 1 {
				t.Errorf("%s: participant %d's %#x went out under host %d of term %d (%v), want host 1 of term 2", name, b.Source, f.kind, b.Authority, b.Term, err)
			}
		}
	}
}

// TestALinkLetGoIsNoWayUp: a link that brought a later term than this run holds may bring
// another host's copies. Once it is let go, the relay's or not,
// nothing committed is taken off it and nothing offered on it, dialed again or not, until a
// record moves this run, over a link of its own too, or its session or that participant's
// place ends. A run with no other link sends its artifacts nowhere and counts them.
func TestALinkLetGoIsNoWayUp(t *testing.T) {
	t.Parallel()
	for name, linked := range map[string]bool{"with a link to its authority": true, "with no other path": false} {
		port := &linkedPort{peers: []uint32{2, 4}}
		if linked {
			port.peers = []uint32{1, 2, 4}
		}
		s := sessionSystem(t, 3, 100, port)
		s.Flush(100)
		s.world.Resources.Network.Relay = 2 // the relay it joined through
		redialed := func(id link.PeerID) {
			s.drainWith(port, func(in []link.Inbound) int {
				return copy(in, []link.Inbound{{Kind: link.InboundDisconnect, Peer: id}, {Kind: link.InboundConnect, Peer: id}})
			})
		}
		tick := uint64(100)
		for _, step := range []struct {
			name  string
			given func()
			taken int      // of a committed copy and an epoch of the authority's, off link 2
			on    []uint32 // where its next two epochs go with no link to its authority
		}{
			{name: "following it", taken: 2, on: []uint32{2, 2}},
			{name: "let go", given: func() { s.LetGo(2) }, on: []uint32{4, 4}},
			{name: "let go and dialed again", given: func() { redialed(2) }, on: []uint32{4, 4}},
			{name: "let go, the other link too", given: func() { s.LetGo(4) }},
			{name: "after a record followed on a link of its own", given: func() { s.FollowThrough(0) }, on: []uint32{2, 4}},
			{name: "let go, its participant's place ended", given: func() {
				s.LetGo(2)
				s.removeParticipant(&event.ParticipantDepartedPayload{Participant: 2, Slot: 5})
			}, on: []uint32{2, 4}},
			{name: "let go, its participant's next run in", given: func() {
				s.LetGo(2)
				s.addParticipant(&event.ParticipantJoinedPayload{Participant: 2, Slot: 5})
			}, on: []uint32{2, 4}},
			{name: "let go in a session it left", given: func() {
				s.LetGo(2)
				s.LeaveSession()
			}, on: []uint32{2, 4}},
			{name: "after a record followed through it", given: func() {
				s.LetGo(2)
				s.FollowThrough(2)
			}, taken: 2, on: []uint32{2, 2}},
			{name: "following it, the other link let go", given: func() { s.LetGo(4) }, taken: 2, on: []uint32{2, 2}},
		} {
			if step.given != nil {
				step.given()
			}
			s.refreshLink(port)
			before, claims := scheduledCount(s), s.statForged.Load()
			s.scheduleCrossings(2, boundsBatch(t, 4, tick, 200, 1, 0))
			s.scheduleCrossings(2, seqBatch(t, 1, tick, 200, tick))
			if got, counted := scheduledCount(s)-before, s.statForged.Load()-claims; got != step.taken || counted != int64(2-step.taken) {
				t.Fatalf("%s, %s: of 2 committed epochs off link 2 %d were taken and %d counted, want %d and the rest", name, step.name, got, counted, step.taken)
			}
			want, drops := step.on, s.statDrop.Load()
			if linked {
				want = []uint32{1, 1}
			}
			port.sent = nil
			for range 2 {
				tick++
				s.world.Resources.Game.State.SetGameTicks(tick)
				s.Flush(tick)
			}
			if got, dropped := sentTo(port), s.statDrop.Load()-drops; !slices.Equal(got, want) || dropped != int64(2-len(want)) {
				t.Fatalf("%s, %s: two epochs of this run's went out on %v and %d were dropped, want %v and the rest", name, step.name, got, dropped, want)
			}
		}
	}
}

// TestAJoinerAtAHeldTickHearsWhatIsScheduledPastIt: a held session stands at one tick with
// crossings still due after it, which go to a joiner given that world as the committed epochs
// they went out in and when each was, what a relay past that tick applied since among them. An
// own crossing not yet sent or committed comes in its own epoch's copy, whole where nobody was
// behind the relay as it made it, and a void one applies nothing.
func TestAJoinerAtAHeldTickHearsWhatIsScheduledPastIt(t *testing.T) {
	t.Parallel()
	event.EnsureRegistry()
	host := sessionSystem(t, 1, 99, &linkedPort{peers: []uint32{2}})
	host.Flush(99)
	host.world.Resources.Event.Queue.RebaseStamp(0, 100)
	stale := 100 - uint64(parameter.NetworkCommitLateTicks) - 1
	host.scheduleCrossings(2, rawBatch(t, 2, 98, 101, 103, stale))
	cross := func() {
		t.Helper()
		if !host.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer}) {
			t.Fatal("the barrier did not take an own crossing")
		}
	}
	cross()
	host.Flush(100)
	cross()

	type epoch struct {
		source   uint32
		produced uint64
		applies  []uint64
	}
	spawnRemoteCursor(t, host.world, 1, 12, 10, 2)
	host.scheduleCursorState(2, stateBatch(t, 2, 1, 0, false))
	syncs := host.PendingStates(99) // it applies at the next tick
	if len(syncs) != 1 {
		t.Fatalf("a joiner at tick 99 is sent %d syncs, want the one that waits", len(syncs))
	}
	for _, b := range append(syncs, host.PendingAfter(100)...) {
		if !b.Committed || b.Term != host.term() || b.Authority != 1 {
			t.Fatalf("participant %d's epoch %d goes out committed %t by host %d of term %d; want it as the session's, host 1 of %d",
				b.Source, b.ProducedTick, b.Committed, b.Authority, b.Term, host.term())
		}
	}
	var got []epoch
	for _, b := range host.PendingAfter(100) {
		e := epoch{source: b.Source, produced: b.ProducedTick}
		for _, f := range b.Frames {
			e.applies = append(e.applies, f.ApplyTick)
		}
		got = append(got, e)
	}
	lead := uint64(parameter.NetworkBarrierDelayTicks)
	want := []epoch{{2, 98, []uint64{101, 103}}, {1, 100, []uint64{100 + lead}}}
	if !slices.EqualFunc(got, want, func(a, b epoch) bool {
		return a.source == b.source && a.produced == b.produced && slices.Equal(a.applies, b.applies)
	}) {
		t.Fatalf("a joiner at tick 100 is sent %+v, want %+v", got, want)
	}
	joiner := sessionSystem(t, 3, 100, &linkedPort{peers: []uint32{1}})
	for _, b := range host.PendingAfter(100) {
		body, err := event.EncodeWireBatch(b)
		if err != nil {
			t.Fatal(err)
		}
		joiner.scheduleCrossings(1, body)
	}
	for _, a := range joiner.scheduled { // the host's own as it made it, the guest's at its next tick
		if a.committed != 100 {
			t.Errorf("a joiner reads participant %d's epoch %d as committed for %d, want 100", a.source, a.produced, a.committed)
		}
	}

	// A relay a tick past its host as the hold reached it has some of that applied already
	relay := sessionSystem(t, 2, 98, &linkedPort{peers: []uint32{1, 3}})
	relay.Flush(98)
	for _, et := range []event.EventType{event.EventGoldJumpRequest, event.EventDrainDefeated} { // one of them the barrier's
		if !relay.Cross(event.GameEvent{Type: et, Domain: core.DomainPlayer}) {
			t.Fatal("the barrier did not take the relay's own crossing") // of epoch 99, for the tick its lead gives it
		}
	}
	at := uint64(99 + parameter.NetworkBarrierDelayTicks)
	relay.scheduleCrossings(1, rawBatch(t, 1, 99, at-1, at, at+1))
	for next := uint64(99); next <= at; next++ {
		relay.Receive(next)
		relay.world.Resources.Game.State.SetGameTicks(next)
		relay.Flush(next)
	}
	for _, own := range [][]uint64{nil, {at, at}} { // its own once it came back committed: its copy is still to come to both before
		sent := map[uint32][]uint64{}
		for _, b := range relay.PendingAfter(at - 1) {
			if committed := map[uint32]uint64{1: 99, 2: at - 1}[b.Source]; b.ProducedTick != 99 || b.ProducedTick+uint64(b.Age) != committed {
				t.Fatalf("participant %d's crossing goes out in epoch %d as committed for %d, want the one it came in, 99, and %d",
					b.Source, b.ProducedTick, b.ProducedTick+uint64(b.Age), committed)
			}
			for _, f := range b.Frames {
				sent[b.Source] = append(sent[b.Source], f.ApplyTick)
			}
		}
		if !slices.Equal(sent[1], []uint64{at, at + 1}) || !slices.Equal(sent[2], own) {
			t.Fatalf("a relay a tick past the held %d sends a joiner %v, want its host's for %d and %d and its own for %v", at-1, sent, at, at+1, own)
		}
		relay.scheduleCrossings(1, numbered(t, 2, 99, at-1, 0, 0))
	}
	if !relay.AuthorityStandsAt(at-1) || relay.AuthorityStandsAt(98) {
		t.Fatalf("the relay reads its host, its last epoch 99, as standing at %d %t and at 98 %t", at-1, relay.AuthorityStandsAt(at-1), relay.AuthorityStandsAt(98))
	}

	port := &linkedPort{peers: []uint32{1}}
	relay = sessionSystem(t, 2, 98, port)
	relay.Flush(98)
	relay.Cross(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer})
	relay.Receive(99)
	relay.world.Resources.Game.State.SetGameTicks(99)
	relay.Flush(99)
	port.peers, port.sent = []uint32{1, 3}, nil
	relay.Carry(3) // which joined through it since
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 2, ProducedTick: 99, Committed: true, Age: 1, Leaf: true})
	if err != nil {
		t.Fatal(err)
	}
	relay.scheduleCrossings(1, body)
	i := slices.IndexFunc(port.sent, func(f sentFrame) bool { return f.to == 3 && f.kind == network.MsgEvent })
	if i < 0 {
		t.Fatalf("the copy of an epoch the relay made as a leaf went to %v, want one who joined since", sentTo(port))
	}
	if b, err := event.DecodeWireBatch(port.sent[i].body); err != nil || b.ProducedTick != 99 || b.Age != 1 || len(b.Frames) != 1 {
		t.Errorf("one who joined since is sent epoch %d, of age %d, with %d crossings (%v); want epoch 99 whole", b.ProducedTick, b.Age, len(b.Frames), err)
	}
}

// TestOnlyTheAuthorityRunningPastAGuestResumesIt: a held authority sends no epoch, so
// one it produced past a guest's tick is its resume. One at the guest's own tick, or
// another participant's past it, is not.
func TestOnlyTheAuthorityRunningPastAGuestResumesIt(t *testing.T) {
	t.Parallel()
	guest := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1, 3}})
	resumed := 0
	guest.world.Resources.Network.OnAuthorityAhead = func() { resumed++ }
	epoch := func(source uint32, produced uint64) []byte {
		t.Helper()
		body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: source, ProducedTick: produced, Committed: true})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	guest.scheduleCrossings(1, epoch(1, 100))
	guest.scheduleCrossings(1, epoch(3, 101))
	if resumed != 0 {
		t.Fatalf("epochs at the guest's tick and from another participant resumed it %d times", resumed)
	}
	guest.scheduleCrossings(1, epoch(1, 101))
	if resumed != 1 {
		t.Fatalf("the authority's epoch past the guest resumed it %d times, want 1", resumed)
	}
}

// TestAnInstallLeavesWhatNoCaptureHoldsToApply: no capture carries the hold, the rate
// or the reset that ends its run, so a world installed at or past one still scheduled
// leaves it to apply. A hold goes only once its host has produced past it, its end.
func TestAnInstallLeavesWhatNoCaptureHoldsToApply(t *testing.T) {
	t.Parallel()
	guest := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	epoch := func(produced uint64, frames ...event.ScheduledWireFrame) {
		t.Helper()
		body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 1, ProducedTick: produced, Committed: true, Frames: frames})
		if err != nil {
			t.Fatal(err)
		}
		guest.scheduleCrossings(1, body)
	}
	clock := func(et event.EventType, seq uint64) event.ScheduledWireFrame {
		return event.ScheduledWireFrame{ApplyTick: 101, Frame: event.WireFrame{Event: et, Domain: core.DomainPlayer, Seq: seq}}
	}
	scheduled := func() (out []event.EventType) {
		for _, a := range guest.scheduled {
			out = append(out, a.frame.Event)
		}
		return out
	}
	epoch(100, clock(event.EventGameHold, 1), clock(event.EventGameSpeed, 2), clock(event.EventGameResetRequest, 3),
		clock(event.EventSwarmSpawnRequest, 4))
	guest.AdoptSnapshot(101, 1, nil)
	kept := []event.EventType{event.EventGameHold, event.EventGameSpeed, event.EventGameResetRequest}
	if got := scheduled(); !slices.Equal(got, kept) {
		t.Fatalf("a world installed at the held tick leaves %v scheduled, want %v", got, kept)
	}
	epoch(102)
	guest.AdoptSnapshot(102, 1, nil)
	if got := scheduled(); !slices.Equal(got, kept[1:]) {
		t.Fatalf("a world installed past a hold its host ran on from leaves %v scheduled, want %v", got, kept[1:])
	}
}

// clockCrossing is a hold, or the rate a payload names, as the authority crosses it for at.
func clockCrossing(t *testing.T, seq, at uint64, rate engine.TimeScale) event.ScheduledWireFrame {
	t.Helper()
	ev := event.GameEvent{Type: event.EventGameHold, Domain: core.DomainPlayer}
	if rate.Valid() {
		ev.Type, ev.Payload = event.EventGameSpeed, &event.GameSpeedPayload{Num: rate.Num, Den: rate.Den}
	}
	f, msg := event.NewWireFrame(ev)
	if msg != "" {
		t.Fatal(msg)
	}
	f.Seq = seq
	return event.ScheduledWireFrame{Frame: f, ApplyTick: at}
}

// TestAHeaderSaysTheClockToWhoeverLostItAlone: what its authority's header says of the hold
// and the rate goes back on a guest's barrier at the header's tick, as the crossing it lost,
// a hold landing at once where the guest is past it. One that says what the guest knows, by
// its clock, its schedule or its authority's epochs, or is older than that, puts nothing
// there; nor does any on a viewer, or on the authority itself.
func TestAHeaderSaysTheClockToWhoeverLostItAlone(t *testing.T) {
	t.Parallel()
	normal, twice := engine.ScaleNormal, engine.TimeScale{Num: 2, Den: 1}
	epoch := func(produced uint64, frames ...event.ScheduledWireFrame) func(*NetworkSystem, *engine.TimeControl) {
		return func(s *NetworkSystem, _ *engine.TimeControl) {
			body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 1, ProducedTick: produced, Committed: true, Frames: frames})
			if err != nil {
				t.Fatal(err)
			}
			s.scheduleCrossings(1, body)
		}
	}
	for _, tc := range []struct {
		name  string
		local uint32
		given func(*NetworkSystem, *engine.TimeControl)
		h     snapshot.CaptureHeader
		lands bool   // at once, on the guest at tick 100
		at    uint64 // the tick a crossing waits for, zero for none
	}{
		{name: "a hold it stands past", h: snapshot.CaptureHeader{Tick: 98, Held: true, Rate: normal}, lands: true},
		{name: "a hold it has yet to reach", h: snapshot.CaptureHeader{Tick: 103, Held: true, Rate: normal}, at: 103},
		{name: "a rate", h: snapshot.CaptureHeader{Tick: 98, Rate: twice}, at: 98},
		{name: "a rate with an earlier one crossed", h: snapshot.CaptureHeader{Tick: 100, Rate: twice},
			given: func(s *NetworkSystem, _ *engine.TimeControl) { s.rateAt = 99 }, at: 100},
		{name: "a rate with a later one to come", h: snapshot.CaptureHeader{Tick: 98, Rate: twice},
			given: epoch(97, clockCrossing(t, 1, 102, engine.ScaleLadder[0])), at: 98},

		{name: "its own clock", h: snapshot.CaptureHeader{Tick: 98, Rate: normal}},
		{name: "a hold it stands in", h: snapshot.CaptureHeader{Tick: 98, Held: true, Rate: normal},
			given: func(_ *NetworkSystem, c *engine.TimeControl) { c.SetHeld(true) }},
		{name: "a hold in its schedule", h: snapshot.CaptureHeader{Tick: 103, Held: true, Rate: normal},
			given: epoch(97, clockCrossing(t, 1, 103, engine.TimeScale{})), at: 103},
		{name: "a hold its authority ran past", h: snapshot.CaptureHeader{Tick: 98, Held: true, Rate: normal}, given: epoch(99)},
		{name: "one it ran past ahead of the guest", h: snapshot.CaptureHeader{Tick: 103, Held: true, Rate: normal}, given: epoch(104)},
		{name: "a rate in its schedule", h: snapshot.CaptureHeader{Tick: 103, Rate: twice},
			given: epoch(97, clockCrossing(t, 1, 102, twice)), at: 102},
		{name: "a rate it changed from since", h: snapshot.CaptureHeader{Tick: 98, Rate: twice},
			given: func(s *NetworkSystem, c *engine.TimeControl) {
				epoch(97, clockCrossing(t, 1, 99, normal))(s, c)
				s.applyDue(100)
			}},
		{name: "a rate of a new game", h: snapshot.CaptureHeader{Run: 1, Tick: 4, Rate: twice},
			given: func(s *NetworkSystem, _ *engine.TimeControl) {
				s.rateAt = 99
				entersNext(s)
			}, at: 4},
		{name: "a hold a new game ran past before it was entered here", h: snapshot.CaptureHeader{Run: 1, Tick: 4, Held: true, Rate: normal},
			given: func(s *NetworkSystem, _ *engine.TimeControl) {
				body, err := event.EncodeWireBatch(event.WireBatch{Run: 1, Term: 1, Authority: 1, Source: 1, ProducedTick: 5, Committed: true})
				if err != nil {
					t.Fatal(err)
				}
				s.scheduleCrossings(1, body)
				entersNext(s)
			}},
		{name: "a hold and a rate past its horizon", h: snapshot.CaptureHeader{Tick: 101 + parameter.NetworkApplyWindowTicks, Held: true, Rate: twice}},
		{name: "a hold and a rate to a viewer", h: snapshot.CaptureHeader{Tick: 98, Held: true, Rate: twice},
			given: func(s *NetworkSystem, _ *engine.TimeControl) { s.world.Watch() }},
		{name: "a hold and a rate to the authority", local: 1, h: snapshot.CaptureHeader{Tick: 98, Held: true, Rate: twice}},
	} {
		s := sessionSystem(t, cmp.Or(tc.local, 2), 100, &linkedPort{peers: []uint32{1, 2}})
		clock := engine.NewTimeControl(engine.NewManualClock(), status.NewRegistry())
		if tc.given != nil {
			tc.given(s, clock)
		}
		s.world.Resources.Event.Queue.Consume()
		had := scheduledCount(s)
		landed, parted := s.HearAuthority(tc.h, clock)
		events := s.world.Resources.Event.Queue.Consume()
		if landed != tc.lands || parted || (len(events) == 1 && events[0].Type == event.EventGameHold && events[0].Origin == event.OriginNetwork) != tc.lands {
			t.Errorf("%s: landed %t with %d event(s), want a hold %t", tc.name, landed, len(events), tc.lands)
		}
		waits := uint64(0)
		for _, a := range s.scheduled {
			if waits == 0 || a.applyTick < waits {
				waits = a.applyTick
			}
		}
		if waits != tc.at {
			t.Errorf("%s: of %d scheduled, %d before, the first applies at %d, want %d", tc.name, len(s.scheduled), had, waits, tc.at)
		}
		scheduled := scheduledCount(s)
		if landed, _ := s.HearAuthority(tc.h, clock); landed && !tc.lands || scheduledCount(s) != scheduled {
			t.Errorf("%s: said again it landed %t and left %d scheduled, want none and %d", tc.name, landed, scheduledCount(s), scheduled)
		}
	}
}

// entersNext resets s into the next game, as a reset's settle and Init do.
func entersNext(s *NetworkSystem) {
	s.world.Resources.Event.Queue.NextRun()
	s.world.Resources.Game.State.SetGameTicks(0)
	s.Init()
}

// TestAHeaderOfALaterGameEndsThisOne: a header that names a later game is its authority's
// word that this one ended, as that game's first epoch is, and the only one where that game
// waits for its host's start: the guest ends each game on the way to it by a reset of its
// own, and the last of those waits too. A held guest goes on for it, and one that leaves
// the session first ends no game of its own by it.
func TestAHeaderOfALaterGameEndsThisOne(t *testing.T) {
	t.Parallel()
	guest := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	clock := engine.NewTimeControl(engine.NewManualClock(), status.NewRegistry())
	resumed := 0
	guest.world.Resources.Network.OnAuthorityAhead = func() { resumed++ }
	queue := guest.world.Resources.Event.Queue
	if landed, parted := guest.HearAuthority(snapshot.CaptureHeader{Run: 2, Held: true, Start: true, Rate: engine.ScaleNormal}, clock); landed || parted || resumed != 1 || scheduledCount(guest) != 0 {
		t.Fatalf("a later game's header landed %t, parted %t, resumed %d time(s) and left %d scheduled, want the resume alone", landed, parted, resumed, scheduledCount(guest))
	}
	var waits []bool
	for run, next := uint64(0), uint64(101); len(waits) < 2 && next < 120; next++ {
		guest.Receive(next)
		for _, ev := range queue.Consume() {
			p, ok := ev.Payload.(*event.GameResetPayload)
			if !ok {
				continue
			}
			waits = append(waits, p.Wait)
			run, next = queue.NextRun(), 0
			guest.world.Resources.Game.State.SetGameTicks(0)
			guest.Init()
		}
		if run == 2 && guest.aheadAt != 0 {
			t.Fatal("the guest in its authority's game has a later one to go on to")
		}
	}
	if !slices.Equal(waits, []bool{false, true}) {
		t.Fatalf("the resets a guest two games behind made wait %v, want the last alone", waits)
	}

	left := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	left.HearAuthority(snapshot.CaptureHeader{Run: 2, Held: true, Start: true, Rate: engine.ScaleNormal}, clock)
	left.LeaveSession()
	if entersNext(left); left.aheadAt != 0 {
		t.Fatal("a run that left the session goes on from its own next game by that one's word")
	}
}

// TestAnAuthorityThatPlaysOnInAGameEndedHereIsParted: a reset ends a game everywhere at one
// tick, so an authority's header past where a guest saw that game end, by the commit bound,
// says the two parted; one short of it is on its way to the reset. Of a game the guest never
// saw end, as one it joined after, the first header stands for that tick.
func TestAnAuthorityThatPlaysOnInAGameEndedHereIsParted(t *testing.T) {
	t.Parallel()
	const bound = parameter.NetworkCommitLateTicks
	clock := engine.NewTimeControl(engine.NewManualClock(), status.NewRegistry())
	s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	s.Flush(100) // its epoch open is the next tick's
	s.world.Resources.Event.Queue.NextRun()
	s.world.Resources.Game.State.SetGameTicks(0)
	s.Init()
	hears := func(run, tick uint64) bool {
		_, parted := s.HearAuthority(snapshot.CaptureHeader{Run: run, Tick: tick, Rate: engine.ScaleNormal}, clock)
		return parted
	}
	if hears(0, 60) || hears(0, 101+bound) || !hears(0, 102+bound) || hears(1, 500) {
		t.Fatal("an authority is parted from a run by the bound past where that run saw their game end, and there alone")
	}
	s.world.Resources.Event.Queue.RebaseStamp(5, 300) // as a join's world does
	if hears(4, 700) || hears(4, 700+bound) || !hears(4, 701+bound) {
		t.Fatal("an authority in a game a run never saw end is parted from it once it plays on by the bound")
	}
}

// TestARestartNoticeIsTheAuthoritysAlone: a rebuild has everyone tear down and dial back
// in, so it is taken from the participant authoring now, on its own link: not from a
// guest, the relay this run follows, the authority before, or no link.
func TestARestartNoticeIsTheAuthoritysAlone(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1, 3, 4}})
	s.FollowThrough(4)
	r, told := s.world.Resources.Network, []uint32{}
	r.OnSessionRestart = func(from uint32, _ string) { told = append(told, from) }
	for authority, want := range map[uint32][]uint32{1: {1}, 3: {3}, 0: nil} {
		told = nil
		r.Authority.Store(authority)
		dropped := s.statDrop.Load()
		for from := range uint32(5) {
			s.dispatchMessage(from, &link.Message{Type: network.MsgSessionRestart, Payload: []byte("host.example:7777")})
		}
		if got := s.statDrop.Load() - dropped; !slices.Equal(told, want) || got != int64(5-len(want)) {
			t.Fatalf("with %d authoring a restart was taken from %v and %d dropped, want from %v and the rest", authority, told, got, want)
		}
	}
}

// TestARestartNoticeNamesAnAddressThatPrints: the address a rebuilding authority says to
// come back to, every door of its host's, are dialed and shown, so one past a line, or
// holding what a line does not print, is dropped and counted; no address is one too.
func TestARestartNoticeNamesAnAddressThatPrints(t *testing.T) {
	t.Parallel()
	s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	heard := []string{}
	s.world.Resources.Network.OnSessionRestart = func(_ uint32, addr string) { heard = append(heard, addr) }
	longest := strings.Repeat("a", link.PlainLineMax)
	for _, addr := range []string{"", "host.example:7777", longest, longest + "a", "host\n:7777", "host\x1b[2J:7777", "host\xff:7777"} {
		s.dispatchMessage(1, &link.Message{Type: network.MsgSessionRestart, Payload: []byte(addr)})
	}
	if want := []string{"", "host.example:7777", longest}; !slices.Equal(heard, want) || s.statDrop.Load() != 4 {
		t.Fatalf("the session layer was told to come back to %q with %d dropped, want %q and 4", heard, s.statDrop.Load(), want)
	}
}

// forgedByAGuest crosses what forge makes to the authority as participant 2's, applies
// its tick and reports whether it was dispatched and the claims the authority counted
func forgedByAGuest(t *testing.T, forge func(*engine.World) event.GameEvent) (applied bool, claims int64) {
	t.Helper()
	s := sessionSystem(t, 1, 100, &linkedPort{peers: []uint32{2}})
	ev := forge(s.world)
	f, msg := event.NewWireFrame(ev)
	if msg != "" {
		t.Fatalf("encode %s: %s", event.GetEventName(ev.Type), msg)
	}
	f.Seq = 1
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 2, ProducedTick: 99,
		Frames: []event.ScheduledWireFrame{{Frame: f, ApplyTick: 101}}})
	if err != nil {
		t.Fatalf("encode batch: %v", err)
	}
	s.scheduleCrossings(2, body)
	s.applyDue(101)
	for _, got := range s.world.Resources.Event.Queue.Consume() {
		applied = applied || got.Type == ev.Type
	}
	return applied, s.statForged.Load()
}

// as is a forge of ev itself
func as(ev event.GameEvent) func(*engine.World) event.GameEvent {
	return func(*engine.World) event.GameEvent { return ev }
}

// TestEveryRuleRefusesWhoMayNotAuthorIt: every row of crossingRules holds its type to its
// author and to the tag its producer stamps: the authority's from no guest, a player's
// from none with no cursor, and one that acts as a cursor, by its Entity, OwnerEntity or
// Slot, only as its source's, whomever else it names. Each is taken from who may, a type
// with no row from nobody, and one held to neither authority nor cursor is named here.
func TestEveryRuleRefusesWhoMayNotAuthorIt(t *testing.T) {
	t.Parallel()
	const player, onlooker, another = 2, 5, 4 // the onlooker holds no cursor
	loose := map[event.EventType]crossingAuthor{event.EventFSMTransitionRequest: byPlayer,
		event.EventDeathBatch: byPlayer, event.EventCombatHealRequest: byPlayer}
	s := sessionSystem(t, 3, 100, &linkedPort{peers: []uint32{1}})
	own := spawnRemoteCursor(t, s.world, 1, 10, 10, player)
	others := spawnRemoteCursor(t, s.world, 2, 12, 10, another)
	swarm, member := s.world.CreateEntity(core.DomainShared), s.world.CreateEntity(core.DomainShared)
	s.world.Components.Swarm.SetComponent(swarm, component.SwarmComponent{})
	s.world.Components.Member.SetComponent(member, component.MemberComponent{HeaderEntity: swarm})
	// acting is et's payload acting as one cursor, every other entity in it the other's
	// but where its rule holds those too
	acting := func(et event.EventType, as, other core.Entity, slot uint8) any {
		p := event.NewPayloadStruct(et)
		if p == nil {
			return nil
		}
		for v, i := reflect.ValueOf(p).Elem(), 0; i < v.NumField(); i++ {
			switch name, f := v.Type().Field(i).Name, v.Field(i); {
			case name == "Entity" || name == "OwnerEntity" || name == "OriginEntity" || name == "Cursor":
				f.SetUint(uint64(as))
			case f.Type() == reflect.TypeFor[core.Entity]():
				f.SetUint(uint64(other))
			case name == "Slot":
				f.SetUint(uint64(slot))
			}
		}
		sent(p, swarm, member, core.Entity(1<<40))
		return p
	}
	tick := uint64(100)
	// taken has this guest hear one artifact of source's in a tick of its own, and reports
	// it dispatched, or refused and counted
	taken := func(et event.EventType, tag core.Domain, payload any, source uint32) bool {
		t.Helper()
		s.world.Resources.Game.State.SetGameTicks(tick)
		tick++
		f, msg := event.NewWireFrame(event.GameEvent{Type: et, Domain: tag, Payload: payload})
		if msg != "" {
			t.Fatalf("encode %s: %s", event.GetEventName(et), msg)
		}
		f.Seq = tick
		body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: source, ProducedTick: tick, Committed: source != 1,
			Frames: []event.ScheduledWireFrame{{Frame: f, ApplyTick: tick}}})
		if err != nil {
			t.Fatal(err)
		}
		claims := s.statForged.Load()
		s.scheduleCrossings(1, body)
		s.applyDue(tick)
		dispatched := slices.ContainsFunc(s.world.Resources.Event.Queue.Consume(), func(ev event.GameEvent) bool { return ev.Type == et })
		if refused := s.statForged.Load() - claims; dispatched != (refused == 0) || refused > 1 {
			t.Fatalf("%s from %d: dispatched %t and %d claims counted", event.GetEventName(et), source, dispatched, refused)
		}
		return dispatched
	}
	for et := event.EventType(1); et < event.EventTypeCount; et++ {
		name, tag, swapped := event.GetEventName(et), core.DomainPlayer, core.DomainShared
		if event.ClassOf(et) == event.ClassStamped {
			tag, swapped = swapped, tag
		}
		its, theirs := acting(et, own, others, 1), acting(et, others, own, 2)
		rule, ruled := crossingRules[et]
		if !ruled {
			for _, source := range []uint32{1, player} {
				if taken(et, tag, its, source) || taken(et, swapped, its, source) {
					t.Errorf("%s, which has no rule, was taken from %d", name, source)
				}
			}
			continue
		}
		if by, named := loose[et]; rule.by != byAuthority && rule.actor == nil && (!named || by != rule.by) {
			t.Errorf("%s is held to neither the authority nor its source's cursor, and is not one meant to be", name)
		}
		may, mayNot := uint32(player), uint32(0)
		switch rule.by {
		case byAuthority:
			may, mayNot = 1, player
		case byPlayer:
			mayNot = onlooker
		case byParticipant:
		default:
			t.Errorf("%s is for %d to author, which this test knows nobody as", name, rule.by)
			continue
		}
		if !taken(et, tag, its, may) {
			t.Errorf("%s was refused from %d, who may author it", name, may)
		}
		if mayNot != 0 && taken(et, tag, its, mayNot) {
			t.Errorf("%s was taken from %d, who may not author it", name, mayNot)
		}
		if rule.actor != nil && taken(et, tag, theirs, may) {
			t.Errorf("%s was taken from %d acting as another's cursor", name, may)
		}
		if taken(et, swapped, its, may) {
			t.Errorf("%s was taken under a tag its producer never stamps", name)
		}
	}
}

// TestAPeersPayloadIsOneItsProducerCouldMake: a payload its receiver derives, though it
// is its sender's own hit in all else, or of a slot no roster has, is made up whoever
// sends it, and is refused; a real crossing applies.
func TestAPeersPayloadIsOneItsProducerCouldMake(t *testing.T) {
	t.Parallel()
	for name, forge := range map[string]func(*engine.World) event.GameEvent{
		"a derived hit": func(w *engine.World) event.GameEvent {
			own := w.CreateEntity(core.DomainShared)
			w.Components.Cursor.SetComponent(own, component.CursorComponent{PeerID: 2})
			return event.GameEvent{Type: event.EventCombatAttackDirectRequest,
				Payload: &event.CombatAttackDirectRequestPayload{OwnerEntity: own, OriginEntity: own, ChainDepth: 1}}
		},
		"a press from a slot past the roster": as(event.GameEvent{Type: event.EventInputPressed, Domain: core.DomainPlayer,
			Payload: &event.InputPayload{Slot: parameter.MaxPlayers, Key: "1"}}),
	} {
		if applied, claims := forgedByAGuest(t, forge); applied || claims != 1 {
			t.Errorf("%s from a guest: applied %t, %d claims counted; want it refused as one", name, applied, claims)
		}
	}
	if applied, claims := forgedByAGuest(t, as(event.GameEvent{Type: event.EventGoldJumpRequest, Domain: core.DomainPlayer})); !applied || claims != 0 {
		t.Fatalf("a guest's own crossing: applied %t, %d claims counted; want it applied", applied, claims)
	}
}

// TestACombatCrossingNamesItsSendersCursorAsOwnerAndEmitter: a hit's allowance, kill
// and profile are its owner's and its emitter's, which every producer names as its
// own cursor, so one naming no cursor, or another emitter, is refused.
func TestACombatCrossingNamesItsSendersCursorAsOwnerAndEmitter(t *testing.T) {
	t.Parallel()
	cursor := func(w *engine.World, peer uint32) core.Entity {
		e := w.CreateEntity(core.DomainShared)
		w.Components.Cursor.SetComponent(e, component.CursorComponent{PeerID: peer})
		return e
	}
	hit := func(owner, emitter func(own, none core.Entity) core.Entity) func(*engine.World) event.GameEvent {
		return func(w *engine.World) event.GameEvent {
			own, none := cursor(w, 2), w.CreateEntity(core.DomainShared)
			return event.GameEvent{Type: event.EventCombatAttackDirectRequest, Payload: &event.CombatAttackDirectRequestPayload{
				OwnerEntity: owner(own, none), OriginEntity: emitter(own, none)}}
		}
	}
	own := func(own, _ core.Entity) core.Entity { return own }
	none := func(_, none core.Entity) core.Entity { return none }
	for name, forge := range map[string]func(*engine.World) event.GameEvent{
		"no cursor as its owner":         hit(none, none),
		"another emitter than its owner": hit(own, none),
	} {
		if applied, claims := forgedByAGuest(t, forge); applied || claims != 1 {
			t.Errorf("a hit naming %s: applied %t, %d claims counted; want it refused as one", name, applied, claims)
		}
	}
	if applied, claims := forgedByAGuest(t, hit(own, own)); !applied || claims != 0 {
		t.Fatalf("a hit naming its sender's cursor as both: applied %t, %d claims counted; want it applied", applied, claims)
	}
}
