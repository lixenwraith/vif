package membership

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

var ErrSessionCanceled = errors.New("network session canceled")

// ErrSessionSignaled is a cancel the process was told to make: it quits even a
// run that a failed :join would otherwise replace with a solo one.
var ErrSessionSignaled = fmt.Errorf("%w by a signal", ErrSessionCanceled)

// ErrSessionExpired ends a lobby whose allocated window closed before a guest
// reached it. It is a clean end rather than a failure — the session did what it was
// told to do with a slot nobody claimed — so the caller reports it and exits zero.
var ErrSessionExpired = errors.New("session lifetime expired")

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
	report, person := m.firstPersonLocked()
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

// hostOffer closes the lobby and returns the roster every participant builds from.
// Addressed to the host itself; each joiner receives the same roster with Assigned
// set to its own identity.
func (m *Membership) hostOffer() (network.SessionOffer, error) {
	// Read before sessionMu: it takes the world lock, and a departure released from
	// under that lock takes sessionMu.
	anchor := m.JoinAnchor()
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if m.sizeLocked() == 0 {
		// No joiner ever arrived; describe the two-participant lobby this host opened.
		// Through the router rather than beside it: a dedicated host holds no slot,
		// so its guest takes slot zero and a second rule here would disagree.
		m.openRosterLocked()
		m.seatLocked(m.nextParticipantLocked(m.sessionChain()))
	}
	assigned := m.authorityID()
	for _, p := range m.entriesLocked() {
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
	m.sessionOffer = final
	m.setKeepOutLocked(final.KeepOut)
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
