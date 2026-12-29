package app

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// settleAuthority runs the succession to a conclusion. The election is driven from
// the correction loop, so a round of ApplyPendingCorrections plus one tick is one
// round of report and handoff. The session stands frozen meanwhile, so the bound is
// two windows on the wall clock: past them the instances have fallen back to local
// continuation, which is a conclusion several of these tests are about.
func settleAuthority(t *testing.T, apps []*App, done func() bool) bool {
	t.Helper()
	windows := 2*parameter.NetworkSuccessionWindow + time.Second
	for deadline := time.Now().Add(windows); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, a := range apps {
			a.ApplyPendingCorrections()
		}
		if done() {
			return true
		}
		tickAll(apps)
	}
	for _, a := range apps {
		a.ApplyPendingCorrections()
	}
	return done()
}

// closeParticipant drops one instance's transport, which is what every survivor
// observes as the departure that opens a succession.
func closeParticipant(a *App) {
	a.World().RunSafe(func() {
		if p, ok := a.World().Resources.Network.Port.(*link.MeshPort); ok {
			_ = p.Close()
		}
	})
}

// boolOf reads one boolean telemetry cell.
func boolOf(a *App, key string) (v bool) {
	a.World().RunSafe(func() { v = a.World().Resources.Status.Bools.Get(key).Load() })
	return v
}

// authorityOf is one instance's view of who is authoring.
func authorityOf(a *App) converge.AuthorityReport { return a.authority.State() }

// primeRetention gives every participant a retained authoritative record, which is
// the succession's eligibility evidence. Without one nothing is electable, which is
// itself a case below.
func primeRetention(t *testing.T, apps []*App) {
	t.Helper()
	advance := func() { tickAll(apps) }
	deliverCorrection(t, apps[0], apps[1:], advance)
	for _, a := range apps {
		if r := authorityOf(a); r.Retained == 0 {
			t.Fatalf("participant %d retained nothing to be elected on", r.Local)
		}
	}
}

// TestSuccessionElectsOneParticipantOnEverySurvivor is the migration criterion.
//
// The successor has to be a function of the chain and who went rather than of who
// noticed the loss first, or two survivors would adopt two different authorities
// and the session would have forked while appearing not to.
func TestSuccessionElectsOneParticipantOnEverySurvivor(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}, {1, 3}})
	localCursors(t, apps)
	primeRetention(t, apps)

	before := authorityOf(apps[1])
	if before.Term != network.FirstTerm || before.Authority != 1 {
		t.Fatalf("before the loss the session runs term %d under participant %d",
			before.Term, before.Authority)
	}

	closeParticipant(apps[0])
	survivors := apps[1:]
	if !settleAuthority(t, survivors, func() bool {
		return authorityOf(survivors[0]).Term > network.FirstTerm &&
			authorityOf(survivors[1]).Term > network.FirstTerm
	}) {
		t.Fatalf("no succession: participant 2 holds %+v, participant 3 holds %+v",
			authorityOf(survivors[0]), authorityOf(survivors[1]))
	}

	for i, a := range survivors {
		got := authorityOf(a)
		if got.Term != network.FirstTerm+1 {
			t.Fatalf("participant %d entered term %d, want exactly one increment",
				i+2, got.Term)
		}
		// The chain's first candidate, not the first to notice: both survivors
		// read the same list.
		if got.Authority != 2 {
			t.Fatalf("participant %d elected participant %d, want the first candidate",
				i+2, got.Authority)
		}
		if got.Fork {
			t.Fatalf("participant %d forked instead of adopting the handoff", i+2)
		}
	}
	if boolOf(survivors[0], "network.host_lost") {
		t.Fatal("the successor still reports the host as lost")
	}
	if got := statOf(survivors[0], "network.migrations"); got != 1 {
		t.Fatalf("participant 2 counted %d handoffs, want exactly one", got)
	}
	if !survivors[0].authority.State().Authoring() {
		t.Fatal("the first candidate does not consider itself the authority")
	}
	if survivors[1].authority.State().Authoring() {
		t.Fatal("a participant that was not elected considers itself the authority")
	}
}

// TestASessionStandsStillWhileItsHostChanges: every survivor stops when it sees its
// host go and takes no tick until the successor resumes, which waits for the notice
// of a survivor slow to see the loss; the successor's first tick then runs the rest.
func TestASessionStandsStillWhileItsHostChanges(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {1, 4}, {2, 3}, {2, 4}, {3, 4}})
	localCursors(t, apps)
	primeRetention(t, apps)
	at := apps[1].Position().Tick
	closeParticipant(apps[0])
	quick, slow := apps[1:3], apps[3]
	if !settleAuthority(t, quick, func() bool { return authorityOf(quick[1]).Authority == 2 }) {
		t.Fatalf("participant 3 never followed participant 2: %+v", authorityOf(quick[1]))
	}
	for range 4 {
		tickAll(quick)
	}
	for i, a := range quick {
		if got := a.Position().Tick; got != at {
			t.Fatalf("participant %d ran to tick %d while participant 4 had not seen the loss", i+2, got)
		}
	}
	slow.ApplyPendingCorrections()
	for range 4 {
		tickAll(apps[1:])
	}
	for i, a := range apps[1:] {
		if a.Context().TimeCtl.Held() || a.Position().Tick <= at {
			t.Fatalf("participant %d: held %v at tick %d, want running past %d",
				i+2, a.Context().TimeCtl.Held(), a.Position().Tick, at)
		}
	}
}

// TestASurvivorIsCarriedWhereItsReportNames: a survivor that follows the next host
// through its relay names that relay in its report, which its host resumes on, so it is
// heard on the relay's link alone from there, with no artifact of its read yet.
func TestASurvivorIsCarriedWhereItsReportNames(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {2, 3}, {3, 4}}, 2, 3)
	localCursors(t, apps)
	primeRetention(t, apps)

	closeParticipant(apps[0])
	next, survivors := apps[1], apps[1:]
	if !settleAuthority(t, survivors, func() bool {
		return next.authority.State().Authoring() && !next.Context().TimeCtl.Held()
	}) {
		t.Fatalf("participant 2 never resumed the session: %+v", authorityOf(next))
	}
	var on uint32
	next.World().RunSafe(func() {
		for _, sys := range next.World().Systems() {
			if c, ok := sys.(interface{ Carrier(uint32) uint32 }); ok {
				on = c.Carrier(4)
			}
		}
	})
	if on != 3 {
		t.Fatalf("as participant 2 resumes, participant 4, behind participant 3, is carried on link %d, want 3", on)
	}
}

