package system

import (
	"bytes"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/ascimage"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// imageFiles holds one image by its name and counts the opens it is asked
type imageFiles struct {
	name  string
	image []byte
	opens int
}

func (f *imageFiles) Open(category, name string) (io.ReadCloser, error) {
	f.opens++
	if category != "image" || name != f.name {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(f.image)), nil
}

// TestAVisionStandsForItsTimesAndARefusedImageIsToldOnce: a request stands a vision till
// its opening, hold and burning have run, one past the cap in the oldest's place, and
// its image is read once a game however often it shows. One whose image cannot be read
// stands as well, and the player is told once a game, a copy of the system telling none.
func TestAVisionStandsForItsTimesAndARefusedImageIsToldOnce(t *testing.T) {
	var file bytes.Buffer
	if err := ascimage.WriteDualMode(&file, &ascimage.DualModeImage{Width: 1, Height: 1, Cells: make([]ascimage.DualCell, 1)}); err != nil {
		t.Fatal(err)
	}
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 80, 40, engine.NewManualClock())
	files := &imageFiles{name: "sun.aimg", image: file.Bytes()}
	w.Resources.Files = &engine.FileResource{Provider: files}
	transient, timers, deaths := ready(NewTransientSystem(w)).(*TransientSystem), ready(NewTimerSystem(w)), ready(NewDeathSystem(w)).(*DeathSystem)
	show := func(path string) (told int) {
		transient.HandleEvent(event.GameEvent{Type: event.EventVisionRequest, Payload: &event.VisionRequestPayload{
			Path: path, X: 40, Y: 18, InMs: 100, HoldMs: 200, OutMs: 100}})
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if ev.Type == event.EventMetaStatusMessageRequest {
				told++
			}
		}
		return told
	}
	visions := w.Components.Vision

	if told := show("sun.aimg"); told != 0 || visions.CountEntities() != 1 {
		t.Fatalf("a request stands %d visions and tells %d messages, want one and none", visions.CountEntities(), told)
	}
	w.Resources.Time.DeltaTime = 50 * time.Millisecond
	for tick := 1; tick <= 8; tick++ {
		if visions.CountEntities() != 1 {
			t.Fatalf("the vision is gone %d ticks into its 8", tick-1)
		}
		timers.Update()
		for _, ev := range w.Resources.Event.Queue.Consume() {
			deaths.HandleEvent(ev)
		}
	}
	if n := visions.CountEntities(); n != 0 {
		t.Fatalf("%d visions stand past their times", n)
	}

	for range parameter.VisionCap {
		show("sun.aimg")
	}
	oldest := visions.Entities()[0]
	if show("sun.aimg"); visions.CountEntities() != parameter.VisionCap || visions.HasEntity(oldest) {
		t.Fatalf("%d visions stand, the oldest among them %t, want %d without it", visions.CountEntities(), visions.HasEntity(oldest), parameter.VisionCap)
	}
	if files.opens != 1 {
		t.Fatalf("the image was opened %d times, want once", files.opens)
	}

	w.DestroyEntitiesBatch(slices.Clone(visions.Entities()))
	if told, again := show("moon.aimg"), show("moon.aimg"); told != 1 || again != 0 || visions.CountEntities() != 2 || files.opens != 2 {
		t.Fatalf("a missing image tells %d messages and then %d, is asked for %d times and stands %d visions; want one, none, once and two",
			told, again, files.opens-1, visions.CountEntities())
	}
	record, err := transient.SaveLocal()
	transient = ready(NewTransientSystem(w)).(*TransientSystem)
	if err == nil {
		err = transient.LoadLocal(record)
	}
	if told := show("moon.aimg"); err != nil || told != 0 {
		t.Fatalf("a copy tells %d messages of an image refused before it (%v), want none", told, err)
	}
	opens := files.opens
	transient.Init()
	if told := show("moon.aimg"); told != 1 || files.opens != opens+1 {
		t.Fatalf("a new game tells %d messages of a missing image and opens %d files, want both once", told, files.opens-opens)
	}
}

