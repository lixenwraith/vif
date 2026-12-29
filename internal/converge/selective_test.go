// Criteria for the manifest exchange: what a receiver asks for, what it refuses,
// and where every refusal ends.

package converge

import (
	"bytes"
	"reflect"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
	"github.com/lixenwraith/vmath"
)

// TestBaselineBytesFollowTheirBaseline: the fallback and join bodies a baseline is
// served in encode that baseline, never one it replaced.
func TestBaselineBytesFollowTheirBaseline(t *testing.T) {
	host, guest := exchange(t)
	check := func() {
		t.Helper()
		for range 2 {
			host.c.sendKeyframeTo(host.world.port, 2, host.world.Position().Tick)
			var assembly link.SnapshotAssembly
			in := make([]link.Inbound, 64)
			n := guest.world.port.(*link.MeshPort).Drain(in)
			done := false
			for _, frame := range in[:n] {
				if frame.Msg == nil || frame.Msg.Type != network.MsgStateCorrection {
					continue
				}
				var err error
				done, err = assembly.Add(frame.Msg.Payload)
				if err != nil {
					t.Fatal(err)
				}
			}
			_, got := assembly.Result()
			want, err := snapshot.EncodeCapture(host.c.baseline)
			if err != nil || !done || !bytes.Equal(got, want) {
				t.Fatalf("fallback differs from its current baseline: complete=%t err=%v", done, err)
			}
			if served, err := snapshot.DecodeCapture(got); err != nil || served.Header.Term != host.u.Term() {
				t.Fatalf("a request was served a world of term %d, want the one held, %d: %v", served.Header.Term, host.u.Term(), err)
			}
		}
		join, tick, err := host.c.KeyframeAt(host.world.Position().Run, host.c.baseline.Header.Tick, time.Now())
		want, wantErr := snapshot.EncodeCapture(host.c.baseline)
		if err != nil || wantErr != nil || tick != host.c.baseline.Header.Tick || !bytes.Equal(join, want) {
			t.Fatalf("join body differs from its current baseline: err=%v", err)
		}
	}
	check()
	host.world.advance(4)
	check() // A fallback refreshes a baseline that is too old.
	host.world.advance(parameter.SnapshotFloorKeyframeTicks)
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	deliver([]*run{guest}, 1)
	check() // A scheduled keyframe also replaces the reusable body.

	cap := capture(1, 7)
	cap.Header.Run++
	host.world.setWorld(seal(cap))
	host.world.stamp.Run = cap.Header.Run
	check() // The restarted run can reuse a tick, but never its old bytes.

	cap.Header.Term++
	host.c.installed, host.c.haveBase = seal(cap), true
	host.c.BecomeAuthority(network.HandoffRecord{Term: cap.Header.Term})
	made := host.stat("snapshot.keyframes")
	check() // Succession replaces the baseline even at the same tick.
	host.c.baseline.Header.Term++
	if _, _, err := host.c.KeyframeAt(host.world.Position().Run, host.c.baseline.Header.Tick, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := host.stat("snapshot.keyframes") - made; n != 2 {
		t.Fatalf("a request and a join had %d worlds read for them, want one each: a successor's seed is of another term than it holds", n)
	}
}

// TestAWholeWorldLeavesAsItsLinkDrains: a body owed a peer goes out a chunk at a
// time while no backlog stands, so what waits ahead of the next epoch is a chunk
// rather than the world, and the rest follows as the link delivers it.
func TestAWholeWorldLeavesAsItsLinkDrains(t *testing.T) {
	t.Parallel()
	host, guest, runs := slowLink(t)
	host.c.sendKeyframeTo(host.world.port, 2, host.world.Position().Tick)
	host.c.publishMu.Lock()
	left, total := len(host.c.peers[2].flight.frames), len(host.c.keyBody)
	host.c.publishMu.Unlock()
	if total < 8*parameter.SnapshotCorrectionChunkBytes || left == 0 {
		t.Fatalf("a %d-byte world left %d chunks behind on a slow link; want it paced", total, left)
	}
	for range 400 {
		if guest.world.installs() > 0 {
			return
		}
		if err := host.c.PublishDue(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 1)
	}
	t.Fatal("the rest of the world never followed its first chunks")
}

// TestWhatABusyLinkIsOwedFollowsWithoutAPublication: what a peer is owed while its
// link still delivers an earlier transfer waits behind it rather than being dropped,
// and leaves as the link drains with nothing but the exchange running. A dropped
// answer would wait on a publication a driven session never makes.
func TestWhatABusyLinkIsOwedFollowsWithoutAPublication(t *testing.T) {
	t.Parallel()
	host, guest, runs := slowLink(t)
	host.c.sendKeyframeTo(host.world.port, 2, host.world.Position().Tick)

	host.world.advance(5)
	guest.world.advance(5) // the clock a world at the new tick installs against
	want := host.world.Position().Tick
	host.c.sendKeyframeTo(host.world.port, 2, want)

	for range 400 {
		if guest.world.installedTick() == want {
			return
		}
		deliver(runs, 1)
	}
	t.Fatalf("the guest holds tick %d; the world owed behind the first never followed it", guest.world.installedTick())
}

// TestAWholeWorldOnItsWayAnswersItsPeer: a guest asks for a whole world in each answer
// until it has read one, so while its link is owed one behind another transfer, is being
// sent it, or has yet to deliver it, what the guest asks is answered already: one is made
// for it and sent once, however many indexes the link brings it meanwhile or beside it.
func TestAWholeWorldOnItsWayAnswersItsPeer(t *testing.T) {
	t.Parallel()
	host, guest, runs := slowLink(t)
	for _, r := range runs {
		r.world.port.(*link.MeshPort).SetShape(link.LinkShape{BytesPerTick: 5000})
	}
	repair, err := link.EncodeSnapshotChunksOf(1, 1, 1, false, make([]byte, 32<<10), parameter.SnapshotCorrectionChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	host.c.sendOwed(host.world.port, 2, owedSend{typ: network.MsgStateShard, frames: repair, tick: 1})
	asked := int64(0)
	for i, since := 0, 0; since < 8; i++ {
		if i == 100 {
			t.Fatal("the guest never held the world it asked for")
		}
		for _, r := range runs {
			r.world.advance(1)
		}
		waits := guest.world.installs() == 0
		if waits {
			guest.c.wantWholeWorld()
		}
		if err := host.c.Publish(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 1) // the round the world lands in brings the index behind it too
		if waits {
			asked = guest.stat("snapshot.request_bytes")
		} else {
			since++
		}
	}
	made, sent, size := host.stat("snapshot.keyframes"), host.stat("snapshot.correction_bytes_sent"), int64(len(host.c.keyBody))
	if asked == 0 || made != 1 || sent != size || guest.world.installs() != 1 {
		t.Fatalf("a guest that asked in %d bytes until its world landed had %d made, %d bytes of it sent and %d installed, want one of %d bytes",
			asked, made, sent, guest.world.installs(), size)
	}
}

// TestAnIndexIsComparedWithTheWorldAsInstalled: the tick an index names is read as it
// closes, and a body the same drain brought is installed after that. The index is compared
// with the world the body left at that tick, so a guest asks for nothing it was just sent.
func TestAnIndexIsComparedWithTheWorldAsInstalled(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	host.world.advance(1)
	before, err := snapshot.EncodeCapture(host.world.world)
	if err != nil {
		t.Fatal(err)
	}
	host.world.advance(1)
	guest.world.advance(2)
	diverge(guest, 9)
	tick := guest.world.Position().Tick
	guest.c.selectiveMu.Lock()
	guest.c.selective.want = []uint64{tick}
	guest.c.selectiveMu.Unlock()
	guest.c.TickClosed(tick)
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	proved := guest.stat("snapshot.corrections_hash_only")
	guest.c.Receive(1, before)
	deliver([]*run{guest}, 1)
	if n, off := guest.stat("snapshot.corrections_hash_only")-proved, guest.stat("snapshot.manifests_off_tick"); n != 1 || off != 0 {
		t.Fatalf("the index of tick %d, beside the whole world of the one before it, was proved %d times and read %d off its tick, want it proved there", tick, n, off)
	}

	host.world.advance(1)
	guest.world.advance(2) // past the tick of the next, which nothing read
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	if deliver([]*run{guest}, 1); guest.stat("snapshot.manifests_off_tick") != 1 {
		t.Fatalf("an index compared a tick past its own counts %d off its tick, want one", guest.stat("snapshot.manifests_off_tick"))
	}
}

// TestARepairLeavesWhatTicksWereReadOf: on a link a cadence long a repair lands at the tick
// of the index after its own, or past it. That index is answered as its tick was read all
// the same, so a guest that goes astray again and again is repaired at every index, not at
// every other.
func TestARepairLeavesWhatTicksWereReadOf(t *testing.T) {
	t.Parallel()
	for past := range uint64(2) {
		host, guest := exchange(t)
		diverge(guest, 9)
		repair, _ := outstandingRepair(t, host, guest, nil)
		guest.c.selectiveMu.Lock()
		next := guest.c.selective.newest.Next
		guest.c.selectiveMu.Unlock()
		for guest.world.Position().Tick < next+past {
			guest.world.advance(1)
			guest.c.TickClosed(guest.world.Position().Tick)
		}
		installs, level := guest.world.installs(), guest.stat("snapshot.corrections_hash_only")
		guest.c.applyRepair(repair)
		host.world.advance(next - host.world.Position().Tick)
		if err := host.c.Publish(); err != nil {
			t.Fatal(err)
		}
		deliver([]*run{guest}, 1)
		if n, off := guest.world.installs()-installs, guest.stat("snapshot.manifests_off_tick"); n != 1 || off != 0 || guest.stat("snapshot.corrections_hash_only") != level {
			t.Errorf("%d ticks past the index of tick %d the guest installed %d repairs, read %d indexes off their tick and proved %d, want one, and that index answered as read",
				past, next, n, off, guest.stat("snapshot.corrections_hash_only")-level)
		}
	}
}

// TestAKeyframeIsMadeOnRequestOnceACadence: one capture answers every link's request for a
// whole world it is new enough for, and one that needs a newer inside the fastest cadence is
// left for the peer's next answer, the peer kept in the exchange that brings it. A held
// clock passes no cadence, so its tick's world is made at once.
func TestAKeyframeIsMadeOnRequestOnceACadence(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}})
	host, guests := runs[0], runs[1:]
	round := func(asks func(*run)) (made int64) {
		t.Helper()
		before := host.stat("snapshot.keyframes")
		for _, r := range runs {
			r.world.advance(1)
		}
		for _, g := range guests {
			asks(g)
		}
		if err := host.c.Publish(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 3)
		return host.stat("snapshot.keyframes") - before
	}
	holds := func(want uint64) {
		t.Helper()
		for i, g := range guests {
			if got := g.world.installedTick(); got != want {
				t.Fatalf("at tick %d guest %d last installed the world of %d, want %d", host.world.Position().Tick, i+2, got, want)
			}
		}
	}
	world := func(g *run) { g.c.wantWholeWorld() }
	round(func(*run) {})
	holds(2) // the first publication, which every later one is an index beside
	round(func(*run) {})

	if made := round(world); made != 1 {
		t.Fatalf("two links asking at one tick had %d captures made, want one", made)
	}
	holds(4)
	if made := round(world); made != 0 {
		t.Fatalf("a tick after the last capture a request had %d made, want it left", made)
	}
	holds(4)
	if made := round(func(*run) {}); made != 1 {
		t.Fatalf("the answers that repeated the request had %d captures made, want one", made)
	}
	holds(6)

	host.world.setHeld(true)
	if made := round(world); made != 1 {
		t.Fatalf("a held host asked for its tick's world made %d, want it", made)
	}
	holds(7)
	host.world.setHeld(false)

	// Another run's ticks start over, and a world the last one was sent answers none of it.
	for _, r := range runs {
		cap := capture(1, 0)
		cap.Header.Run++
		r.world.setWorld(seal(cap))
		r.world.stamp.Run++
		r.c.wantWholeWorld()
		if r.c.followRun(); r.c.Selective().Keyframe {
			t.Fatal("the need of a whole world outlived the game it was for")
		}
	}
	host.c.publishMu.Lock()
	for _, p := range host.c.peers {
		p.capacity = 1 // a link that takes no whole world on schedule
	}
	host.c.publishMu.Unlock()
	round(world)
	holds(2)

	host.c.publishMu.Lock()
	host.c.sizes.Keyframe = 1 // every repair is wider than the world it stands in for
	host.c.publishMu.Unlock()
	apart := func(g *run) { diverge(g, 9) }
	if made := round(apart); made != 0 {
		t.Fatalf("a tick after the last capture a repair too wide had %d made, want it left", made)
	}
	if made := round(apart); made != 1 {
		t.Fatalf("a peer whose wide repair was left had %d captures made at its next index, want one", made)
	}
	holds(4)
}

