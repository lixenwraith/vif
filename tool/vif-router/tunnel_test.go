package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	"github.com/lixenwraith/vif/pkg/websocket"
)

// startDoorFrontDoor serves a front door whose pods resolve to pod and which carries
// up to doors published doors, under whole, the router's ceiling, where one is given;
// each of with sets the router up further before it serves.
func startDoorFrontDoor(t *testing.T, pod *testPod, doors int, whole *ceiling, with ...func(*tcpRouter)) (string, *network.TunnelHub) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	addr := listener.Addr().String()
	hub := network.NewTunnelHub(func(id string) string { return "vif://" + addr + "/" + id }, doors, 0)
	router := newTCPRouter(&fakeSessionAllocator{routeErr: errSessionUnknown}, newHolds(1), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	router.tunnels, router.ceiling = hub, whole
	router.opens = 500 * time.Millisecond
	_, router.game, _ = net.SplitHostPort(pod.addr)
	for _, f := range with {
		f(router)
	}
	go router.serve(listener)
	return addr, hub
}

// publishDoor publishes a door on the front door by hand and returns its control
// connection and the answer.
func publishDoor(t *testing.T, addr string, req network.PublishRequest) (net.Conn, network.Published) {
	t.Helper()
	control, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if req.Protocol == 0 {
		req.Protocol = network.ProtocolVersion // this build's, unless the test names another
	}
	body, _ := json.Marshal(req)
	if err := link.NewMessage(network.MsgSessionPublish, body).Encode(control); err != nil {
		t.Fatal(err)
	}
	_ = control.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := link.DecodeWithin(control, network.MaxTunnelFrame)
	var ans network.Published
	if err != nil || msg.Type != network.MsgSessionPublished || json.Unmarshal(msg.Payload, &ans) != nil {
		t.Fatalf("published: %v, %v", msg, err)
	}
	_ = control.SetReadDeadline(time.Time{})
	return control, ans
}

// TestARunOfAnotherProtocolPublishesNoDoor: the front door refuses a publication
// from a run that speaks another protocol, for good and saying both, where its door
// would have published and then taken no dial.
func TestARunOfAnotherProtocolPublishesNoDoor(t *testing.T) {
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil)
	control, ans := publishDoor(t, addr, network.PublishRequest{Session: "match", Protocol: network.ProtocolVersion - 1})
	t.Cleanup(func() { _ = control.Close() })
	err := ans.Refused()
	want := fmt.Sprintf("another build: the router speaks protocol %d and this run %d", network.ProtocolVersion, network.ProtocolVersion-1)
	if err == nil || err.Error() != want || network.RetryOf(err) != network.RetryNever || hub.Count() != 0 {
		t.Fatalf("a run of another protocol was answered %v, %d door(s) published; want %q and none", err, hub.Count(), want)
	}
}

