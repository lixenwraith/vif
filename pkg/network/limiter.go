package network

import (
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"
)

// BudgetKey is what a Limiter counts under: an address's host, an IPv6 host's /64,
// or a name, an account's, which no address equals. The zero key is nobody's and is
// never charged.
type BudgetKey struct {
	net  netip.Prefix
	name string
}

// AddrKey keys addr by what its dialer cannot change for free: its host, an IPv6
// host's /64, the port and the low half dropped. No address, or an in-process one,
// is the zero key.
func AddrKey(addr net.Addr) BudgetKey {
	if addr == nil || InProcess(addr) {
		return BudgetKey{}
	}
	host := addr.String()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return BudgetKey{name: host}
	}
	if ip = ip.Unmap().WithZone(""); ip.Is6() {
		return BudgetKey{net: netip.PrefixFrom(ip, 64).Masked()}
	}
	return BudgetKey{net: netip.PrefixFrom(ip, ip.BitLen())}
}

// NameKey keys a name, an account's; an empty one is the zero key.
func NameKey(name string) BudgetKey { return BudgetKey{name: name} }

func (k BudgetKey) IsZero() bool { return k == BudgetKey{} }

// String is the key in words: the host, an IPv6 host's /64 as a prefix, or the name.
func (k BudgetKey) String() string {
	switch {
	case k.name != "" || !k.net.IsValid():
		return k.name
	case k.net.IsSingleIP():
		return k.net.Addr().String()
	}
	return k.net.String()
}

// group is the IPv6 prefix a row of k counts in: a /64's /48, which hands its holder
// 65,536 of them, and a /48's all of IPv6; invalid for any other key.
func (k BudgetKey) group() netip.Prefix {
	switch k.net.Bits() { // an IPv4 host has 32, a name none
	case 64:
		return netip.PrefixFrom(k.net.Addr(), 48).Masked()
	case 48:
		return netip.PrefixFrom(k.net.Addr(), 0).Masked()
	}
	return netip.Prefix{}
}

// Limited is a Limiter's refusal: Wait is how long until the key's window ends, or
// Full the keys a table that keeps its rows tracks, which takes no new one.
type Limited struct {
	Wait time.Duration
	Full int
}

func (e *Limited) Error() string {
	if e.Full > 0 {
		return fmt.Sprintf("%d keys are tracked at once", e.Full)
	}
	return fmt.Sprintf("the budget is spent for %s", e.Wait.Round(time.Second))
}

// siteShare is the part of a table one IPv6 /48 may fill with its /64s' rows, and
// ipv6Share that all of IPv6 may, its own row among them: a key that would open one
// past that is charged to the group's own, so IPv4 hosts and names have the other half.
const (
	siteShare = 16
	ipv6Share = 2
)

// Limiter admits each key burst times in a window of its own, in a table of at
// most rows keys. A row lasts one window from its first admission, so rows end in
// the order they began and nothing is swept: each call ends the oldest that are due.
type Limiter struct {
	mu     sync.Mutex
	window time.Duration
	burst  int
	rows   int
	// evict has a full table give its oldest row to a new key, which only shortens
	// that key's wait; without it a full table refuses the new key.
	evict bool
	clock func() time.Duration // since the limiter began; a test's to step

	at    map[BudgetKey]uint64 // each key's row, by number
	ring  []limitRow           // rows first..first+n-1, the oldest at head
	head  int
	n     int
	first uint64
	held  map[netip.Prefix]int // the rows that count in each group
}

type limitRow struct {
	key    BudgetKey
	opened time.Duration // on the limiter's clock
	count  int
}

// NewLimiter admits burst a window per key in a table of rows keys. With evict a
// full table gives its oldest row to a new key; without, it refuses the new key.
func NewLimiter(window time.Duration, burst, rows int, evict bool) *Limiter {
	start := time.Now()
	return &Limiter{window: window, burst: burst, rows: max(rows, 1), evict: evict,
		clock: func() time.Duration { return time.Since(start) },
		at:    make(map[BudgetKey]uint64), held: make(map[netip.Prefix]int)}
}

// Admit records one admission under k and reports whether it may proceed: nil, or
// a *Limited. The zero key, and a nil limiter, admit everything.
func (l *Limiter) Admit(k BudgetKey) error {
	if l == nil {
		return nil
	}
	return l.AdmitBurst(k, l.burst)
}

