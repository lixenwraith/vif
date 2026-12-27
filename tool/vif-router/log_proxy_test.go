package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func proxyTestServer(t *testing.T, target string) *apiServer {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	return newAPIServer(
		&fakeSessionAllocator{},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		parsed,
		allocatorConfig{},
		nil,
		nil,
	)
}

func TestLogProxyPreservesResponse(t *testing.T) {
	wantBody := "event: record\ndata: {\"fields\":{\"msg\":\"exact  spacing\"}}\n\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/stream" || r.URL.RawQuery != "" {
			t.Errorf("upstream request = %s %s", r.Method, r.URL.String())
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("X-LogWisp-Test", "preserved")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, wantBody)
	}))
	defer upstream.Close()

	request := httptest.NewRequest(http.MethodGet, "/vif/api/logs?ignored=yes", nil)
	response := httptest.NewRecorder()
	proxyTestServer(t, upstream.URL+"/stream").ServeHTTP(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d", response.Code)
	}
	if got := response.Body.String(); got != wantBody {
		t.Fatalf("body changed:\n got %q\nwant %q", got, wantBody)
	}
	for name, want := range map[string]string{
		"Content-Type":      "text/event-stream",
		"Cache-Control":     "no-cache",
		"X-Accel-Buffering": "no",
		"X-LogWisp-Test":    "preserved",
	} {
		if got := response.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// TestALogStreamIsAskedForWithNothingOfThePlayers: LogWisp is sent what an event stream
// is asked for by, and no cookie, credential, address or body of the player's.
func TestALogStreamIsAskedForWithNothingOfThePlayers(t *testing.T) {
	seen := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); len(body) != 0 {
			t.Errorf("LogWisp was sent a body of %q", body)
		}
		r.Header.Del("Connection") // the router's own, a stream's connection being pooled for no other
		seen <- r.Header
	}))
	defer upstream.Close()
	request := httptest.NewRequest(http.MethodGet, "/vif/api/logs", strings.NewReader("a player's words"))
	wanted := http.Header{"Accept": {"text/event-stream"}, "Last-Event-Id": {"41"}}
	for name, value := range wanted {
		request.Header[name] = value
	}
	for _, name := range playersHeaders {
		request.Header.Set(name, "198.51.100.1")
	}
	proxyTestServer(t, upstream.URL+"/stream").ServeHTTP(httptest.NewRecorder(), request)
	if got := <-seen; !reflect.DeepEqual(got, wanted) {
		t.Fatalf("LogWisp was sent %v, want %v", got, wanted)
	}
}

// playersHeaders are headers a player's request may carry that no loopback service reads.
var playersHeaders = []string{"Authorization", "Cookie", "X-Real-IP", "X-Forwarded-For", "Forwarded", "Referer",
	"Origin", "User-Agent", "Upgrade", "X-Other"}

func TestLogProxyRejectsOtherMethods(t *testing.T) {
	server := proxyTestServer(t, "http://127.0.0.1:1/stream")
	post := httptest.NewRecorder()
	server.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/vif/api/logs", nil))
	if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST status = %d, Allow = %q", post.Code, post.Header().Get("Allow"))
	}
}

func TestLogProxyFlushesAndPropagatesCancellation(t *testing.T) {
	upstreamCanceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamCanceled)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: connected\ndata: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()

	proxy := httptest.NewServer(proxyTestServer(t, upstream.URL+"/stream"))
	defer proxy.Close()
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/vif/api/logs", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil || line != "event: connected\n" {
		t.Fatalf("first line = %q, err = %v", line, err)
	}

	cancel()
	_ = response.Body.Close()
	select {
	case <-upstreamCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream request was not canceled")
	}
}

func TestLogProxyReturnsStableUnavailableResponse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	target := "http://" + listener.Addr().String() + "/stream"
	_ = listener.Close()

	response := httptest.NewRecorder()
	proxyTestServer(t, target).ServeHTTP(
		response,
		httptest.NewRequest(http.MethodGet, "/vif/api/logs", nil),
	)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if strings.TrimSpace(response.Body.String()) != `{"error":{"code":"log_stream_unavailable","message":"The log stream is unavailable"}}` {
		t.Fatalf("body = %s", response.Body.String())
	}
}

