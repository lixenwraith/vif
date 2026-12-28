package journal

import (
	"reflect"
	"testing"

	"github.com/lixenwraith/vif/internal/core"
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
}

// TestAWrittenWorldReadsBackAsItWasWritten: every field a replay installs a world by
// goes through the journal's file, each set here, so one added is written and read too.
func TestAWrittenWorldReadsBackAsItWasWritten(t *testing.T) {
	vlog.Configure(vlog.Config{Dir: t.TempDir()})
	t.Cleanup(func() { vlog.Configure(vlog.Config{}) })
	if err := vlog.JournalUnavailable(); err != nil {
		t.Skip(err) // a build without logging
	}
	recorder, err := Start(event.NewEventQueue(), event.JournalAnchor{Seed: 7}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := event.JournalCapture{CSeq: 1, Run: 2, Tick: 3, Boundary: 4, Participant: 5, Authority: 6, Barrier: true,
		Settled: 7, Body: []byte{8}, Opens: true, Mode: core.ModeInsert, Held: true, Start: true, Off: []string{"gold", "loot"},
		Slot: 9, Own: []byte{10}}
	for v, i := reflect.ValueOf(want), 1; i < v.NumField(); i++ { // the first, jseq, counts the records ahead of it: none
		if v.Field(i).IsZero() {
			t.Fatalf("%s is not set here, so nothing says it is written", v.Type().Field(i).Name)
		}
	}
	recorder.Capture(want)
	if _, err := recorder.Close(); err != nil {
		t.Fatal(err)
	}
	set, err := Load(recorder.Path())
	if err != nil || len(set.Captures) != 1 || !reflect.DeepEqual(set.Captures[0], want) {
		t.Fatalf("read back %+v (%v), want %+v", set.Captures, err, want)
	}
}
