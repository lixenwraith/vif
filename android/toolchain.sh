#!/bin/sh
# What make android needs: Go, a JDK, and an Android SDK holding the platform and
# NDK app/build.gradle.kts names. "gradlew ARGS" names every missing piece and
# every module go.mod lists below its build, else runs the wrapper; "adb ARGS"
# runs adb from PATH or the SDK. Only "install", which sets the missing pieces up
# with the Android CLI, and "update", which moves them to the newest, download.
set -eu
cd "$(dirname "$0")"

die() {
	printf '%s\n' "$*" >&2
	exit 1
}

# The platform is the SDK's directory for API N.M, as the plugin names it
platform=$(sed -n 's/^ *version = release(\([0-9]*\)) { minorApiLevel = \([0-9]*\) }$/android-\1.\2/p' app/build.gradle.kts)
ndk=$(sed -n 's/^ *ndkVersion = "\(.*\)"$/\1/p' app/build.gradle.kts)
if [ -z "$platform" ] || [ -z "$ndk" ]; then
	die "android/toolchain.sh: app/build.gradle.kts names no compileSdk release(N) { minorApiLevel = M } or ndkVersion"
fi

# The SDK the Android Gradle plugin reads: sdk.dir, then ANDROID_HOME; with
# neither, gomobile's default, where Android Studio installs one.
sdk_dir=$(sed -n 's/^sdk\.dir *[=:] *//p' local.properties 2>/dev/null | tail -n 1)
sdk=${sdk_dir:-${ANDROID_HOME:-}}
if [ -z "$sdk" ]; then
	case $(uname -s) in
	Darwin) sdk=$HOME/Library/Android/sdk ;;
	*) sdk=$HOME/Android/Sdk ;;
	esac
fi

# The Android CLI: PATH's, else where Google's installer and bootstrap put it, else
# the launcher the command-line tools ship from 22.0. An SDK's tools/android is the
# retired SDK Tools' manager, not the CLI.
android=
for a in "$(command -v android || :)" "$HOME/.local/bin/android" "$sdk"/cmdline-tools/*/bin/android; do
	case $a in '' | */tools/android) continue ;; esac
	if [ -x "$a" ]; then
		android=$a
		break
	fi
done

# gradlew starts the java JAVA_HOME names, else PATH's; gomobile runs javac from PATH.
java=java
[ -z "${JAVA_HOME:-}" ] || java=$JAVA_HOME/bin/java

have_jdk() {
	command -v "$java" >/dev/null 2>&1 && command -v javac >/dev/null 2>&1
}

jdk_package() {
	if [ -f /etc/arch-release ]; then
		echo "sudo pacman -S jdk21-openjdk"
	elif [ -f /etc/debian_version ]; then
		v=21
		apt-cache show openjdk-21-jdk-headless >/dev/null 2>&1 || v=17
		echo "sudo apt install openjdk-$v-jdk-headless"
	elif [ -f /etc/fedora-release ]; then
		echo "sudo dnf install java-21-openjdk-devel"
	elif [ "$(uname -s)" = Darwin ] && command -v brew >/dev/null 2>&1; then
		echo "brew install --cask temurin@21"
	fi
}

sdk_host() {
	case $(uname -s) in
	Linux | Darwin | *_NT*) ;;
	*) die "Google builds the Android SDK's tools and NDK for Linux, macOS and Windows only: build the APK on one of those." ;;
	esac
}

gaps=
gap() {
	[ -n "$gaps" ] || echo "make android is missing:" >&2
	gaps=1
	printf '  %s\n' "$1" >&2
	[ -z "${2:-}" ] || printf '      %s\n' "$2" >&2
}

preflight() {
	sdk_host
	command -v go >/dev/null 2>&1 || gap "Go, which builds gomobile and the binding"
	if ! have_jdk; then
		if command -v "$java" >/dev/null 2>&1 && [ -x "${JAVA_HOME:-/nonexistent}/bin/javac" ]; then
			gap "javac on PATH, where gomobile runs it from" "export PATH=\"\$JAVA_HOME/bin:\$PATH\""
		else
			pkg=$(jdk_package)
			gap "a JDK: Gradle starts on its java, and gomobile compiles the binding with javac" "${pkg:-Any JDK will do; Gradle builds on a JDK 21 of its own.}"
		fi
	fi
	if [ ! -d "$sdk" ]; then
		gap "an Android SDK at $sdk (sdk.dir in android/local.properties, else ANDROID_HOME)"
		return 1
	fi
	pkgs=
	[ -f "$sdk/platforms/$platform/android.jar" ] || pkgs="$pkgs platforms/$platform"
	[ -f "$sdk/ndk/$ndk/source.properties" ] || pkgs="$pkgs ndk/$ndk"
	[ -z "$pkgs" ] || gap "SDK packages$pkgs in $sdk" "${android:+$android --sdk=$sdk sdk install$pkgs}"
	# The build fetches the build tools its plugin wants under this license.
	[ -f "$sdk/licenses/android-sdk-license" ] || gap "the SDK license in $sdk, which the Android CLI records with each package it installs"
	[ -z "$gaps" ]
}

