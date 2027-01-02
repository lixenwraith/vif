package converge

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/snapshot"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// TestAHeldSessionGatesAtItsTick: a join that meets a hold is handed the held tick's
// world rather than waiting for a lead the session never reaches: the host's
// keyframe is taken at that tick, the hold's tick goes out to every link once so a
// relay proves it, and a relay hands the world it proved there to a join waiting for a
// lead or arriving after, whatever tick it had run to; a running session keeps none.
func TestAHeldSessionGatesAtItsTick(t *testing.T) {
	t.Parallel()
	deadline := func() time.Time { return time.Now().Add(5 * time.Second) }
	type handed struct {
		tick uint64
		err  error
	}
	t.Run("the host's keyframe", func(t *testing.T) {
		t.Parallel()
		host := session(t, 2, [][2]int{{1, 2}})[0]
		run, at := host.world.Position().Run, host.world.Position().Tick
		got := make(chan handed, 1)
		go func() {
			_, tick, err := host.c.KeyframeAt(run, at+5, deadline())
			got <- handed{tick, err}
		}()
		time.Sleep(20 * time.Millisecond)
		select {
		case k := <-got:
			t.Fatalf("a keyframe at tick %d (%v) was handed out before the lead or a hold", k.tick, k.err)
		default:
		}
		host.world.setHeld(true)
		select {
		case k := <-got:
			if k.err != nil || k.tick != at {
				t.Fatalf("the held host handed a keyframe at tick %d (%v), want the held tick %d", k.tick, k.err, at)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the held host handed out no keyframe")
		}
	})
	t.Run("the hold's tick goes out once", func(t *testing.T) {
		t.Parallel()
		runs := session(t, 2, [][2]int{{1, 2}})
		host, guest := runs[0], runs[1]
		if err := host.c.PublishDue(); err != nil {
			t.Fatalf("keyframe: %v", err)
		}
		deliver(runs, 1)
		for _, r := range runs {
			r.world.advance(1)
		}
		sent := func() int64 { return host.stat("snapshot.corrections_sent") + host.stat("snapshot.manifests_sent") }
		base := sent()
		publish := func() int64 {
			if err := host.c.PublishDue(); err != nil {
				t.Fatalf("publish: %v", err)
			}
			deliver(runs, 1)
			return sent() - base
		}
		if n := publish(); n != 0 {
			t.Fatalf("a tick after the keyframe %d rounds went out, want none before the cadence", n)
		}
		host.world.setHeld(true)
		one := publish()
		if one == 0 {
			t.Fatal("nothing went out at the hold, want the held tick's round")
		}
		if n := publish(); n != one {
			t.Fatalf("the hold's round went out again while the hold stood: %d then %d", one, n)
		}
		host.world.setHeld(false)
		for _, r := range runs {
			r.world.advance(1) // a resumed host takes a tick before a hold lands again
		}
		host.world.setHeld(true)
		if n := publish(); n != 2*one {
			t.Fatalf("over two holds %d went out, want one round each, %d", n, 2*one)
		}
		if guest.world.installs()+int(guest.stat("snapshot.manifests_received")) < 2 {
			t.Fatal("the held tick's round reached nobody")
		}
	})
	t.Run("a relay that had the held index in hand as its tick closed", func(t *testing.T) {
		t.Parallel()
		runs := session(t, 2, [][2]int{{1, 2}})
		host, relay := runs[0], runs[1]
		if err := host.c.PublishDue(); err != nil {
			t.Fatalf("keyframe: %v", err)
		}
		deliver(runs, 1)
		host.world.advance(1)
		host.world.setHeld(true)
		if err := host.c.PublishDue(); err != nil {
			t.Fatalf("the held round: %v", err)
		}
		deliver(runs[1:], 1) // a tick short of the one held
		relay.world.advance(1)
		relay.world.setHeld(true)
		at := relay.world.Position()
		relay.c.TickClosed(at.Tick)
		relay.c.Apply()
		if relay.stat("snapshot.corrections_hash_only") == 0 {
			t.Fatal("the relay did not prove the held tick by its index")
		}
		if _, tick, err := relay.c.ProvedWorld(at.Run, at.Tick, time.Now().Add(50*time.Millisecond)); err != nil || tick != at.Tick {
			t.Fatalf("a join arriving after the proof was handed tick %d (%v), want %d at once", tick, err, at.Tick)
		}
	})
	t.Run("a relay's proved world", func(t *testing.T) {
		t.Parallel()
		relay := session(t, 2, [][2]int{{1, 2}})[1]
		relay.world.setHeld(true)
		cap := relay.world.world
		run, at := relay.world.Position().Run, cap.Header.Tick
		got := make(chan handed, 1)
		go func() {
			_, tick, err := relay.c.ProvedWorld(run, at+5, deadline())
			got <- handed{tick, err}
		}()
		time.Sleep(20 * time.Millisecond)
		relay.c.offerProved(cap)
		select {
		case p := <-got:
			if p.err != nil || p.tick != at {
				t.Fatalf("a join waiting for a lead was handed tick %d (%v), want the held tick %d", p.tick, p.err, at)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a join waiting for a lead was handed nothing at the hold")
		}
		if _, tick, err := relay.c.ProvedWorld(run, at, deadline()); err != nil || tick != at {
			t.Fatalf("a join arriving after the proof was handed tick %d (%v), want %d at once", tick, err, at)
		}
		relay.world.setHeld(false)
		relay.c.offerProved(cap)
		if _, _, err := relay.c.ProvedWorld(run, at, time.Now().Add(50*time.Millisecond)); err == nil {
			t.Fatal("a running session kept a proved world for a join that came after it")
		}
	})
	t.Run("a relay that ran past the held tick", func(t *testing.T) {
		t.Parallel()
		relay := session(t, 2, [][2]int{{1, 2}})[1]
		held := relay.world.world
		held.Header.Held, held.Header.Rate = true, engine.ScaleLadder[0]
		running := held
		running.Header.Held = false
		run, at := relay.world.Position().Run, held.Header.Tick
		relay.world.advance(1)
		relay.world.setHeld(true)
		ask := func(wait time.Duration) (cap snapshot.SharedCapture, err error) {
			body, _, err := relay.c.ProvedWorld(run, at+1, time.Now().Add(wait))
			if err != nil {
				return cap, err
			}
			return snapshot.DecodeCapture(body)
		}
		relay.c.offerProved(running)
		if _, err := ask(50 * time.Millisecond); err == nil {
			t.Fatal("a join was handed a world short of the relay's tick that does not say it stood held")
		}
		waiting := make(chan error, 1)
		go func() {
			_, err := ask(5 * time.Second)
			waiting <- err
		}()
		time.Sleep(20 * time.Millisecond)
		relay.c.offerProved(held)
		if err := <-waiting; err != nil {
			t.Fatalf("a join waiting as the held tick was proved: %v", err)
		}
		// The header is the authority's, whatever the relay's own clock says
		if got, err := ask(5 * time.Second); err != nil || got.Header.Tick != at || !got.Header.Held || got.Header.Rate != held.Header.Rate {
			t.Fatalf("a join arriving after the proof was handed tick %d, held %t at %sx (%v), want the host's: %d, held at %sx",
				got.Header.Tick, got.Header.Held, got.Header.Rate, err, at, held.Header.Rate)
		}
		relay.world.setHeld(false)
		if _, err := ask(50 * time.Millisecond); err == nil {
			t.Fatal("a join was handed the held tick's world with the session going on")
		}
		relay.world.advance(1)
		relay.c.TickClosed(relay.world.Position().Tick)
		relay.world.setHeld(true)
		if _, err := ask(50 * time.Millisecond); err == nil {
			t.Fatal("a join under the next hold was handed the world of the last")
		}
	})
}

// TestANewGameEndsAWaitForAWorld: a join's lead counts the ticks of the run it was
// read in, which the next game reaches late or never. The host's keyframe and a
// relay's proved world both end the wait as the run changes, under the wait or
// before it begins, not at its deadline.
func TestANewGameEndsAWaitForAWorld(t *testing.T) {
	t.Parallel()
	for i, name := range []string{"the host's keyframe", "a relay's proved world"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := session(t, 2, [][2]int{{1, 2}})[i]
			wait := [](func(uint64, uint64, time.Time) ([]byte, uint64, error)){r.c.KeyframeAt, r.c.ProvedWorld}[i]
			at := r.world.Position()
			ended := make(chan error, 2)
			start := func() {
				_, _, err := wait(at.Run, at.Tick+5, time.Now().Add(5*time.Second))
				ended <- err
			}
			go start()
			time.Sleep(20 * time.Millisecond)
			r.world.mu.Lock()
			r.world.stamp = event.Stamp{Run: at.Run + 1}
			r.world.mu.Unlock()
			go start()
			for range 2 {
				select {
				case err := <-ended:
					if !errors.Is(err, errRunEnded) {
						t.Fatalf("the wait ended with %v, want the run's end", err)
					}
				case <-time.After(time.Second):
					t.Fatal("the wait outlasted the run whose ticks it counted")
				}
			}
		})
	}
}

