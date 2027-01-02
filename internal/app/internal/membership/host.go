package membership

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// BeginHosting opens this run's doors. Those that wait for a passphrase's credential
// open once it returned, and the status line says how that went.
func (c Control) BeginHosting(addr, authority, listing string) error {
	o, err := c.m.beginHostingLocked(addr, authority, listing)
	if o == nil {
		return err
	}
	c.m.ctx.SetStatusMessage("Opening this run's doors...", parameter.StatusProgress)
	core.Go(func() {
		if err := c.m.openGated(o); err != nil {
			c.m.log.Warn("session", "msg", "hosting not opened", "address", o.addr, "error", err.Error())
			c.m.ctx.SetStatusMessage("Host: "+strings.TrimPrefix(err.Error(), "host: "), parameter.StatusError)
		}
	})
	return nil
}

// hostingNotice is what opening the doors at bound says: where, and that only
// spectators come in where the one seat is the host's own
func (m *Membership) hostingNotice(bound string) string {
	if m.SessionCapacity() > 0 {
		return "Hosting on " + bound
	}
	return "Hosting on " + bound + "; " + m.oneSeat() + ", so others can only spectate"
}

// The authority policies a host names: what losing the authoring participant
// does. Host ends the session there; migrate hands it down the succession list.
const (
	AuthorityHost    = "host"
	AuthorityMigrate = "migrate"
)

// BeginHosting opens a running instance to participants, for a caller that holds
// no lock, and returns once its doors answer. The operator's is Control's.
func (m *Membership) BeginHosting(addr string) error {
	m.run.Settle()
	var o *doorOpening
	var err error
	m.world.RunSafe(func() {
		if o, err = m.beginHostingLocked(addr, "", ""); err != nil {
			m.wiring.KeepsGate = false // a session not reopened: the next is this run's own
		}
	})
	if o != nil {
		err = m.openGated(o)
	}
	return err
}

// doorOpening is the doors a :host names, bound and yet to serve. Those a passphrase
// gates wait for its credential (openGated) as Membership.opening, where a dial meets no
// handshake and nothing publishes or announces them, and whoever takes them off it
// serves them or closes them.
type doorOpening struct {
	port                  *link.SocketPort
	lns                   []net.Listener
	addr, router, listing string
	migrate               bool   // the policy the run had, back where they do not open
	phrase                string // whose credential they wait for, empty for none
}

// errOpening refuses what would change the session while its doors wait to be opened.
var errOpening = errors.New("this run's doors are being opened; try again in a moment")

func (m *Membership) hostErrorLocked() error {
	if !config.SocketNetwork {
		return config.ErrBrowserHosting
	}
	if m.dialing.Load() {
		return errors.New("host: a join is already being dialed")
	}
	// A session this run opened without a door holds only its bots: :host opens
	// that one to others rather than a second.
	if why := sessionRoles[m.sessionRoleLocked()].host; why != "" {
		return errors.New("host: " + why)
	}
	if m.leaving.Load() { // the doors would stand on the session it leaves
		return errors.New("host: this run is already leaving its session")
	}
	if m.opening != nil {
		return fmt.Errorf("host: %w", errOpening)
	}
	return nil
}