// TestARequestNamesNoTickPastTheClock: a request answers an index this instance made, so
// one that names a tick past its clock is no proof and is sent nothing. A proof it carries
// of one behind its sender is none past the clock, the request taken all the same, and a
// reset restarts the ticks, so what the run before it proved goes with it.
func TestARequestNamesNoTickPastTheClock(t *testing.T) {
	t.Parallel()
	host, _ := exchange(t)
	at := host.world.Position()
	leaf := func() uint64 {
		host.c.publishMu.Lock()
		defer host.c.publishMu.Unlock()
		return host.c.provedLocked([]uint32{2})[3]
	}
	for _, tc := range []struct {
		when         string
		tick, proved uint64
		world, taken bool
		leaf         uint64
	}{
		{"a proof past the clock", at.Tick + 1, 0, false, false, 0},
		{"a whole world past the clock", at.Tick + 1, 0, true, false, 0},
		{"a relayed proof past the clock", at.Tick, at.Tick + 1, false, true, 0},
		{"a proof at the clock", at.Tick, at.Tick, false, true, at.Tick},
	} {
		body, err := snapshot.EncodeCorrectionRequest(snapshot.CorrectionRequest{
			Version: snapshot.ManifestVersion, Schema: snapshot.Schema, Run: at.Run, Term: network.FirstTerm,
			Tick: tc.tick, Keyframe: tc.world, Relayed: []snapshot.RelayedLeaf{{ID: 3, Proved: tc.proved}},
		})
		if err != nil {
			t.Fatal(err)
		}
		refused, made := host.stat("snapshot.shards_refused"), host.stat("snapshot.keyframes")
		host.c.ReceiveSelective(uint8(network.MsgStateRequest), 2, body)
		host.c.Apply()
		if taken := host.c.Selective().PeerState[2].AnsweredTick == tc.tick; taken != tc.taken || (host.stat("snapshot.shards_refused") == refused) != tc.taken {
			t.Errorf("%s was taken %t with %d refused, want %t", tc.when, taken, host.stat("snapshot.shards_refused")-refused, tc.taken)
		}
		if host.stat("snapshot.keyframes") != made {
			t.Errorf("%s had a world made for it", tc.when)
		}
		if got := leaf(); got != tc.leaf {
			t.Errorf("%s has the one behind it proved at %d, want %d", tc.when, got, tc.leaf)
		}
	}
	host.world.mu.Lock()
	host.world.stamp.Run++
	host.world.mu.Unlock()
	host.c.followRun()
	if got := leaf(); got != 0 {
		t.Errorf("another run has the one behind its relay proved at tick %d of the last", got)
	}
}

// slowLink is a host and a guest on one link that drains far slower than the world
// between them, which compresses poorly, so a keyframe spans many chunks.
func slowLink(t *testing.T) (host, guest *run, runs []*run) {
	t.Helper()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Shape(1, 2, link.LinkShape{BytesPerTick: 2000})
	runs = []*run{newRun(t, 1, mesh.Node(1), roster(2)), newRun(t, 2, mesh.Node(2), roster(2))}
	for _, r := range runs {
		r.open(1, nil, false)
	}
	// Random placements in columns deflate to five bytes a row; a world that spans
	// many chunks on the slow link takes these many of them.
	const scattered = 16000
	cap := capture(1, 0)
	rng := vmath.NewFastRand(3)
	for i := range scattered {
		cap.World.Positions = append(cap.World.Positions, engine.StoreEntry[component.PositionComponent]{
			Entity: core.Entity(captureRows + i + 1),
			Value:  component.PositionComponent{X: rng.Intn(1 << 15), Y: rng.Intn(1 << 15)},
		})
	}
	cap.World.NextEntity = uint64(captureRows + scattered + 1)
	runs[0].world.setWorld(seal(cap))
	for range 8 {
		deliver(runs, 1) // probes give the link the origin a backlog is read against
	}
	return runs[0], runs[1], runs
}

// exchange is a host and a guest on one link, the guest holding the host's world
// because the first publication is always the keyframe every later delta names.
func exchange(t *testing.T) (host, guest *run) {
	t.Helper()
	runs := session(t, 2, [][2]int{{1, 2}})
	host, guest = runs[0], runs[1]
	if err := host.c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver([]*run{guest}, 1)
	if guest.world.installs() == 0 {
		t.Fatal("the guest never installed the keyframe the exchange is named against")
	}
	return host, guest
}

// diverge moves the guest's prediction away from the host's world, so the next
// index comparison has something to descend into.
func diverge(guest *run, spread int) {
	cap := capture(guest.world.Position().Tick, spread)
	guest.world.setWorld(cap)
}

// outstandingRepair drives the exchange far enough for the guest to be awaiting a
// repair, then builds the repair the host would have sent — optionally corrupted —
// without letting the guest apply it. The interception is white-box on purpose: a
// repair is queued and applied in one drain, so building the same message from the
// same two indexes is the only way to ask what the receiver does with a bad one.
func outstandingRepair(t *testing.T, host, guest *run, corrupt func(*snapshot.CorrectionShardSet)) ([]byte, uint64) {
	t.Helper()
	// A publication the guest has to descend into: not a keyframe, so it leads with
	// the root. The guest is level with the host, because a manifest is answered at
	// the tick it describes; one round delivers it and lets the guest answer with its
	// page hashes, and the request that goes back is intercepted here, not served.
	host.world.advance(1)
	guest.world.advance(1)
	if err := host.c.Publish(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	deliver([]*run{guest}, 1)

	guest.c.selectiveMu.Lock()
	awaiting := guest.c.selective.awaiting
	guest.c.selectiveMu.Unlock()
	if len(awaiting) == 0 {
		t.Fatal("the guest is not awaiting a repair; the injected divergence produced none")
	}
	a := awaiting[len(awaiting)-1]
	req, _, _ := snapshot.CompareRequest(a.index, a.manifest)
	if req.Converged() {
		t.Fatal("the guest reported convergence; the injected divergence produced no request")
	}

	host.c.publishMu.Lock()
	held, ok := host.c.retainedAtLocked(a.tick)
	host.c.publishMu.Unlock()
	if !ok {
		t.Fatalf("the host retained no capture for tick %d", a.tick)
	}
	set, pages, err := snapshot.BuildShardSet(held.index, req)
	if err != nil || pages == 0 {
		t.Fatalf("build repair: %v (%d pages)", err, pages)
	}
	if corrupt != nil {
		corrupt(&set)
	}
	body, err := snapshot.EncodeShardSet(set)
	if err != nil {
		t.Fatalf("encode repair: %v", err)
	}
	return body, a.tick
}

// TestAFailedProofReachesTheKeyframeFallback: a repair that does not verify is
// refused without touching the world, and the guest asks for a whole world
// instead — the one answer that cannot fail the same way.
func TestAFailedProofReachesTheKeyframeFallback(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)

	corrupt, _ := outstandingRepair(t, host, guest, func(set *snapshot.CorrectionShardSet) {
		set.Shards[0].Hash++
	})

	installs := guest.world.installs()
	guest.c.applyRepair(corrupt)
	if guest.stat("snapshot.proof_failures") == 0 {
		t.Fatal("a corrupted repair passed its proof")
	}
	if guest.stat("snapshot.keyframe_fallbacks") == 0 {
		t.Fatal("a failed proof did not reach the keyframe fallback")
	}
	if got := guest.world.installs(); got != installs {
		t.Fatalf("a refused repair was installed anyway (%d installs, was %d)", got, installs)
	}
	if !guest.c.Selective().Keyframe {
		t.Fatal("the guest is not waiting for the whole world it asked for")
	}
}

// unread is a body with no bytes behind its length, which panics whatever decodes it.
func unread() []byte {
	return *(*[]byte)(unsafe.Pointer(&struct {
		at       unsafe.Pointer
		len, cap int
	}{len: 64, cap: 64}))
}

