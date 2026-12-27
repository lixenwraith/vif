package main

import (
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"time"
)

// keepHeaders leaves of a forwarded request's headers those its service reads: what else
// a player sent, a cookie, a credential or an address, is not that service's.
func keepHeaders(out http.Header, read ...string) {
	for name := range out {
		if !slices.Contains(read, name) {
			delete(out, name)
		}
	}
}

func newLogStreamProxy(target *url.URL, logger *slog.Logger) *httputil.ReverseProxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	// Every request here is a stream held for its whole life, so pooling never
	// reuses a connection; it only risks handing the next stream one LogWisp has
	// not finished tearing down. One connection per stream costs nothing here.
	transport.DisableKeepAlives = true
	transport.DialContext = (&net.Dialer{
		Timeout:   2 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.ResponseHeaderTimeout = 5 * time.Second

	return &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(target)
			request.Out.URL.Path = target.Path
			request.Out.URL.RawPath = target.RawPath
			request.Out.URL.RawQuery = target.RawQuery
			request.Out.Host = target.Host
			keepHeaders(request.Out.Header, "Accept", "Last-Event-Id")
			request.Out.Body, request.Out.ContentLength = nil, 0
		},
		Transport:     transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			logger.Warn("log stream unavailable", "error", err)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			writeAPIError(w, http.StatusServiceUnavailable, "log_stream_unavailable", "The log stream is unavailable")
		},
	}
}

// stallBoundedStream renews a response's write deadline before each write and flush, as
// stallBounded does a splice's; see spliceStall.
type stallBoundedStream struct {
	http.ResponseWriter
	control *http.ResponseController
}

func (s stallBoundedStream) renew() { _ = s.control.SetWriteDeadline(time.Now().Add(spliceStall)) }

func (s stallBoundedStream) Write(p []byte) (int, error) {
	s.renew()
	return s.ResponseWriter.Write(p)
}

func (s stallBoundedStream) FlushError() error {
	s.renew()
	return s.control.Flush()
}
