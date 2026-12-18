#!/usr/bin/env bash
# Builds go.dev's Go source with wasm-threads.patch, then any patch named after
# DEST, into DEST, default /usr/local/go, with GOTOOLCHAIN=local in its go.env;
# sudo installs it, owned by root, where the user cannot write. Bootstraps from
# GOROOT_BOOTSTRAP, else from the GOROOT of $GO (go).
# Usage: tool/go-wasmthreads/go1.27.5/build-go.sh [DEST [PATCH...]]
set -euo pipefail

ver=1.27.5
sum=72b8bac669666b1a72706f0703babf8936f316183afd4cdc479adb2a59b34779

die() {
	printf '%s\n' "$*" >&2
	exit 1
}

download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto =https -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	elif command -v fetch >/dev/null 2>&1; then
		fetch -q -o "$2" "$1"
	else
		die "Download needs curl, wget or fetch: $1"
	fi
}

sum256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v sha256 >/dev/null 2>&1; then
		sha256 -q "$1"
	else
		shasum -a 256 "$1" | cut -d ' ' -f 1
	fi
}

here=$(cd "$(dirname "$0")" && pwd)
dest=${1:-/usr/local/go}
[[ ! -e $dest ]] || die "$dest exists: move it aside or name another DEST"
patches=("$here/wasm-threads.patch")
for p in "${@:2}"; do
	[[ -f $p ]] || die "No patch $p"
	patches+=("$(cd "$(dirname "$p")" && pwd)/$(basename "$p")")
done
if [[ -z ${GOROOT_BOOTSTRAP:-} ]]; then
	go=${GO:-go}
	command -v "$go" >/dev/null 2>&1 || die "No Go to bootstrap from: set GO or GOROOT_BOOTSTRAP"
	# From /, where no go.mod switches toolchains.
	GOROOT_BOOTSTRAP=$(cd / && GOTOOLCHAIN=local "$go" env GOROOT)
fi
export GOROOT_BOOTSTRAP

parent=$(dirname "$dest")
sudo=
mkdir -p "$parent" 2>/dev/null && [[ -w $parent ]] || { sudo=sudo; sudo -v; }
work=$(mktemp -d "${TMPDIR:-/tmp}/go$ver-threads-build.XXXXXX")
trap 'rm -rf "$work"' EXIT

download "https://go.dev/dl/go$ver.src.tar.gz" "$work/src.tar.gz"
[[ $(sum256 "$work/src.tar.gz") == "$sum" ]] || die "go$ver.src.tar.gz: SHA-256 differs from $sum"
tar -C "$work" -xzf "$work/src.tar.gz"
for p in "${patches[@]}"; do
	patch -d "$work/go" -p1 -N -s <"$p"
done
sed 's/^GOTOOLCHAIN=auto$/GOTOOLCHAIN=local/' "$work/go/go.env" >"$work/go.env"
grep -qx 'GOTOOLCHAIN=local' "$work/go.env" || die "go.env holds no GOTOOLCHAIN=auto line"
mv "$work/go.env" "$work/go/go.env"

(cd "$work/go/src" && ./make.bash)
$sudo mkdir -p "$parent"
$sudo mv "$work/go" "$dest"
[[ -z $sudo ]] || sudo chown -R 0:0 "$dest"

grep -q 'wasmThreads = true' "$dest/src/runtime/os_js_threads.go"
mkdir "$work/hello"
cat >"$work/hello/main.go" <<'GO'
package main

import (
	"fmt"
	"runtime"
	"sync"
)

func main() {
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {})
	}
	wg.Wait()
	fmt.Println("hello from", runtime.GOMAXPROCS(0), "threads")
}
GO
(cd "$work/hello" && GOOS=js GOARCH=wasm GOWASM=threads GOFLAGS='' "$dest/bin/go" build -o hello.wasm main.go)
printf '%s, GOTOOLCHAIN=%s\n' "$("$dest/bin/go" version)" "$("$dest/bin/go" env GOTOOLCHAIN)"
if command -v node >/dev/null 2>&1; then
	env -i PATH="$PATH" HOME="$HOME" node "$dest/lib/wasm/wasm_exec_node.js" "$work/hello/hello.wasm"
fi
