package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/bits"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	network "github.com/lixenwraith/vif/pkg/network/session"
)

// The live load, `vif-router load`: stand-in routed games published through a running
// router, each with its players and spectators, raised a level at a time. Each level
// is held and read, the router by its listing, its unit's cgroup and the node, and
// the operator raises, holds or stops at it; a level that breaks is given back.

// loadConfig is what a run of the load is told.
type loadConfig struct {
	Door, API  string
	Proxy      bool
	Levels     []int // games held at each level
	Players    int   // a game's players
	Spectators int   // and its spectators
	Hold       time.Duration
	Rate       int // dials a second while a level fills
	Auto       bool
	Public     bool
	Latency    time.Duration // an echo's or a record's 99th percentile past it breaks a level
	Unit       string        // the router's unit, whose cgroup is read; empty reads none
	Out        string
}

// parseLoad reads load's flags, its door, API and PROXY switch by default those of the
// router its VIF_ROUTER_ variables set, read as the router reads them.
func parseLoad(args []string, output io.Writer) (loadConfig, error) {
	var cfg loadConfig
	var levels string
	router, routerErr := parseConfig(nil, io.Discard)
	api := reachable(router.Listen)
	if api != "" {
		api = "http://" + api
	}
	set := flag.NewFlagSet("vif-router load", flag.ContinueOnError)
	set.StringVar(&cfg.Door, "door", reachable(router.RouteListen), "the router's front door, dialed past the edge (its -route-listen)")
	set.StringVar(&cfg.API, "api", api, "the router's API, whose listing is read (its -listen)")
	set.BoolVar(&cfg.Proxy, "proxy", router.RouteProxyProtocol,
		"write the PROXY header an edge writes, each stand-in from an address of its own (the router's -route-proxy-protocol); without it one address's budgets bound the run")
	set.StringVar(&levels, "games", "10,30,100,300,1000,2000,3000,5000", "routed games held at each level, rising")
	set.IntVar(&cfg.Players, "players", 2, "players joined to each game (0 to 15)")
	set.IntVar(&cfg.Spectators, "spectators", 2, "spectators watching each game")
	set.DurationVar(&cfg.Hold, "hold", 30*time.Second, "how long a level is held and read")
	set.IntVar(&cfg.Rate, "rate", 200, "dials a second while a level fills")
	set.BoolVar(&cfg.Auto, "auto", false, "raise without asking while a level is healthy, and stop at the first that is not")
	set.BoolVar(&cfg.Public, "public", false, "list the games, so the lobby and the paged listing carry them")
	set.DurationVar(&cfg.Latency, "latency", 250*time.Millisecond,
		"an echo's or a feed record's 99th percentile past this breaks a level")
	set.StringVar(&cfg.Unit, "unit", "vif-router.service", "the router's systemd unit, whose cgroup is read; empty reads none")
	set.StringVar(&cfg.Out, "out", "", "file each level's reading is appended to, a JSON line each")
	if err := parseFlags(set, args, output); err != nil {
		return cfg, err
	}
	given := 0
	set.Visit(func(f *flag.Flag) {
		if f.Name == "door" || f.Name == "api" || f.Name == "proxy" {
			given++
		}
	})
	if routerErr != nil && given < 3 { // a default left is read from the router's settings
		return cfg, fmt.Errorf("the router's settings, read from its VIF_ROUTER_ variables: %w", routerErr)
	}
	for _, field := range strings.Split(levels, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || n < 1 || len(cfg.Levels) > 0 && n <= cfg.Levels[len(cfg.Levels)-1] {
			return cfg, fmt.Errorf("-games %q must be rising counts, e.g. 10,30,100", levels)
		}
		cfg.Levels = append(cfg.Levels, n)
	}
	switch {
	case cfg.Players < 0 || cfg.Players > 15:
		return cfg, fmt.Errorf("-players %d must be 0 to 15", cfg.Players)
	case cfg.Spectators < 0 || cfg.Spectators > 1024:
		return cfg, fmt.Errorf("-spectators %d must be 0 to 1024", cfg.Spectators)
	case cfg.Hold < time.Second:
		return cfg, fmt.Errorf("-hold %s must be a second or more", cfg.Hold)
	case cfg.Rate < 1 || cfg.Rate > 100_000:
		return cfg, fmt.Errorf("-rate %d must be 1 to 100000", cfg.Rate)
	case cfg.Latency <= 0:
		return cfg, fmt.Errorf("-latency %s must be positive", cfg.Latency)
	}
	if _, _, err := net.SplitHostPort(cfg.Door); err != nil {
		return cfg, fmt.Errorf("-door: %w", err)
	}
	if _, err := os.Stat(filepath.Join(unitDir(cfg.Unit), "cgroup.procs")); cfg.Unit != "" && err != nil {
		return cfg, fmt.Errorf("-unit %q has no cgroup at %s", cfg.Unit, unitDir(cfg.Unit))
	}
	return cfg, nil
}

