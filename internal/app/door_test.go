package app

import (
	"cmp"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// routerStandIn is a front door for doors alone, as vif-router places them: a run's
// publication becomes a control connection, answered with its door's link at the
// front door and at a browser route, and a dial on a door's name, to join or to
// watch, is spliced to a stream opened on that connection for it.
func routerStandIn(t *testing.T, scheme string) (string, *network.TunnelHub) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if scheme == "vifs://" {
		cfg, err := link.SelfSignedTLS([]string{"127.0.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		ln = tls.NewListener(ln, cfg)
	}
	t.Cleanup(func() { _ = ln.Close() })
	addr := ln.Addr().String()
	hub := network.NewTunnelHub(func(id string) string { return scheme + addr + "/" + id }, 4, 0)
	hub.LinkWeb(func(id string) string { return standInWeb + id })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				first, err := link.DecodeWithin(conn, network.MaxTunnelFrame)
				if err != nil {
					_ = conn.Close()
					return
				}
				switch first.Type {
				case network.MsgSessionPublish:
					var req network.PublishRequest
					_ = json.Unmarshal(first.Payload, &req)
					if d, err := hub.Publish(conn, "", req); err == nil {
						hub.Serve(d)
					}
				case network.MsgSessionRoute, network.MsgSessionWatch:
					upstream, session, err := hub.Open(string(first.Payload), parameter.NetworkTunnelOpenTimeout)
					if err != nil {
						network.RefuseJoin(conn, err, time.Second)
						_ = conn.Close()
						return
					}
					_ = link.NewMessage(first.Type, []byte(session)).Encode(upstream)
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
			}()
		}
	}()
	return addr, hub
}

// TestARelayPublishesItsDoorThroughTheRouter: a guest with -relay vif://<router>, or
// vifs:// at a front door under TLS, binds no door but publishes one through the router,
// whose link the chain names: a person dialing it joins through the guest, on a stream
// of the connection the guest holds there, and the router has forgotten the door's name
// by the time the guest's run is over.
func TestARelayPublishesItsDoorThroughTheRouter(t *testing.T) {
	for _, scheme := range []string{"vif://", "vifs://"} {
		t.Run(strings.TrimSuffix(scheme, "://"), func(t *testing.T) { relayThroughRouter(t, scheme) })
	}
}

func relayThroughRouter(t *testing.T, scheme string) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	router, hub := routerStandIn(t, scheme)
	relay, endRelay := driveBot(t, Config{Membership: Membership{JoinAddress: addr,
		RelayAddress: scheme + router}}, "default", nil)
	waitForCursors(t, host, 3)
	relayID := link.PeerID(relay.membership.LocalParticipant())
	var door string
	waitUntil(t, func() bool {
		d, ok := host.authority.Chain().Door(relayID)
		door = d
		return ok
	}, "the host's chain naming the relay's door")
	e, err := link.ParseEndpoint(door)
	if err != nil || e.Addr != router || !hub.Has(e.Name) {
		t.Fatalf("the relay's door is %q (%v); want a link at the router naming a door it carries", door, err)
	}
	join := e.Addr
	if e.TLS {
		join = "vifs://" + e.Addr
	}
	person, endPerson := driveBot(t, Config{Membership: Membership{JoinAddress: join, SessionName: e.Name}}, "default", nil)
	for _, a := range []*App{host, relay, person} {
		waitForCursors(t, a, 4)
	}
	if through := relayOf(person); through != relayID || person.membership.SessionTransport().PeerCount() != 1 {
		t.Fatalf("the person joined through participant %d holding %d links; want through the relay, on its one link",
			through, person.membership.SessionTransport().PeerCount())
	}
	waitForMotion(t, host, cursorOf(t, host, person.membership.LocalParticipant()), "the person's cursor on the host")
	endPerson()
	endRelay()
	if hub.Number(e.Name) != 0 {
		t.Fatal("the router kept the relay's door for a resume past its run")
	}
}

// TestAForkKeepsItsRoutedDoorForThePersonItRelayed: a relay that forks from a session
// pinned to its host keeps the door a router publishes for it, and the person it relayed
// comes back by the link they joined by, into their own place in the relay's session,
// where that link lets in nobody new.
func TestAForkKeepsItsRoutedDoorForThePersonItRelayed(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	router, hub := routerStandIn(t, "vif://")
	relay, _ := driveRun(t, "script", runConfig{Config: Config{Membership: Membership{JoinAddress: addr, RelayAddress: "vif://" + router}}}, "default", nil)
	rid := link.PeerID(relay.membership.LocalParticipant())
	var door string
	waitUntil(t, func() (ok bool) { door, ok = host.authority.Chain().Door(rid); return ok }, "the host's chain naming the relay's door")
	e, _ := link.ParseEndpoint(door)
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: e.Addr, SessionName: e.Name}}, "default", nil)
	for _, a := range []*App{host, relay, person} {
		waitForCursors(t, a, 4)
	}
	pid := link.PeerID(person.membership.LocalParticipant())
	for _, a := range []*App{relay, person} {
		a.World().RunSafe(func() { a.cfg.Mode = ModePlay }) // the mode whose loop takes a fork and a redial on
	}
	leave()
	waitUntil(t, relay.membership.Leaving, "the host's loss reaching the relay's loop")
	relay.membership.LeaveSession() // as Run's loop does
	var req *restartRequest
	waitUntil(t, func() bool { req = person.restart.Load(); return req != nil }, "the person admitted into its relay's session")
	defer req.Dialed.Abandon(errors.New("the test is over"))
	if offer := req.Dialed.Offer(); offer.Host != rid || offer.Assigned != pid || !hub.Has(e.Name) {
		t.Fatalf("the person was admitted as participant %d of host %d, its door still routed %t; want its own place, %d, in its relay's session, %d, by the link it joined by",
			offer.Assigned, offer.Host, hub.Has(e.Name), pid, rid)
	}
	newcomer := network.DebugConfig(link.RolePeer, "")
	newcomer.Keys, newcomer.SessionName = []network.Key{network.NewKey()}, e.Name
	pending, _, err := network.PreviewSession(e.Addr, newcomer)
	if pending != nil {
		pending.Close()
	}
	if network.RetryOf(err) != network.RetryNever {
		t.Fatalf("a newcomer by that link was answered %v; want it turned away for good", err)
	}
}

// TestAHostRoutesItsGameThroughTheRouter: :host naming a router, vif:// or vifs://,
// publishes the host's own door through it and binds none, a listing word needing one:
// the router names the link, shown with a page's, lists the game as its player asked in
// the lifetime's words, a person dialing the link joins it and the router hears its
// game change, its tick as it runs; a host that quits has left the listing by then.
func TestAHostRoutesItsGameThroughTheRouter(t *testing.T) {
	for _, scheme := range []string{"vif://", "vifs://"} {
		t.Run(strings.TrimSuffix(scheme, "://"), func(t *testing.T) { hostThroughRouter(t, scheme) })
	}
}

