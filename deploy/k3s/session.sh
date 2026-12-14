#!/bin/sh
# Manual reference for the router's Job -> UID -> owned Service transaction.
set -eu

namespace=vif
fleet_label=app.kubernetes.io/part-of=vif-fleet
session_label=vif.lixenwraith.dev/session
standing_label=vif.lixenwraith.dev/watch-only
fleet_logs=${VIF_FLEET_LOGS:-/var/log/vif/fleet}
router=${VIF_SCRIPT_ROUTER_URL:-http://127.0.0.1:9080}
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

kube() {
	if [ -n "${KUBECTL:-}" ]; then
		"$KUBECTL" "$@"
	else
		sudo kubectl "$@"
	fi
}

usage() {
	echo "usage: $0 allocate [PLAYERS] [LOG_LEVEL] [SCENARIO] [BOTS]" >&2
	echo "                                          ask the router; prints the id. HOLD=true has the" >&2
	echo "                                          session wait its whole life for a first guest" >&2
	echo "       $0 announce TEXT [SESSION_ID]       say a line to everyone in every session, or in one" >&2
	echo "       $0 state SESSION_ID                 one line of what the fleet reports" >&2
	echo "       $0 delete SESSION_ID                remove one session and its log files" >&2
	echo "       $0 create SESSION_ID [IMAGE] [PLAYERS] [MAP_SIZE]" >&2
	echo "                                          SCENARIO=, LOG_LEVEL=, BOTS=, WATCH_ONLY= and" >&2
	echo "                                          SPECTATE_DOMAIN= override;" >&2
	echo "                                          WATCH_ONLY=true is a standing session, which a running" >&2
	echo "                                          router keeps only under the names it gives" >&2
	echo "       $0 list" >&2
	echo "       $0 status" >&2
	echo "       $0 blockers" >&2
	echo "       $0 drain [--force]" >&2
	exit 2
}

# The router's standing sessions are its own while it runs: it makes one again
# whenever it is gone and removes them all as it stops, so they neither block an
# update nor drain. With the router stopped they are any session's objects.
scope() {
	if systemctl is-active --quiet vif-router.service 2>/dev/null; then
		printf '%s,%s!=true\n' "$fleet_label" "$standing_label"
	else
		printf '%s\n' "$fleet_label"
	fi
}

# The sessions the running router keeps standing, none once it stopped.
standing_ids() {
	case $(scope) in
		*'!=true') kube -n "$namespace" get jobs -l "$fleet_label,$standing_label=true" \
			-o jsonpath='{range .items[*]}{.metadata.labels.vif\.lixenwraith\.dev/session}{"\n"}{end}' ;;
	esac
}

fleet_objects() {
	kube -n "$namespace" get jobs,pods,services -l "$(scope)" -o name
}

# One verdict per fleet object under the selector, because "these names exist"
# does not tell an operator whether anyone is playing. A finished Job keeps its
# object until the running router removes it, seconds after its pod ended, or else
# for ttlSecondsAfterFinished, which is why the public session list can be empty
# while an update still refuses.
fleet_report() {
	kube -n "$namespace" get jobs,pods,services -l "$1" -o json |
		jq -r --argjson now "$(date -u +%s)" '
			def since($t): (($now - ($t | fromdateiso8601)) | floor);
			.items[] |
			.metadata.name as $name |
			if .kind == "Job" then
				(.spec.ttlSecondsAfterFinished // 0) as $ttl |
				(.status.completionTime //
					([.status.conditions[]? |
						select((.type == "Complete" or .type == "Failed") and
							((.status | ascii_downcase) == "true")) |
						.lastTransitionTime] | first)) as $ended |
				if .metadata.deletionTimestamp then
					"job/\($name): deleting for \(since(.metadata.deletionTimestamp))s, waiting on its pod"
				elif $ended then
					"job/\($name): finished \(since($ended))s ago, nobody is playing; " +
					(($ttl - since($ended)) as $left |
						if $left > 0 then "its TTL removes it in \($left)s"
						else "its TTL expired and the controller is behind" end)
				elif .metadata.labels["vif.lixenwraith.dev/watch-only"] == "true" then
					"job/\($name): standing, which the router keeps while it runs and removes as it stops"
				else
					"job/\($name): active with \(.status.active // 0) pod(s), a match may be in play"
				end
			elif .kind == "Pod" then
				"pod/\($name): \(.status.phase // "Unknown")" +
				(if .metadata.deletionTimestamp
					then ", terminating for \(since(.metadata.deletionTimestamp))s"
					else ", held by its Job" end)
			else
				"service/\($name): ClusterIP \(.spec.clusterIP // "none")"
			end'
}

session_name() {
	case "$1" in
		'' | *[!a-z0-9-]*) echo "$0: invalid SESSION_ID: $1" >&2; exit 2 ;;
	esac
	printf 'vif-session-%s\n' "$1"
}

