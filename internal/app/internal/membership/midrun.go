package membership

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// admitLateJoiner gates a dial that arrives after the startup lobby closed.
func (m *Membership) admitLateJoiner(id link.PeerID) {
	if !m.lateJoins.Load() {
		return
	}
	// Before the gate, not after it: the gate waits for a capture a playout lead
	// ahead of the current tick, so a session parked for having nobody in it would
	// time out every dial that came to end that. A pause its own bots allowed ends
	// the same way, since the arrival is somebody the pause does not hold; a hold
	// does hold it, and its gate needs no lead.
	m.run.ResumeVacant()
	if m.ctx.TimeCtl.OwnPause() {
		m.ctx.SetPaused(false)
		m.scheduler.DispatchEventsImmediately()
	}
	m.releaseMidRunJoiner(id)
}

// OpenMidRunJoins ends the lobby's closing window and arms the mid-run gate, in that
// order: a dial refused a moment ago retries into a gate that now exists. Every run
// that owns a frame loop calls it once its clock is running — the gate reads a
// capture a playout lead ahead, so arming it over a stopped clock times every dial
// out instead of admitting it.
func (m *Membership) OpenMidRunJoins() {
	m.lateJoins.Store(true)
	m.lobbyClosing.Store(false)
	m.announce()
}

// releaseMidRunJoiner completes the gate for a participant the accept loop just
// admitted. It runs on the accept goroutine, so it must not assume the world lock is
// free and must not hold it longer than one capture. A tick-zero lobby releases
// everyone together and does not come through here.
func (m *Membership) releaseMidRunJoiner(id link.PeerID) {
	// One at a time. The handshakes that reach here run concurrently, and this gate
	// waits on a ready count that is cumulative over the session: two of them at
	// once could not tell which joiner had confirmed, and the link measurement each
	// takes would be timed against the other's transfer.
	m.midRunGate.Lock()
	defer m.midRunGate.Unlock()

	port := m.joinPort()
	if port == nil {
		return
	}
	if err := m.sendMidRunGate(port, id); err != nil {
		m.log.Warn("session", "msg", "mid-run join failed", "peer", id, "error", err.Error())
		// The stream is already a peer by the time this runs, so refusing the join
		// means dropping it: a participant holding a handshake it could not finish
		// would otherwise stay in the session receiving crossings for a world it
		// never installed. Dropping it runs the ordinary departure path, which is
		// what returns its identity to the pool.
		port.Disconnect(uint32(id))
		m.releaseParticipant(id)
	}
}

// sendMidRunGate sends one joiner the closed roster and the world it names, then
// crosses its arrival. The world is the cadence's keyframe rather than a read taken
// for this join, so two joins arriving together share one read.
func (m *Membership) sendMidRunGate(port *link.SocketPort, id link.PeerID) error {
	offer, err := m.midRunOffer(id)
	if err != nil {
		return err
	}
	tick, bytes, took, err := m.gateJoiner(port, offer, m.ctx.TimeCtl.Held(), m.corrections.KeyframeAt)
	if err != nil {
		return err
	}
	// Refused *after* the install rather than before it, because the install is
	// what completes the measurement. A participant refused here is dropped by the
	// caller and its identity returned to the pool, which is the same unwind a
	// join that could not finish its gate takes.
	if err := m.corrections.AdmitLink(port, id, bytes, took); err != nil {
		return err
	}

	assignment, _ := offer.Entry(id)
	m.crossParticipantArrival(id, assignment.Slot)
	m.log.Info("session", "msg", "mid-run participant admitted",
		"peer", id, "slot", assignment.Slot, "snapshot_tick", tick, "bytes", bytes)
	return nil
}