// TestTheFrontDoorPlacesADialOnAPublishedDoor: a run publishes its door and is handed
// a link at the front door's own address; a dial on it is placed with the front
// door's own checks, on a stream the run is handed, the door reads the name its run
// answers to and the bytes pass; a door nobody answers for refuses the dial in
// time; the ceiling spans doors as it spans pods.
func TestTheFrontDoorPlacesADialOnAPublishedDoor(t *testing.T) {
	pod := startPod(t)
	addr, hub := startDoorFrontDoor(t, pod, 2, nil)
	tunnel := &network.DoorTunnel{Router: addr, Session: "match"}
	echoDoor(t, tunnel, pod.names)
	door := tunnel.Held().ID
	if at := tunnel.Door(); door == "" || at != "vif://"+addr+"/"+door || !hub.Has(door) {
		t.Fatalf("published %q at %q; want a door named at the front door", door, at)
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := link.NewMessage(network.MsgSessionRoute, []byte(door)).Encode(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	opened(t, conn)
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("read back %q, %v; want the door's echo", buf, err)
	}
	if got := <-pod.names; got != "match" {
		t.Fatalf("the door was sent %q, want the name its run answers to", got)
	}
	if n := pod.accepted.Load(); n != 0 {
		t.Fatalf("a dial on a door reached the pod %d time(s)", n)
	}
	// The one connection the ceiling allows is held: a second dial is refused before
	// the run is asked.
	if err := join(addr, door); err == nil || !strings.Contains(err.Error(), "as many connections") {
		t.Fatalf("a second dial on a door at its ceiling: %v; want the ceiling's refusal", err)
	}

	// A door whose run never takes the stream refuses the dial once the open times out.
	silent, quiet := publishDoor(t, addr, network.PublishRequest{Session: "quiet"})
	defer silent.Close()
	if err := quiet.Refused(); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	err = join(addr, quiet.ID)
	if err == nil || !strings.Contains(err.Error(), "did not open") || network.RetryOf(err) != network.RetryLater {
		t.Fatalf("a dial on a silent door: %v; want it refused for a retry once the open timed out", err)
	}
	if waited := time.Since(before); waited < 500*time.Millisecond || waited > 5*time.Second {
		t.Fatalf("the dial waited %v on the silent door, want about the open timeout", waited)
	}
}

// TestARoutedGameCarriesAsManyConnectionsAsItsRosterHasPlaces: a routed game's door is
// held to its roster, its guests' seats and its host's own place, not -route-max, and
// listed with a place until it carries them all, the next dial refused as busy.
func TestARoutedGameCarriesAsManyConnectionsAsItsRosterHasPlaces(t *testing.T) {
	var held *holds
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames, func(r *tcpRouter) { held = r.holds })
	server := testServer(&fakeSessionAllocator{})
	server.routeDoors(hub)
	server.held = held
	tunnel := &network.DoorTunnel{Router: addr, Public: true, Game: func() network.GameState {
		return network.GameState{Phase: "occupied", Guests: 1, Capacity: 3, Admits: true}
	}}
	echoDoor(t, tunnel, nil)
	id := tunnel.Held().ID
	ready := func() bool { rows := listed(t, server).Sessions; return len(rows) == 1 && rows[0].State.Ready }
	for n := range 4 {
		if !ready() {
			t.Fatalf("a routed game of three seats carrying %d connection(s), -route-max %d, lists no place", n, held.max)
		}
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = link.NewMessage(network.MsgSessionRoute, []byte(id)).Encode(conn)
		_, _ = conn.Write([]byte("ping"))
		opened(t, conn)
		if buf := make([]byte, 4); func() error { _, err := io.ReadFull(conn, buf); return err }() != nil {
			t.Fatalf("dial %d on a routed game of three seats was not placed", n+1)
		}
	}
	if err := join(addr, id); ready() || err == nil || !strings.Contains(err.Error(), "as many connections") {
		t.Fatalf("a routed game carrying its roster's places lists a place %t, and a dial is answered %v", ready(), err)
	}
}

// echoDoor runs tunnel, a door published at a front door, until the test ends, each
// stream the router opens on it speaking first (opening) and echoing what follows its
// route frame, as a game carries a guest, the name it read sent to names where given;
// it returns once the door is published.
func echoDoor(t *testing.T, tunnel *network.DoorTunnel, names chan<- string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = tunnel.Run(ctx, nil, func(conn net.Conn) {
			defer conn.Close()
			name, err := network.ReadSessionRoute(conn)
			if err != nil {
				return
			}
			if names != nil {
				names <- name
			}
			_ = opening().Encode(conn)
			_, _ = io.Copy(conn, conn)
		}, nil)
	}()
	t.Cleanup(func() { stop(); <-done })
	eventually(t, "the door published", func() bool { return tunnel.Door() != "" })
}

// hostTarget is the front door a test router routes games players host at.
const hostTarget = "vif://play.example.com:7777"

// routesGames has a test front door route games players host.
func routesGames(r *tcpRouter) { r.hostTarget = hostTarget }

// listed is the listing's rows and limits for a server reading doors from hub.
func listed(t *testing.T, server *apiServer) sessionsResponse {
	t.Helper()
	server.forgetFleet()
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil))
	var out sessionsResponse
	if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestAHostsGameIsRoutedOnlyWhereAHostTargetIsSet: with no host target the front door
