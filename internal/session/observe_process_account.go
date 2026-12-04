package session

// ObserveProcessAccount looks once, without waiting, at which config dir the
// session's running Claude process got (ProbeProcessAccount), keeps that
// verdict on the session as the check after a spawn does, so that
// ProcessAccountMismatch reports it, and returns it. It is for a caller that
// hands back a session it did not spawn itself, such as a keyed launch retry.
//
// As in the account audit, a verdict whose expected dir came from this
// process's own CLAUDE_CONFIG_DIR is kept as unknown
// (ProcessAccountExpectedFromEnv): that dir says nothing about what the
// process that started the session exported. It reads tmux and /proc, and
// never stops the process.
func ObserveProcessAccount(inst *Instance) ProcessAccountVerdict {
	v := processAccountProbe(inst, 0)
	if v.Known && v.ExpectedSource == "env" {
		v.Known, v.Match, v.Reason = false, false, ProcessAccountExpectedFromEnv
	}
	inst.processAccount.Store(&v)
	return v
}
