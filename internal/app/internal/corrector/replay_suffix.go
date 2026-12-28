package corrector

import (
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// ReplaySource is the seam the barrier offers the correction path. An interface
// rather than a concrete type for the same reason AdoptSnapshot is: the system set
// is assembled from the manifest, and a run without a network system has nothing
// to project rather than being broken.
type ReplaySource interface {
	LocalReplaySuffix(fence uint64, fed ...event.ScheduledWireFrame) ([]event.ScheduledWireFrame, []event.Origin, bool)
	ReplaySuffixSize() (int, int64)
	RetainedAfter(tick uint64, fences link.CrossingFences, fed uint64) ([]event.ScheduledWireFrame, []uint32, []event.Origin, uint64)
}

// projectionFeed is what one projection was fed so far, which its next feed leaves out:
// this instance's own crossings by name, and the retained artifacts up to a place in the
// order they applied in. holed says the own ones had a gap, so that no feed takes any.
type projectionFeed struct {
	own    []event.ScheduledWireFrame
	agreed uint64
	holed  bool
}

// replaySink is the projection world's half of the same seam.
type replaySink interface {
	ScheduleReplay(fresh bool, frames []event.ScheduledWireFrame, sources []uint32, origins []event.Origin)
}

// feedProjectionLocked schedules on the projection world what this instance applied
// after the capture and the capture lacks: its own crossings past the authority's fence
// for its source and the agreed artifacts due after its tick, each at its own tick, so the
// projection is the world this instance would have reached (multi-player.md §3.3), and none
// of what an earlier hold fed. Own ones with a gap are fed no further, and not at all where
// the first feed met it. Caller MUST hold updateMutex.
func (c *Corrector) feedProjectionLocked(staging *Corrector, header snapshot.CaptureHeader, fed *projectionFeed) {
	src, local := c.replaySourceLocked()
	if src == nil {
		return // no session barrier: nothing was ever retained
	}
	sink, _ := staging.ReplaySource()
	dst, ok := sink.(replaySink)
	if !ok {
		return
	}
	tick := header.Tick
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

// replaySourceLocked finds the barrier that retains the suffix, and this instance's
// own participant identity. Caller MUST hold updateMutex.
func (c *Corrector) replaySourceLocked() (ReplaySource, uint32) {
	local := c.world.LocalParticipant()
	for _, sys := range c.world.Systems() {
		if r, ok := sys.(ReplaySource); ok {
			return r, local
		}
	}
	return nil, local
}

// ReplaySource is replaySourceLocked for a caller that does not hold the lock.
func (c *Corrector) ReplaySource() (out ReplaySource, local uint32) {
	c.world.RunSafe(func() { out, local = c.replaySourceLocked() })
	return out, local
}
