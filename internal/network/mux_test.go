package network

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// tcpPair is one loopback TCP connection's two ends.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dialed, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = dialed.Close(), accepted.Close() })
	return accepted, dialed
}

// muxPair is a door's control connection over loopback TCP as its two ends hold it,
// each served: taken is the run's end of each stream the router's opens, control the
// kinds of the other frames the router's end read, which ends the connection once
// ending is set, and ended each end's reader returning.
type muxPair struct {
	router, run *mux
	taken       chan *muxStream
	control     chan link.MessageType
	ending      atomic.Bool
	ended       chan error
}

func newMuxPair(t *testing.T) *muxPair {
	t.Helper()
	a, b := tcpPair(t)
	p := &muxPair{router: newMux(a), run: newMux(b), taken: make(chan *muxStream, parameter.NetworkTunnelStreams),
		control: make(chan link.MessageType, 8), ended: make(chan error, 2)}
	go func() {
		p.ended <- p.router.serve(func(msg *link.Message) error {
			if p.ending.Load() {
				return errors.New("the router ended the door")
			}
			p.control <- msg.Type
			return nil
		}, nil)
	}()
	go func() { p.ended <- p.run.serve(nil, func(conn net.Conn) { p.taken <- conn.(*muxStream) }) }()
	return p
}

// open opens one stream and returns its two ends.
func (p *muxPair) open(t *testing.T) (router, run *muxStream) {
	t.Helper()
	router, err := p.router.open(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case run = <-p.taken:
	case <-time.After(5 * time.Second):
		t.Fatal("the run's end took no stream")
	}
	if run.id != router.id {
		t.Fatalf("the run took stream %d for the router's %d", run.id, router.id)
	}
	return router, run
}

// carries has from's end send what to's end reads.
func carries(t *testing.T, from, to *muxStream, what string) {
	t.Helper()
	if _, err := from.Write([]byte(what)); err != nil {
		t.Fatalf("writing %q: %v", what, err)
	}
	got := make([]byte, len(what))
	_ = to.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(to, got); err != nil || string(got) != what {
		t.Fatalf("read %q, %v; want %q", got, err, what)
	}
	_ = to.SetReadDeadline(time.Time{})
}

// timedOut reports a deadline's error, as a net.Conn's caller tells one.
func timedOut(err error) bool {
	var timeout net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) && errors.As(err, &timeout) && timeout.Timeout()
}

// pending runs call on a goroutine of its own and returns where its error arrives.
func pending(call func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	return done
}

// within is what arrives on done, or a failure once the call has blocked too long.
func within(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("%s is still blocked", what)
		return nil
	}
}

// rawPeer is the far end of a mux's control connection played by hand, frame by frame.
type rawPeer struct {
	t    *testing.T
	conn net.Conn
}

func (r rawPeer) send(kind link.MessageType, id uint32, body ...byte) {
	r.t.Helper()
	if _, err := r.conn.Write(streamFrame(kind, id, body...)); err != nil {
		r.t.Fatal(err)
	}
}

// streamFrame is one of stream id's frames as its far end writes it.
func streamFrame(kind link.MessageType, id uint32, body ...byte) []byte {
	return frames(kind, append(binary.BigEndian.AppendUint32(nil, id), body...))
}

// next is the next frame the mux wrote: its kind, the stream it names and the rest.
func (r rawPeer) next() (link.MessageType, uint32, []byte) {
	r.t.Helper()
	_ = r.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg, err := link.Decode(r.conn)
	if err != nil || len(msg.Payload) < muxID {
		r.t.Fatalf("the mux wrote %v, %v; want a stream's frame", msg, err)
	}
	return msg.Type, binary.BigEndian.Uint32(msg.Payload), msg.Payload[muxID:]
}

// wants reads the mux's next frame, which must be kind's, naming id and carrying body.
func (r rawPeer) wants(kind link.MessageType, id uint32, body ...byte) {
	r.t.Helper()
	if k, i, b := r.next(); k != kind || i != id || !bytes.Equal(b, body) {
		r.t.Fatalf("the mux wrote %#x for stream %d carrying %v; want %#x for %d carrying %v", k, i, b, kind, id, body)
	}
}

