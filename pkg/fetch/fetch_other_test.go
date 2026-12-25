//go:build !js || !wasm

package fetch

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// TestARequestThatCarriesACredentialFollowsNoRedirect: only a GET with no body and no
// Authorization header, its name in any case, is sent on, and never from https to
// http. Any other request reaches the site it names alone, whose redirect is its answer.
func TestARequestThatCarriesACredentialFollowsNoRedirect(t *testing.T) {
	var reached atomic.Int32
	site := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code, err := strconv.Atoi(r.URL.Query().Get("code")); err == nil {
			http.Redirect(w, r, r.URL.Query().Get("to"), code)
			return
		}
		reached.Add(1)
		_, _ = io.WriteString(w, "there")
	})
	plain, secure := httptest.NewServer(site), httptest.NewTLSServer(site)
	defer plain.Close()
	defer secure.Close()
	trusted := http.DefaultTransport
	http.DefaultTransport = secure.Client().Transport // the exchange trusts the test's certificate
	defer func() { http.DefaultTransport = trusted }()

	bare := Request{}
	for _, tc := range []struct {
		what     string
		request  Request
		from, to *httptest.Server
		follows  bool
	}{
		{"a bare GET sent from http to https and back", bare, plain, nil, false},
		{"a bare GET that stays on http", bare, plain, plain, true},
		{"a bare GET that keeps https", bare, secure, secure, true},
		{"a bare GET from http to https", bare, plain, secure, true},
		{"a bare GET from https to http", bare, secure, plain, false},
		{"a body", Request{Body: []byte(`{"proof":"p"}`)}, secure, secure, false},
		{"a sign-in", Request{Header: map[string]string{"Authorization": "Bearer t"}}, secure, secure, false},
		{"a sign-in under a header in lowercase", Request{Header: map[string]string{"authorization": "Bearer t"}}, secure, secure, false},
		{"a POST of neither", Request{Method: http.MethodPost}, secure, secure, false},
	} {
		for _, code := range []int{http.StatusMovedPermanently, http.StatusTemporaryRedirect} {
			reached.Store(0)
			sent := func(from, to string) string {
				return from + "/?" + url.Values{"code": {strconv.Itoa(code)}, "to": {to}}.Encode()
			}
			if tc.to != nil {
				tc.request.URL = sent(tc.from.URL, tc.to.URL)
			} else {
				tc.request.URL = sent(tc.from.URL, sent(secure.URL, tc.from.URL))
			}
			reply, err := Do(tc.request, 1<<10, 10*time.Second)
			if err != nil {
				t.Errorf("%s, answered %d: %v", tc.what, code, err)
				continue
			}
			if want := map[bool]int{true: http.StatusOK, false: code}[tc.follows]; reply.Code != want || (reached.Load() != 0) != tc.follows {
				t.Errorf("%s, answered %d: %q, the redirect's target reached %d times; want it followed %v",
					tc.what, code, reply.Status, reached.Load(), tc.follows)
			}
		}
	}
}

// TestARedirectThatLeadsBackEndsAtTheTenthRequest: a bare GET sent in a circle asks
// ten times at most, and the redirect it stopped at is its answer.
func TestARedirectThatLeadsBackEndsAtTheTenthRequest(t *testing.T) {
	var asked atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	}))
	defer site.Close()
	reply, err := Do(Request{URL: site.URL + "/round"}, 1<<10, 10*time.Second)
	if err != nil || reply.Code != http.StatusFound || asked.Load() != maxAsked {
		t.Fatalf("a circle answered %q, %v after %d requests; want its redirect after %d", reply.Status, err, asked.Load(), maxAsked)
	}
}

// TestAStatusIsReadInTheStandardsWords: a status is its code and the standard's
// phrase for it, whatever phrase the site answers it with, and the code alone where
// the standard has none.
func TestAStatusIsReadInTheStandardsWords(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 "+r.URL.Path[1:]+" The site's own words\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	}))
	defer site.Close()
	for code, want := range map[string]string{"404": "404 Not Found", "799": "799"} {
		if reply, err := Do(Request{URL: site.URL + "/" + code}, 1<<10, 10*time.Second); err != nil || reply.Status != want {
			t.Errorf("a site's %s reads %q, %v; want %q", code, reply.Status, err, want)
		}
	}
}
