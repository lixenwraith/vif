package converge

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// A transport is asked whether it measures its links, so one short of a method would
// turn the eviction policies off in silence.
var _, _ engine.LinkMeasuringPort = (*link.SocketPort)(nil), (*link.MeshPort)(nil)

// Authority is this instance's view of who authors and under which generation,
// plus the succession it runs when that instance goes.
type Authority struct {
	inst Instance
	tel  snapshot.Telemetry
	log  *vlog.Log

	// slow is the eviction policy and watch the window each participant is being
	// judged over; see driveEviction. ingress is each link's budget per participant
	// it carries and metered its window; see driveIngress. Touched only by the
	// correction loop.
	slow      SlowPolicy
	watch     map[link.PeerID]slowWatch
	ingress   float64
	metered   map[link.PeerID]slowWatch
	statEvict *atomic.Int64

	// silent is each person this authority holds no link to as its last news of it
	// stood; see driveSilence. Touched only by the correction loop.
	silent map[link.PeerID]silenceWatch

	// stall is where this guest's authority stood at the last epoch of its here; see
	// watchStall. Touched only by the correction loop.
	stall stallWatch

	// shed is when this authority drops what it cannot carry and shedFrom the window
	// its own tick keeping is judged over; see driveShedding.
	shed        ShedPolicy
	shedFrom    shedWatch
	statDropped *atomic.Int64
	statShed    *atomic.Int64

	// corrections is what authorship produces, and reach the links it needs to
	// move: a successor seeds its cadence from what it installed, and a survivor
	// dials each candidate on the list whose turn has come.
	corrections *Corrections
	reach       *Reach

	mu     sync.Mutex
	term   network.AuthorityTerm
	holder link.PeerID
	local  link.PeerID
	roster []network.RosterEntry
	anchor event.JoinAnchor

	// chain is the succession candidate list: every participant that declared a
	// port, in join order, adopted whole from an offer, a handoff or MsgPeerList.
	// See internal/network/reach.go. chainDue has drive publish it, its holder having
	// changed it or a guest maybe having dropped what the holder kept; chainAway is who on
	// it the holder last read as away, touched only by the correction loop (driveReturns).
	chain     network.SuccessionChain
	chainDue  bool
	chainAway []link.PeerID

	// list is the last list published or taken under the term held, none before one, beside
	// the last that came off another link than the way up, which waits (takeBeside), before the
	// last of the term before, sent ahead of the record that ended it (answer), and chainSent
	// the count of the last one sent to each it goes to (passChain).
	list, beside, before chainList
	chainSent            map[uint32]uint64

	// termKeys is the authority key of each term since the first, the offer's then
	// each record's, which doors verify passes against, a chain broadcast is checked
	// against and a record carries on.
	termKeys []string

	// record is the handoff this instance is authoring under, kept so a survivor
	// that links up after the record was flooded can be told who took the term.
	record network.HandoffRecord

	// accepted is the handoff record adopted for each term, so a second record for
	// a term already adopted is recognized as the split-brain attempt it is rather
	// than applied over the first.
	accepted map[network.AuthorityTerm]network.HandoffRecord

	// nextAsk is when this instance may next ask for the record of a later term, and
	// refused the last term whose record it said it refused; see ask.
	nextAsk time.Time // [wall]
	refused network.AuthorityTerm

	// fork marks a local continuation: this instance lost the authority, no
	// succession was possible, and what it is running is its own game from the last
	// authoritative state. It is what makes a later encounter with a higher term a
	// refusal to report rather than a merge to attempt.
	fork bool

	// fixed is the session's answer to losing its authority, adopted from the offer
	// rather than from this instance's own configuration: with it set the term
	// never moves, and every survivor forks the moment the authority goes.
	fixed bool

	// direct marks a link of this instance's own to its authority rather than a path
	// through a relay: a survivor that had one saw the loss itself, and redials it.
	// relay is that path's first hop otherwise: the participant it joined through or
	// follows its host through, zero with a link of its own.
	direct bool
	relay  link.PeerID

	// The succession in progress, if any. contested is the term the lost authority held, zero
	// with no walk open; lost is that authority, opened when this instance saw it go, or heard
	// it last while it stood, lostNews and lostIndex its news and the last index by then.
	// walkFrom is when the walk began, zero while it waits on the redial (redialing), its relay
	// (following) or more of that one's word (regain), listed when it last took a newer list (driveWalk).
	contested network.AuthorityTerm
	lost      link.PeerID
	lostNews  silenceWatch
	lostIndex uint64
	opened    time.Time // [wall] the session stands frozen, so no tick counts it
	walkFrom  time.Time // [wall]
	redialing bool
	published bool
	listed    time.Time // [wall]

	// following marks a person a relay carries whose host went: its walk waits on that
	// relay, which redials the host, then redials the relay's door as its link goes, and
	// takes a turn or gives the session up behind that (driveWalk). The walk stays open for a
	// record meanwhile (driveFollow), but in a pinned session, where none may come and the
	// relay forks keeping it, that redial is a cut-off one's (endFollow, followGone).
	following bool

	// reports is each notice and membership report read of the authority of term
	// reportsFor, the one before the record followed, and of the one followed since: what ends
	// the flood and tells a host who joined it. resumeBy is when that host resumes, zero once
	// it has.
	reports    map[reportKey]struct{}
	reportsFor network.AuthorityTerm
	resumeBy   time.Time // [wall]

	// holds is whether the newest header heard of the authority followed, of said, says it
	// holds the session, which a guest stands still on for as long: a stand on no such word,
	// since a record or as a hold ends, has that authority's ticks stopping counted
	// (watchStall). told is that either came: one that joined and heard neither has no arrival
	// yet to be answered by. stood is whether it stood so at the last look, which asks a pass on.
	holds, told, stood bool
	said               event.Stamp

	// cutSince is when this instance lost every path to its authority, zero while it
	// has one, or a follower its relay's link; cutLinked that the relay it had one through
	// is linked yet, let go, and cutRedialing that it redials that relay, its walk waiting;
	// see driveCutOff and driveFollow.
	cutSince     time.Time // [wall]
	cutLinked    bool
	cutRedialing bool

	// reconcileAt is the tick at which a successor that took the term reconciles
	// its roster with what it can actually reach. Zero when nothing is pending.
	reconcileAt uint64

	badgeUntil uint64

	statTerm       *atomic.Int64
	statHolder     *atomic.Int64
	statMigrations *atomic.Int64
	statRefused    *atomic.Int64
	statFork       *atomic.Bool
	statMigrating  *atomic.Bool
	statHostLost   *atomic.Bool
	statRelayLost  *atomic.Bool
}

// chainList is one list, its body as its holder signed it, and whether it came with no way up,
// or waited with none since.
type chainList struct {
	network.PeerListRecord
	body []byte
	cut  bool
}

// newAuthority builds the authority half of a session. Like the correction half
// it starts nothing: a run becomes part of a session when a transport is attached
// and an offer or a handoff names its term.
func newAuthority(inst Instance, tel snapshot.Telemetry, reg *status.Registry) *Authority {
	return &Authority{
		inst:           inst,
		tel:            tel,
		accepted:       make(map[network.AuthorityTerm]network.HandoffRecord, 4),
		chainSent:      make(map[uint32]uint64),
		statTerm:       reg.Ints.Get("network.term"),
		statHolder:     reg.Ints.Get("network.authority"),
		statMigrations: reg.Ints.Get("network.migrations"),
		statRefused:    reg.Ints.Get("network.term_refused"),
		statFork:       reg.Bools.Get("network.fork"),
		statMigrating:  reg.Bools.Get("network.migrating"),
		statHostLost:   reg.Bools.Get("network.host_lost"),
		statRelayLost:  reg.Bools.Get("network.relay_lost"),
		watch:          make(map[link.PeerID]slowWatch),
		ingress:        parameter.NetworkIngressBytesPerSecond,
		metered:        make(map[link.PeerID]slowWatch),
		silent:         make(map[link.PeerID]silenceWatch),
		statEvict:      reg.Ints.Get("network.evicted"),
		slow: SlowPolicy{
			Window:         parameter.NetworkSlowWindow,
			LatePerSecond:  parameter.NetworkSlowLatePerSecond,
			BytesPerSecond: parameter.NetworkSlowBytesPerSecond,
		},
		shed:        ShedPolicy{Window: parameter.NetworkShedWindow, Share: parameter.NetworkShedShare},
		statDropped: reg.Ints.Get("engine.ticks_dropped"),
		statShed:    reg.Ints.Get("network.shed"),
	}
}

// SlowPolicy is when the authority evicts a participant that cannot keep up: over
// Window, its epochs reached the authority late at least LatePerSecond, and its link
// carried at least BytesPerSecond, each second a second of game time. Zero drops a
// criterion; both zero, or no window, disables eviction.
type SlowPolicy struct {
	Window         time.Duration
	LatePerSecond  float64
	BytesPerSecond float64
}

func (p SlowPolicy) enabled() bool {
	return p.Window > 0 && (p.LatePerSecond > 0 || p.BytesPerSecond > 0)
}

// slowWatch is one participant's current window: where it started, the count it
// started from, the rate it is played at, and whether it is the grace window after
// the participant arrived or the rate changed.
type slowWatch struct {
	since time.Time
	from  uint64
	rate  engine.TimeScale
	grace bool
}

// perPlayedSecond is a per-second reading over a wall window as one per second of
// game time at rate: a session played faster sends and misses more a second, and a
// budget holds what it plays rather than how fast.
func perPlayedSecond(perWallSecond float64, rate engine.TimeScale) float64 {
	return perWallSecond * rate.Wall(time.Second).Seconds()
}

// SetSlowPolicy replaces the eviction policy. Call before the session runs.
func (u *Authority) SetSlowPolicy(p SlowPolicy) { u.slow = p }

// ShedPolicy is when the authority sheds what it cannot carry: over two windows
// running its scheduler dropped more than Share of the ticks it owed each, so it
// dismisses the newest bot, or with none left the newest player. No window disables it.
type ShedPolicy struct {
	Window time.Duration
	Share  float64
}

// shedWatch is the authority's own window: where it started, in which run, over
// which roster, the ticks played and dropped by then, and whether the window before
// it dropped past its share.
type shedWatch struct {
	since           time.Time
	run             uint64
	members         int
	played, dropped int64
	breached        bool
}

// SetShedPolicy replaces the shedding policy. Call before the session runs.
func (u *Authority) SetShedPolicy(p ShedPolicy) { u.shed = p }

