package system

import (
	"errors"
	"math"
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/pkg/linkpace"
	link "github.com/lixenwraith/vif/pkg/network"
)

// NetworkSystem is this instance's only crossing to its peers: the event queue's
// wire sink (D-3, D-10) and the owner-state sync outbound, and inbound it replays
// each crossing in the domain its producer stamped. It is the sole writer of a
// remote cursor's owner-authored cells, which makes the synced value their single
// authority (D-13).
type NetworkSystem struct {
	toggle
	station

	// The parts, each with the state it owns. What is left below is the roster's changes,
	// which reach into all of them, and the tick's.
	barrier
	relayTree
	ownerSync
	pacer
	playoutLead
	runEdge

	buf [parameter.NetworkDrainWindow]link.Inbound // per-tick drain window

	departed  [participantSlots]bool       // participants already announced or noticed
	expiring  [participantSlots]bool       // Wraiths whose dismissal this authority has crossed
	lost      [participantSlots]lostChange // roster changes a reset interrupted, for the new game to announce again
	rosterDue [participantSlots]rosterDue  // roster changes pushed for this tick that no handler has taken
	closed    [participantSlots]bool       // links this instance closed as their departure applied, their loss unnoticed yet
	restart   waitRestart                  // the restart of every Wraith's wait this authority owes a door's opening
	ticks     uint64

	// snapshot reassembles the authority's correction, which is the only message
	// whose size is a function of the world and so the only one that arrives in
	// pieces. One per node rather than one per peer: the flood terminates because a
	// node relays only chunks it admitted, and an assembly per peer admits the same
	// chunk once per path instead, which is a cycle the mesh closes.
	snapshot link.SnapshotAssembly

	// Last reported transport loss, so a new one is logged once rather than per tick.
	lastLostIn  uint64
	lastLostOut uint64
}

// participantSlots sizes every array this system indexes by participant identity.
// The coordinator hands out 1..MaxPlayers+1 and never zero; one name for every
// declaration keeps a short array from silently dropping the epochs, corrections
// and departure of the identity at the top of the range. A peer's uint32 identity
// is negative as a 32-bit int, so a bound on one tests below zero too.
const participantSlots = parameter.MaxPlayers + 2

func NewNetworkSystem(world *engine.World) engine.System {
	at := station{world: world, netCells: &netCells{}}
	s := &NetworkSystem{station: at, barrier: barrier{station: at, tickLoad: map[uint64]int{}}}
	s.relayTree = relayTree{station: at, barrier: &s.barrier}
	s.ownerSync = ownerSync{station: at, barrier: &s.barrier, relayTree: &s.relayTree}
	s.pacer = pacer{station: at, barrier: &s.barrier}
	s.playoutLead = playoutLead{station: at, barrier: &s.barrier}
	s.runEdge = runEdge{station: at, barrier: &s.barrier}

	reg := world.Resources.Status
	s.statSent = s.intStat(reg, "network.crossings_sent")
	s.statRecv = s.intStat(reg, "network.crossings_received")
	s.statState = s.intStat(reg, "network.state_applied")
	s.statDrop = s.intStat(reg, "network.frames_dropped")
	s.statDeferred = s.intStat(reg, "network.barrier_deferred")
	s.statAppliedLocal = s.intStat(reg, "network.barrier_applied_local")
	s.statAppliedPeer = s.intStat(reg, "network.barrier_applied_peer")
	s.statLate = s.intStat(reg, "network.barrier_late")
	s.statDelayTicks = s.intStat(reg, "network.barrier_delay_ticks")
	s.statRanWithout = s.intStat(reg, "network.barrier_ran_without_peer")
	s.statPeerLag = s.intStat(reg, "network.barrier_peer_lag_ticks")
	s.statPeerArtifacts = s.intStat(reg, "network.barrier_peer_artifacts")
	s.statPeerApplied = s.boolStat(reg, "network.barrier_peer_applied")
	s.statPeers = s.intStat(reg, "network.peers")
	s.statConnected = s.boolStat(reg, "network.connected")
	s.statConnection = s.textStat(reg, "network.state")
	s.statMapLatched = s.boolStat(reg, "network.map_latched")
	// Host loss is a run-level fact, not a transient session counter. The guest
	// continues simulating its local fork and a game reset must not make that loss
	// disappear from the player-facing status surface.
	s.statHostLost = reg.Bools.Get("network.host_lost")
	s.statHostLosses = s.intStat(reg, "network.host_losses") // a count, which a new game starts over
	s.statLostIn = s.intStat(reg, "network.transport_lost_in")
	s.statLostOut = s.intStat(reg, "network.transport_lost_out")
	for k := range s.statSentKind {
		s.statSentKind[k] = s.intStat(reg, "network.sent_"+link.ByteKind(k).String()+"_bytes")
	}
	s.statWireOut = s.intStat(reg, "network.wire_bytes_out")
	s.statWireIn = s.intStat(reg, "network.wire_bytes_in")
	s.statRelayed = s.intStat(reg, "network.relay_forwarded")
	s.statDuplicates = s.intStat(reg, "network.relay_duplicates")
	s.statRefusedTick = s.intStat(reg, "network.artifacts_refused_tick")
	s.statScheduleFull = s.intStat(reg, "network.artifacts_schedule_full")
	s.statPreInstall = s.intStat(reg, "network.artifacts_pre_install")
	s.statSuperseded = s.intStat(reg, "network.artifacts_authority_superseded")
	s.statJoinLag = s.intStat(reg, "network.join_lag_ticks")
	s.statLag = s.intStat(reg, "network.lag_ticks")
	s.statStale = s.boolStat(reg, "network.stale")
	s.statCorrections = s.intStat(reg, "network.corrections_received")
	s.statForged = s.intStat(reg, "network.artifacts_refused")
	s.statCommitLate = s.intStat(reg, "network.commit_late")
	s.statCommitVoid = s.intStat(reg, "network.commit_void")
	s.statUncommitted = s.intStat(reg, "network.commit_refused_raw")
	s.statUncarried = s.intStat(reg, "network.relay_refused")
	s.statRTT = s.intStat(reg, "network.link_rtt_ms")
	s.statJitter = s.intStat(reg, "network.link_jitter_ms")
	s.statLinkBps = s.intStat(reg, "network.link_bps")
	s.statLinkLoss = s.intStat(reg, "network.link_loss_pct")
	s.statLinkPeer = s.intStat(reg, "network.link_peer")
	s.statSaturated = s.boolStat(reg, "network.link_saturated")
	// Not registered through intStat: this cell is App's and a session reset must
	// not clear the magnitude of a correction App has already published into it.
	s.statMagnitude = reg.Ints.Get("snapshot.correction_entities")
	s.statPaceLate = s.intStat(reg, "network.pace_late_ticks")
	s.statPaceTrim = s.intStat(reg, "network.pace_trim_permille")
	s.statPaceSteps = s.intStat(reg, "network.pace_steps")
	s.statFeedViewers = s.intStat(reg, "network.feed_viewers")
	s.statFeedPlayers = s.intStat(reg, "network.feed_players")
	s.statFeedData = s.intStat(reg, "network.feed_data_bytes")
	s.statFeedExtra = s.intStat(reg, "network.feed_extra_bytes")
	s.statFeedStart = s.intStat(reg, "network.feed_start_bytes")
	s.statFeedPlain = s.intStat(reg, "network.feed_plain_bytes")
	s.statFeedOut = s.intStat(reg, "network.feed_out_bytes")
	s.statFeedDropped = s.intStat(reg, "network.feed_dropped")
	s.statFeedRefused = s.intStat(reg, "network.feed_refused")
	s.statFeedIn = s.intStat(reg, "network.feed_in_bytes")
	s.statFeedBacklog = s.intStat(reg, "network.feed_backlog")

	return s
}

