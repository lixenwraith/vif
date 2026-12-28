package membership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// TestARefusedWatchDialIsItsDoorsToClose: the watch handshake hands a dial it turns away
// back to its door open, since a close there waits on the far end with the handshake held.
func TestARefusedWatchDialIsItsDoorsToClose(t *testing.T) {
	m := &Membership{cfg: &config.Membership{SessionName: "s"}, log: vlog.Default()}
	near, far := net.Pipe()
	defer far.Close()
	go func() {
		_ = link.NewMessage(network.MsgSessionWatch, []byte("another")).Encode(far)
		_, _ = io.Copy(io.Discard, far)
	}()
	if err := m.watchAcceptor(nil, false)(near); err == nil {
		t.Fatal("a dial to watch another session was served")
	}
	if err := near.SetDeadline(time.Time{}); err != nil {
		t.Fatalf("a refused dial left its handshake closed: %v", err)
	}
}

// A door that takes tickets charges the join budget to the player the ticket
// names, since every dial reaches it from the router's address: two tickets for
// one subject spend that subject's budget, and the address spends none and has no
// share of the handshakes to spend.
func TestATicketedDoorBudgetsTheTicketsSubject(t *testing.T) {
	router, dialer := network.NewKey(), network.NewKey()
	m := &Membership{
		cfg:        &config.Membership{SessionName: "s", TicketKeys: [][]byte{router.Public()}},
		admissions: network.NewAdmissionLimiterOf(time.Minute, 1),
	}
	if m.joinBudget() != nil || hostNetwork(*m.cfg, "").HandshakeShare != 0 {
		t.Fatal("a ticketed door charges the address, or holds it to a share of its handshakes")
	}
	hook := m.ticketHook(network.AdmitPlay)
	mint := func(subject string) *network.Signed {
		t.Helper()
		ticket, err := network.SignTicket(router, network.TicketBody{Session: "s", Kind: network.AdmitPlay,
			Subject: subject, Key: dialer.Public()}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return ticket
	}
	keys := []string{dialer.ID()}
	if body, err := hook(mint("acct:7"), keys); err != nil || body.Subject != "acct:7" {
		t.Fatalf("the first ticket: %+v, %v", body, err)
	}
	if _, err := hook(mint("addr:198.51.100.7"), keys); err != nil {
		t.Fatalf("another subject's ticket: %v", err)
	}
	_, err := hook(mint("acct:7"), keys)
	var refused *network.Refusal
	if !errors.As(err, &refused) || refused.Code != network.RefusalBudget {
		t.Fatalf("the subject's second ticket in the window: %v", err)
	}
	m.cfg.TicketKeys = nil
	if m.joinBudget() == nil || m.ticketHook(network.AdmitPlay) != nil || hostNetwork(*m.cfg, "").HandshakeShare == 0 {
		t.Fatal("an open door's budget, gate or share an address")
	}
}

// TestATicketedDoorTakesATicketForItsOwnDoorAlone: the hook admits a ticket naming the
// router's id for the game this run routes, as its tunnel holds it when the dial comes,
// and in a run that routes none one naming no door; any other door's is refused, and
// every one while the game has no name yet.
func TestATicketedDoorTakesATicketForItsOwnDoorAlone(t *testing.T) {
	router, dialer := network.NewKey(), network.NewKey()
	m := &Membership{
		cfg:        &config.Membership{SessionName: "s", TicketKeys: [][]byte{router.Public()}},
		admissions: network.NewAdmissionLimiter(),
	}
	hook := m.ticketHook(network.AdmitPlay)
	doors := []string{"", "0011223344556677", "8899aabbccddeeff"}
	ended, end := context.WithCancel(context.Background())
	end()
	const unnamed = "none yet"
	for _, held := range append(doors, unnamed) {
		switch held {
		case "":
		case unnamed:
			m.game = &network.DoorTunnel{}
		default:
			// A tunnel holds the name it resumes from its start, as a rebuilt run's does.
			m.game = &network.DoorTunnel{Resumes: network.DoorName{ID: held}}
			_ = m.game.Run(ended, nil, nil, nil)
		}
		for _, named := range doors {
			ticket, err := network.SignTicket(router, network.TicketBody{Session: "s", Door: named, Kind: network.AdmitPlay,
				Subject: "acct:7", Key: dialer.Public()}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			_, err = hook(ticket, []string{dialer.ID()})
			if admitted := err == nil; admitted != (named == held) || !admitted && !errors.Is(err, &network.Refusal{Code: network.RefusalCredential}) {
				t.Errorf("a run holding door %q answered a ticket for door %q with %v", held, named, err)
			}
		}
	}
}

// TestAPodBindsADialToWhatItsTicketSaysItWasShown: a pod's own doors, to play and to
// watch, see no TLS and ask over no leaf, and take proofs bound to one the router's
// ticket names, and to none it does not.
func TestAPodBindsADialToWhatItsTicketSaysItWasShown(t *testing.T) {
	router, leaf := network.NewKey(), network.ChannelBinding([]byte("the edge's certificate"))
	pod, _, _ := relayedSession(t)
	pod.cfg.TicketKeys, pod.admissions = [][]byte{router.Public()}, network.NewAdmissionLimiter()
	play, watch := pod.sessionAcceptor(nil, true), pod.watchAcceptor(nil, false)
	for name, door := range map[string]struct {
		frame link.MessageType
		kind  network.AdmissionKind
		serve func(net.Conn) error
	}{
		"to play":  {network.MsgSessionRoute, network.AdmitPlay, func(conn net.Conn) error { _, err := play(conn); return err }},
		"to watch": {network.MsgSessionWatch, network.AdmitWatch, watch},
	} {
		for _, leaves := range [][][]byte{{leaf}, nil} {
			near, far := net.Pipe()
			go func() { _ = door.serve(far); _ = far.Close() }()
			_ = near.SetDeadline(time.Now().Add(5 * time.Second))
			_ = link.NewMessage(door.frame, nil).Encode(near)
			var ask network.AuthResponse
			if msg, err := link.Decode(near); err != nil || json.Unmarshal(msg.Payload, &ask) != nil || len(ask.Leaves) != 0 {
				t.Fatalf("a pod's door %s asked %+v, %v", name, ask, err)
			}
			key := network.NewKey()
			ticket, err := network.SignTicket(router, network.TicketBody{Kind: door.kind, Subject: "addr:192.0.2.1", Key: key.Public(), Leaves: leaves}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			binding, _ := network.DoorBinding(network.BoundLeaf, leaf, leaf)
			answer, _ := json.Marshal(network.AuthRequest{Keys: []network.Proof{key.Prove(ask.Nonce, binding)}, Ticket: ticket, Bound: network.BoundLeaf, Leaf: leaf})
			_ = link.NewMessage(network.MsgAuthRequest, answer).Encode(near)
			if msg, err := link.Decode(near); err != nil || (msg.Type == network.MsgJoinPreview) != (leaves != nil) {
				t.Errorf("a pod's door %s answered proofs bound to a leaf, %d named by the ticket, with %v, %v", name, len(leaves), msg, err)
			}
			_ = near.Close()
		}
	}
}

// TestATicketedDoorGoesByItsSessionsNameNow: the doors a run opens once it left a session
// its flags named take tickets for the session they open, which has none, and refuse the
// left one's.
func TestATicketedDoorGoesByItsSessionsNameNow(t *testing.T) {
	t.Parallel()
	router, dialer := network.NewKey(), network.NewKey()
	m := &Membership{cfg: &config.Membership{SessionName: "s", TicketKeys: [][]byte{router.Public()}}, admissions: network.NewAdmissionLimiter()}
	_ = m.ticketHook(network.AdmitPlay)
	m.cfg.SessionName = ""
	hook := m.ticketHook(network.AdmitPlay)
	for session, open := range map[string]bool{"": true, "s": false} {
		ticket, err := network.SignTicket(router, network.TicketBody{Session: session, Kind: network.AdmitPlay,
			Subject: "acct:7", Key: dialer.Public()}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hook(ticket, []string{dialer.ID()}); (err == nil) != open {
			t.Errorf("the doors opened after leaving session s answered a ticket for session %q with %v", session, err)
		}
	}
}

// phraseGated has m's session take a passphrase, whose verifier its offers carry.
func phraseGated(m *Membership) {
	m.sessionOffer.Gated, m.sessionOffer.Door = true, &network.DoorVerifier{Salt: make([]byte, 16), Time: parameter.DoorArgonTime,
		Memory: parameter.DoorArgonMemory, Threads: parameter.DoorArgonThreads, StoredKey: make([]byte, 32), ServerKey: make([]byte, 32)}
}

// TestATicketedSessionSeatsNoRelayedNewcomerWithoutAPass: where the doors take the
// site's ticket, which no relay checks, a person a relay brings in shows a pass of the
// session's or takes its own place back, under a host the session moved to as well: the
// relay's word is for its own bots. A session open or gated by a passphrase, which a
// relay's door takes as the host's does, takes its word for a person too.
func TestATicketedSessionSeatsNoRelayedNewcomerWithoutAPass(t *testing.T) {
	t.Parallel()
	newcomer, away := network.NewKey(), network.NewKey()
	open := func(*Membership) {}
	ticketed := func(m *Membership) { m.cfg.TicketKeys = [][]byte{network.NewKey().Public()} }
	takenOver := func(m *Membership) { m.sessionOffer.Gated = true }
	byItsOwn := func(m *Membership) {
		m.sessionOffer.Gated, m.keepsGate, m.cfg.Passphrase = true, true, "a phrase of its own"
	}
	for _, join := range []struct {
		name   string
		gate   func(*Membership)
		key    network.Key
		pass   bool // the dial shows the session's pass over its key
		holder link.PeerID
		in     bool
	}{
		{"a person with no pass", ticketed, newcomer, false, 0, false},
		{"a person with no pass, the session taken over", takenOver, newcomer, false, 0, false},
		{"a person with no pass, the session taken over by a run holding a phrase", byItsOwn, newcomer, false, 0, false},
		{"a person with a pass", ticketed, newcomer, true, 0, true},
		{"a person taking its own place back", ticketed, away, false, 0, true},
		{"the relay's own bot", ticketed, newcomer, false, 2, true},
		{"a person at a passphrase session", phraseGated, newcomer, false, 0, true},
		{"a person at an open session", open, newcomer, false, 0, true},
	} {
		host, relay, _ := relayedSession(t)
		host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: away.ID()})
		join.gate(host)
		var pass *network.Signed
		if join.pass {
			pass = host.issuePassLocked(network.RosterEntry{Key: join.key.ID()}, nil)
		}
		leaf, err := relayedPlace(relay, pass, join.key)
		if err != nil {
			t.Fatalf("%s was given no place: %v", join.name, err)
		}
		err = host.admitRelayedLocked(2, leaf, network.JoinerReport{Holder: join.holder})
		if join.in && err != nil || !join.in && !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
			t.Errorf("%s was answered %v; want it taken %t, or else told to sign in", join.name, err, join.in)
		}
	}
}

// TestARelayedNewcomerHasNoPassTillItIsIn: where a relay's door takes a pass alone, the
// place a relay's newcomer or bot is given comes with none, since nobody has vouched for
// it yet; a dial that showed one, and a person back in its own place, are given theirs,
// as is everyone where the relay's word is taken.
func TestARelayedNewcomerHasNoPassTillItIsIn(t *testing.T) {
	t.Parallel()
	newcomer, person, bot := network.NewKey(), network.NewKey(), network.NewKey()
	open := func(*Membership) {}
	ticketed := func(m *Membership) { m.cfg.TicketKeys = [][]byte{network.NewKey().Public()} }
	takenOver := func(m *Membership) { m.sessionOffer.Gated = true }
	for _, join := range []struct {
		name  string
		gate  func(*Membership)
		key   network.Key
		pass  bool
		given bool
	}{
		{"a newcomer", ticketed, newcomer, false, false},
		{"a newcomer, the session taken over", takenOver, newcomer, false, false},
		{"the relay's bot back in its place", ticketed, bot, false, false},
		{"a person back in its own", ticketed, person, false, true},
		{"a newcomer that showed a pass", ticketed, newcomer, true, true},
		{"a newcomer at a passphrase session", phraseGated, newcomer, false, true},
		{"a newcomer at an open session", open, newcomer, false, true},
	} {
		host, relay, _ := relayedSession(t)
		host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: person.ID()},
			network.RosterEntry{ID: 5, Slot: 4, Away: true, Holder: 2, Key: bot.ID()})
		join.gate(host)
		challenge, err := relay.relayNonce()
		if err != nil {
			t.Fatal(err)
		}
		fresh := network.NewKey()
		dial := network.Admission{Nonce: challenge, Proofs: []network.Proof{fresh.Prove(challenge, nil), join.key.Prove(challenge, nil)}}
		if join.pass {
			dial.Shown = host.issuePassLocked(network.RosterEntry{Key: join.key.ID()}, nil)
		}
		if offer, err := relay.relayAssign(2, dial); err != nil || (offer.Pass != nil) != join.given {
			t.Errorf("%s was given a pass %t, %v; want %t", join.name, offer.Pass != nil, err, join.given)
		}
	}
}