# go.mod here lists every module the binding builds from, at no version below the
# root's go.mod raises it to through the replace; one it misses stops go, as
# gomobile loads the packages, with a tidy hint naming neither module nor
# directory. gomod has go update a scratch copy and names each module it changed.
gomod() {
	err=$(GOOS=android go list -deps ./... 2>&1 >/dev/null) && return 0
	tmp=$(mktemp -d)
	cp go.mod go.sum "$tmp"
	drift=
	if GOOS=android go list -modfile="$tmp/go.mod" -mod=mod -deps ./... >/dev/null 2>&1 &&
		go mod graph -modfile="$tmp/go.mod" >"$tmp/graph" 2>/dev/null; then
		diff go.mod "$tmp/go.mod" >"$tmp/diff" || :
		drift=$(awk -v d="$tmp/diff" '
			FILENAME == d {
				if (!/^[<>] /) next
				s = substr($0, 3)
				sub(/^[ \t]*(require[ \t]+)?/, "", s)
				if (split(s, f, /[ \t]+/) < 2) next
				if (/^</) { was[f[1]] = f[2]; next }
				now[f[1]] = f[2]; mods[++n] = f[1]; want[f[1] "@" f[2]] = f[1]
				next
			}
			index($1, "@") && ($2 in want) {
				m = want[$2]; r = $1; sub(/@.*/, "", r)
				by[m] = by[m] (by[m] == "" ? " required by " : ", ") r
			}
			END {
				for (i = 1; i <= n; i++) {
					m = mods[i]
					if ((m in was) && was[m] == now[m]) continue
					printf "  %s: %s here, %s%s\n", m, ((m in was) ? was[m] : "not listed"), now[m], ((by[m] == "") ? " selected" : by[m])
				}
			}' "$tmp/diff" "$tmp/graph")
	fi
	rm -rf "$tmp"
	if [ -n "$drift" ]; then
		echo "android/go.mod is behind the modules its build requires:" >&2
		printf '%s\n' "$drift" >&2
		echo "Every go command in android/, gomobile's too, stops until it is level; from the repository root:" >&2
		echo "  go -C android mod tidy" >&2
	else
		echo "go stops in android/ before the build:" >&2
		printf '%s\n' "$err" | sed 's/^/  /' >&2
		echo "A command go suggests runs in android/: go -C android <command>, from the repository root." >&2
	fi
	return 1
}

fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fL --proto =https --progress-bar -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -O "$2" "$1"
	else
		die "Neither curl nor wget is installed to download $1."
	fi
}

# bootstrap installs the Android CLI's launcher where Google's installer does, which
# fetches the CLI itself on its first run. Google publishes no checksum for either.
bootstrap() {
	case $(uname -s)/$(uname -m) in
	Linux/x86_64) host=linux_x86_64 ;;
	Linux/aarch64) host=linux_arm64 ;;
	Darwin/arm64) host=darwin_arm64 ;;
	Darwin/x86_64) host=darwin_x86_64 ;;
	*) die "Install the Android CLI from https://developer.android.com/tools/agents/android-cli/download, then run make android-toolchain again." ;;
	esac
	url=https://dl.google.com/android/cli/latest/$host/android
	android=$HOME/.local/bin/android
	mkdir -p "${android%/*}"
	tmp=$(mktemp "$android.XXXXXX")
	trap 'rm -f "$tmp"' EXIT
	echo "Downloading $url"
	fetch "$url" "$tmp"
	chmod 0755 "$tmp"
	mv "$tmp" "$android"
	echo "Installed the Android CLI as $android."
}

