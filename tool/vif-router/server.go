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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
)

const maxCreateBody = 1024

// listFresh is how long one reading of the fleet answers every list request. Each
// costs the API server four lists and every running pod a probe, which every open
// lobby page polling every few seconds would otherwise pay; listTimeout bounds it.
const (
	listFresh   = 2 * time.Second
	listTimeout = 10 * time.Second
)

type sessionAllocator interface {
	createSession(context.Context, sessionRequest) (session, error)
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
	ticketKeys   []string                  // the public keys the router's tickets verify under, current first
	accounts     *identityClient           // the identity service, forwarded to and asked; nil publishes no accounts
	unattributed atomic.Bool               // warned once that the edge sent no address
	creates      *network.AdmissionLimiter // per address, and per account under its own burst
	accountBurst int
	held         *holds     // the connections each session carries, both routes'; nil counts none
	announcer    *announcer // tells the sessions an operator's word; nil where no ticket key signs an order
	list         fleetList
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
	err      error
}

// CreateWait is the seconds until the caller's address may create again, absent
// while it may now: its own, so a lobby says so before a refused create would.
type sessionsResponse struct {
	Sessions   []session   `json:"sessions"`
	Limits     fleetLimits `json:"limits"`
	CreateWait int         `json:"create_wait_s,omitempty"`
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
		clientHeader: cfg.ClientAddressHeader, held: held}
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
		server.creates = network.NewAdmissionLimiterOf(window, cfg.ClientCreates)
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
		sessions, limits, err := s.fleet(r.Context())
		if err != nil {
			s.log.Error("list sessions", "error", err)
			writeAPIError(w, http.StatusBadGateway, "kubernetes_error", "Could not read sessions")
			return
		}
		// The address's budget alone: a list is read every few seconds, too often to
		// ask the identity service whose a sign-in is, so an account's own budget is
		// said by the create it refuses.
		wait := s.creates.WaitKey(network.AdmissionKey(s.clientAddr(r)))
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, sessionsResponse{Sessions: sessions, Limits: limits, CreateWait: seconds(wait)})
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
		key, holder := s.creator(r)
		if err := s.admitCreate(key); err != nil {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, seconds(s.creates.WaitKey(key)))))
			writeAPIError(w, http.StatusTooManyRequests, "create_budget",
				"This "+holder+" has created as many sessions as it may for now; join one or try again later")
			return
		}
		created, err := s.allocator.createSession(r.Context(), request)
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

// fleet is the last reading, aged to now, while it is fresh, and otherwise the
// reading under way, which the first request to need one starts.
func (s *apiServer) fleet(ctx context.Context) ([]session, fleetLimits, error) {
	l := &s.list
	l.mu.Lock()
	if age := time.Since(l.at); l.last != nil && age < listFresh {
		last := l.last
		l.mu.Unlock()
		return aged(last.sessions, age), last.limits, nil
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
		return aged(read.sessions, 0), read.limits, read.err
	case <-ctx.Done():
		return nil, fleetLimits{}, ctx.Err()
	}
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
		read.sessions = append(read.sessions, s.routedGames(time.Now())...)
	}
	if c := s.ceiling; c != nil {
		read.limits.Carried, read.limits.CarriedMax = c.used.Load(), c.max
		read.limits.PlayersRoom, read.limits.SpectatorsRoom = c.room(carryPlayer), c.room(carrySpectator)
		if read.limits.PlayersRoom == 0 {
			read.limits.DoorsMax = read.limits.Doors // a publication waits for room (tcpRouter.tunnel)
		}
	}
	for i := range read.sessions {
		row := &read.sessions[i]
		row.Spectators = s.audiences.watching(row.ID)
		// A dial past what the session is routed is refused whatever its own seats.
		if row.State.Ready && s.held.full(row.ID, s.held.most(row.Kind == kindRouted, row.State.Capacity)) {
			row.State.Ready, row.State.Reason = false, errRouteBusy.Reason
		}
	}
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

