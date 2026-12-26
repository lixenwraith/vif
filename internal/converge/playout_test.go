// The correction playout buffer: when an arriving authority is installed.

package converge

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
)

// receiver is a guest of a two-participant session, which is the side that
// installs.
func receiver(t *testing.T) *run {
	t.Helper()
	return session(t, 2, [][2]int{{1, 2}})[1]
}

// deliverBody hands one whole correction to a receiver the way a reassembled
// chunk stream does.
func deliverBody(t *testing.T, r *run, cap snapshot.SharedCapture) {
	t.Helper()
	body, err := snapshot.EncodeCapture(cap)
	if err != nil {
		t.Fatalf("correction encode: %v", err)
	}
	r.c.Receive(1, body)
	r.c.Apply()
}

// TestACorrectionWaitsForTheTickItDescribes is the buffer's whole rule. Installing
// adopts the authority tick, so a correction ahead of this instance's clock would
// step it forward and the next one behind it would step it back — which is a
// shared actor moving that many ticks in each direction. It waits instead.
func TestACorrectionWaitsForTheTickItDescribes(t *testing.T) {
	t.Parallel()
	guest := receiver(t)
	ahead := capture(4, 0)

	deliverBody(t, guest, ahead)
	if n := guest.world.installs(); n != 0 {
		t.Fatalf("a correction three ticks ahead of the clock installed %d times", n)
	}
	if got := guest.stat("snapshot.corrections_held"); got != 1 {
		t.Fatalf("the buffer reported %d deferrals, want 1", got)
	}

	guest.world.advance(3)
	guest.c.Apply()
	if n := guest.world.installs(); n != 1 {
		t.Fatalf("the clock reached tick 4 and the correction installed %d times", n)
	}
	if got := guest.world.Position().Tick; got != 4 {
		t.Fatalf("the installed world is at tick %d, want the authority's 4", got)
	}
}

// TestASecondWaitingCorrectionTakesTheStep bounds the buffer. A second correction
// arriving while the first is still ahead says the clock is not catching up, so
// continuing to wait would defer every correction for the rest of the session.
func TestASecondWaitingCorrectionTakesTheStep(t *testing.T) {
	t.Parallel()
	guest := receiver(t)

	deliverBody(t, guest, capture(4, 0))
	if n := guest.world.installs(); n != 0 {
		t.Fatalf("the first correction installed %d times before its tick", n)
	}
	far := uint64(2 + parameter.NetworkHoldTicks)
	deliverBody(t, guest, capture(far, 0))
	if n := guest.world.installs(); n != 1 {
		t.Fatalf("the second correction left %d installs, want the step taken", n)
	}
	if got := guest.world.Position().Tick; got != far {
		t.Fatalf("the step left the clock at tick %d, want the newer authority's %d", got, far)
	}
	// The first is superseded by the step: released now, it would rewind the guest.
	guest.c.Apply()
	if n, got := guest.world.installs(), guest.world.Position().Tick; n != 1 || got != far {
		t.Fatalf("after the step the guest installed %d times and stands at tick %d", n, got)
	}
}

