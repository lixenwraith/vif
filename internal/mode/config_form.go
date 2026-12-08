package mode

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/lixenwraith/terminal/tui"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/parameter"
)

// A field's input picks the keyboard a native host raises for it
const (
	inputText   = "text"
	inputNumber = "number"
	inputURI    = "uri"
)

// configFormField is a form's field: its label and default, its help and the keyboard
// it takes, and for a field that offers a list, the names it offers given the form's
// values, with what to say while there are none, and ask, which fetches them
type configFormField struct {
	label, value, help, input string
	options                   func(ctx *engine.GameContext, values []string) ([]fieldOption, string)
	ask                       func(ctx *engine.GameContext, values []string)
}

// fieldOption is a name a field offers, with a line about it
type fieldOption struct{ name, hint string }

// configFormSpec is a form: its row's label and help, the command whose refusals it
// takes, its fields, why the session refuses it and its submit. A cheat's is its own,
// needing no session, and stays: a submit that succeeds leaves the menu open.
type configFormSpec struct {
	label, description, command string
	fields                      []configFormField
	unavailable                 func(engine.SessionController) error
	submit                      func(*engine.GameContext, *tui.FormState) error
	own, stays                  bool
}

type configForm struct {
	node   configNode
	spec   configFormSpec
	state  *tui.FormState
	page   string
	row    string // The node's id, which keys the menu row it opened from, a search's included
	inline bool   // One field, typed in on its row rather than in a window
	err    string
	pick   *tui.OptionListState // the focused field's list, up in the form's place
}

