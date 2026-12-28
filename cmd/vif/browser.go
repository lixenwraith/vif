//go:build js && wasm

package main

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall/js"
	"time"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/terminal/atlas"
	"github.com/lixenwraith/terminal/glyph"
	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/app"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// What crosses the page's bridge that is vif's own, as web/vif.js names it: the menu's
// snapshot and ops, the mixer's PCM, the player leaving and returning, a scenario
// link's files and the sounds rendered, the places and the settings' lock asked and
// answered, and the documents kept: the settings, each population under docBot,
// docBots naming them. A page with kindIdentity, a feature alone, answers a reset's ask.
const (
	kindMenu     = "menu"
	kindAudio    = "audio"
	kindAway     = "away"
	kindFetch    = "fetch"
	kindSounds   = "sounds"
	kindPlace    = "place"
	kindSettings = "settings"
	kindIdentity = "identity"
	docSettings  = "settings"
	docBots      = "bots"
	docBot       = "bot/"
)

// pageQueue bounds what the page's own messages queue for the run: a post never
// waits, since the poster is the Worker's event loop, which a blocked callback holds
const pageQueue = 256

func init() {
	host := &browserHost{}
	var pres app.Presentation = host
	if terminal.PageHas(kindMenu) {
		pres = &menuHost{browserHost: host, ops: make(chan mode.MenuOp, pageQueue)}
	}
	platformHost = app.Host{Presentation: pres, Audio: speaker(), Pressed: true, StartScreen: true}
	asks := &pageAsks{open: host.open}
	pageSettings, pageNotice = keptSettings(terminal.PageKept(docSettings), asks)
	places := tabPlaces{asks}
	pagePlaces = places
	if terminal.PageHas(kindIdentity) { // an older page answers no such ask, and is not waited on
		pageJoinsNew = places.joinsNew
	}
	pagePopulations = &keptPopulations{kept: map[string][]byte{}}
	if terminal.PageHas(kindFetch) {
		pageProgress = pageFetch{}
	}
	if terminal.PageHas(kindSounds) {
		platformHost.Rendered = func(share float64) { terminal.PagePost(kindSounds, map[string]any{"rendered": share}) }
	}
}

// pageFetch shows the page a scenario link's files as they arrive, before the run's
// first frame
type pageFetch struct{}

func (pageFetch) Fetched(scenario string, files, bytes int) {
	terminal.PagePost(kindFetch, map[string]any{"scenario": scenario, "files": files, "bytes": bytes})
}

// keptSettings is the settings document the page kept from an earlier visit as
// the store a run reads it from (paths.LoadSettings) and writes it back to, and
// what the start says of one it could not read
func keptSettings(doc []byte, asks *pageAsks) (*pageStore, string) {
	read, err := readable(doc)
	store := &pageStore{asks: asks}
	store.Memory.Store(read)
	if err != nil {
		return store, "Settings this browser kept not read: " + err.Error() + "; the first change replaces them"
	}
	return store, ""
}

