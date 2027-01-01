package system

import (
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// The retention half of the correction replay, tested where it lives: what it refuses to
// hold, what it offers, and what it does when a bound is reached. The app-level suite proves
// that a guest's own actions survive a correction.

// TestWorldDefiningArtifactsAreNeverRetained is deliverable 2's exclusion. An
// artifact deciding what the world *is* applies at one agreed tick on every
// instance including its producer, so Cross owns it and never puts it in the replay
// suffix: a replay carrying one would create a roster entry, a run, or an entity
// the rest of the session numbers differently.
func TestWorldDefiningArtifactsAreNeverRetained(t *testing.T) {
	for _, et := range []event.EventType{
		event.EventParticipantJoined,
		event.EventParticipantDeparted,
		event.EventWraithWaitRestart,
		event.EventGameResetRequest,
		event.EventSwarmSpawnRequest,
		event.EventQuasarSpawnRequest,
		event.EventBehaviorSpawnRequest,
		event.EventSpeciesLandRequest,
		event.EventDrainDefeated,
	} {
		if !barrierBound(et) {
			t.Errorf("%s is not barrier-bound, so a replay could carry it",
				event.GetEventName(et))
		}
	}
	// And the ordinary crossing is not barrier-bound, or nothing would be retained
	// at all and the exclusion above would be vacuous.
	if barrierBound(event.EventCursorMoveRequest) {
		t.Error("an ordinary crossing is barrier-bound; nothing would ever be replayed")
	}
}

// TestReplayMembershipUsesTheSourceSequence pins the boundary a correction is
// judged by. A capture describes a world, and what that world holds of this
// participant's stream is the sequence its fence names — not the ticks its copies
// were scheduled to apply at.
func TestReplayMembershipUsesTheSourceSequence(t *testing.T) {
	s := &NetworkSystem{}
	for _, seq := range []uint64{1, 2, 3, 4} {
		s.retainLocked(frameAt(seq), 100+seq, 103+seq, event.OriginInput)
	}

	frames, origins, ok := s.LocalReplaySuffix(0)
	if !ok {
		t.Fatal("a suffix inside every bound was reported unavailable")
	}
	if len(frames) != 4 || len(origins) != 4 {
		t.Fatalf("fence 0 offered %d records, want everything retained", len(frames))
	}

	frames, _, ok = s.LocalReplaySuffix(2)
	if !ok || len(frames) != 2 || frames[0].Frame.Seq != 3 || frames[1].Frame.Seq != 4 {
		t.Fatalf("fence 2 offered sequences %v (ok=%v), want 3 and 4",
			frameSequences(frames), ok)
	}

	// A fence past everything retained offers nothing, which is the ordinary case
	// on a participant the authority is fully caught up with.
	if frames, _, ok := s.LocalReplaySuffix(99); !ok || len(frames) != 0 {
		t.Fatalf("a fence past the suffix offered %d records (ok=%v)", len(frames), ok)
	}
}

// TestALateCrossingSurvivesACorrectionThatMissedIt: a crossing whose link missed the playout
// lead is due before the tick of a capture that lacks it. Judged by that tick its producer
// would take the correction to hold it, and the action would go until the next. Judged by the
// fence, which names the last sequence the authority had completed, it is replayed.
func TestALateCrossingSurvivesACorrectionThatMissedIt(t *testing.T) {
	s := &NetworkSystem{}
	s.retainLocked(frameAt(1), 99, 102, event.OriginInput)  // arrived; the capture has it
	s.retainLocked(frameAt(2), 100, 103, event.OriginInput) // in flight when the capture was read
	s.retainLocked(frameAt(3), 101, 104, event.OriginInput) // likewise

	const captureTick = 110
	for _, rec := range s.suffix {
		if rec.frame.ApplyTick > captureTick {
			t.Fatalf("the fixture is not the late case: apply tick %d is still ahead of the capture",
				rec.frame.ApplyTick)
		}
	}

	frames, _, ok := s.LocalReplaySuffix(1)
	if !ok {
		t.Fatal("the suffix was reported unavailable")
	}
	if got := frameSequences(frames); len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Fatalf("replayed sequences %v, want 2 and 3 — the ones the authority had not applied", got)
	}
}