// take plays a run taking the stream m opens, and returns m's end of it.
func (r rawPeer) take(m *mux) *muxStream {
	r.t.Helper()
	var s *muxStream
	opened := pending(func() (err error) { s, err = m.open(5 * time.Second); return err })
	kind, id, _ := r.next()
	if kind != MsgTunnelOpen {
		r.t.Fatalf("the mux wrote %#x, want a stream opened", kind)
	}
	r.send(MsgTunnelAccept, id)
	if err := within(r.t, "the open", opened); err != nil {
		r.t.Fatal(err)
	}
	return s
}

// TestStreamsCarryInterleavedPayloadsIntactBothWays: many streams at once on one
// control connection each carry their own bytes whole and in order, both ways, in
// writes and reads of sizes on either side of a chunk and of a window.
func TestStreamsCarryInterleavedPayloadsIntactBothWays(t *testing.T) {
	t.Parallel()
	const streams, seed = 12, 20260511
	chunk, window := parameter.NetworkTunnelChunk, parameter.NetworkTunnelStreamWindow
	edges := []int{1, chunk - 1, chunk, chunk + 1, window - 1, window, window + 1}
	// source seeds what stream id carries one way, and the sizes each end moves it in.
	source := func(id uint32, toRun bool, part uint64) *rand.Rand {
		if toRun {
			part += 3
		}
		return rand.New(rand.NewPCG(seed, uint64(id)<<8|part))
	}
	payload := func(id uint32, toRun bool) []byte {
		r := source(id, toRun, 0)
		b := make([]byte, 256<<10+r.IntN(128<<10))
		for i := 0; i+8 <= len(b); i += 8 {
			binary.LittleEndian.PutUint64(b[i:], r.Uint64())
		}
		return b
	}
	size := func(r *rand.Rand) int {
		if r.IntN(2) == 0 {
			return edges[r.IntN(len(edges))]
		}
		return 1 + r.IntN(2*window)
	}
	var moving sync.WaitGroup
	// move writes what s sends its peer and checks what it reads against what the peer sends.
	move := func(s *muxStream, toRun bool) {
		_ = s.SetDeadline(time.Now().Add(time.Minute))
		moving.Add(2)
		go func() {
			defer moving.Done()
			left, r := payload(s.id, toRun), source(s.id, toRun, 1)
			for len(left) > 0 {
				n, err := s.Write(left[:min(size(r), len(left))])
				if err != nil {
					t.Errorf("stream %d, to the run %t: writing with %d bytes left: %v", s.id, toRun, len(left), err)
					return
				}
				left = left[n:]
			}
			if err := s.CloseWrite(); err != nil {
				t.Errorf("stream %d, to the run %t: ending its writes: %v", s.id, toRun, err)
			}
		}()
		go func() {
			defer moving.Done()
			want, r := payload(s.id, !toRun), source(s.id, !toRun, 2)
			buf, got := make([]byte, 2*window), 0
			for {
				n, err := s.Read(buf[:size(r)])
				if got+n > len(want) || !bytes.Equal(buf[:n], want[got:got+n]) {
					t.Errorf("stream %d, to the run %t: the %d bytes read at %d of %d are not the ones sent", s.id, !toRun, n, got, len(want))
					return
				}
				if got += n; err != nil {
					if err != io.EOF || got != len(want) {
						t.Errorf("stream %d, to the run %t: read %d of %d bytes, then %v", s.id, !toRun, got, len(want), err)
					}
					return
				}
			}
		}()
	}
	p := newMuxPair(t)
	for range streams {
		moving.Go(func() {
			s, err := p.router.open(5 * time.Second)
			if err != nil {
				t.Errorf("opening: %v", err)
				return
			}
			move(s, true)
			move(<-p.taken, false)
		})
	}
	moving.Wait()
}

