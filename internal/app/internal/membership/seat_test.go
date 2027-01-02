package membership

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

func TestBotRemovalDoesNotFollowReusedRosterIdentities(t *testing.T) {
	var m Membership
	old := &seat{number: 1, graph: &bot.Graph{Name: "default"}, stop: make(chan os.Signal)}
	old.id.Store(2)
	old.slot.Store(1)
	m.seats = []*seat{old}
	selected := m.botSeats()[0]
	replacement := &seat{number: 2, graph: old.graph, stop: make(chan os.Signal)}
	replacement.id.Store(2)
	replacement.slot.Store(1)
	m.seats = []*seat{replacement}
	if err := m.removeSeat(selected.ID); err == nil || m.botSeats()[0].Stopping {
		t.Fatal("stale selection removed a replacement with the same participant and slot")
	}
	if err := m.removeSeat(replacement.number); err != nil || !m.botSeats()[0].Stopping {
		t.Fatal("current bot could not be removed")
	}
	pending := &seat{number: 3, graph: old.graph, stop: make(chan os.Signal)}
	m.seats = []*seat{pending}
	if !m.botSeats()[0].Joining {
		t.Fatal("pending bot appears admitted")
	}
	if err := m.removeSeat(pending.number); err != nil || !m.botSeats()[0].Stopping {
		t.Fatal("pending bot could not be canceled")
	}
}

// TestABotSeatRefusalIsTheRunsOwnFailure: a bot a scenario seating one player is
// asked to seat is refused as this run's own failure, which no session answered, so
// a run that dials nothing exits as one that failed, never as one a session refused.
func TestABotSeatRefusalIsTheRunsOwnFailure(t *testing.T) {
	t.Parallel()
	sc, err := resource.LoadScenario(resource.Options{Embedded: true})
	if err != nil {
		t.Fatal(err)
	}
	sc.MaxPlayers = 1
	if err := botRefused(sc); err == nil || errors.As(err, new(*network.Refusal)) {
		t.Fatalf("a bot asked of a scenario seating one player is refused %v; want the run's own failure, no session's refusal", err)
	}
}

// wire is one run's end of a session in memory: another run takes what it is sent at
// once, on the sender's goroutine, as its network system would at its next drain.
type wire struct {
	link.Port
	id   uint32
	runs map[uint32]*Membership
}

func (w wire) ParticipantID() uint32 { return w.id }

func (w wire) Send(to uint32, kind uint8, body []byte) bool {
	far, linked := w.runs[to]
	if linked {
		far.onRelayJoin(kind, w.id, body)
	}
	return linked
}

// Every participant is on a link that answers.
func (wire) Heard(uint32) (time.Time, bool) { return time.Now(), true }
func (wire) Disconnect(uint32) bool         { return true }
func (wire) IsRunning() bool                { return true }
func (w wire) PeerCount() int               { return len(w.runs) - 1 }

// sessionLinks is a network system of relayedSession's row: its way to the host is one
// link up, the host's own none, and it carries whoever is behind it, one link down, each
// behind whom carried names, unless its player stopped relaying. One behind whom carried
// names nobody has a link of its own.
type sessionLinks struct {
	behind
	up      uint32
	carried map[uint32]uint32
	gone    uint32 // whose place waits
	left    uint32 // whom no link leads to any more, until their departure crosses
	again   uint32 // who came back last on another run
	in      uint32 // whose arrival here has applied
	stopped bool
}

func (l *sessionLinks) Up() uint32               { return l.up }
func (l *sessionLinks) WayUp(from uint32) bool   { return from != 0 && from == l.up }
func (l *sessionLinks) Carries(uint32) bool      { return !l.stopped }
func (l *sessionLinks) CarriedOn(id, on uint32)  { l.carried[id] = on }
func (l *sessionLinks) Gone(id uint32) bool      { return id == l.gone }
func (l *sessionLinks) RelayReturned(id uint32)  { l.again = id }
func (l *sessionLinks) CrossedIn(id uint32) bool { return id == l.in }
func (l *sessionLinks) LeftBehind(id uint32) (crosses bool) {
	if crosses = id == l.left; crosses {
		l.left = 0
	}
	return crosses
}
func (l *sessionLinks) Carrier(id uint32) (on uint32) {
	for on = l.carried[id]; on != l.up+2 && l.carried[on] != 0; on = l.carried[on] {
	}
	return on
}

