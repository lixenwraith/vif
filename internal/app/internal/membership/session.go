package membership

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

var ErrSessionCanceled = errors.New("network session canceled")

// ErrSessionSignaled is a cancel the process was told to make: it quits even a
// run that a failed :join would otherwise replace with a solo one.
var ErrSessionSignaled = fmt.Errorf("%w by a signal", ErrSessionCanceled)

// errSessionHandoff refuses a join that arrived while the session was electing a
// new authority. A joiner retries against the authority that emerges: half-admitting
// it into a term that is about to end is the one outcome that would leave a
// participant in a session nobody owns.
var errSessionHandoff = &network.Refusal{Code: network.RefusalHandoff, Reason: "session authority is changing"}

// errNotHosting refuses a join at the port of a guest that does not author its
// session: only the participant holding the term admits anybody.
var errNotHosting = &network.Refusal{Code: network.RefusalUnknown, Reason: "this participant does not host its session"}

// errSessionStarting refuses a dial that lands in the window between the startup
// lobby closing and the mid-run gate opening, which a dialer retries for the same
// reason it retries errSessionHandoff.
var errSessionStarting = &network.Refusal{Code: network.RefusalStarting, Reason: "session is starting"}

// sessionEnding refuses a dial at a session that is ending: its host is leaving it,
// or an allocated host drains on a termination signal, as an update takes it down,
// or has expired. Unlike errSessionStarting it is never retried, and vif-router
// gives a join to a draining pod the same answer without reaching it.
func sessionEnding(why string) error {
	return &network.Refusal{Code: network.RefusalEnding, Reason: "session is ending: " + why}
}

// ErrSessionExpired ends a lobby whose allocated window closed before a guest
// reached it. It is a clean end rather than a failure — the session did what it was
// told to do with a slot nobody claimed — so the caller reports it and exits zero.
var ErrSessionExpired = errors.New("session lifetime expired")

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

// sessionAcceptor is the join handshake this run serves as its session's coordinator:
// at a door, which asks a dial the session's credential, and on its bots' in-process
// streams, which are the run's own and ask none, a pass included: its bots keep theirs
// between them, and a pass seats one. admit takes or refuses a dial before anything is
// allocated for it.
func (m *Membership) sessionAcceptor(admit func(net.Addr) error, door bool) func(net.Conn) (link.PeerID, error) {
	c := network.Coordinator{
		Preview: m.previewParticipant,
		Assign:  m.assignParticipant,
		Release: m.releaseParticipant,
		Admit:   admit,
		Report: func(id link.PeerID, r network.JoinerReport) error {
			return m.noteJoinerReport(id, r, m.wayHolder(door))
		},
		Prepared:    m.showJoinerPrepared,
		Name:        m.cfg.SessionName,
		Authority:   m.firstTermKey,
		Binding:     network.LeafBinding(m.cfg.TLS),
		Scenario:    m.scenarioBody,
		PressWindow: m.wiring.ReadyPeriod,
	}
	if door {
		c.Passphrase, c.Gated, c.Pass = m.passphraseDoor, m.gated, m.checkPass
		c.Ticket, c.Leaves = m.ticketHook(network.AdmitPlay), m.ticketLeaves()
	}
	return network.HostAcceptor(c, network.DefaultConfig().ConnectTimeout)
}

// wayHolder is the holder a joiner names on the way it came in by: none at a door, this
// run on a stream of its own bots'. It is read as the report arrives, since seatLink
// builds a stream's acceptor under the world lock.
func (m *Membership) wayHolder(door bool) link.PeerID {
	if door {
		return 0
	}
	return link.PeerID(m.localParticipant())
}

// showJoinerPrepared tells this run's player who is about to join: a dialer whose
// world is built and whose player has the ready period to press in. Nothing stands
// for it on the map, since its place is assigned at the press.
func (m *Membership) showJoinerPrepared(addr net.Addr) {
	m.ctx.SetStatusMessage("A player at "+addr.String()+" is ready to join; waiting for their press", parameter.StatusNotice)
}

// admitHosted is a guest's port admitting a dial: it does once this run holds the
// term, or while its player relays for others, when a dropped guest rejoins its host
// through this run as at a -relay door; both spend the budget a host's door does,
// and while the term moves it refuses as that door would.
func (m *Membership) admitHosted(addr net.Addr) error {
	switch st := m.authority.State(); {
	case st.Migrating:
		return errSessionHandoff
	case st.Authoring(), st.Term > 0 && !st.Fork && m.ctx.Relaying.Load():
		return m.admissions.Admit(addr)
	}
	return errNotHosting
}

// Serve only the immutable scenario this run holds; another scenario needs a new run.
// Deflating it is most of what a request costs, so its handshakes share one body.
func (m *Membership) scenarioBody(digest string) ([]byte, error) {
	if digest != m.scenario.Digest() {
		return nil, fmt.Errorf("this session plays %s (%s), not %s",
			m.scenario.Shown(), m.scenario.Short(), shortDigest(digest))
	}
	d := &m.deflated
	d.once.Do(func() { d.body, d.err = m.scenario.MarshalCompressed() })
	if d.err != nil {
		return nil, d.err
	}
	m.log.Info("app", "msg", "scenario served",
		"scenario", m.scenario.Name, "digest", m.scenario.Short(), "bytes", len(d.body))
	return d.body, nil
}

// shortDigest trims a digest for a message; one from a peer may be anything at all.
func shortDigest(d string) string { return cmp.Or(link.PlainLine(d, 12), "nothing") }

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

// SessionCapacity is how many guests this host will ever hold, excluding itself:
// `-players` and the scenario's max_players are ceilings only, the lower holding, and
// unset `-players` means the whole roster; what the lobby waits for is lobbyQuorum.
// The subtraction is the one difference between the shapes: an interactive host holds
// a cursor itself, a dedicated one a roster entry and no slot on the map.
func (m *Membership) SessionCapacity() int {
	n := m.playersSet()
	if n <= 0 {
		n = parameter.MaxPlayers
	}
	n = min(n, m.scenario.MaxPlayers)
	if m.run.Mode().Serves() {
		return n
	}
	return n - 1
}

// playersSet is the `-players` this run's session was opened with, zero for none:
// its own as that session's host, else the one the offer it joined on carried.
func (m *Membership) playersSet() int { return cmp.Or(m.cfg.Participants, m.wiring.SessionPlayers) }

// playerCapacity is the cursor ceiling `-players` names. SessionCapacity is its
// guest half; an interactive host drives the one that is left, a dedicated one
// drives none.
func (m *Membership) playerCapacity() int {
	if m.run.Mode().Serves() {
		return m.SessionCapacity()
	}
	return m.SessionCapacity() + 1
}

// GuestCount is how many guests the roster currently holds. The coordinator of a
// dedicated host holds a roster entry and no cursor, so it is subtracted: a session
// consisting only of its coordinator is an empty one, which is the reading both the
// readiness probe and the lifetime policy need.
func (m *Membership) GuestCount() int {
	guests, _ := m.RosterGuests()
	return guests
}

// RosterGuests is GuestCount and, from the same read, how many of those guests are
// bots: entries a participant holds.
func (m *Membership) RosterGuests() (guests, bots int) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	for _, p := range m.sessionRoster {
		if p.Holder != 0 {
			bots++
		}
	}
	return max(len(m.sessionRoster)-1, 0), bots
}

// GuestsPresent is how many of the guests are here: not one whose place waits for
// it, unless a dial is taking it back, nor a bot whose holder's does. What the
// lifetime policy counts, so an emptied session's grace runs beside its last place's
// wait and not after it.
func (m *Membership) GuestsPresent() int {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	here := func(id link.PeerID) bool {
		_, back := m.returning[id]
		i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id })
		return i >= 0 && (!m.sessionRoster[i].Away || back)
	}
	present := -1 // this run's own entry, which is no guest
	for _, p := range m.sessionRoster {
		if here(p.ID) && (p.Holder == 0 || here(p.Holder)) {
			present++
		}
	}
	return max(present, 0)
}

// lobbyQuorum is how many guests the start gate waits for before it closes the lobby
// and releases tick zero: one, or as many as the scenario's min_players needs beside
// this host's own cursor, unless `-players` named a party on a host that is not
// dedicated. Every later guest arrives through the mid-run gate, as a reconnect does.
// A min_players of 0 waits for one: a session with nobody in it parks.
func (m *Membership) lobbyQuorum() int {
	switch {
	case m.run.Mode().Serves():
		return max(1, m.scenario.MinPlayers)
	case m.cfg.Participants <= 0:
		return max(1, m.scenario.MinPlayers-1)
	}
	return m.SessionCapacity()
}

// rosterPlayers is how many players, bots counted, this run's session holds: its
// guests, and its own cursor unless it is a dedicated host.
func (m *Membership) rosterPlayers() int {
	if m.run.Mode().Serves() {
		return m.GuestCount()
	}
	return m.GuestCount() + 1
}

// PlayersFit refuses a scenario this run cannot play: a `-players` ceiling under
// its min_players, or a session already holding more than its max_players.
func (m *Membership) PlayersFit(sc resource.Scenario) error {
	if n := m.playersSet(); n > 0 && n < sc.MinPlayers {
		return fmt.Errorf("-players %d is below scenario %s's min_players %d", n, sc.Shown(), sc.MinPlayers)
	}
	if n := m.rosterPlayers(); n > sc.MaxPlayers {
		return fmt.Errorf("scenario %s seats at most %d player(s), bots counted; this session has %d", sc.Shown(), sc.MaxPlayers, n)
	}
	return nil
}

// errNotItsHolder refuses a joiner naming a holder its way in does not stand for.
var errNotItsHolder = errors.New("a bot joins through its own holder, and advertises no listener")

// noteJoinerReport records whose bot a joiner is before it can enter the lobby or the
// running roster. Its holder is one of holders, those its way in stands for (wayHolder)
// and not the joiner's to choose, since a bot leaves with the player it is held by.
func (m *Membership) noteJoinerReport(id link.PeerID, report network.JoinerReport, holders ...link.PeerID) error {
	if !slices.Contains(holders, report.Holder) {
		return errNotItsHolder
	}
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	// A bot's own run is refused here as a seat is where it is added, for good
	if err := botRefused(*m.scenario); err != nil && (report.Bot || report.Holder != 0) {
		return &network.Refusal{Code: network.RefusalNoSeat, Reason: err.Error()}
	}
	if report.Holder != 0 {
		i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == report.Holder })
		if i < 0 || report.Holder == id || m.sessionRoster[i].Holder != 0 || report.Listen != "" {
			return errors.New("bot holder is absent, is itself a bot, or the bot advertised a listener")
		}
	}
	i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id })
	if i < 0 {
		return errors.New("participant left during admission")
	}
	// A participant taking its place back comes back as what it left as.
	if r, back := m.returning[id]; back && report.Holder != r.entry.Holder {
		return errors.New("a participant comes back with the holder it left with")
	}
	// A held participant is a bot whatever it reports; any other is one if it says so.
	m.sessionRoster[i].Holder, m.sessionRoster[i].Bot = report.Holder, report.Holder != 0 || report.Bot
	if !m.sessionRoster[i].Bot {
		m.personJoined = true
		if !m.firstPerson.Sized() && report.Sized() {
			m.firstPerson = report
		}
	}
	m.reach.NoteDeclared(id, report)
	m.log.Info("admit", "msg", "peer admitted", "peer", uint64(id), "holder", uint64(report.Holder),
		"remote", link.PlainLine(report.Remote, link.PlainLineMax), "declared", link.PlainLine(report.Listen, link.PlainLineMax))
	return nil
}