func hostThroughRouter(t *testing.T, scheme string) {
	// Not parallel: real sockets against wall-clock deadlines.
	router, hub := routerStandIn(t, scheme)
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	stop := tickInBackground(host)
	t.Cleanup(func() { stop(); host.Close() })
	if got := ex(host, "host 127.0.0.1:0 public"); !strings.Contains(got, "a listing is a router's") {
		t.Fatalf(":host listing a game no router routes reads %q", got)
	}
	ex(host, "host "+scheme+router+" public")
	door := routedLink(t, host)
	e, err := link.ParseEndpoint(door)
	if err != nil || e.Addr != router || !hub.Has(e.Name) || host.HostAddr() != scheme+router {
		t.Fatalf("the game's link is %q (%v), hosting %q; want a link at the router naming a door it carries",
			door, err, host.HostAddr())
	}
	if line := ex(host, "session"); !strings.Contains(line, door+" or "+standInWeb+e.Name+" from a browser (public)") {
		t.Fatalf(":session reads %q; want the game's links and listing", line)
	}
	waitUntil(t, listedAs(hub, e.Name, "waiting", 0), "the game listed as published")
	join := e.Addr
	if e.TLS {
		join = "vifs://" + e.Addr
	}
	guest, _ := mustSocketJoiner(t, join, fixtureSeed, BotWidth, BotHeight,
		func(c *Config) { c.Membership.SessionName = e.Name })
	t.Cleanup(tickInBackground(guest))
	waitForCursors(t, host, 2)
	waitUntil(t, listedAs(hub, e.Name, "occupied", 1), "the game listed with its guest")
	tick := hub.Games()[0].Game.Tick
	waitUntil(t, func() bool { games := hub.Games(); return len(games) == 1 && games[0].Game.Tick > tick },
		"the game's tick reported as it runs")
	stop()
	host.Close()
	if len(hub.Games()) != 0 || hub.Number(e.Name) != 0 {
		t.Fatal("the ended game is listed, or its name kept, past its host's run")
	}
}

// standInWeb is where routerStandIn says a page joins a door, its name appended.
const standInWeb = "wss://site.example/vif/ws/"

// routedLink is the link the router named for the game a routes there.
func routedLink(t *testing.T, a *App) (door string) {
	t.Helper()
	waitUntil(t, func() bool { door = a.membership.GameDoor(); return door != "" }, "the router naming the game's link")
	return door
}

// listedAs reports whether hub lists the game id as published with phase and guests.
func listedAs(hub *network.TunnelHub, id, phase string, guests int) func() bool {
	return func() bool {
		games := hub.Games()
		return len(games) == 1 && games[0].ID == id && games[0].Game.Phase == phase && games[0].Game.Guests == guests
	}
}

// TestARebuiltHostKeepsItsRoutedGamesLink: a scenario change keeps the link a routed
// game is shared by: the next run resumes the name its door held, listed as it was,
// the router keeping it meanwhile, and a guest joined at the link redials that link.
func TestARebuiltHostKeepsItsRoutedGamesLink(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	root := t.TempDir()
	writeScenario(t, root, "other", "A scenario this root holds.")
	line := runConfig{Config: Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Resources: resource.Options{Dir: root}}}
	host, err := NewHeadless(line.Config)
	if err != nil {
		t.Fatal(err)
	}
	tickUntilCursor(t, host)
	stop := tickInBackground(host)
	t.Cleanup(func() { stop(); host.Close() })
	router, hub := routerStandIn(t, "vif://")
	ex(host, "host vif://"+router+" public")
	e, _ := link.ParseEndpoint(routedLink(t, host))
	guest, _ := mustSocketJoiner(t, e.Addr, fixtureSeed, BotWidth, BotHeight,
		func(c *Config) { c.Membership.SessionName = e.Name })
	t.Cleanup(tickInBackground(guest))
	guest.World().RunSafe(func() { // what -join sets, and the loop a restart serves
		guest.cfg.Mode, guest.cfg.Membership.JoinAddress = ModePlay, e.Addr
	})
	waitForCursors(t, host, 2)

	host.World().RunSafe(func() { host.cfg.Mode = ModePlay }) // a scenario change serves Run's loop
	ex(host, "n other")
	changed := host.restart.Load()
	if changed == nil || changed.Routed.ID != e.Name || changed.Routed.Resume == "" || changed.Listing != ListingPublic {
		t.Fatalf("the scenario change asked for %+v; want the routed game's name and listing", changed)
	}
	if next, _ := line.restarted(changed); next.wiring.membership.Routed != changed.Routed ||
		next.Membership.Listing != ListingPublic || next.wiring.resumeHost != "vif://"+router {
		t.Fatalf("the next run hosts %q resuming %+v listed %q", next.wiring.resumeHost,
			next.wiring.membership.Routed, next.Membership.Listing)
	}
	waitUntil(t, func() bool { return guest.restart.Load() != nil }, "the guest told of the restart")
	if back := guest.restart.Load(); !back.Rejoin || back.Join != "" {
		t.Fatalf("the guest redials %+v; want the link it joined at", back)
	}
	stop()
	host.Close()
	waitUntil(t, func() bool {
		games := hub.Games()
		return len(games) == 1 && games[0].ID == e.Name && !games[0].Away.IsZero()
	}, "the game kept for the rebuilt run")
}

// TestARestartedHostResumesItsRoutedGamesLink: a routed game's door is kept beside the
// places, for its user alone, so a host whose run ended with no goodbye, a crash, and
// that starts again within the router's window publishes under the same name, the
// link the game was shared by; a game ended for good leaves no door kept.
func TestARestartedHostResumesItsRoutedGamesLink(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	router, hub := routerStandIn(t, "vif://")
	doors := paths.PlaceDir{Path: filepath.Join(t.TempDir(), paths.DoorsDirName)}
	host := func() (*App, func()) {
		a, err := NewHeadless(Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight,
			Resources: resource.Options{Embedded: true}, Membership: Membership{DoorStore: doors}})
		if err != nil {
			t.Fatal(err)
		}
		tickUntilCursor(t, a)
		stop := tickInBackground(a)
		t.Cleanup(func() { stop(); a.Close() })
		return a, func() { stop(); a.Close() }
	}
	first, crashed := host()
	ex(first, "host vif://"+router+" public")
	door := routedLink(t, first)
	e, _ := link.ParseEndpoint(door)
	var names []string // the link is named a moment before its door is kept
	waitUntil(t, func() bool { names, _ = doors.Names(); return len(names) != 0 }, "the routed game's door kept")
	info, err := os.Stat(filepath.Join(doors.Path, e.Name+".json"))
	if err != nil || info.Mode().Perm() != 0o600 || !slices.Equal(names, []string{e.Name}) {
		t.Fatalf("the routed game's door is kept as %v (%v); want %s alone, for its user alone", names, err, e.Name)
	}
	first.membership.CloseDoor(true) // the run's door goes without its goodbye, as a crash takes it
	waitUntil(t, func() bool { return !hub.Has(e.Name) }, "the door lost")
	crashed()

	second, ended := host()
	ex(second, "host vif://"+router+" public")
	if again := routedLink(t, second); again != door {
		t.Fatalf("the restarted host's game is at %q; want the link it was shared by, %q", again, door)
	}
	ended()
	if names, _ := doors.Names(); len(names) != 0 {
		t.Fatalf("a game ended for good left its door kept as %v", names)
	}
	if hub.Number(e.Name) != 0 {
		t.Fatal("the router kept the name of a game ended for good")
	}
}

