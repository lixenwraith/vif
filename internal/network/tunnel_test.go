package network

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// doorRouter is a front door for doors alone, as a router's places them: a
// publication becomes a control connection, and a route frame opens a stream on the
// one of the door it names, which the dial is spliced to.
type doorRouter struct {
	addr   string
	hub    *TunnelHub
	open   time.Duration
	leaves [][]byte   // what it says a dial's route shows it
	unread sync.Mutex // held, it reads nothing its doors' runs send
}

// heldRead is a control connection of a router that reads nothing while unread is held.
type heldRead struct {
	net.Conn
	unread *sync.Mutex
}

func (c heldRead) Read(p []byte) (int, error) {
	c.unread.Lock()
	c.unread.Unlock()
	return c.Conn.Read(p)
}

func startDoorRouter(t *testing.T, max int) *doorRouter {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	r := &doorRouter{addr: ln.Addr().String(), open: 2 * time.Second}
	r.hub = NewTunnelHub(func(id string) string { return "vif://" + r.addr + "/" + id }, max, 0)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go r.place(conn)
		}
	}()
	return r
}

func (r *doorRouter) place(conn net.Conn) {
	first, err := link.DecodeWithin(conn, MaxTunnelFrame)
	if err != nil {
		_ = conn.Close()
		return
	}
	switch first.Type {
	case MsgSessionPublish:
		var req PublishRequest
		_ = json.Unmarshal(first.Payload, &req)
		if d, err := r.hub.Publish(heldRead{conn, &r.unread}, "", req); err == nil {
			r.hub.Serve(d)
		}
	case MsgSessionRoute:
		upstream, session, err := r.hub.Open(string(first.Payload), r.open, r.leaves...)
		if err != nil {
			RefuseJoin(conn, err, time.Second)
			_ = conn.Close()
			return
		}
		_ = link.NewMessage(MsgSessionRoute, []byte(session)).Encode(upstream)
		var done sync.WaitGroup
		done.Add(2)
		pipe := func(dst, src net.Conn) {
			defer done.Done()
			_, _ = io.Copy(dst, src)
			if half, ok := dst.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			}
		}
		go pipe(upstream, conn)
		go pipe(conn, upstream)
		done.Wait()
		_ = conn.Close()
		_ = upstream.Close()
	default:
		_ = conn.Close()
	}
}

// dialDoor dials a door by name as a joiner does and returns the stream past the
// route frame, or the refusal read back.
func dialDoor(t *testing.T, addr, id string) (net.Conn, error) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := link.NewMessage(MsgSessionRoute, []byte(id)).Encode(conn); err != nil {
		t.Fatal(err)
	}
	return conn, nil
}

