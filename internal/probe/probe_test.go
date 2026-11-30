package probe

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lixenwraith/vif/internal/status"
)

func serve(t *testing.T, snap func() Snapshot, reg *status.Registry) string {
	t.Helper()
	s, err := New("127.0.0.1:0", snap, reg)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := s.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return "http://" + s.Addr()
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("get %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// TestHealthCodeIsLivenessAndTheBodyIsEverythingElse pins the collapse of the two
// old probes into one. The code answers exactly one question — should this process
// still be running — and readiness, which is a different question with a different
// audience, is a field an allocator reads rather than a failure it infers.
func TestHealthCodeIsLivenessAndTheBodyIsEverythingElse(t *testing.T) {
	t.Parallel()
	var state atomic.Pointer[Snapshot]
	state.Store(&Snapshot{Live: true, Ready: true, Detail: map[string]string{"phase": "occupied"}})
	base := serve(t, func() Snapshot { return *state.Load() }, nil)

	code, body := get(t, base+"/health")
	if code != http.StatusOK {
		t.Fatalf("a live run answered /health with %d", code)
	}
	if !strings.Contains(body, "live=true ready=true") || !strings.Contains(body, "phase=occupied") {
		t.Fatalf("the body does not carry the run's own words: %q", body)
	}

	// Full, or draining: not a process to restart, and not one to send a player to.
	state.Store(&Snapshot{Live: true, Ready: false, Reason: "session at capacity"})
	code, body = get(t, base+"/health")
	if code != http.StatusOK {
		t.Fatalf("a full but live run answered %d, want 200; being full is not a fault", code)
	}
	if !strings.Contains(body, "ready=false") || !strings.Contains(body, "session at capacity") {
		t.Fatalf("the body did not say it was full: %q", body)
	}

	// Stalled: the one condition the code exists to report.
	state.Store(&Snapshot{Live: false, Ready: false, Reason: "clock stalled"})
	code, body = get(t, base+"/health")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("a stalled run answered %d, want 503", code)
	}
	if !strings.Contains(body, "clock stalled") {
		t.Fatalf("the body did not carry the reason: %q", body)
	}
}

// TestTheRetiredProbePathsAreGone keeps the collapse honest. A manifest still
// pointing at /healthz must fail loudly rather than fall through to something that
// answers 200 for a different reason.
func TestTheRetiredProbePathsAreGone(t *testing.T) {
	t.Parallel()
	base := serve(t, func() Snapshot { return Snapshot{Live: true, Ready: true} }, nil)
	for _, path := range []string{"/healthz", "/readyz"} {
		if code, _ := get(t, base+path); code != http.StatusNotFound {
			t.Fatalf("%s answered %d, want 404", path, code)
		}
	}
}

// TestMetricsRenderTheRegistry covers the exposition. It is a rendering of state
// that already exists, so the test that matters is that every kind of cell reaches
// the output and that the names it produces are ones a scrape will accept.
func TestMetricsRenderTheRegistry(t *testing.T) {
	t.Parallel()
	reg := status.NewRegistry()
	reg.Ints.Get("network.peers").Store(3)
	reg.Bools.Get("drain.paused").Store(true)
	reg.Floats.Get("snapshot.cadence.ticks").Set(4.5)
	reg.Strings.Get("fsm.main.state").Store("MainEscalate")

	base := serve(t, func() Snapshot { return Snapshot{Live: true, Ready: true} }, reg)
	code, body := get(t, base+"/metrics")
	if code != http.StatusOK {
		t.Fatalf("/metrics answered %d", code)
	}

	for _, want := range []string{
		"vif_network_peers 3",
		"vif_drain_paused 1",
		"vif_snapshot_cadence_ticks 4.5",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("exposition is missing %q:\n%s", want, body)
		}
	}
	// Strings are states rather than numbers; their exposition is a label set this
	// does not model, so they are omitted rather than rendered as something false.
	if strings.Contains(body, "MainEscalate") {
		t.Fatal("a string cell reached the exposition")
	}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		name, _, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("line is not a sample: %q", line)
		}
		if !validMetricName(name) {
			t.Fatalf("%q is not a name a scrape accepts", name)
		}
	}
}

// TestMetricsSurviveAnAbsentRegistry: a run with nothing to report is not a run
// that is broken, so the endpoint answers empty rather than failing.
func TestMetricsSurviveAnAbsentRegistry(t *testing.T) {
	t.Parallel()
	base := serve(t, func() Snapshot { return Snapshot{Live: true} }, nil)
	if code, body := get(t, base+"/metrics"); code != http.StatusOK || body != "" {
		t.Fatalf("absent registry answered %d %q", code, body)
	}
}

func validMetricName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_' || r == ':',
			r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// TestAnOrderIsTheRunsToTakeOrRefuse: /order hands a POSTed body to the run and
// answers with its verdict; with no taker, or by another method, it is no path.
func TestAnOrderIsTheRunsToTakeOrRefuse(t *testing.T) {
	t.Parallel()
	serve := func(take func([]byte) error) string {
		s, err := New("127.0.0.1:0", func() Snapshot { return Snapshot{Live: true} }, nil)
		if err != nil {
			t.Fatal(err)
		}
		if take != nil {
			s.TakeOrders(take)
		}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return "http://" + s.Addr() + "/order"
	}
	post := func(url, body string) int {
		resp, err := http.Post(url, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	var taken string
	url := serve(func(body []byte) error {
		if string(body) == "refuse" {
			return errors.New("not this session's")
		}
		taken = string(body)
		return nil
	})
	if code := post(url, "an order"); code != http.StatusNoContent || taken != "an order" {
		t.Fatalf("an order was answered %d, the run handed %q", code, taken)
	}
	if code := post(url, "refuse"); code != http.StatusForbidden {
		t.Fatalf("an order the run refused was answered %d", code)
	}
	if resp, err := http.Get(url); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a GET of /order was answered %v, %v", resp, err)
	}
	if code := post(serve(nil), "an order"); code != http.StatusNotFound {
		t.Fatalf("a run that takes no orders answered %d", code)
	}
}
