package network

import (
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestBroadcastReportsRefusedFrames pins the outbound loss signal. A peer whose
// send queue is full refuses the frame, and for a D-3 crossing that is a permanent
// lockstep divergence — so the count has to leave the transport rather than be
// swallowed by a discarded return value.
func TestBroadcastReportsRefusedFrames(t *testing.T) {
	cfg := testConfig()
	cfg.SendQueueSize = 1

	pm := NewPeerManager(cfg)
	client, server := net.Pipe()
	defer client.Close()

	// Registered without its I/O loops: nothing drains the send queue, so the
	// second frame has nowhere to go.
	peer := newPeer(1, server, cfg)
	defer peer.Close()
	pm.peers[peer.ID] = peer

	if refused := pm.Broadcast(NewMessage(testEpoch, nil)); refused != 0 {
		t.Fatalf("first broadcast refused %d frames, want 0", refused)
	}
	if refused := pm.Broadcast(NewMessage(testEpoch, nil)); refused != 1 {
		t.Fatalf("broadcast into a full queue refused %d frames, want 1", refused)
	}

	// A closed peer refuses rather than blocking, so a lost link is also counted.
	peer.Close()
	if refused := pm.Broadcast(NewMessage(testEpoch, nil)); refused != 1 {
		t.Fatalf("broadcast to a closed peer refused %d frames, want 1", refused)
	}
}

// TestAFrameQueuedBeforeCloseStillArrives: closing a link flushes what was queued on
// it, so a notice broadcast just before a shutdown reaches the peers it was meant for.
func TestAFrameQueuedBeforeCloseStillArrives(t *testing.T) {
	pm := NewPeerManager(testConfig())
	client, server := net.Pipe()
	defer client.Close()
	if _, err := pm.AddConnectionAs(server, 1, false); err != nil {
		t.Fatal(err)
	}
	received := make(chan *Message, 1)
	go func() {
		var header [HeaderSize]byte
		msg, _ := OpenStream(client, pm.config).ReadFrame(MaxPayloadSize, header[:])
		received <- msg
	}()
	pm.Broadcast(NewMessage(testControl, []byte("host:7777")))
	start := time.Now()
	pm.Close()
	if elapsed := time.Since(start); elapsed > closeFlush {
		t.Errorf("Close took %s, past its %s flush bound", elapsed, closeFlush)
	}
	if msg := <-received; msg == nil || msg.Type != testControl {
		t.Fatalf("the peer read %+v, want the queued restart notice", msg)
	}
}

// TestALinkBundlesEpochsAndKeepsTheirOrder: what a link is sent of epochs and syncs
// leaves as one MsgBundle when the port releases it, and a frame of another kind
// releases what the link is owed before it, so a link reads its frames in the order
// they were sent.
func TestALinkBundlesEpochsAndKeepsTheirOrder(t *testing.T) {
	port := NewSocketPort(testConfigFor(RoleHost, "127.0.0.1:0"))
	defer port.transport.peers.Close()
	client, server := net.Pipe()
	defer client.Close()
	if _, err := port.transport.peers.AddConnectionAs(server, 2, false); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		kind MessageType
		body string
	}{{testEpoch, "a"}, {testSync, "b"}, {testControl, "c"}, {testEpoch, "d"}} {
		if !port.Send(2, uint8(f.kind), []byte(f.body)) {
			t.Fatalf("the link refused %#x", f.kind)
		}
	}
	port.Release()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	stream := OpenStream(client, &port.config)
	var got []string
	for range 3 {
		var header [HeaderSize]byte
		msg, err := stream.ReadFrame(MaxPayloadSize, header[:])
		if err != nil {
			t.Fatalf("after %v: %v", got, err)
		}
		frame := fmt.Sprintf("%#x:%s", msg.Type, msg.Payload)
		if msg.Type == MsgBundle {
			frame = "bundle:"
			_ = Unbundle(msg.Payload, func(kind MessageType, body []byte) { frame += fmt.Sprintf(" %#x:%s", kind, body) })
		}
		got = append(got, frame)
	}
	want := []string{
		fmt.Sprintf("bundle: %#x:a %#x:b", testEpoch, testSync),
		fmt.Sprintf("%#x:c", testControl),
		fmt.Sprintf("bundle: %#x:d", testEpoch),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the link read %v, want %v", got, want)
	}
}

