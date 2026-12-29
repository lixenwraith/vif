package membership

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/app/internal/scribe"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/status"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Control is the membership's half of the operator's engine.SessionController:
// hosting, joining and leaving, the scenario, the bots this run holds and the
// players its host may drop. Its caller holds the world lock.
type Control struct{ m *Membership }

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
func (c Control) Join(target, phrase string) error { return c.m.joinLocked(target, phrase) }
func (c Control) Spectate(target string, slot uint8) error {
	return c.m.spectateLocked(target, slot)
}
func (c Control) SessionSummary() string { return c.m.sessionSummaryLocked(true) }
func (c Control) DropBot(slot int) error {
	if err := c.m.dropSeat(slot); err == nil {
		return nil
	}
	e := c.m.world.Resources.Player.Slot(uint8(slot))
	cursor, ok := c.m.world.Components.Cursor.GetComponent(e)
	if !ok || cursor.Holder == 0 {
		return fmt.Errorf("no bot on slot %X", slot)
	}
	return c.m.dropPlayerLocked(e)
}
func (c Control) RemoveBot(id uint64) error { return c.m.removeSeat(id) }
func (c Control) BotSummary() string        { return c.m.seatsSummary() }
func (c Control) Bots() []engine.BotSeat    { return c.m.botSeats() }

// BotFiles keeps bot files for this run's scenario; list ends with the run's seats
func (c Control) BotFiles(words []string) ([]string, error) {
	lines, err := resource.BotFiles(c.m.run.Resources(), *c.m.scenario, words)
	if err == nil && words[0] == "list" {
		lines = append(lines, c.m.seatsSummary())
	}
	return lines, err
}

// BotGraphs reads each graph's populations at most once a second: the menu asks
// each frame it shows them
func (c Control) BotGraphs() []engine.BotGraph {
	if now := time.Now(); now.Sub(c.m.botGraphsAt) >= time.Second { // [wall] a menu's refresh
		c.m.botGraphs, c.m.botGraphsAt = resource.BotGraphs(c.m.run.Resources(), *c.m.scenario), now
	}
	return c.m.botGraphs
}
func (c Control) HostError() error  { return c.m.hostErrorLocked() }
func (c Control) JoinError() error  { return c.m.joinErrorLocked() }
func (c Control) Leave() error      { return c.m.leaveLocked() }
func (c Control) LeaveError() error { return c.m.leaveErrorLocked() }

// SetPassphrase sets what this run's doors take, which its dials show a door that
// asks: the phrase given, one made for "new" or none, which BeginHosting shows, or
// nothing for "off", which forgets the phrase and any gate the run carried on. A run in
// a session others hold keeps the one every door of that session takes.
func (c Control) SetPassphrase(phrase string) error {
	switch phrase {
	case "", "new":
		phrase = network.GeneratePassphrase()
	case "off": // too short to be a phrase
		phrase = ""
	default:
		if err := network.CheckPassphrase(phrase); err != nil {
			return err
		}
	}
	if role := c.m.sessionRoleLocked(); role != roleSolo && role != roleSeats && role != roleLeft && role != roleKept {
		return errors.New("this session keeps the passphrase it was opened with")
	}
	if c.m.opening != nil {
		return errOpening
	}
	c.m.sessionMu.Lock()
	defer c.m.sessionMu.Unlock()
	c.m.phraseUntold = phrase != ""
	c.m.cfg.ForgetKeys()
	c.m.cfg.GivePhrase(phrase)
	c.m.door.Close()
	c.m.door = nil
	c.m.wiring.Door, c.m.wiring.KeepsGate = nil, false
	if c.m.midRunPort != nil { // a session this run opened, not one it joined
		c.m.sessionOffer.Door, c.m.sessionOffer.Gated, c.m.keepsGate = nil, false, false
	}
	return nil
}

// Passphrase is the phrase this run's doors take and its dials show as it stands,
// the launch's or one its player typed since, and the keys kept of it, which the run
// built next takes up.
func (m *Membership) Passphrase() (string, *auth.KeyCache) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.cfg.Passphrase, m.cfg.PhraseKeys
}

// passphraseDoor is the credential this run's doors take, derived once: its own
// passphrase's in a session it opened or keeps as a fork, the session's verifier in one it
// joined, or reopened holding no phrase (SessionOffer.Door), nil in one gated without a
// phrase, or by nothing. One that cannot be had leaves the doors gated rather than open,
// since what gates them stands.
func (m *Membership) passphraseDoor() *network.PassphraseDoor {
	m.deriving.Lock()
	defer m.deriving.Unlock()
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if phrase := m.underivedLocked(); phrase != "" {
		m.sessionMu.Unlock()
		d, err := network.NewPassphraseDoor(phrase)
		m.sessionMu.Lock()
		if err == nil && m.underivedLocked() == phrase { // else :host set another meanwhile
			m.door, d = d, nil
		}
		d.Close()
	}
	return m.passphraseDoorLocked()
}

// underivedLocked is the phrase this run's door is still to be derived from, "" for
// none: its own before what it last offered, but in a session that keeps the gate it was
// opened with (keepsGate). Caller holds sessionMu.
func (m *Membership) underivedLocked() string {
	if m.door == nil && !m.keepsGate {
		return m.cfg.Passphrase
	}
	return ""
}

// passphraseDoorLocked is passphraseDoor for a caller holding sessionMu, under which the
// KDF runs unless passphraseDoor was called first.
func (m *Membership) passphraseDoorLocked() *network.PassphraseDoor {
	if m.door != nil {
		return m.door
	}
	var d *network.PassphraseDoor
	var err error
	switch phrase := m.underivedLocked(); {
	case phrase != "":
		d, err = network.NewPassphraseDoor(phrase)
	case m.sessionOffer.Door != nil:
		d, err = network.OpenDoor(m.sessionOffer.Door)
	default:
		return nil
	}
	if err != nil {
		m.log.Error("session", "msg", "passphrase door not opened", "error", err.Error())
		return nil
	}
	m.door = d
	return d
}

// ClosePassphraseDoor stops the credential this run's doors took a passphrase
// against, as the run ends, and forgets the keys its dials derived of it, unless the run
// built next takes the phrase up. The credential stays the run's, so a dial still in its
// exchange is refused by it, not served by one derived anew.
func (m *Membership) ClosePassphraseDoor(taken bool) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	m.door.Close()
	if !taken {
		m.cfg.ForgetKeys()
	}
}

// gated reports a session whose doors take no bare key: by this run's passphrase or
// tickets where it opened the session, by what the offer said where it joined it
// (Coordinator.Gated).
func (m *Membership) gated() bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.gatedLocked()
}

// gatedLocked is gated for a caller holding sessionMu.
func (m *Membership) gatedLocked() bool {
	return m.cfg.Passphrase != "" && !m.keepsGate || len(m.cfg.TicketKeys) != 0 || m.sessionOffer.Gated
}

// ticketGate is the one gate this run takes its router's tickets and orders at while its
// session keeps its name, so an id is spent once. A ticket names the door it was signed
// for, and this run's is the game it routes, by the name its tunnel holds as the dial
// comes: "" in a run that routes none, and what no ticket names until that game has one.
func (m *Membership) ticketGate() *network.TicketGate {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if m.tickets == nil || m.tickets.Session != m.cfg.SessionName {
		m.tickets = &network.TicketGate{Keys: m.cfg.TicketKeys, Session: m.cfg.SessionName, Door: func() string {
			m.tunnelMu.Lock() // a handshake's goroutine asks, which holds no lock of the run's
			defer m.tunnelMu.Unlock()
			if m.game == nil {
				return ""
			}
			return cmp.Or(m.game.Held().ID, "unnamed")
		}}
	}
	return m.tickets
}

