package input

import (
	"sync/atomic"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/core"
)

// KeyCapture is the set of keys, printable ASCII and Enter, a scenario takes from
// play-mode parsing, the modes it takes them in, whether a sequence already pending
// keeps a key, and whether it asks a console keyboard for their releases. Written
// under the world lock, read by the parser outside it.
type KeyCapture struct {
	bits     [2]atomic.Uint64
	modes    atomic.Uint32
	idle     atomic.Bool
	releases atomic.Bool
}

// Capturable reports whether a scenario can take r: printable ASCII, which every
// terminal sends as itself, or Enter as a carriage return
func Capturable(r rune) bool { return r == '\r' || r >= ' ' && r <= '~' }

// capturable is the rune a key names to a capture: its own, or Enter's carriage
// return; false for any other key
func capturable(ev terminal.Event) (rune, bool) {
	switch ev.Key {
	case terminal.KeyRune:
		return ev.Rune, true
	case terminal.KeyEnter:
		return '\r', true
	}
	return 0, false
}

// Set replaces the captured keys; an empty string releases them all. modes are
// the play modes the capture holds in, every one when zero, and idle leaves a key
// to an operator, prefix or label pending, dropping a lone count. It reports the
// runes it refused, which no scenario can take.
func (c *KeyCapture) Set(keys string, modes core.ModeMask, idle, releases bool) (refused string) {
	var bits [2]uint64
	for _, r := range keys {
		if !Capturable(r) {
			refused += string(r)
			continue
		}
		bits[r>>6] |= 1 << (r & 63)
	}
	if modes == 0 {
		modes = core.ModeMaskPlay
	}
	c.bits[0].Store(bits[0])
	c.bits[1].Store(bits[1])
	c.modes.Store(uint32(modes))
	c.idle.Store(idle)
	c.releases.Store(releases && bits != [2]uint64{})
	return refused
}

// Has reports whether r is captured
func (c *KeyCapture) Has(r rune) bool {
	return c != nil && r >= 0 && r < 128 && c.bits[r>>6].Load()&(1<<(r&63)) != 0
}

// Takes reports whether a press of r in mode is the scenario's: captured, in a mode
// the capture holds in, and not left to a sequence pending
func (c *KeyCapture) Takes(r rune, mode InputMode, pending bool) bool {
	return c.Has(r) && core.ModeMask(c.modes.Load()).Has(core.GameMode(mode)) && !(pending && c.idle.Load())
}

// Any reports whether any key is captured
func (c *KeyCapture) Any() bool {
	return c != nil && c.bits[0].Load()|c.bits[1].Load() != 0
}

// Releases reports whether the capture asks a console keyboard for releases
func (c *KeyCapture) Releases() bool { return c != nil && c.releases.Load() }

// Machine is the input state machine
// Parses terminal.Event into semantic Intent
type Machine struct {
	mode     InputMode
	state    InputState
	keyTable *KeyTable
	capture  *KeyCapture

	// Normal mode state
	count1      int
	count2      int
	operator    OperatorOp
	opKey       rune       // the operator's key, which doubled acts on whole lines
	opMode      ModeTarget // the mode the operator enters once it acts: c's Insert
	charMotion  MotionOp
	charSpecial SpecialOp // r's replace, which a char completes in place of a motion
	prefix      rune

	// lastChange is the last change completed, which '.' completes again, and
	// lastText what Insert typed after it, which '.' types after it
	lastChange Intent
	lastText   string

	// entering is the last key's intent when it asks for Insert, typed what Insert
	// typed since it was entered, and pending what a repeat owes after its change
	entering Intent
	typed    []rune
	pending  []Intent

	// Marker state - direction pending color selection
	markerDirection MotionOp

	// Command buffer for visual feedback, and the last sequence it completed
	cmdBuffer []rune
	last      string
}

