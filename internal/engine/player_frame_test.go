package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/pkg/vmath/physics"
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
		if err := dec.Install(dst); err != nil {
			t.Fatal(err)
		}
		if !samePlayerDomain(src, dst) {
			t.Fatalf("the world installed in holds another player domain:\n%+v\nwant\n%+v", dst.CapturePlayerWorld(), src.CapturePlayerWorld())
		}
		if pos, ok := dst.Positions.GetPosition(kept); !ok || pos.X != 5 || len(dst.CaptureSharedWorld().Positions) != 1 {
			t.Fatal("an install moved the shared world")
		}
	}
	whole := enc.Encode(nil, src, false)
	take(whole)
	if dst.HasEntity(stale) {
		t.Fatal("a player entity of the world's own outlived an install")
	}
	if got := enc.Encode(nil, src, false); len(got) != 2 {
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

	differences := enc.Encode(nil, src, false)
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

// FuzzAPlayerFrameIsTakenWholeOrRefused: whatever bytes come as a frame, a decoder
// takes them or refuses them, a refusal dropping what it held so that only a whole
// frame starts it again, and what it took installs.
func FuzzAPlayerFrameIsTakenWholeOrRefused(f *testing.F) {
	src, glyph, mote, _ := playedWorld()
	var enc PlayerCoder
	whole := enc.Encode(nil, src, false)
	src.DestroyEntity(glyph)
	k, _ := src.Components.Kinetic.GetPtr(mote)
	k.PreciseX = 1
	differences := enc.Encode(nil, src, false)
	for _, frame := range [][]byte{whole, differences} {
		for n := range len(frame) + 1 {
			f.Add(frame[:n], n%2 == 0)
		}
	}
	f.Fuzz(func(t *testing.T, frame []byte, held bool) {
		var dec PlayerCoder
		if held {
			if err := dec.Decode(whole); err != nil {
				t.Fatal(err)
			}
		}
		w := NewWorld()
		if err := dec.Decode(frame); err == nil {
			err = dec.Install(w)
			for _, e := range w.Positions.Entities() {
				if err == nil && e.Domain() != core.DomainPlayer {
					t.Fatalf("a frame installed shared entity %d", e.ID())
				}
			}
			if err == nil {
				return
			}
		}
		if err := dec.Decode(differences); err == nil {
			t.Fatal("a decoder that refused a frame took differences from it")
		}
		if err := dec.Decode(whole); err != nil {
			t.Fatalf("a whole frame did not start a decoder again: %v", err)
		}
	})
}
