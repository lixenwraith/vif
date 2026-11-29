package network

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// A door published through a router: the run holds a control connection to the
// router's front door, is named and handed the link it is reached at, and opens a
// connection back for each dial placed on that name, matched by a ticket and spliced
// to the dialer; a host's own door is a routed game, which reports its game there.
// TunnelHub is the router's half, DoorTunnel the run's; see doc/multi-player.md §5.6.

// MaxTunnelFrame bounds a tunnel frame's payload: a publication's name, two tokens
// and its game, each bounded, or a link. MaxGameScenario bounds the scenario a game
// names, a longer one reported as none.
const (
	MaxTunnelFrame  = 1024
	MaxGameScenario = 64
)

// PublishRequest is what a run sends to publish its door: the name the door answers
// to, and the name and token of a door it resumes after a lost connection. Game is a
// host's own door's game as it stands, which makes the door a routed game, listed
// where Public; a relay's door carries none.
type PublishRequest struct {
	Session string     `json:"session,omitempty"`
	ID      string     `json:"id,omitempty"`
	Resume  string     `json:"resume,omitempty"`
	Game    *GameState `json:"game,omitempty"`
	Public  bool       `json:"public,omitempty"`
}

// GameState is what a host's door reports of its game, on publishing and as it
// changes (MsgTunnelState): its phase in the lifecycle's words, its guests, bots among
// them, the seats it has for them, its scenario, map and tick, whether a dial would be
// given a place now, and how many spectators the router may show it to. The router
// bounds each field before a page is shown it.
type GameState struct {
	Phase      string `json:"phase"`
	Guests     int    `json:"guests"`
	Bots       int    `json:"bots"`
	Capacity   int    `json:"capacity"`
	Scenario   string `json:"scenario,omitempty"`
	Map        string `json:"map,omitempty"`
	Tick       uint64 `json:"tick"`
	Admits     bool   `json:"admits"`
	Spectators int    `json:"spectators"`
}

// DoorName is a published door's name and the token that resumes it, which a run
// hands the one rebuilt in its place, so the link its game was shared by holds.
type DoorName struct{ ID, Resume string }

// Published is the router's answer: the door's name, the link it is reached at, the
// one a page joins it by where the router has a browser route, and the token that
// resumes it, or why not.
type Published struct {
	ID      string `json:"id,omitempty"`
	Link    string `json:"link,omitempty"`
	WebLink string `json:"ws_url,omitempty"`
	Resume  string `json:"resume,omitempty"`
	refusalField
}

// TunnelTicket pairs the connection a run opens back with the dial it is for.
type TunnelTicket struct {
	Ticket string `json:"ticket"`
}

// ErrDoorUnanswered is a dial placed on a door whose run opened no connection back
// in time, which a dialer may retry: the run may be slow, or gone unnoticed yet.
var ErrDoorUnanswered = errors.New("the door did not open in time")

// ErrHostAway refuses a dial on a routed game whose host is away, its name kept for it
// within NetworkTunnelResumeWindow, or whose door does not open for a watch: a viewer
// dials it again for as long as it is told so.
var ErrHostAway = &Refusal{Code: RefusalAway, Reason: "the game's host is away"}

// ErrDoorTaken refuses a run resuming a name another run holds live.
var ErrDoorTaken = &Refusal{Code: RefusalIdentity, Reason: "this door is published by another run"}

// ErrNoDoor is a name no door is published under.
var ErrNoDoor = errors.New("no door is published under this name")

// ErrNoDoorToResume refuses a run resuming a name this router never issued, or one
// it issued longer ago than NetworkTunnelResumeWindow: a pod's name, or anyone's.
var ErrNoDoorToResume = &Refusal{Code: RefusalIdentity, Reason: "no door of this name was published here to resume"}

// ErrDoorsPerAddress refuses a publication from an address holding as many doors as
// one may.
var ErrDoorsPerAddress = &Refusal{Code: RefusalFull, Reason: "this address publishes as many doors as it may"}

// ErrDoorFull refuses a dial on a door carrying as many streams as one may
// (NetworkTunnelStreams).
var ErrDoorFull = &Refusal{Code: RefusalFull, Reason: "this door carries as many connections as it may"}

// PublishedDoor is one door a router carries: its name, the name its run answers
// to, its token, the address it was published from and the control connection the
// run holds.
type PublishedDoor struct {
	id, session, resume, from string
	control                   net.Conn
	writeMu                   sync.Mutex
	// listing is the routed game a host's door is, nil for a relay's, and ended says
	// its run ended it, so no name is kept; both guarded by the hub's mu.
	listing *listing
	ended   bool
}

