package network

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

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
	for _, target := range []string{"[fe80::1%eth0]:7777", "vifs://[fe80::1%eth 0]:7777", "wss://[fe80::1%25eth0]/7f3c1a", "https://[fe80::1%25eth%200%5b1]:8443/vif/?x#y"} {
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

// TestAFarEndsWordsAreOnePrintableLine: what a route or a feed says of itself is read as
// one line a player may be shown: what prints of it, cut within PlainLineMax on a whole
// character. Words of which none print are none.
func TestAFarEndsWordsAreOnePrintableLine(t *testing.T) {
	said := "The site is full\x1b[2J,\r\n\ttry \u202elater" + strings.Repeat("\u00e9", PlainLineMax)
	want := "The site is full[2J,try later" + strings.Repeat("\u00e9", (PlainLineMax-29)/2)
	words := said
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": words}})
	}))
	defer site.Close()
	route := strings.Replace(site.URL, "http", "ws", 1) + "/7f3c1a"

	_, turned := dialWebSocket(route, 5*time.Second, nil)
	for what, got := range map[string]string{
		"a route's refusal": fmt.Sprint(turned),
		"a feed's end":      feedEnded(feedRecord(FeedEnd, []byte{1}, []byte(said))).Reason,
	} {
		if got != want {
			t.Errorf("%s reads %q, want %q", what, got, want)
		}
	}

	garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_, _ = io.WriteString(conn, strings.Repeat("x", 2*PlainLineMax)+"\r\n\r\n")
			_ = conn.Close()
		}
	}))
	defer garbled.Close()
	_, err := Dial(strings.Replace(garbled.URL, "http", "ws", 1), DefaultConfig())
	if err == nil || !prints(err.Error()) || len(err.Error()) > PlainLineMax {
		t.Errorf("a route no HTTP answered fails as %q", err)
	}

	words = "\x1b\x07"
	if _, err := dialWebSocket(route, 5*time.Second, nil); err == nil || !strings.Contains(err.Error(), "403 Forbidden") {
		t.Errorf("a refusal of which nothing prints reads %v, want its status", err)
	}
}

// hostPattern is a name an address may give, as TestAnAddressNamesAHost has it.
var hostPattern = regexp.MustCompile(`^[-_\pL\pM\p{Nd}]+(\.[-_\pL\pM\p{Nd}]+)*\.?$`)

// FuzzParseEndpoint: a target read as an address prints, names a host that is none, an
// IP address or a name, and is read again, from what a dial of it is given, as the
// same endpoint; a target refused is refused in one line that prints.
func FuzzParseEndpoint(f *testing.F) {
	for _, target := range []string{"host.example:7777", "tcp://:7777", "vif://host.example:7777/7f3c1a", "vifs://[fe80::1%eth0]:7777/7f3c1a",
		"ws://127.0.0.1:7779/", "wss://site.example/vif/ws/7f3c1a?x=1", "https://[fe80::1%25eth%200%5b]:8443/vif/#top", "http://b%C3%BCcher.example.:80",
		"wss://me@host.example/7f3c1a", "wss://host.example/7f%1b3c", "host.example:7777/\x1b[2J", "ws://a..b:1/", "ftp://host.example:21",
		"host.example", "vif://vif://a:1/b"} {
		f.Add(target)
	}
	f.Fuzz(func(t *testing.T, target string) {
		printing := func(s string) bool {
			return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
		}
		e, err := ParseEndpoint(target)
		if err != nil {
			if !printing(err.Error()) {
				t.Fatalf("%q is refused as %q", target, err)
			}
			return
		}
		host := ""
		if e.Scheme == SchemeTCP {
			host, _, err = net.SplitHostPort(e.Addr)
		} else if u, parsed := url.Parse(e.Addr); parsed == nil {
			host = u.Hostname()
		} else {
			err = parsed
		}
		_, ip := netip.ParseAddr(host)
		if err != nil || !printing(e.Addr) || !printing(e.Name) || host != "" && ip != nil && !hostPattern.MatchString(host) {
			t.Fatalf("%q is read as %+v, whose host is %q (%v)", target, e, host, err)
		}
		again, err := ParseEndpoint(e.Dialable())
		if e.Scheme == SchemeTCP {
			e.Name = "" // it travels apart (Config.SessionName)
		}
		if err != nil || again != e {
			t.Fatalf("%q dials %q, read as %+v (%v), want %+v", target, e.Dialable(), again, err, e)
		}
	})
}

// TestADoorsKeyIsTheOneItsCallerGives: a key given is the one served with, an empty
// one refused, and the certificate's own PEM is read for a key only where none is.
func TestADoorsKeyIsTheOneItsCallerGives(t *testing.T) {
	block := func(kind string, der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}) }
	made := func() (cert, key []byte) {
		cfg, err := SelfSignedTLS(nil)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(cfg.Certificates[0].PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		return block("CERTIFICATE", cfg.Certificates[0].Certificate[0]), block("PRIVATE KEY", der)
	}
	cert, key := made()
	_, other := made()
	both := slices.Concat(cert, key)
	for name, tt := range map[string]struct {
		cert, key []byte
		served    bool
	}{
		"its key apart":           {cert, key, true},
		"its key beside it":       {both, nil, true},
		"no key":                  {cert, nil, false},
		"an empty key":            {both, []byte{}, false},
		"another's, over its own": {both, other, false},
	} {
		if cfg, err := LoadTLS(tt.cert, tt.key); (err == nil) != tt.served || tt.served && Fingerprint(cfg) == "" {
			t.Errorf("%s: served %t, %v", name, err == nil, err)
		}
	}
}
