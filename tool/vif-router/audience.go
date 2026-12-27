package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

const (
	// audienceLinger is how long a session's feed is kept once its last spectator
	// left: a page that reloads finds it, and its pod is not asked for a world again.
	audienceLinger = 15 * time.Second
	// audienceOpens bounds the opening of a session's feed, however its far end spreads
	// the connect, the handshake and the scenario, and a dial's wait on it.
	audienceOpens = 3 * routeTimeout
	// standingWait bounds when the last lookup of a standing session made anew begins,
	// so it ends inside audienceOpens and the 15 s a spectator waits for its first answer.
	standingWait = 2 * routeTimeout
	// feedSubject is whom the router's own ticket names, which its pod budgets.
	feedSubject = "router:feed"
	// audienceCost is what an audience is charged of the ceiling beside what its feed
	// makes it keep, as read (doc/kubernetes-fleet.md §6) and rounded up as carryKinds
	// are: its reader, its hub, their stacks and the session as shown.
	audienceCost = 48 << 10
	// doorHead and doorTail are the largest starting point the router takes of a game a
	// player hosts, the largest world a host may write and what the feed carried since,
	// and the records it keeps after one, 5 times what 16 players' fight writes between two.
	doorHead, doorTail = link.MaxSnapshotBytes + doorTail, 1 << 20
	// openMost is the most a session sends before its feed: a scenario, which deflate
	// makes no smaller at worst, and the handshake's frames.
	openMost = parameter.ScenarioMaxBytes + 2*link.MaxPayloadSize
)

// errFeedOver refuses a dial whose session's feed ended while it was answered, or
// whose standing session has no pod yet: the next dial opens the feed anew, or is
// told why it cannot.
var errFeedOver = &network.Refusal{Code: network.RefusalStarting, Reason: "the session is starting again"}

// audiences are the sessions watched through this router. Each is one subscription
// to its session's feed, a pod's or a routed game's through its door, which a hub
// here repeats to every spectator, so a spectator costs the router a copy and the
// session nothing. The front door and the browser route share them; see
// doc/kubernetes-fleet.md §9.
type audiences struct {
	max        int // the most spectators one session is shown to at once
	perAddress int // of them from one address; 0 leaves it to max
	linger     time.Duration
	retry      time.Duration // between the lookups of a standing session made anew
	opens      time.Duration // how long a feed may take to open

	mu sync.Mutex
	m  map[string]*audience
}

// audience is one session's: its subscription and the hub repeating it, with the
// session as a dial is shown it and the scenario it plays, both the pod's word.
type audience struct {
	id    string
	ready chan struct{} // closed once the subscription is open, or failed with err
	done  chan struct{} // closed once it has ended
	err   error
	after error // what a dial is told once it has ended, set before done closes

	feed     net.Conn
	hub      *link.FeedHub
	door     bool   // a routed game's, whose spectators are sent no extra record
	n        uint64 // the door's number, which records name it by
	digest   string
	scenario []byte // charged to the ceiling, as what the hub keeps is

	mu    sync.Mutex
	shown network.SessionOffer

	// Guarded by audiences.mu.
	viewers int            // dials being answered and spectators being fed
	from    map[string]int // of them, by address
	idle    *time.Timer
	over    bool
}

// newAudiences shows each session to max spectators at once, perAddress of them
// from one address; nil, for a max of none, shows no session.
func newAudiences(max, perAddress int) *audiences {
	if max <= 0 {
		return nil
	}
	return &audiences{max: max, perAddress: perAddress, linger: audienceLinger, retry: time.Second,
		opens: audienceOpens, m: make(map[string]*audience)}
}

// most is how many spectators a session is shown to at once: a pod's as many as the
// router shows, a door's game the fewer of those and its host's, a relay's door, which
// writes no feed and reports no game, none; a nil s shows none.
func (s *audiences) most(game network.GameState, door bool) int {
	switch {
	case s == nil:
		return 0
	case door:
		return min(max(game.Spectators, 0), s.max)
	}
	return s.max
}

