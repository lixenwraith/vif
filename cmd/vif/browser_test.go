//go:build js && wasm

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall/js"
	"testing"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
)

// TestBrowserSpeakerPostsSoundAlone: the speaker posts a buffer that sounds, as the
// page's audio, and nothing else; a page that plays no sound has no speaker
func TestBrowserSpeakerPostsSoundAlone(t *testing.T) {
	if speaker() != nil {
		t.Fatal("a speaker without a page that plays sound")
	}
	var posted []int
	post := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if args[0].String() == kindAudio {
			posted = append(posted, args[1].Get("data").Get("length").Int())
		}
		return nil
	})
	defer post.Release()
	js.Global().Set("terminalPage", map[string]any{"features": []any{kindAudio}, "post": post})
	defer js.Global().Delete("terminalPage")
	s := speaker()
	if s == nil {
		t.Fatal("no speaker on a page that plays sound")
	}
	for _, p := range [][]byte{make([]byte, 8), {0, 0, 1, 0}} {
		if n, err := s.Write(p); n != len(p) || err != nil {
			t.Fatalf("Write(%v) = %d, %v", p, n, err)
		}
	}
	if len(posted) != 1 || posted[0] != 4 {
		t.Fatalf("posted %v, want the 4-byte buffer alone", posted)
	}
}

// TestBrowserBringsTheKeptSettingsUpToDateOnce: the settings document a page kept
// from an earlier visit is read brought up to date, naming the changes, and the
// start keeps the upgrade, which names none after; nothing kept, or a document that
// does not parse, is the embedded one until the first change, the start saying why.
func TestBrowserBringsTheKeptSettingsUpToDateOnce(t *testing.T) {
	was, wasNotice := settingsStore, pageNotice
	t.Cleanup(func() { settingsStore, pageNotice = was, wasNotice })
	kept, _ := keptSettings([]byte("[play]\nmouse = false # mine\neffects = 1\n"), nil)
	s, store, err := paths.LoadSettings("", kept)
	if err != nil || s.Play.Mouse {
		t.Fatalf("read %+v, %v", s.Play, err)
	}
	settingsStore = store
	if said := upgradeOwn(resource.Options{}); !strings.HasPrefix(said, `Settings brought up to date: dropped unknown key "play.effects"`) {
		t.Fatalf("the start said %q", said)
	}
	_, again, err := paths.LoadSettings("", kept)
	if doc, _ := kept.Load(); err != nil || again.Upgrade() != "" || !strings.Contains(string(doc), "mouse = false # mine") {
		t.Fatalf("kept %v:\n%s", err, doc)
	}
	for doc, said := range map[string]string{"": "", "[play\n": "Settings this browser kept not read: expected closing bracket"} {
		var kept *pageStore
		kept, pageNotice = keptSettings([]byte(doc), nil)
		s, store, err := paths.LoadSettings("", kept)
		settingsStore = store
		if _, none := kept.Load(); err != nil || !errors.Is(none, config.ErrConfigNotFound) || s.Play != paths.DefaultPlay() {
			t.Errorf("kept %q: %+v, %v", doc, s.Play, err)
		}
		if start := upgradeOwn(resource.Options{}); !strings.HasPrefix(start, said) || (said == "") != (start == "") {
			t.Errorf("kept %q, the start said %q", doc, start)
		}
	}
}

// TestBrowserSavesOnWhatAnotherTabKept: a run's write of its settings holds the
// page's lock on them and writes on the document the page keeps then, so a change
// another tab saved since the run read it stays beside the run's own; one that does
// not parse it writes over, as the start reads none
func TestBrowserSavesOnWhatAnotherTabKept(t *testing.T) {
	var kept string
	var locks, releases int
	post := js.FuncOf(func(_ js.Value, args []js.Value) any {
		page, kind, fields := js.Global().Get("terminalPage"), args[0].String(), args[1]
		switch {
		case kind == "zoom":
			page.Call("event", map[string]any{"type": "fitted"})
		case kind == "keep":
			kept = fields.Get("text").String()
		case kind == kindSettings && fields.Get("op").String() == "lock":
			locks++
			page.Call("event", map[string]any{"type": kindSettings, "id": fields.Get("id"), "text": kept})
		case kind == kindSettings:
			releases++
		}
		return nil
	})
	defer post.Release()
	frame := js.FuncOf(func(js.Value, []js.Value) any { return nil })
	defer frame.Release()
	js.Global().Set("terminalPage", map[string]any{"features": []any{kindSettings}, "post": post, "frame": frame})
	defer js.Global().Delete("terminalPage")
	open := func() (*terminal.Page, error) { return terminal.OpenPage(terminal.PageConfig{}) }
	for other, want := range map[string]string{
		"[play]\nmouse = false\nhud = false # another tab's\n": "hud = false # another tab's",
		"[play\n": "[play]\n",
	} {
		kept, locks, releases = "[play]\nmouse = false\n", 0, 0
		read, _ := keptSettings([]byte(kept), &pageAsks{open: open})
		s, store, err := paths.LoadSettings("", read)
		if err != nil {
			t.Fatal(err)
		}
		kept = other
		play := s.Play
		play.Music = !s.Play.Music
		if err := store.SetPlay(s.Play, play); err != nil {
			t.Fatal(err)
		}
		store.Flush()
		if !strings.Contains(kept, want) || !strings.Contains(kept, "music = "+strconv.FormatBool(play.Music)) || locks != 1 || releases != 1 {
			t.Errorf("another tab kept %q; the page keeps, after %d locks and %d releases:\n%s", other, locks, releases, kept)
		}
	}
}

