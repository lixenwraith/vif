package network

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

// stepped is a limiter of burst a minute on a clock the test steps.
func stepped(burst, rows int, evict bool) (*Limiter, *time.Duration) {
	now := new(time.Duration)
	l := NewLimiter(time.Minute, burst, rows, evict)
	l.clock = func() time.Duration { return *now }
	return l, now
}

func keyOf(host string, port int) BudgetKey {
	return AddrKey(&net.TCPAddr{IP: net.ParseIP(host), Port: port})
}

// TestALimiterSpendsABudgetPerKey: a key's burst runs out inside its window, its
// refusal says what is left of it, and another key's budget is its own.
func TestALimiterSpendsABudgetPerKey(t *testing.T) {
	l, now := stepped(3, 8, false)
	a, b := keyOf("10.0.0.1", 7777), keyOf("10.0.0.2", 7777)
	for i := range 3 {
		if err := l.Admit(a); err != nil {
			t.Fatalf("admission %d of the burst: %v", i+1, err)
		}
	}
	*now = 20 * time.Second
	var limited *Limited
	if err := l.Admit(a); !errors.As(err, &limited) || limited.Wait != 40*time.Second || l.Wait(a) != 40*time.Second {
		t.Fatalf("past the burst: %v, a wait of %v; want 40s of the window left", err, l.Wait(a))
	}
	if err := l.Admit(b); err != nil {
		t.Fatalf("a second key on the first's budget: %v", err)
	}
	if err := l.Admit(BudgetKey{}); err != nil || l.Admit(NameKey("")) != nil {
		t.Fatal("the zero key was charged")
	}
}

// TestAKeyIgnoresWhatADialerChangesFreely pins the key: the port, an IPv6 address's
// low half and an IPv4 address's mapped form cost a dialer nothing to change, so
// counting them would count nothing; a name is no address.
func TestAKeyIgnoresWhatADialerChangesFreely(t *testing.T) {
	for _, same := range [][2]BudgetKey{
		{keyOf("10.0.0.3", 40000), keyOf("10.0.0.3", 55555)},
		{keyOf("2001:db8:1:2::a", 1), keyOf("2001:db8:1:2:ffff::b", 2)},
		{keyOf("::ffff:10.0.0.3", 1), keyOf("10.0.0.3", 2)},
	} {
		if same[0] != same[1] {
			t.Errorf("%s and %s are two keys", same[0], same[1])
		}
	}
	if keyOf("2001:db8:1:2::a", 1) == keyOf("2001:db8:1:3::a", 1) || NameKey("10.0.0.3") == keyOf("10.0.0.3", 1) {
		t.Error("two /64s, or a name and an address, are one key")
	}
	if got := fmt.Sprint(keyOf("10.0.0.3", 1), " ", keyOf("2001:db8:1:2::a", 1), " ", NameKey("acct:7")); got != "10.0.0.3 2001:db8:1:2::/64 acct:7" {
		t.Errorf("the keys read %q", got)
	}
}

// TestABudgetRefillsWithItsWindow: a row lasts one window from its first admission,
// then the key begins again and the table holds nothing of it meanwhile.
func TestABudgetRefillsWithItsWindow(t *testing.T) {
	l, now := stepped(1, 8, false)
	k := keyOf("10.0.0.4", 7777)
	if l.Admit(k) != nil || l.Admit(k) == nil {
		t.Fatal("the budget is not one admission")
	}
	*now = time.Minute
	if n := l.Len(); n != 0 {
		t.Fatalf("%d rows outlived their window", n)
	}
	if err := l.Admit(k); err != nil {
		t.Fatalf("the window did not refill: %v", err)
	}
}

// TestARefundGivesAnAdmissionBack: one that started nothing costs its key nothing,
// under a burst of its own as under the limiter's.
func TestARefundGivesAnAdmissionBack(t *testing.T) {
	l, _ := stepped(1, 8, false)
	addr, acct := keyOf("198.51.100.7", 4000), NameKey("acct:7")
	if l.Admit(addr) != nil || l.AdmitBurst(acct, 2) != nil {
		t.Fatal("first admissions refused")
	}
	l.Refund(addr)
	if err := l.Admit(addr); err != nil {
		t.Fatalf("the address after its refund: %v", err)
	}
	if l.AdmitBurst(acct, 2) != nil || l.AdmitBurst(acct, 2) == nil {
		t.Fatal("the account's burst is not its own two")
	}
}

