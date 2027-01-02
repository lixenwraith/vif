package app

import (
	"encoding/base64"
	"errors"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// cursorlessOffer is the roster a dedicated host closes on: itself with no slot,
// and one cursor-owning guest per slot from zero.
func cursorlessOffer(an event.JoinAnchor, guests int) network.SessionOffer {
	o := network.SessionOffer{
		Anchor: an.Encode(), Host: engine.CoordinatorParticipant, Assigned: 2,
		Term: network.FirstTerm,
		Roster: []network.RosterEntry{
			{ID: engine.CoordinatorParticipant, Slot: parameter.NoPlayerSlot},
		},
	}
	for i := range guests {
		o.Roster = append(o.Roster,
			network.RosterEntry{ID: link.PeerID(i + 2), Slot: uint8(i)})
	}
	return o
}

// supervisedServer is a dedicated host with a probe and, optionally, the lifetime
// bounds an allocated session carries. The zero policy is the host an operator
// starts by hand: supervised, but ended by the person who started it.
func supervisedServer(t *testing.T, players int, p lifecycle.Policy) *App {
	t.Helper()
	a, err := newApp(runConfig{Config: Config{
		Mode: ModeServer, Membership: Membership{HostAddress: "127.0.0.1:0", Participants: players},
		Width: 120, Height: 40, Resources: resource.Options{Embedded: true},
		Seed: 0x11FE, Lifetime: p,
	}})
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	t.Cleanup(a.Close)
	return a
}

// TestADedicatedHostDrivesNoCursor is what "zero players" has to mean: the
// coordinator keeps its identity and its authority, the roster is exactly the guests,
// and nothing on the map is this instance's to simulate. The boot cursor is not
// suppressed — it is created as always and handed to the first guest, which keeps
// shared creation order identical to an ordinary host's.
func TestADedicatedHostDrivesNoCursor(t *testing.T) {
	t.Parallel()
	host := mustHeadless(t, 0x5E4E, 120, 40)
	defer host.Close()
	tickUntilCursor(t, host)

	offer := cursorlessOffer(host.JoinAnchor(), 2)
	if err := host.HostSession(offer); err != nil {
		t.Fatalf("host a cursorless session: %v", err)
	}

	if got := host.membership.LocalSlot(); got != parameter.NoPlayerSlot {
		t.Fatalf("the coordinator took slot %d, want none", got)
	}
	var (
		count  int
		local  core.Entity
		owned  int
		slots  []uint8
		peerOf = map[uint8]uint32{}
	)
	host.World().RunSafe(func() {
		w := host.World()
		count = w.Resources.Player.Count()
		local = w.Resources.Player.Entity
		w.Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
			slots = append(slots, c.Slot)
			peerOf[c.Slot] = c.PeerID
			if c.Control != component.ControlRemote {
				owned++
			}
			return true
		})
	})
	if count != 2 {
		t.Fatalf("the session holds %d cursors, want one per guest", count)
	}
	if local != 0 {
		t.Fatalf("the coordinator is bound to cursor %d", uint64(local))
	}
	if owned != 0 {
		t.Fatalf("the coordinator simulates %d cursors", owned)
	}
	// The boot cursor is slot zero and now belongs to the first guest.
	if peerOf[0] != 2 || peerOf[1] != 3 {
		t.Fatalf("cursor ownership = %v, want slot 0 to participant 2 and slot 1 to 3", peerOf)
	}
	if len(slots) != 2 {
		t.Fatalf("cursor slots = %v", slots)
	}
}

