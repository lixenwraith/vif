package membership

import (
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
)

// memoryPlaces is one user's places as its state directory keeps them, seen by one
// process of that user: process is another of the user's, and end lets every place a
// process holds go, as a process that ends does.
type memoryPlaces struct {
	user *placeUser
	held map[string]int
}

type placeUser struct {
	mu      sync.Mutex
	order   []string // the longest unwritten first
	docs    map[string][]byte
	holders map[string]*memoryPlaces
}

func newPlaces() *memoryPlaces {
	return &memoryPlaces{user: &placeUser{docs: map[string][]byte{}, holders: map[string]*memoryPlaces{}}, held: map[string]int{}}
}

func (m *memoryPlaces) process() *memoryPlaces {
	return &memoryPlaces{user: m.user, held: map[string]int{}}
}

func (m *memoryPlaces) end() {
	m.user.mu.Lock()
	defer m.user.mu.Unlock()
	for name := range m.held {
		delete(m.user.holders, name)
	}
	clear(m.held)
}

func (m *memoryPlaces) Names() ([]string, error) {
	m.user.mu.Lock()
	defer m.user.mu.Unlock()
	return slices.Clone(m.user.order), nil
}

func (m *memoryPlaces) Hold(name string) ([]byte, bool, error) {
	u := m.user
	u.mu.Lock()
	defer u.mu.Unlock()
	doc, kept := u.docs[name]
	if h := u.holders[name]; !kept || h != nil && h != m {
		return nil, false, nil
	}
	u.holders[name] = m
	m.held[name]++
	return slices.Clone(doc), true, nil
}

func (m *memoryPlaces) Store(name string, doc []byte) error {
	u := m.user
	u.mu.Lock()
	defer u.mu.Unlock()
	if h := u.holders[name]; h != nil && h != m || h == nil && u.docs[name] != nil {
		return fmt.Errorf("place %s is not this process's", name)
	}
	if u.holders[name] == nil {
		u.holders[name], m.held[name] = m, 1
	}
	u.docs[name] = slices.Clone(doc)
	u.order = append(slices.DeleteFunc(u.order, func(n string) bool { return n == name }), name)
	return nil
}

func (m *memoryPlaces) Remove(name string) error {
	u := m.user
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.holders[name] != m {
		return fmt.Errorf("place %s is not held", name)
	}
	delete(u.holders, name)
	delete(m.held, name)
	delete(u.docs, name)
	u.order = slices.DeleteFunc(u.order, func(n string) bool { return n == name })
	return nil
}

func (m *memoryPlaces) Release(name string) {
	m.user.mu.Lock()
	defer m.user.mu.Unlock()
	if m.user.holders[name] == m {
		if m.held[name]--; m.held[name] <= 0 {
			delete(m.held, name)
			delete(m.user.holders, name)
		}
	}
}

// kept names the session the places here are kept for, as its doors name it, and
// keptAt is the door they were taken at.
const kept, keptAt = "the session", "host.example:7777"

// proved is the roster form of the keys a dial of the kind proves a door of kept, the
// dial dropped once it has.
func proved(k *PlaceKeeper, bot bool) []string {
	d := k.dial(bot, config.JoinPlace{})
	defer d.done()
	keys, _ := d.proofs(keptAt, kept)
	return ids(keys)
}

// placed is a new place of the kind on slot, its run in session by the door at keptAt.
func placed(k *PlaceKeeper, bot bool, slot uint8, session string) *place {
	p := k.issue(bot, network.NewKey(), nil, slot, session)
	k.joinedBy(p, keptAt, keptAt)
	return p
}

// offerOf is kept's offer of the place a roster entry holds under p's key.
func offerOf(p *place) network.SessionOffer {
	return network.SessionOffer{Assigned: 2, Roster: []network.RosterEntry{{ID: 2, Slot: 1, Key: p.id()}}, TermKeys: []string{kept}}
}

// person is a new person's place on slot, released, as a run that left it leaves it.
func person(k *PlaceKeeper, slot uint8) *place {
	p := placed(k, false, slot, kept)
	k.release(p)
	return p
}

// ids is the roster form of each key.
func ids(keys []network.Key) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.ID())
	}
	return out
}

