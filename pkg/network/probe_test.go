package network

import (
	"testing"
	"time"
)

func TestLinkReportRoundTripsThroughItsFrame(t *testing.T) {
	want := LinkReport{Tick: 1 << 40, LagTicks: 7, Magnitude: 19, CursorX: -3, CursorY: 42, HasCursor: true}
	got, ok := decodeLinkReport(want.encode())
	if !ok || got != want {
		t.Fatalf("report round trip gave %+v (ok=%v), want %+v", got, ok, want)
	}
	if _, ok := decodeLinkReport(make([]byte, linkReportSize-1)); ok {
		t.Fatal("a short frame decoded as a report")
	}
	blank, ok := decodeLinkReport(LinkReport{CursorX: 5, CursorY: 5}.encode())
	if !ok || blank.HasCursor {
		t.Fatalf("a report with no cursor claimed one: %+v", blank)
	}
}

// TestAProbeIsItsSequenceAlone: a probe says nothing of its sender's clock, and an
// echo is that sequence back with what the far end received, its report and when it
// answered. A frame of another length is neither.
func TestAProbeIsItsSequenceAlone(t *testing.T) {
	probe := encodeProbe(9)
	report := LinkReport{Tick: 500, LagTicks: 2, Magnitude: 4, CursorX: 11, CursorY: 12, HasCursor: true}
	echo := encodeEcho(probe, 8192, report, 750*time.Millisecond)
	if len(probe) != 4 || len(echo) != 45 {
		t.Fatalf("a probe is %d bytes and an echo %d, want 4 and 45", len(probe), len(echo))
	}
	seq, in, answered, got, ok := decodeEcho(echo)
	if !ok || seq != 9 || in != 8192 || got != report || answered != 750*time.Millisecond {
		t.Fatalf("the echo of 9 reads %d, %d bytes, answered at %s and %+v (ok=%v)", seq, in, answered, got, ok)
	}
	for _, other := range [][]byte{nil, probe[:3], append(probe, 0)} {
		if encodeEcho(other, 0, report, 0) != nil {
			t.Errorf("a probe of %d bytes was answered", len(other))
		}
	}
	for _, other := range [][]byte{probe, echo[:44], append(echo, 0)} {
		if _, _, _, _, ok := decodeEcho(other); ok {
			t.Errorf("a frame of %d bytes was read as an echo", len(other))
		}
	}
}

// TestAnEchoIsReadAgainstTheProbeItAnswers: a round trip is timed from when the probe
// of the echo's sequence left, as this end kept it. An echo of a sequence never sent,
// answered already or sent too long ago is read for nothing, and leaves the count of
// probes lost as it stood.
func TestAnEchoIsReadAgainstTheProbeItAnswers(t *testing.T) {
	m := newLinkMeter(testConfig().ProbeInterval, testConfig().ProbeLostAfter)
	at := time.Unix(0, 0)
	probe := func() uint32 {
		at = at.Add(testConfig().ProbeInterval)
		return m.nextProbe(at)
	}
	echo := func(seq uint32) { m.observe(at, seq, 0, 0, at.Sub(time.Unix(0, 0)), LinkReport{LagTicks: seq}) }

	first, second, flying := probe(), probe(), probe()
	at = at.Add(30 * time.Millisecond)
	echo(second)
	echo(first) // later than the one after it
	read := m.link.Metrics()
	if want := testConfig().ProbeInterval + 30*time.Millisecond; read.Samples != 2 || read.MinRTT != want || read.LagTicks != uint64(first) {
		t.Fatalf("two echoes read as %d, the shortest %s; want 2 and %s", read.Samples, read.MinRTT, want)
	}
	for what, seq := range map[string]uint32{"answered already": second, "never sent": flying + 1, "far from any sent": flying + 1<<31, "of no probe": 0} {
		if echo(seq); m.link.Metrics() != read {
			t.Errorf("an echo of a sequence %s was read: %+v, want %+v", what, m.link.Metrics(), read)
		}
	}
	for range probesInFlight {
		probe()
	}
	at = at.Add(30 * time.Millisecond)
	lost := m.link.Metrics()
	if echo(flying); m.link.Metrics() != lost || lost.Loss <= read.Loss {
		t.Errorf("an echo %d probes late was read, or a link that answers none has lost none: %+v", probesInFlight, m.link.Metrics())
	}
}

