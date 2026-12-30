# Build Profiles and Platform Boundaries

vif has two independent kinds of variation:

- a **runtime mode** chooses how one process runs: interactive play, replay,
  authored script, caller-driven headless simulation, or dedicated server;
- a **build profile** chooses which host capabilities exist in the binary at all.

Keeping those choices separate matters. `ModeServer` avoids initializing a
presentation, renderer, or audio service at runtime, while the `vif_headless` build
also removes their constructors and implementations from the dependency graph.
The same simulation can therefore run in a full client and a dedicated server
without presentation becoming part of multiplayer identity.

This document records the current profile contract, what each supported platform
can actually do, how a browser joins a session, the extension seam for
downloadable content, and how the desktop window, the browser page and Android
host the game.

## 1. Current build profiles

| Profile | Tags or target | Presentation | Audio | Raw socket sessions | Logging | Intended use |
|---|---|---|---|---|---|---|
| Full native | `make release` | Terminal renderer; on Linux, FreeBSD and Windows the desktop window too, which `-g` opens | Included: the build's own speakers, else a player by name (§8) | Yes | Included | Linux/FreeBSD client or manually run host |
| Audio-free native | `vif_noaudio` | Terminal renderer | Omitted | Yes | Included unless `novlog` | Platforms or packages that do not ship audio |
| Dedicated server | `make headless` / `vif_headless` | Omitted | Omitted | Yes | Included unless `novlog` | `-serve`, headless scripts, containers |
| Browser | `make wasm` / `GOOS=js GOARCH=wasm` | Page: a WebGL canvas drawn from cell frames (`terminal.Page`) | Page: an AudioWorklet fed from the Worker | No | Stub | Solo play, or a session joined over its `wss://` route |
| Chrome extension | `make extension`: the `make wasm` bundle, packed | The page, in a tab of its own | The page's | No | Stub | The browser build installed in Chrome: solo play offline, or a session joined at the site once the player allows it (§5) |
| Desktop window | `make gui` / `vif_gui`: the full native binary opening the window by default; `make cli` / `vif_nogui` leaves the window out | Window (`terminal/window`): Xlib, EGL, GLES 2 or desktop OpenGL loaded at run time; on Windows a Win32 window GDI copies the rows a frame changed to | Included, as the full native build's; WASAPI's on Windows | Yes | Included | A desktop entry, or a machine with no X libraries to load or none purego builds for (Termux); cgo stays off either way |
| Android | `make android` (`android/`, its own module) | `SurfaceView`, a Canvas cell drawer | `AudioTrack` | Yes | Included | A phone or tablet, the game in-process through `gomobile bind` |
| Steam depot | `make steam-linux`, `make steam-windows` | The desktop window, by default | Included | Yes | Included | The `vif_gui` build for linux/amd64 or windows/amd64 with the wad beside its `bin/`, as Steam installs it ([Packaging §9](packaging.md#9-steam)) |
| Windows window | `make windows-gui`, `make windows-package` / `vif_gui`, linked `-H=windowsgui` | The desktop window alone: a program with no console has no terminal | Included: the window's own speakers, through WASAPI | Yes | Included | The `windows/amd64` zip and Steam depot, `bin\vif.exe` with the wad beside its `bin\` (§4) |
| Windows terminal | `make windows`, and `make windows-package` as `bin\vif-cli.exe` / `vif_nogui` | Terminal renderer | Included: the build's own speakers, through WASAPI | Yes | Included | The `windows/amd64` zip's `bin\vif-cli.exe`, a console program for Windows Terminal or Windows 11's own console (§4) |

`novlog` is orthogonal to the other profiles. `vif_headless` implies no audio;
`vif_noaudio` removes audio while retaining terminal presentation. The browser
build keeps the audio implementation: the mixer streams to the page as a host's
speakers (§8), so `vif_noaudio` on a wasm build is a choice, not a requirement.

The useful commands are:

```bash
make release                 # bin/vif
make nolog                   # bin/vif without the logger
make headless                # bin/vif-headless
make gui                     # bin/vif-gui, the window by default
make cli                     # bin/vif-cli, no window
make steam-linux             # bin/steam/linux, the Steam depot
make steam-windows           # bin/steam/windows, the same around bin\vif.exe
make android                 # bin/vif-debug-arm64.apk and -x86_64.apk, from android/
make wasm                    # web/vif.wasm and the page's scripts
make extension               # bin/vif-chrome to load unpacked, bin/vif-chrome.zip for the store
make windows                 # bin/vif.exe, the terminal alone
make windows-gui             # bin/vif-gui.exe, the window alone
make windows-package         # bin/vif-windows-amd64, as a release's zip holds it
make windows-package WINDOWS_ARCH=386  # bin/vif-windows-386, the same for 32-bit Windows

go build -tags=vif_noaudio ./cmd/vif
go build -tags='vif_headless novlog' ./cmd/vif
```

The dedicated binary deliberately refuses presenting modes. Its normal entry is
`vif-headless -serve <address>`; an unpresented `-script`, a `-headless` bot run
and `-replay -headless` verification are also valid. This turns
an accidental attempt to run interactive play from a server artifact into an
early configuration error rather than a nil terminal failure.

## 2. Composition boundary

The build split follows capabilities rather than operating-system names:

| Capability | Build-specific seam | What stays common |
|---|---|---|
| Presentation | `internal/app/presentation_*`, generated `manifest/render_gen.go`, the host's `Presentation` or the terminal service | World, systems, semantic input, scheduler |
| Audio | `internal/app/audio*`, `internal/app/internal/config/audio*` (`Mode.Audio`), `engine/resource_*audio.go`, audio service/systems, generated audio builder | Event payload identifiers in `lixenwraith/audio/model` |
| Socket network | `internal/app/network_*` | Network protocol and simulation-facing `engine.NetworkPort` |
| Logging | existing `internal/vlog` build variants | Call sites and status collection |
| Resources | `engine.FileProvider` and `ContentProvider` | Parsed config/content models |

`App` embeds a build-specific presentation state. The presenting variant owns the
run's `Presentation`, the host's or else the terminal (§8), and the render
orchestrator; the headless variant is empty. Renderer construction is generated
into its own `!vif_headless` file, so the dedicated build does not compile
`internal/render` or `internal/render/renderer` merely to leave their values
unused.

Audio follows the same shape. Mixer, synthesis, backend, service, configuration,
and full audio systems compile only when audio is available. Protocol and event
payloads use `lixenwraith/audio/model`, a small package containing stable
identifiers but no mixer, backend, filesystem, or synthesis dependency. The audio-free generated
builder installs tiny event sinks under the same `audio` and `music` system names.
They consume local audio events and publish the unavailable status without linking
the engine, preserving event telemetry and runtime system controls.

The authoritative manifest still declares the two local audio systems. They have
no simulation writes, and the manifest fingerprint deliberately ignores the
local build capability just as it ignores renderers. A full terminal guest and a
headless host therefore retain the same simulation identity. A future optional
system that changes shared or player simulation state must **not** use this local
capability mechanism; it must remain in every session participant or become part
of the negotiated simulation identity.

### What headless still carries

The dedicated build removes renderer and audio packages and keeps the terminal
module's value types, which semantic input bindings, color configuration,
wall/image cells, crash recovery, some simulation resources and `internal/pattern`
use. They are the renderer-neutral vocabulary every host speaks (§8), so the build
carries them by decision. Build constraints guard adapters and constructors, not
gameplay code by platform.

## 3. Reference artifact measurements

Measured on 2026-12-17 with Go 1.27.5 and the release workflow's flags:
`CGO_ENABLED=0`, `-trimpath`, `-ldflags='-s -w'`, `linux/amd64` for the native
profiles, and compressed with `gzip -9` and `brotli -q 11`. They are not release
budgets; toolchain and source changes move them.

```text
Artifact                                       Bytes     MiB  Against full
Full native, and vif_gui                  25,932,039   24.73  baseline
vif_nogui native                          25,591,968   24.41  1.31% smaller
vif_noaudio native                        25,145,607   23.98  3.03% smaller
vif_headless native                       23,335,072   22.25  10.01% smaller
Windows window (vif_gui, amd64)           26,402,304   25.18
Windows terminal (vif_nogui, amd64)       26,156,032   24.94
Browser (js/wasm)                         38,016,423   36.26
Browser under gzip -9                      8,081,666    7.71
Browser under brotli 11                    5,517,373    5.26
```

The browser build is the largest: Go's Wasm code is about 2.4 times its `amd64`
code for the same function, and the linker's function lookup table
(`runtime.findfunctab`) costs 320 bytes a function on Wasm, 4.96 MB of this file
against 61 KB of the native one. It leaves out what no page can use: the probe's
HTTP endpoint, a door's certificate and dial pinning, the profilers' timed
captures, the local network's discovery, and Go's HTTP client, a site's requests
going through the page's `fetch` (§5). That took it from 42,475,665 bytes,
9,034,991 under gzip and 6,209,331 under brotli, to 36,167,576, 7,659,464 and
5,232,869 on 2026-12-03. It keeps the host side, `Listen` and admission among it,
for a page that hosts through the router
([todo](todo.md#host-a-routed-game-from-a-page)); cutting `Listen` saved nothing.
A build tag leaves out what an import would link (`net/http` behind `pkg/fetch`,
`internal/probe`), and a constant tested before the call leaves out the rest
(`buildDialsTCP`, `paths.ExternalFiles`); a function held in a package-level map
is linked whatever guards its call, so `:debug`'s timed captures start through a
switch.

Measured and not taken: building without inlining (`-gcflags=all=-l`) is 15%
smaller under brotli and ticks 1.55 times slower; `wasm-opt -Oz` saves nothing
once compressed; the `GOWASM` options change nothing. A toolchain that drops the
lookup table ([go-findfunctab](../tool/go-findfunctab/README.md)) builds
33,060,799 bytes, 7,916,907 under gzip and 5,425,630 under brotli
([todo](todo.md#drop-gos-function-lookup-table-from-wasm-builds)), and TinyGo
15.9 MB ([todo](todo.md#build-the-page-with-tinygo)).

Size is the visible result, not the primary invariant. The stronger checks are
that this command prints no renderer or audio-engine package:

```bash
go list -deps -tags=vif_headless ./cmd/vif \
  | grep -E 'internal/render|render/renderer|lixenwraith/audio$'
```

It should produce no output: the audio module's `model` package alone stays. The
container is one static binary in `scratch`; its exact layer size should be
measured for each release.

A binary names the modules it links: `go version -m <binary>` for ELF and PE, and
`grep -a -o` of its `dep` lines for `vif.wasm`; the headers of the `NOTICES`
beside it are the same list. Its size is read by package from `go tool nm -size`,
which reads nothing in a binary linked with `-s`, as the flags above link every
artifact and `bindGo` the Android library (`-s -w`): build or bind with
`-ldflags=-w` for that. A generic over component structs compiles once per
component, and each copy's name spells the struct's fields, costing a third as
much as its code.

## 4. Platform matrix

| Target | Current support | Important constraints |
|---|---|---|
| Linux | Developed and tested | Full audio backend discovery, Unix terminal/crash handling, TCP sessions, dedicated image |
| FreeBSD | Tested native target | Unix behavior and optional OSS `/dev/dsp` |
| Windows amd64 | Tested native target: the window and terminal builds, on Windows 11 and under Wine; Windows 10 and the device checks are owed ([todo](todo.md#check-the-windows-builds-on-windows-10-and-across-devices)) | `CGO_ENABLED=0` and no purego, `golang.org/x/sys/windows` alone; the zip holds both builds, the Steam depot the window's |
| Android | An APK in every nightly and release ([android/README.md](../android/README.md)) | `android/`, its own module: `gomobile bind` around `app.Run`, a `SurfaceView` Canvas drawer over `terminal/android`'s view and `AudioTrack` (§8); the wad as the system root |
| `js/wasm` | Solo play, session join and spectating; a hidden tab leaves after the away window, two minutes, and joins again on return (§5) | The page draws the cell grid on a WebGL canvas, plays the mixer's PCM and keeps `[play]` and what its bots learned in its storage (`terminal.Page`, `web/vif.js`); no filesystem discovery, process execution, logging sink, raw sockets or nearby games ([Multiplayer §5.7](multi-player.md#57-games-on-the-local-network)), each `unavailable in a browser` where a command asks. A session is joined over a browser WebSocket (§5), never a socket |
| Chrome extension | A zip in every nightly and release ([Packaging §8](packaging.md#8-chrome-web-store)) | The `js/wasm` bundle byte for byte, so that row holds; what an extension's origin changes is in §5 |
| Other 64-bit native Go targets | No support claim | May compile through generic files, but are not in the verification matrix |
| 32-bit targets | `linux/386` and `linux/arm` (ARMv7) as the terminal build alone and `windows/386` as both builds, in every nightly and release; CI vets and tests the terminal build on 386, the Windows builds play under Wine, sound included, and a journal recorded on amd64 replays on 386 and arm with every digest reproduced | `terminal/window` reads X11 as 64-bit systems lay it out, so a 32-bit Linux or FreeBSD build is `vif_nogui`, static (`make cli`), as FreeBSD's must be anyway, purego having no 32-bit port there; `mips` and `mipsle` stop in the terminal module. A whole number past 2^31−1 in a scenario, a command or a bot graph is refused there where a 64-bit build takes it |

A text console (Linux's or FreeBSD vt's, 256 colors, `Config.TextConsole`) draws
with fonts that lack the half blocks, so the small splash face, which packs two
pixel rows a cell everywhere else, is drawn there a cell a pixel: the same glyphs,
twelve cells tall instead of six ([Rendering §7](rendering.md#7-layer-inventory)).

A Neovim terminal buffer ([vif.nvim](https://github.com/lixenwraith/vif.nvim),
Neovim 0.11 and later) plays the terminal build with three differences its
terminal forces. It shows 24-bit color only with `termguicolors`, which the
environment does not say, a terminal's own variables passing through Neovim, so
the plugin starts the game with `-color true` or `-color 256`. It passes on no key
release while confirming every key protocol flag the game pushes, so the terminal
module reports releases there and a held key is a run of taps whose notice never
shows ([todo](todo.md#tell-a-neovim-player-their-keys-tap)). And it passes on the
pointer moving with no button down only under Neovim's `mousemoveevent`, so the
cursor follows the pointer only then. The picture keeps the terminal's rate: of
the 60 frames a second the game draws at 120x40, the 20.5 that change all reach
the screen in Neovim 0.11.7 and 0.12.6 as in Alacritty alone, on `fighter` and on
`td`.

The About overlay's `notices` row names `NOTICES`, which travels with every
build: beside the binary in an archive, under `share/licenses/vif/` once
installed, beside the page, and on Android as an asset in the APK, which the app
shows no way to open.

On Windows the release is the window build (`make windows-package`, the zip, and
`make steam-windows`, the depot): `bin\vif.exe` with the wad beside its `bin\`,
which it finds as a checkout's ([Filesystem layout §3](filesystem-layout.md)), so
the folder plays where it is unzipped. It is linked with no console
(`-H=windowsgui`), and a program with no console has no terminal: `-cli` and
`-g=false` are refused there (`cmd/vif/gui_windows.go`). Started from a console it
takes that one (`AttachConsole`) and prints there, `-h`, `-version` and `-check`
among it; started from Explorer or Steam, which have none, it shows why it ended
in a message box, a refused flag as much as a window that did not open. The
window is `terminal/window`'s Win32 host (§8): keys arrive with their releases,
the cell follows the display's scale, and sound is the window's own speakers.

The terminal build (`make windows`), which the zip carries beside the window's as
`bin\vif-cli.exe`, is a console program: it leaves the window out and plays
through the same WASAPI speakers and reads the same wad. It plays in Windows
Terminal, Windows 11's default terminal, whose console host forwards the game's
request for mouse reports and, from 1.22, passes its output through as written,
and in Windows 11's own console, the mouse working there too. Windows 10's own
console host, the ConPTY Alacritty uses unless a `conpty.dll` and
`OpenConsole.exe` from Windows Terminal lie beside `alacritty.exe` (Alacritty
0.13+), causes two known issues; Windows 10 is past its end of support, so they
leave with it:

- **The mouse does nothing.** The console is read as VT input, where a click
  arrives only if the console host forwards the request for mouse reports to
  the terminal; Windows 10's does not, as played there.
- **Status bar cells flicker on redraw.** Windows 10's console host repaints its
  own copy of the screen on its own schedule, the likely cause; the terminal
  module sends each frame as one synchronized update (DEC mode 2026) with the
  cursor hidden again at the top left, which a host passing output through
  delivers whole.

A Windows console reports no key releases, Windows Terminal included, so a held
key there is a run of taps. On Windows a `-passphrase-file` is read with no check of
who else may read it: a file mode there says nothing of other users, and the owner
check is Unix's alone.

The simulation uses `float64` and live sessions include concurrent scheduling.
Different targets are not promised bit-exact lockstep even when their manifest
fingerprints agree. The fingerprint rejects known simulation-shape differences;
authoritative correction remains the live convergence mechanism.

## 5. Browser networking

### What a browser joins with

The game protocol is a framed byte stream, and a browser has exactly one
bidirectional byte stream: a WebSocket. It has no arbitrary socket, and `js/wasm`'s
`net` package is a fake networking surface rather than a way around that. So the
browser build dials the session's WebSocket route and wraps the browser's
`WebSocket` object, opened in the program's Worker, as a `net.Conn` — reads block
on arriving binary messages, writes send one encoded frame each, and deadlines and
closure behave as the transport already expects. `network.Dial` is the only seam;
everything above it, including `SocketPort`, the handshake, the fences and the
snapshot assembly, is the code a native client runs.

That is why message boundaries need not be frame boundaries. `Decode` reads with
`io.ReadFull` from a stream, so a receiver reassembles whatever chunking the path
produced, exactly as it does from TCP. The inbound queue is bounded in messages
(`wsQueueMessages`) and in bytes (`wsQueueBytes`): a browser offers a receiver no
backpressure, so the link is closed rather than left growing the tab's heap. A native
build dials the same
route with `pkg/websocket`, whose `Conn` has the same shape: a byte stream across
messages, one frame per write, deadlines passed to the socket.

The browser is refused `-host` and `-serve` before initialization, because it can
bind nothing, and a `-join` or `:join` naming a `host:port`, because it can dial no
socket. A browser guest never declares a port, even in a migrate session, and
`:takeover` is refused there as `:relay` is, and `:domain`, which names what a
host shows.

A site's requests go the page's way too: the router's session request, the listing
a failed join reads its links from, an account's calls and a scenario named by URL
are each one `pkg/fetch` exchange, bounded in bytes and time, through the page's
own `fetch` in a browser and `net/http` natively, so the browser build links no
HTTP client of Go's (§3). A request that carries a body or a sign-in, or is no GET,
follows no redirect: natively the redirect is its answer, and in a page, which is
shown none, the exchange fails. A bare GET is sent on, natively ten requests at most
and never from https to http.

### What the browser adds to a link

The Go program runs in a Worker (terminal's `worker.js`), so the page's drawing never holds
it, but it runs on one thread with no preemption: Go returns to the browser only
when every goroutine is idle, and a socket message is a browser event. A toolchain
with threads ([go-wasmthreads](../tool/go-wasmthreads/README.md)) runs the other
goroutines on Workers of their own and returns this one to the browser sooner. An arriving
epoch or echo therefore waits for the tick, frame or correction install in progress,
and a busy world adds latency a native client does not pay. A link's writer flushes
at once rather than lingering for a burst, because a browser timer is clamped to
4 ms or coarser. Measured against a local host on 2026-09-29, round trip as the
host reads it:

| Guest | `fighter` at 120x40 | `td` at 500x250 |
|---|---|---|
| native terminal | 5 ms | 5 ms |
| browser, headless Chromium, 1080p | 3–4 ms | 80–500 ms, the Worker at 100% of a core |

### A hidden tab

While the page is hidden the Go program draws nothing (`pageHidden`); its tick, its
socket and its probe answers carry on in the Worker for as long as the browser runs
it, so the other players see an idle participant. On return the page is handed the
whole screen once. Drawing on would hold frames behind the page's throttled timers;
the host hands the page one at a time, so even then one waits, never a backlog to
replay.

A joined page hidden for the away window (`AWAY_MS` in `web/vif.js`, held to
`parameter.SessionAwayWindow` by a Go test) leaves: the page ends its Worker, the session sees the link close and the cursor
waits as a Wraith ([Multiplayer §5.4](multi-player.md#54-wraiths)), dismissed after
`WraithTimeout`, so a session nobody else plays empties and ends on its grace. Shown
again after that long hidden, the page reloads, which joins with the tab's key, its
place while that still waits and a new one after; a shorter absence costs the others
nothing and resumes where it was. A browser that freezes the tab instead, as Chrome
may under its energy or memory saving and mobile browsers readily do, stops the
Worker, so nothing reads the socket: the session drops the participant after
`NetworkLinkDeadAfter` (5 s) of silence, as it drops any silent peer, and on return
the Worker redials its host under its key ([Multiplayer §5.1](multi-player.md#51-succession))
and takes its place back while the Wraith waits; a tab frozen past the away window
reloads as a hidden one does. A page that only spectates
(`?arg=-spectate=<link>`) leaves after the same window: it holds no place to keep,
and a forgotten tab would hold an audience place and its feed's bytes for nothing. Shown again after
that, it reloads and spectates anew
([Multiplayer §5.8](multi-player.md#58-watching-a-session)).

### Where WebSocket is spoken

In `pkg/websocket`: one minimal RFC 6455 implementation on the standard library,
shared by `vif`'s native client and `vif-router`, which terminates the browser
route and splices raw TCP to the pod's game port as its front door does. The pod
keeps its framed TCP listener, so ordered delivery, frame bounds, queue bounds,
closure and backpressure are unchanged. It speaks the version-13 upgrade, binary
data, ping, pong and close; text, extensions and subprotocols are refused, masking
is enforced by role, and `TCP_NODELAY` is set on every socket it owns.

| Option | Decision |
|---|---|
| **Chosen — hand-written, terminated in `vif-router`.** | The objection was new parsing surface on the public route; the answer is a small reader whose memory is bounded whatever a length claims, fuzzed at the frame reader and both handshake parsers. The router already carries every proxied player's bytes; for a browser it also unmasks and frames them, which costs microseconds (fleet §9). |
| A bridge process in the session pod. | An image, a container and a hop per session, and a socket whose latency this repository does not control: one without `TCP_NODELAY` holds each frame toward the player until the last is acknowledged, tens of milliseconds a frame. |
| A WebSocket listener in `vif -serve`, behind the router's proxy. | Keeps the router's hop and moves the `Origin` check into every pod. The listener exists for one binary on a LAN, a terminal that hosts for pages, or a test (below); the fleet does not use it. |
| A third-party package. | `net/http` has no WebSocket handler, `golang.org/x/net/websocket` is deprecated, and a maintained package is a network-facing dependency on the path every player takes. |
| The API server's `pods/portforward`. | A shell-equivalent grant, and it needs the same client. |
| An ingress controller. | None translates WebSocket to a raw TCP backend. |
| WebTransport. | Its advantages do not yet justify an HTTP/3 server and ingress. |
| A WebRTC data channel. | ICE, signaling and TURN solve a peer-to-peer problem an authoritative host does not have. |

`vif -host ws://:7777` or `-serve ws://:7777` serves a session over WebSocket from
one binary, one protocol per listener and as many listeners as `-host` names:
`-host :7777,wss://:7778` takes terminals at the first door and pages at the
second, one session behind both. The upgrade feeds the TCP accept loop, so the
handshake budget and per-address admission apply unchanged, and what waits at the
door before it is bounded too
([Services §7](services-and-networking.md#7-transport-roles-and-lifecycle)). It answers
on any path and checks no `Origin`: it grants nothing ambient a foreign page could
borrow.
`-join ws://host:7777/<name>` joins it from a terminal or a page served over plain
http. A page served over https opens only `wss://`, so a terminal that hosts for
one binds a `wss://` door and serves the certificate `-cert` and `-key` name, or one
`-selfsign` makes for the run, as does `:host wss://:7778` in a run started with
either; the dialing browser must trust that certificate (one a public authority
issued for the host's name, or a self-signed one the player's browser was told to
trust by opening `https://host:7778` once, which the door answers with a line saying
so), and its page's `connect-src` must allow the host's origin. A page cannot pin
the certificate instead: that takes WebTransport's `serverCertificateHashes`,
which the route does not speak, so a page joins a player's self-signed door over
the site unless its browser was told to trust it. A terminal joins it with
`-join wss://host:7778/<name>`: a certificate the system's roots vouch for, or a
self-signed one taken as it is, encrypted and naming nobody, open to a man in the
middle unless a passphrase bound to that door's certificate rules one out
([Auth and session design §3.5](auth-session-design.md#35-passphrase-doors)); `-ca`
names an issuer's PEM file or pins the certificate's own fingerprint, `sha256:<hex>`, which
the host prints at startup and `:session` reads, for a player who wants that
authentication now.

`network.AdmissionLimiter` is per address, and the pod sees browsers at the node's
address, as it sees front-door players, so per-player admission is the
router's: one budget per address over both routes, keyed on the front door's
socket address and on the address the edge writes into `-client-address-header`
([fleet §4](kubernetes-fleet.md#4-security-posture)).

### The public route

```mermaid
flowchart LR
    Browser["Browser WASM"] -->|"wss://"| Nginx["Site nginx, TLS"]
    Nginx -->|"Upgrade"| Router["vif-router"]
    Router -->|"payload, TCP 7777"| Pod["vif -serve"]
```

`wss://<site>/vif/ws/<session-id>`. The session identifier is a routing key, not a
secret. The site's nginx terminates TLS and forwards `Upgrade` without interpreting
a frame. The router checks the method, the identifier's syntax, that the request
is an upgrade and that its `Origin` is one `-web-origin` lists before it answers
the upgrade. The first origin listed is the site's: `ws_url` is built from it and
its page alone signs in by its cookie. One listed after it, as the Chrome
extension's `chrome-extension://<id>`, is placed as a dial that shows no sign-in
([Auth and session design §3.6](auth-session-design.md#36-admission-tickets-and-accounts)).
The address's join
budget, the session's liveness and readiness in reconciled Kubernetes state and its
own per-session ceiling follow in the stream, as the front door's do, so a page reads
why it was refused; it never accepts an upstream a caller named.

For a page served over HTTPS the endpoint must be `wss://`: browsers block
`ws://` as active mixed content. The route is same-origin with the page, so a
`connect-src 'self'` policy permits it; a terminal's own `wss://` door is another
origin, which that policy must name (`connect-src 'self' wss:`) before the page can
join it. Ordinary CORS headers are not a substitute for the `Origin` check. A browser's
admission credentials are the router's ticket, minted in the exchange it runs on the
upgrade, and, signed in, the `vif_sign_in` cookie that upgrade carries
([Auth and session design §3.6](auth-session-design.md#36-admission-tickets-and-accounts)).

Native clients use raw TCP through the router's front door
([fleet §9](kubernetes-fleet.md#9-the-session-routes)), or this route where a
network blocks it; a native client's `Origin` is the URL's own.
The router owns routing and admission as well as allocation; keep those duties
behind explicit interfaces so the process can be renamed or split without moving
Kubernetes lifecycle code into the game.

### The Chrome extension

`make extension` packs the bundle `make wasm` built, byte for byte, as a Manifest
V3 extension ([Packaging §8](packaging.md#8-chrome-web-store)). Its toolbar
button opens the page in a tab, or returns to the tab that has it. The page plays
with no network and keeps `[play]`, its places and what its bots learned in the
extension's own storage, apart from the site's. Three things differ from the
site's page, each forced by the page's origin being `chrome-extension://<id>`:

- **Its address is nobody else's.** The share button copies the site's page with
  this page's arguments (`data-share`, §6). As on the site it shows only behind a
  game the page's address names, which nothing in the extension opens yet
  ([todo](todo.md#list-the-sites-games-in-the-extension)).
- **The site is another origin.** A request to it, a site join's create, a link
  looked up in its list, an account command, is CORS's to refuse until the
  extension holds the host permission its manifest leaves optional. The program's
  thread asks the page before each such request (`extension-worker.js`, the Worker
  `data-worker` names, in front of `worker.js`), and the page (`extension.js`)
  asks the player: Chrome's prompt, inside the key press or click that made the
  request, or after a window of the page's own where that gesture is more than a
  few seconds old. Refused, the request fails with `reaching <site> was not
  allowed; try again and choose Allow`, on the status line or the exit screen,
  nothing is sent, and the game plays on. Allowed, Chrome keeps it.
- **A join carries no sign-in.** A `ws(s)://` join asks nothing of Chrome: its
  upgrade carries the extension's `Origin`, which the router answers once
  `-web-origin` lists it and otherwise refuses, which a page reads as a
  connection that failed. The router reads no cookie from a listed origin and
  Chrome sends none on that upgrade, so a signed-in player joins unnamed
  ([todo](todo.md#sign-in-from-the-extension)).

A release reaches the extension's players after the store's review, not at the
deploy ([Packaging §8](packaging.md#8-chrome-web-store)).

## 6. Browser launch arguments

Go's browser support accepts an argument vector through `Go.argv` in
`wasm_exec.js`. `web/vif.js` builds it from two page-controlled sources and hands
it to `TerminalPage.open` as `argv`, which terminal's worker hands to the program:

1. `window.VIF_ARGS`, set before the terminal script loads;
2. repeated `arg` query parameters.

`web/` after `make wasm` is the launcher, and it is copied to a deployment as it
stands: the page, its stylesheet, its `fonts/` and the AudioWorklet, and what the
Makefile writes there: `vif.wasm` and `wasm_exec.js` from one Go, `NOTICES`, and
the two scripts no commit holds, `terminal.js` (the terminal module's
`web/page.js`, qr's `web/qr.js`, then `web/vif.js`, vif's part) and `worker.js`
(the terminal module's), of the versions `go.mod` names (`make page`). A deployment needs no `vif.js`, and one
that edits any of the rest has forked the launcher, the fork only visible the next
time one side changes.

The page's own text is lixen.com's text face, Hack Proportional in the site's two
files, drawn at 90% of its size as the site draws it: the stylesheet takes them from
`/fonts/` on the page's site, then from `fonts/` beside the page, which
`web/fonts/` holds with their license, so no deployment fetches a font from
elsewhere, and one that serves neither shows the system's sans-serif.

A deployment that publishes the files under other names, as content-hashed ones
for long caching, names them on the `terminal.js` script element instead of
editing a script: `data-wasm` for `vif.wasm`, `data-worker` for `worker.js`,
`data-exec` for `wasm_exec.js` and `data-audio` for `audio-worklet.js`. Each one
unnamed is the file beside the page. `data-share` names the page a shared link
opens, for a copy of the page others cannot open by its own address, as the
extension's.

```html
<script src="/vif/wasm/terminal.4f1c….js" data-wasm="/vif/vif.9a2e….wasm"
        data-worker="/vif/wasm/worker.07bd….js" data-exec="/js/wasm_exec.0c94….js"
        data-audio="/vif/wasm/audio-worklet.5b3a….js"></script>
```

```html
<script src="vif-config.js"></script>
<script src="terminal.js"></script>
```

```javascript
// vif-config.js
window.VIF_ARGS = ['-d', '-seed=42'];
```

```text
https://<site>/vif/wasm/?arg=-d&arg=-seed%3D42
```

The launcher accepts at most 64 arguments of at most 1,024 characters each.
Arguments are configuration, not a content transport. Query values appear in
browser history, logs, and sometimes referrers, so secrets and substantial payloads
do not belong there. A path supplied through `-s`, `-f`, or another file flag also
does not make that file exist in the browser filesystem; `-s` takes a web link
instead (`?arg=-s=https://<site>/<dir>/td/`), whose files the Worker fetches as
the run starts, from the page's own site, which is all `connect-src 'self'` admits;
the start screen counts the files and bytes as they arrive (`Options.Progress`, the
bridge's `fetch`). The site's lobby opens each scenario's Solo this way.

The page passes `-join=wss://<site>/vif/ws/<session-id>` through this bridge; typing
`:join <that link>` in a running solo game does the same without a reload. A
`ws://` or `wss://` target is dialed whole, and its last path segment is the name
sent first, as a `vif://` link's is. An `http(s)://` site creates a session, and the
page joins the WebSocket route the site answers with; a session's `vif://` or
`vifs://` link joins by the route its site lists, and a bare host:port is refused
here (see the address grammar in [Services](services-and-networking.md)).

A browser has no terminal to print an exit error to, so the launcher keeps the
tail of stderr and, once the program exits, shows its last line (or the crash
that ended it) in place of the terminal and the start screen, centered in what the
browser's bars leave, with a Reload button, and Play solo beside it when the run
joined a game, which opens the page without its `-join`. A refused join's reason
says whether a retry helps; a socket that does not open says the game may have
ended or the network dropped, and one that never answers, after
`NetworkJoinConnectTimeout` (15 s), that it may have ended or the connection is too
slow. The page then terminates the Worker and posts it nothing more, so a later
resize or visibility change cannot replace that reason.

## 7. External maps and assets

A browser has no config root: solo, it plays the embedded scenario and content on
the built-in keymap or an embedded one `-k` names (`?arg=-k%3Dvim`), and CLI
arguments alone cannot give it the editable `wad/` tree a native build resolves. It
holds no `image/` either: a scenario's vision does not show, which its status line says
once a game (`Visions unavailable in a browser`), and what the scenario sends beside
it, as the wave of `magic`'s spells, runs alike. What a native run writes back to
`vif.toml`'s `[play]` the page keeps in the site's storage (`localStorage`, read again under the page's Web Lock at
each write, since a Worker has none), so each visit starts as the last was left,
and two tabs' changes both land when they are made apart: a settings
document made from the embedded one at the first change and brought up to date at
each visit, as a `vif.toml` is ([Filesystem §3](filesystem-layout.md#3-resolution-policy)).
A kept document this build cannot parse opens the run with `Settings this browser
kept not read: <reason>; the first change replaces them`. A private window, or a site whose storage is blocked, keeps them to the run, as `?arg=-no-config` does on the embedded settings, reading and keeping none. The participant
keys a run comes back to its session with live in the site's storage
(`localStorage`), an entry a place, each held under a Web Lock of its own name by
the tab that plays under it or dials to prove it and let go as that tab closes, so a
reload or any tab opened after a closed one takes back the place it left, a tab
beside it is another player, and no tab writes another's entry. The Worker has no
storage, so the run asks the page for each place in turn (`tabPlaces`, `onPlace`),
opening the page for it if a launch's dial comes first. Where locks are not offered
each tab keeps its own in `sessionStorage` ([Multiplayer §5.4](multi-player.md#54-wraiths)).

What a page keeps is tested under Node with a `terminalPage` of the test's own, whose
`kept` holds the documents of an earlier visit and whose `post` hears each `keep`
(`cmd/vif/browser_test.go`); its places across tabs in Chromium against a native
host (`script/places-check.mjs`).

A guest already receives custom maps. When the scenario it resolves does not have
the session's digest, the coordinator serves it during the join, between the offer
and the reply: the canonical `resource.Scenario` container (at most 64 files, 256 KiB a
file, 1 MiB in all), deflated, verified against the digest and held in memory for
the run ([Services §7.2](services-and-networking.md#72-join-identity-and-who-decides-it)).
A browser guest takes it the same way and holds it for the run alone: a page has
no downloads to save it in ([todo](todo.md#manage-the-downloads-from-the-menu-and-the-command-line)).
Content never travels on the
tick/correction channel, where it would couple simulation latency, frame bounds and
content size.

A client with no config root and no peer, such as a page before it has joined
anything, reads a scenario from a web link `-s` names, to its directory or its
entry (`readLinked`): the loader walks it as it walks one on disk, each file
fetched once over HTTP (`webScenario`, a fetch in a page) and held to the bounds a
transferred scenario meets, the result kept for the process, so a restart or a door
the run opens plays the same bytes without the network, and a scenario change
builds a new `App` from it as it would from a root. A page fetches from its own
site alone, which is all its `connect-src 'self'` admits; the site's lobby opens
each scenario of `wad/scenario/` this way, published under a directory named for
its content. One file a scenario in the canonical form, fetched by its digest, was
planned instead, and is owed ([todo](todo.md#fetch-a-scenario-by-its-digest)): it
takes one fetch where a directory takes one a file, and holds the bytes to a
digest, which a link holds them to nothing.

Publisher trust, allowed origins beyond the page's own, and whether
executable-like FSM actions from an untrusted source are acceptable are still to
decide. Hashing proves identity and
integrity; it does not establish trust.

## 8. Adding another renderer or Android host

A presenting run takes its screen from `app.Presentation`: a service the hub
runs, the `render.Surface` frames are flushed to, its size, how long it has held
a frame, the events it reports in the terminal's vocabulary (`terminal.Event`,
which a host posts for the keys and pointer cells it maps), and the pointer mode.
One the player can leave without quitting also reports that on `Away`, and a solo
run pauses until they return, drawn undimmed: the pause is not theirs. What the
player set as they left is set before the run sleeps, so a process the system ends
while they are away has it written. The terminal
is one (`terminalHost`); it is the default when the `app.Host` a run is handed
names none. A host also supplies its speakers as `Host.Audio`, a writer the mixer
streams PCM to in place of a backend found by name. Adding a graphical host is
therefore composition, not a simulation fork:

1. implement `Presentation` over a `terminal.Host`, which lixenwraith/terminal
   has for a desktop window, a page and an Android view, or over a view of one's
   own drawn with a `terminal/glyph` font: its `Raster` is the software drawer,
   a `Surface` to start from;
2. call `app.Run` with a `Config` and that `Host` beside it, as `app.RunScript`
   and `app.RunBot` take one for a watched run and `app.PlayJournal` for a replay;
   a library binding wraps that call;
3. keep graphical assets and renderer construction out of the common manifest
   builder, and leave components, systems, events, scheduler and the manifest
   fingerprint common.

A host without a start screen of its own, the terminal or the desktop window,
gets the run's (`Host.StartScreen` unset): while the launch's first game stands in
its start hold, every row above the status bar is a page in the site's colors with
the logo at the center and the prompt under it on a button, as Android's and the
page's are. The held game adds "F1 help" at the top right, named by the key help is
bound to, which a click opens as that key does, and help, the configuration menu
and `:` open over the page as over the game; the status bar keeps its line. The
press that starts the game lifts it; a later new game asks on the status line, and
`[play] wait` off opens none.

A join draws the same page on every host, Android's and the page's included, at
the launch or later, until its session's world is installed: the button asks for
its press, what the session plays and where its scenario came from stand under it,
and once pressed the button goes while the status line says what the join is at
([Multi-player §5](multi-player.md#5-membership-topology-and-authority-continuity)).

That page is up before the run is built:

- The launch opens the presentation and draws the logo where the run's start
  screen will draw it (the boot page, `app.boot`). A scenario link's files are a
  row under where the button will stand. The button joins once the run is built.
- The sounds render from the launch's start, beside the fetch and the build
  ([Audio §1](audio.md#1-layered-design)). Until they are in, a row under the
  button is their bar with its percent.
- A press before the sounds are in is kept: the button says "Starting…", and the
  game starts at the first frame after they are in.

The window and Android draw cells with Hack 3.003, and DejaVu Sans Mono 2.37 for the
runes Hack lacks, kept as outlines since terminal v0.43.0 (`atlas.Hack()` of
`terminal/atlas`, drawn by `terminal/glyph`) and drawn for each cell's own size,
strokes on whole pixels and edges in shades: a cell is whole pixels, twice as tall
as wide, from 4x8 up (6x12 before terminal v0.49.0), so a zoom out stops there and
shows whole glyphs. A rune neither font has is ▯. A browser's page draws the same
glyphs at the pixels its cell takes (`PageConfig.Face`), and what they lack with
Hack's web font inside `vif.wasm` (`atlas.HackWeb()`) and a font of the player's own
system. The fonts' licenses ship as `LICENSE.font`
([Packaging §1](packaging.md#1-shared-guidelines)).

The desktop window is one such host: `cmd/vif/gui.go`, in every Linux, FreeBSD and
Windows build but `vif_nogui`, sets `Host.Presentation` to a `terminal/window` window, a
module nested in terminal's repository, when `-g` asks for it, as `vif.toml`'s
`[presentation] window = "window"` does and `"auto"` does in a `vif_gui` build;
`"terminal"` and `-cli` refuse it. It opens
holding the grid `-size` names, 120x40 with none, or maximized or full screen on
`-maximized` or `-fullscreen`, and `window.Open` returns once the window manager or
the compositor has placed it, a second at most, so a run starts at the grid on
screen, as a page's does ([Runtime §1](runtime.md#1-process-modes)); a window placed
later is followed as any resize. A GPU draws the cells from a mask of their glyphs
(EGL with GLES 2 or desktop OpenGL); with none `glyph.Raster` does, the same pixels.
It posts keys and the pointer as the events a terminal reports, each key's release
too once a run asks (`terminal.HostKeys`, which the page and Android share): an X
server without XKB's detectable autorepeat reports presses alone, and focus leaving
ends every hold. `-scale n` is the window's pixels to a
dp, of which the font's own cell is 24 tall, for a HiDPI screen on X11, which tells
the window no scale; on Wayland and Windows it multiplies the screen's own. Ctrl with
`=` or `+` zooms the cell in, with `-` out and with `0` back to the font's own, the
keypad's keys too, and so does Ctrl and the wheel, as the page's: chords a terminal
emulator and a browser keep for their own zoom, so no game key is bound to them. A
step is the page's wheel notch within Android's range (`glyph.Zoom`, at `Window.Density`),
never under the font's smallest cell, each size drawn for itself and none
stretched; the grid follows as a resize, and the run keeps the cell in
`[presentation] cell` and opens at it. The window's libraries (`libEGL.so.1`, and
`libGLESv2.so.2` or, where that does not load, desktop OpenGL's `libOpenGL.so.0` or
`libGL.so.1`; on X11 `libX11.so.6`; on Wayland `libwayland-client.so.0`, 1.20 or
later, `libxkbcommon.so.0`, `libwayland-egl.so.1` for a GPU, and
`libwayland-cursor.so.0` where the compositor has no pointer shapes) are opened with
purego, so the binary builds with `CGO_ENABLED=0`; on FreeBSD purego needs its
`fakecgo` built as std, which the Makefile's release targets pass (`GUI_GCFLAGS`).
purego's `fakecgo` links the binary to the system libc, so a Linux client binary
needs glibc and runs neither on musl nor under Termux; `vif_nogui` and
`vif_headless` binaries stay static.

Under Linux and FreeBSD the window is a Wayland one where `WAYLAND_DISPLAY` names a
compositor that has what it needs and its libraries load, and X11's elsewhere
(`window.Open`, terminal's `doc/window.md`); vif asks for neither. A player names one
in the variable `TERMINAL_WINDOW`, `x11` or `wayland`, and no other is tried then:
`TERMINAL_WINDOW=x11 vif -g` plays through XWayland. A flag, a setting, a key and the
zoom work the same on both. On Wayland:

- The cells are the screen's own pixels at any scale, where XWayland's are stretched
  by it and soft. A cell is as large as the stretched one, to a pixel, so a player who
  passes no `-scale` has the size they had, and a zoom kept in `[presentation] cell`
  opens the same size on either.
- `-scale` multiplies the screen's scale. A player who passed `-scale 2` because their
  desktop leaves X11 windows unscaled on a HiDPI screen drops it, or the font is
  twice the size; one who zoomed in for that instead zooms back out, or Ctrl-0.
- A window that comes to a screen of another scale keeps its size and its zoom, and
  the grid follows as a resize; the setting stays as it was.
- Where the compositor draws no title bar, as GNOME, the window draws its own above
  the grid, none in full screen.
- Out of sight, on another workspace or minimized, it is shown no frame: the game goes
  on and drawing waits until it is back (`App.terminalTaking`), as in a hidden tab of
  a terminal.
- A finger or a pen on a touch screen does nothing yet, where XWayland has it press as
  a mouse: `TERMINAL_WINDOW=x11` plays with one.
- What an input method is composing shows at the window's top left, since vif places
  no text cursor, where on X11 it shows in a window of the method's own.

A native build has speakers of its own (`cmd/vif/speakers.go`), which a run that
presents, in the terminal or the window, tries before the engine finds a player
by name and plays through as `Host.Audio`: a stream on the sound server, then on
Linux the sound card, and on Windows WASAPI's stream. `-ab` naming one, `pulse`,
`alsa` or `wasapi`, opens it alone, and naming a player opens none. A failed
write drops the writes after it and opens the output again at most once a
second, so the mixer, which a write error silences for the run, hears of no
loss. The log names the one that opened, or why none did, and each loss.

The stream (`cmd/vif/pulse.go`, in every build that links purego and has audio)
goes through `libpulse-simple.so.0`, loaded with purego as the window's libraries
are: PulseAudio answers it, and PipeWire through its pulse server. It opens
nothing where the library or one of its three symbols is missing, where no server
takes it, or on FreeBSD where `/dev/dsp` keeps OSS first. So a run sounds on a
machine holding none of the engine's players, Steam's runtime among them. The
stream asks of the device what the engine's `pacat` line asks, 12.5 ms, and
holds 112.5 ms itself (`tlength` 125 ms, `minreq` 50 ms, `prebuf` 25 ms): a
period's write returns at once on a quiet stream and waits once a stall has
filled it, so what a stalled server, a waking device or a slow
device clock queues stops there, where a pipe to `pacat` keeps up to 371 ms more
until the run ends. Measured against `pacat` on its pipe, the engine alone at a
50 ms period on a null sink (PipeWire 1.0.5, PulseAudio 16.1), a busy machine's
starts set aside:

```
                                          pacat on its pipe   the stream
trigger to the server playing it, ms
  PipeWire, median / worst                51.1 / 78.6         45.6 / 77.5
  PulseAudio, median / worst              26.4 / 51.1         26.1 / 51.4
game and player, % of a core
  PipeWire / PulseAudio                   4.21 / 4.38         4.21 / 3.93
queued by a 200 ms stall of the server    +196 to +232 ms     +60 to +80 ms
queued by 5 min of a clock 2000 ppm slow  +286 ms             +43 ms
ten minutes on a loaded machine
  PipeWire: gaps, queue at the end        11, 307 ms          6, 90 ms
  PulseAudio: gaps                        9                   12
```

Latency and CPU are the pipe's; the bound is what the stream gains, and every
figure is a null sink's ([todo](todo.md#hear-the-builds-own-speakers-on-real-devices)).

The card (`cmd/vif/alsa.go`, in every Linux build with audio, `vif_nogui`'s
static one too) is played through the kernel's PCM interface, with no library:
the first playback device, by card then device, that takes stereo in 16 or 32
bits at 44.1 kHz or the least rate above it. A card at another rate, 48 kHz as
most are, is fed through a windowed sinc of 32 taps a phase, stepping by whole
frames of both rates so they never drift apart: flat to 18 kHz and 3 dB down at
20, each image 76 dB or more under its tone, for 0.3 % of a core at 48 kHz. It is
opened non-blocking, so a device another program holds answers busy at once and
a write waits in Go's poller, never in the kernel; its ring holds two to two and a
half mixer periods, a period of silence leads each start, and an underrun or a
sleep prepares it again. Where a sound server listens for the user (PipeWire's or
PulseAudio's socket in `XDG_RUNTIME_DIR`, or `PULSE_SERVER`) it opens nothing
unless `-ab alsa` names it: the server owns the card and plays the run through
it. It plays to the card at the levels the system set. In a VM on `snd-aloop`,
44.1 kHz and 32 bits came back bit for bit, 48 kHz at 83 dB of signal to noise.

On Windows the same `gui.go` opens `terminal/window`'s Win32 host, which loads
nothing through purego: its messages are read on a thread of its own, keys come
with their repeats and releases, so `terminal.HostKeys` reports holds as on X11,
the cell is `-scale` times the display's scale and follows the window to a
monitor of another, F11 and Alt+Enter toggle a borderless full screen, and
Ctrl-Shift-V and Shift-Insert post the clipboard as one paste. GDI copies the
rows a frame changed to the window and moves those that scrolled, every cell
drawn by the raster at its own size, so a display at 125 or 150 % filters
nothing. Up to terminal v0.28.0, which copied each frame whole, a
frame of 18x36 cells at 1908x1080 was on screen in 4.7 to 7.9 ms under Wine 9.0
(14 % and all of its cells changed) and in 16.4 to 17.2 ms on Windows 11, 0.4 to
2.7 ms of it the raster's and the rest the copy; the game holds its 60 frames a
second on both.

There the speakers are WASAPI's, the window's and the console's alike, with cgo
off and no library beyond the system's (`cmd/vif/wasapi.go`, in every Windows
build with audio):
each COM interface is called through its method table with
`syscall.SyscallN(obj.table[slot], uintptr(unsafe.Pointer(obj)), ...)`, every
pointer conversion inside that call's own argument list, the one place the runtime
holds a local's address still: a helper taking ready-made `uintptr`s is unsafe for
locals, and vet does not say so. A test's stand-in for a COM object is a table of
`windows.NewCallback` functions, which take pointer arguments
(`cmd/vif/wasapi_test.go`). One thread holds COM and a shared stream on the
default output device, opened event-driven in the mixer's own 44.1 kHz 16-bit
stereo, which Windows converts to the device's format, and kept at two of the
device's periods, 20 ms. A write is handed to that thread, which gives the device
a slice of it at each of the device's calls, and returns once the device holds it
all, so the mixer renders its next period as late as the device allows: between a
render and its sound leaving the device lie 10 to 30 ms whatever the mixer's
period, and a device that stalls queues nothing behind itself, where a ring of two
mixer periods that took each write as it fit measured 6 to 16 ms more at the
median and kept 17 to 82 ms more after one 200 ms stall. A stream that fails (its
device unplugged, disabled or given another format) or takes nothing for two
seconds (a program holding the device for itself) is opened again on the default
device of the moment, once a second until one plays; the mixer runs on meanwhile
and is told nothing, since a write error silences the engine for the run. A
default changed while the old device stays is not followed
([todo](todo.md#follow-the-default-output-device-on-windows)). The render loop
yields to Go's scheduler once a device period: without it the runtime's monitor
takes the thread's processor at every wait and polls at full rate, which under
Wine cost 17 % of a core where the speakers now cost 6 %. Measured under Wine
9.0 on PipeWire's null sink alone, at mixer periods of 50, 20 and 10 ms:

```
mixer period                                     50 ms    20 ms    10 ms
trigger to its sound leaving the device, median   44.2     27.8     13.2  ms
the same, worst                                   71.4     37.6     21.4  ms
underruns in ten minutes                             0        0       17
mixer alone, of a core                             4.7      5.5      6.7  %
render thread, of a core                           0.9     0.95     1.05  %
```

Wine's own output path, 17 to 19 ms, lies behind each latency. The period is
`[audio] buffer_ms`, 50 ms as shipped: 20 ms is what these figures favor, and
whether the Windows window should start there is open
([todo](todo.md#feed-the-windows-speakers-a-shorter-period-by-default)). The
figures on Windows are owed
([todo](todo.md#measure-the-windows-sound-on-windows)).

Wine's WASAPI is not Windows': a 30 ms buffer whatever is asked, a 10 ms timer thread
for the device, no loopback capture, and `IAudioClient3` and `avrt` as stubs. It asks
PipeWire for a 128-frame quantum, at which an unprivileged graph misses cycles on a
busy machine, and its driver plays behind whatever each miss held back, so its
latency grows within a run: a sink's own part is read from a trace of its render
thread's turns, not from the monitor alone. Stopping its pipewire-pulse is the one
way to make it raise `AUDCLNT_E_DEVICE_INVALIDATED`. On Windows itself Go's monotonic
clock counts the time a machine slept, and the runtime wakes every thread at resume,
so a timeout armed before a sleep fires the moment the machine wakes, before the
thread it waits on has run. Measuring a sound stream is
[Development §14](development.md#threads-clocks-and-audio).

The browser is another: `cmd/vif/browser.go` under `js/wasm` sets
`Host.Presentation` to a `terminal.Page` (`terminal.OpenPage`). The program, in
its Worker, hands the page one frame at a time, the cells changed since the one it
holds, each with its rune (`terminal.RuneFrame`), the next once the page reports
the last drawn: a page that stops drawing holds a frame, not a queue, and shows as
`Blocked`. The terminal module's `page.js`, the first part of `web/terminal.js`,
draws the grid on a WebGL canvas from a glyph mask of its own, a slot for each
rune a frame has brought, rasterized at the cell's device size from the web font
`OpenPage` hands it, then from its monospace stack; without WebGL it paints on a
2D canvas, slower on a large grid, and says so once. A pinch, or Ctrl and the wheel,
zooms the cell within the range `OpenPage` names, Android's, and the page reports
the cell once it holds still, for the run to keep as Android's. `OpenPage` hands
over the kept cell too and returns once the page has fitted its grid to it, a
second at most, so a run starts at the grid on screen: a joiner reports its size
before its run takes a resize, and a dedicated host sizes a shared map from the
first person's report. Keys, a soft keyboard's text and pastes (each one paste
event the run types), the pointer at its cell (a touch is the left button marked
as a finger's, as on Android) and the page's size reach the run as terminal
events, and blur or a hidden tab ends every hold. The page keeps for the browser
what a terminal emulator keeps for itself, a Meta or Alt chord, a Ctrl-Shift chord
(Ctrl-Shift-V pastes, as Shift-Insert does) and F5, F11 and F12; every other key
is the game's, the Ctrl-letter chords and the other function keys among them
([the page](https://github.com/lixenwraith/terminal/blob/main/web/README.md) has
the rest). A hidden tab draws nothing and is handed the whole screen on return;
the run is not paused ([§5](#a-hidden-tab)). vif's part of the page is
`web/vif.js`, the rest of `terminal.js` but qr's encoder: the start screen, whose
share button copies the game's link and opens its QR code, the launch arguments,
the hidden tab's leave, the kept settings and places (`terminal.PageKept`,
`PageKeep`), and sound, the menu and Back as messages of its own
(`terminal.PagePost`, `Page.Handle`). Its speakers are `Host.Audio`
(`pageSpeaker`): the Worker posts each mixer buffer that sounds, and the page
plays them in the `AudioContext` the start's press opened, through an AudioWorklet
(`web/audio-worklet.js`) that holds two buffers ahead and goes silent when the
Worker falls behind, as a tick longer than a mixer period makes it; rendering a
50 ms buffer with music and sfx playing costs the Worker's thread about 1.3 ms.
The configuration menu is the page's own, a `<dialog>` drawn from the run's
snapshot and answering with ops, as Android's app draws it (`menuPresentation`,
[Native menu §8](native-menu.md#8-browser)), on a mouse's page and a finger's alike.
A muted game posts nothing; the touch strip's speaker button sends Ctrl-S, as a
keyboard would, to cycle the channels, and its menu button Ctrl-G: a phone's
browser may have no Back to open the menu with, where Android's app always has.

Android follows that path in `android/` ([its README](../android/README.md)), a
module of its own bound by `gomobile bind`. `game.Start` builds a `Config` and a
`Host` of the view and an `AudioTrack` at 44.1 kHz 16-bit stereo, and hands both to
`app.Run`. That track and the page's worklet each play the stream's two channels
apart, which the binaural beat needs ([Audio §1](audio.md#1-layered-design)). Go reads Android's local time as UTC, so the view names the device's
zone first (`game.Zone`), which the first start makes `time.Local`. The app opens
on a start screen (`StartScreen`) over the view, in
lixen.com's dark theme as every host's is: the logo, "Tap to start" under it on the
site's blue button and a `?` in a ring of that blue that opens the touch controls.
Android shows its own splash screen while the app loads, an icon at most 192 dp
across on one color, so the theme gives it the start screen's page and logo and the
start screen fills the window with the logo 128 dp across, not two fifths of the
shorter side as elsewhere: the splash leaves at once and only the buttons fade in. The run starts
behind it with its player away (`game.Start`'s `away`): its first game waits in its
start hold, drawn undimmed and silent, and the tap, the press that starts it, lifts
the screen off a game already built and painted; its keys reach it only from then.
A tap before the sounds are in leaves that game waiting, silent, until they are.
A screen turned while a solo game waits starts that game over at the new size, as
one opened at it would be; once started, a resize crops it as on a terminal. Every
later new game waits in the game for a tap, as a terminal's does for a key or a
click, unless `[play] wait` is off; the start screen opens every launch either way.
The view's grid (`terminal/android`'s `View`, which `android/game` binds) is the
cells its pixels hold at a cell 12 dp tall (`android.DefaultCell`: 16x32 pixels on
a 420 dpi phone, aspect 0.5), which a pinch zooms when its fingers lift: from
`parameter.CellLeast` to `CellMost` (4 to 40 dp, the page's range too) in
`CellStep` steps, never under the font's smallest cell, which only a screen under
2 pixels to a dp meets before `CellLeast`, and the run keeps it in `vif.toml`'s
`[presentation] cell` as it keeps `[play]` (`SettingsStore.SetCell`), so the next run
opens at it. A Java render thread takes the
newest frame at each vsync as the cells changed since the one it holds
(`terminal.Frames`), and while the activity is paused stops asking once it has
painted the last one flushed (`GameView.away`). `CellDrawer.OnCanvas` paints a
frame, glyphs and the lines of an underline or a strikethrough, from its cell
size's texture (`glyph.Texture`), which an instrumented test checks
against `glyph.Raster` pixel for pixel at six sizes,
and posts it on a hardware canvas stretched over the whole view, filtered, so no
margin is left; a tap maps to its cell in proportion. Before each frame the thread
asks `game.AtlasChanged`, and builds its drawer anew from the texture of the size
a zoom came to, the run's first too; the view hands that texture over once the
run drew the zoomed grid, so the grid is repainted once and no frame shows the
old grid in the new size. On a Pixel 8 Pro the swap's longest frame, two
readings each way, was 88 and 122 ms before and 67 and 70 ms after toward the
larger of two bitmap sizes, and 71 ms before and 77 and 90 ms after toward the
smaller. Since terminal v0.43.0 each size has a texture of its own, so every
pinch that changes the size is such a swap, where the sizes from 9 dp up at 420
dpi shared one before; it is not read on a phone since
([to do](todo.md#time-a-pinch-and-the-fonts-shades-on-a-phone)). A
replaced picture's and drawer's pixels are freed then (`Bitmap.recycle`), not at
the next collection: eight swaps grew the native heap by 0.5 MB where they grew
it by 47 MB, and sixteen raised the app's PSS by 33 MB where they raised it by
127 MB. That is read off `dumpsys meminfo`'s native heap, where `Bitmap.recycle`
shows, not its Graphics line, which rose 54 MB over eight swaps on a Pixel 8 Pro
and fell most of the way back within 24 s; `dumpsys meminfo` itself makes the app
collect. `FromRaster`, Go's raster as pixels, is the fallback. The APK's `wad/` is
copied to the app's files directory as the system root (`VIF_SYSTEM_ROOTS`); the
user root, logs and journals live beside it through the XDG variables, the log set
up as a terminal run's (`app.SetupDiagnostics`: the crash hook and the recorder's
flush) and closed when the run ends. A start that fails, a `vif.toml` that does
not parse among them, shows its reason in a dialog and closes the app on OK
(`Failed to start vif (...)`, and `vif stopped: ...` for a run that ends in an
error). `onPause`
reaches the run as `Away`, `onResume` hands the drawer the whole grid. Nearby
games ([Multiplayer §5.7](multi-player.md#57-games-on-the-local-network)) take two
things of the app, both the `Listener`'s: `Subnets`, the device's IPv4 networks as
`NetworkInterface` lists them, asked each time the run sends, and `Listening`, on
which `MainActivity` holds a Wi-Fi multicast lock (`CHANGE_WIFI_MULTICAST_STATE`,
granted at install) while the run listens and the activity is resumed. The app
targets SDK 36, where local network access comes with `INTERNET`; target 37 adds
a prompt
([todo](todo.md#ask-for-the-local-network-on-android-at-target-sdk-37)).
A tap is a left press and release on its cell and a
finger moving while down a left drag, both marked as a finger's (`Event.Touch`), posted once per cell as a terminal reports
motion, so the cursor follows it and a held one repeats fire; keys are terminal key
events and the system keyboard's text a paste (see **paste** in the term index),
whether committed, composed or the keyboard's paste button, which reads the
clipboard as the Paste key, Ctrl-Shift-V and Shift-Insert do; Back is Escape. A hardware key's
`onKeyUp` ends the hold its `onKeyDown` began and `getRepeatCount` marks its
repeats; the system keyboard's text, its delete and Back tap; the window losing
focus ends every hold. Three taps on the status bar, landing anywhere on it (the
strip above the keyboard stands for it) or within a 48 dp touch target of the view's
foot, which a press for the menu's hold shares, its finger wobbling there as it may,
raise or drop the system keyboard through the input method manager, whose state is read
from the window's insets rather than a flag of the app's; the
keyboard covers the view instead of resizing it, so a `crop_on_resize` map keeps
its cells; the run hears the pixels it covers (`game.Keyboard`) and keeps its input
to the left half of the bar's bottom row, which the view draws again above the
keyboard at twice its size from the same picture, and the console above both
(`Covered`, the rows they hide, which the status bar reads as `StatusCovered`).
Back, being Escape, opens the menu from Normal mode, and Home sends the app to the
background. A tap held on the status bar opens the configuration menu, the hold
every host shares (`MenuHoldDuration`); the app draws it with its own widgets from
the run's snapshot, a `Dialog` the view's `menuPresentation` hands each change to and
whose taps come back as ops on a node's id ([Native menu](native-menu.md), [Menu:
Android and the browser](config-menu.md#android-and-the-browser)), while the `tui`
overlay stays undrawn under it.
With mouse input off a press on the bar's rows still reaches the run, and an open
`tui` overlay (help, telemetry, the console) takes the pointer: a tap picks a card
or moves the scrollbar's thumb, a finger drags the thumb, and a tap outside the window
is Escape. A soft keyboard shows no backtick on its first page, so a touch screen
opens the console from the menu's Console row or `:console`. The page does each of
these on a touch screen, timed alike: the triple tap (or the key strip's button), a
keyboard measured from `visualViewport`, the bottom row drawn again above it, the
rows they hide sent to the run, and the hold. Every page opens on the same start
screen in the same words, the key strip listed beside Back; a
desktop's asks for a click or a key, and its `?` lists the mouse and the first keys.
The Worker holds the compiled program until that press, made at any point of the
download or compile, which opens the sound too; the loading line under the logo is
a ring of the button's blue while it counts the download, and the button once it
asks for the press or the press came; a key starts it as it comes up,
unseen by the game, and Escape, Tab, the F keys and chords start nothing. From the
press the line counts the launch's steps, a line each: a scenario link's files, and
the sounds' render as its percent (`sounds`, every `StartStepInterval`), and the
first frame waits for the sounds. The press
is the first game's (`Host.Pressed`), so that game does not wait again; a later new
game waits in the game as a terminal's does, unless `[play] wait` is off, and the
start screen opens every launch either way. A lobby's
`-join` link waits for it too. A browser's Back is the game's Escape too, which
opens the menu from Normal mode, and a second Back brings the start screen back over
the game rather than leaving it, closing the menu on the way: the page reports its
player away (`Host.Away`, as Android's background does) after the menu's close,
which the run takes first, so a solo run waits and a shared one goes on, and a tap
or key returns to it. Under the
logo there are Reload, which a browser that will not pull the page down to reload
lacks, and for a joined game Play solo and, in the corner, its link to copy; Back
from there leaves the page. The page pushes the two history entries Back lands on
inside a gesture of the player's (the start, a press in the game, the return),
since a browser passes over entries pushed without one.

Measured on a Pixel 7 emulator (Android 16, x86_64, 1080x2400, a 90x91 grid):
the game hands over a frame every vsync and about 20 a second change cells, its
20 Hz tick; taking, painting and posting one costs 3.5–4.2 ms mean and under 7 ms
at p95 on the host GPU, 6–9 ms on the software one. The raster fallback costs
36–57 ms a changed frame on the software GPU, a picture's worth of pixels across
JNI each time: a fallback, not a 60 fps path. On a Pixel 8 Pro (Tensor G3,
Android 17, 1008x2244 at 120 Hz, 15x30-pixel cells stretched over the view) the
Canvas drawer paints every frame the game changes, 20–35 a second at 1x and 60 at
4x, at 8–16 ms mean, 19–27 ms at p95 and at most 45 ms for take, paint and post,
with no stutter to see; so the GLES drawer stays unwritten.

Decisions taken for the host model, in force: the terminal module's value types
(`Cell`, `Attr`, `ColorMode`, `Key`, `Event`) are the renderer-neutral
vocabulary, so the 14 KB of it a headless binary links is accepted; the cell grid
is copied to a `Surface`, never serialized to ANSI and parsed back (a pipe into an
emulator widget was measured at 80x the cell copy per frame;
`terminal.NewWithBackend` keeps that seam for tooling); the window and Android draw
a font baked once to bitmaps (terminal's `atlas`), not a TrueType rasterized at
load, and a page the same face from its web font; Android draws on a Canvas
behind a drawer interface, and a GLES drawer is written only if a device misses
60 fps; the configuration menu is one tree the router holds, which the terminal and
the desktop window draw as the `tui` overlay and Android and the browser with their
own widgets from a JSON snapshot, answering with ops on a node's id
(`menuPresentation`, [Native menu](native-menu.md)); the cell aspect the
presentation reports is one parameter of the simulation
([Rendering §2.2](rendering.md#22-the-cell-aspect)). Host adapters plug through
`Host`; simulation modules plug through the manifest and the generator
([Behavior machines §6.4](machine-design.md#64-beyond-the-machine)), never through a second registry.

Build tags should remain orthogonal capabilities. Avoid an accumulating
`linux`/`windows`/`android` switch in gameplay code: use a platform tag only where
the host API forces it, and a capability tag where multiple platforms can share
the same omission or adapter.

## 9. Verification and release concerns

`make verify` compiles the full (also with cgo off), `novlog`, audio-free,
dedicated, `vif_nogui`, browser and both Windows variants, tests the audio-free and
dedicated profiles, the `android` module and the window's
(`github.com/lixenwraith/terminal/window`), and runs the §3 dependency check,
with others of its kind: `vif_nogui` links neither purego nor the window, on
Windows either; the Windows window build links no purego and a Linux build none
of Windows' system calls; the stream builds into the window builds of its
systems alone, the card into every Linux build with audio and WASAPI's into every
Windows one. That is in addition to the normal test and vet
gates. A release should also run:

```bash
go generate ./internal/manifest
go build ./...
go test ./...
go vet ./...
./script/test.sh all
make wasm    # writes web/terminal.js and worker.js; node checks one file a call
for f in vif audio-worklet terminal worker; do node --check web/$f.js; done
make extension && node script/extension-check.mjs bin/vif-chrome
```

Compilation is not runtime certification. A hidden tab's leave and return (§5) is
checked by hand in a browser, since no test harness hides a tab. The extension's
permission prompt is Chrome's own window, which no headless run answers:
`script/extension-check.mjs` covers what needs no answer, and the first join at
the site is checked by hand. Linux, FreeBSD and Windows release checks should
include a real terminal, and on Windows the window build the zip holds;
audio-capable artifacts also need at least one real or `null`/WAV backend smoke
test.

Two policy decisions stay separate from transport: browser admission, settled with
the router as the credential boundary
([Auth and session design D4, D5](auth-session-design.md#0-decisions)), and the
publisher trust, allowed origins and cache policy of
[a scenario fetched by its digest](todo.md#fetch-a-scenario-by-its-digest) (§7),
still open in todo.