// TestAFullTableRefusesANewKeyOrEndsItsOldestRow: the table never tracks more than
// its rows. One that keeps them refuses the new key; one that evicts gives it the
// oldest row, whose key begins again.
func TestAFullTableRefusesANewKeyOrEndsItsOldestRow(t *testing.T) {
	for _, evict := range []bool{false, true} {
		l, now := stepped(1, 4, evict)
		for i := range 4 {
			*now += time.Second
			if err := l.Admit(keyOf(fmt.Sprintf("10.0.0.%d", i), 1)); err != nil {
				t.Fatal(err)
			}
		}
		err := l.Admit(keyOf("10.0.1.1", 1))
		var limited *Limited
		switch {
		case l.Len() != 4:
			t.Fatalf("evict %t: the table tracks %d keys, its bound is 4", evict, l.Len())
		case !evict && (!errors.As(err, &limited) || limited.Full != 4):
			t.Fatalf("a full table that keeps its rows answered %v", err)
		case evict && (err != nil || l.Admit(keyOf("10.0.0.0", 1)) != nil || l.Admit(keyOf("10.0.0.3", 1)) == nil):
			t.Fatalf("a full table that evicts: %v, and not its oldest row", err)
		}
	}
}

// TestAnIPv6SiteSharesOneRowPastItsShareOfTheTable: a /48 hands its holder 65,536
// /64s, so past a sixteenth of the table they are charged to the /48's one row and
// fill no more of it, while another site's and an IPv4 host's rows are their own.
func TestAnIPv6SiteSharesOneRowPastItsShareOfTheTable(t *testing.T) {
	l, _ := stepped(1, 32, true)
	for i := range 100 {
		_ = l.Admit(keyOf(fmt.Sprintf("2001:db8:1:%x::1", i), 1))
	}
	if n := l.Len(); n != 3 {
		t.Fatalf("one /48 fills %d rows of 32, want its share of 2 and its own 1", n)
	}
	if l.Wait(keyOf("2001:db8:1:ffff::1", 1)) == 0 {
		t.Error("a new /64 of the site has a budget the site's row has spent")
	}
	if l.Admit(keyOf("2001:db8:2::1", 1)) != nil || l.Admit(keyOf("192.0.2.1", 1)) != nil {
		t.Error("another site or an IPv4 host was charged to the first site")
	}
}

// TestIPv6HoldsHalfTheTableAtMost: from however many sites it dials, IPv6 fills half
// the table, one row of that half taking every key past it, a site's shared one too,
// and IPv4 hosts and names have the other half, whether the table keeps its rows or
// not and in one window as in the next.
func TestIPv6HoldsHalfTheTableAtMost(t *testing.T) {
	for _, evict := range []bool{false, true} {
		l, now := stepped(1, 32, evict)
		for ; *now < 2*time.Minute; *now += time.Minute {
			_ = l.Admit(keyOf("2001:db8:0:1::1", 1)) // with the next, its site's share
			for i := range 100 {
				_ = l.Admit(keyOf(fmt.Sprintf("2001:db8:%x::1", i), 1))
			}
			for _, late := range []string{"2001:db8:ffff::1", "2001:db8:0:2::1"} {
				if k := keyOf(late, 1); l.Wait(k) == 0 || l.Admit(k) == nil {
					t.Errorf("evict %t: %s, past IPv6's half, has a budget the shared row has spent", evict, k)
				}
			}
			if n := l.Len(); n != 16 {
				t.Fatalf("evict %t: IPv6 fills %d rows of 32, want half", evict, n)
			}
			for i := range 8 {
				if err := errors.Join(l.Admit(keyOf(fmt.Sprintf("192.0.2.%d", i), 1)), l.Admit(NameKey(fmt.Sprint("acct:", i)))); err != nil {
					t.Fatalf("evict %t: IPv6 left no room for host and account %d: %v", evict, i, err)
				}
			}
			if l.Len() != 32 || l.Admit(keyOf("2001:db8:0::1", 1)) == nil {
				t.Errorf("evict %t: the other half filled the table to %d rows of 32, or ended an IPv6 one", evict, l.Len())
			}
		}
	}
}

// TestAResizedTableEndsItsOldestRows: a table that evicts shrinks to its new bound
// at once, and one that keeps its rows refuses new keys until they end.
func TestAResizedTableEndsItsOldestRows(t *testing.T) {
	for _, evict := range []bool{false, true} {
		l, _ := stepped(1, 8, evict)
		for i := range 8 {
			_ = l.Admit(keyOf(fmt.Sprintf("10.0.0.%d", i), 1))
		}
		l.Resize(2)
		if want := map[bool]int{false: 8, true: 2}[evict]; l.Len() != want {
			t.Errorf("evict %t: %d rows after the bound fell to 2, want %d", evict, l.Len(), want)
		}
		if err := l.Admit(keyOf("10.0.1.1", 1)); (err == nil) != evict {
			t.Errorf("evict %t: a new key past the bound answered %v", evict, err)
		}
	}
}

