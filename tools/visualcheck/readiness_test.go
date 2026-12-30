package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestForkSettledPreviewRow(t *testing.T) {
	type mutation struct{ name, old, replacement string }
	for _, spec := range []struct{ width, height int }{{80, 24}, {120, 40}, {200, 50}} {
		t.Run(fmt.Sprintf("%dx%d", spec.width, spec.height), func(t *testing.T) {
			data, err := os.ReadFile(fmt.Sprintf("testdata/golden/14-fork_%dx%d.golden", spec.width, spec.height))
			if err != nil {
				t.Fatal(err)
			}
			golden := string(data)
			if !forkSettled(golden, spec.width) {
				t.Fatal("approved fork frame must be settled")
			}
			cases := []mutation{
				{"missing waiting status", "claude-waiting (fork)  ◐ waiting", "claude-waiting (fork)  ● running"},
				{"selected row not waiting", "▶└─ ◐ claude-wait", "▶└─ ○ claude-wait"},
				{"missing selected row", "▶└─ ◐ claude-wait", ""},
				{"observed auto-petname fallback", "Name:    claude-waiting (fork)", "Name:    auto petname — \"claude-waiting (fork)\" after restart"},
				{"truncated auto-petname fallback", "Name:    claude-waiting (fork)", "Name:    auto petname — \"claude-waiting (..."},
				{"missing name", "Name:    claude-waiting (fork)", ""},
				{"wrong name", "Name:    claude-waiting (fork)", "Name:    other fork"},
				{"name suffix", "Name:    claude-waiting (fork)", "Name:    claude-waiting (fork) pending"},
				{"name outside preview", "│ Name:    claude-waiting (fork)", "Name:    claude-waiting (fork) │"},
			}
			if spec.width == 80 {
				cases = append(cases, mutation{"unclean worktree", "Status:  clean", "Status:  checking..."})
			} else {
				cases = append(cases, []mutation{
					{"missing fixture output", "Claude Code synthetic fixture", ""},
					{"starting client", "Claude Code synthetic fixture", "Claude Code synthetic fixture\nStarting Claude session..."},
				}...)
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					pane := strings.Replace(golden, tc.old, tc.replacement, 1)
					if pane == golden {
						t.Fatalf("fixture mutation %q did not apply", tc.name)
					}
					if forkSettled(pane, spec.width) {
						t.Fatal("unsettled fork frame accepted")
					}
				})
			}
		})
	}
}

func TestGroupViewCursorDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name, pane, want string
		captured         bool
	}{
		{"scoped", "Agent Deck [alpha]\n📁 alpha\nPRIVATE-CANARY", "scoped_capture=ok scoped_header=true beta_present=false alpha_preview=true", true},
		{"unscoped", "Agent Deck\nbeta\nPRIVATE-CANARY", "scoped_capture=ok scoped_header=false beta_present=true alpha_preview=false", true},
		{"wrong selection", "Agent Deck [alpha]\n📁 backend", "scoped_capture=ok scoped_header=true beta_present=false alpha_preview=false", true},
		{"empty capture", "", "scoped_capture=ok scoped_header=false beta_present=false alpha_preview=false", true},
		{"capture failure", "Agent Deck [alpha]\nPRIVATE-CANARY", "scoped_capture=unavailable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := groupViewCursorDiagnostic(tc.pane, tc.captured); got != tc.want {
				t.Fatalf("diagnostic = %q, want closed state %q", got, tc.want)
			}
		})
	}
}