var configForms = map[string]configFormSpec{
	"add": {
		label: "Add bots", description: "Seat local bots in this session. A solo run opens a session only they can join; host first to invite remote players.", command: "bot",
		unavailable: engine.SessionController.BotError,
		fields: []configFormField{
			{label: "Count", value: "1", help: "Number of bots to add. Each bot occupies a player slot.", input: inputNumber},
			{label: "Graph", help: "Graph name or path; blank is the scenario's own bot, or default where it carries none. Bots belong to this run and leave with it.", input: inputText},
		},
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			n, err := strconv.Atoi(strings.TrimSpace(f.Value(0)))
			if err != nil || n < 1 || n > parameter.MaxPlayers {
				return fmt.Errorf("bot count must be 1..%d", parameter.MaxPlayers)
			}
			if err := ctx.SessionCtl.AddBot(fmt.Sprintf("%d:%s", n, strings.TrimSpace(f.Value(1)))); err != nil {
				return err
			}
			ctx.SetStatusMessage("Bots joining; Menu / Multiplayer removes them", parameter.StatusNotice)
			return nil
		},
	},
	"files": {
		label: "Bot files", command: "bot",
		description: "List the graphs this run can seat with what each has learned, or keep your own, as :bot does: " + strings.Join(botFileVerbs(), "; ") + ".",
		fields:      []configFormField{{label: "Verb", value: "list", help: "A verb of :bot and what follows it.", input: inputText}},
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			return botFiles(ctx, engine.BotWords(f.Value(0)))
		},
	},
	"host": {
		label: "Host this game", description: "Open this running game to other players at a listening address, or through a site's router wherever this game runs.", command: "host",
		fields: []configFormField{
			{label: "Address", value: ":4242", help: "Listen address, e.g. :4242, 127.0.0.1:4242 or ws://:4242, or a router, vifs://lixen.com:7777, which names the link guests join at. Share a reachable address or that link with guests.", input: inputURI},
			{label: "Authority", help: "Blank keeps this run's policy, host unless it asked for migrate. host ends the session when you leave; migrate moves it to a guest that turned Take over as host on, whose address the session shares.", input: inputText},
			{label: "Listing", help: "For a router's address: public lists the game in the site's lobby; private, as blank has it unless this run asked for public, leaves its link the only way in.", input: inputText},
		},
		unavailable: engine.SessionController.HostError,
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			return ctx.SessionCtl.BeginHosting(strings.TrimSpace(f.Value(0)), strings.TrimSpace(f.Value(1)), strings.TrimSpace(f.Value(2)))
		},
	},
	"join": {
		label: "Join a session", description: "Type a session address or link here: host:port[/name], vif://, vifs://, tcp:// or ws(s)://; an http(s):// site requests a session with server defaults. A failed connection keeps this game intact.", command: "join",
		fields:      []configFormField{{label: "Target", input: inputURI}},
		unavailable: engine.SessionController.JoinError,
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			if err := ctx.SessionCtl.Join(strings.TrimSpace(f.Value(0))); err != nil {
				return err
			}
			ctx.MacroClearFlag.Store(true)
			return nil
		},
	},
	"spectate": {
		label: "Spectate a session", description: "Type a session address or link, as Join takes one. This run only watches the session: it takes no place there, and its own game, bots and journal end. A failed connection keeps this game intact.", command: "spectate",
		fields:      []configFormField{{label: "Target", input: inputURI}},
		unavailable: engine.SessionController.JoinError,
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			if err := ctx.SessionCtl.Spectate(strings.TrimSpace(f.Value(0)), 0); err != nil {
				return err
			}
			ctx.MacroClearFlag.Store(true)
			return nil
		},
	},
	"scenario": {
		label: "Other scenario", description: "Type a scenario the list does not hold, by name or path as the launch flag -s takes it: a scenario.toml or a scenario directory. In a session only the host can, and its participants rejoin it.", command: "new",
		fields: []configFormField{{label: "Scenario", input: inputText}},
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			name := strings.TrimSpace(f.Value(0))
			if name == "" {
				return errors.New("name a scenario")
			}
			return startScenario(ctx, name)
		},
	},
	"request": {
		label: "Request a session", description: "Ask a vif-router site to create a session, then join it. Availability and quotas are set by the server.", command: "join",
		fields: []configFormField{
			{label: "Site", value: "https://lixen.com", help: "Allocator site's http(s):// origin. Submitting creates a session and joins the returned link.", input: inputURI},
			{label: "Players", value: "0", help: "Total player slots, including you. 0 uses the server default; the server may impose a lower limit.", input: inputNumber},
			{label: "Bots", value: "0", help: "Bots the server seats in the session, counted among its players. 0 asks for none, and a server may offer none; your own bots join with you either way.", input: inputNumber},
			{label: "Scenario", help: "A scenario the site offers, from its list or typed in any case; blank uses its default. Local scenario files are not uploaded.", input: inputText,
				options: siteScenarioOptions, ask: func(ctx *engine.GameContext, values []string) {
					if ctx.SessionCtl != nil {
						ctx.SessionCtl.AskSiteScenarios(strings.TrimSpace(values[0]))
					}
				}},
		},
		unavailable: engine.SessionController.JoinError,
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			n, err := strconv.Atoi(strings.TrimSpace(f.Value(1)))
			if err != nil {
				return fmt.Errorf("players must be a number (0 uses the server default)")
			}
			bots, err := strconv.Atoi(strings.TrimSpace(f.Value(2)))
			if err != nil {
				return fmt.Errorf("bots must be a number (0 asks for none)")
			}
			if err := ctx.SessionCtl.RequestSession(strings.TrimSpace(f.Value(0)), n, bots, strings.TrimSpace(f.Value(3))); err != nil {
				return err
			}
			ctx.MacroClearFlag.Store(true)
			return nil
		},
	},
	// The Cheats rows' forms, each its command's, a blank value leaving what it sets
	// as it is
	"energy": {
		label: "Energy", command: "energy", own: true, stays: true,
		description: "Set your energy, as the command :energy does; negative is the demon's side. Blank leaves it as it is.",
		fields:      []configFormField{{label: "Energy", input: inputNumber}},
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			return cheatValue(ctx, handleEnergyCommand, []string{"energy"}, "energy", f.Value(0), math.MinInt, math.MaxInt)
		},
	},
	"heat": {
		label: "Heat", command: "heat", own: true, stays: true,
		description: fmt.Sprintf("Set your heat, as the command :heat does, 0 to %d: past %d is overheat. Blank leaves it as it is.",
			parameter.HeatMax+parameter.HeatMaxOverheat, parameter.HeatMax),
		fields: []configFormField{{label: "Heat", input: inputNumber}},
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			return cheatValue(ctx, handleHeatCommand, []string{"heat"}, "heat", f.Value(0), 0, parameter.HeatMax+parameter.HeatMaxOverheat)
		},
	},
	"weapon": {
		label: "Weapon", command: "w", own: true, stays: true,
		description: "Give yourself a weapon with its charges, as the command :w does.",
		fields: []configFormField{
			{label: "Weapon", help: "A weapon from the list, or its name typed in any case; each lists the attack it lands.", input: inputText, options: weaponOptions},
			{label: "Charges", help: "Its charges; blank fills it and 0 takes it away. A negative count flips your energy's side first, which drops every other loot weapon.", input: inputNumber},
		},
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			name := strings.TrimSpace(f.Value(0))
			kind := slices.IndexFunc(component.WeaponSpecs[:], func(spec component.WeaponSpec) bool { return strings.EqualFold(name, spec.Name) })
			if kind < 0 {
				return fmt.Errorf("name a weapon: %s", optionNames(weaponOptions(ctx, nil)))
			}
			spec := component.WeaponSpecs[kind]
			charges := strings.TrimSpace(f.Value(1))
			if charges == "" {
				charges = strconv.Itoa(spec.MaxCharges)
			}
			return cheatValue(ctx, handleWeaponCommand, []string{"w", spec.Name}, "charges", charges, math.MinInt, math.MaxInt)
		},
	},
	"boost": {
		label: "Boost", command: "boost", own: true, stays: true,
		description: "Light a boost, as the command :boost does, for its own time or the seconds given; blank lights the surge at full heat.",
		fields: []configFormField{
			{label: "Boost", help: "A boost by its name, from the list or typed in any case; blank is the surge at full heat.", input: inputText, options: boostOptions},
			{label: "Seconds", help: fmt.Sprintf("How long the boost named burns, 1 to %d; blank is its own time.", boostSecondsMost), input: inputNumber},
		},
		submit: func(ctx *engine.GameContext, f *tui.FormState) error {
			name, seconds := strings.TrimSpace(f.Value(0)), strings.TrimSpace(f.Value(1))
			if name == "" {
				if seconds != "" {
					return errors.New("name the boost the seconds are for")
				}
				cheat(ctx, handleBoostCommand, "boost")
				return nil
			}
			kind := slices.IndexFunc(component.BoostSpecs[:], func(spec component.BoostSpec) bool { return strings.EqualFold(name, spec.Name) })
			if kind < 0 {
				return fmt.Errorf("name a boost: %s", optionNames(boostOptions(ctx, nil)))
			}
			words := []string{"boost", component.BoostSpecs[kind].Name}
			if seconds == "" {
				cheat(ctx, handleBoostCommand, words...)
				return nil
			}
			return cheatValue(ctx, handleBoostCommand, words, "seconds", seconds, 1, boostSecondsMost)
		},
	},
}

