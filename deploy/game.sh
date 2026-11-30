#!/bin/sh
# The games the site carries, from the node: a fleet session's, a pod the router
# made, and a routed game's, a player's own host behind a door of the router's.
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
router=${VIF_ROUTER_URL:-http://127.0.0.1:9080}
session=$script_dir/k3s/session.sh
nl='
'

die() { echo "$0: $*" >&2; exit 1; }

usage() {
	echo "usage: $0 list                 every game the router lists: id, kind (fleet or routed)," >&2
	echo "                               scenario, phase, players of its places, what it has left" >&2
	echo "       $0 drop ID [TEXT]       close one for good: a routed game's host is told TEXT, the" >&2
	echo "                               router's own line when none is given, and its door closed;" >&2
	echo "                               a fleet session is deleted, its pod saying its own line" >&2
	echo "       $0 announce TEXT [ID]   say a line to everyone in every game, or in one" >&2
	exit 2
}

listing() { curl -fsS "$router/vif/api/sessions" || die "nothing answers at $router"; }

case ${1:-} in
	list)
		[ "$#" -eq 1 ] || usage
		games=$(listing)
		printf '%s' "$games" | jq -r '.sessions[] | [.id, (.kind // "fleet"), (.scenario // "-"),
			(.state.phase // "-"), "\(.state.guests)/\(.state.capacity)", (.state.expires_in // "-")] | @tsv' |
			awk -F '\t' -v row='%-16s  %-6s  %-16s  %-9s  %-7s  %s\n' '
				BEGIN { printf row, "ID", "KIND", "SCENARIO", "PHASE", "PLAYERS", "EXPIRES" }
				{ printf row, $1, $2, $3, $4, $5, $6 }'
		;;
	drop)
		[ "$#" -ge 2 ] && [ "$#" -le 3 ] || usage
		id=$2
		games=$(listing)
		kind=$(printf '%s' "$games" | jq -r --arg id "$id" \
			'.sessions[] | select(.id == $id) | .kind // "fleet"')
		if [ "$kind" != fleet ]; then
			# Asked of the router whatever the list says: a private game is on no list.
			request=$(jq -nc --arg id "$id" '{session: $id}')
			[ "$#" -eq 2 ] || request=$(jq -nc --arg id "$id" --arg text "$3" '{session: $id, text: $text}')
			# The status follows the body, on a line of its own.
			answer=$(curl -sS -w '\n%{http_code}' -X POST -H 'Content-Type: application/json' \
				-d "$request" "$router/admin/drop") || die "nothing answers at $router"
			code=${answer##*"$nl"}
			refusal=$(printf '%s' "${answer%"$nl"*}" | jq -r '.error.code // empty' 2>/dev/null) || refusal=
			case $code:$refusal in
				200:*) echo "game $id dropped"; exit 0 ;;
				404:unknown_session) echo "no game $id" >&2; exit 1 ;;
				404:*) die "$router has no /admin/drop for this request: an older router, or not asked from the node" ;;
				409:fleet_session) ;;
				*) die "the router refused $request ($code $refusal)" ;;
			esac
		fi
		[ "$#" -eq 2 ] || echo "$0: a fleet session's pod says its own closing line, not TEXT" >&2
		"$session" delete "$id"
		;;
	announce)
		[ "$#" -ge 2 ] && [ "$#" -le 3 ] || usage
		shift
		"$session" announce "$@"
		;;
	*)
		usage
		;;
esac
