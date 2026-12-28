package network

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestASilentDialerDoesNotStallTheAcceptLoop: the handshake reads a socket the far
// end controls, so on the accept goroutine one dialer that connects and never writes
// would hold every other join for a whole ConnectTimeout, a denial for one socket.
func TestASilentDialerDoesNotStallTheAcceptLoop(t *testing.T) {
	t.Parallel()

	var admitted atomic.Int64
	cfg := DebugConfig(RoleHost, "127.0.0.1:0")
	cfg.ConnectTimeout = 30 * time.Second // long enough that a stall would fail the test
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) {
		// The silent dialer sends nothing, so this read never returns for it; a
		// dialer that writes a byte is served at once.
		one := make([]byte, 1)
		_ = conn.SetReadDeadline(time.Now().Add(cfg.ConnectTimeout))
		if _, err := conn.Read(one); err != nil {
			return 0, err
		}
		return PeerID(admitted.Add(1)), nil
	}

	tr := NewTransport(cfg)
	if err := tr.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = tr.Stop() }()

	addr := tr.Addr().String()
	silent, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial silent: %v", err)
	}
	defer silent.Close()

	// A talker behind it, whose handshake must not wait for the silent one to time
	// out.
	talker, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial talker: %v", err)
	}
	defer talker.Close()
	if _, err := talker.Write([]byte{1}); err != nil {
		t.Fatalf("write: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if tr.PeerCount() == 1 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("a talking dialer was not admitted while a silent one held a handshake")
}

// startTransport starts cfg's transport, stopped with the test.
func startTransport(t *testing.T, cfg *Config) *Transport {
	t.Helper()
	tr := NewTransport(cfg)
	if err := tr.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = tr.Stop() })
	return tr
}

// until waits for what a transport's goroutines bring about.
func until(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !ready(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain until %s", what)
		}
	}
}

// dialDoor opens a stream at one of a transport's doors, a WebSocket's upgraded. It
// reads nothing by itself, so a door that closes it politely has no answer.
func dialDoor(t *testing.T, door net.Addr) net.Conn {
	t.Helper()
	conn, err := Dial(door.String(), DefaultConfig())
	if err != nil {
		t.Fatalf("dial %s: %v", door, err)
	}
	t.Cleanup(func() { abort(conn) })
	return conn
}

// beneath is the socket under a dialed stream, read so that nothing answers a
// WebSocket's close.
func beneath(conn net.Conn) net.Conn {
	if ws, ok := conn.(interface{ NetConn() net.Conn }); ok {
		return ws.NetConn()
	}
	return conn
}

// dialSocket connects to a door's socket and says nothing on it.
func dialSocket(t *testing.T, door net.Addr) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(door.String(), "ws://"))
	if err != nil {
		t.Fatalf("dial %s: %v", door, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// slowClose is a stream whose Close ends its reads, says so, and returns only after
// until, as a tunnel's stream waits on the writer its siblings share.
type slowClose struct {
	net.Conn
	began func()
	once  sync.Once
	until <-chan struct{}
}

func (c *slowClose) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.began)
	<-c.until
	return err
}

// closingTogether is two streams, neither of whose Close returns until both are
// closing, so closing one after the other never ends.
func closingTogether(t *testing.T) (pair [2]net.Conn) {
	t.Helper()
	var closing sync.WaitGroup
	closing.Add(len(pair))
	both := make(chan struct{})
	go func() { closing.Wait(); close(both) }()
	for i := range pair {
		near, far := net.Pipe()
		t.Cleanup(func() { _ = far.Close() })
		pair[i] = &slowClose{Conn: near, began: closing.Done, until: both}
	}
	return pair
}

// addressed is a listener whose streams come from the addresses a test names, since
// not every platform has a second loopback address.
type addressed chan net.Conn

func (l addressed) Accept() (net.Conn, error) {
	if conn, open := <-l; open {
		return conn, nil
	}
	return nil, net.ErrClosed
}
func (l addressed) Close() error   { close(l); return nil }
func (l addressed) Addr() net.Addr { return &net.TCPAddr{} }

// streamFrom is a stream whose dialer shows host, and that dialer's end.
type streamFrom struct {
	net.Conn
	host string
}

func (c streamFrom) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.ParseIP(c.host), Port: 1} }

