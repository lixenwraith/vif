package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/journal"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// playBot runs one shipped graph solo for n ticks on a fresh headless instance,
// journaling into capture when one is given, and returns the instance, still open.
// The graph is read from what ships rather than resolved, so no installed copy
// stands in for it.
func playBot(t *testing.T, name string, seed uint64, n int, capture *journal.Capture) (*App, bot.Stats) {
	t.Helper()
	data, ok := shippedGraphs(t)[name]
	if !ok {
		t.Fatalf("no shipped graph %s", name)
	}
	graph, err := bot.ParseGraph(name, data)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Seed: seed, Width: 120, Height: 40, Resources: resource.Options{Embedded: true}}
	if capture != nil {
		cfg.Journal, cfg.JournalSink = true, capture
	}
	a, err := NewHeadless(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	// A graph that learns acts on what a learner hands it: its last network's here,
	// kept nowhere
	if networks := graph.Networks(); graph.Settings.Learn {
		l, err := bot.NewLearner(graph, networks[len(networks)-1], a.Seed(), 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		bot.Learn(func() bool { return true }, []*bot.Learner{l}, d)
	}
	for range n {
		if more, err := d.Step(); !more || err != nil {
			t.Fatalf("%s: more %v, err %v", name, more, err)
		}
	}
	return a, d.Stats()
}

// TestAMapCellPointerReachesOnlyWhatTheViewportShows: a bot's pointer names map
// cells, and like a mouse it moves the cursor onto a cell the viewport shows and
// onto no other.
func TestAMapCellPointerReachesOnlyWhatTheViewportShows(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, fixtureSeed, 100, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	if !a.SetupMap(400, 120, true, false) {
		t.Fatal("a solo run refused a map larger than its viewport")
	}
	tickUntilCursor(t, a)

	var shownX, shownY, hiddenX, hiddenY int
	a.World().RunSafe(func() {
		cfg := a.World().Resources.Config
		pos, _ := a.World().LocalCursor()
		shownX, shownY = pos.X+1, pos.Y
		hiddenX, hiddenY = cfg.CameraX+cfg.ViewportWidth+5, pos.Y
		if _, _, ok := cfg.MapToViewport(shownX, shownY); !ok {
			t.Fatalf("the cell beside the cursor, %d,%d, is off screen", shownX, shownY)
		}
		if _, _, ok := cfg.MapToViewport(hiddenX, hiddenY); ok || hiddenX >= cfg.MapWidth {
			t.Fatalf("%d,%d is not a map cell off screen", hiddenX, hiddenY)
		}
	})
	point := func(x, y int) (atX, atY int) {
		a.handleIntent(&input.Intent{Type: input.IntentMouseMove, X: x, Y: y, MapCell: true})
		a.World().RunSafe(func() {
			pos, _ := a.World().LocalCursor()
			atX, atY = pos.X, pos.Y
		})
		return atX, atY
	}

	if x, y := point(hiddenX, hiddenY); x == hiddenX && y == hiddenY {
		t.Fatalf("the pointer reached %d,%d, which the viewport does not show", x, y)
	}
	if x, y := point(shownX, shownY); x != shownX || y != shownY {
		t.Fatalf("the pointer named %d,%d and the cursor is on %d,%d", shownX, shownY, x, y)
	}
}

// TestASoloBotRunIsAPureFunctionOfItsSeed: a graph draws from its own stream and reads
// a deterministic world, so one seed journals one run, for every shipped graph, none
// of which queues more than its rate releases.
func TestASoloBotRunIsAPureFunctionOfItsSeed(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(shippedGraphs(t))) {
		var runs [2][]event.JournalRecord
		for i := range runs {
			capture := journal.NewCapture()
			a, st := playBot(t, name, fixtureSeed, 600, capture)
			a.Close()
			if runs[i] = capture.Records(); st.Dropped != 0 {
				t.Fatalf("%s dropped %d intents", name, st.Dropped)
			}
		}
		played := slices.ContainsFunc(runs[0], func(r event.JournalRecord) bool { return r.Origin == event.OriginInput })
		if !played {
			t.Fatalf("%s journaled no input, so its equality proves nothing", name)
		}
		if !reflect.DeepEqual(runs[0], runs[1]) {
			t.Fatalf("%s: one seed journaled %d and %d records that differ", name, len(runs[0]), len(runs[1]))
		}
	}
}

// shippedGraphs is every bot graph that ships, by name: the embedded ones and those
// a scenario carries for its map, the embedded one and each of the checkout's wad.
func shippedGraphs(t *testing.T) map[string][]byte {
	t.Helper()
	graphs, err := shipped()
	if err != nil || len(graphs) == 0 {
		t.Fatalf("no shipped graphs: %v", err)
	}
	return graphs
}

var shipped = sync.OnceValues(func() (map[string][]byte, error) {
	graphs := map[string][]byte{}
	files, err := fs.Glob(asset.DefaultBots, "*.toml")
	for _, file := range files {
		if graphs[strings.TrimSuffix(file, ".toml")], err = fs.ReadFile(asset.DefaultBots, file); err != nil {
			return nil, err
		}
	}
	for _, scenario := range resource.Scenarios(resource.Options{Dir: soakRoot}) {
		sc, err := resource.LoadScenario(resource.Options{Dir: soakRoot, Scenario: scenario})
		if err != nil {
			return nil, err
		}
		for _, name := range sc.Bots() {
			graphs[name], _ = sc.Bot(name)
		}
	}
	return graphs, err
})

// TestASeatNamingNoGraphPlaysItsScenariosOwnBot: a seat given no graph plays the
// first bot its run's scenario carries, and default in a scenario that carries
// none. One held over from the run this one replaces, whose graph this scenario
// does not carry, plays the scenario's own, where a bot named at the start and
// not found fails it.
func TestASeatNamingNoGraphPlaysItsScenariosOwnBot(t *testing.T) {
	// Not parallel: paced runs against wall-clock deadlines.
	root := t.TempDir()
	writeScenario(t, root, "bare", "A scenario that carries no bot.")
	dir := writeScenario(t, root, "flight", "A scenario with a bot of its own.")
	body, err := os.ReadFile(filepath.Join(dir, "scenario.toml"))
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "scenario.toml"), append([]byte("bots = [\"bot/pilot.toml\"]\n"), body...), 0o600)
	}
	if err == nil {
		err = os.Mkdir(filepath.Join(dir, "bot"), 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "bot", "pilot.toml"), []byte("[regions.play]\ninitial = \"A\"\n[states.A]\n"), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	config := func(scenario string, bots ...string) runConfig {
		return runConfig{Config: Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Mode: ModeHeadless,
			Resources: resource.Options{Dir: root, Scenario: scenario}, Membership: Membership{Bots: bots}}}
	}
	// A driven run that seats as a player's does
	play := func(rc runConfig) *App {
		a, err := newDriven(rc)
		if err != nil {
			t.Fatal(err)
		}
		a.cfg.Mode = ModePlay
		tickUntilCursor(t, a)
		return a
	}
	graphs := func(a *App) (names []string) {
		for _, seat := range a.ctx.SessionCtl.Bots() {
			names = append(names, seat.Graph)
		}
		return names
	}
	a := play(config("flight"))
	a.World().RunSafe(func() { err = a.ctx.SessionCtl.AddBot("") })
	if got := graphs(a); err != nil || !slices.Equal(got, []string{"pilot"}) {
		t.Errorf("a seat naming no graph plays %v, %v; want its run's scenario's own, pilot", got, err)
	}
	a.Close()

	if _, err := newSessionApp(config("bare", "pilot")); err == nil || !strings.Contains(err.Error(), `"pilot" not found`) {
		t.Fatalf("a run starting with a bot its scenario does not carry = %v; want it refused by that name", err)
	}
	held := config("bare", "pilot", "")
	held.wiring.membership.BotsCarried = true
	a = play(held)
	defer a.Close()
	if err := a.membership.SeatBots(); err != nil || !slices.Equal(graphs(a), []string{DefaultBotGraph, DefaultBotGraph}) {
		t.Fatalf("seats held over into a scenario without their bot play %v, %v; want its own, %s", graphs(a), err, DefaultBotGraph)
	}
}

// TestABotsRunStartsOnTheAutoFireItsGraphNames: a graph's run starts on the shipped
// pointer and camera edge whatever its player's settings say, and on the auto-fire
// its [bot] names, the shipped one where it names none.
func TestABotsRunStartsOnTheAutoFireItsGraphNames(t *testing.T) {
	shipped := paths.DefaultPlay()
	own := shipped
	own.AutoWeapon, own.AutoSpecial = false, false
	own.Mouse, own.FollowMouse, own.CameraEdge = !shipped.Mouse, !shipped.FollowMouse, shipped.CameraEdge+1
	for table, want := range map[string][2]bool{"": {shipped.AutoWeapon, shipped.AutoSpecial}, "[bot]\nauto_special = false\n": {shipped.AutoWeapon, false}} {
		graph, err := bot.ParseGraph("g", []byte(table+"[regions.play]\ninitial = \"A\"\n[states.A]\n"))
		if err != nil {
			t.Fatal(err)
		}
		for _, play := range []paths.Play{own, {}} {
			if got := botPlay(play, graph); [2]bool{got.AutoWeapon, got.AutoSpecial} != want || got.Mouse != shipped.Mouse ||
				got.FollowMouse != shipped.FollowMouse || got.CameraEdge != shipped.CameraEdge {
				t.Errorf("graph %q on %+v starts on auto-fire %v %v, mouse %v, follow %v and edge %d, want %v and the shipped pointer and edge",
					table, play, got.AutoWeapon, got.AutoSpecial, got.Mouse, got.FollowMouse, got.CameraEdge, want)
			}
		}
	}
}

