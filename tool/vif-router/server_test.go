package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/auth/token"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/siteapi"
	"github.com/lixenwraith/vif/pkg/websocket"
)

type fakeSessionAllocator struct {
	created   session
	sessions  []session
	requested sessionRequest
	given     fleetLimits // what the last create was held to
	creates   int
	bounds    fleetLimits
	limitsAsk int // walks of the scenario volume, which limits is
	podIP     string
	createErr error
	listErr   error
	readyErr  error
	routeErr  error
	lists     int
	full      bool         // no room for a create
	kept      string       // the session it keeps standing
	starting  atomic.Int32 // lookups left that find the kept one being made anew
}

func (f *fakeSessionAllocator) createSession(_ context.Context, req sessionRequest, bounds fleetLimits) (session, error) {
	f.creates++
	f.requested, f.given = req, bounds
	return f.created, f.createErr
}

func (f *fakeSessionAllocator) limits() fleetLimits {
	f.limitsAsk++
	return f.bounds
}

func (f *fakeSessionAllocator) listSessions(context.Context) ([]session, error) {
	f.lists++
	return slices.Clone(f.sessions), f.listErr // each reading its own, as the allocator's is
}

func (f *fakeSessionAllocator) sessionsRoom(context.Context) (int, error) {
	if f.full {
		return 0, nil
	}
	return 1, nil
}

func (f *fakeSessionAllocator) ready(context.Context) error { return f.readyErr }

func (f *fakeSessionAllocator) routeSession(context.Context, string, network.AdmissionKind) (string, error) {
	if f.starting.Add(-1) >= 0 {
		return "", errFeedOver
	}
	return f.podIP, f.routeErr
}

func (f *fakeSessionAllocator) standing(id string) bool { return id == f.kept }

func testServer(allocator sessionAllocator) *apiServer {
	return newAPIServer(allocator, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, allocatorConfig{}, nil, nil)
}

// testWebServer publishes the browser route, which an ordinary test server does
// not: the two halves of the fleet are refusable independently.
func testWebServer(allocator sessionAllocator) *apiServer {
	return newAPIServer(allocator, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{WebOrigin: "https://site.example"}, newHolds(2), nil)
}