// refuses a host's publication for good, a relay's door still published, and the
// listing names no target; with one the host's game is published and the target named.
func TestAHostsGameIsRoutedOnlyWhereAHostTargetIsSet(t *testing.T) {
	game := &network.GameState{Phase: "waiting", Capacity: 3, Admits: true}
	for _, target := range []string{"", hostTarget} {
		addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, func(r *tcpRouter) { r.hostTarget = target })
		relay, door := publishDoor(t, addr, network.PublishRequest{Session: "match"})
		host, ans := publishDoor(t, addr, network.PublishRequest{Game: game, Public: true})
		t.Cleanup(func() { _, _ = relay.Close(), host.Close() })
		if err := door.Refused(); err != nil || !hub.Has(door.ID) {
			t.Fatalf("target %q: a relay's door answered %+v (%v); want it published", target, door, err)
		}
		err := ans.Refused()
		if target == "" && (!errors.Is(err, errHostsUnrouted) || network.RetryOf(err) != network.RetryNever || hub.Has(ans.ID)) {
			t.Fatalf("no target: a host's publication answered %+v (%v); want it refused for good", ans, err)
		}
		if target != "" && (err != nil || !hub.Has(ans.ID)) {
			t.Fatalf("target %q: a host's publication answered %+v (%v); want it published", target, ans, err)
		}
		limits := (&allocator{cfg: allocatorConfig{HostTarget: target}}).limits()
		if limits.HostTarget != target {
			t.Fatalf("the listing names host_target %q, want %q", limits.HostTarget, target)
		}
	}
}

// TestAPrivateRoutedGameIsReachedByItsNameOnEitherRoute: a game on no list is reached
// by its name alone: its publication names the link a page joins it by beside the
// front door's, the listing names where any name is on each route, and a dial on the
// browser route at that name is placed on its door.
func TestAPrivateRoutedGameIsReachedByItsNameOnEitherRoute(t *testing.T) {
	server := httptest.NewUnstartedServer(nil)
	cfg := allocatorConfig{JoinHost: "127.0.0.1", RoutePort: 7777, WebOrigin: "http://" + server.Listener.Addr().String(),
		HostTarget: hostTarget}
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames)
	hub.LinkWeb(cfg.webSocketURL)
	api := newAPIServer(&fakeSessionAllocator{bounds: (&allocator{cfg: cfg}).limits()}, slog.New(slog.NewTextHandler(io.Discard, nil)),
		nil, cfg, newHolds(1), network.NewAdmissionLimiter())
	api.routeDoors(hub)
	api.ws.route.opens = 100 * time.Millisecond
	server.Config.Handler = api
	server.Start()
	t.Cleanup(server.Close)
	control, ans := publishDoor(t, addr, network.PublishRequest{Game: &network.GameState{Phase: "waiting", Capacity: 3, Admits: true}})
	t.Cleanup(func() { _ = control.Close() })
	listing := listed(t, api)
	if l := listing.Limits; len(listing.Sessions) != 0 || ans.WebLink == "" || ans.WebLink != l.WSPrefix+ans.ID ||
		l.JoinPrefix+ans.ID != cfg.joinTarget(ans.ID) {
		t.Fatalf("a private game published %+v beside %d row(s) and prefixes %q, %q; want it listed nowhere, its page's link at the browser route's",
			ans, len(listing.Sessions), l.JoinPrefix, l.WSPrefix)
	}
	socket, err := websocket.Dial(t.Context(), ans.WebLink, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	if err := link.NewMessage(network.MsgSessionRoute, []byte(ans.ID)).Encode(socket); err != nil {
		t.Fatal(err)
	}
	_ = control.SetReadDeadline(time.Now().Add(2 * time.Second))
	if msg, err := link.DecodeWithin(control, network.MaxTunnelFrame); err != nil || msg.Type != network.MsgTunnelOpen {
		t.Fatalf("a dial on the browser route at the game's name asked its run %v, %v; want a stream opened", msg, err)
	}
}

