package network

import (
	"crypto/tls"
	"strings"
	"testing"
)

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
			if cfg.DoorPin, err = PinDoor("", cfg.Address, fingerprint); err != nil {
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
		pin, err := PinDoor(site, door+"/7f3c1a", Fingerprint(own))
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