// NewMachine creates a new input machine
func NewMachine() *Machine {
	return &Machine{
		mode:      ModeNormal,
		state:     StateIdle,
		keyTable:  DefaultKeyTable(),
		cmdBuffer: make([]rune, 0, 16),
	}
}

// insertTextMax is the longest Insert text '.' repeats: a longer one is play, not
// an edit, and is no part of its change
const insertTextMax = 64

// SetMode updates the parser's mode context
// Called by mode.Router when game mode changes
func (m *Machine) SetMode(mode InputMode) {
	if mode == ModeInsert && m.mode != ModeInsert {
		m.typed = m.typed[:0]
	}
	if m.mode == ModeInsert && mode != ModeInsert {
		m.endInsert()
	}
	m.mode = mode
	if mode == ModeNormal {
		m.Reset()
	}
}

// endInsert makes what Insert typed part of the change that entered it, for '.':
// a change's own text, or with text typed, the i, a, A, I, o or O that entered
func (m *Machine) endInsert() {
	text := string(m.typed)
	if len(m.typed) > insertTextMax {
		text = ""
	}
	if m.entering.changes() || m.entering.Type != IntentNone && text != "" {
		m.lastChange, m.lastText = m.entering, text
	}
	m.entering = Intent{}
}

// Next returns what a repeat still owes once its change is routed: the text Insert
// typed after it, a character a call, then the return to Normal. It owes nothing,
// nil, where the change entered no Insert.
func (m *Machine) Next() *Intent {
	if len(m.pending) == 0 || m.mode != ModeInsert {
		m.pending = m.pending[:0]
		return nil
	}
	intent := m.pending[0]
	m.pending = m.pending[1:]
	switch intent.Type {
	case IntentTextChar:
		m.typed = append(m.typed, intent.Char)
	case IntentInsertDeleteForward:
		m.typed = append(m.typed, ' ')
	}
	return &intent
}

// Feedback is what the status bar's key cell shows: the keys of a sequence still
// pending, else the last one completed.
func (m *Machine) Feedback() string {
	if len(m.cmdBuffer) == 0 {
		return m.last
	}
	return string(m.cmdBuffer)
}

// Reset clears all pending state
func (m *Machine) Reset() {
	m.state = StateIdle
	m.count1 = 0
	m.count2 = 0
	m.operator = OperatorNone
	m.opKey = 0
	m.opMode = ModeTargetNone
	m.charMotion = MotionNone
	m.charSpecial = SpecialNone
	m.prefix = 0
	m.markerDirection = MotionNone
	m.cmdBuffer = m.cmdBuffer[:0]
}

// Process parses a terminal event and returns an Intent
// Returns nil if input is incomplete
func (m *Machine) Process(ev terminal.Event) *Intent {
	switch ev.Type {
	case terminal.EventResize:
		// App.Loop records and applies resizes before events reach the input router.
		return nil
	case terminal.EventKey:
		return m.processKey(ev)
	case terminal.EventMouse:
		return m.processMouse(ev)
	case terminal.EventClosed, terminal.EventError:
		return &Intent{Type: IntentQuit}
	}
	return nil
}

func (m *Machine) processKey(ev terminal.Event) *Intent {
	// A captured key's release ends the hold the router keeps for it, in any mode,
	// since the router ends holds as play stops; any other key's release is nothing
	if ev.Action == terminal.KeyRelease {
		if r, ok := capturable(ev); ok && m.capture.Has(r) {
			return &Intent{Type: IntentKeyRelease, Char: r, Count: 1, Lost: ev.Lost}
		}
		return nil
	}
	m.pending = m.pending[:0]
	entered := m.mode == ModeInsert
	intent := m.pressKey(ev)
	if ev.Action == terminal.KeyRepeat && intent != nil && intent.toggles() {
		return nil // a toggle flips once a press; motion, text and fire repeat
	}
	if intent == nil {
		return nil
	}
	if intent.changes() {
		m.lastChange = *intent
		if len(m.pending) == 0 {
			m.lastText = "" // a repeat's text is pending, and stands
		}
	}
	if !entered {
		m.entering = Intent{}
		if intent.ModeTarget == ModeTargetInsert {
			m.entering = *intent
		}
	}
	return intent
}

