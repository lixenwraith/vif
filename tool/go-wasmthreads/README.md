# go-wasmthreads

A Go toolchain whose browser builds run goroutines on several threads. With
`GOWASM=threads` a `js/wasm` program imports one shared linear memory, uses the
WebAssembly threads proposal's atomics, and runs each M but the first on a Web
Worker of its own, so the scheduler and the collector use every core the page is
given. No Go release has such a mode: [golang/go#28631](https://github.com/golang/go/issues/28631)
is open, and the only blocker it names, the proposal's phase, is long past, as
every current browser runs threads in a cross-origin isolated page. A Go
contributor's prototype of the same `GOWASM=threads`, on a branch
[golang/go#83098](https://github.com/golang/go/issues/83098) links, is not yet sent
for review. This one, made apart from it, is kept here to run vif on threads
until a release carries them
([todo](../../doc/todo.md#run-the-pages-goroutines-on-threads)).

Each directory holds the patch for the Go it was tested on and a `build-go.sh`
that builds that Go with it, on Linux or FreeBSD, as
[go-findfunctab](../go-findfunctab/README.md) does:

- `go1.27.5/`: for go.dev's 1.27.5 source, the Go `go.mod` names, so a vif built
  with it is the one stock Go builds but for its threads. Its script takes
  further patches after DEST, `wasm-findfunctab.patch` among them, and
  `patch-goroot.sh` adds the patch to a toolchain already built and installed.
- `go1.28-dev/`: for Go's master at the commit its script names, go1.28
  development, where the patch was made; and `wasm-stackcheck.patch`, the bug in
  Go it met, fixed alone with its test for upstream: a Wasm function with a frame
  of 1,442 bytes or more skips its stack check while a preemption is pending, and
  runs below its stack. Stock `js/wasm` fails the test; threads, which request
  preemptions from other threads, hit it at once.

Without `GOWASM=threads` the patched Go builds what stock Go does but for two
fixes: that stack check, and `mgetSpecific` finding a sole idle M (Upstream).

## How it runs

- m0, the thread that calls `run`, is the JavaScript thread: a goroutine on
  another thread that calls `syscall/js` moves to m0 for the call, as JavaScript
  values belong to m0's instance. m0 keeps P0, returns to the event loop when it
  has nothing to run, as a build without threads does, and another thread wakes
  it with `Atomics.waitAsync` when a goroutine waits for it.
- A call from JavaScript into Go is on record, its event read, before m0 can run
  another goroutine, and only the newest call's goroutine returns to JavaScript:
  the collector may stop m0 at any point between, and the two stacks unwind as
  one. m0 looks once more for what waits on P0 before it returns to the event
  loop, as no sysmon takes a P from it there.
- The other Ms run on Workers the host makes before the program starts
  (`Go.prepareThreads`, `wasm_exec_thread.js`), one fewer than the cores and four
  spare, and sleep on `memory.atomic.wait32`; one sleeps until the next timer.
- The module imports its memory, shared and up to 4 GiB; its data segments are
  passive and the first thread copies them in (`initmem`). Locks and notes are
  the futex ones Linux uses.
- `LockOSThread` stays a no-op and `GOMAXPROCS` stops at the threads made.
  `GOWASM=stackswitch` cannot be combined with it: a continuation lives in one
  instance's table, which threads do not share.

## Build

```sh
tool/go-wasmthreads/go1.27.5/build-go.sh    # into /usr/local/go, or the directory named
```

It bootstraps from the `go` on `PATH` (`GO` or `GOROOT_BOOTSTRAP` names another),
checks the source's SHA-256 and ends by running a threaded hello under Node. It
installs as [go-findfunctab](../go-findfunctab/README.md#linux)'s does, go.dev's
Go kept aside first.

By hand, the same is go.dev's `go1.27.5.src.tar.gz` unpacked, then
`patch -d go -p1 < tool/go-wasmthreads/go1.27.5/wasm-threads.patch` and
`cd go/src && ./make.bash` with `GOROOT_BOOTSTRAP` naming another Go 1.24.6 or
newer: a tree does not rebuild from itself.

## With go-findfunctab

The two patches change different files, so one go1.27.5 takes both, in either
order. From go.dev's source, `build-go.sh` applies each patch named after DEST
([from a clean slate](../go-wasm-patches.md)):

```sh
tool/go-wasmthreads/go1.27.5/build-go.sh /usr/local/go tool/go-findfunctab/wasm-findfunctab.patch
```

A toolchain [go-findfunctab](../go-findfunctab/README.md) built takes this patch
where it is installed, in two steps: patch its tree, then rebuild it from another
Go, as a copy of it kept aside, since a tree does not rebuild from itself:

```sh
patch -d <goroot> -p1 -N < tool/go-wasmthreads/go1.27.5/wasm-threads.patch
cd <goroot>/src && GOROOT_BOOTSTRAP=<another Go 1.24.6 or newer> ./make.bash
```

`patch-goroot.sh` takes both steps, after checking the tree is go1.27.5's, not
patched yet, and not its own bootstrap; with `sudo` where root owns the tree:

```sh
sudo GOROOT_BOOTSTRAP=/usr/local/go-backup tool/go-wasmthreads/go1.27.5/patch-goroot.sh /usr/local/go
```

A failed build leaves the tree patched and unbuilt: put the copy back. Either
way, each line below prints 1 once the toolchain carries both patches:

```sh
grep -c 'wasmThreads = true' "$(go env GOROOT)/src/runtime/os_js_threads.go"
grep -c 'the linker writes no' "$(go env GOROOT)/src/runtime/symtab.go"
```

## Use

```sh
GOOS=js GOARCH=wasm GOWASM=threads go build -o vif.wasm ./cmd/vif
```

- The page must be cross-origin isolated (`Cross-Origin-Opener-Policy` and
  `Cross-Origin-Embedder-Policy`), or it has no `SharedArrayBuffer`.
- m0 must run in a Worker, where `memory.atomic.wait32` may block, as the terminal
  module's `worker.js` runs it. That script compiles the module, has
  `go.prepareThreads(module, { workerURL: 'wasm_exec_thread.js', execURL: 'wasm_exec.js' })`
  make the threads, then instantiates it; the toolchain's `lib/wasm` holds
  `wasm_exec_thread.js` beside `wasm_exec.js`.
- Under Node, `go_js_wasm_exec` runs such a build (a `go test` too), with
  `GOWASMTHREADS` threads beside the main one, one fewer than the cores by
  default, as a page makes.

## Effect

Node 22 and headless Chromium, 4 vCPUs, three Workers beside m0 but where named,
on go1.28-dev but where go1.27.5 is named:

```text
                                      one thread    four threads
sha256, 4 goroutines, Node              1,404 ms         372 ms
sha256, 4 goroutines, Node, go1.27.5    1,020 ms         310 ms
sha256, 4 goroutines, Chromium          1,377 ms         252 ms
alloc and collect, 4 goroutines, Node   2,382 ms       1,212 ms

vif -headless -bot 1 -games 4, Node, rounds of 36,001 ticks in 125 s
  go1.28-dev: stock 2, GOWASM=threads 16 (stock playing one game: 4)
  go1.27.5:   stock 0, GOWASM=threads 8 and 16 in two runs (one game: 3)

vif's page at 1080p, four bots watched, Chromium, 20 s   fps    worst gap
  stock                                              2.9-3.6    1.3-1.6 s
  GOWASM=threads, one Worker beside m0               4.2-4.4    0.6-0.8 s
  GOWASM=threads, three Workers                      1.8-4.2    0.6-3.8 s
  go1.27.5 stock                                     3.3-3.9    0.9-1.4 s
  go1.27.5 GOWASM=threads, one Worker beside m0      4.6-6.3    0.7 s
```

The page draws on software GL there, which takes its own cores: three Workers
starve it, and the stock build's Worker idles 76% of the time. One goroutine
alone loses little: sha256 takes the same time, an atomic add up to twice as
long, a mutex 30% and a channel handoff 40% longer. `vif.wasm` grows 4.0%,
36,790,294 to 38,261,051 bytes, and on go1.27.5 3.9%, 38,165,974 to 39,637,752.

## Gaps

- Preemption is cooperative and sysmon stays off: a loop with no call holds a
  stop of the world, as on every Wasm build
  ([golang/go#71134](https://github.com/golang/go/issues/71134)), now with other
  threads waiting on it, and nothing takes a P from a goroutine that runs long.
- P0 is m0's, which runs other goroutines only between its own: while it waits
  in the browser the rest share the other Ps. Goroutines that spin until all of
  `GOMAXPROCS` run at once wait forever, as `runtime`'s
  `TestGoroutineParallelism` does.
- Workers are made once, before the program, and each idle one holds its
  instance: with all in use, a P that needs a thread waits for one to go idle. A
  browser cannot start one while the thread asking is busy, so making them on
  demand needs m0's event loop. One a core is too many where the page renders in
  software, as the figures above show.
- Host functions a `//go:wasmimport` names, `syscall/js`'s aside, run on the
  thread that calls them, and a `//go:wasmexport` called on a Worker fails, as
  `syscall/js`'s `TestWasmExport` does.
- Atomics stay function calls: intrinsics that emit them inline
  ([golang/go#83098](https://github.com/golang/go/issues/83098)) would recover most
  of the single-thread cost above.
- `memmove` is `memory.copy`, which may tear a pointer the collector reads
  concurrently: the spec orders no copy's bytes.
- A JavaScript callback that blocks holds the event loop, as without threads,
  while m0 sleeps instead of running other goroutines, and each run of
  `syscall/js` calls from another thread pays a move to m0.
- No `wasip1`: WASI's thread spawning is legacy, superseded by the
  shared-everything threads proposal, still at phase 1.

## Check

On go1.27.5 and go1.28-dev alike, each package below passes `go test -short`
under `GOWASM=threads` with three threads: `bufio`, `bytes`, `compress/flate`, `container/list`, `context`,
`crypto/aes`, `crypto/sha256`, `encoding/base64`, `encoding/binary`,
`encoding/json`, `errors`, `fmt`, `hash/crc32`, `internal/runtime/atomic`, `io`,
`maps`, `math`, `math/big`, `math/rand/v2`, `net/http`, `os`, `path/filepath`,
`reflect`, `regexp`, `runtime/debug`, `slices`, `sort`, `strconv`, `strings`,
`sync`, `sync/atomic`, `text/template`, `time`, `unicode/utf8`, and `syscall/js`
but `TestWasmExport`. In `runtime`, `TestGoroutineParallelism` waits forever, as
Gaps says, `TestProfBufWakeup` looks for the reader in js's single-thread wait
where threads block it in a system call, as Linux does, and `TestSizeof` wants the
`g` the patch makes 8 bytes longer.

`TestCallsWhileCollecting`, which the patch adds to `syscall/js`, holds each call
from JavaScript to its place while a collector stops the world. What breaks there
breaks in some runs alone: `-count=20`, and once more with `GOWASMTHREADS=1`.

```sh
grep -c 'wasmThreads = true' "$(go env GOROOT)/src/runtime/os_js_threads.go"    # 1
go env GOTOOLCHAIN                                                              # local
cd "$(go env GOROOT)/src"
env -i PATH="$(go env GOROOT)/bin:$(go env GOROOT)/lib/wasm:$PATH" HOME="$HOME" \
	GOOS=js GOARCH=wasm GOWASM=threads go test -short -skip TestWasmExport syscall/js sync sync/atomic os time
```

## Upstream

- `go1.28-dev/wasm-stackcheck.patch` is a fix on its own, with a test that fails
  on stock `js/wasm`: a CL against master. The prototype upstream carries the same fix,
  widening the compare to 64 bits, inside its threads change; either fix landing
  alone serves both.
- `mgetSpecific` misses an M that is alone on the idle list: its node has no
  neighbors either way. `procresize` falls back to `mget`, so only code that must
  wake one M, as this patch's m0, sees it; the fix is one more compare.
- The two prototypes differ where a goroutine on another thread calls
  `syscall/js`: here it moves to m0 for the call, there the host carries the call
  to the JavaScript thread while the goroutine waits in a system call. Moving
  costs one handoff for a run of calls, as a frame's post makes; carrying costs a
  round trip a call. vif's numbers above are this patch's, to weigh both on.
- The atomics as intrinsics ([golang/go#83098](https://github.com/golang/go/issues/83098))
  are for builds without threads; with threads they would emit the instructions
  this patch calls.
- Once a Go release carries threads, delete this directory with its todo item.