// TestAStalledStreamBlocksOnlyItsOwnWriter: a stream whose reader reads nothing
// takes the window it granted and no more, its writer waiting, to its deadline's
// timeout; meanwhile another stream and the keep still pass, and once the reader
// reads, the writer writes on.
func TestAStalledStreamBlocksOnlyItsOwnWriter(t *testing.T) {
	t.Parallel()
	window := parameter.NetworkTunnelStreamWindow
	p := newMuxPair(t)
	stalled, unread := p.open(t)
	near, far := p.open(t)
	var wrote int
	blocked := pending(func() (err error) { wrote, err = stalled.Write(make([]byte, 2*window)); return err })
	eventually(t, "the writer out of credit", func() bool {
		stalled.mu.Lock()
		defer stalled.mu.Unlock()
		return stalled.sendCredit == 0
	})
	carries(t, near, far, "ping")
	carries(t, far, near, "pong")
	if err := p.run.send(MsgTunnelKeep, nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case kind := <-p.control:
		if kind != MsgTunnelKeep {
			t.Fatalf("the router's end read %#x, want the keep", kind)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the keep did not pass a stalled stream")
	}
	_ = stalled.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
	if err := within(t, "the stalled stream's write", blocked); wrote != window || !timedOut(err) {
		t.Fatalf("the stalled stream's writer sent %d bytes, then %v; want the window's %d, then its deadline", wrote, err, window)
	}
	_ = stalled.SetWriteDeadline(time.Now().Add(5 * time.Second))
	read := pending(func() error { _, err := io.CopyN(io.Discard, unread, int64(window)); return err })
	if _, err := stalled.Write(make([]byte, window)); err != nil {
		t.Fatalf("the writer whose reader read the window: %v", err)
	}
	if err := within(t, "the reader", read); err != nil {
		t.Fatal(err)
	}
}

// TestAStreamsDeadlinesAndItsCloseEndItsPendingCalls: a read or a write past its
// deadline ends with a timeout, at once where it had passed and as it passes where
// it was set while the call blocked; one cleared bounds nothing; and Close ends the
// calls pending on its stream, whose peer reads what was sent and then the end.
func TestAStreamsDeadlinesAndItsCloseEndItsPendingCalls(t *testing.T) {
	t.Parallel()
	window := parameter.NetworkTunnelStreamWindow
	p := newMuxPair(t)
	near, far := p.open(t)
	_ = near.SetReadDeadline(time.Now().Add(-time.Second))
	if _, err := near.Read(make([]byte, 1)); !timedOut(err) {
		t.Fatalf("a read past its deadline: %v", err)
	}
	_ = near.SetReadDeadline(time.Time{})
	carries(t, far, near, "after the deadline was cleared")

	// Out of credit, its peer reading nothing, a write blocks as a read with nothing to read does.
	if _, err := near.Write(make([]byte, window)); err != nil {
		t.Fatal(err)
	}
	calls := func() (read, write <-chan error) {
		read = pending(func() error { _, err := near.Read(make([]byte, 1)); return err })
		write = pending(func() error { _, err := near.Write([]byte{1}); return err })
		time.Sleep(50 * time.Millisecond) // both block before what ends them
		return read, write
	}
	read, write := calls()
	_ = near.SetDeadline(time.Now().Add(50 * time.Millisecond))
	if r, w := within(t, "the read", read), within(t, "the write", write); !timedOut(r) || !timedOut(w) {
		t.Fatalf("a deadline set while they blocked ended the read with %v and the write with %v", r, w)
	}
	_ = near.SetDeadline(time.Time{})
	read, write = calls()
	if err := near.Close(); err != nil {
		t.Fatal(err)
	}
	if r, w := within(t, "the read", read), within(t, "the write", write); !errors.Is(r, net.ErrClosed) || !errors.Is(w, net.ErrClosed) {
		t.Fatalf("Close ended the pending read with %v and the write with %v", r, w)
	}
	eventually(t, "the peer told of the close", func() bool {
		far.mu.Lock()
		defer far.mu.Unlock()
		return far.gone
	})
	_ = far.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := io.Copy(io.Discard, far); n != int64(window) || err != nil {
		t.Fatalf("the peer of a closed stream read %d bytes, then %v; want the %d sent, then its end", n, err, window)
	}
}

// TestAHalfClosedStreamIsReadToItsEndAndWrittenBack: an end that finishes writing
// writes no more; its peer reads what was sent and then the end, and still writes
// back what the first reads.
func TestAHalfClosedStreamIsReadToItsEndAndWrittenBack(t *testing.T) {
	t.Parallel()
	p := newMuxPair(t)
	near, far := p.open(t)
	if _, err := near.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err := near.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := near.Write([]byte("more")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("a write after the end of writing: %v", err)
	}
	_ = far.SetReadDeadline(time.Now().Add(5 * time.Second))
	if got, err := io.ReadAll(far); err != nil || string(got) != "request" {
		t.Fatalf("the peer read %q, %v; want what was sent, then its end", got, err)
	}
	carries(t, far, near, "answer")
	if err := far.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = near.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := near.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("after both ends finished writing the first read %d bytes, %v", n, err)
	}
}

