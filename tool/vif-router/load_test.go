//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
	"github.com/lixenwraith/vif/pkg/websocket"
)

// The beats a joiner sends before it is read, and the records a spectator comes
// past its starting point: with the stand-ins' own (standin.go), the shapes
// doc/kubernetes-fleet.md §6 is read in.
const loadBeats, loadFeeds = 20, 40

// TestWhatTheRouterHoldsOfWhatItCarries is a reading, not a gate: run by name with
// VIF_SCRIPT_ROUTER_LOAD=<count>, a thousand, it holds that many of each thing the router
// carries, the router's code alone in a process of its own (doc/development.md §14),
// and fails where one holds a sixteenth more than the ceiling charges it, which is
// past what one run reads apart from the next.
func TestWhatTheRouterHoldsOfWhatItCarries(t *testing.T) {
	if os.Getenv("VIF_SCRIPT_ROUTER_LOADED") != "" {
		loadedRouter()
		return
	}
	n, _ := strconv.Atoi(os.Getenv("VIF_SCRIPT_ROUTER_LOAD"))
	if n <= 0 {
		t.Skip("a reading: set VIF_SCRIPT_ROUTER_LOAD to how many of each kind, a thousand")
	}
	player, spectator := carryKinds[carryPlayer], carryKinds[carrySpectator]
	for _, kind := range []struct {
		name   string
		charge int64 // what the ceiling charges one, 0 where it charges none
		read   func(t *testing.T, n int) int64
	}{
		{"a player's connection to a pod, front door", player.frontDoor, func(t *testing.T, n int) int64 { return readPlayers(t, n, false, false) }},
		{"a player's connection to a pod, browser route", player.browser, func(t *testing.T, n int) int64 { return readPlayers(t, n, true, false) }},
		{"a player's connection to a door, front door", player.frontDoor + player.door, func(t *testing.T, n int) int64 { return readPlayers(t, n, false, true) }},
		{"a player's connection to a door, browser route", player.browser + player.door, func(t *testing.T, n int) int64 { return readPlayers(t, n, true, true) }},
		{"a spectator, front door", spectator.frontDoor, func(t *testing.T, n int) int64 { return readSpectators(t, n, false) }},
		{"a spectator, browser route", spectator.browser, func(t *testing.T, n int) int64 { return readSpectators(t, n, true) }},
		{"a door's control connection", doorCost, readDoors},
		{"a log stream", logStreamCost, readLogStreams},
		{"a connection waiting to speak, front door", 0, func(t *testing.T, n int) int64 { return readWaiting(t, n, false) }},
		{"a connection waiting to speak, browser route", 0, func(t *testing.T, n int) int64 { return readWaiting(t, n, true) }},
	} {
		held := kind.read(t, n)
		t.Logf("%-46s %6.1f KiB, charged %3d", kind.name, float64(held)/1024, kind.charge>>10)
		if kind.charge > 0 && held > kind.charge+kind.charge/16 {
			t.Errorf("%s holds %d bytes, well over the %d the ceiling charges it", kind.name, held, kind.charge)
		}
	}
	v4, v6 := readKeys(false), readKeys(true)
	t.Logf("%-46s %6d bytes an IPv4 host, %d an IPv6 /64", "a budget's key", v4, v6)
}