// TestARequestThatBreaksItsReaderIsRefused: a panic as a request is decoded, or as the
// repair it asks for is built, is that request's refusal, counted as any other, the second
// answered with a whole world as a repair not built is, or by a relay in words. The next
// request is served its repair, so neither left the publication's lock behind.
func TestARequestThatBreaksItsReaderIsRefused(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	runs := []*run{host, guest}
	host.c.ReceiveSelective(uint8(network.MsgStateRequest), 2, unread())
	host.c.Apply()
	if refused := host.stat("snapshot.shards_refused"); refused != 1 {
		t.Fatalf("a request that panicked its decode was refused %d times, want once", refused)
	}

	for _, r := range runs {
		r.world.advance(1) // a cadence past the last whole world, with the one below
	}
	diverge(guest, 9)
	outstandingRepair(t, host, guest, nil)
	for i := range host.c.selective.retained {
		host.c.selective.retained[i].index = nil
	}
	installs := guest.world.installs()
	deliver(runs, 2)
	if refused, sent := host.stat("snapshot.shards_refused"), host.stat("snapshot.keyframe_fallbacks"); refused != 2 || sent != 1 || guest.world.installs() != installs+1 {
		t.Fatalf("a request that panicked its repair left %d refused, %d whole worlds sent and %d installed, want 2, one and it",
			refused, sent, guest.world.installs()-installs)
	}

	diverge(guest, 13)
	outstandingRepair(t, host, guest, nil)
	deliver(runs, 2)
	if applied, sent := guest.stat("snapshot.shards_applied"), host.stat("snapshot.keyframe_fallbacks"); applied == 0 || sent != 1 {
		t.Fatalf("the request after them had %d pages applied and %d whole worlds sent in all, want its repair", applied, sent)
	}

	kept := &guest.c.selective.retained[len(guest.c.selective.retained)-1]
	kept.index = nil
	if !guest.c.serveRelayed(guest.world.Transport(), received{from: 3}, snapshot.CorrectionRequest{Tick: kept.tick}) || guest.stat("snapshot.relay_unserved") != 1 {
		t.Fatal("a relay did not answer in words a request that panicked its repair")
	}
}

// TestAnIndexThatBreaksItsReaderIsRefused: a panic as an index is decoded, as it arrives or
// as it is answered, or as it is compared, is that index's refusal, counted as any other.
// One refused as it arrives is not kept: neither its link nor its tick is the source's. The
// next index is answered, so none left the exchange's lock behind.
func TestAnIndexThatBreaksItsReaderIsRefused(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	runs := []*run{host, guest}
	diverge(guest, 9)
	outstandingRepair(t, host, guest, nil)
	deliver(runs, 2)
	state := &guest.c.selective
	source, newest := state.source, state.newest.Header.Tick
	refused := func(when string, want int64) {
		t.Helper()
		if got := guest.stat("snapshot.baseline_refusals"); got != want {
			t.Fatalf("an index that panicked its reader %s left %d refused, want %d", when, got, want)
		}
	}
	guest.c.ReceiveSelective(uint8(network.MsgStateManifest), 7, unread())
	refused("as it arrived", 1)
	if state.source != source || state.newest.Header.Tick != newest || len(state.manifests) != 0 {
		t.Fatalf("an index refused as it arrived moved the source %d to %d, the newest tick %d to %d, or left %d to answer",
			source, state.source, newest, state.newest.Header.Tick, len(state.manifests))
	}
	guest.c.answerNewest([][]byte{unread()}, 1)
	refused("as the newest", 2)
	if _, ok := guest.c.answerManifest(unread(), 1, 1); ok {
		t.Fatal("an index that panicked its reader was answered")
	}
	refused("as it was answered", 3)
	if _, _, _, ok := guest.c.compareIndex(nil, state.newest, 1); ok {
		t.Fatal("an index that panicked its comparison was answered")
	}
	refused("as it was compared", 4)

	diverge(guest, 13)
	outstandingRepair(t, host, guest, nil)
	applied := guest.stat("snapshot.shards_applied")
	if deliver(runs, 2); guest.stat("snapshot.shards_applied") == applied {
		t.Fatal("the index after them was not answered, or its repair not taken")
	}
	refused("and one that did not", 4)
}

// TestAHeldIndexIsKeptForItsOwnRun: an index held for the clock to reach its tick, or for the
// reset that opens its run, goes as another run starts and stays as its own does, unread.
func TestAHeldIndexIsKeptForItsOwnRun(t *testing.T) {
	t.Parallel()
	for _, of := range []struct {
		what      string
		run, tick uint64 // past the guest's own
		kept      bool
	}{{"the run that ends", 0, 1, false}, {"the run that starts", 1, 0, true}} {
		_, guest := exchange(t)
		at := guest.world.Position()
		world := capture(at.Tick+of.tick, 0)
		world.Header.Run, world.Header.Held = at.Run+of.run, true
		bringIndex(t, guest, 1, world)
		if len(guest.c.selective.heldManifest) == 0 {
			t.Fatalf("an index of %s, ahead of the clock, was not held", of.what)
		}
		guest.c.selective.heldManifest = unread() // which panics whoever reads it
		guest.world.mu.Lock()
		guest.world.stamp.Run++
		guest.world.mu.Unlock()
		if guest.c.followRun(); (len(guest.c.selective.heldManifest) != 0) != of.kept {
			t.Errorf("an index of %s was kept %t as the next started, want %t", of.what, !of.kept, of.kept)
		}
	}
}

// TestAnUnservedNoticeThatBreaksItsReaderIsRefused: a panic as a relay's notice is decoded is
// that notice's refusal, counted as a repair's is. What it would have ended the wait for is
// awaited still, and one that reads ends it for a whole world.
func TestAnUnservedNoticeThatBreaksItsReaderIsRefused(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)
	_, tick := outstandingRepair(t, host, guest, nil)
	guest.c.ReceiveSelective(uint8(network.MsgStateUnserved), 1, unread())
	guest.c.applyAnswers()
	if refused, awaits := guest.stat("snapshot.shards_refused"), len(guest.c.selective.awaiting); refused != 1 || awaits != 1 || guest.c.Selective().Keyframe {
		t.Fatalf("a notice that panicked its decode was refused %d times, %d still awaited, a whole world wanted %t; want once, one and none",
			refused, awaits, guest.c.Selective().Keyframe)
	}
	body, err := snapshot.EncodeUnserved(snapshot.CorrectionUnserved{Version: snapshot.ManifestVersion, Tick: tick, Term: network.FirstTerm, From: 1})
	if err != nil {
		t.Fatal(err)
	}
	guest.c.ReceiveSelective(uint8(network.MsgStateUnserved), 1, body)
	if guest.c.applyAnswers(); !guest.c.Selective().Keyframe || len(guest.c.selective.awaiting) != 0 {
		t.Fatal("the notice after one that panicked its decode did not end the wait")
	}
}

// TestARepairThatBreaksItsReaderIsRefused: a panic as a repair is decoded, or as it is
// checked and spliced, is that repair's refusal, counted as any other. The first leaves what
// is awaited to the repair that does read; the second drops it, the capture it was asked of
// as it was, for a whole world, and the next exchange is repaired as if it had never come.
func TestARepairThatBreaksItsReaderIsRefused(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	runs := []*run{host, guest}
	diverge(guest, 9)
	repair, _ := outstandingRepair(t, host, guest, nil)
	installs := guest.world.installs()
	guest.c.applyRepair(unread())
	if refused, awaits := guest.stat("snapshot.shards_refused"), len(guest.c.selective.awaiting); refused != 1 || awaits != 1 || guest.world.installs() != installs {
		t.Fatalf("a repair that panicked its decode was refused %d times, %d still awaited, %d installed; want once, one and none",
			refused, awaits, guest.world.installs()-installs)
	}
	if guest.c.applyRepair(repair); guest.world.installs() != installs+1 {
		t.Fatal("the repair after one that panicked its decode was not installed")
	}

	diverge(guest, 13)
	repair, _ = outstandingRepair(t, host, guest, nil)
	awaited := guest.c.selective.awaiting[0]
	awaited.index = nil // what a splice is proved over, once the pages are in
	before := awaited.capture
	before.World.Positions = slices.Clone(before.World.Positions)
	installs = guest.world.installs()
	guest.c.applyRepair(repair)
	if refused, proofs := guest.stat("snapshot.shards_refused"), guest.stat("snapshot.proof_failures"); refused != 2 || proofs != 1 || !guest.c.Selective().Keyframe {
		t.Fatalf("a repair that panicked its splice left %d refused, %d proofs failed, a whole world wanted %t; want 2, one and it",
			refused, proofs, guest.c.Selective().Keyframe)
	}
	if guest.world.installs() != installs || len(guest.c.selective.awaiting) != 0 || !reflect.DeepEqual(awaited.capture, before) {
		t.Fatalf("a repair that panicked its splice left %d installed, %d awaited or the capture it was asked of moved",
			guest.world.installs()-installs, len(guest.c.selective.awaiting))
	}

	for _, r := range runs {
		r.world.advance(1)
	}
	deliver(runs, 3) // the whole world it asked for
	diverge(guest, 17)
	outstandingRepair(t, host, guest, nil)
	applied := guest.stat("snapshot.shards_applied")
	if deliver(runs, 2); guest.c.Selective().Keyframe || guest.stat("snapshot.shards_applied") == applied {
		t.Fatalf("after a repair that panicked its splice a whole world is still wanted %t, or the next repair was not taken", guest.c.Selective().Keyframe)
	}
}

// TestSupersededRepairsAreRefusedRatherThanCombined: a repair answering a baseline
// the receiver has moved past is refused, so two of them can never be spliced into
// one world.
func TestSupersededRepairsAreRefusedRatherThanCombined(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)

	stale, staleTick := outstandingRepair(t, host, guest, nil)

	// The exchange completes normally: the host serves the request the guest sent,
	// the guest applies it, and the baseline the intercepted copy names is behind
	// the receiver. A newer round then puts a later one outstanding.
	deliver([]*run{host}, 1)
	deliver([]*run{guest}, 1)
	diverge(guest, 13)
	_, freshTick := outstandingRepair(t, host, guest, nil)
	if freshTick <= staleTick {
		t.Fatalf("the second round named tick %d, not later than %d", freshTick, staleTick)
	}

	installs := guest.world.installs()
	guest.c.applyRepair(stale)
	if guest.stat("snapshot.shards_refused") == 0 {
		t.Fatal("a superseded repair was accepted")
	}
	if got := guest.world.installs(); got != installs {
		t.Fatalf("a superseded repair was installed anyway (%d installs, was %d)", got, installs)
	}
	if guest.stat("snapshot.baseline_refusals") == 0 {
		t.Fatal("a superseded repair was refused for some reason other than its baseline")
	}
	if got := guest.stat("snapshot.proof_failures"); got != 0 {
		t.Fatalf("a superseded repair was spliced and then failed its root %d times", got)
	}
}