// TestASurvivorIsHeardOnALinkReopened: a survivor whose link to the next host dropped and
// came back follows that host, in the place it had and with what its cursor held: whether
// the next host marked it for a host that crossed nothing, crossed it out as it took the
// term, or plays on with it a Wraith by the time the link is back.
func TestASurvivorIsHeardOnALinkReopened(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		n     int
		links [][2]int
		chain []link.PeerID
		until func(next *App) bool // the link stays down until; nil has it back ahead of the loss
	}{
		{"marked", 3, [][2]int{{1, 2}, {2, 3}, {3, 1}}, nil, nil},
		{"crossed out", 3, [][2]int{{1, 2}, {2, 3}, {1, 3}}, nil,
			func(next *App) bool { return next.authority.State().Authoring() }},
		{"a Wraith", 4, [][2]int{{1, 2}, {1, 3}, {1, 4}, {2, 3}, {2, 4}}, []link.PeerID{2, 4, 3},
			func(next *App) bool { return wraithIn(next, 2) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			apps := meshSession(t, 0x5EEDBEEF, c.n, c.links, c.chain...)
			own := localCursors(t, apps)[2]
			next, survivor := apps[1], apps[2]
			survivor.World().RunSafe(func() {
				survivor.World().Components.Energy.SetComponent(own, component.EnergyComponent{Current: 1 << 20})
			})
			primeRetention(t, apps)
			for range 2 * parameter.NetworkSyncTicks { // its last sync is what a place given back holds
				tickAll(apps)
			}
			group := func(done func() bool) {
				for range parameter.NetworkSuccessionTicks {
					if err := next.corrections.PublishDue(); err != nil {
						t.Fatalf("publish: %v", err)
					}
					for _, a := range apps[1:] {
						a.ApplyPendingCorrections()
					}
					tickAll(apps[1:])
				}
				settleAuthority(t, apps[1:], done)
			}
			cut := transportOf(t, next)
			if c.until == nil {
				cut.Disconnect(3)
				for range 2 * parameter.NetworkBarrierDelayTicks {
					tickAll(apps)
				}
				cut.Mesh().Peer(2, 3)
				tickAll(apps)
				closeParticipant(apps[0])
			} else { // the record the next host floods is lost with the link
				transportOf(t, survivor).SetShape(link.LinkShape{LossEvery: 1})
				closeParticipant(apps[0])
				settleAuthority(t, []*App{next}, func() bool { return next.authority.State().Authoring() })
				cut.Disconnect(3)
				settleAuthority(t, apps[1:], func() bool { return c.until(next) })
				transportOf(t, survivor).SetShape(link.LinkShape{})
				cut.Mesh().Peer(2, 3)
			}
			group(func() bool { return authorityOf(survivor).Authority == 2 && !survivor.Context().TimeCtl.Held() })
			group(func() bool { return true })

			if got := authorityOf(survivor); got.Authority != 2 || got.Term != network.FirstTerm+1 || got.Fork {
				t.Fatalf("the survivor holds term %d under participant %d, fork %t; want the next host's", got.Term, got.Authority, got.Fork)
			}
			for i, a := range apps[1:] {
				if !wraithIn(a, 0) || wraithIn(a, 1) || wraithIn(a, 2) {
					t.Errorf("participant %d holds Wraiths %t %t %t by slot, want the lost host's alone",
						i+2, wraithIn(a, 0), wraithIn(a, 1), wraithIn(a, 2))
				}
				var energy int64
				a.World().RunSafe(func() {
					held, _ := a.World().Components.Energy.GetComponent(own)
					energy = held.Current
				})
				if energy < 1<<19 {
					t.Errorf("participant %d reads the survivor's energy as %d, want what it held", i+2, energy)
				}
			}
			at := cursorPosition(next, own)
			survivor.Context().PushCrossing(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{Entity: own, X: at.X + 3, Y: at.Y})
			survivor.Settle()
			group(func() bool { return true })
			if got := cursorPosition(next, own); got.X != at.X+3 {
				t.Errorf("the survivor's move leaves it at %v on the next host, want 3 past %v", got, at)
			}
		})
	}
}

// TestAPersonToldNothingOfItsNextHostAsksForItsRecord: a relay that took the term over,
// none of what it sent of that having come, brings its index next. The person it carries
// asks it for the record and has no way up until that comes, and follows it then.
func TestAPersonToldNothingOfItsNextHostAsksForItsRecord(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}}, 2)
	localCursors(t, apps)
	primeRetention(t, apps)

	relay, person := apps[1], apps[2]
	transportOf(t, person).SetShape(link.LinkShape{LossEvery: 1})
	closeParticipant(apps[0])
	if !settleAuthority(t, apps[1:2], func() bool { return relay.authority.State().Authoring() }) {
		t.Fatalf("the relay took no term over: %+v", authorityOf(relay))
	}
	person.ApplyPendingCorrections()
	transportOf(t, person).SetShape(link.LinkShape{})
	if got := authorityOf(person); got.Authority != 1 || got.Migrating {
		t.Fatalf("told nothing, the person holds %+v, want its lost host still", got)
	}

	if err := relay.corrections.Publish(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	person.ApplyPendingCorrections()
	if person.membership.Reaches() {
		t.Fatal("the relay that brought a later term is the person's way up with no record of it")
	}
	relay.ApplyPendingCorrections()
	person.ApplyPendingCorrections()
	if got := authorityOf(person); got.Authority != 2 || got.Fork || !person.membership.Reaches() {
		t.Fatalf("answered, the person holds %+v with a way up %t, want its relay's term", got, person.membership.Reaches())
	}
}

// TestAPersonCutOffHearsOfItsNextHostFromWhomeverCarriesIt: a person whose relay went with
// their host, and that heard of the relay alone, has no walk open. Linked to a guest that
// relays for others once that one follows the next host, it is told of that host by it and
// follows it there, and never goes on alone.
func TestAPersonCutOffHearsOfItsNextHostFromWhomeverCarriesIt(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EED0A, 5, [][2]int{{1, 2}, {1, 3}, {1, 4}, {2, 5}, {3, 4}}, 3)
	localCursors(t, apps)
	primeRetention(t, apps)
	group, carrier, person := apps[2:], apps[3], apps[4]
	carrier.ctx.Relaying.Store(true)
	closeParticipant(apps[1])
	closeParticipant(apps[0])
	if !settleAuthority(t, group[:2], func() bool { return authorityOf(carrier).Authority == 3 && !carrier.Context().TimeCtl.Held() }) {
		t.Fatalf("the carrier holds %+v, want the next host", authorityOf(carrier))
	}
	transportOf(t, carrier).Mesh().Peer(4, 5)
	if !settleAuthority(t, group, func() bool {
		_ = group[0].corrections.PublishDue()
		return authorityOf(person).Authority == 3 || authorityOf(person).Fork
	}) || authorityOf(person).Fork || !person.membership.Reaches() {
		t.Fatalf("the person holds %+v, a way up %t; want the next host, through its carrier", authorityOf(person), person.membership.Reaches())
	}
}

// TestTheFirstGuestSucceedsAHostThatLeaves is the case every real session is, and the
// one a quorum rule could never serve: one survivor out of a roster of two is a
// majority of nothing, so under a vote it could only fork — a guest playing on with a
// host cursor nobody would move again. The roster rule names it, and it continues the
// session as its own host.
func TestTheFirstGuestSucceedsAHostThatLeaves(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 2, [][2]int{{1, 2}})
	localCursors(t, apps)
	primeRetention(t, apps)
	host, guest := apps[0], apps[1]

	closeParticipant(host)
	settleAuthority(t, []*App{guest}, func() bool { return authorityOf(guest).Authority == 2 })

	got := authorityOf(guest)
	if got.Authority != 2 || got.Local != 2 {
		t.Fatalf("the sole survivor did not take the term: %+v", got)
	}
	if got.Fork {
		t.Fatal("the successor reports itself as a local fork")
	}
	if got.Term != network.FirstTerm+1 {
		t.Fatalf("the successor entered term %d, want exactly one increment", got.Term)
	}
	if !guest.authority.State().Authoring() {
		t.Fatal("the successor does not consider itself the authority")
	}
	if boolOf(guest, "network.host_lost") {
		t.Fatal("the successor still reports the host as lost")
	}

	// And it plays on with the host's place waiting as a Wraith for its player: the
	// predecessor's departure is the successor's first act under the term.
	for range 2*parameter.NetworkSuccessionTicks + 4 {
		guest.Tick(1)
		guest.ApplyPendingCorrections()
	}
	var own core.Entity
	guest.World().RunSafe(func() { own = guest.World().Resources.Player.Slot(1) })
	if own == 0 {
		t.Fatal("the successor dropped its own cursor")
	}
	if !wraithIn(guest, 0) {
		t.Fatal("the host's place does not wait as a Wraith")
	}
}

// TestAGuestLeavesAHostThatStallsAndKeepsOneThatIsSlow: a host whose loop stands still, its
// port answering all the while, is lost to its guest a silent link's wait on, and the guest
// takes the session over. One at 30% of its rate is not, however long its guest's floor
// stands breached, since its epochs keep coming.
func TestAGuestLeavesAHostThatStallsAndKeepsOneThatIsSlow(t *testing.T) {
	t.Parallel()
	const window = int(parameter.NetworkLinkDeadAfter / parameter.GameUpdateInterval)
	apps := meshSession(t, stormWorldSeed, 2, [][2]int{{1, 2}})
	guest := apps[1]
	fight, _ := pacedFightOf(t, apps, link.LinkShape{LatencyTicks: 1})
	breached := 0
	for range 12 * window {
		if fight(30, 1); statBoolOf(guest, "snapshot.cadence_floor_breached") {
			breached++
		}
	}
	if got := authorityOf(guest); breached < window || got.Authority != 1 || got.Fork || !transportOf(t, guest).Connected(1) {
		t.Fatalf("beside a slow host, its floor breached at %d of %d intervals, the guest holds %+v; want %d at least and its host",
			breached, 12*window, got, window)
	}

	fight(100, 4*window)
	if statBoolOf(guest, "snapshot.cadence_floor_breached") {
		t.Fatal("beside a host back at its rate the guest's floor stands breached")
	}
	fight(0, window/2)
	if got := authorityOf(guest); got.Authority != 1 || !transportOf(t, guest).Connected(1) {
		t.Fatalf("half the wait into its host's stall the guest holds %+v; want its host", got)
	}
	fight(0, 2*window)
	if got := authorityOf(guest); got.Authority != 2 || got.Term != network.FirstTerm+1 {
		t.Fatalf("past the wait beside a host that stalled the guest holds %+v; want the next term, its own", got)
	}
}