// TestADoorCarriesAsManyStreamsAsItMay: past NetworkTunnelStreams the hub refuses to
// open the next as full, until either end closes one, which frees its place; and a
// run's end, its router opening one more than that, resets it.
func TestADoorCarriesAsManyStreamsAsItMay(t *testing.T) {
	t.Parallel()
	most := parameter.NetworkTunnelStreams
	r := startDoorRouter(t, 1)
	published, taken := make(chan string, 4), make(chan net.Conn, most)
	tunnel := &DoorTunnel{Router: r.addr}
	go tunnel.Run(t.Context(), func(door string) { published <- door }, func(conn net.Conn) { taken <- conn }, nil)
	<-published
	var near, far []net.Conn
	full := func() bool {
		s, _, err := r.hub.Open(tunnel.Held().ID, 5*time.Second)
		if err == nil {
			near, far = append(near, s), append(far, <-taken)
			return false
		}
		if refused := new(*Refusal); !errors.As(err, refused) || (*refused).Code != RefusalFull {
			t.Fatalf("opening a stream past the door's most: %v", err)
		}
		return true
	}
	for len(near) < most {
		if full() {
			t.Fatalf("the door carrying %d streams took no other, of the %d it may", len(near), most)
		}
	}
	if !full() {
		t.Fatalf("the door took a stream past the %d it carries", most)
	}
	_ = near[0].Close()
	if full() || !full() {
		t.Fatal("a stream the router's end closed did not free one place")
	}
	_ = far[1].Close()
	eventually(t, "the place of a stream the run's end closed", func() bool { return !full() })

	conn, wire := tcpPair(t)
	go newMux(conn).serve(nil, func(net.Conn) {})
	router, took := rawPeer{t, wire}, 0
	for id := range uint32(most + 1) {
		router.send(MsgTunnelOpen, id+1)
	}
	for range most + 1 {
		switch kind, id, _ := router.next(); {
		case kind == MsgTunnelAccept && id <= uint32(most):
			took++
		case kind != MsgTunnelClose || id != uint32(most+1):
			t.Fatalf("the run's end answered %#x for stream %d", kind, id)
		}
	}
	if took != most {
		t.Fatalf("the run's end took %d streams, want the %d a door carries", took, most)
	}
}

// TestEveryStreamEndsWithItsControlConnection: once the control connection ends,
// closed under it or ended by its router, every call pending on a stream of either
// end fails, a new one fails at once, no stream is held, and no goroutine is left.
func TestEveryStreamEndsWithItsControlConnection(t *testing.T) {
	// Not parallel: it counts the process's goroutines.
	for _, c := range []struct {
		name string
		end  func(*muxPair) error
	}{
		{"closed under its run", func(p *muxPair) error { return p.run.conn.Close() }},
		{"ended by its router", func(p *muxPair) error {
			p.ending.Store(true)
			return p.run.send(MsgTunnelEnd, nil, nil)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := runtime.NumGoroutine()
			p := newMuxPair(t)
			var calls []<-chan error
			var streams []*muxStream
			for range 4 {
				a, b := p.open(t)
				for _, s := range []*muxStream{a, b} {
					streams = append(streams, s)
					calls = append(calls, pending(func() error { _, err := s.Read(make([]byte, 1)); return err }))
				}
			}
			if err := c.end(p); err != nil {
				t.Fatal(err)
			}
			for i, call := range calls {
				if err := within(t, "a pending read", call); !errors.Is(err, errControlEnded) {
					t.Fatalf("call %d pending as the connection ended: %v", i, err)
				}
			}
			for range 2 {
				if err := within(t, "an end's reader", p.ended); err == nil {
					t.Fatal("a reader returned no reason for its connection's end")
				}
			}
			for _, s := range streams {
				if _, err := s.Write([]byte{1}); !errors.Is(err, errControlEnded) {
					t.Fatalf("a write after the connection ended: %v", err)
				}
			}
			if _, err := p.router.open(time.Second); !errors.Is(err, ErrDoorUnanswered) {
				t.Fatalf("opening a stream after the connection ended: %v", err)
			}
			for _, m := range []*mux{p.router, p.run} {
				m.mu.Lock()
				held := len(m.streams)
				m.mu.Unlock()
				if held != 0 {
					t.Fatalf("an end holds %d streams after its connection ended", held)
				}
			}
			for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					stacks := make([]byte, 1<<16)
					t.Fatalf("%d goroutines after the connection ended, %d before it was made:\n%s",
						runtime.NumGoroutine(), before, stacks[:runtime.Stack(stacks, true)])
				}
			}
		})
	}
}

