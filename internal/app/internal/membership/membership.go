// Package membership keeps a run's place in its session: it hosts, joins or only
// watches, holds the lobby and start gates, admits, relays and feeds an audience,
// keeps the roster, the keys a player comes back under and the Wraiths of whoever
// is away, seats the run's bots, finds games nearby, and answers the half of
// converge.Instance the authority protocol moves, reading the run through Run.
package membership

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/app/internal/corrector"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/service"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Membership is the run's place in its session: hosting and joining, the roster and
// the offer, the seats it holds, the keys it comes back with, the relay desk and
// the authority it follows or holds. It is the half of converge.Instance the
// protocol moves. It holds the session half of the run's Config (cfg) and of its
// wiring (wiring), and reads the rest of the run through Run alone.
type Membership struct {
	run Run

	world      *engine.World
	ctx        *engine.GameContext
	cfg        *config.Membership
	wiring     *Wiring
	log        *vlog.Log
	scheduler  *engine.Scheduler // wired when the run builds its own, after the world
	scenario   *resource.Scenario
	glue       *corrector.Corrector
	life       *lifecycle.Controller
	networkSvc *service.NetworkService

	// The three halves of the authority protocol, built together because they hold
	// references to each other: corrections is what this instance publishes and
	// installs, authority whether it is allowed to, and reach the links a
	// succession needs. See internal/converge.
	corrections *converge.Corrections
	authority   *converge.Authority
	reach       *converge.Reach

	dismissed  atomic.Bool // this run was dismissed from its session; the next one is what replaces it
	shed       atomic.Bool // the dismissal was its host keeping its tick
	wasDropped atomic.Bool // the dismissal was the host's drop, which keeps this run's key out
	dialing    atomic.Bool // a :join is being dialed while this run plays on
	leaving    atomic.Bool // a :leave or a fork is waiting for Loop, or being served by it

	pendingJoin *network.PendingJoin
	proving     *proving // what the pending join's dial holds to prove, until its seat
	// landingHeld and landingStart are the hold the world a join installs lands in,
	// set around that install for the journal to record with it (LandingHold).
	landingHeld, landingStart bool
	sessionMu                 sync.Mutex
	sessionOffer              network.SessionOffer
	joinCame                  string // where the dial's scenario came from (JoinScenario.Came)

	// sessionRoster is the lobby the coordinator has admitted so far. It grows one
	// entry per accepted connection and closes into the offer the start gate sends.
	sessionRoster []network.RosterEntry

	// botGraphs is what Control.BotGraphs last read, at botGraphsAt, under the world lock
	botGraphs   []engine.BotGraph
	botGraphsAt time.Time

	// awayOrder is who of the roster is away, in the order they left: a full session
	// of more than one place gives a newcomer the place of the first (yieldsPlaces).
	// yielding is that one while its dismissal is on its way, and dismissWraith hands
	// it to the authority's next tick.
	awayOrder     []link.PeerID
	yielding      link.PeerID
	dismissWraith atomic.Uint32
	// dropping is each place its player gave up to come in as a new one
	// (network.SeatChoice.Drop), handed to the authority's ticks one at a time.
	dropping []link.PeerID

	// returning is each place a dial took back with its key until its arrival
	// crosses, the entry as it waited, for a join that fails to give back; no wait
	// runs out on its Wraith meanwhile.
	returning map[link.PeerID]returnPlace

	// places is what this process comes back to its sessions with, and place the one
	// this run is in its session under: nil before it is in one, and once it has left.
	// lent is that place while a redial of the lost host has it to prove (redial): the
	// run is still its participant, and signs as it.
	// placeGone is the host whose session holds that place no more (turnDown, turnedAway).
	places    *PlaceKeeper
	place     atomic.Pointer[place]
	lent      atomic.Pointer[place]
	placeGone atomic.Uint32

	// relayNonces are the challenges this coordinator issued to its relays' doors,
	// each good for one dial's proofs, and relayed the joins it gave a place to and
	// whose arrival is still to cross, by participant; both guarded by sessionMu.
	relayNonces map[string]relayNonce
	relayed     map[link.PeerID]*relayedJoin

	// passSeats is the key the last new place a pass gave went under, by the key that
	// pass names, for the places the roster still holds; guarded by sessionMu. It is this
	// run's alone: a successor knows a pass's holder by the place its own key holds.
	passSeats map[string]string

	// keepOut is the keys and accounts the session keeps out, oldest first and
	// parameter.KeepOutKept at most: the offer's or the record's, then each drop of
	// the host's as its departure applies here, so every door holds the same list.
	// keptOutSlots is the slot each key this run saw dropped held, for the refusal.
	keepOut      []string
	keptOutSlots map[string]uint8

	// door is the credential this run's doors take a passphrase against: its session's
	// verifier's, or its own phrase's, derived before a :host's first door opens (openGated)
	// or for the first dial (passphraseDoor); nil opens an ungated run's. tickets is the
	// gate a fleet pod's doors take the site's tickets at; nil takes none.
	door    *network.PassphraseDoor
	tickets *network.TicketGate

	// keepsGate says the session's gate is what sessionOffer names, whatever phrase this run
	// holds: one it joined, or one a scenario change has it reopen. A session it opened or
	// keeps as a fork takes the run's own phrase. sessionMu guards it.
	keepsGate bool

	// offered is the credential whose verifier each participant's last offer carried, nil
	// for none: what a -relay door of its asks, whatever :host set since (passAloneLocked).
	// One offered by the host before this run holds none here. sessionMu guards it.
	offered map[link.PeerID]*network.PassphraseDoor

	// deriving is held over the KDF of door's credential, so dials at once run it once.
	// It is taken before sessionMu, and by no holder of either lock.
	deriving sync.Mutex

	// midRunPort is the socket a solo run opened for itself, with :host or with no
	// listener for its bots. A run started with -host takes its endpoint from
	// NetworkService instead, which the hub owns and closes; this one is owned here
	// because nothing else knows it exists.
	midRunPort *link.SocketPort

	// opening is the doors a :host bound that wait for their passphrase's credential, nil
	// for none. The world lock and sessionMu both guard a write, either one a read.
	opening *doorOpening

	// phraseUntold says :host set the phrase and its player is yet to be shown it, which
	// the doors' opening does. The world lock guards it.
	phraseUntold bool

	// lateJoins arms the mid-run gate on a host whose startup lobby has closed. It
	// is a flag rather than a late assignment because the accept goroutine reads
	// the hook: the gate exists from construction and answers nothing until the
	// lobby's own gate is done, which is what keeps the two from racing.
	lateJoins atomic.Bool

	// lobbyClosing refuses dials for the window between the startup lobby reading
	// its roster and lateJoins arming. Neither gate can serve a dial there — the
	// lobby's offers are already out, and the mid-run gate waits on a capture a
	// clock that has not started never produces — so the honest answer is a
	// refusal the dialer can retry rather than an identity and a silent wait.
	lobbyClosing atomic.Bool

	// midRunGate serializes the mid-run admission. The handshakes that reach it run
	// concurrently, but the gate they call reads a whole world and then waits on a
	// session-cumulative ready count, so two of them at once cannot tell whose
	// joiner confirmed.
	midRunGate sync.Mutex

	// deflated is the scenario as this run's doors serve it, made for the first joiner
	// that asks and kept for the run, whose scenario never changes (scenarioBody).
	deflated struct {
		once sync.Once
		body []byte
		err  error
	}

	// firstPerson is the geometry the first person to join reported, and personJoined
	// whether one has, both guarded by sessionMu. A dedicated host with no -size takes
	// its map from that report, the only real terminal the session ever sees: a seat
	// and a bot's own run report a holder's screen or a bot's default, and size nothing.
	firstPerson  network.JoinerReport
	personJoined bool

	// admissions bounds how often one dialing host may be admitted. It is built
	// with the run (Open) rather than with the session because a run can open one
	// later with :host, and a budget that started when hosting did would be a
	// budget reset by whatever closed the last session.
	admissions *network.AdmissionLimiter

	hostResumed bool // a held guest's drain admitted the host's resume; world lock

	// seats are the bots this run holds. seatsMu is taken under the world lock and
	// never takes it.
	seatsMu    sync.Mutex
	seats      []*seat
	dropped    []uint32 // seats told to leave, until their links close
	seatSerial uint64

	relay relayDesk
	// tunnelMu guards the -relay door and the routed game's, and nests with sessionMu in
	// neither order.
	tunnelMu   sync.Mutex
	tunnelStop context.CancelFunc  // ends a -relay door published through a router (publishDoor)
	relayBound string              // where the run bound one itself (serveRelay)
	returnDoor *leftSession        // the session a fork left, whose people its -relay door alone takes back (keptLocked)
	game       *network.DoorTunnel // the host's own routed door (publishGameLocked), which gameStop ends
	gameStop   context.CancelFunc
	doorKept   string         // the name of game's document (keepDoor)
	doors      sync.WaitGroup // the tunnels of either door still running (AwaitDoors)

	// joinedThrough is the relay this run joined the session through, whose door it
	// redials: zero on a dial to the authority, and once that relay left for good.
	joinedThrough link.PeerID

	// audience is who watches the session this run hosts, opened by its first
	// viewer and written under sessionMu, which guards unwatched, what its doors
	// refuse a watching dial with once the run is over. feedOver is a viewer's own
	// feed, ended.
	audience  atomic.Pointer[audience]
	unwatched error
	feedOver  atomic.Bool

	// shown is this run's player domain as the audience it is shown to holds it, and
	// showings what a viewer's feed carries of its session's, by slot, showed the one
	// its world holds (watch.go). All three are the world lock's.
	shown    shownDomain
	showings [parameter.MaxPlayers]*showing
	showed   *showing

	// nearby announces the session this run hosts to the local network and lists the
	// ones found there (openNearby); nil in a build with no socket.
	nearby *link.Discovery

	// sites keeps what each site offers a requested session to play, as asked
	sites siteLists
}