// siteScenarioOptions is what the site the request names offers, as it last listed it
func siteScenarioOptions(ctx *engine.GameContext, values []string) ([]fieldOption, string) {
	if ctx.SessionCtl == nil {
		return nil, ""
	}
	listed, note := ctx.SessionCtl.SiteScenarios(strings.TrimSpace(values[0]))
	out := make([]fieldOption, len(listed))
	for i, sc := range listed {
		out[i] = fieldOption{sc.Name, sc.Description}
	}
	return out, note
}

// listedName is the option text names, in any case, as the option spells it; text
// itself where it names none
func listedName(text string, options []fieldOption) string {
	for _, o := range options {
		if strings.EqualFold(o.name, text) {
			return o.name
		}
	}
	return text
}

// fieldValues is a form's values as they stand
func fieldValues(state *tui.FormState) []string {
	values := make([]string, len(state.Fields))
	for i := range values {
		values[i] = state.Value(i)
	}
	return values
}

// boostSecondsMost is the longest a boost burns that :boost takes
const boostSecondsMost = 3600

// cheat runs a cheat's command line, its words, echoing it as the command line does.
// The handler is called straight: the row's command already passed the policy the
// line would meet, and ExecuteCommand reaches back to these forms.
func cheat(ctx *engine.GameContext, handle func(*engine.GameContext, []string) CommandResult, words ...string) {
	ctx.SetStatusMessage(":"+strings.Join(words, " "), parameter.StatusInput)
	handle(ctx, words[1:])
}

// cheatValue runs a cheat with its words and then value, field what's, a whole number
// from least to most; a blank value sets nothing
func cheatValue(ctx *engine.GameContext, handle func(*engine.GameContext, []string) CommandResult, words []string, what, value string, least, most int) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	n, err := strconv.Atoi(value)
	switch {
	case err == nil && n >= least && n <= most:
	case least == math.MinInt && most == math.MaxInt:
		return fmt.Errorf("%s must be a whole number", what)
	default:
		return fmt.Errorf("%s must be a whole number from %d to %d", what, least, most)
	}
	cheat(ctx, handle, append(slices.Clone(words), strconv.Itoa(n))...)
	return nil
}