// linksOf is the network system relayedSession gave a run.
func linksOf(m *Membership) (links *sessionLinks) {
	m.onNetworkLocked(func(n networkSystem) { links = n.(*sessionLinks) })
	return links
}

// relayedSession is a session in memory of three runs in a row, each over a bare world
// and linked to the one before it: the host, participant 1, a guest that relays for
// others, 2, and a person who came in at that guest's door and relays too, 3.
func relayedSession(t *testing.T) (host, relay, deep *Membership) {
	t.Helper()
	sc, err := resource.LoadScenario(resource.Options{Embedded: true})
	if err != nil {
		t.Fatal(err)
	}
	runs := make(map[uint32]*Membership)
	var roster []network.RosterEntry
	for id := uint32(engine.CoordinatorParticipant); id <= 3; id++ {
		m := wraithWorld()()
		m.run, m.scenario, m.cfg, m.wiring = stubRun{mode: config.ModeHeadless}, &sc, &config.Membership{}, &Wiring{}
		m.life, m.places, m.log = lifecycle.New(lifecycle.Policy{}), NewPlaceKeeper(nil), vlog.Default()
		m.world.Resources.Network = engine.NewNetworkResource(wire{id: id, runs: runs})
		m.world.AddSystem(&sessionLinks{up: id - 1, carried: make(map[uint32]uint32)}, engine.SystemProfile{})
		runs[id] = m
		roster = append(roster, network.RosterEntry{ID: link.PeerID(id), Slot: uint8(id - 1), Key: m.ownKey()})
	}
	for _, m := range runs {
		m.sessionRoster = slices.Clone(roster)
	}
	runs[1].lateJoins.Store(true)
	linksOf(runs[1]).carried[3] = 2 // as its own join named it
	linksOf(runs[2]).carried[3] = 3 // its own link
	return runs[1], runs[2], runs[3]
}

// tickless is an instance the authority protocol is asked nothing of but its tick.
type tickless struct{ converge.Instance }

func (tickless) TickInterval() time.Duration { return parameter.GameUpdateInterval }

// hosting is relay once the session is its own to author, as after a handoff.
func hosting(relay *Membership) *Membership {
	_, relay.authority, _ = converge.New(tickless{}, snapshot.Telemetry{}, relay.world.Resources.Status)
	relay.authority.Open(network.SessionOffer{Host: 2, Term: 2, Roster: relay.sessionRoster}, 2)
	return relay
}

// joinAt is a dial that seats at once at accept and answers its offer with report,
// proving a fresh key and then keys and holding pass, nil for none: what the way in made
// of it, a refusal the seat's or the report's.
func joinAt(accept func(net.Conn) (link.PeerID, error), report network.JoinerReport, pass *network.Signed, keys ...network.Key) error {
	near, far := link.Pipe()
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.Keys, cfg.Passes = append([]network.Key{network.NewKey()}, keys...), []*network.Signed{pass}
	cfg.Dial = func() (net.Conn, error) { return far, nil }
	took := make(chan error, 1)
	go func() {
		_, err := accept(near)
		took <- err
	}()
	pending, offer, err := network.DialSession("", cfg)
	if err != nil {
		return err
	}
	defer pending.Close()
	report.Identity = offer.Identity
	if err := pending.Complete(nil, report); err != nil {
		return err
	}
	return <-took
}

// TestASessionWithNoIdentityFreeSeatsNobody: a successor whose roster and chain name every
// identity a session has turns a newcomer away for the moment, its roster as it was.
func TestASessionWithNoIdentityFreeSeatsNobody(t *testing.T) {
	t.Parallel()
	_, relay, _ := relayedSession(t)
	next, held := hosting(relay), slices.Clone(relay.sessionRoster)
	chain := network.SuccessionChain{}
	for id := link.PeerID(4); id <= parameter.MaxPlayers+1; id++ {
		chain = chain.Append(id, "192.0.2.7:7777")
	}
	next.authority.Open(network.SessionOffer{Host: 2, Term: 2, Roster: held, Chain: chain}, 2)
	err := joinAt(next.sessionAcceptor(nil, true), network.JoinerReport{}, nil)
	if !errors.Is(err, errSessionHandoff) || !slices.Equal(next.sessionRoster, held) {
		t.Fatalf("a newcomer is answered %v, the roster %+v; want it told to come back, the roster %+v", err, next.sessionRoster, held)
	}
}