// loadedRouter is the router's code alone: both routes, the hub and the audiences
// under bounds that refuse nothing, reaching the stand-in its environment names. It
// says where it listens on descriptor 3, then answers each line on descriptor 4
// with what its runtime holds after a collection and its goroutines.
func loadedRouter() {
	said, asked := os.NewFile(3, "said"), os.NewFile(4, "asked")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions := &fakeSessionAllocator{podIP: "127.0.0.1"}
	held, joins := newHolds(1<<20), network.NewSiteLimiter(time.Minute, 1<<30, keysMin)
	whole, room, watched := newCeiling(1<<50, 0), newWaiting(1<<20, 1<<20), newAudiences(parameter.FeedAudienceMax, 0)
	front, err := listen("127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	web, err := listen("127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	hub := network.NewTunnelHub(func(id string) string { return "vif://" + front.Addr().String() + "/" + id }, 1<<20, 0)
	var logs *url.URL
	if raw := os.Getenv("VIF_SCRIPT_ROUTER_LOAD_LOGS"); raw != "" {
		logs, _ = url.Parse(raw)
	}
	api := newAPIServer(sessions, quiet, logs, allocatorConfig{WebOrigin: "http://" + web.Addr().String()}, held, joins)
	api.routeDoors(hub)
	api.showSessions(watched)
	api.carryUnder(whole)
	api.waitIn(room)
	router := newTCPRouter(sessions, held, joins, quiet)
	router.tunnels, router.audiences, router.ceiling, router.waiting, router.hostTarget = hub, watched, whole, room, hostTarget
	for _, route := range []*tcpRouter{router, api.ws.route} {
		_, route.game, _ = net.SplitHostPort(os.Getenv("VIF_SCRIPT_ROUTER_LOAD_POD"))
		route.placing = make(chan struct{}, 1<<16)
	}
	go router.serve(front)
	go func() { _ = http.Serve(web, api) }()
	fmt.Fprintln(said, front.Addr(), web.Addr())
	for lines := bufio.NewScanner(asked); lines.Scan(); {
		runtime.GC()
		runtime.GC()
		debug.FreeOSMemory()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		fmt.Fprintln(said, m.Sys-m.HeapReleased, runtime.NumGoroutine())
	}
}

// loaded is a router alone in its process: where its routes listen, and the pipes
// it is asked on and answers on.
type loaded struct {
	front, web string
	said       *bufio.Reader
	ask        io.Writer
}

// alone starts the router's code in a process of its own, reaching pod and, where
// named, the log stream at logs, and ends it with the test.
func alone(t *testing.T, pod, logs string) *loaded {
	t.Helper()
	said, saying, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	asking, ask, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWhatTheRouterHoldsOfWhatItCarries$")
	cmd.Env = append(os.Environ(), "VIF_SCRIPT_ROUTER_LOADED=1", "VIF_SCRIPT_ROUTER_LOAD_POD="+pod, "VIF_SCRIPT_ROUTER_LOAD_LOGS="+logs)
	cmd.ExtraFiles, cmd.Stderr = []*os.File{saying, asking}, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = saying.Close(), asking.Close()
	t.Cleanup(func() {
		_ = ask.Close()
		_ = cmd.Wait()
	})
	r := &loaded{said: bufio.NewReader(said), ask: ask}
	if _, err := fmt.Fscan(r.said, &r.front, &r.web); err != nil {
		t.Fatalf("the router said nothing of where it listens: %v", err)
	}
	return r
}

// holds is what the router's runtime holds now, after a collection.
func (r *loaded) holds(t *testing.T) (bytes int64, goroutines int) {
	t.Helper()
	fmt.Fprintln(r.ask, "held")
	if _, err := fmt.Fscan(r.said, &bytes, &goroutines); err != nil {
		t.Fatalf("the router did not say what it holds: %v", err)
	}
	return bytes, goroutines
}

// keep opens n things 64 at a time and keeps them open to the test's end; one that
// fails stops the test.
func keep(t *testing.T, n int, open func(i int) (io.Closer, error)) {
	t.Helper()
	var mu sync.Mutex
	var failed error
	each(n, 64, func(i int) {
		held, err := open(i)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			failed = err
		} else if held != nil {
			t.Cleanup(func() { _ = held.Close() })
		}
	})
	if failed != nil {
		t.Fatal(failed)
	}
}

// per is what each of n things opened by open holds of the router.
func (r *loaded) per(t *testing.T, n int, open func(i int) (io.Closer, error)) int64 {
	t.Helper()
	before, _ := r.holds(t)
	keep(t, n, open)
	after, goroutines := r.holds(t)
	t.Logf("    %d goroutines for %d", goroutines, n)
	return (after - before) / int64(n)
}

// burstServe stands in for a session's game port, or a routed game's door, on one
// connection: it reads the name and answers as a stand-in's door does.
func burstServe(conn net.Conn) {
	defer conn.Close()
	if _, err := network.ReadSessionRoute(conn); err != nil {
		return
	}
	_ = standServe(conn, nil)
}

func startBurstPod(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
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
			go burstServe(conn)
		}
	}()
	return listener.Addr().String()
}

// joined plays a joiner on conn: a stand-in's join, then its beats each way.
func joined(conn net.Conn, name string) error {
	if err := standJoin(conn, name); err != nil {
		return err
	}
	beat := make([]byte, loadBeat)
	for range loadBeats {
		if _, err := conn.Write(beat); err != nil {
			return err
		}
		if _, err := io.ReadFull(conn, beat); err != nil {
			return err
		}
		time.Sleep(standBeat)
	}
	return nil
}