// discard drops whatever r's port holds without handing it to the protocol.
func discard(r *run) {
	port := r.world.port.(*link.MeshPort)
	buf := make([]link.Inbound, 64)
	for port.Drain(buf) == len(buf) {
	}
}

// TestAManifestNoNewerThanTheProvedWorldIsRefused: an index answering a tick this
// instance has since proved past is refused rather than compared off its tick,
// which would buy a repair refused on arrival.
func TestAManifestNoNewerThanTheProvedWorldIsRefused(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	host.world.advance(1)
	guest.world.advance(1)
	if err := host.c.Publish(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	deliver([]*run{guest}, 1)
	proved := guest.stat("snapshot.corrections_hash_only")
	if proved == 0 {
		t.Fatal("the guest did not prove the published tick")
	}
	host.c.publishMu.Lock()
	at, _ := guest.c.provedTick()
	held, ok := host.c.retainedAtLocked(at)
	host.c.publishMu.Unlock()
	if !ok {
		t.Fatal("the host retained no index for the proved tick")
	}
	body, err := snapshot.EncodeManifest(held.index.Summary())
	if err != nil {
		t.Fatal(err)
	}
	refusals := guest.stat("snapshot.baseline_refusals")
	guest.c.ReceiveSelective(uint8(network.MsgStateManifest), 1, body)
	guest.c.Apply()
	if guest.stat("snapshot.baseline_refusals") != refusals+1 || guest.stat("snapshot.corrections_hash_only") != proved {
		t.Fatal("an index for a tick already proved was answered instead of refused")
	}
}

// TestAManifestInHandIsAnsweredInPlace: an index that arrived before its tick is
// answered off the live rows as that tick closes, with no capture, when its root
// agrees; one whose root differs is captured at that close, so the repair has rows.
func TestAManifestInHandIsAnsweredInPlace(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	host.world.advance(1)
	if err := host.c.Publish(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	deliver([]*run{guest}, 1)
	guest.world.advance(1)
	guest.c.TickClosed(2)
	if guest.world.indexed != 1 || guest.world.captured != 0 {
		t.Fatalf("an agreeing tick closed with %d indexes and %d captures, want one index alone", guest.world.indexed, guest.world.captured)
	}
	guest.c.Apply()
	if guest.stat("snapshot.corrections_hash_only") != 1 || guest.stat("snapshot.manifests_in_place") != 1 {
		t.Fatalf("hash-only %d, in place %d; want the index in hand answered in place", guest.stat("snapshot.corrections_hash_only"), guest.stat("snapshot.manifests_in_place"))
	}

	host.world.advance(1)
	if err := host.c.Publish(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	deliver([]*run{guest}, 1)
	guest.world.setWorld(capture(3, 1))
	guest.c.TickClosed(3)
	if guest.world.indexed != 2 || guest.world.captured != 1 {
		t.Fatalf("a differing tick closed with %d indexes and %d captures, want the capture its repair needs", guest.world.indexed, guest.world.captured)
	}
	guest.c.Apply()
	if guest.stat("snapshot.corrections_hash_only") != 1 || guest.stat("snapshot.manifests_in_place") != 1 {
		t.Fatal("a differing root was answered as proved")
	}
}

// TestARequestThePeerHasOutgrownIsNotServed: a page request for a tick the peer has
// since proved it holds is not built or sent, since the repair would only be
// refused; the proof is the newest hash-only answer.
func TestARequestThePeerHasOutgrownIsNotServed(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)
	_, tick := outstandingRepair(t, host, guest, nil)
	guest.c.selectiveMu.Lock()
	a := guest.c.selective.awaiting[len(guest.c.selective.awaiting)-1]
	guest.c.selectiveMu.Unlock()
	req, _, _ := snapshot.CompareRequest(a.index, a.manifest)
	req.Term = a.manifest.Header.Term
	body, err := snapshot.EncodeCorrectionRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	discard(host) // the page request in flight; it is re-sent below, after the proof

	host.world.advance(1)
	guest.world.setWorld(host.world.world)
	if err := host.c.Publish(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	deliver([]*run{guest}, 1)
	deliver([]*run{host}, 1)
	if proved, _ := guest.c.provedTick(); proved <= tick {
		t.Fatalf("the guest proved %d, not past %d", proved, tick)
	}
	sent, refused := host.stat("snapshot.shards_sent"), host.stat("snapshot.shards_refused")
	host.c.ReceiveSelective(uint8(network.MsgStateRequest), 2, body)
	host.c.Apply()
	if host.stat("snapshot.shards_sent") != sent || host.stat("snapshot.shards_refused") != refused+1 {
		t.Fatal("a page request the peer had outgrown was served")
	}
}

// TestADivergedAnswerDoesNotForfeitAPeersProof: a hash-only answer stands as the
// peer's proof for half the floor, so one answer that asks for pages does not make
// the next publication a whole world the repair under way would also deliver.
func TestADivergedAnswerDoesNotForfeitAPeersProof(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	host.c.publishMu.Lock()
	keyTick := host.c.lastKeyTick
	host.c.publishMu.Unlock()
	for i := range parameter.SnapshotFloorKeyframeTicks {
		host.world.advance(1)
		guest.world.advance(1)
		if i == parameter.SnapshotFloorKeyframeTicks*3/4 {
			diverge(guest, 9)
		}
		if err := host.c.Publish(); err != nil {
			t.Fatalf("publish: %v", err)
		}
		deliver([]*run{guest}, 1)
		deliver([]*run{host}, 1)
	}
	host.c.publishMu.Lock()
	sent := host.c.lastKeyTick
	host.c.publishMu.Unlock()
	if sent != keyTick {
		t.Fatalf("the host sent a keyframe at %d for one diverged answer", sent)
	}
	if guest.stat("snapshot.shards_applied") == 0 {
		t.Fatal("the divergence was never repaired selectively")
	}
}

// TestARootMismatchIsRepairedInOneRoundTrip: a manifest carries its partition, so a
// receiver whose root differs answers at once with its page hashes and the repair
// arrives one round trip after the root, with no section index between.
func TestARootMismatchIsRepairedInOneRoundTrip(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)
	host.world.advance(1)
	guest.world.advance(1)
	if err := host.c.Publish(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	deliver([]*run{guest}, 1) // the root differs: the guest answers with its page hashes
	deliver([]*run{host}, 1)  // the repair leaves
	deliver([]*run{guest}, 1) // and lands
	if guest.stat("snapshot.pages_repaired") == 0 {
		t.Fatalf("no repair landed one round trip after the root (%d shards sent)", host.stat("snapshot.shards_sent"))
	}
}

// draining is a run whose drain beside its apply loop brings what then does.
type draining struct {
	*stub
	then func()
}

func (d draining) DrainOffTick() { d.then() }

// TestALaterTermIsChargedToTheLinkThatBroughtIt: an index or a world of a term never
// handed over is its own link's, which is no way up from then on, whichever link brings
// the next index while a repair read with it lands. A repair's is nobody's, whomever it
// names as its server.
func TestALaterTermIsChargedToTheLinkThatBroughtIt(t *testing.T) {
	t.Parallel()
	const relay, beside = 3, 4
	host, guest := exchange(t)
	guest.world.path = relay
	diverge(guest, 9)
	repair, tick := outstandingRepair(t, host, guest, nil)
	index := func(term network.AuthorityTerm) []byte {
		host.c.publishMu.Lock()
		held, _ := host.c.retainedAtLocked(tick)
		host.c.publishMu.Unlock()
		m := held.index.Summary()
		m.Header.Term = term
		body, err := snapshot.EncodeManifest(m)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	installs, landed := guest.world.installs(), false
	guest.c.inst = draining{guest.world, func() {
		if !landed && guest.world.installs() > installs {
			landed = true
			guest.c.ReceiveSelective(uint8(network.MsgStateManifest), relay, index(network.FirstTerm))
		}
	}}
	guest.c.selective.shardSets = [][]byte{repair} // its last chunk in
	guest.c.ReceiveSelective(uint8(network.MsgStateManifest), beside, index(network.FirstTerm+1))
	if guest.c.Apply(); !landed || guest.stat("network.term_refused") != 1 {
		t.Fatalf("the relay's index came as the repair landed %t, and %d later terms were refused; want it, and one", landed, guest.stat("network.term_refused"))
	}
	if let := guest.world.letGo; !guest.world.WayUp(relay) || !slices.Equal(let, []uint32{beside}) {
		t.Errorf("a later term off link %d, the relay's own index come meanwhile, let go of %v, want that link alone", beside, let)
	}

	diverge(guest, 13)
	later, _ := outstandingRepair(t, host, guest, func(set *snapshot.CorrectionShardSet) {
		set.Header.Term, set.Served = network.FirstTerm+1, relay
	})
	guest.c.applyRepair(later)
	if guest.stat("network.term_refused") != 2 || !guest.world.WayUp(relay) {
		t.Errorf("a repair of a later term that names the relay was refused %d times in all and left it the way up %t, want 2 and so",
			guest.stat("network.term_refused"), guest.world.WayUp(relay))
	}

	world := capture(tick+4, 0)
	world.Header.Term++
	body, err := snapshot.EncodeCapture(seal(world))
	if err != nil {
		t.Fatal(err)
	}
	guest.c.Receive(relay, body)
	if guest.c.Apply(); guest.stat("network.term_refused") != 3 || guest.world.WayUp(relay) {
		t.Errorf("a world of a later term off the relay's link was refused %d times in all and left it the way up %t, want 3 and not",
			guest.stat("network.term_refused"), guest.world.WayUp(relay))
	}
}

// TestARepairIsTakenFromWhomItWasAskedOf: a repair, and a refusal of one, answer what this
// instance asked one link, so off any other neither is read, nor is a repair of a tick past
// the one it asked about, and the one asked for lands after each. A second way up brings a
// copy of the index in between, which asks nothing again and turns no answer away.
func TestARepairIsTakenFromWhomItWasAskedOf(t *testing.T) {
	t.Parallel()
	const beside = 3
	host, guest := exchange(t)
	guest.world.path = beside // a relay's link, which it still hears its authority on
	diverge(guest, 9)
	from := uint32(host.world.local)
	repair, tick := outstandingRepair(t, host, guest, nil)
	refusal, err := snapshot.EncodeUnserved(snapshot.CorrectionUnserved{Version: snapshot.ManifestVersion, Tick: tick, Term: network.FirstTerm, From: beside})
	if err != nil {
		t.Fatal(err)
	}
	bring := func(from uint32, tick uint64) {
		chunks, err := link.EncodeSnapshotChunks(1, tick, repair)
		if err != nil {
			t.Fatal(err)
		}
		for _, chunk := range chunks {
			guest.c.ReceiveSelective(uint8(network.MsgStateShard), from, chunk)
		}
		guest.c.Apply()
	}
	index, err := snapshot.EncodeManifest(guest.c.selective.awaiting[0].manifest)
	if err != nil {
		t.Fatal(err)
	}
	asked := guest.stat("snapshot.request_bytes")
	guest.c.ReceiveSelective(uint8(network.MsgStateManifest), beside, index)
	guest.c.Apply()
	if again := guest.stat("snapshot.request_bytes") - asked; again != 0 {
		t.Fatalf("a copy of the index asked again in %d bytes", again)
	}
	guest.c.ReceiveSelective(uint8(network.MsgStateUnserved), beside, refusal)
	bring(beside, tick)
	if guest.stat("snapshot.pages_repaired") != 0 || guest.c.Selective().Keyframe {
		t.Fatalf("off a link it asked nothing of, %d pages were repaired and a whole world is waited for %t, want none and not",
			guest.stat("snapshot.pages_repaired"), guest.c.Selective().Keyframe)
	}
	bring(from, tick+1)
	if refused := guest.stat("snapshot.shards_refused"); refused != 3 {
		t.Fatalf("%d repairs and refusals were turned away, want the two off another link and the one past the index", refused)
	}
	if bring(from, tick); guest.stat("snapshot.pages_repaired") == 0 {
		t.Fatal("the repair it asked for was not taken after those it did not")
	}
}

// TestALinksRequestsKeepToItsShare: the requests waiting to be served are a share a link,
// its oldest giving way to its newest, so one that brings many holds up no other's.
func TestALinksRequestsKeepToItsShare(t *testing.T) {
	t.Parallel()
	const many, other = 2, 3
	host, _ := exchange(t)
	for n := range byte(parameter.MaxPlayers * parameter.SnapshotCorrectionQueue) {
		host.c.ReceiveSelective(uint8(network.MsgStateRequest), many, []byte{n})
	}
	host.c.ReceiveSelective(uint8(network.MsgStateRequest), other, []byte{0})
	const share = parameter.SnapshotCorrectionQueue
	var kept []received
	for n := range byte(share) {
		kept = append(kept, received{many, []byte{parameter.MaxPlayers*share - share + n}})
	}
	if got, want := host.c.selective.requests, append(kept, received{other, []byte{0}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v wait to be served, want the newest %d of link %d and the one of link %d", got, share, many, other)
	}
}

// TestACorrectionIsTakenOnTheWayUpInsideTheHorizon: an index is answered, and a body
// installed, where this instance hears its authority alone, though a run with no way up
// reads either off any link, and an index up to the last tick that one may have reached
// (a body: TestAJumpGoesNoFurtherThanTheHorizon). Another is refused.
func TestACorrectionIsTakenOnTheWayUpInsideTheHorizon(t *testing.T) {
	t.Parallel()
	const up, beside, horizon = 1, 3, 40
	index := func(guest *run, from uint32, cap snapshot.SharedCapture) error {
		m, err := snapshot.BuildManifest(cap, 1)
		if err != nil {
			return err
		}
		body, err := snapshot.EncodeManifest(m.Summary())
		guest.c.ReceiveSelective(uint8(network.MsgStateManifest), from, body)
		return err
	}
	body := func(guest *run, from uint32, cap snapshot.SharedCapture) error {
		body, err := snapshot.EncodeCapture(cap)
		guest.c.Receive(from, body)
		return err
	}
	for _, tc := range []struct {
		what  string
		bring func(*run, uint32, snapshot.SharedCapture) error
		from  uint32
		tick  uint64
		taken bool
	}{
		{"an index off a link that is no way up", index, beside, 30, false},
		{"an index past the horizon", index, up, horizon + 1, false},
		{"an index at the horizon", index, up, horizon, true},
		{"a body off a link that is no way up", body, beside, 30, false},
		{"a body off the way up", body, up, 30, true},
	} {
		_, guest := exchange(t)
		guest.world.horizon = horizon
		asked, applied := guest.stat("snapshot.request_bytes"), guest.stat("snapshot.corrections_applied")
		if err := tc.bring(guest, tc.from, capture(tc.tick, 0)); err != nil {
			t.Fatal(err)
		}
		guest.c.Apply()
		took := guest.stat("snapshot.request_bytes") != asked || guest.stat("snapshot.corrections_applied") != applied
		if refused := guest.stat("snapshot.baseline_refusals") + guest.stat("snapshot.corrections_refused"); took != tc.taken || (refused == 0) != tc.taken {
			t.Errorf("%s was taken %t, with %d refused, want %t", tc.what, took, refused, tc.taken)
		}
	}
}

// TestACorrectionIsItsAuthoritysAlone: an index, a whole world, a difference and a repair of
// the term held that name another author than the host followed, as another's of one term do
// past a loss, are refused and counted as a later term's are, neither heard nor taken, and
// leave what is awaited to its own. An index alone has the relay it came by let go, as a body
// goes on unread. A fork and a viewer hold to their host, and a run in no session to nobody.
func TestACorrectionIsItsAuthoritysAlone(t *testing.T) {
	t.Parallel()
	const own, other, relay = 1, 3, 4
	by := func(author uint32) snapshot.SharedCapture {
		world := capture(2, 5)
		world.Header.Authority = author
		return seal(world)
	}
	for shape, bring := range map[string]func(*run, snapshot.SharedCapture){
		"index":       func(r *run, world snapshot.SharedCapture) { bringIndex(t, r, relay, world) },
		"whole world": func(r *run, world snapshot.SharedCapture) { bringBody(t, r, relay, world) },
		"difference": func(r *run, world snapshot.SharedCapture) {
			body, err := snapshot.EncodeCorrectionDelta(snapshot.DiffCapture(r.c.installed, world))
			if err != nil {
				t.Fatal(err)
			}
			r.c.Receive(relay, body)
			r.c.Apply()
		},
	} {
		for author, want := range map[uint32]bool{own: true, other: false} {
			_, guest := exchange(t)
			guest.world.path = relay
			guest.world.advance(1)
			installs, told := guest.world.installs(), len(guest.world.told)
			bring(guest, by(author))
			took := guest.stat("snapshot.sections_compared") != 0 || guest.world.installs() != installs
			heard, refused := len(guest.world.told) != told, guest.stat("network.term_refused") != 0
			if took != want || heard != want || refused == want || guest.world.WayUp(relay) != (want || shape != "index") {
				t.Errorf("participant %d's %s was taken %t, heard %t and refused %t, its relay the way up %t; want it taken and heard %t",
					author, shape, took, heard, refused, guest.world.WayUp(relay), want)
			}
		}
	}

	host, guest := exchange(t)
	diverge(guest, 9)
	repair, _ := outstandingRepair(t, host, guest, func(set *snapshot.CorrectionShardSet) { set.Header.Authority = other })
	guest.c.applyRepair(repair)
	if refused, awaits := guest.stat("network.term_refused"), len(guest.c.selective.awaiting); refused != 1 || awaits != 1 || guest.c.Selective().Keyframe {
		t.Errorf("another's repair was refused %d times, %d still awaited, a whole world wanted %t; want once, one and none",
			refused, awaits, guest.c.Selective().Keyframe)
	}

	for what, of := range map[string]struct {
		from  uint32
		given func(*run)
		any   bool
	}{
		"a fork": {relay, func(r *run) { r.u.fork = true }, false},
		"a viewer": {0, func(r *run) {
			r.u.Open(network.SessionOffer{Host: own, Term: network.FirstTerm, Roster: roster(4)}, 0)
		}, false},
		"a run in no session": {relay, func(r *run) { r.u.term, r.u.holder = 0, 0 }, true},
	} {
		for _, author := range []uint32{own, other} {
			_, r := exchange(t)
			r.world.path = relay
			of.given(r)
			body, err := snapshot.EncodeCapture(by(author))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.c.resolve(received{of.from, body}); (err == nil) != (of.any || author == own) {
				t.Errorf("%s was handed participant %d's world, refused with %v", what, author, err)
			}
		}
	}
}

// TestAWholeWorldFollowsTheDifferenceOfItsTick: a peer that answers nothing is sent a
// difference beside the index, on a baseline it may not hold. The whole world its first
// answer asks for may be made at that same tick, and is no copy of what it could not read.
func TestAWholeWorldFollowsTheDifferenceOfItsTick(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	runs := []*run{host, guest}
	for _, ticks := range []uint64{1, parameter.SnapshotCorrectionTicks} {
		host.c.publishMu.Lock()
		_, _, err := host.c.takeKeyframe() // another link's
		host.c.peers[2].silence = silenceLimit(host.c.peers[2], host.world.TickInterval())
		host.c.publishMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range runs {
			r.world.advance(ticks)
		}
	}
	guest.c.wantWholeWorld()
	refused := guest.stat("snapshot.corrections_refused")
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	deliver(runs, 3)
	at, got, n := host.world.Position().Tick, guest.world.installedTick(), guest.stat("snapshot.corrections_refused")-refused
	if got != at || n != 1 {
		t.Fatalf("at tick %d the guest holds the world of %d with %d bodies refused, want that tick's behind the one difference", at, got, n)
	}
}

// TestAHeldTickIsProvedWhateverWasOnItsWay: a hold brings its links one round. Whatever that
// round, or its answer, meets on the link, a world still leaving, a repair begun, a relay's
// own need, and whoever sends it, at a game's first tick as at any, each guest ends holding
// the held world proved, which a join through it is served.
func TestAHeldTickIsProvedWhateverWasOnItsWay(t *testing.T) {
	t.Parallel()
	rounds := func(host *run, runs []*run, until func() bool) bool {
		t.Helper()
		for range 400 {
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			if deliver(runs, 1); until() {
				return true
			}
		}
		return false
	}
	// starts has r at the first tick of the next game, held for its host's press
	starts := func(r *run, spread int) {
		world := capture(0, spread)
		world.Header.Run++
		r.world.setWorld(seal(world))
		r.world.stamp = event.Stamp{Run: world.Header.Run}
		r.world.setHeld(true)
	}
	// read is a game so held whose host's world a joiner's gate took ahead of the round, the
	// last of the runs apart from it
	read := func(links [][2]int) (*run, *run, []*run) {
		runs := session(t, len(links)+1, links)
		rounds(runs[0], runs, func() bool { return true })
		for i, r := range runs {
			starts(r, 9*(i/len(links)))
		}
		if _, _, err := runs[0].c.KeyframeAt(2, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
		return runs[0], runs[len(links)], runs
	}
	// late is that game, the last of the runs entering it past the round, an index alone
	late := func(links [][2]int) (*run, *run, []*run) {
		runs := session(t, len(links)+1, links)
		host, last := runs[0], runs[len(links)]
		rounds(host, runs, func() bool { return true })
		for _, r := range runs[:len(links)] {
			starts(r, 0)
		}
		if _, _, err := host.c.KeyframeAt(2, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs, 1)
		}
		starts(last, 9)
		return host, last, runs
	}
	// succeeds has the second of three take the term, the first gone with what it had sent
	succeeds := func(runs []*run) (*run, *run, []*run) {
		discard(runs[2])
		rec := network.HandoffRecord{Term: network.FirstTerm + 1, Authority: 2, Predecessor: 1}
		for _, r := range runs[1:] {
			r.u.mu.Lock()
			r.u.term, r.u.holder = rec.Term, rec.Authority
			r.u.mu.Unlock()
		}
		runs[1].c.BecomeAuthority(rec)
		runs[2].c.FollowAuthority(rec)
		return runs[1], runs[2], runs[1:]
	}
	for what, hold := range map[string]func() (host, guest *run, runs []*run){
		"a world asked for again as an older one leaves": func() (*run, *run, []*run) {
			host, guest, runs := slowLink(t)
			host.c.sendKeyframeTo(host.world.port, 2, host.world.Position().Tick)
			guest.c.wantWholeWorld()
			for _, r := range runs {
				r.world.advance(4)
				r.world.setHeld(true)
			}
			return host, guest, runs
		},
		"pages asked for once an older one landed": func() (*run, *run, []*run) {
			host, guest, runs := slowLink(t)
			host.c.sendKeyframeTo(host.world.port, 2, host.world.Position().Tick)
			world := host.world.world
			world.World.Positions = slices.Clone(world.World.Positions)
			world.World.Positions[0].Value.X++
			world.Header.Tick = 5
			host.world.setWorld(seal(world))
			host.world.setHeld(true)
			guest.world.advance(3) // a tick short of the hold, whose index waits
			if !rounds(host, runs, func() bool { return guest.world.installs() > 0 }) {
				t.Fatal("the older world never landed")
			}
			guest.world.advance(1)
			guest.world.setHeld(true)
			guest.c.TickClosed(5)
			return host, guest, runs
		},
		"a round that is a keyframe's, on a link too slow for one": func() (*run, *run, []*run) {
			runs := session(t, 3, [][2]int{{1, 2}, {1, 3}})
			rounds(runs[0], runs, func() bool { return true })
			runs[0].c.publishMu.Lock()
			runs[0].c.peers[3].capacity = 1
			runs[0].c.publishMu.Unlock()
			for _, r := range runs {
				r.world.advance(parameter.SnapshotFloorKeyframeTicks)
				r.world.setHeld(true)
			}
			return runs[0], runs[2], runs
		},
		"a game held at its first tick, on a link too slow for its keyframe": func() (*run, *run, []*run) {
			runs := session(t, 3, [][2]int{{1, 2}, {1, 3}})
			rounds(runs[0], runs, func() bool { return true })
			runs[0].c.publishMu.Lock()
			runs[0].c.peers[3].capacity = 1
			runs[0].c.publishMu.Unlock()
			for i, r := range runs {
				if i == 2 { // whose own reset is late, the held round there ahead of it
					ticks := 0
					rounds(runs[0], runs, func() bool { ticks++; return ticks > 20 })
				}
				starts(r, 0)
			}
			return runs[0], runs[2], runs
		},
		"a game held at its first tick, whose world a join had read": func() (*run, *run, []*run) {
			return read([][2]int{{1, 2}})
		},
		"a game held at its first tick, whose world a join had read, behind a relay": func() (*run, *run, []*run) {
			return read([][2]int{{1, 2}, {2, 3}})
		},
		"a game held at its first tick, whose world a join had read, a guest's own reset late": func() (*run, *run, []*run) {
			return late([][2]int{{1, 2}})
		},
		"a game held at its first tick, whose world a join had read, a leaf's own reset late": func() (*run, *run, []*run) {
			return late([][2]int{{1, 2}, {2, 3}})
		},
		"a game held past its first tick, a guest's own reset late": func() (*run, *run, []*run) {
			runs := session(t, 2, [][2]int{{1, 2}})
			host, guest := runs[0], runs[1]
			rounds(host, runs, func() bool { return true })
			starts(host, 0)
			host.world.advance(5)
			if _, _, err := host.c.KeyframeAt(2, 5, time.Now()); err != nil {
				t.Fatal(err)
			}
			rounds(host, runs, func() bool { return true }) // an index alone, a game ahead of its guest
			starts(guest, 0)
			guest.world.advance(5)
			return host, guest, runs
		},
		"a game held at its first tick, whose host went as its world was leaving": func() (*run, *run, []*run) {
			runs := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
			rounds(runs[0], runs, func() bool { return true })
			for i, r := range runs {
				starts(r, 9*(i/2))
			}
			if err := runs[0].c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs[1:2], 1)
			return succeeds(runs)
		},
		"a game held at its first tick, whose host went with its world ahead of the others' own resets": func() (*run, *run, []*run) {
			runs := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
			rounds(runs[0], runs, func() bool { return true })
			starts(runs[0], 0)
			if err := runs[0].c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs[1:], 1)
			host, guest, left := succeeds(runs)
			starts(host, 0)
			starts(guest, 9)
			return host, guest, left
		},
		"a tick whose host went with a repair of a later begun": func() (*run, *run, []*run) {
			runs := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
			rounds(runs[0], runs, func() bool { return true })
			for i, r := range runs {
				r.world.advance(5 - uint64(i%2)) // the next host a tick behind
				r.world.setHeld(true)
			}
			diverge(runs[2], 9)
			if err := runs[0].c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs[1:], 1)
			repair, err := link.EncodeSnapshotChunksOf(1, runs[0].world.Position().Tick, 1, false, make([]byte, 32<<10), parameter.SnapshotCorrectionChunkBytes)
			if err != nil {
				t.Fatal(err)
			}
			runs[2].c.ReceiveSelective(uint8(network.MsgStateShard), 1, repair[0])
			return succeeds(runs)
		},
		"a peer out of the exchange whose world waits behind a repair": func() (*run, *run, []*run) {
			host, guest, runs := slowLink(t)
			repair, err := link.EncodeSnapshotChunksOf(1, 1, 1, false, make([]byte, 32<<10), parameter.SnapshotCorrectionChunkBytes)
			if err != nil {
				t.Fatal(err)
			}
			host.c.sendOwed(host.world.port, 2, owedSend{typ: network.MsgStateShard, frames: repair, tick: 1})
			host.c.sendKeyframeTo(host.world.port, 2, host.world.Position().Tick)
			host.c.widen(2)
			for _, r := range runs {
				r.world.advance(4)
				r.world.setHeld(true)
			}
			return host, guest, runs
		},
		"one behind a relay that needs a whole world": func() (*run, *run, []*run) {
			runs := session(t, 3, [][2]int{{1, 2}, {2, 3}})
			rounds(runs[0], runs, func() bool { return true })
			for _, r := range runs {
				r.world.advance(4)
				r.world.setHeld(true)
			}
			runs[2].c.wantWholeWorld()
			return runs[0], runs[2], runs
		},
	} {
		host, guest, runs := hold()
		at := host.world.Position().Tick
		if !rounds(host, runs, func() bool {
			guest.c.installedMu.Lock()
			defer guest.c.installedMu.Unlock()
			_, ok := guest.c.lastProvedLocked(at)
			return ok
		}) {
			t.Errorf("%s: the guest never proved the held tick %d, the world it installed last is of %d", what, at, guest.world.installedTick())
		}
	}
}

// TestTheNextHostsHeldRoundReachesWhoeverFollowsIt: a hold brings no round after the next
// host's one, which may reach a survivor while its own link to the lost host still stands,
// where it is refused as of a term nobody handed it. It proves the held tick under that host
// all the same once it follows it.
func TestTheNextHostsHeldRoundReachesWhoeverFollowsIt(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
	next, last := runs[1], runs[2]
	rounds := func(host *run, runs []*run) {
		for range 10 {
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs, 1)
		}
	}
	rounds(runs[0], runs)
	for _, r := range runs {
		r.world.advance(4)
		r.world.setHeld(true)
	}
	diverge(last, 9)
	lose := func(r *run) {
		r.world.port.(*link.MeshPort).Disconnect(1)
		r.c.QueuePeerLost(1)
	}
	lose(next)
	for i := 0; !next.u.isAuthority(); i++ {
		if next.c.Apply(); i > 100 {
			t.Fatal("participant 2 never took the term")
		}
	}
	rounds(next, runs[1:])
	lose(last)
	rounds(next, runs[1:])
	at := next.world.Position().Tick
	last.c.installedMu.Lock()
	defer last.c.installedMu.Unlock()
	if cap, ok := last.c.lastProvedLocked(at); !ok || cap.Header.Term != next.u.Term() {
		t.Fatalf("the survivor proved the held tick %d %t, under term %d of its host's %d", at, ok, cap.Header.Term, next.u.Term())
	}
}

// TestAHeldRoundIsSaidAgainToWhoeverAsks: a report of the term held, the notice of one that
// lost the host or of one that joined it, is answered with the newest index, by that host and
// by a relay to one behind it, though the hold brings no round. A relay that missed it asks on,
// and says it at the next, though it cannot serve that tick, having run past it. However many a
// link brings, it is answered once in half a pass, and neither a neighbor beside a relay nor
// whoever is behind one gone on alone is.
func TestAHeldRoundIsSaidAgainToWhoeverAsks(t *testing.T) {
	t.Parallel()
	runs := session(t, 4, [][2]int{{1, 2}, {2, 3}, {1, 4}, {4, 2}})
	host, relay := runs[0], runs[1]
	for _, r := range runs {
		r.world.setHeld(true)
	}
	settle := func(runs []*run) {
		for range 10 {
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs, 1)
		}
	}
	settle(runs)
	for _, c := range []struct {
		asked, asks *run
		says        [2]int
	}{{host, runs[3], [2]int{1, 1}}, {relay, runs[2], [2]int{0, 1}}, {relay, runs[3], [2]int{0, 0}}} {
		for pass, says := range c.says {
			for range 5 {
				c.asked.u.Receive(uint8(network.MsgAuthorityReport), c.asks.world.local,
					signed(network.AuthorityReport{Term: network.FirstTerm, From: link.PeerID(c.asks.world.local), Host: 1, Lost: true}))
				if err := host.c.PublishDue(); err != nil {
					t.Fatal(err)
				}
			}
			if got := arriving(c.asks, network.MsgStateManifest); got != says {
				t.Errorf("asked 5 times in pass %d, participant %d sent participant %d %d indexes; want %d",
					pass, c.asked.world.local, c.asks.world.local, got, says)
			}
			rewind(c.asked, parameter.NetworkRejoinPassInterval/2)
			settle(runs[:2])
		}
	}
	relay.c.selective.retained = nil
	rewind(relay, parameter.NetworkRejoinPassInterval)
	relay.u.Receive(uint8(network.MsgAuthorityReport), 3, signed(network.AuthorityReport{Term: network.FirstTerm, From: 3, Host: 1}))
	if got := arriving(runs[2], network.MsgStateManifest); got != 1 {
		t.Errorf("a relay with nothing of the held tick to serve said its host's hold %d times; want 1", got)
	}
	rewind(relay, parameter.NetworkRejoinPassInterval)
	relay.u.giveUp("criterion")
	relay.u.Receive(uint8(network.MsgAuthorityReport), 3, signed(network.AuthorityReport{Term: network.FirstTerm, From: 3, Host: 1, Lost: true}))
	if got := arriving(runs[2], network.MsgStateManifest); got != 0 {
		t.Errorf("gone on alone, a relay said its lost host's word again %d times", got)
	}
}