// TestARelaysDoorSpendsNoBudgetOnTheDialsTheRouterPlaces: every dial the router
// places on a relay's door reaches the relay from the router's address and spends no
// budget there, the router having charged each dialer: more of them than an
// address's budget are each shown the session.
func TestARelaysDoorSpendsNoBudgetOnTheDialsTheRouterPlaces(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	router, _ := routerStandIn(t, "vif://")
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: "vif://" + router}}, "default", nil)
	var door string
	waitUntil(t, func() bool {
		d, ok := host.authority.Chain().Door(link.PeerID(relay.membership.LocalParticipant()))
		door = d
		return ok
	}, "the host's chain naming the relay's door")
	e, _ := link.ParseEndpoint(door)
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.Keys = e.Name, []network.Key{network.NewKey()}
	for i := range parameter.NetworkAdmitBurst + 1 {
		pending, _, err := network.PreviewSession(e.Addr, cfg)
		if err != nil {
			t.Fatalf("dial %d the router placed on the relay's door was refused: %v", i+1, err)
		}
		_ = pending.Close()
	}
}

// TestARoutedGameIsWatchedThroughItsDoor: a routed game reports the spectators its
// router may show it to, its host's ceiling, and a stream of its door runs a watch
// dial's handshake as it runs a join's, spending no budget, so a spectator watches
// through it; one whose door takes a passphrase the router cannot show reports none.
func TestARoutedGameIsWatchedThroughItsDoor(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	router, hub := routerStandIn(t, "vif://")
	routed := func(passphrase string) link.Endpoint {
		a := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
		tickUntilCursor(t, a)
		stop := tickInBackground(a)
		t.Cleanup(func() { stop(); a.Close() })
		ex(a, "host vif://"+router+" public"+passphrase)
		e, _ := link.ParseEndpoint(routedLink(t, a))
		return e
	}
	e := routed("")
	if game, _, _ := hub.Game(e.Name); game.Spectators != parameter.FeedAudience {
		t.Fatalf("the routed game reports %d spectator(s), want its host's ceiling, %d", game.Spectators, parameter.FeedAudience)
	}
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.Keys = e.Name, []network.Key{network.NewKey()}
	for i := range parameter.NetworkAdmitBurst + 1 {
		pending, _, err := network.WatchSession(e.Addr, cfg)
		if err != nil {
			t.Fatalf("watch dial %d through the routed game's door was refused: %v", i+1, err)
		}
		_ = pending.Close()
	}
	viewer, err := scriptedRun(Config{Mode: ModeHeadless, Width: 120, Height: 40,
		Membership: Membership{JoinAddress: e.Addr, SessionName: e.Name, Watch: true}}, socketWait)
	if err != nil {
		t.Fatalf("spectating the routed game through its door: %v", err)
	}
	viewer.Close()

	if game, _, _ := hub.Game(routed(" passphrase " + doorPhrase).Name); game.Spectators != 0 {
		t.Fatalf("a routed game behind a passphrase reports %d spectator(s), want none", game.Spectators)
	}
}

// TestAHostWhoseRoutedGameWasDroppedHostsAtNoDoor: a routed game its router's
// operator drops is refused for good, and its host says so and is routed no longer:
// with no other door it waits for nobody, its link reading idle and its session
// naming no link.
func TestAHostWhoseRoutedGameWasDroppedHostsAtNoDoor(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	router, hub := routerStandIn(t, "vif://")
	a := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, a)
	stop := tickInBackground(a)
	t.Cleanup(func() { stop(); a.Close() })
	ex(a, "host vif://"+router+" public")
	e, _ := link.ParseEndpoint(routedLink(t, a))
	state := func() string { return a.world.Resources.Status.Strings.Get("network.state").Load() }
	waitUntil(t, func() bool { return state() == "waiting" }, "the routed game waiting for joiners")
	if !strings.Contains(a.SessionSummary(), "routed at") {
		t.Fatalf("a routed game's session reads %q", a.SessionSummary())
	}

	if !hub.Drop(e.Name, "") {
		t.Fatal("the router held no door to drop")
	}
	waitUntil(t, func() bool {
		lines, _ := a.Context().ConsoleLines(nil)
		return slices.ContainsFunc(lines, func(l engine.ConsoleLine) bool {
			return strings.HasSuffix(l.Text, "refused: the site closed this game")
		})
	}, "the host saying its game was closed")
	waitUntil(t, func() bool { return state() == "idle" }, "the dropped host's link reading idle, not "+state())
	if s := a.SessionSummary(); strings.Contains(s, "routed at") {
		t.Fatalf("after its drop the host's session still reads %q", s)
	}
}

// TestARoutedGamesViewerIsToldItsHostClosedIt: a routed game's feed rides its door's
// control connection, so a run ends its feed before its door: a viewer through the
// door reads that the host closed the session, not a feed it lost and dials again.
func TestARoutedGamesViewerIsToldItsHostClosedIt(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	router, _ := routerStandIn(t, "vif://")
	a := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, a)
	stop := tickInBackground(a)
	ex(a, "host vif://"+router+" public")
	e, _ := link.ParseEndpoint(routedLink(t, a))
	viewer, err := scriptedRun(Config{Mode: ModeHeadless, Width: 120, Height: 40,
		Membership: Membership{JoinAddress: e.Addr, SessionName: e.Name, Watch: true}}, socketWait)
	if err != nil {
		t.Fatalf("spectating the routed game through its door: %v", err)
	}
	t.Cleanup(viewer.Close)
	viewer.World().RunSafe(func() { viewer.cfg.Mode = ModePlay }) // a replaced run is its loop's to serve
	stop()
	a.Close()
	tickUntil(t, viewer, "the viewer's run was never replaced", func() bool { return viewer.restart.Load() != nil })
	if req := viewer.restart.Load(); req.Rejoin || req.Notice != "The host closed the session; started a local game" {
		t.Fatalf("a routed game its host closed replaced its viewer's run with %+v", req.RestartAsk)
	}
}

