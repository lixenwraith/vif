package membership

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// TestASeatTakesOnlyTheGameItsWorldWasBuiltOn: a press seats its run in the game its
// world was built on, at whatever tick that game has reached: the seed, the session
// counter and the scenario its anchor named, reached through the same relay, under
// the same authority. Any one of them moved is another game, which a retry builds a
// world for.
func TestASeatTakesOnlyTheGameItsWorldWasBuiltOn(t *testing.T) {
	t.Parallel()
	built := network.SessionOffer{Relay: 3, Anchor: event.JoinAnchor{Anchor: event.JournalAnchor{
		Seed: 0x3036, Session: 2, ScenarioDigest: "sha256:0a0a", Tick: 40}}}
	m := &Membership{sessionOffer: built}
	for _, tt := range []struct {
		name  string
		moved func(*network.SessionOffer)
		same  bool
	}{
		{"the game further on", func(o *network.SessionOffer) { o.Anchor.Anchor.Tick += 100 }, true},
		{"another seed", func(o *network.SessionOffer) { o.Anchor.Anchor.Seed++ }, false},
		{"the session's next game", func(o *network.SessionOffer) { o.Anchor.Anchor.Session++ }, false},
		{"another scenario", func(o *network.SessionOffer) { o.Anchor.Anchor.ScenarioDigest = "sha256:0b0b" }, false},
		{"reached at the host", func(o *network.SessionOffer) { o.Relay = 0 }, false},
		{"its authority pinned", func(o *network.SessionOffer) { o.FixedAuthority = true }, false},
	} {
		o := built
		tt.moved(&o)
		if got := m.preparedFor(o); got != tt.same {
			t.Errorf("%s: prepared for it %t, want %t", tt.name, got, tt.same)
		}
	}
}

// TestAJoinsStartScreenSaysWhatItJoins: a join's start screen names its session's
// scenario, the embedded one by the name it is shown under, and how many play it, of
// the ceiling its host set where it set one, with where the scenario came from
// under that; a run that holds no dial says nothing.
func TestAJoinsStartScreenSaysWhatItJoins(t *testing.T) {
	t.Parallel()
	offer := func(scenario string, players int, slots ...uint8) network.SessionOffer {
		o := network.SessionOffer{Players: players, Anchor: event.JoinAnchor{Anchor: event.JournalAnchor{ScenarioID: scenario}}}
		for _, slot := range slots {
			o.Roster = append(o.Roster, network.RosterEntry{Slot: slot})
		}
		return o
	}
	const came = "Scenario duel came from the host: 3 files, 1.0 kB"
	for _, tt := range []struct {
		name  string
		offer network.SessionOffer
		came  string
		want  []string
	}{
		{"a dedicated host alone", offer(resource.EmbeddedLabel, 0, parameter.NoPlayerSlot), "", []string{"fighter · no one playing yet"}},
		{"two players, the scenario served", offer("duel", 0, 0, 1), came, []string{"duel · 2 playing", came}},
		{"a player under a ceiling", offer("duel", 4, 0), "", []string{"duel · 1 of 4 playing"}},
		{"a name that does not print whole", offer("du\x1b[2Jel", 0), "", []string{"du[2Jel · no one playing yet"}},
	} {
		m := &Membership{sessionOffer: tt.offer, joinCame: tt.came, pendingJoin: &network.PendingJoin{}}
		if got := m.JoinSteps(); !slices.Equal(got, tt.want) {
			t.Errorf("%s: the start screen says %q, want %q", tt.name, got, tt.want)
		}
	}
	if got := (&Membership{sessionOffer: offer("duel", 0, 0)}).JoinSteps(); got != nil {
		t.Errorf("a run holding no dial says %q", got)
	}
}

// TestAJoinTakesItsScenarioFromTheDownloadsBeforeAskingTheHost: a join whose roots
// lack the session's bytes and whose downloads hold them plays that copy under the
// session's name without asking the host, which the nil handshake here would show.
func TestAJoinTakesItsScenarioFromTheDownloadsBeforeAskingTheHost(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	sc, err := resource.ReadScenario("duel", fstest.MapFS{
		paths.ScenarioFile: {Data: []byte("[regions.main]\nfile = \"main.toml\"\n")},
		"main.toml":        {Data: []byte("[states.MainStart]\nparent = \"Root\"\n")},
	}, paths.ScenarioFile)
	if err != nil {
		t.Fatal(err)
	}
	downloads := filepath.Join(t.TempDir(), "downloads")
	if _, err := resource.SaveDownload(downloads, sc); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Resources: resource.Options{Dir: t.TempDir(), Scenario: "duel", Downloads: downloads}}
	offer := network.SessionOffer{Anchor: event.JoinAnchor{Anchor: event.JournalAnchor{
		ScenarioID: "duel", ScenarioDigest: sc.Digest()}}}
	if got, err := ResolveJoinScenario(vlog.Default(), &cfg, nil, offer); err != nil || got != (JoinScenario{Came: "Scenario duel found in your downloads"}) {
		t.Fatalf("resolve = %+v, %v", got, err)
	}
	if got := cfg.Resources.Provided; got == nil || got.Digest() != sc.Digest() || got.Name != "duel" {
		t.Fatalf("the join holds %+v; want the downloads' copy, named duel", got)
	}
}

