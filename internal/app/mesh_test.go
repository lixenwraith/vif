package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/journal"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
	"github.com/lixenwraith/vmath"
)

// meshSession builds n participants on one seed linked into the given topology:
// links pair the participant IDs that share a stream, host outward, and the rest is
// reached by relay; a participant's first link is the one it joined through, any
// other a peer link. chain is the candidate list the offer carries, every guest in
// join order unless given, so a fixture that wants a leaf leaves it out.
func meshSession(t *testing.T, seed uint64, n int, links [][2]int, chain ...link.PeerID) []*App {
	t.Helper()
	return meshSessionOf(t, Config{Seed: seed, Width: 120, Height: 40,
		Resources: resource.Options{Embedded: true}}, n, links, chain...)
}

// meshSessionOf is meshSession on a configuration of the caller's, for a scenario
// the embedded assets do not ship.
func meshSessionOf(t *testing.T, cfg Config, n int, links [][2]int, chain ...link.PeerID) []*App {
	t.Helper()
	return meshRostered(t, cfg, n, links, nil, chain...)
}

// meshRostered is meshSessionOf on a roster admitted writes over before any
// instance adopts it, as the admissions of its participants would have.
func meshRostered(t *testing.T, cfg Config, n int, links [][2]int, admitted func([]network.RosterEntry), chain ...link.PeerID) []*App {
	t.Helper()

	if len(chain) == 0 {
		for id := 2; id <= n; id++ {
			chain = append(chain, link.PeerID(id))
		}
	}
	offer := network.SessionOffer{
		Host:     1,
		Assigned: 2,
		Term:     network.FirstTerm,
		Chain:    meshChain(chain),
	}
	// A key a participant, as a handshake would have proved: the roster names each,
	// and each run holds its own, so succession messages and peer links verify.
	keys := make([]network.Key, n)
	for i := range n {
		keys[i] = network.NewKey()
		offer.Roster = append(offer.Roster,
			network.RosterEntry{ID: link.PeerID(i + 1), Slot: uint8(i), Key: keys[i].ID()})
	}
	if admitted != nil {
		admitted(offer.Roster)
	}

	apps := make([]*App, n)
	for i := range apps {
		a, err := NewHeadless(cfg)
		if err != nil {
			t.Fatalf("headless: %v", err)
		}
		a.HoldKey(keys[i])
		// A candidate is a run whose player let the session move to it.
		a.ctx.Takeover.Store(slices.Contains(chain, link.PeerID(i+1)))
		apps[i] = a
	}
	t.Cleanup(func() {
		for _, a := range apps {
			a.Close()
		}
	})

	// Every instance adopts the same anchor and the same closed roster, so shared
	// entity identity and creation order are identical from tick zero (D-11).
	mesh, through := meshOf(links)
	anchor := apps[0].JoinAnchor().Encode()
	for i, a := range apps {
		local := offer

		local.Anchor = anchor
		if i > 0 {
			// The host's own copy keeps a joiner in Assigned: an offer that assigns
			// the coordinator to itself is not a valid handshake.
			local.Assigned = link.PeerID(i + 1)
			if relay := through[i+1]; relay != 1 {
				local.Relay = link.PeerID(relay)
			}
		}
		if i == 0 {
			if err := a.HostSession(local); err != nil {
				t.Fatalf("host session: %v", err)
			}
			continue
		}
		if err := a.JoinSession(local); err != nil {
			t.Fatalf("participant %d join: %v", i+1, err)
		}
	}

	for i, a := range apps {
		a.AttachTransport(mesh.Node(link.PeerID(i + 1)))
	}
	for _, a := range apps {
		a.membership.ActivateNetworkSession()
	}
	return apps
}

// meshOf links a mesh from the host outward and reports whom each participant
// joined through: the host's links first, then each link that first reaches a
// participant; the rest are peer links.
func meshOf(links [][2]int) (*link.Mesh, map[int]int) {
	mesh, through := network.NewMesh(), map[int]int{1: 0}
	join := func(a, b int) {
		mesh.Link(link.PeerID(a), link.PeerID(b))
		through[b] = a
	}
	for _, l := range links {
		if l[0] == 1 {
			join(1, l[1])
		}
	}
	for _, l := range links {
		_, a := through[l[0]]
		_, b := through[l[1]]
		switch {
		case l[0] == 1:
		case a && !b:
			join(l[0], l[1])
		case b && !a:
			join(l[1], l[0])
		default:
			mesh.Peer(link.PeerID(l[0]), link.PeerID(l[1]))
		}
	}
	return mesh, through
}