// TestADialProvesTheKeysNoRunHoldsOfItsKind: a dial proves, after its fresh key,
// a seat its bots' places and a player its own, none a run is in its session under;
// an offer of a place one of them holds hands that place to the run.
func TestADialProvesTheKeysNoRunHoldsOfItsKind(t *testing.T) {
	k := NewPlaceKeeper(nil)
	person, bot := placed(k, false, 1, kept), k.issue(true, network.Key{}, nil, 2, kept)
	if !bot.Key.Valid() {
		t.Fatal("a place issued with no key holds none")
	}
	if got := append(proved(k, false), proved(k, true)...); len(got) != 0 {
		t.Fatalf("places their runs hold were proved: %q", got)
	}
	k.joinedBy(bot, keptAt, keptAt)
	k.release(person)
	k.release(bot)
	if got := proved(k, false); !slices.Equal(got, []string{person.id()}) {
		t.Fatalf("a player proves %q, want its own place alone", got)
	}
	if got := proved(k, true); !slices.Equal(got, []string{bot.id()}) {
		t.Fatalf("a seat proves %q, want its bot's place alone", got)
	}
	if k.take(offerOf(person), true) != nil {
		t.Fatal("a seat took a player's place")
	}
	if k.take(offerOf(person), false) != person || len(proved(k, false)) != 0 {
		t.Fatal("the offer of a player's place did not hand it to the run")
	}
	if k.take(network.SessionOffer{Assigned: 3, Roster: []network.RosterEntry{{ID: 3}}}, true) != nil {
		t.Fatal("an offer of a new place handed over a kept one")
	}
}

// TestAPlaceIsWrittenAgainAsItsRunPlays: the age of a place's last write says when it was
// last played, so the one a run holds is written again as its ticks close, an interval
// apart, and no more once the run lets it go.
func TestAPlaceIsWrittenAgainAsItsRunPlays(t *testing.T) {
	t.Parallel()
	store := newPlaces()
	m := wraithWorld()()
	m.places, m.wiring = NewPlaceKeeper(store), &Wiring{}
	played := placed(m.places, false, 1, kept)
	m.place.Store(played)
	written := func() bool { // since another was, whose write is then the newest
		person(m.places, 2)
		m.tickClosed(1)
		return store.user.order[len(store.user.order)-1] == played.name()
	}
	if first, again := written(), written(); !first || again {
		t.Fatalf("the place is written on its run's first tick %t and on the next %t; want once an interval", first, again)
	}
	if played.stored = played.stored.Add(-parameter.PlaceStoreInterval); !written() {
		t.Fatal("the place is not written again once the interval passed")
	}
	m.places.lend(played)
	if played.stored = played.stored.Add(-parameter.PlaceStoreInterval); written() {
		t.Fatal("a place its run let go is written as though it played on")
	}
}

// TestAPlaceCarriedOnGoesUnderAKeyOfItsOwn: a bot's place goes on in its run's next
// session under a key of its own, the one it left under staying the left session's.
// Only a place a run gave up is carried.
func TestAPlaceCarriedOnGoesUnderAKeyOfItsOwn(t *testing.T) {
	k := NewPlaceKeeper(nil)
	left := placed(k, true, 1, kept)
	if k.carry(left.id()) != nil {
		t.Fatal("a place its run still holds was carried")
	}
	k.release(left)
	carried := k.carry(left.id())
	if carried == nil || carried.id() == left.id() || !carried.Bot {
		t.Fatalf("the place goes on under %+v; want a bot's key of its own", carried)
	}
	if k.take(offerOf(carried), true) != carried || left.held || !left.keptFor(kept) {
		t.Fatal("the place's offer did not hand the run the place it goes on under, the one it left staying its session's")
	}
	if k.carry(network.NewKey().ID()) != nil {
		t.Fatal("a place this process never held was carried")
	}
}

// TestAStoreKeepsItsPlacesAcrossARestart: a process's next one proves and takes
// back what the store kept, the keys signing as they did, a record an older build wrote
// beside them passed over and a document of another form left out; the store keeps at
// most PlacesKept, the longest unwritten that no run holds giving way.
func TestAStoreKeepsItsPlacesAcrossARestart(t *testing.T) {
	store := newPlaces()
	k := NewPlaceKeeper(store)
	bot := placed(k, true, 1, kept)
	k.release(bot)
	store.user.docs[bot.name()] = append([]byte(`{"record":{"run":1,"energy":77},`), store.user.docs[bot.name()][1:]...)
	store.end()
	reloaded := NewPlaceKeeper(store.process())
	back := reloaded.take(offerOf(bot), true)
	if got := proved(NewPlaceKeeper(store.process()), true); len(got) != 0 || back == nil {
		t.Fatalf("after a restart the store gives back %+v and another process proves %q; want the bot's place, held", back, got)
	}
	nonce := network.NewNonce()
	proof := back.Key.Prove(nonce, nil)
	if !network.VerifyProof(network.DecodeKey(bot.id()), proof.Sig, nonce, nil) {
		t.Fatal("a key read back does not sign as the one kept")
	}
	other := store.process()
	for i, doc := range []string{`not a document`, `{"key":"AAAA"}`, `null`} {
		_ = other.Store(fmt.Sprintf("other%d", i), []byte(doc))
	}
	other.end()
	if got := proved(NewPlaceKeeper(store.process()), false); len(got) != 0 {
		t.Fatalf("documents of another form were proved: %q", got)
	}

	store = newPlaces()
	k = NewPlaceKeeper(store)
	oldest := person(k, 1)
	held := placed(k, false, 2, kept)
	for range parameter.PlacesKept - 1 {
		person(k, 3)
	}
	if names, _ := store.Names(); len(names) != parameter.PlacesKept || slices.Contains(k.places, oldest) || !slices.Contains(k.places, held) {
		t.Fatalf("the store keeps %d places, the oldest %t, the held one %t; want %d, the oldest given way",
			len(names), slices.Contains(k.places, oldest), slices.Contains(k.places, held), parameter.PlacesKept)
	}
}