// listing is a routed game as the hub holds it: what its host last reported, whether
// it is listed, and when its name was first published, kept across resumes.
type listing struct {
	game   GameState
	public bool
	since  time.Time
}

// lostDoor is a door whose control connection went: its token, for the run that held
// it to resume the name by until a deadline, and the routed game it was, listed as its
// host away meanwhile.
type lostDoor struct {
	resume  string
	until   time.Time
	listing *listing
}

// RoutedGame is a public routed game the hub lists: its door's name, when that was
// first published and what its host last reported; Away, while the host is away,
// until when its name is kept for it, zero while its control connection holds.
type RoutedGame struct {
	ID    string
	Since time.Time
	Game  GameState
	Away  time.Time
}

// ID is the door's name, from the pods' identifier space.
func (d *PublishedDoor) ID() string { return d.id }

// send writes one frame on the control connection, one writer at a time.
func (d *PublishedDoor) send(kind link.MessageType, payload []byte) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_ = d.control.SetWriteDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	err := link.NewMessage(kind, payload).Encode(d.control)
	_ = d.control.SetWriteDeadline(time.Time{})
	return err
}

// TunnelHub is a router's registry of the doors published through it.
type TunnelHub struct {
	link, web    func(id string) string // a door's link at the front door, and on the browser route
	max          int
	perAddress   int // doors one address may hold at once; 0 for no bound
	resumeWindow time.Duration

	mu      sync.Mutex
	doors   map[string]*PublishedDoor
	waiting map[string]chan net.Conn
	// lost keeps the name and token of each door whose control connection went, for
	// the run that held it to resume within the window; a name never issued here, a
	// pod's or anyone's, is nobody's to take.
	lost map[string]lostDoor
}

// NewTunnelHub carries at most max doors, perAddress of them from one address, each
// reached at link(id).
func NewTunnelHub(link func(id string) string, max, perAddress int) *TunnelHub {
	return &TunnelHub{link: link, max: max, perAddress: perAddress, resumeWindow: parameter.NetworkTunnelResumeWindow,
		doors: make(map[string]*PublishedDoor), waiting: make(map[string]chan net.Conn), lost: make(map[string]lostDoor)}
}

// Max is how many doors the hub carries at most.
func (h *TunnelHub) Max() int { return h.max }

// LinkWeb has each publication answered with the door's link on the browser route as
// well, which its run shows beside the front door's; set before the hub serves.
func (h *TunnelHub) LinkWeb(link func(id string) string) { h.web = link }

// Publish takes a run's publication on control, which the hub holds as the door's
// control connection from here, and answers it on the same stream: the door's name,
// link and token, or the refusal returned, the stream closed. A run resuming its name
// with its token keeps it, the connection it lost closed, within the resume window of
// the loss; from is the address it publishes from, which the per-address bound counts.
func (h *TunnelHub) Publish(control net.Conn, from string, req PublishRequest) (*PublishedDoor, error) {
	d, err := h.admit(control, from, req)
	var ans Published
	if err != nil {
		ans.Refuse(err)
	} else {
		ans = Published{ID: d.id, Link: h.link(d.id), Resume: d.resume}
		if h.web != nil {
			ans.WebLink = h.web(d.id)
		}
	}
	body, _ := json.Marshal(ans) // plain data cannot fail to encode
	_ = control.SetWriteDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	written := link.NewMessage(MsgSessionPublished, body).Encode(control)
	_ = control.SetWriteDeadline(time.Time{})
	if err == nil && written != nil {
		h.remove(d)
		err = written
	}
	if err != nil {
		_ = control.Close()
		return nil, err
	}
	return d, nil
}