// gateJoiner releases the participant offer is addressed to into the world at a
// playout lead past the admission, where every epoch flushed before it has applied,
// waits for its install and says which world and how long its transfer took. A held
// session reaches no lead: the joiner is handed the held tick's world and what is
// scheduled past it, and holds there too. A new game or no world read refuses it.
func (m *Membership) gateJoiner(port *link.SocketPort, offer network.SessionOffer, held bool,
	world func(run, minTick uint64, deadline time.Time) ([]byte, uint64, error),
) (tick uint64, bytes int, took time.Duration, err error) {
	deadline := time.Now().Add(parameter.NetworkJoinReadyTimeout) // [wall] a link bound
	var body []byte
	var pending [][]byte
	an, _ := event.ReadJoinAnchor(offer.Anchor)
	run := an.Anchor.Run
	for {
		at := m.run.Position()
		minTick := at.Tick + parameter.NetworkBarrierDelayTicks
		if held {
			minTick = at.Tick
		}
		body, tick, err = world(at.Run, minTick, deadline)
		// The session left the game offer names: told now, its joiner dials the next.
		if m.run.Position().Run != run {
			port.Send(uint32(offer.Assigned), uint8(network.MsgJoinReply), network.RefusalReply(ErrSessionMoved))
			return 0, 0, 0, ErrSessionMoved
		}
		// Whatever kept a world from being read is told as load, a relay's proof that
		// has not come above all: a seat dials again, and a closing host refuses that.
		if err != nil {
			err = joinBehind("%v", err)
			port.Send(uint32(offer.Assigned), uint8(network.MsgJoinReply), network.RefusalReply(err))
			return 0, 0, 0, err
		}
		// A world short of the lead is the held tick's: a hold landed as it was read.
		if held = held || tick < minTick; !held {
			break
		}
		if pending, err = m.pendingAt(at.Run, tick); err == nil {
			break
		}
		if !time.Now().Before(deadline) { // [wall] a link bound
			err = joinBehind("%v", err)
			port.Send(uint32(offer.Assigned), uint8(network.MsgJoinReply), network.RefusalReply(err))
			return 0, 0, 0, err
		}
		// The session resumed as its world was read: a relay past the held tick reads as held
		// until its host is past it too, a tick or more on
		held = false
		time.Sleep(m.world.TickInterval()) // [wall]
	}
	// A hold standing for a new game's start waits for its host's press, which the
	// joiner waits for as that, rather than as a pause.
	offer.Held, offer.Start = held, held && m.ctx.TimeCtl.Holds(engine.HoldStart)
	began, err := sendGate(port, offer, tick, body, offer.Assigned)
	for i := 0; err == nil && i < len(pending); i++ {
		if !port.Send(uint32(offer.Assigned), uint8(network.MsgEvent), pending[i]) {
			err = fmt.Errorf("could not send scheduled crossings to participant %d", offer.Assigned)
		}
	}
	if err == nil {
		err = m.awaitJoinerReady(port, offer.Assigned)
	}
	return tick, len(body), time.Since(began), err
}

// pendingAt encodes what a held session has crossed for past tick, as the epochs it
// went out in, which a joiner installed at that tick never heard. It is read only
// while the session still stands there, whose own clock a relay's may have passed.
func (m *Membership) pendingAt(run, tick uint64) ([][]byte, error) {
	var batches []event.WireBatch
	stood := false
	m.world.RunSafe(func() {
		at := m.run.Position()
		if at.Run != run || !m.ctx.TimeCtl.Held() {
			return
		}
		m.onNetworkLocked(func(n networkSystem) {
			if at.Tick == tick || n.AuthorityStandsAt(tick) {
				batches, stood = n.PendingAfter(tick), true
			}
		})
	})
	if !stood {
		return nil, errors.New("the session resumed while its world was read")
	}
	return encodeBatches(batches)
}

// sendGate releases each participant named into the world body encodes at tick: the
// roster addressed to it, then the world, one encoding shared by all. It returns when
// the last transfer started; a transfer is the measurement, timed from its first
// chunk to the joiner's confirmation, since nothing else on a fresh link has pushed
// enough bytes to say what it carries.
func sendGate(port *link.SocketPort, offer network.SessionOffer, tick uint64, body []byte, to ...link.PeerID) (time.Time, error) {
	offer.SnapshotTick, offer.SnapshotBytes = tick, len(body)
	chunks, err := link.EncodeSnapshotChunks(0, tick, body)
	if err != nil {
		return time.Time{}, err
	}
	var began time.Time
	for _, id := range to {
		offer.Assigned = id
		start, err := json.Marshal(offer)
		if err != nil {
			return time.Time{}, err
		}
		if !port.Send(uint32(id), uint8(network.MsgStart), start) {
			return time.Time{}, fmt.Errorf("could not release participant %d", id)
		}
		began = time.Now() // [wall] a link measurement, not a game clock
		for i, chunk := range chunks {
			if !port.Send(uint32(id), uint8(network.MsgStateSnapshot), chunk) {
				return time.Time{}, fmt.Errorf("could not send capture chunk %d/%d to participant %d", i+1, len(chunks), id)
			}
		}
	}
	return began, nil
}

// midRunOffer allocates nothing: the acceptor already assigned this participant, so
// the roster is closed as it stands and addressed to it.
func (m *Membership) midRunOffer(id link.PeerID) (network.SessionOffer, error) {
	anchor := m.JoinAnchor()
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	offer := m.offerLocked(anchor, id)
	return offer, offer.Validate()
}

