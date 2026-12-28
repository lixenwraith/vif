package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	"github.com/lixenwraith/vmath"
)

// divergenceShape is one of the harness's links, with the most late commits and late copies
// its fight may read.
type divergenceShape struct {
	name            string
	link            link.LinkShape
	commits, copies int64
}

// divergenceShapes hold the commits to the most any of nine fights read over the link
// (netcode design §3.5) and the copies to a volley past that, since the one epoch a spike
// holds past its tick brings all its author fired in it.
var divergenceShapes = []divergenceShape{
	{"rare", link.LinkShape{LatencyTicks: 3, JitterTicks: 3, JitterEvery: 97}, 4, 24},
	{"fieldlike", link.LinkShape{LatencyTicks: 2, JitterTicks: 2, JitterEvery: 3, LossEvery: 100}, 2, 8},
	{"sparse", link.LinkShape{LatencyTicks: 3, JitterTicks: 3, JitterEvery: 251}, 6, 24},
	{"heavy", link.LinkShape{LatencyTicks: 4, JitterTicks: 3, JitterEvery: 41, LossEvery: 50}, 2, 15},
}

// TestADivergenceOverAShapedLinkNamesItsRows is the divergence harness, run with
// VIF_DIVERGENCE=1: over each shape a host and a guest fight, a storm is raised on both at
// one tick, and every repair the guest applies logs the rows it moved, which the test
// prints with what the link cost, its late counts held to the shape's.
// VIF_DIVERGENCE_SHAPE=latency,jitter,every,loss is one shape, in ticks and frames.
func TestADivergenceOverAShapedLinkNamesItsRows(t *testing.T) {
	if os.Getenv("VIF_DIVERGENCE") == "" {
		t.Skip("set VIF_DIVERGENCE=1 to run the divergence harness")
	}
	shapes := divergenceShapes
	if spec := os.Getenv("VIF_DIVERGENCE_SHAPE"); spec != "" {
		one := divergenceShape{name: spec, commits: math.MaxInt64, copies: math.MaxInt64}
		if _, err := fmt.Sscanf(spec, "%d,%d,%d,%d", &one.link.LatencyTicks, &one.link.JitterTicks, &one.link.JitterEvery, &one.link.LossEvery); err != nil {
			t.Fatalf("VIF_DIVERGENCE_SHAPE %q: %v", spec, err)
		}
		if i := slices.IndexFunc(shapes, func(s divergenceShape) bool { return s.link == one.link }); i >= 0 {
			one = shapes[i]
		}
		shapes = []divergenceShape{one}
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) { divergenceOver(t, s) })
	}
}

// divergenceOver is the harness's one fight, over s.
func divergenceOver(t *testing.T, s divergenceShape) {
	vlog.Configure(vlog.Config{Dir: t.TempDir(), Level: "debug"})
	path, err := vlog.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vlog.Stop)

	host, guest, fight, leadMax := shapedFight(t, stormWorldSeed, s.link)
	fight(400)
	before := divergenceReading(host, guest, *leadMax)
	raiseStormTogether(t, host, guest, fight)
	fight(800)
	after := divergenceReading(host, guest, *leadMax)
	t.Logf("shape %+v", s.link)
	t.Logf("before the storm: %s", before)
	t.Logf("after the storm:  %s", after)
	if commits, copies := statOf(host, "network.commit_late"), statOf(guest, "network.barrier_late"); commits > s.commits || copies > s.copies {
		t.Errorf("the fight landed %d commits and %d copies late, past the shape's %d and %d", commits, copies, s.commits, s.copies)
	}
	vlog.Stop()
	for _, line := range fightLogged(t, path) {
		t.Log(line)
	}
}

// shapedFight is towerFight on the embedded scenario: two participants moving one
// tick in three and firing one in six over a shaped link, the host publishing on
// its pump and the guest applying what arrives, paced as its scheduler would pace
// it (shapedFightOf).
func shapedFight(t *testing.T, seed uint64, shape link.LinkShape) (host, guest *App, fight func(ticks int), leadMax *int64) {
	t.Helper()
	apps := meshSessionOf(t, Config{Seed: seed, Width: 120, Height: 40, Resources: resource.Options{Embedded: true}},
		2, [][2]int{{1, 2}})
	fight, leadMax = shapedFightOf(t, apps, shape)
	return apps[0], apps[1], fight, leadMax
}

// shapedFightOf is the fight over a session already built, whatever its shape:
// every participant moving one tick in three and firing one in six, the host
// publishing on its pump and each guest applying what arrives, paced as its
// scheduler would (the trim and step owed as fractions of a tick, a whole one
// skipping or adding a guest tick). leadMax is the highest lead any guest held.
func shapedFightOf(t *testing.T, apps []*App, shape link.LinkShape) (fight func(ticks int), leadMax *int64) {
	t.Helper()
	paced, leadMax := pacedFightOf(t, apps, shape)
	return func(ticks int) { paced(100, ticks) }, leadMax
}

