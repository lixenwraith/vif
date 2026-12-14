package journal

import (
	"testing"

	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/vlog"
)

func TestRecorderAttachesAccountsAndDetaches(t *testing.T) {
	queue := event.NewEventQueue()
	capture := NewCapture()
	recorder, err := Start(queue, event.JournalAnchor{Seed: 7}, capture, nil)
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if queue.Journal() == nil || len(capture.Anchors()) != 1 {
		t.Fatal("Start() did not attach the journal and emit its anchor")
	}

	queue.Push(event.GameEvent{Type: event.EventGameResetRequest, Origin: event.OriginDebug})
	if stats := recorder.Stats(); stats.Emitted != 1 || stats.EncodeFailed != 0 || stats.Path != "" {
		t.Fatalf("live stats = %+v", stats)
	}

	stats, err := recorder.Close()
	if err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if stats.Emitted != 1 || queue.Journal() != nil {
		t.Fatalf("closed stats = %+v, attached = %t", stats, queue.Journal() != nil)
	}
	queue.Push(event.GameEvent{Type: event.EventGameResetRequest, Origin: event.OriginDebug})
	if got := len(capture.Records()); got != 1 {
		t.Fatalf("records after close = %d, want 1", got)
	}
	if again, err := recorder.Close(); err != nil || again != stats {
		t.Fatalf("second Close() = (%+v, %v), want (%+v, nil)", again, err, stats)
	}

	if !vlog.Linked {
		return
	}
	vlog.Configure(vlog.Config{Dir: t.TempDir()}) // a file of its own counts what its queue lost
	queue = event.NewEventQueue()
	if recorder, err = Start(queue, event.JournalAnchor{Seed: 7}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; recorder.Stats().Dropped == 0 && i < 1<<20; i++ {
		queue.Push(event.GameEvent{Type: event.EventGameResetRequest, Origin: event.OriginDebug})
	}
	live := recorder.Stats().Dropped
	if stats, err = recorder.Close(); err != nil || live == 0 || stats.Dropped < live {
		t.Fatalf("lost %d while open, %d at close: %v", live, stats.Dropped, err)
	}
	if said := vlog.JournalPaths(); said[len(said)-1] != stats.Path || vlog.JournalLost(stats.Path) != stats.Dropped {
		t.Fatalf("the exit names %q, %d records lost", said[len(said)-1], vlog.JournalLost(stats.Path))
	}
}
