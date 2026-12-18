#!/usr/bin/env bash
# Builds go.dev's Go source with wasm-findfunctab.patch into DEST, default
# /usr/local/go, with GOTOOLCHAIN=local in its go.env; sudo installs it, owned by
# root, where the user cannot write. Bootstraps from GOROOT_BOOTSTRAP, else from
# the GOROOT of $GO (go): any Go 1.24.6 or newer.
# Usage: tool/go-findfunctab/build-go.sh [DEST]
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
work=$(mktemp -d "${TMPDIR:-/tmp}/go$ver-ftab-build.XXXXXX")
trap 'rm -rf "$work"' EXIT

download "https://go.dev/dl/go$ver.src.tar.gz" "$work/src.tar.gz"
[[ $(sum256 "$work/src.tar.gz") == "$sum" ]] || die "go$ver.src.tar.gz: SHA-256 differs from $sum"
tar -C "$work" -xzf "$work/src.tar.gz"
patch -d "$work/go" -p1 -N -s <"$here/wasm-findfunctab.patch"
sed 's/^GOTOOLCHAIN=auto$/GOTOOLCHAIN=local/' "$work/go/go.env" >"$work/go.env"
grep -qx 'GOTOOLCHAIN=local' "$work/go.env" || die "go.env holds no GOTOOLCHAIN=auto line"
mv "$work/go.env" "$work/go/go.env"

(cd "$work/go/src" && ./make.bash)
$sudo mkdir -p "$parent"
$sudo mv "$work/go" "$dest"
[[ -z $sudo ]] || sudo chown -R 0:0 "$dest"

grep -q 'the linker writes no' "$dest/src/runtime/symtab.go"
mkdir "$work/hello"
printf 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println("hello") }\n' >"$work/hello/main.go"
(cd "$work/hello" && GOOS=js GOARCH=wasm GOFLAGS='' "$dest/bin/go" build -trimpath -ldflags='-s -w' -o hello.wasm main.go)
printf '%s, GOTOOLCHAIN=%s\njs/wasm hello: %s bytes, against 2,453,207 from stock Go %s\n' \
	"$("$dest/bin/go" version)" "$("$dest/bin/go" env GOTOOLCHAIN)" \
	"$(wc -c <"$work/hello/hello.wasm" | tr -d ' ')" "$ver"
