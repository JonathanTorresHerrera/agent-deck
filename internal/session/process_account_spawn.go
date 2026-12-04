package session

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// The account check after a spawn. When Start, StartWithMessage, Restart,
// RestartWithEnv or RestartFresh spawns a Claude process, agent-deck asks that
// process which config dir it really got (ProbeProcessAccount) and keeps the
// verdict on the session. A definite mismatch is logged as a lifecycle event,
// and StartWithMessage types nothing into that session. Start and the restarts
// still return nil: their callers read the mismatch (ProcessAccountMismatch)
// and decide how to report it. The process is always left running.
//
// The check runs under the caller's switch lock, so no switch can replace the
// process while it is checked. The switch executors and their rollbacks start
// sessions themselves (startUnderSwitchLock, startWithMessageUnderSwitchLock).
// They check the process they spawn too, but only keep the verdict: what a
// switch reports is decided by its own checks, and a mismatch never fails it.
// A cross-harness target start is checked when its plan launches it with an
// account's config dir (crossHarnessPlanNamesAccount).

// processAccountSpawnWait is how long the check after a spawn waits for the
// new Claude process to show up in the pane.
const processAccountSpawnWait = 3 * time.Second

// ErrProcessAccountMismatch reports a Claude process that runs under another
// config dir than the one agent-deck launched it with. The process is left
// running.
var ErrProcessAccountMismatch = errors.New("process account mismatch")

// ProcessAccountMismatchError is ErrProcessAccountMismatch for one session:
// its id, title and the account its record names ("" for none), and the
// verdict that found it. Report says what to do about it.
type ProcessAccountMismatchError struct {
	SessionID string
	Title     string
	Account   string
	Verdict   ProcessAccountVerdict
}

func (e *ProcessAccountMismatchError) Error() string {
	return fmt.Sprintf("%v: %s", ErrProcessAccountMismatch, e.Report("", false))
}

func (e *ProcessAccountMismatchError) Unwrap() error { return ErrProcessAccountMismatch }

// Report says that the session is running, on which config dir, what its
// record says, and both ways out: stop it and start it again, or switch it.
// verb, when set, says what spawned the process ("started", "restarted").
// messageHeld adds that the session's message was not sent.
func (e *ProcessAccountMismatchError) Report(verb string, messageHeld bool) string {
	var b strings.Builder
	b.WriteString("session " + e.SessionID)
	if e.Title != "" {
		fmt.Fprintf(&b, " (%q)", e.Title)
	}
	b.WriteString(" ")
	if verb != "" {
		b.WriteString(verb + " and ")
	}
	b.WriteString("is running on " + e.Verdict.effectiveSeat() + ", but " + e.record())
	if messageHeld {
		b.WriteString(", so its message was not sent")
	}
	fmt.Fprintf(&b, ": stop it and start it again (agent-deck session stop %[1]s, then agent-deck session start %[1]s), or switch it %[2]s",
		e.SessionID, e.switchHint())
	return b.String()
}

// effectiveSeat names the config dir the process runs on, for Report.
func (v ProcessAccountVerdict) effectiveSeat() string {
	switch {
	case v.EffectiveSource == ProcessAccountEffectiveWindowsDefault || v.EffectiveConfigDir == "":
		return "the Windows default seat (no CLAUDE_CONFIG_DIR reached it)"
	case v.EffectiveSource == ProcessAccountEffectiveDefault:
		return fmt.Sprintf("the default seat %s (no CLAUDE_CONFIG_DIR; %s)", v.EffectiveConfigDir, accountsLabel(v.EffectiveAccounts))
	}
	return fmt.Sprintf("%s (%s)", v.EffectiveConfigDir, accountsLabel(v.EffectiveAccounts))
}