func dialFrom(t *testing.T, host string) (near, far net.Conn) {
	t.Helper()
	near, far = net.Pipe()
	t.Cleanup(func() { _ = far.Close() })
	return streamFrom{near, host}, far
}

// TestTheHandshakeBudgetIsBounded pins what a flood of silent dialers costs: this
// many goroutines and buffered readers, and no more, one address holding them all
// where it has no share. Past the budget a dial is refused rather than queued, because
// queueing would put the accept loop back behind a read the far end controls.
func TestTheHandshakeBudgetIsBounded(t *testing.T) {
	t.Parallel()

	release, refused := make(chan struct{}), make(chan error, 8)
	var inFlight atomic.Int64
	cfg := DebugConfig(RoleHost, "127.0.0.1:0")
	cfg.MaxHandshakes, cfg.HandshakeShare = 2, 0
	cfg.OnError = func(err error) { refused <- err }
	cfg.AcceptSession = func(net.Conn) (PeerID, error) {
		inFlight.Add(1)
		<-release
		return 0, errors.New("held")
	}
	tr := startTransport(t, cfg)
	defer close(release)

	for range cfg.MaxHandshakes {
		dialDoor(t, tr.Addr())
	}
	until(t, "the budget is held", func() bool { return inFlight.Load() == int64(cfg.MaxHandshakes) })
	for i := range 6 {
		dialDoor(t, tr.Addr())
		select {
		case <-refused:
		case <-time.After(2 * time.Second):
			t.Fatalf("dial %d past the budget was not refused", i+1)
		}
	}
	if got := inFlight.Load(); got != int64(cfg.MaxHandshakes) {
		t.Fatalf("%d handshakes ran at once, budget is %d", got, cfg.MaxHandshakes)
	}
}

// TestOneAddressLeavesHandshakesForTheOthers: an address holds its share of the
// handshakes in flight and no more, while another is served, and a stream that shows
// none is in no share, up to the budget; one that ends is its address's to use again.
func TestOneAddressLeavesHandshakesForTheOthers(t *testing.T) {
	t.Parallel()

	served, ended := make(chan struct{}, 8), make(chan error, 8)
	door := make(addressed)
	cfg := DebugConfig(RoleHost, "")
	cfg.PreboundListener = door
	cfg.MaxHandshakes, cfg.HandshakeShare = 7, 2
	cfg.OnError = func(err error) { ended <- err }
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) {
		served <- struct{}{}
		_, err := conn.Read(make([]byte, 1))
		return 0, err
	}
	startTransport(t, cfg)

	const a, b, c, none = "192.0.2.1", "192.0.2.2", "2001:db8::1", ""
	dial := func(host string) (far net.Conn, ok bool) {
		t.Helper()
		near, far := dialFrom(t, host)
		door <- near
		select {
		case <-served:
			return far, true
		case <-ended:
			return far, false
		case <-time.After(2 * time.Second):
			t.Fatalf("a dial from %s was neither served nor refused", host)
			return nil, false
		}
	}
	first, _ := dial(a)
	for i, tt := range []struct {
		host   string
		served bool
	}{{a, true}, {a, false}, {b, true}, {b, true}, {b, false}, {none, true}, {none, true}, {none, true}, {c, false}} {
		if _, ok := dial(tt.host); ok != tt.served {
			t.Fatalf("dial %d, from %s, was served: %t, want %t", i+2, tt.host, ok, tt.served)
		}
	}
	_ = first.Close()
	<-ended
	if _, ok := dial(a); !ok {
		t.Fatal("an address whose handshake ended was not served its next")
	}
}

// TestAFailedDialWaitsForItsCloseWithinAShare: a dial whose handshake failed gives that
// back and waits for its far end's close among the dials that do, so many of an address
// and in all; one past either is ended at once. A join's failure is reported, and one
// that only watches is its handler's to tell.
func TestAFailedDialWaitsForItsCloseWithinAShare(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ all, share int }{{8, 2}, {2, 0}} {
		var served, told atomic.Int32
		cfg := testConfigFor(RoleHost, "ws://127.0.0.1:0")
		cfg.MaxHandshakes, cfg.HandshakeShare = tt.all, tt.share
		cfg.OnError = func(error) { told.Add(1) }
		cfg.AcceptWatch = func(net.Conn) error { served.Add(1); return errors.New("refused") }
		cfg.AcceptSession = func(conn net.Conn) (PeerID, error) { return 0, cfg.AcceptWatch(conn) }
		tr := startTransport(t, cfg)
		for i, kind := range []MessageType{cfg.Kinds.Join, cfg.Kinds.Watch, cfg.Kinds.Join, cfg.Kinds.Watch} {
			conn := dialDoor(t, tr.Addr())
			if _, err := conn.Write([]byte{byte(kind)}); err != nil {
				t.Fatal(err)
			}
			n, _ := beneath(conn).Read(make([]byte, 1)) // its door's close frame, or its end alone
			if waits, want := n == 1, i < 2; waits != want || int(served.Load()) != i+1 {
				t.Fatalf("with %d places and a share of %d, dial %d is waited for: %t, want %t; %d were served, want each",
					tt.all, tt.share, i+1, waits, want, served.Load())
			}
		}
		_ = tr.Stop()
		if told.Load() != 2 {
			t.Errorf("%d failures were reported, want the two joins' alone", told.Load())
		}
	}
}

