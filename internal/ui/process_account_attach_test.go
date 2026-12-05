package ui

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Attaching syncs an unlocked title to the session's name in Claude, since
// Claude's /rename fires no hook. A "conductor-<name>" title selects that
// conductor's config dir, so the sync drops the kept result and disowns a probe
// dispatched before it, the same as a rename.
func TestProcessAccountPreview_AttachTitleSyncDropsTheResult(t *testing.T) {
	home := setXDGTestHome(t)
	// NewHome makes its database the global one when none is set: put the
	// global back before this test's home is removed.
	prevDB := statedb.GetGlobal()
	t.Cleanup(func() { statedb.SetGlobal(prevDB) })
	// Nothing runs the attach command, so the input hold it took over comes
	// back on its timer: keep that short, and wait for it so no later test
	// starts with the TUI's input held.
	prevHold := tuiInputPreHoldTimeout
	tuiInputPreHoldTimeout = 100 * time.Millisecond
	t.Cleanup(func() { tuiInputPreHoldTimeout = prevHold })
	t.Cleanup(func() {
		tuiWaitFor(t, "the unrun attach to give the input back", func() bool { return tuiInputHeld.Load() == 0 })
	})

	inst := paInstance(t, "conductor-ops")
	inst.ClaudeSessionID = "sid-attach-sync"
	seedIssue1607ClaudeName(t, home, inst.ClaudeSessionID, "ops")
	paStub(t, map[string]session.ProcessAccountVerdict{inst.ID: paMatch})
	h := paHome(t, inst)
	t.Cleanup(func() {
		if h.storage != nil {
			_ = h.storage.Close()
		}
	})
	paStore(t, h, inst)
	stored := time.Now()
	// The kept result has expired, so the tick probes again. That probe is
	// still running when the session is attached.
	_, cmd := h.Update(tickMsg(stored.Add(processAccountCacheTTL + time.Second)))
	running, ok := runTickBatch[processAccountFetchedMsg](t, h, cmd)
	if line := paLine(h); !ok || line != paMatchLine {
		t.Fatalf("before the attach: probe running %v, the preview shows %q, want %q", ok, line, paMatchLine)
	}

	attach := h.attachSession(inst)
	// The attach command's exit would clear this flag; it never runs here.
	h.isAttaching.Store(false)
	if title := inst.GetTitleThreadSafe(); attach == nil || title != "ops" {
		t.Fatalf("the title sync did not go as set up: title %q, attach command returned %v", title, attach != nil)
	}
	paSelect(t, h, inst.ID)
	if line := paLine(h); paCached(h, inst.ID) || line != "" {
		t.Errorf("after the title sync the result from before it is kept (%v) and the preview shows %q",
			paCached(h, inst.ID), line)
	}
	h.Update(running)
	if line := paLine(h); paCached(h, inst.ID) || line != "" {
		t.Errorf("the probe dispatched before the title sync was stored (%v) and the preview shows %q",
			paCached(h, inst.ID), line)
	}
}
