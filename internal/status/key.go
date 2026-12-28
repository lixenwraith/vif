package status

import (
	"strconv"
	"strings"
)

// GroupMisc receives metrics registered without a "group.name" key
const GroupMisc = "misc"

// splitKey also returns the roster slot that controls group visibility.
func splitKey(key string) (group, name, playerSlot string) {
	domain, name, ok := strings.Cut(key, ".")
	if !ok {
		return GroupMisc, key, ""
	}

	// Player cards are slot-scoped, with the weapon inventory and the slot's roster
	// entry (its cursor and who drives it) split out so every active-slot card stays
	// within the UI cardinality bound.
	if domain == "player" {
		if slot, metric, ok := splitPlayerMetric(name); ok {
			if weapon, ok := strings.CutPrefix(metric, "weapon."); ok {
				return "player." + slot + ".weapon", weapon, slot
			}
			switch metric {
			case "entity", "control", "peer", "holder", "wraith":
				return "player." + slot + ".roster", metric, slot
			}
			return "player." + slot, metric, slot
		}
	}

	// Allocation-shaped telemetry is easier to scan and tune as one card per
	// owner, instead of being interleaved with behavioral counters.
	if metric, ok := strings.CutPrefix(name, "buf_"); ok {
		return domain + ".buffers", metric, ""
	}

	switch domain {
	case "combat":
		for _, partition := range combatMetricPartitions {
			if metric, ok := strings.CutPrefix(name, partition.prefix); ok {
				return partition.group, metric, ""
			}
		}
		if metric, ok := strings.CutPrefix(name, "chain_"); ok {
			return "combat.chain", metric, ""
		}
		if metric, ok := strings.CutPrefix(name, "effect_"); ok {
			return "combat.effects", metric, ""
		}
		if strings.HasPrefix(name, "refused_") || strings.HasPrefix(name, "ticks_") {
			return "combat.status", name, ""
		}
		if metric, ok := strings.CutSuffix(name, "_rejects"); ok {
			return "combat.rejects", metric, ""
		}
		if name == "unprofiled" {
			return "combat.rejects", name, ""
		}

	case "boost":
		if metric, ok := strings.CutSuffix(name, "_struck"); ok {
			return "boost.struck", metric, ""
		}

	case "weapon":
		if metric, ok := strings.CutSuffix(name, "_fired"); ok {
			return "weapon.fired", metric, ""
		}
		if metric, ok := strings.CutSuffix(name, "_rejects"); ok {
			return "weapon.rejects", metric, ""
		}

	case "death":
		if metric, ok := strings.CutPrefix(name, "batch_"); ok {
			return "death.batch", metric, ""
		}
		if metric, ok := strings.CutSuffix(name, "_rejects"); ok {
			return "death.rejects", metric, ""
		}
		if strings.HasPrefix(name, "missing_") {
			return "death.rejects", name, ""
		}

	case "event":
		if metric, ok := strings.CutPrefix(name, "settle_"); ok {
			return "event.settle", metric, ""
		}
		// A tally a type is a line that grows with every type seen, and moves each
		// period: apart, it leaves the event group a session logs at INFO a few counts.
		if metric, ok := strings.CutSuffix(name, "_by_type"); ok {
			return "event.by_type", metric, ""
		}

	case "prof":
		if metric, ok := strings.CutPrefix(name, "top."); ok {
			return "prof.top", metric, ""
		}

	case "eye":
		if metric, ok := strings.CutPrefix(name, "ga."); ok {
			return "eye.ga", metric, ""
		}
		if strings.HasPrefix(name, "protected_") {
			return "eye.protection", name, ""
		}

	case "fsm":
		if region, metric, ok := strings.Cut(name, "."); ok {
			return "fsm." + region, metric, ""
		}

	case "network":
		switch {
		case name == "state", name == "peers", name == "connected", name == "map_latched":
			return "network.session", name, ""
		// Who is authoring and under which generation, plus the facts that only
		// mean anything beside it: how many handoffs this session has run, whether
		// this instance is a local fork of it rather than part of it, and whom its
		// authority evicted or shed.
		case name == "term", name == "authority", name == "migrations",
			name == "fork", name == "host_lost", name == "relay_lost", name == "migrating",
			name == "term_refused", name == "term_stale", name == "handoff_bytes",
			name == "evicted", name == "shed":
			return "network.authority", name, ""
		case strings.HasPrefix(name, "barrier_"):
			return "network.barrier", strings.TrimPrefix(name, "barrier_"), ""
		case strings.HasPrefix(name, "artifacts_"):
			return "network.barrier", name, ""
		case strings.HasPrefix(name, "relay_"), strings.HasPrefix(name, "transport_"),
			strings.HasPrefix(name, "link_"):
			return "network.link", name, ""
		case strings.HasPrefix(name, "sent_"), strings.HasPrefix(name, "wire_"):
			return "network.wire", name, ""
		// A feed is no link: what this run serves its audience, or follows as a viewer
		case strings.HasPrefix(name, "feed_"):
			return "network.feed", strings.TrimPrefix(name, "feed_"), ""
		case strings.HasPrefix(name, "pace_"), strings.HasPrefix(name, "commit_"):
			return "network.pace", name, ""
		}

	case "snapshot":
		// A card a question: correction, how far the prediction was from the authority and
		// how much arrived; cadence, the link's operating point; index, what proving
		// equality cost and how often it held; repair, what a selective correction asked,
		// carried and refused; relay, the repairs served a neighbor from retention; replay,
		// what this participant's own actions cost to keep across one; the rest, a capture's cost.
		if metric, ok := strings.CutPrefix(name, "cadence_"); ok {
			return "snapshot.cadence", metric, ""
		}
		if name == "cadence" {
			return "snapshot.cadence", "ticks", ""
		}
		if group, ok := snapshotSelectiveGroup(name); ok {
			return group, name, ""
		}
		if strings.HasPrefix(name, "correction") {
			return "snapshot.correction", name, ""
		}

	case "quasar", "snake", "storm", "swarm":
		if strings.HasPrefix(name, "protected_") {
			return domain + ".protection", name, ""
		}

	// A behavior program's counters are a card of their own and its states another,
	// its kill tally among the counters, so however many programs a scenario
	// declares, none crowds the system's card, the kills card or another's
	case "behavior":
		if program, metric, ok := strings.Cut(name, "."); ok {
			if state, ok := strings.CutPrefix(metric, "state."); ok {
				return "behavior." + program + ".state", state, ""
			}
			return "behavior." + program, metric, ""
		}

	case "kills":
		if !builtinKills[name] {
			return "behavior." + name, "kills", ""
		}
	}

	return domain, name, ""
}