// TestAPlaceOneProcessHoldsIsProvedByNoOther: a place stays with the process that
// made or took it while that one runs, left or not, and no other proves or writes over
// it; once that process ends, another of the user's proves it and takes it back.
func TestAPlaceOneProcessHoldsIsProvedByNoOther(t *testing.T) {
	user := newPlaces()
	host, guest := NewPlaceKeeper(user), NewPlaceKeeper(user.process())
	placed(host, false, 0, kept)
	left := person(guest, 1)
	if got := proved(host, false); len(got) != 0 {
		t.Fatalf("the host proves %q, a place another process holds", got)
	}
	rerun := user.process()
	if got := proved(NewPlaceKeeper(rerun), false); len(got) != 0 {
		t.Fatalf("a new process proves %q while the place's own runs", got)
	}
	guest.store.(*memoryPlaces).end()
	k := NewPlaceKeeper(rerun)
	if got := proved(k, false); !slices.Equal(got, []string{left.id()}) {
		t.Fatalf("once its process ended a new one proves %q; want the place it left, not the host's", got)
	}
	if p := k.take(offerOf(left), false); p == nil || p.id() != left.id() {
		t.Fatalf("the place taken back is %+v; want the one left", p)
	}
	if got := proved(NewPlaceKeeper(user.process()), false); len(got) != 0 {
		t.Fatalf("a third process proves %q, the place the second took", got)
	}
}

// TestADialProvesItsOwnPlacesThenTheFreeLowestSlotFirst: a dial proves its process's
// places first, so a redial comes back to its own, then those no process holds by
// the slot each held, lowest first, whatever order they were left in.
func TestADialProvesItsOwnPlacesThenTheFreeLowestSlotFirst(t *testing.T) {
	user := newPlaces()
	gone := NewPlaceKeeper(user.process())
	high, low := person(gone, 3), person(gone, 1)
	gone.store.(*memoryPlaces).end()
	k := NewPlaceKeeper(user)
	own := person(k, 7)
	if got := proved(k, false); !slices.Equal(got, []string{own.id(), low.id(), high.id()}) {
		t.Fatalf("a dial proves %q; want its own place, then slot 1's, then slot 3's", got)
	}
}

// TestADialProvesNoMorePlacesThanADoorTakes: a full keeper's places are proved, lowest
// slot first, as many as a door takes keys beside the dial's fresh one.
func TestADialProvesNoMorePlacesThanADoorTakes(t *testing.T) {
	user := newPlaces()
	gone := NewPlaceKeeper(user.process())
	for i := range parameter.PlacesKept {
		person(gone, uint8(i))
	}
	gone.store.(*memoryPlaces).end()
	k := NewPlaceKeeper(user.process())
	dial := k.dial(false, config.JoinPlace{})
	defer dial.done()
	keys, _ := dial.proofs(keptAt, kept)
	nonce, proofs := network.NewNonce(), []network.Proof(nil)
	for _, key := range append([]network.Key{network.NewKey()}, keys...) {
		proofs = append(proofs, key.Prove(nonce, nil))
	}
	if taken, err := network.VerifyProofs(proofs, nonce, nil); err != nil || len(taken) != parameter.PlacesKept || len(dial.kept) != len(keys) {
		t.Fatalf("a keeper of %d places proves %d, of which the seat may ask for %d: %v; want all a door takes beside a fresh key",
			parameter.PlacesKept, len(keys), len(dial.kept), err)
	}
}

