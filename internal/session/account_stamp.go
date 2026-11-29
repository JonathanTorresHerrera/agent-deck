package session

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// AccountStamp reports how a new session's account was decided.
type AccountStamp struct {
	// Account is the account the session records; "" when none applies.
	Account string
	// Source is "explicit" when the caller named the account,
	// "resolved:<level>" when it was derived from the config dir the session
	// will run under (<level> is the resolver's label: conductor, group, env,
	// profile, global or default), and "" when no account applies.
	Source string
	// ConfigDir is the Claude config dir the session will run under.
	ConfigDir string
	// Warning explains why nothing was stamped when an account could not be
	// decided (unreadable config, a dir several accounts share). Stamping is a
	// record improvement, never a launch gate, so these do not fail creation.
	Warning string
}

// StampResolvedClaudeAccount records an account on a NEW Claude session that
// was created without one: the configured account whose
// [profiles.<name>.claude].config_dir is the dir the session will run under.
//
// WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01: a launch that named no account was
// written with account "" while Claude ran (and wrote its transcript) under a
// dir that came from the launching process's environment. Every later reader
// resolved the blank for itself — the rotator, the TUI and the switch
// preflight landed on the exhausted default seat — so the row and the process
// disagreed about the seat. Stamping the resolved account at creation keeps
// the row and the process in agreement.
//
// A config dir that is no configured account's home leaves the row blank
// (nothing is invented). A dir shared by several accounts, or a config that
// cannot be read, also leaves it blank, with a Warning: neither blocked a
// launch before, and guessing would be worse than a blank.
func StampResolvedClaudeAccount(inst *Instance) (AccountStamp, error) {
	if inst == nil {
		return AccountStamp{}, fmt.Errorf("session is nil")
	}
	account := strings.TrimSpace(inst.Account)
	if !IsClaudeCompatible(inst.Tool) {
		if account != "" {
			return AccountStamp{Account: account, Source: "explicit"}, nil
		}
		return AccountStamp{}, nil
	}
	dir, level := GetClaudeConfigDirSourceForInstance(inst)
	dir = cleanConfigDir(dir)
	if account != "" {
		return AccountStamp{Account: account, Source: "explicit", ConfigDir: dir}, nil
	}
	cfg, err := LoadUserConfig()
	if err != nil {
		return AccountStamp{ConfigDir: dir, Warning: fmt.Sprintf(
			"no account recorded: the account configuration could not be read (%v); pass --account to record one", err)}, nil
	}
	names := claudeAccountsWithConfigDir(cfg, dir)
	switch len(names) {
	case 0:
		return AccountStamp{ConfigDir: dir}, nil
	case 1:
		inst.Account = names[0]
		return AccountStamp{Account: names[0], Source: "resolved:" + level, ConfigDir: dir}, nil
	default:
		return AccountStamp{ConfigDir: dir, Warning: fmt.Sprintf(
			"no account recorded: Claude config dir %s (resolved from %s) is the config_dir of several accounts (%s); pass --account to choose one",
			dir, level, strings.Join(names, ", "))}, nil
	}
}

// claudeAccountsWithConfigDir lists, sorted, the configured accounts whose
// Claude config_dir is dir.
func claudeAccountsWithConfigDir(cfg *UserConfig, dir string) []string {
	if cfg == nil || dir == "" {
		return nil
	}
	var names []string
	for name := range cfg.Profiles {
		if own := cleanConfigDir(cfg.GetProfileClaudeConfigDir(name)); own != "" && sameConfigDir(own, dir) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// ConfiguredClaudeAccountDirs maps every configured account with a Claude
// config_dir to that dir (expanded and cleaned).
func ConfiguredClaudeAccountDirs(cfg *UserConfig) map[string]string {
	out := map[string]string{}
	if cfg == nil {
		return out
	}
	for name := range cfg.Profiles {
		if dir := cleanConfigDir(cfg.GetProfileClaudeConfigDir(name)); dir != "" {
			out[name] = dir
		}
	}
	return out
}

func cleanConfigDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	return filepath.Clean(ExpandPath(dir))
}

// sameConfigDir compares two cleaned config dirs, also through symlinks when
// both resolve, so a home reached by a link is still the same account.
func sameConfigDir(a, b string) bool {
	if a == b {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && filepath.Clean(ra) == filepath.Clean(rb)
}