// toggles reports an intent that flips a state each time it acts, so a held key's
// repeats would leave it wherever the release caught it. Escape and an overlay's
// close are among them: Escape in Normal opens the menu they close.
func (i *Intent) toggles() bool {
	switch i.Type {
	case IntentToggleAudioCycle, IntentToggleWeaponAutoFire, IntentToggleSpecialAutoFire, IntentPause, IntentConfigMenu, IntentHelp,
		IntentMacroRecordToggle, IntentOverlayActivate, IntentEscape, IntentOverlayClose, IntentConsole:
		return true
	case IntentModeSwitch:
		return i.ModeTarget == ModeTargetVisual
	}
	return false
}

// changes reports an intent that edits glyphs, which '.' completes again: a delete
// or change over a range, x, X, D, C, s, S, r, ~ and a put. A yank edits none.
func (i *Intent) changes() bool {
	switch i.Type {
	case IntentOperatorMotion, IntentOperatorLine, IntentOperatorCharMotion, IntentOperatorBounds:
		return i.Operator == OperatorDelete
	case IntentSpecial:
		switch i.Special {
		case SpecialDeleteChar, SpecialDeleteToEnd, SpecialReplaceChar, SpecialDeleteCharBack,
			SpecialDeleteLine, SpecialToggleCase, SpecialPutAfter, SpecialPutBefore:
			return true
		}
	}
	return false
}

// pressKey parses a key going down, or repeating, in the machine's mode
func (m *Machine) pressKey(ev terminal.Event) *Intent {
	switch m.mode {
	case ModeNormal, ModeVisual, ModeInsert:
		// A captured key outranks any pending grammar, unless its capture is idle and a
		// sequence waits on the next key, q's label among them; it drops a lone count
		if r, ok := capturable(ev); ok && m.capture.Takes(r, m.mode, m.state != StateIdle && m.state != StateCount) {
			if ev.Action == terminal.KeyRepeat {
				return nil // its hold is down already
			}
			m.Reset()
			m.last = string(r)
			return &Intent{Type: IntentKeyPress, Char: r, Count: 1, Command: m.last}
		}
		if m.mode == ModeInsert {
			return m.processInsert(ev)
		}
		return m.processNormal(ev)
	case ModeSearch:
		return m.processSearch(ev)
	case ModeCommand:
		return m.processCommand(ev)
	case ModeOverlay:
		return m.processOverlay(ev)
	}
	return nil
}

