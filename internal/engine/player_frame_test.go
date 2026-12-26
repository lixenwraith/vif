package engine

import (
	"encoding/binary"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath/physics"
)

// playerLeaves reads a world's player domain as a frame holds it.
func playerLeaves(w *World) (f playerFrame) {
	var order []int32
	w.capturePlayerLeaves(&f, &order)
	return f
}

// samePlayerDomain reports whether two worlds hold one player domain, a float to
// its quantum.
func samePlayerDomain(a, b *World) bool {
	fa, fb := playerLeaves(a), playerLeaves(b)
	for i := range fa {
		if !slices.Equal(fa[i].entities, fb[i].entities) || !slices.Equal(fa[i].ends, fb[i].ends) ||
			!slices.Equal(fa[i].leaves, fb[i].leaves) {
			return false
		}
	}
	return true
}

// playedWorld is a world holding a player domain across its stores, a row of fixed
// width, of floats, of a slice and of no leaf among them, beside a shared glyph.
func playedWorld() (w *World, glyph, mote, flight core.Entity) {
	w = NewWorld()
	glyph = w.CreateEntity(core.DomainPlayer)
	w.Positions.SetPosition(glyph, component.PositionComponent{X: 3, Y: 4})
	w.Components.Glyph.SetComponent(glyph, component.GlyphComponent{Rune: 'a', Level: 1})
	mote = w.CreateEntity(core.DomainPlayer)
	w.Positions.SetPosition(mote, component.PositionComponent{X: 7, Y: 2})
	w.Components.Kinetic.SetComponent(mote, component.KineticComponent{Kinetic: physics.Kinetic{PreciseX: 7.3, PreciseY: 2.71, VelX: -4.5, VelY: 0.001}})
	w.Components.Timer.SetComponent(mote, component.TimerComponent{Slots: [component.TimerSlotCount]component.Countdown{{Remaining: 700 * time.Millisecond, Duration: time.Second}}})
	w.Components.Death.SetComponent(mote, component.DeathComponent{})
	flight = w.CreateEntity(core.DomainPlayer)
	w.Components.Spirit.SetComponent(flight, component.SpiritComponent{LandX: 9, Parts: []component.SpiritPart{{FromX: 1.5, ToX: 2.25, Rune: 'x'}, {FromY: -3, Rune: 'y'}}})
	gold := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(gold, component.PositionComponent{X: 1, Y: 1})
	w.Components.Glyph.SetComponent(gold, component.GlyphComponent{Rune: 'g'})
	return w, glyph, mote, flight
}

