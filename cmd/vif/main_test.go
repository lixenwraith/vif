//go:build !js

package main

import (
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/vif/internal/app"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

func TestLogFlags(t *testing.T) {
	tests := []struct {
		name                string
		args                []string
		enabled             bool
		dir, level, scope   string
		session             string
		statTicks, recTicks int
		refused             bool
	}{
		{name: "unset"},
		{name: "bare log", args: []string{"-l"}, enabled: true},
		{name: "log directory", args: []string{"-l=./tmp"}, enabled: true, dir: "./tmp"},
		{
			name: "bare log keeps directory", args: []string{"-l=./tmp", "-l"},
			enabled: true, dir: "./tmp",
		},
		{name: "log alias", args: []string{"-log=./tmp"}, enabled: true, dir: "./tmp"},
		{
			name:    "all values",
			args:    []string{"-lv", "trace", "-ls=afs", "-lt", "200", "-lr=0", "-log-session-id", "abc123"},
			enabled: true, level: "trace", scope: "afs", session: "abc123", statTicks: 200, recTicks: -1,
		},
		{
			name: "tick disables", args: []string{"-lt=0", "-lr=0"},
			enabled: true, statTicks: -1, recTicks: -1,
		},
		{name: "scope alias", args: []string{"-log-scope=afs"}, enabled: true, scope: "afs"},
		{name: "explicit log disable", args: []string{"-l=false"}},
		{
			name:    "implied log survives direct disable",
			args:    []string{"-lv", "info", "-l=false"},
			enabled: true, level: "info",
		},
		{name: "unknown level refused", args: []string{"-lv", "bogus"}, refused: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, logs, _ := newDiagnosticFlagSet()
			if err := fs.Parse(tt.args); (err != nil) != tt.refused {
				t.Fatalf("Parse() error = %v, want refused %t", err, tt.refused)
			}
			if got := logs.enabled(); got != tt.enabled {
				t.Errorf("enabled() = %v, want %v", got, tt.enabled)
			}
			if got := logs.dir.value; got != tt.dir {
				t.Errorf("dir = %q, want %q", got, tt.dir)
			}
			if got := logs.level.value; got != tt.level {
				t.Errorf("level = %q, want %q", got, tt.level)
			}
			if got := logs.scope.value; got != tt.scope {
				t.Errorf("scope = %q, want %q", got, tt.scope)
			}
			if got := logs.session.value; got != tt.session {
				t.Errorf("session = %q, want %q", got, tt.session)
			}
			if got := logs.stat.value; got != tt.statTicks {
				t.Errorf("stat ticks = %d, want %d", got, tt.statTicks)
			}
			if got := logs.rec.value; got != tt.recTicks {
				t.Errorf("rec ticks = %d, want %d", got, tt.recTicks)
			}
		})
	}
}

func TestLogFlagsImplyLogging(t *testing.T) {
	tests := [][]string{
		{"-lv", "info"},
		{"-ls", "afs"},
		{"-lt", "1"},
		{"-lr", "1"},
		{"-log-session-id", "abc123"},
	}
	for _, args := range tests {
		fs, logs, _ := newDiagnosticFlagSet()
		if err := fs.Parse(args); err != nil {
			t.Fatalf("Parse(%v) error = %v", args, err)
		}
		if !logs.enabled() {
			t.Errorf("Parse(%v) did not enable logging", args)
		}
	}
}

func TestLogSessionIDRejectsUnsafeNames(t *testing.T) {
	for _, id := range []string{"", "../other", "UPPER", "has space", "-edge", "edge-"} {
		fs, _, _ := newDiagnosticFlagSet()
		if err := fs.Parse([]string{"-log-session-id", id}); err == nil {
			t.Errorf("-log-session-id %q was accepted", id)
		}
	}
}

func TestJournalFlagAcceptsIndependentDirectory(t *testing.T) {
	for _, tt := range []struct {
		args    []string
		enabled bool
		dir     string
	}{
		{args: []string{"-j"}, enabled: true},
		{args: []string{"-j=./journal"}, enabled: true, dir: "./journal"},
		{args: []string{"-journal=./journal"}, enabled: true, dir: "./journal"},
		{args: []string{"-j=false"}},
	} {
		fs := flag.NewFlagSet("journal", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		journal := newSetFlag(true, parseOutputDirFlag)
		fs.Var(&journal, "j", "")
		fs.Var(&journal, "journal", "")
		if err := fs.Parse(tt.args); err != nil {
			t.Fatalf("Parse(%v) error = %v", tt.args, err)
		}
		if journal.set != tt.enabled || journal.value != tt.dir {
			t.Errorf("Parse(%v) = enabled %v dir %q, want %v %q",
				tt.args, journal.set, journal.value, tt.enabled, tt.dir)
		}
	}
}

func TestConfigFlagAliasesShareOneConfig(t *testing.T) {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfg := newConfigFlags()
	cfg.register(fs)
	args := []string{
		"-config-dir", "root", "-config-scenario", "scenario.toml",
		"-config-content", "content", "-config-keymap", "keys.toml",
		"-config-music", "music.toml", "-config-sounds", "sounds.toml",
		"-config-embedded=false",
	}
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if cfg.Dir != "root" || cfg.Scenario != "scenario.toml" || cfg.Content != "content" ||
		cfg.Keymap != "keys.toml" || cfg.Music != "music.toml" || cfg.Sounds != "sounds.toml" || cfg.Embedded {
		t.Fatalf("config flags = %+v", cfg)
	}
}

// TestThePageLeavesAHiddenTabAfterTheAwayWindow: a page hidden as long as anything
// waits for somebody away leaves its session, playing or spectating, and reloads on
// return, so it never redials a place that lapsed (parameter.SessionAwayWindow).
func TestThePageLeavesAHiddenTabAfterTheAwayWindow(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "vif.js"))
	if err != nil {
		t.Skip("the page's script is not beside this test: " + err.Error())
	}
	m := regexp.MustCompile(`const AWAY_MS = ([0-9* ]+);`).FindSubmatch(src)
	if m == nil {
		t.Fatal("web/vif.js declares no AWAY_MS")
	}
	ms := int64(1)
	for _, factor := range strings.Split(string(m[1]), "*") {
		n, err := strconv.ParseInt(strings.TrimSpace(factor), 10, 64)
		if err != nil {
			t.Fatalf("AWAY_MS is %q", m[1])
		}
		ms *= n
	}
	if want := parameter.SessionAwayWindow.Milliseconds(); ms != want {
		t.Fatalf("the page leaves a hidden tab after %d ms; the away window is %d ms", ms, want)
	}
	if regexp.MustCompile(`HIDDEN_MS`).Match(src) {
		t.Fatal("web/vif.js keeps a hidden limit of its own beside AWAY_MS")
	}
}

// TestThePageAsksToResetAnIdentityInTheGamesWords: the page's identity button and the
// window it opens read as the terminal's start screen and the menu's row do, and the
// page offers it for as long as a game keeps a place nobody plays, a write's age over.
func TestThePageAsksToResetAnIdentityInTheGamesWords(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "vif.js"))
	if err != nil {
		t.Skip("the page's script is not beside this test: " + err.Error())
	}
	waits := (parameter.WraithTimeout + parameter.PlaceStoreInterval).Milliseconds()
	if m := regexp.MustCompile(`const PLACE_WAITS_MS = (\d+);`).FindSubmatch(src); m == nil || string(m[1]) != strconv.FormatInt(waits, 10) {
		t.Errorf("web/vif.js has PLACE_WAITS_MS as %q, the game %d", m, waits)
	}
	for name, want := range map[string]string{"ASK_TITLE": parameter.StartAskTitle, "ASK_TEXT": parameter.StartAskText,
		"ASK_KEY": string(parameter.StartIdentityKey)} {
		m := regexp.MustCompile(`const ` + name + ` = '([^']*)';`).FindSubmatch(src)
		if m == nil || string(m[1]) != want {
			t.Errorf("web/vif.js has %s as %q, the game %q", name, m, want)
		}
	}
}

