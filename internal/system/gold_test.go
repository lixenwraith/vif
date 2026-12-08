package system

import (
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// The corridor the lane tests lay: a maze of 5 by 3 blocks walled but for three,
// two across and one below the second, the cursors standing off it
const laneWidth, laneHeight = 5, 3

func laneWorld(t *testing.T, open ...vmath.Point) (*engine.World, *GoldSystem) {
	t.Helper()
	w, first, second := testCursorWorld(t)
	config := w.Resources.Config
	for i, cursor := range []core.Entity{first, second} {
		w.Positions.SetPosition(cursor, component.PositionComponent{X: config.MapWidth - 1 - i, Y: config.MapHeight - 1})
	}
	for y := range config.MapHeight - 1 {
		for x := range config.MapWidth {
			if slices.Contains(open, vmath.Point{X: x / laneWidth, Y: y / laneHeight}) {
				continue
			}
			e := w.CreateEntity(core.DomainShared)
			w.Positions.SetPosition(e, component.PositionComponent{X: x, Y: y})
			w.Components.Wall.SetComponent(e, component.WallComponent{BlockMask: component.WallBlockAll})
		}
	}
	return w, ready(NewGoldSystem(w)).(*GoldSystem)
}

// TestALaneFollowsItsCorridorRoundTheBend: a line longer than the corridor's
// straight run lies on the middle row of its two blocks across, turns at the
// second's middle and runs down the middle column to the block below, edge to
// edge, read from its left end.
func TestALaneFollowsItsCorridorRoundTheBend(t *testing.T) {
	_, gold := laneWorld(t, vmath.Point{X: 2, Y: 1}, vmath.Point{X: 3, Y: 1}, vmath.Point{X: 3, Y: 2})
	var want []vmath.Point
	for x := 10; x <= 17; x++ {
		want = append(want, vmath.Point{X: x, Y: 4})
	}
	for y := 5; y <= 8; y++ {
		want = append(want, vmath.Point{X: 17, Y: y})
	}
	for range 20 {
		if got := gold.findLane(laneWidth, laneHeight, len(want)); !slices.Equal(got, want) {
			t.Fatalf("the lane lies on %v, want the corridor's middle line %v", got, want)
		}
	}
	if got := gold.findLane(laneWidth, laneHeight, len(want)+1); got != nil {
		t.Errorf("a line a cell longer than the corridor lies on %v", got)
	}
}

// TestALaneLiesAlongARowWhereOneFits: across blocks left open, as where a maze is
// gone, every line lies along one row: it turns round no corner that does not
// stand, and from a block a row is laid before a line that turns or runs down. A
// row too short for it is left for the line round the bend.
func TestALaneLiesAlongARowWhereOneFits(t *testing.T) {
	var free []vmath.Point
	for bx := range 7 {
		for by := 1; by <= 3; by++ {
			free = append(free, vmath.Point{X: bx, Y: by})
		}
	}
	_, gold := laneWorld(t, free...)
	for range 300 {
		lane := gold.findLane(laneWidth, laneHeight, parameter.GoldSequenceLength)
		if len(lane) == 0 || lane[0].Y != lane[len(lane)-1].Y {
			t.Fatalf("on open ground the lane lies on %v, want one row", lane)
		}
	}
	_, gold = laneWorld(t, vmath.Point{X: 2, Y: 1}, vmath.Point{X: 3, Y: 1}, vmath.Point{X: 3, Y: 2})
	if lane := gold.findLane(laneWidth, laneHeight, parameter.GoldSequenceLength+2); len(lane) == 0 || lane[0].Y == lane[len(lane)-1].Y {
		t.Fatalf("in a corridor shorter than the line across, the lane lies on %v, want it round the bend", lane)
	}
}

// TestASequenceLaidInAMazeStandsOnItsLane: a spawn request naming the maze's cells
// lays the sequence a cell a member along a lane, its header on the first, and the
// countdown keeps clear of the box it stands in; one naming none lays a row.
func TestASequenceLaidInAMazeStandsOnItsLane(t *testing.T) {
	w, gold := laneWorld(t, vmath.Point{X: 2, Y: 1}, vmath.Point{X: 3, Y: 1}, vmath.Point{X: 3, Y: 2}, vmath.Point{X: 3, Y: 3})
	gold.HandleEvent(event.GameEvent{Type: event.EventGoldSpawnRequest,
		Payload: &event.GoldSpawnRequestPayload{CellWidth: laneWidth, CellHeight: laneHeight}})
	header, ok := w.Components.Header.GetPtr(gold.headerEntity)
	if !ok || len(header.MemberEntries) != parameter.GoldSequenceLength {
		t.Fatal("no sequence spawned on the lane")
	}
	at, _ := w.Positions.GetPosition(gold.headerEntity)
	var last component.PositionComponent
	box := [4]int{0, 1, 0, 1}
	for i, m := range header.MemberEntries {
		pos, _ := w.Positions.GetPosition(m.Entity)
		onRow, onColumn := pos.Y == 4 && pos.X >= 10 && pos.X <= 19, pos.X == 17 && pos.Y >= 4 && pos.Y <= 11
		if !onRow && !onColumn || pos.X != at.X+m.OffsetX || pos.Y != at.Y+m.OffsetY {
			t.Fatalf("member %d stands on %v, off the corridor's middle line or its offset %d,%d from %v", i, pos, m.OffsetX, m.OffsetY, at)
		}
		if step := vmath.IntAbs(pos.X-last.X) + vmath.IntAbs(pos.Y-last.Y); i > 0 && (step != 1 || pos.X < last.X) {
			t.Fatalf("member %d stands on %v after %v, want the next cell on, never back", i, pos, last)
		}
		box = [4]int{max(box[0], -m.OffsetX), max(box[1], m.OffsetX+1), max(box[2], -m.OffsetY), max(box[3], m.OffsetY+1)}
		last = pos
	}
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.SplashTimerRequestPayload); ok && [4]int{p.MarginLeft, p.MarginRight, p.MarginTop, p.MarginBottom} != box {
			t.Errorf("the countdown keeps clear of %+v, want the sequence's box %v", p, box)
		}
	}

	gold.HandleEvent(event.GameEvent{Type: event.EventGoldCancel})
	w.Resources.Event.Queue.Consume()
	gold.Init()
	// with no cell size the corridor's ten cells across are the one free row it has
	gold.HandleEvent(event.GameEvent{Type: event.EventGoldSpawnRequest})
	if header, ok := w.Components.Header.GetPtr(gold.headerEntity); ok {
		for i, m := range header.MemberEntries {
			if m.OffsetX != i || m.OffsetY != 0 {
				t.Fatalf("with no cell size member %d lies %d,%d off the header, want a row", i, m.OffsetX, m.OffsetY)
			}
		}
	}
}