// TestARelayVouchesForTheGateItWasOfferedAlone: a session gated by a phrase set, or set
// again, since a relay came in has that relay's newcomers show a pass, and gives them none
// before: its door asks what its own offer named. Its bots, a person back in a place and a
// newcomer with a pass come in through it, as anyone does once it was offered the phrase.
func TestARelayVouchesForTheGateItWasOfferedAlone(t *testing.T) {
	t.Parallel()
	const phrase, other = "the phrase of the fork", "another phrase of the fork"
	newcomer, away := network.NewKey(), network.NewKey()
	for _, join := range []struct {
		name   string
		gates  []string // the phrases set in turn, the relay taking its place back ahead of the last
		again  bool     // and once more behind it
		key    network.Key
		pass   bool // the dial shows the session's pass over its key
		holder link.PeerID
		given  bool // the seat's offer brings a pass
		in     bool
	}{
		{name: "a person, the phrase set since", gates: []string{phrase}, key: newcomer},
		{name: "a person, the phrase replaced since", gates: []string{phrase, other}, key: newcomer},
		{name: "a person, the phrase taken off since", gates: []string{phrase, "off"}, key: newcomer, given: true, in: true},
		{name: "a person, the relay back since", gates: []string{phrase}, again: true, key: newcomer, given: true, in: true},
		{name: "a person with a pass", gates: []string{phrase}, key: newcomer, pass: true, given: true, in: true},
		{name: "a person taking its own place back", gates: []string{phrase}, key: away, given: true, in: true},
		{name: "the relay's own bot", gates: []string{phrase}, key: newcomer, holder: 2, in: true},
	} {
		t.Run(join.name, func(t *testing.T) {
			t.Parallel()
			host, relay, _ := relayedSession(t)
			host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: away.ID()})
			host.midRunPort = link.NewSocketPort(host.HostNetworkConfig()) // a session this run opened
			host.keepsGate = true                                          // as a scenario change had it reopen one
			t.Cleanup(host.CloseMidRunPort)
			back := func() {
				host.leaveRoster(2, false)
				offer, err := host.assignWith(network.Admission{Proofs: []network.Proof{{Key: relay.LocalKey().Public()}}}, seatKept)
				if err != nil || offer.Assigned != 2 {
					t.Fatalf("the relay's own key was given place %d, %v; want its own", offer.Assigned, err)
				}
				host.crossArrivalLocked(2, 1)
			}
			for i, phrase := range join.gates {
				if i == len(join.gates)-1 {
					back()
				}
				if err := (Control{host}).SetPassphrase(phrase); err != nil {
					t.Fatal(err)
				}
				host.passphraseDoor()
			}
			if join.again {
				back()
			}
			challenge, err := relay.relayNonce()
			if err != nil {
				t.Fatal(err)
			}
			fresh := network.NewKey()
			dial := network.Admission{Nonce: challenge, Proofs: []network.Proof{fresh.Prove(challenge, nil), join.key.Prove(challenge, nil)}}
			if join.pass {
				dial.Shown = host.issuePassLocked(network.RosterEntry{Key: join.key.ID()}, nil)
			}
			offer, err := relay.relayAssign(2, dial)
			if err != nil || (offer.Pass != nil) != join.given {
				t.Fatalf("given a place, %v, with a pass %t; want one with a pass %t", err, offer.Pass != nil, join.given)
			}
			err = host.admitRelayedLocked(2, offer.Assigned, network.JoinerReport{Holder: join.holder})
			if join.in && err != nil || !join.in && !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
				t.Errorf("answered %v; want it taken %t, or else told to sign in", err, join.in)
			}
		})
	}
}

