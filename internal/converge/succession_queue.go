package converge

import (
	"slices"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// authorityFrame is one queued succession message.
type authorityFrame struct {
	kind uint8
	from uint32
	body []byte
}

// ReceiveAuthorityFrame queues one succession message. Caller holds the world
// lock, so it takes the bytes and nothing else.
func (c *Corrections) ReceiveAuthorityFrame(kind uint8, from uint32, body []byte) {
	c.authorityMu.Lock()
	held := 0
	for _, f := range c.authorityIn {
		if f.from == from {
			held++
		}
	}
	if held < maxQueuedAuthorityFrames {
		c.authorityIn = append(c.authorityIn, authorityFrame{kind: kind, from: from, body: body})
	}
	c.authorityMu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// QueuePeerLost records a departure for the succession to read between two ticks.
// Caller holds the world lock.
func (c *Corrections) QueuePeerLost(id uint32) {
	c.authorityMu.Lock()
	if !slices.Contains(c.peersLost, id) && len(c.peersLost) < parameter.MaxPlayers {
		c.peersLost = append(c.peersLost, id)
	}
	c.authorityMu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// maxQueuedAuthorityFrames bounds what one link may have waiting here, so one that floods
// fills its own share: a notice, a membership report, a record and a chain for every
// participant whose word it passes on, twice what a succession of a full roster brings on
// one link, since a report past it is lost and only a notice is sent again.
const maxQueuedAuthorityFrames = 4 * parameter.MaxPlayers

// driveAuthority drains the succession queue and advances the election. It runs
// between two ticks, from whichever loop this instance has.
func (c *Corrections) driveAuthority() {
	u := c.authority
	c.authorityMu.Lock()
	frames, lost := c.authorityIn, c.peersLost
	c.authorityIn, c.peersLost = nil, nil
	c.authorityMu.Unlock()

	for _, id := range lost {
		u.peerLost(id)
	}
	for _, f := range frames {
		c.tel.HandoffBytes.Add(int64(len(f.body)))
		u.Receive(f.kind, f.from, f.body)
	}
	u.drive()
}

// Leave ends this instance's part in its session: reopen writes the session it goes
// on in, under the apply lock so nothing resolved under the old term installs past
// it, and from then on this instance authors. What the old session still has queued
// here goes with it.
func (c *Corrections) Leave(reopen func() error) error {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	if err := reopen(); err != nil {
		return err
	}
	c.inboxMu.Lock()
	c.inbox = nil
	c.inboxMu.Unlock()
	c.authorityMu.Lock()
	c.authorityIn, c.peersLost = nil, nil
	c.authorityMu.Unlock()
	c.BecomeAuthority(network.HandoffRecord{Term: c.authority.Term(), Authority: c.authority.Local()})
	return nil
}

// BecomeAuthority turns a receiver into the publisher for a new term, seeded from the last
// whole capture that reached it in this run. It reached the other survivors too, so a delta
// may name it already, without which the successor would publish a keyframe to everyone at
// once; no request is answered with it, since it is of the term that ended. A plan is a
// statement about this instance's links, so the per-peer schedule is not inherited.
func (c *Corrections) BecomeAuthority(rec network.HandoffRecord) {
	c.publishMu.Lock()
	run := c.followRunLocked().Run
	c.installedMu.Lock()
	if c.haveBase && c.installed.Header.Run == run {
		c.baseline, c.haveKey, c.lastKeyTick = c.installed, true, c.installed.Header.Tick
		c.keyBody = nil
	}
	c.installedMu.Unlock()
	clear(c.peers)
	c.nextBroadcast = 0
	seeded, seedTick := c.haveKey, c.lastKeyTick
	c.publishMu.Unlock()

	c.selectiveMu.Lock()
	c.selective.awaiting = nil
	c.selective.manifests, c.selective.shardSets = nil, nil
	c.selective.wantKeyframe = false
	c.selective.source = 0
	c.selectiveMu.Unlock()

	// A publisher installs nothing, so a correction still waiting on this
	// instance's clock describes a world it is about to supersede.
	c.dropHeld()

	c.log.Warn("session", "msg", "authoring under a new term",
		"term", uint64(rec.Term), "seeded_from_tick", seedTick, "have_baseline", seeded)

	// A driven run's caller paces its own corrections and calls PublishCorrection;
	// starting a pump beside it would give the session two things deciding when a
	// correction leaves, which is the ambiguity the driven flag exists to prevent.
	if !c.inst.Driven() {
		c.StartPump()
	}
}

// FollowAuthority resets what a receiver holds about the authority it was talking
// to, without touching the world. Outstanding baselines name manifests nobody can
// answer any more and the keyframe wait is answered by the successor's first
// manifest; the installed capture stays, because that index is compared against it.
func (c *Corrections) FollowAuthority(rec network.HandoffRecord) {
	source := c.selectiveSource()
	if !c.inst.WayUp(source) {
		source = 0 // else an index of the successor's came with its record, and is answered there
	}
	c.selectiveMu.Lock()
	c.selective.awaiting = nil
	c.selective.shards = link.SnapshotAssembly{} // the successor's clock may stand behind the last repair's
	c.selective.wantKeyframe = false
	c.selective.source = source
	c.selectiveMu.Unlock()

	c.publishMu.Lock()
	clear(c.peers)
	c.publishMu.Unlock()

	// Whatever is waiting on the clock was authored under the term this instance
	// has just left, and the successor's first correction supersedes it anyway. What was
	// asked in place of a world refused was asked of the authority that went.
	c.dropHeld()
	c.installedMu.Lock()
	c.haveRefused = false
	c.installedMu.Unlock()

	c.log.Info("session", "msg", "following a new authority",
		"term", uint64(rec.Term), "authority", uint64(rec.Authority))
}
