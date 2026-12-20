//go:build !vif_headless

package app

import (
	"strings"
	"testing"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/resource"
)

// TestTheBootPageStandsWhereTheStartScreenWill: the boot page, drawn as the launch
// opens before its run is built, has the mark in the cells the run's start screen
// draws it in and no button, and each file a scenario link fetches redraws it with
// the files so far on the row under where the button will stand.
func TestTheBootPageStandsWhereTheStartScreenWill(t *testing.T) {
	// Not parallel: an interactive run is built on a presentation of its own.
	const w, h = 120, 40
	screen := &framePresentation{w: w, h: h}
	b := openBoot(screen, Config{})
	if b == nil || len(screen.frames) != 1 {
		t.Fatalf("the boot page opened %v, drawing %d frames", b != nil, len(screen.frames))
	}
	b.Fetched("dune", 3, 2048)
	line := fetchedLine("dune", 3, 2048)
	if len(screen.frames) != 2 || line != "Fetching dune… 3 files, 2.0 kB" {
		t.Fatalf("a file fetched drew %d frames, reading %q", len(screen.frames)-1, line)
	}
	boot := screen.frames[1]

	a, err := newApp(runConfig{Config: Config{Mode: ModePlay, Resources: resource.Options{Embedded: true}, Seed: 0x574A},
		host: Host{Presentation: screen}, wiring: wiring{startScreen: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.holdFirstGame(nil)
	a.frame(false)
	run := screen.frames[len(screen.frames)-1]
	lay := a.startLayout()
	row := func(frame []terminal.Cell, y int) string {
		var text strings.Builder
		for _, c := range frame[y*w : (y+1)*w] {
			text.WriteRune(max(c.Rune, ' '))
		}
		return text.String()
	}
	if lay.Mark.Empty() || !strings.Contains(row(boot, lay.Button.Y1+1), line) {
		t.Fatalf("the boot page's row under the button reads %q", row(boot, lay.Button.Y1+1))
	}
	marked := 0
	for y := lay.Mark.Y0; y < lay.Mark.Y1; y++ {
		for x := lay.Mark.X0; x < lay.Mark.X1; x++ {
			if boot[y*w+x] != run[y*w+x] {
				t.Fatalf("the boot page's mark differs at %d,%d: %+v, the start screen's %+v", x, y, boot[y*w+x], run[y*w+x])
			}
			if run[y*w+x].Rune > ' ' {
				marked++
			}
		}
	}
	if marked == 0 {
		t.Fatal("the start screen drew no mark")
	}
	for y := lay.Button.Y0; y < lay.Button.Y1; y++ {
		if text := row(boot, y); strings.TrimSpace(text) != "" {
			t.Fatalf("the boot page drew %q where the button will stand", text)
		}
	}
}
