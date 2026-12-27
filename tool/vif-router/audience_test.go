package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	"github.com/lixenwraith/vif/pkg/websocket"
)

// feedingPod stands in for a session's pod whose door serves a dial that only
// watches: it counts those dials and the scenarios it sent, checks the router's
// ticket where it takes them, and feeds each dial what its test writes. serve is its
// door's handshake, which a routed game's host runs on each stream of its door, and
// gate what it takes tickets at, nil where it takes none.
type feedingPod struct {
	addr      string
	hub       *link.FeedHub
	writer    *link.FeedWriter
	serve     func(net.Conn) error
	gate      *network.TicketGate
	dials     atomic.Int32
	scenarios atomic.Int32
	scenario  []byte // what it sends for one; nil a line naming the one asked for
	tickets   chan network.TicketBody

	mu     sync.Mutex
	shown  network.SessionOffer
	refuse error
}

// game is a session as a watching dial is shown it, told from another by its counter.
func game(session uint64) network.SessionOffer {
	return network.SessionOffer{Host: 1, Term: network.FirstTerm,
		Anchor: event.JoinAnchor{Anchor: event.JournalAnchor{ScenarioDigest: "d1", Session: session}}}
}

func startFeedingPod(t *testing.T, router network.Key) *feedingPod {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hub := link.NewFeedHub(network.FeedConfig(8))
	pod := &feedingPod{addr: listener.Addr().String(), hub: hub, writer: link.NewFeedWriter(hub),
		tickets: make(chan network.TicketBody, 8), shown: game(1)}
	t.Cleanup(func() {
		_ = listener.Close()
		hub.End("the test is over", false)
	})
	door := network.Coordinator{
		Name: routedID,
		Watch: func(network.Admission) (network.SessionOffer, error) {
			pod.mu.Lock()
			defer pod.mu.Unlock()
			return pod.shown, pod.refuse
		},
		Feed: func(conn net.Conn, _ network.Admission) error { return hub.Subscribe(conn, true) },
		Scenario: func(digest string) ([]byte, error) {
			pod.scenarios.Add(1)
			if pod.scenario != nil {
				return pod.scenario, nil
			}
			return []byte("scenario " + digest), nil
		},
	}
	if router.Valid() {
		pod.gate = &network.TicketGate{Keys: [][]byte{router.Public()}, Session: routedID}
		door.Ticket = func(shown *network.Signed, keys []string) (*network.TicketBody, error) {
			body, err := pod.gate.Admit(shown, keys, network.AdmitWatch)
			if err == nil {
				pod.tickets <- *body
			}
			return body, err
		}
	}
	pod.serve = network.WatchAcceptor(door, 2*time.Second)
	go pod.accept(listener)
	return pod
}

// accept answers each dial until listener is closed.
func (p *feedingPod) accept(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go p.answer(conn)
	}
}

// answer counts a dial and runs the door's handshake on it.
func (p *feedingPod) answer(conn net.Conn) {
	p.dials.Add(1)
	if p.serve(conn) != nil {
		_ = conn.Close()
	}
}

// hostRouted publishes a public routed game at the front door addr whose host shows
// it to spectators at once and serves each stream of its door as pod's door serves
// a dial. It returns the game's name, its tunnel, and what takes its host away.
func hostRouted(t *testing.T, addr string, pod *feedingPod, spectators int) (string, *network.DoorTunnel, func()) {
	t.Helper()
	tunnel := &network.DoorTunnel{Router: addr, Session: routedID, Public: true, Game: func() network.GameState {
		return network.GameState{Phase: "occupied", Guests: 1, Capacity: 3, Admits: true, Spectators: spectators}
	}}
	if pod.gate != nil {
		pod.gate.Door = func() string { return tunnel.Held().ID }
	}
	ctx, away := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = tunnel.Run(ctx, nil, pod.answer, nil)
	}()
	t.Cleanup(func() { away(); <-done })
	eventually(t, "the game published", func() bool { return tunnel.Door() != "" })
	return tunnel.Held().ID, tunnel, away
}

// watchingRoutes serves a front door that routes games players host and shows
// sessions to watched's spectators.
func watchingRoutes(t *testing.T, watched *audiences, with ...func(*tcpRouter)) (string, *network.TunnelHub) {
	t.Helper()
	return startDoorFrontDoor(t, startPod(t), 4, nil, append([]func(*tcpRouter){routesGames,
		func(r *tcpRouter) { r.audiences = watched }}, with...)...)
}

// start writes the feed a starting point showing o, at the tick it stands at.
func (p *feedingPod) start(t *testing.T, o network.SessionOffer, tick uint64) []byte {
	t.Helper()
	body, err := network.WatchHead{Offer: o, World: []byte("world")}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	p.writer.Sync(p.writer.Cut(tick), body)
	return body
}

// watchingDoor serves a front door that shows pod's session to watched's spectators.
func watchingDoor(t *testing.T, sessions sessionAllocator, pod *feedingPod, watched *audiences, ticket network.Key) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	router := newTCPRouter(sessions, newHolds(1), network.NewAdmissionLimiterOf(time.Minute, 1000),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, router.game, _ = net.SplitHostPort(pod.addr)
	router.audiences, router.ticket = watched, ticket
	go router.serve(listener)
	return listener.Addr().String()
}

