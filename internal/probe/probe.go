// Package probe serves a supervised run's /health, its status registry as
// Prometheus text at /metrics, and takes its supervisor's orders at /order. It keeps
// no answer of its own: a Snapshot function supplies the run's, and the run checks
// whose an order is, so the run decides what its words mean and this only how to
// say them. The health code says only whether to restart the process.
package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/status"
)

// shutdownGrace bounds how long Close waits for in-flight probe requests. A probe
// is a read of values already in memory, so anything still running past this is
// not a slow answer but a stuck one, and a shutdown may not wait on it.
const shutdownGrace = time.Second

// readHeaderTimeout bounds the pre-request phase. The endpoint is reachable by
// whatever can route to the pod, and a connection that opens and never completes
// its headers is the cheapest way to hold one.
const readHeaderTimeout = 5 * time.Second

// Snapshot is what a run reports about itself. Live is the only field the HTTP
// code carries: whether the process should still run, the one restart question.
// Ready is whether a dial would be admitted now, which a router reads from the
// body; a full or draining session is not broken, so a failure code would mislead.
// Reason is for whoever reads the body.
type Snapshot struct {
	Live   bool
	Ready  bool
	Reason string

	// Detail is optional context rendered under the reason — the tick, the roster,
	// the address. Ordered by key so two reads of one state read the same.
	Detail map[string]string
}

// What the clock detail reads: stopped until a lobby releases tick zero and on the
// way out, paused, running, or stalled, the one a run is not live under.
const (
	ClockStopped = "stopped"
	ClockPaused  = "paused"
	ClockRunning = "running"
	ClockStalled = "stalled"
)

// maxOrder bounds an order's body: a signed statement of one line.
const maxOrder = 4096

// Server is the probe endpoint. The zero value is not usable; call New.
type Server struct {
	addr     string
	snapshot func() Snapshot
	registry *status.Registry
	order    func([]byte) error

	http    *http.Server
	ln      net.Listener
	started atomic.Bool
}

// New builds a probe server. snapshot is required; registry may be nil, in which
// case /metrics reports nothing rather than failing — a run without a registry is
// one with nothing to report, not one that is broken.
func New(addr string, snapshot func() Snapshot, registry *status.Registry) (*Server, error) {
	if addr == "" {
		return nil, errors.New("probe: no bind address")
	}
	if snapshot == nil {
		return nil, errors.New("probe: no snapshot source")
	}
	s := &Server{addr: addr, snapshot: snapshot, registry: registry}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/order", s.handleOrder)
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: readHeaderTimeout}
	return s, nil
}

// Start binds and serves. It binds synchronously so a port already in use is a
// startup error rather than a probe that silently never answers.
func (s *Server) Start() error {
	if !s.started.CompareAndSwap(false, true) {
		return nil
	}
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		s.started.Store(false)
		return fmt.Errorf("probe listen %s: %w", s.addr, err)
	}
	s.ln = ln
	go func() {
		// ErrServerClosed is Close doing its job; anything else has already
		// stopped the listener, and the probe going quiet is what a supervisor
		// will see either way.
		_ = s.http.Serve(ln)
	}()
	return nil
}

// Addr is the bound address, empty before Start. It resolves a :0 port, which is
// what a test binds.
func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Close stops serving. Safe on a server that never started.
func (s *Server) Close() error {
	if s == nil || !s.started.Load() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	return s.http.Shutdown(ctx)
}

// TakeOrders has /order hand each body POSTed to it to take, whose refusal is the
// answer; call before Start. With none, /order answers as a path nobody serves.
func (s *Server) TakeOrders(take func([]byte) error) { s.order = take }

// handleOrder passes a body on and decides nothing: the endpoint is reachable by
// whatever can route to the pod, so the run checks whose the order is.
func (s *Server) handleOrder(w http.ResponseWriter, r *http.Request) {
	if s.order == nil || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOrder))
	if err == nil {
		err = s.order(body)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHealth answers the one health question. The code is the verdict a
// supervisor acts on; the body is everything a person or a router wants.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	snap := s.snapshot()
	s.writeSnapshot(w, snap, snap.Live)
}

// writeSnapshot renders one answer. The body is for a reader; the code is for the
// supervisor.
func (s *Server) writeSnapshot(w http.ResponseWriter, snap Snapshot, ok bool) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if ok {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	var b strings.Builder
	b.WriteString("live=")
	b.WriteString(strconv.FormatBool(snap.Live))
	b.WriteString(" ready=")
	b.WriteString(strconv.FormatBool(snap.Ready))
	if snap.Reason != "" {
		b.WriteString(" reason=")
		b.WriteString(snap.Reason)
	}
	b.WriteByte('\n')
	for _, k := range sortedKeys(snap.Detail) {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(snap.Detail[k])
		b.WriteByte('\n')
	}
	_, _ = w.Write([]byte(b.String()))
}

func sortedKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