// driveShedding drops what the authority cannot carry, played or headless alike and
// asking nobody. A pause or a hold drops no tick, so neither reads as falling behind;
// a new run or a departure starts the window over, an arrival does not, so a host
// joined in every window still sheds, and a freeze the links survive, a join's
// capture on a slow host, is one drop in one window, which sheds nobody alone.
func (u *Authority) driveShedding(now time.Time) {
	if u.shed.Window <= 0 || !u.isAuthority() {
		u.shedFrom = shedWatch{}
		return
	}
	at, roster := u.inst.Position(), u.currentRoster()
	next := shedWatch{since: now, run: at.Run, members: len(roster), played: int64(at.Tick),
		dropped: u.statDropped.Load()}
	w := u.shedFrom
	if w.since.IsZero() || at.Run != w.run || next.members < w.members ||
		next.played < w.played || next.dropped < w.dropped {
		u.shedFrom = next
		return
	}
	u.shedFrom.members = next.members
	if now.Sub(w.since) < u.shed.Window {
		return
	}
	u.shedFrom = next
	lost := next.dropped - w.dropped
	owed := next.played - w.played + lost
	if owed == 0 || float64(lost) <= u.shed.Share*float64(owed) {
		return
	}
	if u.shedFrom.breached = !w.breached; u.shedFrom.breached {
		return
	}
	if id := shedCandidate(roster, link.PeerID(u.inst.LocalParticipant())); id != 0 && u.inst.ShedParticipant(uint32(id)) {
		u.statShed.Add(1)
		u.log.Warn("session", "msg", "participant shed to keep the tick",
			"peer", id, "ticks_dropped", lost, "ticks_owed", owed, "window", u.shed.Window.String())
	}
}

// shedCandidate is who shedding drops next: the newest bot, or with none the newest
// player, by identity; never this instance and never a Wraith, which costs nothing.
func shedCandidate(roster []network.RosterEntry, local link.PeerID) link.PeerID {
	var bot, player link.PeerID
	for _, e := range roster {
		switch {
		case e.ID == local || e.Away:
		case e.Holder != 0:
			bot = max(bot, e.ID)
		default:
			player = max(player, e.ID)
		}
	}
	return cmp.Or(bot, player)
}

// driveEviction judges each participant's last window on the authority. Only a
// participant's own late crossings count, as the authority received them from its
// link, so a slow participant's actions relayed to the others never mark them; the
// first window after one arrives or the rate changes is grace, while leads catch up.
func (u *Authority) driveEviction(now time.Time) {
	if !u.slow.enabled() || !u.isAuthority() {
		clear(u.watch)
		return
	}
	meter, _ := u.inst.Transport().(engine.LinkMeasuringPort)
	local, played := u.inst.LocalParticipant(), u.inst.Rate()
	seen := make(map[link.PeerID]bool, len(u.watch))
	for _, e := range u.currentRoster() {
		if uint32(e.ID) == local {
			continue
		}
		seen[e.ID] = true
		late := u.inst.CommitLate(uint32(e.ID))
		w, ok := u.watch[e.ID]
		if !ok || late < w.from || w.rate != played {
			u.watch[e.ID] = slowWatch{since: now, from: late, rate: played, grace: true}
			continue
		}
		elapsed := now.Sub(w.since)
		if elapsed < u.slow.Window {
			continue
		}
		u.watch[e.ID] = slowWatch{since: now, from: late, rate: played}
		rate := perPlayedSecond(float64(late-w.from)/elapsed.Seconds(), played)
		var bps float64
		if meter != nil {
			bps = perPlayedSecond(meter.LinkMetric(uint32(e.ID)).Throughput, played)
		}
		if w.grace || rate < u.slow.LatePerSecond || bps < u.slow.BytesPerSecond {
			continue
		}
		if u.inst.DropParticipant(uint32(e.ID)) {
			u.statEvict.Add(1)
			u.log.Warn("session", "msg", "participant evicted as too slow",
				"peer", e.ID, "late_per_s", rate, "bytes_per_s", bps, "speed", played.String(),
				"window", u.slow.Window.String())
		}
	}
	for id := range u.watch {
		if !seen[id] {
			delete(u.watch, id)
		}
	}
}

// driveIngress budgets each link's ingress per participant it carries, itself and
// the bots it holds, so a relay that floods leaves with its subtree and stalls
// nobody else. A held bot is judged through its holder's link; a person on none of
// this authority's links may reach it through any, so every link carries them too.
func (u *Authority) driveIngress(now time.Time) {
	meter, ok := u.inst.Transport().(engine.LinkMeasuringPort)
	if u.slow.Window <= 0 || u.ingress <= 0 || !u.isAuthority() || !ok {
		clear(u.metered)
		return
	}
	roster, local, peers := u.currentRoster(), link.PeerID(u.inst.LocalParticipant()), meter.Peers()
	played := u.inst.Rate()
	unlinked := func(e network.RosterEntry) bool {
		return e.ID != local && e.Holder == 0 && !slices.Contains(peers, uint32(e.ID))
	}
	behind := 0
	for _, e := range roster {
		if unlinked(e) {
			behind++
		}
	}
	seen := make(map[link.PeerID]bool, len(roster))
	for _, e := range roster {
		if e.ID == local || e.Holder != 0 || unlinked(e) {
			continue
		}
		seen[e.ID] = true
		in := meter.Ingress(uint32(e.ID))
		w, ok := u.metered[e.ID]
		if !ok || in < w.from || w.rate != played {
			u.metered[e.ID] = slowWatch{since: now, from: in, rate: played}
			continue
		}
		elapsed := now.Sub(w.since)
		if elapsed < u.slow.Window {
			continue
		}
		u.metered[e.ID] = slowWatch{since: now, from: in, rate: played}
		carried := 1 + behind
		for _, o := range roster {
			if o.Holder == e.ID {
				carried++
			}
		}
		rate := perPlayedSecond(float64(in-w.from)/elapsed.Seconds(), played)
		if rate > u.ingress*float64(carried) && u.inst.DropParticipant(uint32(e.ID)) {
			u.statEvict.Add(1)
			u.log.Warn("session", "msg", "participant evicted for what its link sends",
				"peer", e.ID, "bytes_per_s", rate, "carried", carried, "speed", played.String(),
				"window", u.slow.Window.String())
		}
	}
	for id := range u.metered {
		if !seen[id] {
			delete(u.metered, id)
		}
	}
}

// silenceWatch is where a participant stood at this instance's last news of it: the
// count by then, and the run, tick and rate that was read at.
type silenceWatch struct {
	heard, run, tick uint64
	rate             engine.TimeScale
}

// silentAt is how long none of w's news has come by now, in wall time over this instance's
// own ticks, so a hold or a stand costs none; false where news, a run or a rate is new.
func (w silenceWatch) silentAt(now silenceWatch, tick time.Duration) (time.Duration, bool) {
	return time.Duration(now.tick-w.tick) * now.rate.Wall(tick), w.heard == now.heard && w.run == now.run && w.rate == now.rate
}

// newsOf is this instance's news of id by now, and where it stands itself.
func (u *Authority) newsOf(id link.PeerID) silenceWatch {
	at := u.inst.Position()
	return silenceWatch{heard: u.inst.Heard(uint32(id)), run: at.Run, tick: at.Tick, rate: u.inst.Rate()}
}

// driveSilence crosses the departure of each person this authority holds no link to
// and has had no news of for NetworkSilenceWindow: with its relay gone nobody is
// left to see its link go. The window is wall time over this authority's own ticks,
// so a hold costs none; news, a new run or a new rate starts it over, a succession's
// floor judges first, and a bot waits or goes with its holder.
func (u *Authority) driveSilence() {
	u.mu.Lock()
	floor := u.reconcileAt != 0
	u.mu.Unlock()
	port, ok := u.inst.Transport().(interface {
		IsRunning() bool
		Peers() []uint32
	})
	if !ok || !port.IsRunning() || floor || !u.isAuthority() {
		clear(u.silent)
		return
	}
	at, played, local, peers := u.inst.Position(), u.inst.Rate(), link.PeerID(u.inst.LocalParticipant()), port.Peers()
	seen := make(map[link.PeerID]bool, len(u.silent))
	for _, e := range u.currentRoster() {
		if e.ID == local || e.Holder != 0 || e.Away || slices.Contains(peers, uint32(e.ID)) {
			continue
		}
		seen[e.ID] = true
		now := silenceWatch{heard: u.inst.Heard(uint32(e.ID)), run: at.Run, tick: at.Tick, rate: played}
		w := u.silent[e.ID]
		silent, quiet := w.silentAt(now, u.inst.TickInterval())
		if quiet && silent < parameter.NetworkSilenceWindow {
			continue
		}
		u.silent[e.ID] = now
		if quiet {
			u.inst.CrossDepartures([]network.RosterEntry{e})
			u.log.Warn("session", "msg", "participant retired as unheard", "peer", e.ID,
				"ticks", now.tick-w.tick, "speed", played.String(), "window", parameter.NetworkSilenceWindow.String())
		}
	}
	for id := range u.silent {
		if !seen[id] {
			delete(u.silent, id)
		}
	}
}

// stallWatch is where a guest's authority stood at the last epoch of its, and when that was
// read; the link that one is heard on, and what that link had read by then: the probes
// answered, and the tick of the relay there, zero on the authority's own.
type stallWatch struct {
	silenceWatch
	at        time.Time // [wall]
	holder    link.PeerID
	on        uint32
	answers   int
	relayTick uint64
}

// watchStall closes the link this guest hears its authority on once its floor stands breached
// and none of that one's epochs came for as long as a silent link is given, the link answering
// probes: a stalled loop, where one only slow still sends some. A relay's own tick stood still
// too, since one that ticks is sound and its word or its link's end is waited for. A stand
// after a record has no floor to breach nor ticks to count, and goes by the wall (standing).
func (u *Authority) watchStall(breached bool) {
	port, ok := u.inst.Transport().(engine.LinkMeasuringPort)
	holder := u.Holder()
	if !ok || holder == 0 || u.inst.Seated() {
		return // a seat shares its holder's fate, and stands still beside one that pauses
	}
	on := u.up()
	far := port.LinkMetric(on)
	now := stallWatch{silenceWatch: u.newsOf(holder), at: time.Now(), holder: holder, on: on, answers: far.Samples} // [wall]
	if on != uint32(holder) {
		now.relayTick = far.Tick
	}
	w, held := u.stall, u.inst.Held()
	window, stands := u.standing(now, held)
	if held && !stands {
		u.stall = now // counted from here should the hold end, or the walk
		return
	}
	silent, quiet := w.silentAt(now.silenceWatch, u.inst.TickInterval())
	if stands && quiet && w.holder == holder && u.linked(link.PeerID(on)) {
		u.askStanding(on, now.at) // a relay that ticks too, which may have lost the first
	}
	if !quiet || w.holder != now.holder || w.on != now.on || w.relayTick != now.relayTick || now.answers < w.answers {
		u.stall = now
		return
	}
	if stands {
		breached, silent = true, now.at.Sub(w.at)
	}
	answered := time.Duration(now.answers-w.answers) * parameter.NetworkProbeInterval
	if !breached || silent < window || answered < parameter.NetworkProbeLostAfter || !u.inst.DropParticipant(on) {
		return
	}
	u.stall = stallWatch{}
	u.log.Warn("session", "msg", "link closed, its authority's epochs having stopped", "peer", on,
		"authority", uint64(holder), "ticks", now.tick-w.tick, "speed", now.rate.String(),
		"window", window.String())
}