// TestARoutedGameIsListedWhereItsHostAsked: a public routed game is a row beside the
// pods, kind routed, reached as a pod is and stating what its host reported; a
// private one is routed all the same and listed nowhere.
func TestARoutedGameIsListedWhereItsHostAsked(t *testing.T) {
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames)
	server := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{JoinHost: "play.example.com", RoutePort: 7777, WebOrigin: "https://play.example.com"}, nil, nil)
	server.routeDoors(hub)
	game := network.GameState{Phase: "occupied", Guests: 2, Bots: 1, Capacity: 3, Scenario: "fighter", Map: "120x36",
		Tick: 4321, Admits: true}
	public, shown := publishDoor(t, addr, network.PublishRequest{Game: &game, Public: true})
	private, hidden := publishDoor(t, addr, network.PublishRequest{Game: &game})
	t.Cleanup(func() { _, _ = public.Close(), private.Close() })
	if !hub.Has(hidden.ID) {
		t.Fatal("a private game was not routed")
	}
	rows := listed(t, server).Sessions
	if len(rows) != 1 {
		t.Fatalf("listed %d rows, want the public game's alone", len(rows))
	}
	row, want := rows[0], session{ID: shown.ID, Kind: kindRouted, JoinTarget: "vif://play.example.com:7777/" + shown.ID,
		WebSocketURL: "wss://play.example.com/vif/ws/" + shown.ID, Scenario: "fighter", Routable: true,
		State: sessionHealth{Live: true, Ready: true, Capacity: 3, Guests: 2, Bots: 1, Phase: "occupied", Map: "120x36", Tick: 4321}}
	if since, err := time.Parse(time.RFC3339, row.CreatedAt); err != nil || time.Since(since) > time.Minute {
		t.Fatalf("created_at %q (%v); want when the game was published", row.CreatedAt, err)
	}
	row.CreatedAt = ""
	if row != want {
		t.Fatalf("the routed game is listed as\n%+v\nwant\n%+v", row, want)
	}
}

// TestARoutedGamesRowShowsOnlyWhatItsHostMayClaim: every field a host reports is
// bounded before a page is shown it: a phase not the lifecycle's, a scenario not a
// name and a map not a size are dropped, counts are held to a roster's and the tick
// to what a page reads exactly.
func TestARoutedGamesRowShowsOnlyWhatItsHostMayClaim(t *testing.T) {
	hub := network.NewTunnelHub(func(id string) string { return id }, 4, 0)
	server := testServer(&fakeSessionAllocator{})
	server.routeDoors(hub)
	run, control := net.Pipe()
	t.Cleanup(func() { _, _ = run.Close(), control.Close() })
	go func() { _, _ = link.DecodeWithin(run, network.MaxTunnelFrame) }()
	claimed := network.GameState{Phase: "<b>open</b>", Guests: 99, Bots: 120, Capacity: -3,
		Scenario: "../../etc/passwd", Map: "99x99<script>", Tick: math.MaxUint64, Admits: true}
	if _, err := hub.Publish(control, "", network.PublishRequest{Game: &claimed, Public: true}); err != nil {
		t.Fatal(err)
	}
	rows := listed(t, server).Sessions
	if len(rows) != 1 {
		t.Fatalf("listed %d rows, want the one game", len(rows))
	}
	want := sessionHealth{Live: true, Ready: true, Guests: parameter.MaxPlayers, Bots: parameter.MaxPlayers, Tick: 1<<53 - 1}
	if got := rows[0]; got.State != want || got.Scenario != "" {
		t.Fatalf("the claims were listed as %+v, scenario %q; want %+v and none", got.State, got.Scenario, want)
	}
}