// builtinKills are the kill tallies every scenario keeps: each code species'
// (component.SpeciesNames) and the two sums. Any other names a behavior program,
// which a program may not be named after any of these.
var builtinKills = map[string]bool{
	"devourer": true, "drain": true, "eye": true, "kraken": true, "pylon": true, "quasar": true,
	"snake": true, "storm": true, "swarm": true, "tower": true, "total": true, "uncredited": true,
}

// snapshotSelectiveGroup sorts the selective-correction counters into the index,
// repair, relay and replay cards. It is a table rather than CutPrefix chains because
// the keys share no stem: "hash_us" and "selective_bytes" belong with the manifests,
// and "corrections_hash_only" is claimed here before the "correction" prefix takes it.
func snapshotSelectiveGroup(name string) (string, bool) {
	switch name {
	case "corrections_hash_only", "hash_us", "selective_bytes",
		"sections_compared", "pages_compared":
		return "snapshot.index", true
	case "request_bytes", "keyframe_fallbacks", "proof_failures", "baseline_refusals", "repair_sections":
		return "snapshot.repair", true
	}
	switch {
	case strings.HasPrefix(name, "relay_"):
		return "snapshot.relay", true
	case strings.HasPrefix(name, "manifest"):
		return "snapshot.index", true
	case strings.HasPrefix(name, "shard"), strings.HasPrefix(name, "pages_repaired"),
		strings.HasPrefix(name, "entities_repaired"), strings.HasPrefix(name, "cells_repaired"):
		return "snapshot.repair", true
	case strings.HasPrefix(name, "replay"):
		return "snapshot.replay", true
	}
	return "", false
}

// splitPlayerMetric recognizes player.<slot>.<metric> without depending on
// the configured roster bound.
func splitPlayerMetric(name string) (slot, metric string, ok bool) {
	slot, metric, ok = strings.Cut(name, ".")
	if !ok || metric == "" {
		return "", "", false
	}
	n, err := strconv.Atoi(slot)
	if err != nil || n < 0 {
		return "", "", false
	}
	return slot, metric, true
}

var combatMetricPartitions = [...]struct {
	prefix string
	group  string
}{
	{"absorbed_attacker_", "combat.absorbed.attacker"},
	{"absorbed_defender_", "combat.absorbed.defender"},
	{"damage_attacker_", "combat.damage.attacker"},
	{"damage_defender_", "combat.damage.defender"},
	{"damage_family_", "combat.damage.family"},
	{"live_", "combat.live"},
}

// activityGatedGroups names group prefixes whose cards are noise until something
// happens: wide per-type partitions that stay zero in most sessions, and the
// profiler's groups, which read zero while it is off. Declare a prefix here
// rather than teaching a consumer to special-case a group.
var activityGatedGroups = [...]string{
	"combat.absorbed.",
	"combat.damage.",
	"prof",
	"proc",
}

// groupGate returns the visibility rule a group selects. A non-empty slot marks a
// roster-scoped group, which gates on its slot's entity cell.
func groupGate(group, slot string) GroupGate {
	if slot != "" {
		return GateSentinel
	}
	for _, prefix := range activityGatedGroups {
		if strings.HasPrefix(group, prefix) {
			return GateActivity
		}
	}
	return GateAlways
}

// infoGroups are the groups a periodic snapshot writes at INFO: a session's tick
// health, its event drops, its traffic, its links and its feed. Every other group is DEBUG's.
var infoGroups = [...]string{"engine", "event", "network", "network.link", "network.feed", "snapshot.cadence"}

// PlayerKey builds a per-slot metric key: PlayerKey(2, "energy.current") = "player.2.energy.current"
// Called at construction only; the resulting cell pointer is cached by the caller.
func PlayerKey(slot int, suffix string) string {
	return "player." + strconv.Itoa(slot) + "." + suffix
}