// reachable is where this machine dials a listener bound at address: loopback for
// one on every interface; empty for no address.
func reachable(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// spread counts durations by size, so many goroutines add to it without a lock: 8
// buckets a doubling from 16 µs up, read as percentiles a ninth wide at most.
type spread struct {
	n       atomic.Int64
	most    atomic.Int64 // µs
	buckets [320]atomic.Int64
}

func spreadBucket(us int64) int {
	if us < 16 {
		return int(max(us, 0))
	}
	exp := bits.Len64(uint64(us)) - 1
	return min(16+(exp-4)*8+int(us>>(exp-3))&7, 319)
}

// spreadEdge is the largest duration bucket i counts.
func spreadEdge(i int) time.Duration {
	if i < 16 {
		return time.Duration(i) * time.Microsecond
	}
	exp, sub := (i-16)/8+4, (i-16)%8
	return time.Duration(int64(8+sub+1)<<(exp-3)-1) * time.Microsecond
}

func (s *spread) add(d time.Duration) {
	us := d.Microseconds()
	s.buckets[spreadBucket(us)].Add(1)
	s.n.Add(1)
	for {
		most := s.most.Load()
		if us <= most || s.most.CompareAndSwap(most, us) {
			return
		}
	}
}

// spreadRead is a spread as a reading carries it.
type spreadRead struct {
	Count  int64   `json:"count"`
	P50Ms  float64 `json:"p50_ms"`
	P99Ms  float64 `json:"p99_ms"`
	MostMs float64 `json:"max_ms"`
}

// take reads the spread and empties it.
func (s *spread) take() spreadRead {
	var counts [len(s.buckets)]int64
	var total int64
	for i := range s.buckets {
		counts[i] = s.buckets[i].Swap(0)
		total += counts[i]
	}
	read := spreadRead{Count: total, MostMs: float64(s.most.Swap(0)) / 1000}
	s.n.Store(0)
	at := func(share float64) float64 {
		want, seen := int64(share*float64(total)+0.5), int64(0)
		for i, n := range counts {
			if seen += n; n > 0 && seen >= want {
				return min(float64(spreadEdge(i).Microseconds())/1000, read.MostMs)
			}
		}
		return 0
	}
	if total > 0 {
		read.P50Ms, read.P99Ms = at(0.50), at(0.99)
	}
	return read
}

// loadReading is one level as it was held: what the stand-ins saw, what the router
// lists, and what its unit and the node hold. A zero field was not read.
type loadReading struct {
	At         time.Time `json:"at"`
	Level      int       `json:"level"`
	Seconds    float64   `json:"seconds"`
	Games      int       `json:"games"`
	Players    int       `json:"players"`
	Spectators int       `json:"spectators"`

	Joined  int64          `json:"joined"`  // dials that became a game, a player or a spectator
	Refused map[string]int `json:"refused"` // dials the router turned away, by its reason
	Failed  int64          `json:"failed"`  // dials that broke: no answer, a reset, a timeout
	Lost    int64          `json:"lost"`    // players and spectators whose connection ended under them
	Doors   int64          `json:"doors_lost"`
	Tickets int64          `json:"tickets"` // joins that reached their door with the router's ticket
	Errors  []string       `json:"errors,omitempty"`

	Join spreadRead `json:"join"`
	Echo spreadRead `json:"echo"`
	Feed spreadRead `json:"feed"`

	ListingMs      float64 `json:"listing_ms"`
	ListingError   string  `json:"listing_error,omitempty"`
	Carried        int64   `json:"carried"`
	CarriedMax     int64   `json:"carried_max"`
	PlayersRoom    int     `json:"players_room"`
	SpectatorsRoom int     `json:"spectators_room"`
	DoorsListed    int     `json:"doors"`
	DoorsMax       int     `json:"doors_max"`

	RouterPID     int     `json:"router_pid"`
	RouterRSS     int64   `json:"router_rss"`
	RouterThreads int     `json:"router_threads"`
	RouterCores   float64 `json:"router_cores"` // processors' worth of time it used
	UnitMemory    int64   `json:"unit_memory"`
	UnitLimit     int64   `json:"unit_limit"`
	UnitSockets   int64   `json:"unit_sockets"` // the kernel's socket memory charged to it
	UnitKills     int64   `json:"unit_kills"`

	Total      int64   `json:"node_total"`
	Available  int64   `json:"node_available"`
	IdleShare  float64 `json:"node_idle"` // of all processors, 0 to 1
	Processors int     `json:"node_processors"`
	Load       float64 `json:"node_load"`
	TCPSockets int64   `json:"tcp_sockets"`
	TCPMemory  int64   `json:"tcp_memory"`
	Conntrack  int64   `json:"conntrack"`
	Tracked    int64   `json:"conntrack_max"`

	ToolRSS   int64   `json:"tool_rss"`
	ToolCores float64 `json:"tool_cores"`

	Verdict string   `json:"verdict"`
	Why     []string `json:"why,omitempty"`
}

// The verdicts of a level: held without trouble; held, with something near its end;
// the router turning more away, as it is built to; and broken, which is given back.
const (
	loadHealthy  = "healthy"
	loadStrained = "strained"
	loadFull     = "full"
	loadBroken   = "broken"
)

// judge names a level's verdict and why. Broken is what a player would feel or the
// node not survive: connections ended, dials that broke, echoes or records late, a
// listing that failed, the unit killed or restarted, the node short of memory.
func (r *loadReading) judge(latency time.Duration, before *loadReading) {
	var broken, strained []string
	late := float64(latency.Microseconds()) / 1000
	if r.Lost > 0 || r.Doors > 0 {
		broken = append(broken, fmt.Sprintf("%d connection(s) and %d door(s) ended under their stand-ins", r.Lost, r.Doors))
	}
	if r.Failed > 0 {
		broken = append(broken, fmt.Sprintf("%d dial(s) broke", r.Failed))
	}
	for _, s := range []struct {
		name string
		of   spreadRead
	}{{"echo", r.Echo}, {"feed record", r.Feed}} {
		switch {
		case s.of.P99Ms > late:
			broken = append(broken, fmt.Sprintf("a %s's 99th percentile took %.1f ms, past %.0f", s.name, s.of.P99Ms, late))
		case s.of.P99Ms > late/2:
			strained = append(strained, fmt.Sprintf("a %s's 99th percentile took %.1f ms, past half of %.0f", s.name, s.of.P99Ms, late))
		}
	}
	if r.ListingError != "" {
		broken = append(broken, "the listing failed: "+r.ListingError)
	} else if r.ListingMs > 2000 {
		broken = append(broken, fmt.Sprintf("the listing took %.0f ms", r.ListingMs))
	}
	if before != nil && (r.UnitKills > before.UnitKills || before.RouterPID != 0 && r.RouterPID != before.RouterPID) {
		broken = append(broken, "the router was killed or restarted")
	}
	if r.Total > 0 && r.Available < r.Total/10 {
		broken = append(broken, fmt.Sprintf("the node has %d MiB available, under a tenth of its memory", r.Available>>20))
	}
	if r.UnitLimit > 0 && r.UnitMemory > r.UnitLimit/10*9 {
		strained = append(strained, fmt.Sprintf("the router's unit holds %d of its %d MiB", r.UnitMemory>>20, r.UnitLimit>>20))
	}
	if r.Processors > 0 && r.IdleShare < 0.10 {
		strained = append(strained, fmt.Sprintf("the node's processors are %.0f%% idle", 100*r.IdleShare))
	}
	if r.Processors > 0 && r.ToolCores > float64(r.Processors)/2 {
		strained = append(strained, fmt.Sprintf("the stand-ins use %.1f of %d processors themselves", r.ToolCores, r.Processors))
	}
	if r.Tracked > 0 && r.Conntrack > r.Tracked/10*8 {
		strained = append(strained, fmt.Sprintf("the node tracks %d of %d connections", r.Conntrack, r.Tracked))
	}
	var full []string
	for reason, n := range r.Refused {
		full = append(full, fmt.Sprintf("the router turned %d dial(s) away: %s", n, reason))
	}
	slices.Sort(full)
	switch {
	case len(broken) > 0:
		r.Verdict, r.Why = loadBroken, append(broken, append(full, strained...)...)
	case len(full) > 0:
		r.Verdict, r.Why = loadFull, append(full, strained...)
	case len(strained) > 0:
		r.Verdict, r.Why = loadStrained, strained
	default:
		r.Verdict, r.Why = loadHealthy, nil
	}
}

// loadConn is a player's or a spectator's connection as the load holds it.
type loadConn struct {
	conn    net.Conn
	stop    chan struct{}
	closing atomic.Bool
}

func (c *loadConn) end() {
	if c.closing.CompareAndSwap(false, true) {
		close(c.stop)
		_ = c.conn.Close()
	}
}

// loadGame is one stand-in game and the connections joined to it.
type loadGame struct {
	host  *standGame
	conns []*loadConn
}

// load is one run: the games it holds and what their stand-ins have counted since
// the last reading.
type load struct {
	cfg   loadConfig
	dial  *standDialer
	level int

	mu      sync.Mutex
	games   []*loadGame
	refused map[string]int
	errors  []string

	sources                       atomic.Int64 // stand-in addresses given out
	players, spectators           atomic.Int64 // held now
	joined, failed, lost, tickets atomic.Int64
	doors                         int64 // control connections lost, as last read
	join, echo, feed              spread
	clock                         loadClock
}

// source is the next stand-in's address.
func (l *load) source() int { return int(l.sources.Add(1)) }

// turned records a dial that did not hold: a refusal by its reason, what a router
// built to bound itself says, or a failure, with the first few of each kept to show.
func (l *load) turned(what string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var refusal *network.Refusal
	if errors.As(err, &refusal) {
		l.refused[refusal.Reason]++
		return
	}
	l.failed.Add(1)
	if len(l.errors) < 4 {
		l.errors = append(l.errors, what+": "+plain(err))
	}
}

// dropped records a connection that ended under its stand-in.
func (l *load) dropped(what string, err error) {
	l.lost.Add(1)
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.errors) < 4 {
		l.errors = append(l.errors, what+" lost: "+plain(err))
	}
}

