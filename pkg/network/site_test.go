package network

import (
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	door, err := SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	issuer := filepath.Join(t.TempDir(), "issuer.pem")
	doc := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: door.Certificates[0].Certificate[0]})
	if err := os.WriteFile(issuer, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := TrustTLS(issuer); err != nil {
		t.Fatalf("-ca takes no %s: %v", issuer, err)
	}
	var answered string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(siteSession{JoinTarget: "vifs://door.example:7777/7f3c1a", DoorFingerprint: answered})
	}))
	defer site.Close()
	named := func(answer string) (*tls.Config, error) {
		answered = answer
		_, fingerprint, err := RequestSession(site.URL, 0, 0, "", "", 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return PinTLS(fingerprint)
	}
	reaches := func(trust, served *tls.Config) bool {
		near, far := Pipe()
		defer near.Close()
		go func() { _ = tls.Server(far, served).Handshake() }()
		_, err := secureClient(near, "door.example:7777", trust, 5*time.Second)
		return err == nil
	}

	pin := Fingerprint(door)
	trust, err := named(pin)
	if err != nil || !reaches(trust, door) || reaches(trust, other) {
		t.Fatalf("a site naming %s does not pin that door alone: %v", pin, err)
	}
	for why, answer := range map[string]string{
		"a PEM file's path":             issuer,
		"a short digest":                pin[:len(pin)-2],
		"a digest with digits after it": pin + "00",
		"a digest with text after it":   pin + " " + strings.Repeat("x", 200),
		"a digest under no sha256: tag": strings.TrimPrefix(pin, "sha256:"),
	} {
		if _, err := named(answer); err == nil || len(err.Error()) > 160 {
			t.Errorf("a site naming its door by %s: %v", why, err)
		}
	}
}