// spectate dials as vif -spectate does, through dial where the address is a
// socket's, and returns the dial, the session it was shown and why it was refused.
func spectate(addr, id string, dial func() (net.Conn, error)) (*network.PendingJoin, network.SessionOffer, error) {
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.Dial = id, dial
	return network.WatchSession(addr, cfg)
}

// fed takes a dial through to its feed and returns its port once the feed's
// starting point has arrived, with that starting point.
func fed(t *testing.T, pending *network.PendingJoin, err error) (*link.FeedPort, []byte) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pending.Watch()
	if err != nil {
		t.Fatal(err)
	}
	port := network.NewFeedPort(conn)
	t.Cleanup(func() { _ = port.Close() })
	select {
	case <-port.Heads():
	case <-time.After(2 * time.Second):
		t.Fatalf("no starting point arrived: %v", port.Err())
	}
	return port, port.TakeHead()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
	}
}

// TestEverySpectatorIsFedFromOneSubscription: however many dials watch a session,
// over the front door and the browser route, its pod is dialed once, under a
// ticket of the router's to watch; each dial is shown the session, sent the
// scenario if it asks and fed the pod's records from the router's copy, its extra
// ones among them; a dial after a new game is shown that game; and the listing
// counts them.
func TestEverySpectatorIsFedFromOneSubscription(t *testing.T) {
	key := network.NewKey()
	pod := startFeedingPod(t, key)
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1", sessions: []session{{ID: routedID}}}
	watched := newAudiences(8, 0)
	addr := watchingDoor(t, sessions, pod, watched, key)
	server := httptest.NewUnstartedServer(nil)
	api := newAPIServer(sessions, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{WebOrigin: "http://" + server.Listener.Addr().String()}, newHolds(1), nil)
	_, api.ws.route.game, _ = net.SplitHostPort(pod.addr)
	api.showSessions(watched)
	api.admitWith(key)
	server.Config.Handler = api
	server.Start()
	t.Cleanup(server.Close)
	socket := func() (net.Conn, error) {
		return websocket.Dial(t.Context(), "ws://"+server.Listener.Addr().String()+wsRoutePrefix+routedID, nil)
	}

	first := pod.start(t, game(1), 0)
	var ports []*link.FeedPort
	for _, dial := range []func() (net.Conn, error){nil, nil, socket} {
		pending, shown, err := spectate(addr, routedID, dial)
		if err == nil && shown.Anchor.Anchor.Session != 1 {
			t.Fatalf("a dial was shown session %d, want the pod's", shown.Anchor.Anchor.Session)
		}
		if dial == nil && len(ports) == 1 {
			if body, err := pending.RequestScenario("d1"); err != nil || string(body) != "scenario d1" {
				t.Fatalf("a dial that asked for the scenario was sent %q, %v", body, err)
			}
		}
		port, head := fed(t, pending, err)
		if string(head) != string(first) {
			t.Fatalf("a dial began from %d bytes, want the pod's starting point", len(head))
		}
		ports = append(ports, port)
	}
	if ticket := <-pod.tickets; ticket.Kind != network.AdmitWatch || ticket.Subject != feedSubject || ticket.Session != routedID {
		t.Fatalf("the router's subscription showed the ticket %+v", ticket)
	}
	pod.writer.Frame(network.MsgEvent, []byte("t1"))
	pod.writer.Extra(network.MsgPlayerDomain, func(_, _ uint64) []byte { return []byte("p1") })
	pod.writer.Mark(1)
	pod.writer.Flush()
	for i, port := range ports {
		eventually(t, "a spectator's tick", func() bool { return port.Ready(1) })
		if n := port.Drain(make([]link.Inbound, 4)); n != 2 {
			t.Fatalf("spectator %d was handed %d frame(s) for the tick, want the pod's one and its extra one", i, n)
		}
	}

	second := pod.start(t, game(2), 1)
	eventually(t, "the new game's starting point", func() bool { return string(ports[0].TakeHead()) == string(second) })
	pending, shown, err := spectate(addr, routedID, nil)
	if err != nil || shown.Anchor.Anchor.Session != 2 {
		t.Fatalf("a dial after a new game was shown session %d, %v; want the game its feed begins from", shown.Anchor.Anchor.Session, err)
	}
	if _, head := fed(t, pending, err); string(head) != string(second) {
		t.Fatal("a dial after a new game began from another starting point than the newest")
	}
	if dials, sent := pod.dials.Load(), pod.scenarios.Load(); dials != 1 || sent != 1 {
		t.Fatalf("four spectators cost the pod %d dial(s) and %d scenario(s), want one of each", dials, sent)
	}

	resp, err := http.Get(server.URL + "/vif/api/sessions")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var listed sessionsResponse
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil || len(listed.Sessions) != 1 || listed.Sessions[0].Spectators != 4 {
		t.Fatalf("the listing reads %+v, %v; want the session's four spectators", listed.Sessions, err)
	}
}