// TestASoloBotKeepsWhatItsRoundsScoredInTheUserRoot: a learning graph alone in the
// shipped cave is scored each round it plays out, and a network's population is
// saved under the graph's, the scenario's and its own names beside the user root's
// graphs.
func TestASoloBotKeepsWhatItsRoundsScoredInTheUserRoot(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData", "home"} {
		t.Setenv(name, dir)
	}
	if root := paths.UserRoot(); !strings.HasPrefix(root, dir) {
		t.Skipf("the user root %q is not in %s", root, dir)
	}
	opts := resource.Options{Dir: soakRoot, Scenario: "cave"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("cave scenario not present")
	}
	data := shippedGraphs(t)["cave"]
	graph, err := bot.ParseGraph("cave", data)
	if err != nil {
		t.Fatal(err)
	}
	// The shipped model outlives its half hour, 36,000 ticks to a first round's end
	graph.Settings.RoundSeconds = 2
	a, err := NewHeadless(Config{Seed: fixtureSeed, Width: 120, Height: 40, Play: botPlay(paths.Play{}, graph), Resources: opts})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	d, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	learners, err := a.learn(graph, d)
	if err != nil {
		t.Fatal(err)
	}
	// raid steers every round from its start, so the first to end scores its candidate
	raid := func() bot.LearnStats {
		st := d.Stats().Learn
		return st[slices.IndexFunc(st, func(l bot.LearnStats) bool { return l.Network == "raid" })]
	}
	for tick := 0; raid().Scored == 0; tick++ {
		if more, err := d.Step(); !more || err != nil || tick > 400 {
			t.Fatalf("tick %d: more %v, err %v, %d rounds", tick, more, err, d.Stats().Rounds)
		}
	}
	for _, l := range learners {
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := os.ReadFile(filepath.Join(paths.PopulationDir(), "cave.cave.raid.json"))
	if err != nil {
		t.Fatal(err)
	}
	var kept struct {
		Layout  string
		Rounds  int
		Members []struct{ Rounds int }
	}
	if err := json.Unmarshal(doc, &kept); err != nil {
		t.Fatal(err)
	}
	outcomes := 0
	for _, m := range kept.Members {
		outcomes += m.Rounds
	}
	if scored := raid().Scored; outcomes != scored || kept.Rounds != scored || kept.Layout == "" {
		t.Fatalf("%d outcomes kept of %d rounds under layout %q, want the %d its candidates played out", outcomes, kept.Rounds, kept.Layout, scored)
	}

	// Proved, a member is what export writes into the bot's document and list tells
	var pop struct {
		Version  int     `json:"version"`
		Layout   string  `json:"layout"`
		ScoredBy string  `json:"scored_by"`
		Rounds   int     `json:"rounds"`
		Recent   float64 `json:"recent"`
		Members  []struct {
			Score  float64   `json:"score"`
			Rounds int       `json:"rounds"`
			Genes  []float64 `json:"genes"`
		} `json:"members"`
	}
	if err := json.Unmarshal(doc, &pop); err != nil {
		t.Fatal(err)
	}
	pop.Members[0].Rounds, pop.Members[0].Genes[0] = 50, 0.015625
	if doc, err = json.Marshal(pop); err == nil {
		err = os.WriteFile(filepath.Join(paths.PopulationDir(), "cave.cave.raid.json"), doc, 0o600)
	}
	sc, lerr := resource.LoadScenario(opts)
	if err != nil || lerr != nil {
		t.Fatal(err, lerr)
	}
	file := filepath.Join(dir, "exported.toml")
	if _, err := resource.BotFiles(opts, sc, []string{"export", "cave", file}); err != nil {
		t.Fatal(err)
	}
	exported, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	model, err := bot.ParseGraph("cave", exported)
	if err != nil || !slices.Equal(model.Weights()["raid"], pop.Members[0].Genes) || !slices.Equal(model.Weights()["kraken"], graph.Weights()["kraken"]) {
		t.Fatalf("the exported bot does not write raid's proved member and kraken as it was written: %v", err)
	}
	if lines, err := resource.BotFiles(opts, sc, []string{"list"}); err != nil || !strings.Contains(strings.Join(lines, "\n"), "over 50") {
		t.Fatalf("list tells %q, %v; want the member raid fields", lines, err)
	}

	// A run that does not learn, here one told to field, plays that member too, and
	// one of another version is no population to any of them
	a.cfg.Field = true
	fielding := func() ([]bot.LearnStats, error) {
		f, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.learn(graph, f)
		return slices.DeleteFunc(f.Stats().Learn, func(l bot.LearnStats) bool { return l.Network != "raid" }), err
	}
	if st, err := fielding(); err != nil || len(st) != 1 || st[0].FieldedRounds != 50 || st[0].Fielded != pop.Members[0].Score {
		t.Fatalf("a run that fields reports %+v, %v; want the member list and export name", st, err)
	}
	told := func(words ...string) string {
		lines, err := resource.BotFiles(opts, sc, words)
		if err != nil {
			t.Fatal(words, err)
		}
		return strings.Join(lines, "\n")
	}
	if told("create", "cave", "import", "cave"); !strings.Contains(told("import", "cave.raid", "cave"), "cave.cave.raid") {
		t.Fatal("import into a bot of that population's does not say it still plays")
	}
	pop.Version++
	if doc, err = json.Marshal(pop); err == nil {
		err = os.WriteFile(filepath.Join(paths.PopulationDir(), "cave.cave.raid.json"), doc, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	st, err := fielding()
	if lines, again := told("list"), told("import", "cave.raid", "cave"); err != nil || len(st) != 0 || strings.Contains(lines, "over 50") || strings.Contains(again, "cave.cave.raid") {
		t.Fatalf("of a population of another version a run fields %+v, %v, list tells %q and import %q; want none to read it", st, err, lines, again)
	}
	// One it cannot parse ends a run told to field, which was asked for the model
	if err := os.WriteFile(filepath.Join(paths.PopulationDir(), "cave.cave.raid.json"), []byte("not json {"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fielding(); err == nil {
		t.Fatal("a run told to field played on past a population it could not parse")
	}
}

// TestALearningRoundTheGameDoesNotEndIsClosedAtItsLimit: a graph's round_seconds
// has a solo learning run close a round the game has not ended by then, with a new
// game, and score its candidate on what the round came to: the columns of its own
// game's ticks, one each here, and none of the tick the new game began on or at.
func TestALearningRoundTheGameDoesNotEndIsClosedAtItsLimit(t *testing.T) {
	opts := resource.Options{Dir: soakRoot, Scenario: "cave"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("cave scenario not present")
	}
	graph, err := bot.ParseGraph("cave", shippedGraphs(t)["cave"])
	if err != nil {
		t.Fatal(err)
	}
	graph.Settings.RoundSeconds = 2 // forty ticks, well before the first raider's first charge
	a, err := NewHeadless(Config{Seed: fixtureSeed, Width: 120, Height: 40, Play: botPlay(paths.Play{}, graph), Resources: opts})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	d, err := bot.NewDriver(a, a.ctx, graph, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	raid, err := bot.NewLearner(graph, "raid", a.Seed(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	bot.Learn(func() bool { return true }, []*bot.Learner{raid}, d)
	const rounds = 3
	played := uint64(0)
	d.Round = func(r bot.Round) {
		if r.Score != float64(played) || r.Ended != bot.EndedAtLimit || r.Under != "raid" {
			t.Errorf("round %d scored %g, %s under %q: want the %d columns of the ticks its game played, closed at its limit under raid",
				r.N, r.Score, r.Ended, r.Under, played)
		}
	}
	for d.Stats().Rounds < rounds {
		if more, err := d.Step(); !more || err != nil || d.Stats().Ticks > 400 {
			t.Fatalf("tick %d: more %v, err %v, %d rounds", d.Stats().Ticks, more, err, d.Stats().Rounds)
		}
		played = a.world.Resources.Game.State.GetGameTicks()
	}
	const limit = 2 * time.Second / parameter.GameUpdateInterval
	if st := d.Stats(); st.Ticks < rounds*uint64(limit) || st.Ticks > rounds*uint64(limit+3) || raid.Stats().Scored != rounds {
		t.Fatalf("%d rounds took %d ticks and scored %d candidates, want each closed within three ticks of its %d and scored",
			rounds, st.Ticks, raid.Stats().Scored, limit)
	}
}

// TestOnlyALearningRunAloneAndFlatOutPlaysMoreThanOneGame: a headless bot whose
// graph learns plays the games it is asked for, one more than the cores where it
// names none; a graph that does not learn, a watched, paced or session run plays
// one, and refuses a count above it.
func TestOnlyALearningRunAloneAndFlatOutPlaysMoreThanOneGame(t *testing.T) {
	const states = "[regions.play]\ninitial = \"A\"\n[states.A]\n"
	learns, err := bot.ParseGraph("g", []byte("[bot]\nlearn = true\nscore = { travel = 1 }\n[network.a]\ninputs = [\"column\"]\n"+states))
	if err != nil {
		t.Fatal(err)
	}
	plays, err := bot.ParseGraph("g", []byte(states))
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		graph *bot.Graph
		cfg   Config
		want  int
	}{
		"asked":      {learns, Config{Games: 3}, 3},
		"unasked":    {learns, Config{TimeScaleSpec: ScriptPaceMax}, runtime.GOMAXPROCS(0) + 1},
		"no learner": {plays, Config{}, 1},
		"watched":    {learns, Config{Mode: ModeScript}, 1},
		"paced":      {learns, Config{TimeScaleSpec: "2"}, 1},
		"hosting":    {learns, Config{Membership: Membership{HostAddress: ":7777"}}, 1},
		"seating":    {learns, Config{Membership: Membership{Bots: []string{"default"}}}, 1},
	} {
		if got, err := botGames(tt.cfg, tt.graph.Settings.Learn); got != tt.want || err != nil {
			t.Errorf("%s: %d games, err %v, want %d", name, got, err, tt.want)
		}
		if tt.cfg.Games = 2; tt.want == 1 {
			if _, err := botGames(tt.cfg, tt.graph.Settings.Learn); err == nil {
				t.Errorf("%s: two games were not refused", name)
			}
		}
	}
}

// TestALearningRunsGamesKeepWhatFollowsFromItsSeed: the games of a headless
// learning run, each a run of its own on a seed drawn from the run's, teach one
// population a network, and one seed and one count of games keep the same
// populations however the cores ran them, to the tick the graph ended the run at.
// What the run reports of its learners is what those files hold.
func TestALearningRunsGamesKeepWhatFollowsFromItsSeed(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData", "home"} {
		t.Setenv(name, dir)
	}
	if root := paths.UserRoot(); !strings.HasPrefix(root, dir) {
		t.Skipf("the user root %q is not in %s", root, dir)
	}
	opts := resource.Options{Dir: soakRoot, Scenario: "cave"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("cave scenario not present")
	}
	// Rounds of fifteen seconds, eight a game before the graph quits at two minutes
	const games, ticks = 3, 2 * time.Minute / parameter.GameUpdateInterval
	graph := quitting(t, 15*time.Second, 2*time.Minute)
	kept := func(name string) (bot.Stats, string) {
		path := filepath.Join(dir, name+".toml")
		if err := os.WriteFile(path, []byte(graph), 0o644); err != nil {
			t.Fatal(err)
		}
		st, err := RunBot(Config{Seed: fixtureSeed, Games: games, Resources: opts}, Host{}, path)
		if err != nil {
			t.Fatal(err)
		}
		// No round so short reaches the Kraken, so raid's population is all they keep
		doc, err := os.ReadFile(filepath.Join(paths.PopulationDir(), name+".cave.raid.json"))
		if err != nil {
			t.Fatal(err)
		}
		return st, string(doc)
	}
	st, first := kept("first")
	raid := st.Learn[slices.IndexFunc(st.Learn, func(l bot.LearnStats) bool { return l.Network == "raid" })]
	// A game ahead of the run's own as that quits has played on, a tick here, so
	// the ticks summed are no function of the seed as the populations are
	if st.Games != games || st.Ticks < games*uint64(ticks) || st.Ticks > games*uint64(ticks+2) || raid.Scored < games {
		t.Fatalf("%d games played %d ticks and scored raid %d rounds, want %d games, each to the tick past %d its graph or the run's own quit at, and a round of each scored",
			st.Games, st.Ticks, raid.Scored, games, ticks)
	}
	var file struct{ Rounds int }
	if err := json.Unmarshal([]byte(first), &file); err != nil || file.Rounds != raid.Rounds {
		t.Fatalf("the run reports %d rounds of raid and its file holds %d, err %v", raid.Rounds, file.Rounds, err)
	}
	if _, second := kept("second"); second != first {
		t.Fatal("two runs of one seed and one count of games kept populations that differ")
	}
}

// quitting is cave's shipped graph with rounds of round and a region that quits
// its run at a game time of stop
func quitting(t *testing.T, round, stop time.Duration) string {
	t.Helper()
	limit := fmt.Sprintf("round_seconds = %d", round/time.Second)
	return regexp.MustCompile(`round_seconds = \d+`).ReplaceAllString(string(shippedGraphs(t)["cave"]), limit) + fmt.Sprintf(`
[regions.stop]
initial = "Wait"

[states.Wait]
transitions = [{ trigger = "Tick", target = "Quit", guard = "StateTimeExceeds", guard_args = { ms = %d } }]

[states.Quit]
on_enter = [{ action = "Intent", payload = { name = "quit" } }]
`, stop.Milliseconds())
}

// TestARunToldToFieldTellsEachRoundAndKeepsNothing: a headless run told to field
// builds no learner. Its games still close their rounds at the graph's limit and
// tell each in its turn, none that closes past the run's end, and the run scores
// no round and writes no population.
func TestARunToldToFieldTellsEachRoundAndKeepsNothing(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData", "home"} {
		t.Setenv(name, dir)
	}
	if root := paths.UserRoot(); !strings.HasPrefix(root, dir) {
		t.Skipf("the user root %q is not in %s", root, dir)
	}
	opts := resource.Options{Dir: soakRoot, Scenario: "cave"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("cave scenario not present")
	}
	// Rounds of two seconds, which no raider ends: four a game before the graph quits at nine
	const games, rounds = 2, 4
	path := filepath.Join(dir, "cave.toml")
	if err := os.WriteFile(path, []byte(quitting(t, 2*time.Second, 9*time.Second)), 0o644); err != nil {
		t.Fatal(err)
	}
	told := uint64(0)
	st, err := RunBot(Config{Seed: fixtureSeed, Games: games, Field: true, Resources: opts, Round: func(r bot.Round) {
		if told++; r.N != told {
			t.Errorf("round %d was told as round %d", told, r.N)
		}
	}}, Host{}, path)
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := filepath.Glob(filepath.Join(paths.PopulationDir(), "*.json"))
	if st.Games != games || told != games*rounds || st.Rounds < told || len(st.Learn) != 0 || len(kept) != 0 {
		t.Fatalf("%d games told %d of %d rounds, report learners %+v and kept %v: want the %d each game closed at its limit by the run's end, no round scored and no file",
			st.Games, told, st.Rounds, st.Learn, kept, rounds)
	}
}

// populations keeps what a test's bots learn where no directory is, as a page does
type populations struct {
	mu   sync.Mutex
	docs map[string][]byte
}

func (p *populations) Names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.docs))
}
func (p *populations) Open(name string) bot.Store { return population{p, name} }
func (p *populations) Remove(name string) error   { return population{p, name}.Store(nil) }

type population struct {
	of   *populations
	name string
}

func (k population) Load() ([]byte, error) {
	k.of.mu.Lock()
	defer k.of.mu.Unlock()
	return k.of.docs[k.name], nil
}

func (k population) Store(doc []byte) error {
	k.of.mu.Lock()
	defer k.of.mu.Unlock()
	if k.of.docs[k.name] = doc; len(doc) == 0 {
		delete(k.of.docs, k.name)
	}
	return nil
}

// TestABotLearnsInASessionOnlyItsCursorHolds: the one seat of a host nobody plays
// is alone in its session, so its rounds are its own: its learners score them,
// the host closing each at the graph's limit, and keep their populations as the
// seat leaves. A seat beside its holder's cursor is not alone.
func TestABotLearnsInASessionOnlyItsCursorHolds(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	opts := resource.Options{Dir: soakRoot, Scenario: "cave"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("cave scenario not present")
	}
	path := filepath.Join(t.TempDir(), "cave.toml")
	if err := os.WriteFile(path, []byte(quitting(t, time.Second, time.Hour)), 0o644); err != nil {
		t.Fatal(err)
	}
	kept := &populations{docs: map[string][]byte{}}
	opts.Populations = kept
	seatOf := func(holder *App) (seat *App) {
		waitUntil(t, func() bool {
			if s := seatRunOf(holder); s != nil {
				seat = s.run
			}
			return seat != nil
		}, "the bot to be seated")
		return seat
	}

	host, _, gate := lobbyHost(t, Config{Mode: ModeServer, Seed: 0x6E05, Resources: opts, Membership: Membership{Bots: []string{path}}})
	if err := <-gate; err != nil {
		t.Fatal(err)
	}
	host.membership.ActivateNetworkSession()
	host.ctx.TimeCtl.SetPaused(false)
	host.scheduler.Prepare()
	stop := tickInBackground(host)
	seat := seatOf(host)
	waitUntil(t, func() bool { return seat.Position().Run >= 2 }, "two of the seat's rounds to close at its limit")
	if !seat.membership.Alone() {
		t.Error("the one seat of a host nobody plays is not alone in its session")
	}
	stop()
	host.membership.CloseSeats(false)
	var doc struct{ Rounds int }
	if err := json.Unmarshal(kept.docs["cave.cave.raid"], &doc); err != nil || doc.Rounds == 0 {
		t.Fatalf("the seat kept %v, %d rounds, %v: want raid's population with the rounds it scored", kept.Names(), doc.Rounds, err)
	}

	holder, _ := driveBot(t, Config{Resources: opts, Membership: Membership{Bots: []string{path}}}, path, nil)
	waitForCursors(t, holder, 2)
	if beside := seatOf(holder); beside.membership.Alone() {
		t.Error("a seat beside its holder's cursor is alone in its session")
	}
}

// TestADrivenGuestDrainsItsLinkWhileItWaits: a driven guest that stands out the ticks
// its pace owes, as one a stalled host fell behind does, takes what its link brings at
// each, so that the wait fills none of its share, and goes on with its own ticks once that
// puts its clock on its host's.
func TestADrivenGuestDrainsItsLinkWhileItWaits(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	stopTicks := tickInBackground(host)
	t.Cleanup(func() { stopTicks(); host.Close() })
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr()}}, "default", nil)
	waitForCursors(t, host, 2)

	const taken = "network.corrections_received"
	pace := &guest.World().Resources.Network.PaceStep
	pace.Add(1000) // fifty seconds, past what is waited for below
	waitUntil(t, func() bool { return pace.Load() <= 0 }, "the guest to take the step it owes")
	had := statOf(guest, taken)
	waitUntil(t, func() bool { return statOf(guest, taken) > had+2 }, "a guest standing its step out to take its host's corrections")
	last, own := tickOf(guest), 0
	waitUntil(t, func() bool {
		at := tickOf(guest)
		if at == last+1 { // a correction puts its clock further on
			own++
		}
		last = at
		return own > 10
	}, "a guest its host passed to go on")
}

