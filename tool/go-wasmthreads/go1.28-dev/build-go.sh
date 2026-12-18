#!/usr/bin/env bash
# Builds Go's master at the commit below with wasm-threads.patch into DEST,
# default ~/sdk/go1.28-dev-threads, with GOTOOLCHAIN=local in its go.env.
# Bootstraps from GOROOT_BOOTSTRAP, else from the GOROOT of $GO (go): Go 1.26+.
# Usage: tool/go-wasmthreads/go1.28-dev/build-go.sh [DEST]
set -euo pipefail

commit=e787277d0b3c52395648c3565b36e8f6f3d97d3a # master, go1.28 development
repo=https://go.googlesource.com/go

die() {
	printf '%s\n' "$*" >&2
	exit 1
}

here=$(cd "$(dirname "$0")" && pwd)
dest=${1:-$HOME/sdk/go1.28-dev-threads}
[[ ! -e $dest ]] || die "$dest exists: remove it or name another DEST"
command -v git >/dev/null 2>&1 || die "Fetching Go's source needs git"
if [[ -z ${GOROOT_BOOTSTRAP:-} ]]; then
	go=${GO:-go}
	command -v "$go" >/dev/null 2>&1 || die "No Go to bootstrap from: set GO or GOROOT_BOOTSTRAP"
	# From /, where no go.mod switches toolchains.
	GOROOT_BOOTSTRAP=$(cd / && GOTOOLCHAIN=local "$go" env GOROOT)
fi
export GOROOT_BOOTSTRAP

# Built beside DEST, so the last move is a rename on one file system.
mkdir -p "$(dirname "$dest")"
work=$(mktemp -d "$(dirname "$dest")/.go-wasmthreads-build.XXXXXX")
trap 'rm -rf "$work"' EXIT

git init -q "$work/go"
git -C "$work/go" fetch -q --depth=1 "$repo" "$commit"
git -C "$work/go" checkout -q FETCH_HEAD
[[ $(git -C "$work/go" rev-parse HEAD) == "$commit" ]] || die "fetched source is not $commit"
git -C "$work/go" apply "$here/wasm-threads.patch"
sed 's/^GOTOOLCHAIN=auto$/GOTOOLCHAIN=local/' "$work/go/go.env" >"$work/go.env"
grep -qx 'GOTOOLCHAIN=local' "$work/go.env" || die "go.env holds no GOTOOLCHAIN=auto line"
mv "$work/go.env" "$work/go/go.env"

(cd "$work/go/src" && GOTOOLCHAIN=local ./make.bash)
mv "$work/go" "$dest"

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