// open publishes one game and joins its players and spectators, each dial waiting
// its turn of the rate, and keeps what held. It reports whether the game was
// published: a router that turns a door away takes no more of them.
func (l *load) open(pace <-chan time.Time) bool {
	<-pace
	started := time.Now()
	host, err := hostStandIn(l.dial, standAddr(l.source()), l.cfg.Public, l.cfg.Players, l.cfg.Spectators)
	if err != nil {
		l.turned("publishing a game", err)
		return false
	}
	l.join.add(time.Since(started))
	l.joined.Add(1)
	game := &loadGame{host: host}
	name := host.name()
	for range l.cfg.Players {
		<-pace
		if c := l.play(name); c != nil {
			game.conns = append(game.conns, c)
		}
	}
	for range l.cfg.Spectators {
		<-pace
		if c := l.spectate(host, name); c != nil {
			game.conns = append(game.conns, c)
		}
	}
	l.mu.Lock()
	l.games = append(l.games, game)
	l.mu.Unlock()
	return true
}

// play joins one player to the game named and beats on it until it is ended; a
// refusal that passes in moments is dialed again as a player's run would.
func (l *load) play(name string) *loadConn {
	started := time.Now()
	var conn net.Conn
	var err error
	for try := 0; ; try++ {
		if conn, err = l.dial.dial(standAddr(l.source())); err == nil {
			if err = standJoin(conn, name); err == nil {
				break
			}
			_ = conn.Close()
		}
		if network.RetryOf(err) != network.RetrySoon || try == 2 {
			l.turned("joining a game", err)
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	l.join.add(time.Since(started))
	l.joined.Add(1)
	l.players.Add(1)
	c := &loadConn{conn: conn, stop: make(chan struct{})}
	go func() {
		err := standBeats(conn, c.stop, l.echo.add)
		l.players.Add(-1)
		if err != nil && !c.closing.Load() {
			l.dropped("a player", err)
		}
		_ = conn.Close()
	}()
	return c
}

// spectate watches the game named and reads its feed until it is ended.
func (l *load) spectate(host *standGame, name string) *loadConn {
	started := time.Now()
	feed, err := standWatch(l.dial, standAddr(l.source()), name)
	if err != nil {
		l.turned("watching a game", err)
		return nil
	}
	l.join.add(time.Since(started))
	l.joined.Add(1)
	l.spectators.Add(1)
	c := &loadConn{conn: feed, stop: make(chan struct{})}
	go func() {
		err := standFeed(feed, host, time.Now(), l.feed.add)
		l.spectators.Add(-1)
		if !c.closing.Load() {
			l.dropped("a spectator", err)
		}
		_ = feed.Close()
	}()
	return c
}

// raise opens games until the load holds want, a few at a time, and stops early
// where a door is turned away or dials keep breaking.
func (l *load) raise(ctx context.Context, want int) {
	pace := time.NewTicker(time.Second / time.Duration(l.cfg.Rate))
	defer pace.Stop()
	for ctx.Err() == nil {
		l.mu.Lock()
		short := want - len(l.games)
		l.mu.Unlock()
		if short <= 0 {
			return
		}
		batch, held := min(short, 16), atomic.Int64{}
		each(batch, batch, func(int) {
			if l.open(pace.C) {
				held.Add(1)
			}
		})
		if int(held.Load()) < batch || l.failed.Load() > 8+l.joined.Load()/50 || l.lost.Load() > 0 {
			return
		}
	}
}

// lower ends the newest games until the load holds want, their players and
// spectators with them, each door told so the router keeps no name for it.
func (l *load) lower(want int) {
	l.mu.Lock()
	var ending []*loadGame
	if want < len(l.games) {
		ending, l.games = slices.Clone(l.games[want:]), l.games[:want]
	}
	l.mu.Unlock()
	each(len(ending), 64, func(i int) {
		for _, c := range ending[i].conns {
			c.end()
		}
		ending[i].host.end()
	})
}

// hold reads the level for the hold, ending early once a connection is lost or the
// node runs short, and returns the reading with its verdict.
func (l *load) hold(ctx context.Context, before *loadReading) *loadReading {
	started := time.Now()
	l.echo.take()
	l.feed.take()
	l.clock.read(l.cfg.Unit)
	for deadline := started.Add(l.cfg.Hold); time.Now().Before(deadline) && ctx.Err() == nil; {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
		if node := readLoadNode(); l.lost.Load() > 0 || node.total > 0 && node.available < node.total/10 {
			break
		}
	}
	r := l.reading(time.Since(started))
	r.judge(l.cfg.Latency, before)
	return r
}

// reading takes what the stand-ins counted since the last one and reads the router,
// its unit and the node now.
func (l *load) reading(over time.Duration) *loadReading {
	l.mu.Lock()
	r := &loadReading{At: time.Now().UTC(), Level: l.level, Seconds: over.Seconds(), Games: len(l.games),
		Refused: l.refused, Errors: l.errors}
	l.refused, l.errors = map[string]int{}, nil
	var doors int64
	for _, g := range l.games {
		doors += g.host.lost.Load()
		r.Tickets += g.host.tickets.Load()
	}
	r.Doors, l.doors = doors-l.doors, doors
	l.mu.Unlock()
	r.Players, r.Spectators = int(l.players.Load()), int(l.spectators.Load())
	r.Joined, r.Failed, r.Lost = l.joined.Swap(0), l.failed.Swap(0), l.lost.Swap(0)
	r.Join, r.Echo, r.Feed = l.join.take(), l.echo.take(), l.feed.take()
	l.list(r)
	l.clock.fill(r, l.cfg.Unit)
	return r
}

// list reads the router's listing into r, timed as the lobby's own read is.
func (l *load) list(r *loadReading) {
	client := http.Client{Timeout: 5 * time.Second}
	started := time.Now()
	response, err := client.Get(strings.TrimSuffix(l.cfg.API, "/") + "/vif/api/sessions?limit=1")
	if err != nil {
		r.ListingError = plain(err)
		return
	}
	defer response.Body.Close()
	var listed sessionsResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&listed); err != nil || response.StatusCode != http.StatusOK {
		r.ListingError = fmt.Sprintf("status %d", response.StatusCode)
		return
	}
	r.ListingMs = float64(time.Since(started).Microseconds()) / 1000
	limits := listed.Limits
	r.Carried, r.CarriedMax, r.PlayersRoom, r.SpectatorsRoom = limits.Carried, limits.CarriedMax, limits.PlayersRoom, limits.SpectatorsRoom
	r.DoorsListed, r.DoorsMax = limits.Doors, limits.DoorsMax
}

// loadNode is the node's memory as /proc tells it; zero where it tells nothing.
type loadNode struct{ total, available int64 }

func readLoadNode() loadNode {
	var n loadNode
	for _, line := range lines("/proc/meminfo") {
		if f := strings.Fields(line); len(f) >= 2 {
			switch kb, _ := strconv.ParseInt(f[1], 10, 64); f[0] {
			case "MemTotal:":
				n.total = kb << 10
			case "MemAvailable:":
				n.available = kb << 10
			}
		}
	}
	return n
}

// loadClock holds the counters a reading takes the difference of: processor time
// the unit, the node and this process have used, and when they were read.
type loadClock struct {
	at                     time.Time
	unit, busy, whole, own float64 // seconds
}

// fields are a file's whitespace-separated words, line by line.
func fields(name string) [][]string {
	var out [][]string
	for _, line := range lines(name) {
		out = append(out, strings.Fields(line))
	}
	return out
}

// keyed is the number after key in a file of "key value" lines, 0 with none.
func keyed(name, key string) int64 {
	for _, f := range fields(name) {
		if len(f) >= 2 && f[0] == key {
			n, _ := strconv.ParseInt(f[1], 10, 64)
			return n
		}
	}
	return 0
}

func unitDir(unit string) string { return filepath.Join("/sys/fs/cgroup/system.slice", unit) }

// read takes the counters as they stand.
func (c *loadClock) read(unit string) {
	c.at = time.Now()
	if unit != "" {
		c.unit = float64(keyed(filepath.Join(unitDir(unit), "cpu.stat"), "usage_usec")) / 1e6
	}
	// "cpu  user nice system idle iowait irq softirq steal": hundredths of a second.
	c.busy, c.whole = 0, 0
	if f := fields("/proc/stat"); len(f) > 0 && len(f[0]) >= 9 && f[0][0] == "cpu" {
		for i, word := range f[0][1:9] {
			n, _ := strconv.ParseFloat(word, 64)
			if c.whole += n / 100; i != 3 && i != 4 {
				c.busy += n / 100
			}
		}
	}
	// The fourteenth and fifteenth fields past the command's closing parenthesis.
	c.own = 0
	if stat := strings.Join(lines("/proc/self/stat"), " "); stat != "" {
		if f := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:]); len(f) >= 13 {
			user, _ := strconv.ParseFloat(f[11], 64)
			system, _ := strconv.ParseFloat(f[12], 64)
			c.own = (user + system) / 100
		}
	}
}