// firstStep is a driven stream that ends at its first step, whose time it keeps.
type firstStep struct{ at *time.Time }

func (s firstStep) Step() (bool, error) { *s.at = time.Now(); return false, nil }
func (s firstStep) progress() string    { return "" }

// TestAJoinersFirstTickStandsApartFromItsHosts: a driven guest catches up as its host's
// newest tick closes, and opens its own next half an interval on, so its host's epochs
// have that long to reach it before the tick they are due at, and its own to reach its host.
func TestAJoinersFirstTickStandsApartFromItsHosts(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	stopTicks := tickInBackground(host)
	t.Cleanup(func() { stopTicks(); host.Close() })
	cfg := Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Resources: resource.Options{Embedded: true},
		Membership: Membership{JoinAddress: host.HostAddr()}}
	var caughtUp, first time.Time
	if _, err := drive(runConfig{Config: cfg}, "script", "first", nil, nil, func(*App) (pacedSource, error) {
		caughtUp = time.Now()
		return firstStep{&first}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if wait := first.Sub(caughtUp); wait < parameter.GameUpdateInterval*2/5 {
		t.Errorf("a joiner's first tick opened %s after it caught up with its host, want half an interval", wait)
	}
}

// driveBot plays graph on the run cfg describes, as vif -bot does, on its own
// goroutine and paced, and returns the run once the driver is on it, with its stop.
func driveBot(t *testing.T, cfg Config, graph string, hold func() bool) (*App, func()) {
	t.Helper()
	return driveRun(t, "bot", runConfig{Config: cfg}, graph, hold)
}

// seatRunOf is the run holder plays for its one seat, nil until it is seated, once
// it leaves and while the holder plays others.
func seatRunOf(holder *App) *seatRun {
	holder.seatRunsMu.Lock()
	defer holder.seatRunsMu.Unlock()
	if len(holder.seatRuns) == 1 {
		return holder.seatRuns[0]
	}
	return nil
}

// driveRun is driveBot as the kind of run it names: a bot run ends with its session,
// a script's plays its fork on. A config naming no resources plays the embedded ones.
func driveRun(t *testing.T, kind string, cfg runConfig, graph string, hold func() bool) (*App, func()) {
	t.Helper()
	cfg.Seed, cfg.Width, cfg.Height = fixtureSeed, BotWidth, BotHeight
	if cfg.Resources == (resource.Options{}) {
		cfg.Resources = resource.Options{Embedded: true}
	}
	g, err := membership.LoadBotGraph(cfg.Resources, resource.Scenario{}, graph)
	if err != nil {
		t.Fatal(err)
	}
	stop, built, done := make(chan os.Signal), make(chan *App, 1), make(chan error, 1)
	go func() {
		_, err := drive(cfg, kind, graph, stop, hold, func(a *App) (pacedSource, error) {
			d, err := bot.NewDriver(a, a.ctx, g, a.Seed(), a.membership.LocalParticipant())
			built <- a
			return botSource{d}, err
		})
		done <- err
	}()
	var a *App
	select {
	case a = <-built:
	case err := <-done:
		t.Fatalf("%s did not start: %v", graph, err)
	case <-time.After(socketWait):
		t.Fatalf("%s did not start within %s", graph, socketWait)
	}
	var once sync.Once
	halt := func() {
		once.Do(func() {
			close(stop)
			if err := <-done; err != nil {
				t.Errorf("%s: %v", graph, err)
			}
		})
	}
	t.Cleanup(halt)
	return a, halt
}

// waitForCursors waits for a running instance's roster to hold n cursors.
func waitForCursors(t *testing.T, a *App, n int) {
	t.Helper()
	var held int
	for deadline := time.Now().Add(socketWait); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		a.World().RunSafe(func() { held = a.World().Resources.Player.Count() })
		if held == n {
			return
		}
	}
	a.world.RunSafe(func() {
		for slot := range parameter.MaxPlayers {
			e := a.world.Resources.Player.Slot(uint8(slot))
			if e != 0 {
				c, ok := a.world.Components.Cursor.GetComponent(e)
				t.Logf("slot=%d entity=%v cursor=%+v exists=%v", slot, e, c, ok)
			}
		}
	})
	t.Fatalf("the roster holds %d cursors, want %d; %+v; %s; bots %s; status %q", held, n, a.Position(), a.SessionSummary(),
		a.ctx.SessionCtl.BotSummary()+fmt.Sprint(a.instance().WorldRoster()), a.ctx.GetStatusMessage())
}

// places reads the cursor and the participant on each slot whose cursor match takes.
func places(a *App, match func(component.CursorComponent) bool) map[uint8][2]uint64 {
	out := make(map[uint8][2]uint64)
	a.world.RunSafe(func() {
		for slot := range uint8(parameter.MaxPlayers) {
			e := a.world.Resources.Player.Slot(slot)
			if c, ok := a.world.Components.Cursor.GetComponent(e); ok && match(c) {
				out[slot] = [2]uint64{uint64(e), uint64(c.PeerID)}
			}
		}
	})
	return out
}

// keyOn is the key the cursor on slot waits or plays under.
func keyOn(a *App, slot uint8) (key string) {
	a.world.RunSafe(func() {
		c, _ := a.world.Components.Cursor.GetComponent(a.world.Resources.Player.Slot(slot))
		key = c.Key
	})
	return key
}

// everyone is every cursor, for places.
func everyone(component.CursorComponent) bool { return true }

// heldBy is the cursors of holder's bots, for places.
func heldBy(holder uint32) func(component.CursorComponent) bool {
	return func(c component.CursorComponent) bool { return c.Holder == holder }
}

// waitForWraiths waits for a running instance's world to hold n Wraiths.
func waitForWraiths(t *testing.T, a *App, n int) {
	t.Helper()
	var held int
	for deadline := time.Now().Add(socketWait); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		a.World().RunSafe(func() { held = a.World().Components.Wraith.CountEntities() })
		if held == n {
			return
		}
	}
	t.Fatalf("the world holds %d Wraiths, want %d; roster %+v", held, n, a.instance().WorldRoster())
}

// TestAHoldersBotsComeAndGoAsParticipants: a run with bots and no session opens one
// with no listener, its bots join it in-process as participants, one dropped departs
// as the drop it was asked for rather than a link loss, and the rest leave with the run.
func TestAHoldersBotsComeAndGoAsParticipants(t *testing.T) {
	// Not parallel: paced runs against wall-clock deadlines.
	holder, stop := driveBot(t, Config{Membership: Membership{Bots: []string{"default", "default"}}}, "default", nil)
	if addr := holder.HostAddr(); addr != "" {
		t.Fatalf("a run with bots listens on %s", addr)
	}
	waitForCursors(t, holder, 3)
	// A seat learns its slot from its own gate, which can finish after the holder
	// has applied its arrival; dropped before, :bot drop would dismiss its cursor.
	ctl := holder.ctx.SessionCtl
	waitUntil(t, func() bool {
		return slices.ContainsFunc(ctl.Bots(), func(b engine.BotSeat) bool { return !b.Joining && b.Slot == 1 })
	}, "the seat on slot 1 to learn its slot")
	var err error
	holder.World().RunSafe(func() { err = ctl.DropBot(1) })
	if err != nil {
		t.Fatalf("dropping the seat on slot 1: %v", err)
	}
	waitForCursors(t, holder, 2)
	if msg := holder.Context().GetStatusMessage(); strings.Contains(msg, "disconnected") {
		t.Fatalf("a dropped seat was reported as a link loss: %q", msg)
	}
	stop()
	if left := holder.membership.SeatGraphs(); len(left) != 0 {
		t.Fatalf("seats %v outlived their holder", left)
	}
}