// record says which account the session's record names, and the dir
// agent-deck launched the process with, for Report.
func (e *ProcessAccountMismatchError) record() string {
	expected := e.Verdict.ExpectedConfigDir
	switch {
	case e.Account != "" && expected != "":
		return fmt.Sprintf("its record says account %s (agent-deck launched it with %s)", e.Account, expected)
	case e.Account != "":
		return "its record says account " + e.Account
	case expected != "":
		return fmt.Sprintf("its record names no account and agent-deck launched it with %s (%s)", expected, accountsLabel(e.Verdict.ExpectedAccounts))
	}
	return "its record names no account"
}

// switchHint is Report's second way out. It names the account the process
// runs on when that dir is exactly one configured account's, and not the one
// the record already names.
func (e *ProcessAccountMismatchError) switchHint() string {
	if accounts := e.Verdict.EffectiveAccounts; len(accounts) == 1 && accounts[0] != e.Account {
		return fmt.Sprintf("to the account it runs on (agent-deck session switch-account %s %s)", e.SessionID, accounts[0])
	}
	return fmt.Sprintf("to another account (agent-deck session switch-account %s <account>)", e.SessionID)
}

// crossHarnessPlanNamesAccount reports whether a cross-harness target plan
// launches its process with an account's config dir. Such a plan is bound to
// that account's configured dir (crossHarnessPlanMatchesConfig), the dir the
// check expects. A plan with no account exports no dir to hold the process to.
func crossHarnessPlanNamesAccount(plan *FreshTargetLaunchPlan) bool {
	return plan != nil && plan.Target.Account != "" && plan.TargetHome != ""
}

// ProcessAccount returns the verdict of the account check after the last spawn
// this Instance made through Start, StartWithMessage or a restart, or nil when
// there is none: no check yet, or a later start or restart that replaced the
// process without one. It is kept in memory only.
func (i *Instance) ProcessAccount() *ProcessAccountVerdict {
	return i.processAccount.Load()
}

// ProcessAccountMismatch returns a *ProcessAccountMismatchError when the check
// after the last spawn found the process running on another account, and nil
// otherwise: no check, a match, or a verdict that could not compare. Any
// goroutine may call it, but not with the session's lock (mu) held: it reads
// the title and the account under that lock.
func (i *Instance) ProcessAccountMismatch() error {
	v := i.processAccount.Load()
	if v == nil || !v.Mismatch() {
		return nil
	}
	return &ProcessAccountMismatchError{SessionID: i.ID, Title: i.GetTitleThreadSafe(), Account: i.GetAccountThreadSafe(), Verdict: *v}
}

// checkProcessAccountIfSpawned runs body, a start or restart body, and checks
// the process it spawned when it spawned one and succeeded. The check never
// changes body's result. bodySpawns changes only when body itself spawned: a
// body that finds the session spawned by another call while it waited for the
// locks returns nil and spawns nothing, and that process is not this call's to
// check.
func (i *Instance) checkProcessAccountIfSpawned(body func() error) error {
	spawns := i.bodySpawns.Load()
	if err := body(); err != nil {
		return err
	}
	if i.bodySpawns.Load() != spawns {
		_ = i.checkProcessAccountAfterSpawn()
	}
	return nil
}

// checkProcessAccountAfterSpawn checks the account of the process this call
// just spawned, keeps the verdict and logs a mismatch. It returns the mismatch
// error, or nil. It never stops the process.
func (i *Instance) checkProcessAccountAfterSpawn() error {
	v := processAccountProbe(i, processAccountSpawnWait)
	i.processAccount.Store(&v)
	if !v.Mismatch() {
		return nil
	}
	detail := v.Summary()
	sessionLog.Warn("process_account_mismatch", slog.String("instance_id", i.ID), slog.String("detail", detail))
	_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
		InstanceID: i.ID,
		Tool:       i.GetToolThreadSafe(),
		Action:     "process_account_mismatch",
		Source:     "process_account_probe",
		Reason:     detail,
	})
	return i.ProcessAccountMismatch()
}