// Run is what the membership reads of the run beyond its world and its session
// half: its mode, script, geometry and files, where it stands and its pace, its
// lobby, the journal and identity it writes a session into, the base a join builds
// on, a dedicated host's vacancy, the run replacing it, and its seats' screen and runs.
type Run interface {
	Mode() config.Mode
	Scripted() bool
	GeometryDefaulted() bool
	NamedSize() (width, height int)
	Resources() resource.Options
	JoinBase() JoinBase
	Position() event.Stamp
	Settle()
	Resize(width, height int)
	ShowStartupStatus(message string)
	ShowJoinStatus(message string)
	LobbyEvents() <-chan terminal.Event
	LobbyEventCancels(ev terminal.Event) bool
	BuildAnchor() event.JournalAnchor
	SessionAnchorFields(an event.JournalAnchor) []corrector.AnchorField
	JournalLostLocked(j *event.Journal, err error)
	ResumeVacant()
	ReplaceWith(ask *RestartAsk) bool
	Replacing() bool
	SeatScreenLocked() (width, height int)
	PlaySeat(p SeatPlay, seated func(run *Membership, d *bot.Driver) (slot int)) (finished bool, err error)
}

// RestartAsk is what the membership asks the run that replaces this one to be
// (Run.ReplaceWith), which the run's own request carries.
type RestartAsk struct {
	Notice string
	// Scenario replaces -s. Empty keeps the command line's, which is what a guest
	// rebuilding into a session that is about to re-offer it one wants.
	Scenario string

	// Host is the address to open hosting on once the next run's clock is running.
	// A coordinator changing scenario does not go back into a startup lobby: its
	// guests are already redialing, and the mid-run gate is the door they arrive
	// at. Migrate is the policy the session held, NoCheats its refusal of cheats
	// and Door the verifier its doors took, which the door reopens under. KeepsGate says
	// Door, or none, is that session's gate, whatever phrase the run holds.
	Host      string
	Migrate   bool
	NoCheats  bool
	Door      *network.DoorVerifier
	KeepsGate bool

	// Routed is the name the door of the routed game this run hosts held, and Listing
	// how the game was listed, so the door Host reopens resumes the name and the link
	// the game was shared by holds.
	Routed  network.DoorName
	Listing string

	// Rejoin says the next run follows this session rather than leads it, Join where
	// to dial now that succession moved the door, and Dialed a viewer's redial, taken.
	// Join alone is a :join target that Dialed holds admitted; Dialed alone is this
	// run's own door, redialed once its host went. With none the next run is solo,
	// which is what an authority with an empty roster has become.
	Rejoin bool
	Join   string
	Dialed *JoinDial

	// Unasked says Dialed came back into its relay's own session, whose door asks nobody
	// a passphrase (returnAcceptor), so no dial of the next run's has it prove one.
	Unasked bool

	// DoorPin is the pin of Join's door, where a site made its session, and
	// JoinPhrase the passphrase given for it, which the next run's dials of that
	// session read too, with the keys Dialed derived of it.
	DoorPin    link.DoorPin
	JoinPhrase string
	JoinKeys   *auth.KeyCache

	// Press says the next run's player started its join, so its seat waits for
	// their press.
	Press bool

	// Watch says Join names a session the next run only watches, looking from the
	// slot Follow names first, as a viewer's Rejoin does.
	Watch  bool
	Follow uint8
}

