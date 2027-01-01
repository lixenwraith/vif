package parameter

import "strings"

// BotVerbs are the words after :bot and -bot that name no graph, each with what
// follows it: add and drop seat and unseat, and the rest keep bot files. A
// graph's networks are one or several, joined by commas, and @<scenario> reads
// a graph and what it learned in that scenario, not the run's.
var BotVerbs = [][2]string{
	{"add", "[N[:graph]|graph]"},
	{"drop", "<slot>"},
	{"list", "[<scenario>]"},
	{"create", "<name> [import <graph>[.<networks>]]"},
	{"import", "<graph>[.<networks>] <name>"},
	{"export", "<graph>[@<scenario>][.<networks>] <file>"},
	{"clear", "<graph>[@<scenario>][.<networks>]"},
}

// BotWords splits what follows :bot or -bot at its spaces. What stands between
// double quotes is one word whatever it holds, so a path may hold a space.
func BotWords(text string) []string {
	var words []string
	var word strings.Builder
	quoted, begun := false, false
	for _, r := range text {
		switch {
		case r == '"':
			quoted, begun = !quoted, true
		case (r == ' ' || r == '\t') && !quoted:
			if begun {
				words, begun = append(words, word.String()), false
				word.Reset()
			}
		default:
			word.WriteRune(r)
			begun = true
		}
	}
	if begun {
		words = append(words, word.String())
	}
	return words
}

// BotVerb splits the words after :bot and -bot into a verb and what follows it:
// add where the first word is no verb, so a graph or a count alone seats bots.
func BotVerb(words []string) (string, []string) {
	if len(words) > 0 && BotUsage(words[0]) != "" {
		return words[0], words[1:]
	}
	return "add", words
}

// BotUsage spells verb with what follows it, "" for a word that is no verb, and
// with no verb the whole grammar.
func BotUsage(verb string) string {
	var all []string
	for _, v := range BotVerbs {
		spelled := strings.TrimSpace(v[0] + " " + v[1])
		if v[0] == verb {
			return spelled
		}
		all = append(all, spelled)
	}
	if verb != "" {
		return ""
	}
	return "[" + strings.Join(all, " | ") + "]"
}

// BotGraph is a graph a seat can play: its name, whose it is, the player's, an
// installed one, the scenario's or the shipped, and what it has learned in the
// run's scenario, "" on a host that keeps none
type BotGraph struct{ Name, Owner, Learned string }

// BotSeat is a bot a run holds, as its player is shown it
type BotSeat struct {
	ID       uint64 // Holder-local identity; roster slots and participant IDs can be reused
	Slot     uint8
	Graph    string
	Joining  bool
	Stopping bool
}