// TestAPlayerFrameBringsAnotherWorldToItsPlayersDomain: a whole frame, then one of
// differences, leave the world they are installed in holding the sender's player
// domain and nothing of its own, whatever that world did to it meanwhile, with its
// shared entities as they were and its allocator past the sender's.
func TestAPlayerFrameBringsAnotherWorldToItsPlayersDomain(t *testing.T) {
	src, glyph, mote, flight := playedWorld()
	dst := NewWorld()
	kept := dst.CreateEntity(core.DomainShared)
	dst.Positions.SetPosition(kept, component.PositionComponent{X: 5, Y: 5})
	var stale core.Entity // past the sender's, where glyph is an entity both allocated
	for range 5 {
		stale = dst.CreateEntity(core.DomainPlayer)
	}
	dst.Components.Glyph.SetComponent(stale, component.GlyphComponent{Rune: 'z'})
	dst.Components.Nugget.SetComponent(glyph, component.NuggetComponent{Char: 'n'})

	var enc, dec PlayerCoder
	take := func(frame []byte) {
		t.Helper()
		if err := dec.Decode(frame); err != nil {
			t.Fatal(err)
		}
		if err := dec.Install(dst, false); err != nil {
			t.Fatal(err)
		}
		if !samePlayerDomain(src, dst) {
			t.Fatalf("the world installed in holds another player domain:\n%+v\nwant\n%+v", dst.CapturePlayerWorld(), src.CapturePlayerWorld())
		}
		if pos, ok := dst.Positions.GetPosition(kept); !ok || pos.X != 5 || len(dst.CaptureSharedWorld().Positions) != 1 {
			t.Fatal("an install moved the shared world")
		}
	}
	whole := enc.Encode(nil, src, false, 0)
	take(whole)
	if dst.HasEntity(stale) {
		t.Fatal("a player entity of the world's own outlived an install")
	}
	if got := enc.Encode(nil, src, false, 0); len(got) != 2 {
		t.Fatalf("a domain that held encodes to %d bytes, want its flags and no store", len(got))
	}
	if err := dec.Decode([]byte{0, 0}); err != nil {
		t.Fatal(err)
	}

	// The sender plays on, and the receiver's own systems touch what it was handed
	src.DestroyEntity(glyph)
	src.Components.Death.RemoveEntity(mote)
	k, _ := src.Components.Kinetic.GetPtr(mote)
	k.PreciseX, k.VelY = 6.85, 12
	src.Positions.SetPosition(mote, component.PositionComponent{X: 6, Y: 2})
	s, _ := src.Components.Spirit.GetPtr(flight)
	s.Parts = append(s.Parts, component.SpiritPart{ToY: 8})
	var born core.Entity // past what the receiver's own allocator has issued
	for range 10 {
		born = src.CreateEntity(core.DomainPlayer)
	}
	src.Components.Nugget.SetComponent(born, component.NuggetComponent{Char: 'q'})
	dst.Components.Kinetic.RemoveEntity(mote)
	dst.Positions.SetPosition(mote, component.PositionComponent{X: 0, Y: 0})
	dst.Components.Flash.SetComponent(dst.CreateEntity(core.DomainPlayer), component.FlashComponent{})

	differences := enc.Encode(nil, src, false, 0)
	if len(differences) >= len(whole) {
		t.Fatalf("differences took %d bytes, the whole frame %d", len(differences), len(whole))
	}
	take(differences)
	if dst.HasEntity(glyph) {
		t.Fatal("an entity its player destroyed is still held, its stores emptied")
	}
	if next := dst.CreateEntity(core.DomainPlayer); next.ID() <= born.ID() {
		t.Fatalf("the world allocates player entity %d, at or under the frame's %d", next.ID(), born.ID())
	}
}

