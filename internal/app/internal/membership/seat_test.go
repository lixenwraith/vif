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
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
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
	engine.NetworkPort
	id   uint32
	runs map[uint32]*Membership
}

func (w wire) ParticipantID() uint32 { return w.id }

func (w wire) Send(to uint32, kind uint8, body []byte) bool {
	w.runs[to].onRelayJoin(kind, w.id, body)
	return true
}

// Every participant is on a link that answers.
func (wire) Heard(uint32) (time.Time, bool) { return time.Now(), true }
func (wire) Disconnect(uint32) bool         { return true }

// sessionLinks is a network system whose way to the host is one link up, the host's own
// none, that carries whoever is behind it, each on the link carried names.
type sessionLinks struct {
	behind
	up      uint32
	carried map[uint32]uint32
}

func (l sessionLinks) Up() uint32              { return l.up }
func (sessionLinks) Carries(uint32) bool       { return true }
func (l sessionLinks) CarriedOn(id, on uint32) { l.carried[id] = on }

// linksOf is the network system relayedSession gave a run.
func linksOf(m *Membership) (links sessionLinks) {
	m.linksLocked(func(l relayLinks) { links = l.(sessionLinks) })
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
		m.world.AddSystem(sessionLinks{up: id - 1, carried: make(map[uint32]uint32)}, engine.SystemProfile{})
		runs[id] = m
		roster = append(roster, network.RosterEntry{ID: link.PeerID(id), Slot: uint8(id - 1), Key: m.ownKey()})
	}
	for _, m := range runs {
		m.sessionRoster = slices.Clone(roster)
	}
	runs[1].lateJoins.Store(true)
	linksOf(runs[1]).carried[3] = 2 // as its own join named it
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
			return joinAt(h.returnAcceptor("", nil), report, nil, away)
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

// TestNoRelaySpeaksForTheHostOrNobody: a step passed on names the relay that asked, never
// the host itself or nobody, so none is issued a challenge to seat a bot the host holds
// with, or ends the play of the host's bot or of a person, whom no relay holds.
func TestNoRelaySpeaksForTheHostOrNobody(t *testing.T) {
	t.Parallel()
	const relay, person, bot = 2, 3, 4
	for _, named := range []link.PeerID{0, engine.CoordinatorParticipant} {
		host, _, _ := relayedSession(t)
		host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: bot, Slot: 3, Holder: engine.CoordinatorParticipant, Bot: true})
		for _, step := range []network.RelayJoin{{Step: network.RelayNonce}, {Step: network.RelayAbandon, Leaf: person}, {Step: network.RelayAbandon, Leaf: bot}} {
			step.Path = []link.PeerID{named}
			body, _ := json.Marshal(step) // plain data cannot fail to encode
			host.decideRelayJoinLocked(relay, body)
		}
		if issued, crossed := len(host.relayNonces), host.world.Resources.Event.Queue.Len(); issued != 0 || crossed != 0 {
			t.Errorf("steps passed on in the name of participant %d were issued %d challenges and crossed %d departures; want neither", named, issued, crossed)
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
		"the door a fork kept": {network.MsgSessionRoute, joins(run.returnAcceptor("", nil))},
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
		if !bytes.Equal(ask.Leaf, network.LeafBinding(served)) {
			t.Errorf("%s names the leaf %x, not the one it serves", name, ask.Leaf)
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
