package membership

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// PlaceKeeper is what one process comes back to its sessions with: the key each of
// its runs and seats holds its place under, and what its cursor held when it left.
// Every run of the process and every seat it holds shares one; its store keeps the
// places past the process, each held by the process that made or took it.
type PlaceKeeper struct {
	mu     sync.Mutex
	places []*place       // this process's, held in the store until forgotten, oldest first
	proved map[string]int // the store's names its dials hold to prove, with how many do
	store  config.PlaceStore
}

// place is one place a run can come back to, under the key it holds it with, on the
// slot it holds in its session. Bot marks a seat's, which only a seat proves; held is
// a run of this process in its session under it, which no other dial proves.
type place struct {
	Key  network.Key `json:"key"`
	Bot  bool        `json:"bot,omitempty"`
	Slot uint8       `json:"slot"`
	// Session names the session the place is kept for, its first authority key as a
	// door names it: a dial proves the place to that session's doors and no other's.
	Session string `json:"session,omitempty"`
	// Link is the link its run joined that session by (joinedLink), which tells a
	// host's start screen whose game the place is in before anything is dialed.
	Link string `json:"link,omitempty"`
	// Hosts are the others that session was found at while its run was in it: where a
	// listing led the dial, and each its chain named (foundAt).
	Hosts  []string            `json:"hosts,omitempty"`
	Record *event.CursorRecord `json:"record,omitempty"`
	// Pass is the admission the place's last seat gave it, shown at a door that
	// names its session's first authority key (network.ChoosePass).
	Pass   *network.Signed `json:"pass,omitempty"`
	held   bool
	lent   bool      // let go for its run's redial, which proves it whatever session the door names
	stored time.Time // [wall] the last write a sync made
}

// placeHosts is how many hosts a place is kept at beside its link's: a chain's every
// entry by its address and by its door.
const placeHosts = 2 * parameter.MaxPlayers

// id is the place's key as the roster carries it.
func (p *place) id() string { return p.Key.ID() }

// name is the place's name in its store.
func (p *place) name() string { return placeName(p.id()) }

// placeName is the store's name for the place the roster key id holds: the key in a
// URL's base64 alphabet, which a file name takes; "" for no key.
func placeName(id string) string {
	pub := network.DecodeKey(id)
	if pub == nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(pub)
}

// NewPlaceKeeper keeps a process's places in store, which a dial reads as it proves.
func NewPlaceKeeper(store config.PlaceStore) *PlaceKeeper {
	return &PlaceKeeper{store: store, proved: make(map[string]int)}
}

// proving is one dial's hold on the places it proves that no process held: its
// process's alone from the proof until the dial's join is taken or dropped (done), so
// no other run of the user proves them too.
type proving struct {
	keeper    *PlaceKeeper
	bot       bool
	asked     config.JoinPlace  // the place its player named, proved at whatever host
	free      []string          // the store's names held for the dial
	kept      []string          // the roster key of each place it proved
	elsewhere map[string]string // by roster key, where each it did not was kept, at another host
}

// dial is what a dial of the kind proves, its player asking for the place asked;
// nothing is held until it does.
func (k *PlaceKeeper) dial(bot bool, asked config.JoinPlace) *proving {
	return &proving{keeper: k, bot: bot, asked: asked}
}

// proofs is what the dial proves and shows a door, the address dialed, that names
// session, after its fresh key (network.Config.Kept): each of this process's places of
// the kind no run holds, kept for that session or lent this redial, then each the store
// keeps that no process holds, lowest slot first, of those kept at that host, with
// their passes. The host gives back the first a place waits under.
func (d *proving) proofs(door, session string) (keys []network.Key, passes []*network.Signed) {
	k := d.keeper
	k.mu.Lock()
	defer k.mu.Unlock()
	d.doneLocked()
	d.kept, d.elsewhere = nil, make(map[string]string)
	prove := func(p *place) {
		if !p.keptAt(door) && !(d.asked.Named && d.asked.Slot == p.Slot) {
			d.elsewhere[p.id()] = p.Link
			if p.Link == "" && len(p.Hosts) != 0 { // its run hosted the session
				d.elsewhere[p.id()] = p.Hosts[0]
			}
			return
		}
		if len(keys) == parameter.PlacesKept-1 {
			return // beside the dial's fresh key, all a door takes (network.VerifyProofs)
		}
		keys = append(keys, p.Key)
		d.kept = append(d.kept, p.id())
		if p.Pass != nil {
			passes = append(passes, p.Pass)
		}
	}
	for _, p := range k.places {
		if p.Bot == d.bot && !p.held && (p.lent || p.keptFor(session)) {
			prove(p)
		}
	}
	for _, p := range k.freeLocked(d.bot, session) {
		d.free = append(d.free, p.name())
		k.proved[p.name()]++
		prove(p)
	}
	return keys, passes
}