// localCursors returns each participant's own cursor and asserts the roster came out
// identical on every instance, which is what makes the parity assertions meaningful.
func localCursors(t *testing.T, apps []*App) []core.Entity {
	t.Helper()
	local := make([]core.Entity, len(apps))
	var first []core.Entity
	for i, a := range apps {
		var roster []core.Entity
		a.World().RunSafe(func() {
			for slot := range len(apps) {
				roster = append(roster, a.World().Resources.Player.Slot(uint8(slot)))
			}
			local[i] = a.World().Resources.Player.Slot(uint8(i))
		})
		if first == nil {
			first = roster
		}
		for slot, e := range roster {
			if e == 0 || e != first[slot] {
				t.Fatalf("participant %d slot %d = %d, want %d on every instance", i+1, slot, e, first[slot])
			}
		}
		if !ownsCursor(a, local[i]) {
			t.Fatalf("participant %d does not simulate its own cursor", i+1)
		}
	}
	return local
}

func ownsCursor(a *App, e core.Entity) (owned bool) {
	a.World().RunSafe(func() { owned = a.World().SimulatesLocally(e) })
	return owned
}

// TestChainRelayReachesANonAdjacentParticipant is the mesh criterion. Participant 1
// is linked only to 2, and 3 only to 2: a crossing 1 produces is never sent to 3 by
// its producer. It has to arrive relayed, at the same absolute tick, or the two
// instances hold different shared state.
func TestChainRelayReachesANonAdjacentParticipant(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}})
	local := localCursors(t, apps)
	a, c := apps[0], apps[2]

	// The producer and the participant two links away hold the same cursor entity.
	start := cursorPosition(a, local[0])
	if got := cursorPosition(c, local[0]); got != start {
		t.Fatalf("participant 3 sees cursor at %#v, want %#v", got, start)
	}

	a.Context().PushCrossing(event.EventCursorMoveRequest,
		&event.CursorMoveRequestPayload{Entity: local[0], X: start.X + 3, Y: start.Y})
	a.Settle()

	want := start
	want.X += 3
	for range parameter.NetworkBarrierDelayTicks + 2 {
		tickAll(apps)
	}
	for i, x := range apps {
		if got := cursorPosition(x, local[0]); got != want {
			t.Fatalf("participant %d applied the relayed crossing as %#v, want %#v", i+1, got, want)
		}
	}

	// Relay is not an echo: the middle participant forwarded, the endpoints did not
	// send the epoch back down the link it came from.
	if relayed := statOf(apps[1], "network.relay_forwarded"); relayed == 0 {
		t.Fatal("participant 2 relayed nothing")
	}
	if dup := statOf(apps[0], "network.relay_duplicates"); dup != 0 {
		t.Fatalf("producer received %d copies of its own epoch back", dup)
	}
}

// TestGuestArtifactsReturnThroughTheirRelay: every guest's crossing and owner sync
// reaches every other participant, a relay's own included, with no correction to
// hide one that never arrived.
func TestGuestArtifactsReturnThroughTheirRelay(t *testing.T) {
	for _, topology := range []struct {
		name  string
		n     int
		links [][2]int
	}{
		{"star", 3, [][2]int{{1, 2}, {1, 3}}},
		{"chain", 3, [][2]int{{1, 2}, {2, 3}}},
		{"branches", 5, [][2]int{{1, 2}, {2, 3}, {3, 4}, {3, 5}}},
		{"cycle", 5, [][2]int{{1, 2}, {2, 3}, {3, 4}, {4, 2}, {3, 5}}},
	} {
		t.Run(topology.name, func(t *testing.T) {
			apps := meshSession(t, 0x5EEDBEEF, topology.n, topology.links)
			local := localCursors(t, apps)
			for range 8 {
				tickAll(apps)
			}
			want := make([]component.PositionComponent, len(apps))
			for i := 1; i < len(apps); i++ {
				owner, cursor := apps[i], local[i]
				want[i] = cursorPosition(owner, cursor)
				want[i].X += 3
				owner.Context().PushCrossing(event.EventCursorMoveRequest,
					&event.CursorMoveRequestPayload{Entity: cursor, X: want[i].X, Y: want[i].Y})
				owner.Settle()
				owner.World().RunSafe(func() {
					shield, ok := owner.World().Components.Shield.GetPtr(cursor)
					if !ok {
						t.Fatal("owner has no shield")
					}
					shield.Radius = 70 + float64(i)
				})
			}
			for range 24 {
				tickAll(apps)
			}
			for i, a := range apps {
				for j := 1; j < len(apps); j++ {
					if got := cursorPosition(a, local[j]); got != want[j] {
						t.Errorf("participant %d sees %d's cursor at %+v, want %+v", i+1, j+1, got, want[j])
					}
					a.World().RunSafe(func() {
						shield, ok := a.World().Components.Shield.GetComponent(local[j])
						if !ok || shield.Radius != 70+float64(j) {
							t.Errorf("participant %d sees %d's shield radius %g, want %g", i+1, j+1, shield.Radius, 70+float64(j))
						}
					})
				}
			}
		})
	}
}

