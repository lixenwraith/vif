#!/bin/sh
# Build and deploy the router from this vif revision, with its settings from
# deploy/guest/vif-router.env. New allocations pause during the short cutover, and
# one known-good binary/config/unit is kept. A router stopped on a refused setting is
# mended, and left stopped if that fails. --render prints the env file it would
# install; deploy/update.sh shows it against the installed one. --proxy-from names the
# edge's addresses as this node sees them, carried from then on; any goes back.
# Usage: ./deploy/guest/update-vif-router.sh [--render] [--proxy-from ADDRESS[,...]|any]
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/../.." && pwd)
render_only=false
proxy_from=
while [ "$#" -gt 0 ]; do
	case $1 in
		-h|--help) sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
		--render) render_only=true ;;
		--proxy-from)
			proxy_from=${2:-}
			[ -n "$proxy_from" ] || { echo "$0: --proxy-from takes the edge's addresses, or any" >&2; exit 2; }
			shift ;;
		*) echo "usage: $0 [--render] [--proxy-from ADDRESS[,...]|any]" >&2; exit 2 ;;
	esac
	shift
done

binary=/usr/local/bin/vif-router
installed_env=/etc/vif-router/router.env
installed_unit=/etc/systemd/system/vif-router.service
source_unit=$repo_root/deploy/guest/vif-router.service
source_env=$repo_root/deploy/guest/vif-router.env
backup_binary=/usr/local/libexec/vif-router.previous
backup_env=/etc/vif-router/router.env.previous
backup_unit=/etc/systemd/system/vif-router.service.previous

# The repository's settings plus the two that are this node's own, carried over:
# VIF_ROUTER_IMAGE, what it last built, which update-vif-image.sh writes, and the edge's
# addresses, as --proxy-from last gave them; any is the repository's file's to say.
render_env() {
	image_line=$(sudo cat "$installed_env" | grep '^VIF_ROUTER_IMAGE=' | tail -n 1 || true)
	[ -n "$image_line" ] || {
		echo "$0: $installed_env names no VIF_ROUTER_IMAGE; run update-vif-image.sh first" >&2
		return 1
	}
	from=$proxy_from
	if [ -z "$from" ]; then
		from=$(sudo cat "$installed_env" | sed -n 's/^VIF_ROUTER_ROUTE_PROXY_FROM=//p' | tail -n 1)
		[ "$from" != any ] || from=
	fi
	case $from in # a shell reads the file it goes into
		*[!0-9A-Za-z.:/,]*)
			echo "$0: the edge's addresses are '$from': give them with --proxy-from, comma-separated, or any" >&2
			return 1 ;;
	esac
	sed "${from:+s|^VIF_ROUTER_ROUTE_PROXY_FROM=.*|VIF_ROUTER_ROUTE_PROXY_FROM=$from|}" "$source_env"
	printf '%s\n' "$image_line"
}
if [ "$render_only" = true ]; then
	render_env
	exit
fi

test "$(git -C "$repo_root" rev-parse --show-toplevel)" = "$repo_root"
if [ -n "$(git -C "$repo_root" status --porcelain)" ]; then
	echo "$0: the vif worktree differs from HEAD" >&2
	exit 1
fi
# /etc/vif-router is root:vif-router 0750, so an operator account cannot stat
# inside it and an installed env file would read as missing.
for installed in "$binary" "$installed_env" "$installed_unit"; do
	sudo test -f "$installed" ||
		{ echo "$0: missing installed file: $installed" >&2; exit 1; }
done
# A router its unit stopped on a refused setting (RestartPreventExitStatus=78) is mended
# here. One stopped any other way is somebody's doing, or a fault this would hide.
found=running
if ! systemctl is-active --quiet vif-router.service; then
	case $(systemctl show -p ActiveState,Result,ExecMainStatus vif-router.service | sort | tr '\n' ' ') in
		'ActiveState=failed ExecMainStatus=78 Result=exit-code ') found=refused ;;
		*)
			echo "$0: vif-router.service must be active before an update, or stopped on a refused setting (status 78)" >&2
			exit 1 ;;
	esac
fi
[ -r "$source_unit" ] || { echo "$0: missing unit: $source_unit" >&2; exit 1; }
[ -r "$source_env" ] || { echo "$0: missing settings: $source_env" >&2; exit 1; }

