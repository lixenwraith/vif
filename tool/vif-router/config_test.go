package main

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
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
	quota, err := os.ReadFile(filepath.Join("..", "..", "deploy", "k3s", "10-quota.yaml"))
	if err != nil || !strings.Contains(string(quota), fmt.Sprintf("count/jobs.batch: \"%d\"", cfg.Allocator.SessionsMax)) {
		t.Fatalf("sessions-max = %d, not the quota's count of Jobs (%v)", cfg.Allocator.SessionsMax, err)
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

// requiredVariables are the settings the router starts with none of.
var requiredVariables = map[string]string{"VIF_ROUTER_IMAGE": "docker.io/library/vif:test",
	"VIF_ROUTER_JOIN_HOST": "play.example.com", "VIF_ROUTER_LOG_STREAM_URL": "http://127.0.0.1:8081/stream"}

// TestMain clears the shell's VIF_ROUTER_ variables: parseConfig reads them, and a
// row sets those it names
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, variablePrefix) {
			_ = os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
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
	// Each refusal is keyed by what it says, so a row refused for another reason fails.
	for refusal, extra := range map[string][]string{
		"-players-max must be between -players (8)":                        {"-players", "8", "-players-max", "4"},
		"-players-max must be between -players (4)":                        {"-players-max", "17"},
		"-bots-max must be between":                                        {"-bots-max", "-1"},
		"-bots-max must be between 0 and " + strconv.Itoa(sessionBotsMax):  {"-bots-max", strconv.Itoa(sessionBotsMax + 1)},
		"-log-level-min must be one of":                                    {"-log-level-min", "shout"},
		`-log-level "trace" is more verbose`:                               {"-log-level", "trace"},
		`-log-level "loud" must be one of`:                                 {"-log-level", "loud"},
		"-size: size 1x1":                                                  {"-size", "1x1"},
		"-sessions-max 0":                                                  {"-sessions-max", "0"},
		`"vif://play.example.com:7777/0123456789abcdef" must be the front`: {"-host-target", "vif://play.example.com:7777/0123456789abcdef"},
		"which -tunnels 0 publishes none of":                               {"-host-target", "vif://play.example.com:7777", "-tunnels", "0"},
		`"vif://play.example.com:1234" must be the front door`:             {"-host-target", "vif://play.example.com:1234"},
		`-spectate-domain "guests"`:                                        {"-spectate-domain", "guests"},
		`-wad "relative"`:                                                  {"-wad", "relative"},
		`-ticket-key "ticket.key" must be an absolute path`:                {"-ticket-key", "ticket.key"},
		`-route-leaves "leaves" must be an absolute path`:                  {"-route-leaves", "leaves"},
		"-identity-url needs -ticket-key":                                  {"-identity-url", "http://127.0.0.1:9082", "-introspect-url", "http://127.0.0.1:9083/introspect"},
		`-kube-api "http://127.0.0.1:6443" must be an absolute https URL`:  {"-kube-api", "http://127.0.0.1:6443"},
		"Kubernetes CA and token files are required":                       {"-kube-ca", ""},
		"-poll-interval must be a second or more":                          {"-poll-interval", "1ns"},
		"-kube-timeout must be a second or more":                           {"-kube-timeout", "1ns"},
		"-ready-timeout must be a second or more":                          {"-ready-timeout", "1ns"},
		"-first-join 30m must end inside -lifetime":                        {"-first-join", "30m", "-lifetime", "1m"},
		`-listen "x:99999" must name a port`:                               {"-listen", "x:99999"},
		`-join-host "a b" must be a host name`:                             {"-join-host", "a b", "-host-target", "vif://play.example.com:7777"},
	} {
		args := append(append([]string{}, base...), extra...)
		if _, err := parseConfig(args, io.Discard); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("parseConfig(%v) = %v, want %s", extra, err, refusal)
		}
	}
	target := "vifs://play.example.com:7777"
	if cfg, err := parseConfig(append(slices.Clone(base), "-route-secure", "-host-target", target), io.Discard); err != nil ||
		cfg.Allocator.HostTarget != target {
		t.Fatalf("a host target at the front door under TLS: %q, %v", cfg.Allocator.HostTarget, err)
	}
}