// TestAJumpGoesNoFurtherThanTheHorizon: a correction past the hold window moves the clock
// to its own tick, so it names none past the last its authority may have closed. One that
// does is refused and is no proof of its tick, the next index is answered with the need of
// a whole world, and one at that tick is adopted. A viewer never jumps: its waits.
func TestAJumpGoesNoFurtherThanTheHorizon(t *testing.T) {
	t.Parallel()
	const horizon = 40
	host, guest := exchange(t)
	guest.world.horizon = horizon
	installs := guest.world.installs()

	deliverBody(t, guest, capture(horizon+1, 0))
	if n, at := guest.world.installs()-installs, guest.world.Position().Tick; n != 0 || at != 1 {
		t.Fatalf("a correction past the horizon installed %d times and left the clock at %d", n, at)
	}
	if refused, jumped := guest.stat("snapshot.corrections_refused"), guest.stat("snapshot.corrections_jumped"); refused != 1 || jumped != 0 {
		t.Fatalf("a correction past the horizon was refused %d times and jumped to %d, want one refusal", refused, jumped)
	}
	host.world.advance(parameter.SnapshotCadenceMinTicks)
	guest.world.advance(parameter.SnapshotCadenceMinTicks)
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	deliver([]*run{host, guest}, 3)
	if got, want := guest.world.installedTick(), host.world.Position().Tick; got != want {
		t.Fatalf("the index after the refusal brought the world of tick %d, want the whole one of %d", got, want)
	}

	deliverBody(t, guest, capture(horizon, 0))
	if at, jumped := guest.world.Position().Tick, guest.stat("snapshot.corrections_jumped"); at != horizon || jumped != 1 {
		t.Fatalf("a correction at the horizon left the clock at %d after %d jumps, want it adopted there", at, jumped)
	}

	viewer, _ := follower(t, false)
	viewer.world.local, viewer.world.horizon = 0, horizon
	viewer.open(1, nil, false)
	deliverBody(t, viewer, capture(horizon+1, 0))
	if held, refused := viewer.stat("snapshot.corrections_held"), viewer.stat("snapshot.corrections_refused"); held != 1 || refused != 0 {
		t.Fatalf("a viewer's starting point past the horizon was held %d times and refused %d, want it waited for", held, refused)
	}
}

// TestAGuestPastARepairsReachWaitsItsClockOut: a guest whose host stood still is further
// ahead than anything it is sent could be projected. It installs no body, answers no index
// and applies no repair from there, so nothing is sent it for nothing, and once its clock
// has waited the gap out the first index asks for a whole world, which it installs.
func TestAGuestPastARepairsReachWaitsItsClockOut(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	installs := guest.world.installs()
	diverge(guest, 9)
	repair, _ := outstandingRepair(t, host, guest, nil)
	discard(host)

	guest.world.advance(parameter.SnapshotProjectTicks + 2)
	guest.world.stages = 1 // one begun would show on its clock
	at, asked := guest.world.Position().Tick, guest.stat("snapshot.request_bytes")
	guest.c.applyRepair(repair)
	deliverBody(t, guest, capture(host.world.Position().Tick, 0))
	host.world.advance(1)
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	deliver([]*run{guest}, 1)
	n, staged, sent := guest.world.installs()-installs, guest.world.Position().Tick-at, guest.stat("snapshot.request_bytes")-asked
	if guest.world.stages = 0; n != 0 || staged != 0 || sent != 0 {
		t.Fatalf("past what it could be projected the guest installed %d corrections, staged %d and asked in %d bytes, want none", n, staged, sent)
	}
	if refused := guest.stat("snapshot.corrections_refused"); refused != 2 {
		t.Fatalf("%d corrections were refused as too far behind, want the repair and the body", refused)
	}

	host.world.advance(1) // the guest stands, and the gap is the span
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	deliver([]*run{host, guest}, 3)
	if n, tick, pages := guest.world.installs()-installs, guest.world.installedTick(), guest.stat("snapshot.pages_repaired"); n != 1 || tick != host.world.Position().Tick || pages != 0 {
		t.Fatalf("at the span the guest installed %d corrections, the last of tick %d with %d pages repaired, want the whole world of tick %d",
			n, tick, pages, host.world.Position().Tick)
	}
}

// TestAWorldThatCameTooLateIsNotAskedForAgain: a link that took longer over a whole world
// than a projection is fed for would take as long over the next. That world is refused, as it
// comes or once it is staged, and what its guest lacks is left to the next index, which it
// compares and is repaired by.
func TestAWorldThatCameTooLateIsNotAskedForAgain(t *testing.T) {
	t.Parallel()
	for _, stages := range []uint64{0, 1} {
		host, guest := exchange(t)
		runs := []*run{host, guest}
		const late = 5
		for _, r := range runs {
			r.world.advance(late + parameter.SnapshotProjectTicks - stages)
		}
		guest.world.stages = stages
		host.c.publishMu.Lock()
		_, _, err := host.c.takeKeyframe() // a join's: the publications after it are indexes
		host.c.publishMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		made := host.stat("snapshot.keyframes")
		deliverBody(t, guest, capture(late, 0))
		if refused := guest.stat("snapshot.corrections_refused"); refused != 1 {
			t.Fatalf("staged in %d ticks, a world %d behind the clock was refused %d times, want once", stages, guest.world.Position().Tick-late, refused)
		}

		diverge(guest, 9)
		for range 2 * parameter.SnapshotCadenceMinTicks { // one index to promise a tick, one to be read at it
			for _, r := range runs {
				r.world.advance(1)
			}
			guest.c.TickClosed(guest.world.Position().Tick)
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs, 3)
		}
		if pages, again := guest.stat("snapshot.pages_repaired"), host.stat("snapshot.keyframes")-made; pages == 0 || again != 0 {
			t.Fatalf("staged in %d ticks, the indexes after it repaired %d pages with %d whole worlds made, want its pages alone", stages, pages, again)
		}
	}
}

