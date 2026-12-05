package ui

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Verdicts the stubbed probe hands back.
var (
	paMatch = session.ProcessAccountVerdict{
		Known: true, Match: true,
		ExpectedConfigDir: "/home/u/.claude-work", ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: "/home/u/.claude-work", EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"work"},
	}
	paMismatch = session.ProcessAccountVerdict{
		Known:             true,
		ExpectedConfigDir: "/home/u/.claude-work", ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: "/home/u/.claude-personal", EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"},
	}
)

const (
	paMatchLine    = "Process: work · verified"
	paMismatchLine = "Process: runs on personal, recorded work"
)

// paFromEnv is v with its expectation taken from CLAUDE_CONFIG_DIR in the TUI's
// own environment.
func paFromEnv(v session.ProcessAccountVerdict) session.ProcessAccountVerdict {
	v.ExpectedSource = "env"
	return v
}

// paScratchOver is v with its expectation a worker scratch whose account dir
// the resolver found through source, such as "account" or "env".
func paScratchOver(v session.ProcessAccountVerdict, source string) session.ProcessAccountVerdict {
	v.ExpectedSource = session.ClaudeConfigSourceWorkerScratch
	v.ExpectedAccountSource = source
	return v
}

func TestProcessAccountLine(t *testing.T) {
	unknown := func(reason string) session.ProcessAccountVerdict {
		return session.ProcessAccountVerdict{Reason: reason, ExpectedConfigDir: "/home/u/.claude-work", ExpectedSource: "account"}
	}
	cases := []struct {
		name string
		v    session.ProcessAccountVerdict
		text string
		tone processAccountTone
		show bool
	}{
		{"match", paMatch, "work · verified", processAccountToneNormal, true},
		{"match on two accounts", session.ProcessAccountVerdict{Known: true, Match: true,
			ExpectedConfigDir: "/home/u/.claude-shared", EffectiveConfigDir: "/home/u/.claude-shared",
			ExpectedAccounts: []string{"work", "team"}, EffectiveAccounts: []string{"work", "team"}},
			"work, team · verified", processAccountToneNormal, true},
		{"match, no configured account", session.ProcessAccountVerdict{Known: true, Match: true,
			ExpectedConfigDir: "/home/u/.claude", EffectiveConfigDir: "/home/u/.claude"},
			".claude · verified", processAccountToneNormal, true},
		{"mismatch", paMismatch, "runs on personal, recorded work", processAccountToneWarn, true},
		{"mismatch, no configured accounts", session.ProcessAccountVerdict{Known: true,
			ExpectedConfigDir: "/home/u/.claude-work", EffectiveConfigDir: "/home/u/.claude"},
			"runs on .claude, recorded .claude-work", processAccountToneWarn, true},
		// No CLAUDE_CONFIG_DIR reached a Windows Claude: the probe leaves its
		// dir empty, and which dir that Claude then uses is not seen.
		{"mismatch, no config dir passed to a Windows Claude", session.ProcessAccountVerdict{Known: true,
			ExpectedConfigDir: "/home/u/.claude-work", ExpectedAccounts: []string{"work"},
			EffectiveSource: session.ProcessAccountEffectiveWindowsDefault},
			"runs with no config dir passed, recorded work", processAccountToneWarn, true},
		// An empty dir on the recorded side names no default either.
		{"mismatch, no config dir recorded", session.ProcessAccountVerdict{Known: true,
			EffectiveConfigDir: "/home/u/.claude"},
			"runs on .claude, recorded no config dir", processAccountToneWarn, true},
		{"no pane", unknown(session.ProcessAccountNoPane), "not verified (pane not readable)", processAccountToneDim, true},
		{"no Claude process", unknown(session.ProcessAccountNoClaudeProcess), "not verified (no Claude process found)", processAccountToneDim, true},
		{"environment unreadable", unknown(session.ProcessAccountEnvironUnreadable), "not verified (process environment unreadable)", processAccountToneDim, true},
		{"worker scratch's account unknown", unknown(session.ProcessAccountScratchSourceUnknown),
			"not verified (worker scratch's account unknown)", processAccountToneDim, true},
		{"config dir passed to Windows untranslated", unknown(session.ProcessAccountWSLENVUntranslated),
			"not verified (config dir passed to Windows untranslated)", processAccountToneDim, true},
		{"config dir written the Windows way", unknown(session.ProcessAccountWindowsFormConfigDir),
			"not verified (config dir written the Windows way)", processAccountToneDim, true},
		{"config dir is relative", unknown(session.ProcessAccountRelativeConfigDir),
			"not verified (config dir is relative)", processAccountToneDim, true},
		// Given up at the probe's bound, or the pane's last look still out: the
		// pane may well exist, so the line does not say it could not be read.
		{"look that did not finish", unknown(session.ProcessAccountLookTimedOut),
			"not verified (check did not finish in time)", processAccountToneDim, true},
		{"not running", unknown(session.ProcessAccountNotRunning), "", processAccountToneNormal, false},
		{"ambient", unknown(session.ProcessAccountAmbient), "", processAccountToneNormal, false},
		{"a reason added later", unknown("some_new_reason"), "", processAccountToneNormal, false},
		// CLAUDE_CONFIG_DIR in the TUI's own environment says nothing about
		// what the process that started the session exported: no comparison,
		// so no line.
		{"match, expected from the TUI's env", paFromEnv(paMatch), "", processAccountToneNormal, false},
		{"mismatch, expected from the TUI's env", paFromEnv(paMismatch), "", processAccountToneNormal, false},
		// An unknown result keeps its own reason.
		{"no pane, expected from the TUI's env", paFromEnv(unknown(session.ProcessAccountNoPane)),
			"not verified (pane not readable)", processAccountToneDim, true},
		// A worker scratch whose account dir came from that variable says no
		// more: no line either. One whose dir came from the account keeps it.
		{"match, worker scratch over the TUI's env", paScratchOver(paMatch, "env"), "", processAccountToneNormal, false},
		{"mismatch, worker scratch over the TUI's env", paScratchOver(paMismatch, "env"), "", processAccountToneNormal, false},
		{"match, worker scratch over its account", paScratchOver(paMatch, "account"), "work · verified", processAccountToneNormal, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, tone, show := processAccountLine(tc.v)
			if text != tc.text || tone != tc.tone || show != tc.show {
				t.Fatalf("processAccountLine = (%q, %d, %v), want (%q, %d, %v)", text, tone, show, tc.text, tc.tone, tc.show)
			}
		})
	}
}