// changingRun is a player's run that hands over what a scenario change asks its
// replacement to be, on a wire nobody is at.
type changingRun struct{ joiningRun }

func (changingRun) Resources() resource.Options { return resource.Options{Embedded: true} }

type quietWire struct{ wire }

func (quietWire) Peers() []uint32         { return nil }
func (quietWire) Broadcast(uint8, []byte) {}

// TestAScenarioChangeHandsOnTheGateItCanServe: a run that took a session over has the next
// run reopen it under the gate it was opened with, whatever phrase it holds: none, or a
// phrase's verifier. A ticket's gate has no verifier, and a run with no address reopens
// nothing, so the next run's own phrase stands there.
func TestAScenarioChangeHandsOnTheGateItCanServe(t *testing.T) {
	t.Parallel()
	for _, session := range []struct {
		name  string
		gate  func(*Membership)
		at    string
		keeps bool
	}{
		{"opened with no gate", func(*Membership) {}, "127.0.0.1:7777", true},
		{"gated by a phrase", phraseGated, "127.0.0.1:7777", true},
		{"gated by the site's ticket", func(m *Membership) { m.sessionOffer.Gated = true }, "127.0.0.1:7777", false},
		{"with no address to reopen at", func(*Membership) {}, "", false},
	} {
		_, relay, _ := relayedSession(t)
		m, asked := hosting(relay), make(chan *RestartAsk, 1)
		session.gate(m)
		m.run, m.scenario = changingRun{joiningRun{stubRun{mode: config.ModePlay}, asked}}, &resource.Scenario{}
		m.keepsGate, m.cfg.Passphrase, m.cfg.HostAddress = true, "a phrase of its own", session.at
		m.world.Resources.Network = engine.NewNetworkResource(quietWire{wire{id: 2}})
		m.world.Resources.Network.Authority.Store(2)
		if _, err := m.changeScenarioLocked("fighter"); err != nil {
			t.Fatalf("a session %s: %v", session.name, err)
		}
		if ask := <-asked; ask.KeepsGate != session.keeps || (ask.Door != nil) != (m.sessionOffer.Door != nil) {
			t.Errorf("a session %s is reopened keeping its gate %t, a verifier %t; want %t, %t",
				session.name, ask.KeepsGate, ask.Door != nil, session.keeps, m.sessionOffer.Door != nil)
		}
	}
}