stage_root=$(mktemp -d "${TMPDIR:-/tmp}/vif-router-update.XXXXXX")
router_stopped=false
replacing=false
rollback() {
	echo "$0: update failed; restoring previous router" >&2
	sudo journalctl -u vif-router.service -n 5 --no-pager -o cat >&2 || true
	sudo systemctl stop vif-router.service >/dev/null 2>&1 || true
	sudo install -o root -g root -m 0755 "$backup_binary" "$binary"
	sudo install -o root -g vif-router -m 0640 "$backup_env" "$installed_env"
	sudo install -o root -g root -m 0644 "$backup_unit" "$installed_unit"
	sudo systemctl daemon-reload
	sudo systemctl start vif-router.service
}
# What a refused setting stopped was running nothing known good: there is no set to
# restore, and the router stays stopped.
leave_stopped() {
	echo "$0: update failed; vif-router.service is left stopped, as it was found" >&2
	[ "$replacing" = true ] || return 0
	sudo journalctl -u vif-router.service -n 5 --no-pager -o cat >&2 || true
	sudo systemctl stop vif-router.service >/dev/null 2>&1 || true
	echo "$0: this revision's router is installed: mend what stopped it, then sudo systemctl start vif-router.service" >&2
}
cleanup() {
	status=$?
	trap - EXIT HUP INT TERM
	if [ "$status" -ne 0 ]; then
		if [ "$found" = refused ]; then
			leave_stopped
		elif [ "$replacing" = true ]; then
			rollback || status=1
		elif [ "$router_stopped" = true ]; then
			sudo systemctl start vif-router.service || status=1
		fi
	fi
	case "$stage_root" in
		*/vif-router-update.*) rm -rf -- "$stage_root" || status=1 ;;
		*) echo "$0: refusing unsafe cleanup path: $stage_root" >&2; status=1 ;;
	esac
	exit "$status"
}
trap cleanup EXIT HUP INT TERM

render_env >"$stage_root/router.env.next"

make -C "$repo_root" router
[ -x "$repo_root/bin/vif-router" ]

# The settings as the new router reads them, which it refuses here before anything
# stops; what this script probes is read from them, never from router.env.
env -i /bin/sh -c 'set -a; . "$1"; exec "$2" settings' _ "$stage_root/router.env.next" \
	"$repo_root/bin/vif-router" >"$stage_root/settings" || { cat "$stage_root/settings" >&2; exit 1; }
setting() { sed -n "s/^VIF_ROUTER_$1=//p" "$stage_root/settings"; }
# Where this node reaches a listener: loopback for one on every interface.
reach() { case $1 in :* | 0.0.0.0:* | '[::]:'*) echo "127.0.0.1:${1##*:}" ;; *) echo "$1" ;; esac; }
api=http://$(reach "$(setting LISTEN)")
door=$(reach "$(setting ROUTE_LISTEN)")

# The ticket key: made once by the binary just built, readable by the router alone,
# and never in the repository. A lost key is a new one; the fleet is empty at an
# update, so no pod holds the old public key.
ticket_key=$(setting TICKET_KEY)
if [ -n "$ticket_key" ] && ! sudo test -f "$ticket_key"; then
	"$repo_root/bin/vif-router" keygen >"$stage_root/ticket.key"
	grep -qx '[A-Za-z0-9+/]\{43\}=' "$stage_root/ticket.key"
	sudo install -o root -g vif-router -m 0640 "$stage_root/ticket.key" "$ticket_key"
	echo "made the ticket key $ticket_key"
fi

if ! "$repo_root/deploy/k3s/session.sh" blockers; then
	echo "$0: the fleet must be empty before the router update" >&2
	exit 1
fi

if [ "$found" = running ]; then
	echo "pausing new allocations for the router cutover"
	sudo systemctl stop vif-router.service
	router_stopped=true
	if ! "$repo_root/deploy/k3s/session.sh" blockers; then
		echo "$0: a fleet object remained after allocation stopped" >&2
		exit 1
	fi

	sudo install -D -o root -g root -m 0755 "$binary" "$backup_binary"
	sudo install -o root -g vif-router -m 0640 "$installed_env" "$backup_env"
	sudo install -o root -g root -m 0644 "$installed_unit" "$backup_unit"
fi
replacing=true

sudo install -o root -g root -m 0755 "$repo_root/bin/vif-router" "$binary"
sudo install -o root -g vif-router -m 0640 \
	"$stage_root/router.env.next" "$installed_env"
sudo install -o root -g root -m 0644 "$source_unit" "$installed_unit"
sudo systemctl daemon-reload
sudo systemctl start vif-router.service

systemctl is-active --quiet vif-router.service
curl --connect-timeout 2 --max-time 5 -fsS "$api/healthz"
curl --connect-timeout 2 --max-time 5 -fsS "$api/readyz"
sudo cmp -s "$source_unit" "$installed_unit"
sudo cmp -s "$repo_root/bin/vif-router" "$binary"
sudo cat "$installed_env" | cmp -s "$stage_root/router.env.next" -
# A published browser route answers a plain GET with not_an_upgrade, not 501.
if [ -n "$(setting WEB_ORIGIN)" ]; then
	curl --connect-timeout 2 --max-time 5 -sS \
		"$api/vif/ws/0000000000000000" | grep -q not_an_upgrade
fi
# The front door looks up a name no session holds and says so in a join reply; behind
# the edge it reads the edge's PROXY line first, so the probe writes one.
proxy_line=
if [ "$(setting ROUTE_PROXY_PROTOCOL)" = true ]; then
	proxy_line='PROXY TCP4 127.0.0.1 127.0.0.1 40000 7777\r\n'
fi
bash -c 'exec 3<>"/dev/tcp/${1//[][]/}/$2" &&
	printf "$3" >&3 &&
	printf "\005\000\000\000\000\000\000\000\000\000\000\020%s" 0000000000000000 >&3 &&
	timeout 5 cat <&3' _ "${door%:*}" "${door##*:}" "$proxy_line" | grep -aq 'no such session'

replacing=false
router_stopped=false
echo "updated vif-router at revision $(git -C "$repo_root" rev-parse HEAD)"