// beginHostingLocked binds the doors addr names and opens the session they stand on. It
// opens them at once, or returns them to openGated where their credential has yet to be
// derived. The world lock keeps admission from reading a partly attached session. Empty
// authority and listing keep the run's.
func (m *Membership) beginHostingLocked(addr, authority, listing string) (*doorOpening, error) {
	if err := m.hostErrorLocked(); err != nil {
		return nil, err
	}
	if addr == "" {
		return nil, errors.New("host: no address")
	}
	doors, router, err := config.HostDoors(addr)
	switch {
	case err != nil:
		return nil, fmt.Errorf("host: %w", err)
	case listing != "" && listing != config.ListingPublic && listing != config.ListingPrivate:
		return nil, fmt.Errorf("host: listing %q is not %q or %q", listing, config.ListingPublic, config.ListingPrivate)
	case listing != "" && router == "":
		return nil, errors.New("host: a listing is a router's, for the game it routes: name one, vif:// or vifs://")
	}
	addr = config.HostList(doors, router)
	role, pins := m.sessionRoleLocked(), m.fixedAuthority()
	successor := role == roleSuccessor
	if successor && router != "" {
		return nil, errors.New("host: a session this run took over keeps the doors it has; a router routes a game its host opened")
	}
	// The players of a session taken over, or kept as this run forked, hold its policy:
	// moved under them, they would read the loss of this run in two ways.
	held := successor || role == roleKept
	switch {
	case authority != "" && authority != AuthorityHost && authority != AuthorityMigrate:
		return nil, fmt.Errorf("host: authority %q is not %q or %q", authority, AuthorityHost, AuthorityMigrate)
	case held && !pins && authority == AuthorityHost:
		return nil, errors.New("host: this session migrates, as its players already hold")
	case held && pins && authority == AuthorityMigrate:
		return nil, errors.New("host: this session ends with its host, as its players already hold")
	}
	if successor {
		return nil, m.hostTakenSessionLocked(addr)
	}
	o := &doorOpening{addr: addr, router: router, listing: cmp.Or(listing, m.cfg.Listing), migrate: m.cfg.Migrate}
	if authority != "" {
		m.setMigrate(authority == AuthorityMigrate)
	}

	// Bound before anything is written, so a port this run cannot have leaves it as
	// it was; a startup -host bound them before the terminal started.
	o.lns = m.wiring.HostListeners
	m.wiring.HostListeners = nil
	if o.lns == nil {
		if o.lns, err = BindDoors(*m.cfg, addr); err != nil {
			m.setMigrate(o.migrate)
			return nil, fmt.Errorf("host %s: %w", addr, err)
		}
	}
	if m.sessionTransportLocked() == nil {
		if err := m.openSessionLocked(nil); err != nil {
			m.giveUpDoorsLocked(o)
			return nil, err
		}
	}
	m.sessionMu.Lock()
	o.port = m.midRunPort
	if o.phrase = m.underivedLocked(); o.phrase != "" {
		m.opening = o
	}
	m.sessionMu.Unlock()
	if o.phrase != "" {
		return o, nil
	}
	return nil, m.serveDoorsLocked(o)
}

// openGated derives the credential o's doors take and then opens them, under neither lock
// while it derives, since the KDF outlasts a tick. Caller holds no lock.
func (m *Membership) openGated(o *doorOpening) error {
	m.deriving.Lock()
	door, err := network.NewPassphraseDoor(o.phrase)
	m.sessionMu.Lock()
	if err == nil && m.opening == o && m.door == nil { // else a bot's seat derived the session's own
		m.door, door = door, nil
	}
	m.sessionMu.Unlock()
	m.deriving.Unlock()
	door.Close()
	m.world.RunSafe(func() {
		switch {
		case m.opening != o:
			err = errors.New("host: this run ended before its doors opened")
			return
		case err != nil:
			m.giveUpDoorsLocked(o)
		default:
			err = m.serveDoorsLocked(o)
		}
		m.sessionMu.Lock()
		m.opening = nil
		m.sessionMu.Unlock()
	})
	return err
}

// giveUpDoorsLocked closes the doors o bound, and the run keeps the policy it had.
// Caller MUST hold updateMutex.
func (m *Membership) giveUpDoorsLocked(o *doorOpening) {
	CloseDoors(o.lns)
	m.setMigrate(o.migrate)
}

// serveDoorsLocked opens o's doors to others, a phrase :host set for them shown last: from
// here the run hosts at them. Caller MUST hold updateMutex.
func (m *Membership) serveDoorsLocked(o *doorOpening) error {
	port, router := o.port, o.router
	for _, ln := range o.lns {
		if err := port.Serve(ln); err != nil {
			m.giveUpDoorsLocked(o)
			return fmt.Errorf("host: %w", err)
		}
	}
	// The policy is the session's from here: only this run's bots were offered one.
	m.sessionMu.Lock()
	m.cfg.HostAddress, m.cfg.Listing = o.addr, o.listing
	m.sessionMu.Unlock()
	m.restartWaitsLocked()
	m.authority.Pin(!m.cfg.Migrate)
	bound := doorsText(m.newcomerDoors(port))
	m.log.Info("session", "msg", "hosting opened mid-run", "address", bound, "router", router,
		"certificate", link.Fingerprint(m.cfg.TLS), "tick", m.run.Position().Tick, "capacity", m.SessionCapacity()+1)
	if bound != "" {
		m.ctx.SetStatusMessage(m.hostingNotice(bound), parameter.StatusNotice)
	}
	if router != "" {
		port.Route()
		m.publishGameLocked(router)
	}
	if m.phraseUntold {
		m.phraseUntold = false
		m.ctx.SetStatusMessage("Doors take the passphrase "+m.cfg.Passphrase+"; :session shows it", parameter.StatusNotice)
	}
	m.announce()
	return nil
}

