package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

const maxCreateBody = 1024

// listFresh is how long one reading of the fleet answers every list request. Each
// costs the API server four lists and every running pod a probe, which every open
// lobby page polling every few seconds would otherwise pay; listTimeout bounds it.
const (
	listFresh   = 2 * time.Second
	listTimeout = 10 * time.Second
)

// logStreamCost is what one log stream is charged of the ceiling, its two
// connections' buffers and the proxy's copy, as read (doc/kubernetes-fleet.md §6),
// beside LogWisp's descriptor, the player's being its connection's (countConn);
// logStreamsEach is how many one address, an IPv6 one's /64, holds, and
// logStreamsShare the part of the ceiling, one in so many, all of them hold.
const logStreamCost, logStreamsEach, logStreamsShare = 88 << 10, 4, 16

// routedPage is how many routed games a list holds where it asks for no other
// count (limit), and routedPageMax the most it may ask for: the rest are read a page
// at a time, each after the last (next).
const routedPage, routedPageMax = 100, 200

type sessionAllocator interface {
	createSession(context.Context, sessionRequest, fleetLimits) (session, error)
	listSessions(context.Context) ([]session, error)
	sessionsRoom(context.Context) (int, error)
	routeSession(context.Context, string, network.AdmissionKind) (string, error)
	standing(string) bool
	limits() fleetLimits
	ready(context.Context) error
}

type apiServer struct {
	cfg       allocatorConfig    // what a routed game's row is reached by, as a pod's is
	tunnels   *network.TunnelHub // the doors runs publish, counted in the listing's limits; nil publishes none
	audiences *audiences         // the sessions being watched, counted in the listing; nil shows none
	ceiling   *ceiling           // the router's whole, read into the listing's limits; nil bounds nothing
	allocator sessionAllocator
	log       *slog.Logger
	logProxy  *httputil.ReverseProxy
	ws        *wsRouter
	mux       *http.ServeMux

	clientHeader string
	edge         []netip.Prefix            // the peers whose client-address header is believed; none believes any
	ticketKeys   []string                  // the public keys the router's tickets verify under, current first
	accounts     *identityClient           // the identity service, forwarded to and asked; nil publishes no accounts
	unattributed atomic.Bool               // warned once that a request named no address
	unbelieved   atomic.Bool               // warned once that one's named address was not believed
	creates      *network.AdmissionLimiter // per address, and per account under its own burst
	attempts     *network.AdmissionLimiter // per address, a create's asking, never given back
	accountBurst int
	held         *holds     // the connections each session carries, both routes'; nil counts none
	announcer    *announcer // tells the sessions an operator's word; nil where no ticket key signs an order
	list         fleetList
	// logs counts the log streams open, and those each address holds (handleLogs).
	logs struct {
		mu   sync.Mutex
		open int64
		from map[string]int
	}
	conns sync.Map // the API's connections charged a descriptor (countConn)
}

// fleetList is the latest reading of the fleet and the one replacing it, which
// every request arriving meanwhile waits on rather than starting its own.
type fleetList struct {
	mu   sync.Mutex
	at   time.Time
	last *fleetRead
	read *fleetRead
	gen  uint64 // a create's, so a reading begun before it is not kept
}

type fleetRead struct {
	done     chan struct{}
	gen      uint64
	sessions []session
	limits   fleetLimits
	next     uint64 // the place the next page of routed games is read after; 0 for no more
	err      error

	// bodies are the reading as a list answers it, encoded once for each whole
	// second of its age, less the caller's own create_wait_s and the closing brace.
	mu     sync.Mutex
	bodies [listFresh/time.Second + 1][]byte
}

// CreateWait is the seconds until the caller's address may create again, 0 while
// it may now: its own, so a lobby says so before a refused create would. Next is
// what the following page of routed games is asked after, absent with no more.
type sessionsResponse struct {
	Sessions   []session   `json:"sessions"`
	Limits     fleetLimits `json:"limits"`
	Next       string      `json:"next,omitempty"`
	CreateWait int         `json:"create_wait_s"`
}