// TestAPlaceADialProvesIsNoOtherDialsUntilItsJoinIsTakenOrDropped: a free place a
// dial proves is that dial's process's alone from then, so a second rerun of the user
// proves none of them; once the join is seated the rest are free again, as all are
// once a dial is dropped.
func TestAPlaceADialProvesIsNoOtherDialsUntilItsJoinIsTakenOrDropped(t *testing.T) {
	user := newPlaces()
	gone := NewPlaceKeeper(user.process())
	low, high := person(gone, 1), person(gone, 3)
	gone.store.(*memoryPlaces).end()
	first, second := NewPlaceKeeper(user.process()), NewPlaceKeeper(user.process())
	dial := first.dial(false, config.JoinPlace{})
	if keys, _ := dial.proofs(keptAt, kept); !slices.Equal(ids(keys), []string{low.id(), high.id()}) {
		t.Fatalf("the first rerun proves %q; want both places left", ids(keys))
	}
	if got := proved(second, false); len(got) != 0 {
		t.Fatalf("a second rerun proves %q while the first's dial proves them", got)
	}
	if p := first.take(offerOf(low), false); p == nil {
		t.Fatal("the first rerun's seat took no place")
	}
	dial.done()
	dropped := second.dial(false, config.JoinPlace{})
	if keys, _ := dropped.proofs(keptAt, kept); !slices.Equal(ids(keys), []string{high.id()}) {
		t.Fatalf("once the first is seated a second rerun proves %q; want the place it left free", ids(keys))
	}
	dropped.done()
	if got := proved(NewPlaceKeeper(user.process()), false); !slices.Equal(got, []string{high.id()}) {
		t.Fatalf("after a dropped dial a third rerun proves %q; want the place it let go", got)
	}
}

// TestADialProvesThePlacesKeptForTheSessionItsDoorNames: a place is proved to a door
// that names the session it was taken in and to no other, this process's or one the
// store keeps, and none to a door that names no session; the place a run lets go for
// its own redial is proved whatever session its door names.
func TestADialProvesThePlacesKeptForTheSessionItsDoorNames(t *testing.T) {
	const other = "another session"
	user := newPlaces()
	gone := NewPlaceKeeper(user.process())
	free := person(gone, 1)
	elsewhere := placed(gone, false, 2, other)
	gone.release(elsewhere)
	gone.store.(*memoryPlaces).end()
	k := NewPlaceKeeper(user.process())
	own := person(k, 3)
	left := placed(k, false, 4, other)
	k.release(left)
	shown := func(session string) []string {
		d := k.dial(false, config.JoinPlace{})
		defer d.done()
		keys, _ := d.proofs(keptAt, session)
		return ids(keys)
	}
	if got := shown(kept); !slices.Equal(got, []string{own.id(), free.id()}) {
		t.Fatalf("a door of the session is proved %q; want the places kept for it alone", got)
	}
	if got := shown(other); !slices.Equal(got, []string{left.id(), elsewhere.id()}) {
		t.Fatalf("a door of the other session is proved %q; want its places alone", got)
	}
	if got := shown(""); len(got) != 0 {
		t.Fatalf("a door that names no session is proved %q", got)
	}
	redialed := placed(k, false, 5, other)
	k.lend(redialed)
	if got := shown(kept); !slices.Equal(got, []string{own.id(), redialed.id(), free.id()}) {
		t.Fatalf("a redial proves %q; want the place its run lent it too", got)
	}
}

