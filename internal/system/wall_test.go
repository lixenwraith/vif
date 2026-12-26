package system

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/pattern"
	"github.com/lixenwraith/vif/pkg/cave"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

func TestWallDisplacementMaskUsesEntityCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*engine.World, core.Entity)
		want  component.WallBlockMask
	}{
		{
			name: "kinetic header is physical",
			setup: func(w *engine.World, e core.Entity) {
				w.Components.Kinetic.SetComponent(e, component.KineticComponent{})
				w.Components.Header.SetComponent(e, component.HeaderComponent{})
			},
			want: component.WallBlockKinetic,
		},
		{
			name: "plain composite header is an anchor",
			setup: func(w *engine.World, e core.Entity) {
				w.Components.Header.SetComponent(e, component.HeaderComponent{})
			},
			want: component.WallBlockNone,
		},
		{
			name: "particle",
			setup: func(w *engine.World, e core.Entity) {
				w.Components.Particle.SetComponent(e, component.ParticleComponent{Behavior: component.ParticleDecay})
			},
			want: component.WallBlockParticle,
		},
		{
			name: "particle moving as a kinetic",
			setup: func(w *engine.World, e core.Entity) {
				w.Components.Particle.SetComponent(e, component.ParticleComponent{Behavior: component.ParticleDecay})
				w.Components.Kinetic.SetComponent(e, component.KineticComponent{})
			},
			want: component.WallBlockParticle,
		},
		{
			name:  "ordinary spawn blocker",
			setup: func(*engine.World, core.Entity) {},
			want:  component.WallBlockSpawn,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := engine.NewWorld()
			engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
			e := w.CreateEntity(core.DomainShared)
			tc.setup(w, e)
			walls := ready(NewWallSystem(w)).(*WallSystem)
			if got := walls.getMaskForEntity(e); got != tc.want {
				t.Fatalf("mask = %v, want %v", got, tc.want)
			}
		})
	}
}

// newCaveWorld is a map with a cursor in slot 0 and a wall system, its clock one
// column of a 10 column/second cave per tick
func newCaveWorld(t *testing.T, cursorX, cursorY int) (*engine.World, *WallSystem, core.Entity) {
	t.Helper()
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	ready(NewCursorSystem(w)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: cursorX, Y: cursorY, Control: uint8(component.ControlLocal)}})
	w.Resources.Event.Queue.Consume()
	w.Resources.Time.DeltaTime = 100 * time.Millisecond
	return w, ready(NewWallSystem(w)).(*WallSystem), w.Resources.Player.Slot(0)
}

// rockAt reports the blocking wall cells of row y as a string of '#' and '.'
func rockAt(w *engine.World, y int) string {
	row := make([]byte, w.Resources.Config.MapWidth)
	for x := range row {
		row[x] = '.'
		if w.Positions.Blocks(vmath.Point{X: x, Y: y}, component.WallBlockAll) {
			row[x] = '#'
		}
	}
	return string(row)
}

func TestACaveLaysItsProfileAndScrollsItAColumnAStep(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	start := &event.CaveStartPayload{Seed: 7, Speed: 10, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 8, Detail: 1, Ramp: 4}
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: start})
	mapW, mapH := w.Resources.Config.MapWidth, w.Resources.Config.MapHeight
	profile := cave.Config{Seed: 7, Height: mapH, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 8, Detail: 1, Ramp: 4}

	for step := range 3 {
		for y := range mapH {
			want := make([]byte, mapW)
			for x := range want {
				col := profile.At(int64(x + step))
				want[x] = '.'
				if y < col.Top || y >= mapH-col.Bottom {
					want[x] = '#'
				}
			}
			if got := rockAt(w, y); got != string(want) {
				t.Fatalf("step %d row %d:\n got  %s\n want %s", step, y, got, want)
			}
		}
		walls.Update()
	}
}

// A cave's rock is a field no wall entity holds, so a capture of the world carries
// no rock and the record is the whole of it
func TestACavesRockIsAFieldNoWallHolds(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, MinWall: 1}})
	for range 20 {
		walls.stepCave(walls.readCursors())
	}
	rock := w.Positions.Rock()
	if rock == nil || rock.Width() != w.Resources.Config.MapWidth || rock.Origin != walls.cave.Offset {
		t.Fatalf("field %+v after 20 steps, want the map's width from offset %d", rock, walls.cave.Offset)
	}
	if n := w.Components.Wall.CountEntities(); n != 0 || len(w.CaptureSharedWorld().Wall) != 0 {
		t.Fatalf("%d wall entities hold the rock, want none", n)
	}
}