// A reason session.ProcessAccountUnverified gains later, before the line has
// wording for it, still shows: as itself.
func TestProcessAccountUnverifiedText_NamesAReasonWithoutWording(t *testing.T) {
	if got, want := processAccountUnverifiedText("some_new_reason"), "not verified (some_new_reason)"; got != want {
		t.Fatalf("processAccountUnverifiedText = %q, want %q", got, want)
	}
}

// paStubFunc swaps the preview's probe for answer, which gets the session the
// probe was prepared for and the 1-based number of the call. A call counts when
// the command runs the probe. It returns the call count.
func paStubFunc(t *testing.T, answer func(inst *session.Instance, call int32) session.ProcessAccountVerdict) *atomic.Int32 {
	t.Helper()
	calls := new(atomic.Int32)
	prev := prepareProcessAccountProbe
	prepareProcessAccountProbe = func(inst *session.Instance) func() session.ProcessAccountVerdict {
		return func() session.ProcessAccountVerdict { return answer(inst, calls.Add(1)) }
	}
	t.Cleanup(func() { prepareProcessAccountProbe = prev })
	return calls
}

// paStub swaps the preview's probe for one that answers from verdicts, by
// session ID.
func paStub(t *testing.T, verdicts map[string]session.ProcessAccountVerdict) *atomic.Int32 {
	t.Helper()
	return paStubFunc(t, func(inst *session.Instance, _ int32) session.ProcessAccountVerdict {
		return verdicts[inst.ID]
	})
}

// paInstance is a local Claude session, the kind the preview probes.
func paInstance(t *testing.T, title string) *session.Instance {
	t.Helper()
	inst := session.NewInstanceWithTool(title, t.TempDir(), "claude")
	inst.Status = session.StatusIdle
	return inst
}

// paHome lists insts with the first selected. It is built on tickHome, so a
// real tickMsg does no unrelated background work.
func paHome(t *testing.T, insts ...*session.Instance) *Home {
	t.Helper()
	h := tickHome(t)
	// No update check is due, so a tick schedules none and the tests use no
	// network and no update cache.
	h.lastUpdateCheck = time.Now()
	h.width, h.height = 120, 40
	h.instancesMu.Lock()
	h.instances = insts
	for _, inst := range insts {
		h.instanceByID[inst.ID] = inst
	}
	h.instancesMu.Unlock()
	h.groupTree = session.NewGroupTree(insts)
	h.rebuildFlatItems()
	paSelect(t, h, insts[0].ID)
	return h
}

