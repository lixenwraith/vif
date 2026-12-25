# vif for Android

The Android host of [Multi-platform §8](../doc/multi-platform.md#8-adding-another-renderer-or-android-host):
the game runs in-process through a `gomobile bind` library, presents on a
`SurfaceView` and plays through an `AudioTrack`. Nothing in the simulation knows.

| Path | What |
|---|---|
| `go.mod`, `game/` | The Go host, a module of its own so the repository's `go build ./...` never sees gomobile. `game.Start` builds an `app.Config`, and an `app.Host` of the view and the speakers, and hands both to `app.Run`. The view's grid, its keys and touches as events and its frames are `terminal/android`'s (`View`), of lixenwraith/terminal. |
| `app/` | The Java app: `MainActivity` (lifecycle, assets, Back, and for nearby games the device's networks and the Wi-Fi multicast lock), `StartScreen` (what the app opens on), `GameView` (render thread, taps, keys), `MenuDialog` (the configuration menu, drawn from the run's snapshot), `CellDrawer` (`OnCanvas`, and `FromRaster`, the fallback), `Speaker`; `res/` holds `../lixen-logo.svg` as the vector `logo`, which the start screen shows, Android's splash screen insets to the start screen's size on its page (`themes.xml`) and the launcher icon insets on black, with its lines alone as the themed icon; `assets/fonts/` holds the site's font, which the start screen and the menu draw their text in, Hack Nerd Font Regular as TrueType, with its license. |
| `../wad/` | Packaged as the APK's `assets/wad/` and copied to the app's files directory once per install, where the game reads it as its system root. |
| `../LICENSE`, `NOTICES` | Packaged as assets beside it, with the license of Hack, the font cells are drawn in (MIT and Bitstream Vera), as `LICENSE.font`, the terminal module's `atlas/LICENSE`: Gradle copies it, and has `make notices NOTICES_OF=android` write `NOTICES`, the licenses of Go and of the modules the library links, on every build, so `./gradlew` alone needs `make` on `PATH`. |
| `files/config/vif/vif.toml` | The user root's settings, read and written back as a terminal run does: each `[play]` value as it changes, and the zoom a pinch leaves in `[presentation] cell`, the file created at the first change. No permission: the app's own directory. |
| `toolchain.sh` | What the build needs: `make android` checks it, and `go.mod` here against the root's, before Gradle runs; `make android-toolchain` installs it and `make android-toolchain update` moves it to the newest. |

## Frames

A drawer is made of a texture, `Game.atlas()` and then each one `Game.atlasChanged()`
hands over, and takes the frames of `Game.frame()`, both laid out in terminal's
[glyph/README.md](https://github.com/lixenwraith/terminal/blob/main/glyph/README.md#the-texture).
`CellDrawer.OnCanvas` keeps the texture's slots, one a glyph, as a mask it paints a
frame's cells from. A glyph that a face of the font's draws (`glyph.Font.Fallback`) has
no slot until a frame shows it: behind that frame's cells come the word 0xffffffff, the
count of slots there are now and the rows of those it made. The drawer takes them into
its mask, grown to the count, and only then paints the cells, which name them. The
game's font has no face, so its frames end with their cells. `CellDrawer.FromRaster`
shows the pixels Go's raster painted, a whole picture a frame.

## Build

Needs Go (the version in `go.mod`), a JDK (Gradle's wrapper starts on its `java`,
and gomobile compiles the binding with the `javac` on `PATH`), and an Android SDK
holding the platform and NDK `app/build.gradle.kts` names, its license accepted.
The SDK is `sdk.dir=<path>` in `android/local.properties` (ignored by git), else
`ANDROID_HOME`, else Android Studio's default, `~/Android/Sdk`
(`~/Library/Android/sdk` on macOS). The first build downloads Gradle, the JDK 21
it builds on and the SDK build tools; later builds reuse them, and Gradle's build and
configuration caches (`gradle.properties`) rerun only what changed.

```bash
make android                   # names every missing piece and its fix, else bin/vif-debug-arm64.apk and -x86_64.apk
make android-toolchain         # installs the missing pieces, as make android-toolchain install does
make android-toolchain update  # moves the Android CLI, the SDK's packages and the build's pins to the newest
make android-install           # adb install -r the APK of the device's ABI, adb from PATH or the SDK
```

`make android` reports the JDK and SDK pieces it lacks and installs none of them.
`make android-toolchain` offers Go as every target that compiles does, and the
system's JDK package, installing it on a yes; then the Android CLI, run with
`--no-metrics`, installs the platform, NDK and `platform-tools` into the SDK
(`android sdk install`) and records their license, under the terms it shows on its
first run. With no `android` on `PATH`, in `~/.local/bin` or in the SDK's
command-line tools (22.0 and newer ship it), it first installs the CLI's launcher
into `~/.local/bin`, as Google's installer does; the launcher keeps the CLI in
`~/.android`. It records `sdk.dir` when nothing named the SDK.

`make android-toolchain update` has the CLI update itself (`android update`) and
every package the SDK holds, the emulator and system images included (`android sdk
update --no-downgrade`). It then moves the build's pins to the newest stable
release: the platform and NDK in `app/build.gradle.kts` (`android sdk list --all`),
the Android Gradle plugin in `build.gradle.kts` (Google's Maven), and Gradle (its
wrapper, checked against the distribution's SHA-256, and the daemon's JDK 21 by
`updateDaemonJvm`). `go.mod` here takes the root's version of each module both
require and the newest of the ones only it requires, gomobile's and what gomobile
is built from. It installs what the new pins name as `make android-toolchain` does
and lists what moved, to build and commit. `targetSdk` and `minSdk` stay, since
they change what the app does on a phone.
Google ships the SDK's tools for Linux, macOS and Windows only; on FreeBSD, build
the APK on one of those.

`bindGo` builds gomobile and gobind at the versions `go.mod` pins, binds `./game`
for arm64 and x86_64 into `app/build/gomobile/vif.aar`, and an APK for each lands
in `app/build/outputs/apk/debug/`: a phone takes arm64, an emulator x86_64. It
binds with `-tags=color_nolut256`: the view draws in truecolor, so the library
carries none of color's 256-color table, 256 KiB an ABI. It binds again when a
source of the library, Go's version or `app/build.gradle.kts` (which pins the
NDK) changes, never for a test: a test edited under `internal/`
once rebound it, and `assembleDebug` took 27.5 s on two workers under a 200% CPU
quota; it takes 4.1 s since, and a build with nothing to do 3.4 s. Its
library is stored uncompressed and loaded from the APK in place. Gradle packages a
debug APK whole on every build, as it does a release (`gradle.properties`), so
rebuilding never grows it. This module requires at least
what the root's `go.mod` does, so a dependency bump there runs
`go -C android mod tidy` in the same commit; until it does, `make android` names
each module behind and what requires it. `make verify` vets and tests this
module's Go side with the rest.

## Nightly

The release workflow (`.github/workflows/release.yml`) builds
`vif-nightly-android-arm64.apk` and `vif-nightly-android-x86_64.apk` every night,
and `vif-<version>-android-<abi>.apk` on a tag, with
`android/toolchain.sh gradlew assembleRelease` on the runner's SDK: Android 11 and
newer, published under the repository's `nightly` release. Its `versionCode` is
the workflow's run number, so each build installs over the one before it. It is
signed with the release key; `make android` signs with the machine's own debug
key, so a local build and a nightly do not install over each other: uninstall
one first, which erases the app's `vif.toml`, keymap, sign-ins, places and journals
for good (the app allows no backup).
`adb install -r vif-nightly-android-arm64.apk` installs it on a phone, as does the
phone's browser once it may install apps; an emulator takes the x86_64 one.

## Run

```bash
adb shell am start -n com.lixen.vif/.MainActivity
```

The app opens on its start screen, in lixen.com's dark theme: the logo at the
center, "Tap to start" under it on the site's blue button, and a `?` in the corner
that opens the touch controls in a window nearly the screen's size, which its ×,
Back or a tap outside closes. Android's splash screen, up while the app loads, is
the same page with the logo 128 dp across in the same place, so when it goes only
the buttons appear, fading in. The run starts behind
it, paused at its first tick and silent, and a tap anywhere else lifts the screen
off the game; a screen turned first starts that game over at its new size. Back
there is the system's, and no key reaches the game until the tap.
A browser shows the same screen in the same words and waits for its tap too; a
desktop's asks for a click or a key instead, and a terminal or the desktop window
draws its own over the waiting game.

A cell is 12 dp tall (`android.DefaultCell`) until a pinch zooms it, and the grid the view
holds is stretched over the view edge to edge. Add `--ez raster true` to paint with
Go's software raster instead of the Canvas drawer. `adb logcat -s vif` prints the
render thread's frame time every five seconds: frames painted per second, mean, p95
and max of take, paint and post.

Controls: a tap is a left press and release on the cell under it, a finger moved
while down drags the cursor, and one held on the status bar opens the
configuration menu, which the app draws with its own widgets from the run's
snapshot ([Menu: Android and the
browser](../doc/config-menu.md#android-and-the-browser)): pages that expand in
place, switches, radio lists, − and + steppers, radio rows, buttons that confirm
a destructive action, fields with the keyboard each takes, a search field, and
the status line at the foot; Back closes the innermost window, clears a search,
then the menu, and a hardware keyboard's `j`/`k`, `h`/`l`, `/`, `q`, Escape,
Ctrl-G, F10 and F1 work as in the terminal's menu; keys, a
hardware keyboard's or the system keyboard's, arrive as a terminal reports them;
the keyboard's paste button, the Paste key, Ctrl-Shift-V and Shift-Insert type the
clipboard's text, a `:join` link copied from the lobby for one, however long;
three taps on the status bar, each lifted within 0.3 s and the next within half a
second, raise or drop the system keyboard, landing anywhere on the bar (the strip
above the keyboard stands for it; a bar drawn under 48 dp, Android's touch target,
takes taps and the menu's hold on the view's bottom 48 dp, a finger held there
wobbling as it may) and each finger straying up to Android's double tap slop; a second finger landing with the first lets its press go, one
joining a finger held or dragging being play; a pinch zooms the cell from 4 to 40 dp, the browser's range
too, never under the font's smallest cell, 6x12 pixels, the grid refitting as it does on a
rotation (a `crop_on_resize` map crops to it) and the cell kept in `vif.toml`'s
`[presentation] cell` for the next run; two taps near each other within
`MouseDoubleClickWindow` fire special; with mouse input disabled a press on the
status bar still opens the menu; Back is Escape; `:q` quits. The keyboard
covers the picture rather than resizing it, which on a `crop_on_resize` map would
delete what it covered; while it is up the left half of the status bar's bottom
row, its mode and input, is drawn again just above the keyboard at twice its size,
the input kept to that half so what is typed can be read; a rotation still
resizes. Back is Escape, which opens the menu from Normal mode; Home sends the app
to the background, a solo game paused.

## Test

`go test ./...` here covers the menu crossing the binding, the texture a run's
drawer is first handed, the slots behind a probe's frames, and that
`MenuDialog.java` and the page's `web/vif.js` name the node kinds, ops and field
inputs the run's snapshot uses; the tap and key mapping and the swap of a strike's
texture on a zoom are `terminal/android`'s tests, the frame hand-off `terminal`'s,
and that a cell frame painted from a strike's texture is the raster's pixels
`terminal/glyph`'s. On a device or emulator, `./gradlew connectedDebugAndroidTest`
checks `CellDrawer.OnCanvas` against `glyph.Raster` pixel for pixel on Android's own
Canvas, at each of the font's cell sizes and on both probes of `Game.newProbe`:
every glyph the shipped font has, and glyphs, a pair and a cluster of a face drawn
in code, whose frames bring their slots to a mask made before them, then to one made
of the texture after, as a zoom hands it over. A frame of its own checks that the
mask grows to the slots named and keeps those it held. The face's probe keeps each
color channel all or nothing: in any other color a Canvas may round a pixel the face
covers in part a level or two of 255 off the raster's.

[Development §12](../doc/development.md#android) runs the same with no device. The
device test runs on every device adb sees and uninstalls the app from each
afterwards, its files with it: name one, as `ANDROID_SERIAL=emulator-5554`, when a
phone you play on is plugged in. An install that fails still ends in `BUILD
SUCCESSFUL`, with no test run: `app/build/outputs/androidTest-results/` has the
count.

A headless emulator with `-gpu host` has crashed when an install killed the
running app; `-gpu swiftshader_indirect` does not, at a slower GPU.