// TestADoorBehindTheRouterTakesThePassphrase: a routed game's door and a relay's,
// published through a front door under TLS, bind the passphrase exchange to the leaf
// their tunnel is shown, which a dial over that TLS is shown too: each admits the
// session's phrase, the relay's authority seating the dial on proofs bound to it, and
// refuses another. A dial whose TLS a stranger ends shows it to neither.
func TestADoorBehindTheRouterTakesThePassphrase(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	router, _ := routerStandIn(t, "vifs://")
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	stop := tickInBackground(host)
	t.Cleanup(func() { stop(); host.Close() })
	ex(host, "host 127.0.0.1:0,vifs://"+router+" passphrase "+doorPhrase)
	game := routedLink(t, host)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr(),
		RelayAddress: "vifs://" + router, Passphrase: doorPhrase}}, "default", nil)
	var door string
	waitUntil(t, func() bool {
		d, ok := host.authority.Chain().Door(link.PeerID(relay.membership.LocalParticipant()))
		door = d
		return ok
	}, "the host's chain naming the relay's door")
	stranger := strangerBefore(t, router)
	wrong := &network.Refusal{Code: network.RefusalCredential}
	for name, at := range map[string]string{"the routed game's door": game, "the relay's door": door} {
		if err := previewWith(at, doorPhrase); err != nil {
			t.Errorf("%s refused the session's passphrase: %v", name, err)
		}
		if at == door {
			if id := seatWith(t, at, doorPhrase); id == 0 {
				t.Errorf("%s seated nobody", name)
			}
		}
		if err := previewWith(at, otherPhrase); !errors.Is(err, wrong) {
			t.Errorf("%s, another phrase: %v; want it refused", name, err)
		}
		if err := previewWith(strings.Replace(at, router, stranger, 1), doorPhrase); !errors.Is(err, wrong) {
			t.Errorf("%s through a stranger's TLS: %v; want the dial stopped", name, err)
		}
	}
}

// strangerBefore ends a dial's TLS under a leaf of its own and splices its bytes on
// to the front door at router under the router's TLS; it returns its address.
func strangerBefore(t *testing.T, router string) string {
	t.Helper()
	own, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", own)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				up, err := link.Dial("vifs://"+router, &network.DebugConfig(link.RolePeer, "").Config)
				if err != nil {
					return
				}
				defer up.Close()
				go func() { _, _ = io.Copy(up, conn) }()
				_, _ = io.Copy(conn, up)
			}()
		}
	}()
	return ln.Addr().String()
}

const doorPhrase, otherPhrase = "door-phrase-one", "other-phrase-two"

// ex runs one command as the command line does, in play as Run's loop serves it,
// and returns what the status line then reads.
func ex(a *App, line string) string {
	a.World().RunSafe(func() {
		was := a.cfg.Mode
		a.cfg.Mode = ModePlay
		mode.ExecuteCommand(a.Context(), line)
		a.cfg.Mode = was
	})
	return a.Context().GetStatusMessage()
}

// previewWith dials the link at as a newcomer showing phrase, and says how the door
// answered.
func previewWith(at, phrase string) error { return previewKept(at, phrase, nil) }

// previewKept is previewWith as a run keeping keys dials, which shows the phrase itself
// at a door it keeps none for.
func previewKept(at, phrase string, keys *auth.KeyCache) error {
	e, err := link.ParseEndpoint(at)
	if err != nil {
		return err
	}
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.Keys, cfg.Passphrase, cfg.PhraseKeys = e.Name, []network.Key{network.NewKey()}, phrase, keys
	pending, _, err := network.PreviewSession(e.Dialable(), cfg)
	if err == nil {
		_ = pending.Close()
	}
	return err
}

// seatWith joins the door at the link at showing phrase and returns the participant its
// seat assigned, which it gives back.
func seatWith(t *testing.T, at, phrase string) link.PeerID {
	t.Helper()
	e, err := link.ParseEndpoint(at)
	if err != nil {
		t.Fatal(err)
	}
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.Passphrase = e.Name, phrase
	pending, offer, err := network.DialSession(e.Dialable(), cfg)
	if err != nil {
		t.Fatalf("a seat at %s: %v", at, err)
	}
	_ = pending.Close()
	return offer.Assigned
}

// gatedHost is a run its player opened behind doorPhrase with :host, ticking.
func gatedHost(t *testing.T) *App {
	t.Helper()
	a := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, a)
	stop := tickInBackground(a)
	t.Cleanup(func() { stop(); a.Close() })
	exGated(t, a, "host 127.0.0.1:0 passphrase "+doorPhrase)
	return a
}

// exGated runs line, a :host of an address a passphrase gates, and waits for its door,
// which opens once its credential is derived.
func exGated(t *testing.T, a *App, line string) {
	t.Helper()
	ex(a, line)
	waitUntil(t, func() bool { return a.HostAddr() != "" }, "the door of :"+line)
}

// TestADoorTakesThePassphraseSetForIt: a door asks each dial for the phrase its
// run holds as the dial arrives. One opened after the run's bots, whose port was
// made and whose offers were written under the launch's phrase, takes the one
// :host set; one opened after leaving a gated session takes the run's own, not
// the session's it left, which the run keeps no keys to go back in by.
func TestADoorTakesThePassphraseSetForIt(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	wrong := &network.Refusal{Code: network.RefusalCredential}
	t.Run("after the run's bots", func(t *testing.T) {
		a, err := NewHeadless(Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight,
			Membership: Membership{Passphrase: doorPhrase}, Resources: resource.Options{Embedded: true}})
		if err != nil {
			t.Fatal(err)
		}
		tickUntilCursor(t, a)
		stop := tickInBackground(a)
		t.Cleanup(func() { stop(); a.Close() })
		a.World().RunSafe(func() { err = a.ctx.SessionCtl.AddBot("default") })
		if err != nil {
			t.Fatal(err)
		}
		waitForSeats(t, a, 1)
		exGated(t, a, "host 127.0.0.1:0 passphrase "+otherPhrase)
		if err := previewWith(a.HostAddr(), otherPhrase); err != nil {
			t.Fatalf("the door refused the passphrase :host set: %v", err)
		}
		if err := previewWith(a.HostAddr(), doorPhrase); !errors.Is(err, wrong) {
			t.Fatalf("the phrase the run launched with: %v; want it refused", err)
		}
	})
	t.Run("after leaving a gated session", func(t *testing.T) {
		host := gatedHost(t)
		guest, _ := mustSocketJoiner(t, host.HostAddr(), fixtureSeed, BotWidth, BotHeight,
			func(c *Config) { c.Membership.Passphrase = doorPhrase })
		guest.cfg.Membership.JoinAddress = host.HostAddr() // what -join sets; a headless run refuses it
		stop := tickInBackground(guest)
		t.Cleanup(stop)
		waitForCursors(t, host, 2) // both runs tick behind the test, which only reads them
		waitForCursors(t, guest, 2)
		leaveAs(t, guest)
		_, left := guest.membership.Passphrase()
		if err := previewKept(host.HostAddr(), otherPhrase, left); err != nil {
			t.Fatalf("the keys the guest's join derived: %v; want them admitted", err)
		}
		exGated(t, guest, "host 127.0.0.1:0 passphrase "+otherPhrase)
		phrase, keys := guest.membership.Passphrase()
		for name, keys := range map[string]*auth.KeyCache{"the phrase it left": left, "the one it set": keys} {
			if err := previewKept(host.HostAddr(), phrase, keys); !errors.Is(err, wrong) {
				t.Fatalf("the session it left, on the keys of %s: %v; want it refused", name, err)
			}
		}
		if err := previewWith(guest.HostAddr(), otherPhrase); err != nil {
			t.Fatalf("the door refused the passphrase :host set: %v", err)
		}
		if err := previewWith(guest.HostAddr(), doorPhrase); !errors.Is(err, wrong) {
			t.Fatalf("the phrase of the session it left: %v; want it refused", err)
		}
	})
}