// bringIndex and bringBody have cap reach guest on a link, as its index or whole, and
// queueIndex has it wait there unread.
func bringIndex(t *testing.T, guest *run, from uint32, cap snapshot.SharedCapture) {
	t.Helper()
	queueIndex(t, guest, from, cap)
	guest.c.Apply()
}

func queueIndex(t *testing.T, guest *run, from uint32, cap snapshot.SharedCapture) {
	t.Helper()
	m, err := snapshot.BuildManifest(cap, 1)
	if err != nil {
		t.Fatal(err)
	}
	body, err := snapshot.EncodeManifest(m.Summary())
	if err != nil {
		t.Fatal(err)
	}
	guest.c.ReceiveSelective(uint8(network.MsgStateManifest), from, body)
}

// heldBy is r's world as the authority it follows stands at, under a hold of its or not.
func heldBy(r *run, held bool) snapshot.SharedCapture {
	cap := capture(r.world.Position().Tick, 0)
	cap.Header.Term, cap.Header.Authority, cap.Header.Held = r.u.Term(), uint32(r.u.Holder()), held
	return seal(cap)
}

func bringBody(t *testing.T, guest *run, from uint32, cap snapshot.SharedCapture) {
	t.Helper()
	body, err := snapshot.EncodeCapture(seal(cap))
	if err != nil {
		t.Fatal(err)
	}
	guest.c.Receive(from, body)
	guest.c.Apply()
}