// TestTheListIsReadAPageOfRoutedGamesAtATime: a list that asks for a count holds
// the pods and that many routed games, the oldest first, and names what the next
// page is asked after; that page holds the games after it and no pod, and what a
// list asks otherwise is refused.
func TestTheListIsReadAPageOfRoutedGamesAtATime(t *testing.T) {
	hub := network.NewTunnelHub(func(id string) string { return id }, 8, 0)
	server := testServer(&fakeSessionAllocator{sessions: []session{{ID: "00000000000000aa"}}})
	server.routeDoors(hub)
	for tick := range uint64(3) {
		run, control := net.Pipe()
		t.Cleanup(func() { _, _ = run.Close(), control.Close() })
		go func() { _, _ = link.DecodeWithin(run, network.MaxTunnelFrame) }()
		if _, err := hub.Publish(control, "", network.PublishRequest{Game: &network.GameState{Tick: tick + 1}, Public: true}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(query string) (page sessionsResponse, status int) {
		t.Helper()
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/vif/api/sessions"+query, nil))
		_ = json.NewDecoder(response.Body).Decode(&page)
		return page, response.Code
	}
	ticks := func(page sessionsResponse) (out []uint64) {
		for _, row := range page.Sessions {
			if row.Kind == kindRouted {
				out = append(out, row.State.Tick)
			}
		}
		return out
	}
	first, _ := read("?limit=2")
	if len(first.Sessions) != 3 || first.Sessions[0].ID != "00000000000000aa" || !slices.Equal(ticks(first), []uint64{1, 2}) || first.Next == "" {
		t.Fatalf("a first page of two: %d rows, games %v, next %q", len(first.Sessions), ticks(first), first.Next)
	}
	rest, _ := read("?after=" + first.Next)
	if len(rest.Sessions) != 1 || !slices.Equal(ticks(rest), []uint64{3}) || rest.Next != "" {
		t.Fatalf("the page after it: %d rows, games %v, next %q", len(rest.Sessions), ticks(rest), rest.Next)
	}
	if whole, _ := read(""); !slices.Equal(ticks(whole), []uint64{1, 2, 3}) || whole.Next != "" {
		t.Fatalf("a list that asks for no page: games %v, next %q", ticks(whole), whole.Next)
	}
	for _, query := range []string{"?after=0", "?after=x", "?limit=0", "?limit=201"} {
		if _, status := read(query); status != http.StatusBadRequest {
			t.Errorf("%s answered %d, want a refusal", query, status)
		}
	}
}

// TestARoutedGameIsListedUnroutableWhileItsHostIsAway: a host that lost its control
// connection keeps its row, its last report standing, unroutable and counting down
// the away window its name is kept for; one that ended its game leaves at once; the
// router's log tells the two apart.
func TestARoutedGameIsListedUnroutableWhileItsHostIsAway(t *testing.T) {
	logs := &accountingLog{}
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames,
		func(r *tcpRouter) { r.log = slog.New(slog.NewTextHandler(logs, nil)) })
	server := testServer(&fakeSessionAllocator{})
	server.routeDoors(hub)
	game := network.GameState{Phase: "occupied", Guests: 1, Capacity: 3, Admits: true}
	away, lost := publishDoor(t, addr, network.PublishRequest{Game: &game, Public: true})
	ended, gone := publishDoor(t, addr, network.PublishRequest{Game: &game, Public: true})
	t.Cleanup(func() { _, _ = away.Close(), ended.Close() })
	numbers := map[string]uint64{lost.ID: hub.Number(lost.ID), gone.ID: hub.Number(gone.ID)}
	if err := link.NewMessage(network.MsgTunnelEnd, nil).Encode(ended); err != nil {
		t.Fatal(err)
	}
	_ = away.Close()
	var rows []session
	eventually(t, "one game listed away", func() bool {
		rows = listed(t, server).Sessions
		return len(rows) == 1 && !rows[0].Routable
	})
	left, err := time.ParseDuration(rows[0].State.ExpiresIn)
	if st := rows[0].State; err != nil || st.Live || st.Ready || st.Reason != "host away" || st.Phase != "occupied" ||
		left <= parameter.SessionAwayWindow-10*time.Second || left > parameter.SessionAwayWindow {
		t.Fatalf("the game whose host is away is listed as %+v; want it unroutable for the away window", st)
	}
	for id, want := range map[string]string{lost.ID: "ended=false", gone.ID: "ended=true"} {
		eventually(t, "the door closed logged "+want, func() bool {
			for _, l := range strings.Split(logs.String(), "\n") {
				if strings.Contains(l, `msg="door closed"`) && strings.Contains(l, fmt.Sprintf("door=%d ", numbers[id])) &&
					strings.Contains(l, want) {
					return true
				}
			}
			return false
		})
	}
}

// TestARoutedGameIsListedWatchableWhileItsDoorCarriesItsFeed: a routed game's row is
// watchable while its host is there and shows it to spectators, and not where its
// host shows it to none, while its host is away, or where the router shows none.
func TestARoutedGameIsListedWatchableWhileItsDoorCarriesItsFeed(t *testing.T) {
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames)
	shows := network.GameState{Phase: "occupied", Guests: 1, Capacity: 3, Admits: true, Spectators: 2}
	none := shows
	none.Spectators = 0
	shown, watchable := publishDoor(t, addr, network.PublishRequest{Game: &shows, Public: true})
	hidden, unwatched := publishDoor(t, addr, network.PublishRequest{Game: &none, Public: true})
	away, gone := publishDoor(t, addr, network.PublishRequest{Game: &shows, Public: true})
	t.Cleanup(func() { _, _, _ = shown.Close(), hidden.Close(), away.Close() })
	_ = away.Close()
	server := testServer(&fakeSessionAllocator{})
	server.routeDoors(hub)
	for _, watched := range []*audiences{newAudiences(8, 0), nil} {
		server.showSessions(watched)
		var rows []session
		eventually(t, "the host away listed unroutable", func() bool {
			rows = listed(t, server).Sessions
			return len(rows) == 3 && slices.ContainsFunc(rows, func(r session) bool { return r.ID == gone.ID && !r.Routable })
		})
		for _, row := range rows {
			if want := row.ID == watchable.ID && watched != nil; row.Watchable != want {
				t.Fatalf("shown %t: game %s (unwatched %t, away %t) is listed watchable %t, want %t", watched != nil,
					row.ID, row.ID == unwatched.ID, row.ID == gone.ID, row.Watchable, want)
			}
		}
	}
}