// routedGames are the public routed games as rows beside the pods, oldest first: each
// field a host reported is bounded, since a public page shows what an anonymous host
// wrote, and a row whose host is away is unroutable and has no feed, counting down
// the window its name is kept for it, its last report kept.
func (s *apiServer) routedGames(now time.Time) []session {
	games := s.tunnels.Games()
	rows := make([]session, 0, len(games))
	for _, g := range games {
		live := g.Away.IsZero()
		state := sessionHealth{Live: live, Ready: live && g.Game.Admits, Tick: min(g.Game.Tick, maxListedTick),
			Capacity: min(max(g.Game.Capacity, 0), parameter.MaxPlayers),
			Guests:   min(max(g.Game.Guests, 0), parameter.MaxPlayers)}
		state.Bots = min(max(g.Game.Bots, 0), state.Guests)
		for p := lifecycle.PhaseUnstarted; p <= lifecycle.PhaseExpired; p++ {
			if g.Game.Phase == p.String() {
				state.Phase = g.Game.Phase
			}
		}
		if sizePattern.MatchString(g.Game.Map) {
			state.Map = g.Game.Map
		}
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
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].CreatedAt == rows[j].CreatedAt {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].CreatedAt < rows[j].CreatedAt
	})
	return rows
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
// a bearer a native run sent over the site's TLS or the page's cookie, else the
// address the edge wrote; the holder is how a refusal names it.
func (s *apiServer) creator(r *http.Request) (key, holder string) {
	if who := s.accounts.whose(r.Context(), signInOfRequest(r)); who != nil && s.accountBurst > 0 {
		return "acct:" + who.ID, "account"
	}
	return network.AdmissionKey(s.clientAddr(r)), "address"
}

// admitCreate charges one create to key: an account under -account-creates, an
// address under -client-creates, both within the -first-join window.
func (s *apiServer) admitCreate(key string) error {
	if s.creates == nil {
		return nil
	}
	if strings.HasPrefix(key, "acct:") {
		return s.creates.AdmitKeyBurst(key, s.accountBurst)
	}
	return s.creates.AdmitKey(key)
}

// clientAddr is the player's address as the edge wrote it, nil when no header is
// configured or the request carries no single address. Nil charges no budget: keyed
// on the edge's own address, it would be one budget for every player.
func (s *apiServer) clientAddr(r *http.Request) net.Addr {
	if s.clientHeader == "" {
		return nil
	}
	if values := r.Header.Values(s.clientHeader); len(values) == 1 {
		if ip, err := netip.ParseAddr(strings.TrimSpace(values[0])); err == nil {
			return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip.Unmap(), 0))
		}
	}
	if !s.unattributed.Swap(true) {
		s.log.Warn("a request carried no client address; the edge's limits alone bound it",
			"header", s.clientHeader)
	}
	return nil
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

	// The server keeps a finite WriteTimeout for create/list/health responses.
	// Clear it only for this long-lived SSE response; request cancellation and
	// router shutdown still cancel the upstream request.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	s.logProxy.ServeHTTP(w, r)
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

// parseCreateRequest reads the optional session choices. An empty body and `{}` are
// both the deployment default, which is what every caller sent before there was
// anything to choose; an unknown field is refused rather than ignored, so a caller
// misspelling one is told instead of silently served a default.
func parseCreateRequest(r *http.Request) (sessionRequest, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxCreateBody+1))
	if err != nil {
		return sessionRequest{}, err
	}
	if len(data) > maxCreateBody {
		return sessionRequest{}, &requestBodyError{status: http.StatusRequestEntityTooLarge, code: "request_too_large", message: "Request body is too large"}
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return sessionRequest{}, nil
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return sessionRequest{}, &requestBodyError{status: http.StatusUnsupportedMediaType, code: "content_type", message: "Content-Type must be application/json"}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var request sessionRequest
	if err := decoder.Decode(&request); err != nil {
		return sessionRequest{}, fmt.Errorf("body is not a session request: %w", err)
	}
	if decoder.More() {
		return sessionRequest{}, fmt.Errorf("body carries more than one JSON value")
	}
	return request, nil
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