// TestAWorldNotInstalledMeetsNoFloor: a whole world counts toward the convergence floor
// where it is installed, itself or by the difference read over it, not as it resolves. A
// guest whose every install fails says that it is predicting alone, and asks for a whole
// world once a floor, not in every answer.
func TestAWorldNotInstalledMeetsNoFloor(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	runs := []*run{host, guest}
	guest.world.fails = errors.New("the staging world would not take it")
	diverge(guest, 9)
	made, refused, floors := host.stat("snapshot.keyframes"), guest.stat("snapshot.corrections_refused"), int64(4)
	for range floors * parameter.SnapshotFloorKeyframeTicks {
		for _, r := range runs {
			r.world.advance(1)
		}
		if err := host.c.PublishDue(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 3)
	}
	if n := guest.stat("snapshot.corrections_refused") - refused; n < floors {
		t.Fatalf("%d corrections were refused over %d floors; the guest was brought too few", n, floors)
	}
	if age := guest.stat("snapshot.cadence_keyframe_age_ticks"); age < (floors-1)*parameter.SnapshotFloorKeyframeTicks || !guest.reg.Bools.Get("snapshot.cadence_floor_breached").Load() {
		t.Errorf("a guest that installed nothing over %d floors reads its last whole world as %d ticks old, breached %t", floors, age, guest.reg.Bools.Get("snapshot.cadence_floor_breached").Load())
	}
	if n := host.stat("snapshot.keyframes") - made; n > 2*floors {
		t.Errorf("%d whole worlds were made for it over %d floors, want one asked for and one on schedule in each", n, floors)
	}

	guest.world.fails = nil
	for _, early := range []uint64{0, 2} { // one read at its tick, and one held for it
		guest.world.advance(1)
		at := guest.world.Position().Tick + early
		whole, next := capture(at-1, 0), capture(at, 1)
		body, err := snapshot.EncodeCapture(whole)
		if err != nil {
			t.Fatal(err)
		}
		guest.c.Receive(1, body)
		if body, err = snapshot.EncodeCorrectionDelta(snapshot.DiffCapture(whole, next)); err != nil {
			t.Fatal(err)
		}
		guest.c.Receive(1, body)
		guest.c.Apply()
		guest.world.advance(early)
		guest.c.Apply()
		guest.c.Apply() // which reads the floor
		if age, tick := guest.stat("snapshot.cadence_keyframe_age_ticks"), guest.world.installedTick(); age != 1 || tick != at {
			t.Errorf("%d ticks early, a whole world installed by the difference of tick %d after it reads as %d ticks old at tick %d, want one", early, tick, age, at)
		}
	}
}

// TestAnotherWorldIsAskedForOnceAFloor: what comes in place of a world a guest could not
// take may fail alike, so one is asked for once a convergence floor. That is of the
// authority that was asked and of the game it was asked in: another of either is asked anew.
func TestAnotherWorldIsAskedForOnceAFloor(t *testing.T) {
	t.Parallel()
	guest := receiver(t)
	for _, tc := range []struct {
		when string
		then func()
		asks bool
	}{
		{"at first", func() {}, true},
		{"a tick on", func() { guest.world.advance(1) }, false},
		{"a floor on", func() { guest.world.advance(parameter.SnapshotFloorKeyframeTicks) }, true},
		{"under another authority", func() { guest.c.FollowAuthority(network.HandoffRecord{Term: network.FirstTerm + 1, Authority: 3}) }, true},
		{"in the next game", func() { guest.world.stamp.Run++; guest.c.followRun() }, true},
	} {
		tc.then()
		if asks := guest.c.wantAnother(); asks != tc.asks || guest.c.Selective().Keyframe != asks {
			t.Errorf("%s another world is asked for %t, want %t", tc.when, asks, tc.asks)
		}
	}
}