// dial opens a connection on the front door, or a socket on the browser route for
// the session named.
func (r *loaded) dial(browser bool) (net.Conn, error) {
	if browser {
		return websocket.Dial(context.Background(), "ws://"+r.web+wsRoutePrefix+routedID, nil)
	}
	return net.Dial("tcp", r.front)
}

// readPlayers holds n players' connections, to a pod or, sixteen a door, to the
// doors of routed games published for them.
func readPlayers(t *testing.T, n int, browser, door bool) int64 {
	r := alone(t, startBurstPod(t), "")
	names := []string{routedID}
	if door {
		names = names[:0]
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		for range (n + parameter.MaxPlayers - 1) / parameter.MaxPlayers {
			tunnel := &network.DoorTunnel{Router: r.front, Session: routedID, Game: func() network.GameState {
				return network.GameState{Phase: "occupied", Capacity: parameter.MaxPlayers - 1, Admits: true}
			}}
			go func() { _ = tunnel.Run(ctx, nil, burstServe, nil) }()
			eventually(t, "the game published", func() bool { return tunnel.Door() != "" })
			names = append(names, tunnel.Held().ID)
		}
	}
	return r.per(t, n, func(i int) (io.Closer, error) {
		conn, err := r.dial(browser)
		if err != nil {
			return nil, err
		}
		return conn, joined(conn, names[i/parameter.MaxPlayers%len(names)])
	})
}

// readSpectators holds n spectators of one session, each come loadFeeds records
// past its starting point, which its catch-up carries with them.
func readSpectators(t *testing.T, n int, browser bool) int64 {
	n = min(n, parameter.FeedAudienceMax)
	pod := startFeedingPod(t, network.Key{})
	head, err := network.WatchHead{Offer: game(1), World: make([]byte, loadStart)}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	pod.writer.Sync(pod.writer.Cut(1), head)
	for tick := range uint64(loadFeeds) {
		pod.writer.Frame(network.MsgEvent, make([]byte, loadRecord))
		pod.writer.Mark(tick + 2)
		pod.writer.Flush()
	}
	r := alone(t, pod.addr, "")
	return r.per(t, n, func(int) (io.Closer, error) {
		var dial func() (net.Conn, error)
		if browser {
			dial = func() (net.Conn, error) { return r.dial(true) }
		}
		pending, _, err := spectate(r.front, routedID, dial)
		if err != nil {
			return nil, err
		}
		conn, err := pending.Watch()
		if err != nil {
			return nil, err
		}
		port := network.NewFeedPort(conn)
		select {
		case <-port.Heads():
			return port, nil
		case <-time.After(10 * time.Second):
			return port, fmt.Errorf("no starting point arrived: %v", port.Err())
		}
	})
}

// readDoors holds n relays' doors published, each its control connection alone.
func readDoors(t *testing.T, n int) int64 {
	r := alone(t, startBurstPod(t), "")
	body := fmt.Appendf(nil, `{"protocol":%d}`, network.ProtocolVersion)
	return r.per(t, n, func(int) (io.Closer, error) {
		control, err := net.Dial("tcp", r.front)
		if err != nil {
			return nil, err
		}
		if err := link.NewMessage(network.MsgSessionPublish, body).Encode(control); err != nil {
			return control, err
		}
		_, err = link.DecodeWithin(control, network.MaxTunnelFrame)
		return control, err
	})
}

// readLogStreams holds n log streams open through the router.
func readLogStreams(t *testing.T, n int) int64 {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	r := alone(t, "", upstream.URL+"/stream")
	// Closed after the streams, which a server's Close waits out.
	t.Cleanup(upstream.Close)
	return r.per(t, n, func(int) (io.Closer, error) {
		response, err := http.Get("http://" + r.web + "/vif/api/logs")
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			return response.Body, fmt.Errorf("a log stream answered %d", response.StatusCode)
		}
		return response.Body, nil
	})
}

// readWaiting holds n connections that say nothing, read before the five seconds a
// silent one is given are out.
func readWaiting(t *testing.T, n int, browser bool) int64 {
	r := alone(t, startBurstPod(t), "")
	return r.per(t, n, func(int) (io.Closer, error) { return r.dial(browser) })
}