// Init starts every part over for a new run, once it has kept the roster changes the barrier
// still held (keepLost), and leaves the sink installed as a no-op without peers.
func (s *NetworkSystem) Init() {
	s.enabled = true
	s.ticks, s.lastLostIn, s.lastLostOut = 0, 0, 0
	s.keepLost()
	s.expiring = [participantSlots]bool{}
	if s.restart == restartCrossed {
		s.restart = restartDue // cleared with the barrier it stood on: the new game's to cross
	}

	ended := s.barrier.reset()
	s.netCells.reset()
	s.relayTree.reset(ended)
	s.ownerSync.reset()
	s.pacer.reset()
	s.playoutLead.reset()
	s.runEdge.reset(ended)
	// Held derivations go for the reason the replay suffix does: a reward the
	// authority never proved belongs to the run that predicted it, and that run has
	// been replaced. Outside the barrier lock, which the ledger does not share.
	s.world.ResetPredictedDeaths()

	s.world.Resources.Event.Queue.SetWireSink(s)
}

// Name returns system's name
func (s *NetworkSystem) Name() string { return "network" }

// Priority: inbound translation runs before every consumer, so a peer's crossing
// is queued in time for the settle of the tick that drained it
func (s *NetworkSystem) Priority() int { return parameter.PriorityNetwork }

// EventTypes omits EventMetaSystemCommandRequest deliberately: a disabled bridge
// strands every peer, and only_systems must not do that by omission.
func (s *NetworkSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventParticipantJoined,
		event.EventParticipantDeparted,
		event.EventWraithWaitRestart,
		event.EventPlayoutLead,
		event.EventCursorStateSync,
	}
}

func (s *NetworkSystem) HandleEvent(ev event.GameEvent) {
	switch ev.Type {
	case event.EventParticipantJoined:
		if p, ok := ev.Payload.(*event.ParticipantJoinedPayload); ok {
			d := s.dueFor(p.Participant)
			d.at, d.arrivals = taken(d.arrivals)
			s.addParticipant(p)
		}
	case event.EventParticipantDeparted:
		if p, ok := ev.Payload.(*event.ParticipantDepartedPayload); ok {
			d := s.dueFor(p.Participant)
			d.at, d.departures = taken(d.departures)
			s.removeParticipant(p)
		}
	case event.EventWraithWaitRestart:
		s.restart = restartNone // every wait runs from this tick, the authority's reading of them too
	case event.EventPlayoutLead:
		if p, ok := ev.Payload.(*event.PlayoutLeadPayload); ok {
			s.adoptDelay(p.Ticks)
		}
	case event.EventCursorStateSync:
		if p, ok := ev.Payload.(*event.CursorStatePayload); ok {
			s.writeCursorState(p)
		}
	}
}

// adoptDelay installs this instance's own lead at the tick its journaled event
// dispatches, so a reproduction switches on the same tick. The resource is the copy
// refreshLink re-reads; a replay holds none, and keeps the system's own.
// Caller holds the world lock.
func (s *NetworkSystem) adoptDelay(ticks uint64) {
	ticks = min(max(ticks, parameter.NetworkBarrierMinDelayTicks), parameter.NetworkBarrierMaxDelayTicks)
	same := s.setDelay(ticks)
	s.noteAdopted()
	if r := s.world.Resources.Network; r != nil {
		same = r.BarrierDelayTicks == ticks
		r.BarrierDelayTicks = ticks
	}
	if same {
		return
	}
	s.statDelayTicks.Store(int64(ticks))
	s.world.Log().Info("net", "msg", "playout lead adopted", "ticks", ticks, "tick", s.localTick(),
		"pace_latest", s.paceLatest)
}

// LeaveSession forgets the session this instance has left, as every other
// participant's departure would and further: none of what they sent applies here
// any more, barrier-bound or not, and no roster change still scheduled is this
// session's. Its own crossings still apply. Caller holds the world lock.
func (s *NetworkSystem) LeaveSession() {
	// A run its host dropped left this off (removeParticipant), for the links then
	// closing; the session it plays on in, or joins next, has it on again.
	s.enabled = true
	s.lost = [participantSlots]lostChange{}
	s.barrier.leave()
	s.relayTree.leave()
	s.ownerSync.leave()
	s.runEdge.leave()
}

// Cross encodes and schedules a crossing when a peer is live, taking the event: the
// local copy is applied by the barrier at the artifact's agreed tick, in the order
// every other instance applies it, and the pooled original is released after
// encoding. There is no producer copy published sooner (multi-player.md §3.1), and
// a cursor's defeat settles first.
func (s *NetworkSystem) Cross(ev event.GameEvent) (taken bool) {
	if !s.BarrierActive() {
		return false
	}
	if s.world.FollowsJournal() || s.world.Watches() {
		// The recorded run's barrier applied this one where the journal records it,
		// and a viewer's crosses nothing: all it applies is its host's
		event.ReleaseDeferredPayload(ev.Payload)
		return true
	}
	if ev.Type == event.EventCursorDefeatState && s.settles(ev) {
		return true
	}
	// A superseding run's identity still counts its predecessor's sequence, which
	// every instance forgets only as that run's departure applies.
	if s.superseding() {
		event.ReleaseDeferredPayload(ev.Payload)
		return true
	}
	s.schedule(ev)
	return true
}

// crossSettled crosses each held defeat once the crossings its owner made by the
// close of its tick have applied, by completedTick; with the barrier gone, at once
// and here, ahead of any undoing made from now on.
func (s *NetworkSystem) crossSettled(completedTick uint64, active bool) {
	for _, ev := range s.settled(completedTick, active) {
		if active {
			s.schedule(ev)
		} else {
			s.world.Resources.Event.Queue.Push(ev)
		}
	}
}

// heard counts this instance's news of a participant: an epoch of its admitted, by the
// authority or, its authority's, by a guest, or a roster change of its the authority
// crossed, which speaks for it until it applies.
func (s *NetworkSystem) heard(participant uint32) {
	if r := s.world.Resources.Network; r != nil && int(participant) >= 0 && int(participant) < len(r.Heard) {
		r.Heard[participant].Add(1)
	}
}