// fill reads the unit, the node and this process into r, the processors' time as
// used since the clock was last read.
func (c *loadClock) fill(r *loadReading, unit string) {
	was := *c
	c.read(unit)
	over := c.at.Sub(was.at).Seconds()
	node := readLoadNode()
	r.Total, r.Available = node.total, node.available
	if whole := c.whole - was.whole; whole > 0 && over > 0 {
		r.Processors = int(whole/over + 0.5)
		r.IdleShare = max(0, 1-(c.busy-was.busy)/whole) // the idle count can step back
		r.ToolCores = (c.own - was.own) / over
	}
	if f := fields("/proc/loadavg"); len(f) > 0 && len(f[0]) > 0 {
		r.Load, _ = strconv.ParseFloat(f[0][0], 64)
	}
	// "TCP: inuse 5 orphan 0 tw 0 alloc 7 mem 1": mem in pages.
	for _, f := range fields("/proc/net/sockstat") {
		if len(f) >= 11 && f[0] == "TCP:" {
			r.TCPSockets, _ = strconv.ParseInt(f[2], 10, 64)
			pages, _ := strconv.ParseInt(f[10], 10, 64)
			r.TCPMemory = pages * int64(os.Getpagesize())
		}
	}
	r.Conntrack = number("/proc/sys/net/netfilter/nf_conntrack_count")
	r.Tracked = number("/proc/sys/net/netfilter/nf_conntrack_max")
	r.ToolRSS = keyed("/proc/self/status", "VmRSS:") << 10
	if unit == "" {
		return
	}
	dir := unitDir(unit)
	r.UnitMemory, r.UnitLimit = number(filepath.Join(dir, "memory.current")), number(filepath.Join(dir, "memory.max"))
	r.UnitSockets = keyed(filepath.Join(dir, "memory.stat"), "sock")
	r.UnitKills = keyed(filepath.Join(dir, "memory.events"), "oom_kill")
	if over > 0 {
		r.RouterCores = (c.unit - was.unit) / over
	}
	if procs := lines(filepath.Join(dir, "cgroup.procs")); len(procs) > 0 {
		r.RouterPID, _ = strconv.Atoi(procs[0])
		status := filepath.Join("/proc", procs[0], "status")
		r.RouterRSS, r.RouterThreads = keyed(status, "VmRSS:")<<10, int(keyed(status, "Threads:"))
	}
}