// stands has the wall pass for a session some of whose loops may stand: every port answers its
// probes, each round trip long enough to be counted, and every run its session frames, and each
// of ticking takes the ticks its clock gives it. It ends once done holds, and reports whether
// it did within d.
func stands(t *testing.T, d time.Duration, apps, ticking []*App, done func() bool) bool {
	t.Helper()
	for _, a := range apps {
		transportOf(t, a).SetShape(link.LinkShape{LatencyTicks: 2})
	}
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		for _, a := range apps {
			transportOf(t, a).Drain(nil)
			if a.World().IsSessionCoordinator() && a.corrections.PublishDue() != nil {
				t.Fatal("a round not published")
			}
			a.ApplyPendingCorrections()
		}
		if done() {
			return true
		}
		tickAll(ticking)
	}
	return false
}

// TestAGroupLeavesANextHostThatStopsAndKeepsOneThatIsPaused: a survivor that took the next
// host's record stands until that one plays, and leaves it should its ticks stop first, its
// link answering: the next candidate takes the session over, and one behind that survivor
// follows on the link it had. Beside a next host its player keeps paused both stand on, as
// long as that takes, and play on with it.
func TestAGroupLeavesANextHostThatStopsAndKeepsOneThatIsPaused(t *testing.T) {
	t.Parallel()
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprintf("paused %t", paused), func(t *testing.T) {
			t.Parallel()
			apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {2, 3}, {3, 4}}, 2, 3)
			localCursors(t, apps)
			primeRetention(t, apps)
			host, next, relay, behind := apps[0], apps[1], apps[2], apps[3]
			if paused {
				mode.ExecuteCommand(host.Context(), "pause")
				for range 2 * parameter.NetworkBarrierDelayTicks {
					tickAll(apps)
				}
			}
			closeParticipant(host)
			group := []*App{relay, behind}
			if !settleAuthority(t, apps[1:], func() bool { return authorityOf(relay).Authority == 2 && authorityOf(behind).Authority == 2 }) {
				t.Fatalf("the survivors follow %d and %d; want the first candidate", authorityOf(relay).Authority, authorityOf(behind).Authority)
			}
			at := relay.Position().Tick
			moved := func() bool { return authorityOf(relay).Authority != 2 && authorityOf(behind).Authority != 2 }
			if !paused {
				if !stands(t, 3*parameter.NetworkSuccessionWindow, apps[1:], group, moved) {
					t.Fatalf("beside a next host whose ticks stopped the survivors hold %+v and %+v", authorityOf(relay), authorityOf(behind))
				}
				for _, a := range group {
					if got := authorityOf(a); got.Authority != 3 || got.Term != network.FirstTerm+2 || got.Fork {
						t.Errorf("a survivor of a next host whose ticks stopped holds %+v; want the last candidate's term", got)
					}
				}
				if !transportOf(t, behind).Connected(3) {
					t.Error("one behind a relay whose host stopped let that relay go")
				}
				if !stands(t, 2*parameter.NetworkSuccessionWindow, group, group, func() bool { return behind.Position().Tick > at+parameter.NetworkBarrierDelayTicks }) {
					t.Errorf("under its last host the group stands at tick %d, where it was at %d", behind.Position().Tick, at)
				}
				return
			}
			if stands(t, 3*parameter.NetworkSuccessionWindow, apps[1:], apps[1:], func() bool {
				return moved() || authorityOf(relay).Migrating || authorityOf(behind).Migrating || !behind.Context().TimeCtl.Held()
			}) {
				t.Fatalf("beside a paused next host the survivors hold %+v and %+v, the one behind held %t; want both standing on",
					authorityOf(relay), authorityOf(behind), behind.Context().TimeCtl.Held())
			}
			if !transportOf(t, relay).Connected(2) || !transportOf(t, behind).Connected(3) {
				t.Fatal("a survivor closed the link it hears its paused host on")
			}
			mode.ExecuteCommand(next.Context(), "pause")
			next.Settle()
			if !stands(t, parameter.NetworkSuccessionWindow, apps[1:], apps[1:], func() bool { return behind.Position().Tick > at+parameter.NetworkBarrierDelayTicks }) {
				t.Errorf("its host resumed, the group stands at tick %d, where it was at %d", behind.Position().Tick, at)
			}
		})
	}
}

// TestAGroupLeavesAHostThatStopsAsItsPauseEnds: a group stands by its host for as long as that
// one's pause lasts, and leaves it should its ticks stop as the pause ends, ahead of the epoch
// that would resume it, its link answering: the first candidate takes the session over, one
// behind a relay with the rest, and the pause, which it ends. So as a host's pause was over
// before it landed, which no round named.
func TestAGroupLeavesAHostThatStopsAsItsPauseEnds(t *testing.T) {
	t.Parallel()
	for _, stood := range []bool{true, false} {
		t.Run(fmt.Sprintf("stood %t", stood), func(t *testing.T) {
			t.Parallel()
			apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {2, 3}, {3, 4}}, 2, 3)
			localCursors(t, apps)
			primeRetention(t, apps)
			host, group := apps[0], apps[1:]
			none := func(is func(*App) bool) func() bool { return func() bool { return !slices.ContainsFunc(group, is) } }
			held := none(func(a *App) bool { return !a.Context().TimeCtl.Held() })
			plays := none(func(a *App) bool { return a.Context().TimeCtl.Held() })
			follows := none(func(a *App) bool { return authorityOf(a).Authority != 2 || authorityOf(a).Migrating })
			mode.ExecuteCommand(host.Context(), "pause")
			if stood {
				if !stands(t, parameter.NetworkSuccessionWindow, apps, apps, held) {
					t.Fatal("the group never took its host's pause")
				}
				if stands(t, 3*parameter.NetworkSuccessionWindow, apps, apps, func() bool {
					return !held() || authorityOf(group[0]).Migrating || !transportOf(t, group[0]).Connected(1) || !transportOf(t, group[2]).Connected(3)
				}) {
					t.Fatalf("beside its paused host the group holds %+v, %+v and %+v", authorityOf(group[0]), authorityOf(group[1]), authorityOf(group[2]))
				}
			} else {
				host.Settle()
			}
			mode.ExecuteCommand(host.Context(), "pause off")
			host.Settle()
			for host.Context().GetStatusMessage() != "Resumed" {
				host.Tick(1) // to where the pause lands and ends
			}
			port, in := transportOf(t, host), make([]link.Inbound, 64)
			if !stands(t, 3*parameter.NetworkSuccessionWindow, group, group, func() bool { port.Drain(in); return follows() }) {
				t.Fatalf("its host stopped as its pause ended, the group holds %+v, %+v and %+v; want the first candidate",
					authorityOf(group[0]), authorityOf(group[1]), authorityOf(group[2]))
			}
			mode.ExecuteCommand(group[0].Context(), "pause off")
			group[0].Settle()
			if !stands(t, parameter.NetworkSuccessionWindow, group, group, plays) {
				t.Error("the group stands on past its next host's end of the pause")
			}
		})
	}
}