type errorResponse struct {
	Error apiErrorResponse `json:"error"`
}

type apiErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func newAPIServer(allocator sessionAllocator, logger *slog.Logger, logStreamURL *url.URL, cfg allocatorConfig,
	held *holds, joins *network.AdmissionLimiter) *apiServer {
	server := &apiServer{cfg: cfg, allocator: allocator, log: logger, mux: http.NewServeMux(),
		clientHeader: cfg.ClientAddressHeader, held: held,
		attempts: network.NewSiteLimiter(parameter.NetworkAdmitWindow, parameter.NetworkAdmitBurst, keysMin)}
	server.logs.from = make(map[string]int)
	if logStreamURL != nil {
		server.logProxy = newLogStreamProxy(logStreamURL, logger)
	}
	if cfg.WebOrigin != "" {
		route := newTCPRouter(allocator, held, joins, logger)
		route.browser = true
		server.ws = &wsRouter{origin: cfg.WebOrigin, listed: cfg.ListedOrigins, route: route}
	}
	// A session nobody joins expires after -first-join, so this bounds how many of
	// the fleet's unclaimed sessions one address, or one account, can hold.
	if window, err := time.ParseDuration(cfg.Workload.FirstJoin); err == nil && cfg.ClientCreates > 0 {
		server.creates = network.NewSiteLimiter(window, cfg.ClientCreates, keysMin)
		server.accountBurst = cfg.AccountCreates
	}
	server.mux.HandleFunc("/healthz", server.handleHealth)
	server.mux.HandleFunc("/readyz", server.handleReady)
	server.mux.HandleFunc("/vif/api/sessions", server.handleSessions)
	server.mux.HandleFunc("/vif/api/logs", server.handleLogs)
	server.mux.HandleFunc("/vif/api/keys", server.handleKeys)
	server.mux.HandleFunc(wsRoutePrefix, server.handleSessionSocket)
	server.mux.HandleFunc("/admin/announce", server.handleAnnounce)
	server.mux.HandleFunc("/admin/drop", server.handleDrop)
	server.mux.HandleFunc("/admin/sessions", server.handleOperatorSessions)
	return server
}

// routeDoors lets the browser route place a stream on a door a run published, as
// the front door does; nil places on pods alone.
func (s *apiServer) routeDoors(tunnels *network.TunnelHub) {
	s.tunnels = tunnels
	if s.ws != nil {
		s.ws.route.tunnels = tunnels
	}
}

// showSessions has the browser route serve a dial that only watches from the
// audiences the front door serves; nil shows no session.
func (s *apiServer) showSessions(watched *audiences) {
	s.audiences = watched
	if s.ws != nil {
		s.ws.route.audiences = watched
	}
}

// carryUnder has the browser route charge what it carries to the ceiling the front
// door charges, and the listing say what is left of it; nil bounds nothing.
func (s *apiServer) carryUnder(whole *ceiling) {
	s.ceiling = whole
	if s.ws != nil {
		s.ws.route.ceiling = whole
	}
}

// waitIn has the browser route's sockets wait to speak in the room the front
// door's connections wait in; nil bounds none.
func (s *apiServer) waitIn(room *waiting) {
	if s.ws != nil {
		s.ws.route.waiting = room
	}
}

// admitWith has the browser route mint tickets under key as the front door does,
// and lists its public half; an empty key mints none.
func (s *apiServer) admitWith(key network.Key) {
	if !key.Valid() {
		return
	}
	s.ticketKeys = []string{key.ID()}
	if s.ws != nil {
		s.ws.route.ticket = key
	}
}

// behindEdge has the browser route name what its edge shows a dial, as the front door
// does what its own shows; nil names none.
func (s *apiServer) behindEdge(leaves *edgeLeaves) {
	if s.ws != nil {
		s.ws.route.edge = leaves
	}
}

