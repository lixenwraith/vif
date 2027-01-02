package network

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	link "github.com/lixenwraith/vif/pkg/network"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

func testOffer() SessionOffer {
	return SessionOffer{
		Anchor: event.JoinAnchor{Anchor: event.JournalAnchor{Schema: event.JournalSchema, Seed: 7}},
		Host:   1, Assigned: 2, Term: FirstTerm,
		Roster: []RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 1}},
	}
}

func TestSilentPeerBecomesDisconnectNotification(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ReadTimeout = 20 * time.Millisecond
	pm := link.NewPeerManager(&cfg.Config)
	disconnected := make(chan link.PeerID, 1)
	pm.SetHandlers(nil, func(id link.PeerID) { disconnected <- id }, nil)
	local, remote := net.Pipe()
	defer remote.Close()
	defer pm.Close()
	if _, err := pm.AddConnectionAs(local, 2, true); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-disconnected:
		if id != 2 {
			t.Fatalf("disconnected peer = %d, want 2", id)
		}
	case <-time.After(time.Second):
		t.Fatal("silent peer did not time out")
	}
}

// TestProbesKeepAQuietLinkAlive: a lobby and then a session carry nothing but
// probes for longer than the read timeout, and neither end calls the other lost.
func TestProbesKeepAQuietLinkAlive(t *testing.T) {
	quiet := 5 * parameter.NetworkProbeInterval
	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.ReadTimeout = quiet
	hostCfg.AcceptSession = HostAcceptor(Coordinator{Assign: func(Admission) (SessionOffer, error) { return offer, nil }}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	joinCfg := DebugConfig(link.RolePeer, "")
	joinCfg.ReadTimeout = quiet
	pending, _, err := DialSession(host.Addr().String(), joinCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	guestCfg := pending.TransportConfig()
	if err := pending.Complete(nil, JoinerReport{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return host.PeerCount() == 1 }, host.Changes(), "host peer")

	start, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(2*quiet, func() { host.Send(2, uint8(MsgStart), start) })
	if _, err := pending.WaitStart(); err != nil {
		t.Fatalf("a lobby longer than the read timeout ended: %v", err)
	}
	if err := pending.Ready(); err != nil {
		t.Fatal(err)
	}
	guest := link.NewSocketPort(guestCfg)
	defer guest.Close()
	if err := guest.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return guest.PeerCount() == 1 }, guest.Changes(), "guest peer")

	time.Sleep(2 * quiet)
	if !host.Connected(2) || !guest.Connected(1) {
		t.Fatalf("a quiet session dropped its link: the host holds the guest %t, the guest holds the host %t",
			host.Connected(2), guest.Connected(1))
	}
}

