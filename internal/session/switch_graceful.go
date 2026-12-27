package session

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Switches must let the agent finish its own shutdown. In particular, killing
// a Claude pane skips SessionEnd hooks when Claude runs behind WSL interop.
// A source that is busy, has a draft, or has an unreadable composer is left
// running so the caller can retry without losing an in-flight turn.
const (
	switchIdleWait = 30 * time.Second
	switchExitWait = 30 * time.Second
	switchPoll     = 250 * time.Millisecond
)

type switchExitPane interface {
	CapturePaneFresh() (string, error)
	PanePID() (int, error)
	TypeCommandChecked(string, func(string) error, ...func(string) bool) error
	SendClaudeExitKeys() error
	SendNamedKey(string) error
	ForgetCachedExistence()
}

// switchWaitPane can also ask tmux whether the source still exists.
type switchWaitPane interface {
	switchExitPane
	ProbeExists() (bool, error)
}

type switchStopError struct {
	Cause             error
	ExitSubmitted     bool
	Terminated        bool
	TeardownConfirmed bool
}

func (e *switchStopError) Error() string { return e.Cause.Error() }
func (e *switchStopError) Unwrap() error { return e.Cause }

func switchStopFailure(err error, submitted, terminated bool) error {
	return &switchStopError{Cause: err, ExitSubmitted: submitted, Terminated: terminated}
}

var switchExitNow = time.Now
var switchExitSleep = time.Sleep
var switchExitAlive = func(pid int) bool {
	// A WSL Windows process can remain as an unreaped /init zombie after its
	// tmux pane has closed. kill(pid, 0) still succeeds for that defunct PID,
	// so a signal-only probe falsely times out a completed graceful exit.
	if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		for _, line := range strings.Split(string(status), "\n") {
			if !strings.HasPrefix(line, "State:") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) > 1 && (fields[1] == "Z" || fields[1] == "X") {
				return false
			}
			break
		}
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// switchSourcePane returns the pane of a session that a switch can stop, and
// the agent in it ("claude" or "codex").
func switchSourcePane(inst *Instance) (switchWaitPane, string, error) {
	if inst == nil {
		return nil, "", switchStopFailure(errors.New("switch source is nil"), false, false)
	}
	if !IsClaudeCompatible(inst.Tool) && !IsCodexCompatible(inst.Tool) {
		return nil, "", switchStopFailure(fmt.Errorf("graceful switch is unavailable for %q", inst.Tool), false, false)
	}
	if inst.exitToShellEnabled() && !inst.IsSandboxed() {
		return nil, "", switchStopFailure(errors.New("graceful switch requires exit_to_shell=false for this session; source left running"), false, false)
	}
	pane := inst.GetTmuxSession()
	if pane == nil {
		return nil, "", switchStopFailure(errors.New("switch source has no tmux pane"), false, false)
	}
	if IsClaudeCompatible(inst.Tool) {
		return pane, "claude", nil
	}
	return pane, "codex", nil
}

// gracefulSwitchWaitIdle waits until gracefulSwitchStop could ask the source to
// exit. A switch calls it before it copies the conversation, so a session that
// stays busy is never copied. It only looks at the screen. The stop deals with
// Claude's exit dialog and weekly-limit menu, after "staged" is saved.
//
// If the source stops by itself, there is nothing left to wait for. Only tmux
// saying that it's gone counts. tmux itself can fail too, for example when
// memory is low, while the source still runs.
func gracefulSwitchWaitIdle(inst *Instance) error {
	pane, tool, err := switchSource(inst)
	if err != nil {
		return err
	}
	if _, err = waitSwitchIdle(pane, tool, true); err == nil {
		return nil
	}
	if exists, probeErr := pane.ProbeExists(); probeErr == nil && !exists {
		pane.ForgetCachedExistence() // or the switch could still try to stop it
		return nil
	}
	return err
}

// switchSource lets tests give gracefulSwitchWaitIdle and gracefulSwitchStop
// their own pane.
var switchSource = switchSourcePane