// TestDedicatedHostBootUsesTheSimulationEpoch reproduces the server half of the
// splash crash. A real-clock server settles its boot FSM while the lobby clock is
// paused and before tick one. If TimeResource still holds the pacing clock's wall
// instant then gold records a wall-based deadline; tick one jumps GameTime to the
// tick-derived epoch and turns the ten-second timer into decades.
func TestDedicatedHostBootUsesTheSimulationEpoch(t *testing.T) {
	t.Parallel()
	host := supervisedServer(t, 1, lifecycle.Policy{})
	offer := cursorlessOffer(host.JoinAnchor(), 1)
	if err := host.HostSession(offer); err != nil {
		t.Fatalf("host session: %v", err)
	}
	host.Tick(2) // the first tick spawns the gold, the second ages it
	if !goldActive(host) {
		t.Fatal("the first tick did not spawn a gold sequence; the deadline assertion is vacuous")
	}

	want := parameter.GoldDuration - parameter.GameUpdateInterval
	if got := time.Duration(goldTimer(host)); got != want {
		t.Fatalf("gold deadline after tick two = %v, want %v", got, want)
	}
}

// TestAGuestOfADedicatedHostDrivesItsOwn is the other side of the same roster: a
// participant that does hold a slot still binds it, and the cursorless entry in
// the offer changes nothing about that.
func TestAGuestOfADedicatedHostDrivesItsOwn(t *testing.T) {
	t.Parallel()
	guest := mustHeadless(t, 0x5E4E, 120, 40)
	defer guest.Close()
	tickUntilCursor(t, guest)

	offer := cursorlessOffer(guest.JoinAnchor(), 2)
	offer.Assigned = 3
	if err := guest.JoinSession(offer); err != nil {
		t.Fatalf("join a cursorless host's session: %v", err)
	}
	if got := guest.membership.LocalSlot(); got != 1 {
		t.Fatalf("the guest drives slot %d, want its own slot 1", got)
	}
	var owned int
	guest.World().RunSafe(func() {
		guest.World().Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
			if c.Control != component.ControlRemote {
				owned++
			}
			return true
		})
	})
	if owned != 1 {
		t.Fatalf("the guest simulates %d cursors, want exactly its own", owned)
	}
}

// TestACursorlessRosterIsOnlyTheCoordinators pins the protocol rule: one
// participant may hold no slot, and only the coordinator may be it. Anything else
// takes an identity and a roster entry while contributing nothing the roster
// describes.
func TestACursorlessRosterIsOnlyTheCoordinators(t *testing.T) {
	t.Parallel()
	an := event.JoinAnchor{}
	base := cursorlessOffer(an, 2)
	if err := base.Validate(); err != nil {
		t.Fatalf("a cursorless coordinator was refused: %v", err)
	}

	twoCursorless := cursorlessOffer(an, 2)
	twoCursorless.Roster[1].Slot = parameter.NoPlayerSlot
	if err := twoCursorless.Validate(); err == nil {
		t.Fatal("two cursorless participants were accepted")
	}

	wrongOne := cursorlessOffer(an, 2)
	wrongOne.Roster[0].Slot = 2
	wrongOne.Roster[1].Slot = parameter.NoPlayerSlot
	if err := wrongOne.Validate(); err == nil {
		t.Fatal("a cursorless participant that is not the host was accepted")
	}
}