// TestARunThatRedialsNobodyKeepsAPausedHostThatDialsItBack: a guest that redials nobody, a
// script's or a bot's, loses its link to a host under a pause, which dials it back: it ends its
// walk on that host's word that it holds, takes no term, and plays on in its place as the pause
// ends. The host took the session over, so its door's roster gives a place back.
func TestARunThatRedialsNobodyKeepsAPausedHostThatDialsItBack(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
	own := localCursors(t, apps)[2]
	primeRetention(t, apps)
	closeParticipant(apps[0])
	apps = apps[1:]
	host, guest := apps[0], apps[1]
	if !settleAuthority(t, apps, func() bool { return authorityOf(guest).Authority == 2 && !guest.Context().TimeCtl.Held() }) {
		t.Fatalf("the guest never followed its next host: %+v", authorityOf(guest))
	}
	mode.ExecuteCommand(host.Context(), "pause")
	for range 2 * parameter.NetworkBarrierDelayTicks {
		tickAll(apps)
	}
	if !host.Context().TimeCtl.Held() || !guest.Context().TimeCtl.Held() {
		t.Fatal("the session is not held")
	}
	at := guest.Position().Tick
	left := func() bool { return authorityOf(guest).Authority != 2 || guest.authority.Migrating() }
	for cut := range 2 {
		transportOf(t, guest).Disconnect(2)
		transportOf(t, host).Mesh().Peer(2, 3) // ahead of the turn it would take at once
		if !stands(t, parameter.NetworkRejoinPassInterval, apps, apps, func() bool { return guest.authority.Migrating() }) {
			t.Fatalf("cut %d opened no walk", cut+1)
		}
		if !stands(t, 3*parameter.NetworkRejoinPassInterval, apps, apps, func() bool { return !guest.authority.Migrating() }) || left() {
			t.Fatalf("cut %d: linked to its paused host again the guest holds %+v; want that host still", cut+1, authorityOf(guest))
		}
	}
	if stands(t, parameter.NetworkSuccessionWindow+2*parameter.NetworkRejoinPassInterval, apps, apps, left) {
		t.Fatalf("past its turn beside its paused host the guest holds %+v", authorityOf(guest))
	}
	if !guest.Context().TimeCtl.Held() || guest.Position().Tick != at {
		t.Fatalf("beside its paused host the guest went on to tick %d from %d", guest.Position().Tick, at)
	}
	mode.ExecuteCommand(host.Context(), "pause")
	host.Settle()
	stands(t, parameter.NetworkRejoinPassInterval, apps, apps, func() bool { return guest.Position().Tick > at+4*parameter.NetworkBarrierDelayTicks })
	if left() || guest.Position().Tick <= at || wraithIn(host, 2) || !ownsCursor(guest, own) {
		t.Errorf("its host's pause over, the guest holds %+v at tick %d from %d, a Wraith there %t, driving its cursor %t",
			authorityOf(guest), guest.Position().Tick, at, wraithIn(host, 2), ownsCursor(guest, own))
	}
}

// TestAGuestNoCandidateReachesForks: the center of a star goes and its guests share
// no link. The first candidate takes the term alone; the other guest walks the list
// without reaching it and forks once its turn is over (what a fork does with its
// place is TestAForkLetsItsPlaceGo's). The host keeps the place of each participant
// it lost as a Wraith.
func TestAGuestNoCandidateReachesForks(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {1, 3}}, 2)
	localCursors(t, apps)
	primeRetention(t, apps)

	closeParticipant(apps[0])
	successor, cutOff := apps[1], apps[2]
	survivors := []*App{successor, cutOff}
	settleAuthority(t, survivors, func() bool {
		return authorityOf(successor).Authority == 2 && authorityOf(cutOff).Fork &&
			!successor.Context().TimeCtl.Held()
	})
	if got := authorityOf(successor); got.Authority != 2 || got.Fork || got.Term != network.FirstTerm+1 {
		t.Fatalf("the first candidate did not take the next term: %+v", got)
	}
	if boolOf(successor, "network.host_lost") {
		t.Fatal("the successor still reports the authority as lost")
	}
	if got := authorityOf(cutOff); !got.Fork || got.Term != network.FirstTerm || !boolOf(cutOff, "network.host_lost") {
		t.Fatalf("the guest no candidate reached did not fork where it stood, saying so: %+v", got)
	}
	if line := cutOff.SessionSummary(); !strings.HasSuffix(line, "; Host connection lost; continuing locally from the last authoritative state") {
		t.Fatalf(":session of the fork reads %q; want it to say it continues locally", line)
	}

	for range 2*parameter.NetworkSuccessionTicks + 4 {
		tickAll(survivors)
	}
	for _, slot := range []uint8{0, 2} {
		if !wraithIn(successor, slot) {
			t.Fatalf("the host keeps no Wraith in slot %d", slot)
		}
	}
	var count int
	cutOff.World().RunSafe(func() { count = cutOff.World().Resources.Player.Count() })
	if count != 1 {
		t.Fatalf("the fork holds %d cursors, want only its own", count)
	}
}

// TestASurvivorARelayCarriesSaysItWaitsForTheNextHost: :session reads the walk on a
// survivor that learned of the loss from its relay, with no link of its own to report,
// as it does on that relay.
func TestASurvivorARelayCarriesSaysItWaitsForTheNextHost(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {3, 4}}, 2)
	localCursors(t, apps)
	primeRetention(t, apps)
	closeParticipant(apps[0])
	walking := apps[2:] // of a candidate neither reaches
	if !settleAuthority(t, walking, func() bool {
		return authorityOf(walking[0]).Migrating && authorityOf(walking[1]).Migrating
	}) {
		t.Fatalf("no walk opened: %+v, %+v", authorityOf(walking[0]), authorityOf(walking[1]))
	}
	for i, a := range walking {
		if line := a.SessionSummary(); !strings.HasSuffix(line, "; Host lost; waiting for the next host") {
			t.Errorf(":session of participant %d reads %q; want it waiting for the next host", i+3, line)
		}
	}
}

// TestAGuestWhoseLinkDroppedRedialsItsPlace: a person's run whose own link to its
// host dropped, the host still there, dials the host's door again under the key
// its place waits under; the dial the host admits back into that place is what the
// run is replaced by.
func TestAGuestWhoseLinkDroppedRedialsItsPlace(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	stopTicks := tickInBackground(host)
	t.Cleanup(func() { stopTicks(); host.Close() })
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr()}}, "default", nil)
	waitForCursors(t, host, 2)
	id := guest.membership.LocalParticipant()
	guest.World().RunSafe(func() { guest.cfg.Mode = ModePlay }) // the mode whose loop takes a rejoin on
	if !host.instance().DropParticipant(id) {
		t.Fatal("the guest's link would not drop")
	}
	// Its own place is the one its key holds, and the redial replaces the run only
	// with the dial that took it back by that key.
	var req *restartRequest
	for deadline := time.Now().Add(socketWait); req == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		req = guest.restart.Load()
	}
	if req == nil || req.Dialed == nil || uint32(req.Dialed.Offer().Assigned) != id {
		t.Fatalf("the guest was not admitted back into its own place: %+v", req)
	}
	req.Dialed.Abandon(errors.New("the test is over"))
}

