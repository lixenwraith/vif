package session

import "time"

// What a program running sessions on this layer may count by too: it holds its own to
// these as it compiles.
const (
	// MaxPlayers is the most cursors a session holds. Its identities are one more, a
	// coordinator that drives none.
	MaxPlayers = 16

	// NoSlot is the roster slot of a peer that drives no cursor. A dedicated host is one: it
	// holds an identity and a roster entry, and is not a participant. It is outside the slot
	// range by construction, so no test of a slot needs a special case.
	NoSlot uint8 = 0xFF

	// AwayWindow is how long a place, a run or a name waits for whoever is away: two minutes
	// cover a reload or a reconnect.
	AwayWindow = 2 * time.Minute

	// ScheduledMax bounds the artifacts one instance holds waiting for their apply tick, and
	// so each list of them a feed's starting point carries.
	ScheduledMax = 4096

	// FeedRecordTicks is how many ticks the feed gathers into one record: fewer records
	// deflate better and a viewer stands that much further behind its host.
	FeedRecordTicks = 10
)

const (
	// PlacesKept is how many places a process keeps the keys of to come back to its sessions
	// with: a player and every bot it can hold, twice, so one joined since still leaves the
	// last session's places to return to. A dial proves at most this many keys.
	PlacesKept = 2 * MaxPlayers

	// RedialBackoff is how long a run redialing a session that refused it for a retry waits
	// to dial again, twice as long after each refusal since and redialMost at most (Redial):
	// seven dials in its first minute, so one run's retries leave its address's join budget
	// to whoever else is behind it. Wall time: a link wait.
	RedialBackoff = time.Second
	redialMost    = 16 * time.Second

	// AnnounceMax bounds a line a session's server tells everyone in it, in bytes: one status
	// line, which nobody's terminal wraps.
	AnnounceMax = 120

	// JoinPressWindow is a joiner's ready period: how long a coordinator keeps the stream of
	// a dialer that prepared, which holds no handshake and no place in the session, for its
	// player's press. A person reads the gate and presses inside it, so a join is one dial;
	// past it the candidate is dropped and a later press dials again. Under the minute an
	// edge keeps an idle stream. Wall time: a person's wait.
	JoinPressWindow = 30 * time.Second

	// JoinConnectTimeout bounds a join's connect. A browser opens its socket through TLS, an
	// HTTP upgrade and the site's proxy, round trips a loaded link stretches past the
	// ConnectTimeout a session's own redials keep.
	JoinConnectTimeout = 15 * time.Second

	// tunnelKeepInterval is how often each end of a door's control connection through the
	// router says it is there, tunnelKeepLost how long a silent one is kept, and
	// TunnelOpenTimeout how long a dial placed on a door waits for its run to take the
	// stream, the route timeout a pod gets.
	tunnelKeepInterval = 20 * time.Second
	tunnelKeepLost     = 3 * tunnelKeepInterval
	TunnelOpenTimeout  = 5 * time.Second
	// tunnelStreams is how many streams a door's control connection carries at once: a full
	// roster's links, each join waiting on its press, the router's feed.
	tunnelStreams = 2 * MaxPlayers
	// TunnelStreamWindow is what a stream's receiver holds unread, the credit its sender
	// spends: memory the router keeps for each dial it placed, so modest, and a stream moves
	// a window a round trip at most.
	TunnelStreamWindow = 64 << 10
	// tunnelChunk is the most of a stream one frame carries, so a stream sending a capture
	// holds the control connection's writer no longer than that.
	tunnelChunk = 16 << 10
	// tunnelStateInterval is how often a host's door reads its game, reporting it to the
	// router when it changed, so the site's listing follows within a poll.
	tunnelStateInterval = 2 * time.Second
	// tunnelResumeWindow is how long a router keeps a door's name and token after its control
	// connection went, for the run that held it to resume it, a public routed game listed as
	// its host away meanwhile.
	tunnelResumeWindow = AwayWindow
	// TunnelEndWait bounds how long a run that ended its door waits for the router to close
	// it, its streams' last bytes sent first, and so the run's own end.
	TunnelEndWait = 3 * time.Second
	// tunnelDropGrace is how long a game its router's operator drops keeps its door after its
	// host was told why, for the host to say so to everyone in it.
	tunnelDropGrace = time.Second

	// lanPort is the UDP port a run announces its game and looks for games on, the default
	// game port's twin. lanInterval is a visible host's beacon period and a looking run's
	// probe period; lanExpiry is how long a game stays listed after its last beacon, and a
	// run keeps looking after its list was last read.
	lanPort     = 7777
	lanInterval = 2 * time.Second
	lanExpiry   = 5 * time.Second

	// lanRows is the most games a looking run lists, and lanRowsPerSource the most from one
	// address.
	lanRows          = 64
	lanRowsPerSource = 8

	// lanProbeWindow, lanProbesPerSource and lanProbes bound the probes a visible host
	// answers in each window, from one address and in all: 16 KB a second at most. A looking
	// run sends one a network each interval.
	lanProbeWindow     = lanInterval
	lanProbesPerSource = 8
	lanProbes          = 64

	// ProbeInterval is how often a link measures a real round trip, in wall time because it
	// measures the wire: a paused instance still has a link. Five small probes a second are
	// nothing beside the correction stream, and with the estimator's 1/8 smoothing a link
	// change is steerable in about 1.5 seconds.
	ProbeInterval = 200 * time.Millisecond

	// ProbeLostAfter is how long a link may go without any echo before its probes count as
	// lost. A stream loses nothing, so this is a link that stopped.
	ProbeLostAfter = time.Second

	// LinkDeadAfter is how long a session stream may go without a frame before it is closed
	// as lost. The far end answers each probe on receipt, off its tick, so a live link is
	// never this quiet, a paused or stalled run's included, but a dropped network's or a
	// sleeping machine's is. A guest gives its authority's epochs, and its relay's own tick,
	// as long over a link that answers (Authority.watchStall), unless it stands.
	LinkDeadAfter = 5 * time.Second

	// streamLevel is the deflate level each link's stream runs at. Levels 1-6 drop their
	// history on any flushed block under 128 bytes, which is most bursts; 7 is the cheapest
	// that keeps it, a third of level 1's bytes on recorded traffic.
	streamLevel = 7

	// writeLinger is how long a link's writer waits after the first frame of a burst for the
	// rest of it, so one tick's frames leave in one write.
	writeLinger = 2 * time.Millisecond

	// meshTick is the tick the in-process mesh's clock counts in, which tests alone run.
	meshTick = 50 * time.Millisecond

	// AdmitWindow, AdmitBurst and AdmitTracked bound how often one dialing address is
	// admitted, a join costing the session a whole world, and apart from its joins links a
	// peer. One NAT is one key, so the burst covers a household, four players each joining,
	// coming back and spectating, beside one run's redials. Tracked bounds the limiter
	// itself.
	AdmitWindow  = time.Minute
	AdmitBurst   = 20
	AdmitTracked = 1024

	// authNonceBytes is the randomness in a door's admission nonce: past guessing for the
	// seconds a dial's proof is good. ticketLifetime is one dial's worth, spent at its door,
	// and spentTicketsKept bounds the ids a door remembers for that long.
	authNonceBytes   = 16
	ticketLifetime   = time.Minute
	spentTicketsKept = 4096

	// passLifetime caps a session pass, which a redial renews past half of; a session shorter
	// than it caps it sooner. authClockLeeway is the skew a token's window allows either way,
	// so a phone's clock a half-minute off is still admitted.
	passLifetime    = 24 * time.Hour
	authClockLeeway = 30 * time.Second

	// KeepOutKept bounds the keys and accounts a session keeps out, the oldest drop giving
	// way: a list every offer and handoff record carries whole.
	KeepOutKept = 256

	// DoorArgonMemory (KiB), DoorArgonTime and DoorArgonThreads are the Argon2id cost a
	// passphrase door's credential is derived at, and the least a dial accepts in a
	// challenge: 64 MiB three times over, on one lane, since a page and a phone run one and
	// the work is the same. A dial pays it once a join: a pass spares it, or the keys that
	// join derived (doorKeysKept).
	DoorArgonMemory  = 64 * 1024
	DoorArgonTime    = 3
	DoorArgonThreads = 1

	// doorKeysKept is how many salts a run keeps what its passphrase derived at, the one
	// longest unused giving way, so a redial derives nothing: the doors of one session serve
	// one, and another is a session opened anew under the phrase, as a scenario change opens
	// it.
	doorKeysKept = 4
)
