package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
	"github.com/lixenwraith/vif/pkg/websocket"
)

const routedID = "0123456789abcdef"

// testPod stands in for a session's game port: it records the name it is sent, speaks
// first as a door does (opening), then echoes the stream until the far side ends it.
type testPod struct {
	addr     string
	accepted atomic.Int32
	names    chan string
}

func startPod(t *testing.T) *testPod {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	pod := &testPod{addr: listener.Addr().String(), names: make(chan string, 8)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			pod.accepted.Add(1)
			go func() {
				defer conn.Close()
				name, err := network.ReadSessionRoute(conn)
				if err != nil {
					return
				}
				pod.names <- name
				_ = opening().Encode(conn)
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return pod
}

// opening is the frame a stand-in door that asks a dial nothing opens with, in its
// question's place, and opened reads it on a dial the router passed it on to.
func opening() *link.Message { return link.NewMessage(network.MsgEvent, nil) }

func opened(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if msg, err := link.Decode(conn); err != nil || msg.Type != network.MsgEvent {
		t.Fatalf("the dial read %v, %v; want the frame its door opened with", msg, err)
	}
}

// startFrontDoor serves a front door whose every session resolves to pod, set up
// further by with.
func startFrontDoor(t *testing.T, sessions sessionAllocator, held *holds, joins *network.AdmissionLimiter, pod *testPod, with ...func(*tcpRouter)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	router := newTCPRouter(sessions, held, joins, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, router.game, _ = net.SplitHostPort(pod.addr)
	for _, set := range with {
		set(router)
	}
	go router.serve(listener)
	return listener.Addr().String()
}

// startBrowserRoute serves a browser route this allocator terminates, whose every
// session resolves to pod, and returns its ws:// prefix. The origin it answers is
// its own URL's, the one a native client sends.
func startBrowserRoute(t *testing.T, sessions sessionAllocator, held *holds, pod *testPod) string {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	api := newAPIServer(sessions, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{WebOrigin: "http://" + server.Listener.Addr().String()}, held, nil)
	_, api.ws.route.game, _ = net.SplitHostPort(pod.addr)
	server.Config.Handler = api
	server.Start()
	t.Cleanup(server.Close)
	return "ws://" + server.Listener.Addr().String() + wsRoutePrefix
}

// released waits for held to carry nothing, as it does once every splice has ended.
func released(t *testing.T, held *holds) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		held.mu.Lock()
		n := len(held.n)
		held.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a closed connection kept its session's slot")
		}
	}
}

// join dials as vif -join vif://<addr>/<id> does and returns why it was refused.
func join(addr, id string) error {
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName = id
	pending, _, err := network.DialSession(addr, cfg)
	if err == nil {
		_ = pending.Close()
	}
	return err
}

// TestEitherRouteRefusesBeforeDialing covers each answer short of a pod over the
// front door and the browser route alike: none of them may cost that pod a
// connection, and a dialer that named a session is told why in the stream, and
// whether a retry can help, which a page reads where it is never shown a status.
func TestEitherRouteRefusesBeforeDialing(t *testing.T) {
	pod := startPod(t)
	// A closed listener's port can go to another package's listener while go test
	// ./... runs, and that one answers the dial. A held connection keeps its own end's
	// port bound, and nothing listens there, so a dial to it is refused.
	far, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = far.Close() })
	near, err := net.Dial("tcp", far.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = near.Close() })
	refusing := &testPod{addr: near.LocalAddr().String()}
	for _, tc := range []struct {
		name, id, want string
		routeErr       error
		pod            *testPod
		retry          network.Retry
	}{
		{"an identifier no session could have", "not-a-session", "no such session", nil, pod, network.RetryNever},
		{"an unknown session", routedID, "no such session", errSessionUnknown, pod, network.RetryNever},
		{"a full session", routedID, "not accepting players", sessionRefusing(sessionHealth{Phase: "occupied", Capacity: 4, Guests: 4}), pod, network.RetryLater},
		{"a session closing its lobby", routedID, "not accepting players", sessionRefusing(sessionHealth{Phase: "waiting", Capacity: 4, Guests: 1}), pod, network.RetrySoon},
		{"a draining session", routedID, "not accepting players", sessionRefusing(sessionHealth{Phase: "draining", Capacity: 4, Guests: 1}), pod, network.RetryNever},
		{"a session with no reachable pod", routedID, "no reachable pod", errSessionUnroutable, pod, network.RetryLater},
		{"a pod that refuses the dial", routedID, "no reachable pod", nil, refusing, network.RetryLater},
	} {
		sessions := &fakeSessionAllocator{podIP: "127.0.0.1", routeErr: tc.routeErr}
		for route, addr := range map[string]string{
			"front door":    startFrontDoor(t, sessions, newHolds(1), network.NewAdmissionLimiter(), tc.pod),
			"browser route": startBrowserRoute(t, sessions, newHolds(1), tc.pod) + tc.id,
		} {
			err := join(addr, tc.id)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
				t.Errorf("%s over the %s: joined with %v, want a refusal naming %q", tc.name, route, err, tc.want)
			}
			if route == "browser route" && tc.id != routedID {
				continue // a malformed path is answered before the upgrade
			}
			if status := new(websocket.HandshakeError); errors.As(err, &status) {
				t.Errorf("%s over the %s: refused with %d before the upgrade", tc.name, route, status.Status)
			}
			if got := network.RetryOf(err); got != tc.retry {
				t.Errorf("%s over the %s: %v reads as retry %d, want %d", tc.name, route, err, got, tc.retry)
			}
		}
	}

	// A stream that does not open with a route frame is no vif dialer, so it is
	// closed with nothing written back.
	addr := startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(), pod)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := link.NewMessage(network.MsgEvent, nil).Encode(conn); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if reply, err := io.ReadAll(conn); err != nil || len(reply) != 0 {
		t.Errorf("an epoch opening was answered with %q, %v", reply, err)
	}
	if n := pod.accepted.Load(); n != 0 {
		t.Fatalf("refused dials reached the pod %d time(s)", n)
	}
}

// TestAStreamPastThePlacementBoundIsClosedAtOnce: both routes place with place, so
// neither queues a stream behind silent ones it is still reading.
// waitingFrom dials the front door as an edge would for src, its PROXY header
// written and nothing after, or with no header for an empty src, and waits for the
// connection to hold the place in room that makes it hold n.
func waitingFrom(t *testing.T, room *waiting, addr, src string, n int) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if src != "" {
		if _, err := fmt.Fprintf(conn, "PROXY TCP4 %s 10.9.9.9 4000 7777\r\n", src); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the connection's place in the waiting room", func() bool {
		room.mu.Lock()
		defer room.mu.Unlock()
		return room.all.Len() == n && (src == "" || len(room.from[src]) > 0)
	})
	return conn
}

// hungUp reports whether the far end closed conn, as against leaving it silent.
func hungUp(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, err := conn.Read(make([]byte, 1))
	var timeout net.Error
	return err != nil && !(errors.As(err, &timeout) && timeout.Timeout())
}

// TestSilentConnectionsGiveTheirPlacesToADialThatSpeaks: with the waiting room full
// of connections that say nothing, the edge's header included, a dial that speaks
// is placed all the same, and the one silent longest is closed for it, no other.
func TestSilentConnectionsGiveTheirPlacesToADialThatSpeaks(t *testing.T) {
	pod := startPod(t)
	room := newWaiting(3, 2)
	addr := startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(), pod,
		func(r *tcpRouter) { r.waiting, r.proxyProtocol = room, true })
	first := waitingFrom(t, room, addr, "", 1)
	second := waitingFrom(t, room, addr, "", 2)
	waitingFrom(t, room, addr, "", 3)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "PROXY TCP4 10.0.0.9 10.9.9.9 4000 7777\r\n")
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(conn); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "ping")
	opened(t, conn)
	if echoed := make([]byte, 4); !readsFull(conn, echoed) || string(echoed) != "ping" {
		t.Fatal("a dial that spoke was not placed past a full waiting room")
	}
	if !hungUp(first) || hungUp(second) {
		t.Fatal("the place given up was not the longest silent connection's alone")
	}
}

func readsFull(conn net.Conn, p []byte) bool {
	_, err := io.ReadFull(conn, p)
	return err == nil
}

// TestAnAddressHoldsItsShareOfTheWaitingRoom: an address's connection past its
// share takes the place of its own longest silent, and another address's stays.
func TestAnAddressHoldsItsShareOfTheWaitingRoom(t *testing.T) {
	room := newWaiting(8, 2)
	addr := startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(), startPod(t),
		func(r *tcpRouter) { r.waiting, r.proxyProtocol = room, true })
	other := waitingFrom(t, room, addr, "10.0.0.2", 1)
	first := waitingFrom(t, room, addr, "10.0.0.1", 2)
	second := waitingFrom(t, room, addr, "10.0.0.1", 3)
	waitingFrom(t, room, addr, "10.0.0.1", 3)
	if !hungUp(first) || hungUp(second) || hungUp(other) {
		t.Fatal("the address's third connection did not take its own first's place alone")
	}
}

// slowSessions holds each lookup until released, as an API server under load does.
type slowSessions struct {
	*fakeSessionAllocator
	release chan struct{}
}

func (s slowSessions) routeSession(ctx context.Context, id string, kind network.AdmissionKind) (string, error) {
	<-s.release
	return s.fakeSessionAllocator.routeSession(ctx, id, kind)
}