// TestOnlyAProbeThatStopsComingBackIsLost: an echo slower than the probe interval
// is a slow link, not a lost probe; a link that answers nothing for
// NetworkProbeLostAfter is.
func TestOnlyAProbeThatStopsComingBackIsLost(t *testing.T) {
	m := newLinkMeter(testConfig().ProbeInterval, testConfig().ProbeLostAfter)
	now := time.Unix(0, 0)
	for range 20 {
		if seq := m.nextProbe(now); seq > 2 { // each echo two intervals behind its probe
			m.observe(now, seq-2, 0, 0, now.Sub(time.Unix(0, 0)), LinkReport{})
		}
		now = now.Add(testConfig().ProbeInterval)
	}
	if got := m.link.Metrics(); got.Loss != 0 || got.RTT != 2*testConfig().ProbeInterval {
		t.Fatalf("echoes two probe intervals late read as %s and %.3f loss", got.RTT, got.Loss)
	}

	for range m.lostAfter + 1 {
		m.nextProbe(now)
	}
	if got := m.link.Metrics().Loss; got == 0 {
		t.Fatal("a link silent past NetworkProbeLostAfter counted no loss")
	}
}

func TestTheMeterTurnsTwoEchoesIntoADeliveryRate(t *testing.T) {
	m := newLinkMeter(testConfig().ProbeInterval, testConfig().ProbeLostAfter)
	at := time.Unix(0, 0)
	step := func(delivered, sent uint64) {
		at = at.Add(time.Second)
		m.observe(at.Add(30*time.Millisecond), m.nextProbe(at), delivered, sent, at.Sub(time.Unix(0, 0)), LinkReport{})
	}
	step(0, 0)
	for i := range 10 {
		step(uint64(i+1)*50_000, uint64(i+1)*50_000)
	}
	got := m.link.Metrics()
	if got.Throughput < 45_000 || got.Throughput > 55_000 {
		t.Fatalf("50 KB per second measured %.0f B/s", got.Throughput)
	}
	if got.Saturated {
		t.Fatal("a link with nothing queued reported itself as the limit")
	}
}

// TestTheDeliveryRateIsTimedWhereTheBytesArrived: echoes a stalled return path
// hands back together were answered a probe interval apart, so the rate they
// report is the one the link carried, not one divided by microseconds.
func TestTheDeliveryRateIsTimedWhereTheBytesArrived(t *testing.T) {
	m := newLinkMeter(testConfig().ProbeInterval, testConfig().ProbeLostAfter)
	at, answered, delivered := time.Unix(0, 0), time.Duration(0), uint64(0)
	echo := func(gap time.Duration) {
		at, answered, delivered = at.Add(gap), answered+testConfig().ProbeInterval, delivered+5_000
		m.observe(at, m.nextProbe(at.Add(-30*time.Millisecond)), delivered, delivered, answered, LinkReport{})
	}
	for range 10 {
		echo(testConfig().ProbeInterval)
	}
	echo(time.Second)
	for range 4 {
		echo(time.Microsecond)
	}
	echo(testConfig().ProbeInterval)
	if got := m.link.Metrics().Throughput; got < 20_000 || got > 30_000 {
		t.Fatalf("25 KB per second answered a probe interval apart measured %.0f B/s", got)
	}
}

// TestAJoinersReadyRestartsTheBacklogOrigin: the gate answers a probe before the
// capture, and the port that takes over after it counts from zero, so without the
// origin the ready sets the capture would stand as backlog for the whole session.
func TestAJoinersReadyRestartsTheBacklogOrigin(t *testing.T) {
	m := newLinkMeter(testConfig().ProbeInterval, testConfig().ProbeLostAfter)
	at := time.Unix(0, 0)
	echo := func(delivered, sent uint64) {
		at = at.Add(testConfig().ProbeInterval)
		m.observe(at.Add(5*time.Millisecond), m.nextProbe(at), delivered, sent, at.Sub(time.Unix(0, 0)), LinkReport{})
	}
	echo(24, 68)
	const capture = 125_000
	m.rebase()
	for i := range 10 {
		n := uint64(i+1) * 5_000
		echo(n, 68+capture+n)
	}
	if m.link.Metrics().Saturated {
		t.Fatal("the join capture stood as backlog after the joiner's ready")
	}
}

