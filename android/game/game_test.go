package game

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/vlog"
)

// TestARunsFirstAskHandsTheDrawerItsTexture: the app builds its drawer from Atlas
// before a run opens, so the run's first AtlasChanged hands over the texture its
// frames are encoded for, a smaller strike's too, and then nothing until a zoom
// crosses to another.
func TestARunsFirstAskHandsTheDrawerItsTexture(t *testing.T) {
	v := newView(false, 1, 0) // 12 px cells, which the smallest strike draws
	got := v.AtlasChanged()
	if !bytes.Equal(got, v.Atlas()) || bytes.Equal(got, Atlas()) || v.AtlasChanged() != nil {
		t.Fatalf("the first ask handed %d bytes, the run's texture being %d and the app's %d", len(got), len(v.Atlas()), len(Atlas()))
	}
}

// TestAFacedProbesFramesBringTheirSlots: behind the cells of a faced probe's first frame, and of
// the next, come the word no cell's index is and the slots the frame made, which with the texture
// from before it are glyph.Raster's pixels; the texture asked for after has them, and its frame
// nothing behind it, as the shipped font's has.
func TestAFacedProbesFramesBringTheirSlots(t *testing.T) {
	word := func(b []byte, i int) int { return int(int32(binary.LittleEndian.Uint32(b[4*i:]))) }
	for _, height := range []int32{12, 16, 24} {
		p := NewProbe(16, height, true)
		texture := p.Atlas()
		w, h, slots := word(texture, 0), word(texture, 1), word(texture, 2)
		mask, pix := bytes.Clone(texture[12:]), make([]byte, 4*16*w*h)
		for i, made := range []int{4, 1} {
			frame := p.Frame()
			cells, behind := frame[12:][:16*word(frame, 2)], frame[12+16*word(frame, 2):]
			var head []byte // the marker, how many slots there are now, and the run of those made
			for _, n := range []int{-1, slots + made, slots, made} {
				head = binary.LittleEndian.AppendUint32(head, uint32(n))
			}
			if !bytes.HasPrefix(behind, head) || len(behind) != len(head)+made*w*h {
				t.Fatalf("%d px, frame %d: %d bytes behind its cells, % x..., want % x and %d slots", height, i, len(behind), behind[:min(16, len(behind))], head, made)
			}
			mask, slots = append(mask, behind[len(head):]...), slots+made
			for ; len(cells) > 0; cells = cells[16:] {
				fg, bg := word(cells, 2), word(cells, 3)
				paint := func(slot, color int) {
					for px := range w * h {
						shade := 64 // all of the pixel
						if slot >= 0 {
							shade = (int(mask[slot*w*h+px])*64 + 127) / 255
						}
						to := pix[4*(px/w*16*w+word(cells, 0)*w+px%w):][:4]
						for c := range 3 {
							to[c] = byte((color>>(16-8*c)&0xff*shade + int(to[c])*(64-shade) + 32) / 64)
						}
						to[3] = 0xff
					}
				}
				paint(-1, bg)
				paint(word(cells, 1), fg)
				if fg>>24&0x08 != 0 { // underlined, in slot 0
					paint(0, fg)
				}
				if bg>>24&0x04 != 0 { // struck through
					paint(4, fg)
				}
			}
			if !bytes.Equal(pix, p.Pixels()) {
				t.Errorf("%d px: frame %d painted from the slots handed over is not the raster's pixels", height, i)
			}
		}
		if after, frame := p.Atlas(), p.Frame(); !bytes.Equal(after[12:], mask) || len(frame) != 12+16*16 {
			t.Errorf("%d px: the texture asked for after has %d bytes of slots, want %d, and its frame is %d long", height, len(after)-12, len(mask), len(frame))
		}
		if frame := NewProbe(16, height, false).Frame(); len(frame) != 12+16*word(frame, 2) {
			t.Errorf("%d px: the shipped font's frame has %d bytes behind its cells", height, len(frame)-12-16*word(frame, 2))
		}
	}
}

// menuListener keeps what the run handed the app to draw
type menuListener struct{ menus []string }

func (l *menuListener) Exited(string)    {}
func (l *menuListener) Menu(json string) { l.menus = append(l.menus, json) }
func (l *menuListener) Subnets() string  { return "" }
func (l *menuListener) Listening(bool)   {}

