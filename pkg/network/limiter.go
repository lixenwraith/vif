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

// site is the IPv6 /48 a /64's key lies in, which hands its holder 65,536 of them;
// invalid for any other key.
func (k BudgetKey) site() netip.Prefix {
	if k.name != "" || !k.net.IsValid() || !k.net.Addr().Is6() || k.net.Bits() != 64 {
		return netip.Prefix{}
	}
	return netip.PrefixFrom(k.net.Addr(), 48).Masked()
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

// siteShare is the part of a table one IPv6 /48 may fill with rows of its own; the
// /64s past it share one row, the /48's.
const siteShare = 16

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
	sites map[netip.Prefix]int // rows of its own each IPv6 /48 holds
}

type limitRow struct {
	key    BudgetKey
	opened time.Duration // on the limiter's clock
	count  int
	own    bool // a /64's row, counted in its /48's share
}

// NewLimiter admits burst a window per key in a table of rows keys. With evict a
// full table gives its oldest row to a new key; without, it refuses the new key.
func NewLimiter(window time.Duration, burst, rows int, evict bool) *Limiter {
	start := time.Now()
	return &Limiter{window: window, burst: burst, rows: max(rows, 1), evict: evict,
		clock: func() time.Duration { return time.Since(start) },
		at:    make(map[BudgetKey]uint64), sites: make(map[netip.Prefix]int)}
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
	row := l.find(k)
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
	if row := l.find(k); row != nil && row.count > 0 {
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
	if row := l.find(k); row != nil && row.count >= l.burst {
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
	if row.own {
		if site := row.key.site(); l.sites[site] <= 1 {
			delete(l.sites, site)
		} else {
			l.sites[site]--
		}
	}
	*row = limitRow{}
	l.head = (l.head + 1) % len(l.ring)
	l.first++
	l.n--
}

// find is k's row: its own, or its /48's once the /48 holds its share of the
// table, which is where its admissions are then charged. Caller holds mu.
func (l *Limiter) find(k BudgetKey) *limitRow {
	if at, ok := l.at[k]; ok {
		return &l.ring[(l.head+int(at-l.first))%len(l.ring)]
	}
	if site := k.site(); site.IsValid() && l.sites[site] >= l.share() {
		if at, ok := l.at[BudgetKey{net: site}]; ok {
			return &l.ring[(l.head+int(at-l.first))%len(l.ring)]
		}
	}
	return nil
}

func (l *Limiter) share() int { return max(l.rows/siteShare, 1) }

// open begins a row for k, or for its /48 where that holds its share, making room
// as the table's policy has it. Caller holds mu and found no row.
func (l *Limiter) open(k BudgetKey, now time.Duration) (*limitRow, error) {
	site := k.site()
	own := site.IsValid()
	if own && l.sites[site] >= l.share() {
		k, own = BudgetKey{net: site}, false
	}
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
	l.ring[i] = limitRow{key: k, opened: now, own: own}
	l.at[k] = l.first + uint64(l.n)
	l.n++
	if own {
		l.sites[site]++
	}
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
