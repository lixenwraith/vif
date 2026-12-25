package network

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/auth/token"
	link "github.com/lixenwraith/vif/pkg/network"
)

// accountSite stands in for a site's account service: registration keeps the
// credential a client derived, a login runs the library's exchange over it, and a
// proof issues one token, the next of issue while any is left, which a logout revokes.
func accountSite(t *testing.T, issue ...string) (*httptest.Server, *auth.ScramServer, map[string]bool) {
	t.Helper()
	scram := auth.NewScramServer()
	t.Cleanup(scram.Stop)
	tokens := map[string]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /vif/api/auth/register", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name       string         `json:"name"`
			Credential map[string]any `json:"credential"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, `{"error":{"code":"malformed_request","message":"bad body"}}`, http.StatusBadRequest)
			return
		}
		cred, err := auth.ImportCredential(req.Credential)
		if err != nil || cred.Username != req.Name || scram.AddCredential(cred) != nil {
			http.Error(w, `{"error":{"code":"invalid_credential","message":"the credential was refused"}}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"7","name":"` + req.Name + `"}`))
	})
	mux.HandleFunc("POST /vif/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ClientFirst *auth.ClientFirstRequest `json:"client_first"`
			Proof       *auth.ClientFinalRequest `json:"proof"`
			Device      string                   `json:"device"`
			Session     string                   `json:"session"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, `{"error":{"code":"malformed_request","message":"bad body"}}`, http.StatusBadRequest)
			return
		}
		if req.ClientFirst != nil {
			challenge, err := scram.ProcessClientFirstMessage(req.ClientFirst.Username, req.ClientFirst.ClientNonce)
			if err != nil {
				http.Error(w, `{"error":{"code":"unauthorized","message":"refused"}}`, http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": challenge})
			return
		}
		final, err := scram.ProcessClientFinalMessage(req.Proof.FullNonce, req.Proof.ClientProof)
		if err != nil || req.Device == "" {
			http.Error(w, `{"error":{"code":"unauthorized","message":"refused"}}`, http.StatusUnauthorized)
			return
		}
		reply := map[string]any{"final": final, "expires_in": 2592000}
		if req.Session == "cookie" {
			http.SetCookie(w, &http.Cookie{Name: "vif_sign_in", Value: "cookie-token", Path: "/vif/"})
		} else {
			issued, _ := token.New()
			if len(issue) > 0 {
				issued, issue = issue[0], issue[1:]
			}
			tokens[issued], reply["token"] = true, issued
		}
		_ = json.NewEncoder(w).Encode(reply)
	})
	mux.HandleFunc("POST /vif/api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		shown := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !tokens[shown] {
			http.Error(w, `{"error":{"code":"unauthorized","message":"no such sign-in"}}`, http.StatusUnauthorized)
			return
		}
		delete(tokens, shown)
		w.WriteHeader(http.StatusNoContent)
	})
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)
	return site, scram, tokens
}

// TestASignInRefusesAChallengePastTwiceTheProfile: the site names the cost of the
// KDF a sign-in runs, and one past twice the profile, in passes or in memory, is
// refused before the KDF runs.
func TestASignInRefusesAChallengePastTwiceTheProfile(t *testing.T) {
	for why, cost := range map[string][2]uint32{
		"seven passes": {2*auth.DefaultArgonTime + 1, auth.DefaultArgonMemory},
		"129 MiB":      {auth.DefaultArgonTime, 2*auth.DefaultArgonMemory + 1024},
	} {
		site, scram, _ := accountSite(t)
		steep := &auth.Credential{Username: "alice", Salt: make([]byte, auth.DefaultArgonSaltLen), ArgonTime: cost[0], ArgonMemory: cost[1],
			ArgonThreads: auth.DefaultArgonThreads, StoredKey: make([]byte, 32), ServerKey: make([]byte, 32)}
		if err := scram.AddCredential(steep); err != nil {
			t.Fatal(err)
		}
		if _, err := SignIn(site.URL, "alice", "correct horse battery", "laptop", false, time.Second); !errors.Is(err, auth.ErrSCRAMParamsTooLarge) {
			t.Errorf("a site naming %s: %v", why, err)
		}
	}
}