// TestAPeerBreakingAStreamsRulesResetsThatStreamAlone: bytes past the credit a
// stream granted or after its sender's half-close, and credit past the window, fail
// that stream and tell the peer so; an id never opened is answered the same; and a
// stream that kept the rules carries its bytes throughout.
func TestAPeerBreakingAStreamsRulesResetsThatStreamAlone(t *testing.T) {
	t.Parallel()
	chunk, window := parameter.NetworkTunnelChunk, parameter.NetworkTunnelStreamWindow
	conn, wire := tcpPair(t)
	m := newMux(conn)
	go m.serve(nil, nil)
	peer := rawPeer{t, wire}
	sound := peer.take(m)
	carriesStill := func(when string) {
		t.Helper()
		peer.send(MsgTunnelData, sound.id, 'a')
		_ = sound.SetReadDeadline(time.Now().Add(5 * time.Second))
		if n, err := sound.Read(make([]byte, 2)); n != 1 || err != nil {
			t.Fatalf("after %s, the stream that kept the rules read %d bytes, %v", when, n, err)
		}
		if _, err := sound.Write([]byte{'b'}); err != nil {
			t.Fatalf("after %s, the stream that kept the rules wrote: %v", when, err)
		}
		peer.wants(MsgTunnelData, sound.id, 'b')
	}
	for _, c := range []struct {
		name   string
		breaks func(id uint32)
	}{
		{"bytes past its credit", func(id uint32) {
			for sent := 0; sent <= window; sent += chunk {
				peer.send(MsgTunnelData, id, make([]byte, chunk)...)
			}
		}},
		{"bytes after its half-close", func(id uint32) {
			peer.send(MsgTunnelClose, id, closeHalf)
			peer.send(MsgTunnelData, id, 1)
		}},
		{"credit past the window", func(id uint32) { peer.send(MsgTunnelWindow, id, 0, 0, 0, 1) }},
	} {
		s := peer.take(m)
		c.breaks(s.id)
		peer.wants(MsgTunnelClose, s.id, closeWhole)
		_, read := s.Read(make([]byte, 1))
		_, write := s.Write([]byte{1})
		if !errors.Is(read, errStreamReset) || !errors.Is(write, errStreamReset) {
			t.Fatalf("%s: the stream read %v and wrote %v; want it reset", c.name, read, write)
		}
		m.mu.Lock()
		held := m.streams[s.id]
		m.mu.Unlock()
		if held != nil {
			t.Fatalf("%s: the stream reset is still held", c.name)
		}
		carriesStill(c.name)
	}
	peer.send(MsgTunnelData, 1000, 1)
	peer.wants(MsgTunnelClose, 1000, closeWhole)
	carriesStill("an id never opened")
}

// TestAPeerThatReadsNothingDoesNotHoldTheReader: owed more resets than it holds by
// a peer that reads none of them, the reader reads on, never writing itself: bytes
// the peer sent a stream after them arrive. The peer is a pipe, which takes none of
// them: over loopback TCP its own bytes can stall in the kernel (agent notes, Tests).
func TestAPeerThatReadsNothingDoesNotHoldTheReader(t *testing.T) {
	t.Parallel()
	conn, wire := net.Pipe()
	t.Cleanup(func() { _, _ = conn.Close(), wire.Close() })
	m := newMux(conn)
	go m.serve(nil, nil)
	peer := rawPeer{t, wire}
	s := peer.take(m)
	var unopened bytes.Buffer
	for id := range uint32(2 * muxOwed) {
		_ = link.NewMessage(MsgTunnelData, binary.BigEndian.AppendUint32(nil, 1000+id)).Encode(&unopened)
	}
	_ = wire.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := wire.Write(unopened.Bytes()); err != nil {
		t.Fatalf("the reader stopped reading: %v", err)
	}
	peer.send(MsgTunnelData, s.id, 'a')
	_ = s.SetReadDeadline(time.Now().Add(3 * time.Second))
	if n, err := s.Read(make([]byte, 2)); n != 1 || err != nil {
		t.Fatalf("the stream read %d bytes, %v; want the byte sent after the frames its peer was owed for", n, err)
	}
}