// ticketHook is the door's check of the site's ticket to play or to watch, for a
// host whose doors take them (-admit ticket); nil for doors that take none. Every
// dial reaches such a host from the router's address, so the join budget is charged
// to whom the ticket names, the address or account the router budgeted, not to it.
func (m *Membership) ticketHook(kind network.AdmissionKind) func(*network.Signed, []string) (*network.TicketBody, error) {
	if len(m.cfg.TicketKeys) == 0 {
		return nil
	}
	gate := m.ticketGate()
	return func(shown *network.Signed, keys []string) (*network.TicketBody, error) {
		body, err := gate.Admit(shown, keys, kind)
		if err != nil {
			return nil, err
		}
		if err := m.admissions.AdmitKey(link.NameKey(body.Subject)); err != nil {
			return nil, err
		}
		return body, nil
	}
}

// ticketLeaves reads off a ticket what the router's route showed its dial, since a pod
// sees no TLS of its own; nil for doors that take none.
func (m *Membership) ticketLeaves() func(*network.Signed) ([][]byte, error) {
	if len(m.cfg.TicketKeys) == 0 {
		return nil
	}
	return m.ticketGate().Leaves
}

// Order carries out what the router that made this session tells it, a signed
// network.OrderBody checked at the gate its tickets are: a line said to everyone.
// A host whose doors take no tickets has no router to take one from.
func (m *Membership) Order(raw []byte) error {
	if len(m.cfg.TicketKeys) == 0 {
		return errors.New("this session takes no orders")
	}
	var shown network.Signed
	if err := json.Unmarshal(raw, &shown); err != nil {
		return errors.New("an order of another form")
	}
	body, err := m.ticketGate().Order(&shown)
	if err != nil {
		return err
	}
	m.log.Info("session", "msg", "order taken", "say", body.Say)
	m.Announce(body.Say)
	return nil
}

// joinBudget is what a dial spends before anything is allocated for it: the
// dialer's address, or nothing at a door that takes tickets, which charges the
// ticket's subject instead once the dial shows one.
func (m *Membership) joinBudget() func(net.Addr) error {
	if len(m.cfg.TicketKeys) != 0 {
		return nil
	}
	return m.admissions.Admit
}

// doorVerifierLocked is the verifier an offer of this run's carries, the session's
// or its own door's; nil where its doors are open. Caller holds sessionMu.
func (m *Membership) doorVerifierLocked() *network.DoorVerifier {
	return m.passphraseDoorLocked().Verifier()
}

// Register, Login and Logout run a site's account exchange in the background: the
// KDF and the requests take seconds the world lock cannot wait, so the status line
// says how it went. A native run keeps the sign-in for the site's front door; a page
// asks for the cookie its browser keeps, and the router reads it on the upgrade.
func (c Control) Register(site, name, password string) error {
	return c.account(site, func(site string) (string, parameter.StatusKind) {
		if err := network.Register(site, name, password, parameter.NetworkSessionRequestTimeout); err != nil {
			return "Registration at " + siteHost(site) + " failed: " + err.Error(), parameter.StatusError
		}
		return "Registered " + name + " at " + siteHost(site) + "; :login signs in", parameter.StatusNotice
	})
}

func (c Control) Login(site, name, password string) error {
	cookie := !paths.ExternalFiles()
	return c.account(site, func(site string) (string, parameter.StatusKind) {
		token, err := network.SignIn(site, name, password, deviceName(), cookie, parameter.NetworkSessionRequestTimeout)
		if err != nil {
			return "Sign-in to " + siteHost(site) + " failed: " + err.Error(), parameter.StatusError
		}
		said, kind := "Signed in to "+siteHost(site)+" as "+name, parameter.StatusNotice
		if cookie { // the site ends the sign-in its cookie takes the place of
			return said, kind
		}
		replaced, unkept := c.m.wiring.SignIns.Set(site, token)
		if unkept != nil {
			said, kind = said+" for this run alone: "+unkept.Error(), parameter.StatusError
		}
		if err := revoke(site, replaced); err != nil {
			said, kind = said+"; "+siteHost(site)+" did not revoke the sign-in it replaces: "+err.Error(), parameter.StatusError
		}
		return said, kind
	})
}

// Logout signs the run out even when the site cannot revoke the sign-in, which its
// line then says: the token leaves this machine either way.
func (c Control) Logout(site string) error {
	return c.account(site, func(site string) (string, parameter.StatusKind) {
		tokens, unkept := c.m.wiring.SignIns.Forget(site)
		if len(tokens) == 0 {
			if paths.ExternalFiles() {
				return "Not signed in to " + siteHost(site), parameter.StatusError
			}
			tokens = []string{""} // a page's is its cookie
		}
		said, kind := "Signed out from "+siteHost(site), parameter.StatusNotice
		if err := revoke(site, tokens); err != nil {
			said, kind = "Signed out; "+siteHost(site)+" did not revoke the sign-in: "+err.Error(), parameter.StatusError
		}
		if unkept != nil && !errors.Is(unkept, paths.ErrNoHome) { // none was kept to change
			said, kind = said+"; sign-ins not changed: "+unkept.Error(), parameter.StatusError
		}
		return said, kind
	})
}

// revoke has site end each of the sign-ins, and says why the first it kept was.
func revoke(site string, tokens []string) (kept error) {
	for _, token := range tokens {
		if err := network.SignOut(site, token, parameter.NetworkSessionRequestTimeout); kept == nil {
			kept = err
		}
	}
	return kept
}

// account runs exchange for target's site in the command's turn, once the site's
// commands made before it have said how they went, and posts the line it returns.
// "Asking" is posted before the goroutine starts, so it comes before that line.
func (c Control) account(target string, exchange func(site string) (string, parameter.StatusKind)) error {
	site, err := accountSite(target)
	if err != nil {
		return err
	}
	wait, said := c.m.wiring.SignIns.turn(site)
	c.m.ctx.SetStatusMessage("Asking "+siteHost(site)+"...", parameter.StatusNotice)
	go func() {
		defer said()
		wait()
		c.m.ctx.SetStatusMessage(exchange(site))
	}()
	return nil
}

// accountSite is the site an account command names, as an https origin: a bare
// host is one, and a link to one of its sessions names it too. An http:// one is
// none: a sign-in is kept by host, and would go to it in the clear.
func accountSite(target string) (string, error) {
	e, err := link.ParseEndpoint(target)
	if err != nil {
		return "", err
	}
	switch host := siteHost(target); {
	case e.Scheme == link.SchemeSite && strings.HasPrefix(e.Addr, "https://"):
		return e.Addr, nil
	case e.Scheme != link.SchemeSite && strings.Contains(host, ":"):
		return "https://[" + host + "]", nil // an IPv6 address
	case e.Scheme != link.SchemeSite && !e.Hostless():
		return "https://" + host, nil
	}
	return "", errors.New("a site is an https:// origin or its host")
}

// deviceName is what a sign-in is listed under among the account's: this machine's.
func deviceName() string {
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	return "vif"
}

func (c Control) DropPlayer(slot int) error {
	if slot < 0 || slot >= parameter.MaxPlayers {
		return errors.New("invalid player slot")
	}
	return c.m.dropPlayerLocked(c.m.world.Resources.Player.Slot(uint8(slot)))
}

func (c Control) RemovePlayer(entity core.Entity) error {
	return c.m.dropPlayerLocked(entity)
}