// weaponOptions are the weapons, each with the attack it lands
func weaponOptions(*engine.GameContext, []string) ([]fieldOption, string) {
	out := make([]fieldOption, len(component.WeaponSpecs))
	for i, spec := range component.WeaponSpecs {
		out[i] = fieldOption{spec.Name, component.CombatAttackNames[spec.Attack]}
	}
	return out, ""
}

// boostOptions are the boosts, each with the time it burns for
func boostOptions(*engine.GameContext, []string) ([]fieldOption, string) {
	out := make([]fieldOption, len(component.BoostSpecs))
	for i, spec := range component.BoostSpecs {
		out[i] = fieldOption{spec.Name, spec.Duration.String()}
	}
	return out, ""
}

// optionNames lists the names a field offers, as a refusal names them
func optionNames(options []fieldOption, _ string) string {
	names := make([]string, len(options))
	for i, o := range options {
		names[i] = o.name
	}
	return strings.Join(names, ", ")
}

// sessionRefusal is why a session row is disabled: a run without session controls,
// or what check says the run refuses now, as its command would.
func sessionRefusal(check func(engine.SessionController) error) func(*engine.GameContext) string {
	return func(ctx *engine.GameContext) string {
		if ctx.SessionCtl == nil {
			return sessionsUnavailable
		}
		if check != nil {
			if err := check(ctx.SessionCtl); err != nil {
				return sentence(err)
			}
		}
		return ""
	}
}

// formRow is the row a form opens from: a form of one field is a text box typed in
// on the row, whose value is the field's default, and a longer one opens its own window
func formRow(key string) configNode {
	spec := configForms[key]
	n := configNode{kind: kindForm, key: key, label: spec.label, description: spec.description, command: spec.command, form: key,
		read: enterValue}
	if !spec.own {
		n.disabled = sessionRefusal(spec.unavailable)
	}
	if len(spec.fields) == 1 {
		n.read = func(*engine.GameContext) string { return spec.fields[0].value }
	}
	return n
}

// openConfigForm opens node n's form from the row keyed id, its fields at their
// defaults, and gives it the keys
func (r *Router) openConfigForm(id string, n configNode) {
	spec := configForms[n.form]
	state := tui.NewFormState()
	for _, f := range spec.fields {
		state.Fields = append(state.Fields, tui.FormField{Label: f.label, State: tui.NewTextFieldState(f.value)})
	}
	r.configForm = &configForm{node: n, spec: spec, state: state, page: configMenu(r.ctx).Page, row: id, inline: len(spec.fields) == 1}
	askFieldOptions(r.ctx, spec, fieldValues(state))
	r.machine.SetMode(input.ModeSearch)
	r.publishConfigForm()
}

// askFieldOptions has each field that lists what it offers fetch it, a form being open
func askFieldOptions(ctx *engine.GameContext, spec configFormSpec, values []string) {
	for _, f := range spec.fields {
		if f.ask != nil {
			f.ask(ctx, values)
		}
	}
}

// fieldOptions is what field i offers given the form's values, and what to say while
// it offers none
func (f *configForm) fieldOptions(ctx *engine.GameContext, i int) ([]fieldOption, string) {
	if o := f.spec.fields[i].options; o != nil {
		return o(ctx, fieldValues(f.state))
	}
	return nil, ""
}

// openPick puts the focused field's list up in the form's place, filtered by what is
// typed in it, asking for the list anew where the field fetches it
func (r *Router) openPick() {
	f := r.configForm
	field := f.spec.fields[f.state.Focus]
	if field.ask != nil {
		field.ask(r.ctx, fieldValues(f.state))
	}
	f.pick = &tui.OptionListState{}
	f.pick.Filter.SetValue(f.state.CurrentField().Value())
	f.pick.Filter.MoveToEnd()
}