// TestAnAccountIsRegisteredSignedInAndOut: the credential a registration sends is
// the library's, derived here; a sign-in runs the two steps and verifies the site's
// final before trusting the token; a page asks for the cookie and gets no token; a
// wrong password ends at the proof; a logout revokes the token and a second is no error.
func TestAnAccountIsRegisteredSignedInAndOut(t *testing.T) {
	site, _, tokens := accountSite(t)
	if err := Register(site.URL, "alice", "correct horse battery", time.Second); err != nil {
		t.Fatal(err)
	}
	token, err := SignIn(site.URL, "alice", "correct horse battery", "laptop", false, time.Second)
	if err != nil || !tokens[token] {
		t.Fatalf("sign-in: %q %v", token, err)
	}
	if token, err := SignIn(site.URL, "alice", "correct horse battery", "page", true, time.Second); err != nil || token != "" {
		t.Fatalf("a page's sign-in: %q %v, want the cookie alone", token, err)
	}
	if _, err := SignIn(site.URL, "alice", "wrong horse battery", "laptop", false, time.Second); err == nil || err.Error() != "the site refused this name and password" {
		t.Fatalf("a wrong password: %v, want it refused as one", err)
	}
	if _, err := SignIn(site.URL, "nobody", "correct horse battery", "laptop", false, time.Second); err == nil {
		t.Fatal("an unknown name signed in")
	}
	if err := SignOut(site.URL, token, time.Second); err != nil || tokens[token] {
		t.Fatalf("sign-out: %v, revoked %v", err, !tokens[token])
	}
	if err := SignOut(site.URL, token, time.Second); err != nil {
		t.Fatalf("a second sign-out: %v, want none", err)
	}
}

// TestATokenOfAnotherShapeIsNoSignIn: a site's answer to a proof signs in with a
// token its service can issue alone; one of another length, or of the same with a
// character no token holds, reads as no sign-in and is returned to nobody.
func TestATokenOfAnotherShapeIsNoSignIn(t *testing.T) {
	good, _ := token.New()
	shapes := []string{"tok", good + "A", good[:token.Len-2] + "\n" + good[token.Len-1:]}
	site, _, _ := accountSite(t, shapes...)
	if err := Register(site.URL, "alice", "correct horse battery", time.Second); err != nil {
		t.Fatal(err)
	}
	for _, shape := range shapes {
		got, err := SignIn(site.URL, "alice", "correct horse battery", "laptop", false, time.Second)
		if got != "" || err == nil || err.Error() != "the site answered no sign-in" {
			t.Errorf("a site issuing %q signed in with %q, %v; want no sign-in", shape, got, err)
		}
	}
}

