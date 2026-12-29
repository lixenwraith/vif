package parameter

import "time"

// Transport cadence. Every participant stamps its own crossings with a lead its own
// link to the authority asks for; owner-authored state is a periodic value sync.
const (
	// NetworkBarrierDelayTicks is the lead a guest stamps with before its first epoch
	// comes back committed, and the tick budget a join is admitted and a guest is
	// called stale against.
	NetworkBarrierDelayTicks = 3

	// NetworkBarrierMinDelayTicks and NetworkBarrierMaxDelayTicks bound a stamped
	// lead. One tick is the authority's own: its crossings wait only for the tick
	// that produced them to close. One second is where a lead stops being a buffer.
	NetworkBarrierMinDelayTicks = 1
	NetworkBarrierMaxDelayTicks = 20

	// NetworkBarrierRenegotiateTicks is how long a reading holds in the window a
	// guest's lead is the worst of, 15 s at the default tick: longer than the gap
	// between the spikes a slow link repeats, so a spike's lead holds until the next
	// instead of costing a correction each time.
	NetworkBarrierRenegotiateTicks = 300

	// NetworkRelaySlackTicks is the tick a guest's lead leaves the authority to
	// relay its crossing to the others before they reach the tick it names.
	NetworkRelaySlackTicks = 1

	// NetworkAheadTicks is how late, in ticks, a guest lets the authority's epochs
	// reach it so its own crossings apply that much sooner. Everyone else's arrive
	// that late on it too, and are repaired there, so only it pays.
	NetworkAheadTicks = 0

	// NetworkPaceBandTicks is the dead zone a guest's pacing rests in, and the one
	// line the staleness badge reads (network.stale): outside it beyond a trim, ahead
	// past the band or behind by a step, this instance is out of step. The latest
	// authority epoch in a window lands between this many ticks early and
	// NetworkAheadTicks late.
	NetworkPaceBandTicks = 1

	// NetworkPaceWindow is how many authority epochs one pace decision reads; the
	// latest of them trims and the earliest steps, so one jittered arrival never
	// moves whole ticks. The authority sends one a tick, so 60 are 3 s at the default
	// tick, and a spike holds the margin it asked for until the next within them.
	NetworkPaceWindow = 60

	// NetworkPaceGainPermille and NetworkPacePermilleMax trim a guest's tick interval
	// per tick of error, and bound it: the world runs up to 8% fast or slow while a
	// guest drifts back into its band.
	NetworkPaceGainPermille = 20
	NetworkPacePermilleMax  = 80

	// NetworkPaceStepTicks is the error a guest closes in one step rather than by
	// trimming, when every epoch of the window shows it: a lobby that released it a
	// round trip early is corrected at once, a single jittered arrival only trims.
	// A backwards step is bounded by the debt the scheduler will run back to back.
	NetworkPaceStepTicks     = 3
	NetworkPaceStepBackTicks = 2

	// NetworkPaceServedTicks is how many local ticks a step takes to be served: the
	// scheduler takes it up at the next tick and waits it out before the one after, whose
	// drain still reads by the tick before it what came meanwhile.
	NetworkPaceServedTicks = 3

	// NetworkCommitLateTicks is how late a guest's crossing may reach the authority
	// and still be committed, at the authority's next tick. Past it the crossing is
	// void: an action that old would land on a world its player no longer saw.
	NetworkCommitLateTicks = 20

	// NetworkApplyHorizonTicks is how many ticks after the one it was made at a
	// crossing can still apply: the longest lead it may be stamped with, then as late
	// as the authority still commits it
	NetworkApplyHorizonTicks = NetworkBarrierMaxDelayTicks + NetworkCommitLateTicks

	// NetworkHoldTicks is how far ahead of the clock a correction or manifest is
	// worth waiting for; further ahead is a guest behind, which takes it at once.
	NetworkHoldTicks = NetworkPaceStepTicks + NetworkPaceBandTicks

	// NetworkSlowWindow, NetworkSlowLatePerSecond and NetworkSlowBytesPerSecond are
	// the default eviction policy for a participant too slow to keep up: over the
	// window, its epochs reached the authority late this often and its corrections
	// cost this much, a second of game time. Both must hold; zero disables either.
	NetworkSlowWindow         = 20 * time.Second
	NetworkSlowLatePerSecond  = 5.0
	NetworkSlowBytesPerSecond = 8 << 10

	// NetworkShedWindow and NetworkShedShare are when an authority sheds what it
	// cannot carry: over two windows running its scheduler dropped more than this
	// share of the ticks it owed, so it dismisses its newest bot, then its newest player.
	NetworkShedWindow = 10 * time.Second
	NetworkShedShare  = 0.1

	// NetworkIngressBytesPerSecond is what the authority accepts from a link over
	// the same window, per participant the link carries and second of game time. A
	// guest uses about a sixth of it while playing; past it, its subtree is evicted.
	NetworkIngressBytesPerSecond = 64 << 10

	// NetworkSyncTicks is the period between owner-authored state syncs (D-13).
	// One cursor's payload is small; this keeps remote presentation responsive.
	NetworkSyncTicks = 6

	// NetworkDrainWindow bounds one tick's inbound translation, so a flooding
	// peer cannot stretch a tick without bound
	NetworkDrainWindow = 64

	// NetworkRelayHopLimit bounds how far one artifact travels. Per-source epoch
	// dedupe is what actually terminates flooding; this is the backstop that keeps a
	// bug in it from becoming unbounded traffic, and 16 exceeds the diameter of any
	// graph MaxPlayers participants can form.
	NetworkRelayHopLimit = 16

	// SessionAwayWindow is how long anything waits for somebody who is away, the one
	// figure a player learns: a place for its player (WraithTimeout), a run redialing
	// its session, an emptied or unclaimed fleet game, a parked host's world, a hidden
	// page, a routed game for its host. Two minutes covers a reload or a reconnect.
	SessionAwayWindow = 2 * time.Minute

	// SessionVacantReset is how long an unbounded dedicated host holds an emptied,
	// parked session before starting a fresh one: a world nobody came back to is not
	// the one the next guest should be dropped into. Wall time on purpose: the clock
	// it is measured beside is stopped.
	SessionVacantReset = SessionAwayWindow

	// WraithTimeout is how long a departed participant's cursor waits as a Wraith
	// before the authority drops it and its bots. Game time: a paused or held
	// session ages nobody's wait.
	WraithTimeout = SessionAwayWindow

	// BotRespawn is how long a bot that went down beside a person stays down before
	// it is equipped again, long enough to be seen. Game time, in the run's ticks.
	BotRespawn = time.Second

	// PlacesKept is how many places a process keeps the keys of to come back to its
	// sessions with: a player and every bot it can hold, twice, so one joined since
	// still leaves the last session's places to return to. A dial proves at most
	// this many keys.
	PlacesKept = 2 * MaxPlayers

	// PlaceStoreInterval is how often at most a run writes its place to its store as it
	// plays, with the hosts its session's chain names and an age a page reads (web/vif.js
	// PLACE_WAITS_MS); taking or giving up a place writes at once. Wall time: a restart is.
	PlaceStoreInterval = time.Second

	// SessionRejoinWindow bounds a run redialing a session that refused it for a
	// retry: a first join, a pressed seat, a rejoin, a bot's seat, a viewer. As long
	// as its place waits. Wall time: neither run has a clock while this is measured.
	SessionRejoinWindow = SessionAwayWindow
	// SessionRedialBackoff is how long such a run waits to dial again, twice as long
	// after each refusal since and SessionRedialMost at most (network.Redial): seven
	// dials in its first minute, so one run's retries leave its address's join budget
	// to whoever else is behind it. Wall time: a link wait.
	SessionRedialBackoff = time.Second
	SessionRedialMost    = 16 * time.Second

	// SessionAnnounceMax bounds a line a session's server tells everyone in it, in
	// bytes: one status line, which nobody's terminal wraps.
	SessionAnnounceMax = 120

	// ParticipantNameMax bounds the account name a participant is shown under, in
	// bytes: the longest a site's accounts take.
	ParticipantNameMax = 32

	// NetworkJoinReadyTimeout bounds how long a coordinator waits for a mid-run
	// joiner to install the world it was sent and confirm it, a link and install
	// bound: a participant that needs longer cannot keep the playout lead, and its
	// crossings would arrive after the ticks they name.
	NetworkJoinReadyTimeout = 5 * time.Second

	// NetworkJoinPressWindow is a joiner's ready period: how long a coordinator keeps
	// the stream of a dialer that prepared, which holds no handshake and no place in
	// the session, for its player's press. A person reads the gate and presses inside
	// it, so a join is one dial; past it the candidate is dropped and a later press dials
	// again. Under the minute an edge keeps an idle stream. Wall time: a person's wait.
	NetworkJoinPressWindow = 30 * time.Second

	// NetworkSessionRequestTimeout bounds asking a site for a session, which answers
	// once the session's pod is ready rather than when the request arrives. Wall time.
	NetworkSessionRequestTimeout = 2 * time.Minute
	// NetworkSiteListTimeout bounds asking a site what scenarios it offers, and
	// SiteListFresh is how long an answer stands before the menu asks again. Wall time.
	NetworkSiteListTimeout = 10 * time.Second
	SiteListFresh          = time.Minute

	// NetworkScenarioFileTimeout bounds fetching each file of a scenario -s names by
	// its web link. Wall time.
	NetworkScenarioFileTimeout = 20 * time.Second

	// NetworkTunnelKeepInterval is how often each end of a door's control connection
	// through the router says it is there, NetworkTunnelKeepLost how long a silent one
	// is kept, and NetworkTunnelOpenTimeout how long a dial placed on a door waits for
	// its run to take the stream, the route timeout a pod gets.
	NetworkTunnelKeepInterval = 20 * time.Second
	NetworkTunnelKeepLost     = 3 * NetworkTunnelKeepInterval
	NetworkTunnelOpenTimeout  = 5 * time.Second
	// NetworkTunnelStreams is how many streams a door's control connection carries at
	// once: a full roster's links, each join waiting on its press, the router's feed.
	NetworkTunnelStreams = 2 * MaxPlayers
	// NetworkTunnelStreamWindow is what a stream's receiver holds unread, the credit
	// its sender spends: memory the router keeps for each dial it placed, so modest,
	// and a stream moves a window a round trip at most.
	NetworkTunnelStreamWindow = 64 << 10
	// NetworkTunnelChunk is the most of a stream one frame carries, so a stream
	// sending a capture holds the control connection's writer no longer than that.
	NetworkTunnelChunk = 16 << 10
	// NetworkTunnelStateInterval is how often a host's door reads its game, reporting
	// it to the router when it changed, so the site's listing follows within a poll.
	NetworkTunnelStateInterval = 2 * time.Second
	// NetworkTunnelResumeWindow is how long a router keeps a door's name and token
	// after its control connection went, for the run that held it to resume it, a
	// public routed game listed as its host away meanwhile.
	NetworkTunnelResumeWindow = SessionAwayWindow
	// NetworkTunnelEndWait bounds how long a run that ended its door waits for the
	// router to close it, its streams' last bytes sent first, and so the run's own end.
	NetworkTunnelEndWait = 3 * time.Second
	// NetworkTunnelDropGrace is how long a game its router's operator drops keeps its
	// door after its host was told why, for the host to say so to everyone in it.
	NetworkTunnelDropGrace = time.Second

	// NetworkLanPort is the UDP port a run announces its game and looks for games
	// on, the default game port's twin. NetworkLanInterval is a visible host's
	// beacon period and a looking run's probe period; NetworkLanExpiry is how long a
	// game stays listed after its last beacon, and a run keeps looking after its
	// list was last read.
	NetworkLanPort     = 7777
	NetworkLanInterval = 2 * time.Second
	NetworkLanExpiry   = 5 * time.Second

	// NetworkLanRows is the most games a looking run lists, and
	// NetworkLanRowsPerSource the most from one address.
	NetworkLanRows          = 64
	NetworkLanRowsPerSource = 8

	// NetworkLanProbeWindow, NetworkLanProbesPerSource and NetworkLanProbes bound
	// the probes a visible host answers in each window, from one address and in
	// all: 16 KB a second at most. A looking run sends one a network each interval.
	NetworkLanProbeWindow     = NetworkLanInterval
	NetworkLanProbesPerSource = 8
	NetworkLanProbes          = 64

	// NetworkLanAnswerWait is how long :lan gives the hosts on the network to answer
	// its first probe before it reports what it found.
	NetworkLanAnswerWait = time.Second

	// NetworkJoinConnectTimeout bounds a join's connect. A browser opens its socket
	// through TLS, an HTTP upgrade and the site's proxy, round trips a loaded link
	// stretches past the ConnectTimeout a session's own redials keep.
	NetworkJoinConnectTimeout = 15 * time.Second

	// NetworkJoinLagTicks is how far behind the session, in ticks, a freshly
	// installed participant may land and still be admitted. It is the default playout
	// lead: N ticks behind, a crossing stamped for Q+lead meets a session at Q+N, late
	// by N-lead. Fixed rather than the live lead, so one participant is not admitted
	// and refused a second apart.
	NetworkJoinLagTicks = NetworkBarrierDelayTicks

	// NetworkJoinCatchUpTicks bounds the ticks a joining participant may simulate to
	// reach the session's tick. The gap is the transfer and install cost, a function
	// of world size rather than session length; this ceiling is far above it, so a
	// pathological link fails the join instead of stalling inside it.
	NetworkJoinCatchUpTicks = 200

	// SnapshotCorrectionTicks is the nominal correction cadence, in ticks: 5 Hz at the
	// 50 ms tick. It is low because both instances run the same deterministic
	// simulation, so a correction repairs what an unmodeled input changed. Each peer's
	// cadence follows its link and demand within SnapshotCadenceMinTicks and
	// SnapshotCadenceMaxTicks, never past the convergence floor.
	SnapshotCorrectionTicks = 4

	// SnapshotCadenceMinTicks is the fastest a correction may be published to one
	// peer — 10 Hz — and the freshness a participant with a busy neighborhood or a
	// drifting prediction is given when its link can carry it.
	SnapshotCadenceMinTicks = 2

	// SnapshotCadenceMaxTicks is the slowest adaptation may go. It equals the
	// convergence floor deliberately: at the very bottom the schedule *is* the
	// floor — one whole authoritative world per floor window and nothing else —
	// and a cadence slower than that could not honor the floor at any keyframe
	// interval.
	SnapshotCadenceMaxTicks = SnapshotFloorKeyframeTicks

	// SnapshotCadenceQuietTicks is where a participant with nothing relevant near
	// it and a prediction the last correction did not have to move settles. It is
	// what pays for SnapshotCadenceMinTicks somewhere else on the same uplink:
	// relevance is a budget reallocation, not a free increase.
	SnapshotCadenceQuietTicks = 8

	// SnapshotUrgentDriftPercent and SnapshotUrgentRelevancePercent are where a peer
	// stops being ordinary, as percentages because a count is about the world rather
	// than the participant: drift is how far the far end's correction magnitude rises
	// above its own recent level, relevance how far its share stands above the
	// session's mean (see linkpace.Bounds).
	SnapshotUrgentDriftPercent     = 50
	SnapshotUrgentRelevancePercent = 100

	// SnapshotRelevanceRadius is how far from a participant's cursor a shared
	// entity is still that participant's business, in cells. It is a scheduling
	// hint and never a filter: a correction still carries the whole world, so a
	// wrong or stale radius costs a correction sent sooner than it was needed and
	// can never cost correctness.
	SnapshotRelevanceRadius = 24

	// SnapshotKeyframeCorrections is how many deltas the host sends between whole
	// captures at the nominal operating point: the longest a participant that missed a
	// keyframe, or just arrived, waits to apply anything (two seconds), and the loss
	// bound, since a keyframe supersedes every delta before it. Under pressure the
	// controller stretches it toward SnapshotKeyframeMaxCorrections.
	SnapshotKeyframeCorrections = 10

	// SnapshotKeyframeMinCorrections is one: every correction a whole capture.
	// That is not a degenerate case but the cheapest schedule that honors the
	// floor, and it is where a link at the very bottom of its range sits.
	SnapshotKeyframeMinCorrections = 1

	// SnapshotKeyframeMaxCorrections bounds how far the interval may stretch. Past
	// this the recovery from one lost keyframe stops being a bounded wait a player
	// would sit through, whatever the floor allows.
	SnapshotKeyframeMaxCorrections = 30

	// SnapshotFloorKeyframeTicks is the convergence floor: the most ticks a
	// participant may go without a whole authoritative world. Cadence times keyframe
	// interval never exceeds it; a link that cannot carry one world per floor window
	// is refused at admission and reported mid-session. Three seconds is 1.5 times
	// the nominal keyframe period, the room adaptation needs.
	SnapshotFloorKeyframeTicks = 60

	// SnapshotLinkUtilization is the share of measured link capacity the
	// correction cadence may spend. The rest is headroom for the crossing epochs and
	// the owner-authored syncs, which travel on the same link and are not in the
	// controller's cost model.
	SnapshotLinkUtilization = 0.75

	// SnapshotBulkQueue is how long a link's undelivered bytes may take to drain,
	// past the round trip and probe interval every backlog reading includes, before
	// no further correction chunk joins them. SnapshotBulkQueueBytes floors it, and
	// is the whole allowance while the link's rate is unmeasured.
	SnapshotBulkQueue      = 100 * time.Millisecond
	SnapshotBulkQueueBytes = 8 << 10

	// SnapshotLinkCapacityTicks is how long a constrained plan stays priced on the
	// rate its link delivered while the link held this instance's frames before that
	// rate is doubled and the link offered more: 15 s at the default tick, so the plan
	// that fits stays instead of creeping back to nominal and queueing the link within
	// the second, and a link that improved is read anew once it holds the frames again.
	SnapshotLinkCapacityTicks = 300

	// SnapshotKeyframeDrain is the longest a link may take to deliver a whole world
	// sent on schedule. A slower one meets the floor with proofs and takes a whole
	// world on request, and its operating point is reported constrained.
	SnapshotKeyframeDrain = 500 * time.Millisecond

	// SnapshotCorrectionChunkBytes is how much of a correction body one frame
	// carries mid-session. A body is released a chunk at a time as its link drains,
	// so an epoch behind it waits for a few chunks rather than for a whole world.
	SnapshotCorrectionChunkBytes = 4 << 10

	// SnapshotSectionBlobBytes is the JSON size from which a capture's store travels
	// as its own deflated blob, kept while its rows hold. The parts below it deflate
	// together each time: alone, a small part's deflate starts cold and costs a
	// quarter of its bytes; together, they cost a keyframe tens of microseconds.
	SnapshotSectionBlobBytes = 16 << 10

	// SnapshotCadenceRecoverTicks and SnapshotCadenceRecoverKeyframe bound how
	// fast the operating point may move back toward nominal. Degradation is
	// immediate — a link that has narrowed has already narrowed — and recovery is
	// stepped, so one sample taken during a quiet moment cannot restore a cadence
	// the link has not regained.
	SnapshotCadenceRecoverTicks    = 2
	SnapshotCadenceRecoverKeyframe = 2

	// NetworkProbeInterval is how often a link measures a real round trip, in wall
	// time because it measures the wire: a paused instance still has a link. Five
	// small probes a second are nothing beside the correction stream, and with the
	// estimator's 1/8 smoothing a link change is steerable in about 1.5 seconds.
	NetworkProbeInterval = 200 * time.Millisecond

	// NetworkProbeLostAfter is how long a link may go without any echo before its
	// probes count as lost. A stream loses nothing, so this is a link that stopped.
	NetworkProbeLostAfter = time.Second

	// NetworkLinkDeadAfter is how long a session stream may go without a frame before it is
	// closed as lost. The far end answers each probe on receipt, off its tick, so a live
	// link is never this quiet, a paused or stalled run's included, but a dropped network's
	// or a sleeping machine's is. A guest gives its authority's epochs, and its relay's own
	// tick, as long over a link that answers (Authority.watchStall), unless it stands.
	NetworkLinkDeadAfter = 5 * time.Second

	// SnapshotFloorGraceTicks is how far past the floor a receiver waits before
	// calling its own condition unrecoverable: the floor bounds publication, and a
	// receiver also pays the transfer and the install. One nominal keyframe period is
	// the smallest margin that cannot fire on a healthy link.
	SnapshotFloorGraceTicks = SnapshotCorrectionTicks * SnapshotKeyframeCorrections

	// SnapshotCorrectionQueue bounds the corrections one instance may hold
	// un-applied. A correction supersedes every earlier one, so the queue is
	// small on purpose and drops the *oldest* when it overflows: falling behind
	// should cost freshness, never the newest authority.
	SnapshotCorrectionQueue = 4

	// SnapshotTickMax is the last tick a capture may describe. The clock an install sets
	// from it stands 217 years past its epoch at the longest tick, inside the 262 an
	// instant's nanoseconds hold, and no sum on a tick wraps.
	SnapshotTickMax = 1 << 36

	// === Hash-guided selective correction ===

	// SnapshotManifestPageRows is how many rows a manifest page holds at the nominal
	// partition. A page is the unit of proof and repair: larger pages compare more
	// cheaply and repair more coarsely. Thirty-two keeps one diverged entity from
	// dragging a hundred unrelated ones onto the wire, and a healthy page list short.
	SnapshotManifestPageRows = 32

	// SnapshotManifestMaxPages bounds a section's page count whatever its row
	// count. It is what keeps the page vector in a request bounded by the protocol
	// rather than by the world: at MaxPlayers-scale worlds a section is at most
	// this many hashes, so the descent from a section to its pages costs a fixed
	// amount of wire however large the store grows.
	SnapshotManifestMaxPages = 64

	// SnapshotStoreMaxRows bounds the entities one store of a capture may name at all the
	// grid holds, since a wall that blocks nothing stacks in its cell. A store a run could
	// fill reaches the capture's plain ceiling first, which its encoder says.
	SnapshotStoreMaxRows = MaxEntitiesPerCell * MaxMapCells

	// SnapshotManifestRetention is how many recent captures and manifests a host
	// keeps so it can answer a request naming an earlier one. A peer's indexes are
	// spaced so its descent, two round trips, stays inside them; a request naming a
	// tick let go was overtaken by a later index and is not answered.
	SnapshotManifestRetention = 4

	// SnapshotManifestSilenceCorrections is how many manifests, beyond those its
	// round trip and backlog hold in flight, a peer may leave unanswered before it is
	// sent whole bodies beside them. Silence means an answer that cannot get back, or a
	// guest too far past its host to install one (SnapshotProjectTicks), and neither is
	// repaired selectively until it answers again.
	SnapshotManifestSilenceCorrections = 3

	// SnapshotProjectTicks is how far behind its receiver's clock a capture may be and
	// still be projected to it: one convergence floor, and the ticks a crossing may land
	// late past it. One further behind is refused, and what retention keeps feeds the rest.
	SnapshotProjectTicks = SnapshotFloorKeyframeTicks + NetworkCommitLateTicks

	// SnapshotReplayTicks, SnapshotReplayRecords and SnapshotReplayBytes bound what an
	// instance retains of one source's crossings for replay after a correction: the longest
	// projection's ticks and those its first may have been committed late by, a participant
	// acting far faster than the cadence, and a pathological payload. With one of its own
	// dropped it replays none, a partial replay being a guess; the others' go as they reach.
	SnapshotReplayTicks   = SnapshotProjectTicks + NetworkCommitLateTicks
	SnapshotReplayRecords = 512
	SnapshotReplayBytes   = 256 << 10

	// PredictionLedgerMax bounds the shared derivations a guest holds waiting for an
	// authoritative world to prove them. Unlike the replay suffix it overflows by
	// releasing the oldest unproved: paying a reward a cadence early beats losing it,
	// and a guest that fills this inside one convergence floor has a correction
	// problem the ledger cannot fix.
	PredictionLedgerMax = 1024

	// NetworkSuccessionWindow is one turn of a succession on the wall clock, since
	// the session stands frozen through it: a survivor redials its lost host for one, the
	// k-th candidate past the first hosts k of them after the loss, and a host resumes
	// its group within one. Each candidate on a list takes a term of its own, so turns
	// that overlap on skewed clocks never put two of them on one term.
	NetworkSuccessionWindow = 5 * time.Second

	// NetworkFollowWindow is how long one behind a relay waits on it once their host has
	// gone: a person nobody's turn follows, in a session pinned to that host or with no
	// candidate, before it forks alone, time for a redial the door refuses and the fork
	// after it, which a relay redialing a silent host outlasts; and a survivor standing
	// since a record, before it closes the relay's link.
	NetworkFollowWindow = 2 * NetworkSuccessionWindow

	// NetworkSuccessionTicks is how long a host that took the term plays on before
	// the participants its group does not hold depart as Wraiths: one convergence
	// floor.
	NetworkSuccessionTicks = SnapshotFloorKeyframeTicks

	// NetworkSilenceWindow is how long an authority goes with no news of a person it
	// holds no link to before it crosses that person's departure, in wall time over
	// the ticks it played: three succession windows, so one cut off redials its relay
	// for one and dials every candidate through two more, and a returning key's dial,
	// which retries for SessionRejoinWindow, outlasts it.
	NetworkSilenceWindow = 3 * NetworkSuccessionWindow

	// NetworkRejoinPassInterval paces a survivor's walk down the succession list and
	// its redial of the host it lost. A pass tries every candidate whose turn began
	// once; this is the pause before the next, so a successor or a host that is
	// merely slow is retried without the walk becoming a spin.
	NetworkRejoinPassInterval = time.Second

	// NetworkHostDialAttempts bounds a participant's dials of the authority it follows
	// through another participant's link, for a link of its own. Each waits twice as
	// long as the last from NetworkRejoinPassInterval, so a host the chain names at an
	// address unreachable from here is tried for about half a minute and then
	// followed as it was, rather than dialed for the rest of the session.
	NetworkHostDialAttempts = 5

	// NetworkMigrationBadgeTicks is how long the status bar shows MIGRATING after
	// a handoff is adopted. The badge marks a transition rather than a state, so
	// it is measured in ticks a person can read rather than held until something
	// clears it.
	NetworkMigrationBadgeTicks = 40

	// NetworkApplyWindowTicks is the furthest ahead of this instance's own tick an
	// arriving artifact may name and still be scheduled, since nothing retires a tick
	// this run never reaches. It clears the largest legitimate gap, a fresh join's
	// (NetworkJoinCatchUpTicks), plus a convergence floor for a peer running ahead.
	NetworkApplyWindowTicks = NetworkJoinCatchUpTicks + SnapshotFloorKeyframeTicks

	// NetworkScheduledMax and NetworkScheduledBytes bound the artifacts one instance
	// holds waiting for their apply tick: the count against many small artifacts, the
	// bytes against one pathological payload. Both sit far above any legitimate
	// production rate, so an overflow is a sender not playing the game, and is counted.
	NetworkScheduledMax   = 4096
	NetworkScheduledBytes = 4 << 20

	// NetworkScheduledPerSource is one participant's share of the schedule's count, as an
	// equal part of its bytes is, so a flooding peer fills its own rather than everyone's.
	NetworkScheduledPerSource = NetworkScheduledMax / MaxPlayers

	// NetworkStatesPerSlot bounds the owner syncs one slot may have waiting for their
	// tick: as many as an owner sends in the window one may wait inside, so a guest
	// catching up holds every one and an owner that sends more fills its own share.
	NetworkStatesPerSlot = NetworkApplyWindowTicks/NetworkSyncTicks + 1

	// NetworkScheduledPerTick is one participant's share of one tick: the crossings
	// it stamps for it, the authority commits to it and an instance behind applies
	// in it, the rest taking the ticks after. Every share landing at once is a
	// quarter of the event queue, which leaves the rest to the tick's own events
	// and to what the crossings' handlers push.
	NetworkScheduledPerTick = EventQueueSize / (4 * MaxPlayers)

	// NetworkAdmitWindow, NetworkAdmitBurst and NetworkAdmitTracked bound how often one
	// dialing address is admitted, a join costing the session a whole world, and apart
	// from its joins links a peer. One NAT is one key, so the burst covers a household,
	// four players each joining, coming back and spectating, beside one run's redials.
	// Tracked bounds the limiter itself.
	NetworkAdmitWindow  = time.Minute
	NetworkAdmitBurst   = 20
	NetworkAdmitTracked = 1024

	// AuthNonceBytes is the randomness in a door's admission nonce: past guessing for
	// the seconds a dial's proof is good. TicketLifetime is one dial's worth, spent at
	// its door, and SpentTicketsKept bounds the ids a door remembers for that long.
	AuthNonceBytes   = 16
	TicketLifetime   = time.Minute
	SpentTicketsKept = 4096

	// PassLifetime caps a session pass, which a redial renews past half of; a session
	// shorter than it caps it sooner. AuthClockLeeway is the skew a token's window
	// allows either way, so a phone's clock a half-minute off is still admitted.
	PassLifetime    = 24 * time.Hour
	AuthClockLeeway = 30 * time.Second

	// KeepOutKept bounds the keys and accounts a session keeps out, the oldest drop
	// giving way: a list every offer and handoff record carries whole.
	KeepOutKept = 256

	// DoorArgonMemory (KiB), DoorArgonTime and DoorArgonThreads are the Argon2id cost
	// a passphrase door's credential is derived at, and the least a dial accepts in
	// a challenge: 64 MiB three times over, on one lane, since a page and a phone run
	// one and the work is the same. A dial pays it once a join: a pass spares it, or the
	// keys that join derived (DoorKeysKept).
	DoorArgonMemory  = 64 * 1024
	DoorArgonTime    = 3
	DoorArgonThreads = 1

	// DoorKeysKept is how many salts a run keeps what its passphrase derived at, the one
	// longest unused giving way, so a redial derives nothing: the doors of one session
	// serve one, and another is a session opened anew under the phrase, as a scenario
	// change opens it.
	DoorKeysKept = 4

	// SiteArgonMemory (KiB), SiteArgonTime and SiteArgonThreads are an account's
	// Argon2id cost and the least a sign-in accepts: auth's defaults, named so a
	// release that raises them changes no record and no dial's floor unseen.
	SiteArgonMemory  = 64 * 1024
	SiteArgonTime    = 3
	SiteArgonThreads = 4

	// NetworkStreamLevel is the deflate level each link's stream runs at. Levels 1-6
	// drop their history on any flushed block under 128 bytes, which is most bursts;
	// 7 is the cheapest that keeps it, a third of level 1's bytes on recorded traffic.
	NetworkStreamLevel = 7

	// NetworkWriteLinger is how long a link's writer waits after the first frame of
	// a burst for the rest of it, so one tick's frames leave in one write.
	NetworkWriteLinger = 2 * time.Millisecond

	// NetworkEpochWindow is how far behind a source's newest epoch a late one may
	// still be admitted. A mesh delivers by several paths at once, so epochs from one
	// source arrive out of order and a high-water mark alone would discard epochs the
	// receiver never applied. At 20 ticks/s this is just over three seconds — far
	// beyond any path an artifact can take and still meet its apply tick.
	NetworkEpochWindow = 64

	// NetworkSequenceWindow is how far behind a source's newest crossing sequence
	// a receiver still recognizes one it took, and how far behind its newest epoch
	// returned committed a producer still knows one was. A handoff resends the
	// retained suffix, whose records this covers at any input rate.
	NetworkSequenceWindow = 512
)

