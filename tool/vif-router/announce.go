package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
)

// endLeads are how long ahead of the end its Job's deadline sets a session is told
// of it, and announcePoll how often the router looks for one to tell.
var endLeads = []time.Duration{5 * time.Minute, time.Minute}

const announcePoll = 5 * time.Second

// announceAtOnce is how many sessions are told a line at once: a pass, announcePoll
// long, reaches all of the largest fleet though half of it answers nothing.
const announceAtOnce = 32

// sessionPod is a session with a pod to tell, and when its Job's deadline ends it:
// zero for a standing session, which has none.
type sessionPod struct {
	ID, PodIP string
	Ends      time.Time
}

// announcer says a line to the fleet's sessions: each is sent an order under the
// router's ticket key at its pod's probe port, which checks it and tells everyone
// in the session (network.OrderBody). It says an operator's word, posted from the
// node to /admin/announce, and each session's end ahead of it.
type announcer struct {
	sessions func(context.Context) ([]sessionPod, error)
	key      network.Key
	post     func(ctx context.Context, podIP string, order []byte) error
	port     string // the pods' probe port; a test points it at a stand-in
	log      *slog.Logger

	mu   sync.Mutex
	told map[string]time.Duration // the lead each session was last told its end at
}

func newAnnouncer(sessions func(context.Context) ([]sessionPod, error), key network.Key, log *slog.Logger) *announcer {
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: noRedirect, Transport: &http.Transport{Proxy: nil}}
	n := &announcer{sessions: sessions, key: key, port: probePort, log: log, told: make(map[string]time.Duration)}
	n.post = func(ctx context.Context, podIP string, order []byte) error {
		return postOrder(ctx, client, podIP, n.port, order)
	}
	return n
}

// postOrder hands a pod one order at its probe port, which answers 204 or why not.
func postOrder(ctx context.Context, client *http.Client, podIP, port string, order []byte) error {
	if net.ParseIP(podIP) == nil {
		return fmt.Errorf("invalid pod IP %q", podIP)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://"+net.JoinHostPort(podIP, port)+"/order", bytes.NewReader(order))
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return transportFailure(err)
	}
	defer resp.Body.Close()
	why, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("the session answered %d: %s", resp.StatusCode, strings.TrimSpace(string(why)))
	}
	return nil
}

// say tells one session text.
func (n *announcer) say(ctx context.Context, to sessionPod, text string) error {
	order, err := network.SignOrder(n.key, network.OrderBody{Session: to.ID, Say: text}, time.Now())
	if err != nil {
		return err
	}
	body, _ := json.Marshal(order) // plain data cannot fail to encode
	return n.post(ctx, to.PodIP, body)
}

// sayAll tells text to every session with a pod, or to only, and reports how many
// heard it and why each other did not.
func (n *announcer) sayAll(ctx context.Context, text, only string) (heard int, failed map[string]string, err error) {
	pods, err := n.sessions(ctx)
	if err != nil {
		return 0, nil, err
	}
	if only != "" {
		pods = slices.DeleteFunc(slices.Clone(pods), func(to sessionPod) bool { return to.ID != only })
	}
	failed = make(map[string]string)
	var mu sync.Mutex
	each(len(pods), announceAtOnce, func(i int) {
		err := n.say(ctx, pods[i], text)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			failed[pods[i].ID] = err.Error()
			return
		}
		heard++
	})
	return heard, failed, nil
}

// watch tells each session its end as each lead comes, until ctx ends.
func (n *announcer) watch(ctx context.Context) {
	tick := time.NewTicker(announcePoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			pass, cancel := context.WithTimeout(ctx, announcePoll)
			n.pass(pass, now)
			cancel()
		}
	}
}