// adoptLobbyGeometry sizes a dedicated host's map from the first person to join, as a
// server has no terminal of its own and would serve a bot's screen, or from that
// screen when its own bots start its game. An operator's -size, or a scenario fixing
// its own map (crop off), wins. It runs before the roster closes, so these bounds are
// the ones the offer names and every later guest adopts.
func (m *Membership) adoptLobbyGeometry() {
	if !m.run.Mode().Serves() || !m.run.GeometryDefaulted() {
		return
	}
	m.sessionMu.Lock()
	report, person := m.firstPerson, m.personJoined
	m.sessionMu.Unlock()
	bots := len(m.cfg.Bots) > 0 || !person
	if bots {
		report = network.JoinerReport{Width: config.BotWidth, Height: config.BotHeight}
	}
	if !report.Sized() || !engine.ViewportFits(report.Width, report.Height) {
		return
	}
	if report.Width == m.ctx.Width && report.Height == m.ctx.Height {
		return
	}

	var crop bool
	m.world.RunSafe(func() { crop = m.world.Resources.Config.CropOnResize })
	if !crop {
		return
	}

	// Through the two authorities rather than by writing Config: the resize is what
	// moves this instance's viewport, and the map setup is what moves the shared
	// map (D-14). Both are recorded events, so a replay of this run reaches the
	// same bounds the same way. Pushed as adoptMapLatch does, not through SetupMap:
	// the guest on the link makes the session live, and this is no operator request.
	m.run.Resize(report.Width, report.Height)
	var vw, vh int
	m.world.RunSafe(func() {
		cfg := m.world.Resources.Config
		vw, vh = cfg.ViewportWidth, cfg.ViewportHeight
	})
	m.ctx.PushEventOrigin(event.EventMapSetup,
		&event.MapSetupPayload{Width: vw, Height: vh, CropOnResize: true}, event.OriginDebug)
	m.scheduler.Settle()
	by := "person"
	if bots {
		by = "bots"
	}
	m.log.Info("session", "msg", "session sized", "by", by,
		"terminal_w", report.Width, "terminal_h", report.Height, "map_w", vw, "map_h", vh)
}

// hostSlot is the roster slot this instance takes for itself: the first one on an
// ordinary host, and none at all on a dedicated one.
func (m *Membership) hostSlot() uint8 {
	if m.run.Mode().Serves() {
		return parameter.NoPlayerSlot
	}
	return 0
}

// JoinDial is a session this instance dialed and whose scenario it holds: everything
// a host can refuse before a world is built, settled. It holds no place there until
// its seat, which is the press of the player whose run it opens, or comes at once.
// It holds the handshake alone, so the run it opens is the one its caller built.
type JoinDial struct {
	pending   *network.PendingJoin
	offer     network.SessionOffer // the preview, then the offer its seat assigned
	resources resource.Options     // the session's scenario, as this instance resolved it
	scenario  JoinScenario         // what resolving it said

	// place is the one the offer gives back, nil for a new place, held from places
	// until the run built on this dial takes it.
	places  *PlaceKeeper
	place   *place
	proving *proving // what the dial holds to prove, until its seat is taken or it is dropped
}

// DialJoin dials cfg's session and prepares on its preview: the scenario it plays.
// A peer running a different protocol or simulation is refused here, before it has
// built a world, and nothing is held for it: its place is assigned at its seat. It
// proves every place of its kind it keeps, so a place one of them waits under is the
// one its seat is offered.
func DialJoin(cfg config.Membership, wire Wiring, base JoinBase, log *vlog.Log) (*JoinDial, error) {
	dial := network.PreviewSession
	netCfg, proving := joinNetConfig(cfg, wire, log)
	if cfg.Watch {
		// Under a key of its own and showing no sign-in: either would tell who watches.
		dial, netCfg.SignIn = network.WatchSession, ""
	}
	pending, preview, err := dial(cfg.JoinAddress, netCfg)
	if err != nil {
		proving.done()
	}
	switch {
	case err != nil && cfg.Watch:
		return nil, fmt.Errorf("spectate %s: %w", link.Shown(cfg.JoinAddress), err)
	case err != nil && wire.Relay != nil:
		return nil, fmt.Errorf("join through the holder: %w", err)
	case err != nil:
		return nil, fmt.Errorf("join %s: %w", link.Shown(cfg.JoinAddress), err)
	}
	d := &JoinDial{pending: pending, offer: preview, places: wire.Places, proving: proving}
	resources, scenario, err := base.Prepare(cfg, pending, preview, log)
	if err != nil {
		d.Abandon(err)
		return nil, link.PlainFailure(err) // it may quote the offer or the host's scenario
	}
	d.resources, d.scenario = resources, scenario
	return d, nil
}

// joinNetConfig is the transport a dial of cfg's session runs on, and what the dial
// holds to prove: a viewer's proves no place this process keeps, since it comes back
// to none. Its caller lets that go (done) once the join is taken or dropped.
func joinNetConfig(cfg config.Membership, wire Wiring, log *vlog.Log) (*network.Config, *proving) {
	netCfg := network.DebugConfig(link.RolePeer, cfg.JoinAddress)
	netCfg.OnError = logSessionError(log)
	netCfg.Identity = buildIdentity()
	netCfg.SessionName = cfg.SessionName
	netCfg.Dial = wire.Relay
	netCfg.ConnectTimeout = parameter.NetworkJoinConnectTimeout
	netCfg.Passphrase, netCfg.PhraseKeys, netCfg.PassphraseForJoin = cfg.Passphrase, cfg.PhraseKeys, cfg.PassphraseForJoin
	netCfg.SignIn = wire.SignIns.Token(cfg.JoinAddress)
	netCfg.TLS, netCfg.DoorPin = cfg.Trust, cfg.DoorPin
	if cfg.Watch {
		return netCfg, nil
	}
	proving := wire.Places.dial(wire.Holder != 0, cfg.JoinPlace)
	netCfg.Kept = proving.proofs
	return netCfg, proving
}

// seat takes this dial's place before a run is built on it, for a caller that has to
// know which place it is: a redial coming back to its own. Its place is held from
// here, until the run built on it takes it.
func (d *JoinDial) seat(bot bool) error {
	defer d.proving.done()
	offer, err := d.pending.Seat()
	if err != nil {
		_ = d.pending.Close()
		return err
	}
	d.offer, d.place = offer, d.places.take(offer, bot)
	return nil
}

// seated reports whether this dial holds its place yet.
func (d *JoinDial) seated() bool { return d.offer.Assigned != 0 }

// Offer is the dial's preview, then the offer its seat assigned; Resources is the
// session's scenario as this instance resolved it, Notice what saving a served copy
// said, which the run built on it opens its status line with, and TransportConfig
// the transport a run built on the dial plays over.
func (d *JoinDial) Offer() network.SessionOffer   { return d.offer }
func (d *JoinDial) Resources() resource.Options   { return d.resources }
func (d *JoinDial) Notice() string                { return d.scenario.Notice }
func (d *JoinDial) TransportConfig() *link.Config { return d.pending.TransportConfig() }

// Abandon refuses the offer, which releases the identity the host assigned, or
// gives the place back to its Wraith and to the keeper; before its seat, it ends a
// handshake that held nothing.
func (d *JoinDial) Abandon(cause error) {
	_ = d.pending.Complete(cause, network.JoinerReport{})
	_ = d.pending.Close()
	d.proving.done()
	if d.place != nil {
		d.places.release(d.place)
	}
}

// TakeDial makes this run, built on d, the one d dialed: its world is checked before
// the seat, which comes now unless its player presses for it (Loop). A dial already
// seated replies here.
func (m *Membership) TakeDial(d *JoinDial) error {
	pending, offer := d.pending, d.offer
	m.pendingJoin, m.proving, m.joinCame = pending, d.proving, d.scenario.Came
	m.sessionMu.Lock()
	m.sessionOffer, m.keepOut = offer, slices.Clone(offer.KeepOut)
	m.sessionMu.Unlock()
	// Identity now, world and roster at the start gate: a mismatched joiner must be
	// refused before the host spends a seat or the rest of the lobby on it. The
	// position is deliberately not checked — the gate carries the host's world, so
	// what tick it has reached is no longer this instance's problem to reproduce.
	if err := m.JoinAt(offer.Anchor); err != nil {
		d.Abandon(err)
		return err
	}
	switch {
	case m.cfg.Watch:
		return nil // a viewer takes no seat: its feed is asked for once its loop runs
	case d.seated():
		return m.bindSeat(pending, offer, d.place)
	case m.joinWaits():
		return pending.Prepared()
	default:
		return m.TakeSeat(false, m.cfg.JoinPlace, nil)
	}
}

// joinWaits says this run's seat waits for its player's press: a dial that player
// started, in a run a person plays, with the start wait on, or with none named of
// several places kept, or of one kept at another host, which the press chooses.
func (m *Membership) joinWaits() bool {
	if !m.wiring.JoinPress || !m.run.Mode().OwnsInput() {
		return false
	}
	return m.ctx.WaitStart.Load() ||
		m.cfg.JoinPlace == config.JoinPlace{} && (len(m.KeptPlaces()) > 1 || len(m.PlacesElsewhere()) > 0)
}

// KeptPlace is a place this run may come back to in the session it dialed, which waits
// there on Slot: At is the link it was kept under, for one of PlacesElsewhere.
type KeptPlace struct {
	Slot uint8
	At   string
	key  string
}

// KeptPlaces is each place of a person's that waits in the dialed session under a
// key this run's dial proved, lowest slot first, as its preview's roster holds them:
// what its seat may ask for. None once it holds its place.
func (m *Membership) KeptPlaces() []KeptPlace {
	return m.placesWaiting(func(d *proving, key string) (string, bool) { return "", slices.Contains(d.kept, key) })
}

// PlacesElsewhere is each place that waits there as KeptPlaces' do whose key the dial
// did not show its host, as it was kept at another: its player's to ask for, by a dial
// that shows it (TakeSeat).
func (m *Membership) PlacesElsewhere() []KeptPlace {
	return m.placesWaiting(func(d *proving, key string) (at string, ok bool) { at, ok = d.elsewhere[key]; return at, ok })
}

