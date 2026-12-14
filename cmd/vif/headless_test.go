//go:build vif_headless

package main

import (
	"strings"
	"testing"
)

// TestAHeadlessBuildRefusesWhatPresents: a build with no presentation refuses each
// run that presents in the words its player knows the run by.
func TestAHeadlessBuildRefusesWhatPresents(t *testing.T) {
	dir := t.TempDir()
	for args, want := range map[string]string{
		"-cli":             "interactive play unavailable in this build; use -serve",
		"-replay\nj.jsonl": "journal presentation unavailable in this build",
		"-watch\n-bot":     "watching a bot or script unavailable in this build",
	} {
		if _, complaint, ok := invoke(dir, strings.Split(args, "\n")...); ok || !strings.Contains(complaint, want) {
			t.Errorf("%q, exit zero %t: %s", args, ok, complaint)
		}
	}
}