// TestAPlaceIsNotProvedToAnotherHostUnasked: a place is proved at the host its run
// joined by, the one its dial reached and each its session's chain named, whatever the
// port, scheme or case, an address with no host being this machine's, one lent for a
// redial as any other. A door at another host is proved the one on the slot its player
// named alone, the dial noting the rest.
func TestAPlaceIsNotProvedToAnotherHostUnasked(t *testing.T) {
	user := newPlaces()
	gone := NewPlaceKeeper(user.process())
	free := gone.issue(false, network.NewKey(), nil, 1, kept)
	gone.joinedBy(free, "vifs://Site.example:7777/0123", "wss://listed.example/vif/ws/0123")
	gone.keep(free, func() network.SuccessionChain {
		return network.SuccessionChain{{ID: 2, Addr: "10.0.0.2:7001"}, {ID: 3, Door: "vifs://relay.example:7777/4567"}, {ID: 4, Addr: "no address"}}
	})
	gone.release(free)
	gone.store.(*memoryPlaces).end()
	k := NewPlaceKeeper(user)
	own := k.issue(false, network.NewKey(), nil, 3, "a session its relay left")
	k.joinedBy(own, "10.0.0.9:7777", "10.0.0.9:7777")
	k.found(own, network.SuccessionChain{{ID: 2, Addr: "10.0.0.2:7001"}})
	k.lend(own)
	for _, tt := range []struct {
		door      string
		named     config.JoinPlace
		want      []*place
		elsewhere []*place
	}{
		{"site.example:9000", config.JoinPlace{}, []*place{free}, []*place{own}},
		{"wss://LISTED.example/vif/ws/89ab", config.JoinPlace{}, []*place{free}, []*place{own}},
		{"vifs://relay.example:7777", config.JoinPlace{}, []*place{free}, []*place{own}},
		{"10.0.0.2:7001", config.JoinPlace{}, []*place{own, free}, nil},
		{"10.0.0.9:7777", config.JoinPlace{}, []*place{own}, []*place{free}},
		{"other.example:7777", config.JoinPlace{}, nil, []*place{own, free}},
		{"other.example:7777", config.JoinPlace{Named: true, Slot: 1}, []*place{free}, []*place{own}},
		{"other.example:7777", config.JoinPlace{New: true}, nil, []*place{own, free}},
	} {
		d := k.dial(false, tt.named)
		keys, _ := d.proofs(tt.door, kept)
		var want []string
		for _, p := range tt.want {
			want = append(want, p.id())
		}
		if !slices.Equal(ids(keys), want) && len(keys)+len(want) != 0 {
			t.Errorf("a dial of %s naming %+v proves %q; want %q", tt.door, tt.named, ids(keys), want)
		}
		if len(d.elsewhere) != len(tt.elsewhere) {
			t.Errorf("a dial of %s naming %+v notes %d places kept elsewhere; want %d", tt.door, tt.named, len(d.elsewhere), len(tt.elsewhere))
		}
		for _, p := range tt.elsewhere {
			if d.elsewhere[p.id()] != p.Link {
				t.Errorf("a dial of %s notes the place kept at %q as kept at %q", tt.door, p.Link, d.elsewhere[p.id()])
			}
		}
		d.done()
	}
	near := NewPlaceKeeper(nil)
	here := near.issue(false, network.NewKey(), nil, 1, kept)
	near.joinedBy(here, ":7777", ":7777")
	near.lend(here)
	for door, want := range map[string]int{":7777": 1, "localhost:7001": 1, "other.example:7777": 0} {
		d := near.dial(false, config.JoinPlace{})
		if keys, _ := d.proofs(door, kept); len(keys) != want {
			t.Errorf("a dial of %s proves %d places kept on this machine; want %d", door, len(keys), want)
		}
		d.done()
	}
}

// TestAPlaceIsKeptAtItsLatestHosts: a place is kept at as many hosts beside its link's as a
// chain can name, once each, the ones its session was found at first giving way.
func TestAPlaceIsKeptAtItsLatestHosts(t *testing.T) {
	t.Parallel()
	p := &place{Link: "site.example:7777"}
	for i := range placeHosts + 2 {
		for range 2 {
			p.foundAt(fmt.Sprintf("10.0.0.%d:7777", i+1), "site.example:9000")
		}
	}
	if len(p.Hosts) != placeHosts || p.keptAt("10.0.0.2:7777") || !p.keptAt("10.0.0.3:7777") || !p.keptAt(p.Link) {
		t.Fatalf("a place found at %d hosts is kept at %d of them, %q first; want the latest %d", placeHosts+2, len(p.Hosts), p.Hosts[0], placeHosts)
	}
}

// TestANewIdentityGivesUpEachPlaceItsDialProved: a seat asking for a new place names every
// place its dial proved for the host to pass over what does not wait, since a relay's
// preview shows the roster of the relay's own join.
func TestANewIdentityGivesUpEachPlaceItsDialProved(t *testing.T) {
	t.Parallel()
	proved := []string{"one the preview shows waiting", "one it does not"}
	m := &Membership{proving: &proving{kept: proved},
		sessionOffer: network.SessionOffer{Roster: []network.RosterEntry{{ID: 2, Away: true, Key: proved[0]}}}}
	if choice, err := m.seatChoice(config.JoinPlace{New: true}); err != nil || !choice.New || !slices.Equal(choice.Drop, proved) {
		t.Fatalf("a new identity asks for %+v, %v; want a new place, giving up %q", choice, err, proved)
	}
}

// TestAPlaceIsLentForItsRedialAlone: a run that leaves its session as it redials the host
// it lost leaves the place it lent that redial to that session alone, as one no run holds
// is, and at once: a door of another session at the same host is not shown its key.
func TestAPlaceIsLentForItsRedialAlone(t *testing.T) {
	t.Parallel()
	const door = "10.0.0.9:7777"
	for what, left := range map[string]func(run *Membership, own *place){
		"left": func(run *Membership, own *place) { run.lent.Store(own); run.letGo(nil) },
		"left, its redial over": func(run *Membership, own *place) {
			run.redialDoor(config.Membership{JoinAddress: door}, Wiring{}, nil, door, 3, own, true)
		},
	} {
		_, run, _ := relayedSession(t)
		hosting(run)
		own := run.places.issue(false, network.NewKey(), nil, 1, kept)
		run.places.joinedBy(own, door, door)
		run.places.lend(own)
		left(run, own)
		for session, want := range map[string]int{kept: 1, "another session": 0} {
			d := run.places.dial(false, config.JoinPlace{})
			if keys, _ := d.proofs(door, session); len(keys) != want {
				t.Errorf("%s: a door of session %q is shown %d of the places its run let go; want %d", what, session, len(keys), want)
			}
			d.done()
		}
	}
}