func (m *Membership) placesWaiting(of func(d *proving, key string) (at string, ok bool)) (kept []KeptPlace) {
	o := m.currentOffer()
	if m.proving == nil || o.Assigned != 0 {
		return nil
	}
	for _, p := range o.Roster {
		if !p.Away || p.Holder != 0 || p.Key == "" {
			continue
		}
		if at, ok := of(m.proving, p.Key); ok {
			kept = append(kept, KeptPlace{Slot: p.Slot, At: at, key: p.Key})
		}
	}
	slices.SortFunc(kept, func(a, b KeptPlace) int { return cmp.Compare(a.Slot, b.Slot) })
	return kept
}

// errKeptElsewhere has a seat dialed again: the place its player asks for was kept at
// another host, and that dial shows this one its key.
var errKeptElsewhere = errors.New("the place asked for was kept at another host")

// ErrPlaceGone refuses the slot a join named, where no place of its user's waits.
var ErrPlaceGone = errors.New("the place asked for waits no more")

// seatChoice is what a seat asks its host for place: the kept place on the slot
// named, refused where none of this run's waits there, and errKeptElsewhere beside it
// where another dial has yet to prove it; a new place, giving up each its dial proved,
// whatever a relay's preview shows waiting, so the identity kept in the game is cleared
// whole; or nothing, which is the first that waits.
func (m *Membership) seatChoice(place config.JoinPlace) (network.SeatChoice, error) {
	switch {
	case place.New && m.proving != nil:
		return network.SeatChoice{New: true, Drop: slices.Clone(m.proving.kept)}, nil
	case place.New:
		return network.SeatChoice{New: true}, nil
	case place.Named:
		for _, k := range m.KeptPlaces() {
			if k.Slot == place.Slot {
				return network.SeatChoice{Take: k.key}, nil
			}
		}
		for _, k := range m.PlacesElsewhere() {
			if k.Slot == place.Slot {
				return network.SeatChoice{Take: k.key}, errKeptElsewhere
			}
		}
		return network.SeatChoice{}, link.PlainError{Text: fmt.Sprintf("no place of yours waits on slot %X", place.Slot), Cause: ErrPlaceGone}
	}
	return network.SeatChoice{}, nil
}

// HoldsPlace reports whether this joining run holds its place in its session yet.
func (m *Membership) HoldsPlace() bool { return m.AssignedParticipant() != 0 }

// ErrSessionMoved refuses a seat or a start gate in a session that started another
// game, or moved to another host, after this run built its world: a retry builds
// one on that game.
var ErrSessionMoved = &network.Refusal{Code: network.RefusalBehind,
	Reason: "the session started another game while this join prepared"}

// TakeSeat seats this run in the session it prepared for, in the place asked for:
// the host assigns it now and the run replies as to an offer. Pressed for, a host that
// dropped the handshake or has yet to be shown the place is dialed again at once, and a
// refusal after a wait that grows (network.Redial) while the game is this world's and
// the rejoin window lasts, reading Ctrl-C between dials; else its caller retries.
func (m *Membership) TakeSeat(pressed bool, place config.JoinPlace, signals <-chan os.Signal) error {
	defer func() { m.proving.done() }() // seated or dropped by the time this returns
	pending := m.pendingJoin
	var offer network.SessionOffer
	choice, err := m.seatChoice(place)
	switch {
	case err == nil:
		offer, err = pending.SeatAs(choice)
	case !errors.Is(err, errKeptElsewhere):
		return err // nothing asked: the gate stands for another press
	}
	if err != nil {
		_ = pending.Close()
		m.proving.done()
	}
	var refusal *network.Refusal
	redial := pressed && err != nil && (!errors.As(err, &refusal) || network.RetryOf(err) == network.RetrySoon)
	var pace network.Redial
	var wait time.Duration // [wall] a link wait
	if refusal != nil && !errors.Is(err, network.ErrPressLapsed) {
		wait = pace.Next()
	}
	for deadline := time.Now().Add(parameter.SessionRejoinWindow); redial && time.Now().Add(wait).Before(deadline); { // [wall] a link bound
		m.log.Info("session", "msg", "seat dialed again", "error", err.Error(), "after", wait.String())
		m.run.ShowJoinStatus("Joining " + link.Shown(m.cfg.JoinAddress) + "... (" + err.Error() + ")")
		if err := m.awaitRedial(wait, signals); err != nil {
			return err
		}
		pending, offer, err = m.redialSeat(place, choice)
		redial = err != nil && network.RetryOf(err) == network.RetrySoon && !errors.Is(err, ErrSessionMoved)
		wait = pace.Next()
	}
	if err == nil && !m.preparedFor(offer) {
		err = ErrSessionMoved
		_ = pending.Complete(err, network.JoinerReport{})
	}
	if err != nil {
		return err
	}
	m.places.giveUp(choice.Drop)
	return m.bindSeat(pending, offer, m.places.take(offer, m.wiring.Holder != 0))
}

// awaitRedial waits out a seat's backoff, answering the terminal and signals as the
// gate does: a key typed meanwhile is the wait's, and dials nothing sooner.
func (m *Membership) awaitRedial(wait time.Duration, signals <-chan os.Signal) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-signals:
			return ErrSessionSignaled
		case ev := <-m.run.LobbyEvents():
			if m.run.LobbyEventCancels(ev) {
				return ErrSessionCanceled
			}
		case <-timer.C:
			return nil
		}
	}
}

// redialSeat dials this run's session again for the place asked for and seats at once,
// while the game there is the one this run's world was built on. What it dialed is
// closed unless it seated.
func (m *Membership) redialSeat(place config.JoinPlace, choice network.SeatChoice) (*network.PendingJoin, network.SessionOffer, error) {
	cfg := *m.cfg
	cfg.JoinPlace = place
	netCfg, proving := joinNetConfig(cfg, *m.wiring, m.log)
	pending, preview, err := network.PreviewSession(m.cfg.JoinAddress, netCfg)
	if err == nil && !m.preparedFor(preview) {
		err = ErrSessionMoved
		_ = pending.Complete(err, network.JoinerReport{})
	}
	var offer network.SessionOffer
	if err == nil {
		if offer, err = pending.SeatAs(choice); err != nil {
			_ = pending.Close()
		}
	}
	if err != nil {
		proving.done()
		return nil, network.SessionOffer{}, err
	}
	m.proving = proving
	return pending, offer, nil
}

// preparedFor reports whether o is the session this run's world was built on: the
// game a join's anchor check names, at whatever tick it has reached, reached the way
// this run's listener was chosen for. A map the host has resized since is the gate's
// to adopt, as it is for any joiner.
func (m *Membership) preparedFor(o network.SessionOffer) bool {
	built := m.currentOffer()
	was, now := built.Anchor.Anchor, o.Anchor.Anchor
	return was.Seed == now.Seed && was.Session == now.Session && was.ScenarioDigest == now.ScenarioDigest &&
		o.Relay == built.Relay && o.FixedAuthority == built.FixedAuthority
}

// bindSeat makes this run the participant offer assigns: its port takes the join's
// stream and identity, its world the identity, and it holds p, the place given back
// or a new one under the key the dial proved. It reports what it turned out to be here
// rather than at the dial, since only now does it know its terminal, which a host
// with no geometry of its own sizes the session by.
func (m *Membership) bindSeat(pending *network.PendingJoin, offer network.SessionOffer, p *place) error {
	port, err := m.socketPort()
	if err == nil {
		err = pending.Hand(port)
	}
	if err != nil {
		_ = pending.Complete(err, network.JoinerReport{})
		if p != nil {
			m.places.release(p)
		}
		return err
	}
	if p == nil {
		p = m.places.issue(m.wiring.Holder != 0, pending.Key(), passFor(offer, pending.Key()), seatSlot(offer), sessionOf(offer))
		m.places.spend(pending.Shown(), offer)
	}
	m.places.joinedBy(p, joinedLink(m.cfg.JoinAddress, m.cfg.SessionName), pending.TransportConfig().Address)
	// The latch reads it when the first tick opens, as it would have read it from New.
	m.world.RunSafe(func() { m.world.Resources.Network.ParticipantID = uint32(offer.Assigned) })
	m.sessionMu.Lock()
	m.pendingJoin, m.sessionOffer = pending, offer
	m.adoptKeepOutLocked(offer.KeepOut)
	m.sessionMu.Unlock()
	m.place.Store(p)
	if err := pending.Complete(nil, m.joinerReport()); err != nil {
		return fmt.Errorf("join reply: %w", err)
	}
	return nil
}

// JoinScenario is what resolving a session's scenario said: Came, where this run's
// copy came from when no root held it, which a join's start screen shows under its
// button, and Notice, what saving a served copy said, which the run's status line
// opens with.
type JoinScenario struct{ Came, Notice string }

// ResolveJoinScenario makes this run hold the exact scenario the coordinator is
// playing, before it builds a world the coordinator would refuse: the copy a root or
// the downloads hold with those bytes, whatever it is called, else the coordinator's,
// held in memory for the run and saved in the downloads when the player asked.
func ResolveJoinScenario(log *vlog.Log, cfg *config.Config, pending *network.PendingJoin, o network.SessionOffer) (JoinScenario, error) {
	want := o.Anchor.Anchor.ScenarioDigest
	name := cmp.Or(link.PlainLine(o.Anchor.Anchor.ScenarioID, link.PlainLineMax), "scenario")
	if want == "" {
		return JoinScenario{}, nil // nothing to match against; the identity check is the verdict
	}
	if local, err := resource.LoadScenario(cfg.Resources); err == nil && local.Digest() == want {
		return JoinScenario{}, nil
	}
	if sc, ok := resource.FindDownload(cfg.Resources.Downloads, want); ok {
		sc.Name, cfg.Resources.Provided = name, &sc
		log.Info("app", "msg", "scenario found in downloads", "scenario", name, "digest", sc.Short())
		return JoinScenario{Came: "Scenario " + sc.Shown() + " found in your downloads"}, nil
	}
	body, err := pending.RequestScenario(want)
	if err != nil {
		return JoinScenario{}, fmt.Errorf("scenario transfer: %w", err)
	}
	sc, err := resource.UnmarshalScenarioCompressed(name, want, body)
	if err != nil {
		return JoinScenario{}, fmt.Errorf("scenario transfer: the offer named %s: %w", shortDigest(want), err)
	}
	cfg.Resources.Provided = &sc
	log.Info("app", "msg", "scenario received",
		"scenario", sc.Name, "digest", sc.Short(), "files", sc.Files(), "bytes", len(body))
	got := JoinScenario{Came: "Scenario " + sc.Shown() + " came from the host: " + resource.FilesWords(sc.Files(), len(body))}
	if cfg.Resources.SaveDownloads {
		got.Notice = saveDownload(log, cfg.Resources.Downloads, sc)
	}
	return got, nil
}

// JoinSteps is what a joining run's start screen says under its button until its
// session's world is installed: what the session plays and how many play it, from
// the offer its dial was shown, and where its scenario came from when no root held
// it.
func (m *Membership) JoinSteps() []string {
	o := m.currentOffer()
	name := link.PlainLine(o.Anchor.Anchor.ScenarioID, link.PlainLineMax)
	if m.pendingJoin == nil || name == "" {
		return nil
	}
	playing := "no one playing yet"
	switch n := o.ParticipantCount(); {
	case n > 0 && o.Players > 0:
		playing = fmt.Sprintf("%d of %d playing", n, o.Players)
	case n > 0:
		playing = fmt.Sprintf("%d playing", n)
	}
	steps := []string{resource.Scenario{Name: name}.Shown() + " · " + playing}
	if m.joinCame != "" {
		steps = append(steps, m.joinCame)
	}
	return steps
}