// TestMeshPropagatesEveryParticipantToEveryOther drives the branching topology a
// chain cannot express: 1—2, 2—3, 3—4 and 3—5. Participants 1, 4 and 5 share no
// link with each other, so every pair's agreement is relayed agreement.
func TestMeshPropagatesEveryParticipantToEveryOther(t *testing.T) {
	t.Parallel()
	const seed = 0x5EEDBEEF
	steps := soakScale(24, 40, 240)

	apps := meshSession(t, seed, 5, [][2]int{{1, 2}, {2, 3}, {3, 4}, {3, 5}})
	local := localCursors(t, apps)

	drivers := make([]*journal.FuzzDriver, len(apps))
	starts := make([]component.PositionComponent, len(apps))
	for i, a := range apps {
		opt := parityScript(seed, steps)
		opt.Regions, opt.MapSetups = false, false
		opt.DisableTicks, opt.DisableCommands, opt.DisableOverlays = true, true, true
		opt.Seed ^= uint64(i) * vmath.Golden64
		drivers[i] = journal.NewFuzzDriver(a, opt)
		starts[i] = cursorPosition(a, local[i])
	}

	assertMeshParity(t, apps, -1)
	advance := func() { tickAll(apps) }
	corrections := 0
	for step := range steps {
		for i, d := range drivers {
			if !d.Step() {
				t.Fatalf("step %d quit participant %d", step, i+1)
			}
		}
		tickAll(apps)
		if (step+1)%correctionSteps == 0 {
			correctMesh(t, apps, advance, step)
			corrections++
		}
	}
	correctMesh(t, apps, advance, steps)
	corrections++
	if corrections < 2 {
		t.Fatalf("the run asserted convergence %d times, want a criterion that repeats", corrections)
	}

	// Non-vacuous: every participant drove its own cursor and produced crossings,
	// so every instance had something the others could only learn over the mesh.
	for i, a := range apps {
		if cursorPosition(a, local[i]) == starts[i] {
			t.Fatalf("participant %d never moved", i+1)
		}
		if sent := statOf(a, "network.crossings_sent"); sent == 0 {
			t.Fatalf("participant %d sent no crossing", i+1)
		}
	}
	// The leaves are three links apart, so what they agree on traveled through two
	// relays in each direction.
	if relayed := statOf(apps[2], "network.relay_forwarded"); relayed == 0 {
		t.Fatal("the branch point relayed nothing")
	}
}

// correctMesh publishes one authoritative correction from the coordinator and asserts
// every other participant converged on it. The relay is proved as much as the
// correction: a correction reaches the coordinator's direct links only, so a
// participant three links away holds the host's world only because every node
// forwards the chunks it admitted.
func correctMesh(t *testing.T, apps []*App, advance func(), step int) {
	t.Helper()
	want := deliverCorrection(t, apps[0], apps[1:], advance)
	for i, a := range apps[1:] {
		assertCorrected(t, want, a, fmt.Sprintf("step %d participant %d", step, i+2))
	}
}

// assertMeshParity compares every participant against the first. It holds before
// anyone has produced anything: every instance built the same world from the same
// seed; what the correction protocol governs is what happens once they disagree.
func assertMeshParity(t *testing.T, apps []*App, step int) {
	t.Helper()
	for i := 1; i < len(apps); i++ {
		x, y := apps[0].SnapshotShared(), apps[i].SnapshotShared()
		if idx, lx, ly, ok := snapshot.FirstDiff(x, y); ok {
			t.Fatalf("step %d: participants 1 and %d diverged at line %d\n  1: %s\n  %d: %s",
				step, i+1, idx, lx, i+1, ly)
		}
	}
}

// TestALobbyOffersEachJoinerTheLobbySoFar: a joiner that dials while a lobby fills
// is offered the lobby as it stands, itself last; the roster every instance builds
// from comes later, with the start gate (TestThreeParticipantLobbyClosesOnOneRoster).
func TestALobbyOffersEachJoinerTheLobbySoFar(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	_, addr, _ := lobbyHost(t, Config{Mode: ModeHeadless, Seed: 0x5EEDBEEF, Width: 120, Height: 40,
		Resources: resource.Options{Embedded: true}, Membership: Membership{Participants: 3}})
	// Two joiners arrive one after the other, so the first sees a two-entry offer
	// and the second a three-entry one.
	for i := range 2 {
		pending, offered := dialSession(t, addr)
		t.Cleanup(func() { _ = pending.Close() })
		if want := link.PeerID(i + 2); offered.Assigned != want {
			t.Fatalf("guest %d assigned participant %d, want %d", i+1, offered.Assigned, want)
		}
		if got, want := len(offered.Roster), i+2; got != want {
			t.Fatalf("guest %d offered %d participants, want the lobby so far (%d)", i+1, got, want)
		}
	}
}