// TestADedicatedHostCorrectsItsGuests drives the whole arrangement: a coordinator
// that owns no cursor still authors the shared world, publishes corrections and
// converges the participants that do.
func TestADedicatedHostCorrectsItsGuests(t *testing.T) {
	t.Parallel()
	const seed = 0x5E4E
	apps := make([]*App, 3)
	for i := range apps {
		apps[i] = mustHeadless(t, seed, 120, 40)
	}
	t.Cleanup(func() {
		for _, a := range apps {
			a.Close()
		}
	})

	offer := cursorlessOffer(apps[0].JoinAnchor(), 2)
	if err := apps[0].HostSession(offer); err != nil {
		t.Fatalf("host: %v", err)
	}
	for i := 1; i < len(apps); i++ {
		local := offer
		local.Assigned = link.PeerID(i + 1)
		if err := apps[i].JoinSession(local); err != nil {
			t.Fatalf("participant %d join: %v", i+1, err)
		}
	}

	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	for i, a := range apps {
		a.AttachTransport(mesh.Node(link.PeerID(i + 1)))
	}
	for _, a := range apps {
		a.membership.ActivateNetworkSession()
	}

	// Each guest drives its own cursor, so the correction has something to close.
	for i, a := range apps[1:] {
		var e core.Entity
		a.World().RunSafe(func() { e = a.World().Resources.Player.Entity })
		if e == 0 {
			t.Fatalf("participant %d holds no cursor", i+2)
		}
		a.Context().PushCrossing(event.EventCursorMoveRequest,
			&event.CursorMoveRequestPayload{Entity: e, X: 10 + i*20, Y: 8 + i*4})
		a.Settle()
	}

	advance := func() {
		for _, a := range apps {
			a.Tick(1)
		}
	}
	want := deliverCorrection(t, apps[0], apps[1:], advance)
	for i, a := range apps[1:] {
		assertCorrected(t, want, a, "guest of a dedicated host")
		if a.membership.LocalSlot() == parameter.NoPlayerSlot {
			t.Fatalf("participant %d lost its cursor across a correction", i+2)
		}
	}
	if apps[0].membership.LocalSlot() != parameter.NoPlayerSlot {
		t.Fatal("the coordinator acquired a cursor across a correction")
	}
	if sent := statOf(apps[0], "snapshot.corrections_sent"); sent == 0 {
		t.Fatal("the coordinator published nothing")
	}
}

// TestEveryHostGateAdmitsALateDialOnceItsLobbyIsDone covers the seam that lets a host
// outlive its guests: the mid-run gate is installed from construction, answers
// nothing until the run arms it, and finds the endpoint NetworkService contributed.
// Both host shapes go through a lobby of one guest; between the two gates, the only
// honest answer is a refusal the dialer retries.
func TestEveryHostGateAdmitsALateDialOnceItsLobbyIsDone(t *testing.T) {
	// Not parallel: this binds a real socket.
	for _, tt := range []struct {
		name     string
		mode     Mode
		scripted bool
		peers    int
	}{
		{name: "dedicated", mode: ModeServer, peers: parameter.MaxPlayers},
		{name: "lobby", mode: ModeHeadless, scripted: true, peers: parameter.MaxPlayers - 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := runConfig{Config: Config{
				Mode: tt.mode, Membership: Membership{HostAddress: "127.0.0.1:0"},
				Width: 120, Height: 40, Resources: resource.Options{Embedded: true}, Seed: 0x5E4E,
			}}
			cfg.wiring.scriptedSession = tt.scripted
			a, err := newApp(cfg)
			if err != nil {
				t.Fatalf("host: %v", err)
			}
			defer a.Close()

			if a.cfg.wiring.networkConfig.OnAdmit == nil {
				t.Fatal("this host installs no mid-run gate")
			}
			if a.cfg.wiring.networkConfig.MaxPeers != tt.peers {
				t.Fatalf("the transport admits %d peers, want %d",
					a.cfg.wiring.networkConfig.MaxPeers, tt.peers)
			}
			if err := a.hub.StartAll(); err != nil {
				t.Fatalf("start services: %v", err)
			}
			port := portOf(t, a)
			if bound := port.Addr(); bound == nil {
				t.Fatal("the endpoint is not bound")
			}
			addr := port.Addr().String()

			// Before the lobby closes the gate is StartHostSession's, and a second
			// one would race it. The admission of the lobby's guest is therefore a
			// no-op to the mid-run gate rather than a release: the clock the lobby
			// holds still stays held until the run lets it go.
			lobby := make(chan error, 1)
			go func() { lobby <- a.membership.StartHostSession(nil) }()
			pending, offered := dialSession(t, addr)
			defer pending.Close()
			takePlace(t, pending, offered, network.JoinerReport{Width: 120, Height: 40})
			select {
			case err := <-lobby:
				if err != nil {
					t.Fatalf("the lobby: %v", err)
				}
			case <-time.After(socketWait): // [wall] a link bound, not a game one
				t.Fatalf("the lobby did not close on its guest within %s", socketWait)
			}
			if !a.ctx.TimeCtl.OwnPause() {
				t.Fatal("the lobby's guest released the clock its lobby holds still")
			}

			// The window in between: the lobby's offers are already out and the
			// mid-run gate waits on a capture a stopped clock never reaches.
			if _, _, err := dialOnce(addr); !errors.Is(err, &network.Refusal{Code: network.RefusalStarting}) ||
				network.RetryOf(err) != network.RetrySoon {
				t.Fatalf("a dial during the closing window returned %v, want a refusal to retry soon", err)
			}
			a.membership.OpenMidRunJoins()
			late, _, err := dialOnce(addr)
			if err != nil {
				t.Fatalf("a dial after the gate opened was refused: %v", err)
			}
			late.Close()
		})
	}
}