func paSelect(t *testing.T, h *Home, id string) {
	t.Helper()
	for i, item := range h.flatItems {
		if item.Type == session.ItemTypeSession && item.Session != nil && item.Session.ID == id {
			h.cursor = i
			return
		}
	}
	t.Fatalf("session %s is not in the list", id)
}

// paSettle delivers the debounced preview message for id, as the debounce
// does once the cursor rests on the row, and returns Update's command. The
// preview capture and the analytics parse count as already running, so the
// command holds only what the Process line adds.
func paSettle(t *testing.T, h *Home, id string) tea.Cmd {
	t.Helper()
	h.previewDebounceMu.Lock()
	h.pendingPreviewKey = id
	h.previewDebounceMu.Unlock()
	h.previewCacheMu.Lock()
	h.previewFetchingID = id
	h.previewCacheMu.Unlock()
	h.analyticsFetchingID = id
	_, cmd := h.Update(previewDebounceMsg{previewKey: id, sessionID: id, windowIndex: -1})
	return cmd
}

// paMsgs runs cmd, expanding batches, and returns the probe results among its
// messages. Only for commands that return at once, not a tick's batch.
func paMsgs(cmd tea.Cmd) []processAccountFetchedMsg {
	if cmd == nil {
		return nil
	}
	switch m := cmd().(type) {
	case tea.BatchMsg:
		var out []processAccountFetchedMsg
		for _, c := range m {
			out = append(out, paMsgs(c)...)
		}
		return out
	case processAccountFetchedMsg:
		return []processAccountFetchedMsg{m}
	}
	return nil
}

// paStore selects inst, settles the preview on it and hands the probe result
// to Update.
func paStore(t *testing.T, h *Home, inst *session.Instance) {
	t.Helper()
	paSelect(t, h, inst.ID)
	msgs := paMsgs(paSettle(t, h, inst.ID))
	if len(msgs) != 1 {
		t.Fatalf("settling on %q produced %d probe results, want 1", inst.Title, len(msgs))
	}
	h.Update(msgs[0])
}