// TestBrowserKeepsWhatABotLearnedAsThePagesDocuments: a population is a document
// the page keeps under its name. The page names those it held as the run began;
// one the run stores or removes since is read from the run, and told to the page.
func TestBrowserKeepsWhatABotLearnedAsThePagesDocuments(t *testing.T) {
	posted := map[string]string{}
	post := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if args[0].String() == "keep" {
			posted[args[1].Get("name").String()] = args[1].Get("text").String()
		}
		return nil
	})
	defer post.Release()
	js.Global().Set("terminalPage", map[string]any{"post": post,
		"kept": map[string]any{docBots: "default.fighter.walk\nmine.cave.raid", docBot + "default.fighter.walk": "walked", docBot + "mine.cave.raid": "raided"}})
	defer js.Global().Delete("terminalPage")
	p := &keptPopulations{kept: map[string][]byte{}}
	read := func(name string) string {
		doc, err := p.Open(name).Load()
		if err != nil {
			t.Fatal(err)
		}
		return string(doc)
	}
	if got := p.Names(); !slices.Equal(got, []string{"default.fighter.walk", "mine.cave.raid"}) || read("mine.cave.raid") != "raided" {
		t.Fatalf("the page's populations read as %v, one %q", got, read("mine.cave.raid"))
	}
	if err := p.Open("mine.cave.kraken").Store([]byte("fought")); err != nil {
		t.Fatal(err)
	}
	if err := p.Remove("mine.cave.raid"); err != nil {
		t.Fatal(err)
	}
	if got := p.Names(); !slices.Equal(got, []string{"default.fighter.walk", "mine.cave.kraken"}) || read("mine.cave.kraken") != "fought" || read("mine.cave.raid") != "" {
		t.Fatalf("after a store and a remove the run reads %v, %q and %q", got, read("mine.cave.kraken"), read("mine.cave.raid"))
	}
	if text, told := posted[docBot+"mine.cave.raid"]; posted[docBot+"mine.cave.kraken"] != "fought" || !told || text != "" {
		t.Fatalf("the page was told to keep %v: want the new population, and the removed one empty", posted)
	}
}

// TestBrowserPlaysSoloWithoutTheSessionTheGameReads: the page's solo launch drops
// what the game's parser reads as the session joined or spectated: a flag of one
// dash or two, its address after = or as the next word, the slot after -spectate's
// address in any form a slot takes, and -place.
func TestBrowserPlaysSoloWithoutTheSessionTheGameReads(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "vif.js"))
	if err != nil {
		t.Skip("the page's script is not beside this test: " + err.Error())
	}
	start := strings.Index(string(src), "const sessionFlag =") // joinLink's pattern too
	end := strings.Index(string(src[max(start, 0):]), "\n    }\n")
	if start < 0 || end < 0 {
		t.Fatal("web/vif.js declares no sessionFlag and soloArguments")
	}
	if used := strings.Index(string(src), "soloArguments(launched)"); used < start { // a const read before it is declared throws
		t.Fatalf("web/vif.js reads soloArguments at %d, before sessionFlag is declared at %d: a launch argument stops the page", used, start)
	}
	solo := js.Global().Call("eval", "(function() {"+string(src[start:start+end+6])+"\nreturn soloArguments; })()")
	for _, tt := range []struct{ args, solo []string }{
		{[]string{"-spectate", "host.example:7777", "0xA", "-mute"}, []string{"-mute"}},
		{[]string{"--spectate=host.example:7777", "10", "-nw"}, []string{"-nw"}},
		{[]string{"-mute", "--spectate", "host.example:7777"}, []string{"-mute"}},
		{[]string{"--join=wss://site.example/vif/ws/7f3c1a", "-mute"}, []string{"-mute"}},
		{[]string{"-join", "host.example:7777", "--place", "3", "-s", "td"}, []string{"-s", "td"}},
	} {
		args := make([]any, len(tt.args))
		for i, arg := range tt.args {
			args[i] = arg
		}
		got := solo.Invoke(args)
		kept := make([]string, got.Length())
		for i := range kept {
			kept[i] = got.Index(i).String()
		}
		if !slices.Equal(kept, tt.solo) {
			t.Errorf("solo of %q keeps %q, want %q", tt.args, kept, tt.solo)
		}
	}
}