// TestADedicatedHostStartsOnOneGuestAndCapsAtItsPlayers pins what -players means on a
// server: a ceiling, never a requirement. A lobby that waited for its full roster
// would make a fleet host's readiness a function of how many people wanted to play;
// that its lobby starts on its first guest is the server rows of the quorum table
// (TestPlayersAndTheScenarioRangeSetTheCeilingAndTheParty).
func TestADedicatedHostStartsOnOneGuestAndCapsAtItsPlayers(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		participants int
		wantCapacity int
	}{
		{name: "unspecified", wantCapacity: parameter.MaxPlayers},
		{name: "explicit", participants: 3, wantCapacity: 3},
		{name: "one", participants: 1, wantCapacity: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, err := newApp(runConfig{Config: Config{
				Mode: ModeServer, Membership: Membership{HostAddress: "127.0.0.1:0", Participants: tt.participants},
				Width: 120, Height: 40, Resources: resource.Options{Embedded: true}, Seed: 0x5E5E,
			}})
			if err != nil {
				t.Fatalf("server: %v", err)
			}
			defer a.Close()

			if got := a.membership.SessionCapacity(); got != tt.wantCapacity {
				t.Fatalf("capacity = %d, want %d", got, tt.wantCapacity)
			}
			if got := a.cfg.wiring.networkConfig.MaxPeers; got != tt.wantCapacity {
				t.Fatalf("transport admits %d peers, want the capacity %d", got, tt.wantCapacity)
			}
		})
	}
}