// done lets go each place the dial held to prove that its seat did not take: called
// once its join is taken or dropped, and safe on a dial that proved nothing.
func (d *proving) done() {
	if d == nil {
		return
	}
	d.keeper.mu.Lock()
	defer d.keeper.mu.Unlock()
	d.doneLocked()
}

// Caller holds the keeper's mu.
func (d *proving) doneLocked() {
	k := d.keeper
	for _, name := range d.free {
		if k.proved[name]--; k.proved[name] <= 0 {
			delete(k.proved, name)
		}
		k.store.Release(name)
	}
	d.free = nil
}

// keptFor reports whether p is a place of the session a door names; none is of a
// session unnamed.
func (p *place) keptFor(session string) bool { return session != "" && p.Session == session }

// keptAt reports whether door is at the host p's run joined its session by, or at
// another that session was found at: its key is shown elsewhere at its player's word
// alone (JoinPlace), whatever session a door names.
func (p *place) keptAt(door string) bool {
	host := siteHost(door)
	return host != "" && (host == siteHost(p.Link) || slices.Contains(p.Hosts, host))
}

// foundAt keeps p at the host of each address its session was found at, one that is no
// address aside, the oldest giving way past placeHosts.
func (p *place) foundAt(addrs ...string) {
	for _, addr := range addrs {
		if _, err := link.ParseEndpoint(addr); err == nil && !p.keptAt(addr) {
			p.Hosts = append(p.Hosts, siteHost(addr))
		}
	}
	p.Hosts = slices.Delete(p.Hosts, 0, max(0, len(p.Hosts)-placeHosts))
}

// foundIn is foundAt for each address and door chain names.
func (p *place) foundIn(chain network.SuccessionChain) {
	for _, e := range chain {
		p.foundAt(e.Addr, e.Door)
	}
}

// sessionOf is the name an offer's session goes by at each of its doors, its first
// authority key; "" for an offer that carries none.
func sessionOf(o network.SessionOffer) string { return network.SessionKey(o.TermKeys) }

// freeLocked is each place of the kind the store keeps for session that no process
// holds, this one's aside, lowest slot first, each held from here for the dial that
// proves it. Caller holds mu.
func (k *PlaceKeeper) freeLocked(bot bool, session string) []*place {
	if k.store == nil {
		return nil
	}
	names, _ := k.store.Names()
	var free []*place
	for _, name := range names {
		if k.ownLocked(name) != nil {
			continue
		}
		if p := k.readLocked(name); p != nil {
			if p.Bot != bot || !p.keptFor(session) {
				k.store.Release(name)
				continue
			}
			free = append(free, p)
		}
	}
	slices.SortStableFunc(free, func(a, b *place) int { return cmp.Compare(a.Slot, b.Slot) })
	return free
}

// readLocked holds the place name for this process and reads it: nil where another
// holds it, it is gone, or this build cannot read it. Caller holds mu.
func (k *PlaceKeeper) readLocked(name string) *place {
	doc, ok, err := k.store.Hold(name)
	if err != nil || !ok {
		return nil
	}
	p := new(place)
	if json.Unmarshal(doc, p) != nil || !p.Key.Valid() || p.name() != name {
		k.store.Release(name)
		return nil
	}
	return p
}

// ownLocked is this process's place under name, nil for none. Caller holds mu.
func (k *PlaceKeeper) ownLocked(name string) *place {
	i := slices.IndexFunc(k.places, func(p *place) bool { return p.name() == name })
	if i < 0 {
		return nil
	}
	return k.places[i]
}