// TestASuccessorTakesPlayersAsTheFirstHostDid: a guest's own port turns a join away
// while another hosts, and takes one once the guest took the session over, into its
// term and under its first host's -players. :host then opens the door it names under
// the policy the session's players hold. A survivor whose link drops under its hold
// redials it where the chain says, and is admitted back into its own place.
func TestASuccessorTakesPlayersAsTheFirstHostDid(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	host.cfg.Membership.Participants = 5
	hostMigrating(t, host)
	stopTicks := tickInBackground(host)
	stop := sync.OnceFunc(func() { stopTicks(); host.Close() })
	t.Cleanup(stop)
	successor, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr()}, Play: takingOver()}, "default", nil)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr()}, Play: takingOver()}, "default", nil)
	waitForCursors(t, host, 3)
	// The first candidate is whichever guest's port the host confirmed first.
	var chain network.SuccessionChain
	for deadline := time.Now().Add(socketWait); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if chain = guest.authority.Chain(); len(chain) == 2 && len(successor.authority.Chain()) == 2 {
			break
		}
	}
	if len(chain) != 2 {
		t.Fatalf("the guests hold the chain %v; want both of them in it", chain)
	}
	if chain[0].ID == link.PeerID(guest.membership.LocalParticipant()) {
		successor, guest = guest, successor
	}
	id := link.PeerID(successor.membership.LocalParticipant())
	door, _ := chain.Lookup(id)
	const notHosting = "this participant does not host its session"
	if _, _, err := network.DialSession(door, network.DebugConfig(link.RolePeer, "")); !errors.As(err, new(*network.Refusal)) ||
		!strings.Contains(err.Error(), notHosting) {
		t.Fatalf("a join at a guest's port while another participant hosts: %v; want %q", err, notHosting)
	}
	port := portOf(t, guest)
	for deadline := time.Now().Add(socketWait); !port.Connected(uint32(id)) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}

	stop()
	for _, a := range []*App{successor, guest} {
		for deadline := time.Now().Add(socketWait); (a.authority.Holder() != id || a.authority.Migrating()) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		}
		if a.authority.Holder() != id {
			t.Fatalf("participant %d follows %d; want the first candidate, %d (%s; %s)",
				a.membership.LocalParticipant(), a.authority.Holder(), id, a.authority.Summary(), a.SessionSummary())
		}
	}
	// Dialed once the session plays again, as a player meets it: a join whose gate
	// reads the frozen world fails if the thaw lands mid-read.
	for deadline := time.Now().Add(socketWait); successor.Context().TimeCtl.Held() && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if got := successor.membership.SessionCapacity() + 1; got != 5 {
		t.Fatalf("the successor holds the session to %d players; want its first host's -players, 5", got)
	}
	if line, want := successor.SessionSummary(), "Session hosting "+successor.reach.DeclaredAddr()+","; !strings.HasPrefix(line, want) {
		t.Fatalf(":session on the successor reads %q; want it to open %q", line, want)
	}
	player, _ := driveBot(t, Config{Membership: Membership{JoinAddress: door}}, "default", nil)
	if got := authorityOf(player); got.Authority != id || got.Term != network.FirstTerm+1 {
		t.Fatalf("a player that joined the successor holds %+v; want participant %d's term, %d", got, id, network.FirstTerm+1)
	}
	if player.authority.Fixed() {
		t.Fatal("the successor offers a session that ends with it; want the migrate policy its players hold")
	}
	waitForCursors(t, successor, 4) // the first host's Wraith among them
	// Past the floor by which its survivors report, it keeps whom it seated itself
	floor := successor.Position().Tick + parameter.NetworkSuccessionTicks + parameter.NetworkBarrierMaxDelayTicks
	waitUntil(t, func() bool { return successor.Position().Tick > floor }, "the successor past its floor")
	if joined := player.membership.LocalParticipant(); wraithIn(successor, player.membership.LocalSlot()) || !portOf(t, successor).Connected(joined) {
		t.Fatalf("past its floor the successor sent participant %d away, whom it seated after it took the term", joined)
	}

	at := freeAddress(t)
	var fixed, opened, again error
	successor.World().RunSafe(func() {
		fixed, opened = successor.ctx.SessionCtl.BeginHosting(at, AuthorityHost, ""), successor.ctx.SessionCtl.BeginHosting(at, "", "")
		again = successor.ctx.SessionCtl.HostError()
	})
	if fixed == nil || opened != nil || again == nil || !strings.Contains(again.Error(), "already hosting") {
		t.Fatalf(":host on the successor: %v under the host policy, %v under its own, then %v; "+
			"want refused, opened, already hosting", fixed, opened, again)
	}
	if line, want := successor.SessionSummary(), "Session hosting "+at+","; !strings.HasPrefix(line, want) {
		t.Fatalf(":session on the successor after :host reads %q; want it to open %q", line, want)
	}
	late, _ := driveBot(t, Config{Membership: Membership{JoinAddress: at}}, "default", nil)
	if got := authorityOf(late); got.Authority != id || got.Term != network.FirstTerm+1 || late.authority.Fixed() {
		t.Fatalf("a player that joined at the door :host opened holds %+v, pinned %t; want participant %d's term, %d, migrating",
			got, late.authority.Fixed(), id, network.FirstTerm+1)
	}
	waitForCursors(t, successor, 5)

	// Under the successor's hold the departure it crosses cannot apply, and its door
	// reads the survivor as away all the same, as its first host's does.
	gid := guest.membership.LocalParticipant()
	guest.World().RunSafe(func() { guest.cfg.Mode = ModePlay }) // the mode whose loop takes a rejoin on
	successor.World().RunSafe(func() {
		successor.ctx.PushLocal(event.EventGameHoldRequest, &event.GamePausePayload{Paused: true})
	})
	waitUntil(t, func() bool { return successor.Context().TimeCtl.Held() }, "the successor holding its session")
	if !successor.instance().DropParticipant(gid) {
		t.Fatal("the guest's link would not drop")
	}
	var req *restartRequest
	for deadline := time.Now().Add(socketWait); req == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		req = guest.restart.Load()
	}
	if req == nil || req.Dialed == nil || uint32(req.Dialed.Offer().Assigned) != gid ||
		req.Dialed.Offer().Host != id {
		t.Fatalf("the guest was not admitted back into its own place at the successor: %+v", req)
	}
	req.Dialed.Abandon(errors.New("the test is over"))
}

// TestASuccessorHostsAtItsOwnPort: :host on a successor naming the port its session
// reaches it at opens nothing more, where a second bind would only collide with it,
// and the run hosts there, behind what gates the session: it sets no passphrase.
func TestASuccessorHostsAtItsOwnPort(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	hostMigrating(t, host)
	stopTicks := tickInBackground(host)
	stop := sync.OnceFunc(func() { stopTicks(); host.Close() })
	t.Cleanup(stop)
	successor, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr()}, Play: takingOver()}, "default", nil)
	waitForCursors(t, successor, 2)
	id := link.PeerID(successor.membership.LocalParticipant())
	for deadline := time.Now().Add(socketWait); len(successor.authority.Chain()) != 1 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	stop()
	for deadline := time.Now().Add(socketWait); (successor.authority.Holder() != id || successor.authority.Migrating()) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if successor.authority.Holder() != id {
		t.Fatal("the guest did not take the session over")
	}
	port := portOf(t, successor)
	own := port.ListenAddr()
	var gate, opened, again error
	successor.World().RunSafe(func() {
		gate = successor.ctx.SessionCtl.SetPassphrase("a phrase of its own")
		opened = successor.ctx.SessionCtl.BeginHosting(own, "", "")
		again = successor.ctx.SessionCtl.HostError()
	})
	if gate == nil || !strings.Contains(gate.Error(), "keeps the passphrase") {
		t.Fatalf("a passphrase set on the successor: %v; want the session's kept", gate)
	}
	if opened != nil || again == nil || !strings.Contains(again.Error(), "already hosting") {
		t.Fatalf(":host %s on the successor: %v, then %v; want it hosting there", own, opened, again)
	}
	if line, want := successor.SessionSummary(), "Session hosting "+own+","; !strings.HasPrefix(line, want) {
		t.Fatalf(":session on the successor reads %q; want it to open %q", line, want)
	}
}

// TestAGuestThatRedialsItsLostHostTakesItsTurn: a person's run redials the host it
// lost, its place let go for the dial to prove, and is still the participant that
// place names: its turn come, it signs the record that takes the session over, and
// holds the place again.
func TestAGuestThatRedialsItsLostHostTakesItsTurn(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	hostMigrating(t, host)
	stopTicks := tickInBackground(host)
	stop := sync.OnceFunc(func() { stopTicks(); host.Close() })
	t.Cleanup(stop)
	successor, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr()}, Play: takingOver()}, "default", nil)
	waitForCursors(t, successor, 2)
	id := link.PeerID(successor.membership.LocalParticipant())
	for deadline := time.Now().Add(socketWait); len(successor.authority.Chain()) != 1 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	key := successor.membership.LocalKey()
	successor.World().RunSafe(func() { successor.cfg.Mode = ModePlay }) // the mode whose run redials
	stop()
	for deadline := time.Now().Add(socketWait); (successor.authority.Holder() != id || successor.authority.Migrating()) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if successor.authority.Holder() != id {
		t.Fatalf("the guest that redialed did not take the session over: %s", successor.authority.Summary())
	}
	// The redial ends a rejoin pass after the term is taken, and holds the place again
	// there, or the run would be left with nothing to sign with.
	time.Sleep(parameter.NetworkRejoinPassInterval + 250*time.Millisecond) // [wall] the redial's last pass
	if got := successor.membership.LocalKey(); got.ID() != key.ID() {
		t.Fatal("the successor no longer holds the key it joined with")
	}
}