// linkFrom links a participant to port over a pipe and returns what sends its frames,
// an error once its link is closed.
func linkFrom(t *testing.T, port *SocketPort, id PeerID) (send func(body string) error) {
	t.Helper()
	near, far := net.Pipe()
	t.Cleanup(func() { _ = far.Close() })
	go func() { _, _ = io.Copy(io.Discard, far) }()
	if _, err := port.transport.peers.AddConnectionAs(near, id, false); err != nil {
		t.Fatal(err)
	}
	stream := OpenStream(far, &port.config)
	return func(body string) error {
		if err := NewMessage(testControl, []byte(body)).Encode(stream); err != nil {
			return err
		}
		return stream.Flush()
	}
}

// drained is what up to n notifications of port read as: each link's connect,
// disconnect and frame bodies in the order they were drained.
func drained(port *SocketPort, n int) map[PeerID][]string {
	got := make(map[PeerID][]string)
	dst := make([]Inbound, n)
	for _, in := range dst[:port.Drain(dst)] {
		word := map[InboundKind]string{InboundConnect: "connect", InboundDisconnect: "disconnect"}[in.Kind]
		if in.Msg != nil {
			word = string(in.Msg.Payload)
		}
		got[in.Peer] = append(got[in.Peer], word)
	}
	return got
}

// TestALinkPastItsShareIsClosedAndDelaysNobody: a link that leaves more frames than
// its share waiting is closed, reported once, and its disconnect drained after the
// frames taken, while another link's frames are all taken and drained in turn with
// its own.
func TestALinkPastItsShareIsClosedAndDelaysNobody(t *testing.T) {
	t.Parallel()
	const share, others = 64, 40
	cfg := testConfigFor(RoleHost, "")
	cfg.RecvQueueSize = share
	port := NewSocketPort(cfg)
	flood, quiet := linkFrom(t, port, 2), linkFrom(t, port, 3)

	for i := range 10 * share {
		if flood(fmt.Sprint(i)) != nil {
			break
		}
	}
	until(t, "the flooding link is closed", func() bool { return !port.Connected(2) })
	for i := range others {
		if err := quiet(fmt.Sprint(i)); err != nil {
			t.Fatalf("the other link was closed at its frame %d: %v", i, err)
		}
	}
	until(t, "the other link's frames are read", func() bool { return port.Received() == share+1+others })

	bodies := func(n int) []string {
		out := []string{"connect"}
		for i := range n {
			out = append(out, fmt.Sprint(i))
		}
		return out
	}
	first := drained(port, 2*(1+others)) // a notification each in turn
	if want := bodies(others); !slices.Equal(first[3], want) {
		t.Fatalf("behind a link with its share waiting, another's %d frames read %v", others, first[3])
	}
	rest := drained(port, 10*share)
	if got, want := append(first[2], rest[2]...), append(bodies(share), "disconnect"); !slices.Equal(got, want) {
		t.Fatalf("the link past its share read %v, want its %d frames between its notices", got, share)
	}
	if port.Dropped() != 1 || !port.Connected(3) {
		t.Fatalf("%d frames counted dropped, the other link standing: %t; want the one that closed its link", port.Dropped(), port.Connected(3))
	}
	select {
	case err := <-port.Errors():
		if !strings.Contains(err.Error(), "participant 2 sent more") {
			t.Fatalf("the link was closed for %q", err)
		}
	default:
		t.Fatal("a link closed for what it sent was not reported")
	}
	select {
	case err := <-port.Errors():
		t.Fatalf("the link was reported twice, then as %q", err)
	default:
	}
}

// TestALinksShareIsBoundedInBytes: a link that leaves frames of the largest size waiting
// is closed at inboxBytes, long before it has left its share of them, and what is
// drained is the link's to leave again.
func TestALinksShareIsBoundedInBytes(t *testing.T) {
	t.Parallel()
	port := NewSocketPort(testConfigFor(RoleHost, ""))
	send, body := linkFrom(t, port, 2), strings.Repeat("x", MaxPayloadSize)
	const most = inboxBytes / (HeaderSize + MaxPayloadSize)
	for round := range 2 {
		for i := range most {
			if err := send(body); err != nil {
				t.Fatalf("round %d: closed at frame %d of %d: %v", round+1, i+1, most, err)
			}
		}
		until(t, "the frames are read", func() bool { return port.Received() == uint64(most*(round+1)) })
		if round == 0 {
			drained(port, 2*most)
		}
	}
	_ = send(body)
	until(t, "the link is closed", func() bool { return !port.Connected(2) })
	if got := len(drained(port, 2*most)[2]); got != most+1 {
		t.Fatalf("a link left %d notifications waiting, want the %d frames within %d bytes and its end", got, most, inboxBytes)
	}
}

