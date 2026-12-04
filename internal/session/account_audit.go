package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Account-audit issue labels (WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 item 6).
const (
	// AuditBlankAccount: the record names no account, so every reader resolves
	// the seat from its own environment (the root cause of the incident).
	AuditBlankAccount = "blank_account"
	// AuditAccountUnconfigured: the recorded account has no Claude config_dir.
	AuditAccountUnconfigured = "account_unconfigured"
	// AuditTranscriptInOtherAccount: the exact transcript is not under the
	// recorded account but is under another one.
	AuditTranscriptInOtherAccount = "transcript_in_other_account"
	// AuditTranscriptKeyedElsewhere: found by exact ID in the recorded account,
	// but not under the recorded working dir's key (a session that moved into a
	// worktree); the exact-ID scan finds it, the pre-fix preflight did not.
	AuditTranscriptKeyedElsewhere = "transcript_keyed_elsewhere"
	// AuditTranscriptAmbiguous: two real exact-ID copies in the recorded account.
	AuditTranscriptAmbiguous = "transcript_ambiguous"
	// AuditTranscriptMissing: no configured account holds the exact transcript.
	AuditTranscriptMissing = "transcript_missing"
	// AuditTranscriptUnreadable: the recorded account could not be inspected
	// (permission or I/O error), so whether it holds the transcript is unknown.
	AuditTranscriptUnreadable = "transcript_unreadable"
	// AuditTranscriptScanIncomplete: not found in any account the audit could
	// read, but some account's project dirs could not be read.
	AuditTranscriptScanIncomplete = "transcript_scan_incomplete"
	// AuditProcessAccountMismatch: the session's running Claude process got
	// another config dir than the one agent-deck launches it with.
	AuditProcessAccountMismatch = "process_account_mismatch"
	// AuditProcessAccountUnknown: the session is running, but its pane, its
	// Claude process or that process's environment could not be read, so its
	// config dir could not be compared; the row's process_account says why.
	AuditProcessAccountUnknown = "process_account_unknown"
)

