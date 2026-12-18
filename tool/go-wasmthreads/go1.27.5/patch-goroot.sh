#!/usr/bin/env bash
# Adds wasm-threads.patch to the go1.27.5 tree at GOROOT, which may carry
# go-findfunctab's patch already, and rebuilds it there. Bootstraps from
# GOROOT_BOOTSTRAP, else from the GOROOT of $GO (go): another tree than GOROOT.
# Usage: tool/go-wasmthreads/go1.27.5/patch-goroot.sh GOROOT
set -euo pipefail

die() {
	printf '%s\n' "$*" >&2
	exit 1
}

here=$(cd "$(dirname "$0")" && pwd)
[[ $# -eq 1 ]] || die "Usage: $0 GOROOT"
root=$(cd "$1" && pwd)
[[ $(head -n 1 "$root/VERSION" 2>/dev/null) == go1.27.5 ]] || die "$root holds no go1.27.5 tree"
if grep -qs 'wasmThreads = true' "$root/src/runtime/os_js_threads.go"; then
	die "$root carries wasm-threads.patch already"
fi
if [[ -z ${GOROOT_BOOTSTRAP:-} ]]; then
	go=${GO:-go}
	command -v "$go" >/dev/null 2>&1 || die "No Go to bootstrap from: set GO or GOROOT_BOOTSTRAP"
	# From /, where no go.mod switches toolchains.
	GOROOT_BOOTSTRAP=$(cd / && GOTOOLCHAIN=local "$go" env GOROOT)
fi
[[ $(cd "$GOROOT_BOOTSTRAP" && pwd) != "$root" ]] ||
	die "$root cannot bootstrap itself: set GOROOT_BOOTSTRAP to another Go, a copy of it will do"
export GOROOT_BOOTSTRAP

patch -d "$root" -p1 -N -s --dry-run <"$here/wasm-threads.patch"
patch -d "$root" -p1 -N -s <"$here/wasm-threads.patch"
(cd "$root/src" && ./make.bash)

printf '%s, GOTOOLCHAIN=%s\n' "$("$root/bin/go" version)" "$("$root/bin/go" env GOTOOLCHAIN)"
if grep -q 'the linker writes no' "$root/src/runtime/symtab.go"; then
	echo "with go-findfunctab's patch"
fi