// TestAPodLookupPastTheBoundIsRefusedForARetry: with routePlacing lookups under way
// a dial for a pod is told so in a join reply it retries on, and none is queued.
func TestAPodLookupPastTheBoundIsRefusedForARetry(t *testing.T) {
	sessions := slowSessions{&fakeSessionAllocator{podIP: "127.0.0.1"}, make(chan struct{})}
	var router *tcpRouter
	addr := startFrontDoor(t, sessions, newHolds(4), network.NewAdmissionLimiter(), startPod(t), func(r *tcpRouter) {
		r.placing, router = make(chan struct{}, 1), r
	})
	first, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	defer close(sessions.release)
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(first); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first lookup under way", func() bool { return len(router.placing) == 1 })
	err = join(addr, routedID)
	if err == nil || !strings.Contains(err.Error(), errPlacing.Reason) || network.RetryOf(err) != network.RetrySoon {
		t.Fatalf("a dial past the lookups under way answered %v", err)
	}
}

// TestTheFrontDoorReplaysTheNameAndSplicesBothWays: the pod reads the name the
// dialer sent, the bytes after it arrive unread by the door, and each side's end
// reaches the other as a half-close.
func TestTheFrontDoorReplaysTheNameAndSplicesBothWays(t *testing.T) {
	pod := startPod(t)
	addr := startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(), pod)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	opened(t, conn)
	if echoed, err := io.ReadAll(conn); err != nil || string(echoed) != "ping" {
		t.Fatalf("read back %q, %v; want ping and the pod's end", echoed, err)
	}
	if got := <-pod.names; got != routedID {
		t.Fatalf("the pod was sent %q, want %q", got, routedID)
	}
}

// TestTheBrowserRouteSplicesTheSocketToThePod: the pod reads the name the browser
// sent inside the socket, bytes pass both ways, and the allocator answers the
// browser's close.
func TestTheBrowserRouteSplicesTheSocketToThePod(t *testing.T) {
	pod := startPod(t)
	route := startBrowserRoute(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), pod)
	conn, err := websocket.Dial(t.Context(), route+routedID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	opened(t, conn)
	echoed := make([]byte, 4)
	if _, err := io.ReadFull(conn, echoed); err != nil || string(echoed) != "ping" {
		t.Fatalf("read back %q, %v", echoed, err)
	}
	if got := <-pod.names; got != routedID {
		t.Fatalf("the pod was sent %q, want the name the browser sent", got)
	}
	start := time.Now()
	if err := conn.Close(); err != nil || time.Since(start) > time.Second {
		t.Fatalf("Close = %v after %s; the allocator did not answer the close", err, time.Since(start))
	}
}

// TestTheSessionCeilingSpansBothRoutes: a browser holding the session's one slot
// refuses a native dial before any pod is dialed, and its close admits the next.
func TestTheSessionCeilingSpansBothRoutes(t *testing.T) {
	pod := startPod(t)
	held := newHolds(1)
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1"}
	addr := startFrontDoor(t, sessions, held, network.NewAdmissionLimiter(), pod)
	browser, err := websocket.Dial(t.Context(), startBrowserRoute(t, sessions, held, pod)+routedID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(browser); err != nil {
		t.Fatal(err)
	}
	<-pod.names
	if err := join(addr, routedID); err == nil || !strings.Contains(err.Error(), "as many connections") {
		t.Fatalf("a dial past the ceiling returned %v", err)
	}
	if n := pod.accepted.Load(); n != 1 {
		t.Fatalf("the pod was dialed %d time(s), want the browser's alone", n)
	}

	_ = browser.Close()
	released(t, held)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(conn); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pod.names:
	case <-time.After(2 * time.Second):
		t.Fatal("a released slot did not admit the next dial")
	}
}

// TestTheRoutersCeilingIsOneOverItsPlayersAndSpectators: the front door and the
// browser route charge one ceiling, a player's connection and a spectator alike, each
// at its route's cost; a dial past it is refused as the router's own, before any pod
// or feed is dialed, and a connection or a spectator that ends gives its charge back.
func TestTheRoutersCeilingIsOneOverItsPlayersAndSpectators(t *testing.T) {
	pod, feeding := startPod(t), startFeedingPod(t, network.Key{})
	feeding.start(t, game(1), 0)
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1"}
	joins := network.NewAdmissionLimiterOf(time.Minute, 100)
	// Room for a front-door player and a front-door spectator: a browser one is dearer.
	whole := newCeiling(carryKinds[carryPlayer].frontDoor+carryKinds[carrySpectator].frontDoor, 0)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	front := newTCPRouter(sessions, newHolds(4), joins, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, front.game, _ = net.SplitHostPort(pod.addr)
	front.ceiling = whole
	go front.serve(listener)
	addr := listener.Addr().String()
	server := httptest.NewUnstartedServer(nil)
	api := newAPIServer(sessions, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{WebOrigin: "http://" + server.Listener.Addr().String()}, newHolds(4), joins)
	_, api.ws.route.game, _ = net.SplitHostPort(feeding.addr)
	watched := newAudiences(8, 0)
	watched.linger = 20 * time.Millisecond
	api.showSessions(watched)
	api.carryUnder(whole)
	server.Config.Handler = api
	server.Start()
	t.Cleanup(server.Close)
	socket := func() (net.Conn, error) {
		return websocket.Dial(t.Context(), "ws://"+server.Listener.Addr().String()+wsRoutePrefix+routedID, nil)
	}
	full := func(what string, err error, code network.RefusalCode) {
		t.Helper()
		if !errors.Is(err, &network.Refusal{Code: code}) || !strings.Contains(err.Error(), carryFull) {
			t.Fatalf("%s past the router's ceiling ended %v, want its own refusal", what, err)
		}
	}

	player, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(player); err != nil {
		t.Fatal(err)
	}
	<-pod.names
	_, _, err = spectate(addr, routedID, socket)
	full("a spectator", err, network.RefusalAudience)
	full("a second player", join(addr, routedID), network.RefusalFull)
	if dials, accepted := feeding.dials.Load(), pod.accepted.Load(); dials != 0 || accepted != 1 {
		t.Fatalf("refused dials cost the pods %d feed dial(s) and %d connection(s), want the player's alone", dials, accepted)
	}

	_ = player.Close()
	eventually(t, "the player's charge given back", func() bool { return whole.used.Load() == 0 })
	// Room for a spectator and its session's feed, and a byte less than a player's beside.
	whole.bound(carryKinds[carrySpectator].browser+audienceCost+carryKinds[carryPlayer].frontDoor-1, 0)
	pending, _, err := spectate(addr, routedID, socket)
	port, _ := fed(t, pending, err)
	full("a player beside the spectator", join(addr, routedID), network.RefusalFull)
	_ = port.Close()
	eventually(t, "the spectator's charge and its feed's given back", func() bool { return whole.used.Load() == 0 })
}

// TestAnAddressHasOneJoinBudgetOverBothRoutes holds the game's own budget against
// the player's address, which the pod no longer sees: the front door keys it on the
// dialer and the browser route on the edge's header, each before a lookup.
func TestAnAddressHasOneJoinBudgetOverBothRoutes(t *testing.T) {
	sessions := &fakeSessionAllocator{routeErr: errSessionUnknown}
	joins := network.NewAdmissionLimiterOf(time.Minute, 1)
	addr := startFrontDoor(t, sessions, newHolds(1), joins, startPod(t))
	if err := join(addr, routedID); err == nil || !strings.Contains(err.Error(), "no such session") {
		t.Fatalf("the budget's one dial returned %v", err)
	}
	if err := join(addr, routedID); err == nil || !strings.Contains(err.Error(), "too often") {
		t.Fatalf("a dial past the budget returned %v", err)
	}

	var player atomic.Value
	server := httptest.NewUnstartedServer(nil)
	api := newAPIServer(sessions, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{WebOrigin: "http://" + server.Listener.Addr().String(), ClientAddressHeader: "X-Real-IP"},
		newHolds(1), joins)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Real-IP", player.Load().(string))
		api.ServeHTTP(w, r)
	})
	server.Start()
	defer server.Close()
	route := "ws://" + server.Listener.Addr().String() + wsRoutePrefix + routedID
	for _, tc := range []struct{ player, want string }{{"127.0.0.1", "too often"}, {"192.0.2.1", "no such session"}} {
		player.Store(tc.player)
		if err := join(route, routedID); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("a browser at %s was answered %v, want a refusal naming %q", tc.player, err, tc.want)
		}
	}
}

// accountingLog collects the router's log lines for a test to read.
type accountingLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *accountingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *accountingLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestAPlacedConnectionIsAccountedForAsItCloses: a connection the front door placed
// is logged as it ends with the session, the bytes each way and the seconds, and
// never the dialer's address.
func TestAPlacedConnectionIsAccountedForAsItCloses(t *testing.T) {
	pod := startPod(t)
	logs := &accountingLog{}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	router := newTCPRouter(&fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(),
		slog.New(slog.NewTextHandler(logs, nil)))
	_, router.game, _ = net.SplitHostPort(pod.addr)
	go router.serve(listener)
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	opened(t, conn)
	if echoed, err := io.ReadAll(conn); err != nil || string(echoed) != "ping" {
		t.Fatalf("read back %q, %v; want ping and the pod's end", echoed, err)
	}
	_ = conn.Close()
	var line string
	for deadline := time.Now().Add(2 * time.Second); line == ""; time.Sleep(5 * time.Millisecond) {
		for _, l := range strings.Split(logs.String(), "\n") {
			if strings.Contains(l, "session route closed") {
				line = l
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no accounting line in:\n%s", logs.String())
		}
	}
	for _, want := range []string{"session=" + routedID, "bytes_in=4", "bytes_out=4", "seconds="} {
		if !strings.Contains(line, want) {
			t.Fatalf("the accounting line %q lacks %s", line, want)
		}
	}
	if strings.Contains(line, "127.0.0.1:") {
		t.Fatalf("the accounting line names the dialer: %q", line)
	}
}

// askingPod stands in for a pod that takes the site's tickets: it asks every dial
// for a ticket, verifies the one the router minted under the router's key and
// records it, then refuses the dial so its test can read the result.
type askingPod struct {
	addr    string
	tickets chan network.TicketBody
	keys    chan []string
	bound   chan network.Admission
	ended   chan error // how each handshake it answered ended
	gate    *network.TicketGate

	mu     sync.Mutex  // over what a test changes while dials are answered (takes)
	passes network.Key // the session's authority, whose passes it takes; empty takes none
	open   bool        // it takes any key and no ticket
}

func startAskingPod(t *testing.T, router network.Key) *askingPod {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	pod := &askingPod{addr: listener.Addr().String(), tickets: make(chan network.TicketBody, 8), keys: make(chan []string, 8),
		bound: make(chan network.Admission, 32), ended: make(chan error, 32), gate: &network.TicketGate{Keys: [][]byte{router.Public()}, Session: routedID}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go pod.answer(conn)
		}
	}()
	return pod
}