// TestAVariableSetsItsFlagsSettingAndNoOtherIsTaken: a setting's one variable is
// VIF_ROUTER_ and its flag's name, a hyphen as an underscore; an empty one keeps the
// default and a flag beats it. One no flag reads stops the router by its name, so the
// shipped file, the node adding the image, holds nothing the router ignores.
func TestAVariableSetsItsFlagsSettingAndNoOtherIsTaken(t *testing.T) {
	shipped := map[string]string{}
	file, err := os.ReadFile(filepath.Join("..", "..", "deploy", "guest", "vif-router.env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(file), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			shipped[name] = value
		}
	}
	for _, row := range []struct {
		name    string
		env     map[string]string
		args    []string
		holds   func(runtimeConfig) bool
		refused string // what the refusal names; empty where the settings load
	}{
		{"a flag beats its variable", map[string]string{"VIF_ROUTER_TUNNELS": "3"}, []string{"-tunnels", "5"},
			func(c runtimeConfig) bool { return c.Allocator.Tunnels == 5 }, ""},
		{"a duration", map[string]string{"VIF_ROUTER_LIFETIME": "30m"}, nil,
			func(c runtimeConfig) bool { return c.Allocator.Workload.Lifetime == 30*time.Minute }, ""},
		{"a number reads in decimal", map[string]string{"VIF_ROUTER_SPECTATORS": "010"}, nil,
			func(c runtimeConfig) bool { return c.Allocator.Spectators == 10 }, ""},
		{"a misspelled variable", map[string]string{"VIF_ROUTER_TICKT_KEY": "/etc/vif-router/ticket.key"}, nil,
			nil, "VIF_ROUTER_TICKT_KEY"},
		{"the shipped file", shipped, nil, func(c runtimeConfig) bool {
			return c.Allocator.SessionsMax == 12 && c.Allocator.Workload.SpectateDomain == parameter.SpectateDomainPlayer
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			for name, value := range requiredVariables {
				t.Setenv(name, value)
			}
			for name, value := range row.env {
				t.Setenv(name, value)
			}
			cfg, err := parseConfig(row.args, io.Discard)
			switch {
			case row.refused != "" && (err == nil || !strings.Contains(err.Error(), row.refused)):
				t.Fatalf("not refused by %s: %v", row.refused, err)
			case row.refused == "" && (err != nil || !row.holds(cfg)):
				t.Fatalf("%v: %+v", err, cfg.Allocator)
			}
		})
	}
}