// TestAStreamIdIsNeverUsedTwice: a router's end opens each stream under a higher id
// than any before, a closed one's never again, taken as its open is written so the
// run reads them rising, and ends the connection once none is left; a run's end ends
// it on an open that names an id used before.
func TestAStreamIdIsNeverUsedTwice(t *testing.T) {
	t.Parallel()
	p := newMuxPair(t)
	first, _ := p.open(t)
	_ = first.Close()
	second, _ := p.open(t)
	if second.id <= first.id {
		t.Fatalf("a stream was opened as %d after %d was closed", second.id, first.id)
	}
	// An id is taken only with the writer held for its open, so opens that race still
	// reach the run in the order of their ids.
	p.router.write.Lock()
	racing := pending(func() error { _, err := p.router.open(5 * time.Second); return err })
	time.Sleep(50 * time.Millisecond)
	p.router.mu.Lock()
	taken := p.router.last
	p.router.mu.Unlock()
	p.router.write.Unlock()
	if err := within(t, "the open", racing); err != nil || taken != second.id {
		t.Fatalf("an open waiting on the writer took id %d after %d, then %v; want none taken before its frame", taken, second.id, err)
	}
	p.router.mu.Lock()
	p.router.last = math.MaxUint32
	p.router.mu.Unlock()
	if _, err := p.router.open(time.Second); !errors.Is(err, ErrDoorUnanswered) {
		t.Fatalf("opening a stream with no id left: %v", err)
	}
	if a, b := within(t, "a reader", p.ended), within(t, "a reader", p.ended); !errors.Is(a, errMuxSpent) && !errors.Is(b, errMuxSpent) {
		t.Fatalf("with no id left the readers ended with %v and %v; want the connection ended for it", a, b)
	}

	conn, wire := tcpPair(t)
	router := rawPeer{t, wire}
	ended := pending(func() error { return newMux(conn).serve(nil, func(net.Conn) {}) })
	router.send(MsgTunnelOpen, 7)
	router.wants(MsgTunnelAccept, 7)
	router.send(MsgTunnelOpen, 7)
	if err := within(t, "the run's reader", ended); !errors.Is(err, errMuxFrame) {
		t.Fatalf("an open naming an id used before ended the reader with %v", err)
	}
}

// TestAPanicInTheReaderEndsEveryStream: a control connection whose reader panics ends as
// one that was lost does, no stream left waiting on frames nobody reads.
func TestAPanicInTheReaderEndsEveryStream(t *testing.T) {
	t.Parallel()
	conn, wire := tcpPair(t)
	peer, m := rawPeer{t, wire}, newMux(conn)
	go func() {
		defer func() { _ = recover() }()
		_ = m.serve(func(*link.Message) error { panic("read past its end") }, nil)
	}()
	s := peer.take(m)
	read := pending(func() error { _, err := s.Read(make([]byte, 1)); return err })
	if err := link.NewMessage(MsgTunnelKeep, nil).Encode(wire); err != nil {
		t.Fatal(err)
	}
	if err := within(t, "the stream's read", read); !errors.Is(err, errControlEnded) {
		t.Fatalf("a stream whose connection's reader panicked reads %v", err)
	}
}

// streamKinds are the frames that name a stream, which their payload opens with.
var streamKinds = []link.MessageType{MsgTunnelOpen, MsgTunnelAccept, MsgTunnelData, MsgTunnelWindow, MsgTunnelClose}

// TestAFrameNothingCanTakeEndsItsConnection: a stream's frame whose payload holds no
// whole id is nobody's, a door's own past MaxTunnelFrame is none it sends, and an open
// names whole leaves, as many as a route may show: each other ends the connection, the
// first rather than a read past its end.
func TestAFrameNothingCanTakeEndsItsConnection(t *testing.T) {
	t.Parallel()
	open := func(leaves int) *link.Message {
		return link.NewMessage(MsgTunnelOpen, append([]byte{0, 0, 0, 1}, make([]byte, leaves)...))
	}
	frames := []*link.Message{open(sha256.Size - 1), open((MaxLeaves + 1) * sha256.Size),
		link.NewMessage(MsgTunnelKeep, make([]byte, MaxTunnelFrame+1)), link.NewMessage(MsgTunnelState, make([]byte, MaxTunnelFrame+1))}
	for _, kind := range streamKinds {
		frames = append(frames, link.NewMessage(kind, make([]byte, muxID-1)))
	}
	for _, msg := range frames {
		conn, wire := tcpPair(t)
		ended := pending(func() error { return newMux(conn).serve(nil, func(net.Conn) {}) })
		if err := msg.Encode(wire); err != nil {
			t.Fatal(err)
		}
		if err := within(t, fmt.Sprintf("the reader sent %d bytes of %#x", len(msg.Payload), msg.Type), ended); !errors.Is(err, errMuxFrame) {
			t.Fatalf("%d bytes of %#x ended the reader with %v", len(msg.Payload), msg.Type, err)
		}
	}
}