// publishGameLocked publishes this host's own door through router, a routed game
// (network.DoorTunnel): each stream the router opens on it runs the session's
// handshake on its port, or the watch handshake of the router's one subscription to
// its feed, each budgeted at the router; the game is reported for the site's listing,
// and the link the router names is the one it is shared by. Caller MUST hold updateMutex.
func (m *Membership) publishGameLocked(router string) {
	dial, _ := config.RelayRouter(router)
	accept, watch, public := m.sessionAcceptor(nil, true), m.watchAcceptor(nil, true), m.cfg.Listing == config.ListingPublic
	capacity := m.SessionCapacity() // the session's, read here: the tunnel's goroutine holds no lock
	store, resumes := m.cfg.DoorStore, m.wiring.Routed
	if resumes == (network.DoorName{}) {
		resumes = m.storedDoor(store, dial)
	}
	m.life.Start(time.Now())
	t := &network.DoorTunnel{Router: dial, Session: m.cfg.SessionName, Public: public, Resumes: resumes, Trust: m.cfg.Trust,
		Game: func() network.GameState { return m.routedGame(capacity) },
		Said: func(text string) { core.Go(func() { m.Announce(text) }) }}
	m.wiring.Routed = network.DoorName{}
	ctx := m.holdGame(t)
	m.ctx.SetStatusMessage("Publishing this game through "+router+"...", parameter.StatusProgress)
	published, lost := m.routerDoor("Hosting", router, func(door string) {
		if err := m.keepDoor(store, dial, t); err != nil {
			m.log.Warn("session", "msg", "routed game's door not kept", "error", err.Error())
		}
		m.log.Info("session", "msg", "hosting through a router", "router", router, "door", door, "public", public)
		listed := "; share the link: the game is listed nowhere"
		if public {
			listed = ", listed in the site's lobby"
		}
		m.ctx.SetStatusMessage("Hosting on "+gameLinks(door, t.WebDoor())+listed, parameter.StatusNotice)
	})
	m.runDoor(func() {
		err := t.Run(ctx, published, func(conn net.Conn) {
			port := m.joinPort()
			if port == nil || port.ServeConn(conn, accept, watch, m.admitLateJoiner) != nil {
				_ = conn.Close()
			}
		}, lost)
		if err != nil {
			// Refused for good: the game is routed no longer, and a run at no other
			// door hosts where nobody can dial, its kept name nothing to resume.
			m.endGame(t, store, false)
			if port := m.joinPort(); port != nil {
				port.Unroute()
			}
			m.ctx.SetStatusMessage("Hosting through "+router+" refused: "+err.Error(), parameter.StatusAlert)
		}
	})
}

// routedGame is the game this run hosts as its routed door reports it, its session
// of capacity guest seats: the lifetime's phase over the guests it holds, bots among
// them, whether a dial would be given a seat now (Admits), its scenario, map and tick,
// and the spectators its router may show it to.
func (m *Membership) routedGame(capacity int) network.GameState {
	guests, bots := m.RosterGuests()
	life := m.life.Observe(guests, time.Now())
	game := network.GameState{Phase: life.Phase.String(), Guests: guests, Bots: bots, Capacity: capacity,
		Tick: m.run.Position().Tick, Admits: m.Admits(life, guests, capacity), Spectators: m.routedAudience()}
	if name := m.scenario.Shown(); len(name) <= network.MaxGameScenario {
		game.Scenario = name
	}
	ints := m.world.Resources.Status.Ints
	if w, h := ints.Get("context.map_w").Load(), ints.Get("context.map_h").Load(); w > 0 && h > 0 {
		game.Map = strconv.FormatInt(w, 10) + "x" + strconv.FormatInt(h, 10)
	}
	return game
}

// gameLinks names a routed game's links as its host is shown them: the front door's,
// which a terminal joins by, and the one a page does, where the router names one.
func gameLinks(door, web string) string {
	if door == "" || web == "" {
		return door
	}
	return door + " or " + web + " from a browser"
}