// readKeys is what one row of a budget's table holds, an IPv4 host's or an IPv6
// /64's, read over a hundred thousand of them.
func readKeys(v6 bool) int64 {
	const rows = 100_000
	held := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := held()
	table := rows
	if v6 {
		table *= 2 // of which IPv6 holds half at most
	}
	l := link.NewLimiter(time.Minute, 1, table, true)
	for i := range rows {
		ip := net.IPv4(10, byte(i>>16), byte(i>>8), byte(i))
		if v6 {
			ip = net.IP{0x20, 0x01, 0x0d, byte(i >> 16), byte(i >> 8), byte(i), 0, 0, 0, 0, 0, 0, 0, 0, 0, 1} // a /48 each
		}
		_ = l.Admit(link.AddrKey(&net.TCPAddr{IP: ip, Port: 1}))
	}
	after := held()
	runtime.KeepAlive(l)
	return int64(after-before) / rows
}

// TestEachConnectionTheRouterHoldsHasItsOwnSendBuffer: a connection a listener of the
// router's accepts, and one it dials a pod on, each have the send buffer the router asks
// for, which the kernel then leaves as it is.
func TestEachConnectionTheRouterHoldsHasItsOwnSendBuffer(t *testing.T) {
	size := func(conn net.Conn) (size int) {
		t.Helper()
		t.Cleanup(func() { _ = conn.Close() })
		raw, err := conn.(*net.TCPConn).SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		if ctl := raw.Control(func(fd uintptr) { size, err = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF) }); ctl != nil || err != nil {
			t.Fatal(ctl, err)
		}
		return size
	}
	pod := startPod(t)
	plain, err := net.Dial("tcp", pod.addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.(*net.TCPConn).SetWriteBuffer(socketBuffer); err != nil {
		t.Fatal(err)
	}
	want := size(plain) // what this system makes of the size asked
	listener, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	dialer, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dialer.Close() })
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	router := newTCPRouter(&fakeSessionAllocator{podIP: "127.0.0.1"}, newHolds(1), network.NewAdmissionLimiter(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, router.game, _ = net.SplitHostPort(pod.addr)
	client, far := net.Pipe()
	t.Cleanup(func() { _ = far.Close() })
	go func() { _ = link.NewMessage(network.MsgSessionRoute, []byte(routedID)).Encode(far) }()
	dialed, release, _ := router.place(client, dialer.LocalAddr(), func() {})
	if dialed == nil {
		t.Fatal("the dial was placed on no pod")
	}
	defer release()
	for what, conn := range map[string]net.Conn{"accepted": accepted, "dialed": dialed} {
		if got := size(conn); got != want {
			t.Errorf("a connection the router %s has a send buffer of %d, want the %d it asks for", what, got, want)
		}
	}
}

// startSite serves a front door as a deployment's is: behind a PROXY header, signing
// tickets, routing hosts' games under whole, an address's budget one join a minute
// and one game, and the listing an API serves of it.
func startSite(t *testing.T, whole *ceiling) (door, api string, hub *network.TunnelHub) {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	door = listener.Addr().String()
	hub = network.NewTunnelHub(func(id string) string { return "vif://" + door + "/" + id }, 1<<10, 0)
	sessions := &fakeSessionAllocator{routeErr: errSessionUnknown}
	held, joins, watched := newHolds(6), network.NewSiteLimiter(time.Minute, 1, keysMin), newAudiences(256, 4)
	router := newTCPRouter(sessions, held, joins, quiet)
	router.tunnels, router.ceiling, router.audiences, router.waiting = hub, whole, watched, newWaiting(64, 4)
	router.hostTarget, router.creates = hostTarget, network.NewSiteLimiter(time.Minute, 1, keysMin)
	router.ticket, router.proxyProtocol = network.NewKey(), true
	go router.serve(listener)
	server := newAPIServer(sessions, quiet, nil, allocatorConfig{}, held, joins)
	server.routeDoors(hub)
	server.showSessions(watched)
	server.carryUnder(whole)
	listing := httptest.NewServer(server)
	t.Cleanup(listing.Close)
	return door, listing.URL, hub
}

// healthy is whether r read healthy but for the node's processors, which the test
// packages go test runs at once keep busy, straining a level by themselves; that
// rule is TestALevelsVerdictIsWhatItsReadingShows's to hold.
func healthy(r loadReading) bool {
	return r.Verdict == loadHealthy || r.Verdict == loadStrained && len(r.Why) == 1 &&
		strings.HasPrefix(r.Why[0], "the node's processors are ")
}

// loadReadings are the readings a run of the load appended to its -out file.
func loadReadings(t *testing.T, name string) []loadReading {
	t.Helper()
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var out []loadReading
	for lines := bufio.NewScanner(file); lines.Scan(); {
		var r loadReading
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// TestTheLoadHoldsEachLevelAndLeavesNothingBehind: unasked, the load raises through
// its levels while each is healthy, every stand-in from an address of its own, its
// players' joins ticketed by the router, echoed and its spectators fed, and as it
// ends the router carries none of it.
func TestTheLoadHoldsEachLevelAndLeavesNothingBehind(t *testing.T) {
	whole := newCeiling(64<<20, 0)
	door, api, hub := startSite(t, whole)
	places, random := []int64{0, 1 << 10}, loadFrom
	loadFrom = func() int64 { defer func() { places = places[1:] }(); return places[0] }
	t.Cleanup(func() { loadFrom = random })
	record := filepath.Join(t.TempDir(), "readings")
	cfg := loadConfig{Door: door, API: api, Proxy: true, Levels: []int{2, 3}, Players: 2, Spectators: 2,
		Hold: 2 * time.Second, Rate: 1000, Auto: true, Latency: 250 * time.Millisecond, Out: record}
	var said bytes.Buffer
	if err := runLoad(context.Background(), cfg, strings.NewReader(""), &said); err != nil {
		t.Fatalf("%v\n%s", err, said.String())
	}
	readings := loadReadings(t, record)
	if len(readings) != 2 {
		t.Fatalf("%d readings of two levels:\n%s", len(readings), said.String())
	}
	for i, r := range readings {
		games := cfg.Levels[i]
		if r.Games != games || r.Players != 2*games || r.Spectators != 2*games || !healthy(r) ||
			r.Tickets != int64(r.Players) || r.Echo.Count == 0 || r.Feed.Count == 0 || r.DoorsListed != games || r.Carried == 0 {
			t.Errorf("level %d: %+v\n%s", i+1, r, said.String())
		}
	}
	eventually(t, "the router carries nothing of the load", func() bool { return hub.Count() == 0 && whole.used.Load() == 0 })
	// A run straight after, inside the window its addresses' creates were spent in,
	// comes from its own place in the range and is turned away by no budget.
	cfg.Levels, cfg.Out = []int{2}, filepath.Join(t.TempDir(), "again")
	if err := runLoad(context.Background(), cfg, strings.NewReader(""), &said); err != nil {
		t.Fatal(err)
	}
	if again := loadReadings(t, cfg.Out); len(again) != 1 || !healthy(again[0]) || again[0].Games != 2 {
		t.Fatalf("a second run straight after the first: %+v\n%s", again, said.String())
	}
}

// cutter is an edge between the load and a front door that ends connections on
// request, by the order they came in.
type cutter struct {
	mu    sync.Mutex
	conns []net.Conn
}

func startCutter(t *testing.T, door string) (*cutter, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	c := &cutter{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", door)
			if err != nil {
				_ = conn.Close()
				continue
			}
			c.mu.Lock()
			c.conns = append(c.conns, conn)
			c.mu.Unlock()
			go func() { _, _ = io.Copy(upstream, conn); _ = upstream.Close() }()
			go func() { _, _ = io.Copy(conn, upstream); _ = conn.Close() }()
		}
	}()
	return c, listener.Addr().String()
}

func (c *cutter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.conns)
}

func (c *cutter) cut(i int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conns[i].Close()
}

// TestALevelThatBreaksIsGivenBack: a level whose player loses its connection is
// read as broken and its games ended, the level before it held on and read healthy
// when asked to hold.
func TestALevelThatBreaksIsGivenBack(t *testing.T) {
	door, api, hub := startSite(t, newCeiling(64<<20, 0))
	edge, through := startCutter(t, door)
	record := filepath.Join(t.TempDir(), "readings")
	cfg := loadConfig{Door: through, API: api, Proxy: true, Levels: []int{1, 2}, Players: 2,
		Hold: 2 * time.Second, Rate: 1000, Latency: 250 * time.Millisecond, Out: record}
	answers, answer := io.Pipe()
	var said bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runLoad(context.Background(), cfg, answers, &said) }()
	// The first level, raised to the second, whose last player's connection is cut;
	// then the level held, and the stop.
	fmt.Fprintln(answer)
	for deadline := time.Now().Add(20 * time.Second); edge.count() < 6; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the second level's connections never came:\n%s", said.String())
		}
	}
	time.Sleep(300 * time.Millisecond)
	edge.cut(5)
	fmt.Fprintln(answer, "h")
	fmt.Fprintln(answer, "s")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the load did not end:\n%s", said.String())
	}
	readings := loadReadings(t, record)
	if len(readings) != 3 {
		t.Fatalf("%d readings, want the first level, the second broken and the first again:\n%s", len(readings), said.String())
	}
	if broke, back := readings[1], readings[2]; broke.Verdict != loadBroken || broke.Lost+broke.Failed == 0 ||
		!healthy(back) || back.Games != 1 || back.Players != 2 {
		t.Fatalf("the broken level %+v\nand the level held after it %+v\n%s", broke, back, said.String())
	}
	if !strings.Contains(said.String(), "WARNING: level 2 broke; giving it back to 1 games") {
		t.Errorf("no warning of the level given back:\n%s", said.String())
	}
	eventually(t, "the router carries nothing of the load", func() bool { return hub.Count() == 0 })
}