// pass tells each session whose end is inside a lead it was not told at; one first
// seen inside a lead is told what is left, once, and one that did not hear is told
// again at the next pass.
func (n *announcer) pass(ctx context.Context, now time.Time) {
	pods, err := n.sessions(ctx)
	if err != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	type owed struct {
		to         sessionPod
		left, lead time.Duration
		heard      bool
	}
	var due []owed
	live := make(map[string]bool, len(pods))
	for _, to := range pods {
		live[to.ID] = true
		left := to.Ends.Sub(now)
		if to.Ends.IsZero() || left <= 0 {
			continue
		}
		reached := time.Duration(0)
		for _, lead := range endLeads {
			if left <= lead {
				reached = lead
			}
		}
		if told, ok := n.told[to.ID]; reached == 0 || ok && told <= reached {
			continue
		}
		due = append(due, owed{to: to, left: left, lead: reached})
	}
	each(len(due), announceAtOnce, func(i int) {
		err := n.say(ctx, due[i].to, "This server closes in "+leftText(due[i].left))
		if err != nil {
			n.log.Warn("session not told its end", "session", due[i].to.ID, "error", err)
		}
		due[i].heard = err == nil
	})
	for _, d := range due {
		if d.heard {
			n.told[d.to.ID] = d.lead
		}
	}
	for id := range n.told {
		if !live[id] {
			delete(n.told, id)
		}
	}
}

// leftText words a wait for a player: whole minutes, or under one the seconds,
// rounded up to ten.
func leftText(left time.Duration) string {
	switch minutes := int((left + 30*time.Second) / time.Minute); {
	case left < 50*time.Second:
		return fmt.Sprintf("%d seconds", int((left+10*time.Second-1)/(10*time.Second))*10)
	case minutes <= 1:
		return "1 minute"
	default:
		return fmt.Sprintf("%d minutes", minutes)
	}
}

// sessionPods is each session with a ready pod, and when its Job's deadline ends it.
func (a *allocator) sessionPods(ctx context.Context) ([]sessionPod, error) {
	jobs, err := a.kube.listJobs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list Jobs: %w", err)
	}
	pods, err := a.kube.listPods(ctx, labelPartOf+"="+partOfName)
	if err != nil {
		return nil, fmt.Errorf("list Pods: %w", err)
	}
	at := make(map[string]string, len(pods))
	for _, item := range pods {
		if isManaged(item.Metadata.Labels) && podReady(item) {
			at[item.Metadata.Labels[labelSession]] = item.Status.PodIP
		}
	}
	var out []sessionPod
	for _, item := range jobs {
		id, ok := sessionID(item.Metadata)
		if !ok || !isManaged(item.Metadata.Labels) || item.Metadata.DeletionTimestamp != nil || at[id] == "" {
			continue
		}
		to := sessionPod{ID: id, PodIP: at[id]}
		if start, err := time.Parse(time.RFC3339, item.Status.StartTime); err == nil && item.Spec.ActiveDeadlineSeconds > 0 {
			to.Ends = start.Add(time.Duration(item.Spec.ActiveDeadlineSeconds) * time.Second)
		}
		out = append(out, to)
	}
	return out, nil
}

// operator reports a request made on the node itself: from loopback, and naming no
// player, as every request the edge passes does. The /admin paths answer no other.
func (s *apiServer) operator(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return false
	}
	return s.clientHeader == "" || len(r.Header.Values(s.clientHeader)) == 0
}

type announceRequest struct {
	Text    string `json:"text"`
	Session string `json:"session,omitempty"`
}

type announceResponse struct {
	Heard  int               `json:"heard"`
	Failed map[string]string `json:"failed,omitempty"`
}

// handleAnnounce says an operator's line to every session, or to the one named:
// POST {"text": ..., "session": ...} from the node, as deploy/update.sh does ahead
// of a restart.
func (s *apiServer) handleAnnounce(w http.ResponseWriter, r *http.Request) {
	if !s.operator(r) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	var req announceRequest
	if err := decodeBody(r, &req); err != nil ||
		req.Text == "" || len(req.Text) > parameter.SessionAnnounceMax || strings.ContainsFunc(req.Text, isNotPrint) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request",
			fmt.Sprintf("Request body names text, one printable line of at most %d bytes", parameter.SessionAnnounceMax))
		return
	}
	// A routed game hears it on its door's control connection, a pod by an order.
	var heard int
	var failed map[string]string
	if s.tunnels != nil {
		heard = s.tunnels.Say(req.Text, req.Session)
	}
	if s.announcer != nil {
		pods, refused, err := s.announcer.sayAll(r.Context(), req.Text, req.Session)
		if err != nil {
			s.log.Error("announce", "error", err)
			writeAPIError(w, http.StatusBadGateway, "kubernetes_error", "Could not read sessions")
			return
		}
		heard, failed = heard+pods, refused
	}
	s.log.Info("announced", append(namedByHub(s.tunnels, req.Session),
		"text", req.Text, "heard", heard, "failed", len(failed))...)
	writeJSON(w, http.StatusOK, announceResponse{Heard: heard, Failed: failed})
}

