#!/bin/sh
# Fills the fleet and loads it from the node, for what one address cannot do from
# outside: hold every place at once, and seat bots in many games to watch.
#   fill [SCENARIO]                 held sessions until the router answers fleet_full;
#                                   each waits its whole life for a first guest
#   stress [GAMES [SCENARIO [BOTS]]] GAMES sessions (10) of SCENARIO (td), each joined
#                                   by a headless run of BOTS bots (1), read every 15 s
#   clear                           remove the sessions either made
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/../.." && pwd)
router=${VIF_SCRIPT_ROUTER_URL:-http://127.0.0.1:9080}
door=${VIF_SCRIPT_ROUTER_DOOR:-127.0.0.1:7777}
# The ids it made, which clear deletes: in a directory of this user's alone.
made=${VIF_FLEET_TEST_STATE:-${XDG_RUNTIME_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/vif}/vif-fleet-test.ids}
mkdir -p -m 0700 "$(dirname -- "$made")"
namespace=vif
session_label=vif.lixenwraith.dev/session

die() { echo "$0: $*" >&2; exit 1; }
kube() { sudo kubectl "$@"; }
usage() { sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }

# create BODY: asks the router for an operator's session, which only the node may;
# prints its id, or returns 1 with the router's code left in $work/refused.
create() {
	code=$(curl -sS -o "$work/answer" -w '%{http_code}' -X POST \
		-H 'Content-Type: application/json' -d "$1" "$router/admin/sessions") ||
		die "nothing answers at $router"
	case $code in
		201) jq -er .id "$work/answer" | tee -a "$made" ;;
		404) die "$router has no /admin/sessions: the router is older than this script" ;;
		*) jq -r '.error.code // "unknown"' "$work/answer" >"$work/refused" 2>/dev/null || echo unknown >"$work/refused"
			echo "refused ($code $(cat "$work/refused")): $(jq -r '.error.message // empty' "$work/answer" 2>/dev/null)" >&2
			return 1 ;;
	esac
}
refused() { cat "$work/refused" 2>/dev/null || echo nothing; }

listed() { curl -fsS "$router/vif/api/sessions"; }

clear_made() {
	[ -s "$made" ] || { echo "nothing to clear"; return 0; }
	sort -u "$made" | while read -r id; do
		"$script_dir/session.sh" delete "$id" || :
	done
	rm -f "$made"
}

work=$(mktemp -d "${TMPDIR:-/tmp}/vif-fleet-test.XXXXXX")
pids=
remove=false
finish() {
	status=$?
	trap - EXIT HUP INT TERM
	# shellcheck disable=SC2086 # one pid a word
	[ -z "$pids" ] || kill $pids 2>/dev/null || :
	[ "$remove" = false ] || clear_made
	rm -rf -- "$work"
	exit "$status"
}
trap finish EXIT HUP INT TERM

command=${1:-}
case $command in
	fill)
		[ "$#" -le 2 ] || usage
		scenario=${2:-}
		body=$(jq -nc --arg scenario "$scenario" \
			'{hold: true} + (if $scenario == "" then {} else {scenario: $scenario} end)')
		n=0
		while id=$(create "$body"); do
			n=$((n + 1))
			echo "held $id"
		done
		[ "$(refused)" = fleet_full ] || die "stopped at $n sessions on $(refused), not on a full fleet"
		listed | jq -r '"\(.limits.sessions_max - .limits.sessions_room) of \(.limits.sessions_max) sessions in use"'
		echo "the fleet is full: $n held sessions wait for a first guest until their lifetime ends."
		echo "Launch in the lobby now reads: Every game server is in use. Trying again in Ns (attempt K of 5)."
		echo "$0 clear removes them."
		;;
	clear)
		[ "$#" -eq 1 ] || usage
		clear_made
		;;
	stress)
		[ "$#" -le 4 ] || usage
		games=${2:-10} scenario=${3:-td} bots=${4:-1}
		case $games$bots in *[!0-9]*) usage ;; esac
		[ "$bots" -ge 1 ] || usage
		command -v python3 >/dev/null || die "python3 is needed for the front door's PROXY header"
		# Asked for now: a password prompt inside the readings would stall one of them
		sudo -v || die "sudo is needed to read the pods"
		# A bot is a world of its own in the joining run, so a large map costs each one
		# what the session's pod costs: read here before anything is started.
		awk -v n="$((games * bots))" '/^MemAvailable:/ {
			printf "%d bot world(s) to run on this node beside the pods; %d MiB available\n", n, $2 / 1024 }' /proc/meminfo
		vif=$work/vif
		echo "building the headless client..."
		go -C "$repo_root" build -tags vif_headless -o "$vif" ./cmd/vif || die "the client did not build"

		# Behind the edge the front door takes a dial only after its PROXY header: this
		# shim writes one giving each game's joiner an address of its own (192.0.2.0/24,
		# for examples), so no two share a join budget. The switch is the router's own.
		sudo cat /etc/vif-router/router.env >"$work/router.env"
		proxy=$(env -i /bin/sh -c 'set -a; . "$1"; exec /usr/local/bin/vif-router settings' _ "$work/router.env" |
			sed -n 's/^VIF_ROUTER_ROUTE_PROXY_PROTOCOL=//p')
		[ -n "$proxy" ] || die "vif-router settings did not read the router's settings"
		cat >"$work/shim.py" <<'EOF'