// TestTheMeshMeasuresARoundTripOnItsOwnClock is the deterministic half of the
// measurement: a mesh has no wall time, so its round trip is counted in ticks and
// the same ticks give the same answer on every machine.
func TestTheMeshMeasuresARoundTripOnItsOwnClock(t *testing.T) {
	measure := func(shape LinkShape) time.Duration {
		mesh := NewMesh(testConfig())
		mesh.Link(1, 2)
		if shape != (LinkShape{}) {
			mesh.Shape(1, 2, shape)
		}
		host, guest := mesh.Node(1), mesh.Node(2)
		buf := make([]Inbound, 16)
		for range 60 {
			host.Drain(buf)
			guest.Drain(buf)
		}
		return host.LinkMetric(2).RTT
	}

	fast := measure(LinkShape{})
	if fast <= 0 {
		t.Fatal("an unshaped mesh link measured no round trip at all")
	}
	slow := measure(LinkShape{LatencyTicks: 4})
	if slow <= fast {
		t.Fatalf("a four-tick link measured %s against an unshaped %s", slow, fast)
	}
	if again := measure(LinkShape{LatencyTicks: 4}); again != slow {
		t.Fatalf("the same shape measured %s then %s", slow, again)
	}
	// Eight ticks of round trip is 400 ms, and the estimator smooths toward it.
	if slow < 200*time.Millisecond {
		t.Fatalf("a four-tick each-way link measured only %s", slow)
	}
}

func TestTheMeshLinkShapeHoldsBackAndDropsFrames(t *testing.T) {
	mesh := NewMesh(testConfig())
	mesh.Link(1, 2)
	host, guest := mesh.Node(1), mesh.Node(2)
	guest.SetShape(LinkShape{BytesPerTick: 64})

	body := make([]byte, 200)
	for range 8 {
		host.Broadcast(0x12, body)
	}
	buf := make([]Inbound, 32)
	if first := countMessages(buf[:guest.Drain(buf)]); first != 0 {
		t.Fatalf("a 64-byte budget released %d frames of 212 bytes on its first tick", first)
	}
	// The budget is head-of-line rather than a filter: the frames are not lost,
	// they are paced. Eight of them at 212 bytes need 27 ticks of a 64-byte
	// budget, so forty is comfortably enough for all of them and nowhere near
	// enough for a budget that reset each tick.
	released := 0
	for range 40 {
		released += countMessages(buf[:guest.Drain(buf)])
	}
	if released != 8 {
		t.Fatalf("forty ticks of a 64-byte budget released %d of 8 frames", released)
	}

	dropper := NewMesh(testConfig())
	dropper.Link(1, 2)
	sender, receiver := dropper.Node(1), dropper.Node(2)
	receiver.SetShape(LinkShape{LossEvery: 2})
	for range 10 {
		sender.Broadcast(0x12, []byte{1})
	}
	if got := countMessages(buf[:receiver.Drain(buf)]); got != 5 {
		t.Fatalf("one frame in two dropped left %d of 10", got)
	}
}

// countMessages ignores the connect and disconnect notifications a link's own
// lifecycle produces, which are not what a shape is shaping.
func countMessages(in []Inbound) int {
	n := 0
	for i := range in {
		if in[i].Kind == InboundMessage {
			n++
		}
	}
	return n
}

