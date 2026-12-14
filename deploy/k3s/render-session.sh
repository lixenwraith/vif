#!/bin/sh
# Render one session manifest from the template, as the router builds it, so a
# person can create the same objects by hand and tell a router fault from a
# workload one. Without JOB_UID the Service has no owner reference, as the Job does
# not exist yet; deploy/k3s/session.sh performs the two-stage create and cleanup.
set -eu

usage() {
	echo "usage: $0 SESSION_ID [IMAGE] [PLAYERS] [MAP_SIZE]" >&2
	echo "       SCENARIO, LOG_LEVEL, BOTS, WATCH_ONLY, SPECTATE_DOMAIN, FIRST_JOIN, EMPTY_GRACE, ADMIT" >&2
	echo "       and JOB_UID" >&2
	echo "       override the defaults from the environment" >&2
	exit 2
}

[ $# -ge 1 ] && [ $# -le 4 ] || usage

SESSION_ID=$1
IMAGE=${2:-vif:dev}
PLAYERS=${3:-4}
MAP_SIZE=${4:-120x40}
FIRST_JOIN=${FIRST_JOIN:-2m0s}
EMPTY_GRACE=${EMPTY_GRACE:-2m0s}
SCENARIO=${SCENARIO:-fighter}
LOG_LEVEL=${LOG_LEVEL:-info}
BOTS=${BOTS:-0}
WATCH_ONLY=${WATCH_ONLY:-false}
SPECTATE_DOMAIN=${SPECTATE_DOMAIN:-shared}
ADMIT=${ADMIT:-open}
JOB_UID=${JOB_UID:-}

case "$SESSION_ID" in
	'' | *[!a-z0-9-]* ) echo "$0: SESSION_ID must be lowercase alphanumeric or '-'" >&2; exit 2 ;;
esac
# Every value below is held to characters sed and YAML read as text, so none is
# escaped where it is substituted.
case "$IMAGE" in
	'' | *[!A-Za-z0-9._:/@-]* ) echo "$0: IMAGE must be an image reference" >&2; exit 2 ;;
esac
case "$MAP_SIZE" in
	*[!0-9x]* | *x*x* | x* | *x | 0* | *x0* ) echo "$0: MAP_SIZE must be WxH" >&2; exit 2 ;;
	*x* ) ;;
	* ) echo "$0: MAP_SIZE must be WxH" >&2; exit 2 ;;
esac
case "$FIRST_JOIN$EMPTY_GRACE" in
	*[!0-9.hmnsu]* ) echo "$0: FIRST_JOIN and EMPTY_GRACE must be durations, e.g. 2m0s" >&2; exit 2 ;;
esac
case "$JOB_UID" in
	*[!0-9a-f-]* ) echo "$0: JOB_UID must be the Job's UID" >&2; exit 2 ;;
esac
# A scenario name is a single path element the resolver looks up under scenario/;
# anything else would be an operator asking this template to reach off the volume.
case "$SCENARIO" in
	'' | *[!a-zA-Z0-9_-]* ) echo "$0: SCENARIO must be a plain installed name" >&2; exit 2 ;;
esac
case "$LOG_LEVEL" in
	trace|debug|info|warn|error ) ;;
	* ) echo "$0: LOG_LEVEL must be trace, debug, info, warn or error" >&2; exit 2 ;;
esac
case "$BOTS" in
	'' | *[!0-9]* ) echo "$0: BOTS must be a number" >&2; exit 2 ;;
esac
case "$PLAYERS" in
	'' | *[!0-9]* ) echo "$0: PLAYERS must be a number" >&2; exit 2 ;;
esac
[ "$PLAYERS" -ge 1 ] && [ "$PLAYERS" -le 16 ] || { echo "$0: PLAYERS must be 1 to 16" >&2; exit 2; }
case "$WATCH_ONLY" in
	true | false ) ;;
	* ) echo "$0: WATCH_ONLY must be true or false" >&2; exit 2 ;;
esac
case "$SPECTATE_DOMAIN" in
	shared | player ) ;;
	* ) echo "$0: SPECTATE_DOMAIN must be shared or player" >&2; exit 2 ;;