// TestPassphraseOffOpensTheDoorsAPhraseGated: :host's passphrase off opens the door it
// names to a bare key, and the next this run opens with no word of a phrase, whichever
// way the gate came: a phrase its bots were seated under, one it joined a session with,
// which its dials then show no more and keep no keys of, or the verifier a rebuilt run
// carried, on its bots' session or yet on none.
func TestPassphraseOffOpensTheDoorsAPhraseGated(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	carried, err := network.NewPassphraseDoor(doorPhrase)
	if err != nil {
		t.Fatal(err)
	}
	defer carried.Close()
	run := func(phrase string, door *network.DoorVerifier, bots int) *App {
		cfg := runConfig{Config: Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: BotWidth, Height: BotHeight,
			Membership: Membership{Passphrase: phrase}, Resources: resource.Options{Embedded: true}}}
		cfg.wiring.membership.Door = door
		a, err := newDriven(cfg)
		if err != nil {
			t.Fatal(err)
		}
		tickUntilCursor(t, a)
		stop := tickInBackground(a)
		t.Cleanup(func() { stop(); a.Close() })
		if bots > 0 {
			ex(a, "bot add")
			waitForSeats(t, a, bots)
		}
		return a
	}
	host := gatedHost(t)
	joined, _ := mustSocketJoiner(t, host.HostAddr(), fixtureSeed, BotWidth, BotHeight,
		func(c *Config) { c.Membership.Passphrase = doorPhrase })
	joined.cfg.Membership.JoinAddress = host.HostAddr() // what -join sets; a headless run refuses it
	t.Cleanup(tickInBackground(joined))
	waitForCursors(t, host, 2)
	waitForCursors(t, joined, 2)
	leaveAs(t, joined)
	_, keys := joined.membership.Passphrase()

	for came, a := range map[string]*App{
		"a phrase its bots were seated under": run(doorPhrase, nil, 1), "the phrase it joined with": joined,
		"a verifier carried": run("", carried.Verifier(), 0), "a verifier its bots' session took": run("", carried.Verifier(), 1),
	} {
		for _, line := range []string{"host 127.0.0.1:0 passphrase off", "host 127.0.0.1:0"} {
			said := ex(a, line)
			if err := previewWith(a.HostAddr(), ""); err != nil {
				t.Fatalf("%s: a dial with no passphrase after :%s, %q: %v; want it admitted", came, line, said, err)
			}
			if phrase, _ := a.membership.Passphrase(); phrase != "" {
				t.Fatalf("%s: after :%s the run shows its dials' doors %q", came, line, phrase)
			}
			waitForSeats(t, a, len(a.ctx.SessionCtl.Bots())) // a bot's join reads the mode askLeave sets
			leaveAs(t, a)
		}
	}
	if err := previewKept(host.HostAddr(), otherPhrase, keys); !errors.Is(err, &network.Refusal{Code: network.RefusalCredential}) {
		t.Fatalf("a dial on the keys of the phrase taken off: %v; want it refused", err)
	}
}

// TestARefusedCommandSetsNoPassphrase: a :join or :host a hosting run refuses, for
// the reason its menu row gives, leaves the phrase :session shows and its door
// takes as they were.
func TestARefusedCommandSetsNoPassphrase(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	a := gatedHost(t)
	for _, c := range []struct{ line, want string }{
		{"join 127.0.0.1:1 " + otherPhrase, "Join: this run is already in a session"},
		{"host 127.0.0.1:0 passphrase " + otherPhrase, "Host: this run is already hosting"},
		{"host 127.0.0.1:0 passphrase off", "Host: this run is already hosting"},
	} {
		if got := ex(a, c.line); got != c.want {
			t.Fatalf(":%s reads %q; want %q", c.line, got, c.want)
		}
	}
	if line := ex(a, "session"); !strings.Contains(line, "(passphrase "+doorPhrase+")") {
		t.Fatalf(":session reads %q; want the passphrase the door opened with", line)
	}
	if err := previewWith(a.HostAddr(), doorPhrase); err != nil {
		t.Fatalf("the door after the refused commands: %v; want its passphrase admitted", err)
	}
}

// TestAGatedDoorOpensOnceItsCredentialStands: :host behind a passphrase takes its
// address and returns with nobody hosting there yet, and a command that would change
// the session or the phrase is refused until its door opens, which takes that phrase
// and no bare key. The player is told both, and by a later :host naming no phrase where
// it hosts, not the phrase again.
func TestAGatedDoorOpensOnceItsCredentialStands(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	root := t.TempDir()
	writeScenario(t, root, "other", "A scenario this root holds.")
	a, err := NewHeadless(Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Resources: resource.Options{Dir: root}})
	if err != nil {
		t.Fatal(err)
	}
	tickUntilCursor(t, a)
	stop := tickInBackground(a)
	t.Cleanup(func() { stop(); a.Close() })
	at := freeAddress(t)
	const opening = "this run's doors are being opened; try again in a moment"
	a.World().RunSafe(func() { // the one hold a door cannot open in
		a.cfg.Mode = ModePlay
		say := func(line string) string {
			mode.ExecuteCommand(a.Context(), line)
			return a.Context().GetStatusMessage()
		}
		if got := say("host " + at + " passphrase " + doorPhrase); got != "Opening this run's doors..." || a.HostAddr() != "" {
			t.Errorf(":host reads %q and answers at %q; want its door on its way", got, a.HostAddr())
		}
		for line, said := range map[string]string{
			"host 127.0.0.1:0": "Host: ", "host 127.0.0.1:0 passphrase " + otherPhrase: "Host: ",
			"join 127.0.0.1:1 " + otherPhrase: "Join: ", "n other": "",
		} {
			if got := say(line); !strings.EqualFold(got, said+opening) {
				t.Errorf(":%s before the door opened reads %q; want it refused", line, got)
			}
		}
		if err := a.ctx.SessionCtl.SetPassphrase(otherPhrase); err == nil {
			t.Error("a passphrase was set while the door of another was on its way")
		}
		a.cfg.Mode = ModeHeadless
	})
	waitUntil(t, func() bool {
		return a.Context().GetStatusMessage() == "Doors take the passphrase "+doorPhrase+"; :session shows it"
	}, "the player told the door opened")
	if got := a.HostAddr(); got != at {
		t.Fatalf("the run hosts at %q; want %q", got, at)
	}
	if err := previewWith(at, doorPhrase); err != nil {
		t.Fatalf("the door refused its passphrase: %v", err)
	}
	if err := previewWith(at, ""); !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
		t.Fatalf("a dial with no passphrase: %v; want it asked for one", err)
	}
	leaveAs(t, a)
	exGated(t, a, "host 127.0.0.1:0")
	time.Sleep(50 * time.Millisecond) // [wall] a line said behind the door's is out by now
	if got := a.Context().GetStatusMessage(); got != "Hosting on "+a.HostAddr() {
		t.Fatalf(":host with no word of the phrase its run holds reads %q; want where it hosts", got)
	}
}