// paLines is the selected session's preview as plain text, one entry per row.
func paLines(h *Home) []string {
	lines := strings.Split(ansi.Strip(h.renderPreviewPane(100, 60)), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	return lines
}

// paLine is the preview's Process line, or "" when it has none.
func paLine(h *Home) string {
	for _, l := range paLines(h) {
		if strings.HasPrefix(l, "Process: ") {
			return l
		}
	}
	return ""
}

// paProbing is the number of probes the Home is waiting on.
func paProbing(h *Home) int {
	h.processAccountMu.Lock()
	defer h.processAccountMu.Unlock()
	return len(h.processAccountInFlight)
}

// paCached reports whether a probe result is kept for id.
func paCached(h *Home, id string) bool {
	h.processAccountMu.Lock()
	defer h.processAccountMu.Unlock()
	_, ok := h.processAccountCache[id]
	return ok
}

func TestProcessAccountPreview_ShowsOnlyTheSelectedSessionsResult(t *testing.T) {
	a, b := paInstance(t, "alpha"), paInstance(t, "beta")
	calls := paStub(t, map[string]session.ProcessAccountVerdict{a.ID: paMatch, b.ID: paMismatch})
	h := paHome(t, a, b)
	if line := paLine(h); line != "" {
		t.Fatalf("before any probe result the preview shows %q", line)
	}
	paStore(t, h, a)
	if line := paLine(h); line != paMatchLine {
		t.Fatalf("alpha's preview shows %q, want %q", line, paMatchLine)
	}
	paSelect(t, h, b.ID)
	if line := paLine(h); line != "" {
		t.Fatalf("beta, not probed yet, shows %q", line)
	}
	paStore(t, h, b)
	if line := paLine(h); line != paMismatchLine {
		t.Fatalf("beta's preview shows %q, want %q", line, paMismatchLine)
	}
	paSelect(t, h, a.ID)
	if line := paLine(h); line != paMatchLine {
		t.Fatalf("back on alpha the preview shows %q, want %q", line, paMatchLine)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("probed %d times, want 2 (once per session)", n)
	}
}

func TestProcessAccountPreview_LineSitsUnderTheSeatBlock(t *testing.T) {
	inst := paInstance(t, "placed")
	paStub(t, map[string]session.ProcessAccountVerdict{inst.ID: paMatch})
	h := paHome(t, inst)
	paStore(t, h, inst)
	rowUnder := func(marker string) string {
		lines := paLines(h)
		for i, l := range lines {
			if strings.Contains(l, marker) && i+1 < len(lines) {
				return lines[i+1]
			}
		}
		return "(no row with " + marker + ")"
	}
	// The seat has no usage file: the line is the first under the header.
	if got := rowUnder("▾ Claude"); got != paMatchLine {
		t.Fatalf("row under the Claude header = %q, want %q", got, paMatchLine)
	}
	// With the seat's usage file it follows the last row of the seat block.
	inst.Account = "work"
	p54Seat(t, "work", `{"seat":"work","provider":"claude","plan":"Max",
	 "windows":[{"name":"five_hour","label":"5h","used_pct":10,"resets_at":"2099-01-01T00:00:00Z"}],
	 "usage_observed_at":"2026-11-09T20:18:00Z","checked_at":"2026-11-09T20:27:00Z"}`)
	if got := rowUnder("Checked: "); got != paMatchLine {
		t.Fatalf("row under the seat's Checked line = %q, want %q", got, paMatchLine)
	}
}

func TestProcessAccountPreview_NoProbeForSessionsItCannotVerify(t *testing.T) {
	t.Run("local Claude session (control)", func(t *testing.T) {
		inst := paInstance(t, "control")
		calls := paStub(t, nil)
		h := paHome(t, inst)
		if msgs := paMsgs(paSettle(t, h, inst.ID)); len(msgs) != 1 || calls.Load() != 1 {
			t.Fatalf("a local Claude session got %d probe results from %d calls, want 1 from 1", len(msgs), calls.Load())
		}
	})
	for _, tc := range []struct {
		name string
		edit func(*session.Instance)
	}{
		{"not Claude", func(i *session.Instance) { i.Tool = "shell" }},
		{"over SSH", func(i *session.Instance) { i.SSHHost = "remote-host" }},
		{"sandboxed", func(i *session.Instance) { i.Sandbox = &session.SandboxConfig{Enabled: true} }},
		{"stopped", func(i *session.Instance) { i.Status = session.StatusStopped }},
		{"error", func(i *session.Instance) { i.Status = session.StatusError }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := paInstance(t, "skipped")
			tc.edit(inst)
			calls := paStub(t, nil)
			h := paHome(t, inst)
			if msgs := paMsgs(paSettle(t, h, inst.ID)); len(msgs) != 0 || calls.Load() != 0 {
				t.Fatalf("settling probed it: %d results from %d calls", len(msgs), calls.Load())
			}
			h.Update(tickMsg(time.Now()))
			if n := paProbing(h); n != 0 {
				t.Fatalf("the tick started %d probe(s)", n)
			}
		})
	}
	t.Run("remote row", func(t *testing.T) {
		calls := paStub(t, nil)
		h := tickHome(t)
		h.width, h.height = 120, 40
		h.remoteSessions = map[string][]session.RemoteSessionInfo{
			"dev": {{ID: "remote-1", Title: "remote", Tool: "claude", Status: "idle"}},
		}
		h.rebuildFlatItems()
		found := false
		for i, item := range h.flatItems {
			if item.Type == session.ItemTypeRemoteSession {
				h.cursor, found = i, true
			}
		}
		if !found {
			t.Fatal("no remote row in the list")
		}
		h.Update(tickMsg(time.Now()))
		if n := paProbing(h); n != 0 || calls.Load() != 0 {
			t.Fatalf("a remote row started %d probe(s), %d calls", n, calls.Load())
		}
	})
}