// handleKeys lists the public keys the router's tickets verify under, the current
// first, for a host that admits the site's players by them (-admit ticket).
func (s *apiServer) handleKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, http.MethodGet+", "+http.MethodHead)
		return
	}
	if len(s.ticketKeys) == 0 {
		writeAPIError(w, http.StatusNotFound, "no_ticket_key", "This router signs no tickets")
		return
	}
	keys := make([]map[string]string, 0, len(s.ticketKeys))
	for _, k := range s.ticketKeys {
		keys = append(keys, map[string]string{"key": k})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.mux.ServeHTTP(w, r)
}

func (s *apiServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, http.MethodGet+", "+http.MethodHead)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, "ok\n")
	}
}

func (s *apiServer) handleReady(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, http.MethodGet+", "+http.MethodHead)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.allocator.ready(ctx); err != nil {
		s.log.Warn("readiness failed", "error", err)
		writeAPIError(w, http.StatusServiceUnavailable, "kubernetes_unavailable", "Kubernetes API is unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, "ok\n")
	}
}

func (s *apiServer) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		after, limit, paged, err := pageOf(r.URL.Query())
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", capitalize(err.Error()))
			return
		}
		read, age, err := s.fleet(r.Context())
		if err != nil {
			s.log.Error("list sessions", "error", err)
			writeAPIError(w, http.StatusBadGateway, "kubernetes_error", "Could not read sessions")
			return
		}
		// The address's budget alone: a list is read every few seconds, too often to
		// ask the identity service whose a sign-in is, so an account's own budget is
		// said by the create it refuses.
		from := s.clientAddr(r)
		wait := seconds(max(s.creates.Wait(from), s.attempts.Wait(from)))
		w.Header().Set("Cache-Control", "private, no-store")
		if !paged {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(append(strconv.AppendInt(append(read.body(age), `,"create_wait_s":`...), int64(wait), 10), "}\n"...))
			return
		}
		// A page asked for is the routed games after a place, the pods before the first.
		page := sessionsResponse{Limits: read.limits, CreateWait: wait}
		if after == 0 {
			page.Sessions = aged(slices.DeleteFunc(slices.Clone(read.sessions), func(row session) bool { return row.Kind == kindRouted }), age)
		}
		if s.tunnels != nil {
			rows, next := s.routedGames(time.Now(), after, limit)
			page.Sessions, page.Next = append(page.Sessions, s.carried(rows)...), cursor(next)
		}
		if page.Sessions == nil {
			page.Sessions = []session{}
		}
		writeJSON(w, http.StatusOK, page)
	case http.MethodPost:
		request, err := parseCreateRequest(r)
		if err != nil {
			var bodyErr *requestBodyError
			if errors.As(err, &bodyErr) {
				writeAPIError(w, bodyErr.status, bodyErr.code, bodyErr.message)
				return
			}
			writeAPIError(w, http.StatusBadRequest, "invalid_request",
				"Request body must be a JSON object naming only players, bots, log_level, scenario and size")
			return
		}
		// Counted whatever comes of it, ahead of what an attempt costs: a question to the
		// identity service, a reading of the fleet, a wait on createMu.
		from := s.clientAddr(r)
		if s.attempts.Admit(from) != nil {
			refuseCreate(w, s.attempts.Wait(from), "This address has asked for as many sessions as it may for now; try again later")
			return
		}
		read, _, err := s.fleet(r.Context())
		if err == nil && read.limits.SessionsRoom == 0 {
			err = errFleetFull
		}
		if err != nil {
			s.writeCreateError(w, err)
			return
		}
		key, holder := s.creator(r)
		if err := s.admitCreate(key); err != nil {
			refuseCreate(w, s.creates.WaitKey(key),
				"This "+holder+" has created as many sessions as it may for now; join one or try again later")
			return
		}
		created, err := s.allocator.createSession(r.Context(), request, read.limits)
		if err != nil {
			// Charged first, so one creator has one create under way; a refused one
			// started nothing and is given back, so a full fleet's retries cost none.
			if s.creates != nil && (errors.Is(err, errRequestRefused) || errors.Is(err, errFleetFull)) {
				s.creates.RefundKey(key)
			}
			s.writeCreateError(w, err)
			return
		}
		s.forgetFleet()
		s.log.Info("session created", "session", created.ID, "by", holder,
			"players", request.Players, "bots", request.Bots, "log_level", request.LogLevel,
			"scenario", request.Scenario, "size", request.Size)
		writeJSON(w, http.StatusCreated, created)
	default:
		methodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
}