// TestARoutedGamesSpectatorsAreFedFromOneSubscriptionThroughItsDoor: however many
// watch a routed game, its host is asked once for a stream of its door, on which the
// router dials to watch the name the host's door answers to, under a ticket of its
// own; each spectator is fed the host's records from the router's copy, less the
// extra ones, which leave through no door, and the subscription is dropped once the
// last has left, as a pod's is.
func TestARoutedGamesSpectatorsAreFedFromOneSubscriptionThroughItsDoor(t *testing.T) {
	key := network.NewKey()
	pod := startFeedingPod(t, key)
	first := pod.start(t, game(1), 0)
	watched := newAudiences(8, 0)
	watched.linger = 100 * time.Millisecond
	addr, _ := watchingRoutes(t, watched, func(r *tcpRouter) { r.ticket = key })
	id, _, _ := hostRouted(t, addr, pod, 8)

	var ports []*link.FeedPort
	for range 3 {
		pending, _, err := spectate(addr, id, nil)
		port, head := fed(t, pending, err)
		if string(head) != string(first) {
			t.Fatalf("a spectator began from %d bytes, want the host's starting point", len(head))
		}
		ports = append(ports, port)
	}
	if ticket := <-pod.tickets; ticket.Kind != network.AdmitWatch || ticket.Subject != feedSubject || ticket.Session != routedID || ticket.Door != id {
		t.Fatalf("the router's subscription showed the ticket %+v; want its own, to watch the name the door answers to at door %s", ticket, id)
	}
	pod.writer.Frame(network.MsgEvent, []byte("t1"))
	pod.writer.Extra(network.MsgPlayerDomain, func(_, _ uint64) []byte { return []byte("p1") })
	pod.writer.Mark(1)
	pod.writer.Flush()
	for _, port := range ports {
		eventually(t, "a spectator's tick", func() bool { return port.Ready(1) })
		if n := port.Drain(make([]link.Inbound, 4)); n != 1 {
			t.Fatalf("a routed game's spectator was handed %d frame(s) for the tick, want the one that is no extra", n)
		}
	}
	if n := pod.dials.Load(); n != 1 {
		t.Fatalf("three spectators cost the host %d stream(s) of its door, want one", n)
	}
	for _, port := range ports {
		_ = port.Close()
	}
	eventually(t, "the unwatched subscription's end", func() bool { return pod.hub.Subscribers() == 0 })
}

// TestARoutedGameIsShownToTheFewerSpectatorsOfItsHostsAndTheRouters: a routed game
// takes as many spectators as the smaller of its host's ceiling and the router's
// allows, a dial past it refused as a full audience.
func TestARoutedGameIsShownToTheFewerSpectatorsOfItsHostsAndTheRouters(t *testing.T) {
	full := &network.Refusal{Code: network.RefusalAudience}
	for _, c := range []struct{ host, router int }{{1, 8}, {8, 1}} {
		pod := startFeedingPod(t, network.Key{})
		pod.start(t, game(1), 0)
		addr, _ := watchingRoutes(t, newAudiences(c.router, 0))
		id, _, _ := hostRouted(t, addr, pod, c.host)
		pending, _, err := spectate(addr, id, nil)
		fed(t, pending, err)
		if _, _, err := spectate(addr, id, nil); !errors.Is(err, full) || !strings.Contains(err.Error(), "the 1 spectator(s) it takes") {
			t.Fatalf("host %d, router %d: a second spectator ended %v; want the smaller ceiling's refusal", c.host, c.router, err)
		}
	}
}

// TestARoutedGamesSpectatorsAreToldItsFeedEndedWithItsHost: a routed game whose host
// is away has no feed, its stream gone with the host's control connection: its
// spectators are told the feed was lost, to find it again, as when a pod's link is.
// One whose host ended its feed before its door is told in the host's own words.
func TestARoutedGamesSpectatorsAreToldItsFeedEndedWithItsHost(t *testing.T) {
	addr, _ := watchingRoutes(t, newAudiences(8, 0))
	pod := startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	id, _, away := hostRouted(t, addr, pod, 8)
	pending, _, err := spectate(addr, id, nil)
	port, _ := fed(t, pending, err)
	away()
	if end := feedOver(t, port); end.Reason != "The feed was lost" || !end.Again {
		t.Fatalf("a spectator of a host away was told %+v; want the feed lost, to find it again", end)
	}

	pod = startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	id, tunnel, away := hostRouted(t, addr, pod, 8)
	pending, _, err = spectate(addr, id, nil)
	port, _ = fed(t, pending, err)
	pod.hub.End("The host closed the session", false)
	if end := feedOver(t, port); end.Reason != "The host closed the session" || end.Again {
		t.Fatalf("a spectator of a host that ended its game was told %+v; want the host's words", end)
	}
	tunnel.End()
	away()
}