// TestAVacantUnboundedHostParksAndRestarts: with no cursor on the map the gold cycle
// cannot place a sequence, and a running clock only ages the world. The clock stops
// as soon as the roster empties, and a world nobody returned to inside the window is
// replaced rather than handed to the next dialer.
func TestAVacantUnboundedHostParksAndRestarts(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x5E8E, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	a.Tick(20)

	now := time.Now()
	a.life.Start(now)
	a.life.Observe(1, now)
	if a.holdVacant(a.life.State(now)); a.ctx.TimeCtl.IsPaused() {
		t.Fatal("an occupied session was parked")
	}

	// The roster empties. The park is immediate and the restart is not.
	vacant := a.life.Observe(0, now)
	a.holdVacant(vacant)
	if !a.ctx.TimeCtl.IsPaused() {
		t.Fatal("the emptied session kept its clock running")
	}
	run := a.Position().Run
	a.holdVacant(a.life.State(now.Add(parameter.SessionVacantReset - time.Second)))
	a.Tick(2)
	if got := a.Position().Run; got != run {
		t.Fatalf("the session restarted at run %d inside its window; it held run %d", got, run)
	}

	// Past the window it starts a fresh run, once. The reset releases the clock as
	// the last phase of rebuilding a world for somebody to play, so the next
	// reading is what parks it again — and drops the cursor the boot spawned, which
	// on a host that drives none belongs to nobody and would take the slot a
	// mid-run join needs.
	a.holdVacant(a.life.State(now.Add(parameter.SessionVacantReset)))
	a.Tick(4)
	if got := a.Position().Run; got != run+1 {
		t.Fatalf("run = %d after the vacancy window, want %d", got, run+1)
	}
	a.holdVacant(a.life.State(now.Add(2 * parameter.SessionVacantReset)))
	a.Tick(2)
	if !a.ctx.TimeCtl.IsPaused() {
		t.Fatal("the restarted session was left running with nobody in it")
	}
	if got := a.Position().Run; got != run+1 {
		t.Fatalf("a parked session restarted twice for one vacancy: run %d", got)
	}
	var cursors int
	a.World().RunSafe(func() { cursors = a.World().Resources.Player.Count() })
	if cursors != 0 {
		t.Fatalf("a session with nobody in it holds %d cursors; a mid-run join needs the slot",
			cursors)
	}

	// A dial is what releases it, and it has to release before the mid-run gate
	// asks for a capture a playout lead ahead of a tick a stopped clock never
	// reaches.
	a.resumeVacant()
	if a.ctx.TimeCtl.IsPaused() {
		t.Fatal("a dial did not release the parked session")
	}
	// A dial that never becomes a participant leaves the phase vacant with its
	// clock still running. The restart this vacancy already spent stays spent, or
	// every such dial would start another run on the very next reading.
	a.holdVacant(a.life.State(now.Add(3 * parameter.SessionVacantReset)))
	a.Tick(2)
	if !a.ctx.TimeCtl.IsPaused() || a.Position().Run != run+1 {
		t.Fatalf("an abandoned dial left the session parked=%t at run %d, want parked at run %d",
			a.ctx.TimeCtl.IsPaused(), a.Position().Run, run+1)
	}

	// A guest that does arrive ends the vacancy, and the one after it gets a window
	// of its own rather than the remains of this one.
	later := now.Add(4 * parameter.SessionVacantReset)
	a.holdVacant(a.life.Observe(1, later))
	if a.ctx.TimeCtl.IsPaused() {
		t.Fatal("an occupied session stayed parked")
	}
	a.holdVacant(a.life.Observe(0, later))
	a.holdVacant(a.life.State(later.Add(parameter.SessionVacantReset)))
	a.Tick(4)
	a.holdVacant(a.life.State(later.Add(2 * parameter.SessionVacantReset)))
	a.Tick(2)
	if !a.ctx.TimeCtl.IsPaused() || a.Position().Run != run+2 {
		t.Fatalf("the second vacancy parked=%t at run %d, want parked at run %d",
			a.ctx.TimeCtl.IsPaused(), a.Position().Run, run+2)
	}
}

// TestABoundedVacantHostPreservesItsWorldUntilExpiry keeps -empty and the
// unbounded-host reset from competing over the same vacancy.
func TestABoundedVacantHostPreservesItsWorldUntilExpiry(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x5E9E, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	a.Tick(20)

	const grace = parameter.SessionVacantReset + 30*time.Second // the reset point inside it
	a.life = lifecycle.New(lifecycle.Policy{Empty: grace})
	now := time.Now()
	a.life.Start(now)
	a.life.Observe(1, now)
	vacantAt := now.Add(time.Second)
	a.holdVacant(a.life.Observe(0, vacantAt))
	run := a.Position().Run

	// The unbounded-host reset point is inside the configured grace. The same run
	// must still be parked there so a reconnect recovers the same match.
	a.holdVacant(a.life.State(vacantAt.Add(parameter.SessionVacantReset)))
	a.Tick(4)
	if !a.ctx.TimeCtl.IsPaused() || a.Position().Run != run {
		t.Fatalf("bounded vacancy parked=%t at run %d, want parked at run %d",
			a.ctx.TimeCtl.IsPaused(), a.Position().Run, run)
	}
	if st := a.life.State(vacantAt.Add(grace - time.Second)); st.Expired {
		t.Fatalf("bounded vacancy expired inside its grace: %q", st.Reason)
	}
}

