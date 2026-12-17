BINARY := vif
SRC := ./cmd/vif
BIN_DIR := bin
WEB_DIR := web
# Not GOFLAGS/LDFLAGS: the go command and the C linker read those themselves.
GO_BUILDFLAGS ?= -trimpath
GO_LDFLAGS ?= -s -w
TAGS ?=
PORT ?= 8080
CONTAINER_ENGINE ?= docker
IMAGE ?= vif
IMAGE_TAG ?= dev
IMAGE_REVISION_DEFAULT != git rev-parse HEAD 2>/dev/null || echo unknown
IMAGE_REVISION ?= $(IMAGE_REVISION_DEFAULT)
IMAGE_VERSION ?= $(IMAGE_TAG)
# The user root the binary reads is Go's os.UserConfigDir, so this mirrors it.
VIF_CONFIG_BASE != case "$$(uname -s)" in \
	*_NT*) cygpath -u '$(APPDATA)' ;; \
	Darwin) echo "$(HOME)/Library/Application Support" ;; \
	*) test -n "$(XDG_CONFIG_HOME)" && echo "$(XDG_CONFIG_HOME)" || echo "$(HOME)/.config" ;; \
	esac
VIF_CONFIG_DIR ?= $(VIF_CONFIG_BASE)/vif
WAD_DIR := wad
PKG_DIR := deploy/package
WAD_ARCHIVE ?= $(BIN_DIR)/vif-wad.tar.gz
NOTICES ?= $(BIN_DIR)/NOTICES
PAGE_DIR ?= $(WEB_DIR)
# QR_MOD is the module whose web/qr.js draws the share button's QR code (page).
QR_MOD := github.com/lixenwraith/qr
# The Chrome extension: EXT_DIR to load unpacked, EXT_ZIP for the store, EXT_KEY
# the store item's public key once it has one (doc/packaging.md §8).
EXT_DIR ?= $(BIN_DIR)/vif-chrome
EXT_ZIP ?= $(BIN_DIR)/vif-chrome.zip
EXT_VERSION ?= 0.0.0.1
EXT_KEY ?=
# Chrome takes a version of one to four integers up to 65535, not all of them zero.
EXT_VERSION_AWK = { if (NF > 4) exit 1; zero = 1; for (i = 1; i <= NF; i++) { if ($$i !~ /^(0|[1-9][0-9]*)$$/ || $$i > 65535) exit 1; if ($$i > 0) zero = 0 }; exit zero }
# The one FROM a file holds becomes TO, both as written; any other count stops the build.
EXT_SWAP_AWK = BEGIN { from = ENVIRON["FROM"]; to = ENVIRON["TO"] }; \
	{ out = ""; while ((at = index($$0, from)) > 0) { out = out substr($$0, 1, at - 1) to; $$0 = substr($$0, at + length(from)); n++ }; print out $$0 }; \
	END { if (n != 1) { print "extension: " FILENAME " holds " (n + 0) " of " from ", want 1" > "/dev/stderr"; exit 1 } }
RELEASE_TARGET ?= linux-amd64
RELEASE_LABEL ?= nightly
# A Steam depot is assembled under STEAM_DIR, a directory a platform; steam-upload
# takes the app, the depot and the builder account as the partner site names them.
STEAM_DIR ?= $(BIN_DIR)/steam
STEAM_APP ?=
STEAM_DEPOT_LINUX ?=
STEAM_DEPOT_WINDOWS ?=
STEAM_USER ?=
# The Windows builds, of WINDOWS_ARCH, amd64 or 386, as a release's zip holds them,
# assembled by windows-package
WINDOWS_ARCH ?= amd64
WINDOWS_DIR ?= $(BIN_DIR)/vif-windows-$(WINDOWS_ARCH)
STEAMCMD ?= steamcmd
# Keeps each if-to-end block of the README source one of whose tags is the target's,
# drops other comments, squeezes blank lines and fills in the target's names.
RELEASE_README_AWK = BEGIN { keep = 1 }; \
	/^<!-- if [a-z ]+ -->$$/ { if (open) { print "nested if at line " NR > "/dev/stderr"; exit 1 }; \
		open = 1; keep = 0; n = split($$0, w, " "); for (i = 3; i < n; i++) if (index(tags, " " w[i] " ")) keep = 1; next }; \
	/^<!-- end -->$$/ { if (!open) { print "end without if at line " NR > "/dev/stderr"; exit 1 }; open = 0; keep = 1; next }; \
	/^<!--/, /-->$$/ { next }; \
	!keep { next }; \
	/^$$/ { gap = printed; next }; \
	{ if (gap) print ""; gap = 0; printed = 1; gsub(/@LABEL@/, label); gsub(/@TARGET@/, target); gsub(/@PLATFORM@/, name); print }; \
	END { if (open) { print "if without end" > "/dev/stderr"; exit 1 } }
# Root extracting an archive restores its owners, so its entries are root's rather
# than the packer's uid. GNU tar and bsdtar name that differently.
TAR_ROOT_OWNER != tar --version 2>/dev/null | grep -q GNU && echo '--owner=0 --group=0 --numeric-owner' || echo '--uid 0 --gid 0'
KEYMAP_SRC := internal/asset/input/keymap.toml
VIM_KEYMAP_SRC := internal/asset/input/vim.toml
SETTINGS_SRC := internal/asset/vif.toml
BOT_DIR := internal/asset/bot
BANK_DIR := internal/asset/audio/bank
DESTDIR ?=
# Unstaged, a user who cannot write /usr/local/bin installs for itself: under
# ~/.local, with the user root as the config root. sudo make install is system-wide.
USER_INSTALL != [ -z '$(DESTDIR)' ] && [ "$$(id -u)" != 0 ] && [ ! -w /usr/local/bin ] && echo yes || echo no
PREFIX_DEFAULT != [ '$(USER_INSTALL)' = yes ] && echo "$$HOME/.local" || echo /usr/local
PREFIX ?= $(PREFIX_DEFAULT)
# A /usr package keeps its configuration in /etc; both are system roots vif reads.
SYSCONFDIR_DEFAULT != if [ '$(USER_INSTALL)' = yes ] && [ '$(PREFIX)' = '$(PREFIX_DEFAULT)' ]; then echo '$(VIF_CONFIG_BASE)'; \
	elif [ '$(PREFIX)' = /usr ]; then echo /etc; else echo '$(PREFIX)/etc'; fi
