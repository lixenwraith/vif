package network

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// A door published through a router: the run holds a control connection to the
// router's front door, is named and handed the link it is reached at, and takes a
// stream on that connection for each dial placed on the name (mux.go), spliced to
// the dialer; a host's own door is a routed game, which reports its game there.
// TunnelHub is the router's half, DoorTunnel the run's; see doc/multi-player.md §5.6.

// MaxTunnelFrame bounds the payload of a tunnel frame that carries no stream's
// bytes: a publication's name, two tokens and its game, each bounded, or a link.
// MaxGameScenario bounds the scenario a game names, a longer one reported as none.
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
	// Protocol is the run's ProtocolVersion: the door's streams are frames the run
	// and its router share, so a front door refuses a run of another (PublishedBy).
	Protocol uint32 `json:"protocol,omitempty"`
}

// PublishedBy refuses a publication from a run of another protocol than this
// build's, for good: its door would publish and then take no dial.
func (req PublishRequest) PublishedBy() error {
	if req.Protocol != ProtocolVersion {
		return &Refusal{Code: RefusalIdentity, Reason: fmt.Sprintf(
			"another build: the router speaks protocol %d and this run %d", ProtocolVersion, req.Protocol)}
	}
	return nil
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

// ErrDoorUnanswered is a dial placed on a door whose run took no stream for it in
// time, which a dialer may retry: the run may be slow, or gone unnoticed yet.
var ErrDoorUnanswered = errors.New("the door did not open in time")

// ErrHostAway refuses a dial on a routed game whose host is away, its name kept for it
// within NetworkTunnelResumeWindow, or whose door does not open for a watch: a viewer
// dials it again for as long as it is told so.
var ErrHostAway = &Refusal{Code: RefusalAway, Reason: "the game's host is away"}

// ErrDoorTaken refuses a run resuming a name another run holds live.
var ErrDoorTaken = &Refusal{Code: RefusalIdentity, Reason: "this door is published by another run"}

// ErrNoDoor is a name no door is published under.
var ErrNoDoor = errors.New("no door is published under this name")

// ErrNoDoorToResume refuses a run resuming a name this router never issued, a pod's or
// anyone's, one it issued longer ago than NetworkTunnelResumeWindow, or, for a game, a
// relay's door: the run publishes anew.
var ErrNoDoorToResume = &Refusal{Code: RefusalIdentity, Reason: "no door of this name was published here to resume"}

// ErrDoorDropped refuses a run resuming a name the router's operator dropped
// (TunnelHub.Drop), for good: no ErrNoDoorToResume, which its run publishes anew on.
var ErrDoorDropped = &Refusal{Code: RefusalDropped, Reason: "the site closed this game"}

// ErrDoorsPerAddress refuses a publication from an address holding as many doors as
// one may.
var ErrDoorsPerAddress = &Refusal{Code: RefusalFull, Reason: "this address publishes as many doors as it may"}

// ErrDoorFull refuses a dial on a door carrying as many streams as one may
// (NetworkTunnelStreams).
var ErrDoorFull = &Refusal{Code: RefusalFull, Reason: "this door carries as many connections as it may"}

// PublishedDoor is one door a router carries: its name, the name its run answers
// to, its token, the address it was published from and the control connection the
// run holds, which carries its dials. n is the number a router's records name it by,
// kept through a resume: its name joins a private game or reaches a player's run.
type PublishedDoor struct {
	id, session, resume, from string
	n                         uint64
	mux                       *mux
	listing                   *listing // the routed game a host's door is, nil for a relay's; the hub's mu
}

// listing is a routed game as the hub holds it: its door's name, what its host last
// reported, whether it is listed, when its name was first published, kept across
// resumes, and its place among the games listed, 0 before it is public. gone marks
// one whose name is kept no longer.
type listing struct {
	id     string
	game   GameState
	public bool
	since  time.Time
	place  uint64
	gone   bool
}

// lostDoor is a door whose control connection went: its token, for the run that held
// it to resume the name by until a deadline, the address it was published from, and the
// routed game it was, listed as its host away meanwhile. Dropped, it lists none and its
// name is kept to refuse that run.
type lostDoor struct {
	resume, from string
	n            uint64
	until        time.Time
	listing      *listing
	dropped      bool
}

// RoutedGame is a public routed game the hub lists: its door's name, when that was
// first published and what its host last reported; Away, while the host is away,
// until when its name is kept for it, zero while its control connection holds.
// Place orders the games listed, the oldest first, and is what a page is read after.
type RoutedGame struct {
	ID    string
	Since time.Time
	Game  GameState
	Away  time.Time
	Place uint64
}

// ID is the door's name, from the pods' identifier space.
func (d *PublishedDoor) ID() string { return d.id }

// Number is what a router's records name the door by in place of its name.
func (d *PublishedDoor) Number() uint64 { return d.n }

// TunnelHub is a router's registry of the doors published through it.
type TunnelHub struct {
	link, web    func(id string) string // a door's link at the front door, and on the browser route
	max          int
	perAddress   int // doors one address may hold at once; 0 for no bound
	resumeWindow time.Duration
	dropGrace    time.Duration // NetworkTunnelDropGrace, a test's to shorten

	mu       sync.Mutex
	numbered uint64 // the last door's number
	doors    map[string]*PublishedDoor
	held     map[string]int // the doors each address holds
	// lost keeps the name and token of each door whose control connection went, for
	// the run that held it to resume within the window; a name never issued here, a
	// pod's or anyone's, is nobody's to take. Each is due in the order it was lost
	// (losses), so none is swept.
	lost   map[string]lostDoor
	losses []lossDue
	// listed are the games ever public in the order they first were, placed their
	// last place, and dead how many of them are gone, dropped once they are half.
	listed []*listing
	placed uint64
	dead   int
}

// lossDue is when a lost door's name stops being kept.
type lossDue struct {
	id    string
	until time.Time
}

// lostKept is the fewest lost doors' names a hub keeps, however few doors it carries.
const lostKept = 64

// NewTunnelHub carries at most max doors, perAddress of them from one address, each
// reached at link(id).
func NewTunnelHub(link func(id string) string, max, perAddress int) *TunnelHub {
	return &TunnelHub{link: link, max: max, perAddress: perAddress, resumeWindow: parameter.NetworkTunnelResumeWindow,
		dropGrace: parameter.NetworkTunnelDropGrace,
		doors:     make(map[string]*PublishedDoor), held: make(map[string]int), lost: make(map[string]lostDoor)}
}

// Max is how many doors the hub carries at most, and SetMax sets it: doors past a
// lower bound stay until they end, and none is published meanwhile.
func (h *TunnelHub) Max() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.max
}