// A stopped cave's rock stands where it stopped, and its record carries it there
func TestAStoppedCaveStandsAndItsRecordCarriesIt(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, Speed: 10, MinWall: 1, Detail: 1}})
	walls.Update()
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStop})
	before := rockAt(w, 1)
	for range 5 {
		walls.Update()
	}
	if after := rockAt(w, 1); after != before || walls.cave.Offset != 1 {
		t.Fatalf("a stopped cave moved to offset %d:\n before %s\n after  %s", walls.cave.Offset, before, after)
	}
	record, err := walls.SaveShared()
	if err != nil {
		t.Fatal(err)
	}
	receiver, receiverWalls, _ := newCaveWorld(t, 30, 12)
	if err := receiverWalls.LoadShared(record); err != nil {
		t.Fatal(err)
	}
	if got := rockAt(receiver, 1); got != before || receiverWalls.cave.Pace != (vmath.Ramp{}) {
		t.Fatalf("the record laid %s at pace %+v, want %s at rest", got, receiverWalls.cave.Pace, before)
	}
}

// A stop eases the scroll to rest over its span, covering the area under the ramp and
// no more, and a pace resumes it from there
func TestACaveEasesToRestAndAPaceResumesIt(t *testing.T) {
	_, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, Speed: 10, MinWall: 1}})
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStop, Payload: &event.CaveStopPayload{EaseMs: 1000}})
	for range 15 {
		walls.Update()
	}
	// From ten columns a second to rest over a second is five columns
	if walls.cave.Offset != 5 || walls.cave.Pace != (vmath.Ramp{}) {
		t.Fatalf("eased stop left the cave at offset %d, pace %+v; want 5, at rest", walls.cave.Offset, walls.cave.Pace)
	}
	walls.HandleEvent(event.GameEvent{Type: event.EventCavePace, Payload: &event.CavePacePayload{Speed: 10}})
	for range 3 {
		walls.Update()
	}
	if walls.cave.Offset != 8 {
		t.Fatalf("a resumed cave stands at offset %d, want 8", walls.cave.Offset)
	}
}

// A cave faster than a column a tick steps each column, pushing a cursor on from
// where the last step left it, and moves it once, to the last cell
func TestAFastCaveStepsEachColumnAndMovesACursorOnce(t *testing.T) {
	w, walls, cursor := newCaveWorld(t, 9, 5)
	caveChannel(w, walls, 10, w.Resources.Config.MapHeight-2)
	walls.HandleEvent(event.GameEvent{Type: event.EventCavePace, Payload: &event.CavePacePayload{Speed: 40}})
	walls.Update()
	moves, crushed := movesOf(w)
	if want := (event.CursorMoveRequestPayload{Entity: cursor, X: 5, Y: 5}); len(moves) != 1 || moves[0] != want || len(crushed) != 0 {
		t.Fatalf("moves %+v and crushes %v, want only %+v", moves, crushed, want)
	}
}

// A tick's steps are left for what rides the cave's frame, as many as it steps, and
// none on a tick it does not
func TestATicksCaveStepsAreLeftForWhatRidesTheCave(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, Speed: 40, MinWall: 1}})
	walls.Update()
	if got := w.Resources.Cave.Steps; got != 4 || walls.cave.Offset != 4 {
		t.Fatalf("%d steps left at offset %d, want 4 at 4", got, walls.cave.Offset)
	}
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStop})
	walls.Update()
	if got := w.Resources.Cave.Steps; got != 0 {
		t.Fatalf("%d steps left by a stopped cave, want 0", got)
	}
}

// The columns a tick leaves ahead of the rock are those the next tick's scroll lays at
// the right edge, so a frame drawn between the two shows the rock that comes
func TestTheColumnsAheadOfTheRockAreTheOnesTheScrollLays(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, Speed: 25, MinWall: 1, Wavelength: 8, Detail: 1}})
	walls.Update()
	ahead := slices.Clone(w.Positions.Rock().Ahead())
	if got := w.Resources.Cave.Carry(100 * time.Millisecond); got != 3 || len(ahead) != 3+pattern.FaceReach {
		t.Fatalf("carry %d over a tick and %d columns ahead, want 3 and %d", got, len(ahead), 3+pattern.FaceReach)
	}
	walls.Update()
	cols := w.Positions.Rock().Columns()
	if got := cols[len(cols)-3:]; !slices.Equal(got, ahead[:3]) {
		t.Fatalf("the scroll laid %v, the columns ahead were %v", got, ahead[:3])
	}
}

// An opening comes in past the right edge, and EventCaveOpened arrives on the step its
// first open column reaches the left edge, when no rock is left
func TestACaveOpensPastTheEdgeAndAnnouncesFillingTheMap(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{
		Seed: 7, Speed: 10, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 8, Ramp: 4, Octaves: 3}})
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveOpen, Payload: &event.CaveOpenPayload{Ramp: 6}})
	mapW, mapH := w.Resources.Config.MapWidth, w.Resources.Config.MapHeight
	steps := 0
	for opened := false; !opened; {
		if steps > mapW+6 {
			t.Fatalf("no opening after %d steps", steps)
		}
		walls.Update()
		steps++
		for _, ev := range w.Resources.Event.Queue.Consume() {
			opened = opened || ev.Type == event.EventCaveOpened
		}
	}
	open := strings.Repeat(".", mapW)
	for y := range mapH {
		if steps != mapW+6 || rockAt(w, y) != open {
			t.Fatalf("opened after %d steps, want %d; row %d %s", steps, mapW+6, y, rockAt(w, y))
		}
	}
}