// FuzzAStreamReadsWhatItsFramesCarriedWithinItsWindow: whatever a far end writes on the
// control connection, at a run's end, whose streams it opens, or at a router's, a stream
// holds a window at most and reads what its data frames carried, then its end; a frame
// that breaks its rules resets it alone, no more stand than a door carries, and the
// connection ends early only for a frame nothing can take.
func FuzzAStreamReadsWhatItsFramesCarriedWithinItsWindow(f *testing.F) {
	const window = parameter.NetworkTunnelStreamWindow
	open := func(id uint32) []byte { return streamFrame(MsgTunnelOpen, id) }
	accept := func(id uint32) []byte { return streamFrame(MsgTunnelAccept, id) }
	data := func(id uint32, n int) []byte {
		body := make([]byte, n)
		for i := range body {
			body[i] = byte(i / 7)
		}
		return streamFrame(MsgTunnelData, id, body...)
	}
	grant := func(id, n uint32) []byte {
		return streamFrame(MsgTunnelWindow, id, binary.BigEndian.AppendUint32(nil, n)...)
	}
	half := func(id uint32) []byte { return streamFrame(MsgTunnelClose, id, closeHalf) }
	whole := func(id uint32) []byte { return streamFrame(MsgTunnelClose, id, closeWhole) }
	state := func(n int) []byte { return frames(MsgTunnelState, make([]byte, n)) }
	// Two streams stand as a script begins, fresh or spent: 16 bytes of the first's credit
	// left past what it was granted back and 8 of the second's window, so that a short
	// script, which an engine is quick with, reaches each edge.
	spend := slices.Concat(data(1, window-16), data(1, 16), data(1, 3*window/4-20), data(2, window-8))
	var rest []byte // the streams a door carries beside them
	for id := range uint32(parameter.NetworkTunnelStreams - 2) {
		rest = append(rest, open(id+3)...)
	}
	const past = parameter.NetworkTunnelStreams + 1
	for _, script := range [][]byte{
		slices.Concat(accept(1), data(1, 5), data(1, 0), frames(MsgTunnelKeep, []byte{}), data(1, 9), half(1), whole(1)),
		slices.Concat(data(2, 8), data(1, 16), half(2)), // to the byte
		slices.Concat(data(2, 9), data(1, 3)),
		slices.Concat(data(1, 17), data(2, 3)),
		slices.Concat(half(1), data(1, 1), data(1, 1)),
		slices.Concat(whole(2), data(2, 1), whole(1), open(3), data(3, 1)),
		slices.Concat(grant(1, 0), data(1, 3), grant(1, 1), whole(1)),
		slices.Concat(streamFrame(MsgTunnelWindow, 1, 0, 0), open(4)),
		slices.Concat(data(9, 3), grant(9, 1), half(9), whole(9), accept(9), open(9), data(9, 3)),
		slices.Concat(rest, open(past), data(past, 3), whole(1), open(past+1), data(past+1, 3)),
		slices.Concat(open(3), data(3, 1), open(3)),
		data(1, 5)[:link.HeaderSize+muxID+2],
		frames(MsgTunnelData, []byte{0, 0, 1}),
		slices.Concat(state(MaxTunnelFrame), data(1, 1)),
		slices.Concat(state(MaxTunnelFrame+1), data(1, 1)),
	} {
		for _, spent := range []bool{false, true} {
			f.Add(script, true, spent)
			f.Add(script, false, spent)
		}
	}
	f.Fuzz(func(t *testing.T, script []byte, run, spent bool) {
		if spent {
			script = slices.Concat(spend, script)
		}
		if run {
			script = slices.Concat(open(1), open(2), script)
		}
		// A bubble has no clock but its own, and ends once every goroutine in it has.
		synctest.Test(t, func(t *testing.T) { playFarEnd(t, script, run) })
	})
}

