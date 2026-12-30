# Distribution Packaging

Steps to publish vif through a distribution repository, and the
conventions a change must not break while that work is in progress. Section 1
applies to every commit, §2 is what the release workflow publishes, §3 to §6 are
checklists to chip away at, §7 verifies a staged install, §8 is the Chrome
extension and §9 the Steam depot, each with what its store needs done by hand,
and §10 the Neovim plugin.

## 1. Shared guidelines

These hold regardless of which repository is targeted first.

- **One external payload.** Everything a config root receives installs from
  `wad/`, laid out exactly as it installs, or from the embedded copy it overrides
  (the keymaps, `vif.toml`, the bot graphs and the audio bank in `internal/asset`). Files installed
  outside a config root live in `deploy/package/`, and the manual is `doc/vif.6`.
  A new data file goes in one of those, never beside the code that reads it.
- **No working-directory discovery.** A packaged binary must behave the same
  from any `cwd`. Resolution is `-flag` → `-config-dir` → user root → checkout
  `wad/` beside a `bin/` binary → system roots → embedded, and nothing else.
  Never add a working-directory probe. A file a scenario names at run time, such
  as a wall image, is a logical name under its category in those roots and must
  be a regular file there: no absolute path and no path relative to `cwd`, even
  for a scenario this run resolved itself, since the same scenario is served to
  joiners and an author's host path means nothing on their machines.
- **Honor the environment.** `DESTDIR`, `PREFIX`, `SYSCONFDIR`. No
  target may write outside `DESTDIR`, and none may require network access.
- **The Makefile runs under GNU make and FreeBSD make.** `!=` rather than
  `$(shell)`, no conditionals, functions or order-only prerequisites, an
  `export VAR=value` with no colon on its line, which FreeBSD make reads as a
  rule, the goals as `$(MAKECMDGOALS)$(.TARGETS)` and the checkout as `!= pwd`,
  never `$(CURDIR)`. FreeBSD make runs each recipe line under `sh -e`, and
  recipes use only options BSD tools share: `install -d` then `install -m`, never
  `install -D`; `$(MAKE) -s`, never a GNU long option. Debian's `bmake` reads the
  file as FreeBSD's does: `bmake -n <goal>` beside `make -n <goal>`.
- **The build is reproducible and offline.** `-trimpath`, no `go generate` at
  package time (generated files are committed), no CGO. Vendoring or a module
  cache is the packager's choice, not the Makefile's. The manual `doc/vif.6` and
  the bash, zsh and fish completion in `deploy/package/` are such files: they
  render the `-h` table, `TestGeneratedFilesAreTheHelpTable` fails when a flag
  outruns them, and `VIF_WRITE_GENERATED=1` on that test rewrites them.