// take holds the place an offer gives back: the one its key the roster entry names,
// this process's or one the store kept that no process held, this process's from
// here, kept for the offer's session. A fork goes on under another name with its
// roster's keys, so a place given back in one carries this process's other places of
// the session it left with it. Nil is an offer of a new place.
func (k *PlaceKeeper) take(o network.SessionOffer, bot bool) *place {
	entry, _ := o.Entry(o.Assigned)
	name := placeName(entry.Key)
	if name == "" {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	p := k.ownLocked(name)
	if p == nil && k.store != nil {
		if p = k.readLocked(name); p != nil && p.Bot != bot {
			k.store.Release(name)
			return nil
		}
		if p != nil {
			k.places = append(k.places, p)
		}
	}
	if p == nil || p.Bot != bot || p.held {
		return nil
	}
	p.held, p.lent, p.Slot = true, false, entry.Slot
	if s := sessionOf(o); s != "" && s != p.Session {
		for _, q := range k.places {
			if q != p && q.keptFor(p.Session) {
				q.Session = s
				k.storeLocked(q)
			}
		}
		p.Session = s
	}
	if s := passFor(o, p.Key); s != nil {
		p.Pass = s
	}
	k.storeLocked(p)
	return p
}

// issue holds a new place on slot under key, the one the dial proved for it, or a key
// made here when it proved none this keeper holds; pass is the offer's for that key
// (passFor), none for a key made here. session is the one it is kept for, the key's
// own for a place that opens one.
func (k *PlaceKeeper) issue(bot bool, key network.Key, pass *network.Signed, slot uint8, session string) *place {
	if !key.Valid() {
		key, pass = network.NewKey(), nil
	}
	p := &place{Key: key, Bot: bot, Slot: slot, Session: session, Pass: pass, held: true}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.addLocked(p)
	return p
}

// joinedBy records the link the run of a place joined its session by, the one it was
// kept under before staying a host of its own, and the door its dial reached.
func (k *PlaceKeeper) joinedBy(p *place, by, door string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	was, hosts := p.Link, len(p.Hosts)
	p.Link = cmp.Or(by, was)
	if p.foundAt(was, door); p.Link != was || len(p.Hosts) != hosts {
		k.storeLocked(p)
	}
}

// seatSlot is the slot an offer seats its place on, NoPlayerSlot where it names none.
func seatSlot(o network.SessionOffer) uint8 {
	if e, ok := o.Entry(o.Assigned); ok {
		return e.Slot
	}
	return parameter.NoPlayerSlot
}

// passFor is the pass an offer gives the place key holds: the offer's, when it
// names that key and holds under the authority key the offer carries for its term.
func passFor(o network.SessionOffer, key network.Key) *network.Signed {
	if o.Pass == nil || !key.Valid() {
		return nil
	}
	termKey := func(t network.AuthorityTerm) []byte { return network.TermKey(o.TermKeys, t) }
	body, err := network.VerifyPass(o.Pass, termKey, time.Now()) // [wall] the pass's window
	if err != nil || !slices.Equal(body.Key, key.Public()) {
		return nil
	}
	return o.Pass
}

// carry is the place a bot's seat goes on under in the session its run opens next: a
// new key over the record the place left with, so the key it left under keeps that
// record for a return to the session it left. Nil when no place a run gave up has
// that key. It is kept for no session until that one is open (keepFor).
func (k *PlaceKeeper) carry(key string) *place {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := slices.IndexFunc(k.places, func(p *place) bool { return !p.held && p.id() == key })
	if i < 0 {
		return nil
	}
	p := &place{Key: network.NewKey(), Bot: k.places[i].Bot, Slot: parameter.NoPlayerSlot, Link: k.places[i].Link}
	if r := k.places[i].Record; r != nil {
		record := *r
		record.Charges = slices.Clone(r.Charges)
		p.Record = &record
	}
	k.addLocked(p)
	return p
}

// keepFor keeps the places carried into the session a run opened for it, as its doors
// name it.
func (k *PlaceKeeper) keepFor(carried []*place, session string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, p := range carried {
		p.Session = session
		k.storeLocked(p)
	}
}

// addLocked keeps one more place, this process's from here, and the longest unwritten
// no run holds give way to it past PlacesKept. Caller holds mu.
func (k *PlaceKeeper) addLocked(p *place) {
	k.places = append(k.places, p)
	k.storeLocked(p)
	k.trimLocked()
}

// trimLocked keeps PlacesKept places at most, the longest unwritten that no run holds
// and no dial proves giving way, this process's or none's. Caller holds mu.
func (k *PlaceKeeper) trimLocked() {
	if k.store == nil {
		for i := 0; len(k.places) > parameter.PlacesKept && i < len(k.places); i++ {
			if !k.places[i].held {
				k.places = slices.Delete(k.places, i, i+1)
				i--
			}
		}
		return
	}
	names, err := k.store.Names()
	excess := len(names) - parameter.PlacesKept
	for _, name := range names {
		if err != nil || excess <= 0 {
			return
		}
		if p := k.ownLocked(name); p != nil {
			if p.held {
				continue
			}
			k.places = slices.DeleteFunc(k.places, func(o *place) bool { return o == p })
		} else if k.proved[name] > 0 {
			continue
		} else if _, ok, herr := k.store.Hold(name); herr != nil || !ok {
			continue
		}
		if k.store.Remove(name) == nil {
			excess--
		}
	}
}

// keep records the cursor a held place's run plays as its last sync sent it, which is
// what the player brings back should it leave, and as it stores it the hosts its
// session's chain names.
func (k *PlaceKeeper) keep(p *place, r event.CursorRecord, chain func() network.SuccessionChain) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !p.held {
		return
	}
	p.Record = &r
	if now := time.Now(); now.Sub(p.stored) >= parameter.PlaceStoreInterval { // [wall] see PlaceStoreInterval
		p.stored = now
		p.foundIn(chain())
		k.storeLocked(p)
	}
}

