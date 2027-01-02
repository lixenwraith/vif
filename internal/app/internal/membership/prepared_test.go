package membership

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// TestASeatTakesOnlyTheGameItsWorldWasBuiltOn: a press seats its run in the game its
// world was built on, at whatever tick that game has reached: the seed, the session
// counter and the scenario its anchor named, reached through the same relay, under
// the same authority. Any one of them moved, or an anchor that does not read, is another
// game, which a retry builds a world for.
func TestASeatTakesOnlyTheGameItsWorldWasBuiltOn(t *testing.T) {
	t.Parallel()
	named := event.JournalAnchor{Seed: 0x3036, Session: 2, ScenarioDigest: "sha256:0a0a", Tick: 40}
	built := network.SessionOffer{Relay: 3, Anchor: event.JoinAnchor{Anchor: named}.Encode()}
	m := &Membership{sessionOffer: built}
	anchor := func(move func(*event.JournalAnchor)) func(*network.SessionOffer) {
		an := named
		move(&an)
		return func(o *network.SessionOffer) { o.Anchor = event.JoinAnchor{Anchor: an}.Encode() }
	}
	for _, tt := range []struct {
		name  string
		moved func(*network.SessionOffer)
		same  bool
	}{
		{"the game further on", anchor(func(an *event.JournalAnchor) { an.Tick += 100 }), true},
		{"another seed", anchor(func(an *event.JournalAnchor) { an.Seed++ }), false},
		{"the session's next game", anchor(func(an *event.JournalAnchor) { an.Session++ }), false},
		{"another scenario", anchor(func(an *event.JournalAnchor) { an.ScenarioDigest = "sha256:0b0b" }), false},
		{"an anchor that does not read", func(o *network.SessionOffer) { o.Anchor = json.RawMessage(`{"Anchor":[]}`) }, false},
		{"reached at the host", func(o *network.SessionOffer) { o.Relay = 0 }, false},
		{"its authority pinned", func(o *network.SessionOffer) { o.FixedAuthority = true }, false},
	} {
		o := built
		tt.moved(&o)
		if got := m.preparedFor(o); got != tt.same {
			t.Errorf("%s: prepared for it %t, want %t", tt.name, got, tt.same)
		}
	}
}

// TestAJoinsStartScreenSaysWhatItJoins: a join's start screen names its session's
// scenario, the embedded one by the name it is shown under, and how many play it, of
// the ceiling its host set where it set one, with where the scenario came from
// under that; a run that holds no dial says nothing.
func TestAJoinsStartScreenSaysWhatItJoins(t *testing.T) {
	t.Parallel()
	offer := func(scenario string, players int, slots ...uint8) network.SessionOffer {
		o := network.SessionOffer{Players: players, Anchor: event.JoinAnchor{Anchor: event.JournalAnchor{ScenarioID: scenario}}.Encode()}
		for _, slot := range slots {
			o.Roster = append(o.Roster, network.RosterEntry{Slot: slot})
		}
		return o
	}
	const came = "Scenario duel came from the host: 3 files, 1.0 kB"
	for _, tt := range []struct {
		name  string
		offer network.SessionOffer
		came  string
		want  []string
	}{
		{"a dedicated host alone", offer(resource.EmbeddedLabel, 0, parameter.NoPlayerSlot), "", []string{"fighter · no one playing yet"}},
		{"two players, the scenario served", offer("duel", 0, 0, 1), came, []string{"duel · 2 playing", came}},
		{"a player under a ceiling", offer("duel", 4, 0), "", []string{"duel · 1 of 4 playing"}},
		{"a name that does not print whole", offer("du\x1b[2Jel", 0), "", []string{"du[2Jel · no one playing yet"}},
		{"a name of which nothing prints", offer("\x1b\x07", 0), "", nil},
	} {
		m := &Membership{sessionOffer: tt.offer, joinCame: tt.came, pendingJoin: &network.PendingJoin{}}
		if got := m.JoinSteps(); !slices.Equal(got, tt.want) {
			t.Errorf("%s: the start screen says %q, want %q", tt.name, got, tt.want)
		}
	}
	if got := (&Membership{sessionOffer: offer("duel", 0, 0)}).JoinSteps(); got != nil {
		t.Errorf("a run holding no dial says %q", got)
	}
}

