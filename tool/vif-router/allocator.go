package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/probe"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

var (
	errFleetFull         = errors.New("the fleet is full")
	errSessionNotReady   = errors.New("session did not become ready")
	errRequestRefused    = errors.New("session request refused")
	errSessionUnknown    = &network.Refusal{Code: network.RefusalUnknown, Reason: "no such session"}
	errSessionUnroutable = errors.New("session has no reachable pod")
	// errSessionEnded refuses a dial to a session whose pod is going or gone, for good:
	// a guest of it stops redialing, where one out of reach is asked again.
	errSessionEnded = &network.Refusal{Code: network.RefusalEnding, Reason: "this game has ended"}
)

type allocatorConfig struct {
	Workload    workloadConfig
	JoinHost    string
	RoutePort   int
	RouteSecure bool // the front door is reached over TLS, so links read vifs://
	// DoorFingerprint is the SHA-256 of the certificate the front door serves when
	// the router ends TLS itself, for a dial to pin; empty where the edge ends it.
	DoorFingerprint string
	SessionsMax     int // sessions the fleet holds at once, counted as its quota counts them
	PlayersMax      int
	BotsMax         int
	LogLevels       []string
	WadDir          string
	// Standing are the sessions the router keeps for the lobby (standing.go).
	Standing []standingEntry

	// WebOrigin is the site's origin: publishing it turns the browser route on,
	// ws_url is built from it and its page's sign-in cookie alone is read. The
	// route answers ListedOrigins too, as it answers a dial with no sign-in; see
	// doc/auth-session-design.md §3.6.
	WebOrigin     string
	ListedOrigins []string
	Tunnels       int // doors runs may publish through the router at once; 0 publishes none, -1 what its ceiling carries
	// DoorsPerAddress bounds the doors one address holds at once; 0 leaves it to -tunnels.
	DoorsPerAddress int
	// HostTarget is where a player's own host publishes its game, a routed game, which
	// the listing names; empty refuses a host's publication (tcpRouter.tunnel).
	HostTarget string
	// RouteMax bounds a pod's session's or a relay door's connections through the front
	// door and the browser route together, a routed game's being its roster's; see holds.
	RouteMax int
	// Spectators is how many one session is shown to at once through this router,
	// 0 for none, and SpectatorsPerAddress those one address may be; see audiences.
	Spectators           int
	SpectatorsPerAddress int
	// Carry is the MiB the router's ceiling gives all it carries at most, 0 for what
	// the node's memory gives; see ceiling and resources.
	Carry int
	// ClientAddressHeader is the header the site's edge overwrites with the player's
	// address; ClientJoins and ClientCreates are that address's budgets, and
	// AccountCreates the budget of an account a sign-in names in place of them.
	ClientAddressHeader string
	ClientJoins         int
	ClientCreates       int
	AccountCreates      int

	ReadyTimeout   time.Duration
	PollInterval   time.Duration
	CleanupTimeout time.Duration
}

// joinTarget is the link a player is handed for the session or door named id: the
// front door's address under vif://, or vifs:// where TLS fronts it.
func (c allocatorConfig) joinTarget(id string) string {
	scheme := "vif://"
	if c.RouteSecure {
		scheme = "vifs://"
	}
	return scheme + net.JoinHostPort(c.JoinHost, strconv.Itoa(c.RoutePort)) + "/" + id
}

// webSocketURL is derived from the site's origin, which the route accepts, rather
// than configured beside it: a page handed a URL whose origin this router would
// refuse is a player told to dial a door that will not open.
func (c allocatorConfig) webSocketURL(id string) string {
	if c.WebOrigin == "" {
		return ""
	}
	authority := strings.TrimPrefix(strings.TrimPrefix(c.WebOrigin, "https://"), "http://")
	scheme := "wss://"
	if strings.HasPrefix(c.WebOrigin, "http://") {
		scheme = "ws://"
	}
	return scheme + authority + wsRoutePrefix + id
}

// sessionRequest is what a caller may choose about the session it is asking for.
// Every field is optional and nothing else in the workload is selectable: the
// image, the lifetime bounds, the mounts and the environment are the deployment's.
// Size is the host's screen (-size), which a scenario may or may not make its map.
type sessionRequest struct {
	Players  int    `json:"players,omitempty"`
	Bots     int    `json:"bots,omitempty"`
	LogLevel string `json:"log_level,omitempty"`
	Scenario string `json:"scenario,omitempty"`
	Size     string `json:"size,omitempty"`
	// held is an operator's alone (operatorRequest.Hold): the session waits for its
	// first guest its whole life.
	held bool
}