// TestAnEmptiedSessionsGraceRunsBesideItsLastPlacesWait: with its one guest away the
// session is vacant at once, though no reading saw that guest here, its grace
// counting from the departure while the place waits and the world runs on; the
// player's return ends the vacancy.
func TestAnEmptiedSessionsGraceRunsBesideItsLastPlacesWait(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	a := awayGuest(t)
	const grace = time.Minute
	a.host.life = lifecycle.New(lifecycle.Policy{FirstJoin: time.Second, Empty: grace})
	now := time.Now()
	a.host.life.Start(now)
	st := a.host.observeLife(now)
	if guests := a.host.membership.GuestCount(); st.Phase != lifecycle.PhaseVacant || st.Remaining != grace || guests != 1 {
		t.Fatalf("with its guest away the session is %s with %s left and %d guests; want vacant, its whole grace left, the place kept",
			st.Phase, st.Remaining, guests)
	}
	if a.host.holdVacant(st); a.host.ctx.TimeCtl.IsPaused() {
		t.Fatal("the world was parked under a place that waits in game time")
	}
	back, offered := dialSession(t, a.host.HostAddr(), a.key)
	takePlace(t, back, offered, network.JoinerReport{Width: 120, Height: 40})
	if st := a.host.observeLife(time.Now()); st.Phase != lifecycle.PhaseOccupied {
		t.Fatalf("with its player back the session is %s, want occupied", st.Phase)
	}
}

// TestServerModeIsWiredWithoutATerminal pins the shape of a dedicated host: it
// runs the real clock and the scheduler goroutine like interactive play, and
// builds none of the I/O a person would use.
func TestServerModeIsWiredWithoutATerminal(t *testing.T) {
	t.Parallel()
	if ModeServer.Presents() || ModeServer.Audio() || ModeServer.OwnsInput() || ModeServer.OwnsGeometry() {
		t.Fatal("a dedicated host builds I/O nobody is there to use")
	}
	if ModeServer.Driven() {
		t.Fatal("a dedicated host waits for a caller to tick it")
	}
	if !ModeServer.Serves() {
		t.Fatal("ModeServer does not report itself as a dedicated host")
	}

	base := func() Config {
		return Config{
			Mode: ModeServer, Membership: Membership{HostAddress: "127.0.0.1:0", Participants: 1},
			Width: 120, Height: 40, Resources: resource.Options{Embedded: true},
		}
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("a one-guest server was refused: %v", err)
	}
	// One guest is a session; on an ordinary host the same value would not be.
	ordinary := base()
	ordinary.Mode, ordinary.Membership.Participants = ModePlay, 1
	if err := ordinary.Validate(); err == nil {
		t.Fatal("an interactive host accepted a one-participant lobby")
	}
	for _, tc := range []struct {
		name  string
		apply func(*Config)
	}{
		{"no bind address", func(c *Config) { c.Membership.HostAddress = "" }},
		{"more guests than slots", func(c *Config) { c.Membership.Participants = parameter.MaxPlayers + 1 }},
		{"a simulation rate", func(c *Config) { c.TimeScaleSpec = "2" }},
		{"a color mode", func(c *Config) { c.ColorModeSet = true }},
	} {
		cfg := runConfig{Config: base()}
		tc.apply(&cfg.Config)
		if err := cfg.Validate(); err == nil {
			t.Errorf("a dedicated host accepted %s", tc.name)
		}
	}
}