// schedule has the barrier stamp one own crossing, a roster change among them first noted as
// its participant's news.
func (s *NetworkSystem) schedule(ev event.GameEvent) {
	switch p := ev.Payload.(type) {
	case *event.ParticipantJoinedPayload:
		s.heard(p.Participant)
		if id := int(p.Participant); id >= 0 && id < len(s.lost) && !s.lost[id].how.Dismissed {
			s.lost[id] = lostChange{} // it stands for a departure the new game kept (keepLost)
		}
	case *event.ParticipantDepartedPayload:
		s.heard(p.Participant)
	}
	s.stampOwn(ev)
}

// refreshLink re-reads the negotiated session identity and reports whether the
// barrier owns crossings this tick. Every entry point the system has — the startup
// gate, the update pass, tick open and tick close — needs the same answer, and the
// endpoint may be attached or lost between any two of them.
func (s *NetworkSystem) refreshLink(p engine.NetworkPort) bool {
	// The barrier belongs to the run, not to the link: a stretch with no peer — a
	// lobby, an emptied session, a replay — still stamps by the lead it last adopted,
	// because the tick an artifact applies at is what a reproduction has to reach.
	active := s.enabled && (s.world.SessionBarrier() ||
		(p != nil && p.IsRunning() && p.PeerCount() > 0))
	s.refresh(active)
	s.followNamed()
	s.statDelayTicks.Store(int64(s.barrierDelayTicks()))
	return active
}

// AdoptSnapshot rebases the barrier onto an installed world. captured is the tick its
// capture was read at, which a projection may have carried the world past: what it holds is
// judged by that and the fences alone (capturedBy), and all else stays to apply. settled is
// the own placements in flight that went since the last, which the caller journals. The
// production epoch never rewinds, since peers key duplicates by it. Caller holds updateMutex.
func (s *NetworkSystem) AdoptSnapshot(captured uint64, authority uint32, fences link.CrossingFences) (settled uint64) {
	settled = s.adopt(captured, authority, fences, s.openSlot)
	s.world.Resources.Player.SettleHeld(settled)
	s.settleArrival()
	return settled
}

// DrainPeers translates inbound frames without advancing a tick, for a join that
// must learn the session's tick before deciding how many to run. Each artifact is
// scheduled at the tick it names and none applies early. Caller holds updateMutex.
func (s *NetworkSystem) DrainPeers() {
	p := s.port()
	if p == nil || !s.enabled {
		return
	}
	s.refreshLink(p)
	s.drain(p)
}

// ReportJoinLag publishes how far behind the session a joining participant landed,
// in ticks. It is telemetry rather than a gate: the gate is in App, which refuses a
// join whose lag exceeds the playout lead, because past that its own crossings
// would arrive after the tick they name.
func (s *NetworkSystem) ReportJoinLag(ticks uint64) { s.statJoinLag.Store(int64(ticks)) }

// ActivateSession closes the pre-first-tick input window after startup gates.
// The regular tick path keeps the same state current after disconnects.
func (s *NetworkSystem) ActivateSession() {
	p := s.port()
	active := s.refreshLink(p)
	s.publishConnectionTelemetry(p)
	if active {
		peers := 0
		if p != nil {
			peers = p.PeerCount()
		}
		// The slot is named beside the identity because they answer different
		// questions: a dedicated host holds peer identity 1 and no slot, so its
		// first guest is peer 2 and the session's only participant.
		s.world.Log().Info("session", "msg", "network session active",
			"local", s.participantID(), "slot", s.world.Resources.Player.LocalSlot(),
			"coordinator", s.isCoordinator(),
			"barrier_delay_ticks", s.barrierDelayTicks(), "peers", peers)
	}
}

func (s *NetworkSystem) Update() {
	p := s.port()
	s.refreshLink(p)
	s.publishConnectionTelemetry(p)
	if r := s.world.Resources.Network; r != nil && s.isCoordinator() {
		r.Pace.Store(0) // the authority is the clock the others pace against
	}
	if s.enabled && p != nil && p.IsRunning() {
		s.ticks++
	}
}

// Receive drains transport state, publishes every artifact due before nextTick
// and reports whether a session is live. Caller holds the world lock.
func (s *NetworkSystem) Receive(nextTick uint64) (live bool) {
	p := s.port()
	s.refreshLink(p)
	s.publishConnectionTelemetry(p)
	if s.enabled && p != nil {
		s.drain(p)
		s.release(p)
	}
	s.follow(p, nextTick)
	s.expireAhead(nextTick)
	if !s.enabled || !s.leaveRun(nextTick) {
		s.applyDue(nextTick)
	}
	s.publishBarrierTelemetry(nextTick, p)
	return s.BarrierActive()
}

// otherAuthority refuses a batch made or committed under another authority than this
// instance follows, by its term or its host, and reports whether it did. Off the way up, a
// later term, or another host of this one, lets that link go, as an index does
// (Corrections.answerManifest), a cadence sooner. A raw one of a term this one left, off a
// link carried here, leaves it behind this one, whose next index has its sender ask (admit).
func (s *NetworkSystem) otherAuthority(from uint32, batch event.WireBatch) bool {
	term := s.term()
	if batch.Term == term && batch.Authority == s.authorityParticipant() {
		return false
	}
	s.statRefusedTick.Add(int64(max(1, len(batch.Frames))))
	switch {
	case batch.Term >= term && s.WayUp(from):
		s.LetGo(from)
	case batch.Term < term && !batch.Committed && batch.Source != batch.Authority && s.carries(from):
		s.noteDown(from)
	}
	return true
}

// HearAuthority takes what a header of the authority's says of its run and its clock, which
// no body holds and a crossing says once, against this run's clock: whoever lost that
// crossing hears it here. It reports a hold landed, for its caller to settle, and an
// authority parted from this run, playing on in an earlier one past where this one saw it
// end. Caller MUST hold updateMutex.
func (s *NetworkSystem) HearAuthority(h snapshot.CaptureHeader, clock *engine.TimeControl) (landed, parted bool) {
	if !s.enabled || s.isCoordinator() || s.world.Watches() {
		return false, false // the clock's own word, or a viewer's, which is its feed's
	}
	s.takeAhead() // of a run just entered, whose epochs say how far its authority went
	if other, parted := s.hearRun(h); other {
		return false, parted
	}
	return h.Tick <= s.Horizon() && s.hearClock(h, clock), false
}

// hearClock puts back on the barrier, as the authority's own at the header's tick, a hold or
// a rate that is news here: a hold where none stands, is scheduled or was run past, a rate
// that is not played, nor crossed for since, nor scheduled by then. It reports a hold landed.
func (s *NetworkSystem) hearClock(h snapshot.CaptureHeader, clock *engine.TimeControl) (landed bool) {
	held, rated := s.clockScheduled(h.Tick)
	hold := h.Held && !held && !clock.Held() && s.authorityLast() <= h.Tick
	rate := h.Rate != clock.Scale() && !rated && s.rateAt <= h.Tick
	if rate {
		s.putBack(event.EventGameSpeed, &event.GameSpeedPayload{Num: h.Rate.Num, Den: h.Rate.Den}, h.Tick)
	}
	if hold {
		s.putBack(event.EventGameHold, nil, h.Tick)
	}
	return hold && s.landLateHold()
}