// TestARoutedGameWhoseHostIsAwayIsRefusedForARetry: while a routed game's name is kept
// for its host, a dial to watch or to play it is refused as its host away, for a
// retry and charged nothing, so its spectators ask until a run takes the name up
// again, a rebuilt one as a host come back, and they watch it again from there.
func TestARoutedGameWhoseHostIsAwayIsRefusedForARetry(t *testing.T) {
	// A resume spends one join and a watch another: an away dial charged starves both.
	addr, hub := watchingRoutes(t, newAudiences(8, 0), func(r *tcpRouter) { r.admit = network.NewAdmissionLimiterOf(time.Minute, 2) })
	pod := startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	id, tunnel, away := hostRouted(t, addr, pod, 8)
	held := tunnel.Held()
	away()
	eventually(t, "the host away", func() bool { return hub.Away(id) })
	for range 3 {
		if _, _, err := spectate(addr, id, nil); !errors.Is(err, network.ErrHostAway) || network.RetryOf(err) != network.RetryLater {
			t.Fatalf("a watch dial on a game whose host is away ended %v; want its host away, for a retry", err)
		}
	}
	if err := join(addr, id); !errors.Is(err, network.ErrHostAway) {
		t.Fatalf("a join on a game whose host is away ended %v; want its host away", err)
	}

	back := &network.DoorTunnel{Router: addr, Session: routedID, Public: true, Resumes: held, Game: func() network.GameState {
		return network.GameState{Phase: "occupied", Guests: 1, Capacity: 3, Admits: true, Spectators: 8}
	}}
	ctx, gone := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = back.Run(ctx, nil, pod.answer, nil)
	}()
	t.Cleanup(func() { gone(); <-done })
	eventually(t, "the name taken up again", func() bool { return hub.Has(id) })
	pending, _, err := spectate(addr, id, nil)
	fed(t, pending, err)
}

// TestAnAudienceTakesWhatItsCeilingsAllow: a session is shown to as many dials as
// -spectators names and one address to as many as -spectators-per-address, each
// past it refused as a full audience is; a spectator that leaves frees its place.
func TestAnAudienceTakesWhatItsCeilingsAllow(t *testing.T) {
	pod := startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1"}
	full := &network.Refusal{Code: network.RefusalAudience}

	addr := watchingDoor(t, sessions, pod, newAudiences(2, 0), network.Key{})
	pending, _, err := spectate(addr, routedID, nil)
	leaving, _ := fed(t, pending, err)
	pending, _, err = spectate(addr, routedID, nil)
	fed(t, pending, err)
	if _, _, err := spectate(addr, routedID, nil); !errors.Is(err, full) || !strings.Contains(err.Error(), "the 2 spectator(s) it takes") {
		t.Fatalf("a dial past the session's ceiling ended %v", err)
	}
	_ = leaving.Close()
	eventually(t, "a place freed by a spectator that left", func() bool {
		pending, _, err := spectate(addr, routedID, nil)
		if err == nil {
			_ = pending.Close()
		}
		return err == nil
	})

	addr = watchingDoor(t, sessions, pod, newAudiences(8, 1), network.Key{})
	pending, _, err = spectate(addr, routedID, nil)
	fed(t, pending, err)
	if _, _, err := spectate(addr, routedID, nil); !errors.Is(err, full) || !strings.Contains(err.Error(), "this address has the 1 spectator(s)") {
		t.Fatalf("an address's dial past its own ceiling ended %v", err)
	}
}

// TestAnUnwatchedFeedIsDroppedAndAnEndedOneToldAsItWas: the router keeps its
// subscription for the linger after the last spectator left, so a dial within it
// costs the pod nothing, then drops it; a feed its pod ends reaches each spectator
// with the pod's reason, and a dial after is told what the pod then says.
func TestAnUnwatchedFeedIsDroppedAndAnEndedOneToldAsItWas(t *testing.T) {
	pod := startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	watched := newAudiences(8, 0)
	watched.linger = 100 * time.Millisecond
	addr := watchingDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, pod, watched, network.Key{})

	for range 2 {
		pending, _, err := spectate(addr, routedID, nil)
		port, _ := fed(t, pending, err)
		_ = port.Close()
	}
	if n := pod.dials.Load(); n != 1 {
		t.Fatalf("a dial within the linger cost the pod %d dial(s), want the first alone", n)
	}
	eventually(t, "the unwatched subscription's end", func() bool { return pod.hub.Subscribers() == 0 })
	pending, _, err := spectate(addr, routedID, nil)
	port, _ := fed(t, pending, err)
	if n := pod.dials.Load(); n != 2 {
		t.Fatalf("a dial after the linger found %d pod dial(s), want a subscription of its own", n)
	}

	pod.mu.Lock()
	pod.refuse = &network.Refusal{Code: network.RefusalEnding, Reason: "session is ending: its host closed it"}
	pod.mu.Unlock()
	pod.hub.End("The host closed the session", false)
	select {
	case <-port.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a spectator never learned its session's feed ended")
	}
	if ended := (link.FeedEnded{}); !errors.As(port.Err(), &ended) || ended.Reason != "The host closed the session" || ended.Again {
		t.Fatalf("the feed ended as %v, want the pod's word", port.Err())
	}
	eventually(t, "the pod's own refusal", func() bool {
		_, _, err := spectate(addr, routedID, nil)
		return errors.Is(err, &network.Refusal{Code: network.RefusalEnding}) && network.RetryOf(err) == network.RetryNever
	})
}