// fleet is the last reading and its age in whole seconds while it is fresh, and
// otherwise the reading under way, which the first request to need one starts.
func (s *apiServer) fleet(ctx context.Context) (*fleetRead, time.Duration, error) {
	l := &s.list
	l.mu.Lock()
	if age := time.Since(l.at); l.last != nil && age < listFresh {
		last := l.last
		l.mu.Unlock()
		return last, age.Truncate(time.Second), nil
	}
	read := l.read
	if read == nil {
		read = &fleetRead{done: make(chan struct{}), gen: l.gen}
		l.read = read
		go s.readFleet(read)
	}
	l.mu.Unlock()
	select {
	case <-read.done:
		return read, 0, read.err
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
}

// body is the reading as a list with no page asked answers it, aged age, a whole
// number of seconds: encoded once for every request of that second, and ending short
// of the caller's own create_wait_s.
func (r *fleetRead) body(age time.Duration) []byte {
	i := min(int(age/time.Second), len(r.bodies)-1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bodies[i] == nil {
		whole, _ := json.Marshal(struct {
			Sessions []session   `json:"sessions"`
			Limits   fleetLimits `json:"limits"`
			Next     string      `json:"next,omitempty"`
		}{aged(r.sessions, age), r.limits, cursor(r.next)})
		r.bodies[i] = whole[:len(whole)-1]
	}
	return r.bodies[i]
}

// cursor is a place as a list names it in next, empty for none; pageOf reads what
// a list asks: the place its routed games come after, and how many of them.
func cursor(place uint64) string {
	if place == 0 {
		return ""
	}
	return strconv.FormatUint(place, 10)
}

func pageOf(q url.Values) (after uint64, limit int, paged bool, err error) {
	limit = routedPage
	if raw := q.Get("after"); raw != "" {
		if after, err = strconv.ParseUint(raw, 10, 64); err != nil || after == 0 {
			return 0, 0, false, errors.New("after is the next a list answered with")
		}
		paged = true
	}
	if raw := q.Get("limit"); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 || limit > routedPageMax {
			return 0, 0, false, fmt.Errorf("limit is a count of routed games from 1 to %d", routedPageMax)
		}
		paged = true
	}
	return after, limit, paged, nil
}

// readFleet reads for every request waiting on read, detached from each of them:
// the one that started it leaving must not cancel it for the rest.
func (s *apiServer) readFleet(read *fleetRead) {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	read.limits = s.allocator.limits()
	read.sessions, read.err = s.allocator.listSessions(ctx)
	if read.err == nil {
		read.limits.SessionsRoom, read.err = s.allocator.sessionsRoom(ctx)
	}
	cancel()
	if s.tunnels != nil {
		read.limits.Doors, read.limits.DoorsMax = s.tunnels.Count(), s.tunnels.Max()
		var rows []session
		rows, read.next = s.routedGames(time.Now(), 0, routedPage)
		read.sessions = append(read.sessions, rows...)
	}
	if c := s.ceiling; c != nil {
		read.limits.Carried, read.limits.CarriedMax = c.used.Load(), c.max.Load()
		read.limits.PlayersRoom, read.limits.SpectatorsRoom = c.room(carryPlayer), c.room(carrySpectator)
		if read.limits.PlayersRoom == 0 {
			read.limits.DoorsMax = read.limits.Doors // a publication waits for room (tcpRouter.tunnel)
		}
	}
	read.sessions = s.carried(read.sessions)
	l := &s.list
	l.mu.Lock()
	if l.read == read {
		l.read = nil
	}
	if read.err == nil && read.gen == l.gen {
		l.last, l.at = read, time.Now()
	}
	l.mu.Unlock()
	close(read.done)
}

// kindRouted is a routed game's row: a player's own host, reached through a door.
// maxListedTick bounds the tick a host reports to the largest integer a page reads
// exactly.
const (
	kindRouted    = "routed"
	maxListedTick = 1<<53 - 1
)

// carried marks each row with what the router carries of it: how many watch it,
// and unready once it holds every connection it is routed, whatever its own seats.
func (s *apiServer) carried(rows []session) []session {
	for i := range rows {
		row := &rows[i]
		row.Spectators = s.audiences.watching(row.ID)
		if row.State.Ready && s.held.full(row.ID, s.held.most(row.Kind == kindRouted, row.State.Capacity)) {
			row.State.Ready, row.State.Reason = false, errRouteBusy.Reason
		}
	}
	return rows
}

// routedGames are at most limit public routed games placed after a place, as rows
// beside the pods, oldest first, and the place the next page is read after, 0 for
// no more. Each field a host reported is bounded, since a public page shows what an
// anonymous host wrote, and a row whose host is away is unroutable and has no feed,
// counting down the window its name is kept for it, its last report kept.
func (s *apiServer) routedGames(now time.Time, after uint64, limit int) (rows []session, next uint64) {
	games, more := s.tunnels.GamesAfter(after, limit)
	if more {
		next = games[len(games)-1].Place
	}
	rows = make([]session, 0, len(games))
	for _, g := range games {
		live := g.Away.IsZero()
		state := sessionHealth{Live: live, Ready: live && g.Game.Admits, Tick: g.Game.Tick, Capacity: g.Game.Capacity,
			Guests: g.Game.Guests, Bots: g.Game.Bots, Phase: g.Game.Phase, Map: g.Game.Map}.bounded()
		if !live {
			state.Reason, state.ExpiresIn = "host away", max(g.Away.Sub(now), 0).Round(time.Second).String()
		}
		most := s.audiences.most(g.Game, true)
		row := session{ID: g.ID, Kind: kindRouted, JoinTarget: s.cfg.joinTarget(g.ID), DoorFingerprint: s.cfg.DoorFingerprint,
			WebSocketURL: s.cfg.webSocketURL(g.ID), CreatedAt: g.Since.UTC().Format(time.RFC3339), Routable: live,
			Watchable: live && most > 0, SpectatorsMax: most, State: state}
		if scenarioPattern.MatchString(g.Game.Scenario) {
			row.Scenario = g.Game.Scenario
		}
		rows = append(rows, row)
	}
	return rows, next
}

// forgetFleet drops a reading a create or a drop made stale, and keeps any under way
// from being kept, so the next list a page reads carries the session it was handed
// and no game the operator dropped.
func (s *apiServer) forgetFleet() {
	s.list.mu.Lock()
	s.list.gen++
	s.list.last, s.list.read = nil, nil
	s.list.mu.Unlock()
}

// aged is a reading as old as it is, each expiry counted down by its age: a page
// pins expires_in to its own clock as it receives it.
func aged(sessions []session, age time.Duration) []session {
	out := make([]session, len(sessions))
	copy(out, sessions)
	for i := range out {
		if left, err := time.ParseDuration(out[i].State.ExpiresIn); err == nil && age > 0 {
			out[i].State.ExpiresIn = max(left-age, 0).Round(time.Second).String()
		}
	}
	return out
}

// creator is what a create is charged to: the account the request's sign-in names,
// a bearer a native run sent over the site's TLS or the page's cookie, else its
// address (clientAddr); the holder is how a refusal names it.
func (s *apiServer) creator(r *http.Request) (key link.BudgetKey, holder string) {
	if who := s.accounts.whose(r.Context(), signInOf(r)); who != nil && s.accountBurst > 0 {
		return link.NameKey("acct:" + who.ID), "account"
	}
	return link.AddrKey(s.clientAddr(r)), "address"
}

// admitCreate charges one create to key: an account under -account-creates, an
// address under -client-creates, both within the -first-join window.
func (s *apiServer) admitCreate(key link.BudgetKey) error {
	if s.creates == nil {
		return nil
	}
	if strings.HasPrefix(key.String(), "acct:") {
		return s.creates.AdmitKeyBurst(key, s.accountBurst)
	}
	return s.creates.AdmitKey(key)
}

// clientAddr is the address a request's budgets count: the player's, else its peer's
// where the edge named nobody. It is nil, charging no budget, where no header is
// configured, since the peer may then be every player's edge, and for the node itself.
func (s *apiServer) clientAddr(r *http.Request) net.Addr {
	if s.clientHeader == "" {
		return nil
	}
	if from := s.playerAddr(r); from != nil || s.operator(r) {
		return from
	}
	if !s.unattributed.Swap(true) {
		s.log.Warn("a request named no client address; its peer's budgets bound it", "header", s.clientHeader)
	}
	return peerAddr(r)
}

// playerAddr is the player's own address: what the edge wrote, or the peer itself where
// it is not the edge. It is nil where the edge named no single one, and where no header
// is configured.
func (s *apiServer) playerAddr(r *http.Request) net.Addr {
	peer := peerAddr(r)
	switch values := r.Header.Values(s.clientHeader); {
	case s.clientHeader == "":
		return nil
	case !fromEdge(peer, s.edge):
		// Every player shares that peer's budgets if it is the edge, misnamed.
		if len(values) != 0 && !s.unbelieved.Swap(true) {
			s.log.Warn("a client address from a peer that is not the edge; the peer's budgets bound it",
				"header", s.clientHeader, "peer", r.RemoteAddr)
		}
		return peer
	case len(values) == 1:
		if ip, err := netip.ParseAddr(strings.TrimSpace(values[0])); err == nil {
			return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip.Unmap(), 0))
		}
	}
	return nil
}

