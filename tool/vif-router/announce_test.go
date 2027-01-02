package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	network "github.com/lixenwraith/vif/pkg/network/session"
)

// heard is an announcer over pods, whose orders a session's gate would take, kept as
// "<pod>: <line>".
func heard(t *testing.T, pods ...sessionPod) (*announcer, *[]string) {
	t.Helper()
	key := network.NewKey()
	said := new([]string)
	var mu sync.Mutex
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
			mu.Lock()
			*said = append(*said, podIP+": "+body.Say)
			mu.Unlock()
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

// TestSessionsAreToldSideBySideAndAgainWhereOneDidNotHear: a line, an operator's or a
// session's end, goes to announceAtOnce sessions at once, and a session that did not hear
// its end is told it again at the next pass, once it heard and no more.
func TestSessionsAreToldSideBySideAndAgainWhereOneDidNotHear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ends := time.Now().Add(4 * time.Minute)
		var pods []sessionPod
		for i := range 2 * announceAtOnce {
			pods = append(pods, sessionPod{ID: fmt.Sprintf("%016x", i), PodIP: fmt.Sprintf("10.42.0.%d", i), Ends: ends})
		}
		n := newAnnouncer(func(context.Context) ([]sessionPod, error) { return pods, nil }, network.NewKey(),
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		var posts, at, most atomic.Int32
		deaf := pods[3].PodIP
		n.post = func(_ context.Context, podIP string, _ []byte) error {
			posts.Add(1)
			for now := at.Add(1); ; {
				if was := most.Load(); now <= was || most.CompareAndSwap(was, now) {
					break
				}
			}
			defer at.Add(-1)
			time.Sleep(time.Second)
			if podIP == deaf {
				return errors.New("probe refused")
			}
			return nil
		}
		for name, tell := range map[string]func() int{
			"a session's end": func() int { n.pass(t.Context(), time.Now()); return len(n.told) },
			"an operator's line": func() int {
				heard, failed, err := n.sayAll(t.Context(), "Hello", "")
				if err != nil || failed[pods[3].ID] != "probe refused" {
					t.Errorf("the one that did not hear is reported %v, %v", failed, err)
				}
				return heard
			},
		} {
			began := time.Now()
			most.Store(0)
			if heard := tell(); heard != len(pods)-1 || time.Since(began) != 2*time.Second || most.Load() != announceAtOnce {
				t.Errorf("%s reached %d of %d in %s, %d at once; want all but one in 2s, %d at once",
					name, heard, len(pods), time.Since(began), most.Load(), announceAtOnce)
			}
		}
		for i, want := range []int32{1, 1, 0} { // unheard again, then heard, then nobody left to tell
			if i == 1 {
				deaf = ""
			}
			posts.Store(0)
			if n.pass(t.Context(), time.Now()); posts.Load() != want {
				t.Errorf("pass %d after it told %d session(s), want %d", i+1, posts.Load(), want)
			}
		}
	})
}

// TestAnOrderIsPostedToAPodsProbePort: an order is POSTed to /order as it was signed, and
// an answer but 204 is the session's reason, cut short.
func TestAnOrderIsPostedToAPodsProbePort(t *testing.T) {
	type post struct{ method, path, body string }
	seen := make(chan post, 1)
	status, why := http.StatusNoContent, ""
	pod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen <- post{r.Method, r.URL.Path, string(body)}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, why)
	}))
	t.Cleanup(pod.Close)
	n := newAnnouncer(nil, network.NewKey(), nil)
	var host string
	host, n.port, _ = net.SplitHostPort(pod.Listener.Addr().String())
	const order = `{"body":"signed"}`
	if err := n.post(t.Context(), host, []byte(order)); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != (post{http.MethodPost, "/order", order}) {
		t.Fatalf("the pod was sent %+v", got)
	}
	status, why = http.StatusForbidden, "not this session's"+strings.Repeat(".", 1<<10)
	if err := n.post(t.Context(), host, []byte(order)); err == nil || !strings.HasPrefix(err.Error(), "the session answered 403: not this session's.") ||
		len(err.Error()) > 300 {
		t.Fatalf("an order the session refused was answered %v", err)
	}
	if err := n.post(t.Context(), "pod.example", nil); err == nil {
		t.Fatal("a pod named by no address was sent an order")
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
	slices.Sort(*said) // the sessions of one line are told in no order
	slices.Sort(want)
	if !slices.Equal(*said, want) {
		t.Fatalf("the sessions were told %q, want %q", *said, want)
	}
}