// TestThreeParticipantLobbyClosesOnOneRoster drives the real startup handshake for a
// lobby larger than a pair. Each joiner dials at a different time and so receives a
// different partial offer; what every instance builds its roster from is the roster
// the start gate closes on, which is the whole reason that gate carries one.
func TestThreeParticipantLobbyClosesOnOneRoster(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	apps := lobbySession(t, Config{Seed: 0x5EEDBEEF, Width: 120, Height: 40, Resources: resource.Options{Embedded: true}},
		3, Config{Width: 120, Height: 40})
	host := portOf(t, apps[0])
	waitSocket(t, host, func() bool { return host.PeerCount() == 2 }, "host peers")
	for i, g := range apps[1:] {
		port := portOf(t, g)
		waitSocket(t, port, func() bool { return port.PeerCount() == 1 }, fmt.Sprintf("guest %d peer", i+1))
	}

	// One roster on every instance is the point: same slots, same shared entities,
	// each participant simulating exactly its own.
	local := localCursors(t, apps)
	if len(local) != 3 {
		t.Fatalf("roster width = %d, want 3", len(local))
	}
	for i, a := range apps {
		for j, e := range local {
			if owned := ownsCursor(a, e); owned != (i == j) {
				t.Fatalf("participant %d simulates slot %d = %t, want %t", i+1, j, owned, i == j)
			}
		}
	}
}

// TestDepartureReachesTheWholeMesh closes the membership half of the mesh. In the
// chain 1—2—3, participant 3's departure is observed only by 2: 1 never sees the
// disconnect at all. If the cursor turned Wraith only where the loss was observed,
// participant 1 would keep it playing with nobody simulating it, and the two
// instances would disagree about the world forever.
func TestDepartureReachesTheWholeMesh(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}})
	local := localCursors(t, apps)

	for range 3 {
		tickAll(apps)
	}
	assertMeshParity(t, apps, -1)

	// Participant 3 leaves. Only its neighbor has a link to lose.
	apps[2].World().RunSafe(func() {
		apps[2].World().Resources.Network.Port.(*link.MeshPort).Close()
	})

	survivors := apps[:2]
	for range parameter.NetworkBarrierDelayTicks + 4 {
		tickAll(survivors)
	}

	for i, a := range survivors {
		var slot core.Entity
		var count int
		var away bool
		a.World().RunSafe(func() {
			slot = a.World().Resources.Player.Slot(2)
			count = a.World().Resources.Player.Count()
			away = a.World().Components.Wraith.HasEntity(slot)
		})
		if slot != local[2] || count != 3 || !away {
			t.Fatalf("participant %d roster after departure = slot2 %d away %t, count %d; want %d away and 3",
				i+1, slot, away, count, local[2])
		}
		// Its own cursor is untouched: a departure removes one participant, not the
		// instance that noticed it.
		if !ownsCursor(a, local[i]) {
			t.Fatalf("participant %d lost its own cursor to another's departure", i+1)
		}
	}
	assertMeshParity(t, survivors, 0)

	// Nor does the departed source's last epoch read as a peer falling behind.
	for range 2 * parameter.NetworkBarrierDelayTicks {
		tickAll(survivors)
	}
	for i, a := range survivors {
		if lag := statOf(a, "network.barrier_peer_lag_ticks"); lag != 0 {
			t.Fatalf("participant %d reports peer lag %d after a departure", i+1, lag)
		}
	}
}

