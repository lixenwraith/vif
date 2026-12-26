package converge

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// TestADeclaredAddressIsCompletedFromTheConnection is why a guest declares a port
// and not an address: it knows which port it bound and not which address the world
// reaches it at, and only the far end of an established stream knows both. What is no
// address, or is longer than a line, is none: everyone is sent it, and shown it.
func TestADeclaredAddressIsCompletedFromTheConnection(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		declared, remote, want string
		ok                     bool
	}{
		{":7777", "203.0.113.9:51000", "203.0.113.9:7777", true},
		{"0.0.0.0:7777", "203.0.113.9:51000", "203.0.113.9:7777", true},
		{"10.0.0.4:7777", "203.0.113.9:51000", "10.0.0.4:7777", true},
		{":0", "203.0.113.9:51000", "", false},
		{"nonsense", "203.0.113.9:51000", "", false},
		{":7777", "", "", false},
		{"a host\x07:7777", "203.0.113.9:51000", "", false},
		{":7777", "no host, a relay's word:51000", "", false},
		{"10.0.0.4:" + strings.Repeat("7", link.PlainLineMax), "203.0.113.9:51000", "", false},
	} {
		got, ok := resolveDeclared(c.declared, c.remote)
		if ok != c.ok || got != c.want {
			t.Errorf("resolveDeclared(%q, %q) = (%q, %t), want (%q, %t)",
				c.declared, c.remote, got, ok, c.want, c.ok)
		}
	}
}

// TestADoorIsNotedAsTheLinkItIs: a relay's door joins the chain as the port it bound or
// the link a router gave it, and as nothing where it is no link, a site or longer than
// a line.
func TestADoorIsNotedAsTheLinkItIs(t *testing.T) {
	t.Parallel()
	host := session(t, 2, [][2]int{{1, 2}})[0]
	host.r.NoteDeclared(2, network.JoinerReport{Remote: "203.0.113.9:51000"})
	const routed = "vifs://router.example:7777/0123456789abcdef"
	for _, tt := range []struct{ door, want string }{
		{"https://site.example", ""},
		{"vifs://router.example:7777/\x1b[2J", ""},
		{"vifs://router.example:7777/" + strings.Repeat("n", link.PlainLineMax), ""},
		{"no link", ""},
		{routed, routed},
		{":7001", "203.0.113.9:7001"},
	} {
		host.r.NoteDoor(2, tt.door)
		if got, _ := host.u.Chain().Door(2); got != tt.want {
			t.Errorf("a relay's door sent as %.40q is noted as %.40q, want %q", tt.door, got, tt.want)
		}
	}
}

// TestBindAdvertisedDeclaresWhatItBound covers the default and its fallback: the
// coordinator's own port, an OS-assigned one when that is taken, and the port
// actually bound in either case.
func TestBindAdvertisedDeclaresWhatItBound(t *testing.T) {
	t.Parallel()
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer held.Close()
	_, heldPort, _ := net.SplitHostPort(held.Addr().String())

	ln, declared := BindAdvertised(vlog.Default(), "", "127.0.0.1:"+heldPort)
	if ln == nil {
		t.Fatal("the default bind gave up instead of falling back")
	}
	defer ln.Close()
	_, boundPort, _ := net.SplitHostPort(ln.Addr().String())
	if declared != ":"+boundPort {
		t.Fatalf("declared %q, want the port it bound (:%s)", declared, boundPort)
	}
	if boundPort == heldPort {
		t.Fatal("the fallback bound the port that was already taken")
	}

	// A host address with no port is the failure case, and it is a leaf rather than
	// an error: the participant plays and declares nothing.
	if ln, declared := BindAdvertised(vlog.Default(), "", "not-an-address"); ln != nil || declared != "" {
		t.Fatalf("a host address with no port bound %v and declared %q", ln, declared)
	}

	// An explicit -listen is declared whole, because the operator named a host the
	// coordinator must not overwrite from the connection.
	pinned, pinnedDeclared := BindAdvertised(vlog.Default(), "127.0.0.1:0", "127.0.0.1:"+heldPort)
	if pinned == nil {
		t.Fatal("an explicit -listen did not bind")
	}
	defer pinned.Close()
	if pinnedDeclared != pinned.Addr().String() {
		t.Fatalf("declared %q for an explicit -listen, want %q", pinnedDeclared, pinned.Addr())
	}
}

