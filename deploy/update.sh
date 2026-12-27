#!/bin/sh
# Bring the node to this checkout's HEAD, and LogWisp to upstream main. Each component
# that differs is shown as a diff (installed -, incoming +) and then updated, in
# dependency order; a current one is skipped. --diff shows and changes nothing, and
# exits 1 if anything differs. An update that restarts the router or K3s, or replaces
# what a session runs, tells every session so, waits --notice seconds (60) where a
# match may be in play, and drains the fleet. --proxy-from names the edge's addresses as
# this node sees them, which the router's settings carry from then on; any goes back.
# Usage: deploy/update.sh [--diff] [--notice SECONDS] [--proxy-from ADDRESS[,...]|any]
#                         [filter logs k3s objects wad image router logwisp]
set -eu

deploy=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$deploy/.." && pwd)
guest=$deploy/guest
all="filter logs k3s objects wad image router logwisp"
wad_root=${VIF_WAD_ROOT:-/var/db/vif/wad}
k3s_config=/etc/rancher/k3s/config.yaml.d/10-vif-kubelet.yaml
cleanup=/usr/local/libexec/vif-fleet-log-cleanup.py
fleet_logs=/var/log/vif/fleet
mount_unit=var-log-vif-fleet.mount
mount_drop_in=k3s.service.d/10-vif-fleet-logs.conf
# A node still mounting the tmpfs here is moved to $fleet_logs once (check_logs).
retired_logs=/var/log/vif-fleet
retired_unit='var-log-vif\x2dfleet.mount'
journal_drop_in=/etc/systemd/journald.conf.d/10-vif-retention.conf

diff_only=false
notice=60
proxy_from=
selected=
while [ "$#" -gt 0 ]; do
	case $1 in
		-h|--help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
		--diff) diff_only=true ;;
		--notice)
			shift
			case ${1:-} in
				''|*[!0-9]*) echo "$0: --notice takes seconds" >&2; exit 2 ;;
			esac
			notice=$1 ;;
		--proxy-from)
			shift
			[ -n "${1:-}" ] || { echo "$0: --proxy-from takes the edge's addresses, or any" >&2; exit 2; }
			proxy_from=$1 ;;
		filter|logs|k3s|objects|wad|image|router|logwisp) selected="$selected $1" ;;
		*) echo "usage: $0 [--diff] [--notice SECONDS] [--proxy-from ADDRESS[,...]|any] [$all]" >&2; exit 2 ;;
	esac
	shift
done
[ -n "$selected" ] || selected=$all
case " $selected " in
	*" router "*) ;;
	*) [ -z "$proxy_from" ] || { echo "$0: --proxy-from is the router's, which is not selected" >&2; exit 2; } ;;
esac

die() { echo "$0: $*" >&2; exit 1; }
kube() { sudo kubectl "$@"; }
git_() { git -C "$repo_root" "$@"; }
if [ "$diff_only" = false ] && [ -n "$(git_ status --porcelain)" ]; then
	die "the worktree differs from HEAD; commit or stash what you mean to deploy"
fi
# Installed lines green, incoming lines red, and only on a terminal.
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
	esc=$(printf '\033')
	old="${esc}[32m" new="${esc}[31m" bold="${esc}[1m" off="${esc}[0m"
else
	old='' new='' bold='' off=''