// TestAHeldRepairMeetsTheFloorWhereItIsInstalled: a repair of a tick this instance has yet
// to reach waits for it, and counts as the authority's world held there and no sooner.
func TestAHeldRepairMeetsTheFloorWhereItIsInstalled(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)
	repair, tick := outstandingRepair(t, host, guest, nil)
	guest.world.mu.Lock()
	guest.world.stamp.Tick = tick - 2
	guest.world.mu.Unlock()
	if guest.c.applyRepair(repair); !guest.c.holding() {
		t.Fatalf("a repair of tick %d was not held at tick %d", tick, tick-2)
	}
	if at, _ := guest.c.provedTick(); at >= tick {
		t.Fatalf("a repair of tick %d counts as held there as it waits, at tick %d", tick, tick-2)
	}
	guest.world.advance(2)
	guest.c.Apply()
	if at, _ := guest.c.provedTick(); at != tick {
		t.Fatalf("a repair of tick %d, installed there, counts for tick %d", tick, at)
	}
}

// TestALaterTermIsAskedForWhateverItsDistance: whose word a correction is comes before how
// far off its tick lies. An index or a body of a term never handed over, behind what could
// be projected, level, or past the horizon, asks its link for that term's record and lets
// the link go: what a later host sends is how a run left behind by a succession hears of it.
func TestALaterTermIsAskedForWhateverItsDistance(t *testing.T) {
	t.Parallel()
	const relay, clock, horizon = 2, 500, 540
	notice := signed(network.AuthorityReport{Term: network.FirstTerm, From: 3, Lost: 1})
	for _, tick := range []uint64{1, clock, horizon + 1} {
		cap := capture(tick, 0)
		cap.Header.Term = network.FirstTerm + 1
		index, err := snapshot.BuildManifest(cap, 4)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := snapshot.EncodeManifest(index.Summary())
		if err != nil {
			t.Fatal(err)
		}
		body, err := snapshot.EncodeCapture(seal(cap))
		if err != nil {
			t.Fatal(err)
		}
		for what, bring := range map[string]func(*run){
			"an index": func(r *run) { r.c.ReceiveSelective(uint8(network.MsgStateManifest), relay, manifest) },
			"a body":   func(r *run) { r.c.Receive(relay, body) },
		} {
			r, mesh := follower(t, false)
			r.world.horizon = horizon
			r.world.advance(clock - 1)
			bring(r)
			r.c.Apply()
			if asked := passed(mesh, notice); asked != 1 || !slices.Equal(r.world.letGo, []uint32{relay}) || r.world.installs() != 0 {
				t.Errorf("%s of a later term at tick %d, the clock at %d, had its record asked for %d times, let go of %v and installed %d times, want once, its link and none",
					what, tick, clock, asked, r.world.letGo, r.world.installs())
			}
		}
	}
}

// TestTheNextRunsKeyframeWaitsForTheReset: a whole world of the run after this one
// reaches a guest whose own reset has not applied yet; it waits in the inbox
// rather than being refused, and installs once the reset enters that run.
func TestTheNextRunsKeyframeWaitsForTheReset(t *testing.T) {
	t.Parallel()
	_, guest := exchange(t)
	cap := capture(1, 3)
	cap.Header.Run++
	body, err := snapshot.EncodeCapture(seal(cap))
	if err != nil {
		t.Fatal(err)
	}
	installs, refused := guest.world.installs(), guest.stat("snapshot.corrections_refused")
	guest.c.Receive(1, body)
	guest.c.Apply()
	if guest.stat("snapshot.corrections_refused") != refused || guest.world.installs() != installs {
		t.Fatal("the next run's keyframe was refused or installed before the reset")
	}
	guest.world.mu.Lock()
	guest.world.stamp = event.Stamp{Run: cap.Header.Run, Tick: 1}
	guest.world.mu.Unlock()
	guest.c.Apply()
	if guest.world.installs() != installs+1 || guest.world.installedTick() != 1 {
		t.Fatalf("the held keyframe did not install at the reset: %d installs, last tick %d",
			guest.world.installs(), guest.world.installedTick())
	}
}

