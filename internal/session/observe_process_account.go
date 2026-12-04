package session

// ObserveProcessAccount is for a process that observes a session it did not
// start, such as a keyed launch retry in the CLI. It looks once, without
// waiting, at which config dir the session's running Claude process got
// (ProbeProcessAccount), and keeps that verdict on inst, so that the path that
// reports a spawn's verdict (ProcessAccountMismatch, then
// core.ProcessAccountFailure) reads it. It returns the verdict it kept.
//
// As in the account audit, a verdict whose expected dir came from this
// process's own CLAUDE_CONFIG_DIR is kept as unknown
// (ProcessAccountExpectedFromEnv): that dir says nothing about what the
// process that started the session exported, so the session reports no
// mismatch.
//
// Long-lived observers, such as the TUI and the account audit, must not call
// it: on their instances it would replace the verdict that a spawn kept. They
// apply the same rule to a verdict and keep nothing. It reads tmux and /proc,
// and never stops the process.
func ObserveProcessAccount(inst *Instance) ProcessAccountVerdict {
	v := processAccountProbe(inst, 0)
	if v.Known && v.ExpectedSource == "env" {
		v.Known, v.Match, v.Reason = false, false, ProcessAccountExpectedFromEnv
	}
	inst.processAccount.Store(&v)
	return v
}