SYSCONFDIR ?= $(SYSCONFDIR_DEFAULT)
# FreeBSD packages each Go release under its own name: go.mod's 1.27 is go127.
GO_DEFAULT != uname -s | grep -q FreeBSD && sed -n 's/^go \([0-9]*\)\.\([0-9]*\).*/go\1\2/p' go.mod 2>/dev/null | grep . || echo go
GO ?= $(GO_DEFAULT)
# The Go check-go unpacks on request, for this checkout alone: last on PATH, so an
# installed Go wins, and a dot directory, which ./... skips.
CHECKOUT != pwd
GO_DIST ?= $(CHECKOUT)/.go
GO_PATH := $(PATH):$(GO_DIST)/bin
# No colon on the line, which FreeBSD make would read as a rule
export PATH=$(GO_PATH)
# SIMD builds the presentation with GOEXPERIMENT=simd, under which
# lixenwraith/terminal's cell diff runs on AVX2, NEON or wasm SIMD128: auto where
# the toolchain takes the experiment, 1 to insist on it, 0 to leave it out.
SIMD ?= auto
# PATH passed by hand, as GNU make before 4.4 exports none to a != shell
GOEXP != case '$(SIMD)' in 1) ;; auto) PATH='$(GO_PATH)' GOEXPERIMENT=simd $(GO) env GOEXPERIMENT >/dev/null 2>&1 || exit 0 ;; *) exit 0 ;; esac; \
	e='$(GOEXPERIMENT)'; echo "GOEXPERIMENT=$${e:+$$e,}simd"
# purego's FreeBSD port builds its fakecgo as std to link without cgo; while no Go
# answers, as before check-go installs one, the host's system decides
GUI_GCFLAGS != goos=$$(PATH='$(GO_PATH)' $(GO) env GOOS 2>/dev/null || uname -s | tr '[:upper:]' '[:lower:]'); \
	[ "$$goos" != freebsd ] || echo '-gcflags=github.com/ebitengine/purego/internal/fakecgo=-std'
# purego, which the desktop window links, builds with cgo off on fewer platforms
# than the terminal does (not under Termux), and the window reads X11 as 64-bit
# systems lay it out, so a client build tries it first and names the
# terminal-only builds rather than leaving purego's errors to explain it.
WINDOW_CHECK = if $(GO) list -e -deps -tags "$(TAGS)" $(SRC) 2>/dev/null | grep -qx 'github.com/lixenwraith/terminal/window' && \
	! err=$$(case "$$($(GO) env GOOS)/$$($(GO) env GOARCH)" in windows/*) ;; */386|*/arm|*/mips|*/mipsle) echo 'X11 is read as 64-bit systems lay it out'; exit 1 ;; esac; \
		CGO_ENABLED=0 $(GO) build $(GO_BUILDFLAGS) $(GUI_GCFLAGS) github.com/lixenwraith/terminal/window 2>&1); then \
	printf '%s\n' "The desktop window does not build for $$($(GO) env GOOS)/$$($(GO) env GOARCH) with cgo off:" \
		"  $$(printf '%s\n' "$$err" | grep -v '^\#' | head -n 1)" "Build the terminal alone instead:" \
		"  make cli                     bin/vif-cli" \
		"  make release TAGS=vif_nogui  bin/vif, the binary make install installs" >&2; exit 1; fi

.DEFAULT_GOAL := help
# Goals run in the order given, so make release install installs what it built.
# Generated files are committed, so only dev, test and verify regenerate: a
# packager's build never rewrites the source it was given (doc/packaging.md §1).
.NOTPARALLEL:

.PHONY: help generate dev release headless cli gui android android-install android-toolchain update nolog wasm page windows run test verify arch-check clean check-go tools router serve install uninstall install-config purge wad-archive release-readme notices image image-check