// admit names the door, or says why not: a name is resumed only by the run that was
// issued it, while it holds it live or within the window of losing it.
func (h *TunnelHub) admit(control net.Conn, from string, req PublishRequest) (*PublishedDoor, error) {
	if len(req.Session) > MaxSessionName {
		return nil, &Refusal{Code: RefusalIdentity, Reason: "the door's session name is too long"}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(h.lost, func(_ string, l lostDoor) bool { return now.After(l.until) })
	id, resume, since := req.ID, req.Resume, now
	if id != "" || resume != "" {
		if !validTunnelID(id) {
			return nil, &Refusal{Code: RefusalIdentity, Reason: "a door's name is 16 hex characters"}
		}
		var held *listing
		switch old, live := h.doors[id]; {
		case live && old.resume == resume:
			_ = old.control.Close()
			delete(h.doors, id)
			held = old.listing
		case live:
			return nil, ErrDoorTaken
		default:
			l, ok := h.lost[id]
			if !ok || l.resume != resume {
				return nil, ErrNoDoorToResume
			}
			delete(h.lost, id)
			held = l.listing
		}
		if held != nil {
			since = held.since
		}
	}
	if len(h.doors) >= h.max {
		return nil, &Refusal{Code: RefusalFull, Reason: "this router carries as many doors as it accepts"}
	}
	if h.perAddress > 0 && from != "" && h.heldByLocked(from) >= h.perAddress {
		return nil, ErrDoorsPerAddress
	}
	var err error
	for id == "" || h.doors[id] != nil {
		if id, err = randomHex(8); err != nil {
			return nil, err
		}
	}
	if resume == "" {
		if resume, err = randomHex(16); err != nil {
			return nil, err
		}
	}
	d := &PublishedDoor{id: id, session: req.Session, resume: resume, from: from, control: control}
	if req.Game != nil {
		d.listing = &listing{game: *req.Game, public: req.Public, since: since}
	}
	h.doors[id] = d
	return d, nil
}

// heldByLocked counts the doors published from one address. Caller holds mu.
func (h *TunnelHub) heldByLocked(from string) int {
	n := 0
	for _, d := range h.doors {
		if d.from == from {
			n++
		}
	}
	return n
}

// Serve reads the door's control connection until it ends: keeps are answered, a
// host's report of its game kept, and a run silent past NetworkTunnelKeepLost is
// gone. The door is removed with it, for good where its run ended it, which it
// reports.
func (h *TunnelHub) Serve(d *PublishedDoor) (ended bool) {
	for open := true; open; {
		_ = d.control.SetReadDeadline(time.Now().Add(parameter.NetworkTunnelKeepLost))
		msg, err := link.DecodeWithin(d.control, MaxTunnelFrame)
		switch {
		case err != nil:
			open = false
		case msg.Type == MsgTunnelKeep:
			open = d.send(MsgTunnelKeep, nil) == nil
		case msg.Type == MsgTunnelState:
			var game GameState
			if json.Unmarshal(msg.Payload, &game) == nil {
				h.report(d, game)
			}
		case msg.Type == MsgTunnelEnd:
			h.mu.Lock()
			d.ended = true
			h.mu.Unlock()
			open, ended = false, true
		}
	}
	h.remove(d)
	_ = d.control.Close()
	return ended
}

// report keeps what a host's door said of its game; a relay's door lists none.
func (h *TunnelHub) report(d *PublishedDoor, game GameState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if d.listing != nil {
		d.listing.game = game
	}
}

// remove forgets d, unless its name was resumed by another connection since, keeping
// its name and token for the run to resume within the window, unless its run ended it.
func (h *TunnelHub) remove(d *PublishedDoor) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.doors[d.id] == d {
		delete(h.doors, d.id)
		if !d.ended {
			h.lost[d.id] = lostDoor{resume: d.resume, until: time.Now().Add(h.resumeWindow), listing: d.listing}
		}
	}
}

// Games lists the public routed games: each whose host holds its control connection,
// and each whose host is away, for as long as its name is kept for a resume.
func (h *TunnelHub) Games() []RoutedGame {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []RoutedGame
	for id, d := range h.doors {
		if l := d.listing; l != nil && l.public {
			out = append(out, RoutedGame{ID: id, Since: l.since, Game: l.game})
		}
	}
	now := time.Now()
	for id, lost := range h.lost {
		if l := lost.listing; l != nil && l.public && now.Before(lost.until) {
			out = append(out, RoutedGame{ID: id, Since: l.since, Game: l.game, Away: lost.until})
		}
	}
	return out
}

// Has reports a door published under id.
func (h *TunnelHub) Has(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.doors[id] != nil
}

// Away reports a routed game whose host is away, its name kept for it until the
// resume window ends.
func (h *TunnelHub) Away(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	lost, ok := h.lost[id]
	return ok && lost.listing != nil && time.Now().Before(lost.until)
}

// Game is what the door published under id last reported of its game, zero for a
// relay's door, whether one is published under id, and whether it is a routed game.
func (h *TunnelHub) Game(id string) (game GameState, door, routed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch d := h.doors[id]; {
	case d == nil:
		return GameState{}, false, false
	case d.listing == nil:
		return GameState{}, true, false
	default:
		return d.listing.game, true, true
	}
}

// Count is how many doors the hub carries.
func (h *TunnelHub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.doors)
}