// doorsText names every door a port answers at, as a status line reads them.
func doorsText(doors []net.Addr) string {
	names := make([]string, len(doors))
	for i, d := range doors {
		names[i] = d.String()
	}
	return strings.Join(names, ", ")
}

// hostTakenSessionLocked is :host on a run that took its session over. Its own port
// takes joins already, so addr naming that port opens nothing more and any other
// opens a second door. From here it hosts as the run that opened the session did:
// the address it joined at names a run that is gone, and a restart reopens addr.
func (m *Membership) hostTakenSessionLocked(addr string) error {
	port, _ := m.sessionTransportLocked().(*link.SocketPort)
	if port == nil {
		return errors.New("host: this run's session has no socket port")
	}
	doors, _ := link.Doors(addr) // read by the caller
	var opened []net.Listener
	for _, d := range doors {
		if port.ListensOn(d.Addr) {
			continue
		}
		ln, err := link.Listen(d.Addr, hostNetwork(*m.cfg, d.Addr))
		if err != nil {
			CloseDoors(opened)
			return fmt.Errorf("host %s: %w", d.Addr, err)
		}
		opened = append(opened, ln)
	}
	for _, ln := range opened {
		if err := port.Serve(ln); err != nil {
			CloseDoors(opened)
			return fmt.Errorf("host: %w", err)
		}
	}
	bound := doorsText(m.newcomerDoors(port))
	m.sessionMu.Lock()
	m.cfg.HostAddress, m.cfg.JoinAddress = addr, ""
	m.sessionMu.Unlock()
	m.log.Info("session", "msg", "hosting opened on a session taken over",
		"address", bound, "tick", m.run.Position().Tick, "capacity", m.SessionCapacity()+1)
	m.ctx.SetStatusMessage(m.hostingNotice(bound), parameter.StatusNotice)
	m.announce()
	return nil
}

// HostNetworkConfig captures this run before the service starts its accept loop.
func (m *Membership) HostNetworkConfig() *link.Config {
	netCfg := hostNetwork(*m.cfg, m.cfg.HostAddress)
	netCfg.ParticipantID = engine.CoordinatorParticipant
	netCfg.MaxPeers = m.SessionCapacity()
	netCfg.OnError = logSessionError(m.log)
	netCfg.AcceptSession = m.sessionAcceptor(m.joinBudget(), true)
	netCfg.AcceptWatch = m.watchAcceptor(m.joinBudget(), false)
	// Every host outlives its guests, so every host admits a dial after its lobby
	// closed: a dropped participant comes back through the one gate a reconnect has
	// ever had. The hook answers nothing until the run arms it, because until then
	// the gate is the startup lobby's own.
	netCfg.OnAdmit = m.admitLateJoiner
	return netCfg
}