help:
	@echo "Usage: make [target]"
	@echo ""
	@echo "Targets:"
	@echo "  dev      Build with race detector and debug symbols"
	@echo "  release  Build optimized binary (stripped, trimmed): the terminal, and on Linux and FreeBSD the desktop window -g opens"
	@echo "  headless Build dedicated-host binary without presentation or audio"
	@echo "  cli      Build bin/vif-cli, the terminal alone: no desktop window (vif_nogui)"
	@echo "  gui      Build bin/vif-gui, the release binary opening the desktop window by default (-g=false: the terminal)"
	@echo "  android  Build the Android debug APKs as bin/vif-debug-arm64.apk and bin/vif-debug-x86_64.apk; first names any JDK or SDK piece missing"
	@echo "  android-install Install the debug APK of the ABI of the device adb sees"
	@echo "  android-toolchain Install what android needs: Go and a JDK (asking first), the Android CLI"
	@echo "           and with it the SDK's platform, NDK and platform-tools (android/README.md)."
	@echo "           make android-toolchain update: update the CLI and the SDK's packages, move the build to"
	@echo "           the newest platform, NDK, Gradle and its plugin, and android/go.mod to the root's, its"
	@echo "           own modules (gomobile) to the newest; make android-toolchain install: the default"
	@echo "  nolog    Release build without logger"
	@echo "  wasm     Build WebAssembly binary for the browser page in web/ (logging omitted), with the page's scripts"
	@echo "  page     Write the page's terminal.js and worker.js into $(PAGE_DIR), from the terminal module and web/vif.js"
	@echo "  extension Build wasm, then pack the page as a Chrome extension: $(EXT_DIR) to load unpacked and"
	@echo "           $(EXT_ZIP) for the store (EXT_VERSION=$(EXT_VERSION); EXT_KEY: the store item's public key)"
	@echo "  windows  Cross-compile the terminal build for Windows/amd64 (the window omitted)"
	@echo "  windows-gui Cross-compile the window build for Windows/amd64 as bin/vif-gui.exe: no console, so"
	@echo "           no terminal; sound through the system's mixer"
	@echo "  windows-package Assemble that build as a release's zip holds it, in $(WINDOWS_DIR): bin/vif.exe"
	@echo "           and the terminal build as bin/vif-cli.exe, the wad beside their bin/, the licenses and a README"
	@echo "  tools    Build all auxiliary tools and cmds (includes vif-log, the log/journal viewer)"
	@echo "  router Build the website-to-K3s session router"
	@echo "  serve    Build wasm and http-server, then serve web/ directory (use PORT=8080 to change)"
	@echo "  run      Build (dev) and run the game"
	@echo "  test     Run the Go tests with the race detector"
	@echo "  install  Install binary, manual, launcher, completion and docs under $(PREFIX) and the"
	@echo "           wad as $(SYSCONFDIR)/vif; build first, as in make release install. A user who"
	@echo "           cannot write /usr/local/bin gets ~/.local and the user root"
	@echo "  uninstall Remove what install put under $(PREFIX), keeping $(SYSCONFDIR)/vif"
	@echo "  install-config Install the wad, keymaps, bot graphs, audio bank and vif.toml under $(VIF_CONFIG_DIR)"
	@echo "           (both: a keymap.toml or vif.toml already there is brought up to date, its lines kept)"
	@echo "  purge    Beside an install goal, as make install-config purge: first remove what an earlier"
	@echo "           install put in its root, a player's bot files, bank, keymap.toml and vif.toml with it"
	@echo "  wad-archive Pack the wad as vif/, the config root a player extracts ($(WAD_ARCHIVE))"
	@echo "  steam-linux Assemble the Linux Steam depot in $(STEAM_DIR)/linux: bin/vif opening its window by"
	@echo "           default, the wad beside its bin/, the licenses and a README"
	@echo "  steam-windows The same for Windows in $(STEAM_DIR)/windows, around bin/vif.exe"
	@echo "  steam-upload Send the assembled depots to Steam with steamcmd (STEAM_APP, STEAM_DEPOT_LINUX, STEAM_USER;"
	@echo "           STEAM_DEPOT_WINDOWS adds the Windows depot)"
	@echo "  release-readme Print the README of a release archive (RELEASE_TARGET=$(RELEASE_TARGET), RELEASE_LABEL=$(RELEASE_LABEL))"
	@echo "  notices  Write the licenses of Go and of every module the build links as $(NOTICES), as release does"
	@echo "           for install (GOOS, GOARCH, TAGS: another build's; NOTICES_OF=android: the Android library's)"
	@echo "  image    Build the dedicated-session container image (scratch, static, non-root)"
	@echo "  image-check Run the image's own config validation as its numeric user"
	@echo "  verify   Run tests, vet, and multi-arch compilation checks"
	@echo "  arch-check Verify pkg/ packages do not import internal/ (non-blocking)"
	@echo "  clean    Remove build artifacts"

$(BIN_DIR):
	mkdir -p $(BIN_DIR)

$(WEB_DIR):
	mkdir -p $(WEB_DIR)

check-go:
	@command -v $(GO) >/dev/null 2>&1 || script/toolchain.sh '$(GO)' '$(GO_DIST)'

generate: check-go
	$(GO) generate ./internal/manifest/...

dev: generate $(BIN_DIR)
	$(GOEXP) $(GO) build -race -tags "$(TAGS)" -o $(BIN_DIR)/$(BINARY) $(SRC)

serve: wasm $(BIN_DIR)
	$(GO) build $(GO_BUILDFLAGS) -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/http-server ./tool/http-server
	./$(BIN_DIR)/http-server -dir $(WEB_DIR) -port $(PORT)

# The font's license lies beside the atlas in the terminal module the build links,
# in the module cache or vendor/: release copies it for install, which runs no Go
release: check-go $(BIN_DIR) notices
	@$(WINDOW_CHECK)
	CGO_ENABLED=0 $(GOEXP) $(GO) build $(GO_BUILDFLAGS) $(GUI_GCFLAGS) -tags "$(TAGS)" -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(SRC)
	@dir=$$($(GO) list -m -f '{{.Dir}}' github.com/lixenwraith/terminal); \
	install -m 0644 "$${dir:-vendor/github.com/lixenwraith/terminal}/atlas/LICENSE" $(BIN_DIR)/LICENSE.font

# headless is a build profile, not merely -serve at runtime: renderer and audio
# constructors are absent from the dependency graph.
headless: check-go $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build $(GO_BUILDFLAGS) -tags "vif_headless $(TAGS)" -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-headless $(SRC)

# The window is in every Linux and FreeBSD build, Xlib, EGL and GLES 2 or desktop
# OpenGL loaded at run time through purego so cgo stays off: gui is the same binary
# opening it by default, for a desktop entry; cli leaves it out, for a machine with
# no X to load or none that purego builds for.
gui: check-go $(BIN_DIR)
	@$(WINDOW_CHECK)
	CGO_ENABLED=0 $(GOEXP) $(GO) build $(GO_BUILDFLAGS) $(GUI_GCFLAGS) -tags "vif_gui $(TAGS)" -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-gui $(SRC)

cli: check-go $(BIN_DIR)
	CGO_ENABLED=0 $(GOEXP) $(GO) build $(GO_BUILDFLAGS) -tags "vif_nogui $(TAGS)" -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-cli $(SRC)

# android is its own Go module and Gradle project: gomobile binds the Go host and
# each APK, one per ABI, packages wad/ as its assets. toolchain.sh checks the JDK
# and SDK before Gradle runs; only android-toolchain downloads them (android/README.md).
android: check-go $(BIN_DIR)
	$(GOEXP) android/toolchain.sh gradlew assembleDebug
	install -m 0644 android/app/build/outputs/apk/debug/app-arm64-v8a-debug.apk $(BIN_DIR)/$(BINARY)-debug-arm64.apk
	install -m 0644 android/app/build/outputs/apk/debug/app-x86_64-debug.apk $(BIN_DIR)/$(BINARY)-debug-x86_64.apk

# The device names its ABI as Android does, the APKs by its short name; toolchain.sh
# runs in android/, so the path is absolute
android-install:
	abi=$$(android/toolchain.sh adb shell getprop ro.product.cpu.abi | tr -d '\r') && \
	android/toolchain.sh adb install -r $(CHECKOUT)/$(BIN_DIR)/$(BINARY)-debug-$${abi%-v8a}.apk

