// vif-log — terminal viewer for vif JSONL logs: the diagnostic stream
// (vif-log-*.jsonl) and the replay journal (vif-jrn-*.jsonl), separately or
// merged into one chronological view.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/tool/vif-log/internal/app"
	"github.com/lixenwraith/vif/tool/vif-log/internal/filter"
)

const tickInterval = 50 * time.Millisecond // 20 fps clock

// filterSpec collects repeatable -f kind:arg flags.
type filterSpec []string

func (f *filterSpec) String() string { return strings.Join(*f, " ") }
func (f *filterSpec) Set(v string) error {
	*f = append(*f, v)
	return nil
}

func main() {
	var specs filterSpec
	flag.Var(&specs, "f", "filter, repeatable: kind:arg (sub msg tick run level dom find fields)")

	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: vif-log [-f kind:arg]... [file.jsonl... | directory]")
		fmt.Fprintln(os.Stderr, "  reads vif-log-*.jsonl diagnostic logs and vif-jrn-*.jsonl replay journals")
		fmt.Fprintln(os.Stderr, "  with neither, the game's logs, not its journals ([paths] log, else the platform's):", gameLogDir())
		flag.PrintDefaults()
		fmt.Fprintln(os.Stderr, "\nfilters:")
		for _, d := range filter.Kinds() {
			fmt.Fprintf(os.Stderr, "  %-6s %s\n", d.Kind, d.Help)
		}
	}
	flag.Parse()
	start := flag.Args()
	if len(start) == 0 { // the working directory until the game has made its own
		dir := gameLogDir()
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			start = []string{dir}
		}
	}

	term := terminal.New()
	defer func() {
		if r := recover(); r != nil {
			terminal.EmergencyReset(os.Stdout)
			panic(r)
		}
	}()
	if err := term.Init(); err != nil {
		fmt.Fprintln(os.Stderr, "terminal init:", err)
		os.Exit(1)
	}

	a, err := app.New(term, start, specs)
	if err != nil {
		term.Fini()
		fmt.Fprintln(os.Stderr, "init:", err)
		os.Exit(1)
	}
	defer a.Close()

	// Synthetic tick: the input reader never emits {EventKey, KeyNone}, so it is
	// a collision-free wake-up for index progress and incremental filtering.
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(tickInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				term.PostEvent(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyNone})
			}
		}
	}()

	for !a.Quit() {
		a.Render()
		a.Handle(term.PollEvent())
	}
	close(done)
	term.Fini()
}

// gameLogDir is the directory the game writes its logs in, as it resolves it
func gameLogDir() string {
	s, _, _ := paths.LoadSettings("", nil) // a file it refuses reads as none
	return s.LogDir()
}