// TestAFrameOverItsBudgetSendsItsFewRowsAndTheRestInTurn: past its budget a frame
// carries the stores that fit, smallest first, then of those left the one whose turn
// it is, with every row gone and set, and says it is partial. The world it is
// installed in keeps its own of a row whose store waits, unless told to take the
// frame whole, and holds the sender's domain once a frame leaves nothing waiting.
func TestAFrameOverItsBudgetSendsItsFewRowsAndTheRestInTurn(t *testing.T) {
	const budget = 28 // one row's change or twelve one-leaf rows', not both, and none of forty
	src, dst := NewWorld(), NewWorld()
	var motes []core.Entity
	for i := range 40 {
		e := src.CreateEntity(core.DomainPlayer)
		src.Positions.SetPosition(e, component.PositionComponent{X: i, Y: 1})
		src.Components.Kinetic.SetComponent(e, component.KineticComponent{Kinetic: physics.Kinetic{PreciseX: float64(i)}})
		src.Components.Timer.SetComponent(e, component.TimerComponent{})
		motes = append(motes, e)
	}
	few := src.CreateEntity(core.DomainPlayer)
	src.Components.Glyph.SetComponent(few, component.GlyphComponent{Rune: 'a'})
	var pebbles []core.Entity
	for range 12 {
		e := src.CreateEntity(core.DomainPlayer)
		src.Components.Nugget.SetComponent(e, component.NuggetComponent{Char: 'a'})
		pebbles = append(pebbles, e)
	}
	var enc, dec, unbound PlayerCoder
	take := func() int {
		t.Helper()
		frame := enc.Encode(nil, src, false, budget)
		if err := dec.Decode(frame); err != nil {
			t.Fatal(err)
		}
		if err := dec.Install(dst, false); err != nil {
			t.Fatal(err)
		}
		return len(frame)
	}
	row := func(w *World) (y int, precise float64, remaining time.Duration, one, twelve rune) {
		pos, _ := w.Positions.GetPosition(motes[0])
		k, _ := w.Components.Kinetic.GetComponent(motes[0])
		c, _ := w.Components.Timer.GetComponent(motes[0])
		g, _ := w.Components.Glyph.GetComponent(few)
		n, _ := w.Components.Nugget.GetComponent(pebbles[0])
		return pos.Y, k.PreciseY, c.Slots[0].Remaining, g.Rune, n.Char
	}
	climb := func(y int, r rune) {
		for _, e := range motes {
			pos, _ := src.Positions.GetPosition(e)
			src.Positions.SetPosition(e, component.PositionComponent{X: pos.X, Y: y})
		}
		g, _ := src.Components.Glyph.GetPtr(few)
		g.Rune = r
		for _, e := range pebbles {
			n, _ := src.Components.Nugget.GetPtr(e)
			n.Char = r
		}
	}
	take()
	unbound.Encode(nil, src, false, 0)
	if dec.Partial() || !samePlayerDomain(src, dst) {
		t.Fatal("a frame that stands alone waited on its budget")
	}

	climb(2, 'b')
	for _, e := range motes {
		k, _ := src.Components.Kinetic.GetPtr(e)
		k.PreciseY = 2.5
		c, _ := src.Components.Timer.GetPtr(e)
		c.Slots[0].Remaining = time.Second
	}
	born := src.CreateEntity(core.DomainPlayer)
	src.Components.Flash.SetComponent(born, component.FlashComponent{})
	if first, all := take(), len(unbound.Encode(nil, src, false, 0)); !dec.Partial() || first >= all {
		t.Fatalf("a frame of %d bytes, %d unbound, left nothing waiting past a budget of %d", first, all, budget)
	}
	if y, precise, remaining, one, twelve := row(dst); y != 2 || precise == 2.5 || remaining == time.Second || one != 'b' || twelve != 'a' ||
		!dst.Components.Flash.HasEntity(born) {
		t.Fatalf("the frame carried a row to y %d, %g and %s, the one row to %q and the twelve to %q, the entity born held %v: want the smallest store, the first of the rest and every row set",
			y, precise, remaining, one, twelve, dst.Components.Flash.HasEntity(born))
	}

	// What went changes again: the smallest goes, and of the rest the next in turn
	climb(3, 'c')
	c, _ := dst.Components.Timer.GetPtr(motes[0])
	c.Slots[0].Remaining = 7
	take()
	if y, precise, remaining, one, twelve := row(dst); y != 2 || precise == 2.5 || remaining != 7 || one != 'c' || twelve != 'c' {
		t.Fatalf("the next frame left the row at y %d, %g and %s, the one row at %q and the twelve at %q: want the smallest store, the next of the rest in turn, and the receiver's own where one still waits",
			y, precise, remaining, one, twelve)
	}
	if err := dec.Install(dst, true); err != nil {
		t.Fatal(err)
	}
	if _, _, remaining, _, _ := row(dst); remaining == 7 {
		t.Fatal("an install told to take its frame whole left a row the receiver made")
	}
	for range 3 {
		take()
	}
	if dec.Partial() || !samePlayerDomain(src, dst) {
		t.Fatal("the frames after a budget ran out never carried what waited")
	}
}

// setFrame is a frame that sets n one-leaf rows of a store whole, from entity first on.
func setFrame(flags byte, store, first, n int) []byte {
	var rows storeLeaves
	set := make([]int32, n)
	for i := range n {
		rows.leaves = append(rows.leaves, 1)
		rows.add(core.MakeEntity(core.DomainPlayer, uint64(first+i)), 0)
		set[i] = int32(i)
	}
	dst := binary.AppendUvarint([]byte{flags}, 1<<store)
	dst = appendSet(appendIDs(dst, 0, nil), set, &rows)
	return append(dst, 0) // no row changed
}

