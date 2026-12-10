package event

import (
	"runtime"
	"sync"
	"testing"

	"github.com/lixenwraith/vif/internal/parameter"
)

// Producers off the consumer's lock overrun the ring as it drains: each event
// reaches the consumer once, in slot order, or is counted dropped.
func TestAFullQueueLosesOnlyTheEventsItCountsDropped(t *testing.T) {
	const producers, each = 4, 1 << 15
	q := NewEventQueue()
	var wg sync.WaitGroup
	for range producers {
		wg.Go(func() {
			for range each {
				q.Push(GameEvent{Type: EventDeathBatch})
			}
		})
	}
	producing := make(chan struct{})
	go func() { wg.Wait(); close(producing) }()

	var got, next uint64
	for done := false; !done; {
		select {
		case <-producing:
			done = true
		default:
			// A drain meets a full ring with pushes still landing
			if q.Len() < parameter.EventQueueSize {
				runtime.Gosched()
				continue
			}
		}
		for _, ev := range q.Consume() {
			if ev.Seq < next {
				t.Fatalf("slot %d reached the consumer after slot %d", ev.Seq, next-1)
			}
			next, got = ev.Seq+1, got+1
		}
	}
	if n := q.Len(); n != 0 {
		t.Fatalf("%d events wait in a queue drained with no producer left", n)
	}
	if dropped := q.Dropped(); got+dropped != producers*each {
		t.Fatalf("consumed %d and dropped %d of %d pushed", got, dropped, producers*each)
	}
}

func TestEventQueueTelemetryTracksDispatchAndDeadLettersByType(t *testing.T) {
	q := NewEventQueue()
	q.RecordDispatch(EventDeathBatch, false)
	q.RecordDispatch(EventDeathBatch, true)
	q.RecordDispatch(EventNone, true)

	var dispatched, dead [EventTypeCount]int64
	q.SnapshotTelemetry(&dispatched, &dead)
	if dispatched[EventDeathBatch] != 2 || dead[EventDeathBatch] != 1 {
		t.Fatalf("death telemetry = (%d dispatched, %d dead), want (2, 1)",
			dispatched[EventDeathBatch], dead[EventDeathBatch])
	}

	q.ResetTelemetry()
	q.SnapshotTelemetry(&dispatched, &dead)
	if dispatched[EventDeathBatch] != 0 || dead[EventDeathBatch] != 0 {
		t.Fatal("queue telemetry survived reset")
	}
}