// TestTypingFollowsASequenceRoundItsBend: a composite is typed in its member
// table's order wherever its line turns, a member out of turn is an error, and the
// cursor goes on to the member due next, past one already gone.
func TestTypingFollowsASequenceRoundItsBend(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	typing := ready(NewTypingSystem(w)).(*TypingSystem)
	cells := []vmath.Point{{X: 20, Y: 10}, {X: 21, Y: 10}, {X: 21, Y: 9}, {X: 21, Y: 8}, {X: 22, Y: 8}}
	header := w.CreateEntity(core.DomainShared)
	var members []component.MemberEntry
	for i, c := range cells {
		m := w.CreateEntity(core.DomainShared)
		w.Positions.SetPosition(m, component.PositionComponent{X: c.X, Y: c.Y})
		w.Components.Glyph.SetComponent(m, component.GlyphComponent{Rune: rune('a' + i), Type: component.GlyphGold})
		w.Components.Member.SetComponent(m, component.MemberComponent{HeaderEntity: header})
		members = append(members, component.MemberEntry{Entity: m, OffsetX: c.X - cells[0].X, OffsetY: c.Y - cells[0].Y})
	}
	w.Components.Header.SetComponent(header, component.HeaderComponent{Behavior: component.BehaviorGold, MemberEntries: members})

	// typed reports the member a keystroke took and where it sent the cursor
	typed := func(i int) (took core.Entity, to vmath.Point) {
		typing.handleTyping(cursor, cells[i].X, cells[i].Y, rune('a'+i))
		for _, ev := range w.Resources.Event.Queue.Consume() {
			switch p := ev.Payload.(type) {
			case *event.CompositeMemberDestroyedPayload:
				took = p.MemberEntity
			case *event.CursorMoveRequestPayload:
				to = vmath.Point{X: p.X, Y: p.Y}
			}
		}
		return took, to
	}
	if took, _ := typed(2); took != 0 {
		t.Fatal("the third member was typed before the first")
	}
	if took, to := typed(0); took != members[0].Entity || to != cells[1] {
		t.Fatalf("the first member typed took %d and sent the cursor to %v, want %d and %v", took, to, members[0].Entity, cells[1])
	}
	if took, to := typed(1); took != members[1].Entity || to != cells[2] {
		t.Fatalf("the second member typed sent the cursor to %v, want up the bend to %v", to, cells[2])
	}
	// a shield took the fourth: the third's keystroke goes on to the fifth
	h, _ := w.Components.Header.GetPtr(header)
	h.MemberEntries[3].Entity = 0
	if took, to := typed(2); took != members[2].Entity || to != cells[4] {
		t.Fatalf("with the fourth member gone the third sent the cursor to %v, want %v", to, cells[4])
	}
}