// TestAStandingSessionsSpectatorsWaitForItAndWatchAgain: a dial to watch a standing
// session its pod is not yet up for waits for it, spending no budget asking again,
// and the session's spectators are told to watch again whatever its pod said.
func TestAStandingSessionsSpectatorsWaitForItAndWatchAgain(t *testing.T) {
	pod := startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1", kept: routedID}
	sessions.starting.Store(3)
	watched := newAudiences(8, 0)
	watched.retry = 10 * time.Millisecond
	addr := watchingDoor(t, sessions, pod, watched, network.Key{})

	pending, _, err := spectate(addr, routedID, nil)
	port, _ := fed(t, pending, err)
	pod.hub.End("The host closed the session", false)
	select {
	case <-port.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a spectator never learned its standing session's feed ended")
	}
	if ended := (link.FeedEnded{}); !errors.As(port.Err(), &ended) || !ended.Again {
		t.Fatalf("a standing session's feed ended as %v, want its spectators to watch again", port.Err())
	}
}

// TestASpectatorsPodLookupTakesAPlaceAmongThoseBeingPlaced: opening a session's feed
// holds one of routePlacing places while its pod is looked up, as a player's dial does,
// and one that finds none is refused for a retry.
func TestASpectatorsPodLookupTakesAPlaceAmongThoseBeingPlaced(t *testing.T) {
	sessions := slowSessions{&fakeSessionAllocator{podIP: "127.0.0.1"}, make(chan struct{})}
	pod := startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	var router *tcpRouter
	addr := startFrontDoor(t, sessions, newHolds(4), network.NewAdmissionLimiter(), startPod(t), func(r *tcpRouter) {
		_, r.game, _ = net.SplitHostPort(pod.addr)
		r.placing, r.audiences, router = make(chan struct{}, 1), newAudiences(8, 0), r
	})
	first := make(chan error, 1)
	go func() {
		pending, _, err := spectate(addr, routedID, nil)
		_ = pending.Close()
		first <- err
	}()
	eventually(t, "the feed's lookup under way", func() bool { return len(router.placing) == 1 })
	_, _, watch := spectate(addr, "0011223344556677", nil)
	for what, err := range map[string]error{"to play": join(addr, routedID), "to watch another session": watch} {
		if err == nil || !strings.Contains(err.Error(), errPlacing.Reason) || network.RetryOf(err) != network.RetrySoon {
			t.Errorf("a dial %s past the feeds' lookups under way answered %v", what, err)
		}
	}
	close(sessions.release)
	if err := <-first; err != nil || len(router.placing) != 0 {
		t.Fatalf("the feed that held the place opened as %v, and %d place(s) are held after it", err, len(router.placing))
	}
}

// TestAStandingSessionsWaitHoldsNoPlaceBetweenItsLooks: a feed waiting for a standing
// session's pod gives its place back while it sleeps, and a look that finds none free
// goes on waiting rather than refuse the dials behind it.
func TestAStandingSessionsWaitHoldsNoPlaceBetweenItsLooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sessions := &fakeSessionAllocator{kept: routedID, routeErr: errSessionEnded}
		sessions.starting.Store(1)
		router := newTCPRouter(sessions, newHolds(1), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		router.placing, router.audiences = make(chan struct{}, 1), newAudiences(8, 0)
		opened := make(chan error, 1)
		go func() { opened <- router.open(&audience{id: routedID}) }()
		synctest.Wait()
		select {
		case router.placing <- struct{}{}:
		default:
			t.Fatal("a standing session's wait holds its place while it sleeps")
		}
		time.Sleep(3 * router.audiences.retry)
		synctest.Wait()
		select {
		case err := <-opened:
			t.Fatalf("a look that found no place free ended the wait: %v", err)
		default:
		}
		<-router.placing
		if err := <-opened; !errors.Is(err, errSessionEnded) {
			t.Fatalf("the look that found a place ended the wait as %v, want what the session was told", err)
		}
	})
}

// lookingSessions keeps a standing session whose every lookup takes look and finds it
// being made anew.
type lookingSessions struct {
	*fakeSessionAllocator
	look time.Duration
}

func (s lookingSessions) routeSession(context.Context, string, network.AdmissionKind) (string, error) {
	time.Sleep(s.look)
	return "", errFeedOver
}