// TestEveryRowNamesTheMostItIsShownTo: a pod's row names the router's ceiling and a
// routed game's the fewer of its host's and the router's, the ceiling a dial to watch
// it is held to, so a lobby stops offering Watch where the dial would be refused.
func TestEveryRowNamesTheMostItIsShownTo(t *testing.T) {
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames)
	under := network.GameState{Phase: "occupied", Guests: 1, Capacity: 3, Admits: true, Spectators: 2}
	over := under
	over.Spectators = 20
	small, own := publishDoor(t, addr, network.PublishRequest{Game: &under, Public: true})
	large, routers := publishDoor(t, addr, network.PublishRequest{Game: &over, Public: true})
	t.Cleanup(func() { _, _ = small.Close(), large.Close() })
	pod := newAllocator(nil, nil, allocatorConfig{Spectators: 8}).sessionRecord(routedID, objectMeta{}, true, sessionHealth{})
	server := testServer(&fakeSessionAllocator{sessions: []session{pod}})
	server.routeDoors(hub)
	server.showSessions(newAudiences(8, 0))
	want := map[string]int{routedID: 8, own.ID: 2, routers.ID: 8}
	rows := listed(t, server).Sessions
	if len(rows) != len(want) {
		t.Fatalf("listed %d rows, want a pod and two routed games", len(rows))
	}
	for _, row := range rows {
		if row.SpectatorsMax != want[row.ID] {
			t.Fatalf("row %s (kind %q) names %d spectators at most, want %d", row.ID, row.Kind, row.SpectatorsMax, want[row.ID])
		}
	}
}

// TestAHostsNewGameIsChargedAsACreate: a host's new game spends its address's create
// budget, the one the API's creates spend, and is refused past it to retry later; its
// resume after a lost connection, and a relay's door, spend a join instead.
func TestAHostsNewGameIsChargedAsACreate(t *testing.T) {
	server := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{ClientCreates: 1, ClientAddressHeader: "X-Real-IP",
			Workload: workloadConfig{FirstJoin: "1m"}}, nil, nil)
	addr, _ := startDoorFrontDoor(t, startPod(t), 4, nil, func(r *tcpRouter) { r.hostTarget, r.creates = hostTarget, server.creates })
	game := &network.GameState{Phase: "waiting", Capacity: 3}
	first, ans := publishDoor(t, addr, network.PublishRequest{Game: game})
	if err := ans.Refused(); err != nil {
		t.Fatal(err)
	}
	again, refused := publishDoor(t, addr, network.PublishRequest{Game: game})
	_ = again.Close()
	if err := refused.Refused(); !errors.Is(err, errHostBudget) || network.RetryOf(err) != network.RetryLater ||
		!strings.HasSuffix(err.Error(), "; retry in 1m0s") {
		t.Fatalf("a second new game from the address answered %v; want the create budget's refusal and its minute's wait", err)
	}
	create := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
	create.Header.Set("X-Real-IP", "127.0.0.1")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, create)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("a create from the address that started a game answered %d; want its budget spent", response.Code)
	}
	_ = first.Close()
	resumed, back := publishDoor(t, addr, network.PublishRequest{ID: ans.ID, Resume: ans.Resume, Game: game})
	relay, door := publishDoor(t, addr, network.PublishRequest{Session: "match"})
	t.Cleanup(func() { _, _ = resumed.Close(), relay.Close() })
	if err := back.Refused(); err != nil || back.ID != ans.ID {
		t.Fatalf("the game's resume answered %+v (%v); want its name back", back, err)
	}
	if err := door.Refused(); err != nil {
		t.Fatalf("a relay's door from the address answered %v", err)
	}
}

