package system

import (
	"bytes"
	"io"
	"os"
	"testing"
	"time"

	"github.com/lixenwraith/ascimage"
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
// its image is read once a game however often it shows. An image that cannot be read
// stands none, and the player is told once a game.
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

	standing := visions.CountEntities()
	if told, again := show("moon.aimg"), show("moon.aimg"); told != 1 || again != 0 || visions.CountEntities() != standing || files.opens != 2 {
		t.Fatalf("a missing image tells %d messages and then %d, is asked for %d times and stands %d visions; want one, none, once and none",
			told, again, files.opens-1, visions.CountEntities()-standing)
	}
	transient.Init()
	if told := show("moon.aimg"); told != 1 || files.opens != 3 {
		t.Fatalf("a new game tells %d messages of a missing image and opens %d files, want both once", told, files.opens-2)
	}
}