fi
paint() {
	awk 'NR <= 200 { print } END { if (NR > 200) print "... " NR - 200 " more lines" }' |
		sed -e "s/^--- .*/$bold&$off/" -e "s/^+++ .*/$bold&$off/" \
			-e "s/^-.*/$old&$off/" -e "s/^+.*/$new&$off/"
}
say() { printf '%s== %s%s\n' "$bold" "$*" "$off"; }
# show LABEL INSTALLED INCOMING: paints the difference, returns 1 when there is one.
show() {
	rc=0
	out=$(diff -u --label "installed $1" --label "incoming $1" "$2" "$3" 2>&1) || rc=$?
	[ "$rc" -eq 0 ] || printf '%s\n' "$out" | paint
	return "$rc"
}
sudo_copy() { sudo cat "$1" >"$2" 2>/dev/null || : >"$2"; }
# pod_address reads the node's address on the pod network, flannel's cni0, the first
# address of the node's pod CIDR, where every connection the router places on a pod
# comes from; object NAME renders it into a k3s object as ${NODE_POD_ADDRESS}.
pod_address() {
	cidr=$(kube get nodes -o jsonpath='{.items[0].spec.podCIDR}')
	case $cidr in
		*.*.*.*/*) ;;
		*) die "the node has no IPv4 pod CIDR: '$cidr'" ;;
	esac
	network=${cidr%/*}
	node_pod_address=${network%.*}.$((${network##*.} + 1))
}
object() { sed "s|\${NODE_POD_ADDRESS}|$node_pod_address|g" "$repo_root/deploy/k3s/$1.yaml"; }

work=$(mktemp -d "${TMPDIR:-/tmp}/vif-update.XXXXXX")
trap 'rm -rf -- "$work"' EXIT HUP INT TERM

# --- what each component differs by: 0 current, 1 pending -----------------------

check_filter() {
	sudo_copy /etc/nftables.conf "$work/nftables.conf"
	show nftables.conf "$work/nftables.conf" "$guest/nftables.conf"
}

# The cleanup takes a timer restart, the journal's retention a journald restart, and
# the mount a reload: a remount in place that keeps the tmpfs's files; a new one is
# started. K3s's drop-in on it restarts K3s, and the move makes the log volume anew,
# so both wait for an empty fleet. What the mount is (What=, Type=) never changes live.
check_logs() {
	status=0
	show vif-fleet-log-cleanup.py "$cleanup" "$guest/vif-fleet-log-cleanup.py" || status=1
	show journald-retention.conf "$journal_drop_in" "$guest/journald-retention.conf" ||
		status=1 restart_journald=true
	for unit in vif-fleet-log-cleanup.service vif-fleet-log-cleanup.timer; do
		show "$unit" "/etc/systemd/system/$unit" "$guest/$unit" || status=1
	done
	if [ -f "/etc/systemd/system/$retired_unit" ]; then
		echo "the tmpfs moves from $retired_logs to $fleet_logs, emptied, with its volume and LogWisp"
		selected="$selected logwisp"
		status=1 move_logs=true start_mount=true
	fi
	if ! show "$mount_unit" "/etc/systemd/system/$mount_unit" "$guest/$mount_unit"; then
		status=1
		if [ ! -f "/etc/systemd/system/$mount_unit" ]; then
			start_mount=true
		elif [ "$(identity "/etc/systemd/system/$mount_unit")" = "$(identity "$guest/$mount_unit")" ]; then
			reload_mount=true
		else
			die "logs: the mount changes what it is: install its unit, then reboot the node"
		fi
	fi
	if ! show "$mount_drop_in" "/etc/systemd/system/$mount_drop_in" "$guest/$mount_drop_in"; then
		status=1 restart_k3s=true
		echo "the update restarts K3s, so it needs an empty fleet"
	fi
	return "$status"
}
identity() { grep -E '^(What|Where|Type)=' "$1" 2>/dev/null || :; }

check_k3s() {
	sudo_copy "$k3s_config" "$work/k3s-kubelet.yaml"
	show "${k3s_config##*/}" "$work/k3s-kubelet.yaml" "$guest/k3s-kubelet.yaml"
}

check_objects() {
	# A fresh cluster has no namespace to dry-run the namespaced objects against:
	# they are pending, undiffed, and apply_objects creates the namespace first.
	if ! kube get namespace vif >/dev/null 2>&1; then
		echo "namespace vif absent: every object is pending and cannot be diffed yet"
		return 1
	fi
	status=0
	pod_address
	for name in 00-namespace 10-quota 20-networkpolicy 40-router-rbac; do
		rc=0
		out=$(object "$name" | kube diff -f - 2>&1) || rc=$?
		case $rc in
			0) ;;
			1) printf '%s\n' "$out" | paint; status=1 ;;
			*) printf '%s\n' "$out" >&2; die "kubectl diff failed on $name" ;;
		esac
	done
	# Node-pinned volumes: nodeAffinity is immutable, so a change is a migration
	# somebody runs deliberately (doc/kube-docker-deploy.md §9), never an apply here,
	# but for the log volume the tmpfs's move makes anew (move_log_volume).
	volumes="05-log-volume 07-wad-volume"
	[ "$move_logs" != true ] || volumes=07-wad-volume
	node=$(kube get nodes -o jsonpath='{.items[0].metadata.name}')
	for name in $volumes; do
		rc=0
		out=$(sed "s|\${NODE_NAME}|$node|g" "$repo_root/deploy/k3s/$name.yaml" |
			kube diff -f - 2>&1) || rc=$?
		[ "$rc" -eq 0 ] && continue
		printf '%s\n' "$out" | paint
		echo "$name differs from the cluster and is not applied by this script" >&2
	done
	return "$status"
}

