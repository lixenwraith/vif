package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/network"
)

// heard is an announcer over pods, whose orders a session's gate would take, kept as
// "<pod>: <line>".
func heard(t *testing.T, pods ...sessionPod) (*announcer, *[]string) {
	t.Helper()
	key := network.NewKey()
	said := new([]string)
	n := newAnnouncer(func(context.Context) ([]sessionPod, error) { return pods, nil }, key,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	n.post = func(_ context.Context, podIP string, order []byte) error {
		var shown network.Signed
		if err := json.Unmarshal(order, &shown); err != nil {
			t.Fatal(err)
		}
		for _, to := range pods {
			if to.PodIP != podIP {
				continue
			}
			body, err := (&network.TicketGate{Keys: [][]byte{key.Public()}, Session: to.ID}).Order(&shown)
			if err != nil {
				t.Fatalf("session %s refused its order: %v", to.ID, err)
			}
			*said = append(*said, podIP+": "+body.Say)
		}
		return nil
	}
	return n, said
}

// TestASessionIsToldItsEndAheadOfIt: at each lead before its Job's deadline a session
// is sent one order its gate takes, worded with what is left; a standing session,
// which has no deadline, is told nothing.
func TestASessionIsToldItsEndAheadOfIt(t *testing.T) {
	t.Parallel()
	ends := time.Unix(1_800_000_000, 0)
	n, said := heard(t, sessionPod{ID: "abcdabcdabcdabcd", PodIP: "10.42.0.9", Ends: ends},
		sessionPod{ID: "fighter", PodIP: "10.42.0.10"})
	for _, left := range []time.Duration{6 * time.Minute, 5 * time.Minute, 4*time.Minute + 55*time.Second,
		61 * time.Second, 58 * time.Second, 30 * time.Second} {
		n.pass(context.Background(), ends.Add(-left))
	}
	want := []string{"10.42.0.9: This server closes in 5 minutes", "10.42.0.9: This server closes in 1 minute"}
	if !slices.Equal(*said, want) {
		t.Fatalf("the sessions were told %q, want %q", *said, want)
	}
}

// TestOnlyTheNodeItselfAnnounces: /admin/announce says an operator's line to every
// session, or to the one named, for a request from loopback that names no player;
// the edge's requests, which do, and any other address are answered as no path.
func TestOnlyTheNodeItselfAnnounces(t *testing.T) {
	t.Parallel()
	n, said := heard(t, sessionPod{ID: "aaaaaaaaaaaaaaaa", PodIP: "10.42.0.9"}, sessionPod{ID: "bbbbbbbbbbbbbbbb", PodIP: "10.42.0.10"})
	server := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{ClientAddressHeader: "X-Real-IP"}, nil, nil)
	server.announcer = n
	post := func(from, player, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/admin/announce", strings.NewReader(body))
		request.RemoteAddr = from
		if player != "" {
			request.Header.Set("X-Real-IP", player)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	const line = `{"text":"Servers restart for an update in 1 minute"}`
	if got := post("203.0.113.5:4000", "", line); got.Code != http.StatusNotFound {
		t.Fatalf("another machine's announcement was answered %d", got.Code)
	}
	if got := post("127.0.0.1:4000", "203.0.113.5", line); got.Code != http.StatusNotFound || len(*said) != 0 {
		t.Fatalf("a request the edge passed was answered %d, the sessions told %q", got.Code, *said)
	}
	if got := post("127.0.0.1:4000", "", line); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"heard":2`) {
		t.Fatalf("the node's announcement was answered %d %s", got.Code, got.Body)
	}
	if got := post("127.0.0.1:4000", "", `{"text":"For one","session":"bbbbbbbbbbbbbbbb"}`); got.Code != http.StatusOK {
		t.Fatalf("an announcement to one session was answered %d %s", got.Code, got.Body)
	}
	want := []string{"10.42.0.9: Servers restart for an update in 1 minute",
		"10.42.0.10: Servers restart for an update in 1 minute", "10.42.0.10: For one"}
	if !slices.Equal(*said, want) {
		t.Fatalf("the sessions were told %q, want %q", *said, want)
	}
}

// TestAnOperatorsHeldSessionWaitsItsLifeForAGuest: a create the node itself posts
// to /admin/sessions with hold is charged to nobody and waits for its first guest
// as long as it lives, so it holds a place of the fleet with nobody in it.
func TestAnOperatorsHeldSessionWaitsItsLifeForAGuest(t *testing.T) {
	t.Parallel()
	backend := &fakeSessionAllocator{created: session{ID: "abc"}}
	server := newAPIServer(backend, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{Workload: workloadConfig{FirstJoin: "2m"}, ClientAddressHeader: "X-Real-IP", ClientCreates: 1}, nil, nil)
	for i, from := range []string{"203.0.113.5:4000", "127.0.0.1:4000", "127.0.0.1:4001"} {
		request := httptest.NewRequest(http.MethodPost, "/admin/sessions", strings.NewReader(`{"scenario":"td","hold":true}`))
		request.RemoteAddr = from
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if want := []int{http.StatusNotFound, http.StatusCreated, http.StatusCreated}[i]; response.Code != want {
			t.Fatalf("a create from %s was answered %d, want %d", from, response.Code, want)
		}
	}
	if !backend.requested.held || backend.requested.Scenario != "td" {
		t.Fatalf("the operator's create asked for %+v, want td held", backend.requested)
	}
	cfg := testAllocatorConfig(t)
	cfg.Workload.Lifetime = 15 * time.Minute
	workload, err := newAllocator(&fakeKube{}, fakeHealth{}, cfg).resolve(sessionRequest{held: true})
	if err != nil || workload.FirstJoin != "15m0s" {
		t.Fatalf("a held session waits %s for its first guest (%v), want its 15m0s of life", workload.FirstJoin, err)
	}
}