// TestTheLoadStopsWhereTheRouterIsFull: a door the router's ceiling turns away is
// the router's own bound, read as full and not as broken; what it took is held, and
// asked to raise past it the load stops.
func TestTheLoadStopsWhereTheRouterIsFull(t *testing.T) {
	player := carryKinds[carryPlayer]
	door, api, _ := startSite(t, newCeiling(doorCost+2*(player.frontDoor+player.door), 0))
	record := filepath.Join(t.TempDir(), "readings")
	cfg := loadConfig{Door: door, API: api, Proxy: true, Levels: []int{1, 2, 3}, Players: 2,
		Hold: time.Second, Rate: 1000, Latency: 250 * time.Millisecond, Out: record}
	var said bytes.Buffer
	if err := runLoad(context.Background(), cfg, strings.NewReader("\n\n\n\n"), &said); err != nil {
		t.Fatal(err)
	}
	readings := loadReadings(t, record)
	if len(readings) != 2 || !healthy(readings[0]) || readings[1].Verdict != loadFull ||
		readings[1].Games != 1 || readings[1].Players != 2 || readings[1].Lost != 0 || refusals(readings[1].Refused) != 1 {
		t.Fatalf("readings %+v\n%s", readings, said.String())
	}
}

// TestALevelsVerdictIsWhatItsReadingShows: connections ended, dials that broke, late
// echoes or records, a failed listing, a killed router and a node short of memory
// break a level; the router's refusals alone fill it; what nears an end strains it.
func TestALevelsVerdictIsWhatItsReadingShows(t *testing.T) {
	before := loadReading{RouterPID: 7}
	clean := func(set func(*loadReading)) loadReading {
		r := loadReading{RouterPID: 7, Total: 8 << 30, Available: 6 << 30, Processors: 4, IdleShare: 0.7,
			Echo: spreadRead{Count: 9, P99Ms: 3}, Feed: spreadRead{Count: 9, P99Ms: 3}, Refused: map[string]int{}}
		set(&r)
		return r
	}
	for name, tc := range map[string]struct {
		reading loadReading
		verdict string
	}{
		"nothing wrong":              {clean(func(*loadReading) {}), loadHealthy},
		"a connection lost":          {clean(func(r *loadReading) { r.Lost = 1 }), loadBroken},
		"a door lost":                {clean(func(r *loadReading) { r.Doors = 1 }), loadBroken},
		"a dial broke":               {clean(func(r *loadReading) { r.Failed = 1 }), loadBroken},
		"late echoes":                {clean(func(r *loadReading) { r.Echo.P99Ms = 251 }), loadBroken},
		"late records":               {clean(func(r *loadReading) { r.Feed.P99Ms = 251 }), loadBroken},
		"echoes past half":           {clean(func(r *loadReading) { r.Echo.P99Ms = 126 }), loadStrained},
		"the listing failed":         {clean(func(r *loadReading) { r.ListingError = "status 503" }), loadBroken},
		"the listing slow":           {clean(func(r *loadReading) { r.ListingMs = 2001 }), loadBroken},
		"the router restarted":       {clean(func(r *loadReading) { r.RouterPID = 8 }), loadBroken},
		"the router killed":          {clean(func(r *loadReading) { r.UnitKills = 1 }), loadBroken},
		"the node short of memory":   {clean(func(r *loadReading) { r.Available = r.Total/10 - 1 }), loadBroken},
		"the router turned one away": {clean(func(r *loadReading) { r.Refused["the router is full"] = 1 }), loadFull},
		"turned away and one lost":   {clean(func(r *loadReading) { r.Refused["the router is full"], r.Lost = 1, 1 }), loadBroken},
		"the unit near its limit":    {clean(func(r *loadReading) { r.UnitLimit, r.UnitMemory = 1000, 901 }), loadStrained},
		"the processors busy":        {clean(func(r *loadReading) { r.IdleShare = 0.09 }), loadStrained},
		"the stand-ins the load":     {clean(func(r *loadReading) { r.ToolCores = 2.1 }), loadStrained},
		"the node's tracking full":   {clean(func(r *loadReading) { r.Tracked, r.Conntrack = 1000, 801 }), loadStrained},
	} {
		if tc.reading.judge(250*time.Millisecond, &before); tc.reading.Verdict != tc.verdict {
			t.Errorf("%s: %s %v, want %s", name, tc.reading.Verdict, tc.reading.Why, tc.verdict)
		}
	}
}