// TestDoorsPerAddressCountAnIPv6SlashSixtyFourAsOne: -doors-per-address counts what
// the join budget counts, so two hosts of one /64 hold one address's doors, and a
// host of another /64 its own.
func TestDoorsPerAddressCountAnIPv6SlashSixtyFourAsOne(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	router := newTCPRouter(&fakeSessionAllocator{}, newHolds(1), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	router.tunnels, router.proxyProtocol = network.NewTunnelHub(func(id string) string { return id }, 8, 1), true
	go router.serve(listener)
	publishFrom := func(host string) error {
		t.Helper()
		control, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = control.Close() })
		_, _ = io.WriteString(control, "PROXY TCP6 "+host+" 2001:db8::ffff 40000 7777\r\n")
		body, _ := json.Marshal(network.PublishRequest{Session: "match", Protocol: network.ProtocolVersion})
		_ = link.NewMessage(network.MsgSessionPublish, body).Encode(control)
		_ = control.SetReadDeadline(time.Now().Add(2 * time.Second))
		msg, err := link.DecodeWithin(control, network.MaxTunnelFrame)
		var ans network.Published
		if err != nil || json.Unmarshal(msg.Payload, &ans) != nil {
			t.Fatalf("published from %s: %v, %v", host, msg, err)
		}
		return ans.Refused()
	}
	if err := publishFrom("2001:db8:0:1::a"); err != nil {
		t.Fatal(err)
	}
	if err := publishFrom("2001:db8:0:1::b"); !errors.Is(err, network.ErrDoorsPerAddress) {
		t.Fatalf("a second host of the /64 answered %v; want the per-address refusal", err)
	}
	if err := publishFrom("2001:db8:0:2::a"); err != nil {
		t.Fatalf("a host of another /64 answered %v", err)
	}
}

// TestTheRoutersCeilingChargesARoutedGamesDials: a dial on a routed game, a player's
// or a spectator's, is charged to the router's ceiling as one on a pod is, a player's
// the window its door's stream may hold beside, and one past it is refused as the
// router's own before the host is asked for a stream.
func TestTheRoutersCeilingChargesARoutedGamesDials(t *testing.T) {
	whole := newCeiling(doorCost+carryKinds[carryPlayer].browser+carryKinds[carryPlayer].door, 0)
	addr, _ := startDoorFrontDoor(t, startPod(t), 4, whole, routesGames, func(r *tcpRouter) { r.audiences = newAudiences(8, 0) })
	control, ans := publishDoor(t, addr, network.PublishRequest{Game: &network.GameState{Phase: "occupied", Capacity: 3, Spectators: 8}})
	t.Cleanup(func() { _ = control.Close() })
	if err := ans.Refused(); err != nil {
		t.Fatal(err)
	}
	release, err := whole.take(carryPlayer, true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if beside := whole.used.Load() - doorCost - carryKinds[carryPlayer].browser; beside < parameter.NetworkTunnelStreamWindow {
		t.Fatalf("a player's stream on a door is charged %d bytes, and holds up to %d", beside, parameter.NetworkTunnelStreamWindow)
	}
	if err := join(addr, ans.ID); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) || !strings.Contains(err.Error(), carryFull) {
		t.Fatalf("a player past the ceiling dialing a routed game: %v; want the router's own refusal", err)
	}
	if _, _, err := spectate(addr, ans.ID, nil); !errors.Is(err, &network.Refusal{Code: network.RefusalAudience}) || !strings.Contains(err.Error(), carryFull) {
		t.Fatalf("a spectator past the ceiling watching a routed game: %v; want the router's own refusal", err)
	}
	_ = control.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if msg, err := link.DecodeWithin(control, network.MaxTunnelFrame); err == nil {
		t.Fatalf("the host was sent %#x for a dial the ceiling refused", msg.Type)
	}
}