// TestOnlyTheNeighborAParticipantIsBehindAnnouncesItsLostLink: 4 joined through 3
// and holds a link beside it, to 2 or to the host. A cut of the link beside retires
// nobody and closes no link 4 plays through. A cut of a link 4 is behind is its
// departure: 3's, and the host's own once 3 has left, however long 4 sent nothing,
// and 2's once 2 carries 4 in 3's place.
func TestOnlyTheNeighborAParticipantIsBehindAnnouncesItsLostLink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		beside, cuts  int  // whom 4 is linked beside, and who cuts its link to 4
		left, carried bool // 3 has left; 2 then carries 4
		silent        bool // 4 sends nothing for longer than it stays behind a link
		away          bool
	}{
		{name: "the link beside", beside: 2, cuts: 2},
		{name: "the link it joined through", beside: 2, cuts: 3, silent: true, away: true},
		{name: "the link carrying it in its relay's place", beside: 2, cuts: 2, left: true, carried: true, away: true},
		{name: "the host's own, its relay gone", beside: 1, cuts: 1, left: true, silent: true, away: true},
	} {
		apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {3, 4}, {4, tc.beside}})
		localCursors(t, apps)
		apps[1].ctx.Relaying.Store(tc.carried)
		live := apps
		if tc.left {
			closeParticipant(apps[2])
			live = []*App{apps[0], apps[1], apps[3]}
		}
		for n := 0; tc.carried && !slices.Contains(downstreamOf(apps[1]), 4); n++ {
			if n > parameter.NetworkEpochWindow {
				t.Fatal("2 never carried the participant its relay left behind")
			}
			tickAll(live)
		}
		for range 2*parameter.NetworkBarrierDelayTicks + 4 {
			tickAll(live)
		}
		if tc.silent {
			live = slices.DeleteFunc(slices.Clone(live), func(a *App) bool { return a == apps[3] })
			for range parameter.NetworkEpochWindow + parameter.NetworkBarrierDelayTicks {
				tickAll(live)
			}
		}
		cutter := apps[tc.cuts-1]
		cutter.World().RunSafe(func() { cutter.World().Resources.Network.Port.(*link.MeshPort).Disconnect(4) })
		for range 2*parameter.NetworkBarrierDelayTicks + 4 {
			tickAll(live)
		}
		for i, a := range live[:2] {
			if away := wraithIn(a, 3); away != tc.away {
				t.Fatalf("%s cut: participant %d holds 4 as a Wraith %t, want %t", tc.name, i+1, away, tc.away)
			}
		}
		if !tc.away {
			if port := apps[3].World().Resources.Network.Port.(*link.MeshPort); !port.Connected(3) {
				t.Fatal("4 lost the link to its relay with the one beside it")
			}
			assertMeshParity(t, apps, -1)
		}
	}
}

// TestAPersonLeftBehindALostRelayDepartsOnceUnheard: the authority hears a person it
// holds no link to through the relays that carry it, however long the session runs.
// Once a relay is gone it has no news of those behind it, and a silence window later
// crosses each one's departure, so they wait as Wraiths as the relay does; a new game
// the session reaches meanwhile starts the window over.
func TestAPersonLeftBehindALostRelayDepartsOnceUnheard(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0xA3A6, 4, [][2]int{{1, 2}, {2, 3}, {3, 4}})
	localCursors(t, apps)
	host, window := apps[0], int(parameter.NetworkSilenceWindow/parameter.GameUpdateInterval)
	waiting := func() string {
		return fmt.Sprintf("the relay %t, those behind it %t and %t", wraithIn(host, 1), wraithIn(host, 2), wraithIn(host, 3))
	}
	for range window + window/2 {
		tickAll(apps)
	}
	if got := waiting(); got != "the relay false, those behind it false and false" {
		t.Fatalf("carried for longer than the window, the host holds as Wraiths %s", got)
	}

	closeParticipant(apps[1])
	for n := 0; !wraithIn(host, 2) || !wraithIn(host, 3); n++ {
		if n > 2*window+parameter.NetworkBarrierMaxDelayTicks {
			t.Fatalf("two windows after the relay left, the host holds as Wraiths %s", waiting())
		}
		if got := waiting(); n == window/2 && got != "the relay true, those behind it false and false" {
			t.Fatalf("half a window after the relay left, the host holds as Wraiths %s", got)
		}
		host.Tick(1)
	}
}

// TestAPersonCutOffFromItsRelaySaysTheRelayWasLost: a relayed person whose relay goes has
// lost no host it knows of, so its status line, :session and the badge's cell name the
// relay, for as long as the run has no path.
func TestAPersonCutOffFromItsRelaySaysTheRelayWasLost(t *testing.T) {
	t.Parallel()
	const cutOff = "Relay connection lost; looking for another path to the host"
	apps := meshSession(t, 0xA3A6, 3, [][2]int{{1, 2}, {2, 3}})
	localCursors(t, apps)
	person := apps[2]
	reads := func() [2]bool {
		return [2]bool{boolOf(person, "network.relay_lost"), boolOf(person, "network.host_lost")}
	}

	closeParticipant(apps[1])
	person.Tick(1) // reads the link's loss
	person.Tick(1)
	msg, line := person.Context().GetStatusMessage(), person.SessionSummary()
	if msg != cutOff || !strings.HasSuffix(line, "; "+cutOff) || reads() != [2]bool{true, false} {
		t.Fatalf("cut off, the person says %q, reads %q in :session and its relay and host lost as %v; want %q in both and the relay alone",
			msg, line, reads(), cutOff)
	}

	transportOf(t, person).Mesh().Peer(1, 3)
	person.Tick(2)
	if line := person.SessionSummary(); strings.Contains(line, cutOff) || reads() != [2]bool{} {
		t.Fatalf("on a link to its host the person still reads %q, its relay and host lost as %v", line, reads())
	}
}