// Open asks the door's run for a connection back and returns it with the name the
// run's door answers to, or ErrDoorUnanswered when none opened within timeout.
func (h *TunnelHub) Open(id string, timeout time.Duration) (net.Conn, string, error) {
	h.mu.Lock()
	d := h.doors[id]
	h.mu.Unlock()
	if d == nil {
		return nil, "", ErrNoDoor
	}
	ticket, err := randomHex(16)
	if err != nil {
		return nil, "", err
	}
	ch := make(chan net.Conn, 1)
	h.mu.Lock()
	h.waiting[ticket] = ch
	h.mu.Unlock()
	body, _ := json.Marshal(TunnelTicket{Ticket: ticket})
	if d.send(MsgTunnelOpen, body) != nil {
		h.forget(ticket, ch)
		_ = d.control.Close() // Serve removes it
		return nil, "", ErrDoorUnanswered
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case conn := <-ch:
		return conn, d.session, nil
	case <-timer.C:
		h.forget(ticket, ch)
		return nil, "", ErrDoorUnanswered
	}
}

// forget drops a ticket nobody waits on any more, closing a connection that arrived
// as the wait ran out; Accept hands one over under the same lock, so none is lost.
func (h *TunnelHub) forget(ticket string, ch chan net.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.waiting, ticket)
	select {
	case conn := <-ch:
		_ = conn.Close()
	default:
	}
}

// Accept hands a connection a run opened back to the dial its ticket names, and
// reports whether one waited for it; the caller closes one nobody did.
func (h *TunnelHub) Accept(conn net.Conn, ticket string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := h.waiting[ticket]
	if ch == nil {
		return false
	}
	delete(h.waiting, ticket)
	ch <- conn
	return true
}

// RefusePublish answers a publication the router turns away before the hub sees it.
func RefusePublish(conn net.Conn, cause error) {
	var ans Published
	ans.Refuse(cause)
	body, _ := json.Marshal(ans)
	_ = conn.SetWriteDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	_ = link.NewMessage(MsgSessionPublished, body).Encode(conn)
}

// DoorTunnel is a run's door published through a router. Run holds the control
// connection, publishing again with a growing wait when it drops and resuming its
// name, and serves each connection the router asks for.
type DoorTunnel struct {
	Router  string // the router's front door: host:port, or vifs://host:port under TLS
	Session string // the name this run's door answers to
	// Game is what a host's own door reports of its game, read on publishing and each
	// NetworkTunnelStateInterval after, sent when it changed: the door is then a routed
	// game, listed where Public. Nil publishes a relay's door.
	Game   func() GameState
	Public bool
	// Resumes is the name a run rebuilt in this one's place held, resumed within the
	// router's window; zero names a new door.
	Resumes DoorName
	// Dial opens a connection to the router; nil dials TCP, under TLS for vifs://.
	Dial func(addr string) (net.Conn, error)

	mu                    sync.Mutex
	id, resume, door, web string
	control               net.Conn // the control connection held now, nil between them
	writeMu               sync.Mutex
}

// Door is the link the router last named for this door, empty before one, and WebDoor
// the one a page joins it by, empty where the router has no browser route.
func (t *DoorTunnel) Door() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.door
}

func (t *DoorTunnel) WebDoor() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.web
}

// Held is the name this door holds and its token, for a run rebuilt in its place.
func (t *DoorTunnel) Held() DoorName {
	t.mu.Lock()
	defer t.mu.Unlock()
	return DoorName{ID: t.id, Resume: t.resume}
}

// End tells the router the door is over, so it forgets the name at once and a game
// it listed leaves the listing, rather than keeping both for a resume; the caller
// then ends Run. A door between control connections has nobody to tell.
func (t *DoorTunnel) End() {
	t.mu.Lock()
	conn := t.control
	t.mu.Unlock()
	if conn != nil {
		_ = t.send(conn, MsgTunnelEnd, nil)
	}
}

// Run publishes and serves until ctx ends. published is told the door's link on
// each publication, serve runs a door's handshake on each connection opened back,
// and lost is told why a control connection ended; each may be nil. A name the
// router no longer keeps is published anew; a refusal no retry helps ends Run, which
// returns it, and nil once ctx ended. It publishes again at a redial's pace (Redial),
// which starts over at a publication that held.
func (t *DoorTunnel) Run(ctx context.Context, published func(door string), serve func(net.Conn), lost func(error)) error {
	t.mu.Lock()
	if t.id == "" {
		t.id, t.resume = t.Resumes.ID, t.Resumes.Resume
	}
	t.mu.Unlock()
	var pace Redial
	for ctx.Err() == nil {
		err := t.hold(ctx, func(door string) {
			pace = Redial{}
			if published != nil {
				published(door)
			}
		}, serve)
		if ctx.Err() != nil {
			return nil
		}
		if lost != nil {
			lost(err)
		}
		if !t.forgot(err) && RetryOf(err) == RetryNever {
			return err
		}
		select {
		case <-time.After(pace.Next()):
		case <-ctx.Done():
			return nil
		}
	}
	return nil
}