func TestLogProxyRepeatedReconnectsReleaseUpstream(t *testing.T) {
	var active atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.Add(1)
		defer active.Add(-1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: ready\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(proxyTestServer(t, upstream.URL+"/stream"))
	defer proxy.Close()

	for range 5 {
		ctx, cancel := context.WithCancel(context.Background())
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/vif/api/logs", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if _, err := bufio.NewReader(response.Body).ReadString('\n'); err != nil {
			cancel()
			_ = response.Body.Close()
			t.Fatal(err)
		}
		cancel()
		_ = response.Body.Close()

		deadline := time.Now().Add(2 * time.Second)
		for active.Load() != 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := active.Load(); got != 0 {
			t.Fatalf("active upstream requests after reconnect = %d", got)
		}
	}
}

// A HEAD is a route probe. Upstream refuses one on the stream path, because the
// client it would register never reads its discarded body, so the allocator
// answers it without opening a stream at all.
func TestLogProxyAnswersHeadWithoutOpeningAStream(t *testing.T) {
	var upstreamRequests atomic.Int64
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: connected\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer upstream.Close()
	defer close(release)
	proxy := httptest.NewServer(proxyTestServer(t, upstream.URL+"/stream"))
	defer proxy.Close()

	head, err := http.Head(proxy.URL + "/vif/api/logs")
	if err != nil {
		t.Fatal(err)
	}
	_ = head.Body.Close()
	if head.StatusCode != http.StatusOK {
		t.Fatalf("HEAD status = %d", head.StatusCode)
	}
	if got := head.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("HEAD Content-Type = %q", got)
	}
	if got := upstreamRequests.Load(); got != 0 {
		t.Fatalf("upstream requests from HEAD = %d, want 0", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/vif/api/logs", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d, want a stream", response.StatusCode)
	}
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimRight(line, "\n") != "event: connected" {
		t.Fatalf("first line = %q", line)
	}
}

// TestAnAddressHoldsItsShareOfTheLogStreamsAndEachIsCharged: an address holds
// logStreamsEach streams open and is refused another until one ends, another
// address's are its own, one the edge names nobody on is no address's, each is charged
// to the router's ceiling, a sixteenth of it theirs together at most, and one past
// either is refused as the router's own.
func TestAnAddressHoldsItsShareOfTheLogStreamsAndEachIsCharged(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	target, _ := url.Parse(upstream.URL + "/stream")
	api := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(io.Discard, nil)), target,
		allocatorConfig{ClientAddressHeader: "X-Real-IP"}, nil, nil)
	whole := newCeiling(1<<30, 0)
	api.carryUnder(whole)
	router := httptest.NewServer(api)
	// Closed after the streams the test opens, which a server's Close waits out.
	t.Cleanup(func() { router.Close(); upstream.Close() })
	open := func(from string) *http.Response {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, router.URL+"/vif/api/logs", nil)
		if from != "" {
			request.Header.Set("X-Real-IP", from)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		return response
	}
	var streams []*http.Response
	for i := range logStreamsEach {
		if streams = append(streams, open("10.0.0.1")); streams[i].StatusCode != http.StatusOK {
			t.Fatalf("stream %d of the address's share answered %d", i+1, streams[i].StatusCode)
		}
	}
	if past := open("10.0.0.1"); past.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("a stream past the address's share answered %d", past.StatusCode)
	}
	if other := open("10.0.0.2"); other.StatusCode != http.StatusOK || whole.used.Load() != int64(logStreamsEach+1)*logStreamCost ||
		whole.open.Load() != logStreamsEach+1 {
		t.Fatalf("another address's stream answered %d, with %d bytes and %d descriptors charged; want LogWisp's one a stream",
			other.StatusCode, whole.used.Load(), whole.open.Load())
	}
	_ = streams[0].Body.Close()
	eventually(t, "the ended stream's place given back", func() bool { return whole.used.Load() == int64(logStreamsEach)*logStreamCost })
	if again := open("10.0.0.1"); again.StatusCode != http.StatusOK {
		t.Fatalf("the address's stream after one ended answered %d", again.StatusCode)
	}
	for range logStreamsEach + 1 {
		if nobodys := open(""); nobodys.StatusCode != http.StatusOK {
			t.Fatalf("a stream the edge named nobody on answered %d", nobodys.StatusCode)
		}
	}
	streaming := whole.used.Load()
	whole.bound(logStreamsShare*(streaming+logStreamCost)-1, 0)
	if past := open("10.0.0.3"); past.StatusCode != http.StatusServiceUnavailable || whole.used.Load() != streaming {
		t.Fatalf("a stream past the streams' share of the ceiling answered %d", past.StatusCode)
	}
	whole.bound(logStreamsShare*(streaming+logStreamCost), 0) // the ended stream's place among them given back
	if last := open("10.0.0.3"); last.StatusCode != http.StatusOK {
		t.Fatalf("the last stream of the streams' share answered %d", last.StatusCode)
	}
	streaming = whole.used.Load()
	whole.bound(1<<30, logStreamsShare*2*(streaming/logStreamCost+1)-1)
	if past := open("10.0.0.3"); past.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a stream past the streams' share of the descriptors answered %d", past.StatusCode)
	}
	whole.bound(1<<30, 0)
	if _, ok := whole.charge(1<<30-streaming, 0); !ok {
		t.Fatal("the rest of the ceiling was not charged")
	}
	if full := open("10.0.0.3"); full.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a stream the ceiling has no room for answered %d", full.StatusCode)
	}
}