func (h *TunnelHub) SetMax(max int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.max = max
}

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
	if err == nil {
		d.mux.write.Unlock() // held since the door was named (admit)
		if err = written; err != nil {
			h.remove(d, false)
		}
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
	h.expire(now)
	id, resume, since, n := req.ID, req.Resume, now, uint64(0)
	// What a resume takes up: the door its run still holds live, or a lost one's name.
	var old *PublishedDoor
	var game *listing
	if id != "" || resume != "" {
		if !validTunnelID(id) {
			return nil, &Refusal{Code: RefusalIdentity, Reason: "a door's name is 16 hex characters"}
		}
		switch d, live := h.doors[id]; {
		case live && sameToken(d.resume, resume):
			old, game, n = d, d.listing, d.n
		case live:
			return nil, ErrDoorTaken
		default:
			l, ok := h.lost[id]
			if !ok || !sameToken(l.resume, resume) {
				return nil, ErrNoDoorToResume
			}
			if l.dropped {
				return nil, ErrDoorDropped
			}
			game, n = l.listing, l.n
		}
		// A new game costs its address a create and a resume a join, so a relay's door,
		// published for a join, is none a game takes up.
		if req.Game != nil && game == nil {
			return nil, ErrNoDoorToResume
		}
		if game != nil {
			since = game.since
		}
	}
	// Refused before anything is given up, so a run turned away keeps its name.
	carried, own := len(h.doors), h.held[from]
	if old != nil {
		carried--
		if old.from == from {
			own--
		}
	}
	if carried >= h.max {
		return nil, &Refusal{Code: RefusalFull, Reason: "this router carries as many doors as it accepts"}
	}
	if h.perAddress > 0 && from != "" && own >= h.perAddress {
		return nil, ErrDoorsPerAddress
	}
	if old != nil {
		_ = old.mux.fail(net.ErrClosed)
		h.drop(old)
	}
	delete(h.lost, id)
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
	if n == 0 {
		h.numbered++
		n = h.numbered
	}
	d := &PublishedDoor{id: id, session: req.Session, resume: resume, from: from, n: n, mux: newMux(control)}
	switch {
	case req.Game == nil:
		h.unlist(game)
	case game != nil:
		game.game, game.public, d.listing = *req.Game, req.Public, game
	default:
		d.listing = &listing{id: id, game: *req.Game, public: req.Public, since: since}
	}
	h.list(d.listing)
	// The writer is held until the door's answer is written (Publish): a dial placed
	// on a name its run resumes opens no stream ahead of it.
	d.mux.write.Lock()
	h.doors[id] = d
	h.held[from]++
	return d, nil
}