// takeAhead admits what was kept for the run this instance has now entered.
func (s *NetworkSystem) takeAhead() {
	for _, m := range s.takeKept() {
		s.dispatchMessage(m.from, &link.Message{Type: m.kind, Payload: m.body})
	}
}

// follow closes nextTick's intake for an audience: all the authority committed
// since the last close is due by this tick, so a viewer that runs a tick from what
// its close gathered applies what the authority did. A viewer is paced here too.
func (s *NetworkSystem) follow(p engine.NetworkPort, nextTick uint64) {
	if f := s.feed(); f != nil {
		f.Mark(nextTick)
	}
	if f, ok := p.(engine.FollowingPort); ok {
		s.paceViewer(f)
	}
}

// Flush closes completedTick's production epoch, including an empty marker.
// Caller holds the world lock.
func (s *NetworkSystem) Flush(completedTick uint64) {
	p := s.port()
	active := s.refreshLink(p)
	s.pushSessionRecords(p)
	s.crossSettled(completedTick, active)
	s.flushCrossings(p, completedTick, active)
	if s.enabled && p != nil && p.IsRunning() && s.ticks%parameter.NetworkSyncTicks == 0 {
		s.sendCursorState(p)
	}
	s.release(p)
	s.publishTransportLoss(p)
	s.publishLinkBytes(p)
	s.publishFeed(p)
	s.publishLinkMeasurement(p, completedTick)
	if r := s.world.Resources.Network; r != nil && r.OnTickClosed != nil && s.enabled {
		r.OnTickClosed(completedTick)
	}
}

// pushSessionRecords raises the journaled session events this instance derives
// from its own transport. They are pushed once the tick body has settled, so a
// reproduction, which injects a tick's records after the tick, dispatches them
// where this run does: between ticks.
func (s *NetworkSystem) pushSessionRecords(p engine.NetworkPort) {
	// An instance nothing will correct any more owns what it predicted, so the
	// rewards it is holding are due. Cheap and silent while the ledger is empty,
	// which is every tick of a host and of a run with no session.
	s.world.SettlePredictedDeaths()
	s.releaseUnplaced()
	if s.enabled {
		s.driveOwnLead(p)
		s.announceLost(p)
		if p != nil && p.IsRunning() && s.isCoordinator() {
			s.expireWraiths()
		}
	}
}

// publishLinkMeasurement hands the transport this instance's progress report and
// copies the link estimate into telemetry. It is the only seam between network
// timing and the simulation, and it only copies: timing may pace a transport but
// never enter shared state, an RNG stream, a replay or a game decision.
func (s *NetworkSystem) publishLinkMeasurement(p engine.NetworkPort, completedTick uint64) {
	meter, ok := p.(engine.LinkMeasuringPort)
	if !ok || !s.enabled || !p.IsRunning() {
		return
	}
	meter.SetLinkReport(s.linkReport(completedTick))

	// The worst link decides what a player is told: a session is as constrained as
	// its most constrained edge, and an average would hide the peer that needs
	// saying. Loss is its own worst, since a lossy link need not be the slow one. A
	// link that is gone is not measured, so the last one leaving clears the cells.
	var worst linkpace.Metrics
	var worstPeer uint32
	loss := 0.0
	for _, peer := range meter.Peers() {
		m := meter.LinkMetric(peer)
		if m.Samples == 0 {
			continue
		}
		if worstPeer == 0 || m.RTT > worst.RTT {
			worst, worstPeer = m, peer
		}
		loss = max(loss, m.Loss)
	}
	s.statRTT.Store(worst.RTTMillis())
	s.statJitter.Store(worst.JitterMillis())
	s.statLinkBps.Store(int64(worst.Throughput))
	s.statLinkLoss.Store(int64(loss * 100))
	s.statLinkPeer.Store(int64(worstPeer))
	s.statSaturated.Store(worst.Saturated)
}

// linkReport describes this instance's picture for the peers measuring it.
// Caller MUST hold updateMutex: it reads the cursor store.
func (s *NetworkSystem) linkReport(completedTick uint64) link.LinkReport {
	r := link.LinkReport{
		Tick:      completedTick,
		LagTicks:  uint32(min(s.statLag.Load(), math.MaxUint32)),
		Magnitude: uint32(min(max(s.statMagnitude.Load(), 0), math.MaxUint32)),
	}
	// The interest center is the shared position of a cursor this instance
	// simulates — the shared store's, not the D-18 prediction, which no
	// shared-profile read may reach and which would say nothing more here.
	for i := range parameter.MaxPlayers {
		cursor := s.world.Resources.Player.Slot(uint8(i))
		if cursor == 0 || !s.world.SimulatesLocally(cursor) {
			continue
		}
		if pos, ok := s.world.Positions.GetPosition(cursor); ok {
			r.CursorX, r.CursorY, r.HasCursor = int32(pos.X), int32(pos.Y), true
		}
		break
	}
	return r
}

// drain translates one tick's transport notifications into events: one poll, and a
// viewer's every one, since its tick runs from all its feed carried for it.
func (s *NetworkSystem) drain(p engine.NetworkPort) {
	_, follows := p.(engine.FollowingPort)
	for s.drainWith(p, p.Drain) == len(s.buf) && follows {
	}
}

// DrainOffTick translates what the endpoint already holds without the poll
// counting as a tick, so a manifest, request or repair is acted on at the tick it
// describes rather than at the next one, and reports a hold landed for its caller
// to settle. Caller MUST hold updateMutex.
func (s *NetworkSystem) DrainOffTick() (settle bool) {
	p := s.port()
	if p == nil || !s.enabled {
		return false
	}
	s.refreshLink(p)
	// A viewer's feed closing the tick past its own is its host going on, which a
	// held viewer hears nowhere else: its ticks, and so its feed's, are stopped
	if f, ok := p.(engine.FollowingPort); ok && f.Ready(s.localTick()+1) {
		if r := s.world.Resources.Network; r != nil && r.OnAuthorityAhead != nil {
			r.OnAuthorityAhead()
		}
	}
	poll := p.Drain
	if off, ok := p.(engine.OffTickDrainPort); ok {
		poll = off.DrainOffTick
	}
	s.drainWith(p, poll)
	s.release(p)
	return s.landLateHold()
}