// TestAnAuthorityPausesOnlyWhileItsOtherParticipantsAreItsBots: its own bots stand
// still with its clock, and anybody else would run on without it, so an arrival
// ends the pause and a session with a stranger in it refuses one.
func TestAnAuthorityPausesOnlyWhileItsOtherParticipantsAreItsBots(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	holder, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, holder, 2)
	// A bot is rostered before its seat learns its participant, and until a tick
	// latches that, its link is a stranger's to the pause gate. A host's bots join
	// its lobby, so the roster holds them before the holder has ticked at all.
	for deadline := time.Now().Add(socketWait); !holder.world.Session().SeatsOnly && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	pauses := func() bool {
		holder.Context().SetPaused(true)
		// A driven holder steps through its pause, so ticks bound the wait.
		for from := holder.Position().Tick; holder.Position().Tick < from+20; {
			if holder.Context().TimeCtl.IsPaused() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	if !pauses() {
		t.Fatal("an authority whose only peer is its own bot refused to pause")
	}
	mustSocketJoiner(t, addr, fixtureSeed, 120, 40)
	if holder.Context().TimeCtl.IsPaused() {
		t.Fatal("an arrival left the session paused, which its gate cannot serve")
	}
	if pauses() {
		t.Fatal("an authority paused a session holding a participant it does not hold")
	}
}

// TestASeatHoldsWithItsWorld: a hold reaches a bot as the crossing it is, so the bot
// stands at the tick its holder stops at, or past it where the crossing came late,
// and the holder's resume starts it again.
func TestASeatHoldsWithItsWorld(t *testing.T) {
	// Not parallel: paced runs against wall-clock deadlines.
	until := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(socketWait); !done(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	holder, _ := driveBot(t, Config{Membership: Membership{Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, holder, 2)
	var b *App
	until("the bot to be seated", func() bool {
		if s := seatRunOf(holder); s != nil {
			b = s.run
		}
		return b != nil
	})
	// As the input path does: the command, then a settle, since a held run's
	// driver takes no tick to settle it in.
	pause := func(arg string) {
		holder.World().RunSafe(func() { mode.ExecuteCommand(holder.Context(), "pause "+arg) })
		holder.Settle()
	}
	held := func(a *App) bool { return a.Context().TimeCtl.Held() }

	pause("on")
	until("both to hold", func() bool { return held(holder) && held(b) })
	at, seat := holder.Position().Tick, b.Position().Tick
	time.Sleep(4 * parameter.GameUpdateInterval) // [wall] ticks a hold must not take
	if holder.Position().Tick != at || b.Position().Tick != seat || seat < at {
		t.Fatalf("held at ticks %d and %d, the holder stands at %d and its bot at %d", at, seat, holder.Position().Tick, b.Position().Tick)
	}
	pause("off")
	until("the bot to run on", func() bool { return !held(b) && b.Position().Tick > seat })
}

// TestTheRosterCardsNameABotAndItsHolder: each instance's roster cards name every
// slot's owner and the participant holding a bot, and its bare keys its own slot.
func TestTheRosterCardsNameABotAndItsHolder(t *testing.T) {
	// Not parallel: paced runs against wall-clock deadlines.
	holder, _ := driveBot(t, Config{Membership: Membership{Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, holder, 2)
	var b *App
	waitUntil(t, func() bool {
		if s := seatRunOf(holder); s != nil {
			b = s.run
		}
		return b != nil
	}, "the bot seated")
	waitForCursors(t, b, 2)
	host, seat := int64(holder.membership.LocalParticipant()), int64(b.membership.LocalParticipant())
	want := map[string]int64{
		"player.0.peer": host, "player.0.holder": 0, "player.1.peer": seat, "player.1.holder": host,
	}
	for _, p := range []struct {
		name string
		app  *App
		slot int64
		peer int64
	}{{"the holder", holder, 0, host}, {"its bot", b, 1, seat}} {
		waitUntil(t, func() bool {
			for key, v := range want {
				if statOf(p.app, key) != v {
					return false
				}
			}
			return statOf(p.app, "player.slot") == p.slot && statOf(p.app, "player.peer") == p.peer &&
				statOf(p.app, "player.entity") == statOf(p.app, status.PlayerKey(int(p.slot), "entity"))
		}, p.name+"'s roster cards")
	}
}

// TestAGuestsBotsWaitWithIt: a guest's bots join through it, and when it goes they
// wait in their slots as Wraiths with it, while the host's own bot plays on.
func TestAGuestsBotsWaitWithIt(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	guest, leave := driveBot(t, Config{Membership: Membership{JoinAddress: addr,
		Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 4)
	id := link.PeerID(guest.membership.LocalParticipant())
	leave()
	waitForWraiths(t, host, 2)
	roster := host.instance().WorldRoster()
	for _, p := range roster {
		if gone := p.ID == id || p.Holder == id; p.Away != gone {
			t.Fatalf("the host holds %+v after participant %d left with its bot; roster %+v", p, id, roster)
		}
	}
	waitForCursors(t, host, 4)
}

// TestARunAndItsBotsJournalMidSession: a run that seated a bot after it started
// opens a journal where it stands, and so does the bot seat it holds, by slot, which
// goes on driving its own cursor; each closes and opens again in one command's time,
// and every journal replays from the world it opened on.
func TestARunAndItsBotsJournalMidSession(t *testing.T) {
	// Not parallel: paced runs against wall-clock deadlines, and the journal
	// directory is the process's.
	dir, level := t.TempDir(), vlog.LevelName()
	vlog.Configure(vlog.Config{JournalDir: dir, Level: level})
	t.Cleanup(func() { vlog.Configure(vlog.Config{Level: level}) })
	until := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(socketWait); !done(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	holder, stop := driveBot(t, Config{}, "default", nil)
	ctl := holder.Context().SessionCtl
	var err error
	holder.World().RunSafe(func() { err = ctl.AddBot("default") })
	if err != nil {
		t.Fatalf("add bot: %v", err)
	}
	waitForCursors(t, holder, 2)
	var s *seatRun
	until("the bot to be seated", func() bool {
		s = seatRunOf(holder)
		return s != nil
	})
	slot := s.slot
	drives := func(a *App) (e core.Entity) {
		a.World().RunSafe(func() { e = a.World().Resources.Player.Entity })
		return e
	}
	// The seat binds its cursor a tick after it is seated
	bound := func(b *App) (ok bool) {
		b.World().RunSafe(func() {
			p := b.World().Resources.Player
			ok = p.Entity != 0 && p.Entity == p.Slot(uint8(slot))
		})
		return ok
	}
	var paths []string
	for round := range 2 {
		b := s.run
		until("the bot to drive its own cursor", func() bool { return bound(b) })
		holderCursor, seatCursor := drives(holder), drives(b)
		// The second opening is asked with the first journals' stop, before either loop serves it
		holder.World().RunSafe(func() {
			err = nil
			if round > 0 {
				err = errors.Join(ctl.StopJournal(-1), ctl.StopJournal(slot))
			}
			err = errors.Join(err, ctl.StartJournal(-1), ctl.StartJournal(slot))
		})
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		until("both journals to open", func() bool {
			h, r := holder.scribe.Recorder(), b.scribe.Recorder()
			return h != nil && r != nil && !slices.Contains(paths, h.Path()) && !slices.Contains(paths, r.Path())
		})
		if drives(holder) != holderCursor || drives(b) != seatCursor || int(b.membership.LocalSlot()) != slot {
			t.Fatalf("the holder drives %d and its seat %d on slot %d after the openings, %d and %d on slot %d before",
				drives(holder), drives(b), b.membership.LocalSlot(), holderCursor, seatCursor, slot)
		}
		paths = append(paths, holder.scribe.Recorder().Path(), b.scribe.Recorder().Path())
		from := b.Position().Tick
		until("the bot to play on", func() bool { return b.Position().Tick > from+3*parameter.DigestIntervalTicks })
	}
	holder.World().RunSafe(func() { err = errors.Join(ctl.StopJournal(-1), ctl.StopJournal(slot)) })
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	b := s.run
	until("both journals to close", func() bool { return holder.scribe.Recorder() == nil && b.scribe.Recorder() == nil })
	stop()
	for _, p := range paths {
		if st, err := VerifyJournal(Config{}, p); err != nil || st.Digests == 0 {
			t.Fatalf("%s reproduced %d digests: %v", p, st.Digests, err)
		}
	}
}

// TestASeatsOpeningLeavesItsRunAsItWas: a bot seat's journal opening, on a slot
// other than its holder's, leaves the seat's run as it stood, so the bot plays on.
func TestASeatsOpeningLeavesItsRunAsItWas(t *testing.T) {
	// Not parallel: paced runs against wall-clock deadlines, and the journal
	// directory is the process's.
	dir, level := t.TempDir(), vlog.LevelName()
	vlog.Configure(vlog.Config{JournalDir: dir, Level: level})
	t.Cleanup(func() { vlog.Configure(vlog.Config{Level: level}) })
	holder, stop := driveBot(t, Config{}, "default", nil)
	defer stop()
	ctl := holder.Context().SessionCtl
	var err error
	holder.World().RunSafe(func() { err = ctl.AddBot("default") })
	if err != nil {
		t.Fatalf("add bot: %v", err)
	}
	var b *App
	for deadline := time.Now().Add(socketWait); b == nil || b.Position().Tick < 3*parameter.DigestIntervalTicks; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the bot to play")
		}
		if s := seatRunOf(holder); s != nil {
			b = s.run
		}
	}
	// Under the seat's own lock throughout, so its loop takes no step in between
	var before, after []string
	b.World().RunSafe(func() {
		var twin *App
		an := b.buildAnchor()
		if twin, err = b.journalTwin(an); err != nil {
			return
		}
		defer twin.Close()
		b.scheduler.SettleLocked()
		before = snapshot.Lines(b.ctx, b.world, true)
		if _, err = b.scribe.OpenJournalLocked(an, twinRun{twin}); err == nil {
			after = snapshot.Lines(b.ctx, b.world, true)
		}
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if i, _, _, ok := snapshot.FirstDiff(before, after); ok {
		t.Fatalf("the seat's run differs across its opening at line %d:\n%s", i, strings.Join(snapshot.Diff(before, after, 12), "\n"))
	}
}

// TestASeatsJournalClosesWithItsBot: a bot dropped while its seat journals takes the
// journal with it, closed and replayable, and its holder says so.
func TestASeatsJournalClosesWithItsBot(t *testing.T) {
	// Not parallel: paced runs against wall-clock deadlines, and the journal
	// directory is the process's.
	dir, level := t.TempDir(), vlog.LevelName()
	vlog.Configure(vlog.Config{JournalDir: dir, Level: level})
	t.Cleanup(func() { vlog.Configure(vlog.Config{Level: level}) })
	until := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(socketWait); !done(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	holder, stop := driveBot(t, Config{}, "default", nil)
	defer stop()
	ctl := holder.Context().SessionCtl
	var err error
	holder.World().RunSafe(func() { err = ctl.AddBot("default") })
	if err != nil {
		t.Fatalf("add bot: %v", err)
	}
	var s *seatRun
	until("the bot to be seated", func() bool {
		s = seatRunOf(holder)
		return s != nil
	})
	slot, b := s.slot, s.run
	holder.World().RunSafe(func() { err = ctl.StartJournal(slot) })
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	until("the journal to open", func() bool { return b.scribe.Recorder() != nil })
	path := b.scribe.Recorder().Path()
	holder.World().RunSafe(func() { err = ctl.DropBot(slot) })
	if err != nil {
		t.Fatalf("drop: %v", err)
	}
	until("the bot to leave", func() bool { return len(holder.ctx.SessionCtl.Bots()) == 0 })
	if msg := holder.Context().GetStatusMessage(); !strings.Contains(msg, "journal closed: "+path) {
		t.Fatalf("the holder shows %q once its journaling bot left", msg)
	}
	if st, err := VerifyJournal(Config{}, path); err != nil {
		t.Fatalf("%s reproduced %d digests: %v", path, st.Digests, err)
	}
	// Its run is gone with it, not a leaving bot's still
	holder.World().RunSafe(func() { err = ctl.StartJournal(slot) })
	if err == nil || !strings.Contains(err.Error(), "no bot of this run's") {
		t.Fatalf("a journal asked of the slot the bot left: %v", err)
	}
}

// TestASeatsRunsListInTheOrderItsSeatsCame: a seat seated ahead of an earlier one
// lists after it, as its holder's seats do.
func TestASeatsRunsListInTheOrderItsSeatsCame(t *testing.T) {
	t.Parallel()
	a := &App{}
	for _, n := range []uint64{2, 3, 1} {
		a.addSeatRun(&seatRun{number: n})
	}
	var got []uint64
	for _, s := range a.seatRuns {
		got = append(got, s.number)
	}
	if !slices.Equal(got, []uint64{1, 2, 3}) {
		t.Fatalf("seat runs listed as %v", got)
	}
}

// TestASeatEndsWithItsSessionUnlessItsHoldersLoopTakesItOn: a seat ends once its
// session is gone for it, by its own fork or its holder's, except under a play run,
// whose loop takes its fork into a session of its own and seats its bots again there.
func TestASeatEndsWithItsSessionUnlessItsHoldersLoopTakesItOn(t *testing.T) {
	t.Parallel()
	graph, err := membership.LoadBotGraph(resource.Options{Embedded: true}, resource.Scenario{}, "default")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		mode  Mode
		fork  func(holder, seat *App)
		steps bool
	}{
		{"its headless holder's fork", ModeHeadless, func(h, _ *App) { membership.ForkCell(h.world).Store(true) }, false},
		{"its own fork", ModeHeadless, func(_, s *App) { membership.ForkCell(s.world).Store(true) }, false},
		{"both forks under a play run", ModePlay, func(h, s *App) {
			membership.ForkCell(h.world).Store(true)
			membership.ForkCell(s.world).Store(true)
		}, true},
	} {
		holder := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
		t.Cleanup(holder.Close)
		seated := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
		t.Cleanup(seated.Close)
		d, err := bot.NewDriver(seated, seated.ctx, graph, seated.Seed(), seated.membership.LocalParticipant())
		if err != nil {
			t.Fatal(err)
		}
		src := &seatSource{botSource: botSource{d}, ends: seatEnds(tt.mode, holder.world, seated.world), screen: &holder.seatScreen,
			run: seated, shown: screen{BotWidth, BotHeight}}
		tt.fork(holder, seated)
		more, err := src.Step()
		if err != nil {
			t.Fatal(err)
		}
		if more != tt.steps {
			t.Errorf("after %s the seat steps on: %t; want %t", tt.name, more, tt.steps)
		}
	}
}

// TestAForkDropsTheCursorsItCannotReachOnceItsSeatsEnd: a scripted run with a bot,
// in a pinned session whose host leaves, forks; its seat ends on the fork, and with
// its last link gone the fork drops every cursor it does not simulate, the host's
// and its bot's, rather than keeping cursors nothing moves.
func TestAForkDropsTheCursorsItCannotReachOnceItsSeatsEnd(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	fork, _ := driveRun(t, "script", runConfig{Config: Config{Membership: Membership{JoinAddress: addr,
		Bots: []string{"default"}}}}, "default", nil)
	waitForCursors(t, host, 4)
	waitForCursors(t, fork, 4)
	leave()
	waitUntil(t, func() bool { return membership.ForkCell(fork.world).Load() }, "the guest forked")
	waitForCursors(t, fork, 1)
	local := link.PeerID(fork.membership.LocalParticipant())
	if roster := fork.instance().WorldRoster(); len(roster) != 1 || roster[0].ID != local {
		t.Fatalf("the fork's roster holds %+v; want its own cursor alone", roster)
	}
}

// TestAHeadlessBotEndsWhenItsSessionDoes: a guest bot whose pinned host leaves is
// left with no session, and stops rather than playing its fork for nobody.
func TestAHeadlessBotEndsWhenItsSessionDoes(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	cfg := Config{Membership: Membership{JoinAddress: addr}, Seed: fixtureSeed, Width: BotWidth, Height: BotHeight,
		Resources: resource.Options{Embedded: true}}
	g, err := membership.LoadBotGraph(cfg.Resources, resource.Scenario{}, "default")
	if err != nil {
		t.Fatal(err)
	}
	stop, ended := make(chan os.Signal), make(chan error, 1)
	t.Cleanup(func() { close(stop) })
	go func() {
		_, err := drive(runConfig{Config: cfg}, "bot", g.Name, stop, nil, func(a *App) (pacedSource, error) {
			d, err := bot.NewDriver(a, a.ctx, g, a.Seed(), a.membership.LocalParticipant())
			return botSource{d}, err
		})
		ended <- err
	}()
	waitForCursors(t, host, 3)
	leave()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(socketWait):
		t.Fatal("a headless bot played on after its session ended")
	}
}

// TestTheRosterSaysOfEachCursorWhetherABotDrivesIt: a bot's own run is a bot's where
// it hosts and where it joins, by its word, and so is the host's seat. A person's is
// not. Every instance holds each cursor so, and so does the replay of the host's
// journal.
func TestTheRosterSaysOfEachCursorWhetherABotDrivesIt(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr, capture := freeAddress(t), journal.NewCapture()
	host, stop := driveBot(t, Config{Journal: true, JournalSink: capture,
		Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	person, _ := mustSocketJoiner(t, addr, fixtureSeed, 120, 40)
	t.Cleanup(tickInBackground(person))
	joined, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}}, "default", nil)

	id := link.PeerID(person.membership.LocalParticipant())
	for name, a := range map[string]*App{"the host": host, "the person": person, "the bot that joined": joined} {
		waitForCursors(t, a, 4)
		for _, p := range a.instance().WorldRoster() {
			if p.Bot == (p.ID == id) {
				t.Errorf("%s holds %+v; want participant %d alone a person's", name, p, id)
			}
		}
	}

	bots := func(a *App) (slots [parameter.MaxPlayers]bool) {
		a.world.RunSafe(func() {
			for slot := range slots {
				c, _ := a.world.Components.Cursor.GetComponent(a.world.Resources.Player.Slot(uint8(slot)))
				slots[slot] = c.Bot
			}
		})
		return slots
	}
	want := bots(host)
	stop()
	cfg, err := ConfigFromAnchor(capture.Anchors()[0])
	if err != nil {
		t.Fatal(err)
	}
	replay, err := NewHeadless(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()
	end := capture.End()
	d, err := newReplayDriver(replay, journal.Set{Records: capture.Records(), Captures: capture.Captures(), End: &end}.Stream())
	if err == nil {
		err = d.RunAll()
	}
	if got := bots(replay); err != nil || got != want {
		t.Fatalf("the replay of the host's journal holds bots in slots %v, err %v; the host held them in %v", got, err, want)
	}
}

// TestABotsRunBootsItsCursorAsABots: the cursor a graph's own run boots in no session
// says a bot drives it, and still does in the session the run then opens; a script's
// says a person's. The replay of the bot's journal, which the session note tells,
// boots a bot's cursor too, before the world the session's opening wrote reaches it.
func TestABotsRunBootsItsCursorAsABots(t *testing.T) {
	// Not parallel: hosting binds a real socket.
	booted := errors.New("booted")
	own := func(a *App) (bot bool) {
		a.world.RunSafe(func() {
			c, _ := a.world.Components.Cursor.GetComponent(a.world.Resources.Player.Entity)
			bot = c.Bot
		})
		return bot
	}
	capture := journal.NewCapture()
	for kind, want := range map[string]bool{"bot": true, "script": false} {
		run := runConfig{Config: Config{Seed: fixtureSeed, Width: BotWidth, Height: BotHeight, Resources: resource.Options{Embedded: true}}}
		if want {
			run.Journal, run.JournalSink = true, capture
		}
		var alone, hosting bool
		if _, err := drive(run, kind, kind, nil, nil, func(a *App) (pacedSource, error) {
			tickUntilCursor(t, a)
			alone = own(a)
			a.Tick(3)
			if err := a.BeginHosting("127.0.0.1:0"); err != nil {
				return nil, err
			}
			hosting = own(a)
			return nil, booted
		}); !errors.Is(err, booted) {
			t.Fatalf("a %s's run: %v", kind, err)
		}
		if alone != want || hosting != want {
			t.Errorf("a %s's run holds its cursor for a bot's %t alone and %t hosting, want %t", kind, alone, hosting, want)
		}
	}

	cfg, err := ConfigFromAnchor(capture.Anchors()[0])
	if err != nil {
		t.Fatal(err)
	}
	replay, err := NewHeadless(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()
	end := capture.End()
	d, err := newReplayDriver(replay, journal.Set{Records: capture.Records(), Captures: capture.Captures(), End: &end}.Stream())
	if err != nil {
		t.Fatal(err)
	}
	for !own(replay) && d.Stats().Installed == 0 {
		if more, err := d.Step(); err != nil || !more {
			t.Fatalf("the replay ended with no cursor a bot's: %v", err)
		}
	}
	if d.Stats().Installed != 0 {
		t.Fatal("the replay held its cursor for a bot's only once the session's opening was written")
	}
	if err := d.RunAll(); err != nil || !own(replay) || d.Stats().Installed != 1 {
		t.Fatalf("the replay ended holding its cursor for a bot's %t, with %d world(s) written, err %v; want a bot's and the opening's one",
			own(replay), d.Stats().Installed, err)
	}
}

// TestAGuestsBotsJoinThroughIt: a guest's bot is admitted on the guest's link, not
// the host's, the host still allocates it and crosses its arrival, and what it plays
// reaches the host through the guest.
func TestAGuestsBotsJoinThroughIt(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines. The session is
	// named: the guest's relay acceptor checks the name, so its seat must send it.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"},
		SessionName: "named"}}, "default", nil)
	waitForCursors(t, host, 2)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, SessionName: "named",
		Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 4)
	waitForCursors(t, guest, 4)
	if h, g := host.membership.SessionTransport().PeerCount(), guest.membership.SessionTransport().PeerCount(); h != 2 || g != 2 {
		t.Fatalf("the host holds %d links and the guest %d, want 2 each", h, g)
	}
	// The session a guest is in reads as the link it joined, name and all
	if line, want := guest.SessionSummary(), "Session joined "+addr+"/named,"; !strings.HasPrefix(line, want) {
		t.Fatalf("the guest's session reads %q, want it to start %q", line, want)
	}
	local := link.PeerID(guest.membership.LocalParticipant())
	roster := host.instance().WorldRoster()
	i := slices.IndexFunc(roster, func(e network.RosterEntry) bool { return e.Holder == local })
	if i < 0 {
		t.Fatalf("the host holds no bot of participant %d: %+v", local, roster)
	}
	var e core.Entity
	host.world.RunSafe(func() { e = host.world.Resources.Player.Slot(roster[i].Slot) })
	first := cursorPosition(host, e)
	for deadline := time.Now().Add(socketWait); cursorPosition(host, e) == first; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the guest's bot never moved on the host")
		}
	}
}

// TestAGuestsBotsComeAlongWhenItLeaves: the bots a guest seated through its link are
// seated again in the session it goes on in, through it as the coordinator it now
// is, each taking back the place it had there, and its host keeps them as Wraiths
// with it. The name the left session answered to is not the one they join under.
func TestAGuestsBotsComeAlongWhenItLeaves(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"},
		SessionName: "named"}}, "default", nil)
	waitForCursors(t, host, 2)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, SessionName: "named",
		Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 4)
	waitForCursors(t, guest, 4)
	waitForSeats(t, guest, 1)
	seated := guest.ctx.SessionCtl.Bots()[0]
	itsBots := heldBy(guest.membership.LocalParticipant())
	left := places(guest, itsBots)

	leaveAs(t, guest)
	waitForSeats(t, guest, 1)
	again := guest.ctx.SessionCtl.Bots()[0]
	if again.ID == seated.ID {
		t.Fatalf("the bot kept seat %d through the leave; want it seated again", again.ID)
	}
	waitForCursors(t, guest, 2)
	waitForWraiths(t, guest, 0)
	if got := places(guest, itsBots); len(left) != 1 || !maps.Equal(got, left) {
		t.Fatalf("after the leave the guest's bot holds %v (entity, participant by slot); want the place it had, %v", got, left)
	}
	waitForWraiths(t, host, 2)
	// Under a key of its own in the session it went on in, the one it left under
	// staying the host's
	if waits, plays := keyOn(host, again.Slot), keyOn(guest, again.Slot); waits == "" || waits == plays {
		t.Fatalf("the bot waits on the host under %q and plays on under %q; want a key of its own", waits, plays)
	}
	var e core.Entity
	guest.world.RunSafe(func() { e = guest.world.Resources.Player.Slot(again.Slot) })
	first := cursorPosition(guest, e)
	for deadline := time.Now().Add(socketWait); cursorPosition(guest, e) == first; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the guest's bot never moved in the session it went on in")
		}
	}
}