- **Version comes from the source, never from flags.** `git archive` expands
  `internal/asset/version.txt` to the tag and commit (`export-subst`, which
  GitHub's archives honor too), and a checkout build reads Go's VCS stamp, so
  `vif -version` names the tag without an ldflags contract. A Go module proxy
  zip carries neither, so `go install …/cmd/vif@vX.Y.Z` names the version and no
  commit, and a build of an unpacked zip reports `(devel)`.
- **Runtime state is XDG.** Logs, journals and music recordings under
  `$XDG_STATE_HOME`; nothing in `/var`, nothing beside the binary.
- **License stays declarable.** BSD-3-Clause, one `LICENSE` at the root. Any
  vendored or redistributed content (typing corpus, images, sound specs) must
  be license-checked before it enters `wad/` or a release archive, and its
  notice travels with it. The corpus in `wad/content/` is Go standard-library
  source under the Go Authors' BSD license, `wad/content/LICENSE`, which the wad
  archive and every install carry (the content loader reads only `.txt` and
  `.toml`). What a binary links travels as `NOTICES`: `make notices` writes the
  licenses of Go and of every module one build links, the host's release or the
  one `GOOS`, `GOARCH` and `TAGS` name, from the module cache or `vendor/` and
  with no network, so a new dependency brings its own and one with no license
  file stops the target; purego's (Apache-2.0, for the desktop window) is in it
  wherever the build links purego. `make release` writes it and `make install`
  stops without it; the release workflow writes each archive's for that
  archive's build, Gradle the Android library's (`NOTICES_OF=android`, which
  fetches `golang.org/x/mobile` where the cache lacks it) and the session
  image's builder the headless build's, which the image holds as `/NOTICES`
  beside `/LICENSE`. The font the window, Android and `vif.wasm` draw cells
  with is Hack, with DejaVu Sans Mono in the first two for what it lacks, under
  the MIT license, Bitstream Vera's and Arev's, which the terminal
  module embeds; its license is that module's `atlas/LICENSE`, below the root
  `notices` reads, so it travels beside `NOTICES` as `LICENSE.font`: `make
  release` copies it to `bin/` and `make install` stops without it, `make page`
  (in `make wasm`) beside the page, and the release workflow and Gradle copy it
  from the module they build with. The
  page's own text is lixen.com's Hack Proportional and the Android app's Hack
  Nerd Font, both under Hack's two licenses and Nerd Fonts' OFL, whose texts lie
  beside their files in `web/fonts/` and the APK's `assets/fonts/`, so the web
  archive and the APK carry them. The About overlay points to `NOTICES`.

## 2. Release surface

`.github/workflows/release.yml` builds one set of archives: Linux amd64 and arm64
clients, 32-bit x86 and ARMv7 terminal builds and the amd64 headless server, FreeBSD
amd64 client, Windows amd64 and 32-bit zips of the window and terminal builds
(`make windows-package`, §9), the browser bundle, the Chrome
extension's zip, the wad, the Android APKs, and `SHA256SUMS` over all of them. A
build that fails `go vet ./...` or `go test ./...` publishes nothing. Each binary
and browser archive unpacks into one directory named for it, and every tarball's
entries are root's, so extracting one as root neither scatters files nor hands
them to the builder's uid; each carries `LICENSE` and its build's `NOTICES` (§1),
a client archive `LICENSE.font` as well, and the browser bundle and the
extension's zip `LICENSE.font` and `fonts/LICENSE`. The extension's zip is the
store's upload, its files at the zip's root (§8). Each archive's `README.md` is
written for its platform: `make release-readme` renders
`deploy/package/release-readme.md`, one source whose blocks are tagged by target.

- **Nightly** (daily or on dispatch) is never a release. It replaces the assets
  of the `nightly` prerelease, titled and described as a development build,
  moves the `nightly` tag, and pushes the `vif_headless` image to GHCR as
  `nightly` and `sha-<commit>`, keeping only that image version.
- **A `vX.Y.Z-suffix` tag** (`v0.1.0-rc.1`) drafts a GitHub pre-release whose
  notes open by saying it is not a final release.
- **A plain `vX.Y.Z` tag** drafts the final release. None has been pushed.
- **The Android APKs** (`vif-<label>-android-arm64.apk` for a phone and
  `vif-<label>-android-x86_64.apk` for an emulator; Android 11 and newer) are one
  per ABI, so a phone downloads and keeps its own library alone: 18.3 MB, where
  the one APK carrying both was 37.9 MB. They are built by
  `android/toolchain.sh gradlew assembleRelease` on the runner's SDK, their
  `versionCode` the workflow's run number, which climbs across nightlies and tags,
  so a device takes each build as an update of the one before. They are signed
  with the release key, and with the build machine's own debug key without it.
  Each holds `LICENSE`, `LICENSE.font`, `NOTICES` and `fonts/LICENSE` as assets.
  A store listing is not on this path.

A tag adds `vif-X.Y.Z.tar.gz`, a `git archive` of the tag and the byte-stable
source archive a distribution hashes. It pushes no image, moves nothing, and
publishes nothing until a person publishes the draft; it fails if the committed
generated files are stale, so the binaries are what the source archive builds.

`vif-*-wad.tar.gz` is `make wad-archive`, which is `install-config` into
one file: it unpacks as `vif/`, the config root, into the directory that holds
one (`~/.config`, `/usr/local/etc`, `%AppData%`), so a downloaded binary reaches
the installed scenarios and corpus rather than only the embedded scenario. The
Makefile owns its contents so a release and a source install cannot drift.

Downloads are at the repository's
[`nightly` release](https://github.com/lixenwraith/vif/releases/tag/nightly);
the image is `ghcr.io/lixenwraith/vif:nightly`, or `sha-<commit>` of that build.
Content a client fetches for itself, rather than one a person downloads and
extracts, still needs its trust, origin and cache policy decided.

## 3. Gaps to close before a first submission

`make install` stages everything a package review expects: the binary, the system
config root, the licenses (`LICENSE`, `NOTICES`, `LICENSE.font`), `man6/vif.6`, a
`Terminal=true` desktop entry whose
second action plays in the window (`vif -g`), scalable and symbolic icons, and
bash, zsh and fish completion. What remains is
[the first stable release](todo.md#promote-a-nightly-build-to-the-first-stable-release).

## 4. Arch (AUR)

Target `vif` (release) with `vif-git` optional.

1. `depends=('glibc')`: the binary links libc to load the desktop window's
   libraries at run time (a `vif_nogui` build is static). `makedepends=('go')`.
   `optdepends` for the window, `wayland` and `libxkbcommon` on Wayland, `libx11` on
   X11, and `libglvnd` with a Mesa or vendor driver; `libpulse` for the game's own stream on `pulseaudio` or
   `pipewire-pulse` (a machine with neither plays to the card itself); and for the
   players the engine probes, in its order: `libpulse` for `pacat`,
   `pipewire-audio` for `pw-cat`, `alsa-utils` for `aplay`, `sox` for `play`,
   `ffmpeg` for `ffplay`.
2. `build()` uses the repository's flags plus Arch's hardening:
   `CGO_ENABLED=0 go build -trimpath -buildmode=pie -mod=readonly -modcacherw`.
   `make release GO_LDFLAGS=` does the same with Arch's `GOFLAGS` exported: plain
   `make release` sets `-s -w`, which Arch's debug packaging wants to control.
3. `package()` runs `make install DESTDIR="$pkgdir" PREFIX=/usr SYSCONFDIR=/etc`.
   Confirm the licenses land in `/usr/share/licenses/vif/`; a `build()` that
   runs `go build` itself also runs `make notices` and copies the font's license
   to `bin/LICENSE.font`, as `make release` does: `install` stops without either.
4. `check()` runs `go test ./...`. `script/test.sh` binds ports and must not
   run in a build chroot.
5. Namcap the result. Expect a warning about the size of `/etc/vif`;
   a config tree that large is intentional and is the answer to it.
6. Submit to `ssh://aur@aur.archlinux.org/vif.git` with `.SRCINFO`
   regenerated by `makepkg --printsrcinfo`.

## 5. FreeBSD ports

Target `games/vif`. FreeBSD is a first-class runtime target: the OSS
audio backend exists for it.

1. `USES=go:modules`, `GO_MODULE=github.com/lixenwraith/vif`,
   `GO_TARGET=./cmd/vif`, and
   `GO_BUILDFLAGS+=-gcflags=github.com/ebitengine/purego/internal/fakecgo=-std`,
   which `make release` passes as `GUI_GCFLAGS`: without it purego's `fakecgo`,
   which the desktop window links, stops the build (`go:cgo_export_dynamic ...
   only allowed in cgo-generated code`).
2. Ports staging sets `DESTDIR` and `PREFIX`; `SYSCONFDIR` defaults to
   `$(PREFIX)/etc`. The system root is `/usr/local/etc/vif`, which every Unix
   binary searches, so no `pkg-message` is needed.
3. Every installed file needs a `pkg-plist` entry; generate it from
   `make install DESTDIR=$(mktemp -d)` output rather than by hand.
4. `LICENSE=BSD3CLAUSE` with `LICENSE_FILE=${WRKSRC}/LICENSE`.

## 6. Debian and Ubuntu

Lowest priority: Go game packages move slowly through NEW.

1. `debian/rules` with `dh $@`; override `dh_auto_install` to call
   `make install DESTDIR=debian/vif PREFIX=/usr SYSCONFDIR=/etc`.
2. Debian prefers vendored dependencies or packaged Go modules. The
   `lixenwraith/*` modules are not in Debian, so vendoring is the realistic
   route; commit a `vendor/` only on the packaging branch.
3. `debian/copyright` in DEP-5 form enumerates the corpus files in
   `wad/content/` separately: they are Go standard-library source under the Go
   Authors' BSD license. So is the vendored cell font,
   `vendor/github.com/lixenwraith/terminal/atlas/hack.*`, under Hack's MIT and
   Bitstream Vera licenses and DejaVu's Arev one (its `atlas/LICENSE`), and so are
   the page's and the app's font, `web/fonts/hack-proportional-*.woff2` and
   `android/app/src/main/assets/fonts/hack-400.ttf`, under Hack's and Nerd Fonts'
   OFL (the `LICENSE` beside each).
4. Lintian may flag the size of the config tree in `/etc/vif`; the override
   goes in `debian/vif.lintian-overrides`.

## 7. Verifying a staged install

```bash
make release
make install DESTDIR=/tmp/stage PREFIX=/usr SYSCONFDIR=/etc
export XDG_CONFIG_HOME=/nonexistent VIF_SYSTEM_ROOTS=/tmp/stage/etc/vif
/tmp/stage/usr/bin/vif -check
/tmp/stage/usr/bin/vif -check -s td
```

The settings, keymap, bank, content and installed bot-graph lines must name paths
under the staged root, and so must the scenario line of the second check. The
`fighter` scenario and the `embedded default` bot line are embedded by design.
That is the packaging contract in two commands.

## 8. Chrome Web Store

`make extension` writes the store's upload, `bin/vif-chrome.zip`, and the same
files unpacked in `bin/vif-chrome/` for `chrome://extensions` (Developer mode,
Load unpacked): the bundle `make wasm` built, a manifest, a service worker, two
scripts and four icons from `deploy/package/chrome/`, and the licenses. All code
is in the package; the page is generated from `web/index.html` by two
replacements that stop the build unless each happens exactly once. `node
script/extension-check.mjs bin/vif-chrome` loads the build headless in
Playwright's Chromium and holds it to the start screen, a frame, the share link
and a silent network; the release workflow runs it before the zip joins a
release ([Platforms §5](multi-platform.md#the-chrome-extension)). Chrome's
permission prompt is the browser's window, not the page's, so a headless run
leaves `chrome.permissions.request` pending for good: under `Xvfb` with
`headless: false` it shows, `import -window root` captures it and
`xdotool mousemove <x> <y> click 1` answers it. A stubbed `chrome.permissions`
covers the page's logic, and a scratch manifest holding the host as
`host_permissions` the fetches a grant would allow.

- **Version.** Chrome's is one to four integers up to 65535, not all zero, and an
  upload must be larger than the last. `EXT_VERSION` is `X.Y.Z.N`: the tag's
  three, a suffix dropped, then the workflow's run number, as the APK's
  `versionCode` is. A nightly is `0.0.0.N`, a build by hand `0.0.0.1`.
- **The id.** The store makes the item's key pair and keeps the private half; the
  id is the public key's digest, so no key of ours exists to commit. Once the
  item exists its public key (Developer Dashboard, Package, View public key, its
  body on one line) is `EXT_KEY`, which `make extension` writes into the unpacked
  build's manifest and never into the zip, so a build loaded unpacked takes the
  item's id. With no key an unpacked build's id follows its directory's path. The
  router lists the item's origin after the site's:
  `VIF_ROUTER_WEB_ORIGIN=https://lixen.com,chrome-extension://<id>`.
- **The listing**, entered by hand in the dashboard:
  - the summary is the manifest's description, 132 characters at most; the
    description, the README's opening and highlights;
  - one to five screenshots, 1280x800, full bleed: the start screen, a solo game,
    the menu, a game with others;
  - the store icon is the package's `icon-128.png`: 96 px of art inside 16 px of
    transparent padding, as the store's image guide asks;
  - single purpose: playing vif in a tab, solo offline or with others at
    lixen.com;
  - the one permission, `https://lixen.com/*`, optional: asked for only when the
    player starts or joins a game with others, so the game can ask lixen.com to
    make the session or look it up; solo play never asks, and there is no content
    script and no other host;
  - remote code: none. lixen.com answers with JSON and the game's own protocol
    over a WebSocket; `vif.wasm` is in the package, built from this repository by
    `make wasm`, which the listing should say, since the store's readability rule
    is a reviewer's to apply to a binary;
  - data: nothing is collected. Settings, a session's place and what the bots
    learned stay in the extension's storage on the player's machine. A game with
    others sends the player's input to that session at lixen.com, which sees the
    address it comes from as any server does;
  - a privacy policy's address, which the store asks of an item that handles any
    user data: a page of the site saying the above.
- **By hand, once:** the developer account and its one-time fee, the first
  upload, the listing, the key and the id into `EXT_KEY` and the router's
  settings, the first submission.
- **By hand, each release:** upload the tag's zip and submit it with publishing
  deferred, then publish as the fleet takes the release: a passed review holds
  for 30 days.
- **Version skew.** The site's page is the fleet's build the moment both are
  deployed. The extension is the store's last published upload, and Chrome brings
  a player a new one hours after it is published; review takes a few days and can
  take weeks, longer for a new item from a new developer. A session refuses a
  dial of another wire version, naming both builds, so between a fleet's move to
  a new version and the extension's the extension's joins are refused and its
  solo play is untouched. Deferred publishing keeps that to the hours Chrome
  takes to update.

## 9. Steam

Steam carries the game as a paid app at a low price. Every other build stays
free, so a purchase is support, and the store's description says so: the source
is BSD-3-Clause and free on GitHub, and buying funds its development. The depot
is the desktop window alone, since Steam starts a binary with no terminal.

`make steam-linux` assembles the Linux depot in `bin/steam/linux/`, from an empty
directory because Steam installs a depot whole:

- `bin/vif`: the `vif_gui` build for linux/amd64, which opens its window by
  default. It links `libc.so.6`, `libdl.so.2` and `libpthread.so.0` with no
  versioned glibc symbol, and loads the window's libraries and the sound
  server's client library as it runs
  ([platforms §8](multi-platform.md#8-adding-another-renderer-or-android-host)).
- `wad/`: the config root an install lays out, by the recipe of §2's wad archive.
  The binary finds it beside its `bin/` and never writes there
  ([Filesystem §3](filesystem-layout.md#3-resolution-policy)), so an update that
  replaces it costs a player nothing.
- `LICENSE`, that build's `NOTICES`, `LICENSE.font` (§1) and a `README.md`
  (`release-readme`'s `steam-linux`).

`make steam-windows` assembles the Windows depot in `bin/steam/windows/` the same
way around `bin\vif.exe`: the `vif_gui` build for windows/amd64, linked with
no console, which loads the system's own libraries alone and plays through the
system's mixer ([platforms §4](multi-platform.md#4-platform-matrix)). Its
`README.md` is `release-readme`'s `steam-windows`. A release's Windows zip is the
same folder with the terminal build beside the window's as `bin\vif-cli.exe`
(`make windows-package`), and the README of an archive.

Neither holds anything of Valve's: the build links no Steamworks SDK
([todo](todo.md#bind-the-steamworks-sdk-behind-a-tag-of-its-own)).

### In the runtime

A depot is checked in the container Steam runs it in, with no Steam client:
`run` in Valve's runtime archive is the launch Steam makes, the runtime's `/usr`
with the host's graphics drivers and its display and sound sockets.

```sh
make steam-linux
curl -O https://repo.steampowered.com/steamrt4/images/latest-public-stable/SteamLinuxRuntime_4.tar.xz
tar -xJf SteamLinuxRuntime_4.tar.xz
SteamLinuxRuntime_4/run -- "$PWD/bin/steam/linux/bin/vif" -check -s td
SteamLinuxRuntime_4/run -- "$PWD/bin/steam/linux/bin/vif" -fullscreen
```

`run` is pressure-vessel, which needs no Docker and works as root in a cloud
container, under `Xvfb` with `LIBGL_ALWAYS_SOFTWARE=1`. It takes the machine's
graphics libraries (`/usr/lib/pressure-vessel/overrides`), so what the runtime
itself lacks shows only in its platform image
(`com.valvesoftware.SteamRuntime.Platform-amd64,i386-steamrt4-sysroot.tar.gz`,
beside the archive; `repo.steampowered.com` serves both with a `SHA256SUMS`),
unpacked and entered with `chroot`. Mount `/proc` in it, since `os.Executable`
reads `/proc/self/exe` and the wad beside `bin/` is found by it; an `Xvfb` of the
machine is reached by its display number, an abstract socket no chroot hides, and
a sound server outside by its socket file hard-linked under the root, whose own
path is too long to bind a socket in.

The check's lines must name files under the depot's `wad/`, as §7's name the
staged root. Steam Linux Runtime 4.0 (4.0.20261021, Debian 13) holds
`libX11.so.6`, `libEGL.so.1`, `libGL.so.1`, `libOpenGL.so.0` and
`libpulse-simple.so.0`, and of the players the engine finds by name `pw-cat`
alone: no `pacat`, `aplay`, `play` or `ffplay`. It holds no `libGLESv2.so.2`,
which a launch has only where the host does, so the window draws through the
runtime's `libOpenGL.so.0` where GLES 2 does not load. Both checks passed there
on a machine with no GPU (Xvfb, Mesa's llvmpipe), and in the runtime's tree
alone, with no library of a host's, the window opened through `libOpenGL.so.0`
and the game's own stream played to a sound server outside it through the
runtime's `libpulse-simple.so.0`. A run there plays through the game's own
speakers, that stream or, with no server, the card itself, which needs nothing
of the runtime's; the players found by name, `pw-cat` alone there, are the
engine's last resort on every build. A Steam Deck and the Steam client's overlay
are checked by hand.

The runtime holds the Wayland window's libraries too (4.0.20261110:
`libwayland-client.so.0` 1.23.1, `libwayland-egl.so.1`, `libwayland-cursor.so.0` and
`libxkbcommon.so.0`), so a launch that is handed the desktop's `WAYLAND_DISPLAY` opens
that window ([Build profiles §8](multi-platform.md#8-adding-another-renderer-or-android-host)).
That launch and the overlay over it are not checked;
`TERMINAL_WINDOW=x11 %command%` in Launch Options has the X11 window.

### Upload

`make steam-upload STEAM_APP=<app> STEAM_DEPOT_LINUX=<depot> STEAM_USER=<account>`
fills the ids into the build scripts of `deploy/package/steam/`, writes them
beside the depot and runs `steamcmd`, which asks for the builder account's
password and Steam Guard code itself. `STEAM_DEPOT_WINDOWS=<depot>` sends the
Windows depot in the same build, once `make steam-windows` assembled it. It sets
nothing live: the build waits on the partner site's builds page, and only a
person there sets it live on the default branch.

The release workflow's `steam` job does the same for a tag and is unplugged: it
runs once the repository variable `STEAM_UPLOAD` is `true`, with `STEAM_APP` and
`STEAM_DEPOT_LINUX` as variables, `STEAM_DEPOT_WINDOWS` where the Windows depot
goes with it, and two secrets, `STEAM_USER` and `STEAM_CONFIG_VDF`, the base64 of
the `config.vdf` that account's first `steamcmd +login` left (on Linux in
`~/Steam/config/`, wherever steamcmd is unpacked, where the job puts it back). A
later login with the password issues a new Steam Guard token, and the secret is
taken again. The account is a builder's own, holding Edit App Metadata and
Publish App Changes To Steam and nothing else, since the secret is its login.
The job has never run: its first run is a tag's, watched.

### On the partner site

Set by hand, and nothing in the repository reads them:

- **Installation, General.** A launch option for Linux: executable `bin/vif`,
  arguments `-fullscreen`; and one for Windows: executable `bin\vif.exe`, the
  same arguments.
- **Installation, Linux Runtime.** Steam Linux Runtime 4.0, offered once a Linux
  launch option exists; left unset, a native game runs in Scout, the first.
- **Depots.** One for Linux and one for Windows, each 64-bit.
- **Steam Cloud**, by Auto-Cloud, which needs no SDK: the player's settings,
  keymaps and what their bots learned, each a root path under the user root
  (`os.UserConfigDir`, so `~/.config/vif`), marked cross-platform:
  - `vif.toml` in `.config/vif`;
  - `*.toml` in `.config/vif/input`;
  - `*` in `.config/vif/bot`, recursive: a player's graphs and each population
    ([Bots](bots.md#the-population-file)).

  The root is `LinuxHome`; Valve's list has none for `$XDG_CONFIG_HOME`, so a
  player who moved it syncs nothing. On Windows the user root is `%AppData%\vif`:
  each path takes a root override for Windows, to `WinAppDataRoaming` with `vif`
  replacing `.config/vif`. Logs, journals, recordings and places (the
  state root) and `scenario/downloads` stay on the machine. `vif.toml` carries the
  window's zoom (`[presentation] cell`) to a player's other machines with the
  rest.
- **Steam Input**, the official configuration for a Steam Deck and a controller,
  in the words the help uses:
  - right trackpad: the mouse; R2: left click, which fires every weapon held; L2:
    right click, the special weapon;
  - d-pad: `h`, `j`, `k`, `l`; A: Enter; B: Escape; X: Space;
  - Start: F10, the settings menu; a button for Steam's on-screen keyboard.

  Under gamescope the touchscreen is the mouse.
- **Steam Deck.** Gamescope runs the window through Xwayland, whose cell opens 24
  pixels tall and zooms down to 8, where Valve asks for 9 at 1280x800. The aim is
  Playable, which opening the on-screen keyboard by hand still is; Verified
  wants the default controls to reach everything, the Deck's glyphs in help and
  prompts and the SDK's text entry
  ([todo](todo.md#bind-the-steamworks-sdk-behind-a-tag-of-its-own)).

### Store checklist

- Steam Direct: 100 USD an app, returned after 1,000 USD of adjusted gross
  revenue; signing up as a person is allowed, and the tax interview can take up
  to 30 days.
- Release comes 21 days or more after the fee is paid, and after a Coming Soon
  page has been up two weeks.
- Valve reviews the store page and the build before either goes live: submit
  seven business days ahead.
- Assets: capsules, five screenshots or more, a trailer, the content survey.
- Licenses: BSD-3-Clause allows the sale, and the cell font's MIT, Bitstream Vera
  and Arev licenses allow bundling it. Valve's redistributables would ride in a
  depot alone, never in the repository or a GitHub archive.

## 10. Neovim

`vif.nvim` (`lixenwraith/vif.nvim`, a repository of its own) is a Lua plugin that
plays the installed `vif` in a Neovim terminal buffer
([Platforms §4](multi-platform.md#4-platform-matrix)). It ships no binary and
builds nothing, so it follows no release of the game: a plugin manager clones its
default branch, or its newest tag where a player asks for one.

1. Before a push, on the oldest Neovim it supports (0.11) and the newest: `nvim
   --headless -u NONE -l tests/run.lua`, `:checkhealth vif` with the game on
   `PATH`, and `:helptags doc/`, whose `tags` file its `.gitignore` keeps out.
2. Tag `vX.Y.Z` on a change a player would notice: lazy.nvim (`version = '*'`)
   and `vim.pack` (`version = vim.version.range('*')`) install the newest tag for
   a player who asks, the branch head otherwise.
3. On GitHub, give the repository a description and the `neovim-plugin` topic,
   which the plugin indexes read.
4. The plugin names the game's `-color` and `-version` flags, where a binary
   comes from (its missing-binary message, its README and help) and its minimum
   Neovim (README, `doc/vif.txt`, `lua/vif/health.lua` and `open`): a change to
   any of them here is a change there, as the AUR and ports packages are once
   published.