// drainWith is one poll of the endpoint, whichever door it came through, and
// returns how many notifications it took.
func (s *NetworkSystem) drainWith(p engine.NetworkPort, poll func([]link.Inbound) int) int {
	s.takeAhead()
	n := poll(s.buf[:])
	for i := range n {
		if !s.enabled {
			return 0
		}
		in := &s.buf[i]
		switch in.Kind {
		case link.InboundConnect:
			if int(in.Peer) >= 0 && int(in.Peer) < participantSlots {
				if in.Served {
					s.serve(uint32(in.Peer))
				}
				// A mark no departure crossed for ends as its participant is back, and one of a
				// participant crossed out as its arrival applies, which a held authority sends
				// none of: a join through this guest is in again to it
				if in.Served && !s.isCoordinator() || !s.Gone(uint32(in.Peer)) {
					s.departed[in.Peer] = false
				}
				s.closed[in.Peer] = false
			}
			s.world.PushLocal(event.EventNetworkConnect, &event.NetworkConnectPayload{PeerID: uint32(in.Peer)})
			s.world.LatchSession()
		case link.InboundDisconnect:
			down := s.down(uint32(in.Peer)) // read before the link is forgotten
			if int(in.Peer) >= 0 && int(in.Peer) < participantSlots {
				s.unserve(uint32(in.Peer))
			}
			s.world.LatchSession()
			s.world.PushLocal(event.EventNetworkDisconnect, &event.NetworkDisconnectPayload{PeerID: uint32(in.Peer)})
			dropped := s.reportDisconnect(uint32(in.Peer), p.PeerCount())
			if int(in.Peer) >= 0 && int(in.Peer) < len(s.closed) && s.closed[in.Peer] {
				continue // closed here as its departure applied: no departure of another
			}
			// Only the instance a participant is behind speaks for its link: another
			// link's loss leaves it carried, and a notice would close every link it has
			if down {
				s.noticeDeparture(uint32(in.Peer), dropped)
			}
		case link.InboundMessage:
			s.dispatchMessage(uint32(in.Peer), in.Msg)
		}
	}
	return n
}

// publishConnectionTelemetry exposes the poll endpoint and D-14 latch state.
func (s *NetworkSystem) publishConnectionTelemetry(p engine.NetworkPort) {
	peers, state := 0, "off"
	if session := s.world.Session(); p == nil && s.world.FollowsJournal() && s.world.SessionShared() {
		peers, state = int(session.Peers), session.Link
	} else if p != nil {
		peers, state = p.PeerCount(), engine.LinkState(p, session.SeatsOnly)
	}
	latched := s.world.SessionShared()
	s.statPeers.Store(int64(peers))
	s.statConnected.Store(peers > 0)
	s.statConnection.StoreIfChanged(state)
	s.statMapLatched.Store(latched)
	s.world.Resources.Status.Bools.Get("context.map_locked").Store(
		s.world.Resources.Config.CropOnResize && latched)
}

// dispatchMessage admits the steady-state message kinds the domain model defines:
// the D-3 artifact epoch and the D-13 owner-authored sync.
// Raw participant input is not one of them — a peer sends the resolved artifact,
// never the keystroke that produced it — so an unrecognized type is counted and
// discarded rather than translated.
func (s *NetworkSystem) dispatchMessage(from uint32, msg *link.Message) {
	if msg == nil {
		return
	}
	switch msg.Type {
	case network.MsgEvent:
		s.scheduleCrossings(from, msg.Payload)
	case network.MsgStateSync:
		s.scheduleCursorState(from, msg.Payload)
	case network.MsgPlayerDomain:
		// A feed's alone: nobody playing is sent another's player domain (D-2)
		if r := s.world.Resources.Network; r != nil && r.OnPlayerFrame != nil && s.world.Watches() {
			r.OnPlayerFrame(msg.Payload)
		} else {
			s.statDrop.Add(1)
		}
	case link.MsgBundle:
		err := link.Unbundle(msg.Payload, func(kind link.MessageType, body []byte) {
			if network.Bundles(kind) {
				s.dispatchMessage(from, &link.Message{Type: kind, Payload: body})
			} else {
				s.statDrop.Add(1)
			}
		})
		if err != nil {
			s.statDrop.Add(1)
		}
	case network.MsgDisconnect:
		s.receiveDeparture(from, msg.Payload)
	case network.MsgStateCorrection:
		s.receiveCorrection(from, msg.Payload)
	case network.MsgStateManifest, network.MsgStateRequest, network.MsgStateShard,
		network.MsgStateUnserved:
		s.receiveSelective(msg.Type, from, msg.Payload)
	case network.MsgSessionRestart:
		s.receiveSessionRestart(from, msg.Payload)
	case network.MsgRelayJoin, network.MsgRelayAdmit:
		// Neither floods: a relay asks on its own link and is answered on it.
		if r := s.world.Resources.Network; from != 0 && r != nil && r.OnRelayJoin != nil {
			r.OnRelayJoin(uint8(msg.Type), from, msg.Payload)
		}
	case network.MsgAuthorityReport, network.MsgAuthorityHandoff, network.MsgPeerList:
		// The address map travels with the succession it exists for: same term
		// gate, same flood, same session layer deduplicating by term and
		// participant. It says nothing about the world, so nothing here reads it.
		s.receiveAuthority(msg.Type, from, msg.Payload)
	default:
		s.statDrop.Add(1)
	}
}

// receiveCorrection queues a complete authoritative body for installation between
// ticks: draining holds the world lock an install takes itself. Its chunks come where
// exchanges says, so the authority takes none, and describe no tick past the horizon. A
// malformed transfer resets the assembly, because every keyframe is self-sufficient and
// the recovery is the next one.
func (s *NetworkSystem) receiveCorrection(from uint32, body []byte) {
	if !s.exchanges(network.MsgStateCorrection, from) {
		s.statForged.Add(1)
		return
	}
	asm := &s.snapshot
	admitted, done, err := asm.AddChunk(body, s.localRun()+1, s.Horizon())
	if errors.Is(err, link.ErrSnapshotAhead) {
		s.statRefusedTick.Add(1)
		return
	}
	if err != nil {
		*asm = link.SnapshotAssembly{}
		s.statDrop.Add(1)
		s.world.Log().Warn("converge", "msg", "correction chunk refused", "peer", from, "error", err.Error())
		return
	}
	if !admitted {
		s.statDuplicates.Add(1)
		return
	}
	// Passed on to the participants behind this instance, as every committed
	// artifact is: without it a relayed session would have crossings but no
	// corrections.
	if s.sendDown(from, network.MsgStateCorrection, body, 0, nil) {
		s.statRelayed.Add(1)
	}
	if !done {
		return
	}
	// The completed transfer is kept rather than cleared: it is what recognizes a
	// copy that still arrives by a second path.
	_, whole := asm.Result()
	s.statCorrections.Add(1)
	if r := s.world.Resources.Network; r != nil && r.OnCorrection != nil {
		r.OnCorrection(from, whole)
	}
}

// receiveSelective queues a manifest, request, repair or refusal for the session
// layer, outside the world lock. None is flooded: a repair reaching a peer that did
// not ask names pages it retains nothing for, so forwarding a manifest is a
// retention decision the session layer makes (Corrections.forwardManifest).
func (s *NetworkSystem) receiveSelective(kind link.MessageType, from uint32, body []byte) {
	if !s.exchanges(kind, from) {
		s.statForged.Add(1)
		return
	}
	if r := s.world.Resources.Network; r != nil && r.OnSelective != nil {
		r.OnSelective(uint8(kind), from, body)
	}
}

