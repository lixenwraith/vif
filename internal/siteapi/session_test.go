package siteapi

import (
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	link "github.com/lixenwraith/vif/pkg/network"
)

// A sign-in rides a session request as a bearer to an https site alone: over plain
// http it would cross in the clear.
func TestASessionRequestShowsTheSignInOverHTTPSAlone(t *testing.T) {
	for site, want := range map[string]string{
		"https://example.test": "Bearer tok", "HTTPS://example.test:8443": "Bearer tok", "http://example.test": "",
	} {
		req, err := siteRequest(site, 2, 0, "td", "tok")
		if err != nil {
			t.Fatal(err)
		}
		if got := req.Header["Authorization"]; got != want {
			t.Errorf("%s: Authorization %q, want %q", site, got, want)
		}
		if req.URL != site+"/vif/api/sessions" || req.Header["Content-Type"] != "application/json" {
			t.Errorf("%s: %s %s", site, req.URL, req.Header["Content-Type"])
		}
	}
	if req, _ := siteRequest("https://example.test", 0, 0, "", ""); req.Header["Authorization"] != "" {
		t.Error("no sign-in sent a header")
	}
}

// TestASiteNamesItsDoorByAFingerprintAlone: what a site answers for its door's
// certificate is sha256: and 64 hex digits, which pins that certificate and no other;
// any other form is refused, a PEM file's path that -ca reads among them, and the
// refusal quotes no more than the start of it.
func TestASiteNamesItsDoorByAFingerprintAlone(t *testing.T) {
	door, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	issuer := filepath.Join(t.TempDir(), "issuer.pem")
	doc := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: door.Certificates[0].Certificate[0]})
	if err := os.WriteFile(issuer, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := link.TrustTLS(issuer); err != nil {
		t.Fatalf("-ca takes no %s: %v", issuer, err)
	}
	answer := siteSession{JoinTarget: "vifs://door.example:7777/7f3c1a", WSURL: "wss://door.example/vif/ws/7f3c1a"}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer site.Close()
	named := func(fingerprint string) (string, link.DoorPin, error) {
		answer.DoorFingerprint = fingerprint
		return RequestSession(site.URL, 0, 0, "", "")
	}
	reaches := func(trust, served *tls.Config) bool {
		near, far := link.Pipe() // buffered: over net.Pipe a refused handshake's alert is never read
		defer near.Close()
		go func() { _ = tls.Server(far, served).Handshake() }()
		return tls.Client(near, trust).Handshake() == nil
	}

	pin := link.Fingerprint(door)
	target, got, err := named(pin)
	if err != nil || target != answer.JoinTarget || !reaches(got.TLS, door) || reaches(got.TLS, other) {
		t.Fatalf("a site naming %s does not pin that door alone: %v", pin, err)
	}
	for why, fingerprint := range map[string]string{
		"a PEM file's path":             issuer,
		"a short digest":                pin[:len(pin)-2],
		"a digest with digits after it": pin + "00",
		"a digest with text after it":   pin + " " + strings.Repeat("x", 200),
		"a digest under no sha256: tag": strings.TrimPrefix(pin, "sha256:"),
	} {
		if _, _, err := named(fingerprint); err == nil || len(err.Error()) > 160 {
			t.Errorf("a site naming its door by %s: %v", why, err)
		}
	}
	answer.JoinTarget = "ssh://door.example/7f3c1a"
	if target, got, err := named(pin); err != nil || target != answer.WSURL || got.TLS != nil {
		t.Errorf("a site whose front door this build has no route to is joined at %q, pinned %t, %v; want its browser route, no pin",
			target, got.TLS != nil, err)
	}
}

// TestALinkIsLookedUpWhereItsSiteAnswers: a front door's site is its host's https
// origin, and a WebSocket route's is its own, then that host's.
func TestALinkIsLookedUpWhereItsSiteAnswers(t *testing.T) {
	for addr, want := range map[string][]string{
		"lixen.com:7777":            {"https://lixen.com"},
		"vifs://lixen.com:7777":     {"https://lixen.com"},
		"[::1]:7777":                {"https://[::1]"},
		"wss://lixen.com/vif/ws/a1": {"https://lixen.com"},
		"wss://lixen.com:7777/a1":   {"https://lixen.com:7777", "https://lixen.com"},
		"ws://127.0.0.1:8080/a1":    {"http://127.0.0.1:8080", "https://127.0.0.1"},
	} {
		if got := linkSites(addr); !slices.Equal(got, want) {
			t.Errorf("linkSites(%q) = %q, want %q", addr, got, want)
		}
	}
}

// TestASitesLinkIsOneThisBuildReads: of the routes a site answers with, only a link
// that is a session's address, its host named, is taken, the next best standing for one
// that is not.
func TestASitesLinkIsOneThisBuildReads(t *testing.T) {
	const front, route = "vifs://lixen.com:7777/7f3c1a", "wss://lixen.com/vif/ws/7f3c1a"
	for _, tc := range []struct{ join, ws, want string }{
		{front, route, front},
		{"vifs://lixen.com:7777/7f\x1b[2J", route, route},
		{"ssh://lixen.com/7f3c1a", "wss://lixen com/7f3c1a", ""},
		{"https://lixen.com/7f3c1a", route, route},
		{"vifs://:7777/7f3c1a", route, route},
	} {
		if got := slices.Concat(sessionLinks(tc.join, tc.ws), []string{""})[0]; got != tc.want {
			t.Errorf("a site answering %q and %q is joined at %q, want %q", tc.join, tc.ws, got, tc.want)
		}
	}
}