// TestOnlyTheNodeItselfDropsARoutedGame: /admin/drop ends the routed game named, its
// host told why and the next list read without its row, for a request from loopback
// that names no player; any other is answered as a path nobody serves. A name no door
// is published under is a 404, and a fleet session's a 409 naming what deletes it.
func TestOnlyTheNodeItselfDropsARoutedGame(t *testing.T) {
	addr, hub := startDoorFrontDoor(t, startPod(t), 4, nil, routesGames)
	server := newAPIServer(&fakeSessionAllocator{sessions: []session{{ID: routedID}}}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{ClientAddressHeader: "X-Real-IP"}, nil, nil)
	server.routeDoors(hub)
	said := make(chan string, 1)
	tunnel := &network.DoorTunnel{Router: addr, Public: true, Said: func(text string) { said <- text },
		Game: func() network.GameState { return network.GameState{Phase: "occupied", Capacity: 3} }}
	echoDoor(t, tunnel, nil)
	id := tunnel.Held().ID
	ask := func(method, path, from, player, body string) (int, string) {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.RemoteAddr = from
		if player != "" {
			request.Header.Set("X-Real-IP", player)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response.Code, response.Body.String()
	}
	rows := func() int {
		_, body := ask(http.MethodGet, "/vif/api/sessions", "127.0.0.1:4000", "", "")
		var list sessionsResponse
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			t.Fatal(err)
		}
		return len(list.Sessions)
	}
	drop := func(from, player, session string) (int, string) {
		return ask(http.MethodPost, "/admin/drop", from, player, `{"session":"`+session+`"}`)
	}
	nobodys, nothing := ask(http.MethodPost, "/admin/nothing", "127.0.0.1:4000", "", "{}")
	for _, from := range [][2]string{{"203.0.113.5:4000", ""}, {"127.0.0.1:4000", "203.0.113.5"}} {
		if code, body := drop(from[0], from[1], id); code != nobodys || body != nothing || !hub.Has(id) {
			t.Fatalf("a drop from %s naming player %q was answered %d %q, the game kept %t; want a path nobody serves",
				from[0], from[1], code, body, hub.Has(id))
		}
	}
	if code, body := drop("127.0.0.1:4000", "", "00000000000000aa"); code != http.StatusNotFound || !strings.Contains(body, `"code":"unknown_session"`) {
		t.Fatalf("a drop of a name nobody publishes under was answered %d %s", code, body)
	}
	if code, body := drop("127.0.0.1:4000", "", routedID); code != http.StatusConflict ||
		!strings.Contains(body, `"code":"hosted_session"`) || !strings.Contains(body, "deploy/k3s/session.sh delete") {
		t.Fatalf("a drop of a fleet session was answered %d %s; want what deletes one named", code, body)
	}
	if n := rows(); n != 2 {
		t.Fatalf("listed %d row(s), want the fleet session and the routed game", n)
	}
	if code, body := drop("127.0.0.1:4000", "", id); code != http.StatusOK || strings.TrimSpace(body) != `{"dropped":true,"kind":"routed"}` {
		t.Fatalf("the node's drop was answered %d %s", code, body)
	}
	if n := rows(); n != 1 || hub.Has(id) {
		t.Fatalf("after the drop the list holds %d row(s) and the hub the door %t; want the fleet session alone", n, hub.Has(id))
	}
	select {
	case text := <-said:
		if text != dropSaid {
			t.Fatalf("the dropped game's host was told %q, want %q", text, dropSaid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the dropped game's host was told nothing")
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
	controller := newAllocator(&fakeKube{}, fakeHealth{}, cfg)
	workload, err := controller.resolve(sessionRequest{held: true}, controller.limits())
	if err != nil || workload.FirstJoin != "15m0s" {
		t.Fatalf("a held session waits %s for its first guest (%v), want its 15m0s of life", workload.FirstJoin, err)
	}
}