// TestOpeningAFeedEndsWithinItsDeadline: a feed is opened or refused within
// audienceOpens, however long each look for its pod takes and however long its far
// end keeps the handshake going a frame at a time, and what its dials are told is what
// ended it: a pod out of reach, a routed game's host away.
func TestOpeningAFeedEndsWithinItsDeadline(t *testing.T) {
	for _, look := range []time.Duration{time.Millisecond, 4400 * time.Millisecond, routeTimeout} {
		synctest.Test(t, func(t *testing.T) {
			router := newTCPRouter(lookingSessions{&fakeSessionAllocator{kept: routedID}, look}, newHolds(1), nil,
				slog.New(slog.NewTextHandler(io.Discard, nil)))
			router.audiences = newAudiences(8, 0)
			began := time.Now()
			if err := router.open(&audience{id: routedID}); !errors.Is(err, errFeedOver) || time.Since(began) > audienceOpens {
				t.Errorf("with looks of %v a feed's opening ended %v after %v, want a retry within %v", look, err, time.Since(began), audienceOpens)
			}
		})
	}

	for _, want := range []error{errSessionUnroutable, network.ErrHostAway} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		ended := make(chan struct{})
		pod := &feedingPod{addr: listener.Addr().String(), serve: func(conn net.Conn) error {
			return network.WatchAcceptor(network.Coordinator{
				Name:  routedID,
				Watch: func(network.Admission) (network.SessionOffer, error) { return game(1), nil },
				Feed:  func(net.Conn, network.Admission) error { return nil },
				Scenario: func(string) ([]byte, error) {
					defer close(ended)
					for link.NewMessage(network.MsgDisconnect, nil).Encode(conn) == nil {
						time.Sleep(time.Millisecond)
					}
					return nil, errors.New("the dial is gone")
				},
			}, time.Minute)(conn)
		}}
		go pod.accept(listener)
		watched, id := newAudiences(8, 0), routedID
		watched.opens = 100 * time.Millisecond
		addr := watchingDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, pod, watched, network.Key{})
		if want == network.ErrHostAway {
			addr, _ = watchingRoutes(t, watched)
			id, _, _ = hostRouted(t, addr, pod, 8)
		}
		if _, _, err := spectate(addr, id, nil); err == nil || !strings.Contains(err.Error(), want.Error()) {
			t.Fatalf("a spectator of a far end that never sends its scenario was answered %v, want %v", err, want)
		}
		select {
		case <-ended:
		case <-time.After(2 * time.Second):
			t.Fatal("a far end that keeps the handshake going holds the feed's opening past its deadline")
		}
	}
}

// feedOver waits for a spectator's feed to end and returns how it was told so.
func feedOver(t *testing.T, port *link.FeedPort) link.FeedEnded {
	t.Helper()
	select {
	case <-port.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a spectator never learned the feed ended")
	}
	var end link.FeedEnded
	if !errors.As(port.Err(), &end) {
		t.Fatalf("the feed ended as %v, want an end it was told", port.Err())
	}
	return end
}

// TestAWatchedSessionIsChargedToTheRoutersCeiling: a session's subscription is charged
// its own cost, a door's stream or a pod's descriptor with it, and its scenario as it
// opens, and what its feed makes the router keep as that grows and shrinks. All of it
// is given back as the audience ends, whatever ended it.
func TestAWatchedSessionIsChargedToTheRoutersCeiling(t *testing.T) {
	noise := make([]byte, 40<<10)
	_, _ = rand.Read(noise)
	for _, end := range []string{"its opening refused", "nobody watching", "its host's word", "its host away", "a pod's, nobody watching"} {
		t.Run(end, func(t *testing.T) {
			whole, watched := newCeiling(1<<30, 1<<10), newAudiences(8, 0)
			watched.linger = 20 * time.Millisecond
			pod := startFeedingPod(t, network.Key{})
			pod.scenario = noise[:8<<10]
			pod.start(t, game(1), 0)
			door := !strings.HasPrefix(end, "a pod's")
			var addr, id string
			away, cost, files := func() {}, int64(audienceCost), int64(2) // the spectator's own beside the pod's
			if door {
				addr, _ = watchingRoutes(t, watched, func(r *tcpRouter) { r.ceiling = whole })
				id, _, away = hostRouted(t, addr, pod, 8)
				cost, files = cost+parameter.NetworkTunnelStreamWindow, 2 // the spectator's and the door's
			} else {
				id = routedID
				addr = startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(),
					&testPod{addr: pod.addr}, func(r *tcpRouter) { r.ceiling, r.audiences = whole, watched })
			}
			before, open := whole.used.Load(), whole.open.Load()
			if end == "its opening refused" {
				pod.mu.Lock()
				pod.refuse = network.ErrUnstarted
				pod.mu.Unlock()
				if _, _, err := spectate(addr, id, nil); !errors.Is(err, network.ErrUnstarted) {
					t.Fatalf("a dial the host refused ended %v", err)
				}
				eventually(t, "its charge given back", func() bool { return whole.used.Load() == before && whole.open.Load() == open })
				return
			}

			pending, _, err := spectate(addr, id, nil)
			port, head := fed(t, pending, err)
			const records = 1 << 10 // more than a few records' own frames and entries
			least := carryKinds[carrySpectator].frontDoor + cost + int64(len(pod.scenario)+len(head))
			holds := func(what string, least int64) {
				t.Helper()
				eventually(t, what, func() bool { n := whole.used.Load() - before; return n >= least && n < least+records })
			}
			holds("the audience's charge as it opens", least)
			if whole.open.Load() != files {
				t.Fatalf("a watched session is charged %d descriptors, want %d", whole.open.Load(), files)
			}
			pod.writer.Frame(network.MsgEvent, noise)
			pod.writer.Flush()
			holds("a record's charge while it is kept", least+int64(len(noise)))
			pod.start(t, game(2), 0)
			holds("its charge given back at the next starting point", least)

			switch end {
			case "its host's word":
				pod.hub.End("The host closed the session", false)
				feedOver(t, port)
			case "its host away":
				away()
				feedOver(t, port)
				before, open = 0, 0 // the door's own is given back with it
			default:
				_ = port.Close()
			}
			eventually(t, "the whole of its charge given back", func() bool { return whole.used.Load() == before && whole.open.Load() == open })
		})
	}
}