// publishByHand publishes req at addr as a run does and returns its control
// connection, which nothing reads, with the router's answer.
func publishByHand(t *testing.T, addr string, req PublishRequest) (net.Conn, Published) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	body, _ := json.Marshal(req)
	_ = link.NewMessage(MsgSessionPublish, body).Encode(conn)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := link.DecodeWithin(conn, MaxTunnelFrame)
	var ans Published
	if err != nil || msg.Type != MsgSessionPublished || json.Unmarshal(msg.Payload, &ans) != nil {
		t.Fatalf("answered %v, %v", msg, err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	return conn, ans
}

// TestADoorPublishedThroughARouterTakesADial: a run's door is named and linked by the
// router, a dial on that name reaches the stream the run is handed for it, carrying
// the name the run's door answers to, and bytes pass both ways.
func TestADoorPublishedThroughARouterTakesADial(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	served := make(chan net.Conn, 1)
	published := make(chan string, 4)
	tunnel := &DoorTunnel{Router: r.addr, Session: "match"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go tunnel.Run(ctx, func(door string) { published <- door }, func(conn net.Conn) { served <- conn }, nil)
	var door string
	select {
	case door = <-published:
	case <-time.After(5 * time.Second):
		t.Fatal("the door was not published")
	}
	e, err := link.ParseEndpoint(door)
	if err != nil || e.Addr != r.addr || !validTunnelID(e.Name) || !r.hub.Has(e.Name) || tunnel.Door() != door {
		t.Fatalf("published %q (%v); want a link at the router naming a door it carries", door, err)
	}
	dial, _ := dialDoor(t, r.addr, e.Name)
	defer dial.Close()
	var back net.Conn
	select {
	case back = <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("the run was handed no stream")
	}
	defer back.Close()
	_ = back.SetReadDeadline(time.Now().Add(2 * time.Second))
	if name, err := ReadSessionRoute(back); err != nil || name != "match" {
		t.Fatalf("the door read %q, %v; want the name it answers to", name, err)
	}
	if _, err := dial.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(back, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("the door read %q, %v", buf, err)
	}
	if _, err := back.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	_ = dial.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(dial, buf); err != nil || string(buf) != "pong" {
		t.Fatalf("the dialer read %q, %v", buf, err)
	}
}

// TestADoorNamesTheLeavesItsRouterSaysADialWasShown: a door published over TLS asks a
// dial placed on it to bind to what its router says that dial's route shows, and where the
// router says nothing to the leaf its own tunnel was shown, one certificate then being
// every route's.
func TestADoorNamesTheLeavesItsRouterSaysADialWasShown(t *testing.T) {
	t.Parallel()
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	first, second := ChannelBinding([]byte("one route's leaf")), ChannelBinding([]byte("the next of it"))
	for name, tt := range map[string]struct{ said, named [][]byte }{
		"a router that says none": {nil, [][]byte{LeafBinding(served)}},
		"a router that says two":  {[][]byte{first, second}, [][]byte{first, second}},
	} {
		r := startDoorRouter(t, 1)
		r.leaves = tt.said
		tunnel := &DoorTunnel{Router: "vifs://" + tlsListen(t, served, r.place)}
		published := make(chan string, 1)
		ctx, cancel := context.WithCancel(t.Context())
		go tunnel.Run(ctx, func(door string) { published <- door }, func(conn net.Conn) {
			_, _ = HostAcceptor(Coordinator{}, 2*time.Second)(conn)
		}, nil)
		door, _ := link.ParseEndpoint(<-published)
		dial, _ := dialDoor(t, r.addr, door.Name)
		msg, err := link.Decode(dial)
		var ask AuthResponse
		if err != nil || json.Unmarshal(msg.Payload, &ask) != nil || !slices.EqualFunc(ask.Leaves, tt.named, bytes.Equal) {
			t.Errorf("behind %s the door asked %+v, %v; want the leaves %x", name, ask, err, tt.named)
		}
		_ = dial.Close()
		cancel()
	}
}

// TestATunnelTrustsItsRouterByWhatTheRunTrusts: a tunnel to a front door under a
// private authority publishes where the run's trust, a -ca file's, holds that authority,
// others beside it or none, and without it is refused in the line that names -ca. The
// file replaces the system's roots, so a router they vouch for is refused too.
func TestATunnelTrustsItsRouterByWhatTheRunTrusts(t *testing.T) {
	vouched := &tls.Config{Certificates: []tls.Certificate{trustedAuthority(t).issue(t, "127.0.0.1")}}
	dir := t.TempDir()
	certFile, itsCA, otherCA := filepath.Join(dir, "router.pem"), filepath.Join(dir, "ca.pem"), filepath.Join(dir, "other.pem")
	writeIssued(t, filepath.Join(dir, "elsewhere.pem"), otherCA)
	writeIssued(t, certFile, itsCA)
	cert, _ := os.ReadFile(certFile)
	served, err := link.LoadTLS(cert, nil)
	if err != nil {
		t.Fatal(err)
	}
	its, _ := os.ReadFile(itsCA)
	other, _ := os.ReadFile(otherCA)
	both := filepath.Join(dir, "both.pem")
	if err := os.WriteFile(both, append(other, its...), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, ca  string
		router    *tls.Config
		published bool
	}{
		{"no -ca", "", served, false}, {"a file of its authority", itsCA, served, true},
		{"a file of another's", otherCA, served, false}, {"a file of both", both, served, true},
		{"no -ca, the system's roots vouching", "", vouched, true}, {"a file of another's, the roots vouching", otherCA, vouched, false},
	} {
		r := startDoorRouter(t, 1)
		tunnel := &DoorTunnel{Router: "vifs://" + tlsListen(t, tt.router, r.place)}
		if tt.ca != "" {
			if tunnel.Trust, err = link.TrustTLS(tt.ca); err != nil {
				t.Fatal(err)
			}
		}
		published, lost := make(chan string, 1), make(chan error, 1)
		ctx, cancel := context.WithCancel(t.Context())
		go tunnel.Run(ctx, func(door string) { published <- door }, nil, func(err error) {
			select {
			case lost <- err:
			default: // a later try's
			}
		})
		select {
		case <-published:
			err = nil
		case err = <-lost:
		case <-time.After(5 * time.Second):
			t.Fatalf("under %s the tunnel neither published nor said why", tt.name)
		}
		cancel()
		if (err == nil) != tt.published || err != nil && err.Error() != "the host's certificate is not one this machine trusts; -ca names what to trust it by" {
			t.Errorf("under %s the tunnel ended %v, want it published %t", tt.name, err, tt.published)
		}
	}
}

// TestADoorResumesItsNameAndRefusesAnotherRun: a run whose control connection ended
// publishes again with its name and token and keeps the name; a run naming it with
// another token is refused outright, and the router carries at most its doors.
func TestADoorResumesItsNameAndRefusesAnotherRun(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 1)
	published := make(chan string, 8)
	tunnel := &DoorTunnel{Router: r.addr}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go tunnel.Run(ctx, func(door string) { published <- door }, nil, nil)
	first := <-published
	e, _ := link.ParseEndpoint(first)
	// The router loses the control connection: the run comes back under its name.
	r.hub.mu.Lock()
	d := r.hub.doors[e.Name]
	r.hub.mu.Unlock()
	_ = d.mux.conn.Close()
	select {
	case again := <-published:
		if again != first {
			t.Fatalf("published again as %q, want %q kept", again, first)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the door was not published again")
	}
	if !r.hub.Has(e.Name) || r.hub.Count() != 1 {
		t.Fatalf("the router carries %d doors and %q is %t; want the one, kept", r.hub.Count(), e.Name, r.hub.Has(e.Name))
	}
	// Another run naming the door with another token, and one more than the router
	// carries, are refused with a kind the dialer acts on.
	for _, tc := range []struct {
		name string
		req  PublishRequest
		want RefusalCode
	}{
		{"the name with another token", PublishRequest{ID: e.Name, Resume: "0000"}, RefusalIdentity},
		{"a door past the router's count", PublishRequest{}, RefusalFull},
	} {
		conn, err := net.Dial("tcp", r.addr)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(tc.req)
		_ = link.NewMessage(MsgSessionPublish, body).Encode(conn)
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		msg, err := link.DecodeWithin(conn, MaxTunnelFrame)
		_ = conn.Close()
		var ans Published
		if err != nil || msg.Type != MsgSessionPublished || json.Unmarshal(msg.Payload, &ans) != nil {
			t.Fatalf("%s: answered %v, %v", tc.name, msg, err)
		}
		var refused *Refusal
		if err := ans.Refused(); !errors.As(err, &refused) || refused.Code != tc.want {
			t.Fatalf("%s: refused with %v, want kind %d", tc.name, err, tc.want)
		}
	}
}

// TestADialOnASilentDoorIsRefusedInTime: a run that takes no stream within the open
// timeout refuses the dial with a reason it may retry on; the stream is forgotten
// and its run told so, and what the run sends on it after is dropped unanswered,
// the control connection standing.
func TestADialOnASilentDoorIsRefusedInTime(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 1)
	r.open = 200 * time.Millisecond
	control, ans := publishByHand(t, r.addr, PublishRequest{Session: "quiet"})
	run := rawPeer{t, control}
	asked := time.Now()
	dial, _ := dialDoor(t, r.addr, ans.ID)
	defer dial.Close()
	_ = dial.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := link.DecodeWithin(dial, link.MaxPayloadSize)
	if err != nil || msg.Type != MsgJoinReply {
		t.Fatalf("the dialer read %v, %v; want a join reply refusing it", msg, err)
	}
	if waited := time.Since(asked); !strings.Contains(string(msg.Payload), "did not open") || waited < r.open {
		t.Fatalf("the refusal reads %s after %s; want the door's silence named once the open timed out", msg.Payload, waited)
	}
	r.hub.mu.Lock()
	door := r.hub.doors[ans.ID].mux
	r.hub.mu.Unlock()
	door.mu.Lock()
	held := len(door.streams)
	door.mu.Unlock()
	if held != 0 {
		t.Fatalf("the door holds %d streams after the dial was refused, want none", held)
	}
	kind, id, _ := run.next()
	if kind != MsgTunnelOpen {
		t.Fatalf("the run was sent %#x, want a stream opened", kind)
	}
	run.wants(MsgTunnelClose, id, closeWhole)
	run.send(MsgTunnelAccept, id)
	run.send(MsgTunnelData, id, 1)
	_ = link.NewMessage(MsgTunnelKeep, nil).Encode(control)
	_ = control.SetReadDeadline(time.Now().Add(2 * time.Second))
	if msg, err := link.Decode(control); err != nil || msg.Type != MsgTunnelKeep {
		t.Fatalf("after frames for the stream it took too late the run read %v, %v; want its keep answered alone", msg, err)
	}
}

// TestADoorNameIsResumedOnlyByItsRun: a name is resumed by the run that was issued
// it, live or within the window of losing its control connection, its routed game's
// host away meanwhile; a name the router never issued, a pod's or anyone's, is
// nobody's to take, and one lost longer ago than the window is gone.
func TestADoorNameIsResumedOnlyByItsRun(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	r.hub.resumeWindow = 300 * time.Millisecond
	publish := func(req PublishRequest) (net.Conn, Published) { return publishByHand(t, r.addr, req) }
	refused := func(ans Published, what string) {
		t.Helper()
		var refusal *Refusal
		if err := ans.Refused(); !errors.As(err, &refusal) || refusal.Code != RefusalIdentity {
			t.Fatalf("%s: answered %+v (%v), want a refusal of the name", what, ans, err)
		}
	}
	gone := func(id string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); r.hub.Has(id); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the lost door was not removed")
			}
		}
	}
	conn, ans := publish(PublishRequest{ID: "0123456789abcdef", Resume: "deadbeef"})
	_ = conn.Close()
	refused(ans, "a name never issued here")

	game := &GameState{Phase: "occupied"}
	control, first := publish(PublishRequest{Session: "mine", Game: game})
	if err := first.Refused(); err != nil {
		t.Fatalf("published: %v", err)
	}
	_ = control.Close()
	gone(first.ID)
	control, again := publish(PublishRequest{ID: first.ID, Resume: first.Resume, Game: game})
	if err := again.Refused(); err != nil || again.ID != first.ID {
		t.Fatalf("resumed as %+v (%v), want %q kept", again, err, first.ID)
	}
	conn, ans = publish(PublishRequest{ID: first.ID, Resume: "0000"})
	_ = conn.Close()
	refused(ans, "the name with another token")

	_ = control.Close()
	gone(first.ID)
	if !r.hub.Away(first.ID) {
		t.Fatal("a routed game whose name is kept is not its host away")
	}
	time.Sleep(400 * time.Millisecond)
	if r.hub.Away(first.ID) {
		t.Fatal("a routed game lost longer ago than the window is still its host away")
	}
	conn, ans = publish(PublishRequest{ID: first.ID, Resume: first.Resume})
	_ = conn.Close()
	refused(ans, "a name lost longer ago than the window")
}