// TestARunBuiltOnAnotherRunsDialOpensItsPeerLinks: a :join or a redial is dialed by
// the run it replaces, on that run's wiring; the run built on the dial signs its
// peer links with its own key all the same, so its link to the first candidate opens.
func TestARunBuiltOnAnotherRunsDialOpensItsPeerLinks(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	hostMigrating(t, host)
	stopTicks := tickInBackground(host)
	t.Cleanup(func() { stopTicks(); host.Close() })
	first, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr()}, Play: takingOver()}, "default", nil)
	waitForCursors(t, host, 2)

	cfg := runConfig{Config: Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: BotWidth, Height: BotHeight,
		Resources: resource.Options{Embedded: true}, Membership: Membership{JoinAddress: host.HostAddr()}},
		wiring: wiring{scriptedSession: true}}
	before := membership.Wiring{Places: membership.NewPlaceKeeper(nil), SignIns: membership.NewSignInKeeper(nil),
		Links: &converge.PeerLinkGate{}} // the wiring of the run the dial is made on
	d, err := membership.DialJoin(cfg.Membership, before, cfg, vlog.Default())
	if err != nil {
		t.Fatal(err)
	}
	cfg.wiring.dialed = d
	guest, _ := driveRun(t, "bot", cfg, "default", nil)
	port, candidate := portOf(t, guest), first.membership.LocalParticipant()
	waitUntil(t, func() bool { return port.Connected(candidate) }, "the guest's link to the first candidate")
}

// TestMembershipIsByteIdenticalAcrossAHandoff's other half. The
// roster, the slot assignments, the join anchor and the barrier delay are what a
// joiner adopts and what every instance builds its cursors from, so a handoff that
// changed any of them would have moved the session rather than its authority.
func TestMembershipIsByteIdenticalAcrossAHandoff(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}, {1, 3}})
	local := localCursors(t, apps)
	primeRetention(t, apps)

	type membership struct {
		roster  []network.RosterEntry
		anchor  string
		cursors []uint64
	}
	read := func(a *App) membership {
		held := a.authority.State()
		m := membership{roster: held.Roster, anchor: held.Anchor.Anchor.ScenarioID}
		a.World().RunSafe(func() {
			for slot := range len(apps) {
				m.cursors = append(m.cursors, uint64(a.World().Resources.Player.Slot(uint8(slot))))
			}
		})
		return m
	}
	before := make([]membership, len(apps))
	for i, a := range apps {
		before[i] = read(a)
	}

	closeParticipant(apps[0])
	survivors := apps[1:]
	if !settleAuthority(t, survivors, func() bool {
		return authorityOf(survivors[0]).Term > network.FirstTerm &&
			authorityOf(survivors[1]).Term > network.FirstTerm
	}) {
		t.Fatal("no succession")
	}

	for i, a := range survivors {
		got, want := read(a), before[i+1]
		if len(got.roster) != len(want.roster) {
			t.Fatalf("survivor %d holds %d roster entries, held %d", i+2, len(got.roster), len(want.roster))
		}
		for j := range got.roster {
			if got.roster[j] != want.roster[j] {
				t.Fatalf("survivor %d roster entry %d moved: %+v, was %+v",
					i+2, j, got.roster[j], want.roster[j])
			}
		}
		if got.anchor != want.anchor {
			t.Fatalf("survivor %d anchor moved: %q, was %q", i+2, got.anchor, want.anchor)
		}
		for slot := range got.cursors {
			if got.cursors[slot] != want.cursors[slot] {
				t.Fatalf("survivor %d slot %d cursor moved from %d to %d",
					i+2, slot, want.cursors[slot], got.cursors[slot])
			}
		}
		if !ownsCursor(a, local[i+1]) {
			t.Fatalf("survivor %d stopped simulating its own cursor across the handoff", i+2)
		}
	}
}

// TestASuccessorGivesNoIdentityAnArrivalHolds: an arrival its lost host crossed holds its
// identity and slot at the successor, whose record is read off the cursors and names nobody
// there: still scheduled, it applies behind the handoff into a place no newcomer was given,
// under its own key; named by the chain alone, as one only another survivor heard, its
// identity is given to nobody until a floor after play resumed, and then to the next. One
// whose run reported to that host before its arrival applied stays in past the floor, and one
// that said nothing waits as a Wraith.
func TestASuccessorGivesNoIdentityAnArrivalHolds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		chain []link.PeerID
		slot  uint8 // the first newcomer's
		heard bool
	}{"scheduled": {chain: []link.PeerID{2, 3}, slot: 4}, "scheduled, and heard": {chain: []link.PeerID{2, 3}, slot: 4, heard: true},
		"named by the chain": {chain: []link.PeerID{2, 3, 4}, slot: 3}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}}, tc.chain...)
			own := localCursors(t, apps)[1]
			host, next, scheduled := apps[0], apps[1], len(tc.chain) == 2
			next.World().RunSafe(func() { // no defeat, whose new game starts the floor over
				next.World().Components.Energy.SetComponent(own, component.EnergyComponent{Current: 1 << 20})
			})
			primeRetention(t, apps)
			key := network.NewKey()
			came := network.RosterEntry{ID: 4, Slot: 3, Key: key.ID()}
			if scheduled {
				host.World().RunSafe(func() {
					host.World().PushEventFull(event.EventParticipantJoined, &event.ParticipantJoinedPayload{
						Participant: uint32(came.ID), Slot: came.Slot, Key: came.Key}, event.OriginSession, core.DomainPlayer)
				})
				host.Tick(1)
			}
			closeParticipant(host)
			if tc.heard {
				settleAuthority(t, apps[1:], func() bool { return next.authority.State().Authoring() })
				said, _ := network.EncodeAuthorityReport(network.AuthorityReport{Term: network.FirstTerm + 1, From: came.ID, Host: 2}.Sign(key))
				next.authority.Receive(uint8(network.MsgAuthorityReport), uint32(came.ID), said)
			}
			if !settleAuthority(t, apps[1:], func() bool { return next.authority.State().Authoring() && !next.Context().TimeCtl.Held() }) {
				t.Fatalf("participant 2 took no session over: %+v", authorityOf(next))
			}
			if got := next.membership.WorldRoster(); len(got) != 3 {
				t.Fatalf("the successor takes over %+v; want no cursor for the arrival", got)
			}
			if offer := seatOnPipe(t, next); offer.Assigned != 5 || assignedSlot(offer) != tc.slot {
				t.Fatalf("the first newcomer is given identity %d and slot %d; want 5 and %d", offer.Assigned, assignedSlot(offer), tc.slot)
			}
			for range parameter.NetworkSuccessionTicks + 2*parameter.NetworkBarrierDelayTicks {
				tickAll(apps[1:])
				next.ApplyPendingCorrections()
			}
			offer := seatOnPipe(t, next)
			if !scheduled {
				if offer.Assigned != came.ID {
					t.Fatalf("past the floor a newcomer is given identity %d; want the one nobody came under, %d", offer.Assigned, came.ID)
				}
				return
			}
			held, _ := offer.Entry(came.ID)
			i := slices.IndexFunc(next.membership.WorldRoster(), func(p network.RosterEntry) bool { return p.ID == came.ID && p.Key == came.Key })
			if away := held.Away; away == tc.heard {
				t.Fatalf("past the floor the arrival's place waits %t, its run heard %t", away, tc.heard)
			}
			if held.Away = false; held != came || i < 0 {
				t.Fatalf("the arrival applied as %+v, its place offered as %+v; want %+v", next.membership.WorldRoster(), held, came)
			}
		})
	}
}