// TestARelaysDoorTurnsAwayWhomItCannotVouchFor: a person the authority gives a place and no
// pass, its session's gate being none the relay's door asks for, is told so at that door's
// seat, before it is sent a world; one that showed a pass, one back in its own place and
// the relay's own bot are seated.
func TestARelaysDoorTurnsAwayWhomItCannotVouchFor(t *testing.T) {
	t.Parallel()
	newcomer, away := network.NewKey(), network.NewKey()
	for _, dial := range []struct {
		name   string
		key    network.Key
		pass   bool // it shows the session's pass over its key
		holder link.PeerID
		in     bool
	}{
		{"a newcomer with no pass", newcomer, false, 0, false},
		{"a newcomer with a pass", newcomer, true, 0, true},
		{"a person back in its own place, its pass still fresh", away, true, 0, true},
		{"the relay's own bot", newcomer, false, 2, true},
	} {
		host, relay, _ := relayedSession(t)
		host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: away.ID()})
		host.cfg.TicketKeys = [][]byte{network.NewKey().Public()}
		var pass *network.Signed
		if dial.pass {
			pass = host.issuePassLocked(network.RosterEntry{Key: dial.key.ID()}, nil)
		}
		err := joinAt(relay.relayAcceptor(nil, dial.holder == 0), network.JoinerReport{Holder: dial.holder}, pass, dial.key)
		if dial.in && err != nil || !dial.in && !errors.Is(err, &network.Refusal{Code: network.RefusalSignIn}) {
			t.Errorf("%s was answered %v; want it seated %t, or else told to sign in", dial.name, err, dial.in)
		}
	}
}