// A mouth as wide as the map lays no rock in view, and the cave's comes in past the
// right edge as it scrolls
func TestAMouthAsWideAsTheMapLaysNoRockInView(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	mapW, mapH := w.Resources.Config.MapWidth, w.Resources.Config.MapHeight
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{
		Seed: 7, Speed: 10, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 8, Ramp: 4, Octaves: 3, Mouth: mapW}})
	profile := cave.Config{Seed: 7, Height: mapH, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 8, Ramp: 4, Octaves: 3, Mouth: mapW}
	for _, step := range []int{0, mapW / 2, mapW + 10} {
		for walls.cave.Offset < int64(step) {
			walls.Update()
		}
		rock := 0
		for y := range mapH {
			want := make([]byte, mapW)
			for x := range want {
				col := profile.At(int64(x + step))
				want[x] = '.'
				if y < col.Top || y >= mapH-col.Bottom {
					want[x] = '#'
					rock++
				}
			}
			if got := rockAt(w, y); got != string(want) {
				t.Fatalf("step %d row %d:\n got  %s\n want %s", step, y, got, want)
			}
		}
		if step == 0 && rock > 0 || step == mapW+10 && rock == 0 {
			t.Fatalf("step %d: %d rock cells in view", step, rock)
		}
	}
}

// A cave with a mouth announces EventCaveEntered on the step its mouth and ramp have
// left the map, when every column in view is the cave's own
func TestACaveAnnouncesFillingTheMapPastItsMouth(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	mapW := w.Resources.Config.MapWidth
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{
		Seed: 7, Speed: 10, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 8, Ramp: 4, Octaves: 3, Mouth: mapW}})
	steps := 0
	for entered := false; !entered; {
		if steps > mapW+4 {
			t.Fatalf("no entry after %d steps", steps)
		}
		walls.Update()
		steps++
		for _, ev := range w.Resources.Event.Queue.Consume() {
			entered = entered || ev.Type == event.EventCaveEntered
		}
	}
	if steps != mapW+4 {
		t.Fatalf("entered after %d steps, want the mouth's %d and the ramp's 4", steps, mapW)
	}
}

// Every wall going takes the cave's rock with it, and a record with no cave lifts it
func TestRemovingEveryWallLiftsTheCave(t *testing.T) {
	for _, remove := range []event.GameEvent{
		{Type: event.EventWallDespawnAll},
		{Type: event.EventWallDespawnRequest, Payload: &event.WallDespawnRequestPayload{All: true}},
	} {
		w, walls, _ := newCaveWorld(t, 30, 12)
		walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7}})
		walls.HandleEvent(remove)
		if w.Positions.Rock() != nil || walls.cave.Active || w.Positions.Blocks(vmath.Point{X: 0, Y: 0}, component.WallBlockAll) {
			t.Fatalf("%v left the cave standing", remove.Type)
		}
	}
	w, walls, _ := newCaveWorld(t, 30, 12)
	idle, _ := walls.SaveShared()
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7}})
	if err := walls.LoadShared(idle); err != nil || w.Positions.Rock() != nil || walls.cave.Active {
		t.Fatalf("a record with no cave left one standing (err %v)", err)
	}
}

// A resized map takes the rock reshaped to its height, and what the rock now covers
// is pushed out
func TestAResizedMapReshapesTheRock(t *testing.T) {
	w, walls, cursor := newCaveWorld(t, 5, 10)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, MinWall: 1}})
	w.Resources.Event.Queue.Consume()
	config := w.Resources.Config
	profile := walls.cave.Config
	profile.Height = config.MapHeight + 10
	// The cursor stands on the reshaped ceiling's lowest row
	w.Positions.SetPosition(cursor, component.PositionComponent{X: 5, Y: profile.At(5).Top - 1})
	config.MapHeight = profile.Height
	w.Positions.Resize(config.MapWidth, config.MapHeight)
	walls.Update()
	for x := range config.MapWidth {
		col := profile.At(walls.cave.Offset + int64(x))
		if got, _ := w.Positions.Rock().Column(x); got.Ceil != col.Top || got.Floor != config.MapHeight-col.Bottom {
			t.Fatalf("column %d is %+v after the resize, want the profile at height %d: %+v", x, got, config.MapHeight, col)
		}
	}
	walls.Update()
	if moves, _ := movesOf(w); len(moves) != 1 || moves[0].Entity != cursor {
		t.Fatalf("the reshaped rock covers the cursor and moved it %+v", moves)
	}
}