// TestAStoppedTransportTakesNoLink: a handshake that ends as its transport stops leaves
// no link standing, and its dial reads its end.
func TestAStoppedTransportTakesNoLink(t *testing.T) {
	t.Parallel()

	tr := startTransport(t, testConfigFor(RoleHost, "127.0.0.1:0"))
	if err := tr.Stop(); err != nil {
		t.Fatal(err)
	}
	near, far := net.Pipe()
	defer far.Close()
	if _, err := tr.peers.AddConnectionAs(near, 2, true); !errors.Is(err, errStopped) || tr.PeerCount() != 0 {
		t.Fatalf("a stopped transport took a link: %v, %d peers", err, tr.PeerCount())
	}
	_ = far.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := far.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the dial a stopped transport refused read %v, want its end", err)
	}
}

// TestAPreparedDialGivesItsHandshakeBack: a dial that waits for its player's press
// leaves the handshakes for a cap of its own, of which an address holds its share too.
func TestAPreparedDialGivesItsHandshakeBack(t *testing.T) {
	t.Parallel()

	waits, ended := make(chan bool, 8), make(chan error, 8)
	door := make(addressed)
	cfg := DebugConfig(RoleHost, "")
	cfg.PreboundListener = door
	cfg.MaxHandshakes, cfg.HandshakeShare, cfg.MaxPrepared = 1, 1, 2
	cfg.OnError = func(err error) { ended <- err }
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) {
		ok := conn.(interface{ Prepared() bool }).Prepared()
		waits <- ok
		if !ok {
			return 0, errors.New("as many wait already")
		}
		_, err := conn.Read(make([]byte, 1))
		return 0, err
	}
	startTransport(t, cfg)

	for i, tt := range []struct {
		host  string
		waits bool
	}{{"192.0.2.1", true}, {"192.0.2.1", false}, {"192.0.2.2", true}, {"192.0.2.3", false}} {
		near, _ := dialFrom(t, tt.host)
		door <- near
		var ok bool
		select {
		case ok = <-waits:
			if !ok {
				<-ended
			}
		case err := <-ended:
			select {
			case ok = <-waits: // told it may not wait before it ended
			default:
				t.Fatalf("dial %d, from %s, found no handshake beside the dials that wait: %v", i+1, tt.host, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("dial %d, from %s, was not answered", i+1, tt.host)
		}
		if ok != tt.waits {
			t.Fatalf("dial %d, from %s, was let wait: %t, want %t", i+1, tt.host, ok, tt.waits)
		}
	}
}

// TestAStreamHandedToAPortTakesNoShare: one this process opened to itself has
// no dialer, so it is served while every handshake is held; those of a door a router
// publishes all show the router's address, so they fill the budget past a share and
// the next waits for one to end.
func TestAStreamHandedToAPortTakesNoShare(t *testing.T) {
	t.Parallel()

	served := make(chan string, 8)
	cfg := DebugConfig(RoleHost, "")
	cfg.MaxHandshakes, cfg.HandshakeShare = 2, 1
	tr := startTransport(t, cfg)
	hand := func(name string, conn net.Conn) {
		go tr.serveConn(conn, door{join: func(conn net.Conn) (PeerID, error) {
			served <- name
			_, err := conn.Read(make([]byte, 1))
			return 0, err
		}})
	}
	serves := func(want string) {
		t.Helper()
		select {
		case name := <-served:
			if name != want {
				t.Fatalf("%s was served, want %s", name, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s was not served", want)
		}
	}

	var routed [2]net.Conn
	for i := range routed {
		var near net.Conn
		near, routed[i] = dialFrom(t, "192.0.2.1")
		hand("a routed stream", near)
		serves("a routed stream")
	}
	near, _ := dialFrom(t, "192.0.2.1")
	hand("a routed stream past the budget", near)
	time.Sleep(20 * time.Millisecond) // it waits
	own, far := Pipe()
	t.Cleanup(func() { _ = far.Close() })
	hand("this process's own stream", own)
	serves("this process's own stream")
	_ = routed[0].Close()
	serves("a routed stream past the budget")
}

// TestARefusedDialDoesNotHoldTheAcceptLoop: a dial past the handshake budget is
// closed without waiting on its far end, so WebSockets that answer no close are
// refused one after another at once, and delay no dial behind them.
func TestARefusedDialDoesNotHoldTheAcceptLoop(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	refused := make(chan error, 4)
	cfg := DebugConfig(RoleHost, "ws://127.0.0.1:0")
	cfg.MaxHandshakes = 1
	cfg.OnError = func(err error) { refused <- err }
	cfg.AcceptSession = func(net.Conn) (PeerID, error) { <-release; return 0, errors.New("held") }
	tr := startTransport(t, cfg)
	defer close(release)

	for range 4 { // the first holds the budget
		dialDoor(t, tr.Addr())
	}
	late := time.After(200 * time.Millisecond)
	for i := range 3 {
		select {
		case <-refused:
		case <-late:
			t.Fatalf("%d of 3 dials past the budget were refused in 200ms: the accept loop waits on their far ends", i)
		}
	}
}

// TestAWebSocketDoorServesNoConnectionPastItsPlaces: what waits at a ws door is
// counted from the connection on. With as many as it has places for, the next is not
// served until one leaves, as each does once its request's time is up whatever it
// sent.
func TestAWebSocketDoorServesNoConnectionPastItsPlaces(t *testing.T) {
	t.Parallel()

	cfg := testConfigFor(RoleHost, "ws://127.0.0.1:0")
	cfg.MaxHandshakes, cfg.HandshakeShare, cfg.ConnectTimeout = 1, 0, 400*time.Millisecond
	tr := startTransport(t, cfg)

	places := 4 * cfg.MaxHandshakes
	request := func(header string) net.Conn {
		conn := dialSocket(t, tr.Addr())
		if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: door\r\n"+header+"\r\n"); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	waiting := make([]net.Conn, places)
	for i := range waiting {
		waiting[i] = request("Content-Length: 1\r\n") // of a body that never comes
	}
	next := request("")
	_ = next.SetReadDeadline(time.Now().Add(5 * time.Second))
	if answer, err := io.ReadAll(next); err != nil {
		t.Fatalf("past the time of the requests holding the door's places, the next read %q, %v", answer, err)
	}
	for _, conn := range waiting {
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if _, err := io.ReadAll(conn); err == nil {
			return
		}
	}
	t.Fatalf("a connection was served with %d waiting, as many as the door has places", places)
}

// TestStopDoesNotWaitOutAHandshakeDeadline: Stop ends every handshake at once, at a
// tcp and a ws door, blocked in its read or failed and closing with a far end that
// answers nothing, and a ws door's wait for a place. No stream's close waits for
// another's, nor does that of one whose handshake starts as the transport stops.
func TestStopDoesNotWaitOutAHandshakeDeadline(t *testing.T) {
	t.Parallel()

	started := make(chan struct{}, 8)
	cfg := DebugConfig(RoleHost, "127.0.0.1:0,ws://127.0.0.1:0")
	cfg.ConnectTimeout, cfg.HandshakeShare = time.Minute, 0
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) {
		started <- struct{}{}
		// No deadline of its own: only Stop closing the connection ends this read.
		_, err := conn.Read(make([]byte, 1))
		return 0, cmp.Or(err, errors.New("refused"))
	}
	tr := startTransport(t, cfg)
	join := door{join: cfg.AcceptSession}

	for _, door := range tr.Addrs() {
		dialDoor(t, door)
		refused := dialDoor(t, door)
		if _, err := refused.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		_, _ = beneath(refused).Read(make([]byte, 1)) // its end, or its close frame: the door is closing it
	}
	for _, conn := range closingTogether(t) {
		if err := tr.serveConn(conn, join); err != nil {
			t.Fatal(err)
		}
	}
	for range 6 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("a handshake never started")
		}
	}
	for range 4*cfg.MaxHandshakes + 1 {
		dialSocket(t, tr.Addrs()[1])
	}
	time.Sleep(20 * time.Millisecond) // the door accepts them, and waits for a place

	within := func(what string, f func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { f(); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second): // half what a WebSocket waits for its far end's close
			t.Fatal(what)
		}
	}
	within("Stop waited on a handshake", func() { _ = tr.Stop() })
	for _, conn := range closingTogether(t) {
		tr.wg.Add(1)
		go tr.handshake(conn, join, &place{})
	}
	within("a handshake that started as the transport stopped waited on another's close", tr.wg.Wait)
}

