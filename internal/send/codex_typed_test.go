package send

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

const (
	typedInputBox = "• Done.\n\n› Ask Codex to do anything\n\n  gpt-5.5 high · ~/scratch\n"
	typedMessage  = "• Done.\n\n› run the tests\n\n  gpt-5.5 high · ~/scratch\n"
	typedTrust    = "Folder access\n\nTrust this folder? Codex can read, edit, and run files here.\n\n› 1. Trust and continue\n  2. Back\n\n  enter continue · esc back\n"
	typedApproval = "• Would you like to run the following command?\n\n  $ ls\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to go back\n"
	typedUpdate   = "  Update available · 0.161.0 → 0.171.0\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  enter continue · esc skip\n"
)

var errTypedCapture = errors.New("capture-pane failed")

// typedPane shows screens one look at a time, and keeps the last. An empty
// string is an empty screen, and "error" and "gone" are failed captures.
type typedPane struct {
	screens    []string
	afterEnter [][]string // the screens that follow each Enter
	keys       []string
}

func (p *typedPane) CapturePaneFresh() (string, error) {
	screen := p.screens[0]
	if len(p.screens) > 1 {
		p.screens = p.screens[1:]
	}
	switch screen {
	case "error":
		return "", errTypedCapture
	case "gone":
		return "", fmt.Errorf("failed to capture pane: %w", tmux.ErrCaptureGone)
	}
	return screen, nil
}

func (p *typedPane) SendNamedKey(key string) error { p.keys = append(p.keys, key); return nil }

func (p *typedPane) SendEnter() error {
	if len(p.afterEnter) > 0 {
		p.screens, p.afterEnter = p.afterEnter[0], p.afterEnter[1:]
	}
	return p.SendNamedKey("Enter")
}

func (p *typedPane) SendKeysAndEnterChecked(_ string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.keys = append(p.keys, "text")
	if ok, err := check(capture()); !ok {
		return err
	}
	return p.SendEnter()
}

func TestAwaitCodexInput(t *testing.T) {
	for name, tc := range map[string]struct {
		screens          []string
		wait             time.Duration
		delivery, reason string // empty: Codex is ready
		keys             string
	}{
		"input box":                       {screens: []string{typedInputBox}},
		"input box after an empty screen": {screens: []string{"", "", "", "", typedInputBox}, wait: 10 * time.Second},
		"input box, then a dialog":        {screens: []string{typedInputBox, typedInputBox, typedTrust}, wait: 10 * time.Second, delivery: "dialog_blocked", reason: CodexDialogTrust},
		"dialog that closes by itself":    {screens: []string{typedApproval, typedApproval, typedInputBox}, wait: 10 * time.Second},
		"approval prompt":                 {screens: []string{typedApproval}, wait: 10 * time.Second, delivery: "dialog_blocked", reason: CodexDialogApproval},
		"update prompt, skipped":          {screens: []string{typedUpdate, typedUpdate, typedUpdate, typedUpdate, typedInputBox}, wait: 10 * time.Second, keys: "Escape"},
		"empty screen":                    {screens: []string{""}, delivery: "not_ready", reason: "readiness_timeout"},
		"unreadable":                      {screens: []string{"error"}, delivery: "composer_blocked", reason: PaneUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pane := &typedPane{screens: tc.screens}
			err := AwaitCodexInput(pane, tc.wait, nil)
			if got := strings.Join(pane.keys, " "); got != tc.keys {
				t.Errorf("sent the keys %q, want %q", got, tc.keys)
			}
			if tc.delivery == "" {
				if err != nil {
					t.Errorf("err = %v, want Codex ready", err)
				}
				return
			}
			var stop *CodexStop
			if !errors.As(err, &stop) || stop.Delivery != tc.delivery || stop.ReasonCode != tc.reason {
				t.Errorf("err = %#v, want %s / %s", err, tc.delivery, tc.reason)
			}
		})
	}
}

// Waiting longer does not bring back a pane that is gone.
func TestAwaitCodexInput_GivesUpOnAPaneThatIsGone(t *testing.T) {
	start := time.Now()
	err := AwaitCodexInput(&typedPane{screens: []string{"gone"}}, time.Minute, nil)
	if !errors.Is(err, tmux.ErrCaptureGone) || time.Since(start) > 10*time.Second {
		t.Errorf("err = %v after %s, want ErrCaptureGone at once", err, time.Since(start))
	}
}

func TestSubmitToCodex(t *testing.T) {
	marker := strings.Replace(typedMessage, "run the tests", "[Pasted Content 2048 chars]", 1)
	for name, tc := range map[string]struct {
		screens    []string   // before the first Enter
		afterEnter [][]string // after each Enter
		submitted  bool
		enters     int
		reason     string
	}{
		"submitted":                         {[]string{typedInputBox, typedMessage}, [][]string{{typedInputBox}}, true, 1, ""},
		"submitted, asks for approval":      {[]string{typedInputBox, typedMessage}, [][]string{{typedApproval}}, true, 1, ""},
		"Enter dropped":                     {[]string{typedInputBox, typedMessage}, [][]string{{typedMessage}, {typedInputBox}}, true, 2, ""},
		"text drawn late, Enter dropped":    {[]string{typedInputBox}, [][]string{{typedInputBox, typedMessage}, {typedInputBox}}, true, 2, ""},
		"Enter dropped after a long paste":  {[]string{typedInputBox, marker}, [][]string{{marker}, {typedInputBox}}, true, 2, ""},
		"someone else's paste":              {[]string{marker}, [][]string{{marker}}, false, 1, ""},
		"blank screen":                      {[]string{typedInputBox, typedMessage}, [][]string{{""}}, false, 1, ""},
		"unreadable":                        {[]string{typedInputBox, typedMessage}, [][]string{{"error"}}, false, 1, ""},
		"held to the end":                   {[]string{typedInputBox, typedMessage}, [][]string{{typedMessage}, {typedMessage}}, false, 2, "typed_not_submitted"},
		"trust prompt after Enter":          {[]string{typedInputBox, typedMessage}, [][]string{{typedTrust}}, false, 1, CodexDialogTrust},
		"trust prompt before the 2nd Enter": {[]string{typedInputBox, typedMessage}, [][]string{{typedMessage, typedMessage, typedTrust}}, false, 1, CodexDialogTrust},
		"pane gone":                         {[]string{typedInputBox, typedMessage}, [][]string{{"gone"}}, false, 1, PaneUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pane := &typedPane{screens: tc.screens, afterEnter: tc.afterEnter}
			submitted, err := SubmitToCodex(pane, "run the tests", 150*time.Millisecond)
			want := "text" + strings.Repeat(" Enter", tc.enters)
			if got := strings.Join(pane.keys, " "); submitted != tc.submitted || got != want {
				t.Errorf("submitted = %v with the keys %q, want %v with %q", submitted, got, tc.submitted, want)
			}
			var stop *CodexStop
			switch errors.As(err, &stop); {
			case tc.reason == "" && err != nil:
				t.Errorf("err = %v", err)
			case tc.reason != "" && (stop == nil || stop.Delivery != "send_failed" || stop.ReasonCode != tc.reason):
				t.Errorf("err = %#v, want send_failed / %s", err, tc.reason)
			}
		})
	}
}