// JoinBase is the run's Config and wiring as a join dialed from it builds on, copied
// where the dial starts so the dial reads nothing of the run's own: a session half is
// checked against it (ValidateWith) and a session's scenario prepared on it (Prepare),
// which records what it resolved through log, the handle of the run that dials.
type JoinBase interface {
	ValidateWith(s config.Membership) error
	Prepare(s config.Membership, pending *network.PendingJoin, preview network.SessionOffer, log *vlog.Log) (resource.Options, JoinScenario, error)
}

// Wiring is the session half of a run's wiring, which the membership holds
// beside Membership: the seat a bot's run is, the places the process comes back
// with, the ceiling of a session it joined, the doors Run bound for it, and the
// press its join waits for.
type Wiring struct {
	// Holder is the participant whose bot this run is, zero for any other run. Bot
	// says a bot plays this run's own cursor: a seat's, or a graph's own run's.
	Holder link.PeerID
	Bot    bool
	Relay  func() (net.Conn, error) // a bot's stream to its holder; see seatLink

	// Places is the process's place keeper, which every run Run builds and every seat
	// they hold shares; Normalize gives a run built another way one of its own.
	Places *PlaceKeeper

	// SignIns is the process's sign-ins by site, which a dial shows that site's front
	// door (Config.SignIn); every run of the process shares one.
	SignIns *SignInKeeper

	// Links signs this run's peer links and checks the far end's against the roster,
	// bound to the run's reach once it is built (converge.PeerLinkGate).
	Links network.PeerKeys

	// SessionPlayers is the -players of the session this run joined, which it holds
	// to should it take that session over; Participants is a host's own.
	// SessionNoCheats is that session's NoCheats, held the same way.
	SessionPlayers  int
	SessionNoCheats bool

	// BotsCarried says the run's bots are seats the run it replaces held: one whose
	// graph this run's scenario does not carry plays the scenario's own, where a
	// bot named at the start that is not found fails it.
	BotsCarried bool

	// Door is the verifier the doors took before a scenario change rebuilt this run.
	// The first session it opens takes it up, and is gated by it where the run holds no
	// passphrase of its own. KeepsGate has it, or an open door with none, gate that session
	// whatever the run holds: one it took over (RestartAsk.KeepsGate).
	Door      *network.DoorVerifier
	KeepsGate bool

	// HostListeners are the first run's -host doors, bound before its terminal
	// started; the run serves them once its clock runs. Routed is the name the routed
	// game of the run this one replaces held, which its door resumes (publishGameLocked).
	HostListeners []net.Listener
	Routed        network.DoorName

	// JoinPress says this run's join is one its player started, at launch or from a
	// :join, whose seat waits for their press (joinWaits). A run dialed on
	// its own, or whose player already pressed, takes its seat once its world is built.
	// ReadyPeriod is how long this run's doors keep a prepared join for its press, a
	// harness's to shorten; zero is parameter.NetworkJoinPressWindow.
	JoinPress   bool
	ReadyPeriod time.Duration

	// Subnets and Listening are the platform's part in finding games on the local
	// network (link.DiscoveryConfig): Android's, where the system keeps the device's
	// networks from the process and its Wi-Fi drops broadcasts unasked.
	Subnets   func() []netip.Prefix
	Listening func(bool)

	// fed is the audience a seat's run shows its player domain to, its holder's
	// (Membership.fedPlayers); nil for any other run.
	fed func() *audience
}