func gracefulSwitchStop(inst *Instance) error {
	pane, tool, err := switchSource(inst)
	if err != nil {
		return err
	}
	notifyHarnessSwitchLifecycle(inst, "waiting_for_idle")
	if err := gracefulSwitchExit(pane, tool, func() error {
		// A session can enter a worktree at any time, so this is checked last.
		if tool == "claude" {
			if err := refuseInOwnWorktree(inst); err != nil {
				return err
			}
		}
		notifyHarnessSwitchLifecycle(inst, "stopping")
		// Freeze fast-death observers and discover MCP descendants while the
		// agent process still exists. KillAndWait reaps them after shutdown.
		inst.bumpSpawnGenAndBarrier()
		inst.discoverMCPChildrenFromPaneTree()
		return nil
	}); err != nil {
		return err
	}
	if err := inst.KillAndWait(); err != nil {
		return switchStopFailure(fmt.Errorf("teardown after source exit: %w", err), true, true)
	}
	return nil
}

func gracefulSwitchExit(pane switchExitPane, tool string, beforeExit func() error) error {
	pid, err := pane.PanePID()
	if err != nil {
		return switchStopFailure(fmt.Errorf("cannot identify switch source process: %w", err), false, false)
	}
	if pid <= 0 {
		return switchStopFailure(errors.New("cannot identify switch source process: invalid pane PID"), false, false)
	}
	exitDialogOpen, err := waitSwitchIdle(pane, tool, false)
	if err != nil {
		return err
	}
	if beforeExit != nil {
		if err := beforeExit(); err != nil {
			return switchStopFailure(err, false, false)
		}
	}
	if tool == "claude" {
		if exitDialogOpen {
			if err := confirmClaudeBackgroundExit(pane); err != nil {
				return switchStopFailure(fmt.Errorf("confirm existing Claude exit dialog: %w", err), false, false)
			}
		} else {
			// Claude's app:exit binding is Ctrl+D twice. This also works when
			// a usage limit prevents /exit from leaving the running TUI.
			raw, captureErr := pane.CapturePaneFresh()
			if captureErr != nil {
				return switchStopFailure(fmt.Errorf("cannot recheck switch source composer: %w", captureErr), false, false)
			}
			if ready, reason := switchComposerReady(raw, tool); !ready {
				return switchStopFailure(fmt.Errorf("source composer changed before exit keys (%s)", reason), false, false)
			}
			if err := pane.SendClaudeExitKeys(); err != nil {
				return switchStopFailure(fmt.Errorf("send agent exit keys: %w", err), false, false)
			}
		}
	} else if err := pane.TypeCommandChecked("/exit", func(raw string) error {
		draft, visible := send.CodexComposerDraft(raw, tmux.StripANSI)
		if !visible || draft != "/exit" || tmux.CodexTurnRunning(tmux.StripANSI(raw)) {
			return errors.New("source composer changed before /exit could be submitted")
		}
		return nil
	}, func(raw string) bool { return switchComposerDraft(raw, tool) == "/exit" }); err != nil {
		return switchStopFailure(fmt.Errorf("send agent exit command: %w", err), false, false)
	}
	deadline := switchExitNow().Add(switchExitWait)
	for switchExitAlive(pid) {
		if tool == "claude" && !exitDialogOpen {
			raw, captureErr := pane.CapturePaneFresh()
			if captureErr == nil {
				if _, open := claudeBackgroundExitSelection(raw); open {
					if err := confirmClaudeBackgroundExit(pane); err != nil {
						return switchStopFailure(fmt.Errorf("confirm Claude exit dialog: %w", err), true, false)
					}
					exitDialogOpen = true
				}
			}
		}
		if !switchExitNow().Before(deadline) {
			return switchStopFailure(fmt.Errorf("switch source did not exit within %s after exit request", switchExitWait), true, false)
		}
		switchExitSleep(switchPoll)
	}
	pane.ForgetCachedExistence()
	return nil
}