// fleetLimits is what the deployment will accept and what an omitted choice gets,
// so a caller offers only choices this router would allow, and names its defaults,
// rather than discovering either by refusal. Descriptions, FixedMaps, MinPlayers
// and MaxPlayers hold what each scenario's entry states, keyed by name and absent
// where it states nothing, beside Scenarios, which a caller may read alone.
type fleetLimits struct {
	PlayersMax      int               `json:"players_max"`
	PlayersDefault  int               `json:"players_default"`
	BotsMax         int               `json:"bots_max"`
	LogLevels       []string          `json:"log_levels"`
	LogLevelDefault string            `json:"log_level_default"`
	SizeDefault     string            `json:"size_default"`
	Scenarios       []string          `json:"scenarios"`
	Descriptions    map[string]string `json:"scenario_descriptions,omitempty"`
	FixedMaps       map[string]string `json:"scenario_fixed_maps,omitempty"`
	MinPlayers      map[string]int    `json:"scenario_min_players,omitempty"`
	MaxPlayers      map[string]int    `json:"scenario_max_players,omitempty"`
	// SessionsMax is the fleet's size (-sessions-max) and SessionsRoom how many more
	// sessions a create is given now, counted as one is checked (room); Doors and
	// DoorsMax the doors runs publish through the router and the most it carries, Doors
	// while it has no room for a door's first guest. SpectatorsMax is the most one
	// session is shown to at once (-spectators), 0 where none; a row names its own.
	SessionsMax   int `json:"sessions_max"`
	SessionsRoom  int `json:"sessions_room"`
	Doors         int `json:"doors"`
	DoorsMax      int `json:"doors_max"`
	SpectatorsMax int `json:"spectators_max"`
	// SpectatorsPerAddress is how many of one session's spectators one address may be,
	// and ClientJoins the joins it may make a minute, neither of which a page can count.
	SpectatorsPerAddress int `json:"spectators_per_address"`
	ClientJoins          int `json:"client_joins"`
	// Carried is what the router's ceiling has charged, in bytes, and CarriedMax its
	// bound (-carry); PlayersRoom and SpectatorsRoom how many more of each it takes
	// now, each counted alone at the browser route's charge: a page tells the
	// router's whole from a session's own limits by them.
	Carried        int64 `json:"carried"`
	CarriedMax     int64 `json:"carried_max"`
	PlayersRoom    int   `json:"players_room"`
	SpectatorsRoom int   `json:"spectators_room"`
	// HostTarget is where a player's own host publishes its game (-host-target),
	// absent where the router routes none, which a page reads as hosting not offered.
	// JoinPrefix and WSPrefix are the link to any name on the front door and on the
	// browser route, the name appended: how a name the list holds not, a private
	// routed game's, is reached by the route its own link does not name.
	HostTarget string `json:"host_target,omitempty"`
	JoinPrefix string `json:"join_prefix,omitempty"`
	WSPrefix   string `json:"ws_prefix,omitempty"`
}