// peerAddr is the address a request came from, nil for none.
func peerAddr(r *http.Request) net.Addr {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return nil
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port()))
}

func (s *apiServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, http.MethodGet+", "+http.MethodHead)
		return
	}
	if s.logProxy == nil {
		writeAPIError(w, http.StatusNotImplemented, "log_stream_not_configured", "The LogWisp stream is not configured")
		return
	}

	// Successful responses must retain LogWisp's cache and stream headers rather
	// than the router's finite-API defaults.
	w.Header().Del("Cache-Control")
	w.Header().Del("X-Content-Type-Options")

	// A HEAD names the route, and this route is only a body. Upstream refuses one
	// because the client it would register never reads, so the probe is answered
	// here without opening a stream. A GET is what reports availability.
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		return
	}

	// A stream is held for its whole life: a player's address holds its share of them,
	// and each is charged to the ceiling the players' connections are. One the edge named
	// nobody on is no address's share, since the edge's own would be every player's.
	from := network.AdmissionKey(s.playerAddr(r))
	s.logs.mu.Lock()
	if from != "" && s.logs.from[from] >= logStreamsEach {
		s.logs.mu.Unlock()
		writeAPIError(w, http.StatusTooManyRequests, "log_streams", "This address has as many log streams open as it may")
		return
	}
	charged, ok, held := func() {}, true, s.logs.open+1
	if c := s.ceiling; c != nil { // a share of both its bounds, a stream's connection and LogWisp's
		ok = held*logStreamCost <= c.max.Load()/logStreamsShare && 2*held <= c.files.Load()/logStreamsShare
	}
	if ok {
		charged, ok = s.ceiling.charge(logStreamCost, 1)
	}
	if !ok {
		s.logs.mu.Unlock()
		w.Header().Set("Retry-After", "10")
		writeAPIError(w, http.StatusServiceUnavailable, "router_full", "This router carries all it can; try again later")
		return
	}
	s.logs.open++
	if from != "" {
		s.logs.from[from]++
	}
	s.logs.mu.Unlock()
	defer func() {
		charged()
		s.logs.mu.Lock()
		defer s.logs.mu.Unlock()
		s.logs.open--
		if from == "" {
			return
		}
		if s.logs.from[from]--; s.logs.from[from] <= 0 {
			delete(s.logs.from, from)
		}
	}()

	// The server's WriteTimeout bounds a response that ends, and this one is held as
	// long as it is read: each write is given its own time.
	stream := stallBoundedStream{w, http.NewResponseController(w)}
	s.logProxy.ServeHTTP(stream, r)
	stream.renew() // for the end the server writes
}