# android-toolchain installs what android needs, or beside update, as in make
# android-toolchain update, moves all of it to the newest; install beside it is
# the default, and leaves install below alone
android-toolchain: check-go
	@case ' $(GOALS) ' in *' update '*) android/toolchain.sh update ;; *) android/toolchain.sh install ;; esac

# update itself does nothing: android-toolchain reads it among the goals
update:
	@case ' $(GOALS) ' in *' android-toolchain '*) ;; \
	*) echo "update: name android-toolchain beside it, as in make android-toolchain update" >&2; exit 1 ;; esac

# nolog strips logging: internal/vlog builds as a no-op stub and lixenwraith/log is not linked
nolog: check-go $(BIN_DIR)
	@$(WINDOW_CHECK)
	CGO_ENABLED=0 $(GOEXP) $(GO) build $(GO_BUILDFLAGS) $(GUI_GCFLAGS) -tags "novlog $(TAGS)" -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(SRC)

# wasm selects vlog/stub.go automatically; the mixer streams to the page's speakers.
# wasm_exec.js is the loader of the Go that built the binary, so it is copied
# from that toolchain on every build rather than kept as it was committed.
wasm: check-go $(WEB_DIR)
	GOOS=js GOARCH=wasm $(GOEXP) $(GO) build $(GO_BUILDFLAGS) -tags "$(TAGS)" -ldflags="$(GO_LDFLAGS)" -o $(WEB_DIR)/$(BINARY).wasm $(SRC)
	install -m 0644 "$$($(GO) env GOROOT)/lib/wasm/wasm_exec.js" $(WEB_DIR)/
	@$(MAKE) -s page
	@GOOS=js GOARCH=wasm $(MAKE) -s notices NOTICES=$(WEB_DIR)/NOTICES

# page writes the page's two scripts, which no commit holds: terminal.js is the
# terminal module's page.js, the screen and its input, qr's web/qr.js, the share
# button's QR code, and then web/vif.js, and worker.js is the terminal module's,
# each of the version go.mod names (web/modules.go keeps qr's); and beside them
# LICENSE.font, the license of the face vif.wasm embeds, to PAGE_DIR, web/ unless set.
page: check-go
	@set -eu; mod=github.com/lixenwraith/terminal; \
	$(GO) mod download $$mod $(QR_MOD); dir=$$($(GO) list -m -f '{{.Dir}}' $$mod); \
	qr=$$($(GO) list -m -f '{{.Dir}}' $(QR_MOD)); \
	[ -f "$$dir/web/page.js" ] || { echo "page: $$mod has no web/page.js in '$$dir'" >&2; exit 1; }; \
	[ -f "$$qr/web/qr.js" ] || { echo "page: $(QR_MOD) has no web/qr.js in '$$qr'" >&2; exit 1; }; \
	mkdir -p '$(PAGE_DIR)'; \
	cat "$$dir/web/page.js" "$$qr/web/qr.js" $(WEB_DIR)/vif.js >'$(PAGE_DIR)/terminal.js'; \
	install -m 0644 "$$dir/web/worker.js" '$(PAGE_DIR)/worker.js'; \
	install -m 0644 "$$dir/atlas/LICENSE" '$(PAGE_DIR)/LICENSE.font'

.PHONY: extension