// TestReplayOrderingKeepsEachFramesOrigin verifies the parallel metadata follows
// the frame when a correction rebase makes retained apply ticks non-monotonic.
func TestReplayOrderingKeepsEachFramesOrigin(t *testing.T) {
	s := &NetworkSystem{}
	s.retainLocked(frameAt(1), 10, 20, event.OriginInput)
	s.retainLocked(frameAt(2), 11, 15, event.OriginMacro)

	frames, origins, ok := s.LocalReplaySuffix(0)
	if !ok || len(frames) != 2 || len(origins) != 2 {
		t.Fatalf("offered %d frames and %d origins (ok=%v), want two of each",
			len(frames), len(origins), ok)
	}
	if frames[0].Frame.Seq != 2 || origins[0] != event.OriginMacro ||
		frames[1].Frame.Seq != 1 || origins[1] != event.OriginInput {
		t.Fatalf("ordered frames/origins = (%d,%s), (%d,%s)",
			frames[0].Frame.Seq, origins[0], frames[1].Frame.Seq, origins[1])
	}
}

// TestADroppedRecordMakesTheSuffixUnavailable is the never-guess rule: retention
// that lost a record the caller would have needed offers nothing at all rather
// than a shorter history.
func TestADroppedRecordMakesTheSuffixUnavailable(t *testing.T) {
	s := &NetworkSystem{}
	for i := range parameter.SnapshotReplayRecords + 4 {
		produced := uint64(100 + i)
		s.retainLocked(frameAt(produced), produced, produced+3, event.OriginInput)
	}
	retained, dropped := s.ReplaySuffixSize()
	if dropped == 0 {
		t.Fatalf("retention held %d records without reaching a bound", retained)
	}
	if retained > parameter.SnapshotReplayRecords {
		t.Fatalf("retention holds %d records, past the %d-record bound",
			retained, parameter.SnapshotReplayRecords)
	}
	if _, _, ok := s.LocalReplaySuffix(0); ok {
		t.Fatal("a fence behind a dropped record was offered a suffix anyway")
	}
	// A fence at the newest dropped sequence is still answerable: the hole is inside
	// what the capture already holds, so the history after it is whole. The tick-span
	// bound may drop more than the record-count overflow above, so read the exact
	// boundary rather than assuming which bound fired.
	if _, _, ok := s.LocalReplaySuffix(s.lostSeq); !ok {
		t.Fatal("a fence past the hole was refused a suffix it holds in full")
	}
}

// TestRetentionFeedsTheLongestProjection: all that a capture as far behind the clock as one
// is projected may lack is kept: an own crossing committed as late as one is, one sent out
// again at a handoff, and a peer's due the tick after it. A tick older each goes, whatever
// room the counts leave.
func TestRetentionFeedsTheLongestProjection(t *testing.T) {
	const captured = 1000
	now, late := uint64(captured+parameter.SnapshotProjectTicks), uint64(captured+1-parameter.NetworkCommitLateTicks)
	for what, retain := range map[string]func(*NetworkSystem){
		"one committed as late as one is": func(s *NetworkSystem) { s.retainLocked(frameAt(1), late-3, late, event.OriginInput) },
		"one sent out again at a handoff": func(s *NetworkSystem) {
			s.retainLocked(frameAt(1), 1, 4, event.OriginInput)
			s.ResendUncommitted()
		},
	} {
		s := &NetworkSystem{barrier: barrier{station: station{world: engine.NewWorld()}, productionEpoch: late}}
		retain(s)
		s.retainLocked(frameAt(2), now+1, now+4, event.OriginInput) // the epoch open at the clock
		if frames, _, ok := s.LocalReplaySuffix(0); !ok || !slices.Equal(frameSequences(frames), []uint64{1, 2}) {
			t.Fatalf("%s: a capture %d ticks behind is offered own crossings %v (whole %t), want both", what, now-captured, frameSequences(frames), ok)
		}
		s.retainLocked(frameAt(3), now+2, now+5, event.OriginInput)
		if retained, dropped := s.ReplaySuffixSize(); retained != 2 || dropped != 1 {
			t.Fatalf("%s: a tick on %d own crossings are kept and %d dropped, want it gone", what, retained, dropped)
		}
	}

	s := &NetworkSystem{}
	s.retainApplied([]barrierArtifact{{source: 1, applyTick: late - 2}, {source: 1, applyTick: captured + 1, frame: frameAt(1)}})
	s.retainApplied([]barrierArtifact{{source: 1, applyTick: now, frame: frameAt(2)}})
	if frames, _, _, _ := s.RetainedAfter(captured, nil, 0); !slices.Equal(frameSequences(frames), []uint64{1, 2}) || len(s.applied) != 2 {
		t.Fatalf("it is offered a peer's %v of the %d kept, want both due after it and none older", frameSequences(frames), len(s.applied))
	}
}