// takes has the dials answered from here on admitted by passes of the authority given,
// and, where open, by any key and no ticket.
func (pod *askingPod) takes(passes network.Key, open bool) {
	pod.mu.Lock()
	defer pod.mu.Unlock()
	pod.passes, pod.open = passes, open
}

// answer runs the pod's handshake on a dial, its own listener's or a tunnel's stream.
func (pod *askingPod) answer(conn net.Conn) {
	defer conn.Close()
	pod.mu.Lock()
	passes, open := pod.passes, pod.open
	pod.mu.Unlock()
	c := network.Coordinator{
		Name: routedID,
		Ticket: func(shown *network.Signed, keys []string) (*network.TicketBody, error) {
			body, err := pod.gate.Admit(shown, keys, network.AdmitPlay)
			if err == nil {
				pod.tickets <- *body
				pod.keys <- keys
			}
			return body, err
		},
		Leaves: pod.gate.Leaves,
		Assign: func(a network.Admission) (network.SessionOffer, error) {
			pod.bound <- a
			return network.SessionOffer{}, &network.Refusal{Code: network.RefusalFull, Reason: "the stand-in seats nobody"}
		},
	}
	if open {
		c.Ticket, c.Leaves = nil, nil
	}
	if passes.Valid() {
		c.Authority = passes.ID
		c.Pass = func(shown *network.Signed, _ []string) (*network.PassBody, error) {
			body, err := network.VerifyPass(shown, func(network.AuthorityTerm) []byte { return passes.Public() }, time.Now())
			return &body, err
		}
	}
	_, err := network.HostAcceptor(c, 2*time.Second)(conn)
	pod.ended <- err
}

// publish has the stand-in publish tunnel until the test ends, answering each stream of
// it as it answers a dial, its gate taking tickets for that door alone; it returns the
// door's name.
func (pod *askingPod) publish(t *testing.T, tunnel *network.DoorTunnel) string {
	t.Helper()
	pod.gate.Door = func() string { return tunnel.Held().ID }
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = tunnel.Run(ctx, nil, pod.answer, nil)
	}()
	t.Cleanup(func() { stop(); <-done })
	eventually(t, "the door published", func() bool { return tunnel.Door() != "" })
	return tunnel.Held().ID
}

// TestATicketNamesTheDoorItsDialWasPlacedOn: a dial placed on a door a run published is
// given a ticket naming the router's id for that door, which the door's gate admits, and
// one placed on a pod a ticket naming none, though the door answers to the pod's name.
func TestATicketNamesTheDoorItsDialWasPlacedOn(t *testing.T) {
	router := network.NewKey()
	pod, run := startAskingPod(t, router), startAskingPod(t, router)
	addr, _ := startDoorFrontDoor(t, &testPod{addr: pod.addr}, 2, nil, func(r *tcpRouter) {
		r.ticket, r.holds, r.sessions = router, newHolds(4), &fakeSessionAllocator{podIP: "127.0.0.1"}
	})
	door := run.publish(t, &network.DoorTunnel{Router: addr, Session: routedID})
	for _, tc := range []struct {
		what, dialed, door string
		at                 *askingPod
	}{{"a pod", routedID, "", pod}, {"a published door", door, door, run}} {
		if err := join(addr, tc.dialed); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
			t.Fatalf("a dial placed on %s ended %v, want the stand-in's refusal past its ticket", tc.what, err)
		}
		if ticket := <-tc.at.tickets; ticket.Door != tc.door || ticket.Session != routedID {
			t.Errorf("a dial placed on %s came with a ticket for door %q of session %q, want door %q", tc.what, ticket.Door, ticket.Session, tc.door)
		}
	}
}

// TestTheFrontDoorMintsATicketForTheKeyTheDialProves: the pod's question reaches
// the dialer through the router, the dialer's proofs come back, and the pod receives
// a ticket under the router's key naming the dialer's address and first key, which
// its gate admits once; a dial that reaches the pod by another way gets none.
func TestTheFrontDoorMintsATicketForTheKeyTheDialProves(t *testing.T) {
	router := network.NewKey()
	pod := startAskingPod(t, router)
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1"}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	door := newTCPRouter(sessions, newHolds(2), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, door.game, _ = net.SplitHostPort(pod.addr)
	door.ticket = router
	go door.serve(listener)

	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName = routedID
	err = join(listener.Addr().String(), routedID)
	if !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
		t.Fatalf("the dial through the router ended %v, want the stand-in's refusal past its ticket", err)
	}
	ticket, keys := <-pod.tickets, <-pod.keys
	if ticket.Subject != "addr:127.0.0.1" || ticket.Session != routedID || network.EncodeKey(ticket.Key) != keys[0] {
		t.Fatalf("the ticket names %+v for keys %q", ticket, keys)
	}
	if err := join(pod.addr, routedID); !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
		t.Fatalf("a dial straight at the pod ended %v, want it sent to the router", err)
	}

	// The browser route mints the same ticket, for the address it sees.
	server := httptest.NewUnstartedServer(nil)
	api := newAPIServer(sessions, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{WebOrigin: "http://" + server.Listener.Addr().String()}, newHolds(2), nil)
	_, api.ws.route.game, _ = net.SplitHostPort(pod.addr)
	api.admitWith(router)
	server.Config.Handler = api
	server.Start()
	t.Cleanup(server.Close)
	cfg = network.DebugConfig(link.RolePeer, "")
	cfg.SessionName = routedID
	cfg.Dial = func() (net.Conn, error) {
		return websocket.Dial(t.Context(), "ws://"+server.Listener.Addr().String()+wsRoutePrefix+routedID, nil)
	}
	pending, _, err := network.DialSession("ws://unused/", cfg)
	if err == nil {
		_ = pending.Close()
	}
	if !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
		t.Fatalf("the browser route ended %v", err)
	}
	if ticket := <-pod.tickets; ticket.Subject != "addr:127.0.0.1" {
		t.Fatalf("the browser route's ticket names %q", ticket.Subject)
	}
	<-pod.keys
	resp, err := http.Get(server.URL + "/vif/api/keys")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), router.ID()) {
		t.Fatalf("/vif/api/keys answered %d %s", resp.StatusCode, body)
	}
}

// TestTheExchangeRelaysWhatTheRouterDoesNotOwnUnchanged: the answer the door receives
// is the dial's own but for the ticket the router adds and the sign-in it keeps back,
// however that is spelled: a field this build does not know goes on as it was written.
// A router with no key keeps the sign-in back too, and there it adds no ticket, asks
// about no account and moves no budget.
func TestTheExchangeRelaysWhatTheRouterDoesNotOwnUnchanged(t *testing.T) {
	for what, key := range map[string]network.Key{"a router with a ticket key": network.NewKey(), "a router with none": {}} {
		var asked atomic.Int32
		identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			_, _ = w.Write([]byte(`{"account":{"id":"7","name":"alice"}}`))
		}))
		t.Cleanup(identity.Close)
		quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
		door := newTCPRouter(nil, newHolds(2), network.NewAdmissionLimiterOf(time.Minute, 1), quiet)
		var err error
		if door.accounts, err = newIdentityClient(identity.URL+"/vif/api/auth/", identity.URL+"/introspect", quiet); err != nil {
			t.Fatal(err)
		}
		door.ticket = key
		from := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1}
		if err := door.admit.Admit(from); err != nil { // as the route frame charged it
			t.Fatal(err)
		}
		client, dialer := net.Pipe()
		upstream, pod := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			door.carry(client, upstream, placement{id: routedID, name: routedID}, from, "")
		}()

		const nonce = "a nonce"
		ask, _ := json.Marshal(network.AuthResponse{Methods: []string{network.MethodTicket}, Nonce: nonce})
		go func() { _ = link.NewMessage(network.MsgAuthResponse, ask).Encode(pod) }()
		if _, err := link.Decode(dialer); err != nil {
			t.Fatal(err)
		}
		unbound, _ := network.DoorBinding("", nil)
		proof, _ := json.Marshal([]network.Proof{network.NewKey().Prove(nonce, unbound)})
		const unknown = `{"account":"a <b> & c","terms":[1,2]}`
		answer := `{"keys":` + string(proof) + `,"SIGN_IN":"` + signIn() + `","publish":` + unknown + `}`
		go func() { _ = link.NewMessage(network.MsgAuthRequest, []byte(answer)).Encode(dialer) }()
		got, err := link.Decode(pod)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = dialer.Close(), pod.Close()
		<-done
		var fields map[string]json.RawMessage
		var typed network.AuthRequest
		if json.Unmarshal(got.Payload, &fields) != nil || json.Unmarshal(got.Payload, &typed) != nil {
			t.Fatalf("%s: the door received %q", what, got.Payload)
		}
		if string(fields["publish"]) != unknown || string(fields["keys"]) != string(proof) {
			t.Errorf("%s: the door received publish %s and keys %s; want both as the dial wrote them", what, fields["publish"], fields["keys"])
		}
		if typed.SignIn != "" || (typed.Ticket != nil) != key.Valid() {
			t.Errorf("%s: the door received sign-in %q and ticket %v; want no sign-in, and the router's ticket where it signs them",
				what, typed.SignIn, typed.Ticket)
		}
		// A ticket for an account moves the charge to it from the address it shares.
		moved, spent := door.admit.Admit(from) == nil, door.admit.AdmitKey(link.NameKey("acct:7")) != nil
		if (asked.Load() != 0) != key.Valid() || moved != key.Valid() || spent != key.Valid() {
			t.Errorf("%s: the account asked about %d time(s), the address's charge given back %t and the account's budget spent %t; want each %t",
				what, asked.Load(), moved, spent, key.Valid())
		}
	}
}