func (m *Machine) processMouse(ev terminal.Event) *Intent {
	// A release ends a press made before the mode changed, so every mode passes it on
	if ev.MouseAction == terminal.MouseActionRelease {
		switch ev.MouseBtn {
		case terminal.MouseBtnLeft:
			return &Intent{Type: IntentMouseLeftUp}
		case terminal.MouseBtnRight:
			return &Intent{Type: IntentMouseRightUp}
		}
	}
	switch m.mode {
	case ModeNormal, ModeVisual, ModeInsert:
		switch ev.MouseBtn {
		case terminal.MouseBtnLeft:
			switch ev.MouseAction {
			case terminal.MouseActionPress:
				return &Intent{
					Type:  IntentMouseLeftDown,
					X:     ev.MouseX,
					Y:     ev.MouseY,
					Touch: ev.Touch,
				}
			case terminal.MouseActionDrag:
				return &Intent{
					Type: IntentMouseDrag,
					X:    ev.MouseX,
					Y:    ev.MouseY,
				}
			}

		case terminal.MouseBtnRight:
			if ev.MouseAction == terminal.MouseActionPress {
				return &Intent{Type: IntentMouseRightDown, X: ev.MouseX, Y: ev.MouseY}
			}
			// Right drag intentionally ignored

		case terminal.MouseBtnWheelUp, terminal.MouseBtnWheelDown:
			if ev.MouseAction == terminal.MouseActionPress {
				dir := ScrollUp
				if ev.MouseBtn == terminal.MouseBtnWheelDown {
					dir = ScrollDown
				}
				return &Intent{
					Type:      IntentMouseWheelMove,
					X:         ev.MouseX,
					Y:         ev.MouseY,
					ScrollDir: dir,
				}
			}

		case terminal.MouseBtnNone:
			if ev.MouseAction == terminal.MouseActionMove {
				return &Intent{
					Type: IntentMouseMove,
					X:    ev.MouseX,
					Y:    ev.MouseY,
				}
			}
		}
	case ModeOverlay, ModeSearch, ModeCommand:
		// The router resolves these against the overlay it draws, if one is open: the
		// command line's against the console, which stays open under it
		switch {
		case ev.MouseBtn == terminal.MouseBtnLeft && ev.MouseAction == terminal.MouseActionPress:
			return &Intent{Type: IntentOverlayPoint, X: ev.MouseX, Y: ev.MouseY}
		case ev.MouseBtn == terminal.MouseBtnLeft && ev.MouseAction == terminal.MouseActionDrag:
			return &Intent{Type: IntentOverlayDrag, X: ev.MouseX, Y: ev.MouseY}
		case ev.MouseBtn == terminal.MouseBtnWheelUp:
			return &Intent{Type: IntentOverlayWheel, X: ev.MouseX, Y: ev.MouseY, ScrollDir: ScrollUp}
		case ev.MouseBtn == terminal.MouseBtnWheelDown:
			return &Intent{Type: IntentOverlayWheel, X: ev.MouseX, Y: ev.MouseY, ScrollDir: ScrollDown}
		}
	}
	return nil
}

func (m *Machine) SetState(state InputState) {
	m.state = state
	// Clear any partial command buffer when state is set externally
	m.cmdBuffer = m.cmdBuffer[:0]
}

// SetKeyTable replaces the active key table (call before processing starts)
func (m *Machine) SetKeyTable(kt *KeyTable) {
	m.keyTable = kt
}

// SetCapture installs the key set this parser yields as IntentKeyPress and
// IntentKeyRelease
func (m *Machine) SetCapture(c *KeyCapture) {
	m.capture = c
}

// === Normal Mode Processing ===

func (m *Machine) processNormal(ev terminal.Event) *Intent {
	// Handle special keys first
	if ev.Key != terminal.KeyRune {
		// Macro stop (Ctrl+@) works in all modes
		if ev.Key == terminal.KeyCtrlSpace {
			return &Intent{Type: IntentMacroStopAll}
		}

		if entry, ok := m.keyTable.SpecialKeys[ev.Key]; ok {
			return m.handleNormalEntry(entry, 0)
		}
		return nil
	}

	// Rune handling depends on state
	switch m.state {
	case StateIdle, StateCount:
		return m.processIdleOrCount(ev.Rune)
	case StateCharWait:
		return m.completeCharMotion(ev.Rune)
	case StateOperatorWait:
		return m.processOperatorWait(ev.Rune)
	case StateOperatorCharWait:
		return m.completeOperatorCharMotion(ev.Rune)
	case StatePrefixG:
		return m.processPrefixG(ev.Rune)
	case StateOperatorPrefixG:
		return m.processOperatorPrefixG(ev.Rune)
	case StateMarkerAwaitColor:
		return m.processMarkerAwaitColor(ev.Rune)
	case StateMacroRecordAwait:
		return m.processMacroRecordAwait(ev.Rune)
	case StateMacroPlayAwait:
		return m.processMacroPlayAwait(ev.Rune)
	case StateMacroInfiniteAwait:
		return m.processMacroInfiniteAwait(ev.Rune)
	}
	return nil
}