// TestAHostOnceBehindARelayLosesNoPath: a person that takes the session over from behind a
// relay is its own way up, so that relay leaves it as any participant does.
func TestAHostOnceBehindARelayLosesNoPath(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0xA3A6, 3, [][2]int{{1, 2}, {2, 3}}, 3)
	localCursors(t, apps)
	primeRetention(t, apps)
	relay, person := apps[1], apps[2]
	closeParticipant(apps[0])
	if !settleAuthority(t, apps[1:], func() bool { return authorityOf(relay).Authority == 3 && authorityOf(person).Authority == 3 }) {
		t.Fatalf("the person never took the session over: %+v", authorityOf(person))
	}

	closeParticipant(relay)
	person.Tick(1) // reads the link's loss
	if msg, want := person.Context().GetStatusMessage(), "Participant 2 disconnected"; msg != want {
		t.Fatalf("as the relay it joined through leaves, the host reads %q, want %q", msg, want)
	}
}

// TestAPersonHeardOnALinkOfItsOwnHasItsPlaceBack: a person retired as unheard, whose run
// has since linked to its authority itself and plays on asking for nothing, is in its
// place again on both, with what its cursor held as it was retired and not what the run
// holds since, and on the chain. The authority took the session over, so its door's roster
// names them all.
func TestAPersonHeardOnALinkOfItsOwnHasItsPlaceBack(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0xA3A6, 4, [][2]int{{1, 2}, {1, 3}, {2, 3}, {3, 4}}, 2, 4)
	own := localCursors(t, apps)[3]
	host, person := apps[1], apps[3]
	person.World().RunSafe(func() {
		person.World().Components.Energy.SetComponent(own, component.EnergyComponent{Current: 1 << 20})
	})
	for range 2 * parameter.NetworkSyncTicks {
		tickAll(apps)
	}
	primeRetention(t, apps)
	closeParticipant(apps[0])
	if !settleAuthority(t, apps[1:], func() bool { return authorityOf(person).Authority == 2 && !person.Context().TimeCtl.Held() }) {
		t.Fatalf("the person never followed its next host: %+v", authorityOf(person))
	}
	chain := host.authority.Chain()
	closeParticipant(apps[2])
	for n := 0; !wraithIn(host, 3); n++ {
		if n > 3*int(parameter.NetworkSilenceWindow/parameter.GameUpdateInterval) {
			t.Fatal("the host never retired the person its relay left")
		}
		host.Tick(1)
	}
	person.World().RunSafe(func() {
		person.World().Components.Energy.SetComponent(own, component.EnergyComponent{Current: 1 << 30})
	})
	person.Tick(int(host.Position().Tick - person.Position().Tick)) // as one that played on

	transportOf(t, host).Mesh().Peer(2, 4)
	played := []*App{host, person}
	for range parameter.NetworkSuccessionTicks {
		if err := host.corrections.PublishDue(); err != nil {
			t.Fatalf("publish: %v", err)
		}
		tickAll(played)
	}
	for i, a := range played {
		var energy int64
		a.World().RunSafe(func() {
			held, _ := a.World().Components.Energy.GetComponent(own)
			energy = held.Current
		})
		if wraithIn(a, 3) || energy < 1<<19 || energy > 1<<21 {
			t.Fatalf("run %d of two holds the person's cursor a Wraith %t with energy %d; want it live with near the %d the session last heard of it",
				i, wraithIn(a, 3), energy, 1<<20)
		}
	}
	if !ownsCursor(person, own) {
		t.Fatal("the person drives no cursor in the place it has back")
	}
	if got := host.authority.Chain(); !slices.Equal(got, chain) {
		t.Fatalf("the host's chain is %v with the person back, want it named as before, %v", got, chain)
	}
}

