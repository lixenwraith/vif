package network

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// mux carries a door's dials as streams on its one control connection, so a run that
// publishes costs its address one connection: the router opens a stream for each
// dial it places, the run takes it, and each end's bytes ride frames beside the
// keeps, within a credit the far end grants as its reader reads. One goroutine
// reads (serve) and never writes; any writes, a frame at a time.
type mux struct {
	conn net.Conn

	// write is held for one frame, never across a wait for credit; frame is the
	// payload being written, and out joins it to its header in one write.
	write sync.Mutex
	out   *bufio.Writer
	frame []byte

	mu      sync.Mutex
	streams map[uint32]*muxStream
	last    uint32        // the highest id opened: ids rise, and none is used twice
	err     error         // why the connection ended
	empty   chan struct{} // set as it takes no more streams, closed once it holds none (finish)

	owed chan owed     // what the reader owes its peer, which settle writes
	done chan struct{} // closed as the connection ends
}

// owed is a frame the reader owes: a control frame of kind, or stream id's reset.
type owed struct {
	kind link.MessageType
	id   uint32
}

const (
	// muxID is the stream id a stream frame's payload opens with.
	muxID = 4
	// muxOwed bounds what the reader owes at once; more is dropped, a reset being
	// owed only to a peer that broke the rules.
	muxOwed = 16
	// muxWriteBuffer joins a frame's header and a small payload into one write; a
	// larger payload's rest follows in a second.
	muxWriteBuffer = 4 << 10
	// A close frame's last byte: the whole stream ended, or its sender's half alone.
	closeWhole, closeHalf = 0, 1
)

// errControlEnded fails a stream whose control connection ended and errStreamReset
// one whose peer broke its rules; errMuxFrame ends a connection that carried a
// frame nothing could take, a stream's that names none or a door's own past
// MaxTunnelFrame, and errMuxSpent one with no id left to open.
var (
	errControlEnded = errors.New("the door's control connection ended")
	errStreamReset  = errors.New("the door's stream was reset")
	errMuxFrame     = errors.New("the control connection carried a malformed frame")
	errMuxSpent     = errors.New("the control connection has opened every stream it can")
)

func newMux(conn net.Conn) *mux {
	return &mux{conn: conn, out: bufio.NewWriterSize(conn, muxWriteBuffer), streams: make(map[uint32]*muxStream),
		owed: make(chan owed, muxOwed), done: make(chan struct{})}
}

// send writes one frame whose payload is head then body, one writer at a time. A
// write that fails ends the connection, whose frames no longer align.
func (m *mux) send(kind link.MessageType, head, body []byte) error {
	m.write.Lock()
	defer m.write.Unlock()
	return m.sendLocked(kind, head, body)
}

func (m *mux) sendLocked(kind link.MessageType, head, body []byte) error {
	m.frame = append(append(m.frame[:0], head...), body...)
	_ = m.conn.SetWriteDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	err := link.NewMessage(kind, m.frame).Encode(m.out)
	if err == nil {
		err = m.out.Flush()
	}
	if err != nil {
		_ = m.fail(err)
		return errControlEnded
	}
	return nil
}

// sendTo writes one of stream id's frames: its id, then body.
func (m *mux) sendTo(id uint32, kind link.MessageType, body []byte) error {
	var head [muxID]byte
	binary.BigEndian.PutUint32(head[:], id)
	return m.send(kind, head[:], body)
}

// owe leaves a frame the reader owes its peer for settle to write, a keep's answer
// or stream id's reset: the reader never writes, so two ends' readers cannot wait
// on each other. Past muxOwed it is dropped.
func (m *mux) owe(kind link.MessageType, id uint32) {
	select {
	case m.owed <- owed{kind, id}:
	default:
	}
}

// settle writes what the reader owes until the connection ends.
func (m *mux) settle() {
	for {
		select {
		case f := <-m.owed:
			if f.id == 0 {
				_ = m.send(f.kind, nil, nil)
			} else {
				_ = m.sendTo(f.id, f.kind, []byte{closeWhole})
			}
		case <-m.done:
			return
		}
	}
}

// serve reads the control connection until it ends, as its one reader, and returns
// why: a stream's frames go to the stream, any other to control, and a stream the
// peer opens to taken, on a goroutine of its own. Every stream ends with it. A
// connection silent past NetworkTunnelKeepLost is gone.
func (m *mux) serve(control func(*link.Message) error, taken func(net.Conn)) error {
	defer m.fail(errControlEnded) // where it panicked: every other end has its cause
	go m.settle()
	for {
		_ = m.conn.SetReadDeadline(time.Now().Add(parameter.NetworkTunnelKeepLost))
		msg, err := link.Decode(m.conn)
		if err == nil {
			err = m.take(msg, control, taken)
		}
		if err != nil {
			return m.fail(err)
		}
	}
}