// TestAKeyTakesBackAPlaceNobodyCarriesAtOnce: the key of a place no link of the host's leads
// to any more is given it in the answer its dial waits for, at a relay's door as at the
// host's, its departure crossing as it asks; one still linked is refused at both. Its
// arrival says that whoever its last run carried is carried no more, a survivor's does not.
func TestAKeyTakesBackAPlaceNobodyCarriesAtOnce(t *testing.T) {
	t.Parallel()
	const person = 3
	for name, way := range map[string]func(host, relay *Membership) func(net.Conn) (link.PeerID, error){
		"the host's door": func(host, _ *Membership) func(net.Conn) (link.PeerID, error) { return host.sessionAcceptor(nil, true) },
		"a relay's door":  func(_, relay *Membership) func(net.Conn) (link.PeerID, error) { return relay.relayAcceptor(nil, true) },
	} {
		host, relay, deep := relayedSession(t)
		in := way(host, relay)
		if err := joinAt(in, network.JoinerReport{}, nil, deep.LocalKey()); !errors.Is(err, errPlaceInUse) || len(host.sessionRoster) != 3 {
			t.Fatalf("%s answered the key of a place still linked %v, the roster %+v; want it in use", name, err, host.sessionRoster)
		}
		linksOf(host).left = person
		if err := joinAt(in, network.JoinerReport{}, nil, deep.LocalKey()); err != nil || len(host.sessionRoster) != 3 {
			t.Errorf("%s answered the key of a place nobody carries %v, the roster %+v; want its place back", name, err, host.sessionRoster)
		}
		host.crossArrivalLocked(2, 1)
		if again := linksOf(host).again; again != 0 {
			t.Errorf("%s: the arrival of %d on the run it had reads as another run's", name, again)
		}
		if host.crossArrivalLocked(person, 2); linksOf(host).again != person {
			t.Errorf("%s: the arrival of a person their key took back does not read as another run's", name)
		}
	}
}

// TestABotJoinsThroughItsHolderAlone: a joiner names the holder its way in stands for
// and no other: nobody at a door, a host's, a relay's or the one a pinned fork kept,
// and this run on a stream of its own bots'; through a relay, nobody or that relay. A
// joiner that names one is a bot whatever else it says.
func TestABotJoinsThroughItsHolderAlone(t *testing.T) {
	t.Parallel()
	const host, relay, person = 1, 2, 3
	away := network.NewKey()
	for _, way := range []struct {
		name           string
		in             func(h, r *Membership, report network.JoinerReport) error
		takes, refuses []link.PeerID
	}{
		{"the host's door", func(h, _ *Membership, report network.JoinerReport) error {
			return joinAt(h.sessionAcceptor(nil, true), report, nil)
		}, []link.PeerID{0}, []link.PeerID{host, person}},
		{"a stream of the host's bots", func(h, _ *Membership, report network.JoinerReport) error {
			return joinAt(h.sessionAcceptor(nil, false), report, nil)
		}, []link.PeerID{host}, []link.PeerID{0, person}},
		{"the door a pinned fork kept", func(h, _ *Membership, report network.JoinerReport) error {
			h.sessionRoster = append(h.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: away.ID()})
			return joinAt(h.returnAcceptor(leftSession{}, nil), report, nil, away)
		}, []link.PeerID{0}, []link.PeerID{host, person}},
		{"a relay's door", func(_, r *Membership, report network.JoinerReport) error {
			return joinAt(r.relayAcceptor(nil, true), report, nil)
		}, []link.PeerID{0}, []link.PeerID{host, relay}},
		{"a stream of a relay's bots", func(_, r *Membership, report network.JoinerReport) error {
			return joinAt(r.relayAcceptor(nil, false), report, nil)
		}, []link.PeerID{relay}, []link.PeerID{0, host}},
		{"a relay's door once it hosts", func(_, r *Membership, report network.JoinerReport) error {
			return joinAt(hosting(r).relayAcceptor(nil, true), report, nil)
		}, []link.PeerID{0}, []link.PeerID{host, relay}},
		{"a stream of its bots once it hosts", func(_, r *Membership, report network.JoinerReport) error {
			return joinAt(hosting(r).relayAcceptor(nil, false), report, nil)
		}, []link.PeerID{relay}, []link.PeerID{0, person}},
		{"a relay's word to the host", func(h, r *Membership, report network.JoinerReport) error {
			leaf, err := relayedPlace(r, nil, network.NewKey())
			if err != nil {
				t.Fatal(err)
			}
			return h.admitRelayedLocked(relay, leaf, report)
		}, []link.PeerID{0, relay}, []link.PeerID{host, person}},
	} {
		for _, holder := range slices.Concat(way.takes, way.refuses) {
			h, r, _ := relayedSession(t)
			err := way.in(h, r, network.JoinerReport{Holder: holder})
			if want := slices.Contains(way.takes, holder); (err == nil) != want {
				t.Errorf("%s answered a joiner naming participant %d as its holder %v; want it taken %t", way.name, holder, err, want)
			}
			if in := h.sessionRoster[len(h.sessionRoster)-1]; err == nil && in.Bot != (in.Holder != 0) {
				t.Errorf("%s holds a joiner that named participant %d as %+v; want it a bot where it is held alone", way.name, holder, in)
			}
		}
	}
}