// openSessionLocked opens a session this run coordinates, with no door: its bots'
// streams it opens itself, and :host opens the door. A run that leaves its session
// opens its next one here too, with the places it kept, each away. Caller MUST hold
// updateMutex.
func (m *Membership) openSessionLocked(kept []network.RosterEntry) error {
	// Opening a session writes the world — owners, the latch, the lead — so a
	// journal records the write as it records a join's, and a replay makes it.
	journal := m.world.Resources.Event.Queue.Journal()
	place, mark := m.run.Position(), journal.Mark()
	before, err := m.glue.CaptureSharedLocked()
	if err != nil {
		return fmt.Errorf("host: %w", err)
	}

	// A run goes on under the identity it already has: what the session it left
	// still holds here names it, and a run in none takes the session's first.
	self := network.RosterEntry{
		ID:   cmp.Or(link.PeerID(m.world.LocalParticipant()), engine.CoordinatorParticipant),
		Slot: m.world.Resources.Player.LocalSlot(),
		Bot:  m.wiring.Bot,
	}

	// The roster ceiling is the port's from here: an unset -players already means
	// the whole roster, and a run that opens a session mid-game has no lobby for the
	// flag's other meaning.
	netCfg := m.HostNetworkConfig()
	netCfg.ParticipantID = self.ID
	port := link.NewSocketPort(netCfg)

	// Armed before any stream arrives: a run that opens a session mid-game has no
	// startup lobby, so every dial it ever sees is a mid-run join.
	m.lateJoins.Store(true)

	m.sessionMu.Lock()
	m.midRunPort = port
	self.Key = m.ownKey()
	m.openLocked(append([]network.RosterEntry{self}, kept...), m.awayOrderLocked(kept))
	// The door is this session's own, not one this run left: its phrase's, or what
	// gated the door a scenario change rebuilt this run to reopen.
	m.sessionOffer = network.SessionOffer{Door: m.wiring.Door, Gated: m.wiring.Door != nil}
	m.keepsGate = m.wiring.KeepsGate
	m.wiring.Door, m.wiring.KeepsGate = nil, false
	m.door.Close()
	m.door, m.offered = nil, nil
	roster := m.entriesLocked()
	m.sessionMu.Unlock()

	// The session's world is written between two ticks, so the run takes up settle
	// group 0 as every install leaves it, and as its replay's install of it does.
	m.world.Resources.Event.Queue.RebaseStamp(place.Run, place.Tick)

	// A lobby binds this through the roster it closes on; a session opened mid-run
	// has no lobby, and an unattributed cursor is one no successor can see leave.
	m.bindCursorOwnersLocked(roster, self.ID)

	// The run that opens a session authors its first term, after any it held: a
	// handoff or report from the session it left then names a stale one. Everything
	// downstream reads authorship from here rather than from the identity the
	// handshake assigns, which is what lets a later handoff move it.
	m.openAuthorityLocked(network.SessionOffer{
		Anchor: m.joinAnchorLocked().Encode(), Host: self.ID, Assigned: self.ID,
		Term: m.authorityTerm() + 1, Roster: roster, FixedAuthority: !m.cfg.Migrate,
	}, self.ID)

	// Attaching latches the world as shared (D-14) and installs the session hooks;
	// activating closes the pre-session crossing window so this instance's own
	// artifacts start taking the session's playout lead. The port runs first, since
	// activating publishes its state, which a frame may draw before the next tick.
	m.attachTransportLocked(port)
	_ = port.Start() // no listener, so starting only runs it
	m.ActivateNetworkSessionLocked()

	// The authority's cadence starts with the session. Nothing is published while
	// no peer is connected — publish returns on an empty roster — so a host waiting
	// alone pays a ticker and no world reads.
	m.corrections.StartPump()

	// The run takes its write as an install takes it, journal or not, so what an
	// install derives from the world it writes (the spatial gauges, what carriers
	// publish as they load) stands here as it does on the replay that installs it.
	after, err := m.glue.CaptureSharedLocked()
	var settled uint64
	if err == nil {
		_, settled, err = m.glue.WriteSharedLocked(after, &before, true, false)
	}
	if err == nil && journal != nil {
		err = m.glue.JournalWritten(journal, place, mark, m.world.LocalParticipant(), m.BarrierLocked(), settled, before, after)
	}
	if err != nil {
		m.log.Error("session", "msg", "opened session not taken as written", "error", err.Error())
		m.run.JournalLostLocked(journal, err)
	}

	m.log.Info("session", "msg", "session opened", "tick", m.run.Position().Tick)
	return nil
}

// HostAddr is the address this run is hosting on, empty when it listens on none it
// opened itself. The bound form is reported, so a run opened on port zero names the
// port it actually got.
func (m *Membership) HostAddr() string {
	m.sessionMu.Lock()
	port, named := m.midRunPort, m.cfg.HostAddress
	m.sessionMu.Unlock()
	if port == nil {
		return ""
	}
	if bound := port.Addr(); bound != nil {
		return bound.String()
	}
	return named
}

// setMigrate sets the policy this run opens a session with, under the lock a gate
// reads its offer under.
func (m *Membership) setMigrate(on bool) {
	m.sessionMu.Lock()
	m.cfg.Migrate = on
	m.sessionMu.Unlock()
}

// CloseMidRunPort releases a socket this run opened for itself, and the doors it bound
// for one and has yet to open, once a hold that is opening them ends.
func (m *Membership) CloseMidRunPort() {
	m.sessionMu.Lock()
	port, o := m.midRunPort, m.opening
	m.midRunPort = nil
	m.sessionMu.Unlock()
	if o != nil {
		m.world.RunSafe(func() {
			m.sessionMu.Lock()
			defer m.sessionMu.Unlock()
			if m.opening == o {
				m.opening = nil
				CloseDoors(o.lns)
			}
		})
	}
	if port != nil {
		_ = port.Close()
	}
}