// TestOnlyARunThatWritesBringsTheFilesUpToDate: -check and a -bot verb that keeps
// files leave the player's own vif.toml and keymap as they are, -check saying first
// what it found; any other run writes each back up to date, once, the status line
// naming the changes.
func TestOnlyARunThatWritesBringsTheFilesUpToDate(t *testing.T) {
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "HOME", "AppData"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv(paths.SystemRootsEnv, "")
	was, wasCheck, wasSession := settingsStore, *flagCheck, flagSession
	t.Cleanup(func() { settingsStore, *flagCheck, flagSession = was, wasCheck, wasSession })
	dir := t.TempDir() // a -config-dir root, which holds the player's own files
	var err error
	for _, run := range []struct {
		name, bot string
		check     bool
	}{{name: "-check", check: true}, {name: "-bot list", bot: "list"}, {name: "a run"}} {
		docs := ownFiles(t, dir)
		*flagCheck, flagSession.bot = run.check, run.bot
		if _, settingsStore, err = paths.LoadSettings(dir, nil); err != nil {
			t.Fatal(err)
		}
		if run.check { // what -check prints first, with no runtime capture a race build would announce
			if out, _, _ := invoke(t.TempDir(), "-config-dir="+dir, "-dev=false", "-check"); !strings.HasPrefix(out, settingsStore.Checked()+"\n") {
				t.Errorf("-check says first:\n%s\nwant %q", out, settingsStore.Checked())
			}
		}
		readOnly, said := run.check || run.bot != "", upgradeOwn(resource.Options{Dir: dir})
		for path, doc := range docs {
			if got, _ := os.ReadFile(path); (string(got) == doc) != readOnly {
				t.Errorf("%s: %s now:\n%s", run.name, path, got)
			}
		}
		if readOnly && said != "" || !readOnly && (!strings.HasPrefix(said, "Settings brought up to date: ") || !strings.Contains(said, "; Keymap brought up to date: ")) {
			t.Errorf("%s: %q", run.name, said)
		}
		if _, settingsStore, err = paths.LoadSettings(dir, nil); err != nil {
			t.Fatal(err)
		}
		if again := upgradeOwn(resource.Options{Dir: dir}); !readOnly && again != "" {
			t.Errorf("an up-to-date start said %q", again)
		}
	}
}

// ownFiles writes a vif.toml and a keymap older than this build's into the root dir,
// where they are the player's own, and returns each path with what it holds.
func ownFiles(t *testing.T, dir string) map[string]string {
	docs := map[string]string{filepath.Join(dir, paths.SettingsFile): "[play]\neffects = false\n",
		filepath.Join(dir, paths.InputDirName, paths.KeymapConfigFile): "[normal]\na = \"unknown_action\"\n"}
	for path, doc := range docs {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return docs
}

// TestARefusedInvocationChangesNothing: an invocation its flags, the Config they
// build, a log that cannot start or the site it joins through refuse leaves the
// player's own vif.toml and keymap as they were, starts no log and announces nothing,
// and the site is asked only for a run that holds, for the players it asks it to seat.
func TestARefusedInvocationChangesNothing(t *testing.T) {
	asked := make(chan string, 8)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked <- r.URL.Path + " " + string(body)
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":{"message":"no room"}}`)
	}))
	defer site.Close()
	dir := t.TempDir()
	root, logs := filepath.Join(dir, "root"), filepath.Join(dir, "log")
	for _, tt := range []struct {
		args  []string
		asked string // the site's one request, "" for none
	}{
		{args: []string{"-l=" + logs, "-tick", "5h", "-headless", "-bot"}},
		{args: []string{"-l=" + logs, "-log-stdout", "-check"}},
		{args: []string{"-color", "256", "-serve", "127.0.0.1:0", "-first-join", "1ms"}},
		{args: []string{"-serve", "127.0.0.1:0", "-first-join", "1ms", "-passphrase-file="}},
		{args: []string{"-join", site.URL, "-headless", "-bot", "-ca="}},
		{args: []string{"-headless", "-bot", "-host", "127.0.0.1:0", "-passphrase", "new", "-probe", ":7778"}},
		{args: []string{"-host", "127.0.0.1:0", "-passphrase", "new", "-l=" + filepath.Join(root, paths.SettingsFile, "log")}},
		{args: []string{"-script", filepath.Join(dir, "none.toml")}},
		{args: []string{"-join", site.URL, "-tick", "5h"}},
		{args: []string{"-join", site.URL, "-players", "2", "-headless", "-bot"}, asked: `/vif/api/sessions {"players":2}`},
	} {
		docs := ownFiles(t, root)
		if out, complaint, ok := invoke(dir, append([]string{"-config-dir=" + root}, tt.args...)...); ok || out != "" && tt.asked == "" {
			t.Errorf("%v was taken or told its run, exit zero %t:\n%s%s", tt.args, ok, out, complaint)
		}
		for path, doc := range docs {
			if got, _ := os.ReadFile(path); string(got) != doc {
				t.Errorf("%v: %s now:\n%s", tt.args, path, got)
			}
		}
		if written, _ := os.ReadDir(logs); len(written) > 0 {
			t.Errorf("%v logged to %s", tt.args, written[0].Name())
		}
		var requests []string
		for len(asked) > 0 {
			requests = append(requests, <-asked)
		}
		if got := strings.Join(requests, "\n"); got != tt.asked {
			t.Errorf("%v asked the site %q, want %q", tt.args, got, tt.asked)
		}
	}
}