// TestAStillGuestSeatsBotsAfterItsHostLeaves: a guest's bots join through it
// whoever holds authority, so the departed host's address is never dialed.
func TestAStillGuestSeatsBotsAfterItsHostLeaves(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true,
		Bots: []string{DefaultBotGraph}}}, DefaultBotGraph, nil)
	waitForCursors(t, host, 2)
	successor, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}, Play: takingOver()}, DefaultBotGraph, nil)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}}, DefaultBotGraph, nil)
	for _, a := range []*App{host, successor, guest} {
		waitForCursors(t, a, 4)
	}
	port := portOf(t, guest)
	id := successor.membership.LocalParticipant()
	for deadline := time.Now().Add(socketWait); !port.Connected(id) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	leave()
	for _, a := range []*App{successor, guest} {
		waitForWraiths(t, a, 2)
		for deadline := time.Now().Add(socketWait); (uint32(a.authority.Holder()) != id || a.authority.Migrating()) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		}
		if uint32(a.authority.Holder()) != id {
			t.Fatal("the session did not pass to the first guest")
		}
	}
	var err error
	guest.world.RunSafe(func() { err = guest.ctx.SessionCtl.AddBot(DefaultBotGraph) })
	if err != nil {
		t.Fatalf("adding a bot: %v", err)
	}
	for _, a := range []*App{successor, guest} {
		waitForCursors(t, a, 5)
	}
	// The bot is rostered before its handshake ends, so its link to the guest can
	// land after its cursor does
	links := func() (int, int) {
		return successor.membership.SessionTransport().PeerCount(), guest.membership.SessionTransport().PeerCount()
	}
	for deadline := time.Now().Add(socketWait); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if s, g := links(); s == 1 && g == 2 {
			break
		}
	}
	if s, g := links(); s != 1 || g != 2 {
		t.Fatalf("the authority holds %d links and the guest %d, want 1 and 2", s, g)
	}
}

// TestALobbyClosesOnlyOnGuestsOnItsLink: a dial is rostered before its handshake
// ends, so a lobby its own bots fill at once has entries still in flight when its
// first guest closes it, and its start gate has to wait for them.
func TestALobbyClosesOnlyOnGuestsOnItsLink(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	bots := slices.Repeat([]string{"default"}, 6)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: freeAddress(t), Bots: bots}}, "default", nil)
	waitForCursors(t, host, len(bots)+1)
}

// TestASeatStandsStillWhileItsHoldersClockIsStopped: held, a driven run takes no
// tick, and released it resumes at pace rather than paying the hold back.
func TestASeatStandsStillWhileItsHoldersClockIsStopped(t *testing.T) {
	var held atomic.Bool
	held.Store(true)
	a, _ := driveBot(t, Config{TimeScaleSpec: "1"}, "default", held.Load)
	time.Sleep(20 * parameter.GameUpdateInterval)
	if at := a.Position().Tick; at != 0 {
		t.Fatalf("a held run reached tick %d", at)
	}
	held.Store(false)
	time.Sleep(5 * parameter.GameUpdateInterval)
	if at := a.Position().Tick; at == 0 || at > 12 {
		t.Fatalf("released for five tick intervals after twenty held, the run reached tick %d", at)
	}
}

// TestDefaultTypesWhatItReaches: the bot reads the glyph under its cursor before it types.
// A miss is a glyph the tick's own fire destroyed after the read, which is rare.
func TestDefaultTypesWhatItReaches(t *testing.T) {
	t.Parallel()
	a, _ := playBot(t, "default", fixtureSeed, 1200, nil)
	defer a.Close()
	reg := a.world.Resources.Status
	typed, missed := reg.Ints.Get("typing.correct").Load(), reg.Ints.Get("typing.errors").Load()
	if typed < 100 || missed*20 > typed {
		t.Fatalf("default typed %d and missed %d in a minute of play", typed, missed)
	}
}

