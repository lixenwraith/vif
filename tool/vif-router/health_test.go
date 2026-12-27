package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// TestParseHealthReadsTheBodyTheProbeWrites pins the shape rather than an imagined
// one: the reason is free text at the end of the first line, and it appears exactly
// when the session is not ready — which is when the website most needs the record.
// A release's build is free text too.
func TestParseHealthReadsTheBodyTheProbeWrites(t *testing.T) {
	input := []byte("live=true ready=false reason=session at capacity\n" +
		"address=:7777\nbots=1\nbuild=v0.1.0 (1154b8a6)\ncapacity=2\nclock=running\nexpires_in=1m12s\n" +
		"guests=2\nmap=500x250\nphase=occupied\ntick=228\n")
	got, err := parseHealth(input)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live || got.Ready || got.Capacity != 2 || got.Clock != "running" ||
		got.ExpiresIn != "1m12s" || got.Guests != 2 || got.Bots != 1 || got.Phase != "occupied" ||
		got.Tick != 228 || got.Map != "500x250" || got.Reason != "session at capacity" || got.Build != "v0.1.0 (1154b8a6)" {
		t.Fatalf("unexpected health: %+v", got)
	}
}

// TestAPodsReportIsBoundedAsARoutedGamesIs: what a pod reports reaches the listing as
// the lifetime's and the probe's own words, a map WxH, counts a roster holds, a tick a
// page reads exactly and one printable line of its build and its reason.
func TestAPodsReportIsBoundedAsARoutedGamesIs(t *testing.T) {
	long := strings.Repeat("x", link.PlainLineMax+1)
	got, err := parseHealth([]byte("live=true ready=false reason=closing\x1b[2J \u202esoon\n" +
		"bots=120\nbuild=" + long + "\ncapacity=99\nclock=<b>\nexpires_in=<b>soon</b>\nguests=99\nmap=wide\nphase=<i>open</i>\ntick=18446744073709551615\n"))
	want := sessionHealth{Live: true, Reason: "closing[2J soon", Build: long[1:], Tick: maxListedTick,
		Capacity: parameter.MaxPlayers, Guests: parameter.MaxPlayers, Bots: parameter.MaxPlayers}
	if err != nil || got != want {
		t.Fatalf("the report was read as %+v (%v), want %+v", got, err, want)
	}
}

// TestAPodsProbeIsReadWithinItsBounds: a pod is asked GET /health at its probe port, and
// one that answers another status, more than a report holds, no report, or nothing is
// told apart in words that name no address.
func TestAPodsProbeIsReadWithinItsBounds(t *testing.T) {
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		want   string
	}{
		"a report": {func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/health" {
				w.WriteHeader(http.StatusNotFound)
			}
			_, _ = io.WriteString(w, "live=true ready=true\nphase=waiting\n")
		}, "<nil>"},
		"another status": {func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "live=true ready=true", http.StatusServiceUnavailable)
		}, "health returned HTTP 503"},
		"too long a report": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "live=true ready=true\n"+strings.Repeat("\n", maxHealthResponse))
		}, "health response exceeds 32768 bytes"},
		"no report":        {func(http.ResponseWriter, *http.Request) {}, "health response is missing live or ready"},
		"no answer":        {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "probe timed out"},
		"a broken-off one": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "probe failed"},
	} {
		pod := httptest.NewServer(tc.answer)
		p := newPodHealthProbe(5 * time.Second)
		if name == "no answer" {
			p = newPodHealthProbe(50 * time.Millisecond)
		}
		var host string
		host, p.port, _ = net.SplitHostPort(pod.Listener.Addr().String())
		state, err := p.probe(t.Context(), host)
		if fmt.Sprint(err) != tc.want || state.Live != (err == nil) {
			t.Errorf("%s was read as %+v, %v; want %s", name, state, err, tc.want)
		}
		pod.Close()
	}
	if _, err := newPodHealthProbe(time.Second).probe(t.Context(), "pod.example"); err == nil {
		t.Error("a pod named by no address was probed")
	}
}

func TestParseHealthRequiresLiveAndReady(t *testing.T) {
	if _, err := parseHealth([]byte("phase=waiting\n")); err == nil {
		t.Fatal("expected missing required fields to fail")
	}
}

func TestParseHealthRejectsMalformedValues(t *testing.T) {
	if _, err := parseHealth([]byte("live=yes\nready=true\n")); err == nil {
		t.Fatal("expected malformed boolean to fail")
	}
}