# How many lines a listing holds.
lines() {
	printf '%s' "$1" | grep -c . || :
}

split_manifest() {
	manifest=$1
	job=$2
	service=$3
	awk -v job="$job" -v service="$service" '
		/^---$/ { document++; next }
		document == 0 { print > job; next }
		document == 1 { print > service }
	' "$manifest"
}

command=${1:-}
case "$command" in
	list)
		[ "$#" -eq 1 ] || usage
		kube -n "$namespace" get jobs,pods,services -l "$fleet_label" -o wide
		;;
	status)
		[ "$#" -eq 1 ] || usage
		echo '# fleet objects'
		report=$(fleet_report "$fleet_label")
		printf '%s\n' "${report:-the fleet is empty}"
		echo '# fleet log files'
		if [ -d "$fleet_logs" ]; then
			sudo find "$fleet_logs" -mindepth 1 -maxdepth 1 -print
		fi
		echo '# units'
		systemctl is-active var-log-vif-fleet.mount k3s.service \
			vif-router.service logwisp.service \
			vif-fleet-log-cleanup.timer || true
		;;
	blockers)
		# The assertion update.sh and the image and router helpers make before they
		# replace anything.
		[ "$#" -eq 1 ] || usage
		report=$(fleet_report "$(scope)")
		if [ -z "$report" ]; then
			echo 'the fleet is empty'
			exit 0
		fi
		printf '%s\n' "$report" >&2
		echo "$0: the fleet is not empty" >&2
		echo "$0: \`$0 drain\` deletes these objects and the retained session log files" >&2
		echo "$0: \`$0 drain --force\` also abandons a pod that will not terminate" >&2
		exit 1
		;;
	drain)
		# update.sh and the image and router helpers refuse a non-empty fleet.
		# This is destructive: snapshot any log evidence before running it.
		force=false
		case $# in
			1) ;;
			2) [ "$2" = --force ] || usage; force=true ;;
			*) usage ;;
		esac
		# In the foreground, as delete does: each Job stays until its pod has drained, so
		# the router lists its session as draining while its players read that it closes.
		for object in $(kube -n "$namespace" get jobs,services -l "$(scope)" -o name); do
			kube -n "$namespace" delete "$object" \
				--cascade=foreground --wait=false --ignore-not-found
		done
		remaining=$(fleet_objects)
		attempt=0
		while [ -n "$remaining" ] && [ "$attempt" -lt 60 ]; do
			sleep 1
			attempt=$((attempt + 1))
			remaining=$(fleet_objects)
		done
		if [ -n "$remaining" ] && [ "$force" = true ]; then
			# The owning Jobs are already deleted, so nothing replaces what this
			# abandons; the container may outlive the object until the kubelet
			# reaps it, and the fleet counts it until then.
			echo 'the graceful cascade did not finish; abandoning the surviving pods'
			for object in $(kube -n "$namespace" get pods -l "$(scope)" -o name); do
				kube -n "$namespace" delete "$object" \
					--force --grace-period=0 --ignore-not-found
			done
			remaining=$(fleet_objects)
			attempt=0
			while [ -n "$remaining" ] && [ "$attempt" -lt 30 ]; do
				sleep 1
				attempt=$((attempt + 1))
				remaining=$(fleet_objects)
			done
		fi
		if [ -n "$remaining" ]; then
			echo "$0: the fleet did not drain:" >&2
			fleet_report "$(scope)" >&2
			if [ "$force" = false ]; then
				echo "$0: rerun as \`$0 drain --force\` to abandon the surviving pods" >&2
			fi
			exit 1
		fi
		# A standing session the router keeps keeps its log.
		kept=$(standing_ids)
		if [ -d "$fleet_logs" ]; then
			set --
			for id in $kept; do
				set -- "$@" ! -name "$id.jsonl" ! -name "${id}_*.jsonl"
			done
			sudo find "$fleet_logs" -mindepth 1 -maxdepth 1 -name '*.jsonl' "$@" -delete
			leftover=$(sudo find "$fleet_logs" -mindepth 1 -maxdepth 1 "$@" -print)
			if [ -n "$leftover" ]; then
				echo "$0: unexpected entries under $fleet_logs:" >&2
				printf '%s\n' "$leftover" >&2
				exit 1
			fi
		fi
		echo "fleet drained: no objects, no log files${kept:+, bar the standing sessions the router keeps}"
		;;
	allocate)
		# Through the router rather than through `create`, because that is the
		# path a player takes and the only one that answers with a join target.
		[ "$#" -le 5 ] || usage
		request=$(jq -nc --arg players "${2:-}" --arg level "${3:-}" \
			--arg scenario "${4:-}" --arg bots "${5:-}" '
			(if $players == "" then {} else {players: ($players | tonumber)} end) +
			(if $level == "" then {} else {log_level: $level} end) +
			(if $scenario == "" then {} else {scenario: $scenario} end) +
			(if $bots == "" then {} else {bots: ($bots | tonumber)} end)')
		# An operator's create, which only the node may post, takes hold: the session
		# then holds one of the fleet's places with nobody in it.
		path=/vif/api/sessions
		if [ "${HOLD:-}" = true ]; then
			path=/admin/sessions
			request=$(printf '%s' "$request" | jq -c '. + {hold: true}')
		fi
		answer=$(curl -fsS -X POST -H 'Content-Type: application/json' \
			-d "$request" "$router$path") || {
			echo "$0: the router refused $request" >&2
			exit 1
		}
		# The identity on stdout so a caller can capture it, everything a person
		# needs to type on stderr beside it.
		printf '%s' "$answer" |
			jq -er '"session=\(.id) join=\(.join_target)" +
				(if .ws_url then " ws=\(.ws_url)" else "" end)' >&2
		printf '%s' "$answer" | jq -er '.id | strings | select(length > 0)'
		;;
	announce)
		# Through the router, which signs the line for each session's pod; every
		# player and spectator of it reads it on the status line.
		[ "$#" -ge 2 ] && [ "$#" -le 3 ] || usage
		request=$(jq -nc --arg text "$2" --arg session "${3:-}" \
			'{text: $text} + (if $session == "" then {} else {session: $session} end)')
		answer=$(curl -fsS -X POST -H 'Content-Type: application/json' \
			-d "$request" "$router/admin/announce") || {
			echo "$0: the router did not announce $request" >&2
			exit 1
		}
		printf '%s' "$answer" | jq -r '"heard by \(.heard) session(s)" +
			(if .failed then "; not by " + (.failed | to_entries |
				map("\(.key): \(.value)") | join(", ")) else "" end)'
		;;
	state)
		[ "$#" -eq 2 ] || usage
		reported=$(curl -fsS "$router/vif/api/sessions" |
			jq -r --arg id "$2" '.sessions[] | select(.id == $id) |
				"phase=\(.state.phase) guests=\(.state.guests)/\(.state.capacity)" +
				" bots=\(.state.bots // 0)" +
				" clock=\(.state.clock // "none") ready=\(.state.ready)" +
				" tick=\(.state.tick) expires=\(.state.expires_in // "none")" +
				" join=\(.join_target)" +
				(if .ws_url then " ws_url=\(.ws_url)" else "" end)')
		if [ -z "$reported" ]; then
			printf '%s: not in the fleet\n' "$2"
			exit 1
		fi
		printf '%s: %s\n' "$2" "$reported"
		;;
	delete)
		# In the foreground: the Job stays, being deleted, until its pod has drained
		# and gone, so the router lists the session as draining while its players
		# read that it closes. A retained log file counts against the tmpfs: read
		# the session's JSONL before running this.
		[ "$#" -eq 2 ] || usage
		id=$2
		name=$(session_name "$id")
		if standing_ids | grep -qx "$id"; then
			echo "$0: $id is a standing session, which the router makes again under its name;" \
				"restarting the router makes every standing session anew" >&2
			exit 1
		fi
		remaining=$(kube -n "$namespace" get jobs,pods,services \
			-l "$session_label=$id" -o name)
		found=$(lines "$remaining")
		kube -n "$namespace" delete job "$name" \
			--cascade=foreground --wait=false --ignore-not-found
		kube -n "$namespace" delete service "$name" --ignore-not-found
		attempt=0
		while [ -n "$remaining" ] && [ "$attempt" -lt 60 ]; do
			sleep 1
			attempt=$((attempt + 1))
			remaining=$(kube -n "$namespace" get jobs,pods,services \
				-l "$session_label=$id" -o name)
		done
		if [ -n "$remaining" ]; then
			echo "$0: session $id did not go within 60s:" >&2
			printf '%s\n' "$remaining" >&2
			exit 1
		fi
		logs=
		if [ -d "$fleet_logs" ]; then
			logs=$(sudo find "$fleet_logs" -maxdepth 1 -type f \
				\( -name "$id.jsonl" -o -name "${id}_*.jsonl" \) -print -delete)
		fi
		# A routed game has a row in the router's list and no object here.
		if [ "$found" -eq 0 ] && [ -z "$logs" ]; then
			echo "$0: no session $id: the fleet held no object and no log file of it;" \
				"a routed game is the router's to drop (deploy/game.sh drop)" >&2
			exit 1
		fi
		printf 'session %s removed: %s object(s) and %s log file(s)\n' "$id" "$found" "$(lines "$logs")"
		;;
	create)
		[ "$#" -ge 2 ] && [ "$#" -le 5 ] || usage
		id=$2
		name=$(session_name "$id")
		existing=$(kube -n "$namespace" get job,service "$name" \
			--ignore-not-found -o name)
		if [ -n "$existing" ]; then
			printf '%s: %s already exists; run `%s delete %s` first\n' \
				"$0" "$existing" "$0" "$id" >&2
			exit 1
		fi
		image=${3:-${IMAGE:-vif:dev}}
		players=${4:-${PLAYERS:-4}}
		map_size=${5:-${MAP_SIZE:-120x40}}

		work=$(mktemp -d)
		created_job=false
		cleanup() {
			status=$?
			trap - EXIT HUP INT TERM
			if [ "$status" -ne 0 ] && [ "$created_job" = true ]; then
				kube -n "$namespace" delete job "$name" \
					--cascade=background --wait=false --ignore-not-found >/dev/null 2>&1 || true
			fi
			rm -rf "$work"
			exit "$status"
		}
		trap cleanup EXIT HUP INT TERM

		"$script_dir/render-session.sh" "$id" "$image" "$players" "$map_size" \
			>"$work/session.yaml"
		split_manifest "$work/session.yaml" "$work/job.yaml" "$work/service.yaml"
		kube create --dry-run=server -f "$work/job.yaml" >/dev/null
		kube create -f "$work/job.yaml"
		created_job=true
		uid=$(kube -n "$namespace" get job "$name" -o jsonpath='{.metadata.uid}')

		JOB_UID=$uid "$script_dir/render-session.sh" \
			"$id" "$image" "$players" "$map_size" >"$work/session-owned.yaml"
		split_manifest "$work/session-owned.yaml" "$work/job-owned.yaml" "$work/service-owned.yaml"
		kube create --dry-run=server -f "$work/service-owned.yaml" >/dev/null
		kube create -f "$work/service-owned.yaml"
		created_job=false
		printf 'session=%s image=%s job_uid=%s\n' "$id" "$image" "$uid"
		;;
	*)
		usage
		;;
esac