// TestTheExchangeChecksAProofAsItsDoorWill: behind an edge that ends TLS the router is
// shown no leaf, so it checks a dial's proof over the one the door named, its tunnel's: a
// dial through the same edge is given its ticket at the door, and a proof made over
// another leaf is refused by the router and never reaches the door.
func TestTheExchangeChecksAProofAsItsDoorWill(t *testing.T) {
	router := network.NewKey()
	run := startAskingPod(t, router)
	addr, _ := startDoorFrontDoor(t, startPod(t), 2, nil, func(r *tcpRouter) { r.ticket, r.holds = router, newHolds(4) })
	edge, _ := edgeBefore(t, addr)
	id := run.publish(t, &network.DoorTunnel{Router: "vifs://" + edge, Session: routedID})

	if err := join("vifs://"+edge, id); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
		t.Fatalf("a dial through the edge its door is published over ended %v, want the stand-in's refusal past its ticket", err)
	}
	if ticket, keys := <-run.tickets, <-run.keys; network.EncodeKey(ticket.Key) != keys[0] {
		t.Fatalf("the ticket names %+v for keys %q", ticket, keys)
	}
	<-run.ended
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = link.NewMessage(network.MsgSessionRoute, []byte(id)).Encode(conn)
	question, err := link.Decode(conn)
	var ask network.AuthResponse
	if err != nil || json.Unmarshal(question.Payload, &ask) != nil {
		t.Fatalf("the door asked %+v, %v", question, err)
	}
	other := []byte("another leaf")
	elsewhere, _ := network.DoorBinding(network.BoundLeaf, other, other)
	answer, _ := json.Marshal(network.AuthRequest{Bound: network.BoundLeaf, Leaf: ask.Leaves[0], Keys: []network.Proof{network.NewKey().Prove(ask.Nonce, elsewhere)}})
	_ = link.NewMessage(network.MsgAuthRequest, answer).Encode(conn)
	if reply, err := link.Decode(conn); err != nil || reply.Type != network.MsgJoinReply {
		t.Fatalf("a proof over another leaf was answered %+v, %v; want it refused", reply, err)
	}
	if err := <-run.ended; err == nil || errors.As(err, new(*network.Refusal)) {
		t.Fatalf("the door ended the dial of a proof over another leaf with %v, want its stream closed by the router", err)
	}
}

// boundTo reports a dial whose proofs were bound to leaf, or, for none, to none though it
// was shown one.
func boundTo(a network.Admission, leaf []byte) bool {
	want, _ := network.DoorBinding(network.BoundLeaf, leaf, leaf)
	if len(leaf) == 0 {
		want, _ = network.DoorBinding(network.BoundDeclined, nil)
	}
	return bytes.Equal(a.Binding, want)
}

// edgeBefore ends TLS under a certificate of its own ahead of the front door at addr and
// splices on in the clear, as a site's edge does; it returns its address and its leaf.
func edgeBefore(t *testing.T, addr string) (edge string, leaf []byte) {
	t.Helper()
	own, err := link.SelfSignedTLS([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", own)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				up, err := net.Dial("tcp", addr)
				if err != nil {
					_ = conn.Close()
					return
				}
				splice(conn, up, slog.New(slog.DiscardHandler))
			}()
		}
	}()
	return listener.Addr().String(), network.LeafBinding(own)
}

// TestADialIsBoundToTheCertificateItsRouteShowsIt: at a pod and at a published door alike,
// a dial binds what it proves to the leaf its own route showed it: the front door's, a
// browser route's with another, and one the edge renewed under a standing tunnel, once the
// router's file names each. One the file does not name stops the dial, which proves
// nothing; with no file a pod's dial is bound to none, and a door's to its tunnel's leaf.
func TestADialIsBoundToTheCertificateItsRouteShowsIt(t *testing.T) {
	router, named := network.NewKey(), &edgeLeaves{path: filepath.Join(t.TempDir(), "leaves"), log: slog.New(slog.DiscardHandler)}
	pod, run := startAskingPod(t, router), startAskingPod(t, router)
	sessions, joins := &fakeSessionAllocator{podIP: "127.0.0.1"}, network.NewSiteLimiter(time.Minute, 64, keysMin)
	addr, hub := startDoorFrontDoor(t, &testPod{addr: pod.addr}, 2, nil, func(r *tcpRouter) {
		r.ticket, r.holds, r.sessions, r.admit, r.edge = router, newHolds(4), sessions, joins, named
	})
	server := httptest.NewUnstartedServer(nil)
	web, webLeaf := edgeBefore(t, server.Listener.Addr().String())
	api := newAPIServer(sessions, slog.New(slog.DiscardHandler), nil, allocatorConfig{WebOrigin: "https://" + web}, newHolds(4), joins)
	api.routeDoors(hub)
	api.admitWith(router)
	_, api.ws.route.game, _ = net.SplitHostPort(pod.addr)
	api.behindEdge(named)
	server.Config.Handler = api
	server.Start()
	t.Cleanup(server.Close)

	front, frontLeaf := edgeBefore(t, addr)
	renewed, renewedLeaf := edgeBefore(t, addr)
	door := run.publish(t, &network.DoorTunnel{Router: "vifs://" + front, Session: routedID})
	names := func(leaves ...[]byte) {
		t.Helper()
		text := "# the edge's\n\n"
		for _, leaf := range leaves {
			text += "sha256:" + hex.EncodeToString(leaf) + "\n"
		}
		if err := os.WriteFile(named.path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const stops = "join by the link you were given"
	dials := func(when, route, base string, atPod, atDoor []byte) {
		t.Helper()
		for id, at := range map[string]struct {
			far  *askingPod
			leaf []byte
		}{routedID: {pod, atPod}, door: {run, atDoor}} {
			err := join(base+id, id)
			if at.leaf == nil {
				if !errors.Is(err, &network.Refusal{Code: network.RefusalCredential}) || !strings.Contains(err.Error(), stops) {
					t.Errorf("%s, a dial on %s of %s ended %v; want it stopped", when, route, id, err)
				}
				<-at.far.ended
				continue
			}
			if !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
				t.Errorf("%s, a dial on %s of %s ended %v; want the stand-in's refusal past its proofs", when, route, id, err)
				<-at.far.ended
				continue
			}
			if !boundTo(<-at.far.bound, at.leaf) {
				t.Errorf("%s, a dial on %s of %s was not bound to the leaf it was shown", when, route, id)
			}
			<-at.far.ended
		}
	}
	unbound := []byte{}
	dials("with no file", "the front door", "vifs://"+front+"/", unbound, frontLeaf)
	names(frontLeaf, webLeaf)
	dials("with both named", "the front door", "vifs://"+front+"/", frontLeaf, frontLeaf)
	dials("with both named", "the browser route", "wss://"+web+wsRoutePrefix, webLeaf, webLeaf)
	dials("before its next is named", "the front door", "vifs://"+renewed+"/", nil, nil)
	names(frontLeaf, renewedLeaf, webLeaf)
	dials("through its renewal", "the front door", "vifs://"+renewed+"/", renewedLeaf, renewedLeaf)
	dials("through its renewal", "the front door", "vifs://"+front+"/", frontLeaf, frontLeaf)

	// A redial shows its pass, which admits it with no ticket: the one it comes with says
	// what it was shown and is spent by nobody.
	authority, kept := network.NewKey(), network.NewKey()
	pod.takes(authority, false)
	pass, err := network.SignPass(authority, network.PassBody{Session: routedID, Authority: authority.Public(),
		Key: kept.Public(), Kind: network.AdmitPlay, Term: network.FirstTerm}, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.Keys, cfg.Passes = routedID, []network.Key{kept}, []*network.Signed{pass}
	if _, _, err := network.DialSession("vifs://"+front, cfg); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
		t.Fatalf("a redial by its pass ended %v; want the stand-in's refusal past its proofs", err)
	}
	if got := <-pod.bound; got.Pass == nil || got.Ticket != nil || !boundTo(got, frontLeaf) {
		t.Errorf("a redial came admitted by pass %v and ticket %v, bound to its leaf %t", got.Pass, got.Ticket, boundTo(got, frontLeaf))
	}

	// What no ticket can tell a pod is not asked of the dial: through a router that signs
	// none, and at a session made by hand, which takes none.
	keyless, _ := startDoorFrontDoor(t, &testPod{addr: pod.addr}, 2, nil, func(r *tcpRouter) {
		r.holds, r.sessions, r.edge = newHolds(4), sessions, named
	})
	edge, leaf := edgeBefore(t, keyless)
	names(leaf, frontLeaf)
	if _, _, err := network.DialSession("vifs://"+edge, cfg); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) || !boundTo(<-pod.bound, nil) {
		t.Errorf("a redial through a router that signs no ticket ended %v; want it admitted unbound", err)
	}
	pod.takes(authority, true)
	if err := join("vifs://"+front+"/"+routedID, routedID); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) || !boundTo(<-pod.bound, nil) {
		t.Errorf("a dial on a session that takes no ticket ended %v; want it admitted unbound", err)
	}
}