// TestAProjectionIsFedEachCrossingOnce: a projection fed twice is offered the second time
// what applied since the first alone: an own crossing that was pending, though a departure had
// let go of a later one, and one of an identity's next holder under a number its last one
// used. What the first took leaves no hole as it ages out, what neither did is one, and the
// projection world drops at the next one's start whatever this left scheduled there.
func TestAProjectionIsFedEachCrossingOnce(t *testing.T) {
	s := &NetworkSystem{barrier: barrier{localSource: 2}}
	for seq := uint64(1); seq <= 3; seq++ {
		s.retainLocked(frameAt(seq), 100, 103, event.OriginInput)
	}
	s.scheduled = []barrierArtifact{{source: 2, applyTick: 103, frame: frameAt(2)}}
	s.retainApplied([]barrierArtifact{{source: 1, applyTick: 102, frame: frameAt(7)}, {source: 3, applyTick: 102, frame: frameAt(5)}})
	feed := func(fed []event.ScheduledWireFrame, past uint64) (own, others []event.ScheduledWireFrame, last uint64) {
		own, _, whole := s.LocalReplaySuffix(0, fed...)
		others, _, _, last = s.RetainedAfter(100, nil, past)
		if !whole {
			t.Fatal("a suffix that lost only what the projection was fed was refused")
		}
		return own, others, last
	}
	own, others, last := feed(nil, 0)
	if !slices.Equal(frameSequences(own), []uint64{1, 3}) || len(others) != 2 {
		t.Fatalf("the first feed took own crossings %v and %d of others', want 1 and 3, and both", frameSequences(own), len(others))
	}
	s.scheduled = nil
	s.unretainLocked(1)
	s.retainApplied([]barrierArtifact{{source: 1, applyTick: 104, frame: frameAt(7)}})
	s.lostSeq = 3
	since, theirs, _ := feed(own, last)
	if !slices.Equal(frameSequences(since), []uint64{2}) || len(theirs) != 1 || theirs[0].ApplyTick != 104 {
		t.Fatalf("the second feed took own crossings %v and others' %+v, want 2 and the one due at 104 alone", frameSequences(since), theirs)
	}
	s.lostSeq = 4
	if _, _, whole := s.LocalReplaySuffix(0, own...); whole {
		t.Fatal("a crossing neither feed held was lost and its suffix was offered as whole")
	}

	world := &NetworkSystem{}
	put := func(fresh bool, frames []event.ScheduledWireFrame) []uint64 {
		world.ScheduleReplay(fresh, frames, make([]uint32, len(frames)), make([]event.Origin, len(frames)))
		var out []uint64
		for _, a := range world.scheduled {
			out = append(out, a.frame.Seq)
		}
		return out
	}
	if put(true, own); !slices.Equal(put(false, since), []uint64{1, 3, 2}) || !slices.Equal(put(true, theirs), []uint64{7}) || world.scheduledBytes != frameBytes(frameAt(7)) {
		t.Fatalf("the projection world holds %d crossings, %d bytes of them, want the next projection's one", len(world.scheduled), world.scheduledBytes)
	}
}

// frameAt is one retained crossing, distinguishable by sequence.
func frameAt(seq uint64) event.WireFrame {
	return event.WireFrame{
		Event:   event.EventCursorMoveRequest,
		Domain:  core.DomainPlayer,
		Payload: []byte("x = 1\n"),
		Seq:     seq,
	}
}

func frameSequences(frames []event.ScheduledWireFrame) []uint64 {
	out := make([]uint64, len(frames))
	for i, frame := range frames {
		out[i] = frame.Frame.Seq
	}
	return out
}