// TestAStalledEndComesBackOntoTheAuthoritysWorld: one end stands still for 720 ticks while
// the rest play on, then each runs as its scheduler paces it. A guest that stood still
// takes the authority's clock in one jump, inside the horizon its epochs moved, behind a
// relay too, which sends a quiet link none. One whose host did is further ahead than a
// correction may be projected over: it waits the gap out, asking for nothing meanwhile.
func TestAStalledEndComesBackOntoTheAuthoritysWorld(t *testing.T) {
	t.Parallel()
	const stall = 720
	for _, tc := range []struct {
		name   string
		links  [][2]int
		stands int // which of them stands still
		within int
	}{
		{"the guest", [][2]int{{1, 2}}, 1, 2 * parameter.NetworkCommitLateTicks},
		{"a relay's guest", [][2]int{{1, 2}, {2, 3}}, 2, 2 * parameter.NetworkCommitLateTicks},
		{"the host", [][2]int{{1, 2}}, 0, stall + 2*parameter.NetworkPaceWindow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			apps := meshSession(t, 0x5EEDBEEF, len(tc.links)+1, tc.links)
			host, guest := apps[0], apps[len(apps)-1]
			fight, _ := shapedFightOf(t, apps, link.LinkShape{})
			host.router.Execute("speed 8") // the stall inside what a link and a silent person are given
			fight(100)
			for range stall {
				for i, a := range apps {
					if i == tc.stands {
						continue
					}
					if a.Tick(1); a == host {
						_ = host.corrections.PublishDue()
					} else {
						a.ApplyPendingCorrections()
					}
				}
			}

			made, projected := statOf(host, "snapshot.keyframes"), int64(0)
			for range tc.within {
				fight(1)
				projected = max(projected, statOf(guest, "snapshot.projected_ticks"))
			}
			made = statOf(host, "snapshot.keyframes") - made
			if ahead := int64(tickOf(guest)) - int64(tickOf(host)); ahead < -parameter.NetworkHoldTicks || ahead > parameter.NetworkHoldTicks {
				t.Fatalf("%d ticks after %s stood still the guest is %d ahead of its host", tc.within, tc.name, ahead)
			}
			if projected > parameter.SnapshotProjectTicks {
				t.Fatalf("a correction was projected over %d ticks, want %d at most", projected, parameter.SnapshotProjectTicks)
			}
			if most := int64(2 * tc.within / parameter.SnapshotFloorKeyframeTicks); made > most {
				t.Fatalf("the host made %d whole worlds in %d ticks, want %d at most, two a convergence floor", made, tc.within, most)
			}
			proofs := statOf(guest, "snapshot.corrections_hash_only")
			fight(parameter.SnapshotFloorKeyframeTicks)
			if statOf(guest, "snapshot.corrections_hash_only") == proofs || statBoolOf(guest, "snapshot.cadence_floor_breached") {
				t.Fatalf("after %s stood still the guest never proved it holds its authority's world again", tc.name)
			}
		})
	}
}

// wireBytes is what one participant has sent and received in total, which is the
// measurement the relayed path is compared against the direct one by.
func wireBytes(a *App) (manifest, shard, correction int64) {
	return statOf(a, "snapshot.manifest_bytes_sent") + statOf(a, "snapshot.manifest_bytes_received"),
		statOf(a, "snapshot.shard_bytes_sent") + statOf(a, "snapshot.shard_bytes_received"),
		statOf(a, "snapshot.correction_bytes_sent")
}

// driveCorrections publishes n corrections from the authority and lets every
// participant settle each one.
func driveCorrections(t *testing.T, apps []*App, n int) {
	t.Helper()
	advance := func() { tickAll(apps) }
	for range n {
		deliverCorrection(t, apps[0], apps[1:], advance)
	}
}

// TestARelayedParticipantKeepsTheSelectiveStream is the headline case. In the chain
// 1—2—3 participant 3 shares no link with the authority, which alone would put the
// whole session back on whole bodies for its life. Participant 2 retains what it
// forwards and answers from it, and the proof is that 3 converges through a repair 2
// served rather than through a body 1 flooded.
func TestARelayedParticipantKeepsTheSelectiveStream(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}})
	localCursors(t, apps)
	driveCorrections(t, apps, 4)

	relay, far := apps[1], apps[2]
	if got := statOf(relay, "snapshot.relay_retained"); got == 0 {
		t.Fatal("the relaying participant retained nothing to answer from")
	}
	if got := statOf(far, "snapshot.manifests_received"); got == 0 {
		t.Fatal("the relayed participant never received an index")
	}
	// The session stopped flooding whole bodies: past the warm-up the authority
	// leads with the index, and the far participant is answered by its neighbor.
	served := statOf(relay, "snapshot.relay_served")
	converged := statOf(far, "snapshot.corrections_hash_only")
	if served == 0 && converged == 0 {
		t.Fatalf("the relayed participant was neither served a repair (%d) nor proved converged (%d)",
			served, converged)
	}
	assertMeshParity(t, apps, -1)

	// The same disagreement over a direct link, for the byte comparison, reported
	// rather than asserted against a threshold.
	direct := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
	localCursors(t, direct)
	driveCorrections(t, direct, 4)

	rm, rs, rc := wireBytes(apps[2])
	dm, ds, dc := wireBytes(direct[2])
	t.Logf("relayed path: manifest %d B, shard %d B, whole bodies %d B", rm, rs, rc)
	t.Logf("direct path:  manifest %d B, shard %d B, whole bodies %d B", dm, ds, dc)
	t.Logf("relay retention footprint: %d records, %d B forwarded, %d B answered",
		statOf(relay, "snapshot.relay_retained"),
		statOf(relay, "snapshot.relay_bytes_sent"),
		statOf(relay, "snapshot.shard_bytes_sent"))

	// The claim worth asserting: a relayed session does not pay the whole-body
	// flood for every correction.
	if rc > 0 && dc > 0 && rc > 4*dc {
		t.Fatalf("the relayed path moved %d whole-body bytes against %d direct", rc, dc)
	}
}

