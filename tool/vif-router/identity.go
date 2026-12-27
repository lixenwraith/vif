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
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/lixenwraith/auth/bearer"
	"github.com/lixenwraith/auth/token"
)

// authPrefix is the route the identity service answers through the router, and
// identityBodyMax the longest body it takes; introspectTimeout bounds the router's
// one question per account ticket.
const (
	authPrefix        = "/vif/api/auth/"
	signInCookie      = "vif_sign_in"
	introspectTimeout = 2 * time.Second
	introspectReply   = 4 << 10
	identityBodyMax   = 4 << 10
)

// identityClient is the router's two uses of the identity service: the forward of
// /vif/api/auth/ and the question which account a sign-in names, both on loopback.
type identityClient struct {
	forward    *httputil.ReverseProxy
	introspect *url.URL
	http       *http.Client
	log        *slog.Logger
	// clientHeader is the header the forward names the player's address in; empty
	// where the deployment's edge names none.
	clientHeader string
}

// forwardedFor keys the address a forwarded request names, in its context.
type forwardedFor struct{}

// account is what introspection names for a live sign-in: the ticket's subject
// (acct:<id>) and the name the coordinator copies onto the roster.
type account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func newIdentityClient(forwardURL, introspectURL string, logger *slog.Logger) (*identityClient, error) {
	target, err := url.Parse(forwardURL)
	if err != nil {
		return nil, fmt.Errorf("identity URL: %w", err)
	}
	asked, err := url.Parse(introspectURL)
	if err != nil {
		return nil, fmt.Errorf("introspect URL: %w", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 8
	transport.DialContext = (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.ResponseHeaderTimeout = 10 * time.Second
	c := &identityClient{introspect: asked, log: logger,
		http: &http.Client{Transport: transport, Timeout: introspectTimeout, CheckRedirect: noRedirect}}
	c.forward = &httputil.ReverseProxy{
		// The path stays as the player sent it; the service answers the prefix alone. The
		// address is written here, past the headers the request's Connection removes.
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = target.Scheme, target.Host, target.Host
			keepHeaders(r.Out.Header, "Content-Type", "Authorization", "Cookie")
			if from, ok := r.In.Context().Value(forwardedFor{}).(string); ok {
				r.Out.Header.Set(c.clientHeader, from)
			}
		},
		Transport: transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.As(err, new(*http.MaxBytesError)) {
				writeAPIError(w, http.StatusRequestEntityTooLarge, "request_too_large", "Request body is too large")
				return
			}
			logger.Warn("identity service unavailable", "error", err)
			w.Header().Set("Cache-Control", "no-store")
			writeAPIError(w, http.StatusServiceUnavailable, "accounts_unavailable", "The account service is unavailable")
		},
	}
	return c, nil
}

// whose asks which account the sign-in token names: the account, or nil for a
// token the service does not know, a revoked one, or a service that did not answer,
// each of which the router treats as no sign-in and mints an anonymous ticket for.
// A dial's is any string: one of no shape the service issues is never asked about.
func (c *identityClient) whose(ctx context.Context, shown string) *account {
	if c == nil || !token.Valid(shown) {
		return nil
	}
	body, _ := json.Marshal(struct {
		Token string `json:"token"`
	}{shown})
	ctx, cancel := context.WithTimeout(ctx, introspectTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.introspect.String(), bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		c.log.Warn("introspection failed", "error", err)
		return nil
	}
	defer resp.Body.Close()
	var reply struct {
		Account *account `json:"account"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, introspectReply)).Decode(&reply) != nil {
		c.log.Warn("introspection answered no account", "status", resp.StatusCode)
		return nil
	}
	if reply.Account == nil || reply.Account.ID == "" || strings.ContainsAny(reply.Account.ID, " \t\r\n") {
		return nil
	}
	return reply.Account
}

// serveAccounts publishes the identity service's routes through the router and has
// both routes mint account tickets from a sign-in; nil publishes none.
func (s *apiServer) serveAccounts(c *identityClient) {
	if c == nil {
		return
	}
	s.accounts = c
	c.clientHeader = s.clientHeader
	s.mux.HandleFunc(authPrefix, s.handleAuth)
	if s.ws != nil {
		s.ws.route.accounts = c
	}
}

// handleAuth forwards one request to the identity service, its path and body as sent,
// with the player's address in the header the service believes from the router alone,
// so its budgets count the player and not the router. A path spelled in escapes names
// none of the service's routes, and could name another once decoded.
func (s *apiServer) handleAuth(w http.ResponseWriter, r *http.Request) {
	if r.URL.EscapedPath() != r.URL.Path {
		writeAPIError(w, http.StatusNotFound, "not_found", "No such route")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, identityBodyMax)
	if from := s.clientAddr(r); from != nil {
		if host, _, err := net.SplitHostPort(from.String()); err == nil {
			r = r.WithContext(context.WithValue(r.Context(), forwardedFor{}, host))
		}
	}
	s.accounts.forward.ServeHTTP(w, r)
}

// signInOf is the sign-in a request carries: a bearer, which a native run sends to
// a site over TLS alone, or with none the cookie the identity service set on the
// site's origin (bearer.Token); empty for none, for one of another shape and for
// one shown twice. An upgrade's is read only once its Origin was found to be the site's.
func signInOf(r *http.Request) string {
	shown, _ := bearer.Token(r, signInCookie)
	return shown
}