// standing is how long the authority heard as at says is given with no epoch of its, and
// whether that is on the wall, as this instance stands on no word that its host holds: none
// under a walk, whose turns end it, nor for a viewer, whose feed is its run's to judge. A host
// stands a window itself as it takes a term, and has two passes more to answer in; a relay
// that stands too closes its own link first, and says so to whoever is behind it.
func (u *Authority) standing(at stallWatch, held bool) (window time.Duration, stands bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	stands = held && u.told && !u.holds && u.contested == 0 && !u.fork && u.local != 0
	if stands && !u.stood {
		u.nextAsk = at.at.Add(parameter.NetworkRejoinPassInterval)
	}
	u.stood = stands
	switch {
	case !stands:
		return parameter.NetworkLinkDeadAfter, false
	case at.on != uint32(at.holder):
		return parameter.NetworkFollowWindow, true
	}
	return parameter.NetworkSuccessionWindow + 2*parameter.NetworkRejoinPassInterval, true
}

// askStanding sends its host, or the relay on that link, this instance's membership report
// again, once a pass, for the newest index in answer (Corrections.sayAgain): a host that holds
// the session says so once by itself, and its guests stand for as long as it does.
func (u *Authority) askStanding(on uint32, now time.Time) {
	u.mu.Lock()
	due := !now.Before(u.nextAsk)
	if due {
		u.nextAsk = now.Add(parameter.NetworkRejoinPassInterval)
	}
	u.mu.Unlock()
	if due {
		u.sayMember(on)
	}
}

// sayMember sends one link this instance's membership report again.
func (u *Authority) sayMember(on uint32) {
	body, err := network.EncodeAuthorityReport(u.membership().Sign(u.inst.LocalKey()))
	if port := u.inst.Transport(); port != nil && err == nil {
		port.Send(on, uint8(network.MsgAuthorityReport), body)
	}
}

// hears notes whether this instance's host holds the session, by a header of its, and reports
// a hold that is over by it. A link brings an index ahead of a body before it, so one of a tick
// before is passed over, and at one tick the end stands: a host holds there once.
func (u *Authority) hears(h snapshot.CaptureHeader) (over bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	at := cmp.Or(cmp.Compare(h.Run, u.said.Run), cmp.Compare(h.Tick, u.said.Tick))
	if u.said != (event.Stamp{}) && (at < 0 || at == 0 && h.Held) {
		return false
	}
	over = u.holds && !h.Held
	u.holds, u.told, u.said = h.Held, true, event.Stamp{Run: h.Run, Tick: h.Tick}
	return over
}

// Open records the term and membership this instance enters a session under. It
// is the same call from every door — a tick-zero lobby, a mid-run join, a `:host`
// that opens a solo run, and a run reopening its world after `:leave` — because
// they differ in how the offer was obtained and not in what it says. Whatever a
// session left here, its succession included, ends with it.
func (u *Authority) Open(o network.SessionOffer, local link.PeerID) {
	u.mu.Lock()
	u.term = max(o.Term, network.FirstTerm)
	u.holder = o.Host
	u.local = local
	u.roster = slices.Clone(o.Roster)
	u.anchor = o.Anchor
	u.chain = slices.Clone(o.Chain)
	u.before, u.list, u.beside, u.chainSent = chainList{}, chainList{}, chainList{}, make(map[uint32]uint64)
	u.termKeys = slices.Clone(o.TermKeys)
	if len(u.termKeys) == 0 {
		u.termKeys = extendTermKeys(nil, u.term, rosterKey(o.Roster, o.Host))
	}
	u.fixed = o.FixedAuthority
	u.direct, u.relay = o.Relay == 0 && o.Host != local, o.Relay
	u.fork = false
	u.record, u.refused = network.HandoffRecord{}, 0
	clear(u.accepted)
	u.contested, u.lost, u.opened, u.walkFrom = 0, 0, time.Time{}, time.Time{}
	u.redialing, u.published, u.cutSince, u.cutRedialing = false, false, time.Time{}, false
	u.following = false
	u.reports, u.reportsFor, u.resumeBy = nil, u.term, time.Time{}
	u.reconcileAt, u.badgeUntil = 0, 0
	u.holds, u.told, u.said = false, false, event.Stamp{}
	u.mu.Unlock()
	u.statMigrating.Store(false)
	u.statHostLost.Store(false)
	u.statRelayLost.Store(false)
	u.publish()
}

// Pin sets whether authorship stays with the participant that opened the session.
// A session opened for its holder's own bots takes the policy it opens to others on.
func (u *Authority) Pin(fixed bool) {
	u.mu.Lock()
	u.fixed = fixed
	u.mu.Unlock()
}

// Fixed reports whether the session pins its authority, as its offer or Pin said.
func (u *Authority) Fixed() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.fixed
}

// Term, Holder and Local are the three identities the rest of the session reads.
func (u *Authority) Term() network.AuthorityTerm {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.term
}

// Holder is the participant currently authoring.
func (u *Authority) Holder() link.PeerID {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.holder
}

// Local is this instance's own identity in the session.
func (u *Authority) Local() link.PeerID {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.local
}

// isAuthority reports whether this instance is the one authoring.
func (u *Authority) isAuthority() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.term > 0 && u.local != 0 && u.local == u.holder
}

// watching reports an instance that follows a session it holds no place in, a
// viewer: it is sent whole worlds on its feed's period, and never succeeds anyone.
func (u *Authority) watching() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.term > 0 && u.local == 0
}

// awaitsNone reports an instance no authority's world is due at: its authority went
// and the succession for it is open, or closed as a fork, which authors from here.
func (u *Authority) awaitsNone() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.contested != 0 || u.fork
}

// Migrating reports whether a succession is in progress, which is what refuses a
// join rather than admitting it into a term that is about to end.
func (u *Authority) Migrating() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.contested != 0
}

// admit is the wire gate: whether an artifact produced under term may be acted on.
// Older is ignored, equal acted on, newer refused rather than adopted — only a
// handoff record may raise this instance's term, so an artifact under a term nobody
// handed it is a fork or a skipped succession. Both are reported, neither followed: the
// record that would hand it over is asked for, and the relay that brought it let go.
func (u *Authority) admit(term network.AuthorityTerm, from uint32) bool {
	u.mu.Lock()
	held, fork := u.term, u.fork
	u.mu.Unlock()
	switch {
	case held == 0:
		return true // this run is not in a session: nothing to be authoritative over
	case term == 0:
		u.refuse(from, term, "carries no authority term")
		return false
	case term < held:
		u.tel.StaleTerm.Add(1)
		return false
	case term == held:
		return true
	}
	u.refuse(from, term, "names a term this instance was never handed")
	if fork {
		u.inst.SetStatusMessage(
			"This instance is a local fork; the session has elected a new authority and cannot be rejoined", parameter.StatusAlert)
	}
	u.ask(from)
	u.inst.LetGo(from)
	return false
}

// admitWritten is admit for what names its author, the authority held alone: another may hold
// the same term, where the last departure one lost authority crossed reached one of them.
func (u *Authority) admitWritten(h snapshot.CaptureHeader, from uint32) bool {
	if !u.admit(h.Term, from) {
		return false
	}
	if u.Term() == 0 || u.wrote(h) {
		return true
	}
	u.refuse(from, h.Term, "is another authority's of the term held")
	return false
}

// wrote reports a header as the word of the authority held, under the term held.
func (u *Authority) wrote(h snapshot.CaptureHeader) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return h.Term == u.term && h.Authority == uint32(u.holder)
}

// ask sends from, and nobody else, this instance's own notice, as an artifact of a later
// term comes down that link: the record of it was lost on its way, or came before the
// link or off one not heeded, and the far end answers a notice with the one it follows.
// Once a pass, since a record refused here would be asked for at every artifact; a walk
// asks every link by itself.
func (u *Authority) ask(from uint32) {
	port := u.inst.Transport()
	if from == 0 || port == nil || u.linked(u.Holder()) || !u.heeds(from) {
		return
	}
	now := time.Now() // [wall]
	u.mu.Lock()
	rep := network.AuthorityReport{Term: u.term, From: u.local, Host: u.holder, Lost: true}
	due := u.contested == 0 && !u.fixed && !u.fork && u.local != 0 && u.local != u.holder && !now.Before(u.nextAsk)
	if due {
		u.nextAsk = now.Add(parameter.NetworkRejoinPassInterval)
	}
	u.mu.Unlock()
	if !due {
		return
	}
	if body, err := network.EncodeAuthorityReport(rep.Sign(u.inst.LocalKey())); err == nil {
		port.Send(from, uint8(network.MsgAuthorityReport), body)
	}
	u.reach.await(now)
}

// refuse records and reports one artifact turned away by the term gate.
func (u *Authority) refuse(from uint32, term network.AuthorityTerm, why string) {
	u.statRefused.Add(1)
	u.log.Warn("session", "msg", "authoritative artifact refused",
		"peer", from, "term", uint64(term), "held", uint64(u.Term()), "reason", why)
}

// === succession ===

// reportKey is one report: who sent it, the authority it names, and whether as lost, a
// notice, or as joined.
type reportKey struct {
	from link.PeerID
	term network.AuthorityTerm
	host link.PeerID
	lost bool
}

// peerLost is the transport's report that a direct neighbor has gone. It starts
// a succession only for the participant that was authoring; any other departure
// is the authority's to cross.
func (u *Authority) peerLost(id uint32) {
	u.mu.Lock()
	start := u.term > 0 && link.PeerID(id) == u.holder && u.local != u.holder && u.contested == 0
	u.mu.Unlock()
	if !start {
		return
	}
	u.beginSuccession(link.PeerID(id))
}