// TestARefusedLinkHoldsBackNoSend: a link refused because one to its participant
// stands is closed without waiting on its far end, and off the manager's lock, so a
// send to the standing peer does not wait for one that is slow to close.
func TestARefusedLinkHoldsBackNoSend(t *testing.T) {
	t.Parallel()

	cfg := testConfigFor(RoleHost, "ws://127.0.0.1:0")
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) { _, err := conn.Read(make([]byte, 1)); return 2, err }
	cfg.AcceptWatch = func(net.Conn) error { return errors.New("nobody watches here") }
	tr := startTransport(t, cfg)
	link := func() net.Conn {
		conn := dialDoor(t, tr.Addr())
		if _, err := conn.Write([]byte{byte(cfg.Kinds.Join)}); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	link()
	until(t, "the first link stands", func() bool { return tr.Connected(2) })
	if n, err := beneath(link()).Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("a second link's far end read %d bytes and %v, want its end with no close to answer", n, err)
	}

	near, _ := net.Pipe()
	closing, release, refused := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := tr.peers.AddConnectionAs(&slowClose{Conn: near, began: func() { close(closing) }, until: release}, 2, true)
		refused <- err
	}()
	<-closing
	sent := make(chan bool, 1)
	go func() { sent <- tr.Send(2, NewMessage(testControl, nil)) }()
	select {
	case ok := <-sent:
		if !ok {
			t.Error("the standing peer refused a send as a second link to it closed")
		}
	case <-time.After(time.Second):
		t.Error("a send to the standing peer waited on the close of a link refused beside it")
	}
	close(release)
	if err := <-refused; !errors.Is(err, ErrLinkStands) {
		t.Errorf("a second link to a participant was answered %v, want one stands", err)
	}
}