// A viewer's feed: the one stream a host copies to its audience, which each viewer
// runs its own world from, a little behind.
const (
	// FeedRecordTicks is how many ticks the feed gathers into one record: fewer
	// records deflate better and a viewer stands that much further behind its host.
	FeedRecordTicks = 10

	// FeedSlackTicks is how many closed ticks a viewer keeps in hand as the next
	// record lands: how late a record may come before the viewer waits on it.
	FeedSlackTicks = 4

	// FeedPaceWindow is how many of a viewer's ticks one pace decision reads: past
	// two records, so the least it had in hand is read where a record was due.
	FeedPaceWindow = 2*FeedRecordTicks + FeedSlackTicks

	// FeedPaceGainPermille and FeedPacePermilleMax trim a viewer's tick interval per
	// tick in hand past its slack, and bound it: one that fell behind runs up to
	// twice as fast until it is back, and one too close a tenth slower.
	FeedPaceGainPermille = 25
	FeedPacePermilleMax  = 500

	// FeedSyncTicks is how often a feed carries a starting point, a whole world: what
	// a newcomer begins from and catches up past, and what repairs a viewer whose
	// world drifted. Every viewer is sent each one, so a shorter period costs bytes.
	FeedSyncTicks = 600

	// FeedAudience is how many viewers a host's own feed takes when nothing says, and
	// FeedAudienceMax the most it may be told to: each is a stream it writes itself.
	FeedAudience    = 8
	FeedAudienceMax = 1024

	// FeedPlayerQuantum is how many steps a player frame cuts one unit of a float
	// into, a cell, a second or a share: a spectator holds each within half a step
	// of its player's, and a finer step costs the feed bytes nobody sees.
	FeedPlayerQuantum = 256

	// FeedPlayerStaleTicks is how many of its ticks a viewer shows a player domain
	// its feed has sent no frame of: the run that played it left, or shows it no more.
	FeedPlayerStaleTicks = 2 * FeedRecordTicks

	// FeedPlayerHeld is the most rows and leaves a viewer holds of one player domain:
	// what the largest record could carry whole at a byte each, so a domain grown past
	// it is one its host could not send the next viewer either.
	FeedPlayerHeld = 1 << 20

	// FeedPlayerFrameBytes is what the changed rows of one tick's player frame may
	// weigh before its larger stores take turns: a calm tick's fit whole, and in a
	// storm of particles the few rows of a shot or a drain never wait behind them.
	FeedPlayerFrameBytes = 512
)

// The spectate domains, what a host shows the spectators of a session it authors
// (-spectate-domain, [play] spectate_domain): the shared world alone, or with it the
// player domain of each cursor the host's own process plays, its bots' among them.
const (
	SpectateDomainShared = "shared"
	SpectateDomainPlayer = "player"
)

// SpectateDomains are the domains' words, the shared one first.
var SpectateDomains = [...]string{SpectateDomainShared, SpectateDomainPlayer}

// A feed's wall cadences [wall]
const (
	// FeedPollInterval is how often a watched host looks at its feed: for a starting
	// point come due, and for ticks a stopped clock closed and left unsent.
	FeedPollInterval = 250 * time.Millisecond

	// FeedHeadTimeout is how long a viewer waits for its first starting point.
	FeedHeadTimeout = 20 * time.Second
)

// A dedicated host's cadences [wall]
const (
	// ServeReportInterval is how often a server logs what it is holding; a log
	// line, since nothing there draws a status bar
	ServeReportInterval = 30 * time.Second

	// LifecycleInterval is how often a run folds its roster into the lifetime
	// policy: its bounds are tens of seconds, and the roster changes on a
	// connection rather than a tick
	LifecycleInterval = time.Second
)