// beginSuccession opens the walk down the candidates for the authority that went and
// floods this survivor's notice. One with a link of its own to that authority
// redials it first, and its walk begins when the redial ends; a person a relay carries
// waits on that relay (following), or, in a pinned session, redials it at once if it has
// gone already (followGone); any other walks at once.
func (u *Authority) beginSuccession(lost link.PeerID) {
	redials := u.inst.Redials() // asked off the lock, as linked is
	u.mu.Lock()
	relay, follows, pinned := u.relay, !u.direct && u.relay != 0 && redials, u.fixed
	u.mu.Unlock()
	if follows && pinned && !u.linked(relay) {
		u.followGone(lost)
		return
	}
	u.mu.Lock()
	if u.contested != 0 || u.term == 0 || u.fork {
		u.mu.Unlock()
		return
	}
	now := time.Now() // [wall]
	u.contested, u.lost, u.opened = u.term, lost, now
	// Raised before the redial starts, since its dial loop reads it at once, and
	// lowered again for a run that will not redial.
	u.walkFrom, u.redialing, u.published = time.Time{}, u.direct, false
	u.following = follows
	maps.DeleteFunc(u.reports, func(k reportKey, _ struct{}) bool { return k.term < u.term })
	held, local, fixed, direct, following := u.contested, u.local, u.fixed, u.direct, u.following
	u.mu.Unlock()

	redial := direct && u.inst.Redial(lost)
	u.mu.Lock()
	if u.contested == held && !redial && !following {
		u.redialing, u.walkFrom = false, now
	}
	u.mu.Unlock()
	// Nobody plays on in a world the next host is about to replace, so the session
	// stands still until it resumes; a pinned one forks once its redial ends, or once
	// the relay it follows has gone and its redial of that relay ended.
	if !fixed || redial || following {
		u.inst.Freeze()
	}
	news := u.newsOf(lost) // at the tick it stands at, where it does
	_, _, index := u.corrections.newestIndex()
	u.mu.Lock()
	u.lostNews, u.lostIndex = news, index
	u.mu.Unlock()
	u.statMigrating.Store(!fixed) // a pinned session reads Host lost while it redials
	if following && fixed {
		// As a survivor reads the loss its own link saw (NetworkSystem.reportDisconnect).
		u.statHostLost.Store(true)
	}
	u.log.Warn("session", "msg", "authority lost; walking the succession list",
		"peer", uint64(lost), "term", uint64(held), "local", uint64(local), "redial", redial,
		"following", following)
	u.sendReport()
	u.drive()
}

// endFollow closes the walk a follower held open on its relay, which has gone: to a
// fork that kept this instance's place, or back to the authority that holds it.
// Either way this instance is cut off, and redials the door it joined at, where
// that relay answers, for a window before it goes on alone (driveCutOff).
func (u *Authority) endFollow() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.following && u.contested != 0 {
		u.contested, u.lost, u.walkFrom = 0, 0, time.Time{}
	}
}

// followGone is the loss for a would-be follower whose relay went before word of it,
// or of it again, came: the redial of that relay the cut-off path runs is the follow,
// which a walk opened now would end (driveCutOff). It stands frozen meanwhile,
// reading Host lost, as one that waited on its relay does.
func (u *Authority) followGone(lost link.PeerID) {
	u.mu.Lock()
	first := u.contested == 0 && u.term != 0 && !u.fork && !u.following
	u.following = u.following || first
	held, local := u.term, u.local
	u.mu.Unlock()
	if first {
		u.inst.Freeze()
		u.statHostLost.Store(true)
		u.log.Warn("session", "msg", "authority lost; walking the succession list",
			"peer", uint64(lost), "term", uint64(held), "local", uint64(local), "redial", false,
			"following", true)
	}
	u.drive()
}

// close ends this instance's redial and its walk, which only the loop that drove
// it would have ended: the run's dials on either (Instance.Redial) stop.
func (u *Authority) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.contested, u.redialing, u.cutRedialing = 0, false, false
}

// Redialing reports that this instance still waits on its redial of lost: nothing
// ended the wait and its window has not run out.
func (u *Authority) Redialing(lost link.PeerID) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := time.Now() // [wall]
	return u.redialOpenLocked(lost, now) || u.cutRedialOpenLocked(lost, now)
}

// RedialAdmitted reports whether the run may go back to lost through the dial that
// authority admitted, or a candidate relaying for it did: it may while the walk for
// lost is open, having followed nobody else, or the one lost's relay's word opened. On true
// this instance takes no turn and follows no record: the run it is replaced by is in its
// place.
func (u *Authority) RedialAdmitted(lost link.PeerID) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := time.Now()                                              // [wall]
	followed := u.contested != 0 && u.following && u.relay == lost // past the redial's window too
	if !u.walkOpenLocked(lost) && !followed && !u.cutRedialOpenLocked(lost, now) {
		return false
	}
	u.contested, u.redialing, u.cutRedialing, u.fork = 0, false, false, true
	u.following = false
	return true
}

// Rejoins is whom a run that lost lost may rejoin its host through now: the
// candidates whose turn has come, while its walk for that loss is open and its
// redial of the host has ended. In a session pinned to that host it is nobody, as
// nothing its chain names is dialed there (Reach.dial).
func (u *Authority) Rejoins(lost link.PeerID) ([]link.PeerID, bool) {
	u.mu.Lock()
	now := time.Now() // [wall]
	open := !u.fixed && u.walkOpenLocked(lost) && !u.redialOpenLocked(lost, now)
	u.mu.Unlock()
	if !open {
		return nil, false
	}
	return u.walkTargets(now), true
}

// walkOpenLocked is a succession for lost still open on this instance. Caller holds mu.
func (u *Authority) walkOpenLocked(lost link.PeerID) bool {
	return u.contested != 0 && u.lost == lost && !u.fork
}

// RedialRefused ends the wait on this instance's redial of lost: that authority
// refused it, nothing answered at its door, or it holds no place for this instance.
// The walk begins.
func (u *Authority) RedialRefused(lost link.PeerID) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := time.Now() // [wall]
	if u.redialOpenLocked(lost, now) {
		u.walkFrom = now
	}
	if u.cutRedialOpenLocked(lost, now) {
		u.cutRedialing = false
	}
}

// redialOpenLocked is Redialing at now. Caller holds mu.
func (u *Authority) redialOpenLocked(lost link.PeerID, now time.Time) bool {
	return u.contested != 0 && u.lost == lost && u.redialing && u.walkFrom.IsZero() &&
		now.Sub(u.opened) < u.redialWindowLocked()
}

// redialWindowLocked is how long a redial of the authority this instance lost holds
// its walk: a succession window where a candidate's turn follows, and the away window
// in a session pinned to that host, where nobody's does and this instance's place
// waits as long. Caller holds mu.
func (u *Authority) redialWindowLocked() time.Duration {
	if u.fixed && u.redialing {
		return parameter.SessionAwayWindow
	}
	return parameter.NetworkSuccessionWindow
}

// sendReport floods this survivor's notice that its authority went, again on a link
// opened during the walk: the far end may host, or carry this instance to a host,
// and the record it took was flooded before the link existed.
func (u *Authority) sendReport() {
	u.mu.Lock()
	rep := network.AuthorityReport{Term: u.contested, From: u.local, Host: u.lost, Lost: true}
	u.mu.Unlock()
	u.report(rep)
}

// report records and floods one report of this instance's own, signed as its own.
func (u *Authority) report(rep network.AuthorityReport) {
	if rep.Term == 0 || rep.From == 0 {
		return
	}
	rep = rep.Sign(u.inst.LocalKey())
	u.recordReport(rep)
	body, err := network.EncodeAuthorityReport(rep)
	if err != nil {
		return
	}
	u.flood(network.MsgAuthorityReport, 0, body)
}

// keyOf is the roster's key for one participant, or that of one whose arrival has yet to
// apply here, as behind a handoff, which speaks meanwhile; "" for any other.
func (u *Authority) keyOf(id link.PeerID) string {
	arriving := u.inst.Arriving() // ahead of the cursors, to which a tick between the two moves one
	return cmp.Or(rosterKey(u.currentRoster(), id), rosterKey(arriving, id))
}

// currentRoster is the closed roster as the world holds it rather than as the offer
// that admitted this instance described it. A mid-run joiner's offer names the lobby
// at the moment it dialed, so two participants would hold two lists; arrivals and
// departures are barrier-bound crossings, so the cursor roster is the same list
// everywhere. The offer stays as the fallback before the cursors exist.
func (u *Authority) currentRoster() []network.RosterEntry {
	out := u.inst.WorldRoster()
	if len(out) == 0 {
		u.mu.Lock()
		out = slices.Clone(u.roster)
		u.mu.Unlock()
	}
	return out
}

// walkRoster is currentRoster as a walk and a record are read by: one away whose return the
// lost authority crossed, still to apply here, is here.
func (u *Authority) walkRoster() []network.RosterEntry {
	arriving := u.inst.Arriving() // ahead of the cursors, as keyOf has it
	roster := u.currentRoster()
	for i := range roster {
		roster[i].Away = roster[i].Away && !slices.ContainsFunc(arriving, func(p network.RosterEntry) bool { return p.ID == roster[i].ID })
	}
	return roster
}

// recordReport notes one report, reporting whether it was new. The set is what ends
// the flood: a report says one thing and says it once, of one of the two authorities
// onReport takes news of.
func (u *Authority) recordReport(rep network.AuthorityReport) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	k := reportKey{from: rep.From, term: rep.Term, host: rep.Host, lost: rep.Lost}
	if _, seen := u.reports[k]; seen {
		return false
	}
	if u.reports == nil {
		u.reports = make(map[reportKey]struct{}, 2*len(u.roster))
	}
	u.reports[k] = struct{}{}
	return true
}

// NoteJoined notes whoever this authority crosses an arrival of as one of its group: a run a
// door let in opened its session under this term, and sends no report of joining it.
func (u *Authority) NoteJoined(id link.PeerID) {
	u.mu.Lock()
	term, host := u.term, u.holder
	u.mu.Unlock()
	u.recordReport(network.AuthorityReport{Term: term, From: id, Host: host})
}

// joinedLocked reports one of the group of the authority this instance follows, by its own
// report or as that one seated it. Caller holds mu.
func (u *Authority) joinedLocked(id link.PeerID) bool {
	_, ok := u.reports[reportKey{from: id, term: u.term, host: u.holder}]
	return ok
}

