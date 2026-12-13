package main

import (
	"io"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	"strings"
)

func TestParseConfigUsesFleetDefaults(t *testing.T) {
	cfg, err := parseConfig([]string{
		"-image", "docker.io/library/vif:test",
		"-join-host", "play.example.com",
		"-log-stream-url", "http://127.0.0.1:8081/stream",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":9080" || cfg.KubeAPI != "https://127.0.0.1:6443" ||
		cfg.RouteListen != ":7777" || cfg.Allocator.RoutePort != 7777 {
		t.Fatalf("unexpected listener configuration: %+v", cfg)
	}
	if cfg.Allocator.SessionsMax != 10 {
		t.Fatalf("sessions-max = %d, want the quota's ten", cfg.Allocator.SessionsMax)
	}
	// A game nobody claimed and one everybody left wait as long as a place does.
	if away := parameter.SessionAwayWindow.String(); cfg.Allocator.Workload.FirstJoin != away ||
		cfg.Allocator.Workload.Empty != away ||
		cfg.Allocator.Workload.Drain != "20s" || cfg.Allocator.Workload.Lifetime != 15*time.Minute {
		t.Fatalf("unexpected lifecycle defaults: %+v", cfg.Allocator.Workload)
	}
	if cfg.Allocator.ReadyTimeout != 75*time.Second {
		t.Fatalf("ready timeout = %s", cfg.Allocator.ReadyTimeout)
	}
	if cfg.Allocator.Workload.Size != sizeFirst {
		t.Fatalf("size = %q by default, want the first person's", cfg.Allocator.Workload.Size)
	}
	if got := cfg.Allocator.Workload.SpectateDomain; got != parameter.SpectateDomainShared {
		t.Fatalf("spectate-domain = %q by default, want shared", got)
	}
}

func TestParseConfigRequiresFixedSiteValues(t *testing.T) {
	for _, args := range [][]string{
		{"-join-host", "play.example.com", "-log-stream-url", "http://127.0.0.1:8081/stream"},
		{"-image", "vif:test", "-log-stream-url", "http://127.0.0.1:8081/stream"},
		{"-image", "vif:test", "-join-host", "play.example.com"},
	} {
		if _, err := parseConfig(args, io.Discard); err == nil {
			t.Fatalf("parseConfig(%q) succeeded", args)
		}
	}
}

func TestParseConfigRejectsUnsafeLogStreamURL(t *testing.T) {
	base := []string{
		"-image", "docker.io/library/vif:test",
		"-join-host", "play.example.com",
	}
	for _, target := range []string{
		"https://127.0.0.1:8081/stream",
		"http://localhost:8081/stream",
		"http://192.0.2.10:8081/stream",
		"http://127.0.0.1/stream",
		"http://127.0.0.1:8081/status",
		"http://127.0.0.1:8081/stream?token=value",
		"http://user@127.0.0.1:8081/stream",
	} {
		args := append(append([]string{}, base...), "-log-stream-url", target)
		if _, err := parseConfig(args, io.Discard); err == nil {
			t.Fatalf("parseConfig accepted unsafe log stream URL %q", target)
		}
	}
}

// TestRequestBoundsFailClosed pins what an unconfigured deployment will accept: the
// default roster and nothing more verbose than debug, so publishing the API does not
// hand an anonymous caller the fleet's log rate or a sixteen-player world, and no game
// a player hosts, a host target being a front door of this router's scheme.
func TestRequestBoundsFailClosed(t *testing.T) {
	base := []string{
		"-image", "docker.io/library/vif:test",
		"-join-host", "play.example.com",
		"-log-stream-url", "http://127.0.0.1:8081/stream",
	}
	cfg, err := parseConfig(base, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Allocator.PlayersMax != cfg.Allocator.Workload.Players {
		t.Fatalf("players-max = %d, want the -players default %d",
			cfg.Allocator.PlayersMax, cfg.Allocator.Workload.Players)
	}
	if slices.Contains(cfg.Allocator.LogLevels, "trace") {
		t.Fatalf("trace is selectable by default: %v", cfg.Allocator.LogLevels)
	}
	if cfg.Allocator.BotsMax != 0 {
		t.Fatalf("bots-max = %d by default, want 0", cfg.Allocator.BotsMax)
	}
	if cfg.Allocator.HostTarget != "" {
		t.Fatalf("host-target = %q by default, want none", cfg.Allocator.HostTarget)
	}
	for _, extra := range [][]string{
		{"-players", "8", "-players-max", "4"},
		{"-players-max", "17"},
		{"-bots-max", "-1"},
		{"-bots-max", strconv.Itoa(sessionBotsMax + 1)},
		{"-log-level-min", "shout"},
		{"-log-level", "trace"},
		{"-size", "1x1"},
		{"-sessions-max", "0"},
		{"-host-target", "tcp://play.example.com:7777"},
		{"-host-target", "vif://play.example.com:7777/0123456789abcdef"},
		{"-host-target", "vifs://play.example.com:7777"},
		{"-host-target", "vif://play.example.com:7777", "-tunnels", "0"},
		{"-spectate-domain", "guests"},
	} {
		args := append(append([]string{}, base...), extra...)
		if _, err := parseConfig(args, io.Discard); err == nil {
			t.Fatalf("parseConfig accepted %v", extra)
		}
	}
	target := "vifs://play.example.com:7777"
	if cfg, err := parseConfig(append(slices.Clone(base), "-route-secure", "-host-target", target), io.Discard); err != nil ||
		cfg.Allocator.HostTarget != target {
		t.Fatalf("a host target at the front door under TLS: %q, %v", cfg.Allocator.HostTarget, err)
	}
}

// TestAnUnsetUnitVariableKeepsTheDefault is the failure mode a unit has and a
// command line does not. systemd expands a variable the environment file never
// defined to an empty argument, so every flag the ExecStart names is passed with
// nothing behind it. A flag with a default must take the default; a numeric one
// must not fail to parse; a required one must still say which it is.
func TestAnUnsetUnitVariableKeepsTheDefault(t *testing.T) {
	required := []string{
		"-image", "docker.io/library/vif:test",
		"-join-host", "play.example.com",
		"-log-stream-url", "http://127.0.0.1:8081/stream",
	}
	unset := func(extra ...string) []string { return append(slices.Clone(required), extra...) }

	for _, args := range [][]string{
		unset(),
		unset("-scenario", "", "-wad", ""),
		unset("-scenario=", "-wad="),
		unset("-listen", "", "-route-listen", "", "-route-max", "", "-players-max", "", "-bots-max", "",
			"-log-level-min", "", "-scenario", "", "-wad", "", "-carry", "", "-spectate-domain", "",
			"-client-address-header", "", "-client-joins", "", "-client-creates", ""),
	} {
		cfg, err := parseConfig(args, io.Discard)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if cfg.Allocator.WadDir != defaultWadDir || cfg.Allocator.Workload.Scenario != "fighter" ||
			cfg.Listen != ":9080" || cfg.Allocator.RoutePort != 7777 || cfg.Allocator.RouteMax != 8 ||
			cfg.Allocator.Carry != 0 || cfg.Allocator.Tunnels != -1 || cfg.Allocator.PlayersMax != cfg.Allocator.Workload.Players ||
			cfg.Allocator.Workload.SpectateDomain != parameter.SpectateDomainShared {
			t.Errorf("%v: an empty variable overrode a default: %+v", args, cfg.Allocator)
		}
	}

	cfg, err := parseConfig(unset("-wad", "/srv/wad", "-scenario", "td", "-spectate-domain", "player"), io.Discard)
	if err != nil || cfg.Allocator.WadDir != "/srv/wad" || cfg.Allocator.Workload.Scenario != "td" ||
		cfg.Allocator.Workload.SpectateDomain != parameter.SpectateDomainPlayer {
		t.Fatalf("a set variable was not honored: %+v, %v", cfg.Allocator, err)
	}
	if _, err := parseConfig(unset("-wad", "relative"), io.Discard); err == nil {
		t.Error("a relative volume was accepted")
	}
	if _, err := parseConfig([]string{"-image", "", "-join-host", "h",
		"-log-stream-url", "http://127.0.0.1:8081/stream"},
		io.Discard); err == nil {
		t.Error("an empty required flag was accepted")
	}
}

// TestTheBrowserRouteIsPublishedByABareOrigin: the origin is what ws_url is built
// from and what Origin is compared against, so it is a bare scheme://host or nothing.
func TestTheBrowserRouteIsPublishedByABareOrigin(t *testing.T) {
	base := []string{
		"-image", "vif:test",
		"-join-host", "play.example.com",
		"-log-stream-url", "http://127.0.0.1:8081/stream",
	}
	if _, err := parseConfig(append(slices.Clone(base), "-web-origin", "https://play.example.com/vif"),
		io.Discard); err == nil {
		t.Error("an origin with a path published a browser route")
	}
	cfg, err := parseConfig(append(slices.Clone(base), "-web-origin", "https://play.example.com"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Allocator.webSocketURL("0123456789abcdef"); got !=
		"wss://play.example.com/vif/ws/0123456789abcdef" {
		t.Fatalf("webSocketURL = %q", got)
	}
}

// TestTheSiteLeadsTheOriginsTheBrowserRouteAnswers: -web-origin is a list whose
// first entry is the site, which ws_url is built from; one after it is another
// site's origin or an extension's, which the first may not be.
func TestTheSiteLeadsTheOriginsTheBrowserRouteAnswers(t *testing.T) {
	const site, extension = "https://play.example.com", "chrome-extension://abcdefghijklmnopabcdefghijklmnop"
	parse := func(origins string) (runtimeConfig, error) {
		return parseConfig([]string{"-image", "vif:test", "-join-host", "play.example.com",
			"-log-stream-url", "http://127.0.0.1:8081/stream", "-web-origin", origins}, io.Discard)
	}
	cfg, err := parse(site + "," + extension + ",https://www.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Allocator.WebOrigin != site ||
		!slices.Equal(cfg.Allocator.ListedOrigins, []string{extension, "https://www.example.com"}) {
		t.Fatalf("the site is %q and the route also answers %q", cfg.Allocator.WebOrigin, cfg.Allocator.ListedOrigins)
	}
	if got := cfg.Allocator.webSocketURL("0123456789abcdef"); got !=
		"wss://play.example.com/vif/ws/0123456789abcdef" {
		t.Fatalf("webSocketURL = %q, want the site's", got)
	}
	for name, origins := range map[string]string{
		"an extension where the site goes": extension + "," + site,
		"an entry left empty":              site + ",",
		"an id that is not 32 of a to p":   site + ",chrome-extension://abcdefghijklmnopabcdefghijklmnoq",
		"an extension's page":              site + "," + extension + "/index.html",
		"a listed site with a path":        site + ",https://www.example.com/vif",
	} {
		if _, err := parse(origins); err == nil {
			t.Errorf("%s published a browser route: %q", name, origins)
		}
	}
}

// TestACreatesDeadlineOutlastsItsRequestsAndItsWait: a create's HTTP deadline holds
// its four Kubernetes requests at their longest and its readiness wait, whatever
// -kube-timeout is set to.
func TestACreatesDeadlineOutlastsItsRequestsAndItsWait(t *testing.T) {
	for _, request := range []time.Duration{10 * time.Second, 16 * time.Second, time.Minute} {
		var cfg runtimeConfig
		cfg.RequestTimeout, cfg.Allocator.ReadyTimeout = request, 75*time.Second
		if got, least := createDeadline(cfg), 75*time.Second+4*request; got <= least {
			t.Errorf("at -kube-timeout %s the deadline is %s, inside the %s a create may take", request, got, least)
		}
	}
}

// TestTheEdgeIsNamedOnlyWhereItsHeaderIsRead: -route-proxy-from takes addresses and
// prefixes, an address as itself alone, refuses what is neither, and names the edge
// of no header where -route-proxy-protocol is off.
func TestTheEdgeIsNamedOnlyWhereItsHeaderIsRead(t *testing.T) {
	got, err := parsePrefixes(" 203.0.113.7,2001:db8::1/64 ,")
	if err != nil || len(got) != 2 || got[0].String() != "203.0.113.7/32" || got[1].String() != "2001:db8::/64" {
		t.Fatalf("parsed %v, %v", got, err)
	}
	if _, err := parsePrefixes("the-edge"); err == nil {
		t.Fatal("a name was taken for an address")
	}
	required := []string{"-image", "docker.io/library/vif:test", "-join-host", "play.example.com",
		"-log-stream-url", "http://127.0.0.1:8081/stream", "-route-proxy-from", "203.0.113.7"}
	if _, err := parseConfig(required, io.Discard); err == nil || !strings.Contains(err.Error(), "-route-proxy-from") {
		t.Fatalf("an edge named with no header read: %v", err)
	}
	cfg, err := parseConfig(append(required, "-route-proxy-protocol"), io.Discard)
	if err != nil || len(cfg.RouteProxyFrom) != 1 {
		t.Fatalf("an edge named beside its header: %v, %v", cfg.RouteProxyFrom, err)
	}
}