setup() {
	sdk_host
	set --
	[ -x "$sdk/platform-tools/adb" ] || set -- "$@" platform-tools
	[ -f "$sdk/platforms/$platform/android.jar" ] || set -- "$@" "platforms/$platform"
	[ -f "$sdk/ndk/$ndk/source.properties" ] || set -- "$@" "ndk/$ndk"
	# The CLI has no license command: an install records the license of what it installs.
	[ $# -gt 0 ] || [ -f "$sdk/licenses/android-sdk-license" ] || set -- platform-tools
	if ! have_jdk; then
		[ ! -x "${JAVA_HOME:-/nonexistent}/bin/javac" ] || die "javac is not on PATH, where gomobile runs it from: export PATH=\"\$JAVA_HOME/bin:\$PATH\""
		pkg=$(jdk_package)
		[ -n "$pkg" ] || die "Install a JDK, then run make android-toolchain again."
		echo "Gradle and gomobile need a JDK."
		printf 'Proposed installation: %s\nInstall now? [y/N] ' "$pkg"
		read -r yn || yn=
		case $yn in
		[Yy]*) $pkg ;;
		*) die "Aborted. Install a JDK to continue." ;;
		esac
		have_jdk || die "java or javac is not on PATH: point JAVA_HOME and PATH at the JDK just installed."
	fi
	if [ $# -gt 0 ]; then
		[ -n "$android" ] || bootstrap
		echo "Installing into $sdk: $*"
		"$android" --no-metrics --sdk="$sdk" sdk install "$@"
	fi
	if [ -z "$sdk_dir" ] && [ -z "${ANDROID_HOME:-}" ]; then
		printf 'sdk.dir=%s\n' "$sdk" >>local.properties
		echo "Recorded sdk.dir=$sdk in android/local.properties."
	fi
	preflight || exit 1
}

# newest prints the highest version on stdin of those with no -rc or -beta suffix.
newest() {
	grep -E '^[0-9]+(\.[0-9]+)*$' | sort -t. -k1,1n -k2,2n -k3,3n | tail -n 1
}

# pin rewrites file $1 by sed script $2: sed -i differs between GNU and BSD.
pin() {
	sed "$2" "$1" >"$work/pin"
	cat "$work/pin" >"$1"
}

# requires lists what go.mod $1 requires, a module and its version a line, but
# the modules it replaces.
requires() {
	awk '$1 == ")" { blk = ""; next }
		$2 == "(" { blk = $1; next }
		blk == "replace" || $1 == "replace" { gone[blk == "" ? $2 : $1] = 1; next }
		blk == "require" { mod[++n] = $1; ver[n] = $2; next }
		$1 == "require" { mod[++n] = $2; ver[n] = $3 }
		END { for (i = 1; i <= n; i++) if (!(mod[i] in gone)) print mod[i], ver[i] }' "$1"
}

moved() {
	if [ "$2" = "$3" ]; then
		printf '  %s %s, the newest\n' "$1" "$2"
	else
		printf '  %s %s -> %s\n' "$1" "$2" "$3"
	fi
}