// Joining is s pointed at the session a :join names, as -join would have built it.
// -players and -authority go: they set a session this run no longer hosts, and the one
// it joins has its own, which its offer carries. The pin of the door it joined at
// before goes too, and phrase, where one was given for this join, takes the place of
// the run's own. A viewer that joins takes a place.
func Joining(s config.Membership, target, phrase string) (config.Membership, error) {
	e, err := link.ParseEndpoint(target)
	if err == nil && phrase != "" {
		err = network.CheckPassphrase(phrase)
	}
	if err != nil {
		return s, err
	}
	if s.PassphraseForJoin = phrase != ""; s.PassphraseForJoin {
		s.GivePhrase(phrase)
	}
	s.HostAddress, s.Participants, s.Migrate = "", 0, false
	s.JoinAddress, s.SessionName, s.DoorPin = e.Dialable(), e.Name, link.DoorPin{}
	s.Watch, s.JoinPlace = false, config.JoinPlace{}
	return s, nil
}

// Watching is s, Joining its target, as a run that only watches it and looks from
// slot first: it holds no place a bot, a relay door or a listener could go with.
func Watching(s config.Membership, slot uint8) config.Membership {
	s.Watch, s.Follow = true, slot
	s.Bots, s.RelayAddress, s.ListenAddress = nil, "", ""
	return s
}