// TestThePrintNamesEverySettingByItsVariable: vif-router settings writes each setting
// as run, defaults too, by the variable the router reads, so read back as the whole
// environment it is the same settings.
func TestThePrintNamesEverySettingByItsVariable(t *testing.T) {
	for name, value := range requiredVariables {
		t.Setenv(name, value)
	}
	t.Setenv("VIF_ROUTER_ROUTE_PROXY_PROTOCOL", "1")
	t.Setenv("VIF_ROUTER_ROUTE_PROXY_FROM", "any")
	print := func() string {
		cfg, err := parseConfig(nil, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		printSettings(&out, cfg)
		return out.String()
	}
	printed := print()
	for _, want := range []string{"VIF_ROUTER_ROUTE_PROXY_PROTOCOL=true\n", "VIF_ROUTER_LISTEN=:9080\n", "VIF_ROUTER_PLAYERS_MAX=4\n"} {
		if !strings.Contains(printed, want) {
			t.Errorf("the print holds no %q:\n%s", want, printed)
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(printed, "\n"), "\n") {
		name, value, _ := strings.Cut(line, "=")
		t.Setenv(name, value)
	}
	if again := print(); again != printed {
		t.Fatalf("read back, the print is\n%s\nnot\n%s", again, printed)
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

// TestACreatesDeadlineOutlastsItsRequestsAndItsWait: a create's HTTP deadline holds the
// reading of the fleet ahead of it, its four Kubernetes requests at their longest and
// its readiness wait, whatever -kube-timeout is set to.
func TestACreatesDeadlineOutlastsItsRequestsAndItsWait(t *testing.T) {
	for _, request := range []time.Duration{10 * time.Second, 16 * time.Second, time.Minute} {
		var cfg runtimeConfig
		cfg.RequestTimeout, cfg.Allocator.ReadyTimeout = request, 75*time.Second
		if got, least := createDeadline(cfg), listTimeout+75*time.Second+4*request; got <= least {
			t.Errorf("at -kube-timeout %s the deadline is %s, inside the %s a create may take", request, got, least)
		}
	}
}

// TestTheEdgeIsNamedOnlyWhereItsHeaderIsRead: -route-proxy-from takes addresses and
// prefixes, an address as itself alone, refuses what is neither, and names the edge
// of no header where neither the front door nor the API reads one.
func TestTheEdgeIsNamedOnlyWhereItsHeaderIsRead(t *testing.T) {
	got, err := parsePrefixes(" 203.0.113.7,2001:db8::1/64 ,")
	if err != nil || len(got) != 2 || got[0].String() != "203.0.113.7/32" || got[1].String() != "2001:db8::/64" {
		t.Fatalf("parsed %v, %v", got, err)
	}
	// An edge named as a dual-stack socket prints it, ::ffff:a.b.c.d, admits that peer.
	mapped, err := parsePrefixes("::ffff:203.0.113.7,::ffff:198.51.100.0/120")
	if peer := (&net.TCPAddr{IP: net.ParseIP("198.51.100.9")}); err != nil || len(mapped) != 2 ||
		!fromEdge(&net.TCPAddr{IP: net.ParseIP("203.0.113.7")}, mapped[:1]) || !fromEdge(peer, mapped[1:]) {
		t.Fatalf("parsed %v, %v: the edge's peers are not admitted", mapped, err)
	}
	if _, err := parsePrefixes("the-edge"); err == nil {
		t.Fatal("a name was taken for an address")
	}
	required := []string{"-image", "docker.io/library/vif:test", "-join-host", "play.example.com",
		"-log-stream-url", "http://127.0.0.1:8081/stream", "-route-proxy-from", "203.0.113.7"}
	if _, err := parseConfig(required, io.Discard); err == nil || !strings.Contains(err.Error(), "-route-proxy-from") {
		t.Fatalf("an edge named with no header read: %v", err)
	}
	for _, header := range [][]string{{"-route-proxy-protocol"}, {"-client-address-header", "X-Real-IP"}} {
		cfg, err := parseConfig(append(slices.Clone(required), header...), io.Discard)
		if err != nil || len(cfg.RouteProxyFrom) != 1 {
			t.Fatalf("an edge named beside its header, %s: %v, %v", header[0], cfg.RouteProxyFrom, err)
		}
	}
}

// TestAProxyHeaderIsReadOnlyFromANamedEdge: -route-proxy-protocol starts with its edge
// named in -route-proxy-from, or with any, given alone, which is every peer of either
// family, and the refusal of none says both.
func TestAProxyHeaderIsReadOnlyFromANamedEdge(t *testing.T) {
	parse := func(from string) (runtimeConfig, error) {
		return parseConfig([]string{"-image", "docker.io/library/vif:test", "-join-host", "play.example.com",
			"-log-stream-url", "http://127.0.0.1:8081/stream", "-route-proxy-protocol", "-route-proxy-from", from}, io.Discard)
	}
	for _, none := range []string{"", " , "} {
		if _, err := parse(none); err == nil || !strings.Contains(err.Error(), "-route-proxy-from") || !strings.Contains(err.Error(), "any") {
			t.Errorf("an edge named %q started the router: %v", none, err)
		}
	}
	cfg, err := parse("any")
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"203.0.113.7", "::ffff:203.0.113.7", "2001:db8::1"} {
		if !fromEdge(&net.TCPAddr{IP: net.ParseIP(peer)}, cfg.RouteProxyFrom) {
			t.Errorf("any leaves out %s: %v", peer, cfg.RouteProxyFrom)
		}
	}
	if _, err := parse("any,203.0.113.7"); err == nil {
		t.Error("any was taken beside an address")
	}
}

// TestTheRouteCertificateIsReadWithinABound: beside a private -route-key the
// certificate's own file, which others may read, is taken as one, and one past the
// bound a file is read to is refused.
func TestTheRouteCertificateIsReadWithinABound(t *testing.T) {
	for name, value := range requiredVariables {
		t.Setenv(name, value)
	}
	own, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(own.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	key, cert, long := filepath.Join(dir, "key.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "long.pem")
	chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: own.Certificates[0].Certificate[0]})
	if err := errors.Join(os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600),
		os.WriteFile(cert, chain, 0o644), os.WriteFile(long, chain, 0o644), os.Truncate(long, 1<<24)); err != nil {
		t.Fatal(err)
	}
	for file, stop := range map[string]string{cert: "no-ca.crt", long: "exceeds maximum size"} {
		var stdout strings.Builder
		if status := exitStatus([]string{"-route-cert", file, "-route-key", key, "-kube-ca", filepath.Join(dir, "no-ca.crt")},
			&stdout, io.Discard); status == 0 || !strings.Contains(stdout.String(), stop) {
			t.Errorf("-route-cert %s exits %d, want a stop at %s: %s", file, status, stop, stdout.String())
		}
	}
}