func TestPostSession(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc", JoinTarget: "vif://play.example.com:7777/abc", Routable: true}}
	request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	testServer(backend).ServeHTTP(response, request)

	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"id":"abc"`) ||
		!strings.Contains(response.Body.String(), `"join_target":"vif://play.example.com:7777/abc"`) {
		t.Fatalf("unexpected body: %s", response.Body.String())
	}
}

// TestARequestsBodyIsOneObjectOfItsOwnFields: every route that takes a body refuses one
// that is no object, names a field the route has none of, or holds anything after it.
func TestARequestsBodyIsOneObjectOfItsOwnFields(t *testing.T) {
	const session = `"session":"0123456789abcdef"`
	for path, fields := range map[string]string{"/vif/api/sessions": `"players":2`, "/admin/sessions": `"hold":true`,
		"/admin/announce": `"text":"Hello",` + session, "/admin/drop": session} {
		ask := func(body string) int {
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			request.RemoteAddr = "127.0.0.1:4000"
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			testServer(&fakeSessionAllocator{}).ServeHTTP(response, request)
			return response.Code
		}
		whole := "{" + fields + "}"
		if got := ask(" " + whole + "\n"); got == http.StatusBadRequest {
			t.Errorf("%s refused %s", path, whole)
		}
		for _, body := range []string{whole + "}", whole + "]", whole + whole, "[" + whole + "]", "null",
			"{" + fields + `,"image":"arbitrary"}`, whole + strings.Repeat(" ", maxCreateBody) + "x"} {
			if got := ask(body); got != http.StatusBadRequest && got != http.StatusRequestEntityTooLarge {
				t.Errorf("%s answered %d to %.80s", path, got, body)
			}
		}
	}
}

func TestPostSessionReportsFleetFull(t *testing.T) {
	backend := &fakeSessionAllocator{createErr: errFleetFull}
	request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
	response := httptest.NewRecorder()

	testServer(backend).ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") == "" {
		t.Fatalf("status = %d, headers = %v", response.Code, response.Header())
	}
	if !strings.Contains(response.Body.String(), `"code":"fleet_full"`) {
		t.Fatalf("unexpected body: %s", response.Body.String())
	}
}

func TestPostSessionReportsCancellation(t *testing.T) {
	backend := &fakeSessionAllocator{createErr: context.Canceled}
	request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
	response := httptest.NewRecorder()

	testServer(backend).ServeHTTP(response, request)

	if response.Code != http.StatusRequestTimeout || !strings.Contains(response.Body.String(), `"code":"request_canceled"`) {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestGetSessionsAlwaysReturnsArray(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil)
	response := httptest.NewRecorder()

	testServer(&fakeSessionAllocator{
		bounds: fleetLimits{PlayersMax: 4, PlayersDefault: 4, LogLevels: []string{"info"},
			LogLevelDefault: "info", SizeDefault: sizeFirst, Scenarios: []string{"fighter"}},
	}).ServeHTTP(response, request)

	want := `{"sessions":[],"limits":{"players_max":4,"players_default":4,"bots_max":0,` +
		`"log_levels":["info"],"log_level_default":"info","size_default":"first","scenarios":["fighter"],` +
		`"sessions_max":0,"sessions_room":1,"doors":0,"doors_max":0,"spectators_max":0,"spectators_per_address":0,"client_joins":0,` +
		`"carried":0,"carried_max":0,"players_room":0,"spectators_room":0},"create_wait_s":0}`
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

// TestARowCarryingEveryConnectionItIsRoutedListsNoPlace: a session that holds
// -route-max connections is refused the next, so its row says a dial would be given
// no place, and says so again once one is let go.
func TestARowCarryingEveryConnectionItIsRoutedListsNoPlace(t *testing.T) {
	server := testWebServer(&fakeSessionAllocator{sessions: []session{{ID: routedID, Routable: true,
		State: sessionHealth{Live: true, Ready: true, Capacity: 15, Guests: 2}}}})
	ready := func() sessionHealth {
		server.forgetFleet()
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil))
		var listed sessionsResponse
		if err := json.NewDecoder(response.Body).Decode(&listed); err != nil || len(listed.Sessions) != 1 {
			t.Fatalf("listing: %v, %d sessions", err, len(listed.Sessions))
		}
		return listed.Sessions[0].State
	}
	first, _ := server.held.hold(routedID, server.held.max)
	if got := ready(); !got.Ready {
		t.Fatalf("a row with a connection to spare lists %+v", got)
	}
	if _, ok := server.held.hold(routedID, server.held.max); !ok {
		t.Fatal("the second of two connections was refused")
	}
	if got := ready(); got.Ready || got.Reason != errRouteBusy.Reason {
		t.Fatalf("a row carrying every connection it is routed lists ready %t, %q; want no place, as a dial is told", got.Ready, got.Reason)
	}
	first()
	if got := ready(); !got.Ready {
		t.Fatalf("once a connection was let go the row lists %+v", got)
	}
}

// TestGetSessionsNamesScenarioDescriptionsBesideTheList keeps the list a list of
// names: descriptions are an object beside it, absent when there are none above.
func TestGetSessionsNamesScenarioDescriptionsBesideTheList(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil)
	response := httptest.NewRecorder()

	testServer(&fakeSessionAllocator{
		bounds: fleetLimits{PlayersMax: 4, LogLevels: []string{"info"},
			Scenarios: []string{"fighter", "td"}, Descriptions: map[string]string{"td": "Hold the line."}},
	}).ServeHTTP(response, request)

	want := `"scenarios":["fighter","td"],"scenario_descriptions":{"td":"Hold the line."},"sessions_max":0`
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

// TestPostSessionCarriesTheChoicesItNames pins the one thing a caller may select. A
// field the allocator dropped would be a session silently unlike the one the page
// offered, which is worse than a refusal.
func TestPostSessionCarriesTheChoicesItNames(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc"}}
	request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions",
		strings.NewReader(`{"players":2,"bots":1,"log_level":"debug","size":"160x48"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	testServer(backend).ServeHTTP(response, request)

	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if backend.requested != (sessionRequest{Players: 2, Bots: 1, LogLevel: "debug", Size: "160x48"}) {
		t.Fatalf("the allocator was asked for %+v", backend.requested)
	}
}

// TestATerminalIsHandedTheLinkItAskedFor holds vif's own client to this handler: a
// created session comes back as the front door's link, and a refusal as its message.
func TestATerminalIsHandedTheLinkItAskedFor(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc", JoinTarget: "vif://site.example:7777/abc"}}
	site := httptest.NewServer(testServer(backend))
	defer site.Close()
	got, _, err := siteapi.RequestSession(site.URL, 2, 1, "fighter", "")
	if err != nil || got != backend.created.JoinTarget {
		t.Fatalf("RequestSession = %q, %v; want %q", got, err, backend.created.JoinTarget)
	}
	if backend.requested != (sessionRequest{Players: 2, Bots: 1, Scenario: "fighter"}) {
		t.Fatalf("the allocator was asked for %+v", backend.requested)
	}
	backend.createErr = errFleetFull
	if _, _, err := siteapi.RequestSession(site.URL, 0, 0, "", ""); err == nil || err.Error() != "The fleet is full" {
		t.Fatalf("a refusal returned %v", err)
	}
}