// enter counts a dial into id's audience, which open begins for the first, and
// returns what gives its place back; or the refusal of a session that has the most
// spectators it takes, or an address that has its share. A dial still being answered
// holds a place.
func (s *audiences) enter(id, from string, most int, open func(*audience)) (*audience, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.m[id]
	switch {
	case a == nil:
		a = &audience{id: id, ready: make(chan struct{}), done: make(chan struct{}), from: make(map[string]int)}
		s.m[id] = a
		go open(a)
	case a.viewers >= most:
		return nil, nil, &network.Refusal{Code: network.RefusalAudience,
			Reason: fmt.Sprintf("session has the %d spectator(s) it takes", most)}
	case s.perAddress > 0 && from != "" && a.from[from] >= s.perAddress:
		return nil, nil, &network.Refusal{Code: network.RefusalAudience,
			Reason: fmt.Sprintf("this address has the %d spectator(s) it may in one session", s.perAddress)}
	}
	if a.idle != nil {
		a.idle.Stop()
		a.idle = nil
	}
	a.viewers++
	if from != "" {
		a.from[from]++
	}
	var once sync.Once
	return a, func() { once.Do(func() { s.leave(a, from) }) }, nil
}

// leave gives a place back, and starts the linger of an audience left empty.
func (s *audiences) leave(a *audience, from string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.viewers--
	if from != "" {
		if a.from[from]--; a.from[from] <= 0 {
			delete(a.from, from)
		}
	}
	if a.viewers == 0 && !a.over {
		a.idle = time.AfterFunc(s.linger, func() { s.unwatched(a) })
	}
}

// unwatched closes the subscription of an audience still empty after its linger;
// the next dial opens the session's feed anew.
func (s *audiences) unwatched(a *audience) {
	s.mu.Lock()
	empty := a.viewers == 0 && !a.over
	if empty {
		s.forget(a)
	}
	s.mu.Unlock()
	if empty {
		a.close()
	}
}

// lose closes the subscription of id's audience, whose door's host is away: its
// spectators are told the feed was lost, as when a pod's link is (subscribe).
func (s *audiences) lose(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	a := s.m[id]
	s.mu.Unlock()
	if a != nil {
		a.close()
	}
}

// end takes an audience whose subscription failed or ended out of the sessions
// watched, so the next dial opens its own.
func (s *audiences) end(a *audience) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forget(a)
}

// forget is end under the caller's lock.
func (s *audiences) forget(a *audience) {
	a.over = true
	if s.m[a.id] == a {
		delete(s.m, a.id)
	}
	if a.idle != nil {
		a.idle.Stop()
		a.idle = nil
	}
}

// watching is how many watch id through this router now; a nil s shows nobody.
func (s *audiences) watching(id string) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.m[id]; a != nil {
		return a.viewers
	}
	return 0
}

// close ends a's subscription once it is open, which ends its repeating.
func (a *audience) close() {
	if <-a.ready; a.feed != nil {
		_ = a.feed.Close()
	}
}