// TestADecoderHoldsOneDomainsWorth: frames of differences add rows to the domain held up
// to parameter.FeedPlayerHeld rows and leaves over all its stores. The one that would pass
// it is refused with what was held, and a whole frame starts the decoder again.
func TestADecoderHoldsOneDomainsWorth(t *testing.T) {
	t.Parallel()
	const frames = 4
	const rows = parameter.FeedPlayerHeld / frames / 2 // a row and its leaf each
	var dec PlayerCoder
	for i := range frames {
		flags := byte(0)
		if i == 0 {
			flags = playerFrameKey
		}
		if err := dec.Decode(setFrame(flags, 3+i%2, 1+i*rows, rows)); err != nil {
			t.Fatalf("frame %d of %d, %d rows each: %v", i+1, frames, rows, err)
		}
	}
	if err := dec.Decode(setFrame(0, 3, 1+frames*rows, 1)); err == nil {
		t.Fatalf("a row past the %d rows and leaves a decoder holds was taken", parameter.FeedPlayerHeld)
	}
	if err := dec.Decode(setFrame(0, 3, 1, 1)); !errors.Is(err, ErrPlayerFrameUnkeyed) {
		t.Fatalf("after a refused frame differences read %v, want nothing held to apply them to", err)
	}
	if err := dec.Decode(setFrame(playerFrameKey, 3, 1, 1)); err != nil {
		t.Fatalf("a whole frame did not start the decoder again: %v", err)
	}
}

// TestAViewersRowIsHeldToItsRanges: a player's row is written into a viewer's world inside
// the ranges a decoded shared one is held to. One past them is left out until it is back
// inside, whether the viewer held it, the rows beside it and the frames after it written, and
// an entity of no other row goes with it.
func TestAViewersRowIsHeldToItsRanges(t *testing.T) {
	played, viewer := NewWorld(), NewWorld()
	var enc, dec PlayerCoder
	glyph, beside := played.CreateEntity(core.DomainPlayer), played.CreateEntity(core.DomainPlayer)
	kind, spot := played.CreateEntity(core.DomainPlayer), played.CreateEntity(core.DomainPlayer) // one row each
	for i, tc := range []struct {
		kind         component.GlyphType
		x            int
		taken, stood bool
	}{
		{component.GlyphGold + 1, 1, false, true}, {component.GlyphGold, 2, true, true},
		{component.GlyphGold + 1, 3, false, true}, {component.GlyphGold, component.CellMax + 1, true, false},
	} {
		for _, e := range []core.Entity{glyph, kind} {
			played.Components.Glyph.SetComponent(e, component.GlyphComponent{Rune: 'a', Type: tc.kind})
		}
		for _, e := range []core.Entity{glyph, spot} {
			played.Positions.SetPosition(e, component.PositionComponent{X: tc.x, Y: 1})
		}
		played.Components.Glyph.SetComponent(beside, component.GlyphComponent{Rune: rune('b' + i), Type: component.GlyphGold})
		if err := dec.Decode(enc.Encode(nil, played, i == 0, 0)); err != nil {
			t.Fatal(err)
		}
		if err := dec.Install(viewer, i == 0); err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if held := viewer.Components.Glyph.HasEntity(glyph); held != tc.taken || viewer.HasEntity(kind) != tc.taken {
			t.Errorf("frame %d wrote a glyph of type %d %t, its entity alone %t, want %t", i, tc.kind, held, viewer.HasEntity(kind), tc.taken)
		}
		if held := viewer.Positions.HasPosition(glyph); held != tc.stood || viewer.HasEntity(spot) != tc.stood {
			t.Errorf("frame %d placed a glyph at column %d %t, its entity alone %t, want %t", i, tc.x, held, viewer.HasEntity(spot), tc.stood)
		}
		if g, _ := viewer.Components.Glyph.GetComponent(beside); g.Rune != rune('b'+i) {
			t.Errorf("frame %d left the glyph beside it %q", i, g.Rune)
		}
	}
}