// TestAWatchDialIsShownTheSessionAndHandedItsFeed: a dial that opens with the watch
// frame, at a door that takes joins too, passes the door's admission, is shown the
// session with no place in it and served its scenario, and at its seat reads the
// feed on the stream it dialed, as no peer of the host. The door's ticket gate
// admits a ticket to watch and not one to play; a door with no feed says so.
func TestAWatchDialIsShownTheSessionAndHandedItsFeed(t *testing.T) {
	offer := testOffer()
	shown := offer
	shown.Assigned = 0
	hub := link.NewFeedHub(link.DefaultFeedConfig())
	defer hub.End("the test is over", false)
	w := link.NewFeedWriter(hub)
	w.Sync(w.Cut(5), []byte("world@5"))

	router := NewKey()
	gate := &TicketGate{Keys: [][]byte{router.Public()}, Session: "match"}
	door := Coordinator{
		Name:     "match",
		Assign:   func(Admission) (SessionOffer, error) { return offer, nil },
		Watch:    func(Admission) (SessionOffer, error) { return shown, nil },
		Scenario: func(digest string) ([]byte, error) { return []byte("scenario " + digest), nil },
		Ticket:   func(s *Signed, keys []string) (*TicketBody, error) { return gate.Admit(s, keys, AdmitWatch) },
		Feed:     func(conn net.Conn, _ Admission) error { return hub.Subscribe(conn, false) },
	}
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{Name: "match", Assign: door.Assign}, time.Second)
	hostCfg.AcceptWatch = WatchAcceptor(door, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	dial := func(kind AdmissionKind) *Config {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.Keys = "match", []Key{NewKey()}
		ticket, err := SignTicket(router, TicketBody{Session: "match", Kind: kind, Subject: "router", Key: cfg.Keys[0].Public()}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Ticket = ticket
		return cfg
	}

	if _, _, err := WatchSession(host.Addr().String(), dial(AdmitPlay)); !errors.Is(err, &Refusal{Code: RefusalCredential}) {
		t.Fatalf("a ticket to play opened the watch door: %v", err)
	}
	pending, preview, err := WatchSession(host.Addr().String(), dial(AdmitWatch))
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	if preview.Host != offer.Host || preview.Assigned != 0 || len(preview.Roster) != len(offer.Roster) {
		t.Fatalf("the watcher was shown %+v, want the session with no place in it", preview)
	}
	if body, err := pending.RequestScenario("abc"); err != nil || string(body) != "scenario abc" {
		t.Fatalf("the scenario came as %q, %v", body, err)
	}
	conn, err := pending.Watch()
	if err != nil {
		t.Fatal(err)
	}
	port := link.NewFeedPort(conn, DefaultConfig().Kinds, link.DefaultFeedConfig())
	defer port.Close()
	select {
	case <-port.Heads():
	case <-time.After(2 * time.Second):
		t.Fatalf("no starting point reached the watcher: %v", port.Err())
	}
	if head := string(port.TakeHead()); head != "world@5" {
		t.Fatalf("the feed began at %q, want world@5", head)
	}
	w.Frame(MsgEvent, []byte("epoch"))
	w.Mark(6)
	w.Flush()
	waitForPeer(t, func() bool { return port.Ready(6) }, "the feed's tick never reached the watcher")
	var buf [2]link.Inbound
	if n := port.Drain(buf[:]); n != 1 || buf[0].Msg.Type != link.MsgBundle {
		t.Fatalf("the watcher drained %d frames, want the tick's one bundle", n)
	}
	if host.PeerCount() != 0 {
		t.Fatal("a watcher became a peer of the host")
	}

	joined, seated, err := DialSession(host.Addr().String(), dial(AdmitPlay))
	if err != nil || seated.Assigned != offer.Assigned {
		t.Fatalf("a join at the door that takes watchers was seated as %d, %v", seated.Assigned, err)
	}
	joined.Close()

	bareCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	bareCfg.AcceptSession = hostCfg.AcceptSession
	bareCfg.AcceptWatch = WatchAcceptor(Coordinator{Name: "match"}, time.Second)
	bare := link.NewSocketPort(&bareCfg.Config)
	defer bare.Close()
	if err := bare.Start(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WatchSession(bare.Addr().String(), dial(AdmitWatch)); !errors.Is(err, &Refusal{Code: RefusalUnknown}) {
		t.Fatalf("a door with no feed answered a watch dial with %v", err)
	}
}

// TestTheCoordinatorAssignsWithTheKeysADialProves: a place is assigned knowing
// exactly the keys the dialer proved over the door's nonce, a fresh one first for a
// dial that kept none, and a dialer whose proof fails, or that answers the question
// with something else, is assigned nothing and told why.
func TestTheCoordinatorAssignsWithTheKeysADialProves(t *testing.T) {
	offer := testOffer()
	assigned := make(chan []string, 1)
	const nonce = "a-fixed-challenge"
	accept := HostAcceptor(Coordinator{Assign: func(a Admission) (SessionOffer, error) {
		assigned <- a.Keys()
		return offer, nil
	}, Nonce: func() (string, error) { return nonce, nil }}, time.Second)
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = accept
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	for _, kept := range [][]Key{nil, {NewKey(), NewKey()}} {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.Keys = kept
		pending, _, err := DialSession(host.Addr().String(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		got := <-assigned
		want := make([]string, len(kept))
		for i, k := range kept {
			want[i] = k.ID()
		}
		if kept == nil {
			want = []string{pending.Key().ID()}
		}
		_ = pending.Close()
		if !slices.Equal(got, want) || DecodeKey(got[0]) == nil {
			t.Fatalf("a dial keeping %q was assigned knowing %q", want, got)
		}
	}

	bad := NewKey().Prove("another-challenge", exchangeBinding("", nil))
	for name, script := range map[string][]byte{
		"a proof over another nonce": frames(MsgAuthRequest, AuthRequest{Keys: []Proof{bad}}),
		"no proof":                   frames(MsgAuthRequest, AuthRequest{}),
		"not an answer":              frames(MsgJoinSeat, []byte{}),
	} {
		conn := &scripted{in: bytes.NewReader(script)}
		if _, err := accept(conn); err == nil || len(assigned) != 0 {
			t.Fatalf("%s: %v, assigned %d", name, err, len(assigned))
		}
	}
}

func TestSessionRejectionReturnsTheJoinErrorUnchanged(t *testing.T) {
	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{Assign: func(Admission) (SessionOffer, error) { return offer, nil }}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	pending, _, err := DialSession(host.Addr().String(), DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatal(err)
	}

	want := errors.New("join mismatch: seed recorded 7, this run has 8")
	if got := pending.Complete(want, JoinerReport{}); got != want {
		t.Fatalf("Complete(rejection) = %v, want original error %v", got, want)
	}
	select {
	case got := <-host.Errors():
		if got.Error() != want.Error() {
			t.Fatalf("host rejection = %v, want %v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("host did not receive join rejection")
	}
	if host.PeerCount() != 0 || !host.IsRunning() {
		t.Fatalf("rejected host state = peers %d running %t", host.PeerCount(), host.IsRunning())
	}
}

// TestARefusalCrossesTheWireAsItsKind: the reader acts on the kind it reads and
// adds that kind's advice once; a kind a later build added reads as its reason.
func TestARefusalCrossesTheWireAsItsKind(t *testing.T) {
	read := func(body []byte) error {
		var reply sessionReply
		if err := json.Unmarshal(body, &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Refused()
	}
	starting := &Refusal{Code: RefusalStarting, Reason: "session is starting"}
	var sent sessionReply
	sent.Refuse(fmt.Errorf("refused locally: %w", starting))
	body, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(body); !errors.Is(got, starting) || got.Error() != starting.Error() || RetryOf(got) != RetrySoon {
		t.Fatalf("refusal read back as %q (retry %d), want %q", got, RetryOf(got), starting)
	}
	if got := read([]byte(`{"code":200,"error":"a kind from a later build"}`)); got.Error() != "a kind from a later build" || RetryOf(got) != RetryLater {
		t.Fatalf("unknown kind read back as %q (retry %d)", got, RetryOf(got))
	}
}

// TestAFailedBindOrDialSaysWhatThePlayerCanDo: the common failures read as the
// player's next step rather than the system's words, and keep their cause.
func TestAFailedBindOrDialSaysWhatThePlayerCanDo(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	host := link.NewSocketPort(&DebugConfig(link.RoleHost, busy.Addr().String()).Config)
	defer host.Close()
	if err := host.Start(); err == nil || !strings.Contains(err.Error(), "choose another") || !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("binding a port in use: %v", err)
	}
	// Allowed where the system lets this user bind it; then there is nothing to say
	low := link.NewSocketPort(&DebugConfig(link.RoleHost, "127.0.0.1:1").Config)
	defer low.Close()
	if err := low.Start(); err != nil && !strings.Contains(err.Error(), "below 1024") {
		t.Fatalf("binding a privileged port: %v", err)
	}

	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := gone.Addr().String()
	gone.Close()
	if _, err := link.Dial(addr, &DefaultConfig().Config); err == nil || !strings.Contains(err.Error(), "nothing is listening") {
		t.Fatalf("dialing a closed port: %v", err)
	}
}

func TestSocketSessionHandshakeAndDisconnect(t *testing.T) {
	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{Assign: func(Admission) (SessionOffer, error) { return offer, nil }}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatalf("host start: %v", err)
	}

	pending, gotOffer, err := DialSession(host.Addr().String(), DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer pending.Close()
	if gotOffer.Assigned != 2 || gotOffer.Host != 1 {
		t.Fatalf("offer assignment = host %d guest %d", gotOffer.Host, gotOffer.Assigned)
	}
	guestCfg := pending.TransportConfig() // before the stream opens, as the app takes it
	if err := pending.Complete(nil, JoinerReport{}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	waitFor(t, func() bool { return host.PeerCount() == 1 }, host.Changes(), "host peer")
	final, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}
	if !host.Send(2, uint8(MsgStart), final) {
		t.Fatal("host could not send start gate")
	}
	if got, err := pending.WaitStart(); err != nil {
		t.Fatalf("start gate: %v", err)
	} else if len(got.Roster) != len(offer.Roster) || got.Assigned != offer.Assigned {
		t.Fatalf("start roster = %#v, want the offered roster", got)
	}
	if err := pending.Ready(); err != nil {
		t.Fatalf("ready: %v", err)
	}
	waitFor(t, func() bool { return host.Confirmed(2) }, host.Changes(), "guest ready")

	guest := link.NewSocketPort(guestCfg)
	if err := guest.Start(); err != nil {
		t.Fatalf("guest start: %v", err)
	}
	waitFor(t, func() bool { return guest.PeerCount() == 1 }, guest.Changes(), "guest peer")

	// The gate again compresses against bytes only the join's decoder has seen, so
	// the port has to read on through that decoder.
	if !host.Send(2, uint8(MsgStateUnserved), final) {
		t.Fatal("host send failed")
	}
	waitInbound(t, guest, func(in link.Inbound) bool {
		return in.Kind == link.InboundMessage && in.Peer == 1 && in.Msg != nil && string(in.Msg.Payload) == string(final)
	})

	body := []byte("framed payload")
	if !guest.Send(1, uint8(MsgStateUnserved), body) {
		t.Fatal("guest send failed")
	}
	waitInbound(t, host, func(in link.Inbound) bool {
		return in.Kind == link.InboundMessage && in.Peer == 2 && in.Msg != nil && string(in.Msg.Payload) == string(body)
	})

	if err := guest.Close(); err != nil {
		t.Fatalf("guest close: %v", err)
	}
	waitFor(t, func() bool { return host.PeerCount() == 0 }, host.Changes(), "host disconnect")
	if !host.IsRunning() {
		t.Fatal("peer disconnect stopped the host listener")
	}
	waitInbound(t, host, func(in link.Inbound) bool { return in.Kind == link.InboundDisconnect && in.Peer == 2 })
}

// pressHost serves offer through a coordinator that previews it, counting the
// places it assigns and gives back, with window as its ready period and its port's
// configuration as edit leaves it.
func pressHost(t *testing.T, offer SessionOffer, window time.Duration, edit ...func(*Config)) (host *link.SocketPort, assigned, released *atomic.Int32) {
	t.Helper()
	preview := offer
	preview.Assigned = 0
	assigned, released = new(atomic.Int32), new(atomic.Int32)
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{
		Preview: func(Admission) (SessionOffer, error) { return preview, nil },
		Assign: func(Admission) (SessionOffer, error) {
			assigned.Add(1)
			return offer, nil
		},
		Release:     func(link.PeerID) { released.Add(1) },
		PressWindow: window,
	}, time.Second)
	for _, f := range edit {
		f(hostCfg)
	}
	host = link.NewSocketPort(&hostCfg.Config)
	t.Cleanup(func() { _ = host.Close() })
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	return host, assigned, released
}

// TestAPreparingDialHoldsNothingUntilItsSeat: a dial reads the session, prepares and
// waits for its press holding no place, and is assigned one at its seat, which hands
// a port built before it the stream and the identity; the order before the press
// assigned the place at the dial.
func TestAPreparingDialHoldsNothingUntilItsSeat(t *testing.T) {
	offer := testOffer()
	host, assigned, _ := pressHost(t, offer, 0)
	pending, preview, err := PreviewSession(host.Addr().String(), DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	unseated := pending.TransportConfig()
	if preview.Assigned != 0 || preview.Host != offer.Host || unseated.ParticipantID != 0 || unseated.Preconnected != nil {
		t.Fatalf("a preview assigned %d, and a port built on it holds identity %d", preview.Assigned, unseated.ParticipantID)
	}
	if err := pending.Prepared(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // the host reads the prepared frame and waits on
	if n := assigned.Load(); n != 0 {
		t.Fatalf("%d place(s) assigned before the seat", n)
	}
	seated, err := pending.Seat()
	if err != nil {
		t.Fatal(err)
	}
	if seated.Assigned != offer.Assigned || assigned.Load() != 1 {
		t.Fatalf("seated as %d with %d assignment(s)", seated.Assigned, assigned.Load())
	}
	guest := link.NewSocketPort(unseated)
	defer guest.Close()
	if err := pending.Hand(guest); err != nil {
		t.Fatal(err)
	}
	if guest.ParticipantID() != uint32(offer.Assigned) {
		t.Fatalf("the port took identity %d at the seat, want %d", guest.ParticipantID(), offer.Assigned)
	}
	if err := pending.Complete(nil, JoinerReport{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return host.PeerCount() == 1 }, host.Changes(), "host peer")
	final, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}
	if !host.Send(uint32(offer.Assigned), uint8(MsgStart), final) {
		t.Fatal("host could not send start gate")
	}
	if _, err := pending.WaitStart(); err != nil {
		t.Fatal(err)
	}
	if err := pending.Ready(); err != nil {
		t.Fatal(err)
	}
	if err := guest.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return guest.Connected(uint32(offer.Host)) }, guest.Changes(), "the port on the join's stream")
}

// TestAPreparedDialKeepsNoHandshake: at a door with one handshake to give, a dial
// waiting for its player's press keeps no other from its preview, and one that
// prepares past as many as may wait is answered at its press as one that lapsed,
// which its dialer dials again on. The one that waited is seated.
func TestAPreparedDialKeepsNoHandshake(t *testing.T) {
	host, assigned, _ := pressHost(t, testOffer(), 0, func(cfg *Config) { cfg.MaxHandshakes, cfg.MaxPrepared = 1, 1 })
	prepare := func() *PendingJoin {
		t.Helper()
		// Refused while the host has yet to read that the dial before it prepared.
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
			pending, _, err := PreviewSession(host.Addr().String(), DebugConfig(link.RolePeer, ""))
			switch {
			case err == nil:
				t.Cleanup(func() { _ = pending.Close() })
				if err := pending.Prepared(); err != nil {
					t.Fatal(err)
				}
				return pending
			case time.Now().After(deadline):
				t.Fatalf("a dial that waits for its press kept the next from its preview: %v", err)
			}
		}
	}
	first, second := prepare(), prepare()
	unpressed := &Refusal{Code: RefusalUnpressed}
	for late := time.After(2 * time.Second); ; {
		select {
		case err := <-host.Errors():
			if !errors.Is(err, unpressed) {
				continue // a dial that came before the one ahead of it was read
			}
		case <-late:
			t.Fatal("a dial prepared past as many as may wait was not refused")
		}
		break
	}
	if _, err := second.Seat(); !errors.Is(err, unpressed) || RetryOf(err) != RetrySoon || assigned.Load() != 0 {
		t.Fatalf("a press on a dial the door let go: %v, %d assigned; want it told to press again", err, assigned.Load())
	}
	if _, err := first.Seat(); err != nil || assigned.Load() != 1 {
		t.Fatalf("a press on the dial that waited: %v, %d assigned; want its seat", err, assigned.Load())
	}
}

// TestAHandshakeThatPanicsHoldsNoIdentity: the identity a seat was assigned goes back
// once when its handshake ends without admitting it, by a panic as by an error, and
// the panic goes on to the transport, which reports it.
func TestAHandshakeThatPanicsHoldsNoIdentity(t *testing.T) {
	const nonce = "a-fixed-challenge"
	offer := testOffer()
	var released []link.PeerID
	accept := HostAcceptor(Coordinator{
		Nonce:   func() (string, error) { return nonce, nil },
		Assign:  func(Admission) (SessionOffer, error) { return offer, nil },
		Release: func(id link.PeerID) { released = append(released, id) },
		Report:  func(link.PeerID, JoinerReport) error { panic("a report it cannot take") },
	}, time.Second)
	conn := &scripted{in: bytes.NewReader(frames(MsgSessionRoute, []byte{},
		MsgAuthRequest, AuthRequest{Keys: []Proof{NewKey().Prove(nonce, exchangeBinding("", nil))}},
		MsgJoinSeat, []byte{}, MsgJoinReply, sessionReply{}))}
	func() {
		defer func() {
			if r := recover(); r != "a report it cannot take" {
				t.Errorf("the handshake ended with %v, want its panic", r)
			}
		}()
		_, _ = accept(conn)
	}()
	if !slices.Equal(released, []link.PeerID{offer.Assigned}) {
		t.Fatalf("a handshake that panicked gave back %v, want the %d it was assigned", released, offer.Assigned)
	}
}

// TestAStepPastAdmissionIsReadWithinItsBound: what a dial sends once its proofs are
// taken, to a seat or for a feed, is refused by its header past maxJoinStep, which the
// reply of a joiner that says all it can stays within.
func TestAStepPastAdmissionIsReadWithinItsBound(t *testing.T) {
	const nonce = "a-fixed-challenge"
	offer := testOffer()
	offer.Identity = sampleIdentity()
	door := Coordinator{
		Nonce:    func() (string, error) { return nonce, nil },
		Assign:   func(Admission) (SessionOffer, error) { return offer, nil },
		Scenario: func(string) ([]byte, error) { return []byte("a deflated scenario"), nil },
		Watch:    func(Admission) (SessionOffer, error) { return SessionOffer{}, nil },
		Feed:     func(net.Conn, Admission) error { return nil },
	}
	join := HostAcceptor(door, time.Second)
	proofs := AuthRequest{Keys: []Proof{NewKey().Prove(nonce, exchangeBinding("", nil))}}
	long := bytes.Repeat([]byte(" "), maxJoinStep+1)
	for name, tt := range map[string]struct {
		before []any
		serve  func(net.Conn) error
	}{
		"before its offer": {[]any{MsgSessionRoute, []byte{}, MsgAuthRequest, proofs}, func(c net.Conn) error { _, err := join(c); return err }},
		"after it":         {[]any{MsgSessionRoute, []byte{}, MsgAuthRequest, proofs, MsgJoinSeat, []byte{}}, func(c net.Conn) error { _, err := join(c); return err }},
		"after its scenario": {[]any{MsgSessionRoute, []byte{}, MsgAuthRequest, proofs, MsgJoinSeat, []byte{}, MsgScenarioRequest, []byte("digest")},
			func(c net.Conn) error { _, err := join(c); return err }},
		"for a feed": {[]any{MsgAuthRequest, proofs}, func(c net.Conn) error { return ServeWatch(c, door, time.Second) }},
	} {
		for _, kind := range []link.MessageType{MsgJoinSeat, MsgJoinPrepared, MsgScenarioRequest, MsgJoinReply} {
			conn := &scripted{in: bytes.NewReader(frames(append(slices.Clone(tt.before), kind, long)...))}
			if err := tt.serve(conn); err == nil || conn.in.Len() != len(long) {
				t.Errorf("message %#x of %d bytes %s: %v, %d of them read; want it refused unread", kind, len(long), name, err, len(long)-conn.in.Len())
			}
		}
	}
	whole := sessionReply{Identity: offer.Identity, Width: math.MaxInt32, Height: math.MaxInt32, Holder: math.MaxUint32, Bot: true,
		Listen: "vifs://" + strings.Repeat("a", 253) + ":65535/" + strings.Repeat("n", MaxSessionName)}
	if id, err := join(&scripted{in: bytes.NewReader(frames(MsgSessionRoute, []byte{}, MsgAuthRequest, proofs, MsgJoinSeat, []byte{}, MsgJoinReply, whole))}); err != nil || id != offer.Assigned {
		t.Fatalf("a joiner that said all it can was admitted as %d, %v; want %d", id, err, offer.Assigned)
	}
}

// TestAPressAfterTheReadyPeriodLeavesNothingHeld: a prepared dial nobody presses for
// is dropped when its ready period ends, with nothing assigned or given back, and a
// press after that is told so; one past the period as this end measures it does not
// try the stream at all.
func TestAPressAfterTheReadyPeriodLeavesNothingHeld(t *testing.T) {
	host, assigned, released := pressHost(t, testOffer(), 50*time.Millisecond)
	pending, _, err := PreviewSession(host.Addr().String(), DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	if err := pending.Prepared(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-host.Errors():
		if !errors.Is(err, &Refusal{Code: RefusalUnpressed}) {
			t.Fatalf("the host ended the handshake with %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the host held a handshake past its ready period")
	}
	if assigned.Load() != 0 || released.Load() != 0 || host.PeerCount() != 0 {
		t.Fatalf("a dial nobody pressed for: %d assigned, %d released, %d peer(s)", assigned.Load(), released.Load(), host.PeerCount())
	}
	// Told on the stream, or finding it closed: either way the press dials again.
	if _, err := pending.Seat(); err == nil || RetryOf(err) == RetryNever {
		t.Fatalf("a press after the ready period: %v", err)
	}

	late, _, err := PreviewSession(host.Addr().String(), DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	if err := late.Prepared(); err != nil {
		t.Fatal(err)
	}
	late.prepared = time.Now().Add(-parameter.NetworkJoinPressWindow)
	if _, err := late.Seat(); !errors.Is(err, ErrPressLapsed) || assigned.Load() != 0 {
		t.Fatalf("a press this end saw lapse: %v, %d assigned", err, assigned.Load())
	}
}

// TestAPersonsPressSeatsOnTheDialItPreparedOn: the ready period outlasts a person
// reading the gate, so a press ten seconds after it asked takes its place on the dial
// that prepared, costing its address one join and no second dial.
func TestAPersonsPressSeatsOnTheDialItPreparedOn(t *testing.T) {
	offer := testOffer()
	host, assigned, _ := pressHost(t, offer, 0)
	pending, _, err := PreviewSession(host.Addr().String(), DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	if err := pending.Prepared(); err != nil {
		t.Fatal(err)
	}
	pending.prepared = time.Now().Add(-10 * time.Second) // [wall] a person's reading, as this end measures it
	if _, err := pending.Seat(); err != nil || assigned.Load() != 1 {
		t.Fatalf("a press ten seconds after the gate asked: %v, %d assigned; want its seat", err, assigned.Load())
	}
}

// TestAPreviewRefusesAnotherBuildBeforeAnySeat: a build that cannot share the session
// learns it from the preview, before it builds a world, and the host assigns it
// nothing; the order before the press told it in the offer, a place already held.
func TestAPreviewRefusesAnotherBuildBeforeAnySeat(t *testing.T) {
	offer := testOffer()
	offer.Identity = sampleIdentity()
	offer.Identity.Protocol++
	host, assigned, _ := pressHost(t, offer, 0)
	cfg := DebugConfig(link.RolePeer, "")
	cfg.Identity = sampleIdentity()
	if _, _, err := PreviewSession(host.Addr().String(), cfg); !errors.Is(err, &Refusal{Code: RefusalIdentity}) {
		t.Fatalf("another build previewed the session: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if n := assigned.Load(); n != 0 {
		t.Fatalf("another build was assigned %d place(s)", n)
	}
}

func waitFor(t *testing.T, ready func() bool, changes <-chan struct{}, what string) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for !ready() {
		select {
		case <-changes:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func waitInbound(t *testing.T, p *link.SocketPort, match func(link.Inbound) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var buf [16]link.Inbound
	for time.Now().Before(deadline) {
		for _, in := range buf[:p.Drain(buf[:])] {
			if match(in) {
				return
			}
		}
		select {
		case <-p.Changes():
		case <-time.After(time.Millisecond):
		}
	}
	t.Fatal("timed out waiting for inbound notification")
}

// TestANamedSessionAdmitsOnlyTheDialerThatNamedIt joins a host's own ws://
// listener as the native client does: the name is the URL's last path segment,
// and the host answers on any path before it.
func TestANamedSessionAdmitsOnlyTheDialerThatNamedIt(t *testing.T) {
	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "ws://127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{
		Assign: func(Admission) (SessionOffer, error) { return offer, nil },
		Name:   "7f3c1a",
	}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	join := func(name string) (*PendingJoin, SessionOffer, error) {
		route := host.Addr().String() + "/vif/ws/" + name
		e, err := link.ParseEndpoint(route)
		if err != nil {
			t.Fatal(err)
		}
		cfg := DebugConfig(link.RolePeer, "")
		cfg.SessionName = e.Name
		return DialSession(route, cfg)
	}

	if _, _, err := join("1a3c7f"); err == nil {
		t.Fatal("a dial naming another session was admitted")
	}
	pending, got, err := join("7f3c1a")
	if err != nil {
		t.Fatalf("a dial naming this session was refused: %v", err)
	}
	defer pending.Close()
	if got.Assigned != offer.Assigned {
		t.Fatalf("offer assigned %d, want %d", got.Assigned, offer.Assigned)
	}
}

// TestALinkAClientCannotTakeJoinsByTheRouteItsSiteNames: a link whose route never
// answers is looked up by its address and its session's name (Config.Listed): the vifs://
// door named for it is dialed and kept under TLS, never in the clear; with none, the link
// fails as its own route did, what was said of it beside, and with nobody to ask as its
// own route did alone.
func TestALinkAClientCannotTakeJoinsByTheRouteItsSiteNames(t *testing.T) {
	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{
		Assign: func(Admission) (SessionOffer, error) { return offer, nil },
		Name:   "7f3c1a",
	}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	door := tlsListen(t, served, servedBy(host, hostCfg.AcceptSession))
	dead := deadRoute(t) + "/vif/ws/7f3c1a"
	join := func(listed func(addr, name string, timeout time.Duration) ([]string, error)) (*PendingJoin, SessionOffer, error) {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.Listed = "7f3c1a", listed
		return DialSession(dead, cfg)
	}

	pending, got, err := join(func(addr, name string, timeout time.Duration) ([]string, error) {
		if addr != dead || name != "7f3c1a" || timeout != DefaultConfig().ConnectTimeout {
			t.Errorf("the dial asked for the links to %s at %s within %v", name, addr, timeout)
		}
		return []string{"vifs://" + door + "/7f3c1a"}, nil
	})
	if err != nil {
		t.Fatalf("a route that never answered did not join by the one its site names: %v", err)
	}
	defer pending.Close()
	if got.Assigned != offer.Assigned || pending.TransportConfig().Address != "vifs://"+door {
		t.Fatalf("offer assigned %d at %q, want %d at its door under TLS", got.Assigned, pending.TransportConfig().Address, offer.Assigned)
	}
	_, _, err = join(func(string, string, time.Duration) ([]string, error) {
		return nil, errors.New("the site lists no session 7f3c1a")
	})
	if err == nil {
		t.Fatal("a session the site names no route to was joined")
	}
	own, _, said := strings.Cut(err.Error(), "; the site lists no session 7f3c1a")
	if !said || own == "" {
		t.Fatalf("joining a session the site names no route to: %v; want its route's failure, then the site's word", err)
	}
	if _, _, err := join(nil); err == nil || err.Error() != own {
		t.Fatalf("joining with nobody to ask for another route: %v; want its route's failure, %q", err, own)
	}
}

// TestASignInStaysWithItsSitesHostWhenAListedLinkIsDialed: a dial whose own route
// never answers shows its sign-in at the door its site lists where that is at the host
// the dial named, in whatever case, and none at another host's, though the door is the
// one pinned.
func TestASignInStaysWithItsSitesHostWhenAListedLinkIsDialed(t *testing.T) {
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := link.PinTLS(link.Fingerprint(served))
	if err != nil {
		t.Fatal(err)
	}
	shown := make(chan string, 1)
	ask := asksSignIn(shown)
	_, doorPort, _ := net.SplitHostPort(tlsListen(t, served, func(conn net.Conn) {
		defer conn.Close()
		_, _ = ask(conn)
	}))
	_, deadPort, _ := net.SplitHostPort(strings.TrimPrefix(deadRoute(t), "ws://"))
	for _, tt := range []struct{ named, listed, shown string }{
		{"127.0.0.1", "127.0.0.1", "tok"},
		{"localhost", "LOCALHOST", "tok"},
		{"127.0.0.1", "localhost", ""},
	} {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.SignIn, cfg.TLS = "7f3c1a", "tok", pin
		cfg.Listed = lists("vifs://" + tt.listed + ":" + doorPort + "/7f3c1a")
		if _, _, err := DialSession("ws://"+tt.named+":"+deadPort+"/vif/ws/7f3c1a", cfg); !errors.Is(err, errAsked) {
			t.Fatalf("a dial at %s did not reach the door its site lists at %s: %v", tt.named, tt.listed, err)
		}
		if got := <-shown; got != tt.shown {
			t.Errorf("a dial at %s showed the door its site lists at %s %q, want %q", tt.named, tt.listed, got, tt.shown)
		}
	}
}

// deadRoute is a ws:// origin whose every route ends with no answer.
func deadRoute(t *testing.T) string {
	t.Helper()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(site.Close)
	return "ws://" + site.Listener.Addr().String()
}

// lists is a Config.Listed that names route for any session.
func lists(route string) func(addr, name string, timeout time.Duration) ([]string, error) {
	return func(string, string, time.Duration) ([]string, error) { return []string{route}, nil }
}

// TestARouteTakenForAPinnedDoorIsOneTheRootsVouchFor: where the door a session's pin
// names does not answer, a route its site lists instead goes by the system's roots, not
// by the pin, which is that door's alone, and not self-signed as it is. None in the
// clear is taken there, nor in the place of any door under -ca.
func TestARouteTakenForAPinnedDoorIsOneTheRootsVouchFor(t *testing.T) {
	own, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := link.PinTLS("sha256:" + strings.Repeat("00", 32))
	if err != nil {
		t.Fatal(err)
	}
	dead := deadRoute(t) + "/vif/ws/7f3c1a"
	for _, tt := range []struct {
		name   string
		served tls.Certificate
		ca     bool // the door's certificate named by -ca, not by its site
		joined bool
	}{
		{"a trusted root's certificate for its host", trustedAuthority(t).issue(t, "127.0.0.1"), false, true},
		{"a self-signed certificate", own.Certificates[0], false, false},
		{"no certificate", tls.Certificate{}, false, false},
		{"no certificate and a -ca", tls.Certificate{}, true, false},
	} {
		cfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
		cfg.AcceptSession = asksSignIn(make(chan string, 1))
		clear := link.NewSocketPort(&cfg.Config)
		defer clear.Close()
		if err := clear.Start(); err != nil {
			t.Fatal(err)
		}
		route := "vif://" + clear.Addr().String()
		if tt.served.Certificate != nil {
			route = "vifs://" + tlsListen(t, &tls.Config{Certificates: []tls.Certificate{tt.served}}, servedBy(clear, cfg.AcceptSession))
		}
		cfg = DebugConfig(link.RolePeer, "")
		cfg.SessionName, cfg.DoorPin, cfg.Listed = "7f3c1a", link.DoorPin{Addr: dead, TLS: pin}, lists(route+"/7f3c1a")
		if tt.ca {
			cfg.TLS, cfg.DoorPin = pin, link.DoorPin{}
		}
		if _, _, err := DialSession(dead, cfg); errors.Is(err, errAsked) != tt.joined {
			t.Errorf("a route under %s, in a pinned door's place, ended the dial %v; want it taken %t", tt.name, err, tt.joined)
		}
	}

	// The pinned door is dialed by its pin where another address of its session failed
	shown := make(chan string, 1)
	its, err := link.PinTLS(link.Fingerprint(own))
	if err != nil {
		t.Fatal(err)
	}
	pinned := "vifs://" + tlsListen(t, own, func(conn net.Conn) { _, _ = asksSignIn(shown)(conn); _ = conn.Close() })
	cfg := DebugConfig(link.RolePeer, "")
	cfg.SessionName, cfg.DoorPin, cfg.Listed = "7f3c1a", link.DoorPin{Addr: pinned, TLS: its}, lists(pinned+"/7f3c1a")
	if _, _, err := DialSession(dead, cfg); !errors.Is(err, errAsked) {
		t.Errorf("the door a session's pin names, listed for another address of it, ended the dial %v", err)
	}

	// A pinned door that shows another certificate is named as that beside the route's own failure
	front := "vifs://" + tlsListen(t, own, func(conn net.Conn) { _ = conn.(*tls.Conn).Handshake(); _ = conn.Close() })
	other := "vifs://" + tlsListen(t, own, func(conn net.Conn) { _ = conn.(*tls.Conn).Handshake(); _ = conn.Close() })
	base := DebugConfig(link.RolePeer, "")
	base.Address, base.DoorPin = front, link.DoorPin{Addr: front, TLS: pin}
	_, failed := link.Dial(front, &base.Config)
	base.Address, base.DoorPin.Addr, base.SessionName, base.Listed = dead, dead, "7f3c1a", lists(other+"/7f3c1a")
	if _, err := dialListed(base, failed); err == nil || !strings.HasPrefix(err.Error(), failed.Error()+"; "+other) {
		t.Errorf("with the route its site lists refused too, a pinned door's own failure, %q, is told as %q", failed, err)
	}
}

// asksSignIn is a door's handshake as a router runs it as far as the dial's answer,
// whose sign-in it hands to shown before it turns the dial away with errAsked.
func asksSignIn(shown chan<- string) func(net.Conn) (link.PeerID, error) {
	return func(conn net.Conn) (link.PeerID, error) {
		if _, err := ReadSessionRoute(conn); err != nil {
			return 0, err
		}
		if err := writeAuth(conn, AuthResponse{Nonce: NewNonce(), Methods: []string{MethodKey}}); err != nil {
			return 0, err
		}
		msg, err := link.DecodeWithin(conn, MaxAuthFrame)
		if err != nil {
			return 0, err
		}
		var ans AuthRequest
		if err := json.Unmarshal(msg.Payload, &ans); err != nil {
			return 0, err
		}
		shown <- ans.SignIn
		RefuseJoin(conn, errAsked, time.Second)
		return 0, errAsked
	}
}

var errAsked = &Refusal{Code: RefusalFull, Reason: "asked and answered"}

// tlsListen serves each stream behind a TLS listener of its own, which ends TLS
// under served as a vifs:// front door does, and returns the listener's address.
func tlsListen(t *testing.T, served *tls.Config, serve func(net.Conn)) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", served)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return ln.Addr().String()
}

// servedBy runs host's join handshake on a stream, as a door it ends TLS for would.
func servedBy(host *link.SocketPort, accept func(net.Conn) (link.PeerID, error)) func(net.Conn) {
	return func(conn net.Conn) {
		if host.ServeConn(conn, accept, nil, nil) != nil {
			_ = conn.Close()
		}
	}
}

// TestAnAddressesBudgetCoversAHousehold: four players behind one address each join,
// come back once and spectate once inside one window, twelve dials, and none is
// refused as the address joining too often.
func TestAnAddressesBudgetCoversAHousehold(t *testing.T) {
	t.Parallel()
	l := NewAdmissionLimiter()
	for player := range 4 {
		for _, dial := range []string{"joins", "comes back", "spectates"} {
			if err := l.Admit(admitFrom("10.0.0.1", 7000+player)); err != nil {
				t.Fatalf("player %d of one address %s: %v", player+1, dial, err)
			}
		}
	}
}

// TestABudgetRefusalSaysHowLongItsWindowLasts: a dial past its budget reads what is
// left of the window, where it is refused and across the frame that carries it.
func TestABudgetRefusalSaysHowLongItsWindowLasts(t *testing.T) {
	t.Parallel()
	l := NewAdmissionLimiterOf(90*time.Second, 1)
	from := admitFrom("10.0.0.1", 7000)
	if err := l.Admit(from); err != nil {
		t.Fatal(err)
	}
	err := l.Admit(from)
	if got, want := fmt.Sprint(err), "this address has joined too often; retry in 1m30s"; got != want {
		t.Fatalf("the refusal reads %q, want %q", got, want)
	}
	var carried, read refusalField
	carried.Refuse(err)
	body, _ := json.Marshal(carried)
	if json.Unmarshal(body, &read) != nil || fmt.Sprint(read.Refused()) != fmt.Sprint(err) {
		t.Fatalf("the frame carries %s, read as %v", body, read.Refused())
	}
}

func admitFrom(host string, port int) net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(host), Port: port}
}

// An account's dials count under its own key and burst, beside the address they
// come from, which is given its charge back once the account is named.
func TestAdmissionCountsAnAccountBesideItsAddress(t *testing.T) {
	l := NewAdmissionLimiterOf(time.Minute, 1)
	addr := &net.TCPAddr{IP: net.IPv4(198, 51, 100, 7), Port: 4000}
	if err := l.Admit(addr); err != nil {
		t.Fatal(err)
	}
	acct := link.NameKey("acct:7")
	if err := l.AdmitKeyBurst(acct, 2); err != nil {
		t.Fatalf("the account's first: %v", err)
	}
	l.Refund(addr)
	if err := l.Admit(addr); err != nil {
		t.Fatalf("the address after its refund: %v", err)
	}
	if err := l.AdmitKeyBurst(acct, 2); err != nil {
		t.Fatalf("the account's second: %v", err)
	}
	err := l.AdmitKeyBurst(acct, 2)
	var refused *Refusal
	if !errors.As(err, &refused) || refused.Code != RefusalBudget || !strings.Contains(refused.Reason, "this account") {
		t.Fatalf("the account's third: %v", err)
	}
	if l.WaitKey(acct) == 0 || l.AdmitKey(link.BudgetKey{}) != nil || AdmissionKey(addr) != "198.51.100.7" {
		t.Fatal("the wait, the empty key or the address's key")
	}
}

// TestAnInProcessStreamSpendsNoBudget: a holder opens one for each of its bots, and
// it has no dialer whose budget it could spend.
func TestAnInProcessStreamSpendsNoBudget(t *testing.T) {
	t.Parallel()
	l := NewAdmissionLimiter()
	near, far := link.Pipe()
	defer near.Close()
	defer far.Close()
	for i := range parameter.NetworkAdmitBurst + 1 {
		if err := l.Admit(near.RemoteAddr()); err != nil {
			t.Fatalf("in-process admission %d was refused: %v", i+1, err)
		}
	}
}

// TestADoorsFullTableRefusesANewHost: one session's limiter keeps its rows, so with
// NetworkAdmitTracked hosts inside one window the next is refused in a dialer's
// words, where a site's limiter would end its oldest row for it.
func TestADoorsFullTableRefusesANewHost(t *testing.T) {
	t.Parallel()
	door, site := NewAdmissionLimiter(), NewSiteLimiter(time.Minute, 1, parameter.NetworkAdmitTracked)
	for i := range parameter.NetworkAdmitTracked {
		from := &net.TCPAddr{IP: net.IPv4(10, 1, byte(i>>8), byte(i)), Port: 1}
		if door.Admit(from) != nil || site.Admit(from) != nil {
			t.Fatalf("host %d was refused", i+1)
		}
	}
	var refused *Refusal
	err := door.Admit(admitFrom("10.2.0.1", 1))
	if !errors.As(err, &refused) || refused.Code != RefusalBudget || !strings.Contains(refused.Reason, "other hosts are joining at once") {
		t.Fatalf("a door's full table answered %v", err)
	}
	if err := site.Admit(admitFrom("10.2.0.1", 1)); err != nil {
		t.Fatalf("a site's full table refused a new host: %v", err)
	}
}

// TestAParticipantIsACursorNotARosterEntry pins what a count of participants counts.
// A dedicated coordinator holds a roster entry and no slot, so a session it serves to
// one guest has one participant however many entries the roster carries.
func TestAParticipantIsACursorNotARosterEntry(t *testing.T) {
	t.Parallel()

	served := SessionOffer{Roster: []RosterEntry{
		{ID: 1, Slot: parameter.NoPlayerSlot},
		{ID: 2, Slot: 0},
	}}
	if got := served.ParticipantCount(); got != 1 {
		t.Fatalf("a dedicated host serving one guest counted %d participants, want 1", got)
	}
	hosted := SessionOffer{Roster: []RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 1}}}
	if got := hosted.ParticipantCount(); got != 2 {
		t.Fatalf("an interactive host and one guest counted %d participants, want 2", got)
	}
}

// TestAWssHostIsJoinedByADialerThatTrustsItsCertificate serves a session over wss
// from one binary under a certificate a private authority issued: the door speaks
// TLS with it, a dialer that trusts neither the authority nor a self-signed leaf is
// turned away before the offer, and one given the authority's PEM (-ca) is admitted
// as a ws dialer is. A wss door opens only with a certificate.
func TestAWssHostIsJoinedByADialerThatTrustsItsCertificate(t *testing.T) {
	dir := t.TempDir()
	certFile, caFile := filepath.Join(dir, "host.pem"), filepath.Join(dir, "ca.pem")
	writeIssued(t, certFile, caFile)
	cert, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	serverTLS, err := link.LoadTLS(cert, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := link.Listen("wss://127.0.0.1:0", &DebugConfig(link.RoleHost, "").Config); err == nil {
		t.Fatal("a wss door opened with no certificate to serve")
	}

	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "wss://127.0.0.1:0")
	hostCfg.TLS = serverTLS
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{
		Assign: func(Admission) (SessionOffer, error) { return offer, nil },
	}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	route := host.Addr().String() + "/"
	if !strings.HasPrefix(route, "wss://") {
		t.Fatalf("the door is %s, want a wss:// address", route)
	}

	if _, _, err := DialSession(route, DebugConfig(link.RolePeer, "")); err == nil {
		t.Fatal("a dial trusting none of the host's authority was admitted")
	} else if err.Error() != "the host's certificate is not one this machine trusts; -ca names what to trust it by" {
		t.Fatalf("an untrusted certificate read %q", err)
	}
	trusting := DebugConfig(link.RolePeer, "")
	if trusting.TLS, err = link.TrustTLS(caFile); err != nil {
		t.Fatal(err)
	}
	pending, got, err := DialSession(route, trusting)
	if err != nil {
		t.Fatalf("a dial trusting the host's authority was refused: %v", err)
	}
	defer pending.Close()
	if got.Assigned != offer.Assigned {
		t.Fatalf("offer assigned %d, want %d", got.Assigned, offer.Assigned)
	}
}

// writeIssued writes a certificate for 127.0.0.1 issued by a private authority, with
// its key, to certFile as -cert alone reads them, and the authority's certificate to
// caFile as -ca reads it.
func writeIssued(t *testing.T, certFile, caFile string) {
	t.Helper()
	ca := newAuthority(t)
	issued := ca.issue(t, "127.0.0.1")
	keyDER, err := x509.MarshalECPrivateKey(issued.PrivateKey.(*ecdsa.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	var pemFile bytes.Buffer
	_ = pem.Encode(&pemFile, &pem.Block{Type: "CERTIFICATE", Bytes: issued.Certificate[0]})
	_ = pem.Encode(&pemFile, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, pemFile.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestAPortsShareOutlastsTheLongestStall: four frames of each of the shortest ticks, for
// twice the time a silent link is given, are within a participant's share of its port's
// queue, so a run that stood still and lost no link closes none as it goes on.
func TestAPortsShareOutlastsTheLongestStall(t *testing.T) {
	left := 4 * int(2*parameter.NetworkLinkDeadAfter/parameter.TickIntervalMin)
	if share := DefaultConfig().RecvQueueSize; share < left {
		t.Fatalf("a participant's share is %d frames, want at least the %d one may leave", share, left)
	}
}

// authority is a certificate authority of a test's own, and what it sends with each
// certificate it issues where another vouches for it.
type authority struct {
	cert  *x509.Certificate
	key   *ecdsa.PrivateKey
	chain [][]byte
}

func newAuthority(t *testing.T, by ...authority) authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: fmt.Sprintf("test authority under %d", len(by))},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	signer, signs := ca, key
	for _, a := range by {
		signer, signs = a.cert, a.key
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, signer, &key.PublicKey, signs)
	if err != nil {
		t.Fatal(err)
	}
	if ca, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	if signs == key {
		return authority{ca, key, nil}
	}
	return authority{ca, key, [][]byte{der}}
}

// issue is a certificate the authority signs for host, an address or a name, and its key.
func (a authority) issue(t *testing.T, host string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		leaf.IPAddresses = []net.IP{ip}
	} else {
		leaf.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, a.cert, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: append([][]byte{der}, a.chain...), PrivateKey: key}
}

// trustedAuthority is the authority this process trusts as it does its system's roots,
// one for its life: no other test's certificate comes from it.
func trustedAuthority(t *testing.T) authority {
	t.Helper()
	t.Setenv("GODEBUG", "x509usefallbackroots=1") // read as the roots are set
	trustedRoot.Do(func() {
		trustedRoot.authority = newAuthority(t)
		roots := x509.NewCertPool()
		roots.AddCert(trustedRoot.cert)
		x509.SetFallbackRoots(roots)
	})
	return trustedRoot.authority
}

var trustedRoot struct {
	sync.Once
	authority
}

// TestAHostServesEveryDoorItNames: a tcp door and a ws door in one -host serve one
// session, and a dialer at either is offered its place.
func TestAHostServesEveryDoorItNames(t *testing.T) {
	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0,ws://127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{
		Assign: func(Admission) (SessionOffer, error) { return offer, nil },
	}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	doors := host.Doors()
	if len(doors) != 2 || doors[0].Network() != "tcp" || !strings.HasPrefix(doors[1].String(), "ws://") {
		t.Fatalf("the host answers at %v; want a tcp door and a ws door", doors)
	}
	_, wsPort, _ := net.SplitHostPort(strings.TrimPrefix(doors[1].String(), "ws://"))
	for _, door := range []string{doors[0].String(), doors[1].String() + "/", "ws://:" + wsPort + "/"} {
		pending, got, err := DialSession(door, DebugConfig(link.RolePeer, ""))
		if err != nil {
			t.Fatalf("a dial at %s was refused: %v", door, err)
		}
		pending.Close()
		if got.Assigned != offer.Assigned {
			t.Fatalf("%s offered %d, want %d", door, got.Assigned, offer.Assigned)
		}
	}
	for _, list := range []string{":7777/name", "wss://:7777/vif/ws", "127.0.0.1:0,", "https://site.example"} {
		if _, err := link.Doors(list); err == nil {
			t.Errorf("Doors(%q) was accepted", list)
		}
	}
	for addr, hostless := range map[string]bool{":7777": true, "0.0.0.0:7777": true, "ws://:7778": true, "wss://[::]:7778": true,
		"[::%eth0]:7777": true, "[::ffff:0.0.0.0]:7777": true, "[fe80::1%eth0]:7777": false, "127.0.0.1:7777": false, "host.example:7777": false, "ws://host.example:7778": false} {
		e, err := link.ParseEndpoint(addr)
		if err != nil || e.Hostless() != hostless {
			t.Errorf("%s hostless: %v, %v; want %v", addr, e.Hostless(), err, hostless)
		}
	}
}

// TestASelfSignedDoorIsJoinedAsItIs: a wss door made for the run has nobody's
// authority behind it and a dialer with no -ca takes it as it is, encrypted and
// unauthenticated; one pinning its fingerprint is admitted too, and one pinning
// another is told the certificate is not the one it names.
func TestASelfSignedDoorIsJoinedAsItIs(t *testing.T) {
	serverTLS, err := link.SelfSignedTLS([]string{"host.example"})
	if err != nil {
		t.Fatal(err)
	}
	offer := testOffer()
	hostCfg := DebugConfig(link.RoleHost, "wss://127.0.0.1:0")
	hostCfg.TLS = serverTLS
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{
		Assign: func(Admission) (SessionOffer, error) { return offer, nil },
	}, time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	route := host.Addr().String() + "/"

	pin := link.Fingerprint(serverTLS)
	if !strings.HasPrefix(pin, "sha256:") || len(pin) != len("sha256:")+64 {
		t.Fatalf("fingerprint %q", pin)
	}
	plain, _, err := DialSession(route, DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatalf("a dial with no -ca was refused by a self-signed door: %v", err)
	}
	plain.Close()
	wrong := DebugConfig(link.RolePeer, "")
	if wrong.TLS, err = link.TrustTLS("sha256:" + strings.Repeat("00", 32)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DialSession(route, wrong); err == nil || err.Error() != "the host's certificate does not match the fingerprint given for it" {
		t.Fatalf("a dial pinning another certificate: %v", err)
	}
	pinned := DebugConfig(link.RolePeer, "")
	if pinned.TLS, err = link.TrustTLS(pin); err != nil {
		t.Fatal(err)
	}
	pending, got, err := DialSession(route, pinned)
	if err != nil {
		t.Fatalf("a dial pinning the door's certificate was refused: %v", err)
	}
	defer pending.Close()
	if got.Assigned != offer.Assigned {
		t.Fatalf("offer assigned %d, want %d", got.Assigned, offer.Assigned)
	}
}

// TestASignInIsShownOnlyToADoorWhoseCertificateIsVerifiedOrPinned: a dial shows its
// sign-in to a door whose certificate a root this machine trusts issued for the host
// dialed, or that -ca names by its fingerprint or its issuer. A self-signed door, one
// certified for another host, one dialed by no host and one reached in place of the
// address dialed (Config.Dial) are joined and shown none.
func TestASignInIsShownOnlyToADoorWhoseCertificateIsVerifiedOrPinned(t *testing.T) {
	trusted := trustedAuthority(t)
	serves := func(cert tls.Certificate) *tls.Config { return &tls.Config{Certificates: []tls.Certificate{cert}} }
	own, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, caFile := filepath.Join(dir, "host.pem"), filepath.Join(dir, "ca.pem")
	writeIssued(t, certFile, caFile)
	cert, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := link.LoadTLS(cert, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		served          *tls.Config
		ca              string // what -ca names, nothing where empty
		pinned, vouched bool   // by the site's pin, which its door's own host vouched for
		hostless        bool
		replaced        bool // its dial, by one of the same door
		shown           string
	}{
		"a certificate its own host's site names":     {served: own, pinned: true, vouched: true, shown: "tok"},
		"a certificate another site names":            {served: own, pinned: true},
		"a trusted root's another site names":         {served: serves(trusted.issue(t, "127.0.0.1")), pinned: true, shown: "tok"},
		"a trusted root's certificate for the host":   {served: serves(trusted.issue(t, "127.0.0.1")), shown: "tok"},
		"one from an authority that root vouches for": {served: serves(newAuthority(t, trusted).issue(t, "127.0.0.1")), shown: "tok"},
		"a certificate -ca pins":                      {served: own, ca: link.Fingerprint(own), shown: "tok"},
		"a certificate whose issuer -ca names":        {served: issued, ca: caFile, shown: "tok"},
		"a self-signed certificate":                   {served: own},
		"a trusted root's for another host":           {served: serves(trusted.issue(t, "door.example"))},
		"a pinned certificate, no host dialed":        {served: own, ca: link.Fingerprint(own), hostless: true},
		"a pinned certificate, its dial replaced":     {served: own, ca: link.Fingerprint(own), replaced: true},
		"a trusted root's, its dial replaced":         {served: serves(trusted.issue(t, "127.0.0.1")), replaced: true},
	} {
		shown := make(chan string, 1)
		hostCfg := DebugConfig(link.RoleHost, "wss://127.0.0.1:0")
		hostCfg.TLS, hostCfg.AcceptSession = tt.served, asksSignIn(shown)
		host := link.NewSocketPort(&hostCfg.Config)
		if err := host.Start(); err != nil {
			t.Fatal(err)
		}
		route := host.Addr().String() + "/"
		if tt.hostless {
			route = strings.Replace(route, "127.0.0.1", "", 1)
		}
		cfg := DebugConfig(link.RolePeer, "")
		cfg.SignIn = "tok"
		if tt.ca != "" {
			if cfg.TLS, err = link.TrustTLS(tt.ca); err != nil {
				t.Fatal(err)
			}
		}
		if tt.pinned {
			pin, err := link.PinTLS(link.Fingerprint(tt.served))
			if err != nil {
				t.Fatal(err)
			}
			cfg.DoorPin = link.DoorPin{Addr: route, TLS: pin, Vouched: tt.vouched}
		}
		if tt.replaced {
			by := cfg.Config
			cfg.Dial = func() (net.Conn, error) { return link.Dial(route, &by) }
		}
		if _, _, err := DialSession(route, cfg); !errors.Is(err, errAsked) {
			t.Fatalf("%s: the dial ended %v, want the door's own answer", name, err)
		}
		if got := <-shown; got != tt.shown {
			t.Errorf("%s: the door was shown %q, want %q", name, got, tt.shown)
		}
		_ = host.Close()
	}
}

// TestADoorAdmitsThePassItsAuthorityIssued: a door names the session's first
// authority key, the dial shows the pass it holds for that key alone, and the door's
// Pass hook has it verified; a pass shown to a door that takes none, one forged, or
// one over a key the dial did not prove turns the dial away for what it showed.
func TestADoorAdmitsThePassItsAuthorityIssued(t *testing.T) {
	authority, participant, stranger := NewKey(), NewKey(), NewKey()
	now := time.Now()
	issued, err := SignPass(authority, PassBody{Authority: authority.Public(), Key: participant.Public(), Kind: AdmitPlay, Term: FirstTerm}, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	foreign := NewKey()
	other, _ := SignPass(foreign, PassBody{Authority: foreign.Public(), Key: participant.Public(), Kind: AdmitPlay, Term: FirstTerm}, now, time.Hour)
	offer := testOffer()
	seen := make(chan Admission, 1)
	check := func(shown *Signed, keys []string) (*PassBody, error) {
		body, err := VerifyPass(shown, func(AuthorityTerm) []byte { return authority.Public() }, time.Now())
		if err != nil {
			return nil, &Refusal{Code: RefusalCredential, Reason: err.Error()}
		}
		if !slices.Contains(keys, EncodeKey(body.Key)) {
			return nil, &Refusal{Code: RefusalCredential, Reason: "the pass names a key the dial did not prove"}
		}
		return &body, nil
	}
	assign := func(a Admission) (SessionOffer, error) {
		seen <- a
		return offer, nil
	}
	accept := HostAcceptor(Coordinator{Assign: assign, Authority: func() string { return authority.ID() }, Pass: check}, time.Second)
	hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
	hostCfg.ParticipantID = offer.Host
	hostCfg.AcceptSession = accept
	host := link.NewSocketPort(&hostCfg.Config)
	defer host.Close()
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		passes []*Signed
		shown  bool
	}{
		"the pass for this authority": {[]*Signed{other, issued}, true},
		"a pass for another":          {[]*Signed{other}, false},
		"none":                        {nil, false},
	} {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.Keys = []Key{participant}
		cfg.Passes = tt.passes
		pending, _, err := DialSession(host.Addr().String(), cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		a := <-seen
		_ = pending.Close()
		if (a.Pass != nil) != tt.shown || (a.Shown != nil) != tt.shown {
			t.Fatalf("%s: the door saw a pass %v and the frame %v, want %v", name, a.Pass != nil, a.Shown != nil, tt.shown)
		}
		if tt.shown && !bytes.Equal(a.Pass.Key, participant.Public()) {
			t.Fatalf("%s: the pass seen names another key", name)
		}
	}

	const nonce = "a-fixed-challenge"
	fixed := func() (string, error) { return nonce, nil }
	withPass := HostAcceptor(Coordinator{Assign: assign, Nonce: fixed, Authority: func() string { return authority.ID() }, Pass: check}, time.Second)
	noPass := HostAcceptor(Coordinator{Assign: assign, Nonce: fixed}, time.Second)
	forged := &Signed{Body: issued.Body, Sig: slices.Clone(issued.Sig)}
	forged.Sig[0] ^= 1
	unbound := exchangeBinding("", nil) // what a scripted stream, shown no leaf, binds to
	for name, tt := range map[string]struct {
		accept func(net.Conn) (link.PeerID, error)
		answer AuthRequest
	}{
		"a forged pass":                    {withPass, AuthRequest{Keys: []Proof{participant.Prove(nonce, unbound)}, Pass: forged}},
		"a pass over a key not proved":     {withPass, AuthRequest{Keys: []Proof{stranger.Prove(nonce, unbound)}, Pass: issued}},
		"a pass at a door that takes none": {noPass, AuthRequest{Keys: []Proof{participant.Prove(nonce, unbound)}, Pass: issued}},
	} {
		conn := &scripted{in: bytes.NewReader(frames(MsgSessionRoute, []byte{}, MsgAuthRequest, tt.answer))}
		if _, err := tt.accept(conn); !errors.Is(err, &Refusal{Code: RefusalCredential}) || len(seen) != 0 {
			t.Fatalf("%s: %v, assigned %d", name, err, len(seen))
		}
	}
}

// TestAPassphraseDoorAdmitsTheDialThatShowsIt: a door holding a passphrase names
// the exchange alone, admits the dial that proves the phrase, refuses a wrong one for
// what it showed and a dial with none for showing nothing, and lets a pass skip the
// exchange; a door of a gated session with no credential admits a pass alone.
func TestAPassphraseDoorAdmitsTheDialThatShowsIt(t *testing.T) {
	door, err := NewPassphraseDoor("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	defer door.Close()
	if _, err := NewPassphraseDoor("short"); err == nil {
		t.Fatal("a seven-byte passphrase derived a door")
	}
	if made := GeneratePassphrase(); len(made) != 16 || CheckPassphrase(made) != nil {
		t.Fatalf("a made passphrase reads %q", made)
	}
	authority, participant := NewKey(), NewKey()
	issued, _ := SignPass(authority, PassBody{Authority: authority.Public(), Key: participant.Public(), Kind: AdmitPlay, Term: FirstTerm}, time.Now(), time.Hour)
	offer := testOffer()
	seen := make(chan Admission, 1)
	serve := func(c Coordinator) (*link.SocketPort, string) {
		c.Assign = func(a Admission) (SessionOffer, error) {
			seen <- a
			return offer, nil
		}
		c.Authority, c.Pass = authority.ID, passOf(authority)
		hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
		hostCfg.ParticipantID = offer.Host
		hostCfg.AcceptSession = HostAcceptor(c, 5*time.Second)
		host := link.NewSocketPort(&hostCfg.Config)
		if err := host.Start(); err != nil {
			t.Fatal(err)
		}
		return host, host.Addr().String()
	}
	dial := func(addr, phrase string, pass *Signed) error {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.Keys, cfg.Passphrase = []Key{participant}, phrase
		if pass != nil {
			cfg.Passes = []*Signed{pass}
		}
		pending, _, err := DialSession(addr, cfg)
		if err == nil {
			_ = pending.Close()
		}
		return err
	}
	host, addr := serve(Coordinator{Passphrase: func() *PassphraseDoor { return door }})
	defer host.Close()
	if err := dial(addr, "correct horse battery", nil); err != nil {
		t.Fatalf("the passphrase was refused: %v", err)
	}
	if a := <-seen; a.Pass != nil {
		t.Fatal("an exchange admitted a pass nobody showed")
	}
	if err := dial(addr, "wrong horse battery", nil); !errors.Is(err, &Refusal{Code: RefusalCredential}) || len(seen) != 0 {
		t.Fatalf("a wrong passphrase: %v, assigned %d", err, len(seen))
	}
	if err := dial(addr, "", nil); !errors.Is(err, &Refusal{Code: RefusalSignIn}) || len(seen) != 0 {
		t.Fatalf("no passphrase: %v, assigned %d", err, len(seen))
	}
	if err := dial(addr, "", issued); err != nil {
		t.Fatalf("a pass did not spare the passphrase: %v", err)
	}
	if a := <-seen; a.Pass == nil {
		t.Fatal("the pass shown was not the admission")
	}

	opened, err := OpenDoor(door.Verifier())
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	relay, addr := serve(Coordinator{Passphrase: func() *PassphraseDoor { return opened }})
	defer relay.Close()
	if err := dial(addr, "correct horse battery", nil); err != nil {
		t.Fatalf("a door opened from the verifier refused the passphrase: %v", err)
	}
	<-seen
	if _, err := OpenDoor(&DoorVerifier{Salt: []byte("short")}); err == nil {
		t.Fatal("a verifier of another form opened a door")
	}

	gated, addr := serve(Coordinator{Gated: func() bool { return true }})
	defer gated.Close()
	if err := dial(addr, "correct horse battery", nil); !errors.Is(err, &Refusal{Code: RefusalSignIn}) || len(seen) != 0 {
		t.Fatalf("a bare key at a gated door without a credential: %v, assigned %d", err, len(seen))
	}
	if err := dial(addr, "", issued); err != nil {
		t.Fatalf("a pass at a gated door: %v", err)
	}
	<-seen
}

// TestARedialProvesWithTheKeysItsJoinDerived: a dial at a door its phrase was proved to
// proves with the keys kept there, whatever phrase is beside them, forcing no collection,
// and with none kept is refused by that phrase; a successor's door, of another salt, has
// the phrase itself derived, once, the host's keys kept beside its own. Cleared, or with
// no phrase at all, kept keys get nobody in.
func TestARedialProvesWithTheKeysItsJoinDerived(t *testing.T) {
	const phrase, another = "correct horse battery", "another horse battery"
	offer := testOffer()
	offer.Assigned = 0
	opened := func() *PassphraseDoor {
		door, err := NewPassphraseDoor(phrase)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(door.Close)
		return door
	}
	host, successor := opened(), opened()
	dial := func(at *PassphraseDoor, shown string, keys *auth.KeyCache) error {
		near, far := link.Pipe()
		accept := HostAcceptor(Coordinator{Passphrase: func() *PassphraseDoor { return at },
			Preview: func(Admission) (SessionOffer, error) { return offer, nil },
			Assign:  func(Admission) (SessionOffer, error) { return testOffer(), nil }}, 5*time.Second)
		go func() { _, _ = accept(far); _ = far.Close() }()
		cfg := DebugConfig(link.RolePeer, "")
		cfg.Dial = func() (net.Conn, error) { return near, nil }
		cfg.Passphrase, cfg.PhraseKeys = shown, keys
		pending, _, err := PreviewSession("holder:0", cfg)
		if err == nil {
			_ = pending.Close()
		}
		return err
	}
	keys, wrong := NewPhraseKeys(), &Refusal{Code: RefusalCredential}
	for i, step := range []struct {
		what  string
		at    *PassphraseDoor
		shown string
		keys  *auth.KeyCache
		want  error
	}{
		{"the join", host, phrase, keys, nil},
		{"a redial handed another phrase", host, another, keys, nil},
		{"that phrase with no keys kept", host, another, nil, wrong},
		{"the successor's door, never proved the phrase", successor, another, keys, wrong},
		{"the first dial there", successor, phrase, keys, nil},
		{"a redial there", successor, another, keys, nil},
		{"the host's door again", host, another, keys, nil},
		{"no phrase, its keys kept", host, "", keys, &Refusal{Code: RefusalSignIn}},
	} {
		if err := dial(step.at, step.shown, step.keys); (err == nil) != (step.want == nil) || step.want != nil && !errors.Is(err, step.want) {
			t.Fatalf("dial %d, %s: %v; want %v", i+1, step.what, err, step.want)
		}
	}
	collected := func(keys *auth.KeyCache) uint32 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if err := dial(host, phrase, keys); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return after.NumForcedGC - before.NumForcedGC
	}
	if kept, derived := collected(keys), collected(nil); kept != 0 || derived == 0 {
		t.Fatalf("a redial on kept keys forced %d collections and one that derived %d; want none, and some", kept, derived)
	}
	keys.Clear()
	if err := dial(host, another, keys); !errors.Is(err, wrong) {
		t.Fatalf("a redial past a clear, handed another phrase: %v; want it refused", err)
	}
}

// TestADialRefusesADoorsCostPastTwiceItsFloor: a door names the cost of the KDF a
// dial runs, and a door naming more than twice the door profile, in passes or in
// memory, is refused by the dial before the KDF runs.
func TestADialRefusesADoorsCostPastTwiceItsFloor(t *testing.T) {
	for why, cost := range map[string][2]uint32{
		"seven passes": {2*parameter.DoorArgonTime + 1, parameter.DoorArgonMemory},
		"129 MiB":      {parameter.DoorArgonTime, 2*parameter.DoorArgonMemory + 1024},
	} {
		door, err := OpenDoor(&DoorVerifier{Salt: make([]byte, 16), Time: cost[0], Memory: cost[1], Threads: parameter.DoorArgonThreads,
			StoredKey: make([]byte, 32), ServerKey: make([]byte, 32)})
		if err != nil {
			t.Fatal(err)
		}
		defer door.Close()
		offer := testOffer()
		hostCfg := DebugConfig(link.RoleHost, "127.0.0.1:0")
		hostCfg.ParticipantID = offer.Host
		hostCfg.AcceptSession = HostAcceptor(Coordinator{Passphrase: func() *PassphraseDoor { return door },
			Assign: func(Admission) (SessionOffer, error) { return offer, nil }}, 5*time.Second)
		host := link.NewSocketPort(&hostCfg.Config)
		if err := host.Start(); err != nil {
			t.Fatal(err)
		}
		defer host.Close()
		cfg := DebugConfig(link.RolePeer, "")
		cfg.Keys, cfg.Passphrase = []Key{NewKey()}, "correct horse battery"
		pending, _, err := DialSession(host.Addr().String(), cfg)
		if err == nil {
			_ = pending.Close()
		}
		if !errors.Is(err, &Refusal{Code: RefusalCredential}) || !strings.Contains(err.Error(), "challenge was refused") {
			t.Errorf("a door naming %s: %v", why, err)
		}
	}
}

// TestAPassphraseDoorTakesThePhraseHoweverItsStreamIsBound: the phrase is admitted
// and another refused at a vifs:// door ending its own TLS, at one whose front door
// ends it and dials the door in the clear, and at a wss:// door dialed natively and
// from a page, which reads no leaf: bound where both ends see the leaf, else not.
func TestAPassphraseDoorTakesThePhraseHoweverItsStreamIsBound(t *testing.T) {
	door, served, ws := gatedDoors(t)
	hidden := tlsListen(t, served, func(conn net.Conn) { door(hideTLS(conn)) })
	for name, dial := range map[string]func(string) error{
		"a vifs:// door ending its own TLS":  dialPhrase("vifs://"+tlsListen(t, served, door), nil),
		"a vifs:// door dialed in the clear": dialPhrase("vifs://"+hidden, nil),
		"a wss:// door, dialed natively":     dialPhrase(ws, nil),
		"a wss:// door, dialed from a page":  dialPhrase(ws, hideTLS),
	} {
		if err := dial(gatePhrase); err != nil {
			t.Errorf("%s refused its phrase: %v", name, err)
		}
		if err := dial("another phrase"); !errors.Is(err, &Refusal{Code: RefusalCredential}) {
			t.Errorf("%s, another phrase: %v", name, err)
		}
	}
}

// TestAMachineInTheMiddleCannotUnbindAPassphraseExchange: a stranger that ends a
// dial's TLS under a leaf of its own and dials the door on is refused the phrase at a
// vifs:// door and a wss:// one, whatever it does to how the two bind, a key of its own
// proved in the dial's place: the exchange covers the claim and the leaf by itself, and
// opens at no door that names another leaf than the dial was shown.
func TestAMachineInTheMiddleCannotUnbindAPassphraseExchange(t *testing.T) {
	door, served, ws := gatedDoors(t)
	vifs := "vifs://" + tlsListen(t, served, door)
	middleTLS, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	own := NewKey()
	for name, tt := range unbindings(middleTLS) {
		for _, at := range []string{vifs, ws} {
			var answered atomic.Bool
			middle := middleOf(t, at, middleTLS, tt.ask, func(q AuthResponse, a *AuthRequest) {
				answered.Store(true)
				if tt.ans != nil {
					tt.ans(a)
				}
				if binding, err := DoorBinding(a.Bound, a.Leaf, q.Leaves...); err == nil {
					a.Keys = []Proof{own.Prove(q.Nonce, binding)}
				}
			})
			if err := dialPhrase(middle, nil)(gatePhrase); !unbound(err, answered.Load(), tt.stops) {
				t.Errorf("%s at %s: %v, the dial's answer sent %t", name, strings.SplitN(at, ":", 2)[0], err, answered.Load())
			}
		}
	}
}

// TestADialJoinsNoDoorThatDidNotProveItsPhrase: once a dial opened the exchange, a
// session shown it in place of the challenge or of the final, or a final the phrase
// does not make, is refused, whoever's the phrase. Given its phrase for this join, a
// dial opens it wherever it is named, a pass of that session's held or not, and refuses a
// door open to any key and one that asks nothing. Its kept place comes back by its key.
func TestADialJoinsNoDoorThatDidNotProveItsPhrase(t *testing.T) {
	gated, _, _ := gatedDoors(t)
	open, _, _ := tlsDoors(t, nil)
	kept := NewKey()
	pass, err := SignPass(doorsKey, PassBody{Authority: doorsKey.Public(), Key: kept.Public(), Kind: AdmitPlay, Term: FirstTerm}, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	preview := testOffer()
	preview.Assigned = 0
	shown, _ := json.Marshal(preview)
	// at runs door on a stream that shows the dial each frame of the door's as edit has
	// it, counted from the question at 0.
	at := func(door func(net.Conn), edit func(int, *link.Message)) func() (net.Conn, error) {
		return func() (net.Conn, error) {
			dial, near := link.Pipe()
			far, served := link.Pipe()
			door(served)
			go func() { _, _ = io.Copy(far, near) }()
			go func() {
				defer near.Close()
				for n := 0; ; n++ {
					m, err := link.Decode(far)
					if err != nil {
						return
					}
					edit(n, m)
					if m.Encode(near) != nil {
						return
					}
				}
			}()
			return dial, nil
		}
	}
	asItIs := func(int, *link.Message) {}
	previewAt := func(step int) func(int, *link.Message) {
		return func(n int, m *link.Message) {
			if n == step {
				*m = *link.NewMessage(MsgJoinPreview, shown)
			}
		}
	}
	rewrite := func(m *link.Message, edit func(*AuthResponse)) {
		var ask AuthResponse
		_ = json.Unmarshal(m.Payload, &ask)
		edit(&ask)
		m.Payload, _ = json.Marshal(ask)
	}
	for name, tt := range map[string]struct {
		dial           func() (net.Conn, error)
		others, joined bool // a run showing its own doors' phrase joins, and one given it for this join
	}{
		"the gated door":                      {at(gated, asItIs), true, true},
		"a preview in place of the challenge": {at(gated, previewAt(1)), false, false},
		"a preview in place of the final":     {at(gated, previewAt(2)), false, false},
		"a preview in place of the question":  {at(gated, previewAt(0)), true, false},
		"a door open to any key":              {at(open, asItIs), true, false},
		"a final that signs nothing": {at(gated, func(n int, m *link.Message) {
			if n == 2 {
				rewrite(m, func(ask *AuthResponse) { ask.Scram = json.RawMessage("{}") })
			}
		}), false, false},
		"one that names a key too, then a preview": {at(gated, func(n int, m *link.Message) {
			if previewAt(1)(n, m); n == 0 {
				rewrite(m, func(ask *AuthResponse) { ask.Methods = append(ask.Methods, MethodKey) })
			}
		}), true, false},
	} {
		for _, dial := range []struct{ given, passed, joins bool }{{false, false, tt.others}, {true, false, tt.joined}, {true, true, tt.joined}} {
			cfg := DebugConfig(link.RolePeer, "")
			cfg.Dial, cfg.Passphrase, cfg.PassphraseForJoin = tt.dial, gatePhrase, dial.given
			if dial.passed {
				cfg.Kept = func(_, session string) ([]Key, []*Signed) {
					if session != doorsKey.ID() {
						return nil, nil
					}
					return []Key{kept}, []*Signed{pass}
				}
			}
			pending, _, err := PreviewSession("holder:0", cfg)
			if dial.joins && err != nil || !dial.joins && !errors.Is(err, &Refusal{Code: RefusalCredential}) {
				t.Errorf("%s, a dial %+v: %v; want it joined %t", name, dial, err, dial.joins)
			}
			if err == nil && dial.passed && dial.joins {
				seat, err := pending.Seat()
				if e, _ := seat.Entry(seat.Assigned); err != nil || e.Key != kept.ID() || pending.Shown() != nil {
					t.Errorf("%s gave the place under %q, %v, a pass shown %t; want the kept one, by the phrase", name, e.Key, err, pending.Shown() != nil)
				}
			}
			if err == nil {
				_ = pending.Close()
			}
		}
	}
}

// unbinding is what a stranger did to how a dial and its door bind: to the leaf the door
// named, and to the dial's claim. stops says the dial read another leaf than it was shown.
type unbinding struct {
	ask   func(*AuthResponse)
	ans   func(*AuthRequest)
	stops bool
}

// unbindings is what a stranger between a dial and a door ending its own TLS may do to
// how the two bind, relaying their frames under own, its leaf.
func unbindings(own *tls.Config) map[string]unbinding {
	unbind := func(ask *AuthResponse) { ask.Leaves = nil }
	rename := func(ask *AuthResponse) { ask.Leaves = [][]byte{LeafBinding(own)} }
	claim := func(bound string) func(*AuthRequest) { return func(ans *AuthRequest) { ans.Bound = bound } }
	return map[string]unbinding{
		"as they are":                                 {stops: true},
		"its own leaf named":                          {ask: rename},
		"its own leaf named, the claim stripped":      {ask: rename, ans: claim("")},
		"the door's leaf dropped":                     {ask: unbind},
		"the door's leaf dropped, the claim stripped": {ask: unbind, ans: claim("")},
		"the door's leaf dropped, the claim flipped":  {ask: unbind, ans: claim(BoundLeaf)},
	}
}

// unbound reports a dial a stranger was between refused as it has to be: by the door once
// it answered, or, reading another leaf than it was shown, by itself and before that,
// saying where to join.
func unbound(err error, answered, stops bool) bool {
	return errors.Is(err, &Refusal{Code: RefusalCredential}) && answered != stops &&
		strings.Contains(err.Error(), "join by the link you were given") == stops
}

const gatePhrase = "open sesame now"

// gatedDoors is tlsDoors behind gatePhrase.
func gatedDoors(t *testing.T) (serve func(net.Conn), served *tls.Config, ws string) {
	t.Helper()
	gate, err := NewPassphraseDoor(gatePhrase)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gate.Close)
	return tlsDoors(t, gate)
}

// doorsKey is the authority of the session tlsDoors serves.
var doorsKey = fixedKey(6)

// passOf checks a pass as a door of authority's session does.
func passOf(authority Key) func(*Signed, []string) (*PassBody, error) {
	return func(shown *Signed, _ []string) (*PassBody, error) {
		body, err := VerifyPass(shown, func(AuthorityTerm) []byte { return authority.Public() }, time.Now())
		if err != nil {
			return nil, &Refusal{Code: RefusalCredential, Reason: err.Error()}
		}
		return &body, nil
	}
}

// tlsDoors is one session at two doors, gate's or, for nil, open to any key, which seats a
// dial in the place its last key holds: a handshake for streams that end TLS under served,
// the leaf it binds to, and a wss:// door serving it.
func tlsDoors(t *testing.T, gate *PassphraseDoor) (serve func(net.Conn), served *tls.Config, ws string) {
	t.Helper()
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	offer := testOffer()
	preview := offer
	preview.Assigned = 0
	hostCfg := DebugConfig(link.RoleHost, "wss://127.0.0.1:0")
	hostCfg.TLS, hostCfg.ParticipantID = served, offer.Host
	hostCfg.AcceptSession = HostAcceptor(Coordinator{
		Preview: func(Admission) (SessionOffer, error) { return preview, nil },
		Assign: func(a Admission) (SessionOffer, error) {
			seat, keys := offer, a.Keys()
			seat.Roster = slices.Clone(offer.Roster)
			seat.Roster[1].Key = keys[len(keys)-1]
			return seat, nil
		},
		Authority:  doorsKey.ID,
		Pass:       passOf(doorsKey),
		Passphrase: func() *PassphraseDoor { return gate },
		Binding:    LeafBinding(served),
	}, 5*time.Second)
	host := link.NewSocketPort(&hostCfg.Config)
	t.Cleanup(func() { _ = host.Close() })
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	return servedBy(host, hostCfg.AcceptSession), served, host.Addr().String() + "/"
}

// dialPhrase joins addr showing a phrase, its stream wrapped by over where given.
func dialPhrase(addr string, over func(net.Conn) net.Conn) func(phrase string) error {
	return func(phrase string) error {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.Passphrase = phrase
		if over != nil {
			cfg.Dial = func() (net.Conn, error) {
				conn, err := link.Dial(addr, &DebugConfig(link.RolePeer, "").Config)
				if err != nil {
					return nil, err
				}
				return over(conn), nil
			}
		}
		pending, _, err := DialSession(addr, cfg)
		if err == nil {
			_ = pending.Close()
		}
		return err
	}
}

// hideTLS is a stream that shows no TLS beneath it: a page's socket, which reads no
// leaf, or a front door's splice to a door that ends none.
func hideTLS(conn net.Conn) net.Conn { return struct{ net.Conn }{conn} }

// middleOf is a stranger between a dial and the door at at: it ends the dial's TLS under
// its own leaf, dials the door, and relays each frame, the door's question and the dial's
// answer to it rewritten by ask and ans where given, ans told the question as the door
// asked it. It returns its address.
func middleOf(t *testing.T, at string, own *tls.Config, ask func(*AuthResponse), ans func(AuthResponse, *AuthRequest)) string {
	t.Helper()
	rewrite := func(m *link.Message, asked *atomic.Pointer[AuthResponse]) {
		switch m.Type {
		case MsgAuthResponse:
			var q AuthResponse
			if json.Unmarshal(m.Payload, &q) == nil && q.Nonce != "" {
				door := q
				asked.Store(&door)
				if ask != nil {
					ask(&q)
					m.Payload, _ = json.Marshal(q)
				}
			}
		case MsgAuthRequest:
			var a AuthRequest
			if ans != nil && json.Unmarshal(m.Payload, &a) == nil && len(a.Keys) != 0 {
				ans(*asked.Load(), &a)
				m.Payload, _ = json.Marshal(a)
			}
		}
	}
	relay := func(dst, src net.Conn, asked *atomic.Pointer[AuthResponse]) {
		defer dst.Close()
		for {
			m, err := link.Decode(src)
			if err != nil {
				return
			}
			rewrite(m, asked)
			if m.Encode(dst) != nil {
				return
			}
		}
	}
	serve := func(conn net.Conn) {
		defer conn.Close()
		up, err := link.Dial(at, &DebugConfig(link.RolePeer, "").Config)
		if err != nil {
			return
		}
		var asked atomic.Pointer[AuthResponse]
		go relay(up, conn, &asked)
		relay(conn, up, &asked)
	}
	if strings.HasPrefix(at, "wss://") {
		cfg := DebugConfig(link.RoleHost, "")
		cfg.TLS = own
		ln, err := link.Listen("wss://127.0.0.1:0", &cfg.Config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go serve(conn)
			}
		}()
		return ln.Addr().String() + "/"
	}
	return "vifs://" + tlsListen(t, own, serve)
}

// TestAnOrderIsItsSessionsOnceUnderTheRoutersKey: a session takes a router's order
// signed with the key its tickets are, for itself, within a ticket's life and once;
// another key's, another session's, one past its window or ahead of it, a spent one
// and a ticket shown in its place are each refused.
func TestAnOrderIsItsSessionsOnceUnderTheRoutersKey(t *testing.T) {
	t.Parallel()
	router, now := NewKey(), time.Now()
	gate := &TicketGate{Keys: [][]byte{router.Public()}, Session: "abcdabcdabcdabcd"}
	orderAt := func(key Key, session string, at time.Time) *Signed {
		signed, err := SignOrder(key, OrderBody{Session: session, Say: "This server closes in 5 minutes"}, at)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	order := func(key Key, session string) *Signed { return orderAt(key, session, now) }
	good := order(router, gate.Session)
	if body, err := gate.Order(good); err != nil || body.Say != "This server closes in 5 minutes" {
		t.Fatalf("the router's order was answered %+v, %v", body, err)
	}
	ticket, err := SignTicket(router, TicketBody{Session: gate.Session, Kind: AdmitPlay, Subject: "addr:10.0.0.1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	stale, early := parameter.TicketLifetime+parameter.AuthClockLeeway+time.Minute, parameter.AuthClockLeeway+time.Minute
	for why, shown := range map[string]*Signed{"spent": good, "under another key": order(NewKey(), gate.Session),
		"another session's": order(router, "0123012301230123"), "a ticket": ticket,
		"past its window": orderAt(router, gate.Session, now.Add(-stale)), "from the future": orderAt(router, gate.Session, now.Add(early))} {
		if body, err := gate.Order(shown); err == nil {
			t.Fatalf("an order %s was taken: %+v", why, body)
		}
	}
}

// TestAFarEndsWordsAreOnePrintableLine: a host's refusal of a join, whether this build
// knows its kind or not, and what a mismatch quotes of the other build are each what
// prints of them, within link.PlainLineMax, as is a refusal this end writes. One of which
// nothing prints is a refusal still.
func TestAFarEndsWordsAreOnePrintableLine(t *testing.T) {
	const said, want = "No\x1b[2J room\r\n\u202e today", "No[2J room today"
	long := said + strings.Repeat("x", 2*link.PlainLineMax)
	ours := PeerIdentity{Protocol: ProtocolVersion, Simulation: "ours", ScenarioDigest: "ours"}
	other, elsewhere := ours, ours
	other.Build, other.Simulation, elsewhere.ScenarioDigest = long, long, long
	const nonce = "a-fixed-challenge"
	watch := WatchAcceptor(Coordinator{
		Nonce: func() (string, error) { return nonce, nil },
		Watch: func(Admission) (SessionOffer, error) { return testOffer(), nil },
		Feed:  func(net.Conn, Admission) error { return nil },
	}, time.Second)
	watcher := frames(MsgSessionWatch, []byte{}, MsgAuthRequest, AuthRequest{Keys: []Proof{NewKey().Prove(nonce, exchangeBinding("", nil))}},
		MsgJoinReply, sessionReply{refusalField: refusalField{Error: long}})
	for what, err := range map[string]error{
		"a watcher that leaves":        watch(&scripted{in: bytes.NewReader(watcher)}),
		"a host's refusal":             refusalField{Code: RefusalFull, Error: long}.Refused(),
		"one of a kind not known here": refusalField{Error: long}.Refused(),
		"another build":                ours.VerifyBuild(other),
		"another session":              ours.Verify(elsewhere),
	} {
		if err == nil {
			t.Fatalf("%s is no error", what)
		}
		line, quotes := err.Error(), strings.Count(err.Error(), want)
		if quotes == 0 || link.PlainLine(line, len(line)) != line || len(line) > (quotes+1)*link.PlainLineMax {
			t.Errorf("%s reads %d bytes, %.200q; want what prints of it within %d", what, len(line), line, link.PlainLineMax)
		}
	}
	number := []byte(`{"host":` + strings.Repeat("7", 2*link.PlainLineMax) + `}`)
	dial := func(script []byte) (*PendingJoin, error) {
		cfg := DefaultConfig()
		cfg.Dial = func() (net.Conn, error) { return &scripted{in: bytes.NewReader(script)}, nil }
		p, _, err := PreviewSession("holder:0", cfg)
		return p, err
	}
	previewed := testOffer()
	previewed.Assigned = 0
	_, previews := dial(frames(MsgJoinPreview, number))
	seated, err := dial(frames(MsgJoinPreview, previewed, MsgJoinOffer, number))
	if err != nil {
		t.Fatal(err)
	}
	_, offers := seated.Seat()
	for what, err := range map[string]error{
		"a host whose preview this build misreads": previews,
		"a host whose offer this build misreads":   offers,
	} {
		if err == nil || link.PlainLine(err.Error(), link.PlainLineMax) != err.Error() {
			t.Errorf("%s fails as %q", what, err)
		}
	}
	for _, code := range []RefusalCode{0, RefusalFull} {
		if err := (refusalField{Code: code, Error: "\x1b\x07"}).Refused(); err == nil || !strings.HasPrefix(err.Error(), "no reason given") {
			t.Errorf("a refusal of kind %d of which nothing prints reads %v, want one with no reason given", code, err)
		}
	}
	for cause, wrote := range map[error]string{errors.New(long): link.PlainLine(long, link.PlainLineMax),
		&Refusal{Code: RefusalFull, Reason: long}: link.PlainLine(long, link.PlainLineMax), errors.New("\x1b"): "no reason given"} {
		var f refusalField
		if f.Refuse(cause); f.Error != wrote {
			t.Errorf("a refusal is written as %d bytes, %.200q; want %.200q", len(f.Error), f.Error, wrote)
		}
	}
}