// TestOneAddressLeavesPlacesAtAWebSocketDoor: a connection past its address's share
// of what waits at the door is closed at once, and the door goes on, serving that
// address again once one of its connections left.
func TestOneAddressLeavesPlacesAtAWebSocketDoor(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.ConnectTimeout, cfg.HandshakeShare = time.Minute, 2
	ln, err := Listen("ws://127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	first := dialSocket(t, ln.Addr())
	dialSocket(t, ln.Addr())
	past := dialSocket(t, ln.Addr())
	_ = past.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := past.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("a connection past its address's share read %d bytes and %v, want its end at once", n, err)
	}
	_ = first.Close()
	until(t, "the address is served again", func() bool {
		conn, err := Dial(ln.Addr().String(), cfg)
		if err != nil {
			return false
		}
		_ = abort(conn)
		return true
	})
}

// TestAClosedWebSocketDoorEndsWhatItUpgraded: a stream nobody took as its door closes
// is ended with the door, no close handshake outliving it.
func TestAClosedWebSocketDoorEndsWhatItUpgraded(t *testing.T) {
	t.Parallel()

	ln, err := Listen("ws://127.0.0.1:0", DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	conn := dialDoor(t, ln.Addr())
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := beneath(conn).Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("a stream its door left untaken read %d bytes and %v, want its end alone", n, err)
	}
}