// exchanges reports whether the link from may bring one kind of correction artifact: a
// request where that link is behind this instance, all else on its way up, so never at
// the authority. With no way up an index and a body are read off any link, as a
// succession frame is: a later host's come beside its record, before that is adopted, or
// are how a run whose relay went over to it hears of its term.
func (s *NetworkSystem) exchanges(kind link.MessageType, from uint32) bool {
	switch {
	case from == 0 || kind != network.MsgStateRequest && s.isCoordinator():
		return false
	case kind == network.MsgStateRequest:
		return s.down(from)
	case kind == network.MsgStateManifest || kind == network.MsgStateCorrection:
		return s.WayUp(from) || s.up() == 0
	}
	return s.WayUp(from)
}

// receiveAuthority queues a succession frame for the session layer, which dedupes
// by term and participant and decides what to relay. These flood: a survivor two
// links from the lost authority learns of the loss only from reports crossing it.
// One crossed out is heard on a link that stands, opened since: a departure closes
// its participant's as it applies, and a survivor walks back on the next.
func (s *NetworkSystem) receiveAuthority(kind link.MessageType, from uint32, body []byte) {
	if from == 0 || int(from) < 0 || int(from) >= len(s.departed) || s.departed[from] && !s.linked(from) {
		s.statDrop.Add(1)
		return
	}
	if r := s.world.Resources.Network; r != nil && r.OnAuthority != nil {
		r.OnAuthority(uint8(kind), from, body)
	}
}

// receiveSessionRestart hands the authority's rebuild notice to the session layer.
// Only the authority's own is taken: a participant that could make its peers tear
// down and redial on demand is a participant that could empty a session, and the
// term already names which one of them speaks for it.
func (s *NetworkSystem) receiveSessionRestart(from uint32, addr []byte) {
	r := s.world.Resources.Network
	if r == nil || r.OnSessionRestart == nil {
		return
	}
	if from == 0 || from != r.Authority.Load() {
		s.statDrop.Add(1)
		return
	}
	to := string(addr)
	if link.PlainLine(to, link.PlainLineMax) != to {
		s.statDrop.Add(1) // a host's doors, which print on a line
		return
	}
	r.OnSessionRestart(from, to)
}

// publishTransportLoss exposes frames the link lost outside the barrier: inbound ones
// past a participant's share of the port's queue, each of which closed its link, and
// outbound ones a peer's send queue refused, which silently desynchronize two
// instances. A new loss is logged as well as counted.
func (s *NetworkSystem) publishTransportLoss(p engine.NetworkPort) {
	if p == nil {
		return
	}
	loss, ok := p.(interface {
		Dropped() uint64
		Refused() uint64
	})
	if !ok {
		return
	}
	in, out := loss.Dropped(), loss.Refused()
	s.statLostIn.Store(int64(in))
	s.statLostOut.Store(int64(out))
	if in == s.lastLostIn && out == s.lastLostOut {
		return
	}
	s.world.Log().Warn("net", "msg", "transport loss",
		"inbound_dropped", in, "outbound_refused", out)
	s.lastLostIn, s.lastLostOut = in, out
}

// publishLinkBytes exposes what the links carried, by kind before the stream's
// deflate and on the wire after it: the reading the netcode is planned by, which
// an in-process mesh, which deflates nothing, has no figures for.
func (s *NetworkSystem) publishLinkBytes(p engine.NetworkPort) {
	totals, ok := p.(interface{ LinkTotals() link.LinkTotals })
	if !ok {
		return
	}
	t := totals.LinkTotals()
	for k, stat := range s.statSentKind {
		stat.Store(int64(t.Framed[k]))
	}
	s.statWireOut.Store(int64(t.WireOut))
	s.statWireIn.Store(int64(t.WireIn))
}

// flushCrossings closes the epoch completedTick ends and sends it.
func (s *NetworkSystem) flushCrossings(p engine.NetworkPort, completedTick uint64, active bool) {
	batch, closed := s.closeEpoch(completedTick, active, s.authorityTick)
	if !closed {
		return
	}
	if !active {
		if len(batch.Frames) != 0 {
			s.statDrop.Add(int64(len(batch.Frames)))
		}
		return
	}
	// The barrier can own a tick that has nobody to send it to: a lobby still
	// waiting with no audience, a session whose peers have all left, a viewer's or a
	// run being reproduced. The artifacts still apply locally at their own tick.
	if p == nil || !p.IsRunning() || s.world.Watches() || p.PeerCount() == 0 && s.feed() == nil {
		return
	}
	batch.Run, batch.Term, batch.Authority, batch.Leaf = s.localRun(), s.term(), s.authorityParticipant(), s.leaf()
	body, err := event.EncodeWireBatch(batch)
	if err != nil {
		s.statDrop.Add(int64(len(batch.Frames)))
		s.world.Log().Warn("net", "msg", "frames not encoded", "frames", len(batch.Frames), "error", err.Error())
		return
	}
	s.sendEpoch(p, body, batch.ProducedTick)
	s.statSent.Add(int64(len(batch.Frames)))
}