// TestATamperedKeyframeInstallsNothing: an install stages what the protocol has
// proved without hashing it again, so a whole body is proved as it is resolved, and
// one whose integrity does not match is refused before it becomes the baseline.
func TestATamperedKeyframeInstallsNothing(t *testing.T) {
	t.Parallel()
	guest := receiver(t)
	tampered := capture(1, 0)
	tampered.World.Positions[0].Value.X++

	deliverBody(t, guest, tampered)
	if n := guest.world.installs(); n != 0 {
		t.Fatalf("a keyframe that fails its integrity hash installed %d times", n)
	}
	if _, ok := guest.c.baselineCapture(); ok {
		t.Fatal("a keyframe that fails its integrity hash became the baseline deltas name")
	}
}

// breaking is a run whose encoder is not there at its left-th use from now, zero for none:
// something in the reading of a body that panics.
type breaking struct {
	*stub
	left int
}

func (b *breaking) Encoder() *snapshot.Encoder {
	if b.left--; b.left == 0 {
		panic("criterion")
	}
	return b.stub.Encoder()
}

// TestABodyThatBreaksItsReaderIsRefused: a panic as a body is resolved, at its proof or at
// the index kept of it, is that body's refusal: counted as any other, with no baseline left
// of it and a whole world asked for once a floor, and the next body is taken as if it had
// never come.
func TestABodyThatBreaksItsReaderIsRefused(t *testing.T) {
	t.Parallel()
	for at := 1; at <= 2; at++ {
		guest := receiver(t)
		run := &breaking{stub: guest.world, left: at}
		guest.c.inst = run
		deliverBody(t, guest, capture(1, 3))
		_, based := guest.c.baselineCapture()
		if refused := guest.stat("snapshot.corrections_refused"); refused != 1 || based || guest.world.installs() != 0 || !guest.c.Selective().Keyframe {
			t.Fatalf("a panic at use %d of the encoder: %d refused, a baseline kept %t, %d installed, a whole world wanted %t; want one, neither and it",
				at, refused, based, guest.world.installs(), guest.c.Selective().Keyframe)
		}
		run.left = at
		if deliverBody(t, guest, capture(1, 4)); guest.c.Selective().Keyframe {
			t.Fatalf("a second panic at use %d of the encoder within a floor asked for a whole world again", at)
		}
		deliverBody(t, guest, capture(2, 3))
		if guest.world.advance(1); guest.world.installs() != 1 {
			guest.c.Apply()
		}
		if n, want := guest.world.installs(), guest.c.Selective().Keyframe; n != 1 || want {
			t.Fatalf("the body after a panic at use %d installed %d times, a whole world still wanted %t", at, n, want)
		}
	}
}

// loopEnv names the loop a child process of TestALoopThatPanicsLeavesACrashRecord starts.
const loopEnv = "VIF_CONVERGE_LOOP"

// TestALoopThatPanicsLeavesACrashRecord: the pump and the corrector run under the crash
// handler, which records what ended the process and gives the terminal back. Each panics in
// a process of its own, since the handler ends it.
func TestALoopThatPanicsLeavesACrashRecord(t *testing.T) {
	if loop := os.Getenv(loopEnv); loop != "" {
		core.SetCrashHook(func(r any, _ []byte) { fmt.Println("recorded:", r) })
		r := receiver(t)
		r.c.inst = draining{r.world, func() { panic("criterion") }}
		map[string]func(){"pump": r.c.StartPump, "corrector": r.c.StartCorrector}[loop]()
		time.Sleep(10 * time.Second)
		return
	}
	for _, loop := range []string{"pump", "corrector"} {
		child := exec.Command(os.Args[0], "-test.run=^TestALoopThatPanicsLeavesACrashRecord$")
		child.Env = append(os.Environ(), loopEnv+"="+loop)
		if out, err := child.CombinedOutput(); err == nil || !strings.Contains(string(out), "recorded: criterion") {
			t.Errorf("the %s's panic ended its process with %v and no crash record:\n%s", loop, err, out)
		}
	}
}