// TestARouterWithNoRoomEndsItsFeedsInItsOwnWords: a session's first spectator is refused
// as the router's own where the ceiling has no room for its feed, before its pod is
// dialed, and those fed when a record finds none are told so, to watch again, a
// standing session's too; until there is room they are refused in the same words.
func TestARouterWithNoRoomEndsItsFeedsInItsOwnWords(t *testing.T) {
	pod := startFeedingPod(t, network.Key{})
	pod.start(t, game(1), 0)
	own := carryKinds[carrySpectator].frontDoor
	whole, watched := newCeiling(own+audienceCost-1, 0), newAudiences(8, 0)
	addr := startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1", kept: routedID}, newHolds(1), network.NewAdmissionLimiter(),
		&testPod{addr: pod.addr}, func(r *tcpRouter) { r.ceiling, r.audiences = whole, watched })
	refused := func(when string) {
		t.Helper()
		if _, _, err := spectate(addr, routedID, nil); !errors.Is(err, carryKinds[carrySpectator].full) || !strings.Contains(err.Error(), carryFull) {
			t.Fatalf("a spectator %s ended %v, want the router's own refusal", when, err)
		}
	}
	refused("with no room for its session's feed")
	if n := pod.dials.Load(); n != 0 {
		t.Fatalf("a spectator refused for the ceiling cost its pod %d dial(s)", n)
	}
	whole.bound(own+audienceCost+64, 0)
	refused("with no room for its session's handshake")

	whole.bound(1<<30, 0)
	pending, _, err := spectate(addr, routedID, nil)
	port, _ := fed(t, pending, err)
	watched.mu.Lock()
	a := watched.m[routedID]
	watched.mu.Unlock()
	whole.bound(whole.used.Load(), 0)
	pod.writer.Frame(network.MsgEvent, []byte("t1"))
	pod.writer.Flush()
	if end := feedOver(t, port); end.Reason != carryFull || !end.Again {
		t.Fatalf("a spectator whose feed the ceiling has no room for was told %+v", end)
	}
	<-a.done
	if _, err := a.session(network.Admission{}); err != carryKinds[carrySpectator].full {
		t.Fatalf("a dial being answered as the feed ended was told %v", err)
	}
	eventually(t, "the feed's charge given back", func() bool { return whole.used.Load() == 0 })
	whole.bound(own, 0)
	refused("coming back to a full router")
}

// TestASessionSendsNoMoreThanAScenarioBeforeItsFeed: the largest scenario a session may
// play, which deflate makes no smaller, reaches a spectator through the router; one past
// openMost ends the opening, and none of it stays charged.
func TestASessionSendsNoMoreThanAScenarioBeforeItsFeed(t *testing.T) {
	for size, taken := range map[int]bool{parameter.ScenarioMaxBytes + 1<<10: true, openMost: false} {
		pod, whole := startFeedingPod(t, network.Key{}), newCeiling(1<<30, 0)
		pod.scenario = make([]byte, size)
		pod.start(t, game(1), 0)
		addr := startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(),
			&testPod{addr: pod.addr}, func(r *tcpRouter) { r.ceiling, r.audiences = whole, newAudiences(8, 0) })
		pending, _, err := spectate(addr, routedID, nil)
		if (err == nil) != taken {
			t.Fatalf("a session of a %d-byte scenario was shown as %v, want it taken %v", size, err, taken)
		}
		if !taken {
			eventually(t, "the refused scenario's charge given back", func() bool { return whole.used.Load() == 0 })
		} else if body, err := pending.RequestScenario("d1"); err != nil || len(body) != size {
			t.Fatalf("a spectator was sent %d bytes of a %d-byte scenario, %v", len(body), size, err)
		}
	}
}

