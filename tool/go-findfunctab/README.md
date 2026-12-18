# go-findfunctab

A Go toolchain whose Wasm builds leave out `runtime.findfunctab`, the table the
linker writes to map a code address to its function. A Wasm address is its
function's index shifted left 16 bits, so the table costs 320 bytes a function
whatever the function's size. The patch has the linker write the table empty for
`GOARCH=wasm`, and `findfunc` read a function's `ftab` entry at its index, with a
binary search over `ftab` as the fallback; other targets build as before. It is
the fix offered in [golang/go#83693](https://github.com/golang/go/issues/83693),
kept here until a Go release carries it
([todo](../../doc/todo.md#drop-gos-function-lookup-table-from-wasm-builds)).

- `wasm-findfunctab.patch`: the change, for Go 1.27.5.
- `build-go.sh`: builds a patched toolchain from go.dev's source, on Linux or
  FreeBSD.
- `PKGBUILD`: Arch's `go` package with the patch.

Both set `GOTOOLCHAIN=local` in the toolchain's `go.env`: a `go.mod` asking for a
newer Go then stops the build, where `auto` would download a stock toolchain and
drop the patch unseen. `GOTOOLCHAIN=auto` on one command still switches.

## Effect

Bytes with Go 1.27.5, `-trimpath -ldflags='-s -w'`:

```text
                        stock       patched
hello, js/wasm       2,453,207     2,215,446    -9.7%
hello, wasip1/wasm   2,426,973     2,193,539    -9.6%
cmd/gofmt, js/wasm   5,006,573     4,536,274    -9.4%
vif, make wasm      38,019,947    33,062,553   -13.0%
  under gzip -9      8,083,621     7,917,441    -2.1%
```

Go's `runtime`, `runtime/debug` and `reflect` tests pass on `js/wasm` and
`wasip1/wasm`, and a stack-walking run took the index on all of its 95,000
lookups, never the fallback.

## Build

Each build bootstraps from a Go 1.24.6 or newer and needs bash; a C compiler is
optional, and without one the toolchain builds with cgo off. A toolchain with
[go-wasmthreads](../go-wasmthreads/README.md#with-go-findfunctab)' patch too is
built in one go, or this one takes it in place.

### Linux

Tested. Needs curl or wget, patch and tar.

```bash
tool/go-findfunctab/build-go.sh    # into ~/sdk/go1.27.5-ftab, or the directory named
```

It bootstraps from `GOROOT_BOOTSTRAP`, else from the `go` on `PATH` (`GO` names
another), checks the source's SHA-256, builds in `TMPDIR` or `/tmp`, 1.5 GB at
its peak, and ends by building a `js/wasm` hello to set against the stock size.
Put `~/sdk/go1.27.5-ftab/bin` first on `PATH`, or move it to `/opt/go`, a Go
already there kept aside, and put `/opt/go/bin` first:

```bash
sudo mv /opt/go /opt/go-old    # where a Go is there already
sudo mv ~/sdk/go1.27.5-ftab /opt/go
sudo chown -R root:root /opt/go
```

A distribution's own Go package is left as it is: use `PATH`, or on Arch the
PKGBUILD.

### Arch Linux

Tested. The PKGBUILD is Arch's, with the patch in `source`, a `prepare` that
applies it and sets `go.env`, and release `1.1`; it bootstraps from the installed
`go`. Build it outside the checkout, as `makepkg` writes beside the PKGBUILD:

```bash
mkdir <build-dir>
cp tool/go-findfunctab/PKGBUILD tool/go-findfunctab/wasm-findfunctab.patch <build-dir>/
cd <build-dir>
gpg --recv-keys EB4C1BFD4F042F6DDDCCEC917721F63BD38B4796    # Go's release signing key, once
makepkg -si --nocheck
```

`--nocheck` skips Go's whole suite (`run.bash`), which tests the host's builds,
where the patch changes nothing. Release `1.1` sorts above Arch's `1.27.5-1`, and
Arch's next `go` replaces it on `pacman -Syu`: hold it with `IgnorePkg = go` in
`/etc/pacman.conf` until this directory moves to that release.

### FreeBSD

Untested. The `go` package (`lang/go127`, in `/usr/local/go127`) bootstraps, and
base's `fetch` downloads:

```sh
pkg install bash go
tool/go-findfunctab/build-go.sh
```

Leave the package's tree alone: put `~/sdk/go1.27.5-ftab/bin` first on `PATH`, or
name the toolchain to vif's Makefile:

```sh
make wasm GO=$HOME/sdk/go1.27.5-ftab/bin/go
```

## Check

```sh
go version          # go1.27.5, on Arch go1.27.5-X:nodwarf5
go env GOTOOLCHAIN  # local
grep -c 'the linker writes no' "$(go env GOROOT)/src/runtime/symtab.go"    # 1
```

Go's runtime tests on `js/wasm`, with Node.js:

```sh
cd "$(go env GOROOT)/src"
PATH="$(go env GOROOT)/lib/wasm:$PATH" GOOS=js GOARCH=wasm go test -short runtime runtime/debug reflect
```

Node will not start under a large environment ("total length of command line and
environment variables exceeds limit"): run the test under
`env -i PATH="$(go env GOROOT)/lib/wasm:$PATH" HOME="$HOME"`.

## A new Go release

The patch touches `src/cmd/link/internal/ld/pcln.go` and `src/runtime/symtab.go`.
Set `ver` and `sum` in `build-go.sh` from go.dev's list, try the patch on the
new source (`patch -d go -p1 -N --dry-run`), and rebuild. For Arch, start from
that release's Arch PKGBUILD and carry over the changes `diff` shows against this
one.
Once a Go release carries the fix, delete this directory with its todo item.