// TestATerminalIsOfferedTheScenariosTheFleetHolds holds vif's own client to the
// listing: the scenarios a request may name come back in the limits' order, the
// default first, each with the description its entry gives.
func TestATerminalIsOfferedTheScenariosTheFleetHolds(t *testing.T) {
	backend := &fakeSessionAllocator{bounds: fleetLimits{Scenarios: []string{"fighter", "cave"},
		Descriptions: map[string]string{"cave": "Tunnels and swarms"}}}
	site := httptest.NewServer(testServer(backend))
	defer site.Close()
	got, err := siteapi.SiteScenarios(site.URL)
	if want := []siteapi.SiteScenario{{Name: "fighter"}, {Name: "cave", Description: "Tunnels and swarms"}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("SiteScenarios = %+v, %v; want %+v", got, err, want)
	}
}

// TestSessionCreationIsBudgetedPerAddress: a create spends its address's budget,
// one that started nothing (a full fleet) gives it back, another address is
// unaffected, a request naming no address spends its peer's, and a refusal names the
// seconds left in the window.
func TestSessionCreationIsBudgetedPerAddress(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc"}}
	api := newAPIServer(backend, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, allocatorConfig{
		Workload: workloadConfig{FirstJoin: "90s"}, ClientAddressHeader: "X-Real-IP", ClientCreates: 1,
	}, nil, nil)
	for i, tc := range []struct {
		player string
		full   bool
		want   int
	}{
		{"198.51.100.1", true, http.StatusServiceUnavailable},
		{"198.51.100.1", false, http.StatusCreated},
		{"198.51.100.1", false, http.StatusTooManyRequests},
		{"198.51.100.2", false, http.StatusCreated},
		{"", false, http.StatusCreated},
		{"", false, http.StatusTooManyRequests},
	} {
		backend.createErr = nil
		if tc.full {
			backend.createErr = errFleetFull
		}
		request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
		if tc.player != "" {
			request.Header.Set("X-Real-IP", tc.player)
		}
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Errorf("request %d from %q answered %d, want %d", i+1, tc.player, response.Code, tc.want)
		}
		if after, _ := strconv.Atoi(response.Header().Get("Retry-After")); tc.want == http.StatusTooManyRequests && (after < 1 || after > 90) {
			t.Errorf("request %d was told to wait %q, want the window's seconds left", i+1, response.Header().Get("Retry-After"))
		}
	}
}

// TestACreatesAttemptsAreCountedPerAddress: an address asks for so many creates a
// minute whatever came of them, and one past it is refused as a spent create is,
// before the identity service is asked whose its sign-in is; another address's are its
// own, and a deployment with no client address counts none.
func TestACreatesAttemptsAreCountedPerAddress(t *testing.T) {
	var asked atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte(`{"account":null}`))
	}))
	t.Cleanup(service.Close)
	accounts, err := newIdentityClient(service.URL, service.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	server := func(header string) *apiServer {
		api := newAPIServer(&fakeSessionAllocator{createErr: errFleetFull}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
			allocatorConfig{Workload: workloadConfig{FirstJoin: "90s"}, ClientAddressHeader: header, ClientCreates: 1, AccountCreates: 1}, nil, nil)
		api.accounts = accounts
		return api
	}
	create := func(api *apiServer, player string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
		request.Header.Set("X-Real-IP", player)
		request.Header.Set("Authorization", "Bearer "+signIn())
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}
	named, unnamed := server("X-Real-IP"), server("")
	for i := range parameter.NetworkAdmitBurst {
		if got := create(named, "192.0.2.1"); got.Code != http.StatusServiceUnavailable {
			t.Fatalf("attempt %d answered %d, want the full fleet's", i+1, got.Code)
		}
	}
	before := asked.Load()
	past := create(named, "192.0.2.1")
	after, _ := strconv.Atoi(past.Header().Get("Retry-After"))
	if past.Code != http.StatusTooManyRequests || !strings.Contains(past.Body.String(), `"code":"create_budget"`) || after < 1 || after > 60 {
		t.Fatalf("an attempt past the address's answered %d, Retry-After %d: %s", past.Code, after, past.Body)
	}
	if asked.Load() != before {
		t.Fatal("the identity service was asked about an attempt past the address's")
	}
	list, listed := httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil), httptest.NewRecorder()
	list.Header.Set("X-Real-IP", "192.0.2.1")
	named.ServeHTTP(listed, list)
	var said sessionsResponse
	if err := json.Unmarshal(listed.Body.Bytes(), &said); err != nil || said.CreateWait < 1 || said.CreateWait > 60 {
		t.Fatalf("the list tells an address past its attempts to wait %d s, %v", said.CreateWait, err)
	}
	if other := create(named, "192.0.2.2"); other.Code != http.StatusServiceUnavailable {
		t.Fatalf("another address's first attempt answered %d", other.Code)
	}
	for range parameter.NetworkAdmitBurst + 1 {
		if got := create(unnamed, "192.0.2.1"); got.Code != http.StatusServiceUnavailable {
			t.Fatalf("an attempt where no client address is named answered %d", got.Code)
		}
	}
}