// AccountAuditRow is one live Claude session's account health.
type AccountAuditRow struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	Group            string   `json:"group"`
	Path             string   `json:"path"`
	Account          string   `json:"account"`
	AccountConfigDir string   `json:"account_config_dir,omitempty"`
	ClaudeSessionID  string   `json:"claude_session_id,omitempty"`
	Issues           []string `json:"issues"`
	// AmbientConfigDir/AmbientSource: for a blank account, what THIS process
	// would resolve (another process may resolve differently — that is the bug).
	AmbientConfigDir string `json:"ambient_config_dir,omitempty"`
	AmbientSource    string `json:"ambient_source,omitempty"`
	// Transcript is the exact source the switch preflight would use.
	Transcript string `json:"transcript,omitempty"`
	// FoundUnder lists every configured account (and project dir) holding the
	// exact transcript, as "account <a> (projects/<dir>)".
	FoundUnder []string `json:"found_under,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	// ProcessAccount is what the session's running Claude process really got
	// (ProbeProcessAccount, without waiting for the process), as an observer
	// may state it (ObservedProcessAccount).
	ProcessAccount *ProcessAccountVerdict `json:"process_account,omitempty"`
}

// AuditClaudeSessionAccounts checks every non-archived Claude session for a
// blank account or a transcript that does not live under its recorded
// account. It only reads: config, the given rows, and directory listings.
func AuditClaudeSessionAccounts(instances []*Instance) ([]AccountAuditRow, error) {
	// A malformed config.toml falls back to defaults, which would report every
	// configured account as unconfigured. Say what is wrong instead. A missing
	// file is not an error.
	cfg, err := LoadUserConfig()
	if err != nil {
		return nil, fmt.Errorf("read config.toml: %w", err)
	}
	index, unreadable := buildClaudeTranscriptIndex(cfg)
	var rows []AccountAuditRow
	for _, inst := range instances {
		if inst == nil || inst.IsArchived() || !IsClaudeCompatible(inst.Tool) {
			continue
		}
		row := AccountAuditRow{ID: inst.ID, Title: inst.Title, Group: inst.GroupPath, Path: inst.ProjectPath,
			Account: inst.Account, ClaudeSessionID: inst.ClaudeSessionID, Issues: []string{}}
		hasSID := validateExactSessionID(inst.ClaudeSessionID) == nil
		if hasSID {
			row.FoundUnder = index[strings.TrimSpace(inst.ClaudeSessionID)+".jsonl"]
		}
		account := strings.TrimSpace(inst.Account)
		switch {
		case account == "":
			row.Issues = append(row.Issues, AuditBlankAccount)
			dir, source := GetClaudeConfigDirSourceForInstance(inst)
			row.AmbientConfigDir, row.AmbientSource = cleanConfigDir(dir), source
		case cfg == nil || cleanConfigDir(cfg.GetProfileClaudeConfigDir(account)) == "":
			row.Issues = append(row.Issues, AuditAccountUnconfigured)
		default:
			row.AccountConfigDir = cleanConfigDir(cfg.GetProfileClaudeConfigDir(account))
			if !hasSID || !inst.TranscriptIsResolvableLocally() {
				break
			}
			path, err := locateExactClaudeSource(inst)
			switch {
			case err == nil:
				row.Transcript = path
				if !claudeProjectKeysFor(inst.EffectiveWorkingDir())[filepath.Base(filepath.Dir(path))] {
					row.Issues = append(row.Issues, AuditTranscriptKeyedElsewhere)
				}
			case errors.Is(err, errAmbiguousClaudeSource):
				row.Issues = append(row.Issues, AuditTranscriptAmbiguous)
				row.Detail = err.Error()
			default:
				row.Detail = err.Error()
				switch {
				case !errors.Is(err, errNoExactContextArtifact) && !errors.Is(err, errUnsafeClaudeSource):
					// The recorded account could not be inspected: nothing is known.
					row.Issues = append(row.Issues, AuditTranscriptUnreadable)
				case foundOutside(row.FoundUnder, account):
					row.Issues = append(row.Issues, AuditTranscriptInOtherAccount)
				case len(unreadable) > 0:
					row.Issues = append(row.Issues, AuditTranscriptScanIncomplete)
					row.Detail += "; not inspected: " + strings.Join(unreadable, "; ")
				default:
					row.Issues = append(row.Issues, AuditTranscriptMissing)
				}
			}
		}
		auditProcessAccount(&row, inst)
		rows = append(rows, row)
	}
	return rows, nil
}

// auditProcessAccount asks the session's running process which config dir it
// really got, without waiting for one to appear. The audit did not start the
// session, so the verdict is the one an observer may state
// (ObservedProcessAccount). A mismatch is always flagged. An unknown verdict
// is flagged only where the session runs but the probe could not see into it
// (couldNotLook); any other reason is by design and adds no issue, and the
// row's process_account still gives it.
func auditProcessAccount(row *AccountAuditRow, inst *Instance) {
	v := ObservedProcessAccount(processAccountProbe(inst, 0))
	row.ProcessAccount = &v
	switch {
	case v.Mismatch():
		row.Issues = append(row.Issues, AuditProcessAccountMismatch)
	case !v.Known && couldNotLook[v.Reason]:
		row.Issues = append(row.Issues, AuditProcessAccountUnknown)
	}
}

// couldNotLook holds the reasons for an unknown verdict that the audit flags:
// the session runs, but its pane, its Claude process or that process's
// environment could not be read.
var couldNotLook = map[string]bool{
	ProcessAccountNoPane:            true,
	ProcessAccountNoClaudeProcess:   true,
	ProcessAccountEnvironUnreadable: true,
}

func foundOutside(locations []string, account string) bool {
	for _, loc := range locations {
		if accountOfLocation(loc) != account {
			return true
		}
	}
	return false
}

// buildClaudeTranscriptIndex lists, once, every <sid>.jsonl in every real
// project dir of every configured Claude account, keyed by file name. A dir
// that does not exist is empty; one that could not be read is returned in
// unreadable, so no caller mistakes it for "holds nothing".
func buildClaudeTranscriptIndex(cfg *UserConfig) (index map[string][]string, unreadable []string) {
	index = map[string][]string{}
	dirs := ConfiguredClaudeAccountDirs(cfg)
	accounts := make([]string, 0, len(dirs))
	for a := range dirs {
		accounts = append(accounts, a)
	}
	sort.Strings(accounts)
	for _, account := range accounts {
		projects := filepath.Join(dirs[account], "projects")
		entries, err := os.ReadDir(projects)
		if err != nil {
			if !absentPathErr(err) {
				unreadable = append(unreadable, err.Error())
			}
			continue
		}
		for _, entry := range entries {
			dir := filepath.Join(projects, entry.Name())
			info, err := os.Lstat(dir)
			if err != nil {
				if !absentPathErr(err) {
					unreadable = append(unreadable, err.Error())
				}
				continue
			}
			if !info.IsDir() {
				continue // symlinked bridges and files are never evidence
			}
			files, err := os.ReadDir(dir)
			if err != nil {
				if !absentPathErr(err) {
					unreadable = append(unreadable, err.Error())
				}
				continue
			}
			for _, f := range files {
				if !strings.HasSuffix(f.Name(), ".jsonl") || f.IsDir() || f.Type()&os.ModeSymlink != 0 {
					continue
				}
				index[f.Name()] = append(index[f.Name()], fmt.Sprintf("account %s (projects/%s)", account, entry.Name()))
			}
		}
	}
	return index, unreadable
}

// AuditInstanceFromRow builds the minimal Instance the audit needs from a row
// read through the read-only statedb API (no Storage, no migrations, no writes).
func AuditInstanceFromRow(r *statedb.InstanceRow) *Instance {
	if r == nil {
		return nil
	}
	inst := &Instance{ID: r.ID, Title: r.Title, ProjectPath: r.ProjectPath, GroupPath: r.GroupPath, Tool: r.Tool,
		Command: r.Command, Account: r.Account, Status: Status(r.Status)}
	if !r.ArchivedAt.IsZero() && r.ArchivedAt.Unix() > 0 {
		inst.ArchivedAt = r.ArchivedAt
	}
	inst.ClaudeSessionID = readToolDataString(r.ToolData, "claude_session_id")
	inst.MultiRepoEnabled = readToolDataBool(r.ToolData, "multi_repo_enabled")
	inst.MultiRepoTempDir = readToolDataString(r.ToolData, "multi_repo_temp_dir")
	inst.SSHHost = readToolDataString(r.ToolData, "ssh_host")
	inst.ClaudeTranscriptPath = ReadClaudeTranscriptPathFromToolData(r.ToolData)
	inst.ClaudeTranscriptCwd = ReadClaudeTranscriptCwdFromToolData(r.ToolData)
	// The process probe reads the pane on the session's own tmux server, and
	// cannot look inside a sandbox.
	inst.TmuxSocketName = r.TmuxSocketName
	if r.TmuxSession != "" {
		ts := tmux.ReconnectSessionLazy(r.TmuxSession, r.Title, r.ProjectPath, r.Command, statusToString(inst.Status))
		ts.SocketName = r.TmuxSocketName
		inst.tmuxSession = ts
	}
	var sandbox json.RawMessage
	readToolDataValue(r.ToolData, "sandbox", &sandbox)
	inst.Sandbox = decodeSandboxConfig(sandbox)
	return inst
}
