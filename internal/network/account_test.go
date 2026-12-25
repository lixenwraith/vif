package network

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/auth/token"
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