func isNotPrint(r rune) bool { return !unicode.IsPrint(r) }

// dropSaid is what a dropped game's host is told where the operator gives no line.
const dropSaid = "This game was closed by the site"

type dropRequest struct {
	Session string `json:"session"`
	Text    string `json:"text"`
}

type dropResponse struct {
	Dropped bool   `json:"dropped"`
	Kind    string `json:"kind"`
}

// handleDrop ends the routed game, or the relay's door, an operator names, for good
// (TunnelHub.Drop): POST {"session": ..., "text": ...} from the node, as
// deploy/game.sh does. A session the site hosts is its Job, which the router deletes for
// nobody: deploy/k3s/session.sh delete does.
func (s *apiServer) handleDrop(w http.ResponseWriter, r *http.Request) {
	if !s.operator(r) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	req := dropRequest{Text: dropSaid} // an empty text drops the game unsaid
	if err := decodeBody(r, &req); err != nil ||
		!sessionIDPattern.MatchString(req.Session) || len(req.Text) > parameter.SessionAnnounceMax ||
		strings.ContainsFunc(req.Text, isNotPrint) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request",
			fmt.Sprintf("Request body names session, 16 hex characters, and may name text, one printable line of at most %d bytes",
				parameter.SessionAnnounceMax))
		return
	}
	if s.tunnels != nil && s.tunnels.Drop(req.Session, req.Text) {
		s.forgetFleet()
		s.log.Info("door dropped", "door", s.tunnels.Number(req.Session), "text", req.Text)
		writeJSON(w, http.StatusOK, dropResponse{Dropped: true, Kind: kindRouted})
		return
	}
	read, _, err := s.fleet(r.Context())
	var sessions []session
	if err == nil {
		sessions = read.sessions
	}
	switch {
	case err != nil:
		s.log.Error("drop", append(namedByHub(s.tunnels, req.Session), "error", err)...)
		writeAPIError(w, http.StatusBadGateway, "kubernetes_error", "Could not read sessions")
	case slices.ContainsFunc(sessions, func(row session) bool { return row.ID == req.Session && row.Kind != kindRouted }):
		writeAPIError(w, http.StatusConflict, "hosted_session",
			"This is a session the site hosts, which deploy/k3s/session.sh delete removes")
	default:
		writeAPIError(w, http.StatusNotFound, "unknown_session", "No door is published under this name")
	}
}

// operatorRequest is a create an operator makes from the node: a session request,
// and Hold, which has the session wait for its first guest its whole life, so it
// holds one of the fleet's places with nobody in it.
type operatorRequest struct {
	sessionRequest
	Hold bool `json:"hold,omitempty"`
}

// handleOperatorSessions makes a session for an operator, charged to nobody: POST
// from the node, as deploy/k3s/fleet-test.sh does to fill the fleet.
func (s *apiServer) handleOperatorSessions(w http.ResponseWriter, r *http.Request) {
	if !s.operator(r) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	var req operatorRequest
	if err := decodeBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request",
			"Request body must be a JSON object naming only players, bots, log_level, scenario, size and hold")
		return
	}
	req.sessionRequest.held = req.Hold
	read, _, err := s.fleet(r.Context())
	if err != nil {
		s.writeCreateError(w, err)
		return
	}
	created, err := s.allocator.createSession(r.Context(), req.sessionRequest, read.limits)
	if err != nil {
		s.writeCreateError(w, err)
		return
	}
	s.forgetFleet()
	s.log.Info("session created", "session", created.ID, "by", "operator", "hold", req.Hold,
		"players", req.Players, "bots", req.Bots, "scenario", req.Scenario)
	writeJSON(w, http.StatusCreated, created)
}
