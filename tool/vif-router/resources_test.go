package main

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
)

const mib = 1 << 20

// TestTheNodesMemorySetsWhatTheCeilingCarries: the runtime's memory is what its
// environment set, else four fifths of the cgroup's limit, which it is then told to
// collect toward; the router plans on the least of that and half of what the machine
// could give, the ceiling carries two thirds of it, and with nothing told the default.
func TestTheNodesMemorySetsWhatTheCeilingCarries(t *testing.T) {
	for name, tc := range map[string]struct {
		node           node
		carry, runtime int64
		by             string
	}{
		"the environment's limit":       {node{runtime: 300 * mib, limit: 384 * mib, used: 20 * mib}, 200 * mib, 0, "GOMEMLIMIT"},
		"a cgroup's limit":              {node{limit: 1500 * mib, used: 20 * mib}, 800 * mib, 1200 * mib, "memory limit"},
		"the machine's memory":          {node{self: 100 * mib, available: 3500 * mib, total: 8000 * mib}, 1200 * mib, 0, "available memory"},
		"a limit the machine has":       {node{limit: 1500 * mib, self: 100 * mib, available: 6000 * mib, total: 8000 * mib}, 800 * mib, 1200 * mib, "memory limit"},
		"a limit past what it has free": {node{limit: 4000 * mib, self: 100 * mib, available: 2900 * mib, total: 8000 * mib}, 1000 * mib, 3200 * mib, "available memory"},
		"the environment's past it":     {node{runtime: 3000 * mib, self: 100 * mib, available: 2900 * mib, total: 8000 * mib}, 1000 * mib, 0, "available memory"},
		"nothing told":                  {node{}, carryDefault, 0, "default"},
	} {
		if got := derive(tc.node, 0, -1, 0); got.carry != tc.carry || got.runtime != tc.runtime || got.by != tc.by {
			t.Errorf("%s: carry %d MiB by %q, runtime %d MiB; want %d by %q, %d", name,
				got.carry/mib, got.by, got.runtime/mib, tc.carry/mib, tc.by, tc.runtime/mib)
		}
	}
}

// TestAFlagCapsWhatTheNodeGives: -carry and -tunnels lower what the node gives and
// never raise it, and where the node tells nothing -carry is the ceiling.
func TestAFlagCapsWhatTheNodeGives(t *testing.T) {
	n := node{limit: 1500 * mib}
	if got := derive(n, 128*mib, 16, 0); got.carry != 128*mib || got.doors != 16 || got.by != "-carry" {
		t.Errorf("caps under the node's: %+v", got)
	}
	if got, free := derive(n, 4000*mib, 1<<30, 0), derive(n, 0, -1, 0); got.carry != free.carry || got.doors != free.doors {
		t.Errorf("caps over the node's raised it: %+v, uncapped %+v", got, free)
	}
	if got := derive(node{}, 64*mib, -1, 0); got.carry != 64*mib {
		t.Errorf("-carry on a node that tells nothing: %+v", got)
	}
}

// TestShortOfItsMarginTheRouterCarriesNothingNew: with less than an eighth of its
// limit free, or a sixteenth of the machine, the ceiling is what it holds; above
// both, what it holds and what the nearer margin leaves.
func TestShortOfItsMarginTheRouterCarriesNothingNew(t *testing.T) {
	for name, tc := range map[string]struct {
		node    node
		carried int64
		carry   int64
	}{
		"a limit nearly full":     {node{limit: 1200 * mib, used: 1100 * mib}, 300 * mib, 300 * mib},
		"a limit filling":         {node{limit: 1200 * mib, used: 1000 * mib}, 300 * mib, 350 * mib},
		"a limit with room":       {node{limit: 1200 * mib, used: 100 * mib}, 50 * mib, 640 * mib},
		"a machine nearly full":   {node{self: 900 * mib, available: 400 * mib, total: 8000 * mib}, 300 * mib, 300 * mib},
		"a machine with room yet": {node{self: 900 * mib, available: 900 * mib, total: 8000 * mib}, 300 * mib, 600 * mib},
		"a limit with room on a machine filling": {
			node{limit: 4000 * mib, used: 500 * mib, self: 300 * mib, available: 520 * mib, total: 8000 * mib}, 250 * mib, 270 * mib},
		"a limit nearly full on a machine with room": {
			node{limit: 1200 * mib, used: 1100 * mib, self: 900 * mib, available: 5000 * mib, total: 8000 * mib}, 300 * mib, 300 * mib},
	} {
		if got := derive(tc.node, 0, -1, tc.carried); got.carry != tc.carry {
			t.Errorf("%s: carry %d MiB by %q, want %d", name, got.carry/mib, got.by, tc.carry/mib)
		}
	}
}