// TestAResumeTurnsNoRelaysDoorIntoAGame: a game that names a relay's door with its
// token, live or lost, is told no door is kept for it, on which its run publishes anew
// as a new game; the door and its name stay the relay's, a wrong token and a dropped
// name are refused as they are for any run, and a game's own name is still resumed.
func TestAResumeTurnsNoRelaysDoorIntoAGame(t *testing.T) {
	t.Parallel()
	hub := NewTunnelHub(func(id string) string { return id }, 8, 0)
	game := &GameState{Phase: "occupied"}
	publish := func(req PublishRequest) *PublishedDoor {
		t.Helper()
		d, err := publishTo(t, hub, "", req)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	refused := func(what string, d *PublishedDoor, token string, want error) {
		t.Helper()
		if _, err := publishTo(t, hub, "", PublishRequest{ID: d.id, Resume: token, Game: game}); !errors.Is(err, want) || err.Error() != want.Error() {
			t.Fatalf("a game resuming %s was answered %v, want %v", what, err, want)
		}
	}
	live, lost, dropped := publish(PublishRequest{}), publish(PublishRequest{}), publish(PublishRequest{})
	hub.remove(lost, false)
	hub.Drop(dropped.id, "")
	refused("a relay's live door", live, live.resume, ErrNoDoorToResume)
	refused("a relay's lost door", lost, lost.resume, ErrNoDoorToResume)
	refused("a relay's live door with another token", live, "0000", ErrDoorTaken)
	refused("a relay's dropped door", dropped, dropped.resume, ErrDoorDropped)
	live.mux.mu.Lock()
	ended := live.mux.err
	live.mux.mu.Unlock()
	if _, _, routed := hub.Game(live.id); !hub.Has(live.id) || ended != nil || routed {
		t.Fatalf("the relay's live door is carried %t, ended by %v and a game %t; want it untouched", hub.Has(live.id), ended, routed)
	}
	if back := publish(PublishRequest{ID: lost.id, Resume: lost.resume}); back.id != lost.id {
		t.Fatalf("the relay resumed its lost door as %q, want %q", back.id, lost.id)
	}
	hosted := publish(PublishRequest{Game: game})
	hub.remove(hosted, false)
	if back := publish(PublishRequest{ID: hosted.id, Resume: hosted.resume, Game: game}); back.id != hosted.id {
		t.Fatalf("a game resumed its own name as %q, want %q", back.id, hosted.id)
	}
}

// heldWrite is a connection whose first write waits for its gate.
type heldWrite struct {
	net.Conn
	gate chan struct{}
	held atomic.Bool
}

func (c *heldWrite) Write(p []byte) (int, error) {
	if c.held.CompareAndSwap(false, true) {
		<-c.gate
	}
	return c.Conn.Write(p)
}

// TestADoorsAnswerIsItsControlConnectionsFirstFrame: a dial placed on a name as its
// run resumes it opens no stream before the door's answer is written, so the run
// reads its answer first and the connection has one writer at a time; the
// connection the name was resumed from is closed.
func TestADoorsAnswerIsItsControlConnectionsFirstFrame(t *testing.T) {
	t.Parallel()
	hub := NewTunnelHub(func(id string) string { return id }, 2, 0)
	lost, first := tcpPair(t)
	go func() { _, _ = link.DecodeWithin(lost, MaxTunnelFrame) }()
	door, err := hub.Publish(first, "", PublishRequest{})
	if err != nil {
		t.Fatal(err)
	}
	run, control := tcpPair(t)
	answer := &heldWrite{Conn: control, gate: make(chan struct{})}
	resumed := pending(func() error {
		_, err := hub.Publish(answer, "", PublishRequest{ID: door.id, Resume: door.resume})
		return err
	})
	eventually(t, "the name resumed", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.doors[door.id] != door
	})
	opened := pending(func() error { _, _, err := hub.Open(door.id, 200*time.Millisecond); return err })
	time.Sleep(50 * time.Millisecond) // an open that did not wait is written by now
	close(answer.gate)
	_ = run.SetReadDeadline(time.Now().Add(2 * time.Second))
	for _, want := range []link.MessageType{MsgSessionPublished, MsgTunnelOpen} {
		if msg, err := link.Decode(run); err != nil || msg.Type != want {
			t.Fatalf("the run read %v, %v; want %#x", msg, err, want)
		}
	}
	if err := within(t, "the publication", resumed); err != nil {
		t.Fatal(err)
	}
	if err := within(t, "the open", opened); !errors.Is(err, ErrDoorUnanswered) {
		t.Fatalf("the stream nobody took: %v", err)
	}
	_ = lost.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := lost.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the connection the name was resumed from read %v; want it closed", err)
	}
}