// TestAPhraseIsShownOnceItsDoorsOpen: a phrase a :host set and opened no door behind is
// shown by the next one that opens any, though the run's bots had it derived meanwhile.
func TestAPhraseIsShownOnceItsDoorsOpen(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	a, err := NewHeadless(Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Resources: resource.Options{Embedded: true}})
	if err != nil {
		t.Fatal(err)
	}
	tickUntilCursor(t, a)
	stop := tickInBackground(a)
	t.Cleanup(func() { stop(); a.Close() })
	if said := ex(a, "host "+busy.Addr().String()+" passphrase "+doorPhrase); !strings.HasPrefix(said, "Host 127.0.0.1:") {
		t.Fatalf(":host at an address in use reads %q; want it refused", said)
	}
	ex(a, "bot add")
	waitForSeats(t, a, 1)
	exGated(t, a, "host 127.0.0.1:0")
	waitUntil(t, func() bool {
		return a.Context().GetStatusMessage() == "Doors take the passphrase "+doorPhrase+"; :session shows it"
	}, "the player shown the phrase its doors take")
}

// TestARestartKeepsThePassphraseItsPlayerTyped: the phrase :host set is the next
// run's too, so a door a scenario change reopens takes it, and the one :join was
// given is the joined run's, which each door of its session must prove, with the keys
// its dial derived; the run it falls back to, and a later :join given another, show
// their own and none of those keys.
func TestARestartKeepsThePassphraseItsPlayerTyped(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	root := t.TempDir()
	writeScenario(t, root, "other", "A scenario this root holds.")
	line := runConfig{Config: Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Resources: resource.Options{Dir: root},
		Membership: Membership{Passphrase: otherPhrase}}}
	host, err := NewHeadless(line.Config)
	if err != nil {
		t.Fatal(err)
	}
	tickUntilCursor(t, host)
	stop := tickInBackground(host)
	t.Cleanup(func() { stop(); host.Close() })
	exGated(t, host, "host 127.0.0.1:0 passphrase "+doorPhrase)

	guest, err := NewHeadless(line.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guest.Close)
	tickUntilCursor(t, guest)
	guest.World().RunSafe(func() { guest.cfg.Mode = ModePlay }) // :join serves Run's loop
	ex(guest, "join "+host.HostAddr()+" "+doorPhrase)
	waitUntil(t, func() bool { return guest.restart.Load() != nil }, "the join admitted; status "+guest.Context().GetStatusMessage())
	joined := guest.restart.Load()
	defer joined.Dialed.Abandon(errors.New("the test is over"))
	next, solo := line.restarted(joined)
	again, _ := next.restarted(&restartRequest{RestartAsk: membership.RestartAsk{Rejoin: true},
		Passphrase: next.Membership.Passphrase, PhraseKeys: next.Membership.PhraseKeys})
	guest.Close()
	for name, run := range map[string]Membership{"the run that joined": next.Membership, "its rejoin": again.Membership} {
		if run.Passphrase != doorPhrase || !run.PassphraseForJoin {
			t.Fatalf("%s shows %q, its session's doors to prove it %t; want the phrase its player typed, proved", name, run.Passphrase, run.PassphraseForJoin)
		}
		if err := previewKept(host.HostAddr(), otherPhrase, run.PhraseKeys); err != nil {
			t.Fatalf("%s dials on the keys its join derived: %v; want them admitted", name, err)
		}
	}
	other, err := membership.Joining(next.Membership, host.HostAddr(), otherPhrase)
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]Membership{"the run that join falls back to": solo.Membership, "a :join given another phrase": other} {
		if err := previewKept(host.HostAddr(), run.Passphrase, run.PhraseKeys); run.Passphrase != otherPhrase ||
			!errors.Is(err, &network.Refusal{Code: network.RefusalCredential}) {
			t.Fatalf("%s shows %q: %v; want its own phrase, refused", name, run.Passphrase, err)
		}
	}

	host.World().RunSafe(func() { host.cfg.Mode = ModePlay }) // a scenario change serves Run's loop
	ex(host, "n other")
	changed := host.restart.Load()
	if changed == nil || changed.Host == "" {
		t.Fatalf("the scenario change asked for %+v; want a run that reopens the door", changed)
	}
	if next, _ := line.restarted(changed); next.Membership.Passphrase != doorPhrase {
		t.Fatalf("the reopened door takes %q; want the phrase :host set", next.Membership.Passphrase)
	}
}

// TestAPhrasesKeysAreForgottenByTheLastToHoldThem: the keys a run's dials derived of its
// phrase go on to the run built next under it, a dial of that run's that fails and is
// made again included, a launch's too, and are forgotten by a run nobody replaces and by
// a join that fails for good.
func TestAPhrasesKeysAreForgottenByTheLastToHoldThem(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := gatedHost(t)
	joined := func() (*App, *auth.KeyCache) {
		run, _ := mustSocketJoiner(t, host.HostAddr(), fixtureSeed, BotWidth, BotHeight,
			func(c *Config) { c.Membership.Passphrase = doorPhrase })
		_, keys := run.membership.Passphrase()
		return run, keys
	}
	kept := func(what string, keys *auth.KeyCache, want bool) {
		t.Helper()
		if err := previewKept(host.HostAddr(), otherPhrase, keys); (err == nil) != want {
			t.Fatalf("%s: a dial on the keys the join derived ended %v; want them kept %t", what, err, want)
		}
	}
	over, keys := joined()
	kept("a run in play", keys, true)
	over.Close()
	kept("a run nobody replaced", keys, false)

	for what, replace := range map[string]func(*App) (*restartRequest, error){
		"a run its session replaced": func(a *App) (*restartRequest, error) {
			a.replaceWith(&restartRequest{RestartAsk: membership.RestartAsk{Rejoin: true}})
			return a.restart.Load(), nil
		},
		"a join of its session's new game": func(a *App) (*restartRequest, error) {
			return a.joinAnew(membership.ErrSessionMoved, JoinPlace{})
		},
	} {
		replaced, derived := joined()
		ask, err := replace(replaced)
		if err != nil || ask == nil || ask.Passphrase != doorPhrase {
			t.Fatalf("%s is followed by %+v, %v; want its phrase taken up", what, ask, err)
		}
		replaced.Close()
		if keys = ask.PhraseKeys; keys != derived {
			t.Fatalf("%s hands on %p of the keys %p", what, keys, derived)
		}
		kept(what, keys, true)
	}

	next := joinerConfig(host.HostAddr(), false)
	next.Membership.Passphrase, next.Membership.PhraseKeys = doorPhrase, keys
	next.Membership.JoinPlace = JoinPlace{Named: true, Slot: 7}
	if _, err := newSessionApp(next); !errors.Is(err, membership.ErrPlaceGone) {
		t.Fatalf("a seat asking for a place that waits nowhere: %v", err)
	}
	kept("a dial that is made again", keys, true)
	launched := next
	launched.Membership.PhraseKeys = nil // as a command line leaves it, its first dial refused that place
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	again, err := openRun(launched, true)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	runtime.ReadMemStats(&after)
	if n := after.NumForcedGC - before.NumForcedGC; n != 1 { // one a derivation (finishPassphrase)
		t.Fatalf("a launch's two dials derived its phrase's keys %d times, want once", n)
	}
	next.Membership.JoinAddress = freeAddress(t)
	if _, err := openRun(next, false); err == nil {
		t.Fatal("a join of nobody's address opened a run")
	}
	kept("a join that failed for good", keys, false)
}

