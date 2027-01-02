package membership

import (
	"errors"
	"fmt"
	"slices"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/app/internal/corrector"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/siteapi"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// errJoinMidRun is returned by Join, the admission that re-derives the world, when
// the two participants are not at the same position; JoinAt admits at any tick for
// a caller that installs the world it is sent.
var errJoinMidRun = errors.New("join: participants are not at the same position")

// JoinAnchor describes this session to a participant that wants to share it: the
// identity VerifyAnchor already checks, plus the live D-14 map latch.
// The terminal fields describe this instance and the joiner ignores them.
func (m *Membership) JoinAnchor() event.JoinAnchor {
	var out event.JoinAnchor
	m.world.RunSafe(func() { out = m.joinAnchorLocked() })
	return out
}

// joinAnchorLocked is JoinAnchor for a caller that already holds the world lock —
// the operator `:host` path does, because mode/ runs inside it.
// Caller MUST hold updateMutex.
func (m *Membership) joinAnchorLocked() event.JoinAnchor {
	an := m.run.BuildAnchor()
	an.Schema = event.JournalSchema
	cfg := m.world.Resources.Config
	an.MapWidth, an.MapHeight, an.CropOnResize = cfg.MapWidth, cfg.MapHeight, cfg.CropOnResize
	an.CellAspect = float64(cfg.CellAspect)
	st := m.world.Resources.Event.Queue.Stamp()
	an.Run, an.Tick = st.Run, st.Tick
	return event.JoinAnchor{Anchor: an}
}

// Join admits this run into the session an anchor describes: it verifies the
// identity, refuses a position it cannot reconstruct, and adopts the map latch. Call
// after NewHeadless, before the first Tick. JoinAt is the same admission for a
// participant that receives the world instead of re-deriving it.
func (m *Membership) Join(j event.JoinAnchor) error { return m.join(j, false) }

// JoinAt admits this run into a session at whatever tick the host has reached. The
// caller installs the capture; this only checks that the two instances are the same
// simulation and adopts the shared bounds.
func (m *Membership) JoinAt(j event.JoinAnchor) error { return m.join(j, true) }

func (m *Membership) join(j event.JoinAnchor, midRun bool) error {
	an := j.Anchor
	if err := corrector.FirstAnchorMismatch("join", m.run.SessionAnchorFields(an)); err != nil {
		return err
	}
	if an.MapWidth <= 0 || an.MapHeight <= 0 {
		return fmt.Errorf("join: anchor carries no map latch (%dx%d)", an.MapWidth, an.MapHeight)
	}
	if st := m.run.Position(); !midRun && (st.Run != an.Run || st.Tick != an.Tick) {
		return fmt.Errorf("%w: host at run %d tick %d, this instance at run %d tick %d",
			errJoinMidRun, an.Run, an.Tick, st.Run, st.Tick)
	}
	m.adoptMapLatch(an)
	return nil
}

// JoinSession verifies a coordinator offer and adopts its map and roster. It is the
// tick-zero form, kept for a harness that builds both worlds itself; the session
// path takes JoinSessionAt.
func (m *Membership) JoinSession(o network.SessionOffer) error {
	if err := m.validateSessionOffer(o, o.Assigned); err != nil {
		return err
	}
	an, _ := event.ReadJoinAnchor(o.Anchor)
	if err := m.Join(an); err != nil {
		return err
	}
	m.openAuthority(o, o.Assigned)
	return m.configureSessionRoster(o, o.Assigned)
}

// JoinSessionAt admits this instance into a running session by installing the host's
// world rather than reproducing it, in the order that is the whole of the join: the
// map latch, which a capture's placements are relative to; the FSM boot's queued spawn,
// which declares the cursor template; the staged install; then the roster on the
// installed world. bytes is the capture's wire cost, zero for one this run did not receive.
func (m *Membership) JoinSessionAt(o network.SessionOffer, cap snapshot.SharedCapture, bytes int) error {
	if err := m.validateSessionOffer(o, o.Assigned); err != nil {
		return err
	}
	an, _ := event.ReadJoinAnchor(o.Anchor)
	if err := m.JoinAt(an); err != nil {
		return err
	}
	m.openAuthority(o, o.Assigned)
	m.scheduler.Settle()

	staged, err := m.glue.StageShared(cap)
	if err != nil {
		return fmt.Errorf("join capture: %w", err)
	}
	if err := staged.Commit(); err != nil {
		return err
	}
	stage, commit := staged.Timings()
	m.log.Info("session", "msg", "join installed the session world",
		"tick", cap.Header.Tick, "run", cap.Header.Run,
		"stage_us", stage.Microseconds(), "commit_us", commit.Microseconds())

	// The world a join installs is the host's current keyframe, which is what the
	// deltas that follow it are computed against. Adopting it here is what lets a
	// participant start applying corrections at the next cadence rather than at the
	// next keyframe.
	m.adoptCorrectionBaseline(cap, bytes)

	return m.bindSessionControl(o, o.Assigned)
}

// HoldKey holds this run's place under k, for a harness that adopts a session with
// no handshake to prove a key in (JoinSession, HostSession); a dial's seat holds its
// own (bindSeat) and a host its first roster entry's (ownKey).
func (m *Membership) HoldKey(k network.Key) {
	m.place.Store(m.places.issue(m.wiring.Holder != 0, k, nil, parameter.NoPlayerSlot, ""))
}

// HostSession applies the same map and roster sequence after a guest accepts.
func (m *Membership) HostSession(o network.SessionOffer) error {
	if err := m.validateSessionOffer(o, o.Host); err != nil {
		return err
	}
	an, _ := event.ReadJoinAnchor(o.Anchor)
	m.adoptMapLatch(an.Anchor)
	m.openAuthority(o, o.Host)
	m.authority.PublishChain()
	return m.configureSessionRoster(o, o.Host)
}

func (m *Membership) validateSessionOffer(o network.SessionOffer, local link.PeerID) error {
	if err := o.Validate(); err != nil {
		return err
	}
	// The ceiling is on cursors rather than on participants: a dedicated host holds
	// a roster entry and an identity, and no slot on the map.
	if n := cursorParticipants(o.Roster); n > parameter.MaxPlayers {
		return fmt.Errorf("join roster has %d cursors, maximum is %d", n, parameter.MaxPlayers)
	}
	for _, p := range o.Roster {
		if p.Slot == parameter.NoPlayerSlot {
			continue
		}
		if int(p.Slot) >= parameter.MaxPlayers || int(p.ID) > parameter.MaxPlayers+1 {
			return fmt.Errorf("join roster assignment id %d slot %d exceeds maximum %d", p.ID, p.Slot, parameter.MaxPlayers)
		}
	}
	if _, ok := o.Entry(local); !ok {
		return fmt.Errorf("join roster omits local participant %d", local)
	}
	return nil
}

// cursorParticipants counts the roster entries that own a cursor.
func cursorParticipants(participants []network.RosterEntry) int {
	n := 0
	for _, p := range participants {
		if p.Slot != parameter.NoPlayerSlot {
			n++
		}
	}
	return n
}

// configureSessionRoster creates slots in coordinator order, then applies local control.
func (m *Membership) configureSessionRoster(o network.SessionOffer, local link.PeerID) error {
	participants := make([]network.RosterEntry, 0, len(o.Roster))
	for _, p := range o.Roster {
		if p.Slot != parameter.NoPlayerSlot {
			participants = append(participants, p)
		}
	}
	slices.SortFunc(participants, func(x, y network.RosterEntry) int { return int(x.Slot) - int(y.Slot) })

	// The boot script's cursor spawn may still be queued: the FSM enters its boot
	// state inside New and nothing has ticked yet. Settling it is what publishes the
	// template every rostered cursor is then created, placed and armed from.
	m.scheduler.Settle()

	var t engine.CursorTemplate
	m.world.RunSafe(func() { t = m.world.Resources.Player.Template() })

	for _, p := range participants {
		var exists bool
		m.world.RunSafe(func() { exists = m.world.Resources.Player.Slot(p.Slot) != 0 })
		if exists {
			continue
		}
		m.ctx.PushEventOrigin(event.EventCursorSpawnRequest, &event.CursorSpawnRequestPayload{
			Slot: p.Slot, Origin: t.Origin, X: t.X, Y: t.Y, Control: uint8(component.ControlRemote), PeerID: uint32(p.ID), Holder: uint32(p.Holder),
			Bot: p.Bot, Heat: t.Heat, Energy: t.Energy,
		}, event.OriginDebug)
		m.scheduler.Settle()
	}

	var count int
	m.world.RunSafe(func() { count = m.world.Resources.Player.Count() })
	if count != len(participants) {
		return fmt.Errorf("join roster created %d cursors, want %d", count, len(participants))
	}
	if err := m.bindSessionControl(o, local); err != nil {
		return err
	}
	// Arming is a local-cursor operation; a dedicated host has none to arm.
	if assignment, ok := o.Entry(local); ok && assignment.Slot != parameter.NoPlayerSlot {
		m.ctx.PushLocal(event.EventCursorArmRequest,
			&event.CursorArmRequestPayload{Heat: t.Heat, Energy: t.Energy})
		m.scheduler.Settle()
	}
	m.world.RunSafe(m.ctx.PublishMapLock)
	return nil
}

// bindSessionControl applies the D-13 control assignment over a roster that already
// exists: who owns each cursor, and which this instance drives. It creates nothing —
// the cursor this participant takes arrives as the EventParticipantJoined crossing at
// one agreed tick, the only way a shared entity may be created after tick zero
// (D-11), so a slot the offer names and the world does not hold is normal here.
func (m *Membership) bindSessionControl(o network.SessionOffer, local link.PeerID) error {
	m.world.RunSafe(func() { m.bindCursorOwnersLocked(o.Roster, local) })
	localAssignment, ok := o.Entry(local)
	if !ok {
		return fmt.Errorf("join roster omits local participant %d", local)
	}
	// A participant drives the cursor in its place and none while the place holds
	// none, its Wraith, or the cursor of the run it took the place back from, which
	// its arrival brings or takes back as it crosses: the boot slot is another's. A
	// cursorless one takes the sentinel for good, so every "is this my cursor" test
	// answers no.
	slot := localAssignment.Slot
	m.world.RunSafe(func() {
		e := m.world.Resources.Player.Slot(slot)
		waits := e == 0 || m.world.Components.Wraith.HasEntity(e)
		m.world.Supersede(localAssignment.Away && !waits)
		if waits || localAssignment.Away {
			slot = parameter.NoPlayerSlot
		}
	})
	if slot != m.LocalSlot() {
		m.ctx.PushEventOrigin(event.EventCursorSetLocalRequest, &event.CursorSetLocalPayload{Slot: slot}, event.OriginDebug)
		m.scheduler.Settle()
	}
	m.world.RunSafe(m.ctx.PublishMapLock)
	return nil
}

// bindCursorOwnersLocked writes each slot's owning participant onto its cursor, and
// which of them this instance drives: a slot no roster attributes is a participant
// a succession cannot see leave. A Wraith keeps the owner it left with, driven by
// nobody, under the key the roster names, which a session a run opens names afresh
// for its bots. Caller MUST hold updateMutex.
func (m *Membership) bindCursorOwnersLocked(participants []network.RosterEntry, local link.PeerID) {
	roster := m.world.Resources.Player
	for _, p := range participants {
		if p.Slot == parameter.NoPlayerSlot {
			continue
		}
		e := roster.Slot(p.Slot)
		c, ok := m.world.Components.Cursor.GetPtr(e)
		switch {
		case !ok:
		case m.world.Components.Wraith.HasEntity(e):
			if c.PeerID == uint32(p.ID) {
				c.Key = p.Key
			}
		default:
			c.PeerID, c.Holder, c.Bot, c.Key = uint32(p.ID), uint32(p.Holder), p.Bot, p.Key
			c.Control = component.ControlRemote
			if p.ID == local {
				c.Control = component.ControlLocal
			}
		}
	}
}

// LocalSlot returns the roster slot this instance's input follows.
func (m *Membership) LocalSlot() uint8 {
	var slot uint8
	m.world.RunSafe(func() { slot = m.world.Resources.Player.LocalSlot() })
	return slot
}

// localParticipant is this instance's session identity, zero outside a session.
func (m *Membership) localParticipant() uint32 {
	var id uint32
	m.world.RunSafe(func() { id = m.world.LocalParticipant() })
	return id
}

// adoptMapLatch applies the host's bounds through the D-14 authority — the map
// setup path — rather than by writing Config, so grid, camera and cursors reflow as
// they would for a map script and entities are kept. Config.MapWidth has already
// installed the latch, so this is the confirmation; it runs unconditionally because
// the event is part of the session's record stream a replay has to see.
func (m *Membership) adoptMapLatch(an event.JournalAnchor) {
	m.ctx.PushEventOrigin(event.EventMapSetup, &event.MapSetupPayload{
		Width: an.MapWidth, Height: an.MapHeight, CropOnResize: an.CropOnResize,
	}, event.OriginDebug)
	m.scheduler.Settle()
}

// AttachTransport binds a transport to this run, for a harness or an embedder that
// builds its own endpoint instead of taking the one NetworkService contributes.
// NetworkSystem reads the port per tick, so this needs no re-registration.
func (m *Membership) AttachTransport(port link.Port) {
	m.world.RunSafe(func() { m.attachTransportLocked(port) })
}

// attachTransportLocked is AttachTransport for a caller that already holds the
// world lock — the operator command path does, because mode/ runs inside it.
// Caller MUST hold updateMutex.
func (m *Membership) attachTransportLocked(port link.Port) {
	m.attachResourceLocked(engine.NewNetworkResource(port))
}

// attachResourceLocked binds r, a transport under the identity this run has on it,
// to the world. Caller MUST hold updateMutex.
func (m *Membership) attachResourceLocked(r *engine.NetworkResource) {
	m.BindSessionHooks(r)
	term, holder := m.AuthorityStamp()
	if holder != 0 {
		r.Authority.Store(holder)
		r.Term.Store(uint64(term))
	}
	m.world.Resources.Network = r
	m.world.MarkSessionShared()
	m.world.LatchSession()
	m.ctx.PublishMapLock()
}

// BindSessionHooks answers a network resource from this run's session layer, the
// service's endpoint and an attached one alike.
func (m *Membership) BindSessionHooks(r *engine.NetworkResource) {
	r.Relay = uint32(m.joinedThrough)
	r.OnDeparture = m.participantDeparted
	// Replays and staging worlds apply roster changes without ending their viewer.
	if _, live := r.Port.(link.PeerDroppingPort); live {
		r.OnDismissed = func(shed, dropped bool) {
			m.shed.Store(shed)
			m.wasDropped.Store(dropped)
			m.HaltSeats(false)
			// The place is gone, and its key with it.
			if p := m.place.Swap(nil); p != nil {
				m.places.forget(p)
			}
			// A person the host dropped plays on alone, as after :leave; any other
			// run ends with its session, and a dropped bot's holder is told.
			if dropped && m.run.Mode() == config.ModePlay {
				m.ctx.SetStatusMessage("Dropped by the host; playing on alone", parameter.StatusAlert)
				m.leaving.Store(true)
				return
			}
			m.dismissed.Store(true)
		}
		r.OnDropped = m.keepOutKey
	}
	// The correction queue takes bytes and nothing else: this runs inside a tick,
	// and decoding or installing a correction here would do both under the lock the
	// install itself needs.
	r.OnCorrection = m.receiveCorrection
	r.OnSelective = m.receiveSelective
	r.OnTickClosed = m.tickClosed
	r.OnAuthority = m.receiveAuthorityFrame
	r.OnPeerLost = m.reportPeerLost
	r.OnSessionRestart = m.receiveSessionRestart
	r.OnRelayJoin = m.onRelayJoin
	r.SeatsOnly = m.seatsOnly
	r.OnAuthorityAhead = m.authorityAhead
	r.OnHoldEnded = m.holdEnded
	r.DismissWraith = m.nextDismissal
	r.WraithKept = m.wraithKept
	r.OnReturn = m.participantHeard
	// Read as each artifact arrives, since the context is built after the world.
	r.Relaying = func() bool { return m.ctx.Relaying.Load() }
	r.OnPlayerFrame = m.receivePlayerFrame
}

// authorityAhead marks a hold the host has run past: a held host sends no epoch, so
// one past this instance's tick is the resume. The hold ends after the off-tick
// drain, since ending it settles, which a system mid-drain must not. Caller MUST
// hold updateMutex.
func (m *Membership) authorityAhead() {
	if m.ctx.TimeCtl.Held() {
		m.hostResumed = true
	}
}

// releaseHold ends a hold no command here ends through the request a command makes,
// settled at once: the hold ends in the pass that dispatches the request, as on a
// replay of this run, which has no link or succession to end it, so input settled
// beside it counts alike on both. Caller MUST hold updateMutex, between two ticks.
func (m *Membership) releaseHold(said string) {
	if !m.ctx.TimeCtl.Held() {
		return
	}
	start := m.ctx.TimeCtl.Holds(engine.HoldStart)
	m.ctx.PushLocalOrigin(event.EventGameHoldRequest, &event.GamePausePayload{Paused: false}, event.OriginSession)
	m.scheduler.SettleLocked()
	if !start { // the game moving is a start's answer
		m.ctx.SetStatusMessage(said, parameter.StatusNotice)
	}
}

// wraithKept reports whether a participant's Wraith is on its way back: a dial took
// its place back, or its arrival crossed and has yet to apply.
func (m *Membership) wraithKept(participant uint32) bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.hereLocked(link.PeerID(participant))
}

// restartWaitsLocked has the authority start every Wraith's wait over once a door
// stands where the session had none: whoever is away could not come back before.
// Caller MUST hold updateMutex.
func (m *Membership) restartWaitsLocked() {
	m.sessionMu.Lock()
	away := m.anyAwayLocked()
	m.sessionMu.Unlock()
	if !away {
		return
	}
	m.onNetworkLocked(networkSystem.RestartWraithWaits)
}

// LeavePlace gives up the place this run is in its session under, which its key takes
// back.
func (m *Membership) LeavePlace() {
	if p := m.place.Swap(nil); p != nil {
		m.places.release(p)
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
			if door, pin, err = siteapi.RequestSession(site.Addr, players, bots, scenario, m.wiring.SignIns.Token(site.Addr)); err == nil {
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