// countConn is the API server's ConnState: a connection holds one of the ceiling's
// descriptors, and no bytes, until it closes or the browser route takes it over, which
// charges it as a player's; one past them is closed.
func (s *apiServer) countConn(conn net.Conn, state http.ConnState) {
	if s.ceiling == nil {
		return
	}
	switch state {
	case http.StateNew:
		if !reserve(&s.ceiling.open, &s.ceiling.files, 1) {
			_ = conn.Close()
			return
		}
		s.conns.Store(conn, struct{}{})
	case http.StateClosed, http.StateHijacked:
		if _, counted := s.conns.LoadAndDelete(conn); counted {
			s.ceiling.open.Add(-1)
		}
	}
}

// refuseCreate turns away a create past a budget, which has wait left to run.
func refuseCreate(w http.ResponseWriter, wait time.Duration, message string) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, seconds(wait))))
	writeAPIError(w, http.StatusTooManyRequests, "create_budget", message)
}

func (s *apiServer) writeCreateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRequestRefused):
		// The bound is what the caller needs, and it is the same bound the session
		// list advertises, so stating it tells an anonymous caller nothing new.
		writeAPIError(w, http.StatusBadRequest, "invalid_request", capitalize(unwrapRefusal(err)))
	case errors.Is(err, errFleetFull):
		w.Header().Set("Retry-After", "10")
		writeAPIError(w, http.StatusServiceUnavailable, "fleet_full", "The fleet is full")
	case errors.Is(err, errSessionNotReady):
		s.log.Error("session readiness failed", "error", err)
		writeAPIError(w, http.StatusGatewayTimeout, "session_not_ready", "The session did not become ready and was removed")
	case errors.Is(err, context.Canceled):
		s.log.Info("session request canceled")
		writeAPIError(w, http.StatusRequestTimeout, "request_canceled", "The request was canceled and the session was removed")
	default:
		s.log.Error("create session", "error", err)
		writeAPIError(w, http.StatusBadGateway, "kubernetes_error", "Could not create the session")
	}
}