type session struct {
	ID string `json:"id"`
	// Kind is kindRouted for a routed game, a player's own host reached through a
	// door, and absent for a pod.
	Kind string `json:"kind,omitempty"`
	// JoinTarget is the front door, one address for every session, carrying the
	// name the pod answers to. DoorFingerprint is the certificate the door serves
	// where the router made it (sha256:<hex>), which a dial pins as -ca does.
	JoinTarget      string `json:"join_target"`
	DoorFingerprint string `json:"door_fingerprint,omitempty"`
	// WebSocketURL is the same session reached from a browser. Absent where the
	// deployment publishes no browser route, which is what a page keyed on it reads
	// as "this fleet is for native clients".
	WebSocketURL string `json:"ws_url,omitempty"`
	// Scenario and Size are what it was created with; State.Map is the map it has.
	Scenario string `json:"scenario,omitempty"`
	Size     string `json:"size,omitempty"`
	// WatchOnly is a session its own bots fill, made to be watched: its pod seats
	// no dial, being full, and a page offers it to spectators alone. Watchable is a
	// routed game whose door carries its feed, its host there and showing it to
	// spectators; a pod's feed is spectators_max's to say.
	WatchOnly bool   `json:"watch_only,omitempty"`
	Watchable bool   `json:"watchable,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	Routable  bool   `json:"routable"`
	// Spectators is how many watch it through this router now, and SpectatorsMax the
	// most it is shown to at once: a pod's the router's, a routed game's at most its
	// host's (audiences.most).
	Spectators    int           `json:"spectators"`
	SpectatorsMax int           `json:"spectators_max"`
	State         sessionHealth `json:"state"`
}

type reconcileResult struct {
	JobsDeleted     int
	ServicesDeleted int
}

type allocator struct {
	kube   kubeAPI
	health healthProbe
	cfg    allocatorConfig
	newID  func() (string, error)

	createMu sync.Mutex
}

type createdObjects struct {
	id      string
	job     job
	service service
}

func newAllocator(kube kubeAPI, health healthProbe, cfg allocatorConfig) *allocator {
	return &allocator{kube: kube, health: health, cfg: cfg, newID: randomSessionID}
}

func (a *allocator) limits() fleetLimits {
	w := a.cfg.Workload
	out := fleetLimits{PlayersMax: a.cfg.PlayersMax, PlayersDefault: w.Players, BotsMax: a.cfg.BotsMax,
		LogLevels: a.cfg.LogLevels, LogLevelDefault: w.LogLevel, SizeDefault: w.Size,
		SessionsMax: a.cfg.SessionsMax, SpectatorsMax: a.cfg.Spectators,
		SpectatorsPerAddress: cmp.Or(a.cfg.SpectatorsPerAddress, a.cfg.Spectators),
		ClientJoins:          a.cfg.ClientJoins, HostTarget: a.cfg.HostTarget,
		JoinPrefix: a.cfg.joinTarget(""), WSPrefix: a.cfg.webSocketURL("")}
	var dirs map[string]string
	out.Scenarios, dirs = a.scenarios()
	a.describe(&out, dirs)
	return out
}

// scenarios is what the node's volume holds, by name with each one's directory,
// read per request: the tree is replaced by rename while this runs. A name is the
// first directory of it the game's walk reaches, as a session's -s finds it. The
// default is always offered, so an unreadable volume still yields a session, and a
// name there but broken is the init container's to refuse.
func (a *allocator) scenarios() ([]string, map[string]string) {
	out, dirs := []string{a.cfg.Workload.Scenario}, map[string]string{}
	paths.WalkScenarios(a.cfg.WadDir, func(rel, dir string) bool {
		name := path.Base(rel)
		if _, seen := dirs[name]; !seen && scenarioPattern.MatchString(name) {
			dirs[name] = dir
			if name != a.cfg.Workload.Scenario {
				out = append(out, name)
			}
		}
		return true
	})
	return out, dirs
}

// describeScan bounds what is read of an entry file for its description, player
// range and [map] fixed. The first two are top-level, which TOML places ahead of the
// first table; any one past this leaves the scenario offered but undescribed by it.
const describeScan = 4 << 10

// describe fills each of limits' scenarios' description, player range and [map]
// fixed from its entry file in dirs, per request for the reason the names are.
// Fighter, where the volume does not hold it, is the game's embedded fallback, so it
// is described by that one. An unreadable or malformed entry is left undescribed:
// describing is not this service's check to fail.
func (a *allocator) describe(limits *fleetLimits, dirs map[string]string) {
	limits.Descriptions, limits.FixedMaps = map[string]string{}, map[string]string{}
	limits.MinPlayers, limits.MaxPlayers = map[string]int{}, map[string]int{}
	players := map[string]map[string]int{"min_players": limits.MinPlayers, "max_players": limits.MaxPlayers}
	for _, name := range limits.Scenarios {
		head, err := []byte(nil), error(fs.ErrNotExist)
		if dir, ok := dirs[name]; ok {
			head, err = readHead(filepath.Join(dir, paths.ScenarioFile), describeScan)
		}
		if errors.Is(err, fs.ErrNotExist) && name == paths.FighterScenarioName {
			head, err = fs.ReadFile(asset.FighterScenario, asset.FighterScenarioEntry)
		}
		if err != nil {
			continue
		}
		doc := preamble(head)
		text, _ := doc["description"].(string)
		if text = strings.TrimSpace(text); text != "" {
			limits.Descriptions[name] = text
		}
		for key, into := range players {
			if n, ok := doc[key].(int64); ok && n >= 0 && n <= parameter.MaxPlayers {
				into[name] = int(n)
			}
		}
		if size := fixedMap(head); size != "" {
			limits.FixedMaps[name] = size
		}
	}
	limits.Descriptions, limits.FixedMaps = orNil(limits.Descriptions), orNil(limits.FixedMaps)
	limits.MinPlayers, limits.MaxPlayers = orNil(limits.MinPlayers), orNil(limits.MaxPlayers)
}

// orNil is an empty map as none, so its key is omitted.
func orNil[V any](m map[string]V) map[string]V {
	if len(m) == 0 {
		return nil
	}
	return m
}

// readHead returns at most limit bytes of a file, cut back to its last whole line
// when the file runs past them.
func readHead(name string, limit int) ([]byte, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	head, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(head) > limit {
		head = head[:bytes.LastIndexByte(head[:limit], '\n')+1]
	}
	return head, nil
}

// preamble parses only what precedes the first table header, the one place a
// top-level key can be, so a cut read never hands the parser half a table.
func preamble(data []byte) map[string]any {
	end := len(data)
	for offset := 0; offset < len(data); {
		line := data[offset:]
		if next := bytes.IndexByte(line, '\n'); next >= 0 {
			line = line[:next+1]
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 && trimmed[0] == '[' {
			end = offset
			break
		}
		offset += len(line)
	}
	doc, err := toml.NewParser(data[:end]).Parse()
	if err != nil {
		return nil
	}
	return doc
}

// fixedMap reads [map] fixed, the size a scenario says its map holds throughout,
// from the [map] table alone, so a cut read never hands the parser half of another.
// The game's loader has validated it; anything but "WxH" reads as none.
func fixedMap(data []byte) string {
	var table []byte
	in := false
	for _, line := range bytes.SplitAfter(data, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			if in {
				break
			}
			in = string(trimmed) == "[map]"
			continue
		}
		if in {
			table = append(table, line...)
		}
	}
	doc, err := toml.NewParser(table).Parse()
	if err != nil {
		return ""
	}
	size, _ := doc["fixed"].(string)
	if !sizePattern.MatchString(size) {
		return ""
	}
	return size
}

// botsRefused names the bot count that fits, or what leaves none: the fleet, the
// scenario's one seat or the one the asker keeps.
func (a *allocator) botsRefused(most int, workload workloadConfig, scenarioMax int) error {
	switch {
	case most > 0:
		return fmt.Errorf("%w: bots must be between 0 and %d for %d players",
			errRequestRefused, most, workload.Players)
	case a.cfg.BotsMax == 0:
		return fmt.Errorf("%w: this fleet seats no bot", errRequestRefused)
	case scenarioMax == 1:
		return fmt.Errorf("%w: scenario %s seats one player, so no bot joins it",
			errRequestRefused, workload.Scenario)
	}
	return fmt.Errorf("%w: a session of one player keeps its seat for the person who asked",
		errRequestRefused)
}

// resolve folds a caller's choices into this deployment's workload. An omitted
// choice keeps the default, moved into the scenario's player range; one outside what
// the operator opened or the scenario plays is refused rather than clamped, because
// a session quietly given a different roster than the one it asked for is worse than
// a request the caller can correct. limits are the ones a list named the caller.
func (a *allocator) resolve(req sessionRequest, limits fleetLimits) (workloadConfig, error) {
	workload := a.cfg.Workload
	if req.Scenario != "" {
		if !slices.Contains(limits.Scenarios, req.Scenario) {
			return workloadConfig{}, fmt.Errorf("%w: scenario must be one of %s",
				errRequestRefused, strings.Join(limits.Scenarios, ", "))
		}
		workload.Scenario = req.Scenario
	}
	low, high := 1, a.cfg.PlayersMax
	if n, ok := limits.MinPlayers[workload.Scenario]; ok {
		low = max(low, n)
	}
	if n, ok := limits.MaxPlayers[workload.Scenario]; ok {
		high = min(high, n)
	}
	switch {
	case low > high:
		return workloadConfig{}, fmt.Errorf("%w: scenario %s needs %d players and this fleet opens %d",
			errRequestRefused, workload.Scenario, low, high)
	case req.Players == 0:
		workload.Players = min(max(workload.Players, low), high)
	case req.Players < low || req.Players > high:
		return workloadConfig{}, fmt.Errorf("%w: players must be between %d and %d for %s",
			errRequestRefused, low, high, workload.Scenario)
	default:
		workload.Players = req.Players
	}
	// Bots are roster guests, and a new session, which nobody is away from yet, is
	// ready only while a seat is free, so they leave one for the person who asked.
	if most := min(a.cfg.BotsMax, workload.Players-1); req.Bots < 0 || req.Bots > most {
		return workloadConfig{}, a.botsRefused(most, workload, limits.MaxPlayers[workload.Scenario])
	}
	workload.Bots = req.Bots
	if req.held {
		workload.FirstJoin = cmp.Or(workload.Lifetime, time.Hour).String()
	}
	if req.LogLevel != "" {
		if !slices.Contains(a.cfg.LogLevels, req.LogLevel) {
			return workloadConfig{}, fmt.Errorf("%w: log_level must be one of %s",
				errRequestRefused, strings.Join(a.cfg.LogLevels, ", "))
		}
		workload.LogLevel = req.LogLevel
	}
	if req.Size != "" {
		if err := checkSize(req.Size); err != nil {
			return workloadConfig{}, fmt.Errorf("%w: %w", errRequestRefused, err)
		}
		workload.Size = req.Size
	}
	// A bot is a world of its own, sized as its session's map: the scenario's own,
	// else the screen asked for, else the bots' 120x40.
	size := cmp.Or(limits.FixedMaps[workload.Scenario], workload.Size)
	if m := sizePattern.FindStringSubmatch(size); workload.Bots > 0 && m != nil {
		w, _ := strconv.Atoi(m[1])
		h, _ := strconv.Atoi(m[2])
		if w*h > botMapCells {
			return workloadConfig{}, fmt.Errorf("%w: bots must be 0 for a map of %s; a session seats its own on %d cells at most",
				errRequestRefused, size, botMapCells)
		}
	}
	return workload, nil
}

func (a *allocator) createSession(ctx context.Context, req sessionRequest, limits fleetLimits) (session, error) {
	workload, err := a.resolve(req, limits)
	if err != nil {
		return session{}, err
	}
	created, err := a.createTransaction(ctx, workload)
	if err != nil {
		return session{}, err
	}

	waitCtx, cancel := context.WithTimeout(ctx, a.cfg.ReadyTimeout)
	defer cancel()
	state, err := a.waitForReady(waitCtx, created.id, created.service.Metadata.Name)
	if err != nil {
		cleanupErr := a.cleanup(created)
		if errors.Is(err, context.Canceled) {
			return session{}, errors.Join(err, cleanupErr)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return session{}, errors.Join(
				fmt.Errorf("%w after %s", errSessionNotReady, a.cfg.ReadyTimeout),
				cleanupErr,
			)
		}
		return session{}, errors.Join(fmt.Errorf("%w: %w", errSessionNotReady, err), cleanupErr)
	}

	return a.sessionRecord(created.id, created.job.Metadata, true, state), nil
}

func (a *allocator) createTransaction(ctx context.Context, workload workloadConfig) (createdObjects, error) {
	a.createMu.Lock()
	defer a.createMu.Unlock()
	if left, err := a.room(ctx, workload); err != nil || left == 0 {
		return createdObjects{}, cmp.Or(err, errFleetFull)
	}
	var err error
	for range 5 {
		var id string
		if id, err = a.newID(); err != nil {
			return createdObjects{}, fmt.Errorf("generate session ID: %w", err)
		}
		var created createdObjects
		if created, err = a.createObjects(ctx, id, workload); !isAPIStatus(err, http.StatusConflict) {
			return created, err
		}
	}
	return createdObjects{}, fmt.Errorf("create Job after ID collisions: %w", err)
}

// room is how many more sessions of workload's envelope the fleet takes now: its size
// less every Job the quota counts, an ended session's until the router removes it
// (keepPass), and no more than any quota has room for, so the router refuses where the
// API server would. A create holds createMu across it and what it makes.
func (a *allocator) room(ctx context.Context, workload workloadConfig) (int, error) {
	jobs, err := a.kube.listJobs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list Jobs: %w", err)
	}
	quotas, err := a.kube.listQuotas(ctx)
	if err != nil {
		return 0, fmt.Errorf("list ResourceQuotas: %w", err)
	}
	return max(min(a.cfg.SessionsMax-fleetSize(jobs), quotaRoom(quotas, workload.envelope())), 0), nil
}

// sessionsRoom is the room a create of the deployment's default is checked against.
func (a *allocator) sessionsRoom(ctx context.Context) (int, error) {
	return a.room(ctx, a.cfg.Workload)
}

// createObjects makes the Job named for id and the Service it owns. A conflict is
// returned as it came, having made nothing; any other failure is cleaned up.
func (a *allocator) createObjects(ctx context.Context, id string, workload workloadConfig) (createdObjects, error) {
	createdJob, err := a.kube.createJob(ctx, buildJob(id, workload))
	switch {
	case isAPIStatus(err, http.StatusConflict):
		return createdObjects{}, err
	case err != nil:
		// The API may have accepted the request even when the response was
		// lost. Deleting the deterministic name is harmless on a true miss.
		possiblyCreated := createdObjects{job: job{Metadata: objectMeta{Name: sessionPrefix + id}}}
		return createdObjects{}, errors.Join(fmt.Errorf("create Job: %w", err), a.cleanup(possiblyCreated))
	case createdJob.Metadata.UID == "":
		cleanupErr := a.cleanup(createdObjects{job: createdJob})
		return createdObjects{}, errors.Join(fmt.Errorf("Kubernetes returned a Job without a UID"), cleanupErr)
	}

	created := createdObjects{id: id, job: createdJob}
	createdService, err := a.kube.createService(ctx, buildService(id, createdJob.Metadata.UID, workload))
	if err != nil {
		// As with Job creation, clean the known name in case only the API
		// response was lost. The owned Service is deleted before its Job.
		created.service.Metadata.Name = sessionPrefix + id
		return createdObjects{}, errors.Join(fmt.Errorf("create Service: %w", err), a.cleanup(created))
	}
	created.service = createdService
	return created, nil
}

// quotaRoom is how many more sessions of this envelope the namespace's quotas take
// beside what the API server counts used: each a Job, its Service and its pod, and the
// envelope's requests and limits. Past it the API server would refuse the Job, or take
// it and make no pod, which a create would wait out to its timeout.
func quotaRoom(quotas []resourceQuota, e envelope) int {
	const one, mi = 1000, 1000 << 20 // a count and a MiB, in thousandths
	needs := map[string]int64{
		"count/jobs.batch": one, "count/services": one, "count/pods": one,
		"requests.cpu": int64(e.cpuRequest), "limits.cpu": int64(e.cpuLimit),
		"requests.memory": int64(e.memoryRequest) * mi, "limits.memory": int64(e.memoryLimit) * mi,
	}
	room := math.MaxInt
	for _, q := range quotas {
		for name, need := range needs {
			hard, bounded := quantity(q.Status.Hard[name])
			if used, _ := quantity(q.Status.Used[name]); bounded && need > 0 {
				room = min(room, int(max(hard-used, 0)/need))
			}
		}
	}
	return room
}

// quantity reads a Kubernetes quantity in thousandths of its unit: a number, then
// m, a decimal suffix (k, M, G, T) or a binary one (Ki, Mi, Gi, Ti).
func quantity(s string) (int64, bool) {
	digits := strings.LastIndexAny(s, "0123456789.") + 1
	scale, known := map[string]float64{"": 1e3, "m": 1, "k": 1e6, "M": 1e9, "G": 1e12, "T": 1e15,
		"Ki": 1e3 * (1 << 10), "Mi": 1e3 * (1 << 20), "Gi": 1e3 * (1 << 30), "Ti": 1e3 * (1 << 40)}[s[digits:]]
	n, err := strconv.ParseFloat(s[:digits], 64)
	if err != nil || !known || n < 0 {
		return 0, false
	}
	return int64(math.Round(n * scale)), true
}

// fleetSize counts the Jobs as the quota does, an ended session's included until the
// router removes it, so the router refuses where the API server would.
func fleetSize(jobs []job) int {
	n := 0
	for _, item := range jobs {
		if isManaged(item.Metadata.Labels) {
			n++
		}
	}
	return n
}

func (a *allocator) waitForReady(ctx context.Context, id, serviceName string) (sessionHealth, error) {
	selector := labelSession + "=" + id
	serviceSelector := "kubernetes.io/service-name=" + serviceName
	ticker := time.NewTicker(a.cfg.PollInterval)
	defer ticker.Stop()

	var lastErr error
	for {
		pods, err := a.kube.listPods(ctx, selector)
		if err != nil {
			lastErr = fmt.Errorf("list Pods: %w", err)
		} else {
			slices, sliceErr := a.kube.listEndpointSlices(ctx, serviceSelector)
			if sliceErr != nil {
				lastErr = fmt.Errorf("list EndpointSlices: %w", sliceErr)
			} else {
				addresses := readyAddresses(slices)
				for _, item := range pods {
					if item.Status.Phase == "Failed" || item.Status.Phase == "Succeeded" {
						return sessionHealth{}, fmt.Errorf("pod entered terminal phase %s", item.Status.Phase)
					}
					if !podReady(item) || !addresses[item.Status.PodIP] {
						continue
					}
					state, probeErr := a.health.probe(ctx, item.Status.PodIP)
					if probeErr != nil {
						lastErr = fmt.Errorf("read pod health: %w", probeErr)
						continue
					}
					if state.Live && state.Ready {
						return state, nil
					}
					lastErr = fmt.Errorf("pod health is live=%t ready=%t phase=%s", state.Live, state.Ready, state.Phase)
				}
			}
		}

		select {
		case <-ctx.Done():
			if lastErr != nil {
				return sessionHealth{}, fmt.Errorf("%v: %w", lastErr, ctx.Err())
			}
			return sessionHealth{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (a *allocator) listSessions(ctx context.Context) ([]session, error) {
	jobs, err := a.kube.listJobs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list Jobs: %w", err)
	}
	services, err := a.kube.listServices(ctx)
	if err != nil {
		return nil, fmt.Errorf("list Services: %w", err)
	}
	pods, err := a.kube.listPods(ctx, labelPartOf+"="+partOfName)
	if err != nil {
		return nil, fmt.Errorf("list Pods: %w", err)
	}
	slices, err := a.kube.listEndpointSlices(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("list EndpointSlices: %w", err)
	}

	servicesByName := make(map[string]service, len(services))
	for _, item := range services {
		if isManaged(item.Metadata.Labels) {
			servicesByName[item.Metadata.Name] = item
		}
	}
	podsByID := make(map[string][]pod)
	for _, item := range pods {
		if !isManaged(item.Metadata.Labels) {
			continue
		}
		id := item.Metadata.Labels[labelSession]
		if id != "" {
			podsByID[id] = append(podsByID[id], item)
		}
	}
	addressesByService := readyAddressesByService(slices)

	type candidate struct {
		id          string
		serviceName string
		job         job
		pods        []pod
	}
	var candidates []candidate
	for _, item := range jobs {
		if !isManaged(item.Metadata.Labels) {
			continue
		}
		id, ok := sessionID(item.Metadata)
		if !ok || ended(item, podsByID[id]) {
			continue
		}
		// A Job deleted in the foreground stays while its pod drains, and is listed so
		// until that pod is gone; its Service, a dependent too, goes first.
		if item.Metadata.DeletionTimestamp != nil {
			if !draining(podsByID[id]) {
				continue
			}
		} else if service, ok := servicesByName[item.Metadata.Name]; !ok || !a.validService(service, item) {
			continue
		}
		candidates = append(candidates, candidate{
			id:          id,
			serviceName: item.Metadata.Name,
			job:         item,
			pods:        podsByID[id],
		})
	}

	result := make([]session, len(candidates))
	var wg sync.WaitGroup
	for i, item := range candidates {
		i, item := i, item
		wg.Add(1)
		go func() {
			defer wg.Done()
			state := sessionHealth{Phase: "starting", Reason: "health unavailable"}
			routable := false
			addresses := addressesByService[item.serviceName]
			for _, candidatePod := range item.pods {
				leaving := podLeaving(candidatePod)
				if !podReady(candidatePod) && leaving.IsZero() {
					if candidatePod.Status.Phase != "" {
						state.Phase = strings.ToLower(candidatePod.Status.Phase)
					}
					continue
				}
				routable = leaving.IsZero() && addresses[candidatePod.Status.PodIP]
				probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				observed, probeErr := a.health.probe(probeCtx, candidatePod.Status.PodIP)
				cancel()
				now := time.Now()
				if probeErr == nil {
					state = observed
					state.ExpiresIn = expiresIn(observed.ExpiresIn, item.job, now)
				} else {
					state.Reason = link.PlainLine("health unavailable: "+probeErr.Error(), link.PlainLineMax)
				}
				// A pod being deleted takes nobody new and drains until it exits, by the
				// deadline its deletion set at the latest, whatever it said last.
				if !leaving.IsZero() {
					state.Ready, state.ExpiresIn = false, sooner(state.ExpiresIn, leaving.Sub(now))
					if state.Phase != lifecycle.PhaseExpired.String() {
						state.Phase = lifecycle.PhaseDraining.String()
					}
				}
				if probeErr == nil || !leaving.IsZero() {
					break
				}
			}
			result[i] = a.sessionRecord(item.id, item.job.Metadata, routable, state)
		}()
	}
	wg.Wait()
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt == result[j].CreatedAt {
			return result[i].ID < result[j].ID
		}
		return result[i].CreatedAt < result[j].CreatedAt
	})
	return result, nil
}

// routeSession resolves one session identifier, a routing key looked up in
// Kubernetes state so that no caller ever names an upstream, to its one ready pod.
// kind is what the dial is for: one that only watches takes no place, so a session
// with none free is still its to reach, and a standing one with no pod to reach yet
// is being made anew under its name (errFeedOver).
func (a *allocator) routeSession(ctx context.Context, id string, kind network.AdmissionKind) (string, error) {
	absent := func(err error) error {
		if kind == network.AdmitWatch && a.standing(id) {
			return errFeedOver
		}
		return err
	}
	pods, err := a.kube.listPods(ctx, labelSession+"="+id)
	if err != nil {
		return "", fmt.Errorf("list Pods: %w", err)
	}
	slices, err := a.kube.listEndpointSlices(ctx, "kubernetes.io/service-name="+sessionPrefix+id)
	if err != nil {
		return "", fmt.Errorf("list EndpointSlices: %w", err)
	}
	addresses := readyAddresses(slices)
	var skipped []string
	for _, item := range pods {
		managed, ready, routed := isManaged(item.Metadata.Labels), podReady(item), addresses[item.Status.PodIP]
		if !managed || !ready || !routed {
			skipped = append(skipped, fmt.Sprintf("%s %s managed=%t ready=%t endpoint=%t",
				item.Metadata.Name, item.Status.Phase, managed, ready, routed))
			continue
		}
		state, err := a.health.probe(ctx, item.Status.PodIP)
		if err != nil {
			return "", absent(fmt.Errorf("read pod health: %w", err))
		}
		if !state.Live {
			return "", absent(fmt.Errorf("%w: %s is not live: %s", errSessionUnroutable, item.Metadata.Name, state.Reason))
		}
		// The same answer the create path waits for. A session at capacity or
		// draining refuses the dial itself; refusing here costs it nothing and
		// tells the caller which of the two it is.
		if !state.Ready && kind != network.AdmitWatch {
			return "", sessionRefusing(state)
		}
		// A lobby holds players alone, and its pod would say so to each dial.
		if kind == network.AdmitWatch && state.Tick == 0 && state.Clock == probe.ClockStopped {
			return "", absent(network.ErrUnstarted)
		}
		return item.Status.PodIP, nil
	}
	if len(pods) == 0 {
		return "", absent(errSessionUnknown)
	}
	switch over, err := a.sessionOver(ctx, id, pods); {
	case err != nil:
		return "", err
	case over:
		return "", absent(errSessionEnded)
	}
	return "", absent(fmt.Errorf("%w: %s", errSessionUnroutable, strings.Join(skipped, "; ")))
}

// sessionOver reports a session no dial reaches again: every pod of it is being
// deleted or has exited, or its Job is finished, being deleted or gone. A Job makes
// one pod and no second, so only a pod still starting is worth another dial.
func (a *allocator) sessionOver(ctx context.Context, id string, pods []pod) (bool, error) {
	if !slices.ContainsFunc(pods, func(p pod) bool { return isManaged(p.Metadata.Labels) && !podGone(p) }) {
		return true, nil
	}
	jobs, err := a.kube.listJobs(ctx)
	if err != nil {
		return false, fmt.Errorf("list Jobs: %w", err)
	}
	for _, item := range jobs {
		if item.Metadata.Name == sessionPrefix+id {
			return item.Metadata.DeletionTimestamp != nil || jobFinished(item), nil
		}
	}
	return true, nil
}

// standing reports whether id names one of the sessions the router keeps.
func (a *allocator) standing(id string) bool {
	return slices.ContainsFunc(a.cfg.Standing, func(e standingEntry) bool { return e.ID == id })
}

// sessionRefusing is a live pod's refusal, of the kind its state names, as the pod
// would say it: a session draining or expired is ending, one with a seat free is
// closing its lobby on its roster, which a dial retries in a moment, and any other
// is full.
func sessionRefusing(state sessionHealth) error {
	code := network.RefusalFull
	switch {
	case state.Phase == lifecycle.PhaseDraining.String() || state.Phase == lifecycle.PhaseExpired.String():
		code = network.RefusalEnding
	case state.Guests < state.Capacity:
		code = network.RefusalStarting
	}
	return &network.Refusal{Code: code, Reason: "session is not accepting players: " + state.Phase}
}

func (a *allocator) reconcile(ctx context.Context) (reconcileResult, error) {
	jobs, err := a.kube.listJobs(ctx)
	if err != nil {
		return reconcileResult{}, fmt.Errorf("list Jobs: %w", err)
	}
	services, err := a.kube.listServices(ctx)
	if err != nil {
		return reconcileResult{}, fmt.Errorf("list Services: %w", err)
	}

	jobsByName := make(map[string]job)
	servicesByName := make(map[string]service)
	for _, item := range jobs {
		if isManaged(item.Metadata.Labels) {
			jobsByName[item.Metadata.Name] = item
		}
	}
	for _, item := range services {
		if isManaged(item.Metadata.Labels) {
			servicesByName[item.Metadata.Name] = item
		}
	}

	var result reconcileResult
	var joined error
	for name, item := range jobsByName {
		if jobFinished(item) || item.Metadata.DeletionTimestamp != nil {
			continue
		}
		service, ok := servicesByName[name]
		if ok && a.validService(service, item) {
			continue
		}
		if ok {
			if err := a.kube.deleteService(ctx, name); err != nil {
				joined = errors.Join(joined, fmt.Errorf("delete invalid Service %s: %w", name, err))
			} else {
				result.ServicesDeleted++
			}
			delete(servicesByName, name)
		}
		if err := a.kube.deleteJob(ctx, name); err != nil {
			joined = errors.Join(joined, fmt.Errorf("delete partial Job %s: %w", name, err))
		} else {
			result.JobsDeleted++
		}
	}
	for name, item := range servicesByName {
		owner, ok := jobsByName[name]
		if ok && a.validService(item, owner) {
			continue
		}
		if err := a.kube.deleteService(ctx, name); err != nil {
			joined = errors.Join(joined, fmt.Errorf("delete orphan Service %s: %w", name, err))
		} else {
			result.ServicesDeleted++
		}
	}
	return result, joined
}

func (a *allocator) ready(ctx context.Context) error {
	_, err := a.kube.listServices(ctx)
	return err
}

func (a *allocator) validService(item service, owner job) bool {
	if item.Metadata.DeletionTimestamp != nil || item.Metadata.Namespace != a.cfg.Workload.Namespace {
		return false
	}
	jobID, jobOK := sessionID(owner.Metadata)
	serviceID, serviceOK := sessionID(item.Metadata)
	if !jobOK || !serviceOK || jobID != serviceID || !ownedByJob(item.Metadata, owner) {
		return false
	}
	if item.Spec.Type != "ClusterIP" || item.Spec.Selector[labelSession] != jobID || len(item.Spec.Ports) != 1 {
		return false
	}
	servicePort := item.Spec.Ports[0]
	return servicePort.Name == "game" && servicePort.Port == 7777 &&
		servicePort.TargetPort == "game" && servicePort.Protocol == "TCP"
}

func (a *allocator) cleanup(created createdObjects) error {
	ctx, cancel := context.WithTimeout(context.Background(), a.cfg.CleanupTimeout)
	defer cancel()
	var joined error
	if created.service.Metadata.Name != "" {
		if err := a.kube.deleteService(ctx, created.service.Metadata.Name); err != nil {
			joined = errors.Join(joined, fmt.Errorf("clean up Service: %w", err))
		}
	}
	if created.job.Metadata.Name != "" {
		if err := a.kube.deleteJob(ctx, created.job.Metadata.Name); err != nil {
			joined = errors.Join(joined, fmt.Errorf("clean up Job: %w", err))
		}
	}
	return joined
}

func (a *allocator) sessionRecord(id string, job objectMeta, routable bool, state sessionHealth) session {
	return session{
		ID:              id,
		JoinTarget:      a.cfg.joinTarget(id),
		DoorFingerprint: a.cfg.DoorFingerprint,
		WebSocketURL:    a.cfg.webSocketURL(id),
		Scenario:        job.Annotations[annotationScenario],
		Size:            job.Annotations[annotationSize],
		WatchOnly:       job.Labels[labelWatchOnly] == "true",
		CreatedAt:       job.CreationTimestamp,
		Routable:        routable,
		SpectatorsMax:   a.cfg.Spectators,
		State:           state,
	}
}

// expiresIn is the sooner of the game's countdown and the Job's wall-clock deadline:
// an occupied game reports none, and activeDeadlineSeconds still ends it.
func expiresIn(reported string, item job, now time.Time) string {
	start, err := time.Parse(time.RFC3339, item.Status.StartTime)
	if err != nil || item.Spec.ActiveDeadlineSeconds <= 0 {
		return reported
	}
	return sooner(reported, start.Add(time.Duration(item.Spec.ActiveDeadlineSeconds)*time.Second).Sub(now))
}

// sooner is the sooner of a reported countdown and left, as a duration a page reads.
func sooner(reported string, left time.Duration) string {
	left = max(left, 0)
	if game, err := time.ParseDuration(reported); err == nil && game <= left {
		return reported
	}
	return left.Round(time.Second).String()
}

func randomSessionID() (string, error) {
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}