// drive advances the succession. It is called from the correction loop, which runs
// between two ticks on every instance whichever half of the protocol it is, and
// from each succession frame that arrives — so the walk proceeds on evidence as
// well as on its deadlines.
func (u *Authority) drive() {
	u.driveReturns()
	u.mu.Lock()
	contested := u.contested
	badge, reconcile := u.badgeUntil, u.reconcileAt
	due := u.chainDue
	u.chainDue = false
	u.mu.Unlock()

	if due {
		u.PublishChain()
	}
	u.takeBeside()
	u.passChain()
	tick := u.inst.Position().Tick
	if badge != 0 && tick >= badge {
		u.mu.Lock()
		u.badgeUntil = 0
		u.mu.Unlock()
		u.statMigrating.Store(false)
	}
	if reconcile != 0 && tick >= reconcile {
		u.reconcile()
	}
	now := time.Now() // [wall] the walk and the policies below run over links, not the game
	if contested != 0 && u.regain(now) {
		contested = 0
	}
	cut := contested == 0 && u.reach.cutOff()
	// Before the walk, which a cut-off redial holds for a window. The reachability
	// work runs on the same loop and for the same reason: it is between two ticks,
	// on every instance, whichever half of the protocol it is.
	u.driveCutOff(cut, now)
	if contested != 0 {
		u.driveFollow(now)
	}
	u.reach.drive(contested != 0 || cut)
	u.driveEviction(now)
	u.driveIngress(now)
	u.driveShedding(now)
	u.driveSilence()
	if contested != 0 {
		u.driveWalk(now)
	}
	u.driveResume()
}

// driveReturns marks the chain due as a participant on it is back from away: the holder
// keeps, or has put back, an entry each guest dropped as the departure applied there,
// which may be after the list that has it.
func (u *Authority) driveReturns() {
	chain := u.Chain()
	if len(chain) == 0 || !u.isAuthority() {
		u.chainAway = nil
		return
	}
	var away []link.PeerID
	back := false
	for _, e := range u.currentRoster() {
		switch {
		case !slices.ContainsFunc(chain, func(c network.ChainEntry) bool { return c.ID == e.ID }):
		case e.Away:
			away = append(away, e.ID)
		default:
			back = back || slices.Contains(u.chainAway, e.ID)
		}
	}
	u.chainAway = away
	if back {
		u.mu.Lock()
		u.chainDue = true
		u.mu.Unlock()
	}
}

// turnsLocked is how many candidates' turns have begun: the first's as this instance's
// walk begins, and the k-th's k windows after the loss, whoever counts, since the first
// may wait out a redial of the lost host that this instance's own path spared it. One
// past the list's length is where a walk gives up. Caller holds mu.
func (u *Authority) turnsLocked(now time.Time) int {
	if u.walkFrom.IsZero() {
		return 0
	}
	return max(1, int(now.Sub(u.opened)/parameter.NetworkSuccessionWindow))
}

// driveWalk takes this instance's turn on the list when it comes, and gives the
// session up past the last one, or at once in a pinned session, which has nobody
// to walk to. A redial nothing ended runs its window (redialWindowLocked), and a
// follower waits on its relay for as long as a turn waits, or for NetworkFollowWindow where
// nobody's follows, then on that relay's door for a window from its link's end (driveFollow).
func (u *Authority) driveWalk(now time.Time) {
	roster := u.walkRoster()
	u.mu.Lock()
	relay, following, pinned, lost, since, listed := u.relay, u.following, u.fixed, u.lost, now.Sub(u.opened), now.Sub(u.listed)
	u.mu.Unlock()
	// Read on every pass, not at the loss: the notice that opened the walk and the
	// relay's link going reach this instance in either order.
	gone := following && !u.linked(relay)
	if gone && pinned {
		u.endFollow()
		return
	}
	// One linked here again has its word waited for, a pass longer than one that just took the
	// term stands: a turn taken ahead of its next epoch parts from an authority that plays on.
	if since < parameter.NetworkSuccessionWindow+parameter.NetworkRejoinPassInterval && u.linked(lost) {
		return
	}
	// A newer list may have this turn come, or the last one gone, as whoever took one ahead is
	// first heard of: its record is on its way behind that list (answer), or the next pass's.
	if listed < parameter.NetworkRejoinPassInterval {
		return
	}
	u.mu.Lock()
	list := network.SuccessionCandidates(roster, u.lost, u.chain)
	wait, walked := u.redialWindowLocked(), now.Sub(u.opened)
	if u.following && (u.fixed || len(list) == 0) {
		wait = parameter.NetworkFollowWindow
	}
	door := u.cutRedialOpenLocked(relay, now)
	if k := slices.Index(list, u.local) + 1; k != 0 { // its record is to reach the next one ahead of that one's turn
		door = door && walked < time.Duration(k+1)*parameter.NetworkSuccessionWindow-parameter.NetworkRejoinPassInterval
	}
	if u.walkFrom.IsZero() && !door && (gone || walked >= wait) {
		u.walkFrom = now
	}
	contested, fixed, turns := u.contested, u.fixed, u.turnsLocked(now)
	past := turns > len(list)
	u.mu.Unlock()
	if turns == 0 || door {
		return
	}
	if !fixed {
		u.trySucceed(now)
	}
	u.mu.Lock()
	stillOpen := u.contested == contested
	u.mu.Unlock()
	switch {
	case !stillOpen:
	case fixed:
		u.giveUp("the session pinned its authority")
	case past && listed >= parameter.NetworkSuccessionWindow+parameter.NetworkRejoinPassInterval:
		u.giveUp("no candidate's record arrived") // whoever sent a shorter list may have just lost the host
	}
}

// driveFollow has a follower redial its relay's door, in a session that migrates, once that
// one's link goes: a relay its host took back is another run there. The walk waits a window
// for it, or to a pass short of the turn past its own (driveWalk), and one alone however
// often such a link comes and goes. No peer link to that relay is dialed meanwhile
// (walkTargets), which would hold the identity its door gives back.
func (u *Authority) driveFollow(now time.Time) {
	u.mu.Lock()
	relay, due := u.relay, u.following && !u.fixed && u.cutSince.IsZero()
	u.mu.Unlock()
	if !due || u.linked(relay) {
		return
	}
	u.mu.Lock()
	u.cutSince = now
	u.mu.Unlock()
	u.redialRelay(relay)
}

// regain ends the walk of a survivor on the word alone of the authority it lost, its hold or an
// epoch of its since, on a link here again, which a stalled one opens too, or through the relay
// whose word the loss was. Its own redial goes on first, which takes back the place that loss
// cost, as its next epoch on a link that one opened does. The notices go with the walk, for a
// second loss under the term to open another.
func (u *Authority) regain(now time.Time) bool {
	u.mu.Lock()
	lost, then, direct, redials := u.lost, u.lostNews, u.direct, u.redialOpenLocked(u.lost, now)
	u.mu.Unlock()
	linked, news, holds := u.linked(lost), u.newsOf(lost), u.holdsSince()
	if redials || !linked && direct || news.heard == then.heard && !holds {
		return false
	}
	// An epoch short of the tick this run stands at leaves it standing, for good should that
	// authority stall again: the walk waits a window more for the next.
	if !holds && u.inst.Held() && news.run == then.run && news.tick == then.tick {
		u.mu.Lock()
		u.lostNews, u.opened, u.walkFrom, u.redialing = news, now, time.Time{}, false
		u.mu.Unlock()
		return false
	}
	u.mu.Lock()
	term := u.contested
	u.contested, u.lost, u.walkFrom = 0, 0, time.Time{}
	u.redialing, u.published, u.following = false, false, false
	u.cutSince, u.cutRedialing = time.Time{}, false
	if linked {
		u.direct, u.relay = true, 0
	}
	maps.DeleteFunc(u.reports, func(k reportKey, _ struct{}) bool { return k.lost && k.term == term && k.host == lost })
	u.mu.Unlock()
	u.statMigrating.Store(false)
	u.statHostLost.Store(false)
	if linked {
		u.sayMember(uint32(lost)) // which crossed this instance out as the link went, and gives its place back (takeBack)
	}
	u.log.Info("session", "msg", "the authority lost is alive; going on with it",
		"authority", uint64(lost), "term", uint64(term), "linked", linked)
	return true
}

// holdsSince reports the authority this instance lost holding the session, by its newest index,
// come since the walk opened: one that does closes no epoch, and says it again to whoever asks.
func (u *Authority) holdsSince() bool {
	h, from, index := u.corrections.newestIndex()
	u.mu.Lock()
	since := index > u.lostIndex
	u.mu.Unlock()
	return since && h.Held && u.wrote(h) && u.inst.WayUp(from)
}

// driveCutOff gives up a session this instance has had no path to for as long as a
// walk down the whole list takes: no candidate it reached carries it. It starts over as
// the link of a relay let go closes, since only then does that one's door take it back.
// Until then it reads its relay lost, since its host may be alive (network.relay_lost).
func (u *Authority) driveCutOff(cut bool, now time.Time) {
	u.mu.Lock()
	relay := u.relay
	if !cut && (u.contested == 0 || !u.following || u.fixed) { // a follower's walk keeps its own (driveFollow)
		u.cutSince, u.cutRedialing = time.Time{}, false
	}
	// One that follows its relay heard its host go, and a fork goes on as what it lost.
	if lost := cut && relay != 0 && !u.following; !u.fork {
		u.statRelayLost.Store(lost)
	}
	u.mu.Unlock()
	if !cut {
		return
	}
	linked := u.linked(relay)
	u.mu.Lock()
	opened := u.cutSince.IsZero() || u.cutLinked && !linked
	if opened {
		u.cutSince, u.cutLinked = now, linked
	}
	since, holder, chain := u.cutSince, u.holder, slices.Clone(u.chain)
	u.mu.Unlock()
	if opened {
		u.redialRelay(relay)
	}
	turns := len(network.SuccessionCandidates(u.walkRoster(), holder, chain)) + 1
	if now.Sub(since) >= time.Duration(turns)*parameter.NetworkSuccessionWindow {
		u.giveUp("no participant carries this instance to its authority")
	}
}

// redialRelay opens the cut-off redial: the run dials the relay it lost its path
// at, at the door it joined through, for one window before the walk, as a survivor
// redials the host it lost. The flag is raised first, since the run's loop reads it
// at once, and lowered again for a run that will not redial.
func (u *Authority) redialRelay(relay link.PeerID) {
	if relay == 0 || u.linked(relay) {
		return
	}
	u.mu.Lock()
	u.cutRedialing = true
	u.mu.Unlock()
	redial := u.inst.Redial(relay)
	if !redial {
		u.mu.Lock()
		u.cutRedialing = false
		u.mu.Unlock()
	}
	u.log.Warn("session", "msg", "path to the authority lost", "relay", uint64(relay), "redial", redial)
}

// cutRedialOpenLocked is the redial at now of lost, the relay whose link went, which its
// window ends. Caller holds mu.
func (u *Authority) cutRedialOpenLocked(lost link.PeerID, now time.Time) bool {
	return u.cutRedialing && u.relay == lost && !u.cutSince.IsZero() &&
		now.Sub(u.cutSince) < parameter.NetworkSuccessionWindow
}

