package membership

import (
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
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