// pacedFightOf is shapedFightOf for a host that carries rate percent of its rate, over so
// many intervals of its guests' clocks: one it misses it only drains its links in.
func pacedFightOf(t *testing.T, apps []*App, shape link.LinkShape) (fight func(rate, ticks int), leadMax *int64) {
	t.Helper()
	leadMax = new(int64)
	host, guests := apps[0], apps[1:]
	// A port shapes what it receives, so the shape on every port is each link both ways.
	for _, a := range apps {
		transportOf(t, a).SetShape(shape)
		injectExCommand(t, a, "god")
	}
	for range 120 {
		tickAll(apps)
	}
	for range shape.LatencyTicks {
		host.Tick(1)
		_ = host.corrections.PublishDue()
	}
	rng := vmath.NewFastRand(7)
	motions := []input.MotionOp{input.MotionLeft, input.MotionRight, input.MotionUp, input.MotionDown}
	owed, carried := make([]float64, len(guests)), 0
	return func(rate, ticks int) {
		for range ticks {
			for _, g := range guests {
				*leadMax = max(*leadMax, statOf(g, "network.barrier_delay_ticks"))
			}
			for _, a := range apps {
				if rng.Intn(3) == 0 {
					inject(t, a, intentMotion(motions[rng.Intn(4)], 1+rng.Intn(3)))
				}
				if rng.Intn(6) == 0 {
					inject(t, a, &input.Intent{Type: input.IntentFireMain, Count: 1})
				}
			}
			if carried += rate; carried >= 100 {
				carried -= 100
				host.Tick(1)
				_ = host.corrections.PublishDue()
			} else {
				transportOf(t, host).Drain(nil)
				host.ApplyPendingCorrections()
			}
			for i, g := range guests {
				for n := 1; n > 0 || owed[i] <= -1; n-- {
					if owed[i] >= 1 {
						owed[i]--
						transportOf(t, g).Drain(nil)
						break
					}
					if n <= 0 {
						owed[i]++
					}
					g.Tick(1)
					trim, step := g.scheduler.TakePace()
					owed[i] += float64(trim)/1000 + float64(step)
				}
				at := tickOf(g)
				if g.ApplyPendingCorrections(); owed[i] >= 1 && tickOf(g) != at {
					owed[i] = 0
				}
			}
		}
	}, leadMax
}

// reachReading is how a paced fight kept its guest inside what a correction reaches.
type reachReading struct {
	ticks, past, longest int   // intervals fought, those past the reach, and the longest run of them
	stood                int   // intervals the guest waited out
	ahead                int64 // the furthest it stood past its host
	applied, steps, late int64 // corrections and pace steps taken, and the guest's late commits
}

// fightInReach fights ticks intervals beside a host at rate percent of its rate and reads
// how far past it the guest stood at each.
func fightInReach(host, guest *App, fight func(rate, ticks int), rate, ticks int) (r reachReading) {
	r = reachReading{ticks: ticks, applied: -statOf(guest, "snapshot.corrections_applied"), steps: -statOf(guest, "network.pace_steps"),
		late: -statOf(host, "network.commit_late")}
	run := 0
	for range ticks {
		at := tickOf(guest)
		fight(rate, 1)
		if tickOf(guest) == at {
			r.stood++
		}
		ahead := int64(tickOf(guest)) - int64(tickOf(host))
		r.ahead = max(r.ahead, ahead)
		if run++; ahead <= parameter.SnapshotProjectTicks {
			run = 0
		} else {
			r.past++
		}
		r.longest = max(r.longest, run)
	}
	r.applied += statOf(guest, "snapshot.corrections_applied")
	r.steps += statOf(guest, "network.pace_steps")
	r.late += statOf(host, "network.commit_late")
	return r
}