// driveResume ends the host's window: its group resumes once every survivor's
// membership is in, or once the window runs out for whoever is missing. The lost
// authority's own bots went with it, and nothing reports for a Wraith.
func (u *Authority) driveResume() {
	u.mu.Lock()
	by, lost := u.resumeBy, u.record.Predecessor
	u.mu.Unlock()
	if by.IsZero() {
		return
	}
	roster := u.currentRoster()
	u.mu.Lock()
	missing := slices.ContainsFunc(roster, func(p network.RosterEntry) bool {
		return p.ID != lost && p.Holder != lost && !p.Away && !u.joinedLocked(p.ID)
	})
	if u.resumeBy.IsZero() || missing && time.Now().Before(by) { // [wall]
		u.mu.Unlock()
		return
	}
	u.resumeBy = time.Time{}
	u.mu.Unlock()
	u.inst.Thaw()
}

// reconcile keeps the place of every participant the host's group does not hold as
// a Wraith, a floor after play resumed: a survivor that followed another host, or
// none, reported no membership at this term. Its bots wait with it, and one away
// waits already. The lost authority's departure crossed as the term was taken. Whoever the
// record's chain names and no cursor holds never arrived, and its identity is free again.
func (u *Authority) reconcile() {
	roster := u.currentRoster()
	u.mu.Lock()
	u.reconcileAt = 0
	chain := u.record.Chain
	var away []network.RosterEntry
	for _, p := range roster {
		if p.ID != u.local && p.ID != u.record.Predecessor && p.Holder == 0 && !p.Away &&
			!u.joinedLocked(p.ID) {
			away = append(away, p)
		}
	}
	u.mu.Unlock()
	for _, e := range chain {
		if !slices.ContainsFunc(roster, func(p network.RosterEntry) bool { return p.ID == e.ID }) {
			u.ForgetReachable(e.ID)
		}
	}
	if len(away) > 0 {
		u.inst.CrossDepartures(away)
	}
}

// restartRun moves the pending deadlines onto a run that restarted the tick count
// at tick: each starts again there, which can only lengthen it, where a deadline
// from the run before would not fall due until the new run passed it.
func (u *Authority) restartRun(tick uint64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.badgeUntil != 0 {
		u.badgeUntil = tick + parameter.NetworkMigrationBadgeTicks
	}
	if u.reconcileAt != 0 {
		u.reconcileAt = tick + parameter.NetworkSuccessionTicks
	}
}

// trySucceed takes a term when this instance's turn on the list has come and no
// record reached it first. Candidate k takes the term k past the lost one's, so no two
// down one list share a term, and an earlier one's wins wherever it arrives in time. Its
// turn passes with no baseline to author from, once its player lets no session move here
// (Instance.TakesOver), and while its cursor is still the run's it took its place from.
func (u *Authority) trySucceed(now time.Time) {
	roster := u.walkRoster()
	u.mu.Lock()
	if u.contested == 0 || u.published || u.local == 0 {
		u.mu.Unlock()
		return
	}
	held, lost, local, turns := u.contested, u.lost, u.local, u.turnsLocked(now)
	k := slices.Index(network.SuccessionCandidates(roster, lost, u.chain), local) + 1
	u.mu.Unlock()
	if k == 0 || k > turns {
		return
	}
	evidenceTick, retained := u.corrections.retentionEvidence()
	if retained == 0 || !u.inst.TakesOver() || u.inst.Superseding() {
		return
	}

	// Read before the lock: the membership's tables take their own, under which an
	// offer reads this instance's term.
	own, keepOut := u.inst.LocalKey(), u.inst.KeepOut()
	ownKey := ""
	if own.Valid() {
		ownKey = network.EncodeKey(own.Public())
	}
	u.mu.Lock()
	if u.contested != held || u.published {
		u.mu.Unlock()
		return
	}
	u.published = true
	term := held + network.AuthorityTerm(k)
	rec := network.HandoffRecord{
		Term:        term,
		Authority:   local,
		Predecessor: lost,
		Roster:      roster,
		Anchor:      u.anchor,
		// The predecessor's identity returns to the pool, so its entry describes
		// nobody now.
		Chain:        u.chain.Without(lost),
		TermKeys:     extendTermKeys(u.termKeys, term, ownKey),
		KeepOut:      keepOut,
		EvidenceTick: evidenceTick,
	}
	u.mu.Unlock()
	rec = rec.Sign(own)

	if err := u.adopt(rec, 0); err != nil {
		u.log.Error("session", "msg", "succession could not adopt its own record", "error", err.Error())
		return
	}
	// The roster taken over names everyone, the group or not. Reconciled a floor
	// after play resumes rather than now, because a survivor a relay away is still
	// arriving and keeping it away here would take a cursor it still simulates.
	u.mu.Lock()
	u.reconcileAt = u.inst.Position().Tick + parameter.NetworkSuccessionTicks
	u.resumeBy = now.Add(parameter.NetworkSuccessionWindow)
	u.mu.Unlock()
}

// giveUp ends a walk no record answered, or a path no participant restored: this
// instance's turn never came or it had nothing retained to author from, or the session
// pinned its authority. What is left is the local continuation, said plainly: its own game
// from the last authoritative state. A run that stays the fork closes the links of those
// behind it, who wait on it while it ticks (watchStall).
func (u *Authority) giveUp(why string) {
	// Read before the state is cleared: the run goes on with the roster it held when
	// its authority went.
	roster := u.currentRoster()
	u.mu.Lock()
	if u.fork || u.term == 0 {
		u.mu.Unlock()
		return
	}
	held, holder, local := u.term, u.holder, u.local
	u.contested, u.published, u.redialing, u.cutRedialing = 0, false, false, false
	u.following = false
	u.walkFrom, u.cutSince = time.Time{}, time.Time{}
	u.fork = true
	u.mu.Unlock()

	u.statMigrating.Store(false)
	u.statHostLost.Store(true)
	u.publish()
	u.log.Warn("session", "msg", "continuing locally", "held_term", uint64(held),
		"authority", uint64(holder), "reason", why)
	u.inst.Forked(roster, local)
	if u.inst.Redials() {
		return // its loop takes it out of the session, and says so; its links go with the port
	}
	lost := "Host"
	if u.statRelayLost.Load() {
		lost = "Relay"
	}
	u.inst.SetStatusMessage(
		lost+" connection lost; continuing locally from the last authoritative state", parameter.StatusAlert)
	for _, id := range u.inst.Downstream() {
		u.inst.DropParticipant(id)
	}
}

// adopt installs a handoff record: the term, the authority, and the membership
// that moves with them.
//
// from is the link the record arrived on, or zero when this instance produced it.
func (u *Authority) adopt(rec network.HandoffRecord, from uint32) error {
	roster := u.walkRoster()
	direct, heeded := from == 0 || u.linked(rec.Authority), from == 0 || u.heeds(from)
	u.mu.Lock()
	// The conflict check comes first, and the order is the invariant rather than a
	// preference: a rival record for a term this instance has already adopted is
	// the split-brain case, and reaching the staleness test before it would
	// silently drop the very thing that has to be reported.
	if prior, ok := u.accepted[rec.Term]; ok {
		u.mu.Unlock()
		if prior.Authority != rec.Authority {
			return fmt.Errorf("term %d was already handed to participant %d; participant %d also claims it",
				rec.Term, prior.Authority, rec.Authority)
		}
		return nil // the same record arriving by a second path
	}
	// One at or below the term held is history, and one for a loss this instance
	// followed another host through, or none, is a group it did not join: past its
	// window a survivor follows only the host it joined.
	if rec.Term <= u.term || u.fork || rec.Predecessor != u.holder {
		u.mu.Unlock()
		return nil
	}
	if u.fixed {
		u.mu.Unlock()
		return errors.New("the session is pinned to its host")
	}
	// Passed over and not lost: this instance's own notice is answered with it, once its
	// walk opens or, where none does, once it meets that term on a link it heeds (ask).
	if u.contested == 0 && !heeded {
		u.mu.Unlock()
		return nil
	}
	held := u.term
	if u.beside.Count > u.list.Count {
		u.takeListLocked(u.beside) // no walk, nor a way up, took what came ahead of this record
	}
	if err := rec.Validate(roster, u.chain, held); err != nil {
		u.mu.Unlock()
		return err
	}
	// The keys of the terms this instance lived through are its own knowledge: a
	// record that names others for them would move those terms' passes to a forger.
	for i, k := range u.termKeys {
		if k != "" && i < len(rec.TermKeys) && rec.TermKeys[i] != "" && rec.TermKeys[i] != k {
			u.mu.Unlock()
			return fmt.Errorf("handoff names another authority key for term %d", network.FirstTerm+network.AuthorityTerm(i))
		}
	}
	u.term, u.holder = rec.Term, rec.Authority
	u.roster = slices.Clone(rec.Roster)
	u.anchor = rec.Anchor
	u.chain = slices.Clone(rec.Chain)
	u.before, u.list, u.beside, u.chainSent = u.list, chainList{}, chainList{}, make(map[uint32]uint64)
	if len(rec.TermKeys) != 0 {
		u.termKeys = slices.Clone(rec.TermKeys)
	} else {
		u.termKeys = extendTermKeys(u.termKeys, rec.Term, rosterKey(rec.Roster, rec.Authority))
	}
	u.record, u.refused = rec, 0 // a rival's for a term refused before is said again
	u.accepted[rec.Term] = rec
	// An instance the record reaches before any notice sees its authority go only now.
	learned := u.contested == 0
	u.reportsFor = held
	if learned {
		u.lost = rec.Predecessor
		maps.DeleteFunc(u.reports, func(k reportKey, _ struct{}) bool { return k.term < held })
	}
	u.contested, u.published, u.redialing, u.following = 0, false, false, false
	u.cutSince, u.cutRedialing = time.Time{}, false
	u.walkFrom, u.direct, u.relay = time.Time{}, direct, 0
	if !direct {
		u.relay = link.PeerID(from)
	}
	u.badgeUntil = u.inst.Position().Tick + parameter.NetworkMigrationBadgeTicks
	mine := u.local == rec.Authority
	u.mu.Unlock()

	// A record from a link other than its host's is followed through that link.
	var via link.PeerID
	if !direct {
		via = link.PeerID(from)
	}
	if learned && !mine {
		u.inst.Freeze()
	}
	u.mu.Lock()
	u.holds, u.told, u.stood = false, true, false // it reports here, and stands on that record alone
	u.said = event.Stamp{}
	u.mu.Unlock()
	u.statMigrations.Add(1)
	u.statMigrating.Store(true)
	u.statHostLost.Store(false)
	u.publish()
	u.inst.AuthorityChanged(rec, mine, via)

	u.log.Warn("session", "msg", "authority handed off",
		"term", uint64(rec.Term), "authority", uint64(rec.Authority),
		"predecessor", uint64(rec.Predecessor), "roster", len(rec.Roster),
		"evidence_tick", rec.EvidenceTick, "local", mine, "via", uint64(via))
	u.inst.SetStatusMessage(
		fmt.Sprintf("Authority moved to participant %d (term %d)", rec.Authority, rec.Term), parameter.StatusAlert)

	// The host floods its record; a survivor passes it on only to the links it
	// carries, since one it does not carry could not follow the host through it.
	if body, err := network.EncodeHandoff(rec); err == nil {
		if mine {
			u.flood(network.MsgAuthorityHandoff, 0, body)
		} else {
			u.forward(network.MsgAuthorityHandoff, from, body)
		}
	}
	// Every member reports the term it joined, which is how its host counts its group, and
	// one whose arrival went with the lost authority asks this one for another.
	u.report(u.membership())
	return nil
}

