//go:build !js || !wasm

package network

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/lixenwraith/vif/pkg/websocket"
)

// writeLinger is how long a link's writer gathers a burst before one flush: here,
// what the configuration says.
func writeLinger(configured time.Duration) time.Duration { return configured }

// dialWebSocket opens a session route natively, for a network that blocks the TCP
// port, trusting a wss route by tlsCfg, or with none by what dialTLS trusts. A
// refusal before the upgrade carries the router's JSON error, and its message is
// reported as a join reply's reason is.
func dialWebSocket(target string, timeout time.Duration, tlsCfg *tls.Config) (net.Conn, error) {
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	conn, err := websocket.Dial(ctx, target, cmp.Or(tlsCfg, dialTLS()))
	if err == nil {
		return conn, nil
	}
	var refused *websocket.HandshakeError
	var body struct {
		Error struct{ Message string } `json:"error"`
	}
	if errors.As(err, &refused) && json.Unmarshal(refused.Body, &body) == nil {
		if reason := PlainLine(body.Error.Message, PlainLineMax); reason != "" {
			return nil, PlainError{reason, err}
		}
	}
	return nil, err
}

// RouteAnswered reports whether a failed dial reached a route that refused it, with
// a status and usually a reason: that answer stands rather than sending the link to
// its site.
func RouteAnswered(err error) bool {
	var refused *websocket.HandshakeError
	return errors.As(err, &refused)
}

// buildDialsTCP is whether this build has a socket to dial a host:port with.
const buildDialsTCP = true

// wsListener answers ws:// upgrades on a TCP port, under TLS for wss://, and yields
// each as a stream, so the accept loop's handshake budget and per-address admission
// see a WebSocket joiner as they see a TCP one. The HTTP request before it is
// bounded in time and size, the TLS handshake with it; Origin is not checked, since
// a session's join handshake is its admission.
type wsListener struct {
	tcp    *wsPort
	scheme string
	srv    *http.Server
	conns  chan *websocket.Conn
}

// listenWebSocket binds target, a ws:// or wss:// URL that Listenable accepted; the
// latter serves cfg.TLS.
func listenWebSocket(target string, cfg *Config) (net.Listener, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	tcp, err := net.Listen("tcp", u.Host)
	if err != nil {
		return nil, err
	}
	l := &wsListener{scheme: u.Scheme, conns: make(chan *websocket.Conn),
		tcp: &wsPort{Listener: tcp, closed: make(chan struct{}),
			places: newPlaces(4*orDefault(cfg.MaxHandshakes, DefaultConfig().MaxHandshakes), cfg.HandshakeShare)}}
	within := cmp.Or(cfg.ConnectTimeout, DefaultConfig().ConnectTimeout)
	l.srv = &http.Server{
		Handler:           http.HandlerFunc(l.upgrade),
		ReadHeaderTimeout: within,
		ReadTimeout:       within, // of a body too, which is read before the answer
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	l.srv.SetKeepAlivesEnabled(false)
	serving := net.Listener(l.tcp)
	if u.Scheme == "wss" {
		serving = tls.NewListener(serving, cfg.TLS)
	}
	go func() { _ = l.srv.Serve(serving) }()
	return l, nil
}

func (l *wsListener) upgrade(w http.ResponseWriter, r *http.Request) {
	// A browser opened to the door itself, which is how it is told to trust a
	// self-signed certificate, is answered with what it reached.
	if r.Method == http.MethodGet && !websocket.IsUpgrade(r) {
		_, _ = io.WriteString(w, "vif serves a game here; a browser that opened this page trusts its door and can join it.\n")
		return
	}
	h, err := websocket.Check(w, r)
	if err != nil {
		status := http.StatusBadRequest
		if refused := (*websocket.RequestError)(nil); errors.As(err, &refused) {
			status = refused.Status
		}
		http.Error(w, err.Error(), status)
		return
	}
	conn, err := h.Upgrade(w)
	if err != nil {
		return
	}
	select {
	case l.conns <- conn:
	case <-l.tcp.closed:
		_ = conn.Abort()
	}
}

// Accept takes the next upgraded stream, whose connection waits at the door no more.
func (l *wsListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		under := conn.NetConn()
		if t, ok := under.(*tls.Conn); ok {
			under = t.NetConn()
		}
		under.(*wsWaiting).leave()
		return conn, nil
	case <-l.tcp.closed:
		return nil, net.ErrClosed
	}
}

func (l *wsListener) Close() error {
	err := l.tcp.Close() // first: Serve may not have tracked it yet, and may wait for a place
	_ = l.srv.Close()
	return err
}

func (l *wsListener) Addr() net.Addr { return wsAddr(l.scheme + "://" + l.tcp.Addr().String()) }

// wsPort is the TCP port a ws door's http.Server accepts from. It counts what waits
// at the door, in TLS, in its request or upgraded: with no place left it accepts no
// more until one is given up, and a connection past its address's share it closes.
type wsPort struct {
	net.Listener
	places *places
	closed chan struct{}
	once   sync.Once
}

func (p *wsPort) Accept() (net.Conn, error) {
	if !p.places.wait(p.closed) {
		return nil, net.ErrClosed
	}
	for {
		conn, err := p.Listener.Accept()
		if err != nil {
			p.places.leave(BudgetKey{})
			return nil, err
		}
		held := &place{in: p.places, key: AddrKey(conn.RemoteAddr())}
		if p.places.charge(held.key) {
			return &wsWaiting{TCPConn: conn.(*net.TCPConn), leave: sync.OnceFunc(held.leave)}, nil
		}
		_ = conn.Close() // and its place is the next one's
	}
}

func (p *wsPort) Close() error {
	p.once.Do(func() { close(p.closed) })
	return p.Listener.Close()
}

// wsWaiting is a connection with a place at its door, which it gives up once: as it
// closes, or as its stream is taken.
type wsWaiting struct {
	*net.TCPConn
	leave func()
}

func (c *wsWaiting) Close() error {
	defer c.leave()
	return c.TCPConn.Close()
}

// NetConn is the socket beneath, which websocket sets its options on.
func (c *wsWaiting) NetConn() net.Conn { return c.TCPConn }
