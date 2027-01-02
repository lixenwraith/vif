package main

import (
	"context"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	network "github.com/lixenwraith/vif/pkg/network/session"
)

const (
	// carryDefault is the ceiling where the node tells nothing of its memory and
	// -carry names none.
	carryDefault = 128 << 20
	// filesKept are the descriptors the router keeps for itself: its listeners, the
	// API server, the pods' probes and its own log.
	filesKept = 256
	// keysPerPlayer sizes each budget's table by the players the ceiling carries,
	// with room for those refused beside them, and keysMin is its least.
	keysPerPlayer, keysMin = 8, 4096
	// doorCost is what a door's control connection is charged of the ceiling, as
	// read (doc/kubernetes-fleet.md §6) and rounded up as carryKinds are.
	doorCost = 16 << 10
	// waitingPlayers is how many players the ceiling carries for each place in the
	// waiting room, waitingMin its least and an eighth of the descriptors its most.
	waitingPlayers, waitingMin = 8, 64
	// resourcePeriod is how often the node is read again: its pods' memory and an
	// operator's limits change under the router.
	resourcePeriod = 5 * time.Second
	// saidEvery is how many readings pass before a change of what bounds the ceiling
	// is recorded again: two bounds close together trade places as memory moves.
	saidEvery = 12
)

// node is what the machine gives the router as it reads now; a zero field says
// nothing: no limit set, or a system this build does not read.
type node struct {
	limit     int64 // the tightest memory limit over the router's cgroup
	used      int64 // what that cgroup holds of it
	self      int64 // the process's own resident memory
	total     int64 // the machine's memory
	available int64 // what the machine could still give without swapping
	runtime   int64 // GOMEMLIMIT as the environment set it
	files     int64 // descriptors the process may hold open
}

// limits is what the router gives its parts of a node: the ceiling's bytes and
// descriptors, the doors published, the keys each budget tracks and the connections
// waiting to speak at once, what the runtime collects toward where its environment
// set none, and what set carry.
type limits struct {
	carry, files         int64
	doors, keys, waiting int
	runtime              int64
	by                   string
}

// derive is what n gives the router's parts under what its flags cap: capCarry in
// bytes, 0 for none, and capDoors, negative for none. carried is what the ceiling
// holds now, to which nothing is added while the node is short of memory.
func derive(n node, capCarry int64, capDoors int, carried int64) limits {
	l := limits{carry: carryDefault, by: "default"}
	// What the runtime may hold: as its environment set it, else four fifths of the
	// cgroup's limit, the kernel's socket memory taking the rest. The router plans on
	// the least of that and half of what the machine could give it, the pods yet to
	// start keeping the other half; the ceiling carries two thirds of the plan, the
	// feeds it copies in them, the router's tables and collector the rest.
	var budget int64
	switch {
	case n.runtime > 0:
		budget, l.by = n.runtime, "GOMEMLIMIT"
	case n.limit > 0:
		budget, l.by = n.limit/5*4, "memory limit"
		l.runtime = budget
	}
	if machine := (n.self + n.available) / 2; n.available > 0 && (budget == 0 || machine < budget) {
		budget, l.by = machine, "available memory"
	}
	if budget > 0 {
		l.carry = budget / 3 * 2
	}
	if capCarry > 0 && (budget == 0 || capCarry < l.carry) {
		l.carry, l.by = capCarry, "-carry"
	}
	guest := carryKinds[carryPlayer].frontDoor + carryKinds[carryPlayer].door
	l.doors = int(min(l.carry/(guest+doorCost), math.MaxInt32))
	if capDoors >= 0 {
		l.doors = min(l.doors, capDoors)
	}
	l.keys = max(keysMin, int(min(l.carry/carryKinds[carryPlayer].frontDoor, math.MaxInt32/keysPerPlayer))*keysPerPlayer)
	players := int(min(l.carry/carryKinds[carryPlayer].frontDoor, math.MaxInt32))
	l.waiting = max(waitingMin, players/waitingPlayers)
	if n.files > 0 {
		l.waiting = int(min(int64(l.waiting), max(n.files/8, 1)))
		l.files = max(n.files-filesKept-int64(l.waiting), 1)
	}
	// Short of an eighth of its limit free, or of a sixteenth of the machine, the
	// router carries nothing new: what it holds, and what the nearer margin leaves.
	room, read := int64(math.MaxInt64), false
	if n.limit > 0 {
		room, read = n.limit-n.used-n.limit/8, true
	}
	if n.available > 0 && n.total > 0 {
		room, read = min(room, n.available-n.total/16), true
	}
	if bound := carried + max(room, 0); read && bound < l.carry {
		l.carry, l.by = bound, "memory pressure"
	}
	return l
}

// resources keeps the router's parts to what its node gives, read as the router
// starts and every resourcePeriod after (follow).
type resources struct {
	read     func() node
	runtime  int64 // GOMEMLIMIT as the environment set it, read before any is set here
	capCarry int64
	capDoors int
	whole    *ceiling
	budgets  []*network.AdmissionLimiter
	tunnels  *network.TunnelHub
	room     *waiting
	log      *slog.Logger
	said     limits // as last recorded
	quiet    int    // readings since
	set      int64  // the runtime's limit as last set here
}

// newResources reads the runtime's limit as the environment left it: math.MaxInt64
// is none.
func newResources(capCarry int64, capDoors int, log *slog.Logger) *resources {
	r := &resources{read: readNode, capCarry: capCarry, capDoors: capDoors, log: log}
	if set := debug.SetMemoryLimit(-1); set < math.MaxInt64 {
		r.runtime = set
	}
	return r
}

// settle reads the node and gives each part its share; a change of an eighth of the
// ceiling is recorded, and one of what bounds it once in saidEvery readings.
func (r *resources) settle() limits {
	n := r.read()
	n.runtime = r.runtime
	l := derive(n, r.capCarry, r.capDoors, r.whole.used.Load())
	r.whole.bound(l.carry, l.files)
	for _, b := range r.budgets {
		b.Resize(l.keys)
	}
	if r.tunnels != nil {
		r.tunnels.SetMax(l.doors)
	}
	if r.room != nil {
		r.room.resize(l.waiting)
	}
	if l.runtime > 0 && l.runtime != r.set {
		debug.SetMemoryLimit(l.runtime)
		r.set = l.runtime
	}
	r.quiet++
	moved := l.carry - r.said.carry
	if moved > r.said.carry/8 || -moved > r.said.carry/8 || l.by != r.said.by && r.quiet >= saidEvery {
		r.log.Info("router limits", "carry_mib", l.carry>>20, "by", l.by, "doors", l.doors, "keys", l.keys,
			"waiting", l.waiting, "files", l.files, "memory_limit_mib", n.limit>>20, "available_mib", n.available>>20)
		r.said, r.quiet = l, 0
	}
	return l
}

// follow settles every resourcePeriod until ctx ends.
func (r *resources) follow(ctx context.Context) {
	tick := time.NewTicker(resourcePeriod)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			r.settle()
		case <-ctx.Done():
			return
		}
	}
}

// lines are a small file's lines, none where it cannot be read.
func lines(name string) []string {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// number is a file holding one count, 0 where it holds "max" or cannot be read.
func number(name string) int64 {
	data, err := os.ReadFile(name)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return n
}