// TestAPeersDigestIsQuotedInWhatPrints: a digest a message names is twelve bytes at
// most of what a peer sent as one, none of them a control, and nothing for none.
func TestAPeersDigestIsQuotedInWhatPrints(t *testing.T) {
	for sent, want := range map[string]string{
		"532578da149fa54b8775": "532578da149f", "\x1b[2J\aabcdefghijkl": "[2Jabcdefghi", "": "nothing", "\x1b": "nothing",
	} {
		if got := shortDigest(sent); got != want {
			t.Errorf("the digest %q is quoted as %q, want %q", sent, got, want)
		}
	}
}

// TestAJoinTakesItsScenarioFromTheDownloadsBeforeAskingTheHost: a join whose roots
// lack the session's bytes and whose downloads hold them plays that copy under the
// session's name without asking the host, which the nil handshake here would show.
func TestAJoinTakesItsScenarioFromTheDownloadsBeforeAskingTheHost(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	sc, err := resource.ReadScenario("duel", fstest.MapFS{
		paths.ScenarioFile: {Data: []byte("[regions.main]\nfile = \"main.toml\"\n")},
		"main.toml":        {Data: []byte("[states.MainStart]\nparent = \"Root\"\n")},
	}, paths.ScenarioFile)
	if err != nil {
		t.Fatal(err)
	}
	downloads := filepath.Join(t.TempDir(), "downloads")
	if _, err := resource.SaveDownload(downloads, sc); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Resources: resource.Options{Dir: t.TempDir(), Scenario: "duel", Downloads: downloads}}
	offer := network.SessionOffer{Anchor: event.JoinAnchor{Anchor: event.JournalAnchor{
		ScenarioID: "duel", ScenarioDigest: sc.Digest()}}.Encode()}
	if got, err := ResolveJoinScenario(vlog.Default(), &cfg, nil, offer); err != nil || got != (JoinScenario{Came: "Scenario duel found in your downloads"}) {
		t.Fatalf("resolve = %+v, %v", got, err)
	}
	if got := cfg.Resources.Provided; got == nil || got.Digest() != sc.Digest() || got.Name != "duel" {
		t.Fatalf("the join holds %+v; want the downloads' copy, named duel", got)
	}
}