// TestAnAddressPublishesAsManyDoorsAsItMay: one address holds at most the doors the
// router allows it, under the router's own count, and may publish again once one of
// its doors has gone; another address is counted apart.
func TestAnAddressPublishesAsManyDoorsAsItMay(t *testing.T) {
	t.Parallel()
	hub := NewTunnelHub(func(id string) string { return id }, 8, 2)
	publish := func(from string) (*PublishedDoor, error) {
		t.Helper()
		run, router := net.Pipe()
		go func() { _, _ = link.DecodeWithin(run, MaxTunnelFrame) }()
		d, err := hub.Publish(router, from, PublishRequest{})
		if err != nil {
			_ = run.Close()
		}
		return d, err
	}
	var doors []*PublishedDoor
	for i := range 2 {
		d, err := publish("10.0.0.1")
		if err != nil {
			t.Fatalf("door %d: %v", i+1, err)
		}
		doors = append(doors, d)
	}
	if _, err := publish("10.0.0.1"); !errors.Is(err, ErrDoorsPerAddress) {
		t.Fatalf("a third door from one address: %v, want the per-address refusal", err)
	}
	if _, err := publish("10.0.0.2"); err != nil {
		t.Fatalf("another address: %v", err)
	}
	hub.remove(doors[0], false)
	if _, err := publish("10.0.0.1"); err != nil {
		t.Fatalf("after one of its doors went: %v", err)
	}
	if hub.Count() != 3 {
		t.Fatalf("the hub carries %d doors, want 3", hub.Count())
	}
}

// eventually polls cond until it holds, or two report intervals and a second pass.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2*parameter.NetworkTunnelStateInterval + time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// TestAHostsDoorReportsItsGameAsItChanges: a host's door publishes with its game, is
// listed by it, and reports it again on its control connection once it changed.
func TestAHostsDoorReportsItsGameAsItChanges(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	var mu sync.Mutex
	game := GameState{Phase: "waiting", Capacity: 3, Scenario: "fighter", Admits: true}
	tunnel := &DoorTunnel{Router: r.addr, Public: true, Game: func() GameState {
		mu.Lock()
		defer mu.Unlock()
		return game
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go tunnel.Run(ctx, nil, nil, nil)
	listed := func(want GameState) func() bool {
		return func() bool {
			games := r.hub.Games()
			return len(games) == 1 && games[0].Game == want && games[0].ID == tunnel.Held().ID && games[0].Away.IsZero()
		}
	}
	eventually(t, "the game listed as published", listed(game))
	mu.Lock()
	game.Phase, game.Guests = "occupied", 1
	want := game
	mu.Unlock()
	eventually(t, "the game listed as it changed", listed(want))
}

// TestARoutersWordReachesARoutedGamesRun: what a router says goes to each routed
// game's run on its control connection, or to the one it names, for that run to
// tell everyone in its game; a relay's door, which has no game, is told nothing.
func TestARoutersWordReachesARoutedGamesRun(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 3)
	var mu sync.Mutex
	said := map[string][]string{}
	publish := func(name string, game bool) *DoorTunnel {
		tunnel := &DoorTunnel{Router: r.addr, Said: func(text string) {
			mu.Lock()
			defer mu.Unlock()
			said[name] = append(said[name], text)
		}}
		if game {
			tunnel.Game = func() GameState { return GameState{Phase: "occupied"} }
		}
		go tunnel.Run(t.Context(), nil, nil, nil)
		eventually(t, name+"'s door published", func() bool { return r.hub.Has(tunnel.Held().ID) })
		return tunnel
	}
	first, second := publish("first", true), publish("second", true)
	publish("relay", false)
	if told := r.hub.Say("Servers are restarting for an update", ""); told != 2 {
		t.Fatalf("the router told %d run(s), want the two that host a game", told)
	}
	if told := r.hub.Say("For one", second.Held().ID); told != 1 || first.Held().ID == second.Held().ID {
		t.Fatalf("the router told %d run(s) a word for one game", told)
	}
	eventually(t, "each run told the router's word", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Equal(said["first"], []string{"Servers are restarting for an update"}) &&
			slices.Equal(said["second"], []string{"Servers are restarting for an update", "For one"}) && len(said["relay"]) == 0
	})
}