// TestADialTrustsADoorByItsSessionsPinAtTheHostItNames: a dial runs under the pin its
// session's site named where it dials the pin's host, by any route and in any case, and
// under what -ca names at another host or where no site named one.
func TestADialTrustsADoorByItsSessionsPinAtTheHostItNames(t *testing.T) {
	t.Parallel()
	named, pin := &tls.Config{}, config.DoorPin{Host: "site.example", TLS: &tls.Config{}}
	for _, tt := range []struct {
		addr string
		pin  config.DoorPin
		want *tls.Config
	}{
		{"vifs://site.example:7777", pin, pin.TLS},
		{"wss://SITE.example/vif/ws/7f3c1a", pin, pin.TLS},
		{"vifs://next.example:7777", pin, named},
		{"wss://:7777/", config.DoorPin{}, named},
	} {
		cfg := config.Membership{JoinAddress: tt.addr, Trust: named, DoorPin: tt.pin}
		netCfg, proving := joinNetConfig(cfg, Wiring{Places: NewPlaceKeeper(nil)}, vlog.Default())
		proving.done()
		if netCfg.TLS != tt.want {
			t.Errorf("a dial of %s, pinned at %q, runs under the pin %t and -ca %t; want the pin %t",
				tt.addr, tt.pin.Host, netCfg.TLS == pin.TLS, netCfg.TLS == named, tt.want == pin.TLS)
		}
	}
}

// TestAJoinPinsItsDoorByTheSiteItNamesAlone: a :join naming a site dials the door it is
// handed under the fingerprint that came with it, and asks for a next run that holds the
// same pin. Under a -ca, and by a link, the dial goes by what -ca names and the next run
// holds none, whatever pin the session the run was in had for that host.
func TestAJoinPinsItsDoorByTheSiteItNamesAlone(t *testing.T) {
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := network.DebugConfig(link.RoleHost, "wss://127.0.0.1:0")
	cfg.TLS = served
	cfg.AcceptSession = network.HostAcceptor(network.Coordinator{Name: "7f3c1a",
		Preview: func(network.Admission) (network.SessionOffer, error) {
			return network.SessionOffer{Host: 1, Term: network.FirstTerm, Identity: buildIdentity()}, nil
		}}, 5*time.Second)
	door := link.NewSocketPort(&cfg.Config)
	defer door.Close()
	if err := door.Start(); err != nil {
		t.Fatal(err)
	}
	fingerprint, at := link.Fingerprint(served), door.Addr().String()+"/7f3c1a"
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"join_target":%q,"door_fingerprint":%q}`, at, fingerprint)
	}))
	defer site.Close()
	named, err := link.PinTLS(fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	other, err := link.PinTLS("sha256:" + strings.Repeat("00", 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, target string
		ca           *tls.Config
		pinned       bool
	}{
		{"a site", site.URL, nil, true},
		{"a site under -ca", site.URL, named, false},
		{"a link", at, nil, false},
	} {
		world, run := engine.NewWorld(), joiningRun{stubRun{mode: config.ModePlay}, make(chan *RestartAsk, 1)}
		m := &Membership{run: run, world: world, ctx: engine.NewGameContextWithClock(world, 80, 24, engine.NewManualClock()),
			cfg:    &config.Membership{Trust: tt.ca, DoorPin: config.DoorPin{Host: "127.0.0.1", TLS: other}},
			wiring: &Wiring{Places: NewPlaceKeeper(nil)}, log: vlog.Default()}
		world.RunSafe(func() { err = Control{m}.Join(tt.target) })
		if err != nil {
			t.Fatal(err)
		}
		var ask *RestartAsk
		select {
		case ask = <-run.asked:
		case <-time.After(5 * time.Second):
			t.Fatalf("a :join of %s did not take: %s", tt.name, m.ctx.GetStatusMessage())
		}
		ask.Dialed.Abandon(errRedialEnded)
		trust, want := ask.Dialed.TransportConfig().TLS, config.DoorPin{}
		if tt.pinned {
			want = config.DoorPin{Host: "127.0.0.1", TLS: trust}
		}
		if ask.DoorPin != want || (trust == tt.ca) == tt.pinned {
			t.Errorf("a :join of %s dials by -ca %t and hands the next run the pin %+v; want it pinned %t",
				tt.name, trust == tt.ca, ask.DoorPin, tt.pinned)
		}
	}
}

// joiningRun is a player's run that hands over what a join asks its replacement to be.
type joiningRun struct {
	stubRun
	asked chan *RestartAsk
}

func (r joiningRun) JoinBase() JoinBase { return anyBase{} }

func (r joiningRun) ReplaceWith(ask *RestartAsk) bool {
	r.asked <- ask
	return true
}

// anyBase takes any session half and prepares on any preview.
type anyBase struct{}

func (anyBase) ValidateWith(config.Membership) error { return nil }

func (anyBase) Prepare(config.Membership, *network.PendingJoin, network.SessionOffer, *vlog.Log) (resource.Options, JoinScenario, error) {
	return resource.Options{}, JoinScenario{}, nil
}