// TestAFullFleetIsAnsweredFromItsReading: a create the last reading of the fleet has no
// room for is refused by it, no create begun and no budget spent.
func TestAFullFleetIsAnsweredFromItsReading(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc"}, full: true}
	api := newAPIServer(backend, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, allocatorConfig{
		Workload: workloadConfig{FirstJoin: "90s"}, ClientAddressHeader: "X-Real-IP", ClientCreates: 1,
	}, nil, nil)
	create := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
		request.Header.Set("X-Real-IP", "192.0.2.1")
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}
	for range 2 {
		if got := create(); got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), `"code":"fleet_full"`) {
			t.Fatalf("a create in a full fleet answered %d %s", got.Code, got.Body)
		}
	}
	if backend.creates != 0 || backend.lists != 1 {
		t.Fatalf("two creates in a full fleet began %d and read the fleet %d times; want none begun and one reading", backend.creates, backend.lists)
	}
	backend.full = false
	api.forgetFleet()
	if got := create(); got.Code != http.StatusCreated {
		t.Fatalf("the address's create once the fleet had room answered %d; want its budget unspent", got.Code)
	}
}

// TestACreateIsHeldToTheReadingAListShows: a create, an operator's too, is held to the
// limits the last reading of the fleet named, walking the scenario volume no second
// time, and one whose reading failed is Kubernetes's to answer for, none begun.
func TestACreateIsHeldToTheReadingAListShows(t *testing.T) {
	for _, path := range []string{"/vif/api/sessions", "/admin/sessions"} {
		backend := &fakeSessionAllocator{bounds: fleetLimits{PlayersMax: 7}}
		api := testServer(backend)
		ask := func(method, path string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(method, path, nil)
			request.RemoteAddr = "127.0.0.1:4000"
			response := httptest.NewRecorder()
			api.ServeHTTP(response, request)
			return response
		}
		ask(http.MethodGet, "/vif/api/sessions")
		if got := ask(http.MethodPost, path); got.Code != http.StatusCreated || backend.given.PlayersMax != 7 || backend.limitsAsk != 1 {
			t.Errorf("a create at %s answered %d, held to %d players after %d walks of the volume; want the list's 7 and its one walk",
				path, got.Code, backend.given.PlayersMax, backend.limitsAsk)
		}
		backend.listErr = errors.New("list Jobs: refused")
		if got := ask(http.MethodPost, path); got.Code != http.StatusBadGateway ||
			!strings.Contains(got.Body.String(), `"code":"kubernetes_error"`) || backend.creates != 1 {
			t.Errorf("a create at %s whose reading failed answered %d %s with %d begun", path, got.Code, got.Body, backend.creates)
		}
	}
}

// TestTheClientAddressIsBelievedFromTheEdgeAlone: a request's address is the header's
// only where the edge, or the node's own loopback, sent it, any peer being the edge
// where none is named; every other request is its peer's, but the node's own, which
// is nobody's, as is any with no header configured.
func TestTheClientAddressIsBelievedFromTheEdgeAlone(t *testing.T) {
	edge := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	for name, tc := range map[string]struct {
		edge   []netip.Prefix
		header string
		peer   string
		named  []string
		want   string
	}{
		"the edge's":                     {edge, "X-Real-IP", "203.0.113.7:4000", []string{"198.51.100.1"}, "198.51.100.1:0"},
		"the edge's, a dual-stack peer":  {edge, "X-Real-IP", "[::ffff:203.0.113.7]:4000", []string{"198.51.100.1"}, "198.51.100.1:0"},
		"the node's own":                 {edge, "X-Real-IP", "127.0.0.1:4000", []string{"198.51.100.1"}, "198.51.100.1:0"},
		"none from the node":             {edge, "X-Real-IP", "127.0.0.1:4000", nil, "<nil>"},
		"another peer's":                 {edge, "X-Real-IP", "192.0.2.50:4000", []string{"198.51.100.1"}, "192.0.2.50:4000"},
		"any peer's where none is named": {nil, "X-Real-IP", "192.0.2.50:4000", []string{"198.51.100.1"}, "198.51.100.1:0"},
		"none from the edge":             {edge, "X-Real-IP", "203.0.113.7:4000", nil, "203.0.113.7:4000"},
		"two from the edge":              {edge, "X-Real-IP", "203.0.113.7:4000", []string{"198.51.100.1", "198.51.100.2"}, "203.0.113.7:4000"},
		"one where no header is read":    {edge, "", "203.0.113.7:4000", []string{"198.51.100.1"}, "<nil>"},
	} {
		api := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
			allocatorConfig{ClientAddressHeader: tc.header}, nil, nil)
		api.edge = tc.edge
		request := httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil)
		request.RemoteAddr, request.Header["X-Real-Ip"] = tc.peer, tc.named
		if got := fmt.Sprint(api.clientAddr(request)); got != tc.want {
			t.Errorf("%s address reads as %s, want %s", name, got, tc.want)
		}
	}
}