// A map setup clears every wall entity but not the cave: its rock stands, laid
// across the new map's bounds from where the cave stood
func TestAMapSetupKeepsTheCave(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 5, 10)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, Speed: 10, MinWall: 1}})
	walls.Update()
	w.SetupMap(60, 30, true, false, false)
	walls.Update()
	config := w.Resources.Config
	profile := walls.cave.Config
	profile.Height = config.MapHeight
	rock := w.Positions.Rock()
	if !walls.cave.Active || rock == nil || rock.Width() != config.MapWidth || walls.cave.Offset != 2 {
		t.Fatalf("after a map setup to %dx%d the cave is %+v", config.MapWidth, config.MapHeight, walls.cave)
	}
	for x := range config.MapWidth {
		col := profile.At(walls.cave.Offset + int64(x))
		if got, _ := rock.Column(x); got.Ceil != col.Top || got.Floor != config.MapHeight-col.Bottom {
			t.Fatalf("column %d is %+v after the map setup, want %+v at height %d", x, got, col, config.MapHeight)
		}
	}
}

// caveChannel starts a cave of one rock row above and below, then hangs a block from
// the ceiling at column x down to row bottom, each cell its own wall
func caveChannel(w *engine.World, walls *WallSystem, x, bottom int) {
	gap := w.Resources.Config.MapHeight - 2
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{
		Speed: 10, MinGap: gap, MaxGap: gap, MinWall: 1, Wavelength: 1}})
	batch := &event.WallBatchSpawnRequestPayload{BlockMask: component.WallBlockAll}
	for y := 1; y <= bottom; y++ {
		batch.Cells = append(batch.Cells, component.WallCellDef{OffsetX: x, OffsetY: y})
	}
	walls.HandleEvent(event.GameEvent{Type: event.EventWallBatchSpawnRequest, Payload: batch})
	w.Resources.Event.Queue.Consume()
}

// movesOf returns the cursor placements and crushes a tick queued
func movesOf(w *engine.World) (moves []event.CursorMoveRequestPayload, crushed []core.Entity) {
	for _, ev := range w.Resources.Event.Queue.Consume() {
		switch p := ev.Payload.(type) {
		case *event.CursorMoveRequestPayload:
			moves = append(moves, *p)
		case *event.CursorCrushedPayload:
			crushed = append(crushed, p.Entity)
		}
	}
	return moves, crushed
}

func TestArrivingRockPushesACursorAColumnLeftAndTowardTheChannel(t *testing.T) {
	w, walls, cursor := newCaveWorld(t, 9, 5)
	caveChannel(w, walls, 10, 5)
	walls.Update()
	moves, crushed := movesOf(w)
	if want := (event.CursorMoveRequestPayload{Entity: cursor, X: 8, Y: 6}); len(moves) != 1 || moves[0] != want || len(crushed) != 0 {
		t.Fatalf("moves %+v and crushes %v, want only %+v", moves, crushed, want)
	}
}

// Rock and walls that let particles pass arrive over a particle and push it nowhere
func TestArrivingRockThatPassesParticlesPushesNone(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	pass, gap := component.WallBlockAll&^component.WallBlockParticle, w.Resources.Config.MapHeight-2
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{
		Speed: 10, MinGap: gap, MaxGap: gap, MinWall: 1, Wavelength: 1, BlockMask: pass}})
	walls.HandleEvent(event.GameEvent{Type: event.EventWallBatchSpawnRequest, Payload: &event.WallBatchSpawnRequestPayload{
		BlockMask: pass, Cells: []component.WallCellDef{{OffsetX: 10, OffsetY: 5}}}})
	particle := w.CreateEntity(core.DomainPlayer)
	w.Positions.SetPosition(particle, component.PositionComponent{X: 9, Y: 5})
	w.Components.Particle.SetComponent(particle, component.ParticleComponent{Behavior: component.ParticleDecay})
	w.Components.Kinetic.SetComponent(particle, component.KineticComponent{})
	walls.Update()
	pos, _ := w.Positions.GetPosition(particle)
	if pos != (component.PositionComponent{X: 9, Y: 5}) || !w.Positions.Blocks(vmath.Point{X: 9, Y: 5}, component.WallBlockSpawn) {
		t.Fatalf("particle at %+v with the wall over 9,5 %v, want it left under the wall", pos,
			w.Positions.Blocks(vmath.Point{X: 9, Y: 5}, component.WallBlockSpawn))
	}
}

// A crushed cursor stays where the rock found it: no squeeze moves it elsewhere
func TestRockPressingACursorAgainstTheLeftEdgeCrushesIt(t *testing.T) {
	w, walls, cursor := newCaveWorld(t, 0, 5)
	caveChannel(w, walls, 1, 5)
	walls.Update()
	moves, crushed := movesOf(w)
	if len(crushed) != 1 || crushed[0] != cursor || len(moves) != 0 {
		t.Fatalf("crushes %v and moves %+v, want cursor %d crushed and left in place", crushed, moves, cursor)
	}
}