// TestAForksDoorTakesBackAPersonStartedAgain: a person's place is kept for the session their
// relay left as it forked, which its -relay door goes on naming, so the key of a process
// started again takes the place back there, and again once it has been back in the fork.
func TestAForksDoorTakesBackAPersonStartedAgain(t *testing.T) {
	t.Parallel()
	fork, _, _ := relayedSession(t)
	user := newPlaces()
	before := NewPlaceKeeper(user.process())
	p := person(before, 3)
	before.store.(*memoryPlaces).end()
	fork.sessionRoster = append(fork.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: p.id()})
	for _, when := range []string{"as its relay forked", "after it came back"} {
		k := NewPlaceKeeper(user.process())
		dial := k.dial(false, config.JoinPlace{})
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.Keys, cfg.Kept = []network.Key{network.NewKey()}, dial.proofs
		near, far := link.Pipe()
		cfg.Dial = func() (net.Conn, error) { return far, nil }
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = fork.returnAcceptor(leftSession{key: kept}, nil)(near)
		}()
		pending, offer, err := network.DialSession(keptAt, cfg)
		if err != nil || offer.Assigned != 4 {
			t.Fatalf("a person started again %s was given place %d (%v) at the fork's door; want its own, 4", when, offer.Assigned, err)
		}
		if k.take(offer, false) == nil {
			t.Fatalf("a person started again %s holds no place", when)
		}
		_ = pending.Complete(errors.New("the process ended"), network.JoinerReport{})
		<-done // its place is its Wraith's again
		pending.Close()
		k.store.(*memoryPlaces).end()
	}
}

// TestARelayedStepIsTakenOnTheLinkItsRelayIsHeardOn: a step passed on is its relay's word
// where the host hears that relay on the link the step came on. In the name of one heard
// on another, of the host itself or of nobody, or up a path no relays could have written,
// it is issued no challenge to seat a bot with, ends the play of nobody and names no door.
func TestARelayedStepIsTakenOnTheLinkItsRelayIsHeardOn(t *testing.T) {
	t.Parallel()
	const relay, deep, held = 2, 3, 4
	long := make([]link.PeerID, parameter.NetworkRelayHopLimit+1)
	for i := range long {
		long[i] = deep + link.PeerID(i)
	}
	for name, tt := range map[string]struct {
		path []link.PeerID
		on   uint32 // the link the host hears participant 3 on
		want int
	}{
		"a relay behind the link":                  {[]link.PeerID{deep}, relay, 1},
		"a relay two behind it":                    {[]link.PeerID{deep, 9}, relay, 1},
		"a relay heard on another link":            {[]link.PeerID{deep}, 9, 0},
		"a relay heard on none":                    {[]link.PeerID{deep}, 0, 0},
		"the host":                                 {[]link.PeerID{engine.CoordinatorParticipant}, relay, 0},
		"nobody":                                   {[]link.PeerID{0}, relay, 0},
		"a relay past nobody":                      {[]link.PeerID{deep, 0}, relay, 0},
		"a relay on its path twice":                {[]link.PeerID{deep, 9, deep}, relay, 0},
		"a relay past the link":                    {[]link.PeerID{deep, relay}, relay, 0},
		"a relay further than an artifact travels": {long, relay, 0},
	} {
		host, _, _ := relayedSession(t)
		linksOf(host).carried[deep], linksOf(host).in = tt.on, held
		host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: held, Slot: 3, Holder: tt.path[0]})
		_, host.authority, host.reach = converge.New(tickless{}, snapshot.Telemetry{}, host.world.Resources.Status)
		host.authority.Open(network.SessionOffer{Host: 1, Term: network.FirstTerm, Roster: host.sessionRoster}, 1)
		for _, step := range []network.RelayJoin{{Step: network.RelayNonce}, {Step: network.RelayAbandon, Leaf: held},
			{Step: network.RelayDoor, Door: "10.0.0.4:7001"}} {
			step.Path = tt.path
			body, _ := json.Marshal(step) // plain data cannot fail to encode
			host.decideRelayJoinLocked(relay, body)
		}
		if issued, crossed, doors := len(host.relayNonces), host.world.Resources.Event.Queue.Len(), len(host.authority.Chain()); issued != tt.want || crossed != tt.want || doors != tt.want {
			t.Errorf("steps in the name of %s were issued %d challenges, crossed %d departures and named %d doors, want %d of each", name, issued, crossed, doors, tt.want)
		}
	}
}