func (m *Machine) processIdleOrCount(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	// Handle count accumulation
	if key >= '1' && key <= '9' {
		m.accumulateCount1(key)
		m.state = StateCount
		return nil
	}
	if key == '0' && m.count1 > 0 {
		m.accumulateCount1(key)
		return nil
	}

	entry, ok := m.keyTable.NormalRunes[key]
	if !ok {
		m.Reset()
		return nil
	}

	return m.handleNormalEntry(entry, key)
}

func (m *Machine) handleNormalEntry(entry KeyEntry, key rune) *Intent {
	switch entry.Behavior {
	case BehaviorMotion:
		return m.buildMotionIntent(entry)

	case BehaviorCharWait:
		m.charMotion, m.charSpecial = entry.Motion, entry.Special
		m.state = StateCharWait
		return nil

	case BehaviorOperator, BehaviorYank:
		m.operator, m.opKey, m.opMode = OperatorDelete, key, entry.ModeTarget
		if entry.Behavior == BehaviorYank {
			m.operator = OperatorYank
		}
		if m.mode == ModeVisual {
			return m.completeOperator(IntentOperatorBounds, MotionNone, 0) // the bounds are its range
		}
		m.state = StateOperatorWait
		return nil

	case BehaviorPrefix:
		m.prefix = key
		m.state = StatePrefixG
		return nil

	case BehaviorPrefixMacro:
		m.prefix = key
		m.state = StateMacroPlayAwait
		return nil

	case BehaviorModeSwitch:
		return m.buildModeSwitchIntent(entry.ModeTarget)

	case BehaviorSpecial:
		return m.buildSpecialIntent(entry)

	case BehaviorSystem:
		return m.buildSystemIntent(entry.IntentType)

	case BehaviorAction:
		return m.buildActionIntent(entry.IntentType)

	case BehaviorRepeat:
		return m.repeatChange()
	}

	return nil
}

func (m *Machine) completeCharMotion(char rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, char)
	intent := &Intent{Type: IntentCharMotion, Motion: m.charMotion, Special: m.charSpecial, Count: m.effectiveCount(), Char: char}
	if m.charSpecial != SpecialNone {
		intent.Type = IntentSpecial
	}
	intent.Command = m.captureCommand()
	m.Reset()
	return intent
}

// repeatChange completes the last change again; a count typed before '.' replaces
// the change's own, and the next '.' keeps it, as in vim. A change that enters
// Insert owes the text typed there and the return to Normal (Next).
func (m *Machine) repeatChange() *Intent {
	if m.lastChange.Type == IntentNone {
		m.Reset()
		return nil
	}
	if m.count1 > 0 {
		m.lastChange.Count = m.effectiveCount()
	}
	intent := m.lastChange
	intent.Command = m.captureCommand()
	m.Reset()
	if intent.ModeTarget == ModeTargetInsert {
		for _, r := range m.lastText {
			owed := Intent{Type: IntentTextChar, Char: r}
			if r == ' ' {
				owed = Intent{Type: IntentInsertDeleteForward}
			}
			m.pending = append(m.pending, owed)
		}
		m.pending = append(m.pending, Intent{Type: IntentModeSwitch, ModeTarget: ModeTargetNormal})
	}
	return &intent
}

func (m *Machine) processOperatorWait(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	// A count typed after the operator
	if key >= '1' && key <= '9' {
		m.accumulateCount2(key)
		return nil
	}
	if key == '0' && m.count2 > 0 {
		m.accumulateCount2(key)
		return nil
	}

	// The operator's own key again acts on whole lines: dd, cc, yy
	if key == m.opKey {
		return m.completeOperator(IntentOperatorLine, MotionNone, 0)
	}

	entry, ok := m.keyTable.OperatorMotions[key]
	if !ok {
		m.Reset()
		return nil
	}

	if entry.Behavior == BehaviorCharWait {
		m.charMotion = entry.Motion
		m.state = StateOperatorCharWait
		return nil
	}

	if entry.Behavior == BehaviorPrefix {
		m.prefix = key
		m.state = StateOperatorPrefixG
		return nil
	}

	return m.completeOperator(IntentOperatorMotion, entry.Motion, 0)
}