// ending is a mesh node whose run's hold ends as its first index goes out.
type ending struct {
	*link.MeshPort
	ends func()
}

func (p *ending) Send(id uint32, kind uint8, body []byte) bool {
	if ends := p.ends; ends != nil && kind == uint8(network.MsgStateManifest) {
		p.ends = nil
		ends()
	}
	return p.MeshPort.Send(id, kind, body)
}

// TestAHoldsEndIsSaidAheadOfTheNextTick: as its hold ends a host tells every link so, and a
// relay whoever is behind it, though its next tick never closes: one that ends as the held
// round goes out too, behind that round. One no round named says nothing.
func TestAHoldsEndIsSaidAheadOfTheNextTick(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"stood", "as its round goes out", "before any round"} {
		runs := session(t, 3, [][2]int{{1, 2}, {2, 3}})
		host := runs[0]
		if err := host.c.PublishDue(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 4)
		for _, r := range runs {
			r.world.advance(1)
			r.world.setHeld(true)
		}
		port := &ending{MeshPort: host.world.port.(*link.MeshPort)}
		host.world.port = port
		end := func() {
			host.world.setHeld(false)
			host.c.HoldEnded(port)
		}
		if when == "as its round goes out" {
			port.ends = end
		}
		if when != "before any round" {
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
		}
		if when == "stood" {
			deliver(runs, 4)
			for _, r := range runs[1:] {
				if !r.u.holds {
					t.Fatalf("participant %d never heard its host's hold", r.world.local)
				}
			}
		}
		if when != "as its round goes out" {
			end()
		}
		deliver(runs[1:], 4) // the host's loop stands
		for _, r := range runs[1:] {
			h, _, _ := r.c.newestIndex()
			if r.u.holds || h.Held {
				t.Errorf("a hold ended %s, participant %d holds its host's last word as that it holds", when, r.world.local)
			}
		}
	}
}