// TestTheEdgesCertificatesStandThroughAFileThatIsNotWhole: the last whole reading of the
// file stands while it is cut short, malformed, too long or names none, each recorded once;
// a line given twice is one certificate; and with the file gone none is named.
func TestTheEdgesCertificatesStandThroughAFileThatIsNotWhole(t *testing.T) {
	line := func(i int) string { return fmt.Sprintf("sha256:%064x\n", i) }
	many := ""
	for i := range network.MaxLeaves + 1 {
		many += line(i)
	}
	logs := &accountingLog{}
	edge := &edgeLeaves{path: filepath.Join(t.TempDir(), "leaves"), log: slog.New(slog.NewTextHandler(logs, nil))}
	first := []byte(nil)
	for _, step := range []struct {
		text  string
		named int
		said  string
	}{
		{line(1) + line(2) + line(1), 2, ""},
		{line(1) + line(3)[:30], 2, "64 hex digits"},
		{line(1) + "expired\n", 2, "64 hex digits"},
		{many, 2, "names 9 certificates, not 1 to 8"},
		{"# renewing\n", 2, "names 0 certificates, not 1 to 8"},
		{line(4), 1, "are read"},
	} {
		if err := os.WriteFile(edge.path, []byte(step.text), 0o644); err != nil {
			t.Fatal(err)
		}
		before := strings.Count(logs.String(), "\n")
		got := edge.read()
		edge.read()
		said, _ := strings.CutPrefix(logs.String(), strings.Join(strings.SplitAfter(logs.String(), "\n")[:before], ""))
		if len(got) != step.named || (step.said == "") != (said == "") || !strings.Contains(said, step.said) || strings.Count(said, "\n") > 1 {
			t.Errorf("%.40q names %d certificates and records %q; want %d and one record of %q", step.text, len(got), said, step.named, step.said)
		}
		first = got[0]
	}
	if first[31] != 4 {
		t.Errorf("the file read whole again names %x", first)
	}
	if err := os.Remove(edge.path); err != nil {
		t.Fatal(err)
	}
	if got := edge.read(); got != nil {
		t.Errorf("a file that is gone names %x", got)
	}
}

// TestARedialByItsPassIsNobodysAccount: a pass admits its dial, so the router asks nobody
// whose the sign-in beside it is and moves no budget; its ticket says what it was shown.
func TestARedialByItsPassIsNobodysAccount(t *testing.T) {
	edge := &edgeLeaves{path: filepath.Join(t.TempDir(), "leaves"), log: slog.New(slog.DiscardHandler)}
	if err := os.WriteFile(edge.path, fmt.Appendf(nil, "sha256:%064x\n", 7), 0o644); err != nil {
		t.Fatal(err)
	}
	asked := 0
	router := newTCPRouter(nil, newHolds(1), network.NewAdmissionLimiterOf(time.Hour, 0), slog.New(slog.DiscardHandler))
	router.ticket, router.edge = network.NewKey(), edge
	router.accounts = &identityClient{introspect: new(url.URL), log: router.log, http: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		asked++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"account":{"id":"7"}}`))}, nil
	})}}
	client, dialer := net.Pipe()
	upstream, pod := net.Pipe()
	for _, end := range []net.Conn{dialer, pod} {
		_ = end.SetDeadline(time.Now().Add(2 * time.Second))
	}
	done := make(chan error, 1)
	go func() {
		done <- router.exchange(client, upstream, placement{id: routedID, name: routedID}, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1}, "")
	}()
	go func() {
		ask, _ := json.Marshal(network.AuthResponse{Methods: []string{network.MethodTicket, network.MethodPass}, Nonce: "a nonce"})
		_ = link.NewMessage(network.MsgAuthResponse, ask).Encode(pod)
	}()
	var ask network.AuthResponse
	if msg, err := link.Decode(dialer); err != nil || json.Unmarshal(msg.Payload, &ask) != nil || len(ask.Leaves) != 1 {
		t.Fatalf("the dial was asked %+v, %v", ask, err)
	}
	unbound, _ := network.DoorBinding("", nil)
	answer, _ := json.Marshal(network.AuthRequest{Keys: []network.Proof{network.NewKey().Prove("a nonce", unbound)}, SignIn: signIn(), Pass: new(network.Signed)})
	go func() { _ = link.NewMessage(network.MsgAuthRequest, answer).Encode(dialer) }()
	var got network.AuthRequest
	if msg, err := link.Decode(pod); err != nil || json.Unmarshal(msg.Payload, &got) != nil || got.Pass == nil || got.Ticket == nil || got.SignIn != "" {
		t.Fatalf("the pod was answered %+v, %v", got, err)
	}
	body, err := network.VerifyTicket(got.Ticket, time.Now(), router.ticket.Public())
	if <-done != nil || err != nil || asked != 0 || body.Subject != "addr:192.0.2.1" || len(body.Leaves) != 1 {
		t.Errorf("the redial's ticket reads %+v, %v, its sign-in asked about %d time(s)", body, err, asked)
	}
}

// TestTheFrontDoorReadsTheEdgesHeaderAndEndsTLS: with -route-proxy-protocol the
// dialer's address is the header's, a connection without one is closed, and with
// -route-cert the door ends TLS, which a vifs:// dial opens.
func TestTheFrontDoorReadsTheEdgesHeaderAndEndsTLS(t *testing.T) {
	router := network.NewKey()
	pod := startAskingPod(t, router)
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1"}
	var own *tls.Config
	serve := func(proxy bool, serverTLS bool) string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		door := newTCPRouter(sessions, newHolds(4), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		_, door.game, _ = net.SplitHostPort(pod.addr)
		door.ticket, door.proxyProtocol = router, proxy
		if serverTLS {
			if door.tls, err = link.SelfSignedTLS([]string{"127.0.0.1"}); err != nil {
				t.Fatal(err)
			}
			own = door.tls
		}
		go door.serve(listener)
		return listener.Addr().String()
	}

	behindEdge := serve(true, false)
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName = routedID
	cfg.Dial = func() (net.Conn, error) {
		conn, err := net.Dial("tcp", behindEdge)
		if err == nil {
			_, err = conn.Write([]byte("PROXY TCP4 203.0.113.9 10.0.0.1 40000 7777\r\n"))
		}
		return conn, err
	}
	if _, _, err := network.DialSession("vif://unused:1/", cfg); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
		t.Fatalf("the dial behind the edge ended %v", err)
	}
	if ticket := <-pod.tickets; ticket.Subject != "addr:203.0.113.9" {
		t.Fatalf("the ticket names %q, want the header's address", ticket.Subject)
	}
	<-pod.keys
	if err := join(behindEdge, routedID); err == nil || errors.As(err, new(*network.Refusal)) {
		t.Fatalf("a dial with no header ended %v, want it closed unanswered", err)
	}

	secure := serve(false, true)
	if err := join("vifs://"+secure, routedID); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
		t.Fatalf("the vifs:// dial ended %v", err)
	}
	if ticket := <-pod.tickets; ticket.Subject != "addr:127.0.0.1" {
		t.Fatalf("the TLS door's ticket names %q", ticket.Subject)
	}
	<-pod.keys
	<-pod.bound // the edge's dial, which was shown nothing
	if leaf := network.LeafBinding(own); !boundTo(<-pod.bound, leaf) {
		t.Fatal("a dial at the TLS door was not bound to the certificate the router serves it")
	}
	if err := join(secure, routedID); err == nil || errors.As(err, new(*network.Refusal)) {
		t.Fatalf("a plain dial at the TLS door ended %v, want no vif answer", err)
	}
}

// TestADialerRefusedAgainWritesOneRecordAndACount: a peer that is not the edge, one that
// sends no header and an address whose account is past its budget each write one record a
// window, and the window's end says how many more were turned away.
func TestADialerRefusedAgainWritesOneRecordAndACount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &accountingLog{}
		router := newTCPRouter(nil, newHolds(1), network.NewAdmissionLimiterOf(time.Hour, 0), slog.New(slog.NewTextHandler(logs, nil)))
		router.ticket, router.proxyProtocol, router.proxyFrom = network.NewKey(), true, []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32")}
		router.accounts = &identityClient{introspect: new(url.URL), log: router.log, http: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"account":{"id":"7"}}`))}, nil
		})}}
		accept := func(peer string) {
			client, server := net.Pipe()
			go func() { _, _ = client.Write([]byte("no header at all")); _ = client.Close() }()
			router.accept(peered{server, &net.TCPAddr{IP: net.ParseIP(peer), Port: 9}})
		}
		spent := func() {
			client, dialer := net.Pipe()
			upstream, pod := net.Pipe()
			go func() {
				ask, _ := json.Marshal(network.AuthResponse{Methods: []string{network.MethodTicket}, Nonce: "a nonce"})
				_ = link.NewMessage(network.MsgAuthResponse, ask).Encode(pod)
			}()
			go func() {
				_, _ = link.Decode(dialer)
				unbound, _ := network.DoorBinding("", nil)
				answer, _ := json.Marshal(network.AuthRequest{Keys: []network.Proof{network.NewKey().Prove("a nonce", unbound)}, SignIn: signIn()})
				_ = link.NewMessage(network.MsgAuthRequest, answer).Encode(dialer)
				_, _ = io.Copy(io.Discard, dialer)
			}()
			router.carry(client, upstream, placement{id: routedID, name: routedID}, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1}, "")
		}
		for range 3 {
			accept("198.51.100.9")
			accept("203.0.113.7")
			spent()
		}
		time.Sleep(network.AdmitWindow)
		synctest.Wait()
		text := logs.String()
		for _, why := range []string{"front door connection from a peer that is not the edge",
			"front door connection without a PROXY header", "session route admission ended"} {
			if once, counted := strings.Count(text, `msg="`+why), strings.Count(text, `why="`+why+`" more=2`); once != 1 || counted != 1 {
				t.Errorf("%q was recorded %d time(s) and counted %d, want each once in\n%s", why, once, counted, text)
			}
		}
	})
}