func (m *Machine) completeOperatorCharMotion(char rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, char)
	return m.completeOperator(IntentOperatorCharMotion, m.charMotion, char)
}

// completeOperator ends the pending operator over a motion, or over lines
func (m *Machine) completeOperator(t IntentType, motion MotionOp, char rune) *Intent {
	intent := &Intent{Type: t, Operator: m.operator, ModeTarget: m.opMode, Motion: motion, Count: m.effectiveCount(), Char: char}
	intent.Command = m.captureCommand()
	m.Reset()
	return intent
}

func (m *Machine) processPrefixG(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	entry, ok := m.keyTable.PrefixG[key]
	if !ok {
		m.Reset()
		return nil
	}

	if entry.Behavior == BehaviorMarkerStart {
		m.markerDirection = entry.Motion
		m.state = StateMarkerAwaitColor
		return &Intent{
			Type:    IntentMotionMarkerShow,
			Motion:  entry.Motion,
			Command: m.captureCommand(),
		}
	}

	return m.buildMotionIntent(entry)
}

func (m *Machine) processOperatorPrefixG(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	entry, ok := m.keyTable.PrefixG[key]
	if !ok {
		m.Reset()
		return nil
	}
	return m.completeOperator(IntentOperatorMotion, entry.Motion, 0)
}

func (m *Machine) processMarkerAwaitColor(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	// Direction repeat (gll, ghh, etc.) - jump to first glyph any color
	directionKey := m.motionToDirectionKey(m.markerDirection)
	if key == directionKey {
		motion := m.markerDirection
		count := m.effectiveCount()
		cmd := m.captureCommand()
		m.Reset()
		return &Intent{
			Type:    IntentMotionMarkerJump,
			Motion:  motion,
			Char:    0, // 0 = any color
			Count:   count,
			Command: cmd,
		}
	}

	// Color selection (r/g/b)
	if key == 'r' || key == 'g' || key == 'b' {
		motion := m.markerDirection
		count := m.effectiveCount()
		cmd := m.captureCommand()
		m.Reset()
		return &Intent{
			Type:    IntentMotionMarkerJump,
			Motion:  motion,
			Char:    key, // 'r', 'g', 'b' - resolved to GlyphType in router
			Count:   count,
			Command: cmd,
		}
	}

	// Any other key cancels
	m.Reset()
	return nil
}

func (m *Machine) processMacroRecordAwait(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	// q@ stops every macro
	if key == '@' {
		cmd := m.captureCommand()
		m.Reset()
		return &Intent{
			Type:    IntentMacroStopAll,
			Command: cmd,
		}
	}

	if key >= 'a' && key <= 'z' {
		cmd := m.captureCommand()
		m.Reset()
		return &Intent{
			Type:    IntentMacroRecordStart,
			Char:    key,
			Command: cmd,
		}
	}

	// Invalid label cancels
	m.Reset()
	return nil
}

func (m *Machine) processMacroPlayAwait(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	// @@ -> infinite mode
	if key == '@' {
		m.state = StateMacroInfiniteAwait
		return nil
	}

	// @<label> -> play with count
	if key >= 'a' && key <= 'z' {
		count := m.effectiveCount()
		cmd := m.captureCommand()
		m.Reset()
		return &Intent{
			Type:    IntentMacroPlay,
			Char:    key,
			Count:   count,
			Command: cmd,
		}
	}

	m.Reset()
	return nil
}

