package network

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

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

// TestAnAddressNamesAHost: whatever its scheme, an address's host is none, an IP
// address or a name, letters, digits, - and _ of any script in labels a resolver
// takes; and text that does not print, or a WebSocket link with userinfo or a
// fragment, is no address. The refusal quotes what was given and says what one is.
func TestAnAddressNamesAHost(t *testing.T) {
	label := strings.Repeat("a", 63)
	name := strings.Repeat(label+".", 3) + label[:61] // 253 bytes
	schemes := []string{"%s:7777", "%s:7777/7f3c1a", "tcp://%s:7777", "vif://%s:7777/7f3c1a", "vifs://%s:7777",
		"ws://%s:7777/vif/ws/7f3c1a", "wss://%s:7777/", "http://%s:8080", "https://%s:8443/vif/"}
	for _, tc := range []struct {
		hosts []string
		named bool
	}{
		{[]string{"", "127.0.0.1", "[::1]", "[::ffff:10.0.0.1]", "localhost", "lixen.com", "lixen.com.", "my_box-2.lan",
			"b\u00fccher.example", "\u4f8b\u3048.jp", "\u0939\u093f\u0928\u094d\u0926\u0940.example", label + ".example", name, name + "."}, true},
		{[]string{".", ".example", "a..example", "my box", "a,b", "a;b", "a$b", "a%b", "a\\b", "a'b", "(a)", "a=b", "a*", "a|b", "~",
			"\u2026", "\U0001f600.example", label + "a.example", name + "a", "a\u00a0b", "a\tb", "a\nb", "\x1b[2Ja", "\u202ea", "a\x00", "a\xff"}, false},
	} {
		for _, host := range tc.hosts {
			for _, scheme := range schemes {
				target := fmt.Sprintf(scheme, host)
				if _, err := ParseEndpoint(target); (err == nil) != tc.named {
					t.Errorf("ParseEndpoint(%q): %v; want it read %v", target, err, tc.named)
				}
			}
		}
	}
	for _, target := range []string{"[fe80::1%eth0]:7777", "vifs://[fe80::1%eth0]:7777", "wss://[fe80::1%25eth0]/7f3c1a", "https://[fe80::1%25eth0]"} {
		if e, err := ParseEndpoint(target); err != nil {
			t.Errorf("ParseEndpoint(%q): %v; want its zone read", target, err)
		} else if again, err := ParseEndpoint(e.Dialable()); err != nil || again.Addr != e.Addr {
			t.Errorf("ParseEndpoint(%q) dials %q, which reads as %+v, %v", target, e.Dialable(), again, err)
		}
	}
	for _, target := range []string{"", "lixen.com", "lixen.com:7777/7f\x1b[2J", "vif://lixen.com:7777/7f\n3c", "ws://lixen.com/\u202e7f3c1a",
		"ws://lixen.com/%1b%5b2J", "https://", "https://me@lixen.com", "wss://me@lixen.com/7f3c1a", "wss://me:pass@lixen.com/7f3c1a",
		"wss://lixen.com/7f3c1a#top", "wss://lixen.com/7f3c1a#", "wss://lixen.com:port/7f3c1a"} {
		_, err := ParseEndpoint(target)
		if err == nil {
			t.Errorf("ParseEndpoint(%q) was read, want it refused", target)
		} else if said := err.Error(); !strings.HasPrefix(said, strconv.Quote(target)+": an address is ") || PlainLine(said, len(said)) != said {
			t.Errorf("ParseEndpoint(%q) is refused as %q", target, said)
		}
	}
}

// TestASitesLinkIsOneThisBuildReads: of the routes a site answers with, only a link
// that parses is taken, the next best standing for one that does not.
func TestASitesLinkIsOneThisBuildReads(t *testing.T) {
	const front, route = "vifs://lixen.com:7777/7f3c1a", "wss://lixen.com/vif/ws/7f3c1a"
	for _, tc := range []struct{ join, ws, want string }{
		{front, route, front},
		{"vifs://lixen.com:7777/7f\x1b[2J", route, route},
		{"ssh://lixen.com/7f3c1a", "wss://lixen com/7f3c1a", ""},
	} {
		if got := slices.Concat(sessionLinks(tc.join, tc.ws), []string{""})[0]; got != tc.want {
			t.Errorf("a site answering %q and %q is joined at %q, want %q", tc.join, tc.ws, got, tc.want)
		}
	}
}