// syncPick takes in the list as it stands, which a fetch may have filled since, and
// keeps the chosen name in view of the rows the window shows. The filter matches
// names alone, as the window draws them; a name's line stands under the list.
func (r *Router) syncPick(options []fieldOption) {
	f := r.configForm
	f.pick.Options = f.pick.Options[:0]
	for _, o := range options {
		f.pick.Options = append(f.pick.Options, tui.Option{Name: o.name})
	}
	n, rows := len(f.pick.Matches()), max(r.ctx.OverlayGeometry().ListH()-1, 1)
	f.pick.Scroll = tui.AdjustScroll(f.pick.Cursor, tui.ClampScroll(f.pick.Scroll, rows, n), rows, n)
}

// choosePick sets the focused field to the name chosen and puts the form back
func (r *Router) choosePick() {
	f := r.configForm
	if i, ok := f.pick.Chosen(); ok {
		f.state.CurrentField().SetValue(f.pick.Options[i].Name)
		f.state.CurrentField().MoveToEnd()
	}
	f.pick = nil
}

// submitConfigForm submits the form's fields as its command would: a refusal or an
// error stays on the form, as a sentence, and success closes the menu
func (r *Router) submitConfigForm(f *configForm) bool {
	if why := f.node.unavailable(r.ctx); why != "" {
		f.err = why
		return false
	}
	for i := range f.state.Fields {
		if options, _ := f.fieldOptions(r.ctx, i); len(options) > 0 {
			f.state.SetValue(i, listedName(strings.TrimSpace(f.state.Value(i)), options))
		}
	}
	var err error
	r.ctx.WithOrigin(event.OriginCommand, func() { err = f.spec.submit(r.ctx, f.state) })
	if err != nil {
		f.err = sentence(err)
		return false
	}
	if f.spec.stays {
		r.formDone = f.row
		r.configForm = f // as Escape leaves it, to the row it opened from
		r.configMenuBack()
		return true
	}
	r.closeOverlay()
	return true
}

// multiplayerConfigOptions is the session's rows, then the other participants a
// host may drop, then this run's bots
func multiplayerConfigOptions(ctx *engine.GameContext) []configNode {
	var session []configNode
	if ctx.SessionCtl != nil {
		session = append(session, configNode{kind: kindInfo, key: "status", label: "Current session", description: ctx.SessionCtl.SessionSummary(), read: startupValue},
			rule("-host"))
	}
	session = append(session,
		formRow("host"), formRow("join"), formRow("spectate"), formRow("request"),
		rule("-leave"),
		configNode{kind: kindAction, key: "leave", label: "Leave the session", command: "leave", read: enterValue, confirm: true,
			description: "Play on in a session of your own from where this one stands; your bots come along, and the others play on without you.",
			disabled:    sessionRefusal(engine.SessionController.LeaveError)},
		configNode{kind: kindAction, key: "identity", label: "Reset identity", command: "identity reset", read: enterValue, confirm: true,
			description: parameter.StartAskText,
			disabled:    sessionRefusal(engine.SessionController.ResetIdentityError)},
		rule("-relay"),
		configNode{kind: kindToggle, key: "relay", label: "Relay for others", description: "Carry the game for players who reach this run and not their host, as after a host loss. Off by default; one that joined through this run is carried either way. Saved for the next run.",
			command: "relay", choices: []string{"off", "on"},
			read: func(ctx *engine.GameContext) string { return toggleWord(ctx.Relaying.Load()) }, disabled: relayUnavailable},
		configNode{kind: kindToggle, key: "takeover", label: "Take over as host", description: "Let a session whose host chose migrate move to this run when that host leaves. This run then listens on a port in each session it joins from now, except one it joins through a relay, and the session shares its address with the other players. Off by default; off, this run also passes its turn in the session it is in. Saved for the next run.",
			command: "takeover", choices: []string{"off", "on"},
			read: func(ctx *engine.GameContext) string { return toggleWord(ctx.Takeover.Load()) }, disabled: takeoverUnavailable},
		configNode{kind: kindToggle, key: "lan", label: "Visible on this network", description: "Announce the games this run hosts to players on the same network, who find them under Nearby games with no address to type. Off by default; it applies whenever this run hosts. Saved for the next run.",
			command: "lan", choices: []string{"off", "on"},
			read: func(ctx *engine.GameContext) string { return toggleWord(ctx.Lan.Load()) }, disabled: lanUnavailable},
		configNode{kind: kindToggle, key: "domain", label: "Spectate domain", description: "What a game this run hosts shows its spectators. shared: the world its players share. player: with it, what each player this run itself plays sees alone, you and your bots: glyphs, nuggets, shots and loot, at several times the feed's bytes. A player who joined is never shown so, nor a game spectators reach through a site's router. Shared by default. Saved for the next run.",
			command: "domain", choices: parameter.SpectateDomains[:], read: (*engine.GameContext).SpectateDomain, disabled: domainUnavailable})
	options := []configNode{section("Session", session)}
	if ctx.SessionCtl == nil {
		return options
	}
	options = append(options, section("Nearby games", nearbyConfigOptions(ctx)))
	if players := participantConfigOptions(ctx); len(players) > 0 {
		options = append(options, section("Players", players))
	}
	bots := append([]configNode{formRow("add"), formRow("files")}, botGraphOptions(ctx)...)
	return append(options, section("Bots", append(bots, botConfigOptions(ctx)...)))
}