// forgot drops a name the router would not resume, kept no longer or never this
// run's, so the next publication names a new door; false where none was named.
func (t *DoorTunnel) forgot(err error) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.id == "" || !errors.Is(err, ErrNoDoorToResume) {
		return false
	}
	t.id, t.resume = "", ""
	return true
}

// hold publishes on one control connection and serves it until it ends.
func (t *DoorTunnel) hold(ctx context.Context, published func(string), serve func(net.Conn)) error {
	conn, err := t.dial()
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	t.mu.Lock()
	req := PublishRequest{Session: t.Session, ID: t.id, Resume: t.resume, Public: t.Public}
	t.mu.Unlock()
	if t.Game != nil {
		game := t.Game()
		req.Game = &game
	}
	body, _ := json.Marshal(req)
	_ = conn.SetDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	if err := link.NewMessage(MsgSessionPublish, body).Encode(conn); err != nil {
		return err
	}
	msg, err := link.DecodeWithin(conn, MaxTunnelFrame)
	if err != nil {
		return err
	}
	var ans Published
	if msg.Type != MsgSessionPublished || json.Unmarshal(msg.Payload, &ans) != nil {
		return errors.New("the router answered with no publication")
	}
	if err := ans.Refused(); err != nil {
		return err
	}
	if !validTunnelID(ans.ID) || ans.Link == "" {
		return errors.New("the router named no door")
	}
	_ = conn.SetDeadline(time.Time{})
	t.mu.Lock()
	t.id, t.resume, t.door, t.web, t.control = ans.ID, ans.Resume, ans.Link, ans.WebLink, conn
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.control = nil
		t.mu.Unlock()
	}()
	if published != nil {
		published(ans.Link)
	}
	done := make(chan struct{})
	defer close(done)
	go t.keep(conn, req.Game, done)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(parameter.NetworkTunnelKeepLost))
		msg, err := link.DecodeWithin(conn, MaxTunnelFrame)
		if err != nil {
			return err
		}
		var ticket TunnelTicket
		if msg.Type != MsgTunnelOpen || json.Unmarshal(msg.Payload, &ticket) != nil || ticket.Ticket == "" {
			continue
		}
		go t.answer(ticket.Ticket, serve)
	}
}

// keep says the run is there until done, and reports a host's game whenever it
// changed from sent, the one it published with; a failed write ends the connection.
func (t *DoorTunnel) keep(conn net.Conn, sent *GameState, done <-chan struct{}) {
	keep := time.NewTicker(parameter.NetworkTunnelKeepInterval)
	defer keep.Stop()
	var report <-chan time.Time
	if sent != nil {
		read := time.NewTicker(parameter.NetworkTunnelStateInterval)
		defer read.Stop()
		report = read.C
	}
	for {
		var err error
		select {
		case <-keep.C:
			err = t.send(conn, MsgTunnelKeep, nil)
		case <-report:
			if game := t.Game(); game != *sent {
				body, _ := json.Marshal(game)
				err, sent = t.send(conn, MsgTunnelState, body), &game
			}
		case <-done:
			return
		}
		if err != nil {
			_ = conn.Close()
			return
		}
	}
}

// answer opens the connection back a ticket asks for and hands it to serve.
func (t *DoorTunnel) answer(ticket string, serve func(net.Conn)) {
	conn, err := t.dial()
	if err != nil {
		return
	}
	body, _ := json.Marshal(TunnelTicket{Ticket: ticket})
	_ = conn.SetWriteDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	if err := link.NewMessage(MsgTunnelAccept, body).Encode(conn); err != nil || serve == nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetWriteDeadline(time.Time{})
	serve(conn)
}

func (t *DoorTunnel) send(conn net.Conn, kind link.MessageType, payload []byte) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	err := link.NewMessage(kind, payload).Encode(conn)
	_ = conn.SetWriteDeadline(time.Time{})
	return err
}

func (t *DoorTunnel) dial() (net.Conn, error) {
	if t.Dial != nil {
		return t.Dial(t.Router)
	}
	cfg := link.DefaultConfig()
	cfg.ConnectTimeout = parameter.NetworkJoinConnectTimeout
	return link.Dial(t.Router, cfg)
}

// validTunnelID is a door's name as the router issues one: 16 hex characters.
func validTunnelID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 16 && err == nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
