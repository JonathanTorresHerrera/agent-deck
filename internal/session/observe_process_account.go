package session

// ObserveProcessAccount is for a process that observes a session it did not
// start, such as a keyed launch retry in the CLI. It looks once, without
// waiting, at which config dir the session's running Claude process got
// (ProbeProcessAccount), states that verdict as an observer may
// (ObservedProcessAccount), and keeps it on inst, so that the path that
// reports a spawn's verdict (ProcessAccountMismatch, then
// core.ProcessAccountFailure) reads it. It returns the verdict it kept.
//
// So an expected dir that came from this process's own CLAUDE_CONFIG_DIR,
// directly or as the account dir behind a worker scratch, is kept as unknown
// (ProcessAccountExpectedFromEnv): it says nothing about what the process that
// started the session exported, and the session reports no mismatch.
//
// Long-lived observers, such as the TUI and the account audit, must not call
// it: on their instances it would replace the verdict that a spawn kept. They
// apply the same shared rule, ObservedProcessAccount, to a verdict and keep
// nothing. It reads tmux and /proc, and never stops the process.
func ObserveProcessAccount(inst *Instance) ProcessAccountVerdict {
	v := ObservedProcessAccount(processAccountProbe(inst, 0))
	inst.processAccount.Store(&v)
	return v
}