# The installer swaps in exactly its categories, so the whole installed root is
# compared: a removed file or a category no longer served is deleted by the update.
check_wad() {
	categories=$(sed -n 's/^categories="\(.*\)"$/\1/p' "$guest/update-vif-wad.sh")
	[ -n "$categories" ] || return 2
	mkdir "$work/incoming"
	for category in $categories; do
		ln -s "$repo_root/wad/$category" "$work/incoming/$category"
	done
	rc=0
	out=$(cd "$work" && diff -ru --unidirectional-new-file "$wad_root" incoming 2>&1) || rc=$?
	[ "$rc" -ne 0 ] || return 0
	printf '%s\n' "$out" | sed "s|^Only in \([^:]*\): \(.*\)|${old}deleted \1/\2$off|" | paint
	return 1
}

check_image() {
	sudo_copy /etc/vif-router/router.env "$work/router.env"
	installed=$(sed -n 's/^VIF_ROUTER_IMAGE=//p' "$work/router.env" | tail -n 1)
	tag=${installed##*:}
	incoming=vif:$(git_ rev-parse --short=8 HEAD)
	if [ -n "$tag" ] && git_ rev-parse -q --verify "$tag^{commit}" >/dev/null; then
		changed=$(git_ diff --shortstat "$tag" HEAD -- \
			cmd internal pkg go.mod go.sum deploy/docker/Dockerfile)
		# Pinned as well as present: the kubelet deletes an unpinned image once the
		# disk passes 85% while no pod uses it, as between matches none does.
		if [ -z "$changed" ] && sudo k3s crictl inspecti -o json "$installed" 2>/dev/null |
			jq -e .status.pinned >/dev/null 2>&1; then
			return 0
		fi
		echo "$installed -> $incoming:${changed:- the installed image is missing or unpinned}"
		return 1
	fi
	echo "${installed:-no session image} -> $incoming"
	return 1
}

# router_sources names the directories of the router's packages in this module, its
# own and each it imports at HEAD. Offline: a module the cache lacks comes with a
# go.mod or go.sum change, which check_router counts anyway, so -e lists this
# module's packages past it, and the download lines go prints for it are dropped.
router_sources() {
	module=$(GOPROXY=off go -C "$repo_root" list -m) &&
		packages=$(GOPROXY=off go -C "$repo_root" list -e -deps -f '{{.ImportPath}}' \
			./tool/vif-router 2>/dev/null) &&
		printf '%s\n' "$packages" | sed -n "s|^$module/||p"
}

# router_settings FILE: what FILE sets the router to, as the installed binary reads
# it (vif-router settings), and directives FILE a unit's lines but comments and blank
# ones: a router update drains the fleet, which a comment or a spelling never asks.
router_settings() {
	env -i /bin/sh -c 'set -a; . "$1"; exec /usr/local/bin/vif-router settings' _ "$1" 2>&1 || :
}
directives() { sed -e '/^[[:space:]]*[#;]/d' -e '/^[[:space:]]*$/d' "$1" 2>/dev/null || :; }

check_router() {
	status=0
	"$guest/update-vif-router.sh" --render ${proxy_from:+--proxy-from "$proxy_from"} \
		>"$work/router.env.next" || return 2
	sudo_copy /etc/vif-router/router.env "$work/router.env"
	router_settings "$work/router.env" >"$work/settings"
	router_settings "$work/router.env.next" >"$work/settings.next"
	show settings "$work/settings" "$work/settings.next" || status=1
	directives /etc/systemd/system/vif-router.service >"$work/unit"
	directives "$guest/vif-router.service" >"$work/unit.next"
	show vif-router.service "$work/unit" "$work/unit.next" || status=1
	revision=$(go version -m /usr/local/bin/vif-router 2>/dev/null |
		awk '$1 == "build" && $2 ~ /^vcs\.revision=/ { sub(/^vcs\.revision=/, "", $2); print $2 }')
	sources=$(router_sources) || sources=
	# shellcheck disable=SC2086 # sources is one package directory a word
	if [ -z "$revision" ] || ! git_ rev-parse -q --verify "$revision^{commit}" >/dev/null; then
		echo "binary: unknown revision -> $(git_ rev-parse --short=8 HEAD)"
		status=1
	elif [ -z "$sources" ]; then
		echo "binary: $(printf '%.8s' "$revision") -> $(git_ rev-parse --short=8 HEAD):" \
			"what it builds from is unknown"
		status=1
	elif ! git_ diff --quiet "$revision" HEAD -- $sources go.mod go.sum; then
		echo "binary: $(printf '%.8s' "$revision") -> $(git_ rev-parse --short=8 HEAD):$(git_ diff \
			--shortstat "$revision" HEAD -- $sources go.mod go.sum)"
		status=1
	fi
	return "$status"
}

# Upstream main's head, read without a LogWisp checkout; apply_logwisp builds it.
check_logwisp() {
	status=0
	logwisp_revision=$(git ls-remote https://github.com/lixenwraith/logwisp.git refs/heads/main |
		cut -f 1)
	printf '%s\n' "$logwisp_revision" | grep -Eq '^[0-9a-f]{64}$' || return 2
	installed=$(/usr/local/bin/logwisp --version 2>/dev/null |
		sed -n 's/.*commit: \([0-9a-f]\{12\}\).*/\1/p')
	if [ "$installed" != "$(printf '%.12s' "$logwisp_revision")" ]; then
		echo "binary: ${installed:-unknown} -> $(printf '%.12s' "$logwisp_revision")"
		status=1
	fi
	sudo_copy /etc/logwisp/vif-fleet.toml "$work/logwisp.toml"
	show vif-fleet.toml "$work/logwisp.toml" "$deploy/logwisp/aggregator.toml" || status=1
	show logwisp.service /etc/systemd/system/logwisp.service "$guest/logwisp.service" || status=1
	return "$status"
}

# --- how each is brought to HEAD ------------------------------------------------

# nft -f, not a unit restart: the file replaces table inet vif alone, in one
# transaction, whatever the distribution's unit does on stop.
apply_filter() {
	sudo install -m 0644 "$guest/nftables.conf" /etc/nftables.conf
	sudo nft -f /etc/nftables.conf
}
# A reload remounts the tmpfs with the unit's new options, its files and everything
# that requires it left running. K3s reads its drop-in as it starts, and the router,
# which Requires it, restarts too, removing its standing sessions as it stops. A
# timer restart runs the cleanup at once, its OnBootSec long past.
apply_logs() {
	router=$(systemctl is-active vif-router.service || :)
	[ "$move_logs" != true ] || move_log_volume
	sudo install -D -m 0644 "$guest/vif-fleet-log-cleanup.py" "$cleanup"
	sudo install -D -m 0644 "$guest/journald-retention.conf" "$journal_drop_in"
	[ "$restart_journald" != true ] || sudo systemctl restart systemd-journald.service
	for unit in vif-fleet-log-cleanup.service vif-fleet-log-cleanup.timer \
		"$mount_unit" "$mount_drop_in"; do
		sudo install -D -m 0644 "$guest/$unit" "/etc/systemd/system/$unit"
	done
	sudo systemctl daemon-reload
	[ "$start_mount" != true ] || sudo systemctl enable --now "$mount_unit"
	[ "$reload_mount" != true ] || sudo systemctl reload "$mount_unit"
	[ "$restart_k3s" != true ] || sudo systemctl restart k3s.service
	[ "$router" != active ] || sudo systemctl start vif-router.service
	sudo systemctl restart vif-fleet-log-cleanup.timer
}
# No pod may hold the claim, and a volume's path never changes: the router goes
# first, its standing sessions with it, and the claim and its volume are made anew.
# LogWisp reads the old tmpfs until apply_logwisp moves it.
move_log_volume() {
	sudo systemctl stop vif-router.service
	kube -n vif delete pvc vif-fleet-logs --ignore-not-found --timeout=90s
	kube delete pv vif-fleet-logs --ignore-not-found --timeout=30s
	node=$(kube get nodes -o jsonpath='{.items[0].metadata.name}')
	sed "s|\${NODE_NAME}|$node|g" "$repo_root/deploy/k3s/05-log-volume.yaml" | kube apply -f -
}
# The old tmpfs goes once nothing names it, LogWisp moved; its unit goes last, so a
# move that stops short is taken up again by the next run.
retire_logs() {
	sudo systemctl disable --now "$retired_unit"
	sudo rmdir "$retired_logs" || echo "$retired_logs stays: nothing reads or writes it"
	sudo rm "/etc/systemd/system/$retired_unit"
	sudo systemctl daemon-reload
}
# K3s reads the drop-in as it starts. The router Requires K3s, so it restarts too,
# removing its standing sessions as it stops; containers outlive the restart. Done
# once the new kubelet answers with a reservation, and the router is back.
apply_k3s() {
	router=$(systemctl is-active vif-router.service || :)
	sudo install -D -m 0644 "$guest/k3s-kubelet.yaml" "$k3s_config"
	sudo systemctl restart k3s.service
	node=$(kube get nodes -o jsonpath='{.items[0].metadata.name}')
	tries=0
	until kube get --raw "/api/v1/nodes/$node/proxy/configz" 2>/dev/null |
		jq -e .kubeletconfig.systemReserved.memory >/dev/null; do
		tries=$((tries + 1))
		[ "$tries" -lt 60 ] || die "the restarted kubelet reserves nothing: sudo journalctl -u k3s.service"
		sleep 2
	done
	[ "$router" != active ] || sudo systemctl start vif-router.service
}
apply_objects() {
	pod_address
	for name in 00-namespace 10-quota 20-networkpolicy 40-router-rbac; do
		object "$name" | kube apply -f -
	done
}
apply_wad() { "$guest/update-vif-wad.sh"; }
apply_image() { "$guest/update-vif-image.sh"; }
apply_router() { "$guest/update-vif-router.sh" ${proxy_from:+--proxy-from "$proxy_from"}; }
# LogWisp's updater leaves the router alone, and the router reads its stream; a router
# found stopped stays so.
apply_logwisp() {
	router=$(systemctl is-active vif-router.service || :)
	sudo systemctl stop vif-router.service
	rc=0
	"$guest/update-logwisp.sh" "$logwisp_revision" || rc=$?
	[ "$router" != active ] || sudo systemctl start vif-router.service
	return "$rc"
}

pending=
move_logs=false
reload_mount=false
restart_journald=false
restart_k3s=false
start_mount=false
for component in $all; do
	case " $selected " in *" $component "*) ;; *) continue ;; esac
	say "$component"
	verdict=0
	"check_$component" || verdict=$?
	case $verdict in
		0) echo "current" ;;
		1) pending="$pending $component" ;;
		*) die "$component: could not tell what is installed" ;;
	esac