// Rock and walls leave scenery where it stands, hidden behind them: arriving rock
// removes a plain glyph and a new wall pushes one aside, while scenery stays put
func TestRockAndWallsLeaveSceneryWhereItStands(t *testing.T) {
	glyph := func(w *engine.World, x, y int, mask component.ProtectionFlags) core.Entity {
		e := w.CreateEntity(core.DomainPlayer)
		w.Positions.SetPosition(e, component.PositionComponent{X: x, Y: y})
		w.Components.Glyph.SetComponent(e, component.GlyphComponent{Rune: 'g', Type: component.GlyphBlue})
		if mask != component.ProtectNone {
			w.Components.Protection.SetComponent(e, component.ProtectionComponent{Mask: mask})
		}
		return e
	}
	stays := func(w *engine.World, e core.Entity, x, y int) {
		t.Helper()
		if pos, _ := w.Positions.GetPosition(e); !w.HasEntity(e) || pos != (component.PositionComponent{X: x, Y: y}) {
			t.Fatalf("scenery at %v, want it left at %d,%d", pos, x, y)
		}
	}

	w, walls, _ := newCaveWorld(t, 30, 12)
	caveChannel(w, walls, 10, 5)
	plain := glyph(w, 9, 3, component.ProtectNone)
	scenery := glyph(w, 9, 4, component.ProtectScenery)
	walls.Update()
	if w.HasEntity(plain) {
		t.Fatal("arriving rock left a plain glyph")
	}
	stays(w, scenery, 9, 4)

	w, walls, _ = newCaveWorld(t, 30, 12)
	pushed := glyph(w, 5, 5, component.ProtectNone)
	scenery = glyph(w, 5, 5, component.ProtectScenery)
	walls.HandleEvent(event.GameEvent{Type: event.EventWallBatchSpawnRequest, Payload: &event.WallBatchSpawnRequestPayload{
		BlockMask: component.WallBlockAll, Cells: []component.WallCellDef{{OffsetX: 5, OffsetY: 5}}}})
	walls.Update()
	if pos, _ := w.Positions.GetPosition(pushed); pos == (component.PositionComponent{X: 5, Y: 5}) {
		t.Fatal("a new wall left a plain glyph in its cell")
	}
	stays(w, scenery, 5, 5)
}

// A gold member is its composite's to place, so a wall or rock landing on one
// breaks it where it stands, as a species body does, and moves none of the row
func TestAWallBreaksTheGoldMemberItLandsOn(t *testing.T) {
	row := func(w *engine.World) (members []core.Entity) {
		header := w.CreateEntity(core.DomainShared)
		w.Positions.SetPosition(header, component.PositionComponent{X: 8, Y: 3})
		h := component.HeaderComponent{Behavior: component.BehaviorGold, Type: component.CompositeTypeContainer}
		for i := range 3 {
			m := w.CreateEntity(core.DomainShared)
			w.Positions.SetPosition(m, component.PositionComponent{X: 8 + i, Y: 3})
			w.Components.Glyph.SetComponent(m, component.GlyphComponent{Rune: 'g', Type: component.GlyphGold})
			w.Components.Member.SetComponent(m, component.MemberComponent{HeaderEntity: header})
			h.MemberEntries = append(h.MemberEntries, component.MemberEntry{Entity: m, OffsetX: i})
			members = append(members, m)
		}
		w.Components.Header.SetComponent(header, h)
		return members
	}
	broke := func(w *engine.World, members []core.Entity, want core.Entity) {
		t.Helper()
		var died []core.Entity
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.DeathRequestPayload); ok && p.Effect == component.DeathFlash {
				died = append(died, p.Entities...)
			}
		}
		if len(died) != 1 || died[0] != want {
			t.Fatalf("flash deaths = %v, want the member %d under the wall alone", died, want)
		}
		for i, m := range members {
			if pos, _ := w.Positions.GetPosition(m); pos != (component.PositionComponent{X: 8 + i, Y: 3}) {
				t.Fatalf("member %d at %v, want it left in its cell", i, pos)
			}
		}
	}

	w, walls, _ := newCaveWorld(t, 30, 12)
	members := row(w)
	walls.HandleEvent(event.GameEvent{Type: event.EventWallBatchSpawnRequest, Payload: &event.WallBatchSpawnRequestPayload{
		BlockMask: component.WallBlockAll, Cells: []component.WallCellDef{{OffsetX: 9, OffsetY: 3}}}})
	walls.Update()
	broke(w, members, members[1])

	w, walls, _ = newCaveWorld(t, 30, 12)
	members = row(w)
	caveChannel(w, walls, 11, 5)
	walls.Update()
	broke(w, members, members[2])
}