// TestASessionThatGivesAKeyItsPlaceBackTakesTheProcesssOthersToo: a fork goes on
// under another name with its roster's keys, so the session a lent place is given
// back in is the one this process's other places of the session it left are kept for,
// and not one another fork of that session gave back before.
func TestASessionThatGivesAKeyItsPlaceBackTakesTheProcesssOthersToo(t *testing.T) {
	const fork, other = "the fork", "another fork"
	k := NewPlaceKeeper(nil)
	own, bot := placed(k, false, 1, kept), placed(k, true, 2, kept)
	elsewhere := placed(k, false, 3, other)
	elsewhere.Left = kept
	k.release(bot)
	k.release(elsewhere)
	k.lend(own)
	o := offerOf(own)
	o.TermKeys = []string{fork}
	if k.take(o, false) != own || own.Session != fork || bot.Session != fork || elsewhere.Session != other {
		t.Fatalf("after the fork gave the place back the sessions are %q, %q and %q; want the bot's carried to the fork, the third left",
			own.Session, bot.Session, elsewhere.Session)
	}
}

// TestAnOfferGivesBackOnlyAPlaceItsDialProved: a seat is offered a place under a key
// its dial proved, the fresh one or one kept, or under none; an offer under another of
// its user's is refused, that place not taken and still its own session's.
func TestAnOfferGivesBackOnlyAPlaceItsDialProved(t *testing.T) {
	t.Parallel()
	const other = "another session"
	k := NewPlaceKeeper(newPlaces())
	own, elsewhere := person(k, 1), placed(k, false, 2, other)
	k.release(elsewhere)
	for name, tt := range map[string]struct {
		key   func(a network.Admission) string
		taken *place
		given bool
	}{
		"the dial's own key":       {func(a network.Admission) string { return a.Keys()[0] }, nil, true},
		"no key":                   {func(network.Admission) string { return "" }, nil, true},
		"a place it proved":        {func(network.Admission) string { return own.id() }, own, true},
		"another session's place":  {func(network.Admission) string { return elsewhere.id() }, nil, false},
		"a key of somebody else's": {func(network.Admission) string { return network.NewKey().ID() }, nil, false},
	} {
		offer := network.SessionOffer{Host: 1, Term: network.FirstTerm, Identity: buildIdentity(), TermKeys: []string{kept}}
		accept := network.HostAcceptor(network.Coordinator{
			Authority: func() string { return kept },
			Preview:   func(network.Admission) (network.SessionOffer, error) { return offer, nil },
			Assign: func(a network.Admission) (network.SessionOffer, error) {
				seated := offer
				seated.Assigned, seated.Roster = 2, []network.RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 3, Key: tt.key(a)}}
				return seated, nil
			}}, time.Second)
		near, far := link.Pipe()
		go func() { _, _ = accept(far) }()
		cfg := network.DebugConfig(link.RolePeer, "")
		cfg.Dial = func() (net.Conn, error) { return near, nil }
		proving := k.dial(false, config.JoinPlace{})
		cfg.Kept = proving.proofs
		pending, preview, err := network.PreviewSession(keptAt, cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d := &JoinDial{pending: pending, offer: preview, places: k, proving: proving}
		if err := d.seat(false); (err == nil) != tt.given || d.place != tt.taken {
			t.Errorf("an offer under %s: %v, a kept place taken %t; want it seated %t, taking %t", name, err, d.place != nil, tt.given, tt.taken != nil)
		}
		if elsewhere.held || elsewhere.Session != other {
			t.Fatalf("an offer under %s holds another session's place %t, kept for %q", name, elsewhere.held, elsewhere.Session)
		}
		d.Abandon(errRedialEnded)
	}
}

// TestAForkLetsItsPlaceGo: a fork is out of the session it was in, so the place it held
// there is let go, whether its loop takes it into a session of its own or it plays on
// where it stood; the loop is asked to take it on before the place goes.
func TestAForkLetsItsPlaceGo(t *testing.T) {
	t.Parallel()
	for _, mode := range []config.Mode{config.ModePlay, config.ModeHeadless} {
		m := wraithWorld()()
		m.run, m.places = stubRun{mode: mode}, NewPlaceKeeper(nil)
		p := placed(m.places, false, 1, kept)
		m.place.Store(p)
		m.forked(nil, 2)
		if proved := slices.Contains(proved(m.places, false), p.id()); m.place.Load() != nil || !proved {
			t.Errorf("a %s fork holds its place %t and proves it on its next dial %t; want it let go, proved",
				mode, m.place.Load() != nil, proved)
		}
		if loop := mode == config.ModePlay; m.leaving.Load() != loop {
			t.Errorf("a %s fork asks its loop to take it on %t; want %t", mode, m.leaving.Load(), loop)
		}
	}
}