// TestADoorReopenedWithoutItsPhraseKeepsItsGate: a scenario change carries the
// verifier its door took, so a run that holds no phrase for the session, one that
// took it over, reopens a door that takes the session's passphrase and no bare key.
func TestADoorReopenedWithoutItsPhraseKeepsItsGate(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	root := t.TempDir()
	writeScenario(t, root, "other", "A scenario this root holds.")
	line := runConfig{Config: Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: 80, Height: 24, Resources: resource.Options{Dir: root}}}
	a, err := NewHeadless(line.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	tickUntilCursor(t, a)
	exGated(t, a, "host 127.0.0.1:0 passphrase "+doorPhrase)
	a.World().RunSafe(func() { a.cfg.Mode = ModePlay }) // a scenario change serves Run's loop
	ex(a, "n other")
	req := a.restart.Load()
	if req == nil || req.Door == nil {
		t.Fatalf("the scenario change asked for %+v; want the door's verifier carried", req)
	}
	next, _ := line.restarted(req)
	next.Membership.Passphrase = "" // as a run whose player never typed the phrase is rebuilt
	b, err := newDriven(next)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	tickUntilCursor(t, b)
	if err := b.BeginHosting(next.wiring.resumeHost); err != nil {
		t.Fatal(err)
	}
	if err := previewWith(b.HostAddr(), doorPhrase); err != nil {
		t.Fatalf("the reopened door refused the session's passphrase: %v", err)
	}
	if err := previewWith(b.HostAddr(), ""); !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
		t.Fatalf("a dial with no passphrase at the reopened door: %v; want it asked for one", err)
	}
}

// TestASessionKeepsTheGateItWasOpenedWith: a run that holds a phrase of its own serves, in
// a session it joined, what that session was opened with: at its -relay door, at its doors
// once the session is its to host and at the one a scenario change has it reopen, as a
// relay the host before it seated does. Its phrase gates the next session it opens.
func TestASessionKeepsTheGateItWasOpenedWith(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	for _, row := range []struct {
		name, phrase string // the session's, "" where it was opened with none
		takes        bool   // the run takes the session over
	}{
		{"it relays in an open session", "", false},
		{"it takes an open session over", "", true},
		{"it takes over a session another phrase gates", doorPhrase, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			writeScenario(t, root, "other", "A scenario this root holds.")
			host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
			tickUntilCursor(t, host)
			stopTicks := tickInBackground(host)
			stop := sync.OnceFunc(func() { stopTicks(); host.Close() })
			t.Cleanup(stop)
			opens := "host 127.0.0.1:0 migrate"
			if row.phrase != "" {
				opens += " passphrase " + row.phrase
			}
			exGated(t, host, opens)
			relays := func(seated int) (run *App, door string, stop func()) {
				door = freeAddress(t)
				run, _ = mustSocketJoiner(t, host.HostAddr(), fixtureSeed, BotWidth, BotHeight, func(c *Config) {
					c.Membership.RelayAddress, c.Membership.Passphrase = door, cmp.Or(row.phrase, otherPhrase)
					c.Play, c.Resources = takingOver(), resource.Options{Dir: root}
				})
				stop = tickInBackground(run)
				t.Cleanup(stop)
				waitListening(t, door)
				waitUntil(t, func() bool { return len(run.authority.Chain()) == seated }, "the guest named to succeed its host")
				return run, door, stop
			}
			run, runDoor, stopRun := relays(1)
			other, otherDoor, _ := relays(2)
			run.World().RunSafe(func() { run.cfg.Membership.GivePhrase(otherPhrase) }) // as one its pass brings back holds
			doors := []string{runDoor, otherDoor}
			if row.takes {
				id := link.PeerID(run.membership.LocalParticipant())
				waitUntil(t, func() bool { return portOf(t, other).Connected(uint32(id)) }, "the survivors' own link")
				stop()
				for _, a := range []*App{run, other} {
					waitUntil(t, func() bool { return a.authority.Holder() == id && !a.authority.Migrating() }, "the session taken over")
				}
				doors = append(doors, portOf(t, run).ListenAddr())
			}
			takes := func(door string) {
				t.Helper()
				if id := seatWith(t, door, row.phrase); id == 0 {
					t.Errorf("a newcomer showing the session's phrase %q was given no place", row.phrase)
				}
				if err := previewWith(door, otherPhrase); row.phrase != "" && !errors.Is(err, &network.Refusal{Code: network.RefusalCredential}) {
					t.Errorf("a newcomer showing the run's own phrase was answered %v; want it refused", err)
				}
			}
			for _, door := range doors {
				takes(door)
			}
			if line := run.SessionSummary(); strings.Contains(line, "passphrase") {
				t.Errorf(":session reads %q; want no phrase the session does not take", line)
			}

			if row.takes {
				ex(run, "n other")
				req := run.restart.Load()
				if req == nil || req.Host == "" {
					t.Fatalf("the scenario change asked for %+v; want a run that reopens the session", req)
				}
				stopRun()
				next, _ := run.cfg.restarted(req)
				run.Close()
				next.Mode = ModeHeadless // driven here, as every run in this test is
				reopened, err := newDriven(next)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(reopened.Close)
				tickUntilCursor(t, reopened)
				t.Cleanup(tickInBackground(reopened))
				if err := reopened.BeginHosting(next.wiring.resumeHost); err != nil {
					t.Fatal(err)
				}
				run = reopened
				takes(run.HostAddr())
			}

			leaveAs(t, run)
			exGated(t, run, "host 127.0.0.1:0")
			if err := previewWith(run.HostAddr(), ""); !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
				t.Errorf("a dial with no phrase at the next session the run opened: %v; want it asked for one", err)
			}
			if err := previewWith(run.HostAddr(), otherPhrase); err != nil {
				t.Errorf("the next session the run opened refused the run's own phrase: %v", err)
			}
		})
	}
}