// membership is this instance's report of the authority it joined, and of the relay it
// follows that one through.
func (u *Authority) membership() network.AuthorityReport {
	waits := u.inst.Superseding()
	u.mu.Lock()
	defer u.mu.Unlock()
	return network.AuthorityReport{Term: u.term, From: u.local, Host: u.holder, Via: u.relay, Back: waits && u.record.Term == u.term}
}

// === reachability ===

// Chain is the candidate list, which is also the address book peers dial from.
func (u *Authority) Chain() network.SuccessionChain {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.chain)
}

// TermKeys is the authority key of each term since the first, which a door verifies
// a pass against (network.TermKey) and an offer carries to a joiner whole.
func (u *Authority) TermKeys() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.termKeys)
}

// extendTermKeys is keys with term's authority key in its place, any term between
// the last known and it, which no authority held, left empty.
func extendTermKeys(keys []string, term network.AuthorityTerm, key string) []string {
	n := int(max(term, network.FirstTerm)-network.FirstTerm) + 1
	out := slices.Clone(keys)
	for len(out) < n {
		out = append(out, "")
	}
	out = out[:n]
	out[n-1] = key
	return out
}

// rosterKey is the key the roster's entry for id carries, empty for none.
func rosterKey(roster []network.RosterEntry, id link.PeerID) string {
	if i := slices.IndexFunc(roster, func(p network.RosterEntry) bool { return p.ID == id }); i >= 0 {
		return roster[i].Key
	}
	return ""
}

// followed is the authority this instance follows through another participant's
// link rather than one of its own: a record that came through a relay, or a join
// at one. Reach dials it for a link of its own.
func (u *Authority) followed() (link.PeerID, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.term == 0 || u.fork || u.contested != 0 || u.direct || u.holder == u.local {
		return 0, false
	}
	return u.holder, true
}

// reachedHost notes a link of this instance's own to the authority it followed
// through another participant: its artifacts go there now (NetworkSystem.up), the
// relay lets it go as its window closes, and it redials that authority on a loss
// as one that had a link does.
func (u *Authority) reachedHost(host link.PeerID) {
	u.mu.Lock()
	reached := !u.direct && u.contested == 0 && u.holder == host && host != u.local
	if reached {
		u.direct, u.relay = true, 0
	}
	term := u.term
	u.mu.Unlock()
	if reached {
		u.log.Info("session", "msg", "authority reached on a link of this instance's own",
			"authority", uint64(host), "term", uint64(term))
	}
}

// successor is the first candidate this instance would walk to if the authority
// went now, exposed so a survivor holds a link to it before it needs one.
func (u *Authority) successor() (link.PeerID, bool) {
	roster := u.walkRoster()
	u.mu.Lock()
	defer u.mu.Unlock()
	list := network.SuccessionCandidates(roster, u.holder, u.chain)
	if len(list) == 0 {
		return 0, false
	}
	return list[0], true
}

// walkTargets is whom this instance dials: during a walk each candidate whose turn
// has begun, the first while it redials; cut off, every candidate, for one that
// carries it, once its redial of the relay it lost ends. Never itself, a relay it
// redials at its door, nor anybody once it goes on alone.
func (u *Authority) walkTargets(now time.Time) []link.PeerID {
	roster := u.walkRoster()
	u.mu.Lock()
	defer u.mu.Unlock()
	redials := u.cutRedialOpenLocked(u.relay, now)
	if u.fork || u.contested == 0 && redials {
		return nil
	}
	list := network.SuccessionCandidates(roster, u.holder, u.chain)
	if u.contested != 0 {
		list = list[:min(max(u.turnsLocked(now), 1), len(list))]
	}
	return slices.DeleteFunc(list, func(id link.PeerID) bool { return id == u.local || redials && id == u.relay })
}

// appendChain adds one participant that declared a port, which only the
// coordinator does, and leaves the chain to drive to publish. A joiner is noted
// under the session lock, or the world lock when it came through a relay, and a
// flood reads the transport under the world lock.
func (u *Authority) appendChain(id link.PeerID, addr string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if next := u.chain.Append(id, addr); !slices.Equal(u.chain, next) {
		u.chain, u.chainDue = next, true
	}
}

// noteDoor records one participant's door, which only the coordinator does, and
// leaves the chain to drive to publish.
func (u *Authority) noteDoor(id link.PeerID, door string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if next := u.chain.WithDoor(id, door); !slices.Equal(u.chain, next) {
		u.chain, u.chainDue = next, true
	}
}

// PublishChain sends every neighbor the chain whole, an empty one too, under the next count
// of the term, which is its holder's alone to raise. The coordinator also runs it as the
// session opens: each offer handed out during the lobby named the chain as it stood at that
// moment, so a participant admitted early holds a prefix until it is told the rest.
func (u *Authority) PublishChain() {
	key := u.inst.LocalKey() // off mu, since the membership's locks come before it
	u.mu.Lock()
	rec := network.PeerListRecord{
		Term: max(u.term, network.FirstTerm), Authority: u.holder, Count: u.list.Count + 1, Chain: u.chain,
	}.Sign(key)
	body, err := network.EncodePeerList(rec)
	if err != nil || u.holder != u.local {
		u.mu.Unlock()
		return
	}
	u.list = chainList{rec, body, false}
	u.mu.Unlock()
	u.sendChain(u.peers())
	u.log.Info("session", "msg", "succession chain published",
		"term", uint64(rec.Term), "count", rec.Count, "candidates", len(rec.Chain))
}

// passChain sends the last list to whoever came behind this instance after it went out, and
// on every link while this instance walks, since whoever walks beside it may hold an older. A
// link's going, or its falling silent, has it sent there again should one come back.
func (u *Authority) passChain() {
	to := u.inst.Downstream()
	if u.Migrating() {
		to = u.peers()
	}
	u.mu.Lock()
	maps.DeleteFunc(u.chainSent, func(id uint32, _ uint64) bool { return !slices.Contains(to, id) })
	u.mu.Unlock()
	u.sendChain(to)
}

// sendChain sends the last list published or taken under the term held to each of to it has
// not gone to. One whose queue is full is sent it at a later pass.
func (u *Authority) sendChain(to []uint32) {
	port := u.inst.Transport()
	if port == nil || !port.IsRunning() {
		return
	}
	u.mu.Lock()
	sent, count, body := u.chainSent, u.list.Count, u.list.body
	to = slices.DeleteFunc(slices.Clone(to), func(id uint32) bool { return sent[id] == count })
	u.mu.Unlock()
	for _, id := range to {
		if port.Send(id, uint8(network.MsgPeerList), body) {
			u.mu.Lock()
			sent[id] = count // of this term: Open and adopt start another
			u.mu.Unlock()
		}
	}
}

// ForgetReachable drops a participant that departed, or whose join did not end. A departure
// crossing has each instance drop the same entry; one that never crossed in has none, so
// the holder leaves its chain to drive to publish, since this runs under the world lock,
// which flooding would deadlock on.
func (u *Authority) ForgetReachable(id link.PeerID) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if next := u.chain.Without(id); len(next) != len(u.chain) {
		u.chain, u.chainDue = next, u.chainDue || u.holder == u.local
	}
}

// RestoreReachable puts a participant's entry back as its place is given back, for drive to
// publish: it went at everyone as its departure applied. It is the one the record this
// host took the term by has; the first host, which took none, keeps a leaf.
func (u *Authority) RestoreReachable(id link.PeerID) {
	u.mu.Lock()
	defer u.mu.Unlock()
	addr, _ := u.record.Chain.Lookup(id)
	door, _ := u.record.Chain.Door(id)
	u.chain, u.chainDue = u.chain.Append(id, addr).WithDoor(id, door), true
	u.log.Info("session", "msg", "place given back to its run", "peer", uint64(id), "term", uint64(u.term))
}

// onPeerList adopts one chain broadcast of exactly the term held, so one of a term it left
// resurrects no departed peer, under that term's authority key, which the roster lacks for
// a dedicated host. The way up alone brings it, as it does the roster; off another link it
// waits for a walk, all of which go down the last list signed (takeBeside). One of the count
// held or before is passed over; one taken is passed on, whoever brought it, once a link.
func (u *Authority) onPeerList(from uint32, body []byte) {
	rec, err := network.DecodePeerList(body)
	if err != nil {
		return
	}
	up, cut := u.inst.WayUp(from), !u.inst.Reaches()
	u.mu.Lock() // checked and taken under one, as a session opens or moves beside it
	mine := u.holder == u.local
	sound := !mine && rec.Term == u.term && rec.Authority == u.holder && rec.Chain.Valid() &&
		rec.Verify(network.EncodeKey(network.TermKey(u.termKeys, u.term)))
	taken := up && sound && rec.Count > u.list.Count
	if taken {
		u.takeListLocked(chainList{rec, body, cut})
		u.chainSent[from] = rec.Count
	} else if !up && sound && rec.Count > max(u.list.Count, u.beside.Count) {
		u.beside = chainList{rec, body, cut}
	}
	left := !mine && rec.Term < u.term
	u.mu.Unlock()
	switch {
	case taken:
		u.sendChain(u.peers())
	case left:
		u.tel.StaleTerm.Add(1)
	case !mine && !sound && (up || cut):
		u.statRefused.Add(1)
	}
}

// takeListLocked goes by l from here, and in a walk notes when. Caller holds mu.
func (u *Authority) takeListLocked(l chainList) {
	if u.chain, u.list = l.Chain, l; u.contested != 0 {
		u.listed = time.Now()
	}
}