// Moving the cursor over many rows restarts the preview debounce on each, so
// only the row the cursor stops on is probed.
func TestProcessAccountPreview_NavigationProbesOnlyTheRowItStopsOn(t *testing.T) {
	insts := make([]*session.Instance, 90)
	for i := range insts {
		insts[i] = paInstance(t, fmt.Sprintf("row-%02d", i))
	}
	calls := paStub(t, nil)
	h := paHome(t, insts...)
	for _, inst := range insts {
		paSelect(t, h, inst.ID)
		_ = h.fetchPreviewDebounced(inst.ID, -1)
	}
	last := insts[len(insts)-1]
	h.previewCacheMu.Lock()
	h.previewFetchingID = last.ID
	h.previewCacheMu.Unlock()
	h.analyticsFetchingID = last.ID
	// Every debounce timer fires; only the last one is still pending.
	var results []processAccountFetchedMsg
	for _, inst := range insts {
		_, cmd := h.Update(previewDebounceMsg{previewKey: inst.ID, sessionID: inst.ID, windowIndex: -1})
		results = append(results, paMsgs(cmd)...)
	}
	if len(results) != 1 || results[0].sessionID != last.ID || calls.Load() != 1 {
		t.Fatalf("after passing 90 rows: %d probe results from %d calls, want 1 for the last row", len(results), calls.Load())
	}
}

func TestProcessAccountPreview_TickReprobesAnExpiredResult(t *testing.T) {
	inst := paInstance(t, "ticked")
	calls := paStub(t, map[string]session.ProcessAccountVerdict{inst.ID: paMatch})
	h := paHome(t, inst)
	paStore(t, h, inst)
	stored := time.Now()

	h.Update(tickMsg(stored.Add(processAccountCacheTTL / 2)))
	if n := paProbing(h); n != 0 {
		t.Fatalf("a tick within the TTL started %d probe(s)", n)
	}
	expired := stored.Add(processAccountCacheTTL + time.Second)
	h.isNavigating, h.lastNavigationTime = true, time.Now()
	h.Update(tickMsg(expired))
	if n := paProbing(h); n != 0 {
		t.Fatalf("a tick while the cursor moves started %d probe(s)", n)
	}
	h.isNavigating = false
	_, cmd := h.Update(tickMsg(expired))
	msg, ok := runTickBatch[processAccountFetchedMsg](t, h, cmd)
	if !ok || calls.Load() != 2 {
		t.Fatalf("the tick after the TTL did not probe again (result %v, %d calls)", ok, calls.Load())
	}
	h.Update(msg)
	if line := paLine(h); line != paMatchLine {
		t.Fatalf("after the new probe the preview shows %q, want %q", line, paMatchLine)
	}
}

func TestProcessAccountPreview_LifecycleMessagesDropTheResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  func(*session.Instance) tea.Msg
	}{
		{"restarted", func(i *session.Instance) tea.Msg { return sessionRestartedMsg{sessionID: i.ID} }},
		{"restart failed", func(i *session.Instance) tea.Msg {
			return sessionRestartedMsg{sessionID: i.ID, err: errors.New("restart failed")}
		}},
		{"restarted for MCP changes", func(i *session.Instance) tea.Msg { return mcpRestartedMsg{session: i} }},
		{"account switched", func(i *session.Instance) tea.Msg { return accountSwitchedMsg{sessionID: i.ID} }},
		{"stopped", func(i *session.Instance) tea.Msg { return sessionClosedMsg{sessionID: i.ID} }},
		{"archived", func(i *session.Instance) tea.Msg { return sessionArchivedMsg{sessionID: i.ID} }},
		{"restored", func(i *session.Instance) tea.Msg { return sessionRestoredMsg{instance: i} }},
		{"deleted", func(i *session.Instance) tea.Msg { return sessionDeletedMsg{deletedID: i.ID} }},
		{"worktree finished", func(i *session.Instance) tea.Msg { return worktreeFinishResultMsg{sessionID: i.ID} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := paInstance(t, "lifecycle")
			paStub(t, map[string]session.ProcessAccountVerdict{inst.ID: paMatch})
			h := paHome(t, inst)
			paStore(t, h, inst)
			if !paCached(h, inst.ID) {
				t.Fatal("no result kept before the lifecycle message")
			}
			h.Update(tc.msg(inst))
			if paCached(h, inst.ID) {
				t.Fatalf("the result outlived %q", tc.name)
			}
		})
	}
}