// TestAPanicInAHandshakeEndsItsConnectionAlone: a door whose handshake panics over
// what a dial sent closes that dial and gives its place in the budget back, reports
// the panic with its stack, of which a player is shown the first line, and serves on.
func TestAPanicInAHandshakeEndsItsConnectionAlone(t *testing.T) {
	t.Parallel()

	logged := make(chan error, 1)
	cfg := testConfigFor(RoleHost, "127.0.0.1:0")
	cfg.MaxHandshakes = 1
	cfg.OnError = func(err error) { logged <- err }
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) {
		var kind [1]byte
		_, err := io.ReadFull(conn, kind[:])
		return []PeerID{2}[kind[0]], err // any kind but the first is past the end
	}
	port := NewSocketPort(cfg)
	if err := port.Start(); err != nil {
		t.Fatal(err)
	}
	defer port.Close()

	broken := dialDoor(t, port.Addr())
	_ = broken.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := broken.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if n, err := broken.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("the dial its handshake panicked over read %d bytes and %v, want its end", n, err)
	}
	whole, shown := (<-logged).Error(), (<-port.Errors()).Error()
	if !strings.Contains(whole, "index out of range [1]") || !strings.Contains(whole, "handshake_test.go") {
		t.Errorf("the failure reported holds no panic with its stack: %s", whole)
	}
	if first, _, _ := strings.Cut(whole, "\n"); shown != first {
		t.Errorf("a player is shown %q, want the first line alone, %q", shown, first)
	}

	if _, err := dialDoor(t, port.Addr()).Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	until(t, "the next dial is a peer", func() bool { return port.PeerCount() == 1 })
}

// TestAFailedHandshakeIsReportedAsOneLine: why a dial was not admitted, which may quote
// what it sent, is told to the log and to a player as what prints of it within
// PlainLineMax, its cause kept.
func TestAFailedHandshakeIsReportedAsOneLine(t *testing.T) {
	t.Parallel()

	const said, want = "sent \x1b[2J a number\r\n", "sent [2J a number"
	cause := errors.New(said + strings.Repeat("7", 2*PlainLineMax))
	logged := make(chan error, 1)
	cfg := testConfigFor(RoleHost, "127.0.0.1:0")
	cfg.OnError = func(err error) { logged <- err }
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) { return 0, fmt.Errorf("handshake: %w", cause) }
	port := NewSocketPort(cfg)
	if err := port.Start(); err != nil {
		t.Fatal(err)
	}
	defer port.Close()
	if _, err := dialDoor(t, port.Addr()).Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	for who, err := range map[string]error{"the log": <-logged, "a player": <-port.Errors()} {
		if line := err.Error(); !strings.Contains(line, want) || PlainLine(line, PlainLineMax) != line || !errors.Is(err, cause) {
			t.Errorf("%s is told %d bytes, %.80q; want what prints of its cause within %d", who, len(line), line, PlainLineMax)
		}
	}
}

// TestAStartGateConfirmationBelongsToOneLink pins what a confirmation names. Keyed
// by participant, a peer repeating MsgReady cannot satisfy a gate waiting on
// another; dropped with the link, an identity that returns to the pool has to
// install its own world before the next gate admits it.
func TestAStartGateConfirmationBelongsToOneLink(t *testing.T) {
	t.Parallel()

	port := NewSocketPort(testConfigFor(RoleHost, "127.0.0.1:0"))
	defer func() { _ = port.Close() }()

	port.Inject(2, uint8(testReady), nil)
	if !port.Confirmed(2) {
		t.Fatal("the peer that confirmed is not recorded")
	}
	if port.Confirmed(3) {
		t.Fatal("a peer that sent nothing counts as confirmed")
	}
	// A released identity dials back with its own world to install, so the
	// confirmation goes with the link rather than with the participant number.
	port.onDisconnect(2)
	if port.Confirmed(2) {
		t.Fatal("a departed peer's confirmation outlived its link")
	}
}

// TestBindPeerFallsBackWhenThePortIsTaken is the collision two guests on one
// machine hit.
func TestBindPeerFallsBackWhenThePortIsTaken(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer held.Close()

	ln, err := BindPeer(held.Addr().String())
	if err != nil {
		t.Fatalf("bind fell over instead of falling back: %v", err)
	}
	defer ln.Close()
	if ln.Addr().String() == held.Addr().String() {
		t.Fatal("two listeners bound the same address")
	}
}