done

if [ -z "$pending" ]; then
	say "everything selected is current"
	exit 0
fi
if [ "$diff_only" = true ]; then
	say "would update:$pending"
	exit 1
fi

# What may update under a live match; the rest restart the router or K3s, or replace
# what a session runs.
safe=
for c in $pending; do
	case $c in
		filter|objects|wad) safe="$safe $c" ;;
		logs) [ "$restart_k3s" = true ] || [ "$move_logs" = true ] || safe="$safe $c" ;;
	esac
done
if [ "$safe" != "$pending" ]; then
	# Every session is told, a standing one's spectators too; the wait is for a match
	# that may be in play, which the drain then ends. Ctrl-C in it keeps the fleet.
	"$deploy/k3s/session.sh" announce "Servers are restarting for an update" ||
		echo "the sessions were not told: the router did not announce"
	if ! "$deploy/k3s/session.sh" blockers; then
		say "draining the fleet in ${notice}s; Ctrl-C keeps it, and then update only:$safe"
		sleep "$notice"
		"$deploy/k3s/session.sh" drain || die "the fleet did not drain"
	fi
fi

for component in $pending; do
	say "updating $component"
	"apply_$component"
done
if [ "$move_logs" = true ]; then
	say "removing the tmpfs at $retired_logs"
	retire_logs
fi
say "updated:$pending"