func (m *Machine) processMacroInfiniteAwait(key rune) *Intent {
	m.cmdBuffer = append(m.cmdBuffer, key)

	// @@@ -> play all macros infinitely
	if key == '@' {
		cmd := m.captureCommand()
		m.Reset()
		return &Intent{
			Type:    IntentMacroPlayAll,
			Command: cmd,
		}
	}

	// @@ -> play macro infinitely
	if key >= 'a' && key <= 'z' {
		cmd := m.captureCommand()
		m.Reset()
		return &Intent{
			Type:    IntentMacroPlayInfinite,
			Char:    key,
			Command: cmd,
		}
	}

	m.Reset()
	return nil
}

func (m *Machine) motionToDirectionKey(motion MotionOp) rune {
	switch motion {
	case MotionColoredGlyphRight:
		return 'l'
	case MotionColoredGlyphLeft:
		return 'h'
	case MotionColoredGlyphUp:
		return 'k'
	case MotionColoredGlyphDown:
		return 'j'
	}
	return 0
}

// === Insert Mode Processing ===

func (m *Machine) processInsert(ev terminal.Event) *Intent {
	// Check navigation/system keys first
	if ev.Key != terminal.KeyRune {
		// Macro stop (Ctrl+@) works in all modes
		if ev.Key == terminal.KeyCtrlSpace {
			return &Intent{Type: IntentMacroStopAll}
		}

		// Insert-mode game actions (Tab, Enter) take precedence
		switch ev.Key {
		case terminal.KeyTab:
			return &Intent{Type: IntentNuggetJump}
		case terminal.KeyBacktab:
			return &Intent{Type: IntentGoldJump}
		case terminal.KeyEnter:
			return &Intent{Type: IntentFireMain}
		}

		// Standard text navigation/system keys
		if entry, ok := m.keyTable.TextNavKeys[ev.Key]; ok {
			return m.handleTextModeEntry(entry)
		}
		return nil
	}

	// Kept as the text of the change that entered Insert. Space deletes the glyph
	// under the cursor and moves right: no glyph is a space, so one in that text
	// stands for the key
	if len(m.typed) <= insertTextMax {
		m.typed = append(m.typed, ev.Rune)
	}
	if ev.Rune == ' ' {
		return &Intent{Type: IntentInsertDeleteForward}
	}
	return &Intent{
		Type: IntentTextChar,
		Char: ev.Rune,
	}
}

// === Search Mode Processing ===

func (m *Machine) processSearch(ev terminal.Event) *Intent {
	// Check system/nav keys first
	if ev.Key != terminal.KeyRune {
		// Macro stop (Ctrl+@) works in all modes
		if ev.Key == terminal.KeyCtrlSpace {
			return &Intent{Type: IntentMacroStopAll}
		}

		if entry, ok := m.keyTable.TextNavKeys[ev.Key]; ok {
			return m.handleTextModeEntry(entry)
		}
		return nil
	}

	// Printable character for search text
	return &Intent{
		Type: IntentTextChar,
		Char: ev.Rune,
	}
}

// === Command Mode Processing ===

func (m *Machine) processCommand(ev terminal.Event) *Intent {
	// Check system/nav keys first
	if ev.Key != terminal.KeyRune {
		// Macro stop (Ctrl+@) works in all modes
		if ev.Key == terminal.KeyCtrlSpace {
			return &Intent{Type: IntentMacroStopAll}
		}

		if entry, ok := m.keyTable.TextNavKeys[ev.Key]; ok {
			return m.handleTextModeEntry(entry)
		}
		return nil
	}

	// Printable character for command text
	return &Intent{
		Type: IntentTextChar,
		Char: ev.Rune,
	}
}

// === Overlay Mode Processing ===