// TestARelayedStepNotTakenIsAnswered: the step a relayed dial waits on is refused by who
// cannot take it, the host or a relay on the way to it, with what the dialer may do: ask
// again in a moment, or not at all.
func TestARelayedStepNotTakenIsAnswered(t *testing.T) {
	t.Parallel()
	ask := func(step network.RelayStep) func(_, _, deep *Membership) error {
		return func(_, _, deep *Membership) error {
			_, err := deep.askAuthority(network.RelayJoin{Step: step})
			return err
		}
	}
	for name, tt := range map[string]struct {
		ask  func(host, relay, deep *Membership) error
		want network.Retry
	}{
		"a relay heard on another link": {func(host, _, deep *Membership) error {
			linksOf(host).carried[3] = 9
			return ask(network.RelayNonce)(host, nil, deep)
		}, network.RetrySoon},
		"a relay the one before it does not carry": {func(_, relay, deep *Membership) error {
			linksOf(relay).stopped = true
			return ask(network.RelayNonce)(nil, relay, deep)
		}, network.RetrySoon},
		"a place, the host's game taking no joins yet": {func(host, _, deep *Membership) error {
			host.lateJoins.Store(false)
			_, err := relayedPlace(deep, nil, network.NewKey())
			return err
		}, network.RetrySoon},
		"a step the host's build does not take": {ask(network.RelayNonce + 1), network.RetryLater},
		"proofs over another relay's challenge": {func(_, relay, deep *Membership) error {
			challenge, err := relay.relayNonce()
			if err != nil {
				t.Fatal(err)
			}
			_, err = deep.relayAssign(3, network.Admission{Nonce: challenge, Proofs: []network.Proof{network.NewKey().Prove(challenge, nil)}})
			return err
		}, network.RetryNever},
	} {
		if err := tt.ask(relayedSession(t)); err == nil || network.RetryOf(err) != tt.want {
			t.Errorf("%s was answered %v; want a refusal its dialer retries as %d", name, err, tt.want)
		}
	}
}

// TestARelayedStepsAnswerComesFromTheWayUp: a relay takes the answer to a step from the
// link it reaches the host on, never from one behind it: its own, which wakes the wait,
// and one it passes down, which names the joiner as behind the relay that asked.
func TestARelayedStepsAnswerComesFromTheWayUp(t *testing.T) {
	t.Parallel()
	const host, behind, asked, joiner = 1, 3, 9, 4
	_, relay, _ := relayedSession(t)
	answer := make(chan network.RelayAdmit, 1)
	relay.relay.nonce, relay.relay.answer = 7, answer
	own, _ := json.Marshal(network.RelayAdmit{Nonce: 7, Challenge: "asked"}) // plain data cannot fail to encode
	passed, _ := json.Marshal(network.RelayAdmit{Path: []link.PeerID{asked, behind}, Offer: network.SessionOffer{Assigned: joiner}})
	for _, tt := range []struct{ from, woken, named uint32 }{{behind, 0, 0}, {host, 1, asked}} {
		relay.onRelayJoin(uint8(network.MsgRelayAdmit), tt.from, own)
		relay.onRelayJoin(uint8(network.MsgRelayAdmit), tt.from, passed)
		if woken, named := uint32(len(answer)), linksOf(relay).carried[joiner]; woken != tt.woken || named != tt.named {
			t.Errorf("answers from participant %d woke %d waits and named a joiner behind %d, want %d and %d", tt.from, woken, named, tt.woken, tt.named)
		}
	}
}