# extension packs the page wasm built as a Chrome extension: EXT_DIR to load
# unpacked, EXT_ZIP for the store. The page is the site's but for the extension's
# two scripts, the address a shared link opens and the project page's link.
# EXT_KEY pins the unpacked build's id to the store item's; no zip carries it.
extension: wasm $(BIN_DIR)
	@set -eu; out='$(EXT_DIR)'; zip='$(EXT_ZIP)'; site=https://lixen.com; \
	swap() { FROM=$$2 TO=$$3 awk '$(EXT_SWAP_AWK)' "$$1" >"$$1.swap" && mv "$$1.swap" "$$1"; }; \
	case "$$out" in ''|/|.|..) echo "extension: refusing to build into '$$out'" >&2; exit 1 ;; esac; \
	command -v zip >/dev/null 2>&1 || { echo "extension: zip is not installed" >&2; exit 1; }; \
	printf '%s\n' '$(EXT_VERSION)' | awk -F. '$(EXT_VERSION_AWK)' || \
		{ echo "extension: EXT_VERSION '$(EXT_VERSION)' is not one to four integers up to 65535, not all zero" >&2; exit 1; }; \
	rm -rf "$$out"; install -d -m 0755 "$$out" "$$out/fonts"; \
	for f in index.html terminal.css terminal.js worker.js wasm_exec.js audio-worklet.js $(BINARY).wasm NOTICES LICENSE.font; do \
		install -m 0644 "$(WEB_DIR)/$$f" "$$out/$$f"; done; \
	for f in $(WEB_DIR)/fonts/*; do install -m 0644 "$$f" "$$out/fonts/"; done; \
	for f in $(PKG_DIR)/chrome/*; do install -m 0644 "$$f" "$$out/"; done; \
	install -m 0644 LICENSE "$$out/LICENSE"; \
	swap "$$out/index.html" '<script src="terminal.js"></script>' \
		'<script src="extension.js"></script><script src="terminal.js" data-worker="extension-worker.js" data-share="'"$$site"'/vif/wasm/"></script>'; \
	swap "$$out/index.html" '<a href="/vif/">' '<a href="'"$$site"'/vif/">'; \
	swap "$$out/manifest.json" '"version": "0.0.0"' '"version": "$(EXT_VERSION)"'; \
	install -d -m 0755 "$$(dirname "$$zip")"; rm -f "$$zip"; \
	packed=$$(cd "$$(dirname "$$zip")" && pwd)/$$(basename "$$zip"); \
	(cd "$$out" && zip -qrX "$$packed" .); \
	[ -z '$(EXT_KEY)' ] || swap "$$out/manifest.json" '"manifest_version": 3,' '"manifest_version": 3, "key": "$(EXT_KEY)",'; \
	echo "built $$out and $$zip, version $(EXT_VERSION)"

# windows is the terminal alone, in a console; windows-gui is the window alone,
# linked with no console. doc/multi-platform.md §4 lists what each lacks.
windows: check-go $(BIN_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=$(WINDOWS_ARCH) $(GOEXP) $(GO) build $(GO_BUILDFLAGS) -tags "vif_nogui $(TAGS)" -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY).exe $(SRC)

windows-gui: check-go $(BIN_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=$(WINDOWS_ARCH) $(GOEXP) $(GO) build $(GO_BUILDFLAGS) -tags "vif_gui $(TAGS)" -ldflags="-H=windowsgui $(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-gui.exe $(SRC)

# ascimage, the image tool, is built from the module go.mod requires, so it reads
# and writes the .aimg this vif loads
tools: check-go $(BIN_DIR)
	$(GO) build $(GO_BUILDFLAGS) -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/ ./tool/... github.com/lixenwraith/ascimage/cmd/ascimage

router: check-go $(BIN_DIR)
	$(GO) build $(GO_BUILDFLAGS) -ldflags="$(GO_LDFLAGS)" -o $(BIN_DIR)/vif-router ./tool/vif-router

test: generate
	$(GO) test -race ./...

# verify covers the build-tag matrix a single-target build would miss
verify: generate test
	$(GO) build ./...
	$(GO) build -tags novlog ./...
	$(GO) build -tags vif_noaudio ./...
	$(GO) build -tags vif_headless ./...
	$(GO) build -tags vif_nogui ./...
	CGO_ENABLED=0 $(GO) build $(GUI_GCFLAGS) ./...
	$(GO) test -tags vif_noaudio ./internal/... $(SRC)
	$(GO) test -tags vif_headless ./internal/manifest ./internal/system $(SRC)
	cd android && $(GO) vet ./... && $(GO) test ./...
	CGO_ENABLED=0 $(GO) test $(GUI_GCFLAGS) github.com/lixenwraith/terminal/window
	GOOS=js GOARCH=wasm $(GO) build ./...
	GOEXPERIMENT=simd $(GO) build ./...
	GOOS=js GOARCH=wasm GOEXPERIMENT=simd $(GO) build ./...
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -tags vif_nogui ./...
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -tags vif_gui ./...
	CGO_ENABLED=0 GOOS=windows GOARCH=386 $(GO) build -tags vif_nogui ./...
	CGO_ENABLED=0 GOOS=windows GOARCH=386 $(GO) build -tags vif_gui ./...
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 $(GO) build -tags vif_nogui ./...
	GOOS=linux GOARCH=386 $(GO) vet -tags vif_nogui ./...
	@if $(GO) list -deps -tags vif_headless $(SRC) | grep -Eq '/internal/render($$|/)|lixenwraith/audio$$'; then \
		echo "FAIL: vif_headless imports presentation or audio implementation"; exit 1; \
	fi
	@if GOOS=linux GOARCH=amd64 $(GO) list -deps -tags vif_nogui $(SRC) | grep -Eq 'ebitengine/purego|lixenwraith/terminal/window$$'; then \
		echo "FAIL: vif_nogui links purego or the desktop window, so it is no static binary"; exit 1; \
	fi
	@if GOOS=windows GOARCH=amd64 $(GO) list -deps -tags vif_gui $(SRC) | grep -q 'ebitengine/purego'; then \
		echo "FAIL: the Windows window build links purego"; exit 1; \
	fi
	@if GOOS=windows GOARCH=amd64 $(GO) list -deps -tags vif_nogui $(SRC) | grep -q 'lixenwraith/terminal/window$$'; then \
		echo "FAIL: vif_nogui links the desktop window on Windows"; exit 1; \
	fi
	@if GOOS=linux GOARCH=amd64 $(GO) list -deps $(SRC) | grep -q 'golang.org/x/sys/windows$$'; then \
		echo "FAIL: a Linux build links Windows' system calls"; exit 1; \
	fi
	@for sink in linux:pulse.go windows:wasapi.go:vif_nogui linux:alsa.go:vif_nogui; do \
		os=$${sink%%:*}; file=$${sink#*:}; also=$${file#*:}; file=$${file%%:*}; [ "$$also" = "$$file" ] && also=; \
		for tags in '' vif_nogui vif_noaudio vif_headless; do \
		files=$$(GOOS=$$os GOARCH=amd64 $(GO) list -f '{{.GoFiles}}' -tags "$$tags" $(SRC)) || exit 1; \
		case ":$$tags:" in "::"|":$$also:") wrong=lacks ;; *) wrong=builds ;; esac; \
		case "$$files" in *$$file*) has=builds ;; *) has=lacks ;; esac; \
		[ $$wrong != $$has ] || { echo "FAIL: $$os with tags '$$tags' $$has the speakers' $$file"; exit 1; }; \
	done; done
	$(GO) vet ./...
	CGO_ENABLED=0 $(GO) vet $(GUI_GCFLAGS) -tags vif_gui github.com/lixenwraith/terminal/window $(SRC)
	GOOS=windows GOARCH=amd64 $(GO) vet -tags vif_gui github.com/lixenwraith/terminal/window $(SRC)

run: dev
	./$(BIN_DIR)/$(BINARY)

# put creates only missing directories, so an install changes no existing mode.
# BSD install makes missing parents under the umask, and a private one carried
# through sudo would hide a system root from every other user. settings runs Go,
# which sudo can leave off PATH: without it, a file there is kept as it is.
INSTALL_FUNCS = umask 022; put() { [ -d "$${3%/*}" ] || install -d -m 0755 "$${3%/*}"; install -m "$$1" "$$2" "$$3"; echo "install $$3"; }; \
	settings() { if [ ! -e "$$2" ]; then put 0644 "$$1" "$$2"; \
		elif ! command -v $(GO) >/dev/null 2>&1; then echo "keep    $$2, not brought up to date: no $(GO) on PATH"; \
		else $(GO) run ./tool/vif-settings "$$2" || echo "keep    $$2, not brought up to date"; fi; }
# The goals on the command line, as GNU make and FreeBSD make each name them
GOALS = $(MAKECMDGOALS)$(.TARGETS)
# The wad mirrors the installed layout, so a copy is the install: shipped files are
# replaced, a player's kept, and the keymap.toml and vif.toml already there brought up
# to this build's (tool/vif-settings). The goal purge, wherever it stands, has it
# first remove the shipped categories, bot/ and audio/bank/ whole among them, and
# those two files: here, so an install's own checks pass before anything goes.
INSTALL_ROOT = case "$$root" in ''|/) echo "refusing to install into '$$root'" >&2; exit 1 ;; esac; \
	case ' $(GOALS) ' in *' purge '*) \
		for old in $(WAD_DIR)/*/ $(WAD_DIR)/scenario/*/ bot/ audio/bank/ input/keymap.toml vif.toml; do \
			old=$${old%/}; old=$${old\#$(WAD_DIR)/}; \
			[ "$$old" = scenario ] || [ ! -e "$$root/$$old" ] || { rm -rf "$$root/$$old"; echo "remove  $$root/$$old"; }; \
		done ;; \
	esac; \
	for src in $$(find $(WAD_DIR) -type f); do put 0644 "$$src" "$$root/$${src\#$(WAD_DIR)/}"; done; \
	for src in $(BOT_DIR)/*.toml; do put 0644 "$$src" "$$root/bot/$${src\#\#*/}"; done; \
	for src in $(BANK_DIR)/*.toml; do put 0644 "$$src" "$$root/audio/bank/$${src\#\#*/}"; done; \
	settings $(KEYMAP_SRC) "$$root/input/keymap.toml"; \
	put 0644 $(VIM_KEYMAP_SRC) "$$root/input/vim.toml"; \
	settings $(SETTINGS_SRC) "$$root/vif.toml"; \
	[ -d "$$root/scenario/downloads" ] || install -d -m 0755 "$$root/scenario/downloads"

install-config:
	@set -eu; $(INSTALL_FUNCS); root='$(VIF_CONFIG_DIR)'; $(INSTALL_ROOT)

# purge itself removes nothing: INSTALL_ROOT reads it among the goals
purge:
	@case ' $(GOALS) ' in *' install '*|*' install-config '*) ;; \
	*) echo "purge: name install or install-config beside it, as in make install-config purge" >&2; exit 1 ;; esac