type requestBodyError struct {
	status  int
	code    string
	message string
}

func (e *requestBodyError) Error() string { return e.message }

// parseCreateRequest reads the optional session choices. An empty body and `{}` are both
// the deployment default; an unknown field is refused rather than ignored, so a caller
// misspelling one is told instead of silently served a default.
func parseCreateRequest(r *http.Request) (sessionRequest, error) {
	var request sessionRequest
	err := decodeBody(r, &request)
	switch {
	case errors.Is(err, io.EOF):
		return sessionRequest{}, nil
	case errors.As(err, new(*requestBodyError)):
		return sessionRequest{}, err
	}
	mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaErr != nil || mediaType != "application/json" {
		return sessionRequest{}, &requestBodyError{status: http.StatusUnsupportedMediaType, code: "content_type", message: "Content-Type must be application/json"}
	}
	return request, err
}

// decodeBody reads r's body, maxCreateBody at most, into v as one JSON object naming
// only v's fields and followed by nothing; one with nothing in it is io.EOF.
func decodeBody(r *http.Request, v any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxCreateBody+1))
	if err != nil {
		return err
	}
	if len(data) > maxCreateBody {
		return &requestBodyError{status: http.StatusRequestEntityTooLarge, code: "request_too_large", message: "Request body is too large"}
	}
	if data = bytes.TrimSpace(data); len(data) > 0 && data[0] != '{' {
		return errors.New("body is not a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("body carries more than one JSON object")
	}
	return nil
}

// unwrapRefusal drops the sentinel prefix so the reason reaches the caller without
// the wrapper it was matched on.
func unwrapRefusal(err error) string {
	return strings.TrimPrefix(err.Error(), errRequestRefused.Error()+": ")
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorResponse{Error: apiErrorResponse{Code: code, Message: message}})
}

// seconds is a wait in whole seconds, rounded up.
func seconds(wait time.Duration) int {
	return int((max(wait, 0) + time.Second - 1) / time.Second)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