func (c Control) Participants() []engine.SessionParticipant {
	var out []engine.SessionParticipant
	for slot := range parameter.MaxPlayers {
		e := c.m.world.Resources.Player.Slot(uint8(slot))
		if p, ok := c.m.world.Components.Cursor.GetComponent(e); ok {
			out = append(out, engine.SessionParticipant{Entity: e, Slot: p.Slot, Holder: p.Holder, Bot: p.Bot, Name: p.Name,
				Local: c.m.world.SimulatesLocally(e), Away: c.m.world.Components.Wraith.HasEntity(e)})
		}
	}
	return out
}

// Announce tells everyone in this run's session one line, at one tick, its
// spectators too, which a host with no guest still has: a router's word passed on
// (network.OrderBody, DoorTunnel.Said), or a draining host's own that it is closing.
// A run that is no session's authority has nobody to tell.
func (m *Membership) Announce(text string) {
	m.world.RunSafe(func() {
		if m.world.IsSessionCoordinator() {
			m.world.PushEventFull(event.EventSessionAnnounce, &event.SessionAnnouncePayload{Text: text},
				event.OriginSession, core.DomainPlayer)
		}
	})
}

// The cursor entity prevents an open menu from dropping a replacement in its slot.
func (m *Membership) dropPlayerLocked(entity core.Entity) error {
	if !m.world.IsSessionCoordinator() {
		return errors.New("only the host can drop other players or their bots")
	}
	p, ok := m.world.Components.Cursor.GetComponent(entity)
	if !ok {
		return errors.New("that player has already left")
	}
	if m.world.SimulatesLocally(entity) {
		return errors.New("use :leave to leave the session")
	}
	m.world.PushEventFull(event.EventParticipantDeparted,
		&event.ParticipantDepartedPayload{Participant: p.PeerID, Slot: p.Slot, Dismissed: true, Dropped: true},
		event.OriginSession, core.DomainPlayer)
	return nil
}

func (c Control) RequestSession(site string, players, bots int, scenario string) error {
	e, err := link.ParseEndpoint(site)
	if err != nil {
		return err
	}
	if e.Scheme != link.SchemeSite {
		return errors.New("router site must be an http:// or https:// URL")
	}
	if players < 0 || players > parameter.MaxPlayers {
		return fmt.Errorf("players must be 0 (server default) or 1..%d", parameter.MaxPlayers)
	}
	if bots < 0 || bots >= parameter.MaxPlayers {
		return fmt.Errorf("bots must be 0..%d, beside at least one player", parameter.MaxPlayers-1)
	}
	return c.m.joinSessionLocked(site, "", players, bots, scenario, nil)
}

func (c Control) SiteScenarios(site string) ([]engine.SiteScenario, string) {
	return c.m.sites.list(site)
}
func (c Control) AskSiteScenarios(site string) { c.m.sites.ask(site) }

// siteLists keeps what each site lists a requested session may play, asked for when a
// player opens a request, for the menu to offer once it arrives
type siteLists struct {
	mu    sync.Mutex
	sites map[string]*siteList
}

type siteList struct {
	names  []engine.SiteScenario
	err    error
	at     time.Time // the last answer's, zero before the first
	asking bool
}