// drop takes d out of the doors carried. Caller holds mu.
func (h *TunnelHub) drop(d *PublishedDoor) {
	delete(h.doors, d.id)
	if h.held[d.from]--; h.held[d.from] <= 0 {
		delete(h.held, d.from)
	}
}

// sameToken compares a door's token with one a run shows, in the same time whatever it shows.
func sameToken(held, shown string) bool {
	return subtle.ConstantTimeCompare([]byte(held), []byte(shown)) == 1
}

// lose keeps a door's name for its run to resume, and no more names than the doors the
// hub carries, lostKept at least: past that its address's own give way, the oldest first,
// so one that loses doors in turn ages out no other's, and where it holds no other the
// one lost longest of all. Caller holds mu.
func (h *TunnelHub) lose(id string, l lostDoor) {
	if old, ok := h.lost[id]; ok && old.listing != l.listing {
		h.unlist(old.listing)
	}
	h.lost[id] = l
	if most := max(h.max, lostKept); len(h.lost) > most {
		h.losses = slices.DeleteFunc(h.losses, func(due lossDue) bool {
			own := len(h.lost) > most && h.lost[due.id].from == l.from
			if own {
				h.forget(due)
			}
			return own
		})
		for len(h.lost) > most && len(h.losses) > 0 {
			h.forget(h.losses[0])
			h.losses = h.losses[1:]
		}
	}
	h.losses = append(h.losses, lossDue{id, l.until})
}

// expire forgets each lost door whose window has passed, and passes over a loss
// its name was lost anew or resumed after. Caller holds mu.
func (h *TunnelHub) expire(now time.Time) {
	for len(h.losses) > 0 {
		due := h.losses[0]
		if l, ok := h.lost[due.id]; ok && l.until.Equal(due.until) && now.Before(due.until) {
			return
		}
		h.forget(due)
		h.losses = h.losses[1:]
	}
}

// forget drops the lost door due is for, unless its name was lost anew since.
// Caller holds mu.
func (h *TunnelHub) forget(due lossDue) {
	if l, ok := h.lost[due.id]; ok && l.until.Equal(due.until) {
		delete(h.lost, due.id)
		h.unlist(l.listing)
	}
}

// list gives a public game its place among those listed, once. Caller holds mu.
func (h *TunnelHub) list(l *listing) {
	if l != nil && l.public && l.place == 0 {
		h.placed++
		l.place = h.placed
		h.listed = append(h.listed, l)
	}
}

// unlist marks a game whose name is kept no longer, and drops the gone from the
// listed once they are half of them. Caller holds mu.
func (h *TunnelHub) unlist(l *listing) {
	if l == nil || l.gone {
		return
	}
	if l.gone = true; l.place == 0 {
		return
	}
	if h.dead++; h.dead > len(h.listed)/2 {
		h.listed = slices.DeleteFunc(h.listed, func(l *listing) bool { return l.gone })
		h.dead = 0
	}
}

// Serve reads the door's control connection until it ends, its streams with it:
// keeps are answered, a host's report of its game kept, and a run silent past
// NetworkTunnelKeepLost is gone. The door is removed with it, for good where its
// run ended it, which it reports.
func (h *TunnelHub) Serve(d *PublishedDoor) (ended bool) {
	defer h.remove(d, false)
	_ = d.mux.serve(func(msg *link.Message) error {
		switch msg.Type {
		case MsgTunnelKeep:
			d.mux.owe(MsgTunnelKeep, 0)
		case MsgTunnelState:
			var game GameState
			if json.Unmarshal(msg.Payload, &game) == nil {
				h.report(d, game)
			}
		case MsgTunnelEnd:
			ended = true
			h.remove(d, true) // before the connection closes, which its run waits for
			return errDoorEnded
		}
		return nil
	}, nil)
	return ended
}

// errDoorEnded ends the control connection of a door its run ended, whose streams'
// dialers still read what each was sent.
var errDoorEnded = errors.New("the run ended its door")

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
func (h *TunnelHub) remove(d *PublishedDoor, ended bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.doors[d.id] != d {
		return
	}
	h.drop(d)
	if ended {
		h.unlist(d.listing)
		return
	}
	h.lose(d.id, lostDoor{resume: d.resume, from: d.from, n: d.n, until: time.Now().Add(h.resumeWindow), listing: d.listing})
}