// TestASignedInJoinIsChargedToTheAccountNotTheAddress: the route frame charges the
// address; a sign-in moves the charge to the account, which has a budget of its
// own, so the address keeps only its anonymous dials.
func TestASignedInJoinIsChargedToTheAccountNotTheAddress(t *testing.T) {
	router := network.NewKey()
	pod := startAskingPod(t, router)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	door := newTCPRouter(&fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(8), network.NewAdmissionLimiterOf(time.Minute, 2),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, door.game, _ = net.SplitHostPort(pod.addr)
	tok := signIn()
	door.ticket, door.accounts = router, introspecting(t, map[string]string{tok: "7"})
	if door.tls, err = link.SelfSignedTLS([]string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	go door.serve(listener)
	dial := func(token string) error {
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.SignIn, cfg.TLS = routedID, token, pinned(t, door.tls)
		pending, _, err := network.DialSession("vifs://"+listener.Addr().String(), cfg)
		if err == nil {
			_ = pending.Close()
		}
		return err
	}
	admitted := func(step string, err error) {
		t.Helper()
		if !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
			t.Fatalf("%s: %v", step, err)
		}
		<-pod.tickets
		<-pod.keys
	}
	admitted("the account's first dial", dial(tok))
	admitted("the account's second dial", dial(tok))
	if err := dial(tok); !errors.Is(err, &network.Refusal{Code: network.RefusalBudget}) || !strings.Contains(err.Error(), "this account") {
		t.Fatalf("the account's third dial in the window: %v", err)
	}
	// Three signed-in dials later the address has spent one of its two: the refused
	// dial's, which it keeps, since the route frame and the pod's question were spent.
	admitted("an anonymous dial beside them", dial(""))
	if err := dial(""); !errors.Is(err, &network.Refusal{Code: network.RefusalBudget}) || !strings.Contains(err.Error(), "this address") {
		t.Fatalf("the address's dial past its own budget: %v", err)
	}
}

// pinned is a dial's trust in the front door that serves this certificate, by the
// fingerprint its site hands out.
func pinned(t *testing.T, served *tls.Config) *tls.Config {
	t.Helper()
	trust, err := link.PinTLS(link.Fingerprint(served))
	if err != nil {
		t.Fatal(err)
	}
	return trust
}

// TestASignInNamesTheTicketsAccountOverTLSAlone: a dial that holds a site's sign-in
// shows it to a TLS front door it pins, the router asks the identity service which
// account it names and the ticket names that account; over a plain stream the dial
// keeps the token back and the ticket names the address; a token the service does not
// know names the address too, and the pod never sees the token.
func TestASignInNamesTheTicketsAccountOverTLSAlone(t *testing.T) {
	router := network.NewKey()
	pod := startAskingPod(t, router)
	tok := signIn()
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Token string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Token == tok {
			_, _ = w.Write([]byte(`{"account":{"id":"7","name":"alice"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"account":null}`))
	}))
	t.Cleanup(identity.Close)
	accounts, err := newIdentityClient(identity.URL+"/vif/api/auth/", identity.URL+"/introspect", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	served, err := link.SelfSignedTLS([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	serve := func(serverTLS bool) string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		door := newTCPRouter(&fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(4), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		_, door.game, _ = net.SplitHostPort(pod.addr)
		door.ticket, door.accounts = router, accounts
		if serverTLS {
			door.tls = served
		}
		go door.serve(listener)
		return listener.Addr().String()
	}
	dial := func(addr, token string) error {
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.SignIn, cfg.TLS = routedID, token, pinned(t, served)
		pending, _, err := network.DialSession(addr, cfg)
		if err == nil {
			_ = pending.Close()
		}
		return err
	}
	secure, plain := serve(true), serve(false)
	for name, tt := range map[string]struct {
		addr, token, subject, who string
	}{
		"a sign-in over TLS":        {"vifs://" + secure, tok, "acct:7", "alice"},
		"a sign-in over plain tcp":  {plain, tok, "addr:127.0.0.1", ""},
		"an unknown token over TLS": {"vifs://" + secure, signIn(), "addr:127.0.0.1", ""},
	} {
		if err := dial(tt.addr, tt.token); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
			t.Fatalf("%s: the dial ended %v", name, err)
		}
		ticket := <-pod.tickets
		<-pod.keys
		if ticket.Subject != tt.subject || ticket.Name != tt.who {
			t.Fatalf("%s: the ticket names %q as %q, want %q as %q", name, ticket.Subject, ticket.Name, tt.subject, tt.who)
		}
	}
}

// TestTheSignInCookieCountsFromTheSitesOriginAlone: the browser route answers the
// site and each origin listed after it, and reads the sign-in cookie on the site's
// upgrade alone, so a listed origin whose upgrade carries the same cookie is given
// the ticket a dial with no sign-in is: its address's.
func TestTheSignInCookieCountsFromTheSitesOriginAlone(t *testing.T) {
	const extension = "chrome-extension://abcdefghijklmnopabcdefghijklmnop"
	router := network.NewKey()
	pod := startAskingPod(t, router)
	var origin atomic.Value
	server := httptest.NewUnstartedServer(nil)
	site := "http://" + server.Listener.Addr().String()
	api := newAPIServer(&fakeSessionAllocator{podIP: "127.0.0.1"}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{WebOrigin: site, ListedOrigins: []string{extension}}, newHolds(2), nil)
	_, api.ws.route.game, _ = net.SplitHostPort(pod.addr)
	api.admitWith(router)
	tok := signIn()
	api.serveAccounts(introspecting(t, map[string]string{tok: "7"}))
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Origin", origin.Load().(string))
		r.AddCookie(&http.Cookie{Name: signInCookie, Value: tok})
		api.ServeHTTP(w, r)
	})
	server.Start()
	t.Cleanup(server.Close)
	for _, tc := range []struct{ origin, subject string }{{site, "acct:7"}, {extension, "addr:127.0.0.1"}} {
		origin.Store(tc.origin)
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.SessionName = routedID
		cfg.Dial = func() (net.Conn, error) {
			return websocket.Dial(t.Context(), "ws://"+server.Listener.Addr().String()+wsRoutePrefix+routedID, nil)
		}
		pending, _, err := network.DialSession("ws://unused/", cfg)
		if err == nil {
			_ = pending.Close()
		}
		if !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) {
			t.Fatalf("the upgrade from %s ended %v, want the stand-in's refusal past its ticket", tc.origin, err)
		}
		ticket := <-pod.tickets
		<-pod.keys
		if ticket.Subject != tc.subject {
			t.Errorf("the ticket for %s names %q, want %q", tc.origin, ticket.Subject, tc.subject)
		}
	}
}