import asyncio, sys

async def pipe(reader, writer):
    try:
        while data := await reader.read(65536):
            writer.write(data)
            await writer.drain()
    except (ConnectionError, asyncio.CancelledError):
        pass
    finally:
        writer.close()

def serve(host, port, source, proxy):
    async def handle(reader, writer):
        try:
            up_reader, up_writer = await asyncio.open_connection(host, port)
        except OSError:
            writer.close()
            return
        if proxy:
            up_writer.write(f"PROXY TCP4 {source} 127.0.0.1 40000 {port}\r\n".encode())
        await asyncio.gather(pipe(reader, up_writer), pipe(up_reader, writer))
    return handle

async def main():
    host, port, base, count = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4])
    proxy = sys.argv[5] == "true"
    servers = [await asyncio.start_server(serve(host, port, f"192.0.2.{i + 1}", proxy), "127.0.0.1", base + i)
               for i in range(count)]
    print("ready", flush=True)
    await asyncio.gather(*(s.serve_forever() for s in servers))

asyncio.run(main())
EOF
		base=${VIF_FLEET_TEST_PORT:-17100}
		python3 "$work/shim.py" "${door%:*}" "${door##*:}" "$base" "$games" "$proxy" >"$work/shim.out" 2>&1 &
		pids="$pids $!"
		tries=0
		until grep -q ready "$work/shim.out" 2>/dev/null; do
			tries=$((tries + 1))
			[ "$tries" -lt 10 ] || die "the PROXY shim did not start: $(cat "$work/shim.out")"
			sleep 1
		done
		remove=true

		body=$(jq -nc --arg scenario "$scenario" --argjson players "$bots" '{scenario: $scenario, players: $players}')
		n=0
		ids=
		while [ "$n" -lt "$games" ]; do
			id=$(create "$body") || break
			ids="$ids $id"
			XDG_STATE_HOME=$work/state$n XDG_CONFIG_HOME=$work/config$n XDG_CACHE_HOME=$work/cache$n \
				"$vif" -headless -bot "$bots" -join "vif://127.0.0.1:$((base + n))/$id" \
				-log-stdout -lv info >"$work/join$n.log" 2>&1 &
			pids="$pids $!"
			echo "game $((n + 1)): $id, joined by $bots bot(s)"
			n=$((n + 1))
		done
		[ "$n" -gt 0 ] || die "the router made no session: $(refused)"
		[ "$n" -eq "$games" ] || echo "the router made $n of $games sessions: $(refused)"

		echo "watch them in the lobby; Ctrl-C ends the run and removes its sessions."
		echo "every 15 s: phase, players, ticks a second since the reading before, and the pod's dropped"
		echo "ticks and digest mismatches; the first reading has none before it to count from"
		last=$(date +%s)
		for id in $ids; do eval "tick_$id="; done
		while sleep 15; do
			now=$(date +%s)
			list=$(listed)
			live=0
			printf '%s\n' "--- $(date +%T)"
			for id in $ids; do
				state=$(printf '%s' "$list" | jq -r --arg id "$id" \
					'.sessions[] | select(.id == $id) | "\(.state.phase) \(.state.guests)/\(.state.capacity) \(.state.tick)"')
				[ -n "$state" ] || { echo "$id gone"; continue; }
				live=$((live + 1))
				tick=${state##* }
				eval "before=\$tick_$id; tick_$id=$tick"
				ip=$(kube -n "$namespace" get pods -l "$session_label=$id" \
					-o jsonpath='{.items[0].status.podIP}' 2>/dev/null || :)
				metrics=$(curl -fsS -m 2 "http://$ip:7778/metrics" 2>/dev/null || :)
				dropped=$(printf '%s\n' "$metrics" | sed -n 's/^vif_engine_ticks_dropped //p')
				mismatch=$(printf '%s\n' "$metrics" | sed -n 's/^vif_network_digest_mismatches //p')
				rate=-
				[ -z "$before" ] || [ "$now" -le "$last" ] || rate=$(((tick - before) / (now - last)))
				echo "$id ${state% *} $rate ticks/s dropped=${dropped:-0} mismatches=${mismatch:-0}"
			done
			last=$now
			kube -n "$namespace" top pods 2>/dev/null | sed 's/^/  /' || :
			[ "$live" -gt 0 ] || { echo "every session has ended"; break; }
		done
		;;
	*)
		usage
		;;
esac