// TestAHeldNeedGoesUpOnce: two relays that each heard the held index last from the other pass
// the need of one behind them to the authority where they hold a link to it, and to each
// other once at most where they hold none: what a hold is asked ends. One that wanted a
// whole world itself and had asked for none passes it as one that wanted none, and a need
// that follows the world it was sent goes up as the first did.
func TestAHeldNeedGoesUpOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		links [][2]int
		a     int // the relay the one that asks is behind, the last of the runs, and the next is the other
		stood bool
		sent  int64
	}{
		{links: [][2]int{{1, 2}, {1, 3}, {2, 3}, {2, 4}}, a: 1, sent: 1},
		{links: [][2]int{{1, 2}, {1, 3}, {2, 3}, {2, 4}}, a: 1, stood: true, sent: 1},
		{links: [][2]int{{1, 2}, {2, 3}, {2, 4}, {3, 4}, {3, 5}}, a: 2},
		{links: [][2]int{{1, 2}, {2, 3}, {2, 4}, {3, 4}, {3, 5}}, a: 2, stood: true},
	} {
		runs := session(t, len(tc.links), tc.links)
		host, a, b, leaf := runs[0], runs[tc.a], runs[tc.a+1], runs[len(runs)-1]
		for range 2 {
			if err := host.c.Publish(); err != nil {
				t.Fatal(err)
			}
			deliver(runs, 3)
			for _, r := range runs {
				r.world.advance(1)
			}
		}
		a.world.path, b.world.path = b.world.local, a.world.local
		a.world.behind = func() []uint32 { return []uint32{b.world.local, leaf.world.local} }
		b.world.behind = func() []uint32 { return []uint32{a.world.local} }
		for _, r := range runs {
			r.world.advance(2)
			r.world.setHeld(true)
		}
		if err := host.c.PublishDue(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 6)
		a.c.selectiveMu.Lock()
		a.c.selective.source = b.world.local
		a.c.selectiveMu.Unlock()
		b.c.selectiveMu.Lock()
		b.c.selective.source = a.world.local
		b.c.selectiveMu.Unlock()
		if tc.stood && !a.c.wantAnother() { // as an install it refused leaves it: wanted, and nothing sent
			t.Fatalf("over %v the relay's first refusal wanted no whole world", tc.links)
		}
		sent := host.stat("snapshot.keyframe_fallbacks")
		leaf.c.requestKeyframe(a.world.local, leaf.c.selective.newest)
		deliver(runs, 20)
		asked := func() int64 { return a.stat("snapshot.request_bytes") + b.stat("snapshot.request_bytes") }
		was := asked()
		if deliver(runs, 100); asked() != was {
			t.Errorf("over %v, stood %t, the relays asked in %d more bytes a hundred rounds on", tc.links, tc.stood, asked()-was)
		}
		if n := host.stat("snapshot.keyframe_fallbacks") - sent; n != tc.sent {
			t.Errorf("over %v, stood %t, the authority sent %d whole worlds for the one behind them, want %d", tc.links, tc.stood, n, tc.sent)
		}
		if tc.sent == 0 {
			continue
		}
		was = asked() // the world came, so one asked for after it is another need
		leaf.c.requestKeyframe(a.world.local, leaf.c.selective.newest)
		if deliver(runs, 20); asked() == was {
			t.Errorf("over %v, stood %t, a need that followed the whole world was not passed up", tc.links, tc.stood)
		}
	}
}