func (m *Machine) processOverlay(ev terminal.Event) *Intent {
	// Handle special keys
	if ev.Key != terminal.KeyRune {
		// Macro stop (Ctrl+@) works in all modes
		if ev.Key == terminal.KeyCtrlSpace {
			return &Intent{Type: IntentMacroStopAll}
		}

		if entry, ok := m.keyTable.OverlayKeys[ev.Key]; ok {
			return m.handleOverlayEntry(entry)
		}
		return nil
	}

	// Handle rune keys
	if entry, ok := m.keyTable.OverlayRunes[ev.Rune]; ok {
		return m.handleOverlayEntry(entry)
	}

	return nil
}

// handleOverlayEntry emits overlay intents; Motion carries the axis so the
// router can resolve it against the overlay's layout. A mode switch is the router's
// to take: the console opens the command line under it, other overlays none.
func (m *Machine) handleOverlayEntry(entry KeyEntry) *Intent {
	switch entry.Behavior {
	case BehaviorMotion:
		dir := ScrollNone
		switch entry.Motion {
		case MotionUp:
			dir = ScrollUp
		case MotionDown:
			dir = ScrollDown
		}
		return &Intent{
			Type:      IntentOverlayScroll,
			Motion:    entry.Motion,
			ScrollDir: dir,
		}
	case BehaviorSystem:
		return &Intent{Type: entry.IntentType}
	case BehaviorModeSwitch:
		return &Intent{Type: IntentModeSwitch, ModeTarget: entry.ModeTarget}
	}
	return nil
}

func (m *Machine) handleTextModeEntry(entry KeyEntry) *Intent {
	switch entry.Behavior {
	case BehaviorMotion:
		return &Intent{
			Type:   IntentTextNav,
			Motion: entry.Motion,
			Count:  1,
		}
	case BehaviorSystem:
		return &Intent{Type: entry.IntentType}
	}
	return nil
}

// === Helper Methods ===

func (m *Machine) buildMotionIntent(entry KeyEntry) *Intent {
	count := m.effectiveCount()
	cmd := m.captureCommand()
	m.Reset()

	return &Intent{
		Type:       IntentMotion,
		Motion:     entry.Motion,
		ModeTarget: entry.ModeTarget,
		Count:      count,
		Command:    cmd,
	}
}

func (m *Machine) buildModeSwitchIntent(target ModeTarget) *Intent {
	m.Reset()
	return &Intent{
		Type:       IntentModeSwitch,
		ModeTarget: target,
	}
}

func (m *Machine) buildSpecialIntent(entry KeyEntry) *Intent {
	count := m.effectiveCount()
	cmd := m.captureCommand()
	m.Reset()

	return &Intent{
		Type:       IntentSpecial,
		Special:    entry.Special,
		ModeTarget: entry.ModeTarget,
		Count:      count,
		Command:    cmd,
	}
}

func (m *Machine) buildSystemIntent(intentType IntentType) *Intent {
	wasPartial := m.state != StateIdle
	m.Reset()

	// ESC in Normal mode mid-sequence: silent cancel
	if intentType == IntentEscape && m.mode == ModeNormal && wasPartial {
		return nil
	}
	return &Intent{Type: intentType}
}

func (m *Machine) buildActionIntent(intentType IntentType) *Intent {
	m.Reset()
	return &Intent{Type: intentType}
}

func (m *Machine) effectiveCount() int {
	c1, c2 := m.count1, m.count2
	if c1 == 0 {
		c1 = 1
	}
	if c2 == 0 {
		c2 = 1
	}
	return c1 * c2
}

func (m *Machine) captureCommand() string {
	cmd := string(m.cmdBuffer)
	if cmd != "" {
		m.last = cmd
	}
	return cmd
}

func (m *Machine) accumulateCount1(key rune) {
	m.count1 = m.count1*10 + int(key-'0')
	if m.count1 > 9999 {
		m.count1 = 9999
	}
}

func (m *Machine) accumulateCount2(key rune) {
	m.count2 = m.count2*10 + int(key-'0')
	if m.count2 > 9999 {
		m.count2 = 9999
	}
}