# update brings the Android CLI and every SDK package installed to its newest
# release, then the build's pins to the newest stable ones, and installs what they
# name. targetSdk and minSdk stay: moving them changes what the app does on a phone.
update() {
	sdk_host
	[ -n "$android" ] || bootstrap
	"$android" --no-metrics update
	"$android" --no-metrics --sdk="$sdk" sdk update --no-downgrade
	work=$(mktemp -d)
	trap 'rm -rf "$work"' EXIT
	"$android" --no-metrics --sdk="$sdk" sdk list --all >"$work/sdk"
	api=$(sed -n 's,^ *platforms/android-\([0-9.]*\) .*,\1,p' "$work/sdk" | newest)
	ndk_new=$(awk '$1 ~ /^ndk\/[0-9.]+$/ { print $2 }' "$work/sdk" | newest)
	fetch https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml "$work/agp"
	agp=$(tr '<' '\n' <"$work/agp" | sed -n 's/^version>//p' | newest)
	fetch https://services.gradle.org/versions/current "$work/gradle"
	gradle=$(tr ',' '\n' <"$work/gradle" | sed -n 's/^[{ ]*"version" *: *"\(.*\)"$/\1/p')
	props=gradle/wrapper/gradle-wrapper.properties
	kind=$(sed -n 's,^distributionUrl=.*-\([a-z]*\)\.zip$,\1,p' "$props")
	fetch "https://services.gradle.org/distributions/gradle-$gradle-$kind.zip.sha256" "$work/sum"
	sum=$(tr -d '[:space:]' <"$work/sum")
	if [ -z "$api" ] || [ -z "$ndk_new" ] || [ -z "$agp" ] || [ -z "$gradle" ] || [ ${#sum} != 64 ]; then
		die "No newest platform ($api), NDK ($ndk_new), Android Gradle plugin ($agp) or Gradle ($gradle, $sum) in what Google and Gradle list."
	fi
	agp_was=$(sed -n 's/^ *id("com.android.application") version "\([^"]*\)".*/\1/p' build.gradle.kts)
	gradle_was=$(sed -n 's,^distributionUrl=.*/gradle-\(.*\)-[a-z]*\.zip$,\1,p' "$props")
	mobile_was=$(requires go.mod | awk '$1 == "golang.org/x/mobile" { print $2 }')
	platform_was=$platform ndk_was=$ndk
	case $api in *.*) minor=${api#*.} ;; *) minor=0 ;; esac
	platform=android-${api%%.*}.$minor ndk=$ndk_new
	pin build.gradle.kts "s/^\( *id(\"com.android.application\") version \"\)[^\"]*/\1$agp/"
	pin app/build.gradle.kts "s/^\( *version = release(\)[0-9]*) { minorApiLevel = [0-9]* }/\1${api%%.*}) { minorApiLevel = $minor }/; s/^\( *ndkVersion = \"\)[^\"]*/\1$ndk/"
	# The wrapper runs the Gradle its properties name, which writes its own jar and scripts.
	pin "$props" "/^distributionUrl=/s,/gradle-.*\.zip$,/gradle-$gradle-$kind.zip,; /^distributionSha256Sum=/d"
	echo "distributionSha256Sum=$sum" >>"$props"
	# go.mod here takes the root's version of each module both require, and the newest
	# of those only it requires: gomobile's, and what gomobile is built from
	requires ../go.mod >"$work/root"
	set --
	while read -r mod was; do
		v=$(awk -v m="$mod" '$1 == m { print $2 }' "$work/root")
		if [ -z "$v" ]; then
			set -- "$@" "$mod@latest"
		elif [ "$v" != "$was" ]; then
			go mod edit -require="$mod@$v"
		fi
	done <<EOF
$(requires go.mod)
EOF
	[ $# = 0 ] || go get "$@"
	go mod tidy
	setup
	jvm=$(sed -n 's/^toolchainVersion=//p' gradle/gradle-daemon-jvm.properties)
	vendor=$(sed -n 's/^toolchainVendor=//p' gradle/gradle-daemon-jvm.properties)
	ANDROID_HOME="${ANDROID_HOME:-$sdk}" ./gradlew wrapper --gradle-version "$gradle" --gradle-distribution-sha256-sum "$sum" \
		updateDaemonJvm --jvm-version "$jvm" ${vendor:+--jvm-vendor "$vendor"}
	# Every host runs the build from sh, Windows' Git Bash too
	rm -f gradlew.bat
	echo "The Android CLI and the SDK's packages are up to date, and the build's pins:"
	moved "Android Gradle plugin" "$agp_was" "$agp"
	moved Gradle "$gradle_was" "$gradle"
	moved platform "$platform_was" "$platform"
	moved NDK "$ndk_was" "$ndk"
	moved gomobile "$mobile_was" "$(requires go.mod | awk '$1 == "golang.org/x/mobile" { print $2 }')"
	echo "make android builds with them; git diff android/ shows what to commit."
}

verb=${1:-}
[ $# = 0 ] || shift
case $verb in
gradlew)
	preflight || die "make android-toolchain sets these up, asking before it installs a JDK."
	gomod || exit 1
	export ANDROID_HOME="${ANDROID_HOME:-$sdk}"
	exec ./gradlew "$@"
	;;
adb)
	adb=$(command -v adb || echo "$sdk/platform-tools/adb")
	[ -x "$adb" ] || die "No adb on PATH or in $sdk/platform-tools: make android-toolchain installs it, as does the system's adb or android-tools package."
	exec "$adb" "$@"
	;;
install)
	setup
	echo "Ready: make android builds the APK; its first run downloads Gradle, a JDK 21 and the SDK build tools."
	;;
update) update ;;
*) die "usage: android/toolchain.sh gradlew ARGS | adb ARGS | install | update" ;;
esac
