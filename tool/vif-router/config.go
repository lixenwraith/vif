package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/config/flags"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

var (
	dnsLabelPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	hostNamePattern = regexp.MustCompile(`^(?i)[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)
	headerPattern   = regexp.MustCompile(`^[A-Za-z0-9][-A-Za-z0-9]*$`)
	sizePattern     = regexp.MustCompile(`^([1-9][0-9]{0,4})x([1-9][0-9]{0,4})$`)
	// A scenario name is one path element the game looks up at any depth under
	// scenario/ on the read-only volume. Anything with a separator in it would be a
	// caller choosing a path, which is not a choice this router offers.
	scenarioPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// An extension page's Origin, as Chrome sends it: the id is 32 letters a to p.
	extensionOriginPattern = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)
)

// variablePrefix names the environment's settings: VIF_ROUTER_PLAYERS_MAX is -players-max.
const variablePrefix = "VIF_ROUTER_"

// defaultWadDir is where deploy/guest/update-vif-wad.sh installs the volume.
const defaultWadDir = "/var/db/vif/wad"

// sizeFirst asks for no -size, so the host takes its first person's terminal, or a
// bot's 120x40 when it seats bots.
const sizeFirst = "first"

// checkSize admits sizeFirst, or a WxH screen whose game area (the screen less the
// game's gutters and status rows, engine.ViewportFits) is a map the grid can hold.
func checkSize(size string) error {
	if size == sizeFirst {
		return nil
	}
	m := sizePattern.FindStringSubmatch(size)
	if m == nil {
		return fmt.Errorf("size %q is neither %s nor WxH", size, sizeFirst)
	}
	w, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	w, h = w-parameter.LeftMargin, h-parameter.TopMargin-parameter.BottomMargin
	if w < 1 || h < 1 || w > parameter.MaxMapWidth || h > parameter.MaxMapHeight || w*h > parameter.MaxMapCells {
		return fmt.Errorf("size %s leaves a game area no map can be (at most %d cells)",
			size, parameter.MaxMapCells)
	}
	return nil
}

// sessionLogLevels are the game's -lv names, most verbose first. A request may
// select from -log-level-min onward, which defaults past trace: the fleet's log rate
// and its tmpfs are shared, and an anonymous caller must not be able to raise one
// session's output at the cost of every other session's records.
var sessionLogLevels = []string{"trace", "debug", "info", "warn", "error"}

type runtimeConfig struct {
	Listen      string
	RouteListen string
	// RouteProxyProtocol reads an edge's PROXY header before each dial on the front
	// door; RouteCert and RouteKey end TLS there, for a deployment with no edge to;
	// TicketKeyFile holds the seed admission tickets are signed with.
	RouteProxyProtocol  bool
	RouteProxyFrom      []netip.Prefix // the peers whose PROXY header is taken, every one under any
	RouteCert, RouteKey string
	RouteSelfSign       bool
	RouteLeavesFile     string // names the certificates an edge that ends TLS shows a dial (edgeLeaves)
	TicketKeyFile       string
	// IdentityURL is the identity service's listener /vif/api/auth/ is forwarded to,
	// and IntrospectURL the one asked which account a sign-in names; both loopback.
	IdentityURL, IntrospectURL string
	KubeAPI                    string
	KubeCAFile                 string
	KubeTokenFile              string
	LogStreamURL               string
	RequestTimeout             time.Duration
	Allocator                  allocatorConfig
	settings                   *flag.FlagSet // every setting as run, which printSettings lists
}

func parseConfig(args []string, output io.Writer) (runtimeConfig, error) {
	var cfg runtimeConfig
	var firstJoin string
	var empty string
	var drain string
	var logLevelMin string
	var webOrigins string
	var standing string
	var proxyFrom string

	set := flag.NewFlagSet("vif-router", flag.ContinueOnError)
	set.StringVar(&cfg.Listen, "listen", ":9080", "the HTTP API and probes")
	set.StringVar(&cfg.RouteListen, "route-listen", ":7777",
		"native front door: one TCP port for every session, whose port join_target names")
	set.BoolVar(&cfg.RouteProxyProtocol, "route-proxy-protocol", false,
		"the front door is reached through an edge, named by -route-proxy-from, that writes a PROXY protocol header, version 1 or 2, before each dial; a dial without one is closed")
	set.StringVar(&proxyFrom, "route-proxy-from", "",
		"the addresses or prefixes the node sees the edge connect from, the edge's own only where nothing on the way rewrites them, comma-separated, e.g. 203.0.113.7,2001:db8::/64, which -route-proxy-protocol requires: a dial from any other peer but the node's own loopback is closed unread, since whoever writes the header names the address every budget is keyed on, and -client-address-header is believed from them alone; any, given alone, trusts every peer, safe only while nothing but the edge reaches the router")
	set.StringVar(&cfg.RouteCert, "route-cert", "",
		"certificate chain the front door ends TLS with, a PEM file; empty ends none, which is the edge's to end")
	set.StringVar(&cfg.RouteKey, "route-key", "", "the certificate's private key, a PEM file; default the -route-cert file")
	set.BoolVar(&cfg.RouteSelfSign, "route-selfsign", false,
		"end TLS on the front door with a certificate made for this run, in place of -route-cert: encrypted, taken as it is by a dial, and pinned by the fingerprint the sessions API carries")
	set.StringVar(&cfg.RouteLeavesFile, "route-leaves", "",
		"file naming the certificates an edge that ends TLS shows this router's dials, a sha256:<hex> line each, read again for each dial: a native dial binds what it proves to the one it was shown, so the next one's line goes in before the edge serves it; empty, or no such file, names none")
	set.StringVar(&cfg.IdentityURL, "identity-url", "",
		"loopback URL of the identity service's /vif/api/auth/ listener, which needs -ticket-key; empty publishes no accounts")
	set.StringVar(&cfg.IntrospectURL, "introspect-url", "",
		"loopback URL the identity service answers which account a sign-in names at, e.g. http://127.0.0.1:9083/introspect; empty mints anonymous tickets alone")
	set.BoolVar(&cfg.Allocator.RouteSecure, "route-secure", false,
		"the front door is reached over TLS, ended at the edge or by -route-cert, so the links players are handed read vifs://")
	set.StringVar(&cfg.TicketKeyFile, "ticket-key", "",
		"file holding the Ed25519 seed admission tickets are signed with (vif-router keygen writes one); empty mints none, and sessions run open")
	set.StringVar(&cfg.KubeAPI, "kube-api", "https://127.0.0.1:6443", "Kubernetes API URL")
	set.StringVar(&cfg.KubeCAFile, "kube-ca", "/etc/vif-router/server-ca.crt", "Kubernetes CA certificate")
	set.StringVar(&cfg.KubeTokenFile, "kube-token", "/etc/vif-router/token", "rotated ServiceAccount token file")
	set.StringVar(&cfg.LogStreamURL, "log-stream-url", "", "loopback LogWisp SSE URL (required)")
	set.DurationVar(&cfg.RequestTimeout, "kube-timeout", 10*time.Second, "timeout for one Kubernetes API request")
	set.StringVar(&cfg.Allocator.Workload.Namespace, "namespace", "vif", "Kubernetes namespace")
	set.StringVar(&cfg.Allocator.Workload.Image, "image", "", "session image reference (required)")
	set.IntVar(&cfg.Allocator.Workload.Players, "players", 4, "default session guest ceiling")
	set.IntVar(&cfg.Allocator.PlayersMax, "players-max", 0,
		"highest guest ceiling a request may select; 0 keeps -players as the only one")
	set.IntVar(&cfg.Allocator.BotsMax, "bots-max", 0,
		"most bots a request may seat beside its players; 0 offers none")
	set.StringVar(&cfg.Allocator.Workload.LogLevel, "log-level", "info", "default session log level")
	set.StringVar(&logLevelMin, "log-level-min", "debug",
		"most verbose session log level a request may select")
	set.StringVar(&cfg.Allocator.Workload.Size, "size", sizeFirst,
		"default session screen WxH, the host's -size, or first: the first person's terminal")
	set.StringVar(&cfg.Allocator.Workload.Scenario, "scenario", paths.FighterScenarioName, "scenario a request runs when it names none")
	set.StringVar(&cfg.Allocator.WadDir, "wad", defaultWadDir,
		"node resource volume, scanned for the scenarios a request may select")
	// Each as long as a place waits for its player (parameter.SessionAwayWindow).
	away := parameter.SessionAwayWindow.String()
	set.StringVar(&firstJoin, "first-join", away, "first guest deadline")
	set.StringVar(&empty, "empty", away, "empty roster grace, counted from the last player's departure")
	set.StringVar(&drain, "drain", "20s", "termination drain deadline")
	set.DurationVar(&cfg.Allocator.Workload.Lifetime, "lifetime", 15*time.Minute,
		"how long a session runs at most, which its players are told ahead of; 0 sets no end, and a standing session has none")
	set.StringVar(&cfg.Allocator.JoinHost, "join-host", "", "public host every join_target and door link names (required)")
	set.StringVar(&webOrigins, "web-origin", "",
		"origins allowed to open a browser session, comma-separated: the site's first, e.g. https://example.com, which ws_url is built from and whose sign-in cookie alone is read, then any further one, another site's or chrome-extension://<id>; empty publishes no WebSocket route")
	set.IntVar(&cfg.Allocator.Tunnels, "tunnels", -1,
		"doors runs may publish through this router at once, reached by name as a pod is; 0 publishes none, and -1 as many as its ceiling could carry a guest of")
	set.IntVar(&cfg.Allocator.DoorsPerAddress, "doors-per-address", 4,
		"doors one address, an IPv6 one's /64, may publish at once; 0 leaves it to -tunnels")
	set.StringVar(&cfg.Allocator.HostTarget, "host-target", "",
		"where a player's own host publishes its game, routed to it through a door, e.g. vifs://example.com:7777, which the listing names as limits.host_target; empty routes no game a player hosts")
	set.IntVar(&cfg.Allocator.RouteMax, "route-max", 8,
		"concurrent connections a pod's session or a relay's door may hold through the front door and the browser route together; a routed game holds as many as its roster has places")
	set.IntVar(&cfg.Allocator.Spectators, "spectators", 256,
		"spectators one session is shown to at once through this router, a routed game at most its host's, each sent a copy of the one feed the session writes; 0 shows no session (at most 1024)")
	set.IntVar(&cfg.Allocator.SpectatorsPerAddress, "spectators-per-address", 4,
		"spectators one address may be in one session at once; 0 leaves it to -spectators")
	set.StringVar(&cfg.Allocator.Workload.SpectateDomain, "spectate-domain", parameter.SpectateDomainShared,
		"what the sessions this router makes show their spectators, each pod's -spectate-domain: shared, the world its players share, or player, with it what each bot the pod seats sees alone, at several times the feed's bytes; a routed game is fed shared whatever its host shows")
	set.IntVar(&cfg.Allocator.Carry, "carry", 0,
		"MiB the router's players' connections and spectators may hold together at most, over both routes and every session and door, each charged what one was measured to hold; past it a dial is refused as the router's ceiling; 0 takes what the node's memory gives")
	set.StringVar(&cfg.Allocator.ClientAddressHeader, "client-address-header", "",
		"header the site's edge overwrites with the player's address, e.g. X-Real-IP; empty budgets no address on the API or browser route")
	set.IntVar(&cfg.Allocator.ClientJoins, "client-joins", network.AdmitBurst,
		"joins one player address may make per minute, over the front door and the browser route together")
	set.IntVar(&cfg.Allocator.ClientCreates, "client-creates", 1,
		"sessions one player address may create per -first-join window; a refused or full-fleet request spends none")
	set.IntVar(&cfg.Allocator.AccountCreates, "account-creates", 4,
		"sessions one signed-in account may create per -first-join window, in place of its address's budget; 0 budgets the address")
	set.IntVar(&cfg.Allocator.SessionsMax, "sessions-max", 12,
		"sessions the fleet holds at once, counted as its quota counts them (1 to 64)")
	set.StringVar(&standing, "standing", "",
		"sessions kept for the lobby, comma-separated scenario:bots, e.g. fighter:2,cave:1: each watch-only, its bots in every seat, made at start and whenever it is gone under the name its scenario gives it, and removed as the router stops; empty keeps none")
	set.DurationVar(&cfg.Allocator.ReadyTimeout, "ready-timeout", 75*time.Second, "session readiness deadline")
	set.DurationVar(&cfg.Allocator.PollInterval, "poll-interval", time.Second, "session readiness polling interval")
	cfg.Allocator.CleanupTimeout = 10 * time.Second

	if err := parseFlags(set, args, output); err != nil {
		return runtimeConfig{}, err
	}
	if err := readVariables(set); err != nil {
		return runtimeConfig{}, err
	}
	var err error
	if cfg.Allocator.Standing, err = parseStanding(standing); err != nil {
		return runtimeConfig{}, err
	}
	if cfg.RouteProxyFrom, err = parsePrefixes(proxyFrom); err != nil {
		return runtimeConfig{}, fmt.Errorf("-route-proxy-from: %w", err)
	}
	cfg.Allocator.Workload.FirstJoin = firstJoin
	cfg.Allocator.Workload.Empty = empty
	cfg.Allocator.Workload.Drain = drain
	if webOrigins != "" {
		listed := strings.Split(webOrigins, ",")
		cfg.Allocator.WebOrigin, cfg.Allocator.ListedOrigins = listed[0], listed[1:]
	}
	if cfg.RouteCert != "" || cfg.RouteSelfSign {
		cfg.Allocator.RouteSecure = true
	}
	if cfg.Allocator.PlayersMax == 0 {
		cfg.Allocator.PlayersMax = cfg.Allocator.Workload.Players
	}
	cfg.Allocator.RoutePort = listenPort(cfg.RouteListen)
	floor := slices.Index(sessionLogLevels, logLevelMin)
	if floor < 0 {
		return runtimeConfig{}, fmt.Errorf("-log-level-min must be one of %s",
			strings.Join(sessionLogLevels, ", "))
	}
	cfg.Allocator.LogLevels = sessionLogLevels[floor:]
	if err := validateConfig(cfg); err != nil {
		return runtimeConfig{}, err
	}
	cfg.settings = set
	return cfg, nil
}

// printSettings writes every setting as run, a VIF_ROUTER_ variable a line as the
// router reads it back, defaults included: the deploy scripts read these, not router.env.
func printSettings(w io.Writer, cfg runtimeConfig) {
	cfg.settings.VisitAll(func(f *flag.Flag) {
		fmt.Fprintf(w, "%s=%s\n", config.EnvName(variablePrefix, f.Name), f.Value)
	})
}

// parseFlags reads args into set, printing its usage to help where they ask for it;
// any other refusal is the error alone, with no usage after it.
func parseFlags(set *flag.FlagSet, args []string, help io.Writer) error {
	set.SetOutput(io.Discard)
	err := set.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		set.SetOutput(help)
		set.Usage()
	case err == nil && set.NArg() != 0:
		err = fmt.Errorf("unexpected argument %q", set.Arg(0))
	}
	return err
}

func listenPort(address string) int {
	_, port, err := net.SplitHostPort(address)
	n, numErr := strconv.ParseUint(port, 10, 16)
	if err != nil || numErr != nil {
		return 0
	}
	return int(n)
}

// anyPeer is the -route-proxy-from that trusts every peer, said rather than left empty.
const anyPeer = "any"

// parsePrefixes reads a comma-separated list of addresses and prefixes, an address
// a prefix of itself alone, or anyPeer, the whole of both families.
func parsePrefixes(list string) ([]netip.Prefix, error) {
	if strings.TrimSpace(list) == anyPeer {
		return []netip.Prefix{netip.PrefixFrom(netip.IPv4Unspecified(), 0), netip.PrefixFrom(netip.IPv6Unspecified(), 0)}, nil
	}
	var out []netip.Prefix
	for _, field := range strings.Split(list, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(field)
		if err != nil {
			addr, addrErr := netip.ParseAddr(field)
			if addrErr != nil {
				return nil, fmt.Errorf("%q is neither an address nor a prefix", field)
			}
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		// A dual-stack socket names an IPv4 peer ::ffff:a.b.c.d, which the proxy unmaps.
		if prefix = prefix.Masked(); prefix.Addr().Is4In6() {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		out = append(out, prefix)
	}
	return out, nil
}

// createDeadline is how long a create's response may take: the reading of the fleet
// ahead of it, the four Kubernetes requests it makes before its readiness wait (two
// lists, the Job and its Service), that wait, and a margin. An HTTP deadline inside
// them loses a ready session's 201.
func createDeadline(cfg runtimeConfig) time.Duration {
	return listTimeout + cfg.Allocator.ReadyTimeout + 4*cfg.RequestTimeout + 10*time.Second
}

// readVariables gives each flag the command line leaves out its variable,
// EnvName(variablePrefix, flag), an empty one keeping the default. A variable under
// the prefix that names no flag is refused: a misspelled line would leave its
// setting at the default in silence.
func readVariables(set *flag.FlagSet) error {
	settings := config.New()
	var err error
	set.VisitAll(func(f *flag.Flag) {
		err = errors.Join(err, settings.Register(f.Name, f.Value.(flag.Getter).Get()))
	})
	if err == nil {
		err = settings.LoadEnv(variablePrefix)
	}
	if err == nil {
		err = settings.BindFlags(flags.Of(set), nil)
	}
	if err != nil {
		return err
	}
	if unknown := settings.UnknownKeys(config.SourceEnv); len(unknown) > 0 {
		return fmt.Errorf("no setting reads %s", strings.Join(unknown, ", "))
	}
	set.VisitAll(func(f *flag.Flag) {
		value, _ := settings.Get(f.Name)
		if _, number := f.Value.(flag.Getter).Get().(int); number && err == nil {
			// config reads 010 as ten and a flag as eight: the flag takes config's number.
			value, err = config.GetTyped[int](settings, f.Name)
		}
		if err == nil {
			err = f.Value.Set(fmt.Sprint(value))
		}
	})
	return err
}

func validateConfig(cfg runtimeConfig) error {
	if listenPort(cfg.Listen) == 0 {
		return fmt.Errorf("-listen %q must name a port, e.g. :9080", cfg.Listen)
	}
	if cfg.Allocator.RoutePort == 0 {
		return fmt.Errorf("-route-listen %q must name a port, e.g. :7777", cfg.RouteListen)
	}
	if cfg.RouteKey != "" && cfg.RouteCert == "" {
		return fmt.Errorf("-route-key names a key for no -route-cert")
	}
	if cfg.RouteProxyProtocol && len(cfg.RouteProxyFrom) == 0 {
		return fmt.Errorf("-route-proxy-protocol needs its edge named: give its addresses in -route-proxy-from, or any to believe every peer's header")
	}
	if len(cfg.RouteProxyFrom) > 0 && !cfg.RouteProxyProtocol && cfg.Allocator.ClientAddressHeader == "" {
		return fmt.Errorf("-route-proxy-from names the edge of no -route-proxy-protocol or -client-address-header")
	}
	if cfg.RouteSelfSign && cfg.RouteCert != "" {
		return fmt.Errorf("-route-selfsign and -route-cert name two certificates for one door")
	}
	for name, raw := range map[string]string{"-identity-url": cfg.IdentityURL, "-introspect-url": cfg.IntrospectURL} {
		if raw == "" {
			continue
		}
		if err := validateLoopbackURL(raw); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if (cfg.IdentityURL == "") != (cfg.IntrospectURL == "") {
		return fmt.Errorf("-identity-url and -introspect-url are given together")
	}
	if cfg.IdentityURL != "" && cfg.TicketKeyFile == "" {
		return fmt.Errorf("-identity-url needs -ticket-key: an account is named in the tickets it signs")
	}
	if cfg.Allocator.Tunnels < -1 {
		return fmt.Errorf("-tunnels %d must be -1, for what the ceiling carries, or 0 and up", cfg.Allocator.Tunnels)
	}
	if n := cfg.Allocator.DoorsPerAddress; n < 0 || n > 64 {
		return fmt.Errorf("-doors-per-address %d must be 0 to 64", n)
	}
	if host := cfg.Allocator.JoinHost; net.ParseIP(host) == nil && !hostNamePattern.MatchString(host) {
		return fmt.Errorf("-join-host %q must be a host name or an address, with no scheme or port", host)
	}
	if err := validateHostTarget(cfg.Allocator); err != nil {
		return err
	}
	if cfg.Allocator.RouteMax < 1 || cfg.Allocator.RouteMax > 16 {
		return fmt.Errorf("-route-max must be between 1 and 16")
	}
	if n := cfg.Allocator.Spectators; n < 0 || n > parameter.FeedAudienceMax {
		return fmt.Errorf("-spectators %d must be 0 to %d", n, parameter.FeedAudienceMax)
	}
	if n := cfg.Allocator.SpectatorsPerAddress; n < 0 || n > parameter.FeedAudienceMax {
		return fmt.Errorf("-spectators-per-address %d must be 0 to %d", n, parameter.FeedAudienceMax)
	}
	if domain := cfg.Allocator.Workload.SpectateDomain; !slices.Contains(parameter.SpectateDomains[:], domain) {
		return fmt.Errorf("-spectate-domain %q must be %s or %s", domain, parameter.SpectateDomainShared, parameter.SpectateDomainPlayer)
	}
	if n := cfg.Allocator.Carry; n < 0 || n > 1<<30 {
		return fmt.Errorf("-carry %d must be 0, for what the node's memory gives, or MiB up to %d", n, 1<<30)
	}
	if h := cfg.Allocator.ClientAddressHeader; h != "" && !headerPattern.MatchString(h) {
		return fmt.Errorf("invalid -client-address-header %q", h)
	}
	if cfg.Allocator.ClientJoins < 1 || cfg.Allocator.ClientJoins > 64 {
		return fmt.Errorf("-client-joins must be between 1 and 64")
	}
	if cfg.Allocator.ClientCreates < 1 || cfg.Allocator.ClientCreates > 16 {
		return fmt.Errorf("-client-creates must be between 1 and 16")
	}
	if n := cfg.Allocator.AccountCreates; n < 0 || n > 16 {
		return fmt.Errorf("-account-creates %d must be 0 to 16", n)
	}
	if !dnsLabelPattern.MatchString(cfg.Allocator.Workload.Namespace) {
		return fmt.Errorf("invalid -namespace %q", cfg.Allocator.Workload.Namespace)
	}
	if cfg.Allocator.Workload.Image == "" {
		return fmt.Errorf("-image is required")
	}
	if strings.ContainsAny(cfg.Allocator.Workload.Image, "<>\t\r\n ") {
		return fmt.Errorf("invalid -image %q", cfg.Allocator.Workload.Image)
	}
	if cfg.Allocator.Workload.Players < 1 || cfg.Allocator.Workload.Players > 16 {
		return fmt.Errorf("-players must be between 1 and 16")
	}
	if cfg.Allocator.PlayersMax < cfg.Allocator.Workload.Players || cfg.Allocator.PlayersMax > 16 {
		return fmt.Errorf("-players-max must be between -players (%d) and 16",
			cfg.Allocator.Workload.Players)
	}
	if cfg.Allocator.BotsMax < 0 || cfg.Allocator.BotsMax > sessionBotsMax {
		return fmt.Errorf("-bots-max must be between 0 and %d", sessionBotsMax)
	}
	switch level := cfg.Allocator.Workload.LogLevel; {
	case !slices.Contains(sessionLogLevels, level):
		return fmt.Errorf("-log-level %q must be one of %s", level, strings.Join(sessionLogLevels, ", "))
	case !slices.Contains(cfg.Allocator.LogLevels, level):
		return fmt.Errorf("-log-level %q is more verbose than -log-level-min allows", level)
	}
	if err := checkSize(cfg.Allocator.Workload.Size); err != nil {
		return fmt.Errorf("-size: %w", err)
	}
	if !scenarioPattern.MatchString(cfg.Allocator.Workload.Scenario) {
		return fmt.Errorf("invalid -scenario %q", cfg.Allocator.Workload.Scenario)
	}
	if !filepath.IsAbs(cfg.Allocator.WadDir) {
		return fmt.Errorf("-wad %q must be an absolute path", cfg.Allocator.WadDir)
	}
	for name, path := range map[string]string{"-ticket-key": cfg.TicketKeyFile, "-route-cert": cfg.RouteCert,
		"-route-key": cfg.RouteKey, "-route-leaves": cfg.RouteLeavesFile, "-kube-ca": cfg.KubeCAFile, "-kube-token": cfg.KubeTokenFile} {
		if path != "" && !filepath.IsAbs(path) {
			return fmt.Errorf("%s %q must be an absolute path", name, path)
		}
	}
	for name, value := range map[string]string{
		"-first-join":    cfg.Allocator.Workload.FirstJoin,
		"-empty":         cfg.Allocator.Workload.Empty,
		"-drain":         cfg.Allocator.Workload.Drain,
		"-kube-timeout":  cfg.RequestTimeout.String(),
		"-ready-timeout": cfg.Allocator.ReadyTimeout.String(),
		"-poll-interval": cfg.Allocator.PollInterval.String(),
	} {
		if duration, err := time.ParseDuration(value); err != nil || duration < time.Second {
			return fmt.Errorf("%s must be a second or more", name)
		}
	}
	firstJoin, _ := time.ParseDuration(cfg.Allocator.Workload.FirstJoin)
	switch life := cfg.Allocator.Workload.Lifetime; {
	case life != 0 && life < time.Minute:
		return fmt.Errorf("-lifetime must be 0 or at least a minute")
	case life != 0 && firstJoin > life:
		return fmt.Errorf("-first-join %s must end inside -lifetime %s", cfg.Allocator.Workload.FirstJoin, life)
	}
	if err := validateWebRoute(cfg.Allocator); err != nil {
		return err
	}
	if n := cfg.Allocator.SessionsMax; n < 1 || n > 64 {
		return fmt.Errorf("-sessions-max %d must be 1 to 64", n)
	}
	if n := len(cfg.Allocator.Standing); n >= cfg.Allocator.SessionsMax {
		return fmt.Errorf("-standing keeps %d session(s), which leaves players none of -sessions-max %d", n, cfg.Allocator.SessionsMax)
	}
	if api, err := url.Parse(cfg.KubeAPI); err != nil || api.Scheme != "https" || api.Host == "" {
		return fmt.Errorf("-kube-api %q must be an absolute https URL", cfg.KubeAPI)
	}
	if cfg.KubeCAFile == "" || cfg.KubeTokenFile == "" {
		return fmt.Errorf("Kubernetes CA and token files are required")
	}
	if err := validateLogStreamURL(cfg.LogStreamURL); err != nil {
		return err
	}
	return nil
}

// validateWebRoute: -web-origin publishes the browser route, and empty publishes
// none. The site's origin leads the list, since ws_url is built from it; one after
// it may be an extension's, which no URL could be.
func validateWebRoute(cfg allocatorConfig) error {
	if cfg.WebOrigin == "" && len(cfg.ListedOrigins) == 0 {
		return nil
	}
	if !siteOrigin(cfg.WebOrigin) {
		return fmt.Errorf("-web-origin must open with the site's origin, a bare http(s)://host[:port]")
	}
	for _, listed := range cfg.ListedOrigins {
		if !siteOrigin(listed) && !extensionOriginPattern.MatchString(listed) {
			return fmt.Errorf("-web-origin lists %q, neither a bare http(s)://host[:port] origin nor chrome-extension://<id>", listed)
		}
	}
	return nil
}

// validateHostTarget: -host-target is the front door a host publishes at, the link a
// player is handed less a game's name, since the router names each; empty routes none.
func validateHostTarget(cfg allocatorConfig) error {
	door := strings.TrimSuffix(cfg.joinTarget(""), "/")
	switch {
	case cfg.HostTarget == "":
		return nil
	case cfg.HostTarget != door:
		return fmt.Errorf("-host-target %q must be the front door, %s", cfg.HostTarget, door)
	case cfg.Tunnels == 0:
		return fmt.Errorf("-host-target routes games through doors, which -tunnels 0 publishes none of")
	}
	return nil
}

// siteOrigin reports an absolute http or https origin with nothing after its host.
func siteOrigin(raw string) bool {
	origin, err := url.Parse(raw)
	return err == nil && origin.Host != "" && (origin.Scheme == "https" || origin.Scheme == "http") &&
		origin.Path == "" && origin.RawQuery == "" && origin.Fragment == "" && origin.User == nil
}

// validateLoopbackURL admits an absolute http URL on a loopback address with a port
// and nothing a caller could smuggle: the identity service's two listeners.
func validateLoopbackURL(raw string) error {
	target, err := url.Parse(raw)
	if err != nil || target.Scheme != "http" || target.Host == "" {
		return fmt.Errorf("%q must be an absolute http URL", raw)
	}
	if target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return fmt.Errorf("%q must not contain credentials, a query, or a fragment", raw)
	}
	host, port, err := net.SplitHostPort(target.Host)
	if err != nil || port == "" {
		return fmt.Errorf("%q must name a port", raw)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%q must name a loopback address", raw)
	}
	return nil
}

func validateLogStreamURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("-log-stream-url is required")
	}
	target, err := url.Parse(raw)
	if err != nil || target.Scheme != "http" || target.Host == "" {
		return fmt.Errorf("-log-stream-url must be an absolute http URL")
	}
	if target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return fmt.Errorf("-log-stream-url must not contain credentials, a query, or a fragment")
	}
	if target.EscapedPath() != "/stream" {
		return fmt.Errorf("-log-stream-url path must be /stream")
	}
	host := net.ParseIP(target.Hostname())
	if host == nil || !host.IsLoopback() {
		return fmt.Errorf("-log-stream-url host must be a loopback IP address")
	}
	port := target.Port()
	if port == "" {
		return fmt.Errorf("-log-stream-url must include a port")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("invalid -log-stream-url port %q", port)
	}
	return nil
}