// scheduleCrossings admits one production epoch. The authority commits a guest's
// raw epoch — on time as stamped, late at its own next tick, past its share of a
// tick at the next with room, too late as void — and relays the committed copy;
// every other instance applies another's crossings only as committed and passes a
// raw epoch on toward the authority: nobody lands an action at a tick it did not choose.
func (s *NetworkSystem) scheduleCrossings(from uint32, body []byte) {
	batch, err := event.DecodeWireBatch(body)
	if err != nil {
		s.statDrop.Add(1)
		s.world.Log().Warn("net", "msg", "frame not decoded", "error", err.Error())
		return
	}
	if batch.Source == 0 || int(batch.Source) < 0 || int(batch.Source) >= participantSlots {
		s.statDrop.Add(int64(max(1, len(batch.Frames))))
		return
	}
	if s.otherAuthority(from, batch) || !s.mayBring(from, network.MsgEvent, batch) {
		return
	}
	local, authority := s.participantID(), s.authorityParticipant()
	raw := !batch.Committed && batch.Source != authority
	committing := raw && local == authority
	if raw {
		s.noteDown(from) // one of the last game's too, whose sender is told of this one so
	}
	if s.otherRun(from, network.MsgEvent, body, batch) {
		return
	}
	if batch.Source == authority {
		s.noteOwnRoster(batch.Frames) // ahead of any window: a refused epoch's world still comes
		s.noteAuthorityTick(batch.ProducedTick)
	}
	if batch.Source == local && !s.superseding() {
		// Committed and returned: those behind this instance need it once, it
		// measures the path to the authority, and it names one where there is none.
		if s.noteOwnCommit(batch) {
			s.adoptRelay(batch.ProducedTick)
			if batch.Leaf && !s.leaf() { // made with nobody behind, it came back as its age alone
				own := func(b event.WireBatch) bool { return b.Source == local && b.ProducedTick == batch.ProducedTick }
				if held := s.PendingAfter(0); slices.ContainsFunc(held, own) {
					batch.Frames = held[slices.IndexFunc(held, own)].Frames
				}
			}
			s.forwardDown(from, network.MsgEvent, batch)
		}
		return
	}

	// The forward window, applied before the epoch window rather than after it. An
	// epoch from beyond the horizon is refused without being admitted, so it
	// neither reserves a schedule entry nor advances this source's high-water mark.
	horizon := s.localTick() + parameter.NetworkApplyWindowTicks
	if batch.ProducedTick > horizon {
		s.statRefusedTick.Add(int64(max(1, len(batch.Frames))))
		return
	}
	if raw && !committing {
		s.statUncommitted.Add(1)
		if s.admitRaw(batch.Source, batch.ProducedTick) {
			s.noteCarrier(batch.Source, from)
			s.relayRaw(network.MsgEvent, batch)
		}
		return
	}

	fresh, installed := s.admit(batch, committing, s.openSlot)
	if fresh && batch.Source == authority {
		s.observeAuthorityEpoch(batch.ProducedTick)
		s.heard(authority) // a guest's news of it, which one whose loop stalled sends none of
		if r := s.world.Resources.Network; r != nil && r.OnAuthorityAhead != nil && batch.ProducedTick > s.localTick() {
			r.OnAuthorityAhead()
		}
	}
	if fresh && committing {
		s.heard(batch.Source)
		s.noteCarrier(batch.Source, from)
		// A departure closes its participant's link as it applies, so one opened since, not
		// what that one had sent, brings a run that plays on, as one no relay carried did
		if r := s.world.Resources.Network; r != nil && r.OnReturn != nil && from == batch.Source && !s.closed[from] && s.away(from) && s.Waits(from) {
			r.OnReturn(from)
		}
	}
	if installed > 0 {
		s.settleArrival()
	}
	if !fresh {
		return
	}
	// A void frame applies nowhere else, so it is not relayed; its fence closes here.
	batch.Frames = slices.DeleteFunc(batch.Frames, func(f event.ScheduledWireFrame) bool { return f.Frame.Event == event.EventNone })
	if committing {
		batch.Age = int64(s.localTick()+1) - int64(batch.ProducedTick)
	}
	s.relayCommitted(from, committing, network.MsgEvent, batch)
}

// release sends each link what a drain or the tick's close left it, as one frame.
func (s *NetworkSystem) release(p engine.NetworkPort) {
	if b, ok := p.(engine.BundlingPort); ok {
		b.Release()
	}
}

// mayBring reports whether link from may bring batch, which both intakes ask before
// reading anything else it says. What the authority made or committed comes on the way up;
// with none, so does the copy of an epoch this run offered (adoptRelay), and off a link it
// tried the next game's epoch. A raw artifact comes on its source's ingress, and to a guest
// on a link it carries. A refusal is counted, as claimed or as a second path's copy.
func (s *NetworkSystem) mayBring(from uint32, kind link.MessageType, batch event.WireBatch) bool {
	local, authority := s.participantID(), s.authorityParticipant()
	raw, own := !batch.Committed && batch.Source != authority, batch.Source == local
	switch {
	case raw && own:
		// Back round the mesh, or the run's before in this one's place. Off the relay this run
		// follows, or off any while none of its epochs comes back committed, it went round
		// runs that each follow the next, and none of them has a way up
		if from == s.relay || s.unheard() {
			s.leaveRelay(s.relay)
		}
		return false
	case raw && local != authority && !s.carries(from):
		s.statUncarried.Add(1)
		return false
	case raw && from != 0 && from == s.ingress(batch.Source, from), !raw && s.WayUp(from):
		return true
	case batch.Source == authority && kind == network.MsgEvent && batch.Run > s.localRun() && s.up() == 0 && s.search.tried(from):
		return true // none of this game's epochs comes back to find a path by, once a later is under way
	case !raw && own && !s.superseding() && kind == network.MsgEvent && s.search.on(batch.ProducedTick) != 0 && !s.search.letGo[from]:
		return true
	}
	if s.taken(batch.Source, batch.ProducedTick, raw && local != authority) {
		s.statDuplicates.Add(1)
	} else {
		s.statForged.Add(int64(max(1, len(batch.Frames))))
	}
	return false
}

// ingress is the link a raw artifact of source must come on: its own, else its
// carrier's, so a relay answers for its subtree and nobody else can speak for it. One
// gone, or quiet for an epoch window, gives way to the link from; an identity nobody
// holds, one away until its key is back included, has none. Caller MUST hold updateMutex.
func (s *NetworkSystem) ingress(source, from uint32) uint32 {
	on, heard := s.carrier(source, from)
	switch {
	case heard || on == from:
		return on
	case s.CrossedIn(source) && !s.away(source) && !s.world.Resources.Player.Restores(source):
		return from // one a new game is rebuilding may be away, which no cursor says yet
	}
	return 0
}

// CarriedOn names whom a participant with no link here is behind, who may be behind
// another in turn. One that leads nowhere here, itself included, leaves the record as it
// was; zero is a place given back. A departure of its already on its way here leaves the
// one named now. This instance is behind nobody. Caller holds the world lock.
func (s *NetworkSystem) CarriedOn(id, on uint32) {
	_, leaving := s.rosterBehind(id)
	s.carriedOn(id, on, leaving)
}

// noteOwnCommit records an own epoch returned committed, reporting whether this is
// its first copy, and takes the newest one's age at commit, and the worst since
// the last reading, as the lead's. A copy of one this instance has yet to close is
// claimed, and none of its own.
func (s *NetworkSystem) noteOwnCommit(batch event.WireBatch) bool {
	fresh, made := s.markCommitted(batch)
	if !made {
		s.statForged.Add(int64(max(1, len(batch.Frames))))
		return false
	}
	s.noteAge(batch.ProducedTick, batch.Age)
	return fresh
}

// applyDue publishes due artifacts in the same source/sequence order everywhere.
func (s *NetworkSystem) applyDue(nextTick uint64) {
	s.writeDueStates(nextTick)
	s.rosterDue = [participantSlots]rosterDue{} // a change no handler took is no later tick's
	_, peer := s.dispatch(nextTick, false)
	s.statPeerArtifacts.Store(int64(peer))
	s.statPeerApplied.Store(peer != 0)
}

// landLateHold dispatches a hold whose tick this instance has reached, for its
// caller to settle between two ticks, so it stands where the crossing found it and
// not a tick on. One its host has produced past has ended, and goes. Caller MUST
// hold updateMutex.
func (s *NetworkSystem) landLateHold() bool {
	local, peer := s.dispatch(s.localTick(), true)
	return local+peer > 0
}

