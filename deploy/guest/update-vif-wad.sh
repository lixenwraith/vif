#!/bin/sh
# Replace the node's scenario volume with the checkout's wad/, atomically.
#
# Run as the ordinary repository user:
#
#   ./deploy/guest/update-vif-wad.sh              # the current worktree's wad/
#   ./deploy/guest/update-vif-wad.sh /path/to/wad # an explicit tree
#
# Unlike update-vif-image.sh this does **not** require an idle fleet, and that is
# the point. The swap is one exchange of names: a running match keeps the directory
# inode its pod already mounted, and the next pod mounts the new one. Nothing
# reloads, and nothing has to.
#
# It installs the categories the fleet serves — scenario/ and image/ — and not the
# rest of wad/: a corpus is read on each player's own machine, never the host's.
#
# What it refuses: a tree that is not laid out like wad/, and a tree the fleet
# cannot load. Every scenario is validated by -check against the same mount layout
# a session gets, so one that would have failed an init container fails here first.
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/../.." && pwd)

case ${1:-} in
	-h|--help)
		sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
esac
[ "$#" -le 1 ] || { echo "usage: $0 [WAD_DIR]" >&2; exit 2; }

source_wad=${1:-$repo_root/wad}
wad_root=${VIF_WAD_ROOT:-/var/db/vif/wad}
staging="$wad_root.new"
previous="$wad_root.previous"
layout=

# The categories the fleet serves. content/ is not one and will not be: glyphs are
# player domain, read on each player's own machine. audio/ is not one yet, because
# a dedicated host renders nothing. Adding a category is this line, wadCategories
# in tool/vif-router/manifest.go, and the mounts in deploy/k3s/30-session.yaml.
categories="scenario image"

die() { echo "$0: $*" >&2; exit 1; }
note() { echo "== $*"; }
cleanup() { [ -z "$layout" ] || rm -rf "$layout"; }
trap cleanup EXIT INT TERM

# The scenarios below a scenario/ directory, by their paths there, as the game
# walks it: a directory holding scenario.toml is one, any other a group.
scenarios_in() {
	find "$1" -mindepth 1 -name '.*' -prune -o \
		-type d -exec test -f '{}/scenario.toml' ';' -printf '%P\n' -prune | sort
}

for name in $categories; do
	[ -d "$source_wad/$name" ] || die "$source_wad has no $name/ directory"
done

scenarios=$(scenarios_in "$source_wad/scenario")
[ -n "$scenarios" ] || die "$source_wad/scenario holds no scenarios"
note "scenarios found: $(echo "$scenarios" | tr '\n' ' ')"

# Built here rather than run from a container: the node keeps Docker stopped
# outside an image build, so a runtime is the one thing this cannot count on, and a
# dead socket would read as a broken scenario. Same worktree the image is built
# from. The layout is the categories a pod gets, so a scenario reaching for one
# the node does not serve fails here rather than in a pod.
checker=$repo_root/bin/vif-headless
if command -v go >/dev/null 2>&1 && make -C "$repo_root" headless >/dev/null; then
	layout=$(mktemp -d)
	for name in $categories; do
		ln -s "$source_wad/$name" "$layout/$name"
	done
	note "validating every scenario with $checker"
	for name in $scenarios; do
		"$checker" -check -config-dir "$layout" -s "$name" >/dev/null \
			|| die "scenario $name does not load"
		echo "  ok    $name"
	done
else
	echo "$0: no Go toolchain here; scenarios not validated" >&2
	echo "$0: the init container still refuses a broken one, but later" >&2
fi

note "staging $categories from $source_wad into $staging"
sudo rm -rf "$staging"
sudo install -d -o root -g root -m 0755 "$(dirname "$wad_root")" "$staging"
for name in $categories; do
	sudo cp -a "$source_wad/$name" "$staging/$name"
done
# Directories 0755 and files 0644, owned by root: every session reads this and
# none of them writes it.
sudo chown -R root:root "$staging"
sudo chmod -R u=rwX,go=rX "$staging"

# The swap, one exchange of the two names, so the path never stands empty. A running
# pod's bind mount resolves the inode it was given, so it keeps the tree it started
# on; the next pod mounts what is at the path now.
note "swapping $wad_root"
if [ -d "$wad_root" ]; then
	# coreutils 9.5's exchange; an older mv refuses it before anything has moved.
	sudo mv -T --exchange "$staging" "$wad_root"
	sudo rm -rf "$previous"
	sudo mv -T "$staging" "$previous"
else
	sudo mv -T "$staging" "$wad_root"
fi

note "installed:"
scenarios_in "$wad_root/scenario" | sed "s|^|  $wad_root/scenario/|"
[ -d "$previous" ] && echo "  (previous tree retained at $previous)"
echo "done. Sessions already running keep the scenarios they started on."