// TestAHostAwayIsListedForAsLongAsItsNameIsKept: a public game whose control
// connection went without its goodbye is listed as its host away for the one window
// its name is kept, a dial on it told so meanwhile, and a restarted host resumes it
// with its token, listed again since it was first published; past the window it is
// neither listed nor anybody's.
func TestAHostAwayIsListedForAsLongAsItsNameIsKept(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	r.hub.resumeWindow = 400 * time.Millisecond
	game := func() GameState { return GameState{Phase: "occupied", Guests: 1, Capacity: 3} }
	publish := func(resumes DoorName) (*DoorTunnel, context.CancelFunc) {
		t.Helper()
		tunnel := &DoorTunnel{Router: r.addr, Public: true, Game: game, Resumes: resumes}
		ctx, cancel := context.WithCancel(t.Context())
		published := make(chan string, 1)
		go tunnel.Run(ctx, func(door string) { published <- door }, nil, nil)
		<-published
		return tunnel, cancel
	}
	first, lose := publish(DoorName{})
	held, since := first.Held(), r.hub.Games()[0].Since
	lose()
	eventually(t, "the game listed as its host away", func() bool {
		games := r.hub.Games()
		return len(games) == 1 && !games[0].Away.IsZero() && r.hub.Away(held.ID)
	})
	restarted, lose := publish(held)
	if games := r.hub.Games(); restarted.Held() != held || len(games) != 1 || !games[0].Since.Equal(since) || !games[0].Away.IsZero() {
		t.Fatalf("the restarted host holds %+v, listed %+v; want its name back, listed since %s", restarted.Held(), games, since)
	}
	lose()
	eventually(t, "the game neither listed nor its host's past the window", func() bool {
		return len(r.hub.Games()) == 0 && !r.hub.Away(held.ID) && !r.hub.Has(held.ID)
	})
}

// TestADoorPublishesAgainAtOnceAfterEachLoss: a door whose control connection drops
// publishes again after the wait a first loss costs, however many it has lost before:
// the wait grows across publications that fail, and starts over at one that held.
func TestADoorPublishesAgainAtOnceAfterEachLoss(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	tunnel := &DoorTunnel{Router: r.addr}
	published := make(chan time.Time, 4)
	go tunnel.Run(t.Context(), func(string) { published <- time.Now() }, nil, nil) // [wall] a link's pace
	drop := func() time.Time {
		t.Helper()
		<-published
		r.hub.mu.Lock()
		door := r.hub.doors[tunnel.Held().ID]
		r.hub.mu.Unlock()
		if door == nil {
			t.Fatal("the hub holds no door for the name the run was given")
		}
		_ = door.mux.conn.Close()
		return time.Now() // [wall]
	}
	drop()
	lost := drop()
	if again := (<-published).Sub(lost); again > 1500*time.Millisecond {
		t.Fatalf("after its second loss the door published again %s later; want the second a first loss costs", again)
	}
}

// TestARunTakesItsDoorsLinksAsAddresses: a router's answer names a door only by a
// link that is an address, and one for a page that is none is left out of it.
func TestARunTakesItsDoorsLinksAsAddresses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		link, web, held string
		taken           bool
	}{
		{"vif://router.example:7777/7f3c1a", "wss://router.example/vif/ws/7f3c1a", "wss://router.example/vif/ws/7f3c1a", true},
		{"vif://router.example:7777/7f3c1a", "wss://router.example/\x1b[2J", "", true},
		{"vif://router.example:7777/\x1b[2J", "", "", false},
		{"", "", "", false},
	} {
		run, router := net.Pipe()
		tunnel := &DoorTunnel{Dial: func(string) (net.Conn, error) { return run, nil }}
		go func() {
			_, _ = link.DecodeWithin(router, MaxTunnelFrame)
			body, _ := json.Marshal(Published{ID: "0123456789abcdef", Link: tt.link, WebLink: tt.web})
			_ = link.NewMessage(MsgSessionPublished, body).Encode(router)
			_ = router.Close()
		}()
		var named []string
		_ = tunnel.hold(t.Context(), func(door string) { named = append(named, door) }, nil)
		if (len(named) == 1 && named[0] == tt.link) != tt.taken || tunnel.WebDoor() != tt.held {
			t.Errorf("a router answering %q and %q named the doors %q and %q; want it taken %t, the page's %q",
				tt.link, tt.web, named, tunnel.WebDoor(), tt.taken, tt.held)
		}
	}
}

// TestADoorItsRunEndedKeepsNoName: a door its run ends is closed by its router, so by
// the time its run is over its name is resumed by nobody and its game listed no longer;
// and each guest reads the last its stream was sent, on its way as the door ended behind
// more than the connection holds, whatever the guest was still sending.
func TestADoorItsRunEndedKeepsNoName(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	tunnel := &DoorTunnel{Router: r.addr, Public: true, Game: func() GameState { return GameState{Phase: "waiting"} },
		Dial: func(addr string) (net.Conn, error) {
			conn, err := net.Dial("tcp", addr)
			if err == nil {
				_ = conn.(*net.TCPConn).SetWriteBuffer(1 << 20) // the goodbyes, which the router reads late
			}
			return conn, err
		}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	published, taken := make(chan string, 1), make(chan net.Conn, 1)
	over := pending(func() error {
		return tunnel.Run(ctx, func(door string) { published <- door }, func(conn net.Conn) { taken <- conn }, nil)
	})
	<-published
	held := tunnel.Held()
	var guests, links []net.Conn
	for range 4 {
		guest, _ := dialDoor(t, r.addr, held.ID)
		defer guest.Close()
		back := <-taken
		if _, err := ReadSessionRoute(back); err != nil {
			t.Fatal(err)
		}
		guests, links = append(guests, guest), append(links, back)
	}
	r.unread.Lock()
	tunnel.End()
	cancel()
	time.Sleep(50 * time.Millisecond) // [wall] a door that did not wait for its streams is over by now
	goodbye := bytes.Repeat([]byte("goodbye."), parameter.NetworkTunnelStreamWindow/8)
	for i, back := range links {
		_, err := back.Write(goodbye)
		_ = back.Close()
		if _, sent := guests[i].Write([]byte("still playing")); err != nil || sent != nil {
			r.unread.Unlock()
			t.Fatalf("the run's goodbye to guest %d ended %v, and the guest's own bytes %v", i, err, sent)
		}
	}
	time.Sleep(50 * time.Millisecond) // [wall] a close that did not wait for the router is made by now
	r.unread.Unlock()
	for i, guest := range guests {
		_ = guest.SetReadDeadline(time.Now().Add(5 * time.Second))
		if got, err := io.ReadAll(guest); err != nil || !bytes.Equal(got, goodbye) {
			t.Errorf("guest %d read %d bytes of the run's goodbye, %v; want its %d", i, len(got), err, len(goodbye))
		}
	}
	if err := within(t, "the run that ended its door", over); err != nil {
		t.Fatal(err)
	}
	if r.hub.Has(held.ID) || len(r.hub.Games()) != 0 || r.hub.Number(held.ID) != 0 {
		t.Fatal("the router kept the name of a door its run ended")
	}
}

// TestAStreamOpenAsItsDoorEndsIsReadToItsEnd: what a run sent on a stream it never
// closed is read whole by the router's end of it, and then the end, though the door
// ended behind it before any of it was read.
func TestAStreamOpenAsItsDoorEndsIsReadToItsEnd(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 1)
	control, ans := publishByHand(t, r.addr, PublishRequest{Session: "match"})
	r.hub.mu.Lock()
	door := r.hub.doors[ans.ID].mux
	r.hub.mu.Unlock()
	run := rawPeer{t, control}
	s := run.take(door)
	run.send(MsgTunnelData, s.id, []byte("goodbye")...)
	_ = link.NewMessage(MsgTunnelEnd, nil).Encode(control)
	<-door.done
	if got, err := io.ReadAll(s); err != nil || string(got) != "goodbye" {
		t.Fatalf("the router's end read %q, %v; want what the run sent, then its end", got, err)
	}
}