// TestTheRoutersRecordsNameNobody: a front door under TLS and a browser route carry a
// join, a signed-in join and its rejoin, one cut off mid-exchange, a browser's, and a
// private routed game's join and spectator before an operator drops it; their records
// name no account, sign-in, origin, user agent or private game's name, and an address
// only where a stranger is refused.
func TestTheRoutersRecordsNameNobody(t *testing.T) {
	const (
		agent                 = "privacyprobe-agent/1.0"
		account, edgeNamed    = "privacyprobe", "198.51.100.23"
		refusedWithoutAHeader = "front door connection without a PROXY header"
	)
	token, cookie := signIn(), signIn()
	logs := &accountingLog{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	router := network.NewKey()
	pod := startAskingPod(t, router)
	var asked sync.Map // the sign-ins that reached the router, each asked of the service
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Token string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		asked.Store(req.Token, true)
		_, _ = w.Write([]byte(`{"account":{"id":"9c1e","name":"` + account + `"}}`))
	}))
	t.Cleanup(identity.Close)
	accounts, err := newIdentityClient(identity.URL+"/vif/api/auth/", identity.URL+"/introspect", logger)
	if err != nil {
		t.Fatal(err)
	}
	secure, err := link.SelfSignedTLS([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	watched := newAudiences(8, 8)
	var front *tcpRouter
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames, func(r *tcpRouter) {
		front = r
		r.log, r.sessions, r.ticket, r.accounts, r.tls, r.audiences = logger, &fakeSessionAllocator{podIP: "127.0.0.1"},
			router, accounts, secure, watched
		_, r.game, _ = net.SplitHostPort(pod.addr)
		r.holds = newHolds(4) // a place a dial: none is refused while the last one's still closes
	})
	overTLS := func(at string) (net.Conn, error) {
		raw, err := net.Dial("tcp", at)
		if err != nil {
			return nil, err
		}
		conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true})
		return conn, conn.Handshake()
	}
	join := func(id, signIn string, keys ...network.Key) {
		t.Helper()
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.SignIn, cfg.Keys, cfg.TLS = id, signIn, keys, pinned(t, secure)
		if pending, _, err := network.DialSession("vifs://"+addr, cfg); err == nil {
			_ = pending.Close()
		}
	}
	key := network.NewKey()
	join(routedID, "")
	join(routedID, token, key)
	join(routedID, token, key)
	if conn, err := overTLS(addr); err == nil {
		_ = link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(conn)
		_, _ = link.DecodeWithin(conn, network.MaxAuthFrame) // the pod's question, never answered
		raw := conn.(*tls.Conn).NetConn()
		_ = raw.(*net.TCPConn).SetLinger(0)
		_ = raw.Close()
	}

	// A run that hung up before its door was named.
	gone, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = gone.Close()
	published, _ := json.Marshal(network.PublishRequest{Protocol: network.ProtocolVersion})
	front.tunnel(gone, gone.RemoteAddr(), link.NewMessage(network.MsgSessionPublish, published))

	// A private routed game, whose door serves the feed of a host showing it.
	feeding := startFeedingPod(t, network.Key{})
	feeding.start(t, game(1), 1)
	private := &network.DoorTunnel{Router: "vifs://" + addr, Session: routedID, Dial: func(string) (net.Conn, error) { return overTLS(addr) },
		Game: func() network.GameState {
			return network.GameState{Phase: "occupied", Guests: 1, Capacity: 3, Admits: true, Spectators: 4}
		}}
	ctx, away := context.WithCancel(context.Background())
	hosted := make(chan struct{})
	go func() {
		defer close(hosted)
		_ = private.Run(ctx, nil, feeding.answer, nil)
	}()
	t.Cleanup(func() { away(); <-hosted })
	eventually(t, "the private game published", func() bool { return private.Door() != "" })
	name := private.Held().ID
	join(name, "")
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.Dial = name, func() (net.Conn, error) { return overTLS(addr) }
	if watching, _, err := network.WatchSession("vifs://"+addr, cfg); err != nil {
		t.Fatalf("the private game's spectator: %v", err)
	} else {
		fed(t, watching, nil)
	}

	// The browser route, behind an edge naming the player and passing its headers on.
	server := httptest.NewUnstartedServer(nil)
	site := "http://" + server.Listener.Addr().String()
	api := newAPIServer(&fakeSessionAllocator{podIP: "127.0.0.1"}, logger, nil,
		allocatorConfig{WebOrigin: site, ClientAddressHeader: "X-Real-IP"}, newHolds(2), nil)
	_, api.ws.route.game, _ = net.SplitHostPort(pod.addr)
	api.admitWith(router)
	api.serveAccounts(accounts)
	api.routeDoors(hub)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, wsRoutePrefix) {
			r.Header.Set("Origin", site)
			r.Header.Set("User-Agent", agent)
			r.Header.Set("X-Real-IP", edgeNamed)
			r.AddCookie(&http.Cookie{Name: signInCookie, Value: cookie})
		}
		api.ServeHTTP(w, r)
	})
	server.Start()
	t.Cleanup(server.Close)
	browser := network.DebugConfig(link.RolePeer, "")
	browser.SessionName = routedID
	browser.Dial = func() (net.Conn, error) {
		return websocket.Dial(t.Context(), "ws://"+server.Listener.Addr().String()+wsRoutePrefix+routedID, nil)
	}
	if pending, _, err := network.DialSession("ws://unused/", browser); err == nil {
		_ = pending.Close()
	}
	drop, err := http.Post(site+"/admin/drop", "application/json", strings.NewReader(`{"session":"`+name+`"}`))
	if err != nil || drop.StatusCode != http.StatusOK {
		t.Fatalf("the operator's drop of the private game: %v, %v", drop, err)
	}
	_ = drop.Body.Close()

	// A stranger reaching a front door that takes the edge's header, without one.
	stranger, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stranger.Close() })
	edge := newTCPRouter(&fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(), logger)
	edge.proxyProtocol = true
	go edge.serve(stranger)
	if conn, err := net.Dial("tcp", stranger.Addr().String()); err == nil {
		_, _ = conn.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
	}

	eventually(t, "the private game's door closed, its feed with it", func() bool {
		return strings.Contains(logs.String(), `"msg":"door closed"`) && strings.Contains(logs.String(), `"msg":"session feed closed"`)
	})
	for what, signIn := range map[string]string{"a join's": token, "a browser's": cookie} {
		if _, ok := asked.Load(signIn); !ok {
			t.Errorf("%s sign-in never reached the router, so its records name none", what)
		}
	}
	named := []string{token, cookie, agent, account, "9c1e", edgeNamed, site, name}
	address := regexp.MustCompile(`\d+\.\d+\.\d+\.\d+:\d+`)
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		for _, secret := range named {
			if strings.Contains(line, secret) {
				t.Errorf("the router's record names %q: %s", secret, line)
			}
		}
		if address.MatchString(line) && !strings.Contains(line, refusedWithoutAHeader) {
			t.Errorf("the router's record names an address: %s", line)
		}
	}
	for _, want := range []string{"door refused", "door published", "door route opened", "session feed opened", "session watched",
		"door dropped", "session route closed", "session route admission ended", refusedWithoutAHeader} {
		if !strings.Contains(logs.String(), `"msg":"`+want+`"`) {
			t.Errorf("no %q record among the router's:\n%s", want, logs.String())
		}
	}
}

// TestAFarEndsWordsReachARecordAsOnePrintableLine: why a pod says it is not live, what a
// failed lookup quotes, a pod's question and its preview that no build reads, and the
// source an edge's header names are each, in the router's records, what prints of them
// within link.PlainLineMax.
func TestAFarEndsWordsReachARecordAsOnePrintableLine(t *testing.T) {
	const said, want = "not\x1b[2J ready\r\n\u202e yet", "not[2J ready yet"
	long := said + strings.Repeat("x", 2*link.PlainLineMax)
	logs := &accountingLog{}
	logged := func(r *tcpRouter) { r.log = slog.New(slog.NewJSONHandler(logs, nil)) }
	// asking is a pod whose question, or its preview for the router's watch, names a number
	// no field holds.
	asking, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = asking.Close() })
	go func() {
		for {
			conn, err := asking.Accept()
			if err != nil {
				return
			}
			kind, field := network.MsgAuthResponse, "code"
			if first, err := link.DecodeWithin(conn, network.MaxSessionName); err == nil && first.Type == network.MsgSessionWatch {
				kind, field = network.MsgJoinPreview, "host"
			}
			_ = link.NewMessage(kind, []byte(`{"`+field+`":`+strings.Repeat("7", 2*link.PlainLineMax)+`}`)).Encode(conn)
			_ = conn.Close()
		}
	}()
	pod := &testPod{addr: asking.Addr().String()}
	at := func(sessions sessionAllocator, with ...func(*tcpRouter)) string {
		return startFrontDoor(t, sessions, newHolds(4), network.NewAdmissionLimiter(), pod, append(with, logged)...)
	}
	up := &fakeSessionAllocator{podIP: "127.0.0.1"}
	_ = join(at(&fakeSessionAllocator{routeErr: fmt.Errorf("%w: a pod is not live: %s", errSessionUnroutable, long)}), routedID)
	_ = join(at(&fakeSessionAllocator{routeErr: errors.New("list Pods: " + long)}), routedID)
	_ = join(at(up, func(r *tcpRouter) { r.ticket = network.NewKey() }), routedID)
	_, _, _ = spectate(at(up, func(r *tcpRouter) { r.audiences = newAudiences(1, 0) }), routedID, nil)
	edge, err := net.Dial("tcp", at(up, func(r *tcpRouter) { r.proxyProtocol = true }))
	if err != nil {
		t.Fatal(err)
	}
	defer edge.Close()
	_, _ = io.WriteString(edge, "PROXY TCP4 not\x1b[2J\u202e 10.9.9.9 4000 7777\r\n")
	for message, quoted := range map[string]string{
		"session unroutable":                           want,
		"route session":                                want,
		"session route admission ended":                "number 777",
		"session feed not opened":                      "number 777",
		"front door connection without a PROXY header": "not[2J:4000",
	} {
		var record struct{ Msg, Error string }
		eventually(t, "the record "+message, func() bool {
			for _, line := range strings.Split(logs.String(), "\n") {
				if json.Unmarshal([]byte(line), &record) == nil && record.Msg == message {
					return true
				}
			}
			return false
		})
		if text := record.Error; !strings.Contains(text, quoted) || link.PlainLine(text, link.PlainLineMax) != text {
			t.Errorf("%q records %d bytes, %.200q; want what prints of %q within %d", message, len(text), text, quoted, link.PlainLineMax)
		}
	}
}