# wad-archive is that same install as one file, unpacking as vif/ into the
# directory that holds a config root: ~/.config, /usr/local/etc or %AppData%. The
# release publishes it because a binary alone resolves only the embedded scenario.
wad-archive: $(BIN_DIR)
	@set -eu; $(INSTALL_FUNCS); \
	stage=$$(mktemp -d); \
	trap 'rm -rf "$$stage"' EXIT; \
	root="$$stage/vif"; install -d -m 0755 "$$root"; \
	{ $(INSTALL_ROOT); } >/dev/null; \
	install -m 0644 LICENSE "$$root/LICENSE"; \
	tar -C "$$stage" $(TAR_ROOT_OWNER) -czf $(WAD_ARCHIVE) vif; \
	echo "packed $(WAD_ARCHIVE)"

.PHONY: steam-linux steam-windows steam-upload windows-gui windows-package

# WINDOW_PACKAGE assembles the window build of $$os in $$out, from an empty
# directory, to run where it lies: bin/vif with the wad beside that bin/, where the
# binary finds it as a checkout's does (doc/filesystem-layout.md §3), the licenses
# and the README of $$readme; with cli set, the terminal build beside it as
# bin/vif-cli. $$arch, else amd64, whatever the host, which needs no GUI_GCFLAGS.
WINDOW_PACKAGE = set -eu; $(INSTALL_FUNCS); \
	[ -n "$${out%/*}" ] || { echo "$@: no directory to assemble in" >&2; exit 1; }; \
	exe=; ld=; case "$$os" in windows) exe=.exe; ld=-H=windowsgui ;; esac; arch=$${arch:-amd64}; \
	rm -rf "$$out"; install -d -m 0755 "$$out/bin"; \
	CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GOEXP) $(GO) build $(GO_BUILDFLAGS) -tags "vif_gui $(TAGS)" -ldflags="$$ld $(GO_LDFLAGS)" -o "$$out/bin/$(BINARY)$$exe" $(SRC); \
	[ -z "$${cli:-}" ] || CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GOEXP) $(GO) build $(GO_BUILDFLAGS) -tags "vif_nogui $(TAGS)" -ldflags="$(GO_LDFLAGS)" -o "$$out/bin/$(BINARY)-cli$$exe" $(SRC); \
	root="$$out/wad"; { $(INSTALL_ROOT); } >/dev/null; \
	install -m 0644 LICENSE "$$out/LICENSE"; \
	GOOS=$$os GOARCH=$$arch $(MAKE) -s notices TAGS="vif_gui $(TAGS)" NOTICES="$$out/NOTICES" >/dev/null; \
	dir=$$($(GO) list -m -f '{{.Dir}}' github.com/lixenwraith/terminal); \
	install -m 0644 "$${dir:-vendor/github.com/lixenwraith/terminal}/atlas/LICENSE" "$$out/LICENSE.font"; \
	$(MAKE) -s release-readme RELEASE_TARGET="$$readme" >"$$out/README.md"; \
	echo "assembled $$out"

# A Steam depot is what Steam installs whole, a directory a platform under STEAM_DIR
steam-linux: check-go
	@out='$(STEAM_DIR)/linux' os=linux readme=steam-linux; $(WINDOW_PACKAGE)

steam-windows: check-go
	@out='$(STEAM_DIR)/windows' os=windows readme=steam-windows; $(WINDOW_PACKAGE)

# windows-package is the same layout as a release's Windows zip holds it, the
# terminal build beside the window's
windows-package: check-go
	@out='$(WINDOWS_DIR)' os=windows arch='$(WINDOWS_ARCH)' readme=windows-$(WINDOWS_ARCH) cli=1; $(WINDOW_PACKAGE)