// TestALengthIsHeldToTheLeavesItsElementsTake: a row that names more of a slice's elements
// than the leaves behind the length lay out is refused at the length, with none made.
func TestALengthIsHeldToTheLeavesItsElementsTake(t *testing.T) {
	const cells = 3
	leaves := leavesFlash(nil, &component.FlashComponent{Cells: make([]component.EffectCell, cells)})
	var v component.FlashComponent
	r := leafReader{src: leaves}
	if setLeavesFlash(&v, &r); r.bad || r.pos != len(leaves) || len(v.Cells) != cells {
		t.Fatalf("%d cells of %d leaves read as %d, refused %t", cells, len(leaves), len(v.Cells), r.bad)
	}
	r = leafReader{src: leaves[:len(leaves)-1]}
	if setLeavesFlash(&v, &r); !r.bad || v.Cells != nil {
		t.Fatalf("%d cells a leaf short made %d, refused %t", cells, len(v.Cells), r.bad)
	}
}

// cutFrames lays frames out as FuzzPlayerFramesAreTakenWholeOrRefused reads them, each
// behind its length.
func cutFrames(frames ...[]byte) (out []byte) {
	for _, frame := range frames {
		out = append(binary.AppendUvarint(out, uint64(len(frame))), frame...)
	}
	return out
}

// FuzzPlayerFramesAreTakenWholeOrRefused: whatever bytes come as a run of frames, a
// decoder takes each or refuses it. One it took installs or is refused there, leaves no
// more held than parameter.FeedPlayerHeld and touches no shared entity; one refused
// drops what was held, so that only a whole frame starts the decoder again.
func FuzzPlayerFramesAreTakenWholeOrRefused(f *testing.F) {
	src, glyph, mote, flight := playedWorld()
	var enc PlayerCoder
	whole := enc.Encode(nil, src, false, 0)
	src.DestroyEntity(glyph)
	k, _ := src.Components.Kinetic.GetPtr(mote)
	k.PreciseX = 1
	differences := enc.Encode(nil, src, false, 0)
	s, _ := src.Components.Spirit.GetPtr(flight)
	s.Parts = append(s.Parts, component.SpiritPart{ToY: 8})
	later := enc.Encode(nil, src, false, 0)
	f.Add(cutFrames(whole, differences, later))
	f.Add(cutFrames(differences, whole, later))
	f.Add(cutFrames(whole, later, differences, whole, differences))
	f.Add(cutFrames(whole, setFrame(0, 3, 40, 3), setFrame(playerFrameKey, 5, 1, 2), setFrame(0, 5, 2, 4)))
	for _, frame := range [][]byte{whole, differences} {
		for n := 0; n <= len(frame); n += 1 + len(frame)/16 {
			f.Add(cutFrames(whole, frame[:n], differences))
		}
	}
	f.Fuzz(func(t *testing.T, stream []byte) {
		var dec PlayerCoder
		w := NewWorld()
		shared := w.CreateEntity(core.DomainShared)
		w.Positions.SetPosition(shared, component.PositionComponent{X: 5, Y: 5})
		for len(stream) > 0 {
			n, k := binary.Uvarint(stream)
			if k <= 0 {
				return
			}
			stream = stream[k:]
			n = min(n, uint64(len(stream)))
			frame := stream[:n]
			stream = stream[n:]
			keyed := len(frame) > 0 && frame[0]&playerFrameKey != 0
			held := dec.held
			err := dec.Decode(frame)
			if err == nil && !held && !keyed {
				t.Fatal("a decoder holding nothing took differences")
			}
			if err == nil {
				size := 0
				for i := range dec.last {
					size += len(dec.last[i].entities) + len(dec.last[i].leaves)
				}
				if size > parameter.FeedPlayerHeld {
					t.Fatalf("a decoder holds %d rows and leaves", size)
				}
				err = dec.Install(w, false)
			}
			if err != nil && dec.held {
				t.Fatalf("a decoder that refused a frame (%v) kept what it held", err)
			}
			if got := w.CaptureSharedWorld().Positions; len(got) != 1 || got[0].Entity != shared {
				t.Fatalf("a frame left the shared world holding %+v", got)
			}
		}
		if err := dec.Decode(whole); err != nil {
			t.Fatalf("a whole frame did not start a decoder again: %v", err)
		}
	})
}

