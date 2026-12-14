//go:build js && wasm

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall/js"
	"testing"

	"github.com/lixenwraith/config"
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
// does not parse, is the embedded one until the first change.
func TestBrowserBringsTheKeptSettingsUpToDateOnce(t *testing.T) {
	was := settingsStore
	t.Cleanup(func() { settingsStore = was })
	kept := keptSettings([]byte("[play]\nmouse = false # mine\neffects = 1\n"))
	s, store, err := paths.LoadSettings("", kept)
	if err != nil || s.Play.Mouse {
		t.Fatalf("read %+v, %v", s.Play, err)
	}
	settingsStore = store
	if said := upgradeOwn(resource.Options{}); !strings.HasPrefix(said, `Settings brought up to date: dropped unknown key "play.effects"`) {
		t.Fatalf("the start said %q", said)
	}
	if _, again, err := paths.LoadSettings("", kept); err != nil || again.Upgrade() != "" || !strings.Contains(string(kept.Doc), "mouse = false # mine") {
		t.Fatalf("kept %v:\n%s", err, kept.Doc)
	}
	for _, doc := range []string{"", "[play\n"} {
		kept := keptSettings([]byte(doc))
		s, _, err := paths.LoadSettings("", kept)
		if _, none := kept.Load(); err != nil || !errors.Is(none, config.ErrConfigNotFound) || s.Play != paths.DefaultPlay() {
			t.Errorf("kept %q: %+v, %v", doc, s.Play, err)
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