// saveDownload saves sc in dir, saying where or why not; a run that cannot still
// plays it, as one that was never asked to
func saveDownload(log *vlog.Log, dir string, sc resource.Scenario) string {
	switch {
	case !paths.ExternalFiles():
		return "Saving downloads unavailable in a browser"
	case dir == "":
		return "Saving downloads unavailable in this run"
	}
	at, err := resource.SaveDownload(dir, sc)
	if err != nil {
		log.Warn("app", "msg", "scenario not saved", "scenario", sc.Name, "digest", sc.Short(), "error", err.Error())
		return "Scenario " + sc.Shown() + " not saved: " + err.Error()
	}
	log.Info("app", "msg", "scenario saved", "scenario", sc.Name, "digest", sc.Short(), "path", at)
	return "Scenario " + sc.Shown() + " saved to " + at
}

// previewParticipant is what a dial is shown while it prepares: the offer its seat
// would carry, naming nobody. It refuses what the seat would refuse with nothing
// allocated, and a full session only when no key the dial proved holds a place in
// it and no player who left holds one: whether a place is taken back or given up is
// the seat's to settle, so a dial that never seats moves nobody.
func (m *Membership) previewParticipant(a network.Admission) (network.SessionOffer, error) {
	return m.previewSeat(a, seatAnyone)
}

// previewSeat is previewParticipant at a door that seats as seats says.
func (m *Membership) previewSeat(a network.Admission, seats seating) (network.SessionOffer, error) {
	anchor := m.JoinAnchor()
	m.passphraseDoor() // whose verifier the offer carries, derived off the lock it is written under
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if err := m.refusedLocked(seats == seatKept); err != nil {
		return network.SessionOffer{}, err
	}
	if k := m.keptOutLocked(a.Keys()); k != "" {
		return network.SessionOffer{}, m.droppedRefusalLocked(k)
	}
	if seats == seatKept && !m.holdsPersonLocked(a.Keys()) {
		return network.SessionOffer{}, errNotReturning
	}
	// Counted as the seat counts it, the coordinator's own entry among them, with no
	// roster opened for a dial that may never seat (openRosterLocked).
	if max(len(m.sessionRoster), 1) > m.SessionCapacity() && !m.holdsPlaceLocked(a.Keys()) && !m.mayYieldLocked() {
		return network.SessionOffer{}, m.fullLocked()
	}
	return handshake(m.offerLocked(anchor, 0)), nil
}

// handshake is o as a dial reads it before it holds a place, in its preview and at
// its seat: with no chain, which is where its players listen. That comes with the
// start gate, to a run whose build this one checked and whose place is taken.
func handshake(o network.SessionOffer) network.SessionOffer {
	o.Chain = nil
	return o
}

// assignParticipant allocates the next identity, or the place a key the dialer
// proved waits under, and returns the offer carrying it. One call per accepted
// connection: the roster is the lobby so far, and the roster a participant actually
// builds from arrives later, at the start gate.
func (m *Membership) assignParticipant(a network.Admission) (network.SessionOffer, error) {
	return m.assignWith(a, seatAnyone)
}

// seating is whom a way in seats: anyone the session has room for, or a kept place alone,
// under its key: a person's at a fork's -relay door (returnAcceptor), and their bots' too
// through one of the players it kept (relaySeatingLocked).
type seating uint8

const (
	seatAnyone seating = iota
	seatKept
)

// assignWith is assignParticipant at a door that seats as seats says.
func (m *Membership) assignWith(a network.Admission, seats seating) (network.SessionOffer, error) {
	var anchor event.JoinAnchor
	var departing []uint32
	m.world.RunSafe(func() { anchor, departing = m.joinAnchorLocked(), m.departingLocked() })
	assign := func() (network.SessionOffer, error) {
		return m.assignFor(anchor, relayedJoin{}, departing, a.Keys(), a.Seat, a.Pass, a.Ticket, seats)
	}
	o, err := assign()
	var left uint32
	if err != nil {
		m.world.RunSafe(func() { left = m.leftBehindLocked(err) })
	}
	if left != 0 {
		departing = append(departing, left)
		o, err = assign()
	}
	return o, m.settleStaleLink(err, m.SessionTransport())
}

// leftBehindLocked is whose place, refused a dial as linked still (err), a relay carried and
// no link here leads to, that one gone or back on another run, zero for none: the key asking is
// its player's, so its departure crosses now, with no silence window to pass first, and the
// dial takes the place as a departing one's. Caller MUST hold updateMutex.
func (m *Membership) leftBehindLocked(err error) (id uint32) {
	var s *staleLink
	if !errors.As(err, &s) {
		return 0
	}
	m.onNetworkLocked(func(n networkSystem) {
		if n.LeftBehind(uint32(s.id)) {
			id = uint32(s.id)
			m.log.Info("session", "msg", "place nobody carries given up for its returning player", "peer", uint64(s.id))
		}
	})
	return id
}

// seatKeys is the keys a seat's place is found among, of those its dial proved, in its
// order: all of them; the one it chose, behind its first, which a new place goes under;
// or its first alone, for a new place.
func seatKeys(keys []string, seat network.SeatChoice) []string {
	switch {
	case len(keys) == 0:
	case seat.New:
		return keys[:1]
	case seat.Take != "" && slices.Contains(keys, seat.Take):
		return []string{keys[0], seat.Take}
	}
	return keys
}

// giveUpLocked hands the authority to dismiss each place a new one's seat drops, of those
// the keys its dial proved name, but for the first, the new one's, and reports whether
// one is on its way. Caller holds sessionMu.
func (m *Membership) giveUpLocked(keys, drop []string) (freed bool) {
	for _, k := range drop {
		i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k })
		if i < 0 || slices.Index(keys, k) < 1 {
			continue
		}
		p, away := m.awayLocked(m.sessionRoster[i].ID)
		if !away || p.Holder != 0 {
			continue
		}
		if freed = true; !slices.Contains(m.dropping, p.ID) {
			m.dropping = append(m.dropping, p.ID)
		}
	}
	return freed
}

// nextDismissal hands the authority's tick whose Wraith goes next: one whose player gave its
// place up, else the one a full session gives a newcomer the place of, at each tick until it
// has gone, since a bot whose holder is on its way back is passed over (expireWraiths). The
// tick retires the relayed joins out of time too. Caller MUST hold updateMutex.
func (m *Membership) nextDismissal() uint32 {
	m.retireRelayedLocked()
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if len(m.dropping) == 0 {
		return uint32(m.yielding)
	}
	id := m.dropping[0]
	m.dropping = m.dropping[1:]
	return uint32(id)
}

// departingLocked is each participant whose departure a held session has crossed and
// reaches no tick to apply: away to the door already, so its key takes its place
// back held (NetworkSystem.Departing). Caller MUST hold updateMutex.
func (m *Membership) departingLocked() (departing []uint32) {
	if !m.ctx.TimeCtl.Held() {
		return nil
	}
	m.onNetworkLocked(func(n networkSystem) { departing = n.Departing() })
	return departing
}

// returnPlace is a place a dial took back with its key, until its arrival
// crosses: the entry as it waited.
type returnPlace struct {
	entry network.RosterEntry
}

// staleLink refuses a dial whose key holds a place still linked: whoever proves the
// key is its player, and the link either one it left that the host has not yet seen
// go, or another run of that player's playing there (settleStaleLink).
type staleLink struct {
	id link.PeerID
	*network.Refusal
}

func (s *staleLink) Unwrap() error { return s.Refusal }

// errPlaceInUse refuses a dial whose key holds a place whose link answers: another
// run of the player's plays there, which no retry of this dial moves; a run redialing
// its own place dials again all the same (redialEnds).
var errPlaceInUse = &network.Refusal{Code: network.RefusalInUse, Reason: "this player's place is in use by another of their runs"}

// settleStaleLink is the refusal a dial a place still linked refused is given. A link
// that stopped (NetworkProbeLostAfter, so jitter closes none) is one its player left,
// closed so its departure crosses and the retry takes the place back; one that answers
// refuses the dial as in use; a place held through a relay waits for that relay, while it
// stands, to see its link go (leftBehindLocked).
func (m *Membership) settleStaleLink(err error, port engine.NetworkPort) error {
	var s *staleLink
	p, ok := port.(engine.PeerDroppingPort)
	if !ok || !errors.As(err, &s) {
		return err
	}
	if heard, linked := p.Heard(uint32(s.id)); linked && time.Since(heard) <= parameter.NetworkProbeLostAfter { // [wall] a link's
		return errPlaceInUse
	}
	if p.Disconnect(uint32(s.id)) {
		m.log.Info("session", "msg", "stale link closed for a returning player", "peer", uint64(s.id))
	}
	return err
}

// assignFor is the allocation itself. A key among those proved takes back the place its
// Wraith keeps, a full session's too, or one of the departing its held session has yet to
// turn; the first is the one a new place is held under, at a door that seats anyone. Only
// a new place is refused for its pass (passSeatedLocked) or its relay's share (via, zero
// at a door of this run's own). Caller must not hold sessionMu.
func (m *Membership) assignFor(anchor event.JoinAnchor, via relayedJoin, departing []uint32, proved []string, seat network.SeatChoice, shown *network.PassBody, ticket *network.TicketBody, seats seating) (network.SessionOffer, error) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	returning := seats == seatKept && via.relay == 0 // at the door itself
	if err := m.refusedLocked(returning); err != nil {
		return network.SessionOffer{}, err
	}
	if k := m.keptOutLocked(proved); k != "" {
		return network.SessionOffer{}, m.droppedRefusalLocked(k)
	}
	account, name := accountOf(shown, ticket)
	if account != "" && slices.Contains(m.keepOut, "acct:"+account) {
		return network.SessionOffer{}, &network.Refusal{Code: network.RefusalDropped, Reason: "this account was dropped from the session"}
	}
	keys := seatKeys(proved, seat)

	limit := m.SessionCapacity() + 1
	m.openRosterLocked()
	// A bot's holder is recorded now, because the bot never reports to this instance.
	holder := via.relay
	if holder != 0 {
		i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == holder })
		if i < 0 || m.sessionRoster[i].Holder != 0 {
			return network.SessionOffer{}, errors.New("a bot's holder must be a participant that is not itself a bot")
		}
	}
	if entry, err := m.keyedLocked(keys, holder, departing, returning); err != nil || entry.ID != 0 {
		if err != nil {
			return network.SessionOffer{}, err
		}
		if i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == entry.ID }); i >= 0 && account != "" {
			m.sessionRoster[i].Account, m.sessionRoster[i].Name = account, name
			entry = m.sessionRoster[i]
		}
		m.sessionOffer = m.offerLocked(anchor, entry.ID)
		offer := handshake(m.sessionOffer)
		offer.Pass = m.issuePassLocked(entry, shown)
		return offer, offer.Validate()
	}
	if seats != seatAnyone {
		return network.SessionOffer{}, errNotReturning
	}
	if err := m.passSeatedLocked(shown, departing); err != nil {
		return network.SessionOffer{}, err
	}
	if holder != 0 && m.relayedOnLocked(via.on) >= relayedKept {
		return network.SessionOffer{}, errRelayBusy
	}
	freed := seat.New && m.giveUpLocked(proved, seat.Drop)
	if len(m.sessionRoster) >= limit {
		// The room its own place leaves is its retry's, before any other player's is asked for
		if freed || m.mayYieldLocked() && m.yieldLocked() {
			return network.SessionOffer{}, &network.Refusal{Code: network.RefusalYielding,
				Reason: "session is full, and a player who left is giving up a place"}
		}
		return network.SessionOffer{}, m.fullLocked()
	}
	assigned := m.nextParticipantLocked()
	if assigned.ID == 0 {
		return network.SessionOffer{}, errSessionHandoff
	}
	assigned.Holder, assigned.Bot, assigned.Account, assigned.Name = holder, holder != 0, account, name
	if len(keys) > 0 {
		assigned.Key = keys[0]
	}
	m.sessionRoster = append(m.sessionRoster, assigned)
	m.notePassSeatLocked(shown, assigned.Key)

	m.sessionOffer = m.offerLocked(anchor, assigned.ID)
	offer := handshake(m.sessionOffer)
	offer.Pass = m.issuePassLocked(assigned, shown)
	return offer, offer.Validate()
}