// TestAFrameBringsTheBlastsAndViewItsPlayerSees: the explosion centers, which no
// store holds, go whole as they change and never as they age, and the view of the
// cursor its player drives lands on the one a viewer looks from. A coder installed
// whole frames after its centers came ages them by those frames, dropping the done.
func TestAFrameBringsTheBlastsAndViewItsPlayerSees(t *testing.T) {
	src := NewGameContextWithClock(NewWorld(), 80, 24, NewManualClock()).World
	cursor := src.CreateEntity(core.DomainShared)
	src.Resources.Player.Bind(0, cursor)
	flash := component.CursorViewComponent{ErrorFlashRemaining: time.Second, BlinkActive: true, BlinkType: 3, BlinkRemaining: 90 * time.Millisecond}
	src.Components.CursorView.SetComponent(cursor, flash)
	blasts := src.Resources.Transient
	blasts.ExplosionBacking[0] = ExplosionCenter{X: 3, Y: 4, Radius: 6, Intensity: 1.5, DurNano: int64(300 * time.Millisecond)}
	blasts.ExplosionBacking[1] = ExplosionCenter{X: 9, Y: 1, Radius: 12, Intensity: 1, Age: int64(250 * time.Millisecond), DurNano: int64(300 * time.Millisecond),
		Type: event.ExplosionTypeFireball, Color: color.RGB{G: 255, B: 255}, Glow: color.RGB{R: 250, G: 150, B: 60}}
	blasts.ExplosionCount, blasts.ExplosionSeq = 2, 1

	dst := NewGameContextWithClock(NewWorld(), 80, 24, NewManualClock()).World
	dst.Resources.Player.SetLocal(parameter.NoPlayerSlot)
	dst.Watch()
	followed := dst.CreateEntity(core.DomainShared)
	dst.Resources.Player.Bind(0, followed)
	dst.Components.CursorView.SetComponent(followed, component.CursorViewComponent{})
	dst.Follow(0, 0)
	dst.Resources.Time.DeltaTime = 50 * time.Millisecond

	var enc, dec PlayerCoder
	take := func(whole bool) {
		t.Helper()
		if err := dec.Decode(enc.Encode(nil, src, false, 0)); err != nil {
			t.Fatal(err)
		}
		if err := dec.Install(dst, whole); err != nil {
			t.Fatal(err)
		}
	}
	take(false)
	if view, _ := dst.Components.CursorView.GetComponent(followed); view != flash {
		t.Fatalf("the followed cursor's view is %+v, want its player's %+v", view, flash)
	}
	if got := dst.Resources.Transient.ExplosionCenters(); !slices.Equal(got, blasts.ExplosionCenters()) {
		t.Fatalf("the viewer holds centers %+v, want %+v", got, blasts.ExplosionCenters())
	}
	blasts.ExplosionBacking[0].Age += int64(50 * time.Millisecond)
	frame := enc.Encode(nil, src, false, 0)
	if len(frame) != 2 {
		t.Fatalf("centers that only aged encode to %d bytes, want none sent", len(frame))
	}
	if err := dec.Decode(frame); err != nil {
		t.Fatal(err)
	}
	dst.Resources.Transient.ExplosionBacking[0].Age = int64(100 * time.Millisecond) // the viewer's own aging
	take(false)
	if got := dst.Resources.Transient.ExplosionCenters(); got[0].Age != int64(100*time.Millisecond) {
		t.Fatalf("an install with no centers new set them back to %+v", got)
	}
	take(true)
	if got := dst.Resources.Transient.ExplosionCenters(); len(got) != 1 || got[0].Age != int64(150*time.Millisecond) {
		t.Fatalf("three frames on, a whole install holds %+v, want the first center aged 150ms alone", got)
	}

	// The renderer draws a center by its type's row, so one past the table is refused
	blasts.ExplosionBacking[0].Type, blasts.ExplosionSeq = event.ExplosionTypeCount, 2
	if err := dec.Decode(enc.Encode(nil, src, false, 0)); err != nil {
		t.Fatal(err)
	}
	if err := dec.Install(dst, false); err == nil {
		t.Fatal("a center of no type was installed")
	}
}