// limiterModel is a Limiter's rule over keys named by what they lie in, "6:<site>:<net>"
// a /64, "6:<site>" its /48 and "6" all of IPv6: each key's first admission and count,
// and the keys in the order they began.
type limiterModel struct {
	rows   int
	evict  bool
	now    time.Duration
	opened map[string]time.Duration
	count  map[string]int
	order  []string
}

func (m *limiterModel) end() {
	delete(m.opened, m.order[0])
	delete(m.count, m.order[0])
	m.order = m.order[1:]
}

// charged is k where it has a row or every group it lies in has room for one, and the
// nearest group that has none by the same rule.
func (m *limiterModel) charged(k string) string {
	for len(m.order) > 0 && m.now-m.opened[m.order[0]] >= time.Minute {
		m.end()
	}
	for group := k; !slices.Contains(m.order, k) && strings.Contains(group, ":"); {
		group = group[:strings.LastIndex(group, ":")]
		within, share := 0, max(m.rows/16, 1)
		for _, row := range m.order {
			if strings.HasPrefix(row, group+":") {
				within++
			}
		}
		if group == "6" {
			share = m.rows/2 - 1
		}
		if within >= share {
			return m.charged(group)
		}
	}
	return k
}

// admit is the refusal k gets, nil for none.
func (m *limiterModel) admit(k string, burst int) *Limited {
	k = m.charged(k)
	if !slices.Contains(m.order, k) {
		for len(m.order) >= m.rows {
			if !m.evict {
				return &Limited{Full: len(m.order)}
			}
			m.end()
		}
		m.order, m.opened[k] = append(m.order, k), m.now
	}
	if m.count[k] >= burst {
		return &Limited{Wait: m.opened[k] + time.Minute - m.now}
	}
	m.count[k]++
	return nil
}

// TestALimiterAnswersAsItsRule: whatever admissions, refunds, waits, resizes and steps
// of the clock come, over IPv4 and IPv6 hosts and names, a table that keeps its rows
// and one that evicts answer as the rule does, written apart (limiterModel).
func TestALimiterAnswersAsItsRule(t *testing.T) {
	keys := map[string]BudgetKey{}
	for i := range 48 {
		keys[fmt.Sprintf("6:%d:%d", i%8, i)] = keyOf(fmt.Sprintf("2001:db8:%d:%d::1", i%8, i), i)
	}
	for i := range 12 {
		keys[fmt.Sprint("host", i)] = keyOf(fmt.Sprintf("192.0.2.%d", i), i)
		keys[fmt.Sprint("name", i)] = NameKey(fmt.Sprint("acct:", i))
	}
	names := slices.Sorted(maps.Keys(keys))
	for seed := range uint64(64) {
		r := rand.New(rand.NewPCG(seed, 0))
		pick := func() string { return names[r.IntN(len(names))] }
		burst, evict := 1+r.IntN(3), seed%2 == 0
		m := &limiterModel{rows: 1 + r.IntN(80), evict: evict, opened: map[string]time.Duration{}, count: map[string]int{}}
		l, now := stepped(burst, m.rows, evict)
		for step := range 2000 {
			switch op := r.IntN(20); {
			case op < 13:
				k, its := pick(), burst+op%2
				var got *Limited
				errors.As(l.AdmitBurst(keys[k], its), &got)
				if want := m.admit(k, its); (got == nil) != (want == nil) || got != nil && *got != *want {
					t.Fatalf("seed %d, step %d: an admission of %s is refused %+v, want %+v", seed, step, k, got, want)
				}
			case op < 16:
				k := pick()
				l.Refund(keys[k])
				if k = m.charged(k); m.count[k] > 0 {
					m.count[k]--
				}
			case op < 19:
				m.now += time.Duration(r.IntN(8)) * time.Second // so a step lands on a window's end
				*now = m.now
			default:
				m.rows = 1 + r.IntN(80)
				for l.Resize(m.rows); evict && len(m.order) > m.rows; {
					m.end()
				}
			}
			k, want := pick(), time.Duration(0)
			if at := m.charged(k); m.count[at] >= burst {
				want = m.opened[at] + time.Minute - m.now
			}
			if got := l.Wait(keys[k]); got != want || l.Len() != len(m.order) {
				t.Fatalf("seed %d, step %d: %s waits %s of %d rows, want %s of %d", seed, step, k, got, l.Len(), want, len(m.order))
			}
		}
	}
}