// AdmitBurst is Admit with a burst of k's own in the limiter's window.
func (l *Limiter) AdmitBurst(k BudgetKey, burst int) error {
	if l == nil || k.IsZero() {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	l.expire(now)
	k = l.charged(k)
	row := l.row(k)
	if row == nil {
		var err error
		if row, err = l.open(k, now); err != nil {
			return err
		}
	}
	if row.count >= burst {
		return &Limited{Wait: l.window - (now - row.opened)}
	}
	row.count++
	return nil
}

// Refund takes back one admission of k, for one that started nothing.
func (l *Limiter) Refund(k BudgetKey) {
	if l == nil || k.IsZero() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expire(l.clock())
	if row := l.row(l.charged(k)); row != nil && row.count > 0 {
		row.count--
	}
}

// Wait is how long until k may be admitted again at the limiter's burst, zero when
// it may now.
func (l *Limiter) Wait(k BudgetKey) time.Duration {
	if l == nil || k.IsZero() {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	l.expire(now)
	if row := l.row(l.charged(k)); row != nil && row.count >= l.burst {
		return l.window - (now - row.opened)
	}
	return 0
}

// Resize sets the most keys the table tracks, ending its oldest rows past the new
// bound where it evicts; a table that keeps its rows refuses new keys until they end.
func (l *Limiter) Resize(rows int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = max(rows, 1)
	for l.evict && l.n > l.rows {
		l.end()
	}
}

// Len is how many keys the table tracks now.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expire(l.clock())
	return l.n
}

// expire ends every row whose window has passed. Caller holds mu.
func (l *Limiter) expire(now time.Duration) {
	for l.n > 0 && now-l.ring[l.head].opened >= l.window {
		l.end()
	}
}

// end drops the oldest row. Caller holds mu.
func (l *Limiter) end() {
	row := &l.ring[l.head]
	delete(l.at, row.key)
	l.hold(row.key, -1)
	*row = limitRow{}
	l.head = (l.head + 1) % len(l.ring)
	l.first++
	l.n--
}

// charged is the key k's admissions count under: k where it has a row or may open
// one, else that of the nearest group it lies in of which the same is so. Caller
// holds mu.
func (l *Limiter) charged(k BudgetKey) BudgetKey {
	for at := k; ; {
		if _, ok := l.at[k]; ok {
			return k
		}
		group := at.group()
		if !group.IsValid() {
			return k
		}
		if at = (BudgetKey{net: group}); l.full(group) {
			k = at
		}
	}
}

// full reports a group that holds its share of the table.
func (l *Limiter) full(group netip.Prefix) bool {
	share := max(l.rows/siteShare, 1)
	if group.Bits() == 0 {
		share = l.rows/ipv6Share - 1 // and its own row
	}
	return l.held[group] >= share
}

// hold counts d more rows of k in every group it lies in.
func (l *Limiter) hold(k BudgetKey, d int) {
	for g := k.group(); g.IsValid(); g = (BudgetKey{net: g}).group() {
		if l.held[g] += d; l.held[g] == 0 {
			delete(l.held, g)
		}
	}
}

// row is k's own row, nil for none. Caller holds mu.
func (l *Limiter) row(k BudgetKey) *limitRow {
	at, ok := l.at[k]
	if !ok {
		return nil
	}
	return &l.ring[(l.head+int(at-l.first))%len(l.ring)]
}

// open begins a row for k, making room as the table's policy has it. Caller holds mu
// and found no row for it.
func (l *Limiter) open(k BudgetKey, now time.Duration) (*limitRow, error) {
	for l.n >= l.rows {
		if !l.evict {
			return nil, &Limited{Full: l.n}
		}
		l.end()
	}
	if l.n == len(l.ring) {
		l.grow()
	}
	i := (l.head + l.n) % len(l.ring)
	l.ring[i] = limitRow{key: k, opened: now}
	l.at[k] = l.first + uint64(l.n)
	l.n++
	l.hold(k, 1)
	return &l.ring[i], nil
}

// grow doubles the ring, up to the table's bound, its rows in order from the start.
func (l *Limiter) grow() {
	ring := make([]limitRow, min(max(2*len(l.ring), 16), l.rows))
	for i := range l.n {
		ring[i] = l.ring[(l.head+i)%len(l.ring)]
	}
	l.ring, l.head = ring, 0
}

// Tally holds a repeated record to one a key in each window: the first is written, and a
// window that held others back ends by telling how many. It keeps rows windows open at
// most, the last shared by every key past the others and by the zero key.
type Tally struct {
	window time.Duration
	rows   int

	mu   sync.Mutex
	held map[BudgetKey]int // by open window, the records held back in it
}

func NewTally(window time.Duration, rows int) *Tally {
	return &Tally{window: window, rows: rows, held: make(map[BudgetKey]int)}
}

// First reports whether this record opens k's window, and is its caller's to write. If
// others follow it there, more is told how many, once, as the window ends.
func (t *Tally) First(k BudgetKey, more func(n int)) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, open := t.held[k]; !open && len(t.held) >= t.rows-1 {
		k = BudgetKey{}
	}
	if _, open := t.held[k]; open {
		t.held[k]++
		return false
	}
	t.held[k] = 0
	time.AfterFunc(t.window, func() {
		t.mu.Lock()
		n := t.held[k]
		delete(t.held, k)
		t.mu.Unlock()
		if n > 0 {
			more(n)
		}
	})
	return true
}