// print writes a reading as an operator reads it.
func (r *loadReading) print(w io.Writer) {
	mib := func(n int64) float64 { return float64(n) / (1 << 20) }
	fmt.Fprintf(w, "\nlevel %d: %d games, %d players, %d spectators, held %.0f s\n", r.Level, r.Games, r.Players, r.Spectators, r.Seconds)
	fmt.Fprintf(w, "  dials     %d held (%d with the router's ticket), %d broke, %d turned away; a join p50 %.1f p99 %.1f max %.1f ms\n",
		r.Joined, r.Tickets, r.Failed, refusals(r.Refused), r.Join.P50Ms, r.Join.P99Ms, r.Join.MostMs)
	fmt.Fprintf(w, "  echo      p50 %.2f p99 %.2f max %.1f ms over %d beats; %d connection(s) lost, %d door(s)\n",
		r.Echo.P50Ms, r.Echo.P99Ms, r.Echo.MostMs, r.Echo.Count, r.Lost, r.Doors)
	fmt.Fprintf(w, "  feed      p50 %.2f p99 %.2f max %.1f ms over %d records\n", r.Feed.P50Ms, r.Feed.P99Ms, r.Feed.MostMs, r.Feed.Count)
	if r.ListingError == "" {
		fmt.Fprintf(w, "  listing   %.1f ms; carried %.1f of %.0f MiB, room for %d players or %d spectators, %d of %d doors\n",
			r.ListingMs, mib(r.Carried), mib(r.CarriedMax), r.PlayersRoom, r.SpectatorsRoom, r.DoorsListed, r.DoorsMax)
	} else {
		fmt.Fprintf(w, "  listing   failed: %s\n", r.ListingError)
	}
	if r.UnitLimit > 0 || r.RouterPID > 0 {
		fmt.Fprintf(w, "  router    %.0f MiB resident, unit %.0f of %.0f MiB (%.0f MiB the kernel's sockets), %.2f processors, %d threads\n",
			mib(r.RouterRSS), mib(r.UnitMemory), mib(r.UnitLimit), mib(r.UnitSockets), r.RouterCores, r.RouterThreads)
	}
	if r.Total > 0 {
		fmt.Fprintf(w, "  node      %.0f of %.0f MiB available, processors %.0f%% idle of %d, load %.1f, %d TCP sockets holding %.0f MiB, %d of %d tracked\n",
			mib(r.Available), mib(r.Total), 100*r.IdleShare, r.Processors, r.Load, r.TCPSockets, mib(r.TCPMemory), r.Conntrack, r.Tracked)
		fmt.Fprintf(w, "  stand-ins %.0f MiB resident, %.2f processors\n", mib(r.ToolRSS), r.ToolCores)
	}
	fmt.Fprintf(w, "  verdict   %s\n", r.Verdict)
	for _, why := range r.Why {
		fmt.Fprintf(w, "            %s\n", why)
	}
	for _, e := range r.Errors {
		fmt.Fprintf(w, "            %s\n", e)
	}
}