// TestTheMenuCrossesTheBindingAsJSONAndOps: a snapshot reaches the app's listener as
// its JSON, a closed menu as the empty string; an op the app sends reaches the run's
// channel with its fields, and with the queue full it is dropped rather than waited on.
func TestTheMenuCrossesTheBindingAsJSONAndOps(t *testing.T) {
	v := newView(false, 1, 0)
	l := &menuListener{}
	v.listener = l
	v.Menu([]byte(`{"title":"Menu"}`))
	v.Menu(nil)
	if want := []string{`{"title":"Menu"}`, ""}; !slices.Equal(l.menus, want) {
		t.Fatalf("the app was handed %q, want %q", l.menus, want)
	}
	mu.Lock()
	run = v
	mu.Unlock()
	defer func() {
		mu.Lock()
		run = nil
		mu.Unlock()
	}()
	Menu("set", "settings/#Controls/auto", "main")
	select {
	case op := <-v.MenuOps():
		if op != (mode.MenuOp{Op: "set", ID: "settings/#Controls/auto", Arg: "main"}) {
			t.Fatalf("the op crossed as %+v", op)
		}
	default:
		t.Fatal("the op did not reach the run")
	}
	for range eventQueue + 1 {
		Menu("close", "", "")
	}
	if len(v.menuOps) != eventQueue {
		t.Fatalf("%d ops queued past the queue's %d", len(v.menuOps), eventQueue)
	}
}

// TestTheHostsAreWrittenToTheRunsMenuContract: MenuDialog.java and the page's
// vif.js name the node kinds, the ops and the field inputs the run's snapshot
// and hooks use, each list in the run's order, so no host drifts from the run.
func TestTheHostsAreWrittenToTheRunsMenuContract(t *testing.T) {
	for _, host := range []struct {
		path, declaration string
	}{
		{"../app/src/main/java/com/lixen/vif/MenuDialog.java", `static final String\[\] %s = \{([^}]*)\};`},
		{"../../web/vif.js", `const MENU_%s = \[([^\]]*)\];`},
	} {
		src, err := os.ReadFile(host.path)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name string
			want []string
		}{{"KINDS", mode.MenuKinds[:]}, {"OPS", mode.MenuOps}, {"INPUTS", mode.MenuInputs}} {
			m := regexp.MustCompile(fmt.Sprintf(host.declaration, c.name)).FindSubmatch(src)
			if m == nil {
				t.Fatalf("%s declares no %s", host.path, c.name)
			}
			var got []string
			for _, q := range regexp.MustCompile(`["']([^"']*)["']`).FindAllSubmatch(m[1], -1) {
				got = append(got, string(q[1]))
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("%s is %q in %s, %q in the run", c.name, got, host.path, c.want)
			}
		}
	}
}

// exitListener hands the test the run's end
type exitListener struct {
	menuListener
	exited chan string
}

func (l *exitListener) Exited(err string) { l.exited <- err }

// TestARunLogsAsATerminalRunDoes: a run's end closes the log it opened, and a panic in
// one of its goroutines is in that log before the process ends.
func TestARunLogsAsATerminalRunDoes(t *testing.T) {
	files, child := os.Getenv("VIF_TEST_FILES"), os.Getenv("VIF_TEST_FILES") != ""
	if !child {
		files = t.TempDir()
	}
	wad, _ := filepath.Abs("../../wad")
	l := &exitListener{exited: make(chan string, 1)}
	if err := Start(files, wad, 80, 60, 1, true, false, nil, l); err != nil {
		t.Fatal(err)
	}
	path, err := vlog.Start()
	if err != nil {
		t.Fatal(err)
	}
	if child {
		core.Go(func() { panic("a run's panic") })
		select {}
	}
	Quit()
	<-l.exited
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "VIF_TEST_FILES="+dir)
	_ = cmd.Run()
	crashed, _ := filepath.Glob(filepath.Join(dir, "state", "vif", "log", "*"))
	var got []byte
	if len(crashed) == 1 {
		got, _ = os.ReadFile(crashed[0])
	}
	if vlog.Enabled() || !strings.Contains(string(got), `"panic":"a run's panic"`) {
		t.Fatalf("the log of %s open after its run: %t; the panic's run logged %q", path, vlog.Enabled(), got)
	}
}