// TestARoutedGamesFeedIsHeldToADoorsSize: a starting point of doorHead bytes reaches a
// routed game's spectators; a larger one ends the router's subscription as a record it
// cannot read does, and those at the host's own doors read it, as a pod's do.
func TestARoutedGamesFeedIsHeldToADoorsSize(t *testing.T) {
	pod := startFeedingPod(t, network.Key{})
	write := func(size int, tick uint64) {
		t.Helper()
		head, err := network.WatchHead{Offer: game(1)}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		// The world's length is a uvarint of four bytes, where an empty one's is one.
		head, err = network.WatchHead{Offer: game(1), World: make([]byte, size-len(head)-3)}.Encode()
		if err != nil || len(head) != size {
			t.Fatalf("a starting point of %d bytes, %v; want %d", len(head), err, size)
		}
		pod.writer.Sync(pod.writer.Cut(tick), head)
	}
	write(doorHead, 0)
	addr, _ := watchingRoutes(t, newAudiences(8, 0))
	id, _, _ := hostRouted(t, addr, pod, 8)
	pending, _, err := spectate(addr, id, nil)
	routed, head := fed(t, pending, err)
	if len(head) != doorHead {
		t.Fatalf("a spectator began from %d bytes, want the largest a door takes, %d", len(head), doorHead)
	}
	near, server := net.Pipe()
	if err := pod.hub.Subscribe(server, true); err != nil {
		t.Fatal(err)
	}
	own := network.NewFeedPort(near)
	t.Cleanup(func() { _ = own.Close() })
	eventually(t, "the host's own spectator beginning", func() bool { return own.TakeHead() != nil })
	fleet := startFrontDoor(t, &fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(),
		&testPod{addr: pod.addr}, func(r *tcpRouter) { r.audiences = newAudiences(8, 0) })

	write(doorHead+1, 1)
	if end := feedOver(t, routed); end.Reason != "The feed was lost" || !end.Again {
		t.Fatalf("a spectator of a game past a door's size was told %+v; want its feed lost", end)
	}
	eventually(t, "the starting point at the host's own door", func() bool { return len(own.TakeHead()) == doorHead+1 })
	pending, _, err = spectate(fleet, routedID, nil)
	if _, head := fed(t, pending, err); len(head) != doorHead+1 {
		t.Fatalf("a pod's spectator began from %d bytes, want the %d its pod wrote", len(head), doorHead+1)
	}
}

// TestASlowSpectatorOfARoutedGameIsLetGoAtADoorsBound: one that reads nothing stands
// until it is owed more than a door's starting point and tail, and once it is let go
// what it alone still held is given back to the ceiling.
func TestASlowSpectatorOfARoutedGameIsLetGoAtADoorsBound(t *testing.T) {
	whole := newCeiling(1<<30, 0)
	hub := link.NewFeedHub((&tcpRouter{audiences: newAudiences(8, 0), ceiling: whole}).feedOf(true))
	near, far := net.Pipe()
	go func() { _ = hub.Repeat(near, nil) }()
	t.Cleanup(func() {
		_ = far.Close()
		hub.End("the test is over", false)
	})
	put := func(kind byte, size int) int64 {
		t.Helper()
		rec := standRecordOf(kind, make([]byte, size))
		if _, err := far.Write(rec); err != nil {
			t.Fatal(err)
		}
		return int64(len(rec))
	}
	put(link.FeedSync, 1<<20)
	eventually(t, "the starting point kept", func() bool { return whole.used.Load() > 1<<20 })
	slow, server := net.Pipe()
	defer slow.Close()
	if err := hub.Subscribe(server, false); err != nil {
		t.Fatal(err)
	}
	const record = 128 << 10
	sent := int64(1 << 20)
	for sent+record < doorHead+doorTail {
		sent += put(link.FeedData, record)
	}
	eventually(t, "every record kept for the slow one", func() bool { return whole.used.Load() > sent })
	if n := hub.Subscribers(); n != 1 {
		t.Fatalf("a spectator owed %d of %d bytes was let go", sent, doorHead+doorTail)
	}
	for range 2 {
		put(link.FeedData, record)
	}
	put(link.FeedCut, 1)
	eventually(t, "the slow one let go", func() bool { return hub.Subscribers() == 0 })
	eventually(t, "what it held given back", func() bool { return whole.used.Load() < record })
}

// TestAWatchDialNobodyFeedsIsToldSo: a router that shows no session, a relay's
// door, which is a guest's and writes no feed, and a routed game whose host shows
// it to nobody each answer a dial that only watches as a door with no feed does,
// before any pod or run is asked.
func TestAWatchDialNobodyFeedsIsToldSo(t *testing.T) {
	pod := startFeedingPod(t, network.Key{})
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1"}
	if _, _, err := spectate(watchingDoor(t, sessions, pod, nil, network.Key{}), routedID, nil); !errors.Is(err, network.ErrUnwatched) {
		t.Fatalf("a router that shows no session answered %v", err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	addr := listener.Addr().String()
	router := newTCPRouter(sessions, newHolds(1), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	router.tunnels = network.NewTunnelHub(func(id string) string { return "vif://" + addr + "/" + id }, 2, 0)
	router.audiences = newAudiences(8, 0)
	_, router.game, _ = net.SplitHostPort(pod.addr)
	go router.serve(listener)
	control, door := publishDoor(t, addr, network.PublishRequest{Session: "match"})
	defer control.Close()
	if _, _, err := spectate(addr, door.ID, nil); !errors.Is(err, network.ErrUnwatched) || !strings.Contains(err.Error(), "no session to spectate") {
		t.Fatalf("a watch dial on a relay's door answered %v", err)
	}
	if n := pod.dials.Load(); n != 0 {
		t.Fatalf("refused watch dials reached the pod %d time(s)", n)
	}

	routes, _ := watchingRoutes(t, newAudiences(8, 0))
	id, _, _ := hostRouted(t, routes, pod, 0)
	if _, _, err := spectate(routes, id, nil); !errors.Is(err, network.ErrUnwatched) {
		t.Fatalf("a watch dial on a routed game whose host shows none answered %v", err)
	}
	if n := pod.dials.Load(); n != 0 {
		t.Fatalf("refused watch dials reached the host %d time(s)", n)
	}
}