// TestAClientAddressNotBelievedIsRecordedOnce: the first request whose header names an
// address and whose peer is not the edge leaves one record naming that peer, and no later
// one another; a peer that names nobody, and the edge's own requests, leave none.
func TestAClientAddressNotBelievedIsRecordedOnce(t *testing.T) {
	logs := &accountingLog{}
	api := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(logs, nil)), nil,
		allocatorConfig{ClientAddressHeader: "X-Real-IP"}, nil, nil)
	api.edge = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	const why = "a client address from a peer that is not the edge"
	for _, step := range []struct {
		peer    string
		named   []string
		records int
	}{
		{"203.0.113.7:4000", []string{"198.51.100.1"}, 0},
		{"192.0.2.50:4000", nil, 0},
		{"192.0.2.51:4000", []string{"198.51.100.1"}, 1},
		{"192.0.2.52:4000", []string{"198.51.100.1"}, 1},
	} {
		request := httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil)
		request.RemoteAddr, request.Header["X-Real-Ip"] = step.peer, step.named
		api.clientAddr(request)
		if got := strings.Count(logs.String(), why); got != step.records {
			t.Fatalf("after a request from %s naming %v the log holds %d records, want %d", step.peer, step.named, got, step.records)
		}
	}
	if !strings.Contains(logs.String(), "peer=192.0.2.51:4000") {
		t.Fatalf("the record names no peer: %s", logs)
	}
}