// TestARelaysOwnNeedNamesThoseBehindIt: a relay that asks for a whole world still answers for
// those behind it, so the authority floods no body for want of somebody to answer.
func TestARelaysOwnNeedNamesThoseBehindIt(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {2, 3}})
	for range 3 {
		for _, r := range runs {
			r.world.advance(parameter.SnapshotCorrectionTicks)
		}
		if err := runs[0].c.Publish(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 4)
	}
	behind := func() uint64 {
		runs[0].c.publishMu.Lock()
		defer runs[0].c.publishMu.Unlock()
		return runs[0].c.provedLocked([]uint32{2})[3]
	}
	if behind() == 0 {
		t.Fatal("the relay never answered for the one behind it")
	}
	runs[1].c.selectiveMu.Lock()
	newest := runs[1].c.selective.newest
	runs[1].c.selectiveMu.Unlock()
	runs[1].c.requestKeyframe(1, newest)
	if deliver(runs[:1], 1); behind() == 0 {
		t.Fatal("a relay that asked for a whole world answers for nobody behind it")
	}
}

// TestAPeersStandingEndsWithItsGame: a peer read as silent, or out of the exchange for a
// wide repair, is in it again from the next game's first round. On a link too slow for a
// keyframe that round is the index alone, whoever nobody can answer for: no whole world of
// that game was read yet for a difference to name.
func TestAPeersStandingEndsWithItsGame(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	runs := []*run{host, guest}
	host.world.mu.Lock()
	host.world.roster = append(roster(2), network.RosterEntry{ID: 3, Slot: 2}) // whom no link here is behind
	host.world.mu.Unlock()
	host.c.widen(2)
	host.c.publishMu.Lock()
	p := host.c.peers[2]
	p.capacity, p.capacityTick, p.silence, p.plan.Constrained = 1, 400, 99, true
	host.c.publishMu.Unlock()
	for i, r := range runs {
		world := capture(1, 9*i)
		world.Header.Run++
		r.world.setWorld(seal(world))
		r.world.stamp.Run++
	}
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	if p.silence != 1 || p.capacity != 1 {
		t.Errorf("a peer sent the first index of a game reads as silent for %d, its link at %g bytes a second, want one and what it showed", p.silence, p.capacity)
	}
	deliver(runs, 3)
	if pages, refused := guest.stat("snapshot.pages_repaired"), guest.stat("snapshot.corrections_refused"); pages == 0 || refused != 0 {
		t.Errorf("the first round of a new game repaired %d pages with %d bodies refused, want its pages and no body", pages, refused)
	}
}

