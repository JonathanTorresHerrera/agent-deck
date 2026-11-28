package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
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
}

// AuditClaudeSessionAccounts checks every non-archived Claude session for a
// blank account or a transcript that does not live under its recorded
// account. It only reads: config, the given rows, and directory listings.
func AuditClaudeSessionAccounts(instances []*Instance) []AccountAuditRow {
	cfg, _ := LoadUserConfig()
	index := buildClaudeTranscriptIndex(cfg)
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
				if foundOutside(row.FoundUnder, account) {
					row.Issues = append(row.Issues, AuditTranscriptInOtherAccount)
				} else {
					row.Issues = append(row.Issues, AuditTranscriptMissing)
				}
			}
		}
		rows = append(rows, row)
	}
	return rows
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
// project dir of every configured Claude account, keyed by file name.
func buildClaudeTranscriptIndex(cfg *UserConfig) map[string][]string {
	index := map[string][]string{}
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
			continue
		}
		for _, entry := range entries {
			dir := filepath.Join(projects, entry.Name())
			if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
				continue // symlinked bridges and files are never evidence
			}
			files, err := os.ReadDir(dir)
			if err != nil {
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
	return index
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
	return inst
}