// awaitJoinerReady waits for the joiner to confirm it installed the world.
//
// The wait is bounded and the bound is the point: a participant that cannot install
// and answer within it is one whose crossings would arrive after the ticks they
// name, and admitting it would trade a failed join for a divergence.
func (m *Membership) awaitJoinerReady(port *link.SocketPort, id link.PeerID) error {
	deadline := time.Now().Add(parameter.NetworkJoinReadyTimeout) // [wall] a link bound, not a game one
	for time.Now().Before(deadline) {
		if port.Confirmed(uint32(id)) {
			return nil
		}
		if !port.Connected(uint32(id)) {
			return fmt.Errorf("participant %d dropped during its join", id)
		}
		select {
		case <-port.Changes():
		case <-time.After(2 * time.Millisecond):
		}
	}
	return fmt.Errorf("participant %d did not confirm its install within %s",
		id, parameter.NetworkJoinReadyTimeout)
}

// crossParticipantArrival announces a mid-run arrival as a D-3 crossing rather than
// as a local reaction to a connect: the cursor it creates is a shared entity, so
// every instance must create it at one agreed tick or their creation order diverges
// (D-11). The coordinator is the only producer, as it is for a departure.
func (m *Membership) crossParticipantArrival(id link.PeerID, slot uint8) {
	m.world.RunSafe(func() { m.crossArrivalLocked(id, slot) })
}

// crossArrivalLocked is crossParticipantArrival under the world lock. A participant
// back in a place its key took back is no longer away from here, and comes back with
// what this session holds of its cursor, never with its own word; the join a relay
// carried it by is spent. A key's return is another run's, which carries nobody the one
// before it did (NetworkSystem.RelayReturned). Caller MUST hold updateMutex.
func (m *Membership) crossArrivalLocked(id link.PeerID, slot uint8) {
	m.sessionMu.Lock()
	e, back, in := m.arriveLocked(id)
	m.sessionMu.Unlock()
	if !in {
		return
	}
	p := &event.ParticipantJoinedPayload{Participant: uint32(id), Slot: slot, Holder: uint32(e.Holder),
		Bot: e.Bot, Key: e.Key, Name: e.Name, Record: m.world.CursorRecord(uint32(id), slot)}
	if m.authority != nil {
		m.authority.NoteJoined(id)
	}
	m.world.PushEventFull(event.EventParticipantJoined, p, event.OriginSession, core.DomainPlayer)
	if back {
		m.onNetworkLocked(func(n networkSystem) { n.RelayReturned(uint32(id)) })
	}
}

// ResumeJoinedSession hands the traffic the gate held to the port and closes the gap
// between the installed world and the tick the session has reached by simulating it.
// The gap is the transfer and the install, so it is a function of world size and
// link speed; left open it is permanent, and every crossing goes out k ticks late.
// Call after the transport takes the stream and before game time is released.
func (m *Membership) ResumeJoinedSession() error {
	if m.pendingJoin == nil {
		return nil
	}
	if m.cfg.Watch {
		return m.resumeWatchedSession()
	}
	port, err := m.injectPort()
	if err != nil {
		return err
	}
	held := m.pendingJoin.Deferred()
	from := uint32(m.pendingJoin.Peer())
	for _, msg := range held {
		port.Inject(from, uint8(msg.Type), msg.Payload)
	}

	// Only the host's next epoch ends the hold, and it may be among what the rounds
	// below drain: then the gap is closed as any other. A new game its host has yet
	// to start holds at its first tick, which is why this comes before the tick-zero case.
	m.landHeld()
	// A tick-zero lobby has no gap by construction: the host is frozen at tick zero
	// until every participant is ready, so it has produced nothing, and a probe tick
	// here would put this instance one tick ahead of a session that has not started.
	if o := m.currentOffer(); !o.CarriesSnapshot() || o.SnapshotTick == 0 {
		m.reportJoinLag(0)
		return nil
	}

	// The gap is only partly readable from what the gate held: epochs closed during
	// the install sat in the socket until the port started, and the barrier learns of
	// those only once something drains them. So it closes by rounds — catch up to the
	// newest tick known, let that draining reveal the next, stop when it stops moving.
	caught := uint64(0)
	for range joinCatchUpRounds {
		local := m.run.Position().Tick
		target := max(newestHeldEpoch(held), m.awaitSessionTick(local))
		if target <= local || m.ctx.TimeCtl.Held() {
			break
		}
		step := target - local
		if caught+step > parameter.NetworkJoinCatchUpTicks {
			return joinBehind("it is more than %d ticks ahead of the world it sent", parameter.NetworkJoinCatchUpTicks)
		}
		m.scheduler.RunTicks(int(step))
		caught += step
	}
	return m.finishCatchUp(held, caught)
}