// TestAPlayerComingBackTakesBackItsWraithAndItsBots: a guest whose run left joins
// again from the same process, proving the keys it left under, and it and its bots, more
// than a link brings in at once, are given their own places back, the cursors their
// Wraiths kept. Under a hold the guest is taken back held, and its bot once the session
// resumes.
func TestAPlayerComingBackTakesBackItsWraithAndItsBots(t *testing.T) {
	for _, held := range []bool{false, true} {
		bots := []string{"default"}
		if !held {
			bots = slices.Repeat(bots, parameter.MaxPlayers/4+1)
		}
		host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
		tickUntilCursor(t, host)
		// The host's cursor stands idle throughout, and its defeat would start a new game
		// that recreates every cursor compared here; under load the test outlasts it.
		host.World().RunSafe(func() {
			w := host.World()
			w.PushLocal(event.EventHeatSetRequest, &event.HeatSetRequestPayload{Entity: w.Resources.Player.Entity, Value: parameter.HeatMax})
			w.PushLocal(event.EventEnergySetRequest, &event.EnergySetPayload{Entity: w.Resources.Player.Entity, Value: parameter.GodEnergyAmount})
		})
		host.Tick(1)
		if err := host.BeginHosting("127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		stopTicks := tickInBackground(host)
		t.Cleanup(func() { stopTicks(); host.Close() })
		cfg := runConfig{Config: Config{Membership: Membership{JoinAddress: host.HostAddr(), Bots: bots}},
			wiring: wiring{membership: membership.Wiring{Places: membership.NewPlaceKeeper(nil)}}}
		guest, leave := driveRun(t, "bot", cfg, "default", nil)
		seated := func(run *App) bool {
			bots := run.ctx.SessionCtl.BotSummary()
			return strings.Contains(bots, "slot") && !strings.Contains(bots, "joining")
		}
		waitForCursors(t, host, 2+len(bots))
		left := places(host, everyone)
		hold := func(on bool) { // settled, since a held run takes no tick to dispatch its end in
			host.world.RunSafe(func() { host.ctx.PushLocal(event.EventGameHoldRequest, &event.GamePausePayload{Paused: on}) })
			host.Settle()
		}
		if held {
			id := guest.membership.LocalParticipant()
			// The hold is the host's to stand in: a guest behind it may be carried past it.
			waitUntil(t, func() bool { return seated(guest) }, "the guest's bot seated")
			hold(true)
			waitUntil(t, func() bool { return host.Context().TimeCtl.Held() }, "the host standing held")
			leave()
			waitUntil(t, func() bool { return slices.Contains(departing(host), id) }, "the held host crossing the lost guest out")
		} else {
			leave()
			waitForWraiths(t, host, 1+len(bots))
		}

		back, _ := driveRun(t, "bot", cfg, "default", nil)
		if held {
			waitUntil(t, func() bool { return back.Context().TimeCtl.Held() && len(departing(host)) == 0 }, "the guest taken back held")
			if seated(back) {
				t.Fatalf("under the hold the guest's bot is seated already: %s", back.ctx.SessionCtl.BotSummary())
			}
			hold(false)
		}
		waitUntil(t, func() bool { return seated(back) }, "the guest's bots seated again")
		waitForWraiths(t, host, 0)
		if got := places(host, everyone); !maps.Equal(got, left) {
			t.Fatalf("held %v: after coming back the session holds %v (entity, participant by slot), want the places it left, %v", held, got, left)
		}
	}
}

// TestALateSurvivorsPlaceIsGivenBackWithItsBots: the places the floor took from a
// survivor and its bot, Wraiths on the host, are given back when its report reaches
// the host late, as a key's return gives them back, and the host holds the places
// it had. The survivor's own world is not read: the host closed its link as it sent
// it away, so what it holds from there on is a run's that plays on alone.
func TestALateSurvivorsPlaceIsGivenBackWithItsBots(t *testing.T) {
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	injectExCommand(t, host, "god") // an idle host's defeat starts a game over, its entities with it
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	stopTicks := tickInBackground(host)
	t.Cleanup(func() { stopTicks(); host.Close() })
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr(),
		Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 3)
	waitForCursors(t, guest, 3)
	before := places(host, everyone)
	local := link.PeerID(host.membership.LocalParticipant())
	var survivor []network.RosterEntry
	for _, p := range host.instance().WorldRoster() {
		if p.ID != local && p.Holder == 0 {
			survivor = append(survivor, p)
		}
	}
	// As the floor sends away a survivor that reported nothing, its bot with it.
	host.membership.CrossDepartures(survivor)
	waitForWraiths(t, host, 2)
	// As its late report gives the places back.
	if !host.membership.CrossReturn(survivor[0].ID, false) {
		t.Fatal("the late survivor's place is not given back")
	}
	waitForWraiths(t, host, 0)
	if got := places(host, everyone); !maps.Equal(got, before) {
		t.Fatalf("given back, the session holds %v (entity, participant by slot), want the places it had, %v", got, before)
	}
}

func TestAnInheritedSessionSeatsBotsWithoutReplacingItsExistingLinks(t *testing.T) {
	host := mustHeadless(t, fixtureSeed, BotWidth, BotHeight)
	tickUntilCursor(t, host)
	hostMigrating(t, host)
	stopTicks := tickInBackground(host)
	stop := func() { stopTicks(); host.Close() }
	t.Cleanup(stop)
	holder, _ := driveBot(t, Config{Membership: Membership{JoinAddress: host.HostAddr(),
		Bots: []string{DefaultBotGraph}}, Play: takingOver()}, DefaultBotGraph, nil)
	waitForCursors(t, host, 3)
	waitForCursors(t, holder, 3)
	port := portOf(t, holder)
	for deadline := time.Now().Add(socketWait); port.PeerCount() != 2 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if port.PeerCount() != 2 {
		t.Fatal("the holder has no warm link to its bot")
	}
	// The seat's cursor and its link stand before its run is listed
	var kept *seatRun
	for deadline := time.Now().Add(socketWait); kept == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		kept = seatRunOf(holder)
	}
	if kept == nil {
		t.Fatal("the holder plays no run for its bot")
	}
	stop()
	for deadline := time.Now().Add(socketWait); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if holder.authority.Holder() == holder.authority.Local() && !holder.authority.Migrating() {
			break
		}
	}
	if holder.authority.Holder() != holder.authority.Local() {
		t.Fatal("the guest did not inherit the session")
	}
	waitForWraiths(t, holder, 1)
	// Through the session control `:bot add` calls rather than typed: the holder's own
	// bot types as well, and a mode it switched to would swallow the command.
	var err error
	holder.world.RunSafe(func() { err = holder.ctx.SessionCtl.AddBot("2:default") })
	if err != nil {
		t.Fatalf("adding bots: %v", err)
	}
	waitForCursors(t, holder, 5)
	holder.seatRunsMu.Lock()
	playing := slices.Contains(holder.seatRuns, kept)
	holder.seatRunsMu.Unlock()
	if !playing {
		t.Fatal("the holder's existing bot was replaced during migration")
	}
}

func TestBotReplayEndsAtTheRecordedSimulationBoundary(t *testing.T) {
	capture := journal.NewCapture()
	source, _ := playBot(t, "default", fixtureSeed, 1100, capture)
	// Quiet trailing ticks must replay too, without running the bot again.
	source.Tick(7)
	want := source.Position()
	source.Close()
	cfg, err := ConfigFromAnchor(capture.Anchors()[0])
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewHeadless(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	end := capture.End()
	d, err := newReplayDriver(a, journal.Set{Records: capture.Records(), Captures: capture.Captures(), End: &end}.Stream())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RunAll(); err != nil {
		t.Fatal(err)
	}
	if got := a.Position(); got.Run != want.Run || got.Tick != want.Tick {
		t.Fatalf("replay stopped at %v, recorded %v", got, want)
	}
	for range 10 {
		if more, err := d.Step(); more || err != nil {
			t.Fatalf("finished replay continued: %v %v", more, err)
		}
	}
	if got := a.Position(); got.Run != want.Run || got.Tick != want.Tick {
		t.Fatalf("replay advanced to %v", got)
	}
}

func TestHostDropsOneBotOrItsWholeHolderGroup(t *testing.T) {
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr,
		Bots: []string{DefaultBotGraph}}}, DefaultBotGraph, nil)
	waitForCursors(t, host, 2)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr,
		Bots: []string{DefaultBotGraph, DefaultBotGraph}}}, DefaultBotGraph, nil)
	waitForCursors(t, host, 5)
	waitForCursors(t, guest, 5)
	holder := guest.membership.LocalParticipant()
	var guestSlot, botSlot int
	host.world.RunSafe(func() {
		for _, p := range host.ctx.SessionCtl.Participants() {
			c, _ := host.world.Components.Cursor.GetComponent(p.Entity)
			if c.PeerID == holder {
				guestSlot = int(p.Slot)
			}
			if c.Holder == holder {
				botSlot = int(p.Slot)
			}
		}
	})
	if botSlot == 0 || guestSlot == 0 {
		t.Fatal("guest bot ownership absent from the host roster")
	}
	guest.world.RunSafe(func() {
		if err := guest.ctx.SessionCtl.DropPlayer(0); err == nil {
			t.Error("guest dropped the host")
		}
	})
	host.world.RunSafe(func() {
		if err := host.ctx.SessionCtl.DropBot(botSlot); err != nil {
			t.Fatal(err)
		}
	})
	waitForCursors(t, host, 4)
	waitForCursors(t, guest, 4)
	if guest.membership.Dismissed() {
		t.Fatal("dropping one bot dismissed its holder")
	}
	host.world.RunSafe(func() {
		if err := host.ctx.SessionCtl.DropPlayer(guestSlot); err != nil {
			t.Fatal(err)
		}
	})
	waitForCursors(t, host, 2)
	for deadline := time.Now().Add(socketWait); !guest.membership.Dismissed() && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if !guest.membership.Dismissed() {
		t.Fatal("dropped guest did not receive dismissal")
	}
}

func TestBotInputPreservesOperatorFeedback(t *testing.T) {
	a, _ := playBot(t, DefaultBotGraph, fixtureSeed, 10, nil)
	defer a.Close()
	g, err := membership.LoadBotGraph(a.cfg.Resources, a.scenario, DefaultBotGraph)
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(a, a.ctx, g, a.Seed(), 0)
	if err != nil {
		t.Fatal(err)
	}
	a.ctx.SetLastCommand(":bot")
	a.ctx.SetStatusMessage("Bots joined", parameter.StatusNotice)
	for range 30 {
		if more, err := d.Step(); !more || err != nil {
			t.Fatal(err)
		}
	}
	if a.ctx.GetStatusMessage() != "Bots joined" || a.ctx.GetLastCommand() != ":bot" {
		t.Fatalf("bot replaced operator feedback: %q / %q", a.ctx.GetStatusMessage(), a.ctx.GetLastCommand())
	}
}

func TestHostAndBotsLeavingPreservesTheSurvivingSession(t *testing.T) {
	addr := freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true,
		Bots: []string{DefaultBotGraph}}}, DefaultBotGraph, nil)
	waitForCursors(t, host, 2)
	successor, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr,
		Bots: []string{DefaultBotGraph}}, Play: takingOver()}, DefaultBotGraph, nil)
	other, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}}, DefaultBotGraph, nil)
	for _, a := range []*App{host, successor, other} {
		waitForCursors(t, a, 5)
	}
	port := portOf(t, other)
	id := successor.membership.LocalParticipant()
	for deadline := time.Now().Add(socketWait); !port.Connected(id) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if !port.Connected(id) {
		t.Fatal("survivors have no succession link")
	}
	leave()
	for _, a := range []*App{successor, other} {
		waitForWraiths(t, a, 2)
		for deadline := time.Now().Add(socketWait); (uint32(a.authority.Holder()) != id || a.authority.Migrating()) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		}
		if uint32(a.authority.Holder()) != id || membership.ForkCell(a.world).Load() {
			t.Fatal("survivors split after the host group left")
		}
	}
}

// waitListening waits for a run to bind an address it was told to.
func waitListening(t *testing.T, addr string) {
	t.Helper()
	for deadline := time.Now().Add(socketWait); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if conn, err := net.Dial("tcp", addr); err == nil {
			_ = conn.Close()
			return
		}
	}
	t.Fatalf("nothing listens at %s", addr)
}

// cursorOf is the cursor a participant drives, as another instance holds it.
func cursorOf(t *testing.T, a *App, participant uint32) core.Entity {
	t.Helper()
	roster := a.instance().WorldRoster()
	i := slices.IndexFunc(roster, func(e network.RosterEntry) bool { return uint32(e.ID) == participant })
	if i < 0 {
		t.Fatalf("participant %d is not in the roster %+v", participant, roster)
	}
	var e core.Entity
	a.world.RunSafe(func() { e = a.world.Resources.Player.Slot(roster[i].Slot) })
	return e
}

// waitForMotion waits for a cursor to move on an instance that does not drive it.
func waitForMotion(t *testing.T, a *App, e core.Entity, what string) {
	t.Helper()
	first := cursorPosition(a, e)
	for deadline := time.Now().Add(socketWait); cursorPosition(a, e) == first; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never moved", what)
		}
	}
}

// TestAPersonJoinsThroughARelayingGuest: a participant that cannot reach the host
// joins at a guest's -relay address as an independent player, and plays through
// it: its artifacts reach the authority on the guest's link and the authority's
// reach it back.
func TestAPersonJoinsThroughARelayingGuest(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relayAddr := freeAddress(t)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr}}, "default", nil)
	waitForCursors(t, host, 3)
	waitListening(t, relayAddr)
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr}}, "default", nil)
	for _, a := range []*App{host, relay, person} {
		waitForCursors(t, a, 4)
	}
	id := person.membership.LocalParticipant()
	roster := host.instance().WorldRoster()
	if i := slices.IndexFunc(roster, func(e network.RosterEntry) bool { return uint32(e.ID) == id }); i < 0 || roster[i].Holder != 0 {
		t.Fatalf("the host holds the relayed person as %+v, want an independent participant", roster)
	}
	if h, r, p := host.membership.SessionTransport().PeerCount(), relay.membership.SessionTransport().PeerCount(),
		person.membership.SessionTransport().PeerCount(); h != 2 || r != 2 || p != 1 {
		t.Fatalf("the host holds %d links, the relay %d and the person %d, want 2, 2 and 1", h, r, p)
	}
	waitForMotion(t, host, cursorOf(t, host, id), "the relayed person's cursor on the host")
	waitForMotion(t, person, cursorOf(t, person, host.membership.LocalParticipant()), "the host's cursor on the relayed person")
}

