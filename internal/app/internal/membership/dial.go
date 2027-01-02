package membership

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/siteapi"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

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
// built a world, as is a preview whose anchor does not read, and nothing is held for
// it: its place is assigned at its seat. It proves every place of its kind it keeps, so
// a place one of them waits under is the one its seat is offered.
func DialJoin(cfg config.Membership, wire Wiring, base JoinBase, log *vlog.Log) (*JoinDial, error) {
	dial := network.PreviewSession
	netCfg, proving := joinNetConfig(cfg, wire, log)
	if cfg.Watch {
		// Under a key of its own and showing no sign-in: either would tell who watches.
		dial, netCfg.SignIn = network.WatchSession, ""
	}
	pending, preview, err := dial(cfg.JoinAddress, netCfg)
	if err == nil {
		if _, err = event.ReadJoinAnchor(preview.Anchor); err != nil {
			_ = pending.Close()
			err = link.PlainFailure(fmt.Errorf("join handshake preview: %w", err))
		}
	}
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
	netCfg.Listed = siteapi.ListedLinks
	netCfg.Dial = wire.Relay
	netCfg.ConnectTimeout = network.JoinConnectTimeout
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
	m.sessionOffer = offer
	m.setKeepOutLocked(offer.KeepOut)
	m.sessionMu.Unlock()
	// Identity now, world and roster at the start gate: a mismatched joiner must be
	// refused before the host spends a seat or the rest of the lobby on it. The
	// position is deliberately not checked — the gate carries the host's world, so
	// what tick it has reached is no longer this instance's problem to reproduce.
	an, _ := event.ReadJoinAnchor(offer.Anchor)
	if err := m.JoinAt(an); err != nil {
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
	was, _ := event.ReadJoinAnchor(built.Anchor)
	now, _ := event.ReadJoinAnchor(o.Anchor) // the empty one where it does not read, another game's
	return was.Anchor.Seed == now.Anchor.Seed && was.Anchor.Session == now.Anchor.Session && was.Anchor.ScenarioDigest == now.Anchor.ScenarioDigest &&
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
	an, _ := event.ReadJoinAnchor(o.Anchor)
	want := an.Anchor.ScenarioDigest
	name := cmp.Or(link.PlainLine(an.Anchor.ScenarioID, link.PlainLineMax), "scenario")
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
	an, _ := event.ReadJoinAnchor(o.Anchor)
	name := link.PlainLine(an.Anchor.ScenarioID, link.PlainLineMax)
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