// waitSwitchIdle waits until the source's input box is empty, or Claude's exit
// dialog is open. It closes Claude's weekly-limit menu. With lookOnly it
// presses nothing, and that menu ends the wait too.
func waitSwitchIdle(pane switchExitPane, tool string, lookOnly bool) (exitDialogOpen bool, err error) {
	deadline := switchExitNow().Add(switchIdleWait)
	limitMenuClosed, limitMenu := false, ""
	for {
		raw, captureErr := pane.CapturePaneFresh()
		if captureErr != nil {
			return false, switchStopFailure(fmt.Errorf("cannot read switch source composer: %w", captureErr), false, false)
		}
		if tool == "claude" && ClaudeOwnershipDialog(raw) {
			return false, switchStopFailure(errors.New("Claude account choice required (dialog_open): open the session and check the signed-in account before switching again"), false, false)
		}
		ready, reason := switchComposerReady(raw, tool)
		if ready {
			return false, nil
		}
		if tool == "claude" && !limitMenuClosed {
			if _, open := claudeBackgroundExitSelection(raw); open {
				return true, nil
			}
			// An account at its weekly limit keeps this menu open, so its session
			// could never be moved to another account. Esc closes it without
			// choosing anything. It is pressed once, and only if two checks in a
			// row saw the same screen, so it can't land on one that only showed
			// the menu for a moment. After that, only an empty input box ends
			// the wait. Any dialog makes the switch fail.
			menu := claudeWeeklyLimitMenu(raw)
			if menu != "" && menu == limitMenu {
				if lookOnly {
					return false, nil
				}
				limitMenuClosed = true
				if err := pane.SendNamedKey("Escape"); err != nil {
					return false, switchStopFailure(fmt.Errorf("close the weekly-limit menu: %w", err), false, false)
				}
			}
			limitMenu = menu
		}
		if !switchExitNow().Before(deadline) {
			return false, switchStopFailure(fmt.Errorf("switch source did not become idle within %s (%s)", switchIdleWait, reason), false, false)
		}
		switchExitSleep(switchPoll)
	}
}