// botGraphOptions lists the graphs a seat of this run can play, each a row that
// seats one bot playing it, as :bot <name> does
func botGraphOptions(ctx *engine.GameContext) []configNode {
	graphs := ctx.SessionCtl.BotGraphs()
	options := make([]configNode, 0, len(graphs))
	for _, g := range graphs {
		options = append(options, configNode{kind: kindAction, key: "seat/" + g.Name, label: "Add " + g.Name, command: "bot", read: enterValue,
			disabled:    sessionRefusal(engine.SessionController.BotError),
			description: fmt.Sprintf("Seat one bot playing %s (%s), which plays what your runs have taught it in this scenario, or as its graph writes. Learned here: %s.", g.Name, g.Owner, cmp.Or(g.Learned, "nothing kept by this run")),
			activate: func(r *Router) {
				if err := r.ctx.SessionCtl.AddBot("1:" + g.Name); err != nil {
					setCommandError(r.ctx, sentence(err))
					return
				}
				r.closeOverlay()
				r.ctx.SetStatusMessage("Bot "+g.Name+" joining; Menu / Multiplayer removes it", parameter.StatusNotice)
			}})
	}
	return options
}

// nearbyConfigOptions lists the games found on this network, each joined as :join
// joins its address. Building the list is what keeps the run looking for them.
func nearbyConfigOptions(ctx *engine.GameContext) []configNode {
	if why := lanUnavailable(ctx); why != "" {
		return []configNode{{kind: kindInfo, key: "none", label: why, read: startupValue,
			description: "This run cannot look for games on a network. Join one by its link, or request a session."}}
	}
	games := ctx.SessionCtl.Nearby()
	if len(games) == 0 {
		return []configNode{{kind: kindInfo, key: "none", label: "No games found yet", read: startupValue,
			description: "Games hosted on this network with Visible on this network turned on are listed here as they are found."}}
	}
	options := make([]configNode, 0, len(games))
	for _, g := range games {
		state := ""
		if g.Waiting {
			state = ", waiting to start"
		}
		options = append(options, configNode{kind: kindAction, key: "near/" + g.ID, command: "join", read: enterValue,
			label: fmt.Sprintf("Join %s (%s, %d/%d)", cmp.Or(g.Name, g.Address), g.Scenario, g.Players, g.Ceiling),
			description: fmt.Sprintf("Join the game at %s, as :join does: %s, %d of %d players%s. A failed connection keeps this game intact.",
				g.Address, g.Scenario, g.Players, g.Ceiling, state),
			disabled: func(ctx *engine.GameContext) string {
				if g.Refusal != "" {
					return g.Refusal
				}
				return sessionRefusal(engine.SessionController.JoinError)(ctx)
			},
			activate: func(r *Router) {
				if err := r.ctx.SessionCtl.Join(g.Target); err != nil {
					setCommandError(r.ctx, "Join: "+err.Error())
					return
				}
				r.ctx.MacroClearFlag.Store(true)
				r.closeOverlay()
			}})
	}
	return options
}

// botFileVerbs spells each verb of :bot that keeps bot files with what follows it
func botFileVerbs() []string {
	var spelled []string
	for _, v := range engine.BotVerbs {
		if v[0] != "add" && v[0] != "drop" {
			spelled = append(spelled, engine.BotUsage(v[0]))
		}
	}
	return spelled
}

