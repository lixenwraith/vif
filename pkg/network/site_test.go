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
	answer := siteSession{JoinTarget: "vifs://door.example:7777/7f3c1a", WSURL: "wss://door.example/vif/ws/7f3c1a"}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer site.Close()
	named := func(fingerprint string) (string, DoorPin, error) {
		answer.DoorFingerprint = fingerprint
		return RequestSession(site.URL, 0, 0, "", "", 5*time.Second)
	}
	reaches := func(trust, served *tls.Config) bool {
		near, far := Pipe()
		defer near.Close()
		go func() { _ = tls.Server(far, served).Handshake() }()
		_, err := secureClient(near, "door.example:7777", trust, 5*time.Second)
		return err == nil
	}

	pin := Fingerprint(door)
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

// TestADialOfAPinnedDoorTakesNoOtherCertificate: a session's pin holds the door it
// names to its certificate in the dial itself, a front door's and a wss one's alike.
func TestADialOfAPinnedDoorTakesNoOtherCertificate(t *testing.T) {
	served, err := SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", served)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.(*tls.Conn).Handshake()
			_ = conn.Close()
		}
	}()
	for _, scheme := range []string{"vifs://", "wss://"} {
		for fingerprint, theirs := range map[string]bool{Fingerprint(served): true, "sha256:" + strings.Repeat("00", 32): false} {
			cfg := DebugConfig(RolePeer, scheme+ln.Addr().String())
			if cfg.DoorPin, err = pinDoor("", cfg.Address, fingerprint); err != nil {
				t.Fatal(err)
			}
			_, err := Dial(cfg.Address, cfg)
			if other := err != nil && strings.Contains(err.Error(), "does not match the fingerprint"); other == theirs {
				t.Errorf("a dial of %s pinned to %s: %v; want its certificate taken %t", cfg.Address, fingerprint, err, theirs)
			}
		}
	}
}

// TestASitesPinIsReadAtTheDoorItNamesAlone: a dial of a pinned door, for any session
// there and its host in any case, trusts it by the pin, and a dial of any other, the
// browser route at the same host among them, by none; under -ca every dial goes by that.
// Its own host's https site alone vouches for the pin.
func TestASitesPinIsReadAtTheDoorItNamesAlone(t *testing.T) {
	const door = "vifs://site.example:7777"
	own, err := SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	for site, vouched := range map[string]bool{
		"https://site.example": true, "https://SITE.example:8443": true, "http://site.example": false, "https://other.example": false,
	} {
		pin, err := pinDoor(site, door+"/7f3c1a", Fingerprint(own))
		if err != nil || pin.Vouched != vouched {
			t.Errorf("%s vouches for the door at %s: %t, %v; want %t", site, door, pin.Vouched, err, vouched)
		}
		named := &tls.Config{}
		for addr, pinned := range map[string]bool{
			door: true, "vifs://SITE.example:7777/0cd5aa": true, "vifs://site.example:7778": false, "vif://site.example:7777": false,
			"vifs://next.example:7777": false, "wss://site.example/vif/ws/7f3c1a": false,
		} {
			e, err := ParseEndpoint(addr)
			if err != nil {
				t.Fatal(err)
			}
			if got := (&Config{DoorPin: pin}).trust(e); (got != nil) != pinned || pinned && got != pin.TLS {
				t.Errorf("a dial of %s goes by the pin of %s: %t, want %t", addr, pin.Addr, got != nil, pinned)
			}
			if got := (&Config{DoorPin: pin, TLS: named}).trust(e); got != named {
				t.Errorf("a dial of %s does not go by what -ca names", addr)
			}
		}
	}
}