// TestAPassSeatsItsHolderOnceAtATime: in a gated session a pass gives a new place only
// while its holder is linked in none: not in the place its key holds, nor in the last new
// one it gave, each in use while its link answers, and a seat refused gives nothing up.
// One away bars none, and is taken back by its own key all the same. An open session asks
// for no pass, and gives a new place on one as it does on a bare key.
func TestAPassSeatsItsHolderOnceAtATime(t *testing.T) {
	t.Parallel()
	key, anew := network.NewKey(), network.SeatChoice{New: true}
	// session is one a holder joined under key, and a seat of its on the pass that gave.
	session := func(gated bool) (host *Membership, first link.PeerID, seat func(network.SeatChoice, ...network.Key) (link.PeerID, error)) {
		host, _, _ = relayedSession(t)
		if gated {
			host.cfg.TicketKeys = [][]byte{network.NewKey().Public()}
		}
		offer, err := host.assignWith(network.Admission{Proofs: []network.Proof{{Key: key.Public()}}}, seatAnyone)
		pass, ok := network.PeekPass(offer.Pass)
		if err != nil || !ok {
			t.Fatalf("the holder's first seat: %v, a pass %t", err, ok)
		}
		return host, offer.Assigned, func(choice network.SeatChoice, also ...network.Key) (link.PeerID, error) {
			dial := network.Admission{Pass: &pass, Seat: choice}
			for _, k := range append([]network.Key{network.NewKey(), key}, also...) {
				dial.Proofs = append(dial.Proofs, network.Proof{Key: k.Public()})
			}
			offer, err := host.assignWith(dial, seatAnyone)
			return offer.Assigned, err
		}
	}
	inUse := &network.Refusal{Code: network.RefusalInUse}

	host, first, seat := session(true)
	for _, choice := range []network.SeatChoice{{}, anew} {
		if id, err := seat(choice); !errors.Is(err, inUse) {
			t.Errorf("with the pass's own place linked, a seat asking %+v was given %d, %v; want it in use", choice, id, err)
		}
	}
	waits := network.NewKey()
	host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 9, Slot: 9, Away: true, Key: waits.ID()})
	id, err := seat(network.SeatChoice{New: true, Drop: []string{waits.ID()}}, waits)
	if dismissed := host.nextDismissal(); !errors.Is(err, inUse) || dismissed != 0 {
		t.Errorf("a seat giving up a place that waits was given %d, %v, and %d dismissed; want it in use, and nobody", id, err, dismissed)
	}
	host.leaveRoster(first, false)
	second, err := seat(anew)
	if err != nil {
		t.Fatalf("with the pass's own place away, a new one was refused: %v", err)
	}
	if id, err := seat(anew); !errors.Is(err, inUse) {
		t.Errorf("with the new place the pass gave linked, it gave %d, %v; want that place in use", id, err)
	}
	if id, err := seat(network.SeatChoice{}); err != nil || id != first {
		t.Errorf("the pass's own place away was given back as %d, %v; want %d, by its key alone", id, err, first)
	}
	if id, err := seat(anew); !errors.Is(err, &network.Refusal{Code: network.RefusalReturning}) {
		t.Errorf("with the pass's own place coming back on another dial, it gave %d, %v; want a retry", id, err)
	}
	host.releaseParticipant(first)
	host.leaveRoster(second, false)
	if _, err := seat(anew); err != nil {
		t.Errorf("with every place the pass gave away, a new one was refused: %v", err)
	}
	for range parameter.MaxPlayers { // holders who come on a pass each and leave for good
		dial := network.Admission{Pass: &network.PassBody{Key: network.NewKey().Public()}, Proofs: []network.Proof{{Key: network.NewKey().Public()}}}
		offer, err := host.assignWith(dial, seatAnyone)
		if err != nil {
			t.Fatal(err)
		}
		host.leaveRoster(offer.Assigned, true)
	}
	if notes, places := len(host.passSeats), len(host.sessionRoster); notes > places {
		t.Errorf("the host notes %d places passes gave, of the %d it holds", notes, places)
	}

	_, _, seat = session(false)
	if _, err := seat(anew); err != nil {
		t.Errorf("an open session refused a new place on a pass whose holder is linked: %v", err)
	}
}