// TestARunBehindARelaySeatsItsBotsAndRelaysForOthers: a run that joined at a guest's
// -relay door holds no link to the host, and the person at its own -relay door and
// that person's bot are admitted all the same, each asked for up the relays
// between, and play through them.
func TestARunBehindARelaySeatsItsBotsAndRelaysForOthers(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr, relayAddr, deepAddr := freeAddress(t), freeAddress(t), freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr}}, "default", nil)
	waitForCursors(t, host, 3)
	waitListening(t, relayAddr)
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr, RelayAddress: deepAddr}}, "default", nil)
	waitForCursors(t, host, 4)
	waitListening(t, deepAddr)
	deep, _ := driveBot(t, Config{Membership: Membership{JoinAddress: deepAddr, Bots: []string{"default"}}}, "default", nil)
	for _, a := range []*App{host, relay, person, deep} {
		waitForCursors(t, a, 6)
	}
	did := deep.membership.LocalParticipant()
	held := map[uint32][]uint32{}
	for _, e := range host.instance().WorldRoster() {
		held[uint32(e.Holder)] = append(held[uint32(e.Holder)], uint32(e.ID))
	}
	if len(held[0]) != 4 || len(held[did]) != 1 {
		t.Fatalf("the host holds %v by holder; want four independent participants and a bot of %d", held, did)
	}
	// A seat whose join a loaded machine refused as behind dials again in a moment,
	// its cursor a Wraith meanwhile: its link is waited for.
	waitUntil(t, func() bool {
		for _, a := range []*App{host, relay, person, deep} {
			if a.membership.SessionTransport().PeerCount() != 2 {
				return false
			}
		}
		return true
	}, "two links each on the host, the relay, the person and the one behind it")
	waitForMotion(t, host, cursorOf(t, host, held[did][0]), "the bot of a person two relays from the host, on the host")
	waitForMotion(t, deep, cursorOf(t, deep, host.membership.LocalParticipant()), "the host's cursor two relays away")
}

// TestARelayedStepNamesNobodyTheHostHoldsALinkTo: a step passed on names the relay
// that asked, and the host takes none naming a participant it holds a link to,
// which asks for itself: a guest retiring another guest's bot in its name retires
// nobody.
func TestARelayedStepNamesNobodyTheHostHoldsALinkTo(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	holder, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 4)
	other, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}}, "default", nil)
	waitForCursors(t, host, 5)
	hid := link.PeerID(holder.membership.LocalParticipant())
	roster := host.instance().WorldRoster()
	i := slices.IndexFunc(roster, func(e network.RosterEntry) bool { return e.Holder == hid })
	if i < 0 {
		t.Fatalf("the host's roster holds no bot of participant %d: %+v", hid, roster)
	}
	step, err := json.Marshal(network.RelayJoin{Step: network.RelayAbandon, Leaf: roster[i].ID, Path: []link.PeerID{hid}})
	if err != nil {
		t.Fatal(err)
	}
	if !other.membership.SessionTransport().Send(host.membership.LocalParticipant(), uint8(network.MsgRelayJoin), step) {
		t.Fatal("the guest's step did not go out to its host")
	}
	at := host.Position()
	waitUntil(t, func() bool {
		p := host.Position()
		return p.Run != at.Run || p.Tick >= at.Tick+2*parameter.NetworkApplyHorizonTicks
	},
		"the ticks a dismissal would land in")
	if now := host.instance().WorldRoster(); !slices.ContainsFunc(now, func(e network.RosterEntry) bool { return e.ID == roster[i].ID && !e.Away }) {
		t.Fatalf("a guest retired another guest's bot, participant %d, in that guest's name: %+v", roster[i].ID, now)
	}
}

// TestAPersonFindsAnotherPathWhenItsRelayLeaves: left with no link, a relayed
// participant walks the chain to another guest whose player relays for others,
// which carries its artifacts from then on; the session goes on with its relay's
// cursor waiting as a Wraith.
func TestAPersonFindsAnotherPathWhenItsRelayLeaves(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relayAddr := freeAddress(t)
	relay, leave := driveBot(t, Config{Membership: Membership{JoinAddress: addr,
		RelayAddress: relayAddr}, Play: takingOver()}, "default", nil)
	waitForCursors(t, host, 3)
	other, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}, Play: takingOver()}, "default", nil)
	other.ctx.Relaying.Store(true)
	waitForCursors(t, host, 4)
	waitListening(t, relayAddr)
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr}}, "default", nil)
	for _, a := range []*App{host, relay, other, person} {
		waitForCursors(t, a, 5)
	}
	id := person.membership.LocalParticipant()
	if p := person.membership.SessionTransport().PeerCount(); p != 1 {
		t.Fatalf("the person holds %d links before its relay leaves, want its relay alone", p)
	}

	leave()
	for _, a := range []*App{host, other, person} {
		waitForWraiths(t, a, 1)
	}
	waitForMotion(t, host, cursorOf(t, host, id), "the relayed person's cursor on the host after its relay left")
	if o, p := other.membership.SessionTransport().PeerCount(), person.membership.SessionTransport().PeerCount(); o != 2 || p != 1 {
		t.Fatalf("the other guest holds %d links and the person %d, want the person behind the other guest", o, p)
	}
}

// TestAPersonBehindARelayReachesTheHostThatTookOver: a relayed person follows the
// guest that took the session over through its relay when its walk's dial of that
// guest did not go through, then dials it at its chain address and plays on a link
// of its own, the relay letting it go.
func TestAPersonBehindARelayReachesTheHostThatTookOver(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	next, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr,
		ListenAddress: freeAddress(t)}}, "default", nil)
	waitForCursors(t, host, 3)
	relayAddr := freeAddress(t)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr,
		ListenAddress: freeAddress(t)}}, "default", nil)
	waitForCursors(t, host, 4)
	waitListening(t, relayAddr)
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr}}, "default", nil)
	for _, a := range []*App{host, next, relay, person} {
		waitForCursors(t, a, 5)
	}
	id, nextID := person.membership.LocalParticipant(), link.PeerID(next.membership.LocalParticipant())
	waitUntil(t, func() bool { return person.membership.SessionTransport().PeerCount() == 2 }, "the person's early link to the next host")

	// The person's chain names the next host where nothing answers and its early link
	// there drops, which is what a walk whose dial does not go through holds; the record
	// it follows brings the address. The host's own next list, of the count of that one,
	// has everyone else pass it over.
	chain := person.authority.Chain()
	for i := range chain {
		if chain[i].ID == nextID {
			chain[i].Addr = "127.0.0.1:1"
		}
	}
	held, named := authorityOf(person), ""
	for count := uint64(1); named != "127.0.0.1:1"; count++ {
		body, err := network.EncodePeerList(network.PeerListRecord{Term: held.Term, Authority: held.Authority, Count: count, Chain: chain}.
			Sign(host.membership.LocalKey()))
		if err != nil {
			t.Fatal(err)
		}
		person.authority.Receive(uint8(network.MsgPeerList), relay.membership.LocalParticipant(), body)
		if named, _ = person.authority.Chain().Lookup(nextID); count > 1<<10 {
			t.Fatalf("the person's chain names the next host at %q, want the address nothing answers at", named)
		}
	}
	host.authority.PublishChain()
	if !person.instance().DropParticipant(uint32(nextID)) {
		t.Fatal("the person's early link to the next host would not drop")
	}
	waitUntil(t, func() bool { return person.membership.SessionTransport().PeerCount() == 1 }, "the person on its relay's link alone")
	// What that link brought is read while the next host's own stands, off which it heeds none
	waitUntil(t, func() bool { return !next.membership.SessionTransport().(engine.PeerDialingPort).Connected(id) }, "the next host seeing that link close")
	read := next.Position().Tick + 2
	waitUntil(t, func() bool { return next.Position().Tick >= read }, "the next host past what that link brought")

	leave() // the host and its bot go
	for _, a := range []*App{next, relay, person} {
		waitForWraiths(t, a, 2)
	}
	waitUntil(t, func() bool {
		r := authorityOf(person)
		return r.Authority == nextID && !r.Migrating
	}, "the person following the guest that took over")
	waitUntil(t, func() bool { return person.membership.SessionTransport().PeerCount() == 2 }, "the person's own link to its host")
	waitUntil(t, func() bool { return !slices.Contains(downstreamOf(relay), id) }, "the relay letting the person go")
	waitForMotion(t, next, cursorOf(t, next, id), "the person's cursor on the host it reached")
	if p := person.membership.SessionTransport().PeerCount(); p != 2 {
		t.Fatalf("the person holds %d links, want its relay and its host", p)
	}
}

// TestAPersonRedialsItsRelayWhenTheLinkDrops: a relayed person whose link to its
// relay drops, the relay still running, redials the relay's door before it walks the
// chain, as a guest redials the host it lost, and is admitted back into its own
// place through it.
func TestAPersonRedialsItsRelayWhenTheLinkDrops(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relayAddr := freeAddress(t)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr}}, "default", nil)
	waitForCursors(t, host, 3)
	waitListening(t, relayAddr)
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr}}, "default", nil)
	for _, a := range []*App{host, relay, person} {
		waitForCursors(t, a, 4)
	}
	id, relayID := person.membership.LocalParticipant(), link.PeerID(relay.membership.LocalParticipant())
	person.World().RunSafe(func() { person.cfg.Mode = ModePlay }) // the mode whose loop takes a rejoin on
	if !relay.instance().DropParticipant(id) {
		t.Fatal("the person's link would not drop")
	}
	// Its own place is the one its key holds, and the redial replaces the run only
	// with the dial that took it back by that key.
	var req *restartRequest
	waitUntil(t, func() bool { req = person.restart.Load(); return req != nil }, "the person admitted back through its relay")
	if req.Dialed == nil || uint32(req.Dialed.Offer().Assigned) != id ||
		req.Dialed.Offer().Relay != relayID || req.Notice != "Relay connection restored" {
		t.Fatalf("the person was not admitted back into its own place through its relay: %+v", req)
	}
	req.Dialed.Abandon(errors.New("the test is over"))
}

// playThrough plays cfg as Run does, each run that replaces another included, until the
// test ends.
func playThrough(t *testing.T, cfg Config) {
	t.Helper()
	screen := &awayScreen{framePresentation: framePresentation{w: 60, h: 24}, events: make(chan terminal.Event, 1)}
	cfg.Mode, cfg.Resources, cfg.Seed, cfg.AudioBackend, cfg.Play = ModePlay, resource.Options{Embedded: true}, fixtureSeed, "null", paths.DefaultPlay()
	cfg.Play.Wait = false
	run := runConfig{Config: cfg, host: Host{Presentation: screen}}
	run.wiring.membership.Places = membership.NewPlaceKeeper(&keptPlaces{})
	ended := make(chan error, 1)
	go func() {
		next, err := runScenario(run, false)
		for err == nil && next != nil {
			run, _ = run.restarted(next)
			next, err = runScenario(run, next.Rejoin)
		}
		ended <- err
	}()
	t.Cleanup(func() {
		screen.events <- terminal.Event{Type: terminal.EventClosed}
		if err := <-ended; err != nil {
			t.Errorf("a player's run ended on %v", err)
		}
	})
}

// TestARelaysOwnBlipCostsNobodyBehindItTheSession: a relay whose own link to a living host
// dropped comes back on another run, which closes its links and serves the same door. The
// person behind it redials that door into the place it had, whether the session migrates or
// not, and its host, which has yet to miss it, gives that place up on its key.
func TestARelaysOwnBlipCostsNobodyBehindItTheSession(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines, the hosts at real time.
	const relaySlot, personSlot = 2, 3 // behind the host and its bot
	var hosts []*App
	for _, migrate := range []bool{false, true} {
		addr, door := freeAddress(t), freeAddress(t)
		host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: migrate, Bots: []string{"default"}}}, "default", nil)
		waitForCursors(t, host, 2)
		playThrough(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: door}})
		waitListening(t, door)
		playThrough(t, Config{Membership: Membership{JoinAddress: door}})
		waitForCursors(t, host, 4)
		hosts = append(hosts, host)
	}
	for _, host := range hosts {
		roster := host.instance().WorldRoster()
		if i := slices.IndexFunc(roster, func(p network.RosterEntry) bool { return p.Slot == relaySlot }); i < 0 || !portOf(t, host).Disconnect(uint32(roster[i].ID)) {
			t.Fatalf("no relay's link to drop at the host of %+v", roster)
		}
	}
	gone := make([]bool, len(hosts))
	waitUntil(t, func() bool {
		back := true
		for i, host := range hosts {
			gone[i] = gone[i] || wraithIn(host, personSlot)
			back = back && gone[i] && !wraithIn(host, relaySlot) && !wraithIn(host, personSlot)
		}
		return back
	}, "each relay back in its place and the person behind it, given up and taken back")
	for _, host := range hosts {
		if links := portOf(t, host).PeerCount(); links != 2 {
			t.Fatalf("back in their places over %d links to the host; want its bot's and the relay's, the person behind that", links)
		}
	}
}