// TestTheLoadPrintsWhatADoorRefusesWithAsOneLine: what a door says as it turns a
// stand-in's dial away, of a kind this build knows or of none, is read as a dialer reads
// it, so the operator is shown one line of what prints of it, within link.PlainLineMax,
// and is a refusal, no dial that broke.
func TestTheLoadPrintsWhatADoorRefusesWithAsOneLine(t *testing.T) {
	const said, want = "No\x1b[2J room\r\n\u202e today", "No[2J room today"
	door, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = door.Close() })
	for _, code := range []network.RefusalCode{0, network.RefusalFull, math.MaxUint8} {
		go func() {
			conn, err := door.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = network.ReadSessionRoute(conn)
			body, _ := json.Marshal(map[string]any{"code": code, "error": said + strings.Repeat("x", 2*link.PlainLineMax)})
			_ = link.NewMessage(network.MsgJoinReply, body).Encode(conn)
		}()
		l := &load{dial: &standDialer{door: door.Addr().String()}, refused: map[string]int{}}
		if l.play(routedID) != nil {
			t.Fatal("a dial turned away joined")
		}
		if len(l.refused) != 1 || l.failed.Load() != 0 {
			t.Errorf("a refusal of kind %d counts as %d refused and %d failed", code, len(l.refused), l.failed.Load())
		}
		r := loadReading{Refused: l.refused, Failed: l.failed.Load(), Errors: l.errors}
		r.judge(time.Second, nil)
		var shown bytes.Buffer
		r.print(&shown)
		if !strings.Contains(shown.String(), want) {
			t.Errorf("a refusal of kind %d is not shown:\n%q", code, shown.String())
		}
		for _, line := range strings.Split(shown.String(), "\n") {
			// The load's own words around it are under a hundred bytes.
			if link.PlainLine(line, link.PlainLineMax+100) != line {
				t.Errorf("a refusal of kind %d prints %d bytes, %.200q; want what prints of it", code, len(line), line)
			}
		}
	}
}