// proving is a dialer's keys with the one it proves itself by, asked for once the
// acceptor welcomed its hello.
type proving struct {
	network.PeerKeys
	key func() network.Key
}

func (p proving) LocalKey() network.Key { return p.key() }

// peerDial runs from's peer-link dial of to, each end on its run's gate, and returns
// what the dialer and the acceptor made of it.
func peerDial(from, to *run, key func() network.Key) (dialed, accepted error) {
	var dialer, gate PeerLinkGate
	dialer.Bind(from.r)
	gate.Bind(to.r)
	near, far := net.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := network.PeerAcceptor(gate.Gate(network.PeerIdentity{}), time.Second)(far)
		_ = far.Close()
		done <- err
	}()
	dialed = network.PeerDialer(network.PeerIdentity{}, proving{&dialer, key}, time.Second)(near, dialer.Local(), gate.Local())
	_ = near.Close()
	return dialed, <-done
}

// TestAPeerLinkIsMarkedOnceItsDialerProvedItself: a dial that names a participant and
// shows nothing more, or another key than the roster's, leaves that participant to be
// dialed from here as before; the one that proved its key is marked linked.
func TestAPeerLinkIsMarkedOnceItsDialerProvedItself(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}})
	for _, c := range []struct {
		shows string
		key   network.Key
		want  bool
	}{
		{"nothing past its hello", network.Key{}, false},
		{"another key than the roster's", keyOf(9), false},
		{"the roster's key", keyOf(3), true},
	} {
		dialed, accepted := peerDial(runs[2], runs[1], func() network.Key { return c.key })
		if _, marked := runs[1].r.admitted[3]; marked != c.want || (dialed == nil) != c.want || (accepted == nil) != c.want {
			t.Errorf("participant 3 showing %s is marked linked: %t; the dialer returned %v, the acceptor %v", c.shows, marked, dialed, accepted)
		}
	}
}

// TestALinkCrossedAsItProvesItselfIsRefused: the lower identity's own dial may start
// between a hello it admitted and that dialer's proof, and its link is the one kept all
// the same: the dialer reads why, nobody is marked, and the acceptor returns the error
// its port reports to nobody. So it does where a link between the two stands by then.
func TestALinkCrossedAsItProvesItselfIsRefused(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}})
	low, high := runs[1], runs[2]
	dialed, accepted := peerDial(high, low, func() network.Key {
		low.r.mu.Lock()
		low.r.dialing[3] = true
		low.r.mu.Unlock()
		return high.world.key
	})
	if _, marked := low.r.admitted[3]; marked || !errors.Is(accepted, link.ErrLinkStands) || fmt.Sprint(dialed) != fmt.Sprint(accepted) {
		t.Fatalf("a link crossed by participant 2's own dial is marked: %t; the dialer returned %v, the acceptor %v", marked, dialed, accepted)
	}
	linked := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
	dialed, accepted = peerDial(linked[2], linked[1], func() network.Key { return keyOf(3) })
	if !errors.Is(accepted, link.ErrLinkStands) || fmt.Sprint(dialed) != fmt.Sprint(accepted) {
		t.Fatalf("a link beside one that stands: the dialer returned %v, the acceptor %v", dialed, accepted)
	}
}

// TestAPeerPortBudgetsAnAddress: a run's peer port lets one address dial a burst a
// window and refuses the next as past its budget; one bound to no run yet charges
// nobody, and admits nobody.
func TestAPeerPortBudgetsAnAddress(t *testing.T) {
	t.Parallel()
	var gate PeerLinkGate
	from := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 7777}
	if err := gate.Charge(from); err != nil || gate.Admit(1) == nil {
		t.Fatalf("a gate bound to no run charged an address (%v) or admitted its dial", err)
	}
	gate.Bind(session(t, 2, nil)[1].r)
	for i := range parameter.NetworkAdmitBurst {
		if err := gate.Charge(from); err != nil {
			t.Fatalf("dial %d of an address was refused: %v", i+1, err)
		}
	}
	if err := gate.Charge(from); !errors.Is(err, &network.Refusal{Code: network.RefusalBudget}) {
		t.Fatalf("a dial past an address's budget was answered %v", err)
	}
}