// passSeatedLocked refuses a new place on a pass whose holder is in this session
// already, a pass seating one at a time: in the place its own key holds, or in the last
// new one it gave. An open session asks for none. Caller holds sessionMu.
func (m *Membership) passSeatedLocked(shown *network.PassBody, departing []uint32) error {
	if shown == nil || !m.gatedLocked() {
		return nil
	}
	own := network.EncodeKey(shown.Key)
	for _, k := range []string{own, m.passSeats[own]} {
		i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k })
		if k == "" || i < 0 {
			continue
		}
		if err := m.takenLocked(m.sessionRoster[i], departing); err != nil {
			return err
		}
	}
	return nil
}

// notePassSeatLocked notes the key a new place went under on the pass shown, for
// passSeatedLocked, and forgets each whose place has gone, so there are never more
// notes than places. Caller holds sessionMu.
func (m *Membership) notePassSeatLocked(shown *network.PassBody, key string) {
	if shown == nil || !m.gatedLocked() {
		return
	}
	maps.DeleteFunc(m.passSeats, func(_, k string) bool { return k == key || !m.holdsPlaceLocked([]string{k}) })
	if m.passSeats == nil {
		m.passSeats = make(map[string]string)
	}
	m.passSeats[network.EncodeKey(shown.Key)] = key
}

// keptOutLocked is the first key the session keeps out among those a dial proved,
// empty for none. Caller holds sessionMu.
func (m *Membership) keptOutLocked(keys []string) string {
	for _, k := range keys {
		if k != "" && slices.Contains(m.keepOut, k) {
			return k
		}
	}
	return ""
}

// droppedRefusalLocked refuses a dial over a key the host dropped, naming the slot
// it was dropped from where this run saw the drop. Caller holds sessionMu.
func (m *Membership) droppedRefusalLocked(key string) error {
	if slot, ok := m.keptOutSlots[key]; ok {
		return &network.Refusal{Code: network.RefusalDropped, Reason: fmt.Sprintf("this player was dropped from slot %X", slot)}
	}
	return &network.Refusal{Code: network.RefusalDropped, Reason: "this player was dropped from the session"}
}

// keepOutKey keeps one more key out, the host's drop as its departure applies here
// (NetworkResource.OnDropped), and the account the roster holds for it, so a fresh
// key under the same account is kept out too; past the bound the oldest gives way.
func (m *Membership) keepOutKey(key string, slot uint8) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	m.keepOut = addKeepOut(m.keepOut, key)
	if m.keptOutSlots == nil {
		m.keptOutSlots = make(map[string]uint8)
	}
	m.keptOutSlots[key] = slot
	if i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == key }); i >= 0 && m.sessionRoster[i].Account != "" {
		m.keepOut = addKeepOut(m.keepOut, "acct:"+m.sessionRoster[i].Account)
	}
}

// accountOf is the account and name an admission attests: the ticket's, the site's
// word, else the pass's, which carried a ticket's on; none for an anonymous dial.
func accountOf(shown *network.PassBody, ticket *network.TicketBody) (account, name string) {
	switch {
	case ticket != nil && strings.HasPrefix(ticket.Subject, "acct:"):
		return strings.TrimPrefix(ticket.Subject, "acct:"), ticket.Name
	case shown != nil && shown.Account != "":
		return shown.Account, shown.Name
	}
	return "", ""
}

// adoptKeepOutLocked takes the list an offer or a record carries, keeping what this
// run saw dropped that the list lacks. Caller holds sessionMu.
func (m *Membership) adoptKeepOutLocked(list []string) {
	kept := slices.Clone(list)
	for _, k := range m.keepOut {
		kept = addKeepOut(kept, k)
	}
	m.keepOut = kept
}

// addKeepOut is list with key once, the oldest giving way past parameter.KeepOutKept.
func addKeepOut(list []string, key string) []string {
	if key == "" || slices.Contains(list, key) {
		return list
	}
	list = append(list, key)
	if n := len(list) - parameter.KeepOutKept; n > 0 {
		list = slices.Delete(list, 0, n)
	}
	return list
}

// termKeysLocked is the authority key of each term since the first, as the session
// carries them; before its first offer, the one this run opens it under. Caller
// holds sessionMu.
func (m *Membership) termKeysLocked() []string {
	if m.authority != nil {
		if keys := m.authority.TermKeys(); len(keys) != 0 {
			return keys
		}
	}
	host := m.authorityID()
	if i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == host }); i >= 0 && m.sessionRoster[i].Key != "" {
		return []string{m.sessionRoster[i].Key}
	}
	return nil
}

// firstTermKey is the session's identity a pass names, its first authority key as
// the roster carries it (Coordinator.Authority, network.SessionKey); empty before a
// session has one, which is a door that takes no pass.
func (m *Membership) firstTermKey() string {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return network.SessionKey(m.termKeysLocked())
}

// checkPass is the door's answer to a pass a dial showed (Coordinator.Pass): good
// under the key of the term it names, this session's, to play, as every door that
// takes one seats a player, over a key the dial proved and not kept out; or the
// refusal, which says no more than the dial showed.
func (m *Membership) checkPass(shown *network.Signed, keys []string) (*network.PassBody, error) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	termKeys := m.termKeysLocked()
	termKey := func(t network.AuthorityTerm) []byte { return network.TermKey(termKeys, t) }
	body, err := network.VerifyPass(shown, termKey, time.Now()) // [wall] the pass's window
	if err != nil {
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: "the pass shown was refused: " + err.Error()}
	}
	key := network.EncodeKey(body.Key)
	switch {
	case len(termKeys) == 0 || network.EncodeKey(body.Authority) != network.SessionKey(termKeys):
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: "the pass shown is another session's"}
	case body.Kind != network.AdmitPlay:
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: fmt.Sprintf("the pass shown is to %s, and this door is to %s", body.Kind, network.AdmitPlay)}
	case !slices.Contains(keys, key):
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: "the pass shown names a key the dial did not prove"}
	case slices.Contains(m.keepOut, key) || body.Account != "" && slices.Contains(m.keepOut, "acct:"+body.Account):
		return nil, m.droppedRefusalLocked(key)
	}
	return &body, nil
}

// issuePassLocked is the pass the seat gives the dial for entry's place, signed under
// this term by the key this run holds; none when the dial showed one for it still fresh
// (Renewable), when this run has nothing to sign with, or for a place a relay holds whose
// dial showed none where passes alone are taken: nobody vouched for it yet
// (admitRelayedLocked). Caller holds sessionMu.
func (m *Membership) issuePassLocked(entry network.RosterEntry, shown *network.PassBody) *network.Signed {
	termKeys := m.termKeysLocked()
	term := max(m.authorityTerm(), network.FirstTerm)
	now := time.Now() // [wall] the pass's window
	switch {
	case entry.Key == "" || len(termKeys) == 0:
		return nil
	case shown != nil && shown.Term == term && network.EncodeKey(shown.Key) == entry.Key && !shown.Renewable(now),
		shown == nil && entry.Holder != 0 && m.passAloneLocked(entry.Holder):
		return nil
	}
	body := network.PassBody{Session: m.cfg.SessionName, Authority: network.DecodeKey(network.SessionKey(termKeys)),
		Key: network.DecodeKey(entry.Key), Kind: network.AdmitPlay, Term: term, Account: entry.Account, Name: entry.Name}
	s, err := network.SignPass(m.LocalKey(), body, now, 0)
	if err != nil {
		m.log.Warn("session", "msg", "pass not issued", "peer", uint64(entry.ID), "error", err.Error())
		return nil
	}
	return s
}

// refusedLocked is why this session takes no dial now, whoever dials: what a preview
// and a seat both refuse before anything is allocated; returning is a dial at a fork's
// -relay door (returnAcceptor). Caller holds sessionMu.
func (m *Membership) refusedLocked(returning bool) error {
	// A dial mid-succession is refused: the offer would name a term that is about to
	// end, so the participant would hold a roster slot the successor's record does
	// not carry. The refusal is distinguishable, so the joiner retries against
	// whatever authority emerges.
	if m.authority != nil && m.authority.Migrating() {
		return errSessionHandoff
	}
	// The same refusal for the same reason, one window earlier. Between the lobby
	// closing on its roster and the mid-run gate being armed there is no gate that
	// can serve a dial: the lobby's has already sent its offers, and the mid-run
	// one waits for a capture a clock that has not started never reaches. A dialer
	// admitted there would hold an identity and wait for a start it is not in.
	if m.lobbyClosing.Load() {
		return errSessionStarting
	}
	// An offer carries the credential :host is deriving, and waits for it here rather than
	// deriving one more under this lock.
	if m.opening != nil && m.door == nil {
		return errSessionStarting
	}
	// A dial while this run leaves its session would be offered a term that ends with
	// it, on a door about to shut; its bots go back in once the run has left. A fork's
	// -relay door opens before the session it left has closed, which is what drops the
	// links of the players it takes back, so each retries until that is done.
	if m.leaving.Load() && returning {
		return errSessionStarting
	}
	if m.leaving.Load() {
		return sessionEnding("its host is leaving it")
	}
	// A draining or expired session refuses before it allocates anything. The
	// roster slot, the identity and the capture that would follow are all work
	// spent on a participant this process is about to stop authoring for, and the
	// refusal is what makes a drain a drain rather than a slower shutdown.
	if st := m.life.State(time.Now()); !st.Admit {
		return sessionEnding(st.Reason)
	}
	return nil
}