// TestAFleetHostsPublishedLogNamesNobody: a dedicated host taking the router's
// tickets, at debug as a pod logs, is joined under an address's ticket and an
// account's, rejoined by a pass, watched, told a relay's door, cut off mid-handshake
// and refused; what the fleet stream's filter passes of its log names no address,
// account, pass, ticket or door, and what it drops keeps the admissions.
func TestAFleetHostsPublishedLogNamesNobody(t *testing.T) {
	// Not parallel: it runs the process's one log sink.
	const name, declared, door = "0123456789abcdef", "198.51.100.23:4242", "vif://203.0.113.9:7777/0011223344556677"
	vlog.Configure(vlog.Config{Dir: t.TempDir(), Level: "debug", SessionID: name})
	path, err := vlog.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlog.Shutdown(time.Second); vlog.Configure(vlog.Config{}) })
	router := network.NewKey()
	a, addr, gate := lobbyHost(t, Config{Mode: ModeServer, Membership: Membership{Participants: 4,
		SessionName: name, TicketKeys: [][]byte{router.Public()}},
		Width: 120, Height: 40, Resources: resource.Options{Embedded: true}, Seed: 0x11FE})

	secrets := []string{"198.51.100.23", "198.51.100.24", "qa7f3c", "privacyprobe", door}
	shown := func(s *network.Signed) { secrets = append(secrets, base64.StdEncoding.EncodeToString(s.Sig)) }
	// dial is a player's dial as the router hands it on: under a ticket naming subject
	// and the account name where one signed in, or none, seen from the address it took.
	dial := func(kind network.AdmissionKind, subject, account string, keys ...network.Key) *network.Config {
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.Keys = name, append([]network.Key{network.NewKey()}, keys...)
		cfg.Dial = func() (net.Conn, error) {
			conn, err := net.Dial("tcp", addr)
			if err == nil {
				secrets = append(secrets, conn.LocalAddr().String())
			}
			return conn, err
		}
		if subject != "" {
			body := network.TicketBody{Session: name, Kind: kind, Subject: subject, Name: account, Key: cfg.Keys[0].Public()}
			if cfg.Ticket, err = network.SignTicket(router, body, time.Now()); err != nil {
				t.Fatal(err)
			}
			shown(cfg.Ticket)
		}
		return cfg
	}

	first, offered, err := network.DialSession(addr, dial(network.AdmitPlay, "addr:198.51.100.23", ""))
	if err != nil {
		t.Fatalf("the address's dial: %v", err)
	}
	port := takePlace(t, first, offered, network.JoinerReport{Width: 120, Height: 40, Listen: declared})
	if err := <-gate; err != nil {
		t.Fatal(err)
	}
	a.membership.ActivateNetworkSession()
	a.ctx.TimeCtl.SetPaused(false)
	a.scheduler.Prepare()
	a.membership.OpenMidRunJoins()
	stop := tickInBackground(a)
	defer stop()

	// A dial that names the session and resets as the door asks for its admission.
	cut, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	secrets = append(secrets, cut.LocalAddr().String())
	if err := link.NewMessage(network.MsgSessionRoute, []byte(name)).Encode(cut); err != nil {
		t.Fatal(err)
	}
	if _, err := link.Decode(cut); err != nil {
		t.Fatalf("the door's question: %v", err)
	}
	_ = cut.(*net.TCPConn).SetLinger(0)
	_ = cut.Close()

	signedIn, offeredIn, err := network.DialSession(addr, dial(network.AdmitPlay, "acct:qa7f3c", "privacyprobe"))
	if err != nil {
		t.Fatalf("the signed-in dial: %v", err)
	}
	takePlace(t, signedIn, offeredIn, network.JoinerReport{Width: 120, Height: 40})
	relayStep(a, offeredIn.Assigned, network.RelayJoin{Step: network.RelayDoor, Door: door})
	waitUntil(t, func() bool { _, ok := a.authority.Chain().Door(offeredIn.Assigned); return ok }, "the relay's door in the chain")
	a.reportSession("")

	// The first player drops and comes back by the pass its place was given.
	_ = port.Close()
	waitUntil(t, func() bool { return a.membership.SessionTransport().PeerCount() == 1 }, "the first player's link to go")
	shown(offered.Pass)
	back := dial(network.AdmitPlay, "", "", first.Key())
	back.Passes = []*network.Signed{offered.Pass}
	again, offeredAgain, err := network.DialSession(addr, back)
	for deadline := time.Now().Add(socketWait); errors.As(err, new(*network.Refusal)) && time.Now().Before(deadline); {
		time.Sleep(refusedPause) // the place is still linked until its departure applies
		again, offeredAgain, err = network.DialSession(addr, back)
	}
	if err != nil || offeredAgain.Assigned != offered.Assigned {
		t.Fatalf("the pass's redial took %d, %v; want participant %d's place", offeredAgain.Assigned, err, offered.Assigned)
	}
	takePlace(t, again, offeredAgain, network.JoinerReport{Width: 120, Height: 40})

	watching, _, err := network.WatchSession(addr, dial(network.AdmitWatch, "addr:198.51.100.24", ""))
	if err != nil {
		t.Fatalf("the spectator's dial: %v", err)
	}
	if _, err := watching.Watch(); err != nil {
		t.Fatalf("the spectator's feed: %v", err)
	}
	_ = watching.Close()
	if _, _, err := network.DialSession(addr, dial(network.AdmitPlay, "", "")); !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
		t.Fatalf("a dial with no ticket was answered %v; want a refusal", err)
	}
	stranger := dial(network.AdmitWatch, "addr:198.51.100.24", "")
	stranger.SessionName = "fedcba9876543210"
	if _, _, err := network.WatchSession(addr, stranger); err == nil {
		t.Fatal("a watch dial naming another session was served")
	}
	stop()
	vlog.Shutdown(time.Second)

	passed, dropped := streamed(t, path)
	for _, line := range passed {
		for _, secret := range secrets {
			if strings.Contains(line, secret) {
				t.Errorf("the published stream names %q: %s", secret, line)
			}
		}
	}
	for _, want := range []string{`"msg":"peer admitted"`, `"msg":"dial not admitted"`, `"msg":"watch dial not served"`} {
		if !slices.ContainsFunc(dropped, func(line string) bool { return strings.Contains(line, want) }) {
			t.Errorf("no %s record kept from the stream; it ran %d lines past it", want, len(passed))
		}
	}
}