// landHeld holds this run at the world it installed, where its session was held as
// that world was read: for a new game its host has yet to start, or by a pause.
func (m *Membership) landHeld() {
	o := m.currentOffer()
	if !o.Held {
		return
	}
	m.world.RunSafe(func() {
		switch {
		case o.Start:
			m.ctx.HoldAs(engine.HoldStart)
		case m.ctx.Hold(true):
			m.ctx.SetStatusMessage("Paused by the host", parameter.StatusNotice)
		}
	})
}

// awaitSessionTick drains the transport until a peer epoch newer than local shows
// up, or the wait runs out. Every tick closes an epoch, so on a live session the
// wait is bounded by one tick interval; the ceiling is there for the session that
// has stopped producing, where the honest answer is "no newer tick" rather than a
// hang.
func (m *Membership) awaitSessionTick(local uint64) uint64 {
	deadline := time.Now().Add(joinEpochWait) // [wall] a link bound, not a game one
	for {
		m.onNetwork(networkSystem.DrainPeers)
		if observed := m.observedSessionTick(); observed > local {
			return observed
		}
		if time.Now().After(deadline) {
			return 0
		}
		time.Sleep(joinEpochPoll)
	}
}

// finishCatchUp reports what the join cost and refuses one it could not close.
func (m *Membership) finishCatchUp(held []*link.Message, caught uint64) error {
	remaining := m.sessionLagTicks()
	m.reportJoinLag(remaining)
	m.log.Info("session", "msg", "join caught up", "held_frames", len(held),
		"caught_up_ticks", caught, "tick", m.run.Position().Tick, "lag_ticks", remaining)
	m.glue.Telemetry().CatchUp.Store(int64(caught))
	if remaining > parameter.NetworkJoinLagTicks {
		return joinBehind("still %d ticks after catching up, lead is %d", remaining, parameter.NetworkJoinLagTicks)
	}
	return nil
}

// joinBehind refuses a join that could not close the gap to the session while it
// installed, a matter of load rather than of the session; a seat retries it.
func joinBehind(format string, args ...any) error {
	return &network.Refusal{Code: network.RefusalBehind, Reason: "join: behind the session: " + fmt.Sprintf(format, args...)}
}

// joinCatchUpRounds is how many times a joining participant re-reads the session's
// tick while closing the gap. Each round drains what the previous one revealed;
// three is one more than the two windows a join actually has — the frames the gate
// held, and the frames the socket held while the world was being installed.
const joinCatchUpRounds = 3

// joinEpochWait is how long one catch-up round waits for the session's next epoch,
// and joinEpochPoll how often it looks. The wait is two tick intervals: a live
// session closes an epoch every tick, so anything longer is a session that has
// stopped rather than one this instance has not heard from yet.
const (
	joinEpochWait = 2 * parameter.GameUpdateInterval
	joinEpochPoll = time.Millisecond
)

// injectPort returns the attached endpoint as a frame injector. It is read from the
// world rather than from the service, because a harness attaches its own.
func (m *Membership) injectPort() (interface {
	Inject(peer uint32, msgType uint8, payload []byte)
}, error) {
	injector, ok := m.SessionTransport().(interface {
		Inject(peer uint32, msgType uint8, payload []byte)
	})
	if !ok {
		return nil, errors.New("join: the attached endpoint cannot replay the gate's held frames")
	}
	return injector, nil
}

// newestHeldEpoch is the highest production epoch among the frames the gate held.
// A frame that does not decode is skipped: the barrier will count it as a drop when
// it drains the same bytes, and guessing a tick from a broken one is worse than
// reading a smaller gap and measuring what is left.
func newestHeldEpoch(held []*link.Message) uint64 {
	var newest uint64
	for _, msg := range held {
		if msg.Type != network.MsgEvent {
			continue
		}
		batch, err := event.DecodeWireBatch(msg.Payload)
		if err != nil {
			continue
		}
		if batch.ProducedTick > newest {
			newest = batch.ProducedTick
		}
	}
	return newest
}

// observedSessionTick is the newest production epoch any peer has been seen
// closing. Every tick closes one, empty or not, so it is the session's tick as far
// as this instance's barrier has observed it.
func (m *Membership) observedSessionTick() (newest uint64) {
	m.onNetwork(func(n networkSystem) { newest = n.NewestPeerEpoch() })
	return newest
}

// sessionLagTicks is how far behind the observed session tick this instance stands.
func (m *Membership) sessionLagTicks() uint64 {
	newest := m.observedSessionTick()
	local := m.run.Position().Tick
	if newest <= local {
		return 0
	}
	return newest - local
}

// reportJoinLag publishes the measured lag beside the other transport counters.
func (m *Membership) reportJoinLag(ticks uint64) {
	m.onNetwork(func(n networkSystem) { n.ReportJoinLag(ticks) })
}