// take hands one frame on; an error ends the connection. A frame for a stream
// since forgotten is dropped, the end that forgot it having told the other or been
// told; one naming an id never opened is answered with that stream's reset.
func (m *mux) take(msg *link.Message, control func(*link.Message) error, taken func(net.Conn)) error {
	switch msg.Type {
	case MsgTunnelOpen, MsgTunnelAccept, MsgTunnelData, MsgTunnelWindow, MsgTunnelClose:
		if len(msg.Payload) < muxID {
			return errMuxFrame
		}
	default:
		switch {
		case len(msg.Payload) > MaxTunnelFrame:
			return errMuxFrame
		case control == nil:
			return nil
		}
		return control(msg)
	}
	id, body := binary.BigEndian.Uint32(msg.Payload), msg.Payload[muxID:]
	if msg.Type == MsgTunnelOpen {
		return m.opened(id, body, taken)
	}
	m.mu.Lock()
	s, never := m.streams[id], id > m.last
	m.mu.Unlock()
	switch {
	case s != nil:
		if over, broke := s.took(msg.Type, body); over {
			m.forget(id)
			if broke {
				m.owe(MsgTunnelClose, id)
			}
		}
	case never && msg.Type != MsgTunnelClose:
		m.owe(MsgTunnelClose, id)
	}
	return nil
}

// opened takes the stream the peer opened under id, at a run's end alone, and hands
// it to taken once the peer is told; past the most a door carries, or in one its run
// ended (finish), it is reset instead. An id that does not rise is no stream's, which
// ends the connection, as leaves of another form do.
func (m *mux) opened(id uint32, leaves []byte, taken func(net.Conn)) error {
	if taken == nil {
		return nil
	}
	shown := slices.Collect(slices.Chunk(slices.Clone(leaves), sha256.Size))
	m.mu.Lock()
	if id <= m.last || !validLeaves(shown) {
		m.mu.Unlock()
		return errMuxFrame
	}
	m.last = id
	var s *muxStream
	if m.err == nil && m.empty == nil && len(m.streams) < parameter.NetworkTunnelStreams {
		s = m.addLocked(id)
		s.accepted, s.leaves = true, shown
	}
	m.mu.Unlock()
	if s == nil {
		m.owe(MsgTunnelClose, id)
		return nil
	}
	go func() {
		if s.send(MsgTunnelAccept, nil) == nil {
			taken(s)
		}
	}()
	return nil
}

// open opens a stream, at a router's end alone, for a dial whose route shows it leaves,
// and waits timeout for the peer to take it: ErrDoorFull past the most a door carries,
// ErrDoorUnanswered where the peer did not take it in time, or cannot.
func (m *mux) open(timeout time.Duration, leaves ...[]byte) (*muxStream, error) {
	s, err := m.next(leaves...)
	if err != nil {
		return nil, err
	}
	if s.answered(timeout) {
		return s, nil
	}
	_ = s.Close()
	return nil, ErrDoorUnanswered
}

// next registers a stream under the next id and tells the peer, the writer held
// from the one to the other so that opens reach the peer in the order of their ids.
func (m *mux) next(leaves ...[]byte) (*muxStream, error) {
	m.write.Lock()
	defer m.write.Unlock()
	m.mu.Lock()
	switch spent := m.last == math.MaxUint32; {
	case m.err != nil || spent:
		m.mu.Unlock()
		if spent {
			_ = m.fail(errMuxSpent) // an id is never used twice, so its run publishes again
		}
		return nil, ErrDoorUnanswered
	case len(m.streams) >= parameter.NetworkTunnelStreams:
		m.mu.Unlock()
		return nil, ErrDoorFull
	}
	m.last++
	s := m.addLocked(m.last)
	m.mu.Unlock()
	var id [muxID]byte
	binary.BigEndian.PutUint32(id[:], s.id)
	if m.sendLocked(MsgTunnelOpen, id[:], slices.Concat(leaves...)) != nil {
		return nil, ErrDoorUnanswered
	}
	return s, nil
}

// addLocked registers a stream under id. Caller holds mu.
func (m *mux) addLocked(id uint32) *muxStream {
	s := &muxStream{m: m, id: id, recvCredit: parameter.NetworkTunnelStreamWindow, sendCredit: parameter.NetworkTunnelStreamWindow}
	s.wake.L = &s.mu
	m.streams[id] = s
	return s
}

// forget frees a stream's place: its frames are dropped from here.
func (m *mux) forget(id uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := len(m.streams)
	if delete(m.streams, id); m.empty != nil && held == 1 && len(m.streams) == 0 {
		close(m.empty)
	}
}

// finish has a run's end take no more streams; what it returns is closed once it
// holds none.
func (m *mux) finish() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.empty = make(chan struct{}); len(m.streams) == 0 {
		close(m.empty)
	}
	return m.empty
}