// fullLocked is the refusal of a dial a full session has no place for, for good where
// its one seat is the host's. Caller holds sessionMu.
func (m *Membership) fullLocked() error {
	if m.SessionCapacity() == 0 {
		return &network.Refusal{Code: network.RefusalNoSeat, Reason: m.oneSeat() + ", so others can only spectate"}
	}
	reason := fmt.Sprintf("session is full at %d participant(s)", m.playerCapacity())
	if m.scenario.MaxPlayers <= 1 {
		reason = m.oneSeat()
	}
	return &network.Refusal{Code: network.RefusalFull, Reason: reason}
}

// oneSeat names what seats a single player: the scenario, or this session's -players
func (m *Membership) oneSeat() string {
	if m.scenario.MaxPlayers <= 1 {
		return "scenario " + m.scenario.Shown() + " seats one player"
	}
	return "this session seats one player"
}

// holdsPlaceLocked reports whether one of the keys a dial proved holds a place in
// this session, which its seat may take back. Caller holds sessionMu.
func (m *Membership) holdsPlaceLocked(keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool {
		return k != "" && slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k })
	})
}

// holdsPersonLocked is holdsPlaceLocked for a person's place, which a bot's is not:
// what a fork's -relay door takes back (returnAcceptor). Caller holds sessionMu.
func (m *Membership) holdsPersonLocked(keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool {
		return k != "" && slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k && p.Holder == 0 })
	})
}

// keyedLocked is the place one of the keys a dial proved takes back: an away entry
// its Wraith keeps, or one of the departing, away from here on, held for the dial
// until its arrival crosses. A bot comes back through its own holder, and never where
// people alone come back. A place still linked refuses this one as settleStaleLink
// says, and one coming back on another dial for a retry. Caller holds sessionMu.
func (m *Membership) keyedLocked(keys []string, holder link.PeerID, departing []uint32, people bool) (network.RosterEntry, error) {
	var refused error
	for _, k := range keys {
		if k == "" {
			continue
		}
		i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k })
		if i < 0 {
			continue
		}
		p := m.sessionRoster[i]
		taken := m.takenLocked(p, departing)
		switch {
		case p.ID == m.authorityID() || p.ID == m.yielding || p.Holder != 0 && p.Holder != cmp.Or(holder, m.authorityID()),
			people && p.Holder != 0:
			continue
		case taken != nil:
			refused = taken
		default:
			if m.returning == nil {
				m.returning = make(map[link.PeerID]returnPlace)
			}
			p.Away, m.sessionRoster[i].Away = true, true
			m.returning[p.ID] = returnPlace{entry: p}
			return m.sessionRoster[i], nil
		}
	}
	return network.RosterEntry{}, refused
}

// takenLocked is why a dial is not given p's place, nor another beside it on p's pass:
// p is coming back to it on another dial, or is linked, which settleStaleLink settles.
// Nil for one away or departing. Caller holds sessionMu.
func (m *Membership) takenLocked(p network.RosterEntry, departing []uint32) error {
	if _, back := m.returning[p.ID]; back {
		return &network.Refusal{Code: network.RefusalReturning, Reason: "this player's place is being taken back by another join"}
	}
	if p.Away || slices.Contains(departing, uint32(p.ID)) {
		return nil
	}
	return &staleLink{id: p.ID, Refusal: &network.Refusal{Code: network.RefusalReturning,
		Reason: "this player's place is still linked to the run it left"}}
}

// giveBack returns a place a dial took back to its Wraith, for a join that did not
// complete, and reports whether id was one.
func (m *Membership) giveBack(id link.PeerID) bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	r, ok := m.returning[id]
	if !ok {
		return false
	}
	delete(m.returning, id)
	delete(m.relayed, id)
	if i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id }); i >= 0 {
		m.sessionRoster[i] = r.entry
	}
	return true
}

// openRosterLocked starts the roster with this run's own entry, which carries the
// key it signs under and comes back under should a successor take its session.
// Caller holds sessionMu.
func (m *Membership) openRosterLocked() {
	if len(m.sessionRoster) == 0 {
		m.sessionRoster = []network.RosterEntry{{ID: engine.CoordinatorParticipant, Slot: m.hostSlot(), Bot: m.wiring.Bot, Key: m.ownKey()}}
	}
}

// ownKey is the key this run holds its place under, as the roster carries it, made
// when a session it opens first names it; a dedicated host's lives with its process,
// since it has no place to come back to.
func (m *Membership) ownKey() string {
	p := m.place.Load()
	if p == nil {
		k := network.NewKey() // the session's first authority key, which names it
		p = m.places.issue(m.wiring.Holder != 0, k, nil, m.hostSlot(), k.ID())
		m.place.Store(p)
	}
	return p.id()
}

// LocalKey is the key this run holds its place under, or lent its redial to prove,
// which signs its peer links and succession messages; empty before it is in a session.
func (m *Membership) LocalKey() network.Key {
	if p := cmp.Or(m.place.Load(), m.lent.Load()); p != nil {
		return p.Key
	}
	return network.Key{}
}

// nextParticipantLocked takes the lowest free identity and the lowest free slot, so
// a lobby that loses a joiner reuses its place rather than exhausting the roster. One the
// chain alone names may be held by an arrival that a survivor heard and this successor did
// not, until its floor drops the entry (Authority.reconcile); with no other free it is 0.
func (m *Membership) nextParticipantLocked() network.RosterEntry {
	chain := m.sessionChain()
	taken := func(pick func(network.RosterEntry) int, want int) bool {
		return slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool {
			return pick(p) == want
		})
	}
	var out network.RosterEntry
	for id := 1; id <= parameter.MaxPlayers+1; id++ {
		if !taken(func(p network.RosterEntry) int { return int(p.ID) }, id) &&
			!slices.ContainsFunc(chain, func(e network.ChainEntry) bool { return int(e.ID) == id }) {
			out.ID = link.PeerID(id)
			break
		}
	}
	for slot := range parameter.MaxPlayers {
		if !taken(func(p network.RosterEntry) int { return int(p.Slot) }, slot) {
			out.Slot = uint8(slot)
			break
		}
	}
	return out
}

// participantDeparted is the departure hook the network resource calls when a
// participant leaves.
func (m *Membership) participantDeparted(id uint32, final bool) bool {
	if final && link.PeerID(id) == m.joinedThrough {
		m.joinedThrough = 0 // its identity may be another's next, whose door is not its own
	}
	return m.leaveRoster(link.PeerID(id), final)
}

// releaseParticipant returns an identity whose handshake did not complete, or whose
// participant has left for good; a place taken back goes back to its Wraith. Nobody speaks
// for it from before that, as its next holder's record may be named at once. Called off
// the world lock, on a door's accept goroutine.
func (m *Membership) releaseParticipant(id link.PeerID) {
	m.world.RunSafe(func() { m.carriedOnLocked(id, 0) })
	if !m.giveBack(id) {
		m.leaveRoster(id, true)
	}
}

// leaveRoster forgets the links a departed participant held. A final departure
// returns its identity and slot to the pool, with its bots'; any other keeps both
// for the Wraith that waits in the slot, and marks the entry away. It reports a
// place a dial is taking back, whose links are that dial's and are kept.
func (m *Membership) leaveRoster(id link.PeerID, final bool) (back bool) {
	if id == 0 || id == m.authorityID() {
		return false
	}
	m.sessionMu.Lock()
	_, back = m.returning[id]
	m.sessionMu.Unlock()
	if back = (back || m.relaying(id)) && !final; !back {
		m.reach.Forget(id)
		if m.authority != nil {
			m.authority.ForgetReachable(id)
		}
	}
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if final {
		gone := func(p network.RosterEntry) bool { return p.ID == id || p.Holder == id }
		for _, p := range m.sessionRoster {
			if gone(p) {
				m.awayOrder = slices.DeleteFunc(m.awayOrder, func(away link.PeerID) bool { return away == p.ID })
				delete(m.returning, p.ID)
				delete(m.relayed, p.ID)
				if m.yielding == p.ID {
					m.yielding = 0
				}
			}
		}
		m.sessionRoster = slices.DeleteFunc(m.sessionRoster, gone)
		return false
	}
	for i := range m.sessionRoster {
		if m.sessionRoster[i].ID == id {
			m.sessionRoster[i].Away = true
		}
	}
	if !slices.Contains(m.awayOrder, id) {
		m.awayOrder = append(m.awayOrder, id)
	}
	return back
}

// yieldLocked asks the authority to dismiss the participant away longest, for a dial
// a full session cannot otherwise admit, and reports whether a place is on its way.
// It asks for one until that dismissal applies; a bot whose holder is away, or is again,
// waits for its holder's, and a place coming back is not away. Caller holds sessionMu.
func (m *Membership) yieldLocked() bool {
	if p, ok := m.awayLocked(m.yielding); ok {
		if _, waits := m.awayLocked(p.Holder); !waits {
			return true
		}
	}
	m.yielding = m.yieldableLocked()
	return m.yielding != 0
}

// PlaceWaits reports whether a place waits for a participant away and not coming
// back, which a full session's door still seats a dial on: its player's, as a
// reloaded page dials back with, and past a session's one place a newcomer's. What
// the readiness probe reads beside the room left.
func (m *Membership) PlaceWaits() bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.awayPlaceLocked()
}

// Admits reports whether a dial would be given a place now in a session holding
// guests of capacity, life being the run's lifetime as last read: the lobby is not
// closing, a seat is free or a place waits for a participant away, and the lifetime
// admits. The probe's readiness is this and a live clock.
func (m *Membership) Admits(life lifecycle.State, guests, capacity int) bool {
	return life.Admit && !m.LobbyClosing() && (guests < capacity || m.PlaceWaits())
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

// yieldsPlaces reports whether a full session gives a newcomer the place of a
// participant away: never a session's one place, which waits for its own player's
// key, so no stranger or bot takes a solo game from a player reloading.
func (m *Membership) yieldsPlaces() bool { return m.playerCapacity() > 1 }

// mayYieldLocked reports whether yieldLocked would find a place on its way, asking
// nothing (yieldsPlaces). Caller holds sessionMu.
func (m *Membership) mayYieldLocked() bool {
	return m.yieldsPlaces() && m.awayPlaceLocked()
}

// awayPlaceLocked reports whether a participant away and not coming back holds a
// place, or one is on its way. Caller holds sessionMu.
func (m *Membership) awayPlaceLocked() bool {
	_, ok := m.awayLocked(m.yielding)
	return ok || m.yieldableLocked() != 0
}

// yieldableLocked is the participant away longest whose place a full session may ask
// for: not one coming back, nor a bot whose holder is away too. Zero when nobody's
// is. Caller holds sessionMu.
func (m *Membership) yieldableLocked() link.PeerID {
	for _, id := range m.awayOrder {
		p, ok := m.awayLocked(id)
		if _, holderAway := m.awayLocked(p.Holder); ok && (p.Holder == 0 || !holderAway) {
			return id
		}
	}
	return 0
}

// awayLocked is id's roster entry while it is away and not coming back. Caller holds
// sessionMu.
func (m *Membership) awayLocked(id link.PeerID) (network.RosterEntry, bool) {
	i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id })
	if _, back := m.returning[id]; i < 0 || !m.sessionRoster[i].Away || back {
		return network.RosterEntry{}, false
	}
	return m.sessionRoster[i], true
}