// TestAGuestOfASlowHostIsCorrected: beside a host at half its rate a guest stays as near it
// as a correction reaches, over a steady link and one that spikes, so its world is
// corrected throughout, and goes on with it once it is back at its rate, whatever it had
// yet to stand out; and one stop of a host at its rate is stood out in one step. With
// VIF_DIVERGENCE=1 it reads every rate and link of netcode design §3.5 instead, and holds
// each down to half to the same.
func TestAGuestOfASlowHostIsCorrected(t *testing.T) {
	t.Parallel()
	steady, spiked := link.LinkShape{LatencyTicks: 1}, link.LinkShape{LatencyTicks: 2, JitterTicks: 3, JitterEvery: 7}
	fightOver := func(t *testing.T, shape link.LinkShape) (host, guest *App, fight func(rate, ticks int)) {
		apps := meshSession(t, stormWorldSeed, 2, [][2]int{{1, 2}})
		fight, _ = pacedFightOf(t, apps, shape)
		fight(100, 2*parameter.NetworkPaceWindow)
		return apps[0], apps[1], fight
	}
	if os.Getenv("VIF_DIVERGENCE") != "" {
		for _, shape := range []link.LinkShape{steady, spiked, {LatencyTicks: 4, JitterTicks: 3, JitterEvery: 41}} {
			for _, rate := range []int{100, 80, 60, 50, 45, 40, 30} {
				host, guest, fight := fightOver(t, shape)
				r := fightInReach(host, guest, fight, rate, 2400)
				t.Logf("link %d,%d,%d  host at %3d%%: past the reach %4.1f%%, %3d at a stretch, ahead %3d at most, stood out %4.1f%%, %2d steps, %3d corrections, %3d late commits",
					shape.LatencyTicks, shape.JitterTicks, shape.JitterEvery, rate, 100*float64(r.past)/float64(r.ticks), r.longest, r.ahead,
					100*float64(r.stood)/float64(r.ticks), r.steps, r.applied, r.late)
				if rate >= 50 && r.past != 0 {
					t.Errorf("beside a host at %d%% the guest stood past a correction's reach", rate)
				}
			}
		}
		return
	}
	for what, shape := range map[string]link.LinkShape{"a steady link": steady, "a link that spikes": spiked} {
		host, guest, fight := fightOver(t, shape)
		if r := fightInReach(host, guest, fight, 50, 900); r.past != 0 || r.applied < 90 {
			t.Errorf("over %s the guest stood past a correction's reach in %d of %d intervals, %d ahead at most, and took %d corrections",
				what, r.past, r.ticks, r.ahead, r.applied)
		}
		for steps := statOf(guest, "network.pace_steps"); statOf(guest, "network.pace_steps") == steps; {
			fight(50, 1)
		}
		ahead := int(tickOf(guest) - tickOf(host))
		if r := fightInReach(host, guest, fight, 100, 3*ahead); r.stood < ahead-5 || r.stood > ahead+30 {
			t.Errorf("over %s a guest %d ahead stood out %d ticks of a host back at its rate", what, ahead, r.stood)
		}
	}
	host, guest, fight := fightOver(t, steady)
	fight(0, 90)
	if r := fightInReach(host, guest, fight, 100, 4*parameter.NetworkPaceWindow); r.steps != 1 || r.stood < 85 || r.stood > 95 {
		t.Errorf("a host's one stop of 90 ticks was stood out over %d intervals in %d steps, want as many in one", r.stood, r.steps)
	}
}

// raiseStormTogether raises the storm at one simulation tick on both ends: on the
// host now and on the guest when its clock reaches the host's, so the request is no
// divergence of the harness's own, as the scenario FSM's would not be.
func raiseStormTogether(t *testing.T, host, guest *App, fight func(ticks int)) {
	t.Helper()
	raiseStormTogetherOn(t, []*App{host, guest}, fight)
}

// raiseStormTogetherOn raises the storm on the host now and on each guest as its
// clock reaches the host's tick, the fight going on meanwhile.
func raiseStormTogetherOn(t *testing.T, apps []*App, fight func(ticks int)) {
	t.Helper()
	host := apps[0]
	at := tickOf(host)
	raiseStorm(t, host)
	pending := slices.Clone(apps[1:])
	for len(pending) > 0 {
		fight(1)
		pending = slices.DeleteFunc(pending, func(guest *App) bool {
			switch tick := tickOf(guest); {
			case tick < at:
				return false
			case tick > at:
				t.Fatalf("guest at tick %d cannot raise the storm at %d", tick, at)
			}
			raiseStorm(t, guest)
			return true
		})
	}
}

func tickOf(a *App) uint64 { return a.World().Resources.Event.Queue.Stamp().Tick }

// divergenceReading is what the link did to the session so far, on both ends.
func divergenceReading(host, guest *App, leadMax int64) string {
	manifests := statOf(guest, "snapshot.manifests_received")
	hashOnly := statOf(guest, "snapshot.corrections_hash_only")
	share := 0.0
	if manifests > 0 {
		share = 100 * float64(hashOnly) / float64(manifests)
	}
	return strings.Join([]string{
		"manifests " + itoa(manifests), "hash-only " + ftoa(share) + "%",
		"in place " + itoa(statOf(guest, "snapshot.manifests_in_place")),
		"pages repaired " + itoa(statOf(guest, "snapshot.pages_repaired")),
		"cells repaired " + itoa(statOf(guest, "snapshot.cells_repaired")),
		"keyframes " + itoa(statOf(host, "snapshot.keyframes")),
		"late commits " + itoa(statOf(host, "network.commit_late")),
		"late copies " + itoa(statOf(guest, "network.barrier_late")),
		"guest lead " + itoa(statOf(guest, "network.barrier_delay_ticks")) + " (max " + itoa(leadMax) + ")",
		"pace steps " + itoa(statOf(guest, "network.pace_steps")),
		"storm spawned " + itoa(statOf(host, "storm.spawned")),
		"cadence " + cadenceOf(host, guest),
	}, ", ")
}