// A probe still running when the process is replaced answers for the old
// process: its result is dropped, and the tick probes the new one at once.
func TestProcessAccountPreview_ResultOfAProbeFromBeforeARestartIsDropped(t *testing.T) {
	inst := paInstance(t, "restarted")
	calls := paStubFunc(t, func(_ *session.Instance, call int32) session.ProcessAccountVerdict {
		if call == 1 {
			return paMismatch // the process the restart replaced
		}
		return paMatch
	})
	h := paHome(t, inst)
	cmd := paSettle(t, h, inst.ID)
	if cmd == nil {
		t.Fatal("settling on a local Claude session started no probe")
	}
	h.Update(sessionRestartedMsg{sessionID: inst.ID})
	for _, msg := range paMsgs(cmd) {
		h.Update(msg)
	}
	if line := paLine(h); line != "" {
		t.Fatalf("the probe of the replaced process drew %q", line)
	}
	_, tickCmd := h.Update(tickMsg(time.Now()))
	msg, ok := runTickBatch[processAccountFetchedMsg](t, h, tickCmd)
	if !ok {
		t.Fatal("the tick did not probe the restarted session")
	}
	h.Update(msg)
	if line := paLine(h); line != paMatchLine || calls.Load() != 2 {
		t.Fatalf("after the new probe: %q from %d calls, want %q from 2", line, calls.Load(), paMatchLine)
	}
}

// The edit dialog saves its fields into the session's record without a
// restart when they apply live, and the probe resolves what the process is
// held to from that record: a "conductor-<name>" title, for one, selects that
// conductor's config dir. The process keeps the dir it was started with, so
// the result kept from before the edit and a probe dispatched before it both
// answer for the old record. The save drops the one and disowns the other,
// also when a later field fails and the save stops with the title written.
func TestProcessAccountPreview_EditDialogSaveDropsTheResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		// plugins, when set, is typed into the Plugins field, which the
		// dialog offers once a plugin catalog is configured. It names no
		// plugin in the catalog, so that write fails after the title's: the
		// save stops with the title written and the dialog open.
		plugins string
	}{
		{name: "saved"},
		{name: "a later field fails", plugins: "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fails := tc.plugins != ""
			if fails {
				withPluginCatalog(t, "[plugins.octopus]\nname = \"octopus\"\nsource = \"nyldn/claude-octopus\"\n")
			}
			inst := paInstance(t, "conductor-ops")
			paStub(t, map[string]session.ProcessAccountVerdict{inst.ID: paMatch})
			h := paHome(t, inst)
			paStore(t, h, inst)
			stored := time.Now()
			// The kept result has expired, so the tick probes again. That
			// probe is still running when the edit is saved.
			_, cmd := h.Update(tickMsg(stored.Add(processAccountCacheTTL + time.Second)))
			running, ok := runTickBatch[processAccountFetchedMsg](t, h, cmd)
			if line := paLine(h); !ok || line != paMatchLine {
				t.Fatalf("before the edit: probe running %v, the preview shows %q, want %q", ok, line, paMatchLine)
			}

			h.editSessionDialog.SetSize(h.width, h.height)
			h.editSessionDialog.Show(inst)
			for i := range h.editSessionDialog.fields {
				f := &h.editSessionDialog.fields[i]
				switch f.key {
				case session.FieldTitle:
					f.input.SetValue("ops")
				case session.FieldPlugins:
					f.input.SetValue(tc.plugins)
				}
			}
			_, cmd = h.handleEditSessionDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
			title, open := inst.GetTitleThreadSafe(), h.editSessionDialog.IsVisible()
			if title != "ops" || cmd != nil || open != fails {
				t.Fatalf("the save did not go as set up: title %q, command returned %v, dialog open %v (%q)",
					title, cmd != nil, open, h.editSessionDialog.validationErr)
			}
			paSelect(t, h, inst.ID)
			if line := paLine(h); paCached(h, inst.ID) || line != "" {
				t.Errorf("after the edit the result from before it is kept (%v) and the preview shows %q",
					paCached(h, inst.ID), line)
			}
			h.Update(running)
			if line := paLine(h); paCached(h, inst.ID) || line != "" {
				t.Errorf("the probe dispatched before the edit was stored (%v) and the preview shows %q",
					paCached(h, inst.ID), line)
			}
		})
	}
}