func botConfigOptions(ctx *engine.GameContext) []configNode {
	bots := ctx.SessionCtl.Bots()
	if len(bots) == 0 {
		return []configNode{{kind: kindInfo, key: "empty", label: "No bots held by this run", description: "Add bots above. Bots held by another player cannot be removed here.", read: startupValue}}
	}
	options := make([]configNode, 0, len(bots))
	for _, b := range bots {
		key, label, value, reason := fmt.Sprintf("drop/%d", b.ID), fmt.Sprintf("Remove %X: %s", b.Slot, b.Graph), "Enter", ""
		description := "Removes this run's bot from the session. The hexadecimal slot matches its cursor label."
		if b.Joining {
			label = "Cancel joining: " + b.Graph
			description = "This bot is joining: cancel it here. Leaving completes when its pending admission finishes."
		}
		if b.Stopping {
			value, reason = "leaving", "This bot is leaving"
		}
		options = append(options, configNode{kind: kindAction, key: key, label: label, command: "bot", description: description, confirm: true,
			read: func(*engine.GameContext) string { return value }, disabled: func(*engine.GameContext) string { return reason },
			activate: func(r *Router) {
				if err := r.ctx.SessionCtl.RemoveBot(b.ID); err != nil {
					setCommandError(r.ctx, sentence(err))
					return
				}
				r.closeOverlay()
				r.ctx.SetStatusMessage("Bot "+b.Graph+" leaving", parameter.StatusNotice)
			}})
	}
	return options
}

// participantConfigOptions lists the session's other participants: each a row its
// host drops it from, or on a spectator's run the row that follows it.
func participantConfigOptions(ctx *engine.GameContext) []configNode {
	var out []configNode
	for _, p := range ctx.SessionCtl.Participants() {
		if p.Local {
			continue
		}
		kind, description := "player", "Removes this player and every bot it brought."
		switch {
		case p.Holder != 0:
			kind, description = "bot", "Removes this bot alone; its holder and other bots stay."
		case p.Bot:
			kind, description = "bot", "Removes this bot and every bot it brought."
		}
		if p.Away {
			kind += ", away"
		}
		if ctx.World.Watches() {
			out = append(out, configNode{kind: kindAction, key: fmt.Sprintf("follow/%d", p.Slot),
				label: fmt.Sprintf("Follow %X: %s", p.Slot, kind), command: "spectate",
				description: "Look from this player's cursor, as :spectate <slot> does; left and right in the game step through the players.",
				read: func(ctx *engine.GameContext) string {
					if ctx.World.Resources.Player.ViewSlot() == p.Slot {
						return "following"
					}
					return "Enter"
				},
				activate: func(r *Router) {
					reportSpectated(r.ctx, p.Slot, 0)
					r.closeOverlay()
				}})
			continue
		}
		out = append(out, configNode{kind: kindAction, key: fmt.Sprintf("player/%d", p.Entity),
			label: fmt.Sprintf("Drop %X: %s", p.Slot, kind), description: description, confirm: true,
			command: "player", read: enterValue,
			disabled: func(ctx *engine.GameContext) string {
				if !ctx.World.IsSessionCoordinator() {
					return "Only the host can remove other participants"
				}
				return ""
			}, activate: func(r *Router) {
				if err := r.ctx.SessionCtl.RemovePlayer(p.Entity); err != nil {
					setCommandError(r.ctx, sentence(err))
					return
				}
				r.closeOverlay()
				r.ctx.SetStatusMessage(fmt.Sprintf("Slot %X leaving", p.Slot), parameter.StatusNotice)
			}})
	}
	return out
}