// TestARelayThatDroppedTheManifestSaysSo is the bounded-staleness rule. A relay's
// retention is smaller than the session's history; a request naming a tick it no
// longer holds is answered in words, never with a body from another baseline.
func TestARelayThatDroppedTheManifestSaysSo(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}})
	localCursors(t, apps)
	driveCorrections(t, apps, parameter.SnapshotManifestRetention+3)

	relay, far := apps[1], apps[2]
	if got := statOf(relay, "snapshot.relay_retained"); got > parameter.SnapshotManifestRetention {
		t.Fatalf("the relay holds %d records, the bound is %d", got, parameter.SnapshotManifestRetention)
	}

	// A request naming a tick far outside the ring.
	before := statOf(relay, "snapshot.relay_unserved")
	relay.corrections.ReceiveSelective(uint8(network.MsgStateRequest), uint32(3),
		mustEncodeRequest(t, snapshot.CorrectionRequest{
			Version: snapshot.ManifestVersion, Schema: snapshot.Schema,
			Tick: 1, Run: relayRun(relay), Session: relaySession(relay),
			Term:     relay.authority.State().Term,
			Sections: []snapshot.SectionRequest{{ID: snapshot.SectionMeta, Pages: 1, Hash: []uint64{0}}},
		}))
	relay.ApplyPendingCorrections()
	if statOf(relay, "snapshot.relay_unserved") == before {
		t.Fatal("a request naming a dropped manifest was not answered with a refusal")
	}

	// The far participant degrades rather than assembling something: it takes the
	// next whole world, and nothing mixed-baseline is ever installed.
	far.ApplyPendingCorrections()
	tickAll(apps)
	driveCorrections(t, apps, 2)
	assertMeshParity(t, apps, -1)
}

func relayRun(a *App) uint64     { return a.Position().Run }
func relaySession(a *App) uint64 { return mustCaptureSession(a) }

func mustCaptureSession(a *App) (s uint64) {
	a.World().RunSafe(func() { s = a.World().Resources.Rand.Session() })
	return s
}

// meshChain renders identities as chain entries, at an address nobody dials: an
// in-process mesh's links already exist.
func meshChain(ids []link.PeerID) network.SuccessionChain {
	var out network.SuccessionChain
	for _, id := range ids {
		out = append(out, network.ChainEntry{ID: id, Addr: "mesh:7777"})
	}
	return out
}

// TestACyclicMeshTerminatesTheCorrectionFlood is the flood's own termination
// argument as a criterion. The triangle is the topology the succession chain
// builds, and every copy coming back round it was admitted, delivered and relayed
// again: the links saturated and the authority installed the world it published.
func TestACyclicMeshTerminatesTheCorrectionFlood(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}, {3, 1}})
	advance := func() { tickAll(apps) }
	const rounds = 3
	for step := range rounds {
		correctMesh(t, apps, advance, step)
	}

	if got := statOf(apps[0], "snapshot.corrections_applied"); got != 0 {
		t.Fatalf("the authority installed %d corrections of its own world", got)
	}
	for i, a := range apps {
		if got := statOf(a, "network.corrections_received"); got > rounds {
			t.Fatalf("participant %d took %d bodies off the mesh for %d corrections",
				i+1, got, rounds)
		}
	}
}

// TestAPeerLinkCarriesNoArtifacts: in the star every guest links to the authority
// and the successor link between them is a peer link. Committed epochs reach each
// guest once, on its link to the authority, and nothing crosses the peer link.
func TestAPeerLinkCarriesNoArtifacts(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
	local := localCursors(t, apps)
	for i, a := range apps {
		start := cursorPosition(a, local[i])
		a.Context().PushCrossing(event.EventCursorMoveRequest,
			&event.CursorMoveRequestPayload{Entity: local[i], X: start.X + 1, Y: start.Y})
		a.Settle()
	}
	for range 12 {
		tickAll(apps)
	}
	for _, i := range []int{1, 2} {
		if got := statOf(apps[i], "network.relay_forwarded"); got != 0 {
			t.Fatalf("participant %d forwarded %d artifacts across its peer link", i+1, got)
		}
		if got := statOf(apps[i], "network.relay_duplicates"); got != 0 {
			t.Fatalf("participant %d received %d duplicate copies", i+1, got)
		}
		if got := statOf(apps[i], "network.crossings_received"); got == 0 {
			t.Fatalf("participant %d applied no peer crossing", i+1)
		}
	}
}