esac
# open, or the router's public key in base64, which the session takes tickets under
case "$ADMIT" in
	open ) ;;
	ticket:* ) case "${ADMIT#ticket:}" in
		'' | *[!A-Za-z0-9+/=]* ) echo "$0: ADMIT must be open or ticket:<base64 key>" >&2; exit 2 ;;
	esac ;;
	* ) echo "$0: ADMIT must be open or ticket:<base64 key>" >&2; exit 2 ;;
esac
# The router's bound: a bot is a roster guest, and six fill the LimitRange. A
# watch-only session is a standing one, as the router makes it: its bots take
# every seat, so its pod seats no dial but a watch.
most=$((PLAYERS - 1))
[ "$WATCH_ONLY" = false ] || most=$PLAYERS
[ "$most" -le 6 ] || most=6
if [ "$BOTS" -gt "$most" ]; then
	echo "$0: bots must be between 0 and $most for $PLAYERS players" >&2
	exit 2
fi
# The router's envelope: each bot adds a seat's cost (tool/vif-router/manifest.go).
CPU_REQUEST=$((100 + 64 * BOTS))m
CPU_LIMIT=$((500 + 64 * BOTS))m
MEMORY_REQUEST=$((96 + 32 * BOTS))Mi
MEMORY_LIMIT=$((480 + 32 * BOTS))Mi
GOMEMLIMIT=$((448 + 32 * BOTS))MiB

template=$(dirname "$0")/30-session.yaml
[ -r "$template" ] || { echo "$0: cannot read $template" >&2; exit 1; }

# sed rather than envsubst: the latter is not installed everywhere and would also
# expand anything else in the file that happens to look like a variable.
rendered=$(sed \
	-e "s|\${SESSION_ID}|$SESSION_ID|g" \
	-e "s|\${IMAGE}|$IMAGE|g" \
	-e "s|\${PLAYERS}|$PLAYERS|g" \
	-e "s|\${BOTS}|$BOTS|g" \
	-e "s|\${CPU_REQUEST}|$CPU_REQUEST|g" \
	-e "s|\${CPU_LIMIT}|$CPU_LIMIT|g" \
	-e "s|\${MEMORY_REQUEST}|$MEMORY_REQUEST|g" \
	-e "s|\${MEMORY_LIMIT}|$MEMORY_LIMIT|g" \
	-e "s|\${GOMEMLIMIT}|$GOMEMLIMIT|g" \
	-e "s|\${MAP_SIZE}|$MAP_SIZE|g" \
	-e "s|\${FIRST_JOIN}|$FIRST_JOIN|g" \
	-e "s|\${EMPTY_GRACE}|$EMPTY_GRACE|g" \
	-e "s|\${SCENARIO}|$SCENARIO|g" \
	-e "s|\${LOG_LEVEL}|$LOG_LEVEL|g" \
	-e "s|\${ADMIT}|$ADMIT|g" \
	-e "s|\${JOB_UID}|$JOB_UID|g" \
	"$template")

if [ -z "$JOB_UID" ]; then
	rendered=$(printf '%s\n' "$rendered" | sed '/ownerReferences:/,/blockOwnerDeletion: true/d')
fi
# A standing session has no deadline; any other sheds bots and carries no mark.
if [ "$WATCH_ONLY" = true ]; then
	rendered=$(printf '%s\n' "$rendered" | sed '/^  activeDeadlineSeconds:/d')
else
	rendered=$(printf '%s\n' "$rendered" |
		sed -e '/watch-only: "true"/d' -e '/# A standing session.s bots are its whole game/,/- "0"$/d')
fi
# The shared domain is a session's own, and open its doors', as the router passes
# neither a flag.
if [ "$SPECTATE_DOMAIN" = shared ]; then
	rendered=$(printf '%s\n' "$rendered" | sed '/# The player domain: spectators are shown/,/- "player"$/d')
fi
if [ "$ADMIT" = open ]; then
	rendered=$(printf '%s\n' "$rendered" | sed '/# What the doors admit beside a pass/,/- "open"$/d')
fi

printf '%s\n' "$rendered"