// TestASightRequestIsHowTheMapShows: a request sets the sight whole, its light's
// dimming, drawing in and focus as shares, each percent held within 0 to 100
func TestASightRequestIsHowTheMapShows(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	transient := ready(NewTransientSystem(w)).(*TransientSystem)
	w.Resources.View.Sight = engine.SightState{Lit: true, Trail: true}
	transient.HandleEvent(event.GameEvent{Type: event.EventSightRequest,
		Payload: &event.SightPayload{Dark: true, Dim: 150, Shrink: 25, Focus: -5}})
	if got, want := w.Resources.View.Sight, (engine.SightState{Dark: true, Dim: 1, Shrink: 0.25}); got != want {
		t.Fatalf("the sight is %+v, want %+v", got, want)
	}
}

// TestTheCarriedLightTellsOfASpeciesItComesToFallOn: in the dark the light the
// viewed cursor carries tells of a data species once as it comes to fall on a cell
// of its body, not while it stays there, nor through a wall or put out, and again
// when it comes back
func TestTheCarriedLightTellsOfASpeciesItComesToFallOn(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	transient := ready(NewTransientSystem(w)).(*TransientSystem)
	w.Resources.Behaviors = []component.BehaviorPrototype{{Name: "warden", Species: component.SpeciesDataFirst}}
	header := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(header, component.PositionComponent{X: 21, Y: 5})
	var members []component.MemberEntry
	for col := range 2 {
		m := w.CreateEntity(core.DomainShared)
		w.Positions.SetPosition(m, component.PositionComponent{X: 20 + col, Y: 5})
		members = append(members, component.MemberEntry{Entity: m, OffsetX: col - 1})
	}
	w.Components.Header.SetComponent(header, component.HeaderComponent{Behavior: component.BehaviorData, MemberEntries: members})
	w.Components.Behavior.SetComponent(header, component.BehaviorComponent{})
	if at, _ := w.Positions.GetPosition(cursor); w.Resources.Player.Viewed() != cursor || at.X != 5 || at.Y != 5 {
		t.Fatalf("the viewed cursor %d stands at %+v, want the first at (5, 5)", w.Resources.Player.Viewed(), at)
	}
	w.Resources.Event.Queue.Consume()

	told := func() (n int) {
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if ev.Type != event.EventSightReached {
				continue
			}
			if p := ev.Payload.(*event.SightReachedPayload); p.Entity != header || p.Species != component.SpeciesDataFirst || p.X != 21 || p.Y != 5 {
				t.Fatalf("the light told of %+v, want the warden at its header", p)
			}
			n++
		}
		return n
	}
	sight := func(dim int) {
		transient.HandleEvent(event.GameEvent{Type: event.EventSightRequest, Payload: &event.SightPayload{Dark: true, Dim: dim}})
	}

	if transient.Update(); told() != 0 {
		t.Fatal("a map not dark told of a species in the light")
	}
	if sight(0); told() != 1 {
		t.Fatal("the dark falling told nothing of the species 15 cells off, in the light")
	}
	if transient.Update(); told() != 0 {
		t.Fatal("a species staying in the light was told again")
	}
	wall := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(wall, component.PositionComponent{X: 12, Y: 5})
	w.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockAll})
	if transient.Update(); told() != 0 {
		t.Fatal("a species behind a wall was told")
	}
	w.Components.Wall.RemoveEntity(wall)
	w.Positions.RemoveEntity(wall)
	if transient.Update(); told() != 1 {
		t.Fatal("the wall gone, the light told nothing of the species it fell on again")
	}
	if sight(100); told() != 0 {
		t.Fatal("a light put out told of the species")
	}
	// Dimmed by 80%, the 0.66 of the light that reaches 15 cells off is under SightCatch
	if sight(80); told() != 0 {
		t.Fatal("a light dimmed past the catch told of the species")
	}
	if sight(50); told() != 1 {
		t.Fatal("a light bright again told nothing of the species")
	}
}