// hostNetwork is the transport the doors s's run opens at addr are served with. A
// door that takes the site's tickets holds no address to a share of its handshakes,
// since every dial reaches it from the router's.
func hostNetwork(s config.Membership, addr string) *link.Config {
	cfg := network.DebugConfig(link.RoleHost, addr)
	cfg.TLS = s.TLS
	if len(s.TicketKeys) != 0 {
		cfg.HandshakeShare = 0
	}
	return &cfg.Config
}

// BindDoors binds every door addr names for s's run, none when one cannot be had; a
// router it names takes no bind.
func BindDoors(s config.Membership, addr string) ([]net.Listener, error) {
	doors, _, err := config.HostDoors(addr)
	if err != nil {
		return nil, err
	}
	var lns []net.Listener
	for _, d := range doors {
		ln, err := link.Listen(d.Addr, hostNetwork(s, d.Addr))
		if err != nil {
			CloseDoors(lns)
			return nil, err
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

// CloseDoors closes every door in lns.
func CloseDoors(lns []net.Listener) {
	for _, ln := range lns {
		_ = ln.Close()
	}
}

// Open wires the membership over the run's configuration and scenario before the
// run builds anything; the world, the context, the scheduler, the network service
// and the protocol halves follow as the run gets each.
func (m *Membership) Open(run Run, cfg *config.Membership, wire *Wiring, scenario *resource.Scenario, log *vlog.Log, glue *corrector.Corrector, life *lifecycle.Controller) {
	m.run, m.cfg, m.wiring, m.scenario, m.log, m.glue, m.life = run, cfg, wire, scenario, log, glue, life
	m.admissions = network.NewAdmissionLimiter()
	m.places, m.keepsGate = wire.Places, cfg.JoinAddress != ""
	m.openNearby()
}

// Bind wires the run's world and its game context once both exist, which shows the
// commands what refuses cheats
func (m *Membership) Bind(w *engine.World, ctx *engine.GameContext) {
	m.world, m.ctx = w, ctx
	ctx.NoCheats.Store(m.cfg.NoCheats)
	ctx.SessionNoCheats.Store(m.wiring.SessionNoCheats)
}

// SetConverge wires the protocol's three halves, which the run builds over its world.
func (m *Membership) SetConverge(corrections *converge.Corrections, authority *converge.Authority, reach *converge.Reach) {
	m.corrections, m.authority, m.reach = corrections, authority, reach
}

// SetScheduler wires the run's scheduler, which it builds after the world.
func (m *Membership) SetScheduler(s *engine.Scheduler) { m.scheduler = s }

// SetNetworkService wires the service that owns the endpoint of a run started in a
// session (-host, -join) or one that may open one.
func (m *Membership) SetNetworkService(s *service.NetworkService) { m.networkSvc = s }

// GuestDoor is the join handshake a guest's own port serves beside its peer links,
// and the gate that completes one it admitted: the relay's, admitting as admitHosted
// says.
func (m *Membership) GuestDoor() (accept func(net.Conn) (link.PeerID, error), admitted func(link.PeerID)) {
	return m.relayAcceptor(m.admitHosted, true), m.releaseRelayedJoiner
}

// Control is the membership's half of the operator's session surface.
func (m *Membership) Control() Control { return Control{m} }

// Dismissed reports whether this run was dismissed from its session, Shed whether
// its host did so to keep its tick, and Dropped whether the host dropped it, which
// keeps its key out: the run goes on alone, as after :leave.
func (m *Membership) Dismissed() bool { return m.dismissed.Load() }
func (m *Membership) Shed() bool      { return m.shed.Load() }
func (m *Membership) Dropped() bool   { return m.wasDropped.Load() }

// Leaving reports whether a :leave or a fork waits for the run's loop (LeaveSession).
func (m *Membership) Leaving() bool { return m.leaving.Load() }

// LobbyClosing reports whether a dial lands between the startup lobby reading its
// roster and the mid-run gate arming, which refuses it.
func (m *Membership) LobbyClosing() bool { return m.lobbyClosing.Load() }

// HasPendingJoin reports whether this run was built on a join's handshake (TakeDial),
// which StartJoinSession finishes and ClosePendingJoin closes.
func (m *Membership) HasPendingJoin() bool { return m.pendingJoin != nil }

// ClosePendingJoin releases the join's stream if it never reached the run's port.
func (m *Membership) ClosePendingJoin() {
	if m.pendingJoin != nil {
		_ = m.pendingJoin.Close()
	}
	m.proving.done()
}

// ForkCell is a run's own "no session left" flag: it lost its authority and nobody
// took the session over.
func ForkCell(w *engine.World) *atomic.Bool { return w.Resources.Status.Bools.Get("network.fork") }