// newBody is a flying composite, header at (x, y) with members over the w×h cells
// from there, each a cell's center
func newBody(w *engine.World, x, y, width, height int) core.Entity {
	header := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(header, component.PositionComponent{X: x, Y: y})
	px, py := vmath.Point{X: x, Y: y}.Center()
	w.Components.Kinetic.SetComponent(header, component.KineticComponent{Kinetic: physics.Kinetic{PreciseX: px + 0.25, PreciseY: py}})
	var members []component.MemberEntry
	for dy := range height {
		for dx := range width {
			m := w.CreateEntity(core.DomainShared)
			w.Positions.SetPosition(m, component.PositionComponent{X: x + dx, Y: y + dy})
			w.Components.Member.SetComponent(m, component.MemberComponent{HeaderEntity: header})
			members = append(members, component.MemberEntry{Entity: m, OffsetX: dx, OffsetY: dy})
		}
	}
	w.Components.Header.SetComponent(header, component.HeaderComponent{Behavior: component.BehaviorSwarm, MemberEntries: members})
	return header
}

// bodyAt reports where a composite's header stands and its sub-cell position, and
// whether any of its members stands on a wall
func bodyAt(w *engine.World, header core.Entity) (x, y int, px float64, walled bool) {
	pos, _ := w.Positions.GetPosition(header)
	k, _ := w.Components.Kinetic.GetComponent(header)
	h, _ := w.Components.Header.GetComponent(header)
	for _, m := range h.MemberEntries {
		mp, _ := w.Positions.GetPosition(m.Entity)
		walled = walled || w.Positions.Blocks(mp, component.WallBlockKinetic)
	}
	return pos.X, pos.Y, k.PreciseX, walled
}

// Rock reaching any member, not the header alone, moves the whole composite a column
// left and toward the channel, its sub-cell position with it
func TestRockReachingAnyMemberMovesTheWholeComposite(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	caveChannel(w, walls, 10, 4)
	body := newBody(w, 8, 4, 2, 2)
	walls.stepCave(walls.readCursors())
	if x, y, px, walled := bodyAt(w, body); x != 7 || y != 5 || px != 7.75 || walled {
		t.Fatalf("body at (%d,%d) precise x %v, on a wall %t; want (7,5) at 7.75, clear", x, y, px, walled)
	}
}

// A composite the rock pins at the left edge goes to the nearest place it fits, and
// one with nowhere to go is crushed with no kill to reward
func TestACompositeWithNoRoomBackFindsTheNearestOrIsCrushed(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	caveChannel(w, walls, 2, 4)
	body := newBody(w, 0, 4, 2, 2)
	walls.stepCave(walls.readCursors())
	if x, y, _, walled := bodyAt(w, body); walled || (x == 0 && y == 4) {
		t.Fatalf("pinned body at (%d,%d), on a wall %t; want it moved clear", x, y, walled)
	}

	// Rock everywhere else leaves the edge no 2×2 room but its own vacated column
	w, walls, _ = newCaveWorld(t, 30, 12)
	body = newBody(w, 0, 5, 2, 2)
	batch := &event.WallBatchSpawnRequestPayload{BlockMask: component.WallBlockAll}
	for y := range w.Resources.Config.MapHeight {
		for x := range w.Resources.Config.MapWidth {
			if x > 1 || y < 5 || y > 6 {
				batch.Cells = append(batch.Cells, component.WallCellDef{OffsetX: x, OffsetY: y})
			}
		}
	}
	walls.HandleEvent(event.GameEvent{Type: event.EventWallBatchSpawnRequest, Payload: batch})
	w.Resources.Event.Queue.Consume()
	walls.stepCave(walls.readCursors())
	var destroyed, killed bool
	for _, ev := range w.Resources.Event.Queue.Consume() {
		p, ok := ev.Payload.(*event.CompositeDestroyRequestPayload)
		destroyed = destroyed || (ok && p.HeaderEntity == body)
		killed = killed || ev.Type == event.EventSpeciesKilled
	}
	if !destroyed || killed {
		t.Fatalf("a body with no room: destroyed %t, a kill %t; want destroyed and no kill", destroyed, killed)
	}
}