// TestARelayPassesOnAStepOnlyOfWhomItHearsThere: a relay sends a step on toward the host
// where it hears the relay that asked on the link the step came on. In the name of one it
// hears elsewhere, or nowhere, the step goes no further and its asker is told to ask again
// in a moment.
func TestARelayPassesOnAStepOnlyOfWhomItHearsThere(t *testing.T) {
	t.Parallel()
	const behind, asked = 3, 9
	for name, tt := range map[string]struct {
		on   uint32 // whom the relay hears participant 9 behind
		want int
	}{"heard there": {behind, 1}, "heard on another link": {5, 0}, "heard on none": {0, 0}} {
		host, relay, _ := relayedSession(t)
		_, _, asker := relayedSession(t)
		linksOf(host).carried[asked], linksOf(relay).carried[asked] = 2, tt.on
		linksOf(asker).up, relay.SessionTransport().(wire).runs[asked] = behind, asker
		waits := make(chan network.RelayAdmit, 1)
		asker.relay.nonce, asker.relay.answer = 7, waits
		relay.passRelayJoinLocked(behind, network.RelayJoin{Step: network.RelayNonce, Nonce: 7, Path: []link.PeerID{asked}})
		if len(waits) != 1 {
			t.Fatalf("a step of a relay %s was answered %d times, want once", name, len(waits))
		}
		issued, refused := len(host.relayNonces), (<-waits).Refused()
		if issued != tt.want || (refused == nil) != (tt.want == 1) || refused != nil && network.RetryOf(refused) != network.RetrySoon {
			t.Errorf("a step of a relay %s was issued %d challenges and answered %v, want %d, or a retry in a moment", name, issued, refused, tt.want)
		}
	}
}

// TestEveryDoorNamesTheLeafItServes: under the TLS a run ends itself, each handshake its
// ports serve names the certificate it holds, which a dial's proofs are bound to: a
// joiner's and a viewer's at the host's, a guest's own port, which takes the session's
// joins once that guest took it over, and the door a pinned fork kept.
func TestEveryDoorNamesTheLeafItServes(t *testing.T) {
	t.Parallel()
	served, err := link.SelfSignedTLS([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	_, run, _ := relayedSession(t)
	run.cfg.TLS = served
	joins := func(accept func(net.Conn) (link.PeerID, error)) func(net.Conn) error {
		return func(conn net.Conn) error { _, err := accept(conn); return err }
	}
	for name, door := range map[string]struct {
		kind  link.MessageType
		serve func(net.Conn) error
	}{
		"the host's door":      {network.MsgSessionRoute, joins(run.sessionAcceptor(nil, true))},
		"its viewers'":         {network.MsgSessionWatch, run.watchAcceptor(nil, false)},
		"a guest's own port":   {network.MsgSessionRoute, joins(run.relayAcceptor(nil, true))},
		"the door a fork kept": {network.MsgSessionRoute, joins(run.returnAcceptor(leftSession{}, nil))},
	} {
		near, far := net.Pipe()
		go func() { _ = door.serve(tls.Server(far, served)); _ = far.Close() }()
		dial := tls.Client(near, &tls.Config{InsecureSkipVerify: true})
		var ask network.AuthResponse
		if err := link.NewMessage(door.kind, nil).Encode(dial); err != nil {
			t.Fatal(err)
		}
		msg, err := link.Decode(dial)
		if err != nil || msg.Type != network.MsgAuthResponse || json.Unmarshal(msg.Payload, &ask) != nil {
			t.Fatalf("%s answered %v, %v; want its question", name, msg, err)
		}
		if len(ask.Leaves) != 1 || !bytes.Equal(ask.Leaves[0], network.LeafBinding(served)) {
			t.Errorf("%s names the leaves %x, not the one it serves", name, ask.Leaves)
		}
		_ = near.Close()
	}
}

// relayedPlace is the place the host gives a dial that proves keys and shows pass, nil
// for none, and that r carries to it, as r's door asks for one.
func relayedPlace(r *Membership, pass *network.Signed, keys ...network.Key) (link.PeerID, error) {
	challenge, err := r.relayNonce()
	if err != nil {
		return 0, err
	}
	dial := network.Admission{Nonce: challenge, Shown: pass}
	for _, k := range keys {
		dial.Proofs = append(dial.Proofs, k.Prove(challenge, nil))
	}
	offer, err := r.relayAssign(link.PeerID(r.localParticipant()), dial)
	return offer.Assigned, err
}