func (r *Router) publishConfigForm() {
	f := r.configForm
	if f.inline {
		content := configMenuView(r.ctx, f.page)
		for i := range content.Menu.Rows {
			if row := &content.Menu.Rows[i]; row.Key == f.row {
				field := f.state.Fields[0].State
				row.Value, row.Typing, row.Cursor = field.Value(), true, field.Cursor
				if f.err != "" {
					row.Description = "Error: " + f.err + ". " + row.Description
				}
			}
		}
		publishConfigMenu(r.ctx, content)
		return
	}
	view := &core.OverlayForm{Focus: f.state.Focus, Help: f.spec.fields[f.state.Focus].help, Error: f.err,
		Listed: f.spec.fields[f.state.Focus].options != nil}
	for _, field := range f.state.Fields {
		view.Fields = append(view.Fields, core.OverlayFormField{Label: field.Label, Value: field.State.Value(), Cursor: field.State.Cursor})
	}
	title := "Menu / " + f.spec.label
	if f.pick != nil {
		options, note := f.fieldOptions(r.ctx, f.state.Focus)
		r.syncPick(options)
		view.Pick = &core.OverlayPick{Filter: f.pick.Filter.Value(), FilterCursor: f.pick.Filter.Cursor,
			Scroll: f.pick.Scroll, Cursor: f.pick.Cursor, Note: note}
		for _, o := range options {
			view.Pick.Options = append(view.Pick.Options, core.OverlayPickOption{Name: o.name, Hint: o.hint})
		}
		title += " › " + f.state.Fields[f.state.Focus].Label
	}
	menu := newOverlayMenu(r.ctx, f.page)
	menu.Form = view
	r.ctx.SetOverlayContent(&core.OverlayContent{Title: title, Layout: core.OverlayLayoutMenu, Menu: menu})
}

func (r *Router) handleConfigForm(intent *input.Intent) bool {
	f := r.configForm
	if f.pick != nil {
		return r.handlePick(intent)
	}
	field := f.state.CurrentField()
	listed := !f.inline && f.spec.fields[f.state.Focus].options != nil
	switch intent.Type {
	case input.IntentTextChar:
		if listed && intent.Char == ' ' {
			r.openPick()
			break
		}
		field.Insert(intent.Char)
	case input.IntentTextBackspace:
		field.DeleteBackward()
	case input.IntentInsertDeleteCurrent:
		field.DeleteForward()
	case input.IntentTextNav:
		switch intent.Motion {
		case input.MotionUp, input.MotionDown:
			if f.inline {
				r.configMenuBack() // Up and Down leave a text box for the rows beside it
				return r.moveConfigMenu(intent.Motion, 0)
			}
		}
		switch intent.Motion {
		case input.MotionUp, input.MotionHalfPageUp:
			f.state.FocusPrev()
		case input.MotionDown, input.MotionHalfPageDown:
			f.state.FocusNext()
		case input.MotionLeft:
			field.MoveLeft()
		case input.MotionRight:
			field.MoveRight()
		case input.MotionLineStart:
			field.MoveToStart()
		case input.MotionLineEnd:
			field.MoveToEnd()
		}
	case input.IntentTextConfirm:
		if text := strings.TrimSpace(field.Value()); listed && text != "" {
			if options, _ := f.fieldOptions(r.ctx, f.state.Focus); len(options) > 0 && listedName(text, options) == text &&
				!slices.ContainsFunc(options, func(o fieldOption) bool { return o.name == text }) {
				r.openPick() // a name the list lacks: the names it matches
				break
			}
		}
		if r.submitConfigForm(f) {
			return true
		}
	default:
		return false
	}
	r.publishConfigForm()
	return true
}

// handlePick takes the keys while a field's list is up: printable keys filter it, Up
// and Down choose, the line keys move in the filter, and Enter takes the name chosen
// into the field; Escape is configMenuBack's
func (r *Router) handlePick(intent *input.Intent) bool {
	p := r.configForm.pick
	filter := p.Filter.Value()
	switch intent.Type {
	case input.IntentTextChar:
		p.Filter.Insert(intent.Char)
	case input.IntentTextBackspace:
		p.Filter.DeleteBackward()
	case input.IntentInsertDeleteCurrent:
		p.Filter.DeleteForward()
	case input.IntentTextNav:
		switch intent.Motion {
		case input.MotionUp:
			p.Cursor--
		case input.MotionDown:
			p.Cursor++
		case input.MotionHalfPageUp:
			p.Cursor -= max(r.ctx.OverlayGeometry().ListH()-1, 1)
		case input.MotionHalfPageDown:
			p.Cursor += max(r.ctx.OverlayGeometry().ListH()-1, 1)
		case input.MotionLeft:
			p.Filter.MoveLeft()
		case input.MotionRight:
			p.Filter.MoveRight()
		case input.MotionLineStart:
			p.Filter.MoveToStart()
		case input.MotionLineEnd:
			p.Filter.MoveToEnd()
		}
	case input.IntentTextConfirm:
		r.choosePick()
	default:
		return false
	}
	if p.Filter.Value() != filter {
		p.Cursor = 0
	}
	r.publishConfigForm()
	return true
}