// Renaming a session from the rename dialog changes its title like the edit
// dialog does, and a "conductor-<name>" title selects that conductor's config
// dir, so the rename drops the kept result and disowns a probe dispatched
// before it, the same as the edit dialog's save.
func TestProcessAccountPreview_RenameDropsTheResult(t *testing.T) {
	inst := paInstance(t, "conductor-ops")
	paStub(t, map[string]session.ProcessAccountVerdict{inst.ID: paMatch})
	h := paHome(t, inst)
	paStore(t, h, inst)
	stored := time.Now()
	// The kept result has expired, so the tick probes again. That probe is
	// still running when the session is renamed.
	_, cmd := h.Update(tickMsg(stored.Add(processAccountCacheTTL + time.Second)))
	running, ok := runTickBatch[processAccountFetchedMsg](t, h, cmd)
	if line := paLine(h); !ok || line != paMatchLine {
		t.Fatalf("before the rename: probe running %v, the preview shows %q, want %q", ok, line, paMatchLine)
	}

	h.groupDialog.ShowRenameSession(inst.ID, "conductor-ops")
	h.groupDialog.nameInput.SetValue("ops")
	_, _ = h.handleGroupDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	if title, open := inst.GetTitleThreadSafe(), h.groupDialog.IsVisible(); title != "ops" || open {
		t.Fatalf("the rename did not go as set up: title %q, dialog open %v (%q)", title, open, h.groupDialog.validationErr)
	}
	paSelect(t, h, inst.ID)
	if line := paLine(h); paCached(h, inst.ID) || line != "" {
		t.Errorf("after the rename the result from before it is kept (%v) and the preview shows %q",
			paCached(h, inst.ID), line)
	}
	h.Update(running)
	if line := paLine(h); paCached(h, inst.ID) || line != "" {
		t.Errorf("the probe dispatched before the rename was stored (%v) and the preview shows %q",
			paCached(h, inst.ID), line)
	}
}

// A result the line hides is kept like any other, so the tick does not probe
// the selected session again until that result expires.
func TestProcessAccountPreview_HiddenResultIsNotProbedAgainBeforeItExpires(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    session.ProcessAccountVerdict
	}{
		{"not running", session.ProcessAccountVerdict{Reason: session.ProcessAccountNotRunning}},
		{"ambient", session.ProcessAccountVerdict{Reason: session.ProcessAccountAmbient}},
		{"not Claude", session.ProcessAccountVerdict{Reason: session.ProcessAccountNotClaude}},
		{"expected from the TUI's env", paFromEnv(paMatch)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := paInstance(t, "hidden")
			calls := paStub(t, map[string]session.ProcessAccountVerdict{inst.ID: tc.v})
			h := paHome(t, inst)
			paStore(t, h, inst)
			stored := time.Now()
			if line := paLine(h); line != "" {
				t.Fatalf("the hidden result drew %q", line)
			}
			h.Update(tickMsg(stored.Add(processAccountCacheTTL - time.Second)))
			if n := paProbing(h); n != 0 || calls.Load() != 1 {
				t.Fatalf("a tick before the result expired probed again: %d running, %d calls", n, calls.Load())
			}
			_, cmd := h.Update(tickMsg(stored.Add(processAccountCacheTTL + time.Second)))
			if _, ok := runTickBatch[processAccountFetchedMsg](t, h, cmd); !ok || calls.Load() != 2 {
				t.Fatalf("the tick after the result expired did not probe again (%d calls)", calls.Load())
			}
		})
	}
}

// Update prepares the probe on the UI goroutine, where the session's fields are
// written. The command it returns only runs what was prepared.
func TestProcessAccountPreview_ProbeIsPreparedInUpdateAndRunByTheCommand(t *testing.T) {
	inst := paInstance(t, "prepared")
	var preparedFor *session.Instance
	var prepared, ran atomic.Int32
	prev := prepareProcessAccountProbe
	prepareProcessAccountProbe = func(got *session.Instance) func() session.ProcessAccountVerdict {
		prepared.Add(1)
		preparedFor = got
		return func() session.ProcessAccountVerdict {
			ran.Add(1)
			return paMatch
		}
	}
	t.Cleanup(func() { prepareProcessAccountProbe = prev })
	h := paHome(t, inst)
	cmd := paSettle(t, h, inst.ID)
	if prepared.Load() != 1 || preparedFor != inst || ran.Load() != 0 {
		t.Fatalf("when Update returned: prepared %d time(s), for the selected session %v, ran %d time(s); want 1, true, 0",
			prepared.Load(), preparedFor == inst, ran.Load())
	}
	if msgs := paMsgs(cmd); len(msgs) != 1 || prepared.Load() != 1 || ran.Load() != 1 {
		t.Fatalf("after the command ran: %d result(s), prepared %d time(s), ran %d time(s); want 1, 1, 1",
			len(msgs), prepared.Load(), ran.Load())
	}
}