// TestALostDedicatedHostsBotsLeaveNoPlaceTaken: a host that drove no cursor has no place to
// come back to, so where it is lost its bots go with it for good, and a newcomer at its
// successor is given a slot no cursor holds.
func TestALostDedicatedHostsBotsLeaveNoPlaceTaken(t *testing.T) {
	t.Parallel()
	apps := meshRostered(t, Config{Seed: 0x5EEDBEEF, Width: 120, Height: 40}, 4, [][2]int{{1, 2}, {1, 3}, {1, 4}, {2, 4}}, func(r []network.RosterEntry) {
		r[0].Slot, r[1].Slot, r[2].Slot, r[3].Slot = parameter.NoPlayerSlot, 0, 1, 2
		r[2].Holder, r[2].Bot = 1, true
	}, 2)
	primeRetention(t, apps)
	next, group := apps[1], []*App{apps[1], apps[3]}
	closeParticipant(apps[2])
	closeParticipant(apps[0])
	if !settleAuthority(t, group, func() bool {
		return next.authority.State().Authoring() && !slices.ContainsFunc(group, func(a *App) bool { return cursorIn(a, 1) })
	}) {
		t.Fatalf("with its host gone for good, participant 2 holds %+v and the roster %+v; want the host's term and no bot of its", authorityOf(next), next.membership.WorldRoster())
	}
	if offer := seatOnPipe(t, next); cursorIn(next, assignedSlot(offer)) {
		t.Fatalf("a newcomer is given slot %d, which a cursor holds", assignedSlot(offer))
	}
}

// seatOnPipe seats a newcomer at a's own port, which a mesh opens none of, over a stream
// in memory, and returns its offer.
func seatOnPipe(t *testing.T, a *App) network.SessionOffer {
	t.Helper()
	accept, _ := a.membership.GuestDoor()
	near, far := link.Pipe()
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.Dial = func() (net.Conn, error) { return far, nil }
	go func() { _, _ = accept(near) }()
	pending, offer, err := network.DialSession("", cfg)
	if err != nil {
		t.Fatalf("a newcomer's dial: %v", err)
	}
	t.Cleanup(func() { _ = pending.Close() })
	return offer
}

// TestAJoinerDialingMidHandoffIsRefused is the admission half. A dial that lands
// mid-succession must not be half-admitted into a term about to end, holding a
// slot the next host's record does not carry from an authority that stopped
// publishing. The refusal is one the joiner retries, as an ordinary join the
// mid-run gate criteria pin.
func TestAJoinerDialingMidHandoffIsRefused(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	hosting := func(seed uint64) *App {
		host := mustHeadless(t, seed, 120, 40)
		t.Cleanup(host.Close)
		tickUntilCursor(t, host)
		host.Tick(20)
		hostMigrating(t, host)
		return host
	}
	host := hosting(0x3017)
	addr := host.HostAddr()

	// A session this instance follows rather than authors, and then the loss of
	// whoever was authoring it: the succession opens on the real path, and this
	// instance's turn passes with nothing retained to author from, the walk open for
	// its window. What is being tested is the admission gate, which reads "is a
	// succession running" rather than "who went".
	follow := func(a *App, o network.SessionOffer) {
		t.Helper()
		a.authority.Open(o, o.Assigned)
		a.World().RunSafe(func() { a.world.Resources.Network.OnPeerLost(uint32(o.Host)) })
		a.ApplyPendingCorrections()
		if !a.authority.Migrating() {
			t.Fatal("losing the authority opened no succession")
		}
	}
	handoff := &network.Refusal{Code: network.RefusalHandoff}
	follow(host, network.SessionOffer{
		Anchor: host.JoinAnchor(), Host: 2, Assigned: engine.CoordinatorParticipant,
		Term:   network.FirstTerm,
		Roster: []network.RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 1}},
		Chain:  network.SuccessionChain{{ID: engine.CoordinatorParticipant, Addr: addr}},
	})
	_, _, err := network.DialSession(addr, network.DebugConfig(link.RolePeer, ""))
	if err == nil {
		t.Fatal("a dial that landed mid-succession was admitted")
	}
	if !errors.Is(err, handoff) {
		t.Fatalf("the refusal is not distinguishable: %v", err)
	}

	// A guest's own port, which takes joins once its guest hosts, refuses the same.
	// A guest retained what it installed, so the walk it is told of names its host
	// as the one candidate, whose turn is the one that runs: the authority it lost
	// was reached through a relay, so nothing is redialed first.
	other := hosting(fixtureSeed)
	t.Cleanup(tickInBackground(other))
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: other.HostAddr()}, Play: takingOver()}, "default", nil)
	joined := func() bool {
		return guest.authority.Holder() == engine.CoordinatorParticipant && guest.authority.Local() != 0
	}
	waitUntil(t, joined, "the guest to join")
	follow(guest, network.SessionOffer{
		Anchor: guest.JoinAnchor(), Host: 9, Assigned: link.PeerID(guest.membership.LocalParticipant()), Relay: 8,
		Term:  network.FirstTerm,
		Chain: network.SuccessionChain{{ID: engine.CoordinatorParticipant, Addr: other.HostAddr()}},
	})
	if _, _, err := network.DialSession(portOf(t, guest).ListenAddr(), network.DebugConfig(link.RolePeer, "")); !errors.Is(err, handoff) {
		t.Fatalf("a guest's port mid-succession refuses with %v; want the handoff refusal", err)
	}
}

// TestTheFirstCorrectionAfterAHandoffIsHashOnly, and the reason
// the successor seeds its baseline from what it already installed rather than
// capturing afresh: a session that answered a migration with a keyframe to every
// survivor would spend the most expensive frame it has at the moment it can least
// afford one.
func TestTheFirstCorrectionAfterAHandoffIsHashOnly(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 3, [][2]int{{1, 2}, {2, 3}, {1, 3}})
	localCursors(t, apps)
	primeRetention(t, apps)
	for range 3 {
		deliverCorrection(t, apps[0], apps[1:], func() { tickAll(apps) })
	}

	closeParticipant(apps[0])
	survivors := apps[1:]
	if !settleAuthority(t, survivors, func() bool {
		return authorityOf(survivors[0]).Term > network.FirstTerm &&
			authorityOf(survivors[1]).Term > network.FirstTerm
	}) {
		t.Fatal("no succession")
	}
	successor, follower := survivors[0], survivors[1]

	// Measured from the moment the handoff is adopted: what the first correction
	// under the new term actually costs the participant that follows it.
	base := struct{ manifest, request, shard, body, keyframes, hashOnly int64 }{
		manifest:  statOf(follower, "snapshot.manifest_bytes_received"),
		request:   statOf(follower, "snapshot.request_bytes"),
		shard:     statOf(follower, "snapshot.shard_bytes_received"),
		body:      statOf(successor, "snapshot.correction_bytes_sent"),
		keyframes: statOf(successor, "snapshot.keyframes"),
		hashOnly:  statOf(follower, "snapshot.corrections_hash_only"),
	}

	advance := func() { tickAll(survivors) }
	deliverCorrection(t, successor, []*App{follower}, advance)

	manifest := statOf(follower, "snapshot.manifest_bytes_received") - base.manifest
	request := statOf(follower, "snapshot.request_bytes") - base.request
	shard := statOf(follower, "snapshot.shard_bytes_received") - base.shard
	body := statOf(successor, "snapshot.correction_bytes_sent") - base.body
	keyframes := statOf(successor, "snapshot.keyframes") - base.keyframes

	t.Logf("first correction after the handoff: index out %d B, answer back %d B, repair %d B, whole bodies %d B",
		manifest, request, shard, body)

	// Adoption is not a keyframe storm. The successor seeds its baseline from the
	// capture every survivor already installed, so the first correction under the
	// new term is an ordinary indexed one — and what it repairs is bounded by the
	// one thing the handoff itself changed, which is the roster.
	if keyframes != 0 {
		t.Fatalf("the successor published %d keyframes on its first correction", keyframes)
	}
	if body != 0 {
		t.Fatalf("the successor published %d whole-body bytes on its first correction", body)
	}
	if shard > 8<<10 {
		t.Fatalf("the first repair after the handoff moved %d bytes, want the roster change and no more", shard)
	}

	// Once the departure the handoff produced has applied on both, the exchange is
	// hash-only: an index out and an ack back and no state at all.
	converged := false
	var idx, ack int64
	for range 4 {
		was := struct{ manifest, request, shard, body, hashOnly int64 }{
			manifest: statOf(follower, "snapshot.manifest_bytes_received"),
			request:  statOf(follower, "snapshot.request_bytes"),
			shard:    statOf(follower, "snapshot.shard_bytes_received"),
			body:     statOf(successor, "snapshot.correction_bytes_sent"),
			hashOnly: statOf(follower, "snapshot.corrections_hash_only"),
		}
		deliverCorrection(t, successor, []*App{follower}, advance)
		idx = statOf(follower, "snapshot.manifest_bytes_received") - was.manifest
		ack = statOf(follower, "snapshot.request_bytes") - was.request
		if statOf(follower, "snapshot.corrections_hash_only") > was.hashOnly &&
			statOf(follower, "snapshot.shard_bytes_received") == was.shard &&
			statOf(successor, "snapshot.correction_bytes_sent") == was.body {
			converged = true
			break
		}
	}
	if !converged {
		t.Fatal("the exchange never reached hash-only after the handoff")
	}
	t.Logf("converged exchange under the new term: index out %d B, ack back %d B", idx, ack)
	// The cost gate measures the converged exchange at about 1.5 KiB on the storm world; this
	// fixture is smaller. The assertion is that it is bounded by an index and an
	// ack rather than that it hits a number.
	if total := idx + ack; total == 0 || total > 4<<10 {
		t.Fatalf("the converged exchange moved %d bytes, want a bounded index and ack", total)
	}
}