# steam-upload hands steamcmd (STEAMCMD) the depots assembled, as the builder
# account STEAM_USER, with the build scripts of deploy/package/steam filled in: the
# Linux depot, and the Windows one where STEAM_DEPOT_WINDOWS names it. steamcmd asks
# for the password and Steam Guard code itself, unless a login it saved is in place
# (doc/packaging.md §9).
steam-upload:
	@set -eu; dir="$$(cd '$(STEAM_DIR)' 2>/dev/null && pwd)" || { echo "steam-upload: make steam-linux first" >&2; exit 1; }; \
	[ -x "$$dir/linux/bin/$(BINARY)" ] || { echo "steam-upload: make steam-linux first" >&2; exit 1; }; \
	for v in STEAM_APP='$(STEAM_APP)' STEAM_DEPOT_LINUX='$(STEAM_DEPOT_LINUX)' STEAM_USER='$(STEAM_USER)'; do \
		case "$$v" in *=) echo "steam-upload: set $${v%=}, as in make steam-upload STEAM_APP=... STEAM_DEPOT_LINUX=... STEAM_USER=..." >&2; exit 1 ;; esac; \
	done; \
	scripts='app_build depot_build_linux'; drop='/@DEPOT_WINDOWS@/d'; \
	if [ -n '$(STEAM_DEPOT_WINDOWS)' ]; then \
		[ -f "$$dir/windows/bin/$(BINARY).exe" ] || { echo "steam-upload: make steam-windows first" >&2; exit 1; }; \
		scripts="$$scripts depot_build_windows"; drop='/@NO_DEPOT@/d'; \
	fi; \
	desc="$$(git describe --tags --always --dirty 2>/dev/null || echo unknown)"; \
	for f in $$scripts; do \
		sed -e "$$drop" -e 's/@APP@/$(STEAM_APP)/g' -e 's/@DEPOT_LINUX@/$(STEAM_DEPOT_LINUX)/g' \
			-e 's/@DEPOT_WINDOWS@/$(STEAM_DEPOT_WINDOWS)/g' -e "s/@DESC@/$$desc/g" \
			$(PKG_DIR)/steam/$$f.vdf >"$$dir/$$f.vdf"; \
	done; \
	'$(STEAMCMD)' +login '$(STEAM_USER)' +run_app_build "$$dir/app_build.vdf" +quit

# release-readme prints the README a release archive carries, rendered from
# deploy/package/release-readme.md with the blocks tagged for RELEASE_TARGET.
release-readme:
	@case '$(RELEASE_TARGET)' in \
	linux-amd64) tags='linux client' name='Linux amd64' ;; \
	linux-arm64) tags='linux client' name='Linux arm64' ;; \
	linux-386) tags=cli name='Linux 32-bit x86' ;; \
	linux-armv7) tags=cli name='Linux 32-bit ARM, ARMv7 and later' ;; \
	linux-amd64-headless) tags=headless name='Linux amd64, the game server' ;; \
	freebsd-amd64) tags='freebsd client' name='FreeBSD amd64' ;; \
	windows-amd64) tags='zip winfolder' name='Windows amd64' ;; \
	windows-386) tags='zip winfolder' name='Windows 32-bit' ;; \
	steam-linux) tags='steam steamlinux' name='Steam on Linux' ;; \
	steam-windows) tags='steam winfolder' name='Steam on Windows' ;; \
	web) tags=web name='the browser' ;; \
	*) echo "release-readme: no README for RELEASE_TARGET=$(RELEASE_TARGET)" >&2; exit 1 ;; \
	esac; \
	case '$(RELEASE_LABEL)' in nightly) tags="$$tags nightly" ;; esac; \
	awk -v tags=" $$tags " -v label='$(RELEASE_LABEL)' -v target='$(RELEASE_TARGET)' -v name="$$name" \
		'$(RELEASE_README_AWK)' $(PKG_DIR)/release-readme.md

# What a build links, a line a package: its module's path, version and directory,
# which a vendored tree leaves empty. The build is the one GOOS, GOARCH and TAGS
# name, the host's release unless set; NOTICES_OF=android is the Android library,
# both ABIs, into which gomobile links x/mobile, and a page's, GOOS js, carries
# qr's web/qr.js too, which page puts in terminal.js.
NOTICE_MODS = if [ '$(NOTICES_OF)' = android ]; then \
		for arch in arm64 amd64; do GOOS=android GOARCH=$$arch $(GO) -C android list -deps -f '{{with .Module}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}' ./game || exit 1; done; \
		$(GO) -C android mod download golang.org/x/mobile && \
		$(GO) -C android list -m -f '{{.Path}}|{{.Version}}|{{.Dir}}' golang.org/x/mobile; \
	else CGO_ENABLED=0 $(GO) list -deps -tags "$(TAGS)" -f '{{with .Module}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}' $(SRC) && \
		if [ "$$($(GO) env GOOS)" = js ]; then $(GO) mod download $(QR_MOD) && \
			$(GO) list -m -f '{{.Path}}|{{.Version}}|{{.Dir}}' $(QR_MOD); fi; fi

# notices writes the licenses a binary copy carries: Go's, then each linked module's
# license, copying and notice files from the module cache or vendor/, so a new
# dependency brings its own and one with none at its root stops the target. A
# distribution's Go keeps its LICENSE outside GOROOT; the corpus carries the same
# one (doc/packaging.md §1).
notices: check-go
	@set -eu; self=$$(sed -n 's/^module //p' go.mod); rule=$$(printf '%72s' '' | tr ' ' '='); \
	mods=$$($(NOTICE_MODS)); \
	goroot=$$($(GO) env GOROOT); [ -f "$$goroot/LICENSE" ] || goroot=$(WAD_DIR)/content; \
	mkdir -p "$$(dirname '$(NOTICES)')"; \
	{ printf 'Go|%s|%s\n' "$$($(GO) env GOVERSION | sed 's/^go//')" "$$goroot"; \
	  printf '%s\n' "$$mods" | grep -v "^$$self[/|]" | LC_ALL=C sort -u; } | \
	while IFS='|' read -r mod ver dir; do \
		[ -n "$$dir" ] || dir=vendor/$$mod; \
		files=$$(ls "$$dir" | grep -iE '^(licen[cs]e|copying|notice)' || true); \
		[ -n "$$files" ] || { echo "notices: $$mod $$ver has no license file at its root, $$dir" >&2; exit 1; }; \
		printf '%s\n%s %s\n%s\n\n' "$$rule" "$$mod" "$$ver" "$$rule"; \
		for f in $$files; do cat "$$dir/$$f" || exit 1; echo; done; \
	done >'$(NOTICES)' || { rm -f '$(NOTICES)'; exit 1; }; \
	echo "wrote $(NOTICES)"