// takeBeside takes the list that came beside the way up once this instance walks, or, with
// none then or since, once it has one: a relay it offers its epochs to sends it at once, ahead
// of the copy that makes it the way up, and no list of that count again.
func (u *Authority) takeBeside() {
	u.mu.Lock()
	waits := u.beside.body != nil
	u.mu.Unlock()
	if !waits {
		return
	}
	reaches, walks := u.inst.Reaches(), u.Migrating()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.beside.cut = u.beside.cut || !reaches; !walks && !(u.beside.cut && reaches) {
		return
	}
	if u.beside.Count > u.list.Count {
		u.takeListLocked(u.beside)
	}
	u.beside = chainList{}
}

// === inbound ===

// Receive takes one succession frame. It runs between two ticks, from the
// correction loop's drain, so it may decode and decide.
func (u *Authority) Receive(kind uint8, from uint32, body []byte) {
	switch link.MessageType(kind) {
	case network.MsgAuthorityReport:
		u.onReport(from, body)
	case network.MsgAuthorityHandoff:
		u.onHandoff(from, body)
	case network.MsgPeerList:
		u.onPeerList(from, body)
	}
}

// heeds reports whether news that came on from may move this instance off its
// authority with no walk open: on its way up, or on any link while it has none, as one
// whose relay went with its host hears of the next on a link it dialed. Asked off mu,
// since both answers take the world lock.
func (u *Authority) heeds(from uint32) bool {
	return u.inst.WayUp(from) || !u.inst.Reaches()
}

// onReport notes one report and acts on it. A notice says its sender lost the authority it
// names: a survivor two links from that authority learns of the loss here, and a host, or a
// survivor that carries the sender, answers one of the authority lost before its own with
// the record it follows. A membership report names the authority its sender joined, and the
// relay it follows it through, if any.
func (u *Authority) onReport(from uint32, body []byte) {
	rep, err := network.DecodeAuthorityReport(body)
	if err != nil || rep.From == 0 || rep.Host == 0 {
		return
	}
	// A report is its author's or nobody's: one forged for another participant
	// could make a survivor walk, or hand a term's group a member it never had.
	if !rep.Verify(u.keyOf(rep.From)) {
		u.statRefused.Add(1)
		return
	}
	u.mu.Lock()
	local, walks, fork := u.local, u.contested != 0, u.fork
	ours := rep.Term == u.term && rep.Host == u.holder
	before := !walks && !fork && rep.Lost && rep.Term == u.reportsFor && rep.Host == u.record.Predecessor
	u.mu.Unlock()
	joins, opens := ours && !rep.Lost, ours && rep.Lost && !walks
	switch {
	case !ours && !before, joins && walks:
		return // of another group, whose host may hold the same term, or of the one lost here
	case joins && rep.Via != 0 && rep.Via == local && from == uint32(rep.From) && u.inst.Carries(from):
		// Its host's artifacts flow on down to it from here, where this instance carries it at all.
		u.inst.Carry(from)
	}
	// Its sender lost the authority this instance follows, or joined it, refusing what came
	// ahead of the record, and may stand unheard since: it is told what that one says, and asks
	// again each pass. A relay may have missed that itself, so it asks on.
	if port := u.inst.Transport(); port != nil && ours && !walks && !fork && u.corrections.sayAgain(from) {
		port.Send(u.up(), uint8(network.MsgAuthorityReport), body)
	}
	switch {
	case rep.Lost && (rep.Host == local || u.livesOn(rep.Host)):
		return // its sender was cut off, closed or dismissed alone, which is no news here
	case opens && !u.heeds(from):
		return // neither noted nor passed on, so it acts once it comes on the way up
	case before:
		// Answered before the duplicate test: a survivor sends its notice again on
		// each link it opens, and a new one may be how it reaches a host.
		u.answer(from)
	}
	if !u.recordReport(rep) { // read already, so it opens no second walk
		if joins && from == uint32(rep.From) {
			rep.Back = false      // crossed in as it was first read
			u.takeBack(from, rep) // its link may have dropped and come back since
		}
		return
	}
	switch {
	case joins:
		if rep.Via != 0 && rep.Via != local {
			u.inst.CarriedOn(uint32(rep.From), uint32(rep.Via))
		}
		u.takeBack(from, rep)
	case opens:
		u.beginSuccession(rep.Host)
	}
	u.flood(network.MsgAuthorityReport, from, body)
	u.drive()
}

// takeBack gives a survivor whose membership report reached the host it joined once its
// departure had crossed, the floor's or its lost link's, or whose arrival went with the lost
// authority, its place back over the link it holds now, as a key's return would.
func (u *Authority) takeBack(from uint32, rep network.AuthorityReport) {
	on := rep.From // whose link, or its relay's, may have gone while the report was queued
	if rep.Via != 0 {
		on = link.PeerID(from)
	}
	if !u.isAuthority() || !u.linked(on) || !u.inst.CrossReturn(rep.From, rep.Back) {
		return
	}
	u.RestoreReachable(rep.From)
}

// answer re-sends the record this instance follows to a survivor still walking: the
// host answers every one, any other survivor one it carries, which then follows the
// host through it. The last list of the term it ends goes ahead, for the walk to read it by,
// and that of its own goes again behind it, one read ahead of it being refused.
func (u *Authority) answer(to uint32) {
	u.mu.Lock()
	rec, list, host := u.record, u.before.body, u.holder == u.local
	u.mu.Unlock()
	if rec.Term == 0 || to == 0 || !host && !u.inst.Carries(to) {
		return
	}
	body, err := network.EncodeHandoff(rec)
	if err != nil {
		return
	}
	if port := u.inst.Transport(); port != nil {
		if list != nil {
			port.Send(to, uint8(network.MsgPeerList), list)
		}
		port.Send(to, uint8(network.MsgAuthorityHandoff), body)
	}
	u.mu.Lock()
	delete(u.chainSent, to)
	u.mu.Unlock()
}

// onHandoff adopts, or refuses, one record. One whose predecessor is linked here and plays
// on (livesOn), or is this instance, is another group's, this one's host being alive;
// should that link go, this instance's notice is answered with it.
func (u *Authority) onHandoff(from uint32, body []byte) {
	rec, err := network.DecodeHandoff(body)
	if err != nil || rec.Predecessor == u.Local() || u.livesOn(rec.Predecessor) {
		return
	}
	// The successor's word or nobody's: a record another participant wrote in its
	// name would move the term to whoever forged it.
	if !rec.Verify(u.keyOf(rec.Authority)) {
		u.statRefused.Add(1)
		u.log.Warn("session", "msg", "handoff refused",
			"peer", from, "term", uint64(rec.Term), "authority", uint64(rec.Authority),
			"error", "the record is not signed by the participant it names")
		return
	}
	if err := u.adopt(rec, from); err != nil {
		u.statRefused.Add(1)
		u.log.Warn("session", "msg", "handoff refused",
			"peer", from, "term", uint64(rec.Term), "authority", uint64(rec.Authority),
			"error", err.Error())
		u.mu.Lock()
		said := u.refused == rec.Term
		u.refused = rec.Term
		u.mu.Unlock()
		if !said { // asked for again each pass while its host is linked
			u.inst.SetStatusMessage("Refused a conflicting authority handoff: "+err.Error(), parameter.StatusAlert)
		}
	}
}

// forward passes one succession frame on to the links this instance carries but the
// one it arrived on.
func (u *Authority) forward(kind link.MessageType, exclude uint32, body []byte) {
	port := u.inst.Transport()
	p, ok := port.(interface{ Peers() []uint32 })
	if !ok || !port.IsRunning() {
		return
	}
	for _, id := range p.Peers() {
		if id != exclude && u.inst.Carries(id) {
			port.Send(id, uint8(kind), body)
		}
	}
}

// peers is every direct neighbor, and linked reports one of them.
func (u *Authority) peers() []uint32 {
	if p, ok := u.inst.Transport().(interface{ Peers() []uint32 }); ok {
		return p.Peers()
	}
	return nil
}

func (u *Authority) linked(id link.PeerID) bool {
	return id != 0 && slices.Contains(u.peers(), uint32(id))
}

// up is the link this instance hears its authority on: that one's own, or a relay's alone.
func (u *Authority) up() uint32 {
	on, peers := uint32(u.Holder()), u.peers()
	if !slices.Contains(peers, on) {
		if i := slices.IndexFunc(peers, u.inst.WayUp); i >= 0 {
			on = peers[i]
		}
	}
	return on
}

// livesOn reports the authority this instance follows linked here and playing on, or holding
// the session: while a walk for it is open, only on its word since the last weighed (regain).
// One whose ticks stopped dials back too, and stands neither between a survivor and the next
// host nor, once that one is followed, between it and its group.
func (u *Authority) livesOn(id link.PeerID) bool {
	if !u.linked(id) {
		return false
	}
	u.mu.Lock()
	holds, walks, then := u.holder == id, u.walkOpenLocked(id), u.lostNews.heard
	u.mu.Unlock()
	return holds && (!walks || u.inst.Heard(uint32(id)) != then || u.holdsSince())
}

// flood forwards one succession frame to every direct neighbor but the link it
// arrived on. Deduplication is by what a frame says rather than by a hop count:
// a report says one thing once, and a handoff is adopted once.
func (u *Authority) flood(kind link.MessageType, exclude uint32, body []byte) {
	port := u.inst.Transport()
	if port == nil || !port.IsRunning() || port.PeerCount() == 0 {
		return
	}
	port.BroadcastExcept(exclude, uint8(kind), body)
}

// publish writes the operator surface. Six cells in one card: which generation is
// authoring and who, how many handoffs this session has run, how many artifacts
// the term gate turned away, whether this instance is a fork, and whether a
// handoff is in progress.
func (u *Authority) publish() {
	u.mu.Lock()
	term, holder, fork := u.term, u.holder, u.fork
	u.mu.Unlock()
	u.statTerm.Store(int64(term))
	u.statHolder.Store(int64(holder))
	u.statFork.Store(fork)
}

// Summary is `:session`'s authority line.
func (u *Authority) Summary() string {
	u.mu.Lock()
	term, holder, local, fork := u.term, u.holder, u.local, u.fork
	migrations := u.statMigrations.Load()
	u.mu.Unlock()
	if term == 0 {
		return ""
	}
	// The holder is named only when it is somebody else: the session line has
	// already printed this participant's own identity, and a handoff count of zero
	// is what every session that has never migrated reports.
	line := fmt.Sprintf("term %d, authoring", term)
	if local != holder {
		line = fmt.Sprintf("term %d, following peer %d", term, holder)
	}
	if migrations > 0 {
		line += fmt.Sprintf(", %d handoff(s)", migrations)
	}
	if fork {
		line += "; LOCAL FORK — this instance is no longer part of the session"
	}
	return line
}