// TestTheMeshProbeNeverReachesTheGame is the boundary the round trip lives
// inside: a probe and its echo are answered in the transport, so a tick never
// sees one and network timing cannot enter the simulation through them.
func TestTheMeshProbeNeverReachesTheGame(t *testing.T) {
	mesh := NewMesh(testConfig())
	mesh.Link(1, 2)
	host, guest := mesh.Node(1), mesh.Node(2)
	buf := make([]Inbound, 64)
	for range 40 {
		for _, in := range buf[:host.Drain(buf)] {
			if in.Msg != nil && (in.Msg.Type == MsgLinkProbe || in.Msg.Type == MsgLinkEcho) {
				t.Fatal("a link probe reached the game-side drain")
			}
		}
		for _, in := range buf[:guest.Drain(buf)] {
			if in.Msg != nil && (in.Msg.Type == MsgLinkProbe || in.Msg.Type == MsgLinkEcho) {
				t.Fatal("a link echo reached the game-side drain")
			}
		}
	}
	if host.LinkMetric(2).Samples == 0 {
		t.Fatal("forty ticks produced no measurement at all")
	}
}

// TestALinkMadeLateIsProbedFromItsOwnFirst: each link's probes count from its own
// first, so one made after its node had long probed another reads a round trip and
// counts none lost.
func TestALinkMadeLateIsProbedFromItsOwnFirst(t *testing.T) {
	mesh := NewMesh(testConfig())
	mesh.Link(1, 2)
	buf := make([]Inbound, 16)
	drain := func() {
		for range 100 {
			for _, id := range []PeerID{1, 2, 3} {
				mesh.Node(id).Drain(buf)
			}
		}
	}
	drain()
	mesh.Link(1, 3)
	drain()
	if m := mesh.Node(1).LinkMetric(3); m.Samples == 0 || m.Loss != 0 {
		t.Fatalf("a link made late read %d round trips and %.3f loss, want some and none", m.Samples, m.Loss)
	}
}

func TestTheReportReachesTheProbingPeer(t *testing.T) {
	mesh := NewMesh(testConfig())
	mesh.Link(1, 2)
	host, guest := mesh.Node(1), mesh.Node(2)
	guest.SetLinkReport(LinkReport{Tick: 500, LagTicks: 5, Magnitude: 12, CursorX: 30, CursorY: 9, HasCursor: true})

	buf := make([]Inbound, 16)
	for range 20 {
		host.Drain(buf)
		guest.Drain(buf)
	}
	m := host.LinkMetric(2)
	if m.Tick != 500 || m.LagTicks != 5 || m.Magnitude != 12 {
		t.Fatalf("the host read tick %d lag %d magnitude %d from the guest", m.Tick, m.LagTicks, m.Magnitude)
	}
	if !m.Interest.Valid || m.Interest.X != 30 || m.Interest.Y != 9 {
		t.Fatalf("the host read interest %+v", m.Interest)
	}
}

// TestFramesHeldPastTwoProbesReadTheLinkAsTheLimit: a sender pacing to its link
// keeps the backlog under the meter's threshold, so the frames it holds waiting are
// the reading, once they have waited past what a stale backlog reading and a lost
// probe explain.
func TestFramesHeldPastTwoProbesReadTheLinkAsTheLimit(t *testing.T) {
	m := newLinkMeter(testConfig().ProbeInterval, testConfig().ProbeLostAfter)
	at := time.Unix(0, 0)
	echo := func(trip time.Duration) {
		at = at.Add(testConfig().ProbeInterval)
		seq := m.nextProbe(at.Add(-trip))
		delivered := 5_000 * uint64(seq)
		m.observe(at, seq, delivered, delivered+8<<10, at.Sub(time.Unix(0, 0)), LinkReport{})
	}
	for range 3 {
		echo(30 * time.Millisecond)
	}
	m.hold(at, true)
	echo(150 * time.Millisecond)
	if m.link.Metrics().Saturated {
		t.Fatal("frames held for one probe interval, a backlog reading's staleness, read as the link's limit")
	}
	echo(150 * time.Millisecond)
	if !m.link.Metrics().Saturated {
		t.Fatal("frames held for two probe intervals behind an inflated trip were not read as the link's limit")
	}
	m.hold(at, false)
	echo(150 * time.Millisecond)
	if m.link.Metrics().Saturated {
		t.Fatal("a link that took its frames again was still read as the limit")
	}
}