// TestAHeaderIsHeardWhateverBecomesOfItsWorld: what its authority's header says of its run
// and its clock reaches a run whose index or body of it is refused, off the way up and
// under the term held alone.
func TestAHeaderIsHeardWhateverBecomesOfItsWorld(t *testing.T) {
	t.Parallel()
	const up, beside = 1, 3
	for _, tc := range []struct {
		what  string
		bring func(*testing.T, *run, uint32, snapshot.SharedCapture)
		from  uint32
		as    func(*snapshot.CaptureHeader)
		heard bool
	}{
		{"an index of a tick proved past", bringIndex, up, func(h *snapshot.CaptureHeader) {}, true},
		{"an index of the game before", bringIndex, up, func(h *snapshot.CaptureHeader) { h.Run-- }, true},
		{"a body of the game before", bringBody, up, func(h *snapshot.CaptureHeader) { h.Run-- }, true},
		{"a body of the next game", bringBody, up, func(h *snapshot.CaptureHeader) { h.Run++ }, true},
		{"an index off a link that is no way up", bringIndex, beside, func(h *snapshot.CaptureHeader) {}, false},
		{"a body off a link that is no way up", bringBody, beside, func(h *snapshot.CaptureHeader) {}, false},
		{"an index of a later term", bringIndex, up, func(h *snapshot.CaptureHeader) { h.Term++ }, false},
	} {
		_, guest := exchange(t)
		installs := guest.world.installs()
		world := capture(guest.world.installedTick(), 0)
		world.Header.Held, world.Header.Rate = true, engine.ScaleLadder[0]
		tc.as(&world.Header)
		tc.bring(t, guest, tc.from, world)
		heard := slices.ContainsFunc(guest.world.told, func(h snapshot.CaptureHeader) bool {
			return h.Held && h.Rate == engine.ScaleLadder[0]
		})
		if heard != tc.heard || guest.world.installs() != installs {
			t.Errorf("%s was heard %t and %d installed, want %t and none", tc.what, heard, guest.world.installs()-installs, tc.heard)
		}
	}
}