// TestAnEndedDoorWaitsForItsRouterWithinItsBound: a run whose router answers nothing is
// over at once as its context ends, and where it ended its door NetworkTunnelEndWait
// later, though that router reads nothing; one that reads is told of the end, though a
// stream nobody closed stands. Meanwhile the run takes no stream more.
func TestAnEndedDoorWaitsForItsRouterWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		ended, stream, read bool
		want                time.Duration
	}{{false, true, true, 0}, {true, false, true, parameter.NetworkTunnelEndWait},
		{true, true, true, parameter.NetworkTunnelEndWait}, {true, false, false, parameter.NetworkTunnelEndWait}} {
		synctest.Test(t, func(t *testing.T) {
			near, router := net.Pipe()
			defer router.Close()
			tunnel := &DoorTunnel{Dial: func(string) (net.Conn, error) { return near, nil }}
			ctx, cancel := context.WithCancel(t.Context())
			var taken, told atomic.Int32
			over := pending(func() error { return tunnel.Run(ctx, nil, func(net.Conn) { taken.Add(1) }, nil) })
			_, _ = link.DecodeWithin(router, MaxTunnelFrame)
			body, _ := json.Marshal(Published{ID: "0123456789abcdef", Link: "vif://router.example:7777/0123456789abcdef"})
			_ = link.NewMessage(MsgSessionPublished, body).Encode(router)
			if tt.stream {
				rawPeer{t, router}.send(MsgTunnelOpen, 1)
			}
			if tt.read { // and answered nothing
				go func() {
					for msg, err := link.Decode(router); err == nil; msg, err = link.Decode(router) {
						if msg.Type == MsgTunnelEnd {
							told.Add(1)
						}
					}
				}()
			}
			synctest.Wait()
			began := time.Now()
			if tt.ended {
				tunnel.End()
			}
			cancel()
			synctest.Wait()
			if held := taken.Load(); tt.ended && tt.read {
				rawPeer{t, router}.send(MsgTunnelOpen, 2)
				if synctest.Wait(); taken.Load() != held {
					t.Error("a run that ended its door took a stream opened on it since")
				}
			}
			if err := <-over; err != nil || time.Since(began) != tt.want {
				t.Errorf("with its door ended %t, a stream open %t and its router reading %t the run was over %v later, %v; want %v",
					tt.ended, tt.stream, tt.read, time.Since(began), err, tt.want)
			}
			if synctest.Wait(); (told.Load() == 1) != (tt.ended && tt.read) {
				t.Errorf("with its door ended %t and a stream open %t the router was told %d times", tt.ended, tt.stream, told.Load())
			}
		})
	}
}

// TestADroppedDoorIsGoneAndItsRunRefusedForGood: a door the router drops leaves at
// once, its game listed nowhere and its host not away; a game's run is told why
// first, a relay's nothing, and each, resuming its name on the connection it lost,
// is refused for good, so Run returns the refusal and publishes no door anew.
func TestADroppedDoorIsGoneAndItsRunRefusedForGood(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	said := make(chan string, 4)
	host := &DoorTunnel{Router: r.addr, Public: true, Game: func() GameState { return GameState{Phase: "occupied"} },
		Said: func(text string) { said <- text }}
	relay := &DoorTunnel{Router: r.addr, Said: func(text string) { said <- "a relay told " + text }}
	for _, tunnel := range []*DoorTunnel{host, relay} {
		ended := pending(func() error { return tunnel.Run(t.Context(), nil, nil, nil) })
		eventually(t, "the door published", func() bool { return r.hub.Has(tunnel.Held().ID) })
		id := tunnel.Held().ID
		if !r.hub.Drop(id, "Closed for the night") || r.hub.Has(id) || r.hub.Away(id) || len(r.hub.Games()) != 0 {
			t.Fatalf("door %s dropped: carried %t, its host away %t, %d game(s) listed; want it gone at once",
				id, r.hub.Has(id), r.hub.Away(id), len(r.hub.Games()))
		}
		err := within(t, "the dropped run's refusal", ended)
		if !errors.Is(err, ErrDoorDropped) || errors.Is(err, ErrNoDoorToResume) || RetryOf(err) != RetryNever ||
			err.Error() != "the site closed this game" || r.hub.Count() != 0 {
			t.Fatalf("the run of dropped door %s ended with %v, the router carrying %d door(s); want it refused for good, none anew",
				id, err, r.hub.Count())
		}
		if tunnel.Door() != "" || tunnel.WebDoor() != "" {
			t.Fatalf("the run of dropped door %s still names its link %q", id, tunnel.Door())
		}
	}
	close(said) // both runs have returned, so nothing more is said
	var told []string
	for text := range said {
		told = append(told, text)
	}
	if !slices.Equal(told, []string{"Closed for the night"}) {
		t.Fatalf("the dropped runs were told %q; want the game's alone told why", told)
	}
}