// TestASpreadReadsItsPercentilesAnEighthWideAtMost: a spread's median and 99th
// percentile are at or over the durations they stand for by an eighth at most, its
// most exact, and reading it empties it.
func TestASpreadReadsItsPercentilesAnEighthWideAtMost(t *testing.T) {
	var s spread
	for us := 1; us <= 100_000; us++ {
		s.add(time.Duration(us) * time.Microsecond)
	}
	read := s.take()
	if read.Count != 100_000 || read.MostMs != 100 || read.P50Ms < 50 || read.P50Ms > 50*1.125 ||
		read.P99Ms < 99 || read.P99Ms > 100 {
		t.Fatalf("a spread of 1 µs to 100 ms: %+v", read)
	}
	for _, us := range []int64{0, 1, 15, 16, 17, 1000, 1 << 20, 1 << 40, 1 << 62} {
		if edge := spreadEdge(spreadBucket(us)).Microseconds(); us < 1<<40 && (edge < us || edge > us+us/8) {
			t.Errorf("%d µs is counted up to %d", us, edge)
		}
	}
	if again := s.take(); again != (spreadRead{}) {
		t.Fatalf("a spread read twice: %+v", again)
	}
}

// TestStandInsDialFromAddressesOfTheirOwn: the range kept for load tests gives each
// of standSources stand-ins an address no other has.
func TestStandInsDialFromAddressesOfTheirOwn(t *testing.T) {
	seen := make(map[netip.Addr]bool, standSources)
	within := netip.MustParsePrefix("198.18.0.0/15")
	for n := range standSources {
		addr := standAddr(n)
		if seen[addr] || !within.Contains(addr) {
			t.Fatalf("stand-in %d dials from %s, taken or outside %s", n, addr, within)
		}
		seen[addr] = true
	}
	if standAddr(standSources) != standAddr(0) {
		t.Fatal("the stand-in past the range does not start it over")
	}
}