// oneConn is a listener that hands out one connection.
type oneConn struct {
	net.Listener // Addr alone, which a server asks for
	conn         chan net.Conn
	closed       chan struct{}
}

func (l oneConn) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conn:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l oneConn) Close() error { return nil }

const oneRecord = "data: record\n\n"

// records is an event stream's body, a record every so often until its request ends.
type records struct {
	io.Closer
	asked context.Context
	every time.Duration
}

func (r records) Read(p []byte) (int, error) {
	select {
	case <-r.asked.Done():
		return 0, r.asked.Err()
	case <-time.After(r.every):
		return copy(p, oneRecord), nil
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestALogStreamNobodyReadsIsEnded: a stream whose reader takes nothing past its header
// ends once a write has stalled as a splice's does, its charge given back, and one that
// is read goes on however long its records are apart.
func TestALogStreamNobodyReadsIsEnded(t *testing.T) {
	for name, tc := range map[string]struct {
		every time.Duration
		reads bool
		held  int64
	}{
		"unread": {time.Millisecond, false, 0},
		"read":   {4 * spliceStall, true, logStreamCost},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := proxyTestServer(t, "http://127.0.0.1:1/stream")
				whole := newCeiling(1<<30, 0)
				api.carryUnder(whole)
				api.logProxy.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r,
						Body: records{io.NopCloser(nil), r.Context(), tc.every}}, nil
				})
				reader, conn := net.Pipe()
				listener := oneConn{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
				listener.conn <- conn
				server := http.Server{Handler: api, WriteTimeout: spliceStall}
				go func() { _ = server.Serve(listener) }()
				_, _ = io.WriteString(reader, "GET /vif/api/logs HTTP/1.1\r\nHost: router\r\n\r\n")
				response, err := http.ReadResponse(bufio.NewReader(reader), nil)
				if err != nil {
					t.Fatal(err)
				}
				got := make(chan int64, 1)
				go func() {
					n := int64(0)
					if tc.reads {
						n, _ = io.Copy(io.Discard, response.Body)
					}
					got <- n
				}()
				time.Sleep(3*tc.every + spliceStall + time.Second)
				synctest.Wait()
				if held := whole.used.Load(); held != tc.held {
					t.Errorf("the ceiling is charged %d, want %d", held, tc.held)
				}
				_ = reader.Close()
				if n := <-got; tc.reads && n != 3*int64(len(oneRecord)) {
					t.Errorf("a stream read all along was sent %d bytes, want its three records", n)
				}
				close(listener.closed)
			})
		})
	}
}