// crossPredecessorDeparture removes the authority that was lost from the roster. A
// departure is a shared entity's destruction, so exactly one instance may produce it
// (D-11), the authority, which is the one that went: its successor is the first that may.
// One that drove no cursor, a dedicated host, has no place to wait in, so it leaves for
// good and its bots with it, as the session layer has it (NetworkSystem.retire).
func (m *Membership) crossPredecessorDeparture(rec network.HandoffRecord) {
	if rec.Predecessor == 0 {
		return
	}
	p := event.ParticipantDepartedPayload{Participant: uint32(rec.Predecessor), Slot: parameter.NoPlayerSlot, Dismissed: true}
	if i := slices.IndexFunc(rec.Roster, func(e network.RosterEntry) bool { return e.ID == rec.Predecessor }); i >= 0 {
		p.Slot, p.Dismissed = rec.Roster[i].Slot, false
	}
	m.pushDeparture(p, core.DomainPlayer)
}

// dropAbandonedCursors removes the participants an instance left alone will never
// hear from again: every cursor it does not simulate belongs to someone nothing will
// move again. Having no link is what makes the removal local rather than a crossing
// — a departure is produced once at one agreed tick because two instances must
// destroy a shared entity together, and here there is no second instance.
func (m *Membership) dropAbandonedCursors(roster []network.RosterEntry, local link.PeerID) {
	m.world.RunSafe(func() { m.dropAbandonedLocked(roster, nil, local) })
}

// dropAbandonedLocked is dropAbandonedCursors under the world lock, which a run
// leaving its session holds. A place it kept is not removed but waits as a Wraith,
// as it would for any departure. Caller MUST hold updateMutex.
func (m *Membership) dropAbandonedLocked(roster, kept []network.RosterEntry, local link.PeerID) {
	if p := m.sessionTransportLocked(); p != nil && p.IsRunning() && p.PeerCount() > 0 {
		return
	}
	for _, p := range roster {
		keep := slices.ContainsFunc(kept, func(k network.RosterEntry) bool { return k.ID == p.ID })
		if p.ID == local || p.Slot == parameter.NoPlayerSlot || keep && p.Away {
			continue
		}
		m.pushDepartureLocked(event.ParticipantDepartedPayload{Participant: uint32(p.ID), Slot: p.Slot, Dismissed: !keep},
			core.DomainShared)
	}
}

// crossDeparture produces one participant's departure as the D-11 crossing it is.
func (m *Membership) crossDeparture(id link.PeerID, slot uint8) {
	m.pushDeparture(event.ParticipantDepartedPayload{Participant: uint32(id), Slot: slot}, core.DomainPlayer)
}

// pushDeparture emits one participant's departure: player puts the artifact on the
// wire for every instance to apply at one agreed tick, shared keeps it here, and
// both are recorded. The identity returns to the pool when a dismissal applies
// (OnDeparture), never here: a dial assigned it in between would be the
// participant the crossing removes.
func (m *Membership) pushDeparture(p event.ParticipantDepartedPayload, domain core.Domain) {
	m.world.RunSafe(func() { m.pushDepartureLocked(p, domain) })
}

// pushDepartureLocked is pushDeparture under the world lock. Caller MUST hold
// updateMutex.
func (m *Membership) pushDepartureLocked(p event.ParticipantDepartedPayload, domain core.Domain) {
	m.world.PushEventFull(event.EventParticipantDeparted, &p, event.OriginSession, domain)
}

// offerLocked builds the offer addressed to one participant. Caller holds sessionMu,
// which is why the anchor is passed in rather than read here: JoinAnchor takes the
// world lock, and a departure released from under that lock takes sessionMu.
func (m *Membership) offerLocked(anchor event.JoinAnchor, assigned link.PeerID) network.SessionOffer {
	term := m.authorityTerm()
	if term == 0 {
		term = network.FirstTerm
	}
	verifier := m.doorVerifierLocked()
	if assigned != 0 { // a preview is nobody's
		if m.offered == nil {
			m.offered = make(map[link.PeerID]*network.PassphraseDoor)
		}
		m.offered[assigned] = m.door
	}
	return network.SessionOffer{
		Anchor:   anchor,
		Host:     m.authorityID(),
		Assigned: assigned,
		Term:     term,
		Roster:   slices.Clone(m.sessionRoster),
		// A joiner adopts the chain whole: candidate list and address book in one,
		// and the term keys and keep-out list with it, as a successor's doors need.
		Chain:          m.sessionChain(),
		TermKeys:       m.termKeysLocked(),
		KeepOut:        slices.Clone(m.keepOut),
		Gated:          m.gatedLocked(),
		Door:           verifier,
		FixedAuthority: m.fixedAuthority(),
		Players:        m.playersSet(),
		NoCheats:       m.cfg.NoCheats || m.wiring.SessionNoCheats,
		// Derived from the anchor this offer carries rather than read again, so
		// what the coordinator later compares a joiner's report against is exactly
		// what it offered — a reset between the two cannot turn a valid join into a
		// mismatch or the reverse.
		Identity: IdentityFromAnchor(anchor),
	}
}

// fixedAuthority is whether the session this run offers pins its authority: the
// session's own word once it is in one, which a guest that took it over holds from
// the offer it joined on, and this run's policy for the one a lobby is opening.
func (m *Membership) fixedAuthority() bool {
	if m.authorityTerm() != 0 {
		return m.authority.Fixed()
	}
	return !m.cfg.Migrate
}

// hostOffer closes the lobby and returns the roster every participant builds from.
// Addressed to the host itself; each joiner receives the same roster with Assigned
// set to its own identity.
func (m *Membership) hostOffer() (network.SessionOffer, error) {
	// Read before sessionMu: it takes the world lock, and a departure released from
	// under that lock takes sessionMu.
	anchor := m.JoinAnchor()
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if len(m.sessionRoster) == 0 {
		// No joiner ever arrived; describe the two-participant lobby this host opened.
		// Through the router rather than beside it: a dedicated host holds no slot,
		// so its guest takes slot zero and a second rule here would disagree.
		m.openRosterLocked()
		m.sessionRoster = append(m.sessionRoster, m.nextParticipantLocked())
	}
	assigned := m.authorityID()
	for _, p := range m.sessionRoster {
		if p.ID != m.authorityID() {
			assigned = p.ID
			break
		}
	}
	m.sessionOffer = m.offerLocked(anchor, assigned)
	return m.sessionOffer, m.sessionOffer.Validate()
}

// StartHostSession holds tick zero until every offered remote participant is ready.
func (m *Membership) StartHostSession(signals <-chan os.Signal) error {
	port, err := m.socketPort()
	if err != nil {
		return err
	}
	return m.startHostSessionOn(port, signals)
}

// startHostSessionOn runs the production gate against the supplied endpoint. The
// lobby closes on a quorum rather than a full roster, but what it closes *on* is
// whoever is in the roster at that moment, because that is what every instance
// builds its cursors from. From the roster read until the caller opens the mid-run
// gate, dials are refused: no gate can serve one in that window.
func (m *Membership) startHostSessionOn(port *link.SocketPort, signals <-chan os.Signal) error {
	quorum, capacity := m.lobbyQuorum(), m.SessionCapacity()
	// A quorum past the room never gathers: a host's own cursor fills a one-seat game
	if quorum > capacity {
		return fmt.Errorf("scenario %s seats %d player(s), this host's among them, so a lobby waiting for %d guest(s) never starts",
			m.scenario.Shown(), m.scenario.MaxPlayers, quorum)
	}
	addr := m.cfg.HostAddress
	if bound := port.Addr(); bound != nil {
		addr = bound.String()
	}
	m.log.Info("session", "msg", "host waiting",
		"address", addr, "quorum", quorum, "capacity", capacity)
	m.run.ShowStartupStatus(fmt.Sprintf("Hosting on %s; waiting for %d of up to %d participant(s) (Ctrl-C cancels)",
		addr, quorum, capacity))
	m.announce()

	// The lobby is the one wait the first-guest window covers, so it is the one
	// wait that carries its deadline. Zero on an unbounded policy, and zero again
	// on the ready gate below — see the comment there. A window that closed before
	// the lobby opened leaves no deadline to wait on: the session ends here.
	life := m.life.State(time.Now())
	if life.Expired {
		return ErrSessionExpired
	}
	if err := m.waitForStartup(port, signals,
		life.Deadline,
		func(now time.Time) error {
			m.life.State(now) // settles the deadline so the reason is recorded once
			return ErrSessionExpired
		},
		func() bool { return port.PeerCount() >= quorum }); err != nil {
		return err
	}

	// Before the roster closes, so the bounds this produces are the ones the offer
	// names and the tick-zero capture carries.
	m.adoptLobbyGeometry()

	m.lobbyClosing.Store(true)
	m.settleLobbyHandshakes(port)
	offer, err := m.hostOffer()
	if err != nil {
		return err
	}
	// The window closes here rather than a second later, when the serve loop takes
	// its first reading. The roster the lobby closed on is what satisfies it, and
	// everything between this point and the loop — the capture, the sends, the
	// ready gate — happens while the deadline would otherwise still be running.
	m.life.Observe(len(offer.Roster)-1, time.Now())
	// Whoever the roster closed on, not whoever was counted a moment ago: an
	// accepted dial can complete between the quorum being met and the roster being
	// read, and that participant is in the session.
	admitted := len(offer.Roster) - 1
	if admitted < quorum || admitted > capacity {
		return fmt.Errorf("host closed a lobby of %d guests, outside %d..%d",
			admitted, quorum, capacity)
	}
	if err := m.HostSession(offer); err != nil {
		return err
	}

	// The capture is taken after the roster closes and before the gate opens. Both
	// halves matter: the world a joiner installs has to already contain every cursor
	// the roster names, and it has to describe a tick no participant has moved past.
	// The tick-zero gate's capture is a keyframe like any other, and taking it
	// through the same path is what makes it the baseline the first delta names.
	body, tick, err := m.corrections.KeyframeAt(m.run.Position().Run, 0, time.Now().Add(parameter.NetworkJoinReadyTimeout))
	if err != nil {
		return err
	}
	// Every guest receives the same roster and the same capture, which is what makes
	// shared creation order identical.
	guests := make([]link.PeerID, 0, admitted)
	for _, participant := range offer.Roster {
		if participant.ID != offer.Host {
			guests = append(guests, participant.ID)
		}
	}
	if _, err := sendGate(port, offer, tick, body, guests...); err != nil {
		return err
	}
	// Bound the install separately from first arrival; closed links count as abandoned.
	abandoned := make(map[link.PeerID]bool, admitted)
	confirmedGuests := func() int {
		n := 0
		for _, id := range guests {
			if port.Confirmed(uint32(id)) {
				n++
			}
		}
		return n
	}
	// Whoever is still on the link, not the roster the lobby closed on. A peer that
	// drops in this window cannot redial — lobbyClosing refuses it — so waiting for
	// it is waiting for nobody, and ending the session on its behalf hands a
	// stranger the power to end one.
	if err := m.waitForStartup(port, signals,
		time.Now().Add(parameter.NetworkJoinReadyTimeout),
		func(now time.Time) error {
			for _, id := range guests {
				if port.Confirmed(uint32(id)) {
					continue
				}
				abandoned[id] = true
				port.Disconnect(uint32(id))
				m.log.Warn("session", "msg", "participant did not confirm the start gate",
					"peer", id, "within", parameter.NetworkJoinReadyTimeout.String())
			}
			return nil
		},
		func() bool {
			for _, id := range guests {
				if abandoned[id] {
					continue
				}
				if port.Connected(uint32(id)) && !port.Confirmed(uint32(id)) {
					return false
				}
			}
			return true
		}); err != nil {
		return err
	}

	// The lobby's links have been up for the whole wait, so the convergence floor is
	// decided per link. A participant that cannot carry a whole world per floor
	// window is dropped like one that never confirmed: it leaves through the ordinary
	// departure the loop is about to drain, and the others keep their match.
	for _, id := range guests {
		if !port.Connected(uint32(id)) {
			continue
		}
		if err := m.corrections.AdmitMeasuredLink(port, id); err != nil {
			port.Disconnect(uint32(id))
			m.log.Warn("session", "msg", "participant refused at the start gate",
				"peer", id, "error", err.Error())
		}
	}

	m.run.ShowStartupStatus(fmt.Sprintf("Network session ready: %d participant(s), %d of %d guest(s) confirmed",
		offer.ParticipantCount(), confirmedGuests(), admitted))
	m.corrections.StartPump()
	return nil
}