// session is the session as a watching dial is shown it: what the feed's newest
// starting point says, so the world the dial builds is the one its feed begins from.
func (a *audience) session(network.Admission) (network.SessionOffer, error) {
	select {
	case <-a.done:
		return network.SessionOffer{}, a.after
	default:
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.shown, nil
}

// show reads the session off each starting point as it passes to the spectators.
func (a *audience) show(rec []byte) {
	if rec[0] != link.FeedSync {
		return
	}
	head, err := network.DecodeWatchHead(link.FeedBody(rec))
	if err != nil {
		return // the spectators' own runs refuse it, and say why
	}
	// A hold is the starting point's to say, as it is at the session's own door.
	head.Offer.Held, head.Offer.Start = false, false
	a.mu.Lock()
	a.shown = head.Offer
	a.mu.Unlock()
}

// scenarioBody answers a dial that lacks the session's scenario with the pod's copy.
func (a *audience) scenarioBody(digest string) ([]byte, error) {
	if digest != a.digest || len(a.scenario) == 0 {
		return nil, errors.New("this session plays another scenario than the one asked for")
	}
	return a.scenario, nil
}

// keep charges the ceiling for n bytes more that a feed makes the router keep, false
// past it, or gives them back where negative (link.FeedConfig.Charge). Nil bounds nothing.
func (c *ceiling) keep(n int64) bool {
	if c == nil {
		return true
	}
	if n > 0 {
		return reserve(&c.used, &c.max, n)
	}
	c.used.Add(n)
	return true
}

// unfed is a session's connection until its feed begins: what is read of it is
// charged to the ceiling as it comes, took so far and openMost at most.
type unfed struct {
	net.Conn
	ceiling *ceiling
	took    int64
}

func (o *unfed) Read(p []byte) (int, error) {
	n, err := o.Conn.Read(p)
	switch {
	case o.took+int64(n) > openMost:
		return 0, fmt.Errorf("the session sent more than %d bytes before its feed", openMost)
	case !o.ceiling.keep(int64(n)):
		return 0, carryKinds[carrySpectator].full
	}
	o.took += int64(n)
	return n, err
}

// spectator is a watching dial's stream, which gives its place in the audience back
// as it is closed: by the hub that feeds it, or by the handshake that failed.
type spectator struct {
	net.Conn
	leave func()
}

func (c *spectator) Close() error {
	c.leave()
	return c.Conn.Close()
}

// watch serves a dial that only watches a session as the session's own door would,
// from the copy of its feed this router keeps, which the first to ask opens. The dial
// holds a place in the audience from here, of the most at names, and no connection
// to the session; charged is its charge to the router's ceiling, given back as it leaves.
func (r *tcpRouter) watch(client net.Conn, from net.Addr, at placement, charged func()) {
	id := at.id
	a, leave, err := r.audiences.enter(id, network.AdmissionKey(from), at.most, r.subscribe)
	if err == nil {
		<-a.ready // within audiences.opens, however the opening ends
		if err = a.err; err != nil {
			leave()
		}
	}
	if err != nil {
		charged()
		network.RefuseJoin(client, err, routeTimeout)
		_ = client.Close()
		return
	}
	conn := &spectator{Conn: client, leave: func() { leave(); charged() }}
	defer caught(r.log, conn)
	// A pod's player domain is the site's own to show; a host's leaves through no door.
	door := network.Coordinator{Name: id, Watch: a.session, Scenario: a.scenarioBody,
		Feed: func(conn net.Conn, _ network.Admission) error { return a.hub.Subscribe(conn, !a.door) }}
	if err := network.ServeWatch(conn, door, routeTimeout); err != nil {
		r.log.Info("watch dial not served", append(named(id, at.door, at.n), "error", plain(err))...)
		_ = conn.Close()
		return
	}
	r.log.Info("session watched", append(named(id, at.door, at.n), "spectators", r.audiences.watching(id))...)
}

// subscribe opens a's subscription and repeats it to a's spectators until the session
// ends the feed, the link to it is lost, the ceiling has no room for what it makes the
// router keep, or nobody has watched for the linger. A door's holds a stream's window
// on the door's connection, a pod's a descriptor.
func (r *tcpRouter) subscribe(a *audience) {
	a.door, a.after = r.tunnels != nil && r.tunnels.Has(a.id), errFeedOver
	cost, files := int64(audienceCost), int64(1)
	if a.door {
		cost, files = cost+parameter.NetworkTunnelStreamWindow, 0
	}
	release, ok := r.ceiling.charge(cost, files)
	if a.err = carryKinds[carrySpectator].full; ok {
		defer release()
		a.err = r.held(func() error { return r.open(a) })
	}
	if a.err != nil {
		// Out of the sessions watched before its dials are told, so the next opens its own
		r.audiences.end(a)
		close(a.ready)
		close(a.done)
		return
	}
	close(a.ready)
	defer r.ceiling.keep(-int64(len(a.scenario)))
	r.repeat(a)
}

// repeat copies a's open feed to a's spectators until it ends, and tells them why.
func (r *tcpRouter) repeat(a *audience) {
	r.log.Info("session feed opened", named(a.id, a.door, a.n)...)
	started := time.Now()
	err := r.held(func() error { return a.hub.Repeat(a.feed, a.show) })
	_ = a.feed.Close()
	r.audiences.end(a)
	ended := link.FeedEnded{Reason: "The feed was lost", Again: true}
	errors.As(err, &ended)
	switch {
	case errors.Is(err, link.ErrFeedNoRoom):
		a.after = carryKinds[carrySpectator].full
		ended = link.FeedEnded{Reason: carryFull, Again: true}
	case r.sessions.standing(a.id):
		// One the router keeps is made anew under its name, so its spectators watch again.
		ended = link.FeedEnded{Reason: "The session is starting again", Again: true}
	}
	a.hub.End(ended.Reason, ended.Again)
	close(a.done)
	totals := a.hub.Totals()
	r.log.Info("session feed closed", append(named(a.id, a.door, a.n), "reason", plain(err),
		"bytes", totals.Stream+totals.Heads+totals.Extra, "sent", totals.Out, "dropped", totals.Dropped,
		"seconds", int64(time.Since(started)/time.Second))...)
}

// held does work on what a session sends, a panic in it ending as a session out of
// reach does, so what follows it is done whatever the session sent.
func (r *tcpRouter) held(work func() error) (err error) {
	err = errSessionUnroutable
	defer caught(r.log)
	return work()
}

// open dials a's session as a dial that only watches, its pod or through its door,
// under a ticket of the router's own where it signs them, and takes the session as
// shown, its scenario and its feed. What fails is what a's dials are told: the
// session's refusal, or no more than that its pod is out of reach or its host away,
// a door watched being a routed game's.
func (r *tcpRouter) open(a *audience) error {
	began, door := time.Now(), a.door
	ends := began.Add(r.audiences.opens)
	if door {
		a.n = r.tunnels.Number(a.id)
	}
	fail := func(step string, err error) error {
		if refused := new(*network.Refusal); errors.As(err, refused) {
			return *refused
		}
		r.log.Warn("session feed not opened", append(named(a.id, door, a.n), "step", step, "error", plain(err))...)
		if door {
			return network.ErrHostAway
		}
		return errSessionUnroutable
	}
	// look finds a's pod and dials it, in a place among those being placed as a player's
	// dial is; a stream of a door takes none, as a player's on one does.
	look := func() (net.Conn, error) {
		select {
		case r.placing <- struct{}{}:
			defer func() { <-r.placing }()
		default:
			return nil, errPlacing
		}
		podIP, err := r.lookup(a.id, network.AdmitWatch)
		if err != nil {
			return nil, err
		}
		dialer := net.Dialer{Timeout: podDialTimeout, Deadline: ends}
		conn, err := dialer.Dial("tcp", net.JoinHostPort(podIP, r.game))
		if err != nil {
			return nil, fail("dial", err)
		}
		boundWrites(conn)
		return conn, nil
	}
	var (
		conn net.Conn
		err  error
	)
	name := a.id
	if door {
		if conn, name, err = r.tunnels.Open(a.id, r.opens); err != nil {
			return fail("dial", err)
		}
	} else {
		conn, err = look()
		// A standing session's dials wait for its pod rather than spend a budget asking,
		// its places given back between the looks and one that finds none waited out.
		waits := err == errFeedOver
		for waits && time.Since(began)+r.audiences.retry <= standingWait {
			time.Sleep(r.audiences.retry)
			conn, err = look()
			waits = err == errFeedOver || err == errPlacing
		}
		if err != nil {
			return err
		}
	}
	defer func() {
		if a.hub == nil {
			_ = conn.Close()
		}
	}()
	// Each step renews its own deadline, a frame at a time where the scenario comes.
	cut := time.AfterFunc(time.Until(ends), func() { _ = conn.Close() })
	defer cut.Stop()
	cfg := network.DefaultConfig()
	cfg.SessionName, cfg.ConnectTimeout, cfg.Keys = name, routeTimeout, []network.Key{network.NewKey()}
	if r.ticket.Valid() {
		body := network.TicketBody{Session: name, Kind: network.AdmitWatch, Subject: feedSubject, Key: cfg.Keys[0].Public()}
		if door {
			body.Door = a.id
		}
		if cfg.Ticket, err = network.SignTicket(r.ticket, body, time.Now()); err != nil {
			return fail("ticket", err)
		}
	}
	heard := &unfed{Conn: conn, ceiling: r.ceiling}
	defer func() { r.ceiling.keep(int64(len(a.scenario)) - heard.took) }() // it alone is kept
	pending, shown, err := network.WatchOver(heard, cfg)
	if err != nil {
		return fail("watch", err)
	}
	var scenario []byte
	digest := shown.Anchor.Anchor.ScenarioDigest
	if digest != "" {
		if scenario, err = pending.RequestScenario(digest); err != nil {
			return fail("scenario", err)
		}
	}
	if _, err = pending.Watch(); err != nil {
		return fail("feed", err)
	}
	// Cloned, since the transfer's appends grew past it, and the feed read from conn
	// itself, the handshake having read no byte past its own.
	a.digest, a.scenario, a.feed = digest, bytes.Clone(scenario), conn
	a.shown, a.hub = shown, link.NewFeedHub(r.feedOf(door))
	return nil
}

// feedOf sizes the router's copy of a feed, charged to its ceiling: a pod's as the
// pod's own, a player's host's to what a starting point needs.
func (r *tcpRouter) feedOf(door bool) link.FeedConfig {
	cfg := network.FeedConfig(r.audiences.max)
	cfg.Charge = r.ceiling.keep
	if door {
		cfg.Head, cfg.Tail = doorHead, doorTail
	}
	return cfg
}