// A record taken between columns and part way through an ease carries both, and the
// record alone lays the rock, so a receiver that never saw the start steps on the
// origin's ticks
func TestACaveResumesFromItsRecordBetweenColumns(t *testing.T) {
	start := &event.CaveStartPayload{Seed: 7, Speed: 6, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 8, Detail: 1, Ramp: 4}
	origin, originWalls, _ := newCaveWorld(t, 30, 12)
	originWalls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: start})
	originWalls.HandleEvent(event.GameEvent{Type: event.EventCavePace, Payload: &event.CavePacePayload{Speed: 9, EaseMs: 700}})
	originWalls.Update()
	if originWalls.cave.Phase == 0 || originWalls.cave.Offset != 0 {
		t.Fatalf("cave %+v: the record must fall between columns", originWalls.cave)
	}
	record, err := originWalls.SaveShared()
	if err != nil {
		t.Fatal(err)
	}

	receiver, receiverWalls, _ := newCaveWorld(t, 30, 12)
	if err := receiverWalls.LoadShared(record); err != nil {
		t.Fatal(err)
	}
	for tick := range 12 {
		originWalls.Update()
		receiverWalls.Update()
		for y := range origin.Resources.Config.MapHeight {
			if a, b := rockAt(origin, y), rockAt(receiver, y); a != b {
				t.Fatalf("tick %d row %d:\n origin   %s\n receiver %s", tick, y, a, b)
			}
		}
	}
	if originWalls.cave.Offset == 0 || originWalls.cave != receiverWalls.cave {
		t.Fatalf("caves after the run:\n origin   %+v\n receiver %+v", originWalls.cave, receiverWalls.cave)
	}
}

// A cave draws the stone art it names in place of its visual, with the cave's seed,
// whatever the seed, and its record carries it; a name no preset has starts no cave
func TestACaveWearsTheStoneArtItNames(t *testing.T) {
	for i, art := range []string{"strata", "moss", "masonry", "strata", "moss", "masonry"} {
		seed := uint64(i + 1)
		w, walls, _ := newCaveWorld(t, 30, 12)
		walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: seed, MinWall: 1, Art: art}})
		preset, _ := pattern.ParseArtPreset(art)
		want := engine.RockLook{Visual: orStone(component.WallVisualConfig{}), Stone: true, Art: uint8(preset), Seed: seed}
		if rock := w.Positions.Rock(); rock == nil || w.Resources.Cave.Look != want {
			t.Fatalf("seed %d laid the cave %+v, want the look %+v", seed, walls.cave, want)
		}
		record, err := walls.SaveShared()
		if err != nil {
			t.Fatal(err)
		}
		receiver, receiverWalls, _ := newCaveWorld(t, 30, 12)
		if err := receiverWalls.LoadShared(record); err != nil {
			t.Fatal(err)
		}
		if got := receiver.Resources.Cave.Look; got != want {
			t.Fatalf("seed %d: the record laid the look %+v, want %+v", seed, got, want)
		}
	}

	w, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, MinWall: 1}})
	if got, want := w.Resources.Cave.Look, (engine.RockLook{Visual: orStone(component.WallVisualConfig{})}); got != want {
		t.Fatalf("a cave with no art laid the look %+v, want %+v", got, want)
	}
	w, walls, _ = newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7, MinWall: 1, Art: "granite"}})
	if walls.cave.Active || w.Positions.Rock() != nil {
		t.Fatalf("an unknown art started the cave %+v", walls.cave)
	}
}

// A capture with no cave carries the generator's record alone
func TestARecordWithNoCaveIsTheGeneratorAlone(t *testing.T) {
	_, walls, _ := newCaveWorld(t, 30, 12)
	record, err := walls.SaveShared()
	if err != nil {
		t.Fatal(err)
	}
	if gen, _ := walls.genPCG.MarshalBinary(); string(record) != string(gen) || len(gen) != genRecordLen {
		t.Fatalf("record %q, generator %q of %d bytes", record, gen, genRecordLen)
	}
}

func TestACaveRecordNoStartLeavesIsRefused(t *testing.T) {
	_, walls, _ := newCaveWorld(t, 30, 12)
	walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{Seed: 7}})
	good := walls.cave
	gen, _ := walls.genPCG.MarshalBinary()
	for i, bad := range []func(c *caveState){
		func(c *caveState) { c.Pace.To = caveRate(parameter.CaveMaxSpeed) + 1 },
		func(c *caveState) { c.Pace = vmath.Ramp{From: 1, To: 2} },
		func(c *caveState) { c.Pace = vmath.Ramp{To: 1, Done: 1, Span: 1} },
		func(c *caveState) { c.Phase = vmath.CellSpan },
		func(c *caveState) { c.Offset = -1 },
		func(c *caveState) { c.Offset = cave.MaxColumn + 1 },
		func(c *caveState) { c.Mask = component.WallBlockNone },
		func(c *caveState) { c.Config.MinGap = 0 },
		func(c *caveState) { *c = caveState{Offset: 3} },
		func(c *caveState) { c.Art = "granite" },
	} {
		c := good
		bad(&c)
		cave, _ := json.Marshal(c)
		if err := walls.LoadShared(append(gen[:len(gen):len(gen)], cave...)); err == nil || walls.cave != good {
			t.Fatalf("record %d loaded (err %v), cave now %+v", i, err, walls.cave)
		}
	}
}