// TestAHoldersBotsAreAskedNoPass: a stream of a run's own bots, a host's or a relay's,
// asks them nothing of a gated session's, a pass among it, so a holder whose bots keep
// one pass between them has each of them seated.
func TestAHoldersBotsAreAskedNoPass(t *testing.T) {
	t.Parallel()
	host, relay, _ := relayedSession(t)
	host.cfg.TicketKeys = [][]byte{network.NewKey().Public()}
	key := network.NewKey()
	pass := host.issuePassLocked(network.RosterEntry{Key: key.ID()}, nil)
	for i := range 2 {
		if err := joinAt(host.sessionAcceptor(nil, false), network.JoinerReport{Holder: 1}, pass, key); err != nil {
			t.Errorf("the host's bot %d: %v", i+1, err)
		}
		if err := joinAt(relay.relayAcceptor(nil, false), network.JoinerReport{Holder: 2}, pass, key); err != nil {
			t.Errorf("the relay's bot %d: %v", i+1, err)
		}
	}
}

// TestADoorTakesAPassToPlayAlone: every door that takes a pass seats a player on it, a
// viewer's taking none, so one the session signed for another kind of admission is
// refused there.
func TestADoorTakesAPassToPlayAlone(t *testing.T) {
	t.Parallel()
	host, _, _ := relayedSession(t)
	key, session := network.NewKey(), network.DecodeKey(host.firstTermKey())
	for _, kind := range []network.AdmissionKind{network.AdmitPlay, network.AdmitWatch, network.AdmitCreate, network.AdmitPublish} {
		pass, err := network.SignPass(host.LocalKey(), network.PassBody{Authority: session, Key: key.Public(), Kind: kind, Term: network.FirstTerm}, time.Now(), 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = host.checkPass(pass, []string{key.ID()})
		if want := kind == network.AdmitPlay; want && err != nil || !want && !errors.Is(err, &network.Refusal{Code: network.RefusalCredential}) {
			t.Errorf("a pass to %s was answered %v; want it taken %t", kind, err, want)
		}
	}
}

// dialedFrom is a stream whose far end dialed from an address of its own.
type dialedFrom struct {
	net.Conn
	addr *net.TCPAddr
}

func (c dialedFrom) RemoteAddr() net.Addr { return c.addr }

// TestADialerPastItsBudgetWritesOneLineAndOneCount: at a door, to play or to watch, and at
// the peer port, an address's first refusal in a window is logged, naming it, and the
// window's end logs how many followed. Another address has a line of its own, and any
// other error one each time.
func TestADialerPastItsBudgetWritesOneLineAndOneCount(t *testing.T) {
	// Not parallel: it runs the process's one log sink.
	vlog.Configure(vlog.Config{Dir: t.TempDir(), Level: "info", Scope: "all"})
	path, err := vlog.Start()
	if err != nil {
		t.Skip(err) // a build with no log
	}
	t.Cleanup(func() { vlog.Shutdown(time.Second); vlog.Configure(vlog.Config{}) })
	synctest.Test(t, func(t *testing.T) {
		report := logSessionError(vlog.NewLog("budget"))
		spent := func(net.Addr) error {
			return &network.Refusal{Code: network.RefusalBudget, Reason: "this address has joined too often", Wait: time.Minute}
		}
		join := network.HostAcceptor(network.Coordinator{Admit: spent}, time.Second)
		peer := network.PeerAcceptor(network.PeerGate{Charge: spent}, time.Second)
		dial := func(accept func(net.Conn) (link.PeerID, error), kind link.MessageType, host string, port int) {
			near, far := net.Pipe()
			defer near.Close()
			go func() {
				defer far.Close()
				_ = link.NewMessage(kind, nil).Encode(far)
				_, _ = io.Copy(io.Discard, far)
			}()
			_, err := accept(dialedFrom{near, &net.TCPAddr{IP: net.ParseIP(host), Port: port}})
			report(err)
		}
		dial(join, network.MsgSessionRoute, "192.0.2.1", 1001)
		dial(join, network.MsgSessionRoute, "192.0.2.1", 1002)
		dial(peer, network.MsgConnect, "192.0.2.1", 1003)
		dial(join, network.MsgSessionRoute, "192.0.2.2", 1004)
		host := &Membership{log: vlog.NewLog("budget"), cfg: new(config.Membership)}
		watch := host.watchAcceptor(spent, false)
		for port := range 3 {
			dial(func(conn net.Conn) (link.PeerID, error) { _ = watch(conn); return 0, nil }, network.MsgSessionWatch, "192.0.2.3", 1005+port)
		}
		report(errNotHosting)
		report(errNotHosting)
		for range 2 { // as a door that charges a ticket's subject reports it
			report(&network.Refusal{Code: network.RefusalBudget, Reason: "this account has joined too often"})
			report(spent(nil))
		}
		time.Sleep(parameter.NetworkAdmitWindow)
		synctest.Wait()
	})
	vlog.Shutdown(time.Second)

	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for line := range strings.Lines(string(text)) {
		var r struct {
			Fields struct {
				Instance, Msg, Error, Reason string
				More                         int
			}
		}
		if f := &r.Fields; json.Unmarshal([]byte(line), &r) == nil && f.Instance == "budget" {
			got = append(got, fmt.Sprintf("%s: %s%s, more %d", f.Msg, f.Error, f.Reason, f.More))
		}
	}
	const spent = "this address has joined too often"
	want := []string{
		"dial not admitted: 192.0.2.1:1001: " + spent + "; retry in 1m0s, more 0",
		"dial not admitted: 192.0.2.2:1004: " + spent + "; retry in 1m0s, more 0",
		"watch dial not served: 192.0.2.3:1005: " + spent + "; retry in 1m0s, more 0",
		"dial not admitted: " + errNotHosting.Error() + ", more 0",
		"dial not admitted: " + errNotHosting.Error() + ", more 0",
		"dial not admitted: this account has joined too often; retry in a minute, more 0",
		"dial not admitted: " + spent + "; retry in 1m0s, more 0",
		"dials not admitted: " + spent + ", more 2",
		"dials not admitted: " + spent + ", more 2",
		"dials not admitted: this account has joined too often, more 1",
		"dials not admitted: " + spent + ", more 1",
	}
	slices.Sort(got) // windows that end at once are told in no order
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the records are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