// TestADoorStartsTheLinkHistoryOverOnlyWhereNobodyCouldDial: a host's port at no door
// reads no link once its last stream has gone, and the door Serve opens there waits
// for its first joiner as a fresh host's does. A stream that stands as the door opens,
// or links while it opens, keeps the history, so its going reads as a link that went
// down; and so does a second door, opened on a port that already listened.
func TestADoorStartsTheLinkHistoryOverOnlyWhereNobodyCouldDial(t *testing.T) {
	for _, tt := range []struct {
		name string
		open func(t *testing.T, port *SocketPort, link func() (release func()), serve func())
		want ConnState
	}{
		{"its stream gone before the door", func(t *testing.T, port *SocketPort, link func() func(), serve func()) {
			link()()
			linked(t, port, 1)
			port.Disconnect(2)
			linked(t, port, 0)
			if got := port.ConnectionState(false); got != StateIdle {
				t.Fatalf("a host at no door whose stream went reads %d, want idle", got)
			}
			serve()
		}, StateConnecting},
		{"its stream standing at the door", func(t *testing.T, port *SocketPort, link func() func(), serve func()) {
			link()()
			linked(t, port, 1)
			serve()
		}, StateDisconnected},
		{"its stream linking as the door opens", func(t *testing.T, port *SocketPort, link func() func(), serve func()) {
			release := link()
			// Held here, Serve stands where it has yet to read the links: the stream
			// registers there, before the history could start over
			port.transport.listenMu.Lock()
			served := make(chan struct{})
			go func() { serve(); close(served) }()
			time.Sleep(20 * time.Millisecond)
			release()
			linked(t, port, 1)
			port.transport.listenMu.Unlock()
			<-served
		}, StateDisconnected},
		{"a second door", func(t *testing.T, port *SocketPort, link func() func(), serve func()) {
			serve()
			link()()
			linked(t, port, 1)
			port.Disconnect(2)
			linked(t, port, 0)
			serve()
		}, StateDisconnected},
	} {
		t.Run(tt.name, func(t *testing.T) {
			port := NewSocketPort(testConfigFor(RoleHost, ""))
			if err := port.Start(); err != nil {
				t.Fatalf("start: %v", err)
			}
			defer port.Close()
			link := func() (release func()) {
				gate := make(chan struct{})
				near, far := Pipe()
				t.Cleanup(func() { _ = far.Close() })
				if err := port.ServeConn(near, func(net.Conn) (PeerID, error) { <-gate; return 2, nil }, nil, nil); err != nil {
					t.Fatalf("link: %v", err)
				}
				return func() { close(gate) }
			}
			serve := func() {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Errorf("listen: %v", err)
					return
				}
				if err := port.Serve(ln); err != nil {
					t.Errorf("serve: %v", err)
				}
			}
			tt.open(t, port, link, serve)
			if port.PeerCount() > 0 {
				port.Disconnect(2)
				linked(t, port, 0)
			}
			if got := port.ConnectionState(false); got != tt.want {
				t.Fatalf("the door, with nobody linked since, reads %d, want %d (connecting %d is waiting, disconnected %d is down)",
					got, tt.want, StateConnecting, StateDisconnected)
			}
		})
	}
}

// linked waits for the port to hold n links.
func linked(t *testing.T, port *SocketPort, n int) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); port.PeerCount() != n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the port holds %d links, want %d", port.PeerCount(), n)
		}
	}
}

// TestClosingASessionDoorKeepsItsLinks: CloseSession shuts the join gate
// ServeSession opened and nothing else, so the link it admitted stands, and another
// port serves that address before this one closes: what a run that goes on in a
// session of its own does with the door the players it carries came in by.
func TestClosingASessionDoorKeepsItsLinks(t *testing.T) {
	t.Parallel()
	start := func() *SocketPort {
		port := NewSocketPort(testConfigFor(RoleHost, ""))
		if err := port.Start(); err != nil {
			t.Fatalf("start: %v", err)
		}
		t.Cleanup(func() { _ = port.Close() })
		return port
	}
	admit := func(id PeerID) func(net.Conn) (PeerID, error) {
		return func(net.Conn) (PeerID, error) { return id, nil }
	}
	dial := func(addr string) {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}

	old := start()
	bound, err := old.ServeSession("127.0.0.1:0", admit(2), nil)
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	dial(bound)
	linked(t, old, 1)
	if !old.CloseSession(bound) {
		t.Fatalf("no door at %s to close", bound)
	}
	if old.CloseSession(bound) {
		t.Fatal("a door closed twice")
	}
	next := start()
	if _, err := next.ServeSession(bound, admit(3), nil); err != nil {
		t.Fatalf("the address the closed door stood at is not free: %v", err)
	}
	dial(bound)
	linked(t, next, 1)
	if got := old.Peers(); len(got) != 1 || got[0] != 2 {
		t.Fatalf("the closed door's port holds links %v, want the one it admitted, 2, alone", got)
	}
}