// TestAPlaceKeepsThePassItsSeatGave: the pass an offer carries for a place's key is
// kept with the place, past the process, and shown for the kind's kept places; one
// for another key, or signed by no key the offer names for its term, is not.
func TestAPlaceKeepsThePassItsSeatGave(t *testing.T) {
	store := newPlaces()
	k := NewPlaceKeeper(store)
	authority := network.NewKey()
	p := person(k, 1)
	pass := func(key, signer network.Key) *network.Signed {
		body := network.PassBody{Authority: authority.Public(), Key: key.Public(), Kind: network.AdmitPlay, Term: network.FirstTerm}
		s, err := network.SignPass(signer, body, time.Now(), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	o := offerOf(p)
	o.TermKeys = []string{authority.ID()}
	o.Pass = pass(network.NewKey(), authority)
	if k.take(o, false) != p || p.Pass != nil {
		t.Fatal("a pass over another key was kept")
	}
	k.release(p)
	o.Pass = pass(p.Key, network.NewKey())
	if k.take(o, false) != p || p.Pass != nil {
		t.Fatal("a pass no term key of the offer's signed was kept")
	}
	k.release(p)
	o.Pass = pass(p.Key, authority)
	if k.take(o, false) != p || p.Pass != o.Pass {
		t.Fatal("the pass the seat gave was not kept")
	}
	passes := func(k *PlaceKeeper, bot bool) []*network.Signed {
		d := k.dial(bot, config.JoinPlace{})
		defer d.done()
		_, shown := d.proofs(keptAt, authority.ID())
		return shown
	}
	if got := passes(k, false); len(got) != 0 {
		t.Fatal("a held place's pass was shown")
	}
	k.release(p)
	if got := passes(k, false); len(got) != 1 || got[0] != o.Pass || len(passes(k, true)) != 0 {
		t.Fatal("a kept place's pass is shown for its kind alone")
	}
	store.end()
	if got := passes(NewPlaceKeeper(store.process()), false); len(got) != 1 || !slices.Equal(got[0].Sig, o.Pass.Sig) {
		t.Fatal("the pass did not outlive the process")
	}
	if k.issue(false, network.NewKey(), o.Pass, 1, kept).Pass != o.Pass || k.issue(false, network.Key{}, o.Pass, 1, kept).Pass != nil {
		t.Fatal("issue keeps the pass given for a proved key, none for a key made here")
	}
}

// TestAPassThatGaveANewPlaceIsSpentWithItsOldOne: the place whose pass a new one was
// given on is forgotten once the session holds it no more, and kept while its Wraith
// waits there; a dial that showed no pass spends none.
func TestAPassThatGaveANewPlaceIsSpentWithItsOldOne(t *testing.T) {
	t.Parallel()
	authority := network.NewKey()
	for name, tt := range map[string]struct{ shown, waits, forgotten bool }{
		"its Wraith gone": {true, false, true}, "its Wraith waiting": {true, true, false}, "no pass shown": {false, false, false},
	} {
		store := newPlaces()
		k := NewPlaceKeeper(store)
		p := person(k, 1)
		o := network.SessionOffer{Assigned: 3, Roster: []network.RosterEntry{{ID: 3, Slot: 2, Key: network.NewKey().ID()}}}
		if tt.waits {
			o.Roster = append(o.Roster, network.RosterEntry{ID: 2, Slot: 1, Key: p.id(), Away: true})
		}
		var shown *network.Signed
		if tt.shown {
			var err error
			body := network.PassBody{Authority: authority.Public(), Key: p.Key.Public(), Kind: network.AdmitPlay, Term: network.FirstTerm}
			if shown, err = network.SignPass(authority, body, time.Now(), time.Hour); err != nil {
				t.Fatal(err)
			}
		}
		k.spend(shown, o)
		if names, _ := store.Names(); (len(names) == 0) != tt.forgotten || (len(proved(k, false)) == 0) != tt.forgotten {
			t.Errorf("%s: the store keeps %d places and a dial proves %d; want the old one forgotten %t", name, len(names), len(proved(k, false)), tt.forgotten)
		}
	}
}

// TestARedialOfItsOwnPlaceWaitsOutTheLinkItLost: a run redialing its place while its
// host still hears the link it lost is told the place is in use, which ends another
// run's dial for good and not this one's: it dials again until that link has stopped.
// A refusal no retry helps, or its host's door gone, still ends it. One of a relay's door
// that nothing answers at keeps asking at one pace, for its whole window.
func TestARedialOfItsOwnPlaceWaitsOutTheLinkItLost(t *testing.T) {
	t.Parallel()
	inUse := fmt.Errorf("join: %w", fmt.Errorf("refused by the host: %w", errPlaceInUse))
	if network.RetryOf(inUse) != network.RetryNever || redialEnds(inUse, true) {
		t.Fatalf("a place in use ends another run's dial %v and a redial %v; want the first for good, the second dialing on",
			network.RetryOf(inUse) == network.RetryNever, redialEnds(inUse, true))
	}
	ending := &network.Refusal{Code: network.RefusalEnding, Reason: "session is ending"}
	if !redialEnds(ending, false) || !redialEnds(syscall.ECONNREFUSED, true) || redialEnds(syscall.ECONNREFUSED, false) {
		t.Fatal("a redial ends on a refusal no retry helps and on its host's door gone, and dials a relay's door again")
	}
	var pace network.Redial
	const first = parameter.SessionRedialBackoff
	waits, want := []time.Duration{redialPause(&pace, inUse)}, []time.Duration{first, first, first, 2 * first}
	for _, err := range []error{syscall.ECONNREFUSED, syscall.ECONNREFUSED, inUse} {
		waits = append(waits, redialPause(&pace, err))
	}
	if !slices.Equal(waits, want) {
		t.Fatalf("answered, twice at a door nothing answers at and answered again, a redial waits %v, want %v", waits, want)
	}
}

// survivor is a run that lost its host, with no link left.
type survivor struct{ tickless }

func (survivor) Transport() engine.NetworkPort      { return nil }
func (survivor) LocalKey() network.Key              { return network.Key{} }
func (survivor) LocalParticipant() uint32           { return 3 }
func (survivor) Position() event.Stamp              { return event.Stamp{} }
func (survivor) WorldRoster() []network.RosterEntry { return nil }
func (survivor) Arriving() []network.RosterEntry    { return nil }
func (survivor) Heard(uint32) uint64                { return 0 }
func (survivor) Redials() bool                      { return true }
func (survivor) Redial(link.PeerID) bool            { return true }
func (survivor) Driven() bool                       { return true }
func (survivor) Held() bool                         { return true }
func (survivor) Rate() engine.TimeScale             { return engine.ScaleNormal }
func (survivor) DrainOffTick()                      {}
func (survivor) Downstream() []uint32               { return nil }
func (survivor) Seated() bool                       { return false }
func (survivor) Freeze()                            {}

// TestARedialToldToSignInAtItsSeatHasNoPlace: a door that asks a redial for a credential
// may be a relay's about to fork, which asks its people none, so the run dials on. One that
// seated it before it said so found no place under its key: neither the redial nor the walk
// dials it again, and the run says its place is gone.
func TestARedialToldToSignInAtItsSeatHasNoPlace(t *testing.T) {
	t.Parallel()
	host, relay, run := relayedSession(t)
	host.cfg.TicketKeys = [][]byte{network.NewKey().Public()} // a gate the relay's door asks nobody for
	var corrections *converge.Corrections
	corrections, run.authority, _ = converge.New(survivor{}, snapshot.Telemetry{}, run.world.Resources.Status)
	const door, candidate = "10.0.0.2:7777", "10.0.0.1:7777"
	run.authority.Open(network.SessionOffer{Host: 2, Term: 2, Roster: run.sessionRoster,
		Chain: network.SuccessionChain{{ID: 1, Addr: candidate}}, Assigned: 3}, 3)
	if run.turnedAway(nil, fmt.Errorf("refused by the host: %w", errUnvouched), false) || run.placeGone.Load() != 0 {
		t.Error("a door's question ended the redial, or was read as its place gone")
	}

	corrections.QueuePeerLost(2)
	corrections.Apply()
	own := run.places.issue(false, network.NewKey(), nil, 1, relay.firstTermKey())
	run.places.lend(own)
	accept, dials := relay.relayAcceptor(nil, true), atomic.Int64{}
	run.redialDoor(config.Membership{JoinAddress: door}, Wiring{Places: run.places, Relay: func() (net.Conn, error) {
		if dials.Add(1) == 2 { // the walk's, which goes on for a pass and more
			time.AfterFunc(3*parameter.NetworkRejoinPassInterval/2, corrections.Close) // [wall] the walk's loop sleeps on it
		}
		near, far := link.Pipe()
		go accept(near)
		return far, nil
	}}, anyBase{}, door, 2, own, false)
	if got := dials.Load(); got != 2 || run.placeGone.Load() != 2 {
		t.Errorf("a run with no place dialed %d times, its place gone at %d; want its host and its candidate once each, and that host", got, run.placeGone.Load())
	}
}