// TestAJoinPinsItsDoorByTheSiteItNamesAlone: a :join naming a site dials the door it is
// handed under the fingerprint that came with it, beside what -ca names, and asks for a
// next run that holds the same pin; by a link both hold none, whatever pin the session
// the run was in had for that door. A fingerprint of another form refuses the join.
func TestAJoinPinsItsDoorByTheSiteItNamesAlone(t *testing.T) {
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := network.DebugConfig(link.RoleHost, "wss://127.0.0.1:0")
	cfg.TLS = served
	cfg.AcceptSession = network.HostAcceptor(network.Coordinator{Name: "7f3c1a",
		Preview: func(network.Admission) (network.SessionOffer, error) {
			return network.SessionOffer{Host: 1, Term: network.FirstTerm, Identity: buildIdentity()}, nil
		}}, 5*time.Second)
	door := link.NewSocketPort(&cfg.Config)
	defer door.Close()
	if err := door.Start(); err != nil {
		t.Fatal(err)
	}
	at := door.Addr().String() + "/7f3c1a"
	var fingerprint string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"join_target":%q,"door_fingerprint":%q}`, at, fingerprint)
	}))
	defer site.Close()
	named, err := link.PinTLS(link.Fingerprint(served))
	if err != nil {
		t.Fatal(err)
	}
	other, err := link.PinTLS("sha256:" + strings.Repeat("00", 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, target, fingerprint string
		ca                        *tls.Config
		pinned, refused           bool
	}{
		{"a site", site.URL, link.Fingerprint(served), nil, true, false},
		{"a site under -ca", site.URL, link.Fingerprint(served), named, true, false},
		{"a link", at, "", nil, false, false},
		{"a site naming a file", site.URL, "issuer.pem", nil, false, true},
	} {
		fingerprint = tt.fingerprint
		world, run := engine.NewWorld(), joiningRun{stubRun{mode: config.ModePlay}, make(chan *RestartAsk, 1)}
		m := &Membership{run: run, world: world, ctx: engine.NewGameContextWithClock(world, 80, 24, engine.NewManualClock()),
			cfg:    &config.Membership{Trust: tt.ca, DoorPin: link.DoorPin{Addr: at, TLS: other}},
			wiring: &Wiring{Places: NewPlaceKeeper(nil)}, log: vlog.Default()}
		world.RunSafe(func() { err = Control{m}.Join(tt.target, "") })
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); m.dialing.Load(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("a :join of %s neither took nor ended", tt.name)
			}
		}
		var ask *RestartAsk
		select {
		case ask = <-run.asked:
		default:
			if said := m.ctx.GetStatusMessage(); !tt.refused || !strings.Contains(said, "a fingerprint is sha256:") {
				t.Errorf("a :join of %s did not take: %s", tt.name, said)
			}
			continue
		}
		ask.Dialed.Abandon(errRedialEnded)
		if by := ask.Dialed.TransportConfig(); by.TLS != tt.ca || by.DoorPin != ask.DoorPin || (by.DoorPin.TLS != nil) != tt.pinned ||
			tt.pinned && (by.DoorPin.Addr != at || by.DoorPin.TLS == other) {
			t.Errorf("a :join of %s dials by -ca %t and the pin %+v, and hands the next run the pin %+v; want it pinned %t at %s",
				tt.name, by.TLS == tt.ca, by.DoorPin, ask.DoorPin, tt.pinned, at)
		}
	}
}

// TestADoorIsPublishedUnderWhatTheRunTrusts: a run under -ca publishes a door, a relay's
// or a routed game's, at the router whose certificate that names and at no other. Where
// it names none, a relay's goes by its session's pin at that pin's own front door. A
// router the run does not trust is told to its player.
func TestADoorIsPublishedUnderWhatTheRunTrusts(t *testing.T) {
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	router, err := tls.Listen("tcp", "127.0.0.1:0", served)
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	const elsewhere = "vifs://site.example:7777"
	at := "vifs://" + router.Addr().String()
	its, other := link.Fingerprint(served), "sha256:"+strings.Repeat("00", 32)
	relay := func(m *Membership) context.CancelFunc { m.publishDoor(at); return m.tunnelStop }
	host := func(m *Membership) context.CancelFunc { m.publishGameLocked(at); return m.gameStop }
	for _, tt := range []struct {
		publish      func(*Membership) context.CancelFunc
		who, pin, by string // the session's pin, and the front door it names
		ca           string
		theirs       bool
	}{
		{relay, "a relay", its, at, "", true}, {relay, "a relay", other, at, "", false}, {relay, "a relay", other, elsewhere, "", true},
		{relay, "a relay", its, at, other, false}, {relay, "a relay", other, at, its, true}, {relay, "a relay", its, elsewhere, other, false},
		{host, "a host", its, elsewhere, other, false}, {host, "a host", its, elsewhere, its, true},
	} {
		pin, err := link.PinTLS(tt.pin)
		if err != nil {
			t.Fatal(err)
		}
		m := publisher(config.Membership{DoorPin: link.DoorPin{Addr: tt.by, TLS: pin}})
		if tt.ca != "" {
			if m.cfg.Trust, err = link.TrustTLS(tt.ca); err != nil {
				t.Fatal(err)
			}
		}
		stop := tt.publish(m)
		conn, err := router.Accept()
		if err != nil {
			t.Fatal(err)
		}
		// The dialer's refusal is its alert, which the frame after its handshake is not.
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, err = conn.Read(make([]byte, 1))
		_ = conn.Close()
		if (err == nil) != tt.theirs {
			t.Errorf("the door of %s pinned to %s at %s, under -ca %q: %v; want it published %t", tt.who, tt.pin, tt.by, tt.ca, err, tt.theirs)
		}
		for end := time.Now().Add(5 * time.Second); err != nil && !strings.Contains(m.ctx.GetStatusMessage(), at+": the host's certificate"); time.Sleep(time.Millisecond) {
			if time.Now().After(end) { // told as the dial returns, past the alert read above
				t.Fatalf("%s refused at its router read %q", tt.who, m.ctx.GetStatusMessage())
			}
		}
		stop()
	}
}

// TestARunsPublishedDoorsAreOverOnceTheirRouterClosedThem: a run that closes a door it
// published, a relay's or its game's, tells its router the door is over, waits on it for
// nothing meanwhile, and waits for it before it ends itself; where the run built in its
// place reopens the game's, the router is told nothing.
func TestARunsPublishedDoorsAreOverOnceTheirRouterClosedThem(t *testing.T) {
	t.Parallel()
	router, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	at := "vif://" + router.Addr().String()
	for _, tt := range []struct {
		who            string
		publish        func(*Membership, string)
		reopened, told bool
	}{
		{"a relay", (*Membership).publishDoor, false, true}, {"a relay", (*Membership).publishDoor, true, true},
		{"a host", (*Membership).publishGameLocked, false, true}, {"a host", (*Membership).publishGameLocked, true, false},
	} {
		m := publisher(config.Membership{})
		tt.publish(m, at)
		conn, err := router.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if msg, err := link.Decode(conn); err != nil || msg.Type != network.MsgSessionPublish {
			t.Fatalf("%s published %v, %v", tt.who, msg, err)
		}
		body, _ := json.Marshal(network.Published{ID: "0123456789abcdef", Link: at + "/0123456789abcdef"})
		_ = link.NewMessage(network.MsgSessionPublished, body).Encode(conn)
		m.CloseDoor(tt.reopened)
		over := make(chan struct{})
		go func() { m.AwaitDoors(); close(over) }()
		msg, err := link.Decode(conn)
		if told := err == nil && msg.Type == network.MsgTunnelEnd; told != tt.told {
			t.Errorf("%s closing its door, reopened %t, sent its router %v, %v; want its end told %t", tt.who, tt.reopened, msg, err, tt.told)
		}
		select {
		case <-over:
			if tt.told {
				t.Errorf("%s was over before its router closed the door it ended", tt.who)
			}
		case <-time.After(20 * time.Millisecond): // [wall] a run that did not wait is over by now
		}
		_ = conn.Close()
		select {
		case <-over:
		case <-time.After(network.TunnelEndWait / 2):
			t.Errorf("%s waited on past its router's close", tt.who)
		}
	}
}

// TestAGatedDoorsCredentialIsDerivedOffTheWorldLock: the credential a :host's doors wait
// for comes to stand while another holds the world lock, and they serve nobody before
// that hold ends. A seat asked for meanwhile is told to come again, not offered a
// credential of its own.
func TestAGatedDoorsCredentialIsDerivedOffTheWorldLock(t *testing.T) {
	t.Parallel()
	m, o := gatedOpening(t, "127.0.0.1:0")
	refused := func() error { m.sessionMu.Lock(); defer m.sessionMu.Unlock(); return m.refusedLocked(false) }
	if err := refused(); !errors.Is(err, errSessionStarting) {
		t.Fatalf("a seat asked for before the credential stands: %v; want it told to come again", err)
	}
	opened := make(chan error, 1)
	m.world.RunSafe(func() {
		go func() { opened <- m.openGated(o) }()
		for end := time.Now().Add(20 * time.Second); refused() != nil; time.Sleep(time.Millisecond) { // [wall] a bound
			if time.Now().After(end) {
				t.Fatal("the credential waited for the world lock")
			}
		}
		if doors := o.port.Doors(); len(doors) != 0 || m.cfg.HostAddress != "" {
			t.Errorf("the run hosts at %q, serving at %v, before its doors had a hold to open in", m.cfg.HostAddress, doors)
		}
	})
	if err := <-opened; err != nil || len(o.port.Doors()) != 1 || m.opening != nil {
		t.Fatalf("the doors opened: %v, serving at %v", err, o.port.Doors())
	}
}

// TestAnOffersCredentialIsDerivedOffItsLocks: the first dial a gated session offers a
// place, its own bot's or one a relay passes on, has the credential its offer carries
// derived with both locks free, so no tick waits for it.
func TestAnOffersCredentialIsDerivedOffItsLocks(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		who     string
		preview func(*Membership) (network.SessionOffer, error)
	}{
		{"its session's own", func(m *Membership) (network.SessionOffer, error) { return m.previewParticipant(network.Admission{}) }},
		{"a relay's", func(m *Membership) (network.SessionOffer, error) { return m.relayPreview(2) }},
	} {
		free := 0
		for try := 0; try < 10 && free < 3; try++ { // a machine too busy to look in time looks again
			m, _ := gatedOpening(t, "127.0.0.1:0")
			offered := make(chan bool, 1)
			go func() {
				o, err := tt.preview(m)
				offered <- err == nil && o.Door != nil
			}()
			for free = 0; free < 3 && len(offered) == 0; time.Sleep(100 * time.Microsecond) { // [wall]
				if m.deriving.TryLock() {
					m.deriving.Unlock()
					continue
				}
				m.world.RunSafe(func() { // once may fall ahead of the KDF, never three times
					if m.sessionMu.TryLock() {
						if m.door == nil {
							free++
						}
						m.sessionMu.Unlock()
					}
				})
			}
			if !<-offered {
				t.Fatalf("%s: the dial was offered no credential", tt.who)
			}
		}
		if free < 3 {
			t.Errorf("%s: the locks were held until the credential stood", tt.who)
		}
	}
}

// TestARunThatEndsLetsGoOfTheDoorsItHadYetToOpen: a run closed while its doors wait for
// their credential gives their address back as it closes, and opens none of them after,
// nor publishes the one it asked a router for.
func TestARunThatEndsLetsGoOfTheDoorsItHadYetToOpen(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"127.0.0.1:0", "vif://127.0.0.1:1"} {
		m, o := gatedOpening(t, addr)
		m.CloseMidRunPort()
		for _, bound := range o.lns {
			ln, err := net.Listen("tcp", bound.Addr().String())
			if err != nil {
				t.Fatalf("the address of a run that ended: %v", err)
			}
			defer ln.Close()
		}
		if err := m.openGated(o); err == nil || len(o.port.Doors()) != 0 || m.game != nil || m.door != nil {
			t.Fatalf("a run that ended opened %s: %v, serving at %v", addr, err, o.port.Doors())
		}
	}
}

// TestARunLeavesNoSessionItsDoorsAreOpeningOn: a run that keeps the players it relayed
// leaves their session only once the doors its :host opens there stand or are given up,
// and opens none on a session it is leaving.
func TestARunLeavesNoSessionItsDoorsAreOpeningOn(t *testing.T) {
	t.Parallel()
	m, o := gatedOpening(t, "127.0.0.1:0")
	e := m.world.CreateEntity(core.DomainShared)
	m.world.Components.Cursor.SetComponent(e, component.CursorComponent{Slot: 1, PeerID: 2, Key: network.NewKey().ID()})
	m.world.Resources.Player.Bind(1, e)
	m.returnDoor = &leftSession{} // as a fork leaves it
	if err := (Control{m}).LeaveError(); !errors.Is(err, errOpening) {
		t.Fatalf(":leave while the doors open: %v; want it refused", err)
	}
	m.leaving.Store(true)
	m.giveUpDoorsLocked(o)
	m.opening = nil
	if err := (Control{m}).HostError(); err == nil || err.Error() != "host: this run is already leaving its session" {
		t.Fatalf(":host while the run leaves: %v; want it refused", err)
	}
}

// gatedOpening is a run in a session of its own bots, given a passphrase, whose :host at
// addr bound its doors and has yet to open them.
func gatedOpening(t *testing.T, addr string) (*Membership, *doorOpening) {
	t.Helper()
	m := publisher(config.Membership{})
	m.cfg.GivePhrase("a phrase for the door")
	_, m.authority, _ = converge.New(tickless{}, snapshot.Telemetry{}, m.world.Resources.Status)
	m.midRunPort = link.NewSocketPort(m.HostNetworkConfig())
	t.Cleanup(m.CloseMidRunPort)
	if err := m.midRunPort.Start(); err != nil {
		t.Fatal(err)
	}
	m.world.Resources.Network = engine.NewNetworkResource(m.midRunPort)
	var o *doorOpening
	var err error
	m.world.RunSafe(func() { o, err = m.beginHostingLocked(addr, "", "") })
	if err != nil || o == nil {
		t.Fatalf(":host behind a passphrase returned %v, %v; want its doors yet to open", o, err)
	}
	return m, o
}

// publisher is a run of cfg with what publishing a door through a router reads of it.
func publisher(cfg config.Membership) *Membership {
	world := engine.NewWorld()
	return &Membership{run: stubRun{mode: config.ModePlay}, scenario: &resource.Scenario{MaxPlayers: 4}, world: world,
		ctx: engine.NewGameContextWithClock(world, 80, 24, engine.NewManualClock()), life: lifecycle.New(lifecycle.Policy{}),
		cfg: &cfg, wiring: &Wiring{}, log: vlog.Default()}
}

// TestALostDoorIsToldOnceUntilItIsBack: a player reads why a door is not at its router
// the first time, over what the status line held, and not at each try after it, until
// the door was published again.
func TestALostDoorIsToldOnceUntilItIsBack(t *testing.T) {
	m := &Membership{ctx: engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, engine.NewManualClock()), log: vlog.Default()}
	published, lost := m.routerDoor("Hosting", "vifs://site.example:7777", func(string) {})
	for _, tt := range []struct {
		back  bool
		reads string
	}{{false, "Hosting through vifs://site.example:7777: gone"}, {false, "another line"}, {true, "Hosting through vifs://site.example:7777: gone"}} {
		m.ctx.SetStatusMessage("another line", parameter.StatusAlert)
		if tt.back {
			published("vifs://site.example:7777/7f3c1a")
		}
		if lost(errors.New("gone")); m.ctx.GetStatusMessage() != tt.reads {
			t.Errorf("a loss, the door back before it %t, reads %q, want %q", tt.back, m.ctx.GetStatusMessage(), tt.reads)
		}
	}
}

// TestAViewersDialShowsNoSignIn: a run signed in to a site shows a door of its, though
// it trusts it, no sign-in in a dial that only watches, which would say who does.
func TestAViewersDialShowsNoSignIn(t *testing.T) {
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	shown := make(chan string, 1)
	cfg := network.DebugConfig(link.RoleHost, "wss://127.0.0.1:0")
	cfg.TLS = served
	ask := func(conn net.Conn) error {
		_, err := link.DecodeWithin(conn, network.MaxSessionName)
		if err != nil {
			return err
		}
		body, _ := json.Marshal(network.AuthResponse{Nonce: network.NewNonce(), Methods: []string{network.MethodKey}})
		if err := link.NewMessage(network.MsgAuthResponse, body).Encode(conn); err != nil {
			return err
		}
		msg, err := link.DecodeWithin(conn, network.MaxAuthFrame)
		if err != nil {
			return err
		}
		var ans network.AuthRequest
		if err := json.Unmarshal(msg.Payload, &ans); err != nil {
			return err
		}
		shown <- ans.SignIn
		return errors.New("asked and answered")
	}
	cfg.AcceptWatch = ask
	cfg.AcceptSession = func(conn net.Conn) (link.PeerID, error) { return 0, ask(conn) }
	door := link.NewSocketPort(&cfg.Config)
	defer door.Close()
	if err := door.Start(); err != nil {
		t.Fatal(err)
	}
	trusts, err := link.PinTLS(link.Fingerprint(served))
	if err != nil {
		t.Fatal(err)
	}
	wire := Wiring{Places: NewPlaceKeeper(nil), SignIns: NewSignInKeeper(nil)}
	if _, err := wire.SignIns.Set("https://127.0.0.1", "tok"); err != nil {
		t.Fatal(err)
	}
	for watch, want := range map[bool]string{true: "", false: "tok"} {
		dial := config.Membership{JoinAddress: door.Addr().String() + "/7f3c1a", SessionName: "7f3c1a", Trust: trusts, Watch: watch}
		if _, err := DialJoin(dial, wire, anyBase{}, vlog.Default()); err == nil {
			t.Fatal("a door that only asks was joined")
		}
		if got := <-shown; got != want {
			t.Errorf("a dial that only watches %t showed the sign-in %q, want %q", watch, got, want)
		}
	}
}

// TestADialByALinkAsksItsSiteForAnotherRoute: a join, or a dial that only watches, by a
// link whose route never answers asks the site that issued it for another, and tells the
// site's word on the session beside its own failure.
func TestADialByALinkAsksItsSiteForAnotherRoute(t *testing.T) {
	t.Parallel()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vif/api/sessions" {
			_, _ = w.Write([]byte(`{"sessions":[]}`))
			return
		}
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	defer site.Close()
	wire := Wiring{Places: NewPlaceKeeper(nil), SignIns: NewSignInKeeper(nil)}
	for _, watch := range []bool{false, true} {
		dial := config.Membership{JoinAddress: strings.Replace(site.URL, "http", "ws", 1) + "/vif/ws/7f3c1a", SessionName: "7f3c1a", Watch: watch}
		_, err := DialJoin(dial, wire, anyBase{}, vlog.Default())
		if err == nil || !strings.HasSuffix(err.Error(), "; "+site.URL+" lists no session 7f3c1a") {
			t.Errorf("a dial that only watches %t, by a route that never answers, failed with %v; want its site's word beside", watch, err)
		}
	}
}

// TestAJoinThatFailsSaysWhyInALine: why a run cannot prepare on the session it is shown, or
// install the world its start gate hands it, may quote what the host sent, and reaches the
// player and the log as what prints of it within link.PlainLineMax, its cause kept.
func TestAJoinThatFailsSaysWhyInALine(t *testing.T) {
	t.Parallel()
	seated := network.SessionOffer{Host: 1, Assigned: 2, Term: network.FirstTerm, Identity: buildIdentity(),
		Roster: []network.RosterEntry{{ID: 1}, {ID: 2, Slot: 1}}}
	preview := seated
	preview.Assigned = 0
	cfg := network.DebugConfig(link.RoleHost, "127.0.0.1:0")
	cfg.AcceptSession = network.HostAcceptor(network.Coordinator{
		Preview: func(network.Admission) (network.SessionOffer, error) { return preview, nil },
		Assign:  func(network.Admission) (network.SessionOffer, error) { return seated, nil },
	}, time.Second)
	door := link.NewSocketPort(&cfg.Config)
	defer door.Close()
	if err := door.Start(); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("the scenario holds unknown keys\x07 " + strings.Repeat("key, ", link.PlainLineMax))
	wire := Wiring{Places: NewPlaceKeeper(nil), SignIns: NewSignInKeeper(nil)}
	_, err := DialJoin(config.Membership{JoinAddress: door.Addr().String()}, wire, unpreparedBase{cause: cause}, vlog.Default())
	if !errors.Is(err, cause) || link.PlainLine(err.Error(), link.PlainLineMax) != err.Error() {
		t.Fatalf("a join that cannot prepare fails as %.200q; want what prints of its cause within %d bytes", err, link.PlainLineMax)
	}

	_, run, _ := relayedSession(t)
	run.pendingJoin, run.sessionOffer, err = network.DialSession(door.Addr().String(), network.DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatal(err)
	}
	if err := run.pendingJoin.Complete(nil, network.JoinerReport{Identity: buildIdentity()}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !door.Connected(2) && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	full := &network.Refusal{Code: network.RefusalFull, Reason: strings.Repeat("n", link.PlainLineMax)}
	door.Send(2, uint8(network.MsgJoinReply), network.RefusalReply(full))
	if err = run.StartJoinSession(nil); !errors.Is(err, full) || len(err.Error()) > link.PlainLineMax {
		t.Fatalf("a gate that fails says %.80q; want its refusal within %d bytes", err, link.PlainLineMax)
	}
}

// TestAPreviewWhoseAnchorDoesNotReadIsRefusedAsItArrives: a session whose anchor this
// build misreads is refused in the words a misread preview is, with nothing prepared on
// it and its dial closed unanswered.
func TestAPreviewWhoseAnchorDoesNotReadIsRefusedAsItArrives(t *testing.T) {
	t.Parallel()
	preview := network.SessionOffer{Host: 1, Term: network.FirstTerm, Identity: buildIdentity(), Anchor: json.RawMessage(`{"Anchor":{"Seed":"seven"}}`)}
	accept := network.HostAcceptor(network.Coordinator{
		Preview: func(network.Admission) (network.SessionOffer, error) { return preview, nil },
	}, 5*time.Second)
	left := make(chan error, 1)
	cfg := network.DebugConfig(link.RoleHost, "127.0.0.1:0")
	cfg.AcceptSession = func(conn net.Conn) (link.PeerID, error) {
		id, err := accept(conn)
		left <- err
		return id, err
	}
	door := link.NewSocketPort(&cfg.Config)
	defer door.Close()
	if err := door.Start(); err != nil {
		t.Fatal(err)
	}
	wire := Wiring{Places: NewPlaceKeeper(nil), SignIns: NewSignInKeeper(nil)}
	_, err := DialJoin(config.Membership{JoinAddress: door.Addr().String()}, wire, unpreparedBase{cause: errors.New("prepared on")}, vlog.Default())
	if err == nil || !strings.HasPrefix(err.Error(), "join "+door.Addr().String()+": join handshake preview: json: ") {
		t.Errorf("a preview whose anchor does not read fails as %v; want it refused as misread", err)
	}
	if err := <-left; !errors.Is(err, io.EOF) {
		t.Errorf("the host's end of the dial ended with %v; want it closed with no reply", err)
	}
}

// joiningRun is a player's run that hands over what a join asks its replacement to be.
type joiningRun struct {
	stubRun
	asked chan *RestartAsk
}

func (r joiningRun) JoinBase() JoinBase { return anyBase{} }

func (r joiningRun) ReplaceWith(ask *RestartAsk) bool {
	r.asked <- ask
	return true
}

// anyBase takes any session half and prepares on any preview.
type anyBase struct{}

func (anyBase) ValidateWith(config.Membership) error { return nil }

func (anyBase) Prepare(config.Membership, *network.PendingJoin, network.SessionOffer, *vlog.Log) (resource.Options, JoinScenario, error) {
	return resource.Options{}, JoinScenario{}, nil
}

// unpreparedBase prepares on no preview, for cause.
type unpreparedBase struct {
	anyBase
	cause error
}

func (b unpreparedBase) Prepare(config.Membership, *network.PendingJoin, network.SessionOffer, *vlog.Log) (resource.Options, JoinScenario, error) {
	return resource.Options{}, JoinScenario{}, b.cause
}