// fail ends the connection for cause, or for the first that ended it, which it
// returns: every stream on it fails at once and is forgotten. In a door its run ended
// each ends as the run's own close ends it, what it was sent still read.
func (m *mux) fail(cause error) error {
	m.mu.Lock()
	if m.err != nil {
		defer m.mu.Unlock()
		return m.err
	}
	m.err = cause
	streams := m.streams
	m.streams = nil
	close(m.done)
	m.mu.Unlock()
	_ = m.conn.Close()
	for _, s := range streams {
		if cause == errDoorEnded {
			s.took(MsgTunnelClose, nil)
			continue
		}
		s.mu.Lock()
		s.failLocked(errControlEnded)
		s.mu.Unlock()
	}
	return cause
}

// muxStream is one dial on a door, a net.Conn whose bytes ride the door's control
// connection: it has that connection's addresses and TLS state, and ends with it.
type muxStream struct {
	m      *mux
	id     uint32
	leaves [][]byte // what the router says its dial was shown, at the run's end; none unsaid

	writing sync.Mutex // one Write at a time, so two writers' chunks never interleave

	mu         sync.Mutex
	wake       sync.Cond // every change a blocked call waits on
	buf        []byte    // received and unread, from off
	off        int
	recvCredit int   // bytes the peer may still send, so buf holds a window at most
	consumed   int   // bytes read here that the peer was not granted back yet
	sendCredit int   // bytes this end may still send
	accepted   bool  // the peer took the stream
	rfin       bool  // the peer finished writing: reads drain what it sent, then end
	wfin       bool  // this end finished writing
	gone       bool  // the peer closed the stream
	closed     bool  // closed here
	err        error // why it failed: its control connection ended, or it was reset
	rd, wd     deadline
}

// deadline is one direction's: its timer wakes the stream's blocked calls as at
// passes, and they read at.
type deadline struct {
	at    time.Time
	timer *time.Timer
}

func (d *deadline) passed() bool { return !d.at.IsZero() && !time.Now().Before(d.at) }

func (d *deadline) stop() {
	if d.timer != nil {
		d.timer.Stop()
	}
}

func (s *muxStream) send(kind link.MessageType, body []byte) error {
	return s.m.sendTo(s.id, kind, body)
}

// failLocked ends the stream for err: its calls return it from here, and what it
// held unread is dropped. Caller holds mu.
func (s *muxStream) failLocked(err error) {
	if s.err == nil {
		s.err = err
	}
	s.buf, s.off = nil, 0
	s.wake.Broadcast()
}

// over is why the stream takes no call any more, nil while it does. Caller holds mu.
func (s *muxStream) over() error {
	if s.closed {
		return net.ErrClosed
	}
	return s.err
}

// took applies one of the peer's frames: over once the stream is done with, the
// peer having closed it or, broke, broken its rules, which resets it: bytes past
// its credit or after its half-close, or credit past the window.
func (s *muxStream) took(kind link.MessageType, body []byte) (over, broke bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch kind {
	case MsgTunnelAccept:
		s.accepted = true
	case MsgTunnelData:
		if broke = s.rfin || len(body) > s.recvCredit; !broke && s.over() == nil {
			s.recvCredit -= len(body)
			// Over what was read where no room is left after it, so buf grows to a window.
			if s.off > 0 && len(s.buf)+len(body) > cap(s.buf) {
				s.buf, s.off = s.buf[:copy(s.buf, s.buf[s.off:])], 0
			}
			s.buf = append(s.buf, body...)
		}
	case MsgTunnelWindow:
		room := int64(parameter.NetworkTunnelStreamWindow - s.sendCredit)
		if broke = len(body) != 4 || int64(binary.BigEndian.Uint32(body)) > room; !broke {
			s.sendCredit += int(binary.BigEndian.Uint32(body))
		}
	case MsgTunnelClose:
		if len(body) == 1 && body[0] == closeHalf {
			s.rfin = true
		} else {
			s.gone, over = true, true
		}
	}
	if broke {
		s.failLocked(errStreamReset)
		return true, true
	}
	s.wake.Broadcast()
	return over, false
}

// answered waits timeout for the peer to take the stream.
func (s *muxStream) answered(timeout time.Duration) bool {
	_ = s.SetReadDeadline(time.Now().Add(timeout))
	defer s.SetReadDeadline(time.Time{})
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.accepted && !s.gone && s.err == nil && !s.rd.passed() {
		s.wake.Wait()
	}
	return s.accepted
}

// Read returns what the peer sent, and io.EOF past the last of it once the peer
// finished writing or closed. What it reads is credit the peer is granted back, a
// half window at a time.
func (s *muxStream) Read(p []byte) (int, error) {
	n, grant, err := s.read(p)
	if grant > 0 {
		var credit [4]byte
		binary.BigEndian.PutUint32(credit[:], uint32(grant))
		_ = s.send(MsgTunnelWindow, credit[:])
	}
	return n, err
}