// TestASpliceEndsOnceItsFarEndReadsTooLittle: a far end that stops reading ends its
// splice in spliceStall, and one that takes a batch at a time, the writes after each wait
// at once as on a socket or a door's stream, once its waits come to spliceCrawl more than
// spliceRate has them; one on a slow link, which takes the longest scenario, or a joiner's
// worlds and the frames that follow, in its time, keeps its splice.
func TestASpliceEndsOnceItsFarEndReadsTooLittle(t *testing.T) {
	const linkRate = loadBurst / 10 // bytes a second: a joiner's world in ten
	always := func(pod net.Conn) error {
		for began := time.Now(); time.Since(began) < 2*time.Minute; {
			if _, err := pod.Write(make([]byte, spliceBuffer)); err != nil {
				return err
			}
		}
		return nil
	}
	atLinkRate := func(client net.Conn) error {
		for p := make([]byte, spliceBuffer); ; {
			n, err := client.Read(p)
			if err != nil {
				return err
			}
			time.Sleep(time.Duration(n) * time.Second / linkRate)
		}
	}
	for name, tc := range map[string]struct {
		sends func(pod net.Conn) error
		reads func(client net.Conn) error
		ends  time.Duration // how long the splice may stand past its linger, 0 to its pod's own end
	}{
		"a far end that stops": {
			sends: always,
			reads: func(client net.Conn) error {
				_, err := io.ReadFull(client, make([]byte, loadBurst))
				return err
			},
			ends: spliceStall,
		},
		"a batch every five seconds": {
			sends: always,
			reads: func(client net.Conn) error {
				for batch := make([]byte, 8*spliceBuffer); ; time.Sleep(spliceStall / 2) {
					if _, err := io.ReadFull(client, batch); err != nil {
						return err
					}
				}
			},
			ends: 2 * spliceCrawl, // half of spliceRate, so half of each wait counts
		},
		"a slow link that takes the longest scenario": {
			sends: func(pod net.Conn) error { _, err := pod.Write(make([]byte, parameter.ScenarioMaxBytes)); return err },
			reads: atLinkRate,
		},
		"a slow link that keeps up": {
			sends: func(pod net.Conn) error {
				for range 4 {
					if _, err := pod.Write(make([]byte, loadBurst)); err != nil {
						return err
					}
					for range 15 * time.Second / standBeat {
						if _, err := pod.Write(make([]byte, loadBeat)); err != nil {
							return err
						}
						time.Sleep(standBeat)
					}
				}
				return nil
			},
			reads: atLinkRate,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, far := net.Pipe()
				upstream, pod := net.Pipe()
				sent := make(chan error, 1)
				go func() {
					sent <- tc.sends(pod)
					_ = pod.Close()
				}()
				go func() { _ = tc.reads(far) }()
				began := time.Now()
				splice(client, upstream, slog.New(slog.DiscardHandler))
				took, err := time.Since(began), <-sent
				switch stands := tc.ends == 0; {
				case stands && err != nil:
					t.Errorf("the splice ended after %s with its pod still sending: %v", took, err)
				case !stands && (err == nil || took > tc.ends+spliceLinger):
					t.Errorf("the splice stood %s, its pod's sending ending %v; want it ended within %s", took, err, tc.ends+spliceLinger)
				}
			})
		})
	}
}

// bursts is a connection whose next read panics, as a decoder over its bytes might.
type bursts struct{ net.Conn }

func (c bursts) Read([]byte) (int, error) { panic("read past \nits end") }

// brittleSessions panics as a session is looked up.
type brittleSessions struct{ *fakeSessionAllocator }

func (brittleSessions) routeSession(context.Context, string, network.AdmissionKind) (string, error) {
	panic("no such row")
}

// TestAPanicEndsItsOwnConnectionAlone: a dial whose placing panics is closed, its charge
// given back, and the front door takes the next; one whose admission does lets its pod go;
// a splice one end of which panics ends both; a door whose control connection does is
// lost as one that fell silent, its name kept for its run; and a watched session's ends
// what panicked alone, its spectators told, and takes the next.
func TestAPanicEndsItsOwnConnectionAlone(t *testing.T) {
	logs := &accountingLog{}
	log, whole := slog.New(slog.NewTextHandler(logs, nil)), newCeiling(1<<20, 0)
	watched, front := newAudiences(8, 0), (*tcpRouter)(nil)
	watched.linger = time.Hour
	addr := startFrontDoor(t, brittleSessions{&fakeSessionAllocator{}}, newHolds(1), network.NewAdmissionLimiter(), startPod(t),
		func(r *tcpRouter) { r.log, r.ceiling, r.audiences, front = log, whole, watched, r })
	for i := range 2 {
		if err := join(addr, routedID); err == nil || errors.As(err, new(*network.Refusal)) {
			t.Fatalf("dial %d, whose placing panics, ended %v; want it closed", i+1, err)
		}
	}
	eventually(t, "what the dials were charged given back", func() bool { return whole.used.Load() == 0 && whole.open.Load() == 0 })

	held := newHolds(1)
	page, err := websocket.Dial(t.Context(), startBrowserRoute(t, brittleSessions{&fakeSessionAllocator{}}, held, startPod(t))+routedID, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(page)
	_ = page.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := page.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a page whose placing panicked reads %v; want its socket closed", err)
	}

	client, dialer := net.Pipe()
	upstream, pod := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, dialer) }()
	go func() {
		defer caught(log, client)
		newTCPRouter(nil, newHolds(1), nil, log).carry(bursts{client}, upstream, placement{id: routedID, name: routedID}, nil, "")
	}()
	ask, _ := json.Marshal(network.AuthResponse{Methods: []string{network.MethodTicket}, Nonce: "a nonce"})
	_ = link.NewMessage(network.MsgAuthResponse, ask).Encode(pod)
	_ = pod.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := pod.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("the pod of a dial whose admission panicked reads %v", err)
	}

	near, far := net.Pipe()
	other, end := net.Pipe()
	splice(bursts{near}, other, log)
	for what, conn := range map[string]net.Conn{"that panicked": far, "beside it": end} {
		if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("the end of a splice %s reads %v once it ended", what, err)
		}
	}

	hub := network.NewTunnelHub(func(id string) string { return "vif://" + addr + "/" + id }, 1, 0)
	router := newTCPRouter(nil, newHolds(1), network.NewAdmissionLimiter(), log)
	router.tunnels = hub
	control, run := net.Pipe()
	published := make(chan string, 1)
	go func() {
		msg, _ := link.Decode(run)
		var ans network.Published
		_ = json.Unmarshal(msg.Payload, &ans)
		published <- ans.ID
	}()
	body := fmt.Appendf(nil, `{"protocol":%d,"game":{"phase":"occupied"}}`, network.ProtocolVersion)
	router.hostTarget = hostTarget
	router.tunnel(bursts{control}, nil, link.NewMessage(network.MsgSessionPublish, body))
	id := <-published
	eventually(t, "the door lost, its name kept", func() bool { return !hub.Has(id) && hub.Away(id) })

	for i := range 2 {
		if _, _, err := spectate(addr, routedID, nil); err == nil || !strings.HasSuffix(err.Error(), errSessionUnroutable.Error()) {
			t.Fatalf("spectator %d of a session whose lookup panics was told %v", i+1, err)
		}
	}
	near, far = net.Pipe()
	a := &audience{id: routedID, feed: bursts{near}, hub: link.NewFeedHub(front.feedOf(true)), ready: make(chan struct{}),
		done: make(chan struct{}), from: map[string]int{}}
	close(a.ready)
	watched.mu.Lock()
	watched.m[routedID] = a
	watched.mu.Unlock()
	spectator, viewer := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, viewer) }()
	given := false
	front.watch(bursts{spectator}, nil, placement{id: routedID, name: routedID, most: 8}, func() { given = true })
	if n := watched.watching(routedID); n != 0 || !given {
		t.Errorf("a spectator whose dial panicked keeps %d place(s), its charge given back %v", n, given)
	}
	front.repeat(a)
	_ = far.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := far.Read(make([]byte, 1)); err != io.EOF || !errors.Is(a.hub.Subscribe(near, false), link.ErrFeedEnded) {
		t.Errorf("a feed whose reader panicked is not over: its session reads %v", err)
	}
	<-a.done
	eventually(t, "what the audiences were charged given back", func() bool { return whole.used.Load() == 0 && whole.open.Load() == 0 })
	eventually(t, "each panic recorded", func() bool {
		return strings.Count(logs.String(), "a connection's work panicked") == 9 && strings.Contains(logs.String(), `panic="read past its end"`)
	})
}

// peered is a connection whose peer a test names.
type peered struct {
	net.Conn
	peer net.Addr
}

func (c peered) RemoteAddr() net.Addr { return c.peer }

// TestAPROXYHeaderIsTakenFromTheEdgeAlone: where the edge is named, a dial from any
// other peer is closed unread, since its header would name the address every budget
// is keyed on; the edge's and the node's own loopback are read, and with no edge
// named any peer's is.
func TestAPROXYHeaderIsTakenFromTheEdgeAlone(t *testing.T) {
	edge, _ := parsePrefixes("203.0.113.7, 2001:db8::/64")
	header := "PROXY TCP4 198.51.100.9 127.0.0.1 40000 7777\r\n"
	for name, tc := range map[string]struct {
		edge  []netip.Prefix
		peer  string
		taken bool
	}{
		"the edge":               {edge, "203.0.113.7", true},
		"the edge's prefix":      {edge, "2001:db8::5", true},
		"the edge mapped":        {edge, "::ffff:203.0.113.7", true},
		"the node's loopback":    {edge, "127.0.0.1", true},
		"a neighbor of the edge": {edge, "203.0.113.8", false},
		"a stranger":             {edge, "198.51.100.9", false},
		"anyone, no edge named":  {nil, "198.51.100.9", true},
	} {
		router := newTCPRouter(nil, newHolds(1), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		router.proxyProtocol, router.proxyFrom = true, tc.edge
		client, server := net.Pipe()
		go func() { _, _ = io.WriteString(client, header) }()
		_, from, said, ok := router.accept(peered{server, &net.TCPAddr{IP: net.ParseIP(tc.peer), Port: 9}})
		if ok != tc.taken || ok && from.String() != "198.51.100.9:40000" {
			t.Errorf("%s: taken %v from %v, want %v", name, ok, from, tc.taken)
		}
		if ok {
			said()
		} else if _, err := client.Write([]byte{0}); err == nil {
			t.Errorf("%s: a dial not the edge's was left open", name)
		}
		_ = client.Close()
	}
}