// TestAFarEndsWordsAreOnePrintableLine: a site's refusal of an account, a host's of a
// join, whether this build knows its kind or not, and what a mismatch quotes of the
// other build are each what prints of them, within link.PlainLineMax, as is a refusal
// this end writes. One of which nothing prints is a refusal still.
func TestAFarEndsWordsAreOnePrintableLine(t *testing.T) {
	const said, want = "No\x1b[2J room\r\n\u202e today", "No[2J room today"
	long := said + strings.Repeat("x", 2*link.PlainLineMax)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": long}})
	}))
	defer site.Close()
	garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_, _ = io.WriteString(conn, strings.Repeat("x", 2*link.PlainLineMax)+"\r\n\r\n")
			_ = conn.Close()
		}
	}))
	defer garbled.Close()
	ours := PeerIdentity{Protocol: ProtocolVersion, Simulation: "ours", ScenarioDigest: "ours"}
	other, elsewhere := ours, ours
	other.Build, other.Simulation, elsewhere.ScenarioDigest = long, long, long
	const nonce = "a-fixed-challenge"
	watch := WatchAcceptor(Coordinator{
		Nonce: func() (string, error) { return nonce, nil },
		Watch: func(Admission) (SessionOffer, error) { return testOffer(), nil },
		Feed:  func(net.Conn, Admission) error { return nil },
	}, time.Second)
	watcher := frames(MsgSessionWatch, []byte{}, MsgAuthRequest, AuthRequest{Keys: []Proof{NewKey().Prove(nonce, exchangeBinding("", nil))}},
		MsgJoinReply, sessionReply{refusalField: refusalField{Error: long}})
	for what, err := range map[string]error{
		"a watcher that leaves":        watch(&scripted{in: bytes.NewReader(watcher)}),
		"a site's refusal":             post(site.URL, nil, "", http.StatusOK, nil, time.Second),
		"a host's refusal":             refusalField{Code: RefusalFull, Error: long}.Refused(),
		"one of a kind not known here": refusalField{Error: long}.Refused(),
		"another build":                ours.VerifyBuild(other),
		"another session":              ours.Verify(elsewhere),
	} {
		if err == nil {
			t.Fatalf("%s is no error", what)
		}
		line, quotes := err.Error(), strings.Count(err.Error(), want)
		if quotes == 0 || link.PlainLine(line, len(line)) != line || len(line) > (quotes+1)*link.PlainLineMax {
			t.Errorf("%s reads %d bytes, %.200q; want what prints of it within %d", what, len(line), line, link.PlainLineMax)
		}
	}
	misread := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"rows": map[string]int{long: 1}})
	}))
	defer misread.Close()
	var rows struct{ Rows map[string]string }
	number := []byte(`{"host":` + strings.Repeat("7", 2*link.PlainLineMax) + `}`)
	dial := func(script []byte) (*PendingJoin, error) {
		cfg := DefaultConfig()
		cfg.Dial = func() (net.Conn, error) { return &scripted{in: bytes.NewReader(script)}, nil }
		p, _, err := PreviewSession("holder:0", cfg)
		return p, err
	}
	previewed := testOffer()
	previewed.Assigned = 0
	_, previews := dial(frames(MsgJoinPreview, number))
	seated, err := dial(frames(MsgJoinPreview, previewed, MsgJoinOffer, number))
	if err != nil {
		t.Fatal(err)
	}
	_, offers := seated.Seat()
	for what, err := range map[string]error{
		"a site that answers no HTTP":              post(garbled.URL, nil, "", http.StatusOK, nil, time.Second),
		"a site whose answer this build misreads":  post(misread.URL, nil, "", http.StatusOK, &rows, time.Second),
		"a host whose preview this build misreads": previews,
		"a host whose offer this build misreads":   offers,
	} {
		if err == nil || link.PlainLine(err.Error(), link.PlainLineMax) != err.Error() {
			t.Errorf("%s fails as %q", what, err)
		}
	}
	for _, code := range []RefusalCode{0, RefusalFull} {
		if err := (refusalField{Code: code, Error: "\x1b\x07"}).Refused(); err == nil || !strings.HasPrefix(err.Error(), "no reason given") {
			t.Errorf("a refusal of kind %d of which nothing prints reads %v, want one with no reason given", code, err)
		}
	}
	for cause, wrote := range map[error]string{errors.New(long): link.PlainLine(long, link.PlainLineMax),
		&Refusal{Code: RefusalFull, Reason: long}: link.PlainLine(long, link.PlainLineMax), errors.New("\x1b"): "no reason given"} {
		var f refusalField
		if f.Refuse(cause); f.Error != wrote {
			t.Errorf("a refusal is written as %d bytes, %.200q; want %.200q", len(f.Error), f.Error, wrote)
		}
	}
}