// TestAWidenedPeerTakesTheIndexOnceItsBaselineMoved: the bodies a peer out of the exchange
// is owed name the last whole world made. Once that is one another link was sent, this peer
// could read none of them, so it is sent the index and repaired by its pages.
func TestAWidenedPeerTakesTheIndexOnceItsBaselineMoved(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}})
	host, wide := runs[0], runs[1]
	if err := host.c.PublishDue(); err != nil {
		t.Fatal(err)
	}
	for id := uint32(2); id <= 3; id++ {
		deliver(runs, 1)
		for _, r := range runs {
			r.world.advance(parameter.SnapshotCadenceMinTicks)
		}
		host.c.sendKeyframeTo(host.world.port, id, host.world.Position().Tick)
		if id == 2 {
			host.c.widen(id)
		}
	}
	deliver(runs, 1)
	refused := wide.stat("snapshot.corrections_refused")
	for _, r := range runs {
		r.world.advance(parameter.SnapshotCorrectionTicks)
	}
	host.world.setWorld(capture(host.world.Position().Tick, 1))
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	deliver(runs, 3)
	if at, got, n := host.world.Position().Tick, wide.world.installedTick(), wide.stat("snapshot.corrections_refused")-refused; got != at || n != 0 {
		t.Fatalf("the publication at tick %d left the widened peer at the world of %d with %d bodies refused, want it repaired", at, got, n)
	}
}

// TestAWidenedPeerIsServedForItsWholeWindow: a peer dropped out of the exchange for
// a repair wider than the world it aimed at is owed the whole body for every round
// it is out, the final one included. The skip and the fallback are one decision —
// deriving the second from the counter the first spent left the last round sending
// neither an index nor a body, which is a stall the protocol has no answer for.
func TestAWidenedPeerIsServedForItsWholeWindow(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)

	// What serveOne reaches when a repair is not worth sending.
	host.c.widen(uint32(guest.world.local))

	keyframes := host.stat("snapshot.keyframes")
	for round := range parameter.SnapshotManifestSilenceCorrections {
		sent := host.stat("snapshot.correction_bytes_sent")
		host.world.advance(1)
		if err := host.c.Publish(); err != nil {
			t.Fatalf("round %d publish: %v", round, err)
		}
		if host.stat("snapshot.correction_bytes_sent") == sent {
			t.Fatalf("round %d of the widen window left the peer with neither an index nor a body", round)
		}
	}
	if got := host.stat("snapshot.keyframes"); got != keyframes {
		t.Fatalf("the window crossed a keyframe (%d, was %d), which every peer is sent anyway; "+
			"this run did not exercise the fallback it is about", got, keyframes)
	}

	// The window is over: the peer is back in the exchange.
	manifests := host.stat("snapshot.manifests_sent")
	host.world.advance(1)
	if err := host.c.Publish(); err != nil {
		t.Fatalf("publish after the window: %v", err)
	}
	if host.stat("snapshot.manifests_sent") <= manifests {
		t.Fatal("the peer never returned to the selective exchange")
	}
}

// TestASilentPeerIsSentTheIndexBesideItsBody: a peer that answers nothing is owed bodies,
// deltas on a baseline another link's keyframe may have moved past the one it holds, so the
// index goes on to it beside each: the first it answers ends the silence.
func TestASilentPeerIsSentTheIndexBesideItsBody(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	host.c.publishMu.Lock()
	host.c.peers[2].capacity = 1 // a link that takes no whole world on schedule
	host.world.advance(1)
	_, _, err := host.c.takeKeyframe() // a join's, which this peer is not sent
	host.c.publishMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	guest.world.advance(1)
	publish := func() int {
		for _, r := range []*run{host, guest} {
			r.world.advance(1)
		}
		if err := host.c.Publish(); err != nil {
			t.Fatal(err)
		}
		return host.c.Selective().PeerState[2].Silence
	}
	bodies, silence := host.stat("snapshot.correction_bytes_sent"), 0
	for range parameter.SnapshotManifestSilenceCorrections + 2 {
		silence = publish()
		discard(guest)
	}
	if silence < parameter.SnapshotManifestSilenceCorrections || host.stat("snapshot.correction_bytes_sent") == bodies {
		t.Fatalf("a peer that answered nothing reads as silent for %d indexes and was sent no body", silence)
	}
	publish()
	deliver([]*run{guest, host}, 2)
	if guest.stat("snapshot.corrections_refused") != 1 {
		t.Fatal("the body on a baseline the peer does not hold was not refused")
	}
	if silence := host.c.Selective().PeerState[2].Silence; silence != 0 || guest.stat("snapshot.corrections_hash_only") != 1 {
		t.Fatalf("the peer heard again answered %d indexes, and %d stand unanswered, want one and none", guest.stat("snapshot.corrections_hash_only"), silence)
	}
}

// TestAStaleRequestIsSupersededUnlessItAsksForAWorld: a request naming a tick the
// authority has let go of was overtaken by the indexes sent since, so it costs the
// peer no whole world; one that asks for a whole world gets it, whatever it names.
func TestAStaleRequestIsSupersededUnlessItAsksForAWorld(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)
	stale := func(world bool) {
		t.Helper()
		guest.c.selectiveMu.Lock()
		guest.c.selective.wantKeyframe = world
		guest.c.selectiveMu.Unlock()
		host.world.advance(1)
		guest.world.advance(1)
		if err := host.c.Publish(); err != nil {
			t.Fatalf("publish: %v", err)
		}
		deliver([]*run{guest}, 1)
		for range parameter.SnapshotManifestRetention {
			host.world.advance(1)
			if err := host.c.Publish(); err != nil {
				t.Fatalf("publish: %v", err)
			}
		}
		deliver([]*run{host}, 1)
		deliver([]*run{guest}, 1)
	}

	stale(false)
	if guest.c.Selective().Keyframe {
		t.Fatal("a superseded request left the guest waiting for a whole world")
	}
	installs := guest.world.installs()
	stale(true)
	if guest.world.installs() == installs {
		t.Fatal("a guest that asked for a whole world was refused one for naming a tick let go")
	}
}

// TestAPeerThatProvedTheWorldIsNotSentAKeyframe: a hash-only answer meets the
// convergence floor as a keyframe would, so the keyframe period passing sends none.
// A participant behind a relay proves it in the relay's own answer.
func TestAPeerThatProvedTheWorldIsNotSentAKeyframe(t *testing.T) {
	t.Parallel()
	for _, relayed := range []bool{false, true} {
		n, links := 2, [][2]int{{1, 2}}
		if relayed {
			n, links = 3, [][2]int{{1, 2}, {2, 3}}
		}
		runs := session(t, n, links)
		host := runs[0]
		if err := host.c.PublishDue(); err != nil {
			t.Fatalf("keyframe: %v", err)
		}
		deliver(runs[1:], 1)
		host.c.publishMu.Lock()
		keyTick := host.c.lastKeyTick
		host.c.publishMu.Unlock()

		for range parameter.SnapshotFloorKeyframeTicks + parameter.SnapshotCorrectionTicks {
			for _, r := range runs {
				r.world.advance(1)
			}
			if err := host.c.Publish(); err != nil {
				t.Fatalf("publish: %v", err)
			}
			deliver(runs, 1)
		}
		host.c.publishMu.Lock()
		sent := host.c.lastKeyTick
		host.c.publishMu.Unlock()
		if sent != keyTick {
			t.Fatalf("relayed=%t: the host's last keyframe is at %d, want %d", relayed, sent, keyTick)
		}
		for _, r := range runs[1:] {
			if r.stat("snapshot.corrections_hash_only") == 0 {
				t.Fatalf("relayed=%t: participant %d never proved it held the host's world", relayed, r.world.local)
			}
		}
	}
}

// TestARepairTravelsInChunksAndIsBoundedByTheKeyframe: a shard set leaves as a body
// does, in chunks the receiver applies only once whole, and a repair's width is
// judged against the keyframe it stands in for rather than against a frame. One wider
// is answered with that world, and counted once.
func TestARepairTravelsInChunksAndIsBoundedByTheKeyframe(t *testing.T) {
	t.Parallel()
	host, guest := exchange(t)
	diverge(guest, 9)
	body, tick := outstandingRepair(t, host, guest, nil)

	chunks, err := link.EncodeSnapshotChunksOf(1, tick, 1, false, body, 64)
	if err != nil || len(chunks) < 3 {
		t.Fatalf("chunking the repair: %v (%d chunks)", err, len(chunks))
	}
	from := uint32(host.world.local)
	for _, chunk := range chunks[:len(chunks)-1] {
		guest.c.ReceiveSelective(uint8(network.MsgStateShard), from, chunk)
	}
	guest.c.applyAnswers()
	if guest.stat("snapshot.pages_repaired") != 0 {
		t.Fatal("a repair was applied before its last chunk arrived")
	}
	guest.c.ReceiveSelective(uint8(network.MsgStateShard), from, chunks[len(chunks)-1])
	guest.c.applyAnswers()
	if guest.stat("snapshot.pages_repaired") == 0 {
		t.Fatal("the assembled repair was not applied")
	}

	host.c.publishMu.Lock()
	host.c.sizes.Keyframe = 3 * link.MaxPayloadSize
	host.c.publishMu.Unlock()
	if !host.c.repairIsWorthSending(2 * link.MaxPayloadSize) {
		t.Fatal("a repair wider than a frame but narrower than the keyframe was refused")
	}
	if host.c.repairIsWorthSending(4 * link.MaxPayloadSize) {
		t.Fatal("a repair wider than the keyframe was sent")
	}
	// A guest that takes the term has measured no keyframe of its own and prices against
	// the whole world it installed, here the one the exchange opened with.
	if guest.c.repairIsWorthSending(link.MaxSnapshotBytes / 2) {
		t.Fatal("a successor would send a repair wider than the keyframe it installed")
	}
	if !guest.c.repairIsWorthSending(64) {
		t.Fatal("a successor would refuse a repair narrower than the keyframe it installed")
	}

	host.c.publishMu.Lock()
	host.c.sizes.Keyframe = 1
	host.c.publishMu.Unlock()
	fallbacks := host.stat("snapshot.keyframe_fallbacks")
	diverge(guest, 9)
	for _, r := range []*run{host, guest} {
		r.world.advance(1)
	}
	if err := host.c.Publish(); err != nil {
		t.Fatal(err)
	}
	deliver([]*run{host, guest}, 3)
	if got := host.stat("snapshot.keyframe_fallbacks") - fallbacks; got != 1 {
		t.Fatalf("a repair wider than the world counted %d fallbacks, want the one world sent for it", got)
	}
}