// TestAForkWithNoLoopTakesNobodyBackAtItsDoor: a script's run whose pinned host leaves
// plays its fork on in no session of its own, so its -relay door turns the person it
// relayed away for good, whose redial ends on that, rather than have it ask again.
func TestAForkWithNoLoopTakesNobodyBackAtItsDoor(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr, relayAddr := freeAddress(t), freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relay, _ := driveRun(t, "script", runConfig{Config: Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr}}}, "default", nil)
	waitListening(t, relayAddr)
	store := &keptPlaces{}
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr, PlaceStore: store}}, "default", nil)
	waitForCursors(t, relay, 4)
	leave()
	waitUntil(t, func() bool { return membership.ForkCell(relay.world).Load() }, "the relay forked")
	waitUntil(t, func() bool { return person.membership.SessionTransport().PeerCount() == 0 }, "the person's link closed")
	pending, _, err := dialOnce(relayAddr, store.key(t))
	if pending != nil {
		_ = pending.Close()
	}
	if network.RetryOf(err) != network.RetryNever {
		t.Fatalf("the person's key at the fork's door was answered %v; want it turned away for good", err)
	}
}

// TestARelayDoorAdmitsAsTheHostOnceItsRunHosts: a guest's -relay door, which asks
// the authority for every join it relays, admits as the host's door does once that
// guest took the session over, into the term it holds, rather than turning every
// dial away as the session changing hands.
func TestARelayDoorAdmitsAsTheHostOnceItsRunHosts(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, leave := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relayAddr := freeAddress(t)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr,
		ListenAddress: freeAddress(t)}}, "default", nil)
	waitForCursors(t, host, 3)
	waitListening(t, relayAddr)
	id := link.PeerID(relay.membership.LocalParticipant())
	waitUntil(t, func() bool { return len(relay.authority.Chain()) == 1 }, "the relay in the chain")

	leave() // the host and its bot go
	waitUntil(t, func() bool {
		r := authorityOf(relay)
		return r.Authority == id && !r.Migrating && !relay.Context().TimeCtl.Held()
	}, "the relay taking the session over and playing on")
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr}}, "default", nil)
	if got := authorityOf(person); got.Authority != id || got.Term != network.FirstTerm+1 {
		t.Fatalf("a player that joined at the successor's relay door holds %+v; want participant %d's term, %d", got, id, network.FirstTerm+1)
	}
	if through := relayOf(person); through != 0 || person.membership.SessionTransport().PeerCount() != 1 {
		t.Fatalf("the player joined through participant %d holding %d links; want the host's own guest",
			through, person.membership.SessionTransport().PeerCount())
	}
	waitForCursors(t, relay, 4) // the first host and its bot wait as Wraiths
	waitForMotion(t, relay, cursorOf(t, relay, person.membership.LocalParticipant()), "the player's cursor on the host that admitted it")
}

// TestADroppedGuestRejoinsThroughARelayingPeer: a guest whose own link to a live
// host dropped, and whose redial cannot reach that host, rejoins by its key through a
// candidate its chain names, at another host than it joined by, relaying for others,
// whose own port takes the join as a -relay door does, and is admitted back into its
// own place behind it.
func TestADroppedGuestRejoinsThroughARelayingPeer(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	peer, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr,
		ListenAddress: freeAddress(t)}}, "default", nil)
	peer.ctx.Relaying.Store(true)
	waitForCursors(t, host, 3)
	joined := strings.Replace(addr, "127.0.0.1", "localhost", 1)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: joined}}, "default", nil)
	for _, a := range []*App{host, peer, guest} {
		waitForCursors(t, a, 4)
	}
	id, peerID := guest.membership.LocalParticipant(), link.PeerID(peer.membership.LocalParticipant())
	hostID := link.PeerID(host.membership.LocalParticipant())
	waitUntil(t, func() bool { _, ok := guest.authority.Chain().Lookup(peerID); return ok }, "the relaying peer in the guest's chain")
	// The host's door is where nothing answers, as a host this guest alone cannot
	// reach is; the mode is the one whose loop takes a rejoin.
	guest.World().RunSafe(func() { guest.cfg.Mode, guest.cfg.Membership.JoinAddress = ModePlay, "127.0.0.1:1" })
	if !host.instance().DropParticipant(id) {
		t.Fatal("the guest's link would not drop")
	}
	var req *restartRequest
	waitUntil(t, func() bool { req = guest.restart.Load(); return req != nil }, "the guest taken back through the relaying peer")
	if req.Dialed == nil || uint32(req.Dialed.Offer().Assigned) != id ||
		req.Dialed.Offer().Relay != peerID || req.Dialed.Offer().Host != hostID {
		t.Fatalf("the guest was not taken back into its own place through the relaying peer: %+v", req)
	}
	req.Dialed.Abandon(errors.New("the test is over"))
}

// TestADroppedGuestRejoinsAtACandidatesDoor: a relay's door is named in the chain
// every participant holds, completed by the host from the relay's own connection or
// the link its router gave it, and a guest whose redial cannot reach its host rejoins
// there, by the name that link carries, before the candidate's port, which, its player
// not relaying for others, would refuse it.
func TestADroppedGuestRejoinsAtACandidatesDoor(t *testing.T) {
	t.Run("bound", func(t *testing.T) { rejoinAtADoor(t, freeAddress(t)) })
	t.Run("routed", func(t *testing.T) {
		router, _ := routerStandIn(t, "vifs://")
		rejoinAtADoor(t, "vifs://"+router)
	})
}

func rejoinAtADoor(t *testing.T, relay string) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	peer, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relay,
		ListenAddress: freeAddress(t)}}, "default", nil)
	waitForCursors(t, host, 3)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}}, "default", nil)
	for _, a := range []*App{host, peer, guest} {
		waitForCursors(t, a, 4)
	}
	id, peerID := guest.membership.LocalParticipant(), link.PeerID(peer.membership.LocalParticipant())
	var door string
	for _, a := range []*App{host, guest} {
		waitUntil(t, func() bool {
			var ok bool
			door, ok = a.authority.Chain().Door(peerID)
			return ok && strings.HasPrefix(door, relay)
		}, fmt.Sprintf("participant %d's chain naming the relay's door", a.membership.LocalParticipant()))
	}
	if !strings.Contains(host.SessionSummary(), "relaying at "+door) {
		t.Fatalf(":session on the host reads %q; want the door named", host.SessionSummary())
	}
	guest.World().RunSafe(func() { guest.cfg.Mode, guest.cfg.Membership.JoinAddress = ModePlay, "127.0.0.1:1" })
	if !host.instance().DropParticipant(id) {
		t.Fatal("the guest's link would not drop")
	}
	var req *restartRequest
	waitUntil(t, func() bool { req = guest.restart.Load(); return req != nil }, "the guest taken back at the relay's door")
	if req.Dialed == nil || uint32(req.Dialed.Offer().Assigned) != id || req.Dialed.Offer().Relay != peerID {
		t.Fatalf("the guest was not taken back into its own place at the relay's door: %+v", req)
	}
	req.Dialed.Abandon(errors.New("the test is over"))
}

// waitUntil waits for a running session to reach a state, a socket deadline away.
func waitUntil(t *testing.T, done func() bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(socketWait); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s", what, socketWait)
		}
	}
}

// relayOf is the participant a's session goes through, as its network resource names
// it to the barrier: zero for a run linked to its host itself.
func relayOf(a *App) (through link.PeerID) {
	a.World().RunSafe(func() { through = link.PeerID(a.world.Resources.Network.Relay) })
	return through
}

// downstreamOf is the participants an instance passes the authority's artifacts to.
func downstreamOf(a *App) (out []uint32) {
	a.World().RunSafe(func() {
		for _, sys := range a.World().Systems() {
			if d, ok := sys.(interface{ Downstream() []uint32 }); ok {
				out = d.Downstream()
			}
		}
	})
	return out
}

// TestARelayedPersonsOwnAddressReachesTheSession: a person that joins through a
// relay and names its own -listen address is admitted, and the chain that carries
// that address reaches the relay. The host notes the address under the world lock,
// as it takes every relayed step, so the chain goes out between two ticks.
func TestARelayedPersonsOwnAddressReachesTheSession(t *testing.T) {
	// Not parallel: real sockets against wall-clock deadlines.
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Migrate: true, Bots: []string{"default"}}}, "default", nil)
	waitForCursors(t, host, 2)
	relayAddr := freeAddress(t)
	relay, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr, RelayAddress: relayAddr}}, "default", nil)
	waitForCursors(t, host, 3)
	waitListening(t, relayAddr)
	person, _ := driveBot(t, Config{Membership: Membership{JoinAddress: relayAddr,
		ListenAddress: freeAddress(t)}}, "default", nil)
	id, want := link.PeerID(person.membership.LocalParticipant()), person.reach.DeclaredAddr()
	if want == "" {
		t.Fatal("the relayed person declared no address")
	}
	got := ""
	for deadline := time.Now().Add(socketWait); got != want && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		got, _ = relay.authority.Chain().Lookup(id)
	}
	if got != want {
		t.Fatalf("the relay's chain names the relayed person at %q, want %q", got, want)
	}
	for _, a := range []*App{host, relay, person} {
		waitForCursors(t, a, 4)
	}
}

// TestABotsPressHoldsUntilItLetsGo: a bot's instance takes its keys as releasing,
// so a press of a captured key holds for the ticks its graph asked and a tap lets go
// at once, each let go rather than lost, and its slot crosses as releasing.
func TestABotsPressHoldsUntilItLetsGo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeOffMapScenario(t, root)
	a, err := NewHeadless(Config{Seed: 0xF103, Width: 80, Height: 24, Resources: resource.Options{Dir: root, Scenario: "keys"}})
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()
	tickUntilCursor(t, a)
	g, err := bot.ParseGraph("holds", []byte(`
[bot]
actions_per_second = 1000

[regions.play]
initial = "Play"

[states.Play]
on_enter = [
    { action = "Intent", payload = { name = "press", char = "1", hold = 4 } },
    { action = "Intent", payload = { name = "press", char = "2" } },
]
`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := bot.NewDriver(a, a.ctx, g, a.Seed(), a.membership.LocalParticipant())
	if err != nil {
		t.Fatal(err)
	}
	// The graph reads no events, so this tap may stand in for the driver's own
	var got []string
	start := a.world.Resources.Game.State.GetGameTicks()
	a.SetDispatchTap(func(ev event.GameEvent) {
		switch p := ev.Payload.(type) {
		case *event.InputPayload:
			if ev.Type == event.EventInputPressed || ev.Type == event.EventInputReleased {
				got = append(got, fmt.Sprintf("%s %s +%d lost=%v", event.GetEventName(ev.Type), p.Key, p.Tick-start, p.Lost))
			}
		case *event.InputReportPayload:
			got = append(got, fmt.Sprintf("report slot %d releases=%v", p.Slot, p.Releases))
		}
	})
	for range 8 {
		if more, err := d.Step(); !more || err != nil {
			t.Fatalf("more %v, err %v", more, err)
		}
	}
	want := []string{"EventInputPressed 1 +0 lost=false", "EventInputPressed 2 +0 lost=false",
		"EventInputReleased 2 +0 lost=false", "report slot 0 releases=true", "EventInputReleased 1 +4 lost=false"}
	if !slices.Equal(got, want) {
		t.Fatalf("crossed %q, want %q", got, want)
	}
}

// TestADroppedPersonPlaysOnAloneAndStaysOut: a person the host drops leaves the
// session as :leave would, told why, rather than starting over, and the key it
// held its place under is refused at the door for good, where a fresh key is not.
func TestADroppedPersonPlaysOnAloneAndStaysOut(t *testing.T) {
	addr := freeAddress(t)
	host, _ := driveBot(t, Config{Membership: Membership{HostAddress: addr, Bots: []string{DefaultBotGraph}}}, DefaultBotGraph, nil)
	waitForCursors(t, host, 2)
	guest, _ := driveBot(t, Config{Membership: Membership{JoinAddress: addr}}, DefaultBotGraph, nil)
	waitForCursors(t, host, 3)
	waitForCursors(t, guest, 3)
	id, dropped := guest.membership.LocalParticipant(), guest.membership.LocalKey()
	var slot int
	host.world.RunSafe(func() {
		for _, p := range host.ctx.SessionCtl.Participants() {
			if c, _ := host.world.Components.Cursor.GetComponent(p.Entity); c.PeerID == id {
				slot = int(p.Slot)
			}
		}
	})
	guest.World().RunSafe(func() { guest.cfg.Mode = ModePlay }) // the mode whose run a drop leaves playing
	host.world.RunSafe(func() {
		if err := host.ctx.SessionCtl.DropPlayer(slot); err != nil {
			t.Fatal(err)
		}
	})
	waitUntil(t, func() bool { return guest.membership.Leaving() || guest.membership.Dismissed() }, "the dropped guest to react")
	if guest.membership.Dismissed() || !guest.membership.Dropped() {
		t.Fatalf("a dropped person was dismissed (%v) rather than left playing (dropped %v)", guest.membership.Dismissed(), guest.membership.Dropped())
	}
	waitForCursors(t, host, 2)
	cfg := network.DebugConfig(link.RolePeer, "")
	cfg.Keys = []network.Key{dropped}
	if _, _, err := network.DialSession(addr, cfg); !errors.Is(err, &network.Refusal{Code: network.RefusalDropped}) {
		t.Fatalf("the dropped key dialed again: %v", err)
	}
	cfg.Keys = nil
	pending, _, err := network.DialSession(addr, cfg)
	if err != nil {
		t.Fatalf("a fresh key was refused: %v", err)
	}
	_ = pending.Close()
}