// ask fetches site's list off the lock, unless an answer of SiteListFresh stands or
// a fetch is under way; a site that is no http(s) origin is never asked
func (l *siteLists) ask(site string) {
	if e, err := link.ParseEndpoint(site); err != nil || e.Scheme != link.SchemeSite {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sites == nil {
		l.sites = map[string]*siteList{}
	}
	s := l.sites[site]
	if s == nil {
		s = &siteList{}
		l.sites[site] = s
	}
	if s.asking || !s.at.IsZero() && time.Since(s.at) < parameter.SiteListFresh { // [wall]
		return
	}
	s.asking = true
	core.Go(func() {
		listed, err := network.SiteScenarios(site)
		names := make([]engine.SiteScenario, len(listed))
		for i, sc := range listed {
			names[i] = engine.SiteScenario{Name: sc.Name, Description: sc.Description}
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		s.at, s.asking = time.Now(), false // [wall]
		if s.err = err; err == nil {
			s.names = names
		}
	})
}

// list is site's list as it last came, and what to say while there is none
func (l *siteLists) list(site string) ([]engine.SiteScenario, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch s := l.sites[site]; {
	case s == nil:
		return nil, ""
	case len(s.names) > 0:
		return s.names, ""
	case s.asking:
		return nil, "Asking " + site + " what it offers..."
	case s.err != nil:
		return nil, "No list from " + site + ": " + s.err.Error()
	}
	return nil, "No scenario listed by " + site
}

// hostingNotice is what opening the doors at bound says: where, and that only
// spectators come in where the one seat is the host's own
func (m *Membership) hostingNotice(bound string) string {
	if m.SessionCapacity() > 0 {
		return "Hosting on " + bound
	}
	return "Hosting on " + bound + "; " + m.oneSeat() + ", so others can only spectate"
}

// BotError is why AddBot refuses whatever it is asked: a join being dialed, a run
// that spectates or a scenario seating one player, which the menu's rows say too
func (c Control) BotError() error {
	switch {
	case c.m.dialing.Load():
		return errors.New("a join is already being dialed")
	case c.m.world.Watches():
		return errors.New("a run that spectates holds no place a bot could play from")
	}
	return botRefused(*c.m.scenario)
}

func (c Control) AddBot(graph string) error {
	if err := c.BotError(); err != nil {
		return err
	}
	specs, err := BotSpecs(cmp.Or(graph, "1"))
	if err != nil {
		return err
	}
	if len(specs) == 0 {
		return errors.New("no bots to add; name a count of 1 or more")
	}
	for _, spec := range specs {
		if err := c.m.addSeatLocked(spec); err != nil {
			return err
		}
	}
	return nil
}

func (c Control) ChangeScenario(name string) (bool, error) {
	return c.m.changeScenarioLocked(name)
}

// The embedded scenario answers to the name fighter, which is how a row restarts it,
// and one started by a path below scenario/ to that path, as the list names it.
func (c Control) Scenarios() ([]string, string) {
	o := c.m.run.Resources()
	names, current := resource.Scenarios(o), c.m.scenario.Shown()
	if c.m.scenario.Name != resource.EmbeddedLabel && o.Provided == nil && slices.Contains(names, o.Scenario) {
		current = o.Scenario
	}
	return names, current
}

// Validate before teardown; a different scenario needs a new run and metric set.
// Caller holds updateMutex.
func (m *Membership) changeScenarioLocked(name string) (bool, error) {
	// The session's rule first: it holds whatever shape this runtime is, and it is
	// the more useful of the two answers to a participant that asked.
	port := m.sessionTransportLocked()
	if port != nil && !m.world.IsSessionCoordinator() {
		return false, errors.New("only the host can change a live session's scenario")
	}
	if mode := m.run.Mode(); mode != config.ModePlay {
		return false, fmt.Errorf("%s mode has no restart loop", mode)
	}
	// A scenario received from a coordinator answers its own name and no other.
	o := m.run.Resources()
	o.Scenario, o.Embedded = name, false
	if o.Provided != nil && o.Provided.Name != name {
		o.Provided = nil
	}
	sc, err := resource.ValidateScenario(o)
	if err != nil {
		return false, err
	}
	if sc.Digest() == m.scenario.Digest() {
		return false, nil // already running these bytes; the caller resets instead
	}
	if err := m.PlayersFit(sc); err != nil {
		return false, err
	}
	if m.opening != nil {
		return false, errOpening
	}
	req := &RestartAsk{Scenario: name}
	if port != nil {
		// The doors the next run reopens: those this one opened, else the address it
		// declared for taking the session over. A run with neither has none to offer,
		// and saying so is better than sending its peers to an address that stopped
		// answering; its own bots need none, the next run reseats them.
		req.Host = m.cfg.HostAddress
		if req.Host == "" {
			req.Host = m.reach.DeclaredAddr()
		}
		if req.Host == "" && (!m.seatsOnly() || m.sessionRoleLocked() == roleKept) {
			return false, errors.New("this participant has no address its session can return to")
		}
		req.Migrate, req.NoCheats = !m.authority.Fixed(), m.cfg.NoCheats || m.wiring.SessionNoCheats
		req.Listing = m.cfg.Listing
		m.tunnelMu.Lock()
		if m.game != nil {
			req.Routed = m.game.Held()
		}
		m.tunnelMu.Unlock()
		m.sessionMu.Lock()
		if m.underivedLocked() == "" { // else the next run derives its own, off this lock
			req.Door = m.doorVerifierLocked()
		}
		// A ticket's gate has no verifier to go by, and a run with no address reopens nothing
		req.KeepsGate = m.keepsGate && req.Host != "" && (req.Door != nil || !m.gatedLocked())
		m.sessionMu.Unlock()
	}
	if !m.run.ReplaceWith(req) {
		return false, scribe.ErrRunReplaced
	}
	if port != nil {
		// Said before this run's transport goes, because afterwards there is nobody
		// to say it to. All it carries is the doors to come back to: the offer a
		// participant is given when it redials names what is being played.
		port.Broadcast(uint8(network.MsgSessionRestart), []byte(req.Host))
	}
	m.log.Info("app", "msg", "scenario change requested",
		"scenario", sc.Name, "digest", sc.Short(), "host", req.Host)
	return true, nil
}

// receiveSessionRestart follows the session to where its host reopens it, at the doors a
// notice lists: the first host's stay where this run joined it, whatever they bind, and a
// successor, whose address the chain names as a redial reads it, is dialed there at the
// first door it lists. Called under the world lock; the restart loop consumes the request.
func (m *Membership) receiveSessionRestart(from uint32, notice string) {
	if m.run.Mode() != config.ModePlay || !m.sessionRoleLocked().joined() {
		return // a coordinator hears its own broadcast back on a mesh; a driven run has no loop
	}
	addr, moved := m.sessionChain().Lookup(link.PeerID(from))
	if doors, _, err := config.HostDoors(notice); moved && err == nil && len(doors) != 0 {
		host, _, _ := net.SplitHostPort(addr) // the chain's, held to one (network.ChainAddr)
		addr = doors[0].At(host).Dialable()
	}
	if m.run.ReplaceWith(&RestartAsk{Rejoin: true, Join: addr}) {
		m.ctx.SetStatusMessage("Session restarting; rejoining "+link.Shown(cmp.Or(addr, m.cfg.JoinAddress))+"...", parameter.StatusProgress)
		m.log.Info("session", "msg", "session restarting", "authority", from, "dial", addr)
	}
}

// joinLocked dials target while this run plays on, showing its door phrase where one
// is given, and replaces the run only once the host has admitted it: a refusal leaves
// the game, and the run's own phrase, as they were. A run left alone by its session may
// join another, and so may one whose session is its own bots', which the next run seats
// in the new one. Caller MUST hold updateMutex.
func (m *Membership) joinLocked(target, phrase string) error {
	return m.joinSessionLocked(target, phrase, 0, 0, "", nil)
}

// spectateLocked is joinLocked for a session this run only watches, looking from
// slot first: the run it replaces closes its own session, bots and journal with it.
// Caller MUST hold updateMutex.
func (m *Membership) spectateLocked(target string, slot uint8) error {
	if e, err := link.ParseEndpoint(target); err == nil && e.Scheme == link.SchemeSite {
		return errors.New("a site makes sessions to join; spectate one by its own link")
	}
	return m.joinSessionLocked(target, "", 0, 0, "", &slot)
}

// sessionRole is what a run is to its session, read from what the session wrote
// rather than kept beside it. A guest that took the term over hosts at its own
// port, which takes joins as the first host's did, until :host opens the door it
// names; from then on it is a host like the one that opened the session.
type sessionRole uint8

const (
	roleSolo      sessionRole = iota // in no session
	roleSeats                        // in one it opened for its own bots, with no door
	roleHost                         // coordinating one others can join
	roleServer                       // coordinating one it plays no part in
	roleGuest                        // in one it joined
	roleLeft                         // in one it joined, which has nobody left but its own bots
	roleSuccessor                    // coordinating one it joined, at its own port
	roleKept                         // coordinating, with its -relay door alone, players behind it as it forked (keptLocked)
	roleViewer                       // watching one it holds no place in
)

const inSession = "this run is already in a session"

// sessionRoles is why each role refuses :join, :host and :leave, empty where it
// takes them.
var sessionRoles = [...]struct{ join, host, leave string }{
	roleSolo:      {"", "", "this run is in no session"},
	roleSeats:     {"", "", "this run's session holds only its own bots"},
	roleHost:      {inSession, "this run is already hosting", ""},
	roleServer:    {inSession, "this run is already hosting", "a server stays in the session it serves"},
	roleGuest:     {inSession, inSession, ""},
	roleLeft:      {"", inSession, ""},
	roleSuccessor: {inSession, "", ""},
	roleKept:      {inSession, "", ""},
	roleViewer:    {"", "this run spectates a session", ""},
}

func (r sessionRole) joined() bool { return r == roleGuest || r == roleLeft }

// sessionRoleLocked is the role this run holds now. Caller MUST hold updateMutex.
func (m *Membership) sessionRoleLocked() sessionRole {
	m.sessionMu.Lock()
	opened := m.midRunPort != nil
	m.sessionMu.Unlock()
	switch {
	case m.run.Mode().Serves():
		return roleServer
	case m.sessionTransportLocked() == nil:
		return roleSolo
	case m.world.Watches():
		return roleViewer
	case m.cfg.JoinAddress != "" && m.world.IsSessionCoordinator():
		return roleSuccessor
	case m.cfg.JoinAddress != "" && m.seatsOnly():
		return roleLeft
	case m.cfg.JoinAddress != "":
		return roleGuest
	case opened && m.relaySeatingLocked() == seatKept && slices.ContainsFunc(m.worldRosterLocked(), func(p network.RosterEntry) bool {
		return p.ID != link.PeerID(m.world.LocalParticipant()) && p.Holder == 0
	}):
		return roleKept
	case opened && m.cfg.HostAddress == "":
		return roleSeats
	}
	return roleHost
}

func (m *Membership) joinErrorLocked() error {
	if mode := m.run.Mode(); mode != config.ModePlay {
		return fmt.Errorf("%s mode has no restart loop", mode)
	}
	if why := sessionRoles[m.sessionRoleLocked()].join; why != "" {
		return errors.New(why)
	}
	if m.opening != nil {
		return errOpening
	}
	if m.dialing.Load() {
		return errors.New("a join is already being dialed")
	}
	return nil
}

// joinSessionLocked dials target off the lock, a site's new session where it names
// one, and replaces this run with one in that session: playing in it, or only
// watching it from the slot watch names. Caller MUST hold updateMutex.
func (m *Membership) joinSessionLocked(target, phrase string, players, bots int, scenario string, watch *uint8) error {
	if err := m.joinErrorLocked(); err != nil {
		return err
	}
	entering := func(s config.Membership, target string) (config.Membership, error) {
		s, err := Joining(s, target, phrase)
		if err == nil && watch != nil {
			s = Watching(s, *watch)
		}
		return s, err
	}
	doing, failed, ask := "Joining ", "Join failed: ", RestartAsk{Press: true, JoinPhrase: phrase}
	if watch != nil {
		doing, failed, ask = "Spectating ", "Spectate failed: ", RestartAsk{Watch: true, Follow: *watch}
	}
	// A site is asked for a session off the lock, since it answers once the pod is up.
	site, err := link.ParseEndpoint(target)
	next, wire, base := *m.cfg, *m.wiring, m.run.JoinBase()
	switch {
	case err != nil:
	case site.Scheme != link.SchemeSite:
		if next, err = entering(*m.cfg, target); err == nil {
			err = base.ValidateWith(next)
		}
	case phrase != "":
		err = errors.New("a session a site makes takes no passphrase; join with none")
	}
	if err != nil {
		return err
	}
	if !m.dialing.CompareAndSwap(false, true) {
		return errors.New("a join is already being dialed")
	}
	// Progress rather than a notice: a site answers once its session's pod is up.
	if site.Scheme == link.SchemeSite {
		m.ctx.SetStatusMessage("Requesting a session from "+site.Addr+"...", parameter.StatusProgress)
	} else {
		m.ctx.SetStatusMessage(doing+link.Shown(target)+"...", parameter.StatusProgress)
	}
	m.log.Info("session", "msg", "join requested", "target", target, "watch", watch != nil)
	core.Go(func() {
		defer m.dialing.Store(false)
		door, err := target, error(nil)
		if site.Scheme == link.SchemeSite {
			var pin link.DoorPin
			if door, pin, err = network.RequestSession(site.Addr, players, bots, scenario, m.wiring.SignIns.Token(site.Addr)); err == nil {
				m.ctx.SetStatusMessage(doing+link.Shown(door)+"...", parameter.StatusProgress)
				if next, err = entering(next, door); err == nil {
					err = base.ValidateWith(next)
				}
			}
			next.DoorPin = pin
		}
		var d *JoinDial
		if err == nil {
			d, err = DialJoin(next, wire, base, m.log)
		}
		ask.Join, ask.Dialed, ask.DoorPin, ask.JoinKeys = door, d, next.DoorPin, next.PhraseKeys
		switch {
		case err != nil:
			m.log.Warn("session", "msg", "join failed; playing on", "target", target, "error", err.Error())
			m.ctx.SetStatusMessage(failed+err.Error(), parameter.StatusAlert)
		case !m.run.ReplaceWith(&ask):
			d.Abandon(errors.New("the run that dialed is being replaced"))
		default:
			return
		}
		if phrase != "" {
			next.ForgetKeys() // the join's own, which nobody takes up
		}
	})
	return nil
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
	ctx, cancel := context.WithCancel(context.Background())
	t := &network.DoorTunnel{Router: dial, Session: m.cfg.SessionName, Public: public, Resumes: resumes, Trust: m.cfg.Trust,
		Game: func() network.GameState { return m.routedGame(capacity) },
		Said: func(text string) { core.Go(func() { m.Announce(text) }) }}
	m.wiring.Routed = network.DoorName{}
	m.tunnelMu.Lock()
	m.game, m.gameStop = t, cancel
	m.tunnelMu.Unlock()
	m.ctx.SetStatusMessage("Publishing this game through "+router+"...", parameter.StatusProgress)
	published, lost := m.routerDoor("Hosting", router, func(door string) {
		m.keepDoor(store, dial, t)
		m.log.Info("session", "msg", "hosting through a router", "router", router, "door", door, "public", public)
		listed := "; share the link: the game is listed nowhere"
		if public {
			listed = ", listed in the site's lobby"
		}
		m.ctx.SetStatusMessage("Hosting on "+gameLinks(door, t.WebDoor())+listed, parameter.StatusNotice)
	})
	m.doors.Add(1)
	core.Go(func() {
		defer m.doors.Done()
		err := t.Run(ctx, published, func(conn net.Conn) {
			port := m.joinPort()
			if port == nil || port.ServeConn(conn, accept, watch, m.admitLateJoiner) != nil {
				_ = conn.Close()
			}
		}, lost)
		if err != nil {
			// Refused for good: the game is routed no longer, and a run at no other
			// door hosts where nobody can dial, its kept name nothing to resume.
			m.tunnelMu.Lock()
			kept := ""
			if m.game == t {
				m.game, m.gameStop, kept, m.doorKept = nil, nil, m.doorKept, ""
			}
			m.tunnelMu.Unlock()
			cancel()
			if kept != "" {
				_ = m.cfg.DoorStore.Remove(kept)
			}
			if port := m.joinPort(); port != nil {
				port.Unroute()
			}
			m.ctx.SetStatusMessage("Hosting through "+router+" refused: "+err.Error(), parameter.StatusAlert)
		}
	})
}

// joinedLink is the link a run joined or watches at, as its player was given it: the
// address it dialed and the name its session goes by there, which the address holds
// apart (link.Endpoint.Dialable) and a WebSocket route's URL ends with already.
func joinedLink(addr, name string) string {
	if name == "" || strings.HasSuffix(addr, "/"+name) {
		return addr
	}
	return addr + "/" + name
}

// storedDoor is the door of a routed game this process hosted through router that no
// other run holds, newest first, taken and held: kept past a crash, so a host restarted
// within the router's window resumes its name. A garbled document is removed; zero
// where none is kept, a name the router no longer keeps being published anew.
func (m *Membership) storedDoor(store config.PlaceStore, router string) network.DoorName {
	if store == nil {
		return network.DoorName{}
	}
	names, _ := store.Names()
	for _, name := range slices.Backward(names) {
		doc, held, err := store.Hold(name)
		if !held || err != nil {
			continue
		}
		var door storedDoor
		switch {
		case json.Unmarshal(doc, &door) != nil || door.ID != name:
			_ = store.Remove(name)
		case door.Router != router:
			store.Release(name)
		default:
			m.tunnelMu.Lock()
			m.doorKept = name
			m.tunnelMu.Unlock()
			return network.DoorName{ID: door.ID, Resume: door.Resume}
		}
	}
	return network.DoorName{}
}

// storedDoor is a routed game's door as DoorStore keeps it, for the user alone.
type storedDoor struct {
	Router string `json:"router"`
	ID     string `json:"id"`
	Resume string `json:"resume"`
}

// keepDoor stores the name t, the routed game's door, holds, in place of one it held
// under another name, which the router no longer keeps. A door this run closed since
// stores none: closeGame has removed its document by then.
func (m *Membership) keepDoor(store config.PlaceStore, router string, t *network.DoorTunnel) {
	held := t.Held()
	if store == nil || held.ID == "" {
		return
	}
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.game != t {
		return
	}
	if m.doorKept != held.ID {
		if m.doorKept != "" {
			_ = store.Remove(m.doorKept)
		}
		_, _, _ = store.Hold(held.ID) // a door this process kept already, as a rebuilt run's
		m.doorKept = held.ID
	}
	doc, _ := json.Marshal(storedDoor{Router: router, ID: held.ID, Resume: held.Resume})
	if err := store.Store(held.ID, doc); err != nil {
		m.log.Warn("session", "msg", "routed game's door not kept", "error", err.Error())
	}
}

// gameLinks names a routed game's links as its host is shown them: the front door's,
// which a terminal joins by, and the one a page does, where the router names one.
func gameLinks(door, web string) string {
	if door == "" || web == "" {
		return door
	}
	return door + " or " + web + " from a browser"
}

// GameDoor is the link the router named for the game this run routes there, empty
// before one or with none.
func (m *Membership) GameDoor() string {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.game == nil {
		return ""
	}
	return m.game.Door()
}

// openAwayLocked starts who is away from a session this run opens: whom it kept a
// place for, longest first. Who was on the way back to the session it left, or in
// through a relay, stays with that session, as does a place it asked a Wraith there to
// give up: an identity it hands out again is somebody new. Caller holds sessionMu and
// MUST hold updateMutex.
func (m *Membership) openAwayLocked(kept []network.RosterEntry) {
	m.awayOrder, m.yielding, m.returning, m.relayed, m.dropping = m.awayOrderLocked(kept), 0, nil, nil, nil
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
	m.sessionRoster = append([]network.RosterEntry{self}, kept...)
	// The door is this session's own, not one this run left: its phrase's, or what
	// gated the door a scenario change rebuilt this run to reopen.
	m.sessionOffer = network.SessionOffer{Door: m.wiring.Door, Gated: m.wiring.Door != nil}
	m.keepsGate = m.wiring.KeepsGate
	m.wiring.Door, m.wiring.KeepsGate = nil, false
	m.door.Close()
	m.door, m.offered = nil, nil
	m.keepOut = nil
	m.openAwayLocked(kept)
	roster := slices.Clone(m.sessionRoster)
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
		Anchor: m.joinAnchorLocked(), Host: self.ID, Assigned: self.ID,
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

// leaveErrorLocked says why this run cannot leave its session now. Caller MUST hold
// updateMutex.
func (m *Membership) leaveErrorLocked() error {
	if mode := m.run.Mode(); mode != config.ModePlay {
		return fmt.Errorf("%s mode has no loop to leave from", mode)
	}
	if why := sessionRoles[m.sessionRoleLocked()].leave; why != "" {
		return errors.New(why)
	}
	switch {
	case m.dialing.Load():
		return errors.New("a join is already being dialed")
	case m.opening != nil:
		return errOpening
	case m.leaving.Load():
		return errors.New("this run is already leaving its session")
	case m.dismissed.Load() || m.run.Replacing():
		return scribe.ErrRunReplaced
	}
	return nil
}

// leaveLocked asks Loop to take this run out of its session, which it does off the
// world lock: closing a port waits for its handshakes, and they take that lock.
// Caller MUST hold updateMutex.
func (m *Membership) leaveLocked() error {
	if err := m.leaveErrorLocked(); err != nil {
		return err
	}
	// A viewer holds nothing of the session to play on with: its next run is its own.
	if m.world.Watches() {
		if !m.run.ReplaceWith(&RestartAsk{Notice: "Left the session; started a local game"}) {
			return scribe.ErrRunReplaced
		}
		m.log.Info("session", "msg", "viewer left", "tick", m.run.Position().Tick)
		return nil
	}
	m.leaving.Store(true)
	m.ctx.SetStatusMessage("Leaving the session...", parameter.StatusNotice)
	m.log.Info("session", "msg", "leave requested", "tick", m.run.Position().Tick)
	return nil
}

// LeaveSession takes this run out of its session, on :leave or once the session gave
// it up (forked), into one of its own with the world as it stands, ending a freeze the
// session set. Its bots leave first, as when it quits, waiting as Wraiths, and take
// their places back once its door is shut. Runs on Loop, which holds no lock: the port
// it closes waits for handshakes that take the world lock.
func (m *Membership) LeaveSession() {
	loss := m.forkedFor() // read before the reopen clears it
	lost := loss != ""
	bots := m.SeatGraphs()
	m.CloseSeats(true)
	m.closeAudience("The host left the session", false, nil)
	var old engine.NetworkPort
	var doorErr error
	behind := false
	err := m.corrections.Leave(func() error {
		var err error
		m.world.RunSafe(func() { old, behind, err = m.leaveSessionLocked(lost) })
		return err
	})
	// The door the people it kept came in by moves first: closing the port it stood on
	// drops their links, and each redials that door at once.
	if err == nil && behind {
		doorErr = m.reopenRelayDoor(old)
	}
	if port, ok := old.(interface{ Close() error }); ok {
		_ = port.Close()
	}
	m.leaving.Store(false)
	m.announce()
	m.world.RunSafe(func() {
		froze := err == nil && m.ctx.TimeCtl.Holds(engine.HoldFreeze)
		held := (lost || froze) && m.thawLocked()
		if err != nil {
			m.log.Warn("session", "msg", "session not left", "host_lost", lost, "error", err.Error())
		} else {
			m.log.Info("session", "msg", "session left", "tick", m.run.Position().Tick,
				"bots", len(bots), "host_lost", lost, "held", held)
		}
		said, kind := leftNotice(err, loss, held, len(bots) > 0, behind && doorErr == nil)
		if froze {
			kind = parameter.StatusAlert // over the loss it answers, which an alert said
		}
		m.ctx.SetStatusMessage(said, kind)
		if doorErr != nil {
			m.ctx.SetStatusMessage("Relay: "+doorErr.Error(), parameter.StatusAlert) // after, or the notice replaces it
		}
		// Into whichever session the run is in now: the one it could not leave, else its own.
		for _, spec := range bots {
			if err := m.addSeatLocked(spec); err != nil {
				m.log.Warn("app", "msg", "bot not seated", "graph", spec, "error", err.Error())
				m.ctx.SetStatusMessage("Bots: "+err.Error(), parameter.StatusAlert)
			}
		}
	})
}

// forkedFor is what this run's session gave it up for, as its status line says it, and
// empty for a run no session gave up.
func (m *Membership) forkedFor() string {
	switch {
	case !ForkCell(m.world).Load():
		return ""
	case m.placeGone.Load() == uint32(m.authority.Holder()):
		return "Your place in the session is gone"
	case m.world.Resources.Status.Bools.Get("network.relay_lost").Load():
		return "Relay connection lost"
	}
	return "Host connection lost"
}

// leftNotice is what a run says once it plays on in a session of its own: after
// :leave, or after its session gave it up for loss, which is an alert, with the people
// it relayed or without.
func leftNotice(err error, loss string, held, bots, relayed bool) (string, parameter.StatusKind) {
	switch {
	case err != nil && loss != "":
		return loss + ": " + err.Error(), parameter.StatusAlert
	case err != nil:
		return "Leave: " + err.Error(), parameter.StatusAlert
	case loss != "":
		goes, where := "playing on", "in a session of your own"
		if held {
			goes = "paused"
		}
		if relayed {
			where = "with the players you relay"
		}
		return loss + "; " + goes + " " + where, parameter.StatusAlert
	case bots:
		return "Left the session; playing on with your bots", parameter.StatusNotice
	}
	return "Left the session; playing on alone", parameter.StatusNotice
}

// leaveSessionLocked reopens the world in a session of this run's own, lost where the one
// it was in gave it up, and forgets that one, whose transport it returns for the caller to
// close off the lock, and whether a person behind this run goes on with it (keptLocked).
// Caller MUST hold updateMutex.
func (m *Membership) leaveSessionLocked(lost bool) (engine.NetworkPort, bool, error) {
	// A run being replaced is not left: what replaces it decides where it goes.
	if m.dismissed.Load() || m.run.Replacing() {
		return nil, false, scribe.ErrRunReplaced
	}
	m.takeOwnPlaceLocked()
	old, roster := m.sessionTransportLocked(), m.worldRosterLocked()
	local := link.PeerID(m.world.LocalParticipant())
	session := leftSession{m.cfg.SessionName, m.firstTermKey()}
	kept, carried, behind := m.keptLocked(roster, local, lost)
	// Nothing names the session left: not the address a restart would go back to,
	// nor the name the next one would answer to, nor the ceiling it was opened with,
	// nor its refusal of cheats. The -relay door alone answers to that name, for the
	// people it kept. A gate in flight reads its offer under the session lock alone,
	// so they change under it.
	left := struct {
		join, host, name string
		players          int
		noCheats         bool
	}{m.cfg.JoinAddress, m.cfg.HostAddress, m.cfg.SessionName, m.wiring.SessionPlayers, m.wiring.SessionNoCheats}
	m.sessionMu.Lock()
	m.cfg.JoinAddress, m.cfg.HostAddress, m.cfg.SessionName, m.wiring.SessionPlayers = "", "", "", 0
	m.wiring.SessionNoCheats = false
	m.sessionMu.Unlock()
	m.ctx.SessionNoCheats.Store(false)
	// The place the run left stays that session's, for a return to it; the one it
	// opens issues its own.
	prior := m.place.Swap(nil)
	if err := m.openSessionLocked(kept); err != nil {
		m.place.Store(prior)
		m.sessionMu.Lock()
		m.cfg.JoinAddress, m.cfg.HostAddress, m.cfg.SessionName, m.wiring.SessionPlayers = left.join, left.host, left.name, left.players
		m.wiring.SessionNoCheats = left.noCheats
		m.sessionMu.Unlock()
		m.ctx.SessionNoCheats.Store(left.noCheats)
		for _, c := range carried {
			m.places.forget(c)
		}
		return nil, false, err
	}
	m.letGo(prior)
	m.places.keepFor(carried, m.firstTermKey())
	for _, sys := range m.world.Systems() {
		if s, ok := sys.(interface{ LeaveSession() }); ok {
			s.LeaveSession()
		}
	}
	m.reach.Close()
	if behind {
		// Before the session is anyone's to dial. A game it routed is over.
		m.tunnelMu.Lock()
		m.returnDoor = &session
		m.tunnelMu.Unlock()
		m.closeGame(false)
	} else {
		m.CloseDoor(false)
	}
	// Every link the drops were for closes unread with the port.
	m.seatsMu.Lock()
	m.dropped = nil
	m.seatsMu.Unlock()
	// Gone from this world, or waiting in it, before an identity is handed out again:
	// one of theirs given to a bot would be the participant a departure still
	// pending removes.
	m.dropAbandonedLocked(roster, kept, local)
	m.scheduler.SettleLocked()
	return old, behind, nil
}

// keptLocked is whose places a run that leaves its session goes on with: it is the authority
// of those behind it, and follows who is ahead. On :leave it keeps its bots' alone. A fork,
// lost, is that authority once its way up is gone: it keeps theirs too, with their bots', its
// -relay door takes back them alone by their keys (returnDoor), and nobody else is let in or
// shown the session until its player's :host. Caller MUST hold updateMutex.
func (m *Membership) keptLocked(roster []network.RosterEntry, local link.PeerID, lost bool) (kept []network.RosterEntry, carried []*place, behind bool) {
	// Authoring for those not behind it is a take-over, which shares an address and waits for
	// a player's word: where the session migrates, every place is kept for that :host. A run
	// with no loop opens no session to keep a place in, and takes nobody back (forked).
	all := lost && !m.fixedAuthority()
	for _, p := range roster {
		whose := cmp.Or(p.Holder, p.ID) // a bot goes with its holder
		switch {
		case p.ID == local:
			continue
		case whose == local:
			// Under a key of its own: the one it left under stays the left session's
			c := m.places.carry(p.Key)
			if c == nil {
				continue // no bot of this run's, whatever its holder told the host
			}
			p.Key, carried = c.id(), append(carried, c)
		case all:
		case lost && m.behindLocked(whose):
			behind = true
		default:
			continue
		}
		p.Away = true
		kept = append(kept, p)
	}
	return kept, carried, behind
}

// behindLocked reports a person behind this run at a -relay door it serves: carried here on
// their own link or on that of one whose own door takes them back, however long they have
// waited in silence, or passed on until a moment ago. The authority it lost and the relay
// it joined through are ahead of it. Caller MUST hold updateMutex.
func (m *Membership) behindLocked(id link.PeerID) (behind bool) {
	m.tunnelMu.Lock()
	door := m.relayBound != "" || m.tunnelStop != nil
	m.tunnelMu.Unlock()
	if !door || id == m.authorityID() || id == m.joinedThrough {
		return false
	}
	m.linksLocked(func(l relayLinks) { behind = l.Carrier(uint32(id)) != 0 || l.Relays(uint32(id)) })
	return behind
}

// SessionTransport returns the attached endpoint, nil when this run has none. The
// question is whether a transport exists, not whether a peer is on it: a host
// waiting alone is in a session and a second :host would open a second one.
func (m *Membership) SessionTransport() engine.NetworkPort {
	var port engine.NetworkPort
	m.world.RunSafe(func() { port = m.sessionTransportLocked() })
	return port
}

// sessionTransportLocked is the same read for a caller that holds the world lock.
// Caller MUST hold updateMutex.
func (m *Membership) sessionTransportLocked() engine.NetworkPort {
	if r := m.world.Resources.Network; r != nil {
		return r.Port
	}
	return nil
}

// SessionSummary is a one-line description of what this run is part of.
func (m *Membership) SessionSummary() string {
	var out string
	m.world.RunSafe(func() { out = m.sessionSummaryLocked(true) })
	return out
}

// LoggedSummary is SessionSummary as a served run logs it: the passphrase, the links
// and the doors `:session` shows its own player are counted or left out, since a
// fleet's log is published, and a door or a private game's link reaches a player.
func (m *Membership) LoggedSummary() string {
	var out string
	m.world.RunSafe(func() { out = m.sessionSummaryLocked(false) })
	return out
}

// sessionSummaryLocked is the line for the operator command path, shown, or for the
// log. Caller MUST hold updateMutex.
func (m *Membership) sessionSummaryLocked(shown bool) string {
	if m.sessionTransportLocked() == nil {
		if !config.SocketNetwork {
			return "Solo run; :join <link> joins a session"
		}
		return "Solo run; :host <addr> opens it to participants, :join <target> joins one"
	}
	if roster := m.world.Resources.Player; m.world.Watches() {
		watched := "the session"
		if shown {
			watched = joinedLink(link.Shown(m.cfg.JoinAddress), m.cfg.SessionName)
		}
		line := fmt.Sprintf("Spectating %s, tick %d: %d player(s)", watched, m.run.Position().Tick, roster.Count())
		if roster.Viewed() != 0 {
			line += fmt.Sprintf(", following slot %X", roster.ViewSlot())
		}
		if m.showed != nil {
			line += " in its player domain"
		}
		return line + "; :spectate <slot> follows another, :leave starts a local game"
	}
	peers := m.world.Resources.Status.Ints.Get("network.peers").Load()
	participant := m.world.LocalParticipant()
	// A guest that took the term over hosts at the address it declared, which its
	// session dials, not the one it dialed. A harness binds no address, so the word
	// stands alone rather than trailing a blank.
	role := m.sessionRoleLocked()
	where, addr := "hosting", cmp.Or(m.cfg.HostAddress, m.reach.DeclaredAddr())
	switch {
	case role.joined():
		where, addr = "joined", ""
		if shown {
			addr = joinedLink(m.cfg.JoinAddress, m.cfg.SessionName)
		}
	case role == roleSeats || role == roleKept:
		where, addr = "of its own, no door open", ""
		if role == roleKept {
			where = "of its own with the players it relays, no door open to others"
		}
		if config.SocketNetwork {
			where += " (:host <addr> opens it)"
		}
	}
	if addr != "" {
		where += " " + addr
	}
	m.tunnelMu.Lock()
	if m.game != nil && m.game.Door() != "" {
		routed := ""
		if shown {
			routed = " at " + gameLinks(m.game.Door(), m.game.WebDoor())
		}
		where += ", routed" + routed + " (" + cmp.Or(m.cfg.Listing, config.ListingPrivate) + ")"
	}
	m.tunnelMu.Unlock()
	if fp := link.Fingerprint(m.cfg.TLS); fp != "" && !role.joined() {
		where += " (certificate " + fp + ")"
	}
	m.sessionMu.Lock()
	takes := m.cfg.Passphrase != "" && (!m.keepsGate || m.cfg.PassphraseForJoin) // the session's phrase
	m.sessionMu.Unlock()
	if takes && !role.joined() {
		phrase := "set"
		if shown {
			phrase = m.cfg.Passphrase
		}
		where += " (passphrase " + phrase + ")"
	}
	slot := m.world.Resources.Player.LocalSlot()
	cursor := fmt.Sprintf("slot %d", slot)
	if slot == parameter.NoPlayerSlot {
		cursor = "no cursor"
	}
	reg := m.world.Resources.Status
	// The D-14 latch is a fact about the run rather than a thing to watch
	latch := "map open"
	if reg.Bools.Get("network.map_latched").Load() {
		latch = "map latched"
	}
	// The policy by the word a host names it with: what losing the host does here.
	policy := AuthorityMigrate
	if m.fixedAuthority() {
		policy = AuthorityHost
	}
	line := fmt.Sprintf("Session %s, peer %d (%s), %d peer link(s), tick %d, %s, authority %s",
		where, participant, cursor, peers, m.run.Position().Tick, latch, policy)
	if viewers, _ := m.Audience(); viewers > 0 {
		line += fmt.Sprintf(", %d spectator(s)", viewers)
	}
	if m.ctx.SpectatePlayer.Load() {
		line += ", spectate domain " + parameter.SpectateDomainPlayer
	}
	if m.authority != nil {
		if s := m.authority.Summary(); s != "" {
			line += "; " + s
		}
	}
	// Reachability, which is what decides whether losing the authority moves the
	// session or forks it. The chain is the address book a survivor dials down, so
	// its size is how many peers can be reached at all.
	if n := reg.Ints.Get("network.chain").Load(); n > 0 {
		line += fmt.Sprintf(", %d confirmed reachable", n)
	}
	switch doors := m.sessionChain().Doors(); {
	case len(doors) > 0 && shown:
		line += ", relaying at " + link.PlainLine(strings.Join(doors, " "), link.PlainLineMax)
	case len(doors) > 0:
		line += fmt.Sprintf(", relaying at %d door(s)", len(doors))
	}
	if reg.Bools.Get("network.listening").Load() {
		line += ", listening"
	}
	// A survivor a relay carries walks with no loss of its own to report
	switch loss, lost := m.forkedFor(), reg.Bools.Get("network.host_lost").Load(); {
	case loss != "":
		return line + "; " + loss + "; continuing locally from the last authoritative state"
	case reg.Bools.Get("network.relay_lost").Load():
		return line + "; " + noticeCutOff
	case lost || m.authority != nil && m.authority.Migrating():
		return line + "; " + m.waitNotice()
	}

	// The operating point is read off the published cells: this holds the world lock, which
	// the scheduler takes inside its own, so asking it here could deadlock. A run with no
	// peer link has none, nor one whose every link is to a bot of its own in this process.
	if peers == 0 || m.world.Session().SeatsOnly {
		return line
	}
	// The link line is what the badge collapses: the slowest link's round trip,
	// variation and delivery rate with the peer it belongs to, and the worst loss.
	if rtt := reg.Ints.Get("network.link_rtt_ms").Load(); rtt > 0 {
		line += fmt.Sprintf("; slowest link %s ±%dms, %sB/s (peer %d), loss up to %d%%",
			status.FormatLatency(rtt),
			reg.Ints.Get("network.link_jitter_ms").Load(),
			status.FormatCount(reg.Ints.Get("network.link_bps").Load()),
			reg.Ints.Get("network.link_peer").Load(),
			reg.Ints.Get("network.link_loss_pct").Load())
	}
	cadence := reg.Ints.Get("snapshot.cadence_ticks").Load()
	if cadence == 0 { // a guest publishes none, and says a breach of its own
		if reg.Bools.Get("snapshot.cadence_floor_breached").Load() {
			line += fmt.Sprintf("; BELOW THE CONVERGENCE FLOOR, no authoritative world for %d ticks",
				reg.Ints.Get("snapshot.cadence_keyframe_age_ticks").Load())
		}
		return line
	}
	links := reg.Ints.Get("snapshot.cadence_links").Load()
	state := "nominal"
	switch {
	case reg.Bools.Get("snapshot.cadence_floor_breached").Load():
		state = "BELOW THE CONVERGENCE FLOOR"
	case reg.Bools.Get("snapshot.cadence_constrained").Load():
		state = fmt.Sprintf("constrained on %d of %d", reg.Ints.Get("snapshot.cadence_constrained_links").Load(), links)
	}
	// Keyframe period in ticks only: the floor it is checked against is stated in
	// ticks. Uplink and floor are totals over the links the plan covers.
	return line + fmt.Sprintf(
		"; cadence %d ticks, keyframe %d ticks, uplink %sB/s over %d link(s), floor %sB/s, %s",
		cadence,
		reg.Ints.Get("snapshot.cadence_keyframe_period_ticks").Load(),
		status.FormatCount(reg.Ints.Get("snapshot.cadence_uplink_bps").Load()),
		links,
		status.FormatCount(reg.Ints.Get("snapshot.cadence_floor_bps").Load()),
		state)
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
	run := offer.Anchor.Anchor.Run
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
		for _, sys := range m.world.Systems() {
			if p, ok := sys.(interface {
				PendingAfter(uint64) []event.WireBatch
				AuthorityStandsAt(uint64) bool
			}); ok && (at.Tick == tick || p.AuthorityStandsAt(tick)) {
				batches, stood = p.PendingAfter(tick), true
			}
		}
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
	i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id })
	if i < 0 {
		m.sessionMu.Unlock()
		return
	}
	p := &event.ParticipantJoinedPayload{Participant: uint32(id), Slot: slot, Holder: uint32(m.sessionRoster[i].Holder),
		Bot: m.sessionRoster[i].Bot, Key: m.sessionRoster[i].Key, Name: m.sessionRoster[i].Name, Record: m.world.CursorRecord(uint32(id), slot)}
	_, back := m.returning[id]
	delete(m.returning, id)
	delete(m.relayed, id)
	m.sessionRoster[i].Away = false
	m.awayOrder = slices.DeleteFunc(m.awayOrder, func(away link.PeerID) bool { return away == id })
	m.sessionMu.Unlock()
	if m.authority != nil {
		m.authority.NoteJoined(id)
	}
	m.world.PushEventFull(event.EventParticipantJoined, p, event.OriginSession, core.DomainPlayer)
	if back {
		m.linksLocked(func(l relayLinks) { l.RelayReturned(uint32(id)) })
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
	if !m.sessionOffer.CarriesSnapshot() || m.sessionOffer.SnapshotTick == 0 {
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
	if !m.sessionOffer.Held {
		return
	}
	m.world.RunSafe(func() {
		switch {
		case m.sessionOffer.Start:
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
		m.world.RunSafe(func() {
			for _, sys := range m.world.Systems() {
				if d, ok := sys.(interface{ DrainPeers() }); ok {
					d.DrainPeers()
				}
			}
		})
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
func (m *Membership) observedSessionTick() uint64 {
	var newest uint64
	m.world.RunSafe(func() {
		for _, sys := range m.world.Systems() {
			if e, ok := sys.(interface{ NewestPeerEpoch() uint64 }); ok {
				if n := e.NewestPeerEpoch(); n > newest {
					newest = n
				}
			}
		}
	})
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
	m.world.RunSafe(func() {
		for _, sys := range m.world.Systems() {
			if r, ok := sys.(interface{ ReportJoinLag(uint64) }); ok {
				r.ReportJoinLag(ticks)
			}
		}
	})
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
