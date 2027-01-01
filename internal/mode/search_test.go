package mode

import (
	"testing"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
)

// Search takes any rune, so Backspace removes one rune, not one byte.
func TestSearchBackspaceDeletesARune(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	machine := input.NewMachine()
	r := NewRouter(ctx, machine, &menuSession{})
	for _, ch := range "/aé" {
		press(machine, r, terminal.KeyRune, ch)
	}
	press(machine, r, terminal.KeyBackspace, 0)
	if got := ctx.GetLine().Text; got != "a" {
		t.Fatalf("search text %q after Backspace, want %q", got, "a")
	}
}

// TestTheLineEditsAtItsCursor: the line typed on the status bar, search's as the
// command's, edits at its cursor: Left, Right, Home and End move it, a rune types
// there, Backspace and Delete take the rune before it and under it, and no key of
// the line erases the glyph under the map's cursor.
func TestTheLineEditsAtItsCursor(t *testing.T) {
	for _, open := range "/:" {
		w := engine.NewWorld()
		ctx := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
		glyph := w.CreateEntity(core.DomainPlayer)
		w.Positions.SetPosition(glyph, component.PositionComponent{X: 3, Y: 0})
		w.Components.Glyph.SetComponent(glyph, component.GlyphComponent{Rune: 'g'})
		w.Resources.Player.Entity = w.CreateEntity(core.DomainPlayer)
		w.Positions.SetPosition(w.Resources.Player.Entity, component.PositionComponent{X: 3, Y: 0})
		machine := input.NewMachine()
		r := NewRouter(ctx, machine, &menuSession{})
		for _, ch := range string(open) + "abcé" {
			press(machine, r, terminal.KeyRune, ch)
		}
		for _, s := range []struct {
			key  terminal.Key
			ch   rune
			want string // the line, | at its cursor
		}{
			{terminal.KeyLeft, 0, "abc|é"}, {terminal.KeyLeft, 0, "ab|cé"}, {terminal.KeyDelete, 0, "ab|é"},
			{terminal.KeyHome, 0, "|abé"}, {terminal.KeyRight, 0, "a|bé"}, {terminal.KeyRune, 'x', "ax|bé"},
			{terminal.KeyBackspace, 0, "a|bé"}, {terminal.KeyEnd, 0, "abé|"}, {terminal.KeyDelete, 0, "abé|"},
		} {
			press(machine, r, s.key, s.ch)
			l := ctx.GetLine()
			text := []rune(l.Text)
			if got := string(text[:l.Cursor]) + "|" + string(text[l.Cursor:]); got != s.want {
				t.Fatalf("%c line after %s: %q, want %q", open, terminal.KeyName(s.key), got, s.want)
			}
		}
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if _, ok := ev.Payload.(*event.DeleteRequestPayload); ok {
				t.Fatalf("%c line: a key of the line erased the map's glyph", open)
			}
		}
	}
}

// TestStarAndHashFindTheWordAtTheCursorWhole: * and # search for the word under the
// cursor, passing over a match inside a longer word, and # from the word's start, so
// it leaves the word it is in; n keeps the way the search went and N turns it, and
// a count goes that many matches on, round the map as often as it takes.
func TestStarAndHashFindTheWordAtTheCursorWhole(t *testing.T) {
	ctx, keys := lineWorld(t, "ab xab ab abc ab", 0)
	for _, c := range []struct {
		keys string
		x    int
	}{{"*", 7}, {"n", 14}, {"n", 0}, {"#", 14}, {"n", 7}, {"N", 14}, {"l#", 7}, {"2n", 14}, {"2*", 7}, {"9998n", 0}} {
		keys(c.keys)
		if pos, _ := ctx.World.LocalCursor(); pos.X != c.x {
			t.Fatalf("%q left the cursor at %d, want %d", c.keys, pos.X, c.x)
		}
	}
}