// TestInjectedFramesAreInNoShare: what a join's gate held and replays is this end's
// own, so frames past a link's share all arrive and leave the link its share, which is
// the link's again once drained.
func TestInjectedFramesAreInNoShare(t *testing.T) {
	t.Parallel()
	const share, held = 8, 512
	cfg := testConfigFor(RolePeer, "")
	cfg.RecvQueueSize = share
	port := NewSocketPort(cfg)
	send := linkFrom(t, port, 1)
	want := []string{"connect"}
	for i := range held {
		port.Inject(1, uint8(testEpoch), []byte(fmt.Sprint(i)))
		want = append(want, fmt.Sprint(i))
	}
	for round := range 2 {
		for i := range share {
			if err := send(fmt.Sprint("own ", i)); err != nil {
				t.Fatalf("round %d: %v", round+1, err)
			}
			want = append(want, fmt.Sprint("own ", i))
		}
		until(t, "the link's own frames are read", func() bool { return port.Received() == uint64(held+share*(round+1)) })
		if got := drained(port, 2*held); !slices.Equal(got[1], want) || port.Dropped() != 0 || !port.Connected(1) {
			t.Fatalf("round %d drained %d of %d notifications, %d dropped, the link standing: %t",
				round+1, len(got[1]), len(want), port.Dropped(), port.Connected(1))
		}
		want = nil
	}
}

// TestALinksIngressIsCountedAsItIsRead: the bytes a link delivered are counted as
// they are decoded, before a tick drains any, and a link that is not there has none.
func TestALinksIngressIsCountedAsItIsRead(t *testing.T) {
	t.Parallel()
	port := NewSocketPort(testConfigFor(RoleHost, ""))
	send := linkFrom(t, port, 2)
	for range 3 {
		if err := send("four"); err != nil {
			t.Fatal(err)
		}
	}
	until(t, "the link's frames are read", func() bool { return port.Received() == 3 })
	if got, want := port.Ingress(2), uint64(3*(HeaderSize+4)); got != want || port.Ingress(3) != 0 {
		t.Fatalf("a link that delivered %d bytes reads %d, and one that is not there %d", want, got, port.Ingress(3))
	}
}

// TestALinksFramesLieBetweenItsNotices: a link's connect has been told before its
// first frame is, its last frame before its disconnect, and that before the next
// link's connect under its identity, however long telling each takes.
func TestALinksFramesLieBetweenItsNotices(t *testing.T) {
	t.Parallel()
	pm := NewPeerManager(testConfig())
	var telling atomic.Int32
	var mu sync.Mutex
	var told []string
	tell := func(what string) {
		if telling.Add(1) != 1 {
			what += " beside another"
		}
		time.Sleep(5 * time.Millisecond)
		telling.Add(-1)
		mu.Lock()
		defer mu.Unlock()
		told = append(told, what)
	}
	handed := make(chan struct{}, 2)
	pm.SetHandlers(func(PeerID, bool) { tell("connect") }, func(PeerID) { tell("disconnect") },
		func(PeerID, *Message) { handed <- struct{}{}; tell("frame") })
	link := func() {
		until(t, "the identity's last link is gone", func() bool {
			near, far := net.Pipe()
			t.Cleanup(func() { _ = far.Close() })
			go func() {
				stream := OpenStream(far, pm.config)
				_ = NewMessage(testControl, nil).Encode(stream)
				_ = stream.Flush()
			}()
			_, err := pm.AddConnectionAs(near, 2, false)
			return err == nil
		})
		<-handed
	}
	link()
	pm.Disconnect(2) // its frame still in hand
	link()
	pm.Disconnect(2)
	until(t, "both links are over", func() bool { mu.Lock(); defer mu.Unlock(); return len(told) == 6 })
	if want := []string{"connect", "frame", "disconnect", "connect", "frame", "disconnect"}; !slices.Equal(told, want) {
		t.Fatalf("two links under one identity were told as %v, want %v", told, want)
	}
}