// release gives a place up once its run is out of the session, its record as it was
// then: what the run plays afterwards, alone or elsewhere, is not what it brings back.
// The process keeps it until it forgets it or ends.
func (k *PlaceKeeper) release(p *place) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p.held, p.lent = false, false
	k.storeLocked(p)
}

// lend gives a place up for its run's redial to prove at a host it is kept at, whatever
// session the door there names: a relay that went on without the host opens its own.
func (k *PlaceKeeper) lend(p *place) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p.held, p.lent = false, true
	k.storeLocked(p)
}

// unlend ends a loan nobody took the place on, from here its session's as any place no
// run holds is.
func (k *PlaceKeeper) unlend(p *place) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if p.lent {
		p.lent = false
		k.storeLocked(p)
	}
}

// found keeps a place at the hosts chain names too, which its next write stores: those
// its run's redial is about to dial.
func (k *PlaceKeeper) found(p *place, chain network.SuccessionChain) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p.foundIn(chain)
}

// hold takes a place back for the run that let it go to redial its host, its record
// as it was: false once a dial took it or newer places pushed it out.
func (k *PlaceKeeper) hold(p *place) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if p.held || !slices.Contains(k.places, p) {
		return false
	}
	p.held, p.lent = true, false
	return true
}

// spend forgets the place whose pass admitted a dial to the new one o gives, once o's
// roster holds it no more: its Wraith is gone, and all its pass has left to do is to
// name a holder who is seated already to the next run of its user that shows it.
func (k *PlaceKeeper) spend(shown *network.Signed, o network.SessionOffer) {
	body, ok := network.PeekPass(shown)
	key := network.EncodeKey(body.Key)
	if ok && !slices.ContainsFunc(o.Roster, func(e network.RosterEntry) bool { return e.Key == key }) {
		k.giveUp([]string{key})
	}
}

// giveUp forgets each place under keys, which its player gave up to come in as a
// new one: this process's that no run holds, and the store's that a dial held.
func (k *PlaceKeeper) giveUp(keys []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, id := range keys {
		name := placeName(id)
		if name == "" {
			continue
		}
		k.places = slices.DeleteFunc(k.places, func(p *place) bool { return !p.held && p.name() == name })
		if k.store != nil {
			_ = k.store.Remove(name)
		}
	}
}

// forget drops a place that is gone: its participant was dismissed.
func (k *PlaceKeeper) forget(p *place) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.places = slices.DeleteFunc(k.places, func(o *place) bool { return o == p })
	if k.store != nil {
		_ = k.store.Remove(p.name())
	}
}

// storeLocked writes p whole to the store. Caller holds mu.
func (k *PlaceKeeper) storeLocked(p *place) {
	if k.store == nil {
		return
	}
	if doc, err := json.Marshal(p); err == nil {
		_ = k.store.Store(p.name(), doc)
	}
}