// TestADroppedNameStaysOutForTheResumeWindow: a game whose host is away is dropped as
// one whose host is there, its row gone with it; its token is refused for good while
// the router keeps the name and, past the window, as a name never issued. A name the
// hub holds no door under, a dropped one among them, drops nothing.
func TestADroppedNameStaysOutForTheResumeWindow(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	game := &GameState{Phase: "occupied"}
	control, first := publishByHand(t, r.addr, PublishRequest{Game: game, Public: true})
	_ = control.Close()
	eventually(t, "the game listed as its host away", func() bool { return r.hub.Away(first.ID) && len(r.hub.Games()) == 1 })
	r.hub.mu.Lock()
	r.hub.resumeWindow = 500 * time.Millisecond
	r.hub.mu.Unlock()
	if unknown, away, again := r.hub.Drop("0123456789abcdef", ""), r.hub.Drop(first.ID, ""), r.hub.Drop(first.ID, ""); unknown || !away || again {
		t.Fatalf("dropped a name never issued %t, a game whose host is away %t, and it again %t; want the away game's one drop",
			unknown, away, again)
	}
	if r.hub.Away(first.ID) || len(r.hub.Games()) != 0 {
		t.Fatalf("a dropped game is still its host away %t, %d listed", r.hub.Away(first.ID), len(r.hub.Games()))
	}
	resume := func() error {
		conn, ans := publishByHand(t, r.addr, PublishRequest{ID: first.ID, Resume: first.Resume, Game: game})
		_ = conn.Close()
		return ans.Refused()
	}
	if err := resume(); !errors.Is(err, ErrDoorDropped) || RetryOf(err) != RetryNever {
		t.Fatalf("the dropped name's token was answered %v; want it refused for good as dropped", err)
	}
	time.Sleep(600 * time.Millisecond)
	if err := resume(); !errors.Is(err, ErrNoDoorToResume) {
		t.Fatalf("past the window the dropped name's token was answered %v; want a name nobody holds", err)
	}
}

// TestARebuiltRunResumesItsDoorsName: a run handed the name of the door the run it
// replaces held publishes under it, the game keeping when it was first published;
// a name the router no longer keeps is published anew instead of ending the door.
func TestARebuiltRunResumesItsDoorsName(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 2)
	game := func() GameState { return GameState{Phase: "waiting"} }
	first := &DoorTunnel{Router: r.addr, Public: true, Game: game}
	ctx, cancel := context.WithCancel(t.Context())
	published := make(chan string, 1)
	go first.Run(ctx, func(door string) { published <- door }, nil, nil)
	<-published
	held := first.Held()
	since := r.hub.Games()[0].Since
	cancel() // the run is rebuilt: its control connection closes and its name is kept
	eventually(t, "the door lost", func() bool { return !r.hub.Has(held.ID) })
	for _, c := range []struct {
		what    string
		resumes DoorName
		same    bool
	}{
		{"the name the run before held", held, true},
		{"a name the router never kept", DoorName{ID: "0123456789abcdef", Resume: "0000"}, false},
	} {
		next := &DoorTunnel{Router: r.addr, Public: true, Game: game, Resumes: c.resumes}
		ctx, cancel := context.WithCancel(t.Context())
		published := make(chan string, 4)
		go next.Run(ctx, func(door string) { published <- door }, nil, nil)
		select {
		case <-published:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: nothing was published", c.what)
		}
		got := next.Held().ID
		if (got == c.resumes.ID) != c.same || !r.hub.Has(got) {
			t.Fatalf("%s: published as %q; want the name kept %t", c.what, got, c.same)
		}
		if games := r.hub.Games(); c.same && (len(games) != 1 || !games[0].Since.Equal(since)) {
			t.Fatalf("%s: listed %+v; want the game first published at %v", c.what, games, since)
		}
		cancel()
		eventually(t, "the door lost", func() bool { return !r.hub.Has(got) })
	}
}

// TestADroppedGameKeepsItsDoorWhileItsHostSaysWhy: a game dropped with a line keeps
// its control connection, and so its guests' streams, for the grace after its host
// was told, the name gone at once; one dropped with no line closes at once.
func TestADroppedGameKeepsItsDoorWhileItsHostSaysWhy(t *testing.T) {
	t.Parallel()
	r := startDoorRouter(t, 1)
	const grace = 400 * time.Millisecond
	r.hub.dropGrace = grace
	for _, text := range []string{"Closed for the night", ""} {
		told := make(chan time.Time, 1)
		host := &DoorTunnel{Router: r.addr, Public: true, Game: func() GameState { return GameState{Phase: "occupied"} },
			Said: func(string) { told <- time.Now() }}
		lost := make(chan time.Time, 4)
		ended := pending(func() error {
			return host.Run(t.Context(), nil, nil, func(error) { lost <- time.Now() })
		})
		eventually(t, "the door published", func() bool { return r.hub.Has(host.Held().ID) })
		began := time.Now()
		if !r.hub.Drop(host.Held().ID, text) {
			t.Fatal("the game was not dropped")
		}
		_ = within(t, "the dropped run's refusal", ended)
		closed := (<-lost).Sub(began)
		switch {
		case text != "":
			if said := (<-told).Sub(began); said > grace/2 || closed < grace {
				t.Fatalf("told %v after its drop, the game's door closed %v after it; want it told at once and open for %v", said, closed, grace)
			}
		case closed >= grace:
			t.Fatalf("a game dropped with no line kept its door for %v", closed)
		}
	}
}

// publishTo publishes req at hub from an address, by hand, its run's end read off.
func publishTo(t *testing.T, hub *TunnelHub, from string, req PublishRequest) (*PublishedDoor, error) {
	t.Helper()
	run, router := net.Pipe()
	t.Cleanup(func() { _ = run.Close() })
	go func() { _, _ = link.DecodeWithin(run, MaxTunnelFrame) }()
	return hub.Publish(router, from, req)
}