// TestAGuestAGameAheadOfItsAuthorityLetsItsLinkGo: a run only counts up, so a guest whose
// authority plays on in a game it saw end closes the link it hears that one on, its own or
// its relay's, to be dialed back in. A seat leaves that to its holder, and a run whose
// authority went, or that goes on alone, waits for none.
func TestAGuestAGameAheadOfItsAuthorityLetsItsLinkGo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		what  string
		links [][2]int
		given func(*run)
		want  []uint32
	}{
		{"linked to its host", [][2]int{{1, 2}, {2, 3}, {1, 3}}, func(*run) {}, []uint32{1}},
		{"behind a relay", [][2]int{{1, 2}, {2, 3}}, func(*run) {}, []uint32{2}},
		{"a seat", [][2]int{{1, 2}, {2, 3}}, func(r *run) { r.world.seated = true }, nil},
		{"with its host lost", [][2]int{{1, 2}, {2, 3}}, func(r *run) { r.u.contested = r.u.term }, nil},
		{"on its own", [][2]int{{1, 2}, {2, 3}}, func(r *run) { r.u.fork = true }, nil},
	} {
		guest := session(t, 3, tc.links)[2]
		from := max(guest.world.path, 1)
		bringIndex(t, guest, from, guest.world.world)
		if dropped := guest.world.dropped; len(dropped) != 0 {
			t.Errorf("%s: a guest in its authority's game closed %v", tc.what, dropped)
		}
		tc.given(guest)
		guest.world.parted = true
		if bringIndex(t, guest, from, guest.world.world); !slices.Equal(guest.world.dropped, tc.want) {
			t.Errorf("%s: a guest a game ahead closed %v, want %v", tc.what, guest.world.dropped, tc.want)
		}
	}
}

// TestAHostsLastWordOfItsHoldIsByWhatItDescribes: whether a guest's host holds the session is
// what its newest header says, whatever order they come in: one of a tick before is passed
// over, and at the tick held one that says the hold is over ends it, before or after.
func TestAHostsLastWordOfItsHoldIsByWhatItDescribes(t *testing.T) {
	t.Parallel()
	guest := session(t, 2, [][2]int{{1, 2}})[1]
	type word struct {
		run, tick uint64
		held      bool
	}
	for _, c := range []struct {
		order string
		says  []word
		holds bool
	}{
		{"a running header behind the held one", []word{{1, 5, true}, {1, 4, false}}, true},
		{"the end behind the held one", []word{{1, 5, true}, {1, 5, false}}, false},
		{"the held one behind its end", []word{{1, 5, false}, {1, 5, true}}, false},
		{"and once more", []word{{1, 5, true}, {1, 5, false}, {1, 5, true}}, false},
		{"the next hold", []word{{1, 5, false}, {1, 9, true}}, true},
		{"the next game's start", []word{{1, 5, false}, {2, 0, true}}, true},
		{"the last game's end behind it", []word{{2, 0, true}, {1, 9, false}}, true},
	} {
		guest.open(1, chainOf(2), false)
		for _, w := range c.says {
			h := heldBy(guest, w.held).Header
			h.Run, h.Tick = w.run, w.tick
			guest.c.hear(h, 1)
		}
		if guest.u.holds != c.holds {
			t.Errorf("%s: a guest has its host holding %t; want %t", c.order, guest.u.holds, c.holds)
		}
	}
}
