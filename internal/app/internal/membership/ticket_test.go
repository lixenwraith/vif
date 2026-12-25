package membership

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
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
	passphrase := func(m *Membership) {
		m.sessionOffer.Gated, m.sessionOffer.Door = true, &network.DoorVerifier{Salt: make([]byte, 16), Time: parameter.DoorArgonTime,
			Memory: parameter.DoorArgonMemory, Threads: parameter.DoorArgonThreads, StoredKey: make([]byte, 32), ServerKey: make([]byte, 32)}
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
		{"a person with a pass", ticketed, newcomer, true, 0, true},
		{"a person taking its own place back", ticketed, away, false, 0, true},
		{"the relay's own bot", ticketed, newcomer, false, 2, true},
		{"a person at a passphrase session", passphrase, newcomer, false, 0, true},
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