// playFarEnd writes script to a mux a frame at a time, each once the mux is done with the
// one before, and holds the stream it names to what its frames said of it; a router's end
// has opened two. At each of its frames a stream of an odd id reads half of what waits for
// it, and one of an even id reads nothing until its end.
func playFarEnd(t *testing.T, script []byte, run bool) {
	const most, window = parameter.NetworkTunnelStreams, parameter.NetworkTunnelStreamWindow
	near, far := net.Pipe()
	defer far.Close()
	m := newMux(near)
	// stream is one of m's as its far end has it: the credit it was given and did not spend,
	// what it sent that the stream has yet to read, and whether it finished writing.
	type stream struct {
		*muxStream
		credit int
		unread []byte
		fin    bool
	}
	streams, last := map[uint32]*stream{}, uint32(0)
	go func() {
		for msg, err := link.Decode(far); err == nil; msg, err = link.Decode(far) {
			if msg.Type == MsgTunnelWindow {
				streams[binary.BigEndian.Uint32(msg.Payload)].credit += int(binary.BigEndian.Uint32(msg.Payload[muxID:]))
			}
		}
	}()
	var took *muxStream
	taken := func(conn net.Conn) { took = conn.(*muxStream) }
	if !run {
		taken = nil
	}
	ended := pending(func() error { return m.serve(nil, taken) })
	for !run && len(streams) < 2 {
		s, err := m.next()
		if err != nil {
			t.Fatal(err)
		}
		streams[s.id] = &stream{muxStream: s, credit: window}
	}
	reads := func(s *stream, n int) {
		t.Helper()
		got := make([]byte, n)
		if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, s.unread[:n]) {
			t.Fatalf("stream %d read %d bytes, %v, that are not the next its frames carried", s.id, n, err)
		}
		s.unread = s.unread[n:]
	}
	ends := func(s *stream, want error) {
		t.Helper()
		if n, err := s.Read(make([]byte, 1)); n != 0 || !errors.Is(err, want) {
			t.Fatalf("stream %d read %d bytes, %v, past the last its frames carried, want %v", s.id, n, err, want)
		}
	}
	for in := bytes.NewReader(script); ; {
		at := len(script) - in.Len()
		msg, err := link.Decode(in)
		_, _ = far.Write(script[at : len(script)-in.Len()])
		if err != nil {
			break // the script's end, or a frame it cuts short
		}
		synctest.Wait()
		var id uint32
		var body []byte
		named := slices.Contains(streamKinds, msg.Type)
		none := named && len(msg.Payload) < muxID || !named && len(msg.Payload) > MaxTunnelFrame
		if named && !none {
			id, body = binary.BigEndian.Uint32(msg.Payload), msg.Payload[muxID:]
		}
		opens := run && msg.Type == MsgTunnelOpen
		if none || opens && id <= last {
			if err := <-ended; !errors.Is(err, errMuxFrame) {
				t.Fatalf("%d bytes of %#x, which nothing can take, ended the connection with %v", len(msg.Payload), msg.Type, err)
			}
			return
		}
		if opens {
			last = id
		}
		switch s := streams[id]; {
		case opens && len(streams) < most:
			streams[id] = &stream{muxStream: took, credit: window}
		case s == nil: // it names no stream that stands
		case msg.Type == MsgTunnelData && (s.fin || len(body) > s.credit),
			msg.Type == MsgTunnelWindow && !bytes.Equal(body, make([]byte, 4)): // this end wrote nothing to be granted back
			ends(s, errStreamReset)
			delete(streams, id)
		case msg.Type == MsgTunnelData:
			s.credit, s.unread = s.credit-len(body), append(s.unread, body...)
		case msg.Type == MsgTunnelClose && bytes.Equal(body, []byte{closeHalf}):
			s.fin = true
		case msg.Type == MsgTunnelClose:
			reads(s, len(s.unread))
			ends(s, io.EOF)
			delete(streams, id)
		}
		if len(m.streams) != len(streams) || len(streams) > most {
			t.Fatalf("%d streams stand after %#x for stream %d, want %d", len(m.streams), msg.Type, id, len(streams))
		}
		if s := streams[id]; s != nil {
			if held := len(s.buf) - s.off; held != len(s.unread) || held > window {
				t.Fatalf("stream %d holds %d bytes, %d its frames carried and it has yet to read", id, held, len(s.unread))
			}
			if id%2 == 1 {
				reads(s, len(s.unread)/2)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(streams)) {
		s := streams[id]
		if reads(s, len(s.unread)); s.fin {
			ends(s, io.EOF)
		}
	}
	_ = far.Close()
	if err := <-ended; !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("the connection ended with %v before its far end did", err)
	}
}