// dispatch pushes the artifacts scheduled at or before tick, or only the holds
// among them, which come late by then, and counts its own and its peers'.
func (s *NetworkSystem) dispatch(tick uint64, holds bool) (local, peer int) {
	due, localSource := s.takeDue(tick, holds)
	retain := due[:0] // gathers in place, behind what is read
	if s.superseding() {
		localSource = 0 // what its identity crossed is the run's it took its place back from
	}
	for _, a := range due {
		if a.void {
			s.noteAppliedFrom(a.source, a.frame.Seq)
			continue
		}
		et, domain := a.frame.Event, a.frame.Domain
		payload, err := a.frame.Decode()
		if err != nil {
			s.statDrop.Add(1)
			continue
		}
		if !s.admissibleFromSource(et, domain, payload, a.source, a.authored) {
			s.statForged.Add(1)
			s.world.Log().Warn("session", "msg", "artifact refused",
				"peer", a.source, "event", event.GetEventName(et), "apply_tick", a.applyTick)
			if a.source == localSource {
				// It never dispatches, and every later sequence would wait behind it
				s.CrossingApplied(a.frame.Seq)
			}
			continue
		}
		if a.applyTick < tick || holds {
			// Committed frames reach a paced guest before their tick, so this counts
			// a guest running ahead of its band; its next correction repairs it.
			s.statLate.Add(1)
		}
		switch p := payload.(type) {
		case *event.ParticipantJoinedPayload:
			d := s.dueFor(p.Participant)
			d.arrivals = append(d.arrivals, a.applyTick)
		case *event.ParticipantDepartedPayload:
			d := s.dueFor(p.Participant)
			d.departures = append(d.departures, a.applyTick)
		case *event.GameSpeedPayload:
			s.noteRate(a.applyTick)
		}
		event.BoundTick(payload, a.applyTick)
		ev := event.GameEvent{Type: et, Payload: payload, Origin: a.origin, Domain: domain}
		if a.source == localSource {
			// The local fence closes at dispatch: a capture read between the
			// schedule and the handlers must not claim an effect the world does
			// not yet hold. The sequence also journals it, whatever produced it.
			ev.CrossingSeq = a.frame.Seq
		}
		s.world.Resources.Event.Queue.PushReady(ev)
		if barrierBound(et) || a.source != localSource {
			retain = append(retain, a)
		}
		if !barrierBound(et) && a.source != localSource {
			// The receive-side half of the capture fence. Recorded after the push
			// rather than before it, so a capture read between two of these cannot
			// claim an effect the world does not yet hold. The local source's half
			// is closed by CrossingApplied instead, once every handler has run.
			s.noteAppliedFrom(a.source, a.frame.Seq)
		}
		if a.source == localSource {
			local++
		} else {
			peer++
		}
	}
	s.retainApplied(retain)
	s.statAppliedLocal.Add(int64(local))
	s.statAppliedPeer.Add(int64(peer))
	s.statRecv.Add(int64(peer))
	return local, peer
}

// publishBarrierTelemetry reports playout lead and epochs that ran before a marker.
func (s *NetworkSystem) publishBarrierTelemetry(nextTick uint64, p engine.NetworkPort) {
	if p == nil || !p.IsRunning() || p.PeerCount() == 0 {
		s.statPeerLag.Store(0)
		return
	}
	// The authority waits on nobody: it commits a late crossing at its next tick
	// (multi-player.md §3.5), so no peer epoch is required of it and it cannot fall
	// behind one.
	if s.isCoordinator() {
		s.statPeerLag.Store(0)
		s.statLag.Store(0)
		s.statStale.Store(false)
		return
	}
	var here [participantSlots]bool
	if a := s.authorityParticipant(); int(a) >= 0 && int(a) < len(here) {
		here[a] = true // it may hold no cursor
	}
	remote := 0
	s.world.Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
		if int(c.PeerID) >= 0 && int(c.PeerID) < len(here) && !s.world.Components.Wraith.HasEntity(e) {
			here[c.PeerID] = true
			if c.Control == component.ControlRemote {
				remote++
			}
		}
		return true
	})
	minPeer, seen := s.slowest(&here)
	required := uint64(0)
	if delay := s.barrierDelayTicks(); nextTick > delay {
		required = nextTick - delay
	}
	lag := uint64(0)
	if required > minPeer {
		lag = required - minPeer
	}
	s.statPeerLag.Store(int64(lag))
	s.publishStaleness(nextTick)
	// Sources are participants, not links: in a mesh most of them arrive relayed, so
	// the count this instance should hear from is the remote half of the roster
	// rather than the number of peers it happens to be connected to.
	if required != 0 && (seen < remote || lag != 0) {
		s.statRanWithout.Add(1)
	}
}

// scheduleCursorState takes an owner-authored sync the way scheduleCrossings takes
// an epoch: the authority commits a guest's raw one to its next tick and relays it,
// and every other instance writes one only as committed, at that tick, so a value
// a stalled owner sends late lands on one tick everywhere.
func (s *NetworkSystem) scheduleCursorState(from uint32, body []byte) {
	batch, err := event.DecodeWireBatch(body)
	if err != nil || batch.Source == 0 || int(batch.Source) < 0 || int(batch.Source) >= participantSlots {
		s.statDrop.Add(1)
		return
	}
	if s.otherAuthority(from, batch) || !s.mayBring(from, network.MsgStateSync, batch) || s.otherRun(from, network.MsgStateSync, body, batch) {
		return
	}
	local, authority := s.participantID(), s.authorityParticipant()
	raw := !batch.Committed && batch.Source != authority
	committing := raw && local == authority
	if raw {
		s.noteDown(from)
	}
	if batch.Frames = s.admitStates(batch, raw, committing); len(batch.Frames) == 0 {
		return
	}
	if raw && !committing {
		s.relayRaw(network.MsgStateSync, batch)
		return
	}
	s.relayCommitted(from, committing, network.MsgStateSync, batch)
}

// networkState is what a replay copy carries: what each part holds, none of its wiring, and
// the roster's notes. What passes between two runs, the correction reassembly and the drain
// window belong to a transport, which a replay copy only stands in for.
type networkState struct {
	barrier barrierState
	active  bool // the barrier's
	relay   relayState
	sync    syncState
	pace    paceState
	lead    leadState

	departed, expiring             [participantSlots]bool
	lost                           [participantSlots]lostChange
	ticks, lastLostIn, lastLostOut uint64
}

func (s *NetworkSystem) CopyState() any {
	c := networkState{
		relay: s.relayState, sync: s.syncState.clone(), pace: s.paceState, lead: s.leadState,
		departed: s.departed, expiring: s.expiring, lost: s.lost,
		ticks: s.ticks, lastLostIn: s.lastLostIn, lastLostOut: s.lastLostOut,
	}
	c.barrier, c.active = s.copyOut()
	return c
}

func (s *NetworkSystem) RestoreState(v any) error {
	c := v.(networkState)
	s.copyIn(c.barrier, c.active)
	s.relayState, s.syncState, s.paceState, s.leadState = c.relay, c.sync.clone(), c.pace, c.lead
	s.departed, s.expiring, s.lost = c.departed, c.expiring, c.lost
	s.ticks, s.lastLostIn, s.lastLostOut = c.ticks, c.lastLostIn, c.lastLostOut
	return nil
}
