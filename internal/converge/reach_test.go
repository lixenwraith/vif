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
// address, is longer than a line, or names the machine or the link of whoever dials it
// is none, but from a joiner on that machine or link: everyone is sent it, and shown it.
func TestADeclaredAddressIsCompletedFromTheConnection(t *testing.T) {
	t.Parallel()
	const afar, onLink, here = "203.0.113.9:51000", "[fe80::9%eth0]:51000", "127.0.0.1:51000"
	for _, c := range []struct{ declared, remote, want string }{
		{":7777", afar, "203.0.113.9:7777"},
		{"0.0.0.0:7777", afar, "203.0.113.9:7777"},
		{"[::%eth0]:7777", afar, "203.0.113.9:7777"},
		{"[::ffff:0.0.0.0]:7777", afar, "203.0.113.9:7777"},
		{"10.0.0.4:7777", afar, "10.0.0.4:7777"},
		{"10.0.0.4:65535", "", "10.0.0.4:65535"},
		{"player.example:7777", afar, "player.example:7777"},
		{":7777", here, "127.0.0.1:7777"},
		{"[::1]:7777", here, "[::1]:7777"},
		{"localhost:7777", here, "localhost:7777"},
		{":7777", onLink, "[fe80::9%eth0]:7777"},
		{"169.254.7.7:7777", onLink, "169.254.7.7:7777"},

		{"nonsense", afar, ""},
		{":7777", "", ""},
		{"a host\x07:7777", afar, ""},
		{":7777", "no host, a relay's word:51000", ""},
		{":7777", "[::]:51000", ""},
		{"10.0.0.4:" + strings.Repeat("0", link.PlainLineMax) + "7777", afar, ""},
		{":0", afar, ""},
		{"10.0.0.4:http", afar, ""},
		{"10.0.0.4:65536", afar, ""},
		{"127.0.0.1:7777", afar, ""},
		{"127.0.0.1:7777", onLink, ""},
		{"127.0.0.1:7777", "", ""},
		{"[::ffff:127.0.0.1]:7777", afar, ""},
		{"[::1%lo]:7777", afar, ""},
		{"LocalHost.:7777", afar, ""},
		{"169.254.7.7:7777", afar, ""},
		{"169.254.7.7:7777", here, ""},
		{"[fe80::7%eth0]:7777", afar, ""},
		{"224.0.0.9:7777", afar, ""},
		{"[ff02::9%eth0]:7777", onLink, ""},
		{":7777", "224.0.0.9:51000", ""},
	} {
		if got, ok := resolveDeclared(c.declared, c.remote); got != c.want || ok != (c.want != "") {
			t.Errorf("%.40q declared over a stream from %q is (%.40q, %t), want %q", c.declared, c.remote, got, ok, c.want)
		}
	}
}

// TestADoorIsNotedAsTheLinkItIs: a relay's door joins the chain as the port it bound,
// held to a declared address's rule, or as the link a router gave it, which names a
// session, at a host the others reach and a port a dial takes. What is no link, a site or
// longer than a line joins as nothing. A relay another host admitted is where the door it
// has already says.
func TestADoorIsNotedAsTheLinkItIs(t *testing.T) {
	t.Parallel()
	const name, afar, here = "/0123456789abcdef", "203.0.113.9:51000", "127.0.0.1:51000"
	host := session(t, 2, [][2]int{{1, 2}})[0]
	for _, tt := range []struct{ door, remote, want string }{
		{"https://site.example" + name, afar, ""},
		{"vifs://router.example:7777/\x1b[2J", afar, ""},
		{"vifs://router.example:7777/" + strings.Repeat("n", link.PlainLineMax), afar, ""},
		{"no link", afar, ""},
		{"127.0.0.1:7001", afar, ""},
		{"10.0.0.4:http", afar, ""},
		{"vif://10.0.0.4:7001", afar, ""},
		{"vif://127.0.0.1:7777" + name, afar, ""},
		{"vif://[::%eth0]:7777" + name, afar, ""},
		{"vifs://router.example:0" + name, afar, ""},
		{"vifs://router.example:65536" + name, afar, ""},
		{"vifs://router.example:7777" + name, afar, "vifs://router.example:7777" + name},
		{"wss://router.example" + name, afar, "wss://router.example" + name},
		{":7001", afar, "203.0.113.9:7001"},
		{"vif://127.0.0.1:7777" + name, here, "vif://127.0.0.1:7777" + name},
	} {
		host.u.ForgetReachable(2)
		host.r.NoteDeclared(2, network.JoinerReport{Remote: tt.remote})
		host.r.NoteDoor(2, tt.door)
		if got, _ := host.u.Chain().Door(2); got != tt.want {
			t.Errorf("a relay's door sent as %.60q is noted as %.60q, want %q", tt.door, got, tt.want)
		}
	}
	host.r.Forget(2)
	for _, tt := range []struct{ had, door, want string }{
		{"vif://127.0.0.1:7777/before", "vif://127.0.0.1:7777" + name, "vif://127.0.0.1:7777" + name},
		{"vif://[fe80::9%eth0]:7777/before", "vif://[fe80::7%eth0]:7777" + name, "vif://[fe80::7%eth0]:7777" + name},
		{"203.0.113.9:7001", "vif://127.0.0.1:7777" + name, "203.0.113.9:7001"},
		{"", "vif://127.0.0.1:7777" + name, ""},
	} {
		host.u.ForgetReachable(2)
		host.u.noteDoor(2, tt.had)
		host.r.NoteDoor(2, tt.door)
		if got, _ := host.u.Chain().Door(2); got != tt.want {
			t.Errorf("the door %q of a relay another host admitted, sent as %q since, is noted as %q, want %q", tt.had, tt.door, got, tt.want)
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