// claudeBackgroundExitSelection returns which option is selected in the dialog
// Claude shows before it exits with background work running, if that dialog
// has the keyboard. Only this exact dialog is safe to automate; other dialogs
// still block the switch.
//
// The dialog has the keyboard only while it is the last thing on screen, so
// from the bottom up it must be its footer, then its three options in order
// with one of them marked, and its title somewhere above them. Its text quoted
// higher up, with an input box, a status line or another dialog below it, is
// never answered: a key would go to whatever is below. Enter on a limit menu
// can spend money. Claude shortens the list of tasks so that the whole dialog
// fits on screen, so the title is looked for on the whole screen, however long
// the list. Claude doesn't always offer "Move to background and exit", and
// without it no option keeps the work, so that dialog isn't answered either.
func claudeBackgroundExitSelection(raw string) (int, bool) {
	var lines []string
	for _, line := range strings.Split(tmux.StripANSI(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	options := [...]string{"1. Exit and stop tasks", "2. Move to background and exit", "3. Stay"}
	first := len(lines) - 1 - len(options)
	if first < 1 || !isClaudeMenuFooter(lines[len(lines)-1]) {
		return 0, false
	}
	selected := 0
	for i, option := range options {
		line := lines[first+i]
		for _, marker := range []string{"> ", "❯ "} {
			if rest, ok := strings.CutPrefix(line, marker); ok {
				if selected != 0 {
					return 0, false
				}
				selected, line = i+1, strings.TrimSpace(rest)
				break
			}
		}
		if line != option {
			return 0, false
		}
	}
	if selected == 0 || !slices.Contains(lines[:first], "Background work is running") {
		return 0, false
	}
	return selected, true
}

// isClaudeMenuFooter reports whether row is the key hint below the options of
// one of Claude's menus. Claude writes it with capitals or without.
func isClaudeMenuFooter(row string) bool {
	return strings.EqualFold(row, "Enter to confirm · Esc to cancel")
}

// claudeWeeklyLimitMenu returns the screen's text, without blank lines, if it
// ends with exactly the menu Claude shows at its weekly limit, or "". From the
// bottom up, that is: its footer, its three options in order with one
// highlighted, its question, its border, and just above it the limit message
// with the same reset time as option 2. The message may be wrapped. One option
// spends money, so nothing may ever choose one: the only key this menu may get is
// Esc. Any other wording is another dialog.
func claudeWeeklyLimitMenu(raw string) string {
	var lines []string
	for _, line := range strings.Split(tmux.StripANSI(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	top := len(lines) - 5
	if top < 2 || strings.Trim(lines[top-1], "▔") != "" || lines[top] != "What do you want to do?" ||
		!isClaudeMenuFooter(lines[top+4]) {
		return ""
	}
	highlighted := 0
	var options [3]string
	for i := range options {
		options[i] = lines[top+1+i]
		for _, marker := range []string{"> ", "❯ "} {
			if rest, ok := strings.CutPrefix(options[i], marker); ok {
				highlighted++
				options[i] = strings.TrimSpace(rest)
				break
			}
		}
	}
	resumes, ok := strings.CutPrefix(options[1], "2. Wait here, then continue automatically at ")
	// The limit message must be the last message (⎿) or prompt (❯ or >) above the
	// menu. An older weekly-limit message can be just above another limit's menu.
	above := strings.Join(strings.Fields(strings.Join(lines[max(0, top-6):top-1], " ")), " ")
	last := above[max(0, strings.LastIndexAny(above, "⎿❯>")):]
	message, found := strings.CutPrefix(last, "⎿ You've hit your weekly limit · resets ")
	resets, _, zoned := strings.Cut(message, " (")
	// Near the reset, Claude leaves out the date. The message was shown first, so
	// only option 2 can be without it: "Dec 2, 12am", then "12am".
	sameTime := resets == resumes || strings.HasSuffix(resets, ", "+resumes)
	if highlighted != 1 || options[0] != "1. Stop and wait for limit to reset" || !ok || options[2] != "3. Switch to usage credits" ||
		!found || !zoned || !sameTime {
		return ""
	}
	return strings.Join(lines, "\n")
}

func confirmClaudeBackgroundExit(pane switchExitPane) error {
	raw, err := pane.CapturePaneFresh()
	if err != nil {
		return err
	}
	selected, ok := claudeBackgroundExitSelection(raw)
	if !ok {
		return errors.New("Claude background exit dialog changed")
	}
	if selected != 2 {
		key := "Down"
		if selected == 3 {
			key = "Up"
		}
		if err := pane.SendNamedKey(key); err != nil {
			return err
		}
		switchExitSleep(100 * time.Millisecond)
		raw, err = pane.CapturePaneFresh()
		if err != nil {
			return err
		}
		if selected, ok = claudeBackgroundExitSelection(raw); !ok || selected != 2 {
			return errors.New("Claude background exit option was not selected")
		}
	}
	return pane.SendNamedKey("Enter")
}

func switchComposerDraft(raw, tool string) string {
	if tool == "claude" {
		draft, visible := send.ComposerDraft(raw, tmux.StripANSI)
		if visible {
			return draft
		}
	} else if tool == "codex" {
		draft, visible := send.CodexComposerDraft(raw, tmux.StripANSI)
		if visible {
			return draft
		}
	}
	return ""
}

func switchComposerReady(raw, tool string) (bool, string) {
	if tool == "claude" {
		ready := send.ClaudeComposerReady(raw)
		return ready.Ready, ready.Code
	}
	if tool == "codex" {
		// A review modal can leave the old empty composer in the captured
		// background. It must be reviewed in Codex, never treated as readiness.
		rows := strings.Split(tmux.StripANSI(raw), "\n")
		if len(rows) > 40 {
			rows = rows[len(rows)-40:]
		}
		tail := strings.ToLower(strings.Join(rows, "\n"))
		if strings.Contains(tail, "hooks need review") && (strings.Contains(tail, "new or changed") || strings.Contains(tail, "review hooks")) {
			return false, "Codex hooks need review in this account home"
		}
		// Codex has its own prompt glyph and placeholder rules. A visible,
		// empty composer is necessary before submitting a slash command.
		draft, visible := send.CodexComposerDraft(raw, tmux.StripANSI)
		if !visible {
			return false, "no Codex composer"
		}
		if draft != "" {
			return false, "Codex composer holds a draft"
		}
		if tmux.CodexTurnRunning(tmux.StripANSI(raw)) {
			return false, "Codex turn is running"
		}
		return true, ""
	}
	return false, "unsupported tool"
}
