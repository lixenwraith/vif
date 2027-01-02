package membership

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/app/internal/scribe"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/status"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// Control is the membership's half of the operator's mode.Session: hosting, joining
// and leaving, the scenario, the bots this run holds and the players its host may
// drop. Its caller holds the world lock.
type Control struct{ m *Membership }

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
func (c Control) Bots() []parameter.BotSeat { return c.m.botSeats() }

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
func (c Control) BotGraphs() []parameter.BotGraph {
	if now := time.Now(); now.Sub(c.m.botGraphsAt) >= time.Second { // [wall] a menu's refresh
		c.m.botGraphs, c.m.botGraphsAt = resource.BotGraphs(c.m.run.Resources(), *c.m.scenario), now
	}
	return c.m.botGraphs
}
func (c Control) HostError() error  { return c.m.hostErrorLocked() }
func (c Control) JoinError() error  { return c.m.joinErrorLocked() }
func (c Control) Leave() error      { return c.m.leaveLocked() }
func (c Control) LeaveError() error { return c.m.leaveErrorLocked() }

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

func (c Control) DropPlayer(slot int) error {
	if slot < 0 || slot >= parameter.MaxPlayers {
		return errors.New("invalid player slot")
	}
	return c.m.dropPlayerLocked(c.m.world.Resources.Player.Slot(uint8(slot)))
}

func (c Control) RemovePlayer(entity core.Entity) error {
	return c.m.dropPlayerLocked(entity)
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
		req.Routed, _ = m.gameName()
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

// joinedLink is the link a run joined or watches at, as its player was given it: the
// address it dialed and the name its session goes by there, which the address holds
// apart (link.Endpoint.Dialable) and a WebSocket route's URL ends with already.
func joinedLink(addr, name string) string {
	if name == "" || strings.HasSuffix(addr, "/"+name) {
		return addr
	}
	return addr + "/" + name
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
	if door, web := m.GameDoor(); door != "" {
		routed := ""
		if shown {
			routed = " at " + gameLinks(door, web)
		}
		where += ", routed" + routed + " (" + cmp.Or(m.cfg.Listing, config.ListingPrivate) + ")"
	}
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