func (s *muxStream) read(p []byte) (n, grant int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		switch {
		case s.over() != nil:
			return 0, 0, s.over()
		case s.rd.passed():
			return 0, 0, os.ErrDeadlineExceeded
		case s.off < len(s.buf) || len(p) == 0:
			n = copy(p, s.buf[s.off:])
			if s.off += n; s.off == len(s.buf) {
				s.buf, s.off = s.buf[:0], 0
				if cap(s.buf) > parameter.NetworkTunnelChunk {
					s.buf = nil // a burst grew it, and a quiet stream holds no window
				}
			}
			if s.consumed += n; s.consumed >= parameter.NetworkTunnelStreamWindow/2 && !s.rfin && !s.gone {
				grant, s.consumed = s.consumed, 0
				s.recvCredit += grant
			}
			return n, grant, nil
		case s.rfin || s.gone:
			return 0, 0, io.EOF
		}
		s.wake.Wait()
	}
}

// Write sends p a chunk at a time, each within the credit the peer granted, which
// it waits for: a peer whose reader stalls blocks its writer and no other stream.
func (s *muxStream) Write(p []byte) (int, error) {
	s.writing.Lock()
	defer s.writing.Unlock()
	var n int
	for n < len(p) {
		chunk, err := s.credit(len(p) - n)
		if err == nil {
			err = s.send(MsgTunnelData, p[n:n+chunk])
		}
		if err != nil {
			return n, err
		}
		n += chunk
	}
	return n, nil
}

// credit waits until this end may send, and takes at most a chunk of want.
func (s *muxStream) credit(want int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		switch {
		case s.over() != nil:
			return 0, s.over()
		case s.wfin || s.gone:
			return 0, io.ErrClosedPipe
		case s.wd.passed():
			return 0, os.ErrDeadlineExceeded
		case s.sendCredit > 0:
			n := min(want, s.sendCredit, parameter.NetworkTunnelChunk)
			s.sendCredit -= n
			return n, nil
		}
		s.wake.Wait()
	}
}

// CloseWrite ends this end's writing: the peer reads what was sent and then the
// end, and may still write back.
func (s *muxStream) CloseWrite() error {
	s.mu.Lock()
	err, first := s.over(), !s.wfin && !s.gone
	if err == nil && first {
		s.wfin = true
		s.wake.Broadcast()
	}
	s.mu.Unlock()
	if err != nil || !first {
		return err
	}
	s.writing.Lock() // after the last chunk of a Write this ended
	defer s.writing.Unlock()
	return s.send(MsgTunnelClose, []byte{closeHalf})
}

// Close ends the stream and frees its place, unblocking its pending calls; the
// peer, still holding it, is told, and reads the end past what was sent.
func (s *muxStream) Close() error {
	s.mu.Lock()
	tell := s.over() == nil && !s.gone
	s.closed, s.buf, s.off = true, nil, 0
	s.rd.stop()
	s.wd.stop()
	s.wake.Broadcast()
	s.mu.Unlock()
	if tell {
		// Told before its place is free, so the peer forgets it before the next is opened.
		_ = s.send(MsgTunnelClose, []byte{closeWhole})
		s.m.forget(s.id)
	}
	return nil
}

// due sets d, waking a call blocked under the deadline it replaces.
func (s *muxStream) due(d *deadline, t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	d.at = t
	switch wait := time.Until(t); {
	case t.IsZero() || wait <= 0:
		d.stop()
	case d.timer == nil:
		d.timer = time.AfterFunc(wait, func() { s.expire(d) })
	default:
		d.timer.Reset(wait)
	}
	s.wake.Broadcast()
	return nil
}

// expire wakes the calls d's deadline ends, or waits on where it was moved since.
func (s *muxStream) expire(d *deadline) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wait := time.Until(d.at); !d.at.IsZero() && wait > 0 && !s.closed {
		d.timer.Reset(wait)
		return
	}
	s.wake.Broadcast()
}

func (s *muxStream) SetDeadline(t time.Time) error {
	if err := s.due(&s.rd, t); err != nil {
		return err
	}
	return s.due(&s.wd, t)
}

func (s *muxStream) SetReadDeadline(t time.Time) error  { return s.due(&s.rd, t) }
func (s *muxStream) SetWriteDeadline(t time.Time) error { return s.due(&s.wd, t) }
func (s *muxStream) LocalAddr() net.Addr                { return s.m.conn.LocalAddr() }
func (s *muxStream) RemoteAddr() net.Addr               { return s.m.conn.RemoteAddr() }

// NetConn is the control connection beneath, which a handshake reads a TLS binding from.
func (s *muxStream) NetConn() net.Conn { return s.m.conn }