// TestRoutedGamesAreListedAPageAtATimeTheOldestFirst: a page holds the public games
// placed after the one it is read after, in the order they were first published, and
// says whether more follow; a private game, a relay's door and an ended game are on
// none, and one whose host is away keeps its place.
func TestRoutedGamesAreListedAPageAtATimeTheOldestFirst(t *testing.T) {
	t.Parallel()
	hub := NewTunnelHub(func(id string) string { return id }, 16, 0)
	var public []*PublishedDoor
	for i, req := range []PublishRequest{
		{Game: &GameState{Tick: 1}, Public: true}, {Game: &GameState{Tick: 2}}, {Game: &GameState{Tick: 3}, Public: true},
		{}, {Game: &GameState{Tick: 5}, Public: true}, {Game: &GameState{Tick: 6}, Public: true}, {Game: &GameState{Tick: 7}, Public: true},
	} {
		d, err := publishTo(t, hub, "", req)
		if err != nil {
			t.Fatalf("door %d: %v", i+1, err)
		}
		if req.Public {
			public = append(public, d)
		}
	}
	ticks := func(games []RoutedGame) (out []uint64) {
		for _, g := range games {
			out = append(out, g.Game.Tick)
		}
		return out
	}
	first, more := hub.GamesAfter(0, 2)
	if !slices.Equal(ticks(first), []uint64{1, 3}) || !more {
		t.Fatalf("the first page of two holds %v, more %t", ticks(first), more)
	}
	hub.remove(public[2], true)  // tick 5 ends
	hub.remove(public[3], false) // tick 6's host goes away
	rest, more := hub.GamesAfter(first[1].Place, 8)
	if !slices.Equal(ticks(rest), []uint64{6, 7}) || more || rest[0].Away.IsZero() || !rest[1].Away.IsZero() {
		t.Fatalf("the page after it holds %v, more %t, away %v", ticks(rest), more, rest[0].Away)
	}
	if all := hub.Games(); !slices.Equal(ticks(all), []uint64{1, 3, 6, 7}) {
		t.Fatalf("every game listed: %v", ticks(all))
	}
}

// TestARunTurnedAwayByAFullHubKeepsItsName: a resume the hub has no room for is
// refused with its name still kept, so it resumes once a door has gone.
func TestARunTurnedAwayByAFullHubKeepsItsName(t *testing.T) {
	t.Parallel()
	hub := NewTunnelHub(func(id string) string { return id }, 1, 0)
	away, err := publishTo(t, hub, "", PublishRequest{})
	if err != nil {
		t.Fatal(err)
	}
	hub.remove(away, false)
	other, err := publishTo(t, hub, "", PublishRequest{})
	if err != nil {
		t.Fatal(err)
	}
	resume := PublishRequest{ID: away.id, Resume: away.resume}
	var refused *Refusal
	if _, err := publishTo(t, hub, "", resume); !errors.As(err, &refused) || refused.Code != RefusalFull {
		t.Fatalf("a resume into a full hub: %v", err)
	}
	hub.remove(other, true)
	if back, err := publishTo(t, hub, "", resume); err != nil || back.id != away.id {
		t.Fatalf("the resume once a door had gone: %v", err)
	}
}

// TestAHubKeepsNoMoreLostNamesThanItsLeast: names lost past lostKept, in a hub
// carrying fewer doors, are forgotten from the one lost longest.
func TestAHubKeepsNoMoreLostNamesThanItsLeast(t *testing.T) {
	t.Parallel()
	hub := NewTunnelHub(func(id string) string { return id }, 2, 0)
	var lost []*PublishedDoor
	for range lostKept + 6 {
		d, err := publishTo(t, hub, "", PublishRequest{})
		if err != nil {
			t.Fatal(err)
		}
		hub.remove(d, false)
		lost = append(lost, d)
	}
	if n := len(hub.lost); n != lostKept {
		t.Fatalf("the hub keeps %d lost names, want %d", n, lostKept)
	}
	oldest, newest := lost[0], lost[len(lost)-1]
	if _, err := publishTo(t, hub, "", PublishRequest{ID: oldest.id, Resume: oldest.resume}); !errors.Is(err, ErrNoDoorToResume) {
		t.Fatalf("the name lost longest: %v", err)
	}
	if _, err := publishTo(t, hub, "", PublishRequest{ID: newest.id, Resume: newest.resume}); err != nil {
		t.Fatalf("the name lost last: %v", err)
	}
}

// TestAnAddressAgesOutItsOwnLostNamesFirst: past the names a hub keeps, an address that
// loses doors in turn has its own oldest forgotten, a dropped one as a lost one, and
// another's kept; one that holds no other has the name lost longest of all forgotten. An
// edge that named no peer is one address, and each name still goes as its window ends.
func TestAnAddressAgesOutItsOwnLostNamesFirst(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ losing, other string }{{"10.0.0.1", "10.0.0.2"}, {"10.0.0.1", ""}, {"", "10.0.0.2"}} {
		hub := NewTunnelHub(func(id string) string { return id }, 2, 0)
		publish := func(from string) *PublishedDoor {
			t.Helper()
			d, err := publishTo(t, hub, from, PublishRequest{})
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		lose := func(from string) *PublishedDoor { d := publish(from); hub.remove(d, false); return d }
		drop := func(d *PublishedDoor) *PublishedDoor { hub.Drop(d.id, ""); return d }
		kept := func(what string, d *PublishedDoor, want bool) {
			t.Helper()
			if _, ok := hub.lost[d.id]; ok != want {
				t.Fatalf("%q losing doors beside %q: %s is kept %t, want %t", tt.losing, tt.other, what, ok, want)
			}
		}
		lost, dropped := lose(tt.other), drop(publish(tt.other))
		own := []*PublishedDoor{drop(publish(tt.losing)), drop(lose(tt.losing))}
		for range lostKept + 6 {
			own = append(own, lose(tt.losing))
		}
		kept("the other's lost name", lost, true)
		kept("the other's dropped name", dropped, true)
		oldest := own[len(own)-(lostKept-2)] // beside the other's two
		kept("the oldest of its own there is room for", oldest, true)
		if n := len(hub.lost); n != lostKept {
			t.Fatalf("%q losing doors beside %q: the hub keeps %d names, want %d", tt.losing, tt.other, n, lostKept)
		}
		lose("10.0.0.3")
		kept("the name lost longest, a third address holding none,", lost, false)
		lose(tt.other)
		kept("the other's dropped name, the other losing its next,", dropped, false)
		kept("the oldest of its own there is room for", oldest, true)

		due := hub.lost[own[len(own)-lostKept/2].id].until
		hub.expire(due)
		for _, l := range hub.lost {
			if !due.Before(l.until) {
				t.Fatalf("a name due %s is kept at %s", l.until, due)
			}
		}
		left := len(hub.lost)
		if hub.expire(due.Add(hub.resumeWindow)); left == 0 || len(hub.lost) != 0 {
			t.Fatalf("%d names are kept as half the windows end and %d once all have", left, len(hub.lost))
		}
	}
}
