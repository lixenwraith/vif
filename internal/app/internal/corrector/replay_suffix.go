package corrector

import (
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/system"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Barrier is the network system as the correction path asks it, found among the world's
// systems by this interface (barrierLocked): what a capture is read and installed at,
// the suffix a projection replays and its schedule on the projection world. A run
// without one has nothing to project rather than being broken.
type Barrier interface {
	AppliedCrossingFences() link.CrossingFences
	AdoptSnapshot(tick uint64, authority uint32, fences link.CrossingFences) uint64
	LocalReplaySuffix(fence uint64, fed ...event.ScheduledWireFrame) ([]event.ScheduledWireFrame, []event.Origin, bool)
	ReplaySuffixSize() (int, int64)
	RetainedAfter(tick uint64, fences link.CrossingFences, fed uint64) ([]event.ScheduledWireFrame, []uint32, []event.Origin, uint64)
	ScheduleReplay(fresh bool, frames []event.ScheduledWireFrame, sources []uint32, origins []event.Origin)
}

// One method short, the system would adopt and retain nothing, and nothing would say so.
var _ Barrier = (*system.NetworkSystem)(nil)

// projectionFeed is what one projection was fed so far, which its next feed leaves out:
// this instance's own crossings by name, and the retained artifacts up to a place in the
// order they applied in. holed says the own ones had a gap, so that no feed takes any.
type projectionFeed struct {
	own    []event.ScheduledWireFrame
	agreed uint64
	holed  bool
}

// feedProjectionLocked schedules on the projection world what this instance applied after
// the capture and the capture lacks, its own crossings past its fence and the agreed
// artifacts due after its tick (multi-player.md §3.3), less what an earlier hold fed. Own
// ones with a gap are fed no further, and none where the first feed met it. Caller MUST hold
// updateMutex.
func (c *Corrector) feedProjectionLocked(staging *Corrector, header snapshot.CaptureHeader, fed *projectionFeed) {
	src, dst := c.barrierLocked(), staging.Barrier()
	if src == nil || dst == nil {
		return // no session barrier: nothing was ever retained
	}
	tick, local := header.Tick, c.world.LocalParticipant()
	// A capture that names no fence for this source claims nothing about its
	// stream, so the whole retained suffix is fed — the conservative direction,
	// because a duplicate is repaired by the next correction and a discarded
	// action is not.
	fence := header.Crossings.Seq(link.PeerID(local))
	frames, origins, available := src.LocalReplaySuffix(fence, fed.own...)
	retained, dropped := src.ReplaySuffixSize()

	m := c.telemetry
	m.ReplaySuffix.Store(int64(retained))
	m.ReplayOverflow.Store(dropped)
	if !available && !fed.holed {
		m.ReplaySkipped.Add(1)
		c.log.Warn("converge", "msg", "local replay skipped",
			"tick", tick, "retained", retained, "dropped", dropped)
	}
	if fed.holed = fed.holed || !available; fed.holed {
		frames, origins = nil, nil
	}
	m.ReplayUnusable.Store(fed.holed)
	sources := make([]uint32, len(frames))
	for i := range sources {
		sources[i] = local
	}
	agreed, agreedSources, agreedOrigins, last := src.RetainedAfter(tick, header.Crossings, fed.agreed)
	fresh := len(fed.own) == 0 && fed.agreed == 0 // or nothing was fed, which clears the same
	dst.ScheduleReplay(fresh, append(frames, agreed...), append(sources, agreedSources...),
		append(origins, agreedOrigins...))
	fed.own, fed.agreed = append(fed.own, frames...), last
	m.ReplayReplayed.Add(int64(len(frames)))
	if len(frames)+len(agreed) > 0 {
		if c.log.On("converge", vlog.LevelDebug) {
			c.log.Debug("converge", "msg", "local crossings projected",
				"tick", tick, "records", len(frames), "agreed", len(agreed), "retained", retained)
		}
	}
}

// barrierLocked is this world's barrier, nil where it has none. Caller MUST hold
// updateMutex.
func (c *Corrector) barrierLocked() Barrier {
	for _, sys := range c.world.Systems() {
		if b, ok := sys.(Barrier); ok {
			return b
		}
	}
	return nil
}

// Barrier is barrierLocked for a caller that does not hold the lock.
func (c *Corrector) Barrier() (b Barrier) {
	c.world.RunSafe(func() { b = c.barrierLocked() })
	return b
}