// TestSelectiveApplyKeepsItsExclusionsAcrossAHandoffAndARelay is the invariant that must
// not regress. A successor authors the Shared domain and nothing else: whatever it sends a
// guest, on a link or through a relay, leaves the owner-authored cells of every cursor
// (D-13) and the Player domain as that guest holds them.
func TestSelectiveApplyKeepsItsExclusionsAcrossAHandoffAndARelay(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {2, 3}, {3, 4}})
	local := localCursors(t, apps)
	primeRetention(t, apps)

	closeParticipant(apps[0])
	survivors := apps[1:]
	if !settleAuthority(t, survivors, func() bool {
		return !slices.ContainsFunc(survivors, func(a *App) bool { return authorityOf(a).Term == network.FirstTerm })
	}) {
		t.Fatal("no succession")
	}
	successor, guests, advance := survivors[0], survivors[1:], func() { tickAll(survivors) }
	// A swarm's row stands beside the cursors' in a store their owners author
	successor.Context().PushCrossing(event.EventSwarmSpawnRequest, &event.SwarmSpawnRequestPayload{X: 40, Y: 20})
	deliverCorrection(t, successor, guests, advance)

	energy := func(a *App, e core.Entity) int64 {
		var out component.EnergyComponent
		a.World().RunSafe(func() { out, _ = a.World().Components.Energy.GetComponent(e) })
		return out.Current
	}
	mirrors := func(a *App, e core.Entity) (ok bool) {
		a.World().RunSafe(func() { ok = a.World().Components.Combat.HasEntity(e) })
		return ok
	}
	players := func(a *App) (n int) {
		a.World().RunSafe(func() {
			for _, e := range a.World().Positions.Entities() {
				if e.Domain() == core.DomainPlayer {
					n++
				}
			}
		})
		return n
	}
	authored := int64(100)
	for i, g := range guests {
		own, who := local[2+i], 3+i
		// kept corrects g with no tick since its own cell moved, for no owner sync to have told of
		kept := func(what string, correct func()) {
			t.Helper()
			advance()
			authored++
			g.World().RunSafe(func() {
				c, _ := g.World().Components.Energy.GetPtr(own)
				c.Current = authored
			})
			want := players(g)
			if energy(successor, own) == authored {
				t.Fatalf("participant %d: the successor holds the cell it has yet to be told of", who)
			}
			correct()
			if got := energy(g, own); got != authored {
				t.Errorf("participant %d: %s set its own energy to %d, it authored %d", who, what, got, authored)
			}
			if got := players(g); got != want {
				t.Errorf("participant %d: %s moved its player-domain population from %d to %d", who, what, want, got)
			}
			if !mirrors(g, local[1]) {
				t.Errorf("participant %d: %s took a cell of the successor's cursor from its mirror", who, what)
			}
		}
		pages := statOf(g, "snapshot.pages_repaired")
		kept("an index", func() { deliverCorrectionNow(t, successor, guests, func() {}) })
		if got := statOf(g, "snapshot.pages_repaired"); got != pages {
			t.Errorf("participant %d repaired %d pages for cells no correction carries", who, got-pages)
		}
		g.World().RunSafe(func() {
			w := g.World()
			w.Components.Combat.Each(func(e core.Entity, c *component.CombatComponent) bool {
				struck := e.Domain() == core.DomainShared && !w.Components.Cursor.HasEntity(e)
				if struck {
					c.HitPoints--
				}
				return !struck
			})
		})
		kept("a repair", func() { deliverCorrectionNow(t, successor, guests, func() {}) })
		if statOf(g, "snapshot.pages_repaired") == pages {
			t.Errorf("participant %d was sent no page of a store it holds a cursor's row in", who)
		}
		kept("a whole world", func() {
			applied := statOf(g, "snapshot.corrections_applied")
			g.corrections.Receive(uint32(2+i), mustEncodeCorrection(t, mustCaptureShared(t, successor)))
			if g.ApplyPendingCorrections(); statOf(g, "snapshot.corrections_applied") == applied {
				t.Errorf("participant %d took no whole world", who)
			}
		})
		kept("a direct write, as a join's", func() {
			if err := g.glue.InstallShared(mustCaptureShared(t, successor)); err != nil {
				t.Errorf("participant %d: %v", who, err)
			}
		})
		if !ownsCursor(g, own) {
			t.Errorf("participant %d stopped simulating its own cursor", who)
		}
	}
}

// TestMeshParityAcrossAHandoff is the whole phase seen from the world: after the
// successor's first two corrections every survivor holds the same Shared state.
func TestMeshParityAcrossAHandoff(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0x5EEDBEEF, 4, [][2]int{{1, 2}, {1, 3}, {1, 4}, {2, 3}, {2, 4}, {3, 4}})
	localCursors(t, apps)
	primeRetention(t, apps)

	closeParticipant(apps[0])
	survivors := apps[1:]
	if !settleAuthority(t, survivors, func() bool {
		for _, a := range survivors {
			if authorityOf(a).Term == network.FirstTerm {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("no succession: %+v %+v %+v",
			authorityOf(survivors[0]), authorityOf(survivors[1]), authorityOf(survivors[2]))
	}
	successor := survivors[0]
	if !successor.authority.State().Authoring() {
		t.Fatal("the first candidate is not authoring")
	}

	advance := func() { tickAll(survivors) }
	for range 2 {
		deliverCorrection(t, successor, survivors[1:], advance)
	}
	assertMeshParity(t, survivors, -1)
}

func TestGuestContinuesLocallyAfterHostLoss(t *testing.T) {
	t.Parallel()
	host, guest, _ := shapedPair(t, 0x10571057, link.LinkShape{})
	mirrorCursors(t, host, guest)
	runSession(host, guest, 80)

	beforeTick := guest.Position().Tick
	beforeCell, ok := localCell(guest)
	if !ok {
		t.Fatal("guest has no local cursor")
	}
	if err := transportOf(t, host).Close(); err != nil {
		t.Fatalf("close host link: %v", err)
	}
	guest.Tick(1) // drain the disconnect through the ordinary poll boundary
	if !statBoolOf(guest, "network.host_lost") {
		t.Fatal("guest did not enter explicit local continuation")
	}

	// The fork is still a playable game: local input settles immediately and the
	// scheduler keeps advancing without an authority or a replacement election.
	inject(t, guest, intentMotion(input.MotionRight, 1))
	afterCell, _ := localCell(guest)
	if afterCell.X != beforeCell.X+1 || afterCell.Y != beforeCell.Y {
		t.Fatalf("local continuation moved to %#v, want one cell right of %#v", afterCell, beforeCell)
	}
	guest.Tick(8)
	if got := guest.Position().Tick; got <= beforeTick+1 {
		t.Fatalf("guest stopped at tick %d after losing the host; started at %d", got, beforeTick)
	}
}