// TestTheRouterExitsByWhatItWasGiven: help is success on stdout; a word or setting
// refused stops the router with exitRefused, which its unit does not restart on, in
// one line and no usage: the router's stop record, or load's sentence on stderr.
func TestTheRouterExitsByWhatItWasGiven(t *testing.T) {
	unit, err := os.ReadFile(filepath.Join("..", "..", "deploy", "guest", "vif-router.service"))
	if err != nil || !strings.Contains(string(unit), fmt.Sprintf("\nRestartPreventExitStatus=%d\n", exitRefused)) {
		t.Fatalf("the unit restarts a refused router: %v", err)
	}
	for name, value := range requiredVariables {
		t.Setenv(name, value)
	}
	for _, row := range []struct {
		args           []string
		status         int
		stdout, stderr string // what stdout holds, empty where nothing; stderr whole
	}{
		{[]string{"-h"}, 0, "Usage of vif-router:", ""},
		{[]string{"load", "-h"}, 0, "Usage of vif-router load:", ""},
		{[]string{"-bogus"}, exitRefused, `"msg":"router stopped","error":"flag provided but not defined: -bogus"`, ""},
		{[]string{"settings"}, 0, "\nVIF_ROUTER_LISTEN=:9080\n", ""},
		{[]string{"settings", "-bogus"}, exitRefused, `"msg":"router stopped","error":"flag provided but not defined: -bogus"`, ""},
		{[]string{"load", "-hold", "0s"}, exitRefused, "", "vif-router load: -hold 0s must be a second or more\n"},
		{[]string{"load", "extra"}, exitRefused, "", "vif-router load: unexpected argument \"extra\"\n"},
		{[]string{"load", "-unit", "nosuch.service"}, exitRefused, "",
			"vif-router load: -unit \"nosuch.service\" has no cgroup at /sys/fs/cgroup/system.slice/nosuch.service\n"},
	} {
		var stdout, stderr strings.Builder
		status := exitStatus(row.args, &stdout, &stderr)
		if out := stdout.String(); status != row.status || stderr.String() != row.stderr ||
			!strings.Contains(out, row.stdout) || row.stdout == "" && out != "" ||
			status == 0 && strings.Contains(out, "stopped") || status != 0 && strings.Count(out, "\n") > 1 {
			t.Errorf("%q exits %d, stdout %q, stderr %q", row.args, status, out, stderr.String())
		}
	}
}

// TestTheLoadMeasuresTheRouterItsVariablesSet: load's door, API and PROXY switch are
// those of the router its variables set, a listener on every interface dialed on
// loopback; with no router's settings it measures only a router all three name.
func TestTheLoadMeasuresTheRouterItsVariablesSet(t *testing.T) {
	if _, err := parseLoad([]string{"-unit", "", "-door", "127.0.0.1:1", "-api", "http://127.0.0.1:1"}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "the router's settings") {
		t.Fatalf("load ran with no router's settings: %v", err)
	}
	if _, err := parseLoad([]string{"-unit", "", "-door", "127.0.0.1:1", "-api", "http://127.0.0.1:1", "-proxy=false"}, io.Discard); err != nil {
		t.Fatalf("load refused a router its flags name whole: %v", err)
	}
	for name, value := range requiredVariables {
		t.Setenv(name, value)
	}
	t.Setenv("VIF_ROUTER_LISTEN", "0.0.0.0:9081")
	t.Setenv("VIF_ROUTER_ROUTE_LISTEN", ":7778")
	for _, proxy := range []string{"", "true"} {
		t.Setenv("VIF_ROUTER_ROUTE_PROXY_PROTOCOL", proxy)
		t.Setenv("VIF_ROUTER_ROUTE_PROXY_FROM", map[string]string{"true": anyPeer}[proxy])
		cfg, err := parseLoad([]string{"-unit", ""}, io.Discard)
		if err != nil || cfg.Door != "127.0.0.1:7778" || cfg.API != "http://127.0.0.1:9081" || cfg.Proxy != (proxy == "true") {
			t.Errorf("under -route-proxy-protocol %q load dials %s, reads %s, writes a PROXY header %t (%v)",
				proxy, cfg.Door, cfg.API, cfg.Proxy, err)
		}
	}
}