func refusals(by map[string]int) (n int) {
	for _, count := range by {
		n += count
	}
	return n
}

// loadFrom is where in the stand-ins' range a run's first address is: a place of
// its own, so a run soon after another's is not held to the budgets the other's
// addresses spent. A test names the places.
var loadFrom = func() int64 { return rand.Int64N(standSources) }

// runLoad raises the load a level at a time until its levels are out, it is told to
// stop or, unasked, a level is not healthy. Lines read from in answer its questions.
func runLoad(ctx context.Context, cfg loadConfig, in io.Reader, out io.Writer) error {
	l := &load{cfg: cfg, dial: &standDialer{door: cfg.Door, proxy: cfg.Proxy}, refused: map[string]int{}}
	l.sources.Store(loadFrom())
	defer func() {
		fmt.Fprintln(out, "ending every stand-in...")
		l.lower(0)
	}()
	var record *os.File
	if cfg.Out != "" {
		var err error
		if record, err = os.OpenFile(cfg.Out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err != nil {
			return err
		}
		defer record.Close()
	}
	answers := make(chan string)
	go func() {
		for scan := bufio.NewScanner(in); scan.Scan(); {
			answers <- strings.ToLower(strings.TrimSpace(scan.Text()))
		}
		close(answers)
	}()
	// ask returns the answer's first letter, s where there is none to give one.
	ask := func(question string) byte {
		fmt.Fprint(out, question)
		select {
		case answer, ok := <-answers:
			if !ok {
				return 's'
			}
			return (answer + "\n")[0]
		case <-ctx.Done():
			return 's'
		}
	}
	fmt.Fprintf(out, "stand-in games at %s, %d player(s) and %d spectator(s) each, levels %v; Ctrl-C ends every stand-in\n",
		cfg.Door, cfg.Players, cfg.Spectators, cfg.Levels)
	l.clock.read(cfg.Unit)
	time.Sleep(time.Second)
	before := l.reading(time.Second)
	before.judge(cfg.Latency, nil)
	fmt.Fprintf(out, "before any stand-in:")
	before.print(out)
	if before.ListingError != "" {
		return fmt.Errorf("the router's listing does not answer at %s: %s", cfg.API, before.ListingError)
	}
	// held is the games of the last level that did not break, and holding reads the
	// load as it stands again in place of raising it.
	held, holding := 0, false
	for i := 0; i < len(cfg.Levels) && ctx.Err() == nil; {
		want := cfg.Levels[i]
		if l.level = i + 1; !holding {
			fmt.Fprintf(out, "\nraising to %d games...\n", want)
			l.raise(ctx, want)
		}
		r := l.hold(ctx, before)
		if ctx.Err() != nil {
			break
		}
		r.print(out)
		if record != nil {
			line, _ := json.Marshal(r)
			_, _ = record.Write(append(line, '\n'))
		}
		question := fmt.Sprintf("Enter raises to %d games, h holds and reads again, s stops: ", cfg.Levels[min(i+1, len(cfg.Levels)-1)])
		switch r.Verdict {
		case loadBroken:
			fmt.Fprintf(out, "\nWARNING: level %d broke; giving it back to %d games.\n", l.level, held)
			l.lower(held)
			question = fmt.Sprintf("Enter tries %d games again, h holds %d and reads again, s stops: ", want, held)
		case loadFull:
			fmt.Fprintf(out, "\nThe router takes no more: this is its own bound, not a failure.\n")
			question = "h holds what it took and reads again, s stops: "
		default:
			l.mu.Lock()
			held = len(l.games)
			l.mu.Unlock()
			if i+1 == len(cfg.Levels) {
				question = "the levels are out: h holds and reads again, s stops: "
			}
		}
		answer := byte('\n')
		if cfg.Auto {
			answer = 's'
		} else {
			answer = ask(question)
		}
		raised := r.Verdict == loadHealthy || r.Verdict == loadStrained
		switch {
		case cfg.Auto && raised:
			holding = false
			i++
		case answer == 's', answer != 'h' && (r.Verdict == loadFull || raised && i+1 == len(cfg.Levels)):
			return nil
		case answer == 'h':
			holding = true
		default:
			holding = false
			if raised {
				i++
			}
		}
	}
	return nil
}

// loadCommand is `vif-router load`: it runs until its levels are out or a signal
// ends it, and leaves no stand-in behind.
func loadCommand(args []string, stdout io.Writer) error {
	cfg, err := parseLoad(args, stdout)
	if err != nil {
		return refused{err}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runLoad(ctx, cfg, os.Stdin, stdout)
}