// A list names its caller's address's wait for a create, private to it: the seconds
// the window has left once the address spent its budget, nothing for another.
func TestAListNamesTheWaitItsAddressHasForACreate(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc"}}
	api := newAPIServer(backend, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, allocatorConfig{
		Workload: workloadConfig{FirstJoin: "90s"}, ClientAddressHeader: "X-Real-IP", ClientCreates: 1,
	}, nil, nil)
	call := func(method, player string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/vif/api/sessions", nil)
		request.Header.Set("X-Real-IP", player)
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}
	wait := func(player string) (int, string) {
		response := call(http.MethodGet, player)
		var body struct {
			CreateWait *int `json:"create_wait_s"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.CreateWait == nil {
			t.Fatalf("the list names no create_wait_s (%v): %s", err, response.Body.String())
		}
		return *body.CreateWait, response.Header().Get("Cache-Control")
	}
	if got, _ := wait("192.0.2.1"); got != 0 {
		t.Fatalf("before a create the list names a wait of %d", got)
	}
	if response := call(http.MethodPost, "192.0.2.1"); response.Code != http.StatusCreated {
		t.Fatalf("the create answered %d", response.Code)
	}
	if got, cache := wait("192.0.2.1"); got < 1 || got > 90 || cache != "private, no-store" {
		t.Fatalf("after a create the list names a wait of %d, cached %q; want the window's seconds left, uncached", got, cache)
	}
	if got, _ := wait("192.0.2.2"); got != 0 {
		t.Fatalf("another address is named a wait of %d", got)
	}
}

// A sign-in, a bearer or the page's cookie, has a create charged to its account
// under -account-creates, in place of the address it shares; an unknown token is
// the address's. A refusal names what it budgeted.
func TestSessionCreationIsBudgetedByTheAccountASignInNames(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc"}}
	api := newAPIServer(backend, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, allocatorConfig{
		Workload: workloadConfig{FirstJoin: "90s"}, ClientAddressHeader: "X-Real-IP", ClientCreates: 1, AccountCreates: 2,
	}, nil, nil)
	tok, cookieTok := signIn(), signIn()
	api.accounts = introspecting(t, map[string]string{tok: "7", cookieTok: "8"})
	for i, tc := range []struct {
		bearer, cookie string
		want           int
		holder         string
	}{
		{"", "", http.StatusCreated, ""},
		{"", "", http.StatusTooManyRequests, "address"},
		{tok, "", http.StatusCreated, ""},
		{tok, "", http.StatusCreated, ""},
		{tok, "", http.StatusTooManyRequests, "account"},
		{"", cookieTok, http.StatusCreated, ""},
		{signIn(), "", http.StatusTooManyRequests, "address"},
	} {
		request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
		request.Header.Set("X-Real-IP", "192.0.2.9")
		if tc.bearer != "" {
			request.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		if tc.cookie != "" {
			request.AddCookie(&http.Cookie{Name: signInCookie, Value: tc.cookie})
		}
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Fatalf("request %d answered %d, want %d: %s", i+1, response.Code, tc.want, response.Body.String())
		}
		if tc.holder != "" && !strings.Contains(response.Body.String(), "This "+tc.holder) {
			t.Fatalf("request %d was refused as %s", i+1, response.Body.String())
		}
	}
}

// signIn is a token of the shape the identity service issues, the only kind the
// router asks it about.
func signIn() string {
	issued, _ := token.New()
	return issued
}

// TestASignInIsAskedAboutOnlyWhenTokenShaped: a request's sign-in is its Bearer
// credential or, with none, the page's cookie, never one passed over for the other
// or shown twice, and the identity service is asked about a token of its shape alone.
func TestASignInIsAskedAboutOnlyWhenTokenShaped(t *testing.T) {
	known, unknown := signIn(), signIn()
	var asked atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		var req struct{ Token string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Token == known {
			_, _ = w.Write([]byte(`{"account":{"id":"7","name":"alice"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"account":null}`))
	}))
	t.Cleanup(service.Close)
	client, err := newIdentityClient(service.URL+"/vif/api/auth/", service.URL+"/introspect", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for why, tc := range map[string]struct {
		authorization, cookies []string
		want                   string
	}{
		"a bearer":                             {[]string{"Bearer " + known}, nil, known},
		"the cookie":                           {nil, []string{known}, known},
		"a bearer beside the cookie":           {[]string{"Bearer " + known}, []string{unknown}, known},
		"a malformed bearer beside the cookie": {[]string{"Bearer tok"}, []string{known}, ""},
		"another scheme beside the cookie":     {[]string{"Basic dXNlcjpwYXNz"}, []string{known}, known},
		"a bearer twice":                       {[]string{"Bearer " + known, "Bearer " + known}, nil, ""},
		"the cookie twice":                     {nil, []string{known, known}, ""},
		"a cookie of another shape":            {nil, []string{"tok"}, ""},
	} {
		request := httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil)
		request.Header["Authorization"] = tc.authorization
		for _, value := range tc.cookies {
			request.AddCookie(&http.Cookie{Name: signInCookie, Value: value})
		}
		if got := signInOf(request); got != tc.want {
			t.Errorf("%s reads as %q, want %q", why, got, tc.want)
		}
	}
	for _, shown := range []string{"", "tok", known + "A", known[:token.Len-1] + "B"} {
		if who := client.whose(t.Context(), shown); who != nil || asked.Load() != 0 {
			t.Fatalf("%q names %+v after %d questions", shown, who, asked.Load())
		}
	}
	if who := client.whose(t.Context(), unknown); who != nil || asked.Load() != 1 {
		t.Fatalf("a token the service does not know names %+v after %d questions", who, asked.Load())
	}
	if who := client.whose(t.Context(), known); who == nil || who.ID != "7" || asked.Load() != 2 {
		t.Fatalf("a live sign-in names %+v after %d questions", who, asked.Load())
	}
}

// introspecting is an identity service stand-in naming the account of each token
// in accounts, and none for any other.
func introspecting(t *testing.T, accounts map[string]string) *identityClient {
	t.Helper()
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Token string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if id, ok := accounts[req.Token]; ok {
			fmt.Fprintf(w, `{"account":{"id":%q,"name":"player%s"}}`, id, id)
			return
		}
		_, _ = w.Write([]byte(`{"account":null}`))
	}))
	t.Cleanup(service.Close)
	client, err := newIdentityClient(service.URL+"/vif/api/auth/", service.URL+"/introspect", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// TestAnAccountRequestCarriesThePlayersAddress: the identity service budgets by the
// address the router names in the header the edge wrote, the player's, one value and a
// valid one, whatever the request's Connection names; a request the edge named no
// single address on carries its peer's, never the client's own.
func TestAnAccountRequestCarriesThePlayersAddress(t *testing.T) {
	seen := make(chan []string, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Values("X-Real-IP")
	}))
	t.Cleanup(service.Close)
	client, err := newIdentityClient(service.URL+"/vif/api/auth/", service.URL+"/introspect", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	api := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{ClientAddressHeader: "X-Real-IP"}, nil, nil)
	api.serveAccounts(client)
	hopByHop := ""
	ask := func(addresses ...string) []string {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, authPrefix+"login", strings.NewReader("{}"))
		if hopByHop != "" {
			request.Header.Set("Connection", hopByHop)
		}
		for _, a := range addresses {
			request.Header.Add("X-Real-IP", a)
		}
		api.ServeHTTP(httptest.NewRecorder(), request)
		return <-seen
	}
	if got := ask("203.0.113.9"); !slices.Equal(got, []string{"203.0.113.9"}) {
		t.Fatalf("the identity service was named %q as the player; want the address the edge wrote", got)
	}
	if got := ask("203.0.113.9", "198.51.100.7"); !slices.Equal(got, []string{"192.0.2.1"}) {
		t.Fatalf("a request naming two addresses reached the identity service as %q; want its peer's", got)
	}
	hopByHop = "X-Real-IP"
	if got := ask("203.0.113.9"); !slices.Equal(got, []string{"203.0.113.9"}) {
		t.Fatalf("a request whose Connection names the header reached the identity service as %q; want the player's address", got)
	}
}

// TestAnAccountRequestIsForwardedAsFarAsItIsRead: the identity service is sent the
// headers it reads, a body no longer than it takes, and a path that means what it
// spells, no other request reaching it.
func TestAnAccountRequestIsForwardedAsFarAsItIsRead(t *testing.T) {
	type request struct {
		path, body string
		header     http.Header
	}
	seen := make(chan request, 8) // more than are sent, so one let through is told of and not waited on
	service := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return // cut off as it was read
		}
		r.Header.Del("Content-Length")
		seen <- request{r.URL.Path, string(body), r.Header}
	}))
	t.Cleanup(service.Close)
	client, err := newIdentityClient(service.URL, service.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	api := newAPIServer(&fakeSessionAllocator{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		allocatorConfig{ClientAddressHeader: "X-Real-IP"}, nil, nil)
	api.serveAccounts(client)
	ask := func(path string, body io.Reader, header http.Header) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, body)
		for _, name := range playersHeaders {
			r.Header.Set(name, "198.51.100.1")
		}
		for name, values := range header {
			r.Header[name] = values
		}
		response := httptest.NewRecorder()
		api.ServeHTTP(response, r)
		return response
	}
	read := http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer " + signIn()},
		"Cookie": {signInCookie + "=" + signIn()}, "X-Real-Ip": {"198.51.100.1"}}
	most := strings.Repeat("x", identityBodyMax)
	if got := ask(authPrefix+"login", strings.NewReader(most), read); got.Code != http.StatusOK {
		t.Fatalf("a request within the bounds answered %d %s", got.Code, got.Body)
	}
	if got := <-seen; got.path != authPrefix+"login" || got.body != most || !reflect.DeepEqual(got.header, read) {
		t.Fatalf("the service was sent %s, %d bytes and %v; want what the player sent and %v", got.path, len(got.body), got.header, read)
	}
	for name, body := range map[string]io.Reader{"named": strings.NewReader(most + "x"), "unnamed": struct{ io.Reader }{strings.NewReader(most + "x")}} {
		if got := ask(authPrefix+"login", body, read); got.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("a body past the bound, its length %s, answered %d", name, got.Code)
		}
	}
	for _, path := range []string{authPrefix + "%2e%2e/%2e%2e/introspect", authPrefix + "log%69n", authPrefix + "sign-ins%2Fx"} {
		if got := ask(path, nil, read); got.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want no such route", path, got.Code)
		}
	}
	if len(seen) != 0 {
		t.Errorf("the service was sent %+v", <-seen)
	}
}

// TestOneReadingAnswersEveryListUntilACreate: each reading costs the API server
// four lists and every pod a probe, and every open lobby page polls, so one reading
// answers every list while fresh; a create makes the next list read the fleet anew.
func TestOneReadingAnswersEveryListUntilACreate(t *testing.T) {
	backend := &fakeSessionAllocator{created: session{ID: "abc"}}
	api := testServer(backend)
	list := func() {
		response := httptest.NewRecorder()
		api.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("list answered %d", response.Code)
		}
	}
	list()
	list()
	if backend.lists != 1 {
		t.Fatalf("two lists read the fleet %d times, want once", backend.lists)
	}
	api.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/vif/api/sessions", nil))
	list()
	if backend.lists != 2 {
		t.Fatalf("the list after a create left the fleet read %d times, want twice", backend.lists)
	}
}

func TestLogEndpointIsExplicitlyDeferred(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/vif/api/logs", nil)
	response := httptest.NewRecorder()

	testServer(&fakeSessionAllocator{}).ServeHTTP(response, request)

	if response.Code != http.StatusNotImplemented || !strings.Contains(response.Body.String(), "log_stream_not_configured") {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

// TestTheBrowserRouteRefusesEverythingButAnUpgradeFromItsOrigin: what HTTP must
// refuse is a status answered before any 101, the allocator's own handshake checks
// included; the session's own refusals follow it as the front door's do.
func TestTheBrowserRouteRefusesEverythingButAnUpgradeFromItsOrigin(t *testing.T) {
	const live = "/vif/ws/" + routedID
	upgrade := func(method, path string, edits ...string) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "keep-alive, Upgrade")
		r.Header.Set("Origin", "https://site.example")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		for i := 0; i+1 < len(edits); i += 2 {
			r.Header.Set(edits[i], edits[i+1])
		}
		return r
	}
	for name, tc := range map[string]struct {
		request *http.Request
		want    int
	}{
		"a path that is not a session identifier": {
			request: upgrade(http.MethodGet, "/vif/ws/0123456789ABCDEF/extra"), want: http.StatusNotFound},
		"an ordinary GET": {request: httptest.NewRequest(http.MethodGet, live, nil), want: http.StatusBadRequest},
		"another origin": {
			request: upgrade(http.MethodGet, live, "Origin", "https://elsewhere.example"), want: http.StatusForbidden},
		"a method the route does not answer": {
			request: upgrade(http.MethodPost, live), want: http.StatusMethodNotAllowed},
		"another WebSocket version": {
			request: upgrade(http.MethodGet, live, "Sec-WebSocket-Version", "8"), want: http.StatusUpgradeRequired},
		"a key that is not 16 bytes": {
			request: upgrade(http.MethodGet, live, "Sec-WebSocket-Key", "AAAA"), want: http.StatusBadRequest},
	} {
		server := testWebServer(&fakeSessionAllocator{podIP: "127.0.0.1"})
		response := httptest.NewRecorder()
		server.ServeHTTP(response, tc.request)
		if response.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", name, response.Code, tc.want)
		}
	}

	// A deployment that publishes no route answers the same path with its absence
	// rather than with a refusal a caller would retry.
	response := httptest.NewRecorder()
	testServer(&fakeSessionAllocator{}).ServeHTTP(response, upgrade(http.MethodGet, live))
	if response.Code != http.StatusNotImplemented {
		t.Errorf("unconfigured route status = %d", response.Code)
	}
}

// TestTheAPIsConnectionsAreCounted: a connection of the API's listener holds one of the
// ceiling's descriptors from its opening to its close, one past them is closed, whatever
// bytes are charged, and one the browser route takes over is given back, that route
// charging it as a player's.
func TestTheAPIsConnectionsAreCounted(t *testing.T) {
	api := testWebServer(&fakeSessionAllocator{})
	whole := newCeiling(1<<20, 2)
	api.carryUnder(whole)
	server := httptest.NewUnstartedServer(api)
	server.Config.ConnState = api.countConn
	api.ws.origin = "http://" + server.Listener.Addr().String()
	server.Start()
	t.Cleanup(server.Close)
	open := func(want int64) { // waits until want are charged
		t.Helper()
		eventually(t, fmt.Sprintf("a count of %d connections", want), func() bool { return whole.open.Load() == want })
	}
	dial := func() net.Conn {
		t.Helper()
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		return conn
	}
	answers := func(conn net.Conn) bool {
		_, _ = io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: router\r\n\r\n")
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		return err == nil && response.StatusCode == http.StatusOK
	}
	_, _ = whole.charge(1, 0)
	whole.bound(0, 2) // more carried than there is room for, as memory runs short
	first := dial()
	open(1)
	second := dial()
	open(2)
	if past := dial(); answers(past) {
		t.Fatal("a connection past the ceiling's descriptors was answered")
	}
	if !answers(first) || whole.open.Load() != 2 {
		t.Fatalf("a connection within them was not answered, %d charged", whole.open.Load())
	}
	_ = second.Close()
	open(1)
	socket, err := websocket.Dial(t.Context(), "ws://"+server.Listener.Addr().String()+wsRoutePrefix+routedID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	open(1)
	_ = first.Close()
	open(0)
}

// TestTheListingSaysWhatRoomTheRouterHas: the listing's limits carry the fleet's
// size, the doors, and what the router's ceiling has charged, a door's control
// connection among it, and has room for, each kind counted at its dearest; with no
// room for a door's first guest a publication is refused as the router's ceiling,
// and the doors reach doors_max.
func TestTheListingSaysWhatRoomTheRouterHas(t *testing.T) {
	player, spectator := carryKinds[carryPlayer].browser, carryKinds[carrySpectator].browser
	whole := newCeiling(doorCost+player+carryKinds[carryPlayer].door+spectator, 0)
	addr, hub := startDoorFrontDoor(t, startPod(t), 3, whole)
	server := testServer(&fakeSessionAllocator{bounds: fleetLimits{SessionsMax: 10}})
	server.routeDoors(hub)
	server.carryUnder(whole)
	limits := func() fleetLimits {
		server.forgetFleet()
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/vif/api/sessions", nil))
		var listed sessionsResponse
		if err := json.NewDecoder(response.Body).Decode(&listed); err != nil {
			t.Fatal(err)
		}
		return listed.Limits
	}
	publish := func() (net.Conn, error) {
		control, ans := publishDoor(t, addr, network.PublishRequest{Session: "match"})
		t.Cleanup(func() { _ = control.Close() })
		return control, ans.Refused()
	}
	if _, err := publish(); err != nil {
		t.Fatal(err)
	}
	if got := limits(); got.SessionsMax != 10 || got.Doors != 1 || got.DoorsMax != 3 || got.Carried != doorCost ||
		got.CarriedMax != whole.max.Load() || got.PlayersRoom != 1 || got.SpectatorsRoom < 2 {
		t.Fatalf("an idle router lists %+v", got)
	}

	release, err := whole.take(carryPlayer, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publish(); !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) || !strings.Contains(err.Error(), carryFull) {
		t.Fatalf("a publication with no room for a guest was answered %v", err)
	}
	if got := limits(); got.Doors != 1 || got.DoorsMax != 1 || got.Carried != doorCost+player+carryKinds[carryPlayer].door || got.PlayersRoom != 0 || got.SpectatorsRoom != 1 {
		t.Fatalf("a router with room for a spectator alone lists %+v", got)
	}
	release()
	if _, err := publish(); err != nil {
		t.Fatalf("a publication once the charge was given back: %v", err)
	}
}