// TestASessionNotReopenedGatesNoOther: a rebuilt run that cannot have the door of the
// session it was to reopen leaves that session's gate with it, and its own phrase gates
// the one its player opens next.
func TestASessionNotReopenedGatesNoOther(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	cfg := runConfig{Config: Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Resources: resource.Options{Embedded: true}}}
	next, _ := cfg.restarted(&restartRequest{RestartAsk: membership.RestartAsk{Host: busy.Addr().String(), KeepsGate: true}, Passphrase: otherPhrase})
	a, err := newDriven(next)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	tickUntilCursor(t, a)
	defer tickInBackground(a)()
	if err := a.BeginHosting(next.wiring.resumeHost); err == nil {
		t.Fatal("a door opened at an address in use")
	}
	exGated(t, a, "host 127.0.0.1:0")
	if err := previewWith(a.HostAddr(), ""); !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
		t.Fatalf("a dial with no phrase at the session opened next: %v; want it asked for one", err)
	}
}

// TestAScenarioChangeDerivesNoCredential: a run whose session has yet to ask its phrase
// at a door is rebuilt with the phrase alone, since the command runs under the world
// lock: what no door took, the next run's derives as it opens.
func TestAScenarioChangeDerivesNoCredential(t *testing.T) {
	// Not parallel: a real socket against wall-clock deadlines.
	root := t.TempDir()
	writeScenario(t, root, "other", "A scenario this root holds.")
	a, err := NewHeadless(Config{Seed: fixtureSeed, Width: 80, Height: 24, Resources: resource.Options{Dir: root}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	tickUntilCursor(t, a)
	exGated(t, a, "host 127.0.0.1:0 passphrase "+doorPhrase)
	leaveAs(t, a)                                       // into a session of its own with no door
	a.World().RunSafe(func() { a.cfg.Mode = ModePlay }) // a scenario change serves Run's loop
	said := ex(a, "n other")
	if req := a.restart.Load(); req == nil || req.Passphrase != doorPhrase || req.Door != nil {
		t.Fatalf("the scenario change, %q, asked for %+v; want the phrase carried and no credential", said, req)
	}
}

// TestBotsAreSeatedInAGatedSession: a run's bots take their seats over a stream
// of its own, which is no door and asks them no passphrase: the host's, and a
// guest's through the guest.
func TestBotsAreSeatedInAGatedSession(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"},
		Passphrase: doorPhrase}}, "default", nil)
	waitForCursors(t, host, 2)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, Bots: []string{"default"},
		Passphrase: doorPhrase}}, "default", nil)
	waitForCursors(t, host, 4)
	waitForCursors(t, guest, 4)
}

// TestAReturningUsersNextRunIsSeatedBesideTheFirst: a pass gives its holder a new place
// once its Wraith is gone, and the keeper forgets the old place with it, so another run
// of that user, given the passphrase, shows no pass whose holder plays already.
func TestAReturningUsersNextRunIsSeatedBesideTheFirst(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHosting(t, Membership{Passphrase: doorPhrase})
	user := &keptPlaces{}
	join := func(what string) (*App, *keptPlaces) {
		t.Helper()
		process := user.process()
		stop := tickInBackground(host)
		defer stop()
		run, err := scriptedRun(Config{Mode: ModeHeadless, Width: 120, Height: 40,
			Membership: Membership{JoinAddress: host.HostAddr(), PlaceStore: process, Passphrase: doorPhrase}}, socketWait)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Cleanup(run.Close)
		arrival(t, host, run)
		return run, process
	}
	left, process := join("the user's first run")
	slot := left.membership.LocalSlot()
	left.Close()
	process.end()
	waitUntil(t, func() bool { host.Tick(1); return wraithIn(host, slot) }, "the run that left waiting as a Wraith")
	host.Tick(int(parameter.WraithTimeout/parameter.GameUpdateInterval) + 1)
	waitUntil(t, func() bool { host.Tick(1); return !cursorIn(host, slot) }, "its Wraith gone")
	join("a run that comes back past the wait, on the pass")
	join("another beside it")
}

// TestARunsDoorRecordsADialItRefusedOnceAsItsOwn: a dial a run's door turns away is
// one record under admit, written through that run's own handle and so tagged as
// its, in a lobby too, whose wait shows the refusal and writes nothing more.
func TestARunsDoorRecordsADialItRefusedOnceAsItsOwn(t *testing.T) {
	// Not parallel: it runs the process's one log sink.
	vlog.Configure(vlog.Config{Dir: t.TempDir(), Level: "info"})
	path, err := vlog.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlog.Shutdown(time.Second); vlog.Configure(vlog.Config{}) })
	a, addr, _ := lobbyRun(t, runConfig{Config: Config{Mode: ModeHeadless, Membership: Membership{Participants: 2},
		Width: 120, Height: 40, Resources: resource.Options{Embedded: true}, Seed: fixtureSeed},
		wiring: wiring{log: vlog.NewLog("door")}})

	stranger, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	if _, err := stranger.Write([]byte{0xff}); err != nil { // no dial a door takes opens with it
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return strings.Contains(a.Context().GetStatusMessage(), "A join failed") },
		"the lobby showing the dial its door refused")
	vlog.Shutdown(time.Second)

	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []string
	for _, line := range strings.Split(string(text), "\n") {
		if strings.Contains(line, stranger.LocalAddr().String()) {
			records = append(records, line)
		}
	}
	if len(records) != 1 || !strings.Contains(records[0], `"sub":"admit"`) || !strings.Contains(records[0], `"instance":"door"`) {
		t.Fatalf("the refused dial was recorded as %q, want one admit record of the run's own", records)
	}
}

// TestAPortsReportIsSaidAsWhatItIs: the status line of a run that takes joins tells a
// dial its door refused from one it lost, and both from a link it closed for what that
// sent, which was no join.
func TestAPortsReportIsSaidAsWhatItIs(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		"Refused a join: session is full": &network.Refusal{Code: network.RefusalFull, Reason: "session is full"},
		"A join failed: EOF":              io.EOF,
		"Link closed: participant 2 sent more than this run takes in at once": fmt.Errorf("participant 2 %w", link.ErrPastShare),
	} {
		a := &App{ctx: engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, engine.NewManualClock())}
		a.showDoorError(err)
		if got := a.ctx.GetStatusMessage(); got != want {
			t.Errorf("a port reporting %q is said as %q, want %q", err, got, want)
		}
	}
}