// TestDoorsKeysAndDescriptorsFollowTheNode: as many doors as could each carry a
// guest, eight keys a player the ceiling carries and 4,096 at least, a place to wait
// for every eight players, none moved by a passing shortage, and the process's
// descriptors less the router's own and the waiting room's.
func TestDoorsKeysAndDescriptorsFollowTheNode(t *testing.T) {
	player := carryKinds[carryPlayer].frontDoor
	got := derive(node{runtime: 1500 * mib, files: 524288}, 0, -1, 0)
	if want := int(1000 * mib / (player + carryKinds[carryPlayer].door + doorCost)); got.doors != want {
		t.Errorf("%d doors, want %d", got.doors, want)
	}
	waiting := int(1000*mib/player) / waitingPlayers
	if want := int(1000*mib/player) * keysPerPlayer; got.keys != want || got.waiting != waiting || got.files != 524288-filesKept-int64(waiting) {
		t.Errorf("%d keys, %d waiting and %d descriptors, want %d, %d and %d", got.keys, got.waiting, got.files,
			want, waiting, 524288-filesKept-waiting)
	}
	short := derive(node{limit: 1875 * mib, used: 1800 * mib}, 0, -1, 0)
	if short.carry != 0 || short.doors != got.doors || short.keys != got.keys || short.waiting != got.waiting {
		t.Errorf("a shortage moved the doors or the keys: %+v", short)
	}
	if small := derive(node{runtime: 16 * mib, files: 256}, 0, -1, 0); small.keys != keysMin || small.waiting != 32 || small.files != 1 {
		t.Errorf("a small node: %+v", small)
	}
}

// TestTheCeilingFollowsItsBoundAsItMoves: what it carries past a lowered bound
// stays, nothing new is taken until it is under again, and its descriptors bound it
// beside its bytes, a pod's player holding two.
func TestTheCeilingFollowsItsBoundAsItMoves(t *testing.T) {
	player := carryKinds[carryPlayer].frontDoor
	c := newCeiling(2*player, 0)
	first, err := c.take(carryPlayer, false, false)
	if err != nil {
		t.Fatal(err)
	}
	c.bound(player/2, 0)
	if _, err := c.take(carryPlayer, false, false); err == nil || c.used.Load() != player {
		t.Fatalf("under a bound lowered past what it carries: %v, %d bytes held", err, c.used.Load())
	}
	first()
	c.bound(8*player, 3)
	if _, err := c.take(carryPlayer, false, false); err != nil {
		t.Fatalf("a pod's player within three descriptors: %v", err)
	}
	if _, err := c.take(carryPlayer, false, false); err == nil {
		t.Fatal("a second pod's player took a fourth descriptor of three")
	}
	if release, err := c.take(carryPlayer, false, true); err != nil || c.room(carryPlayer) != 0 {
		t.Fatalf("a door's player on the third descriptor: %v, room for %d more", err, c.room(carryPlayer))
	} else if _, ok := c.charge(0, 1); ok {
		t.Fatal("a descriptor charged past the bound")
	} else if release(); c.open.Load() != 2 {
		t.Fatalf("%d descriptors held after one was given back", c.open.Load())
	}
}

// TestSettlingGivesEachPartItsShare: one reading of the node bounds the ceiling,
// the doors, the waiting room and every budget's table, and a later one moves them.
func TestSettlingGivesEachPartItsShare(t *testing.T) {
	read := node{limit: 1500 * mib, files: 1000}
	budget := network.NewAdmissionLimiterOf(time.Minute, 1) // which refuses past its table
	hub, room := network.NewTunnelHub(func(id string) string { return id }, 0, 0), newWaiting(1, 1)
	r := &resources{read: func() node { return read }, capDoors: -1, whole: newCeiling(carryDefault, 0), room: room,
		budgets: []*network.AdmissionLimiter{budget, nil}, tunnels: hub, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	l := r.settle()
	if r.whole.max.Load() != 800*mib || r.whole.files.Load() != 1000-filesKept-int64(l.waiting) || hub.Max() != l.doors ||
		l.doors == 0 || room.most != l.waiting {
		t.Fatalf("settled on %+v: the ceiling %d MiB, %d descriptors, %d doors", l, r.whole.max.Load()/mib, r.whole.files.Load(), hub.Max())
	}
	for i := range parameter.NetworkAdmitTracked + 1 {
		if err := budget.Admit(&net.TCPAddr{IP: net.IPv4(10, 0, byte(i>>8), byte(i)), Port: 1}); err != nil {
			t.Fatalf("the budget's table was not resized: host %d: %v", i+1, err)
		}
	}
	read.limit = 300 * mib
	if r.settle(); r.whole.max.Load() != 160*mib {
		t.Fatalf("the ceiling stayed at %d MiB under a lower limit", r.whole.max.Load()/mib)
	}
}

// TestTheLimitsAreRecordedAsTheCeilingMovesNotAsItsBoundsTrade: a ceiling moved by
// an eighth is recorded at once, and two bounds trading places over a steady one
// once in saidEvery readings.
func TestTheLimitsAreRecordedAsTheCeilingMovesNotAsItsBoundsTrade(t *testing.T) {
	var said bytes.Buffer
	read := node{limit: 4000 * mib, self: 100 * mib, available: 6300 * mib, total: 8000 * mib}
	r := &resources{read: func() node { return read }, capDoors: -1, whole: newCeiling(carryDefault, 0),
		log: slog.New(slog.NewTextHandler(&said, nil))}
	records := func() int { return bytes.Count(said.Bytes(), []byte("router limits")) }
	trade := func(readings int) {
		for range readings {
			// The limit's four fifths and half the machine's free memory, 2 MiB apart.
			read.available = 12598*mib - read.available
			r.settle()
		}
	}
	if r.settle(); records() != 1 {
		t.Fatalf("%d records of the first reading, want 1", records())
	}
	if trade(saidEvery - 1); records() != 1 {
		t.Fatalf("%d records as the bounds traded places within a minute, want 1", records())
	}
	if trade(2); records() != 2 {
		t.Fatalf("%d records once the minute was out, want 2", records())
	}
	read.available = 3000 * mib
	if r.settle(); records() != 3 {
		t.Fatalf("%d records after the ceiling fell by half, want 3", records())
	}
}