// TestAWalledMazeAnswersWithItsRoomAndAFarBlock: a maze laid walled keeps its outer
// wall and answers with the middle of its room's middle block and of an open block
// the room reaches only the long way round.
func TestAWalledMazeAnswersWithItsRoomAndAFarBlock(t *testing.T) {
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 120, 40, engine.NewManualClock())
	walls := ready(NewWallSystem(w)).(*WallSystem)
	walls.HandleEvent(event.GameEvent{Type: event.EventMazeSpawnRequest, Payload: &event.MazeSpawnRequestPayload{
		CellWidth: 5, CellHeight: 3, BlockMask: component.WallBlockAll, Walled: true,
		Rooms: []event.MazeRoomSpec{{CenterX: 60, CenterY: 18, Width: 15, Height: 9}},
	}})
	var laid *event.MazeSpawnedPayload
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.MazeSpawnedPayload); ok {
			laid = p
		}
	}
	if laid == nil {
		t.Fatal("the maze answered nothing")
	}
	open := func(x, y int) bool { return !w.Positions.IsBlocked(vmath.Point{X: x, Y: y}, component.WallBlockCursor) }
	for _, c := range [][2]int{{laid.RoomX, laid.RoomY}, {laid.FarX, laid.FarY}} {
		if c[0]%5 != 2 || c[1]%3 != 1 || !open(c[0], c[1]) {
			t.Fatalf("answered %+v: (%d, %d) is no open block's middle", *laid, c[0], c[1])
		}
	}
	if vmath.IntAbs(laid.RoomX-60) > 5 || vmath.IntAbs(laid.RoomY-18) > 3 {
		t.Errorf("the room's middle is (%d, %d), asked about (60, 18)", laid.RoomX, laid.RoomY)
	}
	if open(2, 1) || open(60, 1) {
		t.Error("a walled maze left its outer wall open")
	}
	// By the maze's blocks the far one lies within the last quarter of the way out
	dist := map[[2]int]int{{laid.RoomX / 5, laid.RoomY / 3}: 0}
	far := 0
	for queue := [][2]int{{laid.RoomX / 5, laid.RoomY / 3}}; len(queue) > 0; queue = queue[1:] {
		b := queue[0]
		far = max(far, dist[b])
		for _, d := range [][2]int{{0, -1}, {0, 1}, {-1, 0}, {1, 0}} {
			n := [2]int{b[0] + d[0], b[1] + d[1]}
			if _, seen := dist[n]; !seen && n[0] >= 0 && n[1] >= 0 && n[0] < 24 && n[1] < 13 && open(n[0]*5+2, n[1]*3+1) {
				dist[n], queue = dist[b]+1, append(queue, n)
			}
		}
	}
	if d, ok := dist[[2]int{laid.FarX / 5, laid.FarY / 3}]; !ok || 4*d < 3*far {
		t.Errorf("the far block (%d, %d) is %d blocks from the room, reached %t, the farthest %d: want it within the last quarter", laid.FarX, laid.FarY, d, ok, far)
	}
}

// TestAWallCompositeAnchorsOnTheMap: a composite's header stands on the map, at the
// edge where its request anchors it past one, and each wall keeps the cell asked
func TestAWallCompositeAnchorsOnTheMap(t *testing.T) {
	w, walls, _ := newCaveWorld(t, 30, 12)
	cfg := w.Resources.Config
	const far = math.MaxInt / 2
	for i, c := range []struct{ at, header vmath.Point }{
		{vmath.Point{X: 3, Y: 2}, vmath.Point{X: 3, Y: 2}},
		{vmath.Point{X: -far, Y: far}, vmath.Point{X: 0, Y: cfg.MapHeight - 1}},
		{vmath.Point{X: far, Y: -far}, vmath.Point{X: cfg.MapWidth - 1, Y: 0}},
	} {
		wall := vmath.Point{X: 5 + i, Y: 4}
		walls.HandleEvent(event.GameEvent{Type: event.EventWallBatchSpawnRequest, Payload: &event.WallBatchSpawnRequestPayload{
			X: c.at.X, Y: c.at.Y, Composite: true, BlockMask: component.WallBlockAll,
			Cells: []component.WallCellDef{{OffsetX: wall.X - c.at.X, OffsetY: wall.Y - c.at.Y}},
		}})
		headers := w.Components.Header.Entities()
		header, _ := w.Components.Header.GetComponent(headers[len(headers)-1])
		at, _ := w.Positions.GetPosition(headers[len(headers)-1])
		m := header.MemberEntries[0]
		stood, _ := w.Positions.GetPosition(m.Entity)
		if at != c.header || stood != wall || at.X+m.OffsetX != wall.X || at.Y+m.OffsetY != wall.Y {
			t.Errorf("anchored at %v, the header stands at %v and its wall at %v by %d,%d, want %v and %v", c.at, at, stood, m.OffsetX, m.OffsetY, c.header, wall)
		}
	}
}