# install puts the binary, the wad as the config root $(SYSCONFDIR)/vif, the
# licenses, the manual, the desktop entry and icons, shell completion and the
# documentation under PREFIX, once it can write all three places. Nothing it
# installs is compiled here, so a packager controls the build flags.
install:
	@set -eu; \
	case ' $(GOALS) ' in *' android-toolchain '*) exit 0 ;; esac; \
	[ -x $(BIN_DIR)/$(BINARY) ] || { echo "$(BIN_DIR)/$(BINARY) is not built: make release first, as in make release install" >&2; exit 1; }; \
	[ -f '$(NOTICES)' ] || { echo "$(NOTICES) is not made: make notices first, as make release does" >&2; exit 1; }; \
	[ -f $(BIN_DIR)/LICENSE.font ] || { echo "$(BIN_DIR)/LICENSE.font is not made: make release first" >&2; exit 1; }; \
	for d in '$(PREFIX)/bin' '$(PREFIX)/share' '$(SYSCONFDIR)/vif'; do d='$(DESTDIR)'"$$d"; \
		while [ ! -e "$$d" ]; do d=$$(dirname "$$d"); done; \
		[ -w "$$d" ] || { echo "no write access to $$d: sudo make install, or set PREFIX and SYSCONFDIR" >&2; exit 1; }; \
	done; \
	if [ '$(USER_INSTALL)' = yes ] && [ '$(PREFIX)' = '$(PREFIX_DEFAULT)' ]; then \
		echo "/usr/local/bin is not writable: installing for $$(id -un) under $(PREFIX) and $(SYSCONFDIR)/vif (sudo make install: system-wide)"; fi; \
	$(INSTALL_FUNCS); root='$(DESTDIR)$(SYSCONFDIR)/vif'; $(INSTALL_ROOT); \
	dest='$(DESTDIR)$(PREFIX)'; \
	put 0755 $(BIN_DIR)/$(BINARY) "$$dest/bin/$(BINARY)"; \
	put 0644 LICENSE "$$dest/share/licenses/vif/LICENSE"; \
	put 0644 '$(NOTICES)' "$$dest/share/licenses/vif/NOTICES"; \
	put 0644 $(BIN_DIR)/LICENSE.font "$$dest/share/licenses/vif/LICENSE.font"; \
	put 0644 doc/vif.6 "$$dest/share/man/man6/vif.6"; \
	put 0644 $(PKG_DIR)/vif.desktop "$$dest/share/applications/vif.desktop"; \
	put 0644 $(PKG_DIR)/vif.svg "$$dest/share/icons/hicolor/scalable/apps/vif.svg"; \
	put 0644 $(PKG_DIR)/vif-symbolic.svg "$$dest/share/icons/hicolor/symbolic/apps/vif-symbolic.svg"; \
	put 0644 $(PKG_DIR)/vif.bash "$$dest/share/bash-completion/completions/vif"; \
	put 0644 $(PKG_DIR)/_vif "$$dest/share/zsh/site-functions/_vif"; \
	put 0644 $(PKG_DIR)/vif.fish "$$dest/share/fish/vendor_completions.d/vif.fish"; \
	for src in README.md doc/*.md; do put 0644 "$$src" "$$dest/share/doc/vif/$$src"; done; \
	[ -n '$(DESTDIR)' ] || case ":$$PATH:" in *':$(PREFIX)/bin:'*) ;; *) echo "note:   $(PREFIX)/bin is not on PATH" ;; esac

# uninstall removes what install put under PREFIX. It keeps the config root:
# a user install's holds the player's settings.
uninstall:
	@set -eu; dest='$(DESTDIR)$(PREFIX)'; \
	if [ '$(USER_INSTALL)' = yes ] && [ '$(PREFIX)' = '$(PREFIX_DEFAULT)' ]; then \
		echo "/usr/local/bin is not writable: uninstalling under $(PREFIX) (sudo make uninstall: system-wide)"; fi; \
	for f in bin/$(BINARY) share/man/man6/vif.6 share/applications/vif.desktop \
		share/icons/hicolor/scalable/apps/vif.svg share/icons/hicolor/symbolic/apps/vif-symbolic.svg \
		share/bash-completion/completions/vif share/zsh/site-functions/_vif \
		share/fish/vendor_completions.d/vif.fish share/doc/vif share/licenses/vif; do \
		if [ -e "$$dest/$$f" ]; then rm -rf "$$dest/$$f"; echo "remove  $$dest/$$f"; fi; \
	done; \
	root='$(DESTDIR)$(SYSCONFDIR)/vif'; [ ! -d "$$root" ] || echo "keep    $$root (the wad and settings)"

# image builds the deployment artifact from the repository root, which is the
# context deploy/docker/Dockerfile expects. The revision is stamped as an OCI
# label; the Go toolchain stamps the same commit into the binary's build info.
image:
	$(CONTAINER_ENGINE) build \
		-f deploy/docker/Dockerfile \
		--build-arg VERSION=$(IMAGE_VERSION) \
		--build-arg REVISION=$(IMAGE_REVISION) \
		-t $(IMAGE):$(IMAGE_TAG) .
	@echo "built $(IMAGE):$(IMAGE_TAG) at revision $(IMAGE_REVISION)"

# image-check runs what the workload's init container runs, against the image that
# would be deployed and as the user it would run as. A scratch image has no shell,
# so this is also the only way to prove the binary starts at all.
image-check:
	$(CONTAINER_ENGINE) run --rm --read-only --user 65532:65532 \
		--network none --cap-drop ALL --security-opt no-new-privileges \
		$(IMAGE):$(IMAGE_TAG) -check -d

# arch-check covers architectural boundaries, isolated from standard build blockers.
# The list of packages is snapshot dynamically at execution to avoid build delays across other targets.
arch-check:
	@pkgs="$(ARCH_LEAF_PKGS)"; pkgs="$${pkgs:-$$($(GO) list ./pkg/... 2>/dev/null | tr '\n' ' ')}"; \
	if [ -z "$$pkgs" ]; then echo "arch-check: no packages found in pkg/"; exit 0; fi; \
	bad=$$($(GO) list -deps $$pkgs | grep 'vif/internal' || true); \
	if [ -n "$$bad" ]; then echo "FAIL: leaf package(s) import internal:"; echo "$$bad"; exit 1; fi; \
	echo "arch-check: $$pkgs clean"

clean:
	rm -rf $(BIN_DIR) android/build android/app/build