// settleLobbyHandshakes waits until every guest the roster names is on the link. A
// dial is rostered when it is assigned, before its handshake ends, and the gate sends
// to every roster entry; a handshake that fails releases its entry, so this ends
// within one handshake's bound.
func (m *Membership) settleLobbyHandshakes(port *link.SocketPort) {
	deadline := time.Now().Add(parameter.NetworkJoinReadyTimeout) // [wall] a link bound
	for m.GuestCount() > port.PeerCount() && time.Now().Before(deadline) {
		select {
		case <-port.Changes():
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// StartJoinSession completes the tick-zero gate before the socket port owns the
// stream. The roster arrives with the gate, not with the offer: a joiner that
// dialed early saw only the participants ahead of it. A gate its session's new
// game landed in is ErrSessionMoved: the host's word, or another game's world.
func (m *Membership) StartJoinSession(signals <-chan os.Signal) (err error) {
	defer func() {
		if err != nil {
			err = link.PlainFailure(err) // it may quote the world its host sent
		}
	}()
	if m.pendingJoin == nil {
		return errors.New("join session has no pending stream")
	}
	if m.cfg.Watch {
		return m.startWatchSession(signals)
	}
	m.run.ShowJoinStatus("Join accepted; waiting for host start gate")
	final, err := m.awaitStartGate(signals)
	if err != nil {
		return err
	}
	m.sessionMu.Lock()
	m.sessionOffer, m.keepOut = final, slices.Clone(final.KeepOut)
	m.sessionMu.Unlock()
	if !final.CarriesSnapshot() {
		return fmt.Errorf("join start gate carries no capture; host is running an older build")
	}
	_, body, err := m.pendingJoin.ReceiveSnapshot()
	if err != nil {
		return err
	}
	cap, err := snapshot.DecodeCapture(body)
	if err != nil {
		return err
	}
	// Another game's world: a new game landed in the gate, and a retry builds on it.
	if cap.Header.Session != m.world.Resources.Rand.Session() {
		return ErrSessionMoved
	}
	m.run.ShowJoinStatus(fmt.Sprintf("Installing the session world at tick %d (%d bytes)",
		cap.Header.Tick, len(body)))
	m.landingHeld, m.landingStart = final.Held, final.Start
	err = m.JoinSessionAt(final, cap, len(body))
	m.landingHeld, m.landingStart = false, false
	if err != nil {
		return fmt.Errorf("join roster: %w", err)
	}
	if err := m.pendingJoin.Ready(); err != nil {
		return fmt.Errorf("join ready gate: %w", err)
	}
	m.run.ShowStartupStatus(fmt.Sprintf("Network session ready: %d participant(s)",
		final.ParticipantCount()))
	return nil
}

// LandingHold is the hold the world a join installs lands in, a start's or a pause,
// which the journal records with that install (corrector.journalDelta); none
// outside one.
func (m *Membership) LandingHold() (held, start bool) { return m.landingHeld, m.landingStart }

// awaitStartGate reads the host's start record without freezing this instance. The
// gate carries no deadline — it is a human-paced wait — so the read runs on a
// goroutine while the terminal is polled here, and a join stays answerable to keys
// and signals. Canceling closes the stream, which turns the read in flight into an
// error rather than a goroutine outliving the run.
func (m *Membership) awaitStartGate(signals <-chan os.Signal) (network.SessionOffer, error) {
	type gate struct {
		offer network.SessionOffer
		err   error
	}
	done := make(chan gate, 1)
	go func() {
		offer, err := m.pendingJoin.WaitStart()
		done <- gate{offer, err}
	}()
	cancel := func(why error) (network.SessionOffer, error) {
		_ = m.pendingJoin.Close()
		<-done
		return network.SessionOffer{}, why
	}

	for {
		select {
		case g := <-done:
			if g.err != nil {
				return network.SessionOffer{}, fmt.Errorf("join start gate: %w", g.err)
			}
			return g.offer, nil
		case <-signals:
			return cancel(ErrSessionSignaled)
		case ev := <-m.run.LobbyEvents():
			if m.run.LobbyEventCancels(ev) {
				return cancel(ErrSessionCanceled)
			}
		}
	}
}

// Rejected handshakes are recoverable until the caller's lobby or install deadline.
func (m *Membership) waitForStartup(port *link.SocketPort, signals <-chan os.Signal,
	deadline time.Time, expire func(time.Time) error, ready func() bool) error {
	// A pod nobody dialed is precisely the case the first-guest window exists for,
	// and it is also the case this gate would otherwise wait in forever. A run with
	// no bounded policy is given no deadline and waits as it always has.
	var expiry <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		expiry = timer.C
	}
	for !ready() {
		select {
		case <-signals:
			return ErrSessionCanceled
		case now := <-expiry:
			expiry = nil
			if err := expire(now); err != nil {
				return err
			}
		case ev := <-m.run.LobbyEvents():
			if m.run.LobbyEventCancels(ev) {
				return ErrSessionCanceled
			}
		case err := <-port.Errors():
			m.run.ShowStartupStatus(PortReport(err) + "; still waiting")
		case <-port.Changes():
		}
	}
	return nil
}

// socketPort returns the concrete startup endpoint contributed by NetworkService.
func (m *Membership) socketPort() (*link.SocketPort, error) {
	if m.networkSvc == nil || m.networkSvc.Port() == nil {
		return nil, errors.New("network session has no socket port")
	}
	return m.networkSvc.Port(), nil
}

// joinPort is the port this run takes joins at now: the one it opened a session on,
// after :host or a fork, else its service's, which it joined with or serves from;
// nil with neither.
func (m *Membership) joinPort() *link.SocketPort {
	m.sessionMu.Lock()
	port := m.midRunPort
	m.sessionMu.Unlock()
	if port == nil {
		port, _ = m.socketPort()
	}
	return port
}

// DoorErrors is where the port this run takes joins at reports a dial it refused or
// lost, nil for a run with none; the loop shows each, as a lobby does, since only
// the log heard a playing host's.
func (m *Membership) DoorErrors() <-chan error {
	port := m.joinPort()
	if port == nil {
		return nil
	}
	return port.Errors()
}

// PortReport is what a run's player is told of a port's report: a dial its door refused,
// a link it closed for what that sent, or a dial it lost.
func PortReport(err error) string {
	var refused *network.Refusal
	switch {
	case errors.As(err, &refused):
		return "Refused a join: " + refused.Reason
	case errors.Is(err, link.ErrPastShare):
		return "Link closed: " + err.Error()
	}
	return "A join failed: " + err.Error()
}

// ActivateNetworkSession closes the crossing window before terminal input is read,
// and opens the relay address once the session it serves exists.
func (m *Membership) ActivateNetworkSession() {
	m.world.RunSafe(m.ActivateNetworkSessionLocked)
	m.serveRelay()
}

// ActivateNetworkSessionLocked is the same for a caller that already holds the
// world lock. Caller MUST hold updateMutex.
func (m *Membership) ActivateNetworkSessionLocked() {
	m.onNetworkLocked(networkSystem.ActivateSession)
}

// AssignedParticipant is the identity the offer assigned this run, which a world it
// writes before its transport attaches is recorded as.
func (m *Membership) AssignedParticipant() uint32 { return uint32(m.currentOffer().Assigned) }

// currentOffer is the one this run joined or opened its session on, as it stands now.
func (m *Membership) currentOffer() network.SessionOffer {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.sessionOffer
}

// BarrierLocked reports whether this run's crossing barrier owns its crossings.
// Caller MUST hold updateMutex.
func (m *Membership) BarrierLocked() (active bool) {
	m.onNetworkLocked(func(n networkSystem) { active = n.BarrierActive() })
	return active
}

// logSessionError is where a port reports a dial its run's doors refused or lost, a door
// that failed or a link it closed for what it sent: that run's record, under admit, since
// the error names an address or a participant. An address past its budget has a line and a
// count a window. The port hands each error to Errors too, which only shows it.
func logSessionError(log *vlog.Log) func(error) {
	counted := budgetTally(log)
	return func(err error) {
		switch {
		case err == nil || counted(err):
		case errors.Is(err, link.ErrPastShare):
			log.Warn("admit", "msg", "link closed", "error", err.Error())
		default:
			log.Warn("admit", "msg", "dial not admitted", "error", err.Error())
		}
	}
}

// budgetTally reports a dial past its address's budget whose refusal this window has
// written already, and counts it: the window's end logs how many it turned away.
func budgetTally(log *vlog.Log) func(error) bool {
	spent := link.NewTally(parameter.NetworkAdmitWindow, parameter.NetworkAdmitTracked)
	return func(err error) bool {
		var refused *network.Refusal
		if !errors.As(err, &refused) || refused.Code != network.RefusalBudget {
			return false
		}
		// A ticketed door charges whom the ticket names, which the error does not: its
		// refusals are told apart by what was charged.
		from := link.NameKey(refused.Reason)
		if dial, ok := errors.AsType[*network.DialError](err); ok {
			from = link.AddrKey(dial.Addr)
		}
		return !spent.First(from, func(n int) {
			log.Warn("admit", "msg", "dials not admitted", "reason", refused.Reason, "more", n)
		})
	}
}
