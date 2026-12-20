//go:build !vif_headless

package app

import (
	"io"
	"net/netip"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/service"
	"github.com/lixenwraith/vmath"
)

// Presentation is a host's screen and the player's device: a service the hub runs,
// the surface frames are flushed to, its size, how long it has held a frame, and the
// events it reports in the terminal's vocabulary. The terminal is one; a window, a
// page or an Android view is another, posting the keys and pointer cells it maps.
type Presentation interface {
	service.Service
	Surface() render.Surface
	Size() (width, height int)
	Blocked() time.Duration
	CellAspect() vmath.Aspect // width over height of the cells it draws
	Events() <-chan terminal.Event
	SetPointerMode(enabled, motion bool)
}

// awayPresentation is one its player can leave without quitting, an app sent to the
// background: it reports leaving and returning, and a solo run pauses meanwhile
type awayPresentation interface{ Away() <-chan bool }

// menuPresentation is one that draws the configuration menu with its own widgets:
// Menu takes the menu's snapshot each time it changes, nil once it closed, and
// MenuOps is what its player asks of the menu
type menuPresentation interface {
	Menu(snapshot []byte)
	MenuOps() <-chan mode.MenuOp
}

// coveredPresentation is one a keyboard can cover: while it does, the host shows
// the left half of the status bar's bottom row again above the keyboard, the bar
// keeps its input to that half, and the console stays above both. Covered is the
// grid's rows at the foot they hide, 0 with the keyboard down.
type coveredPresentation interface{ Covered() int }

// pacedPresentation is one that cannot show frames as fast as the run draws them:
// FrameFloor is the shortest frame interval it keeps up with, zero for any
type pacedPresentation interface{ FrameFloor() time.Duration }

// waitingPresentation is one that holds a frame it cannot show yet, a newer one
// replacing it: Waits says a frame flushed now would be held
type waitingPresentation interface{ Waits() bool }

// zoomPresentation is one the player zooms: Cell is a cell's height in dp as they
// left it, 0 for the screen's own, which the run writes back to vif.toml
type zoomPresentation interface{ Cell() float64 }

// keyReportPresentation is one that can report key releases when asked, answering
// each ask with an EventKeyReport on Events; any other reports presses alone
type keyReportPresentation interface {
	SetKeyReport(report terminal.KeyReport, allow terminal.KeySource) error
}

// Host is what a platform supplies to a run, handed to Run, RunScript, RunBot or
// PlayJournal beside its Config. A nil field is the build's own: the terminal, and
// speakers reached by a backend's name.
type Host struct {
	Presentation Presentation
	Audio        io.WriteCloser // takes the mixer's 44.1 kHz 16-bit stereo PCM
	// Pressed says the host took the press its first game would wait for, as the
	// page's start screen does before the program runs
	Pressed bool
	// StartScreen says the host shows a start screen of its own, Android's or the
	// page's, so the launch draws none
	StartScreen bool
	// Rendered hears how far the launch's sounds have rendered, from 0 to 1, every
	// StartStepInterval until they all have, for a host that shows the launch's
	// steps itself until the first frame, as the page does
	Rendered func(share float64)
	// Subnets lists the local networks the device is on where the system keeps them
	// from the process, and Listening hears the run start and stop listening for
	// games on them, for a lock the system wants held meanwhile; Android sets both
	Subnets   func() []netip.Prefix
	Listening func(bool)
}

const defaultMouseMode = terminal.MouseModeClick | terminal.MouseModeDrag

// terminalHost is the terminal as a Presentation, around the service that opens it;
// floor is the frame interval the terminal behind it keeps up with
type terminalHost struct {
	*service.TerminalService
	floor time.Duration
}

func (t terminalHost) FrameFloor() time.Duration { return t.floor }

func (t terminalHost) Surface() render.Surface  { return t.Terminal() }
func (t terminalHost) Size() (int, int)         { return t.Terminal().Size() }
func (t terminalHost) Blocked() time.Duration   { return t.Terminal().Blocked() }
func (t terminalHost) CellAspect() vmath.Aspect { return vmath.RefAspect }

// Waits reads the terminal's Stats, which its interface leaves to an assertion
func (t terminalHost) Waits() bool {
	s, ok := t.Terminal().(interface{ Stats() terminal.Stats })
	return ok && s.Stats().Waits
}

// Fini restores the tty, which the crash handler calls before it prints
func (t terminalHost) Fini() { t.Terminal().Fini() }

func (t terminalHost) SetKeyReport(report terminal.KeyReport, allow terminal.KeySource) error {
	return t.Terminal().SetKeyReport(report, allow)
}

func (t terminalHost) SetPointerMode(enabled, motion bool) {
	if !enabled {
		t.Terminal().SetMouseMode(0)
		return
	}
	mode := defaultMouseMode
	if motion {
		mode |= terminal.MouseModeMotion
	}
	t.Terminal().SetMouseMode(mode)
}