// Games lists every public routed game, the oldest first (GamesAfter).
func (h *TunnelHub) Games() []RoutedGame {
	games, _ := h.GamesAfter(0, math.MaxInt)
	return games
}

// GamesAfter lists at most limit public routed games placed after a place, 0 for
// the first, the oldest first: each whose host holds its control connection, and
// each whose host is away, for as long as its name is kept for a resume. more says
// others follow the last, which the next page is read after.
func (h *TunnelHub) GamesAfter(after uint64, limit int) (games []RoutedGame, more bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.expire(time.Now())
	from, _ := slices.BinarySearchFunc(h.listed, after+1, func(l *listing, place uint64) int { return cmp.Compare(l.place, place) })
	for _, l := range h.listed[from:] {
		if l.gone || !l.public {
			continue
		}
		g := RoutedGame{ID: l.id, Since: l.since, Game: l.game, Place: l.place}
		if h.doors[l.id] == nil {
			g.Away = h.lost[l.id].until
		}
		if len(games) == limit {
			return games, true
		}
		games = append(games, g)
	}
	return games, false
}

// Say tells each routed game's run a line for everyone in its game, or the one
// published under only, and reports how many it told; a relay's door has no game.
func (h *TunnelHub) Say(text, only string) (told int) {
	h.mu.Lock()
	var games []*PublishedDoor
	for id, d := range h.doors {
		if d.listing != nil && (only == "" || only == id) {
			games = append(games, d)
		}
	}
	h.mu.Unlock()
	for _, d := range games {
		if d.mux.send(MsgTunnelSay, nil, []byte(text)) == nil {
			told++
		}
	}
	return told
}

// Drop ends the door published under id for good, its host there or away, and
// reports whether the hub held one: a routed game's run is told text first, where
// given, its control connection closes, every stream with it, and the name is kept
// through the resume window only to refuse the run that resumes it (ErrDoorDropped).
func (h *TunnelHub) Drop(id, text string) bool {
	h.mu.Lock()
	now := time.Now()
	d, lost := h.doors[id], h.lost[id]
	held := lost.resume != "" && !lost.dropped && now.Before(lost.until)
	if d != nil {
		held, lost = true, lostDoor{resume: d.resume, from: d.from, n: d.n}
		h.drop(d)
		h.unlist(d.listing)
	}
	if held {
		h.lose(id, lostDoor{resume: lost.resume, from: lost.from, n: lost.n, until: now.Add(h.resumeWindow), dropped: true})
	}
	game := d != nil && d.listing != nil
	h.mu.Unlock()
	if d == nil {
		return held
	}
	// Told, the host says the line to its game on the streams this door carries: they
	// stay up for the grace, the name already gone, so the players read it too.
	if game && text != "" && d.mux.send(MsgTunnelSay, nil, []byte(text)) == nil {
		time.Sleep(h.dropGrace) // [wall] a link wait
	}
	_ = d.mux.fail(net.ErrClosed)
	return true
}

// Number is the number of the door published under id, its host there, away or
// dropped, zero for a name the hub holds no door under; a nil hub holds none.
func (h *TunnelHub) Number(id string) uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if d := h.doors[id]; d != nil {
		return d.n
	}
	return h.lost[id].n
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