// TestALaunchPinsASitesDoorForTheSessionItJoins: a -join naming a site holds the door
// it is handed to the fingerprint that came with it, as the session's pin, and leaves
// what -ca names as it was. A fingerprint of another form, a PEM file's path here,
// refuses the invocation.
func TestALaunchPinsASitesDoorForTheSessionItJoins(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	served, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	issuer := filepath.Join(t.TempDir(), "issuer.pem")
	doc := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: served.Certificates[0].Certificate[0]})
	if err := os.WriteFile(issuer, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	var answered string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"join_target":"vifs://door.example:7777/7f3c1a","door_fingerprint":%q}`, answered)
	}))
	defer site.Close()
	commandLine(t, "-join", site.URL)
	for name, tt := range map[string]struct {
		answer          string
		ca              *tls.Config
		pinned, refused bool
	}{
		"a fingerprint":           {answer: link.Fingerprint(served), pinned: true},
		"a fingerprint under -ca": {answer: link.Fingerprint(served), ca: &tls.Config{}, pinned: true},
		"no fingerprint":          {},
		"a PEM file's path":       {answer: issuer, refused: true},
	} {
		answered = tt.answer
		m := app.Membership{Trust: tt.ca}
		if err := requestSiteSession(&m, ""); (err != nil) != tt.refused {
			t.Errorf("a site answering %s: %v, want it refused %t", name, err, tt.refused)
		}
		if m.Trust != tt.ca || (m.DoorPin.TLS != nil) != tt.pinned || tt.pinned && m.DoorPin.Addr != m.JoinAddress {
			t.Errorf("a site answering %s leaves -ca's trust as it was %t and pins %+v for a dial of %s; want it pinned %t",
				name, m.Trust == tt.ca, m.DoorPin, m.JoinAddress, tt.pinned)
		}
	}
}

// TestWhatDoesNotParseStopsTheRunInOneLine: a word no flag took, as a value given
// apart from the flag that takes it after =, and a value its flag refuses each stop
// the invocation at the parse, which names it through complain in one line, no help
// after it, and runs nothing.
func TestWhatDoesNotParseStopsTheRunInOneLine(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		args  []string
		named string
	}{
		{[]string{"-l", "mydir", "-check"}, "mydir"},
		{[]string{"-color", "bogus", "-check"}, "bogus"},
	} {
		out, complaint, ok := invoke(dir, tt.args...)
		if ok || out != "" || strings.Count(complaint, "\n") != 1 || !strings.HasPrefix(complaint, complained) || !strings.Contains(complaint, strconv.Quote(tt.named)) {
			t.Errorf("%q, exit zero %t:\n%s%s", tt.args, ok, out, complaint)
		}
	}
}

// TestAModeRefusesTheFlagsItLeavesUnused: a query, -check, -schema or a -bot verb that
// keeps files, refuses every flag but its own, the configuration flags, the log's and
// -dev, -schema those too; a replay every session flag; a run that draws nothing a drawn
// one's flags; one that dials nothing over TLS -ca. Each says so before anything is
// written, logged or announced.
func TestAModeRefusesTheFlagsItLeavesUnused(t *testing.T) {
	dir := t.TempDir()
	logs, script := filepath.Join(dir, "log"), filepath.Join(dir, "s.toml")
	if err := os.WriteFile(script, []byte("schema = 1\nticks = 40\nwidth = 80\nheight = 24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pin := "sha256:" + strings.Repeat("00", 32)
	for _, tt := range []struct {
		args   []string
		unread string // the flag refused, "" where every flag given is read
		ends   bool   // read, by a run that ends all the same: no build under test has a screen, nor a host to join
	}{
		{args: []string{"-check", "-tick", "5h"}, unread: "-tick"},
		{args: []string{"-check", "-j=" + logs}, unread: "-j"},
		{args: []string{"-schema", "-l=" + logs}, unread: "-l"},
		{args: []string{"-schema", "-d"}, unread: "-d"},
		{args: []string{"-bot", "list", "-host", ":7777"}, unread: "-host"},
		{args: []string{"-replay", "j.jsonl", "-size", "100x30"}, unread: "-size"},
		{args: []string{"-headless", "-replay", "j.jsonl", "-l=" + logs, "-g"}, unread: "-g"},
		{args: []string{"-serve", "127.0.0.1:0", "-first-join", "1ms", "-mute"}, unread: "-mute"},
		{args: []string{"-script", script, "-scale", "2"}, unread: "-scale"},
		{args: []string{"-serve", "wss://127.0.0.1:0", "-selfsign", "-first-join", "1ms", "-ca", pin}, unread: "-ca"},
		{args: []string{"-headless", "-bot", "-games", "-1", "-ca", pin}, unread: "-ca"}, // -games ends it were -ca read
		{args: []string{"-headless", "-bot", "-join", "wss://127.0.0.1:1/", "-ca", pin}, ends: true},
		{args: []string{"-script", script, "-ca", pin}},
		{args: []string{"-headless", "-bot", "-script", script, "-ca", pin}},
		{args: []string{"-g", "-ca", pin}, ends: true},
		{args: []string{"-watch", "-script", script, "-g", "-ca", pin}, ends: true},
		{args: []string{"-check", "-d", "-l=" + logs, "-dev=false"}},
		{args: []string{"-bot", "list", "-config-dir=" + dir, "-lv", "info", "-l=" + logs}},
	} {
		os.RemoveAll(logs)
		out, complaint, ok := invoke(dir, tt.args...)
		_, logged := os.Stat(logs)
		if tt.unread == "" && (ok == tt.ends || strings.Contains(complaint, "reading no ")) ||
			tt.unread != "" && (ok || out != "" || logged == nil || !strings.Contains(complaint, "reading no "+tt.unread+"\n")) {
			t.Errorf("%q, exit zero %t:\n%s%s", tt.args, ok, out, complaint)
		}
	}
}

// TestDataOnStdoutIsDataAlone: where stdout carries data, under -log-stdout the log's
// records, every line the program says goes to stderr: the log's start, a made
// certificate and passphrase, and what a query answers.
func TestDataOnStdoutIsDataAlone(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		args []string
		said []string // on stderr
	}{
		{[]string{"-log-stdout", "-check"}, []string{"logging enabled: stdout", "scenario ok: "}},
		{[]string{"-log-stdout", "-lv", "info", "-serve", "wss://127.0.0.1:0", "-selfsign", "-passphrase", "new", "-first-join", "1ms"},
			[]string{"-selfsign: a wss:// door encrypts", "-passphrase: the doors take ", "logging enabled: stdout"}},
	} {
		out, complaint, ok := invoke(dir, tt.args...)
		notJSON := slices.ContainsFunc(strings.Split(strings.TrimSpace(out), "\n"), func(line string) bool { return !json.Valid([]byte(line)) })
		if !ok || notJSON || slices.ContainsFunc(tt.said, func(s string) bool { return !strings.Contains(complaint, s) }) {
			t.Errorf("%q, exit zero %t; stdout:\n%s\nstderr:\n%s", tt.args, ok, out, complaint)
		}
	}
}

// complained marks a line invoke's run said through complain, the box of a build
// with no console
const complained = "complain: "

// TestAnEndingIsSaidThroughComplain: a log asked for that cannot start ends the run
// through complain, as every line said before or after the screen does.
func TestAnEndingIsSaidThroughComplain(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, complaint, ok := invoke(dir, "-l="+filepath.Join(file, "log"), "-check"); ok || !strings.HasPrefix(complaint, complained+"-l: ") {
		t.Errorf("a log that cannot start, exit zero %t:\n%s", ok, complaint)
	}
	if _, complaint, ok := invoke(dir, "-headless", "-replay", filepath.Join(dir, "none")); ok || !strings.HasPrefix(complaint, complained) {
		t.Errorf("a run that ends in an error, exit zero %t:\n%s", ok, complaint)
	}
}

// TestColorAndScaleTakeOnlyWhatTheyName: -color is one of its three words and
// -scale a whole number, 1 or more; anything else is refused at parse.
func TestColorAndScaleTakeOnlyWhatTheyName(t *testing.T) {
	wasColor, wasScale := flagColor, flagScale
	t.Cleanup(func() { flagColor, flagScale = wasColor, wasScale })
	for _, tt := range []struct {
		arg     string
		refused bool
	}{
		{"color=256", false}, {"color=bogus", true}, {"scale=1", false}, {"scale=0", true},
	} {
		name, value, _ := strings.Cut(tt.arg, "=")
		if err := flag.Lookup(name).Value.Set(value); (err != nil) != tt.refused {
			t.Errorf("-%s: %v", tt.arg, err)
		}
	}
}

// TestAQueryAnswersWhateverTheSettingsHold: -schema and a -bot verb that only reads
// answer over a vif.toml that does not read, the verb naming it, and a -bot verb
// that writes is refused by it; a query and a -script run, which present nothing,
// answer over one asking for the window a build has none of, the script at its size.
// -schema, which reads no root, finds the document in the user root.
func TestAQueryAnswersWhateverTheSettingsHold(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData"} { // as invoke gives them
		t.Setenv(name, dir)
	}
	if err := os.MkdirAll(paths.UserRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	root, script := filepath.Join(dir, "root"), filepath.Join(dir, "s.toml")
	bot, _ := fs.ReadFile(asset.DefaultBots, "default.toml") // the -config-dir's own, which a verb lists first
	if err := os.MkdirAll(filepath.Join(root, "bot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bot", "mine.toml"), bot, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("schema = 1\nticks = 40\nwidth = 80\nheight = 24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken, window := "[paths\n", "[presentation]\nwindow = \"window\"\n"
	for _, tt := range []struct {
		doc   string
		args  []string
		opens string // what the answer opens with
		taken bool
	}{
		{broken, []string{"-schema"}, "{", true},
		{broken, []string{"-bot", "list"}, "mine", true},
		{broken, []string{"-bot", "export", "default", filepath.Join(dir, "out.toml")}, "", true},
		{broken, []string{"-bot", "create", "mine"}, "", false},
		{window, []string{"-bot", "list"}, "mine", true},
		{window, []string{"-script", script, "-size", "1x1"}, "", true},
	} {
		for _, at := range []string{root, paths.UserRoot()} {
			if err := os.WriteFile(filepath.Join(at, paths.SettingsFile), []byte(tt.doc), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		args := tt.args
		if args[0] != "-schema" { // a race build's runtime capture would say so first
			args = append([]string{"-config-dir=" + root, "-dev=false"}, args...)
		}
		out, complaint, ok := invoke(dir, args...)
		named := strings.Contains(complaint, paths.SettingsFile) // a -bot verb reads vif.toml; -schema does not
		if ok != tt.taken || !strings.HasPrefix(out, tt.opens) || named != (tt.doc == broken && tt.args[0] == "-bot") {
			t.Errorf("%v over %q, exit zero %t:\n%s%s", tt.args, tt.doc, ok, out, complaint)
		}
	}
}

// commandLine gives args to a fresh command line of main's flag families and the
// flags flagSettings reads by name, all restored as the test ends.
func commandLine(t *testing.T, args ...string) {
	bools, was := []*bool{flagMute, flagNoWait, flagGUI, flagCLI}, []bool{*flagMute, *flagNoWait, *flagGUI, *flagCLI}
	wasSet, wasConfig, wasLogs, wasSession, wasJournal, wasMusic := flag.CommandLine, flagConfig, flagLogs, flagSession, flagJournal, flagMusicWAV
	t.Cleanup(func() {
		for i, b := range bools {
			*b = was[i]
		}
		flag.CommandLine, flagConfig, flagLogs, flagSession, flagJournal, flagMusicWAV = wasSet, wasConfig, wasLogs, wasSession, wasJournal, wasMusic
	})
	flagConfig, flagLogs, flagSession = newConfigFlags(), newLogFlags(), sessionFlags{}
	flagJournal, flagMusicWAV = newSetFlag(true, parseOutputDirFlag), newSetFlag(true, parseOutputDirFlag)
	flag.CommandLine = flag.NewFlagSet("vif", flag.ContinueOnError)
	flagConfig.register(flag.CommandLine)
	flagLogs.register(flag.CommandLine)
	flagSession.register(flag.CommandLine)
	for name, b := range map[string]*bool{"mute": flagMute, "nw": flagNoWait, "no-wait": flagNoWait,
		"g": flagGUI, "gui": flagGUI, "cli": flagCLI, "maximized": new(bool), "fullscreen": new(bool)} {
		flag.BoolVar(b, name, false, "")
	}
	flag.Var(&flagJournal, "j", "")
	flag.Var(&flagMusicWAV, "mw", "")
	if err := flag.CommandLine.Parse(args); err != nil {
		t.Fatal(err)
	}
}

// TestEveryBoundFlagNamesAKey: each flag settingsFlags binds, given over a vif.toml
// naming every key, sets its own key for the run, a long form as its short one;
// -mute, -nw, -g, -cli, -l, -j and -mw set theirs as the rows say, an -l or -j
// naming no directory none.
func TestEveryBoundFlagNamesAKey(t *testing.T) {
	dir := t.TempDir()
	for _, row := range []struct {
		args  []string
		want  map[string]any // each key's value for the run, nil for the file's; a bound flag's as its text
		asked string         // what the window's refusal names
	}{
		{[]string{"-config-dir=" + dir, "-s=a", "-f=b", "-k=c", "-maximized", "-fullscreen=false", "-spectate-domain=player"}, map[string]any{"paths.root": dir,
			"paths.scenario": "a", "paths.content": "b", "paths.keymap": "c", "presentation.maximized": "true", "presentation.fullscreen": "false", "play.spectate_domain": "player"}, ""},
		{[]string{"-config-scenario=a", "-config-content=b", "-config-keymap=c"}, map[string]any{"paths.scenario": "a", "paths.content": "b", "paths.keymap": "c"}, ""},
		{[]string{"-mute"}, map[string]any{"play.sfx": false, "play.music": false}, ""},
		{[]string{"-nw"}, map[string]any{"play.wait": false}, ""},
		{[]string{"-no-wait"}, map[string]any{"play.wait": false}, ""},
		{[]string{"-g"}, map[string]any{"presentation.window": paths.WindowDesktop}, "-g"},
		{[]string{"-gui"}, map[string]any{"presentation.window": paths.WindowDesktop}, "-g"},
		{[]string{"-g=false"}, map[string]any{"presentation.window": paths.WindowTerminal}, "-g=false"},
		{[]string{"-g", "-cli"}, map[string]any{"presentation.window": paths.WindowTerminal}, "-cli"},
		{[]string{"-l=" + dir, "-j=" + dir, "-mw=" + dir}, map[string]any{"paths.log": dir, "paths.journal": dir, "paths.music": dir}, ""},
		{[]string{"-l", "-j=false"}, map[string]any{"paths.log": nil, "paths.journal": nil, "paths.music": nil}, ""},
	} {
		commandLine(t, row.args...)
		var held config.Memory
		held.Store(asset.DefaultSettings)
		s, h, err := paths.LoadSettings("", &held, flagSettings)
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range row.want {
			got, _ := h.Config.Get(key)
			if from, _ := h.Config.SourceOf(key); (from == config.SourceCLI) != (want != nil) || want != nil && got != want {
				t.Errorf("%q: %s is %#v, the %s's", row.args, key, got, from)
			}
		}
		if _, asked := opensWindow(s, h); row.asked != "" && asked != row.asked {
			t.Errorf("%q: the window's refusal names %s", row.args, asked)
		}
	}
}

// TestNoConfigReadsNoSettingsOrKeymapOfARoot: under -no-config a run starts on the
// embedded [play] and the built-in keys, or the keymap -k names, whatever a root's
// vif.toml and keymap.toml or a page's store hold; its start says nothing and a
// setting it changes leaves each as it was. A query reads the flag, and a run
// without it reads the root's files.
func TestNoConfigReadsNoSettingsOrKeymapOfARoot(t *testing.T) {
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "HOME", "AppData"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv(paths.SystemRootsEnv, "")
	was, wasStore, wasPage, wasNotice := settings, settingsStore, pageSettings, pageNotice
	t.Cleanup(func() { settings, settingsStore, pageSettings, pageNotice = was, wasStore, wasPage, wasNotice })
	root, kept, keys, mine := t.TempDir(), "[play]\nmusic = false\n", "[normal]\nh = \"motion_right\"\n", "[normal]\nl = \"motion_left\"\n"
	docs := map[string]string{filepath.Join(root, paths.SettingsFile): "[play]\nmouse = false\n",
		filepath.Join(root, paths.InputDirName, paths.KeymapConfigFile): keys, filepath.Join(root, paths.InputDirName, "mine.toml"): mine}
	for path, doc := range docs {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(doc), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		flags []string
		keys  string // the keymap the run reads, "" for the built-in keys alone
	}{{[]string{"-no-config"}, ""}, {[]string{"-no-config", "-k=mine"}, mine}, {nil, keys}} {
		none, page := row.flags != nil, new(config.Memory)
		page.Store([]byte(kept))
		pageSettings, pageNotice = nil, ""
		if none { // with what a page keeps and what its start would say of it, where one is
			pageSettings, pageNotice = page, "kept settings not read"
		}
		commandLine(t, append([]string{"-config-dir=" + root}, row.flags...)...)
		if err := loadSettings(false); err != nil {
			t.Fatal(err)
		}
		cfg := buildConfig()
		read, _, err := resource.Keymap(cfg.Resources)
		if err != nil || (cfg.Play == paths.DefaultPlay()) != none || string(read) != row.keys {
			t.Fatalf("%q starts on [play] %+v and the keymap %q, %v", row.flags, cfg.Play, read, err)
		}
		if !none {
			continue
		}
		changed := cfg.Play
		changed.HUD = !changed.HUD
		said := upgradeOwn(cfg.Resources)
		if err := settingsStore.SetPlay(cfg.Play, changed); err != nil {
			t.Fatal(err)
		}
		settingsStore.Flush()
		for path, doc := range docs {
			if got, _ := os.ReadFile(path); string(got) != doc {
				t.Errorf("%s now:\n%s", path, got)
			}
		}
		if doc, _ := page.Load(); said != "" || string(doc) != kept {
			t.Errorf("the start said %q, and the page keeps:\n%s", said, doc)
		}
	}
	if out, complaint, _ := invoke(t.TempDir(), "-config-dir="+root, "-dev=false", "-no-config", "-check"); !strings.HasPrefix(out, "settings ok: embedded default\n") {
		t.Errorf("-check -no-config says first:\n%s%s", out, complaint)
	}
}

// TestTheWindowKeySaysWhereARunIsDrawn: [presentation] window's word is where a run
// that presents is drawn, the terminal or the window whatever the build's default,
// auto that default; an old boolean is reset to auto, the start saying so.
func TestTheWindowKeySaysWhereARunIsDrawn(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // a start's write removes the state root's older places
	was := windowByDefault
	t.Cleanup(func() { windowByDefault = was })
	for _, tt := range []struct {
		word                     string
		byDefault, window, reset bool
	}{
		{`"terminal"`, true, false, false},
		{`"window"`, false, true, false},
		{`"auto"`, true, true, false},
		{`"auto"`, false, false, false},
		{"true", false, false, true},
		{"false", true, true, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, paths.SettingsFile), []byte("[presentation]\nwindow = "+tt.word+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		windowByDefault = tt.byDefault
		s, h, err := paths.LoadSettings(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		said := h.Upgrade()
		if window, _ := opensWindow(s, h); window != tt.window || strings.Contains(said, "reset to the default: presentation.window: takes text") != tt.reset {
			t.Errorf("window = %s on a build drawing in the window %t: the window %t, said %q", tt.word, tt.byDefault, window, said)
		}
	}
}

// TestEachRunIsValidatedInTheModeItRuns: buildConfig gives an invocation the Mode
// main dispatches it in, so Config.Validate holds it to that mode's rules with
// every flag they read: the fleet's pod start loads as a dedicated host, and what
// only a dedicated host or a host honors is refused elsewhere.
func TestEachRunIsValidatedInTheModeItRuns(t *testing.T) {
	saved, watch, headless, script, replay := flagSession, *flagWatch, *flagHeadless, *flagScript, *flagReplay
	t.Cleanup(func() {
		flagSession, *flagWatch, *flagHeadless, *flagScript, *flagReplay = saved, watch, headless, script, replay
	})
	bot := func(f sessionFlags) func() { return func() { *flagHeadless, flagSession = true, f } }
	for _, tt := range []struct {
		name    string
		set     func()
		mode    app.Mode
		refused string // what Validate says; "" for a run that loads, checked where it presents nothing
	}{
		{"vif", func() {}, app.ModePlay, ""},
		{"-watch -bot", func() { *flagWatch, flagSession.bot = true, "1" }, app.ModeScript, ""},
		{"-headless -bot", bot(sessionFlags{bot: "1"}), app.ModeHeadless, ""},
		{"-script", func() { *flagScript = "s.toml" }, app.ModeHeadless, ""},
		{"-replay", func() { *flagReplay = "j.jsonl" }, app.ModeReplay, ""},
		{"-replay -headless", func() { *flagReplay, *flagHeadless = "j.jsonl", true }, app.ModeHeadless, ""},
		{"the Dockerfile's -serve", func() {
			flagSession = sessionFlags{serve: ":7777", probe: ":7778", size: "120x40", players: 4,
				firstJoin: 2 * time.Minute, empty: 2 * time.Minute, drain: 20 * time.Second}
		}, app.ModeServer, ""},
		{"-headless -bot -join <site> -players 2", bot(sessionFlags{bot: "1", join: "https://site.example", players: 2}), app.ModeHeadless, ""},
		{"-headless -bot -join -players 2", bot(sessionFlags{bot: "1", join: "host.example:7777", players: 2}), app.ModeHeadless, "not a joining guest"},
		{"-headless -bot -probe", bot(sessionFlags{bot: "1", probe: ":7778"}), app.ModeHeadless, "-probe serves a dedicated host"},
		{"-headless -bot -drain", bot(sessionFlags{bot: "1", drain: time.Second}), app.ModeHeadless, "session lifetime bounds"},
		{"-headless -bot -host -listing", bot(sessionFlags{bot: "1", host: ":7777", listing: "everyone"}), app.ModeHeadless, `-listing "everyone"`},
		{"-serve <router>", func() { flagSession = sessionFlags{serve: "vifs://lixen.com:7777"} }, app.ModeServer, "routed through a router"},
	} {
		*flagWatch, *flagHeadless, *flagScript, *flagReplay, flagSession = false, false, "", "", sessionFlags{}
		tt.set()
		cfg := buildConfig()
		cfg.Normalize()
		err := cfg.Validate()
		if cfg.Mode != tt.mode || (tt.refused != "" || !cfg.Mode.Presents()) &&
			(err == nil) != (tt.refused == "") || err != nil && !strings.Contains(err.Error(), tt.refused) {
			t.Errorf("%s runs as %s: %v", tt.name, cfg.Mode, err)
		}
	}
}

// vifArgs, set in its environment, has the test binary run as vif with those
// arguments, a line each (TestMain).
const vifArgs = "VIF_TEST_ARGS"

// TestMain runs the binary as vif built with no window where vifArgs is set, so a
// test reads what a whole invocation leaves behind.
func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv(vifArgs); ok {
		os.Args, openWindow = append(os.Args[:1], strings.Split(args, "\n")...), nil
		complain = func(msg string) { fmt.Fprintln(os.Stderr, complained+msg) }
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// invoke runs vif with args, the player's roots and state under dir, and returns
// what it printed on stdout and on stderr and whether it exited zero.
func invoke(dir string, args ...string) (string, string, bool) {
	var out, complaint strings.Builder
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), vifArgs+"="+strings.Join(args, "\n"), paths.SystemRootsEnv+"=",
		"HOME="+dir, "AppData="+dir, "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir, "XDG_CACHE_HOME="+dir)
	cmd.Stdout, cmd.Stderr = &out, &complaint
	err := cmd.Run()
	return out.String(), complaint.String(), err == nil
}

func TestScopeFlagValidatesDuringParse(t *testing.T) {
	fs, _, _ := newDiagnosticFlagSet()
	err := fs.Parse([]string{"-ls", "not-a-scope"})
	if err == nil || !strings.Contains(err.Error(), "unknown scope") {
		t.Fatalf("Parse() error = %v, want unknown scope", err)
	}
}

func TestTickFlagRejectsNegativeValues(t *testing.T) {
	fs, _, _ := newDiagnosticFlagSet()
	err := fs.Parse([]string{"-lt", "-1"})
	if err == nil || !strings.Contains(err.Error(), "non-negative tick count") {
		t.Fatalf("Parse() error = %v, want non-negative tick count", err)
	}
}

func TestDevFlagTriState(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		fallback bool
		set      bool
		want     bool
	}{
		{name: "unset defers false", fallback: false, want: false},
		{name: "unset defers true", fallback: true, want: true},
		{name: "bare forces on", args: []string{"-dev"}, set: true, want: true},
		{name: "false forces off", args: []string{"-dev=false"}, fallback: true, set: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, _, dev := newDiagnosticFlagSet()
			if err := fs.Parse(tt.args); err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if dev.set != tt.set {
				t.Errorf("set = %v, want %v", dev.set, tt.set)
			}
			if got := dev.valueOr(tt.fallback); got != tt.want {
				t.Errorf("valueOr(%v) = %v, want %v", tt.fallback, got, tt.want)
			}
		})
	}
}

func TestSessionFlags(t *testing.T) {
	fs := flag.NewFlagSet("session", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var session sessionFlags
	session.register(fs)
	if err := fs.Parse([]string{"-host", ":7777", "-join", "host.example:7777"}); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if session.host != ":7777" || session.join != "host.example:7777" {
		t.Fatalf("session flags = host %q join %q", session.host, session.join)
	}
	if err := (sessionFlags{players: 4}).validateInvocation(); err != nil {
		t.Fatalf("a solo run rejected its later host cap: %v", err)
	}
	for _, bad := range []sessionFlags{{serve: ":7777", name: "UPPER_x!"}, {host: ":7777", passphrase: "eight or more", admit: "ticket:key"},
		{host: ":7777", passphrase: "eight or more", passphraseFile: "p"}, {join: "host.example:7777", passphraseFile: "p"},
		{serve: ":7777", passphraseFile: "p", admit: "ticket:key"}, {join: "https://site.example", passphrase: "eight or more"},
		{host: ":7777", slow: converge.SlowPolicy{Window: -time.Second}}, {host: ":7777", slow: converge.SlowPolicy{LatePerSecond: math.NaN()}},
		{host: ":7777", slow: converge.SlowPolicy{LatePerSecond: math.Inf(1)}},
		{host: ":7777", slow: converge.SlowPolicy{BytesPerSecond: -1}}, {host: ":7777", shed: converge.ShedPolicy{Window: -time.Second}}} {
		if err := bad.validateInvocation(); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
	for name, file := range map[string]struct {
		text   string
		mode   os.FileMode // 0 for no such file
		phrase string      // none where refused, which names the file once
	}{
		"mine":   {"eight or more\n", 0o600, "eight or more"},
		"crlf":   {"eight or more\r\n", 0o600, "eight or more"},
		"shown":  {"eight or more\n", 0o644, ""},
		"shared": {"eight or more\n", 0o620, ""},
		"lines":  {"eight or more\nand more\n", 0o600, ""},
		"empty":  {"\n", 0o600, ""},
		"none":   {"", 0, ""},
	} {
		path := filepath.Join(t.TempDir(), name)
		if file.mode != 0 && (os.WriteFile(path, []byte(file.text), file.mode) != nil || os.Chmod(path, file.mode) != nil) {
			t.Fatal(name)
		}
		phrase, err := readPassphrase(path)
		// Windows keeps no modes that say who else may read or write a file
		if (phrase != file.phrase || (err == nil) != (file.phrase != "") || err != nil && strings.Count(err.Error(), path) != 1) && (file.mode&0o077 == 0 || runtime.GOOS != "windows") {
			t.Errorf("-passphrase-file of a %v file holding %q read %q, %v", file.mode, file.text, phrase, err)
		}
	}
	was := flagSession
	t.Cleanup(func() { flagSession = was })
	for _, tt := range []struct {
		session sessionFlags
		joins   bool // the phrase is the host's, for its door to prove
	}{{sessionFlags{join: "host.example:7777"}, true}, {sessionFlags{spectate: "host.example:7777"}, true}, {sessionFlags{host: ":7777"}, false}} {
		tt.session.passphrase = "eight or more"
		flagSession = tt.session
		if m := buildConfig().Membership; m.Passphrase != "eight or more" || m.PassphraseForJoin != tt.joins {
			t.Errorf("%+v built the passphrase %q, for the join %t; want it, %t", tt.session, m.Passphrase, m.PassphraseForJoin, tt.joins)
		}
	}
	if bots, err := app.BotSpecs("2"); err != nil || !slices.Equal(bots, []string{"", ""}) {
		t.Fatalf("-bot 2 seats %q, %v; want two seats naming no graph, each its scenario's own bot", bots, err)
	}
	if bots, err := app.BotSpecs("1:default"); err != nil || !slices.Equal(bots, []string{"default"}) {
		t.Fatalf("-bot 1:default seats %v, %v", bots, err)
	}
	if bots, err := app.BotSpecs("0"); err != nil || len(bots) != 0 {
		t.Fatalf("-bot 0 seats %v, %v", bots, err)
	}
	for _, spec := range []string{"17", "-1", ":default"} {
		if err := (sessionFlags{bot: spec}).validateInvocation(); err == nil {
			t.Fatalf("-bot %s was accepted", spec)
		}
	}
}

// TestSpectateFlags: -spectate takes the address -join takes and, after it, the slot
// looked from first, and combines with no flag that hosts or joins; -spectators is a
// host's count, whose 0 takes none and whose absence is the default, and
// -spectate-domain one of its two words, another refused naming the flag.
func TestSpectateFlags(t *testing.T) {
	saved := flagSession
	t.Cleanup(func() { flagSession = saved })
	fs := flag.NewFlagSet("spectate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var session sessionFlags
	session.register(fs)
	mute := fs.Bool("mute", false, "")
	if err := fs.Parse(botArgs(fs, []string{"-spectate", "host.example:7777/duel", "A", "-mute"})); err != nil {
		t.Fatal(err)
	}
	if !*mute || fs.NArg() != 0 {
		t.Fatalf("the slot took the flag after it: mute %t, rest %v", *mute, fs.Args())
	}
	flagSession = session
	if cfg := buildConfig().Membership; !cfg.Watch || cfg.Follow != 0xA || cfg.JoinAddress != "host.example:7777" || cfg.SessionName != "duel" || cfg.Spectators != 0 {
		t.Fatalf("-spectate host.example:7777/duel A built %+v", cfg)
	}
	for _, ok := range []sessionFlags{{spectate: "host.example:7777"}, {spectate: "wss://host.example/vif 3"},
		{host: ":7777", spectators: "0"}, {spectators: "64"}} {
		if err := ok.validateInvocation(); err != nil {
			t.Errorf("%+v refused: %v", ok, err)
		}
	}
	for _, bad := range []sessionFlags{{spectate: "host.example:7777 G"}, {spectate: "host.example:7777 1 2"},
		{spectate: "https://host.example"}, {spectate: "host.example:7777", join: "host.example:7777"},
		{spectate: "host.example:7777", host: ":7777"}, {spectate: "host.example:7777", serve: ":7777"},
		{spectators: "-1"}, {spectators: "many"}, {spectators: "4096"}} {
		if err := bad.validateInvocation(); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	for _, word := range []string{"all", "Player", ""} {
		if err := fs.Parse([]string{"-spectate-domain", word}); err == nil || !strings.Contains(err.Error(), " -spectate-domain: ") {
			t.Errorf("-spectate-domain %q: %v", word, err)
		}
	}
	flagSession = sessionFlags{host: ":7777", spectators: "0"}
	if got := buildConfig().Membership.Spectators; got >= 0 {
		t.Fatalf("-spectators 0 feeds %d, want none", got)
	}
}

// TestHostTakesARouterAndItsListing: -host names a router, vif:// or vifs://, beside
// doors of its own, to publish its game through, by what -ca names, and -listing how the
// site lists it: refused without a router, as a second router and a router naming a game
// are.
func TestHostTakesARouterAndItsListing(t *testing.T) {
	saved, trust := flagSession, sessionTrust
	t.Cleanup(func() { flagSession, sessionTrust = saved, trust })
	for _, ok := range []sessionFlags{{host: "vifs://lixen.com:7777", listing: "public"},
		{host: ":7777,vif://router.example:7777", listing: "private"}, {host: "vifs://lixen.com:7777"}} {
		if err := ok.validateInvocation(); err != nil {
			t.Errorf("%+v refused: %v", ok, err)
		}
	}
	for _, bad := range []sessionFlags{{host: ":7777", listing: "public"}, {listing: "public"},
		{host: "vifs://lixen.com:7777/0123456789abcdef"}, {host: "vif://a.example:7777,vifs://b.example:7777"}} {
		if err := bad.validateInvocation(); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	flagSession, sessionTrust = sessionFlags{host: " :7777 , vifs://lixen.com:7777", listing: "public"}, new(tls.Config)
	if m := buildConfig().Membership; m.HostAddress != ":7777,vifs://lixen.com:7777" || m.Listing != "public" || m.Trust != sessionTrust {
		t.Fatalf("-host, -listing and -ca built host %q listing %q, -ca's trust held %t", m.HostAddress, m.Listing, m.Trust == sessionTrust)
	}
}

// TestARunTrustsWhatItsCaNames: what -ca names is what the run dials by, from its command
// line on: a self-signed door, taken as it is without it, is refused under the
// fingerprint of another.
func TestARunTrustsWhatItsCaNames(t *testing.T) {
	own, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	door, err := tls.Listen("tcp", "127.0.0.1:0", own)
	if err != nil {
		t.Fatal(err)
	}
	defer door.Close()
	go func() {
		for conn, err := door.Accept(); err == nil; conn, err = door.Accept() {
			_ = conn.(*tls.Conn).Handshake()
			_ = conn.Close()
		}
	}()
	_, complaint, ok := invoke(t.TempDir(), "-headless", "-bot", "-join", "vifs://"+door.Addr().String(), "-ca", "sha256:"+strings.Repeat("00", 32))
	if ok || !strings.Contains(complaint, "does not match the fingerprint given for it") {
		t.Fatalf("a join under another door's -ca, exit zero %t: %s", ok, complaint)
	}
}

// TestRelayNamesARouterByEitherScheme: -relay vif://<router>, or vifs:// at a front
// door under TLS, is the router the run publishes its door through, kept as given;
// any other address is one the run binds.
func TestRelayNamesARouterByEitherScheme(t *testing.T) {
	saved := flagSession
	t.Cleanup(func() { flagSession = saved })
	for relay, want := range map[string]string{"vif://router.example:7777": "vif://router.example:7777",
		"vifs://lixen.com:7777": "vifs://lixen.com:7777", "tcp://:7778": ":7778"} {
		flagSession = sessionFlags{join: "host.example:7777", relay: relay}
		if err := flagSession.validateInvocation(); err != nil {
			t.Errorf("-relay %s refused: %v", relay, err)
		}
		if got := buildConfig().Membership.RelayAddress; got != want {
			t.Errorf("-relay %s relays at %q, want %q", relay, got, want)
		}
	}
}

// TestSizeNamesAScreenOrAsksToFit: -size WxH is the run's size, fit asks for its
// screen's and names none, and any other word is refused.
func TestSizeNamesAScreenOrAsksToFit(t *testing.T) {
	saved := flagSession
	t.Cleanup(func() { flagSession = saved })
	for size, want := range map[string]struct {
		w, h int
		fit  bool
	}{"": {}, "100x30": {w: 100, h: 30}, "fit": {fit: true}} {
		flagSession = sessionFlags{size: size}
		if err := flagSession.validateInvocation(); err != nil {
			t.Errorf("-size %q is refused: %v", size, err)
		}
		if cfg := buildConfig(); cfg.Width != want.w || cfg.Height != want.h || cfg.FitSize != want.fit {
			t.Errorf("-size %q is %dx%d, fit %t; want %dx%d, fit %t", size, cfg.Width, cfg.Height, cfg.FitSize, want.w, want.h, want.fit)
		}
	}
	for _, size := range []string{"big", "0x40", "fit80"} {
		if err := (sessionFlags{size: size}).validateInvocation(); err == nil {
			t.Errorf("-size %q is taken", size)
		}
	}
	if err := (sessionFlags{size: "fit", spectate: "host.example:7777"}).validateInvocation(); err == nil {
		t.Error("-size is taken with -spectate, which watches its session's map")
	}
}

// TestASessionMigratesOnlyWhereItsHostAskedForIt: -authority migrate is the one word
// that lets a session move to a guest, whatever shape the run hosts in; with none,
// a session ends with its host, a dedicated one's and a person's alike.
func TestASessionMigratesOnlyWhereItsHostAskedForIt(t *testing.T) {
	saved := flagSession
	t.Cleanup(func() { flagSession = saved })
	for _, tt := range []struct {
		flags   sessionFlags
		migrate bool
	}{
		{sessionFlags{}, false}, // a solo run, which may :host later
		{sessionFlags{host: ":7777"}, false},
		{sessionFlags{serve: ":7777"}, false},
		{sessionFlags{host: ":7777", authority: authorityHost}, false},
		{sessionFlags{host: ":7777", authority: authorityMigrate}, true},
		{sessionFlags{serve: ":7777", authority: authorityMigrate}, true},
	} {
		flagSession = tt.flags
		if got := buildConfig().Membership.Migrate; got != tt.migrate {
			t.Errorf("-host %q -serve %q -authority %q migrates: %t; want %t",
				tt.flags.host, tt.flags.serve, tt.flags.authority, got, tt.migrate)
		}
	}
}

// TestAnAddressNamesItsSchemeAndSession pins the one address grammar every flag
// and command reads: the scheme picks the transport, tcp when none is given.
func TestAnAddressNamesItsSchemeAndSession(t *testing.T) {
	for _, tc := range []struct {
		target string
		scheme link.Scheme
		addr   string
		name   string
	}{
		{"host.example:7777", link.SchemeTCP, "host.example:7777", ""},
		{"tcp://host.example:7777", link.SchemeTCP, "host.example:7777", ""},
		{"vif://host.example:7777/7f3c1a", link.SchemeTCP, "host.example:7777", "7f3c1a"},
		{"host.example:7777/7f3c1a", link.SchemeTCP, "host.example:7777", "7f3c1a"},
		{"wss://site.example/vif/ws/7f3c1a", link.SchemeWebSocket, "wss://site.example/vif/ws/7f3c1a", "7f3c1a"},
		{"ws://127.0.0.1:7779/", link.SchemeWebSocket, "ws://127.0.0.1:7779/", ""},
		{"https://site.example/vif", link.SchemeSite, "https://site.example", ""},
	} {
		e, err := link.ParseEndpoint(tc.target)
		if err != nil || e.Scheme != tc.scheme || e.Addr != tc.addr || e.Name != tc.name {
			t.Errorf("ParseEndpoint(%q) = %+v, %v; want %s %q %q", tc.target, e, err, tc.scheme, tc.addr, tc.name)
		}
	}
	for _, f := range []sessionFlags{{join: "ftp://host.example:21"}, {host: "wss://site.example/vif/ws", cert: "host.pem"}, {host: "host.example"},
		{host: "https://site.example"}, {host: ":7777,:7778/name"}, {host: ":7777,"},
		{serve: "wss://:7777"}, {serve: ":7777,wss://:7778"}, {key: "host.pem"}, {host: "ws://:7777/vif/"}, {join: "host.example:7777", listen: "ws://:7778"},
		{relay: ":7778"}, {host: ":7777", relay: ":7778"},
		{host: "wss://:7777", cert: "host.pem", selfsign: true}} {
		if err := f.validateInvocation(); err == nil {
			t.Errorf("%+v was accepted", f)
		}
	}
	for _, f := range []sessionFlags{{host: "ws://:7777"}, {serve: "ws://127.0.0.1:7777/"}, {join: "https://site.example", players: 2},
		{serve: "wss://:7777", cert: "host.pem"}, {host: "wss://:7777", cert: "host.pem", key: "key.pem"}, {cert: "host.pem"},
		{host: ":7777,ws://:7778"}, {serve: "tcp://127.0.0.1:7777, wss://:7778", selfsign: true}, {selfsign: true},
		{join: "wss://host.example:7778/"}} {
		if err := f.validateInvocation(); err != nil {
			t.Errorf("%+v was refused: %v", f, err)
		}
	}
	if err := (sessionFlags{join: "host.example:7777/7f_3c"}).validateInvocation(); err == nil {
		t.Fatal("a join target accepted a name a URL path and a Kubernetes name would not")
	}
	if err := (sessionFlags{name: "7f3c1a"}).validateInvocation(); err == nil {
		t.Fatal("-name was accepted without a host to answer to it")
	}
	if err := (sessionFlags{join: "host.example:7777", name: "7f3c1a"}).validateInvocation(); err == nil {
		t.Fatal("a joiner accepted a name beside the target that carries one")
	}
}

// TestARefusedJoinHasItsOwnExitCode: the page reads the code, not the prose, and
// shows a refusal's reason as it is, since the reason says whether a retry helps.
func TestARefusedJoinHasItsOwnExitCode(t *testing.T) {
	ours := network.PeerIdentity{Protocol: network.ProtocolVersion}
	refused := fmt.Errorf("join vif://host.example:7777/7f3c1a: %w",
		ours.VerifyBuild(network.PeerIdentity{Protocol: network.ProtocolVersion + 1}))
	if got := exitCode(refused); got != exitRefused {
		t.Errorf("a refusal for another build exits %d, want %d", got, exitRefused)
	}
	if got := exitCode(errors.New("nothing is listening at host.example:7777")); got != exitFailure {
		t.Errorf("a join nothing answered exits %d, want %d", got, exitFailure)
	}
}

func TestScriptInvocation(t *testing.T) {
	hosted := sessionFlags{host: ":7777", players: 2}
	if err := validateInvocation("", "scenario.toml", false, hosted); err != nil {
		t.Fatalf("hosted script rejected: %v", err)
	}
	if err := validateInvocation("", "scenario.toml", true, hosted); err != nil {
		t.Fatalf("watched hosted script rejected: %v", err)
	}
	hostedBot := hosted
	hostedBot.bot = "default"
	if err := validateInvocation("", "", true, hostedBot); err != nil {
		t.Fatalf("watched hosting bot rejected: %v", err)
	}
	if err := validateInvocation("run.jrn", "scenario.toml", false, sessionFlags{}); err == nil {
		t.Fatal("-replay and -script were accepted together")
	}
	if err := validateInvocation("", "scenario.toml", false, sessionFlags{bot: "default"}); err != nil {
		t.Fatalf("-script refused the bots seated beside it: %v", err)
	}
	if err := validateInvocation("", "", false, sessionFlags{serve: ":7777", bot: "default"}); err != nil {
		t.Fatalf("-serve cannot seat bots: %v", err)
	}
	for _, none := range []sessionFlags{{}, {bot: "0"}} {
		if err := validateInvocation("", "", true, none); err == nil {
			t.Fatalf("-watch was accepted without a script or bot to present: %+v", none)
		}
	}
}

func newDiagnosticFlagSet() (*flag.FlagSet, *logFlags, *setFlag[bool]) {
	fs := flag.NewFlagSet("diagnostics", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	logs := newLogFlags()
	logs.register(fs)
	dev := newSetFlag(true, parseBoolFlag)
	fs.Var(&dev, "dev", "")
	return fs, logs, &dev
}

// TestHelpListsEveryFlag walks the registered flags against the help table in both
// directions, so a flag cannot be registered and unmentioned, or documented and gone.
func TestHelpListsEveryFlag(t *testing.T) {
	registered := map[string]bool{}
	for _, name := range registeredFlagNames() {
		registered[name] = true
	}

	documented := map[string]bool{}
	for _, section := range helpSections("", "", "") {
		if section.title == "" {
			t.Error("a help section has no heading")
		}
		for _, line := range section.lines {
			if len(line.names) == 0 || line.hint == "" {
				t.Errorf("%s: a line has no name or no hint", section.title)
			}
			if strings.Contains(line.hint, "\n") {
				t.Errorf("-%s: the hint is more than one line", line.names[0])
			}
			for _, name := range line.names {
				if documented[name] {
					t.Errorf("-%s appears in the help twice", name)
				}
				documented[name] = true
				if !registered[name] {
					t.Errorf("-%s is in the help and is not a registered flag", name)
				}
			}
		}
	}
	for name := range registered {
		if !documented[name] {
			t.Errorf("-%s is registered and absent from the help", name)
		}
	}
}

// TestScopeNoteMatchesTheParser feeds the -ls note back through the parser it
// describes, so a scope renamed in vlog fails here rather than in a help text
// nobody re-reads.
func TestScopeNoteMatchesTheParser(t *testing.T) {
	var union vlog.Scope
	for _, row := range scopeRows {
		byName, err := vlog.ParseScopes(row.name, vlog.ScopeNone)
		if err != nil {
			t.Fatalf("the help offers scope %q, which the parser refuses: %v", row.name, err)
		}
		byLetter, err := vlog.ParseScopes(row.letter, vlog.ScopeNone)
		if err != nil {
			t.Fatalf("the help offers letter %q, which the parser refuses: %v", row.letter, err)
		}
		if byName != byLetter {
			t.Errorf("scope %q and letter %q select different sets", row.name, row.letter)
		}
		union |= byName
	}
	// The claim the old hint got wrong: `all` is every scope, so `all+dispatch`
	// says the same thing twice.
	all, err := vlog.ParseScopes("all", vlog.ScopeNone)
	if err != nil {
		t.Fatalf("parse all: %v", err)
	}
	if union != all {
		t.Errorf("the listed scopes union to %v, and all is %v", union, all)
	}
}

// TestHelpRendersOneLinePerFlag pins the shape rather than the words: every flag
// occupies one line, which is what makes the output greppable.
func TestHelpRendersOneLinePerFlag(t *testing.T) {
	var out strings.Builder
	writeUsage(&out)
	text := out.String()

	for _, section := range helpSections("", "", "") {
		for _, line := range section.lines {
			want := line.render()
			n := strings.Count(text, "  "+want+" ")
			if n != 1 {
				t.Errorf("%q appears %d times in the help, want once", want, n)
			}
		}
	}
	if strings.Contains(text, "Alias of") {
		t.Error("the help still describes a flag as an alias instead of sharing its line")
	}
}

// TestGeneratedFilesAreTheHelpTable keeps every file rendered from the flag table
// committed as rendered, doc/development.md's flag lists in the document around
// them; after a flag changes, VIF_WRITE_GENERATED=1 rewrites them.
func TestGeneratedFilesAreTheHelpTable(t *testing.T) {
	const development = "../../doc/development.md"
	reference := func(w io.Writer) {
		doc, err := os.ReadFile(development)
		head, rest, start := strings.Cut(string(doc), referenceStart)
		_, tail, end := strings.Cut(rest, referenceEnd)
		if err != nil || !start || !end {
			t.Fatalf("%s holds no generated flag lists: %v", development, err)
		}
		io.WriteString(w, head)
		writeReference(w)
		io.WriteString(w, tail)
	}
	for page, render := range map[string]func(io.Writer){
		"../../doc/vif.6":               writeManual,
		"../../deploy/package/vif.bash": writeBashCompletion,
		"../../deploy/package/_vif":     writeZshCompletion,
		"../../deploy/package/vif.fish": writeFishCompletion,
		development:                     reference,
	} {
		var want strings.Builder
		render(&want)
		if os.Getenv("VIF_WRITE_GENERATED") == "1" {
			if err := os.WriteFile(page, []byte(want.String()), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want.String() {
			t.Errorf("%s is stale; VIF_WRITE_GENERATED=1 go test ./cmd/vif -run Generated rewrites it", page)
		}
	}
}

// TestTheBotFlagReadsTheWordsOfTheBotCommand: no verb and add seat bots as the run
// starts, a path whole though it holds a space; a verb that keeps bot files is
// run by itself and seats none, a word of its between quotes one word, and drop
// is a run's alone.
func TestTheBotFlagReadsTheWordsOfTheBotCommand(t *testing.T) {
	for _, tt := range []struct {
		bot, spec string
		files     []string
		refused   bool
	}{
		{bot: "1", spec: "1"},
		{bot: "add", spec: "1"},
		{bot: "add 2:cave", spec: "2:cave"},
		{bot: "my bots/x.toml", spec: "my bots/x.toml"},
		{bot: `add "my bots/x.toml"`, spec: "my bots/x.toml"},
		{bot: "list", files: []string{"list"}},
		{bot: "create mine import cave", files: []string{"create", "mine", "import", "cave"}},
		{bot: `export cave "my model.toml"`, files: []string{"export", "cave", "my model.toml"}},
		{bot: "drop 1", refused: true},
		{bot: "add 1 2", refused: true},
	} {
		f := sessionFlags{bot: tt.bot}
		err := f.validateInvocation()
		if (err != nil) != tt.refused || err == nil && (f.botSpec() != tt.spec || !slices.Equal(f.botFiles(), tt.files)) {
			t.Errorf("-bot %s seats by %q and keeps files by %v, %v", tt.bot, f.botSpec(), f.botFiles(), err)
		}
	}
}

// TestBotOperandsKeepTheFollowingFlags: -bot's words and -spectate's slot are
// folded into their flag ahead of the parser, which still refuses a flag of three
// dashes and a -spectate with no address after it.
func TestBotOperandsKeepTheFollowingFlags(t *testing.T) {
	for _, tt := range []struct {
		args    []string
		spec    string
		watch   bool
		refused bool
	}{
		{args: []string{"-bot"}, spec: "1"},
		{args: []string{"-bot", "-watch"}, spec: "1", watch: true},
		{args: []string{"-bot", "2:default", "-watch"}, spec: "2:default", watch: true},
		{args: []string{"--bot=default", "-watch"}, spec: "default", watch: true},
		{args: []string{"-bot", "create", "mine", "import", "cave.kraken", "-watch"}, spec: "create mine import cave.kraken", watch: true},
		{args: []string{"-bot", "export", "cave", "my model.toml", "-watch"}, spec: `export cave "my model.toml"`, watch: true},
		{args: []string{"---bot", "list"}, refused: true},
		{args: []string{"-spectate", "-watch"}, refused: true},
		{args: []string{"-watch", "-spectate"}, refused: true},
	} {
		fs := flag.NewFlagSet("bot", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var spec string
		fs.StringVar(&spec, "bot", "", "")
		fs.String("spectate", "", "")
		watch := fs.Bool("watch", false, "")
		if err := fs.Parse(botArgs(fs, tt.args)); err != nil || tt.refused {
			if (err != nil) != tt.refused {
				t.Errorf("%v: %v", tt.args, err)
			}
			continue
		}
		if spec != tt.spec || *watch != tt.watch || fs.NArg() != 0 {
			t.Fatalf("%v parsed as %q watch=%v rest=%v", tt.args, spec, *watch, fs.Args())
		}
	}
}