// cadenceOf is what the host's controller decided for the guest's link: the cadence
// in ticks, whether the link read as the limit and as constrained, and the rate the
// meter read it at.
func cadenceOf(host, guest *App) string {
	id := guest.membership.LocalParticipant()
	for _, p := range host.corrections.Cadence().Peers {
		if p.Participant == id {
			return itoa(int64(p.CadenceTicks)) + " ticks (constrained " + strconv.FormatBool(p.Constrained) +
				", priced on " + itoa(int64(p.CapacityBps)) + " B/s, link " + itoa(int64(p.ThroughputBps)) +
				" B/s, saturated " + strconv.FormatBool(p.Saturated) + ")"
		}
	}
	return "none"
}

// fightLogged reads the repairs and keyframes the guest installed, the rows each
// repair moved and the storm region's transitions, one line per repair, row or
// transition; both instances log a transition, so one taken alike appears twice.
func fightLogged(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var rec struct {
			Tick   uint64 `json:"tick"`
			Fields struct {
				Msg      string `json:"msg"`
				Tick     uint64 `json:"tick"`
				Rows     string `json:"rows"`
				Sections string `json:"sections"`
				Cells    int    `json:"cells"`
				Entities int    `json:"correction_entities"`
				Region   string `json:"region"`
				From     string `json:"from"`
				To       string `json:"to"`
				Via      string `json:"via"`
			} `json:"fields"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		switch rec.Fields.Msg {
		case "capture installed":
			out = append(out, "tick "+itoa(int64(rec.Fields.Tick))+" keyframe installed ("+itoa(int64(rec.Fields.Entities))+" entities)")
		case "repair applied":
			out = append(out, "tick "+itoa(int64(rec.Tick))+" repaired "+rec.Fields.Sections+" ("+itoa(int64(rec.Fields.Cells))+" cells)")
		case "repair rows":
			for _, row := range strings.Split(rec.Fields.Rows, " | ") {
				out = append(out, "    "+row)
			}
		case "transition":
			if rec.Fields.Region == "storm" {
				out = append(out, "tick "+itoa(int64(rec.Tick))+" storm "+rec.Fields.From+" -> "+rec.Fields.To+" via "+rec.Fields.Via)
			}
		}
	}
	return out
}

func itoa(v int64) string   { return strconv.FormatInt(v, 10) }
func ftoa(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

// TestARelayedTopologyConvergesUnderShape: a host, a relay and a person behind it
// fight over links shaped both ways, through a storm. The person converges on
// manifests answered hash-only as the relay does, its artifacts reaching the
// authority through the relay and the authority's reaching it a hop later; the
// authority sends to its one link alone, and the relay fans out to the person.
func TestARelayedTopologyConvergesUnderShape(t *testing.T) {
	t.Parallel()
	shape := link.LinkShape{LatencyTicks: 3, JitterTicks: 3, JitterEvery: 97}
	apps := meshSessionOf(t, Config{Seed: stormWorldSeed, Width: 120, Height: 40, Resources: resource.Options{Embedded: true}},
		3, [][2]int{{1, 2}, {2, 3}})
	host, relay, person := apps[0], apps[1], apps[2]
	local := localCursors(t, apps)
	fight, leadMax := shapedFightOf(t, apps, shape)
	fight(300)
	raiseStormTogetherOn(t, apps, fight)
	fight(600)
	for name, guest := range map[string]*App{"relay": relay, "person": person} {
		reading := divergenceReading(host, guest, *leadMax)
		t.Logf("%s: %s", name, reading)
		manifests, hashOnly := statOf(guest, "snapshot.manifests_received"), statOf(guest, "snapshot.corrections_hash_only")
		if manifests < 50 || hashOnly*100 < manifests*85 {
			t.Fatalf("the %s converged on %d of %d manifests hash-only; want most of many", name, hashOnly, manifests)
		}
	}
	if peers := transportOf(t, host).PeerCount(); peers != 1 {
		t.Fatalf("the authority sends to %d links, want its one", peers)
	}
	if forwarded, refused := statOf(relay, "network.relay_forwarded"), statOf(relay, "network.relay_refused"); forwarded == 0 || refused != 0 {
		t.Fatalf("the relay forwarded %d batches and refused %d, want many and none", forwarded, refused)
	}
	if moved := cursorPosition(host, local[2]); moved == cursorPosition(person, local[2]) && statOf(host, "network.crossings_received") == 0 {
		t.Fatal("the person's crossings never reached the authority through the relay")
	}
}