// Open opens a stream to the door's run and returns it with the name the run's door
// answers to: ErrDoorUnanswered where the run took none within timeout, ErrDoorFull
// past the streams a door carries at once. leaves are the certificates the route its dial
// came by shows, MaxLeaves at most, which the door's question then names.
func (h *TunnelHub) Open(id string, timeout time.Duration, leaves ...[]byte) (net.Conn, string, error) {
	h.mu.Lock()
	d := h.doors[id]
	h.mu.Unlock()
	if d == nil {
		return nil, "", ErrNoDoor
	}
	s, err := d.mux.open(timeout, leaves...)
	if err != nil {
		return nil, "", err
	}
	return s, d.session, nil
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
// name, and serves each stream the router opens on it.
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
	// Dial opens a connection to the router; nil dials TCP, under TLS for vifs://, by
	// Trust, what the run's -ca names, else by DoorPin where the site of the session this
	// run joined named that router's door.
	Dial    func(addr string) (net.Conn, error)
	Trust   *tls.Config
	DoorPin link.DoorPin
	// Said is told each line the router says to everyone in this door's game
	// (TunnelHub.Say), on the control connection's reader: it returns at once.
	Said func(text string)

	mu                    sync.Mutex
	id, resume, door, web string

	over atomic.Bool // its run ended it (End)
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

// End says the door is over for good, so the router forgets the name at once and a
// game it listed leaves the listing, rather than keeping both for a resume: the caller
// ends Run next, which tells the router (release). A door between control connections
// has nobody to tell.
func (t *DoorTunnel) End() { t.over.Store(true) }

// Run publishes and serves until ctx ends, and where End came first until the router
// closed the door, NetworkTunnelEndWait at most. published is told the door's link on
// each publication, serve runs a door's handshake on each stream the router opens,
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
			// Refused for good, the door is no longer this run's to name
			t.mu.Lock()
			t.door, t.web = "", ""
			t.mu.Unlock()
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

// hold publishes on one control connection and serves it until it ends, each
// stream the router opened on it ending with it.
func (t *DoorTunnel) hold(ctx context.Context, published func(string), serve func(net.Conn)) error {
	conn, err := t.dial()
	if err != nil {
		return err
	}
	m := newMux(conn)
	defer m.fail(net.ErrClosed)
	defer context.AfterFunc(ctx, func() { t.release(m) })()
	t.mu.Lock()
	req := PublishRequest{Session: t.Session, ID: t.id, Resume: t.resume, Public: t.Public, Protocol: ProtocolVersion}
	t.mu.Unlock()
	if t.Game != nil {
		game := t.Game()
		req.Game = &game
	}
	body, _ := json.Marshal(req)
	_ = conn.SetReadDeadline(time.Now().Add(parameter.NetworkTunnelOpenTimeout))
	if err := m.send(MsgSessionPublish, nil, body); err != nil {
		return m.fail(err) // why the write failed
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
	if _, err := link.ParseEndpoint(ans.Link); err != nil || !validTunnelID(ans.ID) {
		return errors.New("the router named no door")
	}
	if _, err := link.ParseEndpoint(ans.WebLink); err != nil {
		ans.WebLink = "" // none, or none a page could dial
	}
	t.mu.Lock()
	t.id, t.resume, t.door, t.web = ans.ID, ans.Resume, ans.Link, ans.WebLink
	t.mu.Unlock()
	if published != nil && ctx.Err() == nil {
		published(ans.Link)
	}
	go t.keep(ctx, m, req.Game)
	if serve == nil {
		serve = func(conn net.Conn) { _ = conn.Close() }
	}
	return m.serve(func(msg *link.Message) error {
		if msg.Type == MsgTunnelSay && t.Said != nil && len(msg.Payload) <= parameter.SessionAnnounceMax {
			t.Said(string(msg.Payload))
		}
		return nil
	}, serve)
}

// release ends the control connection as Run's context does: at once, or where the run
// ended the door (End) once the router, told so, closed it, the reader reading on, since
// a close over unread bytes would reset it and drop what is still to be sent. The
// streams end first, each with what its holder still sends; one bound holds both waits.
func (t *DoorTunnel) release(m *mux) {
	defer m.fail(net.ErrClosed)
	if !t.over.Load() {
		return
	}
	bound, cancel := context.WithTimeout(context.Background(), parameter.NetworkTunnelEndWait)
	defer cancel()
	select {
	case <-m.finish():
	case <-m.done:
	case <-bound.Done():
	}
	_ = m.send(MsgTunnelEnd, nil, nil)
	select {
	case <-m.done:
	case <-bound.Done():
	}
}

// keep says the run is there until ctx or the connection ends, and reports a host's
// game whenever it changed from sent, the one it published with; a write that fails
// ends the connection.
func (t *DoorTunnel) keep(ctx context.Context, m *mux, sent *GameState) {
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
			err = m.send(MsgTunnelKeep, nil, nil)
		case <-report:
			if game := t.Game(); game != *sent {
				body, _ := json.Marshal(game)
				err, sent = m.send(MsgTunnelState, nil, body), &game
			}
		case <-ctx.Done():
			return
		case <-m.done:
			return
		}
		if err != nil {
			return
		}
	}
}

func (t *DoorTunnel) dial() (net.Conn, error) {
	if t.Dial != nil {
		return t.Dial(t.Router)
	}
	cfg := link.DefaultConfig()
	cfg.ConnectTimeout, cfg.TLS, cfg.DoorPin = parameter.NetworkJoinConnectTimeout, t.Trust, t.DoorPin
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