// TestASitesListingNamesTheRoutesToASession: the site a link came from names the routes
// this build can take to its session, best first: those it lists for it, or for a name it
// lists not, a private game's, the name at each prefix its limits give. With none of these
// it says so; a site that lists nothing names none, and is no error.
func TestASitesListingNamesTheRoutesToASession(t *testing.T) {
	const front, route = "vifs://lixen.com:7777/7f3c1a", "wss://lixen.com/vif/ws/7f3c1a"
	var reply string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vif/api/sessions" || reply == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, reply)
	}))
	defer site.Close()
	for _, tc := range []struct {
		reply string
		want  []string
		said  string
	}{
		{`{"sessions":[{"id":"0cd5aa","join_target":"vifs://lixen.com:7777/0cd5aa"},{"id":"7f3c1a","join_target":"` + front + `","ws_url":"` + route + `"}]}`,
			[]string{front, route}, ""},
		{`{"sessions":[],"limits":{"join_prefix":"vifs://lixen.com:7777/","ws_prefix":"wss://lixen.com/vif/ws/"}}`, []string{front, route}, ""},
		{`{"sessions":[{"id":"7f3c1a","join_target":"ssh://lixen.com/7f3c1a"}]}`, nil, site.URL + " lists session 7f3c1a with no route this build has"},
		{`{"sessions":[]}`, nil, site.URL + " lists no session 7f3c1a"},
		{"", nil, ""},
	} {
		reply = tc.reply
		got, err := ListedLinks(strings.Replace(site.URL, "http", "ws", 1)+"/vif/ws/7f3c1a", "7f3c1a", 5*time.Second)
		if !slices.Equal(got, tc.want) || (err == nil) != (tc.said == "") || err != nil && err.Error() != tc.said {
			t.Errorf("a site answering %q names %q, %v; want %q, %q", tc.reply, got, err, tc.want, tc.said)
		}
	}
}

// TestAFarEndsWordsAreOnePrintableLine: what a site says, of a session or an account it
// refuses or of a scenario it offers, is read as one line a player may be shown: what
// prints of it, cut within link.PlainLineMax on a whole character, as is why an answer is
// no HTTP or is not read. A refusal of which nothing prints is its status.
func TestAFarEndsWordsAreOnePrintableLine(t *testing.T) {
	said := "The site is full\x1b[2J,\r\n\ttry \u202elater" + strings.Repeat("\u00e9", link.PlainLineMax)
	want := "The site is full[2J,try later" + strings.Repeat("\u00e9", (link.PlainLineMax-29)/2)
	words := said
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": words}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"limits": map[string]any{
			"scenarios": []string{words}, "scenario_descriptions": map[string]string{words: words}}})
	}))
	defer site.Close()
	refused := func() (session, account error) {
		_, _, session = RequestSession(site.URL, 0, 0, "", "")
		return session, post(site.URL, nil, "", http.StatusOK, nil, 5*time.Second)
	}
	session, account := refused()
	listed, err := SiteScenarios(site.URL)
	if err != nil || len(listed) != 1 {
		t.Fatalf("a site's scenarios: %+v, %v", listed, err)
	}
	for what, got := range map[string]string{
		"a session's refusal":      fmt.Sprint(session),
		"an account's refusal":     fmt.Sprint(account),
		"a scenario's name":        listed[0].Name,
		"a scenario's description": listed[0].Description,
	} {
		if got != want {
			t.Errorf("%s reads %q, want %q", what, got, want)
		}
	}

	misread := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"limits": map[string]any{"scenario_descriptions": map[string]int{said: 1}}})
	}))
	defer misread.Close()
	garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_, _ = io.WriteString(conn, strings.Repeat("x", 2*link.PlainLineMax)+"\r\n\r\n")
			_ = conn.Close()
		}
	}))
	defer garbled.Close()
	var reply struct{ Limits map[string]map[string]string }
	_, _, unmade := RequestSession(garbled.URL, 0, 0, "", "")
	_, unlisted := SiteScenarios(garbled.URL)
	_, unread := SiteScenarios(misread.URL)
	for what, err := range map[string]error{
		"a session no HTTP answered": unmade, "a listing no HTTP answered": unlisted,
		"an account no HTTP answered":                  post(garbled.URL, nil, "", http.StatusOK, nil, 5*time.Second),
		"a listing this build does not read":           unread,
		"an account's answer this build does not read": post(misread.URL, nil, "", http.StatusOK, &reply, 5*time.Second),
	} {
		if err == nil || link.PlainLine(err.Error(), link.PlainLineMax) != err.Error() {
			t.Errorf("%s fails as %q", what, err)
		}
	}

	words = "\x1b\x07"
	session, account = refused()
	for _, err := range []error{session, account} {
		if err == nil || !strings.Contains(err.Error(), "403 Forbidden") {
			t.Errorf("a refusal of which nothing prints reads %v, want its status", err)
		}
	}
}