// readable is a document the page kept as a run reads it: one this build cannot
// parse is none, which the next write replaces, and the reason
func readable(doc []byte) ([]byte, error) {
	if _, err := toml.ParseDocument(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// pageStore is the settings document as the page keeps it, in the browser's
// storage for this site, which each of its tabs writes; until the first change,
// none, as a vif.toml not there yet
type pageStore struct {
	config.Memory
	asks  *pageAsks
	locks int // the locks asked, each named by its count
}

func (p *pageStore) Store(doc []byte) error {
	terminal.PageKeep(docSettings, doc)
	return p.Memory.Store(doc)
}

// Lock holds the page's lock on the settings across an update's read and write, the
// document read as the page keeps it once held (readable): what another tab kept
// since is written on, not over. Not held in time, the write waits; a page that
// shares no lock reads as this run left it.
func (p *pageStore) Lock() (func(), error) {
	if p.asks == nil || !terminal.PageHas(kindSettings) {
		return func() {}, nil
	}
	p.locks++
	name := strconv.Itoa(p.locks)
	release := func() { p.asks.ask(kindSettings, "release", name, nil) }
	a, ok := p.asks.ask(kindSettings, "lock", name, nil)
	if !ok {
		release()
		return nil, config.ErrStoreBusy
	}
	doc, _ := readable(a.doc)
	p.Memory.Store(doc)
	return release, nil
}

// pageAsks is what a run asks the page and waits on, from no callback of the page's:
// an ask a message of its kind, which the page answers in turn with one of that kind
// carrying the ask's id (web/vif.js onPlace, onSettings)
type pageAsks struct {
	open func() (*terminal.Page, error)

	mu      sync.Mutex
	opened  bool
	asked   int
	waiting map[int]chan pageAnswer
}

// pageAnswer is the page's answer to one ask: a place held and its document, the
// places kept, the longest unwritten first, whether its join's identity was reset,
// or the settings as the page keeps them once their lock is held.
type pageAnswer struct {
	held  bool
	fresh bool
	doc   []byte
	names []string
}

// askWait bounds an ask the page answers in a task or two, as its lock is granted.
const askWait = 5 * time.Second

// ask posts op on name and waits for the page's answer; false with no page to ask,
// none in time, or a release, which is answered by nothing.
func (t *pageAsks) ask(kind, op, name string, doc []byte) (pageAnswer, bool) {
	if !terminal.PageHas(kind) {
		return pageAnswer{}, false
	}
	t.mu.Lock()
	if !t.opened {
		page, err := t.open()
		if err != nil {
			t.mu.Unlock()
			return pageAnswer{}, false
		}
		t.opened, t.waiting = true, map[int]chan pageAnswer{}
		page.Handle(kindPlace, t.answered)
		page.Handle(kindSettings, t.answered)
	}
	t.asked++
	id, answer := t.asked, make(chan pageAnswer, 1)
	if op != "release" {
		t.waiting[id] = answer
	}
	t.mu.Unlock()
	terminal.PagePost(kind, map[string]any{"op": op, "id": id, "name": name, "text": string(doc)})
	if op == "release" {
		return pageAnswer{}, false
	}
	select {
	case a := <-answer:
		return a, true
	case <-time.After(askWait):
		t.mu.Lock()
		delete(t.waiting, id)
		t.mu.Unlock()
		return pageAnswer{}, false
	}
}

// answered takes the page's answer on the worker's event loop, which it never holds.
func (t *pageAsks) answered(msg js.Value) {
	a := pageAnswer{held: msg.Get("held").Truthy(), fresh: msg.Get("fresh").Truthy()}
	if text := msg.Get("text"); text.Type() == js.TypeString {
		a.doc = []byte(text.String())
	}
	if names := msg.Get("names"); names.Type() == js.TypeObject {
		for i := range names.Length() {
			a.names = append(a.names, names.Index(i).String())
		}
	}
	t.mu.Lock()
	answer := t.waiting[msg.Get("id").Int()]
	delete(t.waiting, msg.Get("id").Int())
	t.mu.Unlock()
	if answer != nil {
		answer <- a
	}
}

// tabPlaces is the places as the page keeps them, an entry a place under a lock of its
// own name that the tab holds while it plays under it or a dial proves it. A run asks
// one at a time, as its PlaceKeeper does. Without a page none is kept.
type tabPlaces struct{ *pageAsks }

func (t tabPlaces) Names() ([]string, error) {
	a, _ := t.ask(kindPlace, "names", "", nil)
	return a.names, nil
}

func (t tabPlaces) Hold(name string) ([]byte, bool, error) {
	a, _ := t.ask(kindPlace, "hold", name, nil)
	return a.doc, a.held, nil
}

func (t tabPlaces) Store(name string, doc []byte) error {
	if a, ok := t.ask(kindPlace, "store", name, doc); !ok || !a.held {
		return fmt.Errorf("place %s is not kept", name)
	}
	return nil
}

func (t tabPlaces) Remove(name string) error {
	if a, ok := t.ask(kindPlace, "remove", name, nil); !ok || !a.held {
		return fmt.Errorf("place %s is not held", name)
	}
	return nil
}

func (t tabPlaces) Release(name string) { t.ask(kindPlace, "release", name, nil) }

// joinsNew reports whether the page's player reset the identity its join takes, at
// the page's start screen (web/vif.js askIdentity): the page says so once, to the
// run that reads its join.
func (t tabPlaces) joinsNew() bool {
	a, _ := t.ask(kindPlace, "choice", "", nil)
	return a.fresh
}

// keptPopulations is what the page keeps of what bots learned, a document a
// population, in the browser's storage for this site, as it keeps the settings.
// The page names those it held as the run started; kept is what the run stored
// or removed since, a removed one empty.
type keptPopulations struct {
	mu   sync.Mutex
	kept map[string][]byte
}

func (p *keptPopulations) Names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var names []string
	for _, name := range strings.Fields(string(terminal.PageKept(docBots))) {
		if _, since := p.kept[name]; !since {
			names = append(names, name)
		}
	}
	for name, doc := range p.kept {
		if len(doc) > 0 {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (p *keptPopulations) Open(name string) bot.Store { return keptPopulation{p, name} }
func (p *keptPopulations) Remove(name string) error   { return keptPopulation{p, name}.Store(nil) }

// keptPopulation is one population of the page's
type keptPopulation struct {
	of   *keptPopulations
	name string
}

func (k keptPopulation) Load() ([]byte, error) {
	k.of.mu.Lock()
	defer k.of.mu.Unlock()
	if doc, since := k.of.kept[k.name]; since {
		return doc, nil
	}
	return terminal.PageKept(docBot + k.name), nil
}

func (k keptPopulation) Store(doc []byte) error {
	k.of.mu.Lock()
	defer k.of.mu.Unlock()
	k.of.kept[k.name] = doc
	terminal.PageKeep(docBot+k.name, doc)
	return nil
}

// speaker is the page's speakers, the writer the mixer streams to: each buffer goes
// to the page but a silent one, so a muted game posts nothing. Nil on a page that
// plays no sound.
func speaker() io.WriteCloser {
	if !terminal.PageHas(kindAudio) {
		return nil
	}
	return pageSpeaker{}
}

type pageSpeaker struct{}

func (pageSpeaker) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != 0 {
			terminal.PagePost(kindAudio, map[string]any{"data": terminal.PageBytes(p)})
			break
		}
	}
	return len(p), nil
}

func (pageSpeaker) Close() error { return nil }

// browserHost is the page as the run's Presentation. A scenario change rebuilds the
// run, not the page: it opens on the first Init, or the first ask of the places a
// launch's dial makes before it, and lives as long as the Worker.
type browserHost struct {
	mu   sync.Mutex
	page *terminal.Page
	away chan bool // the player left for the page's start screen, or came back
}

func (h *browserHost) Name() string           { return "browser" }
func (h *browserHost) Dependencies() []string { return nil }
func (h *browserHost) Start() error           { return nil }
func (h *browserHost) Stop() error            { return nil }

func (h *browserHost) Init() error {
	_, err := h.open()
	return err
}

func (h *browserHost) open() (*terminal.Page, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.page != nil {
		return h.page, nil
	}
	page, err := terminal.OpenPage(terminal.PageConfig{BarRows: parameter.StatusRows, Cell: settings.Presentation.Cell,
		CellLeast: parameter.CellLeast, CellMost: parameter.CellMost, CellStep: parameter.CellStep, Font: atlas.HackWeb(),
		Face: glyph.NewTextures(atlas.Hack())})
	if err != nil {
		return nil, err
	}
	h.page, h.away = page, make(chan bool, pageQueue)
	page.Handle(kindAway, func(msg js.Value) {
		select {
		case h.away <- msg.Get("away").Truthy():
		default:
		}
	})
	return page, nil
}

func (h *browserHost) Surface() render.Surface             { return h.page }
func (h *browserHost) Size() (int, int)                    { return h.page.Size() }
func (h *browserHost) Blocked() time.Duration              { return h.page.Blocked() }
func (h *browserHost) Events() <-chan terminal.Event       { return h.page.Events() }
func (h *browserHost) SetPointerMode(enabled, motion bool) { h.page.SetPointerMode(enabled, motion) }
func (h *browserHost) Covered() int                        { return h.page.Covered() }
func (h *browserHost) Cell() float64                       { return h.page.Cell() }

// CellAspect is the page's: it draws every cell one wide to two tall, at any zoom
func (h *browserHost) CellAspect() vmath.Aspect { return vmath.RefAspect }

// Away reports the player leaving for the page's start screen and returning, as
// Android reports its app sent to the background: a solo run waits meanwhile
func (h *browserHost) Away() <-chan bool { return h.away }

func (h *browserHost) SetKeyReport(report terminal.KeyReport, allow terminal.KeySource) error {
	return h.page.SetKeyReport(report, allow)
}

// menuHost is the page as a host that draws the configuration menu itself, which a
// page whose script handles the menu does: snapshots go to the page and its ops come
// back on a channel the loop selects on. The ops channel outlives a run, as the host does.
type menuHost struct {
	*browserHost
	ops chan mode.MenuOp
}

func (h *menuHost) Init() error {
	if err := h.browserHost.Init(); err != nil {
		return err
	}
	h.page.Handle(kindMenu, func(msg js.Value) {
		select {
		case h.ops <- mode.MenuOp{Op: msg.Get("op").String(), ID: msg.Get("id").String(), Arg: msg.Get("arg").String()}:
		default:
		}
	})
	return nil
}

// Menu hands the page the menu to draw, JSON in a string, empty once it closed
func (h *menuHost) Menu(snapshot []byte) {
	terminal.PagePost(kindMenu, map[string]any{"json": string(snapshot)})
}

func (h *menuHost) MenuOps() <-chan mode.MenuOp { return h.ops }