// streamed splits the log at path as the fleet's LogWisp pipeline does, by its
// filters as deploy/logwisp/aggregator.toml configures them: the lines it publishes,
// and the lines it keeps to the node.
func streamed(t *testing.T, path string) (passed, dropped []string) {
	t.Helper()
	text, err := os.ReadFile("../../deploy/logwisp/aggregator.toml")
	if err != nil {
		t.Fatal(err)
	}
	var conf struct {
		Pipelines []struct {
			Flow struct {
				Filters []struct {
					Type     string   `toml:"type"`
					Logic    string   `toml:"logic"`
					Patterns []string `toml:"patterns"`
				} `toml:"filters"`
			} `toml:"flow"`
		} `toml:"pipelines"`
	}
	if err := toml.Unmarshal(text, &conf); err != nil || len(conf.Pipelines) != 1 {
		t.Fatalf("the aggregator's configuration: %v", err)
	}
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		pass := true
		for _, f := range conf.Pipelines[0].Flow.Filters {
			matched := f.Logic == "and"
			for _, p := range f.Patterns {
				if hit := regexp.MustCompile(p).MatchString(line); f.Logic == "and" {
					matched = matched && hit
				} else {
					matched = matched || hit
				}
			}
			if pass = matched == (f.Type == "include"); !pass {
				break
			}
		}
		if pass {
			passed = append(passed, line)
		} else {
			dropped = append(dropped, line)
		}
	}
	return passed, dropped
}
