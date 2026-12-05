package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// handleSessionAuditAccounts lists every live Claude session whose record
// cannot name its seat (blank account) or whose exact transcript is not under
// its recorded account, and every running one whose Claude process got another
// config dir than the one agent-deck launches it with.
//
// Strictly read-only: the registry is opened with SQLite mode=ro and
// query_only (no migrations, no WAL checkpoint), config is only parsed,
// transcript homes are only listed — transcript contents are never read — and
// running processes are only looked at (tmux pane list, /proc). --log appends
// to its own file, and makes an existing one 0600 if its mode is broader.
func handleSessionAuditAccounts(profile string, args []string) {
	fs := flag.NewFlagSet("session audit-accounts", flag.ExitOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	all := fs.Bool("all", false, "Also list sessions with no finding")
	logPath := fs.String("log", "", "Append one JSON line per checked session to this file")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session audit-accounts [--json] [--all] [--log <path>]")
		fmt.Println()
		fmt.Println("Read-only audit of live (non-archived) Claude sessions. Flags:")
		fmt.Println("  blank_account                 the record names no account; every reader resolves the seat itself")
		fmt.Println("  transcript_in_other_account   the exact transcript is under another account, not the recorded one")
		fmt.Println("  transcript_keyed_elsewhere    found in the recorded account, keyed to another dir (moved session)")
		fmt.Println("  transcript_ambiguous          two real exact-ID copies in the recorded account")
		fmt.Println("  account_unconfigured          the recorded account has no Claude config_dir")
		fmt.Println("  transcript_missing            no configured account holds the exact transcript")
		fmt.Println("  process_account_mismatch      the running Claude process got another config dir than agent-deck launches it with")
		fmt.Println("  process_account_unknown       the session runs, but the config dir its Claude process got could not be verified")
		fmt.Println()
		fmt.Println("Nothing is written to the registry or to any session: the registry is opened read-only, transcripts")
		fmt.Println("are only listed and running processes are only looked at. --log appends to its own file.")
		fmt.Println()
		fmt.Println("--log creates a missing file with mode 0600. An existing regular file whose mode is broader than")
		fmt.Println("0600 is made 0600 before anything is appended, with a note on stderr; if that fails, the command")
		fmt.Println("fails. A path that is not a regular file (a pipe, a terminal) keeps its mode. /dev/stdout counts")
		fmt.Println("as what it points to: redirected to a regular file, that file is made 0600 too.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		os.Exit(1)
	}
	out := NewCLIOutput(*jsonOutput, false)

	instances, effectiveProfile, err := loadInstancesReadOnly(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		os.Exit(1)
	}
	rows, err := session.AuditClaudeSessionAccounts(instances)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		os.Exit(1)
	}
	if *logPath != "" {
		if err := appendProcessAccountLog(*logPath, rows, time.Now()); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			os.Exit(1)
		}
	}
	flagged := 0
	shown := make([]session.AccountAuditRow, 0, len(rows))
	for _, r := range rows {
		if len(r.Issues) > 0 {
			flagged++
		}
		if *all || len(r.Issues) > 0 {
			shown = append(shown, r)
		}
	}
	if *jsonOutput {
		out.Success("", map[string]interface{}{
			"profile":  effectiveProfile,
			"checked":  len(rows),
			"flagged":  flagged,
			"sessions": shown,
		})
		return
	}
	fmt.Printf("Checked %d live Claude session(s) in profile %s: %d flagged\n", len(rows), effectiveProfile, flagged)
	for _, r := range shown {
		issues := "ok"
		if len(r.Issues) > 0 {
			issues = strings.Join(r.Issues, ", ")
		}
		fmt.Printf("\n%s  %q  group=%s  account=%q  [%s]\n", r.ID, r.Title, r.Group, r.Account, issues)
		fmt.Printf("  path: %s\n", r.Path)
		if r.AmbientConfigDir != "" {
			fmt.Printf("  this process would resolve: %s (via %s)\n", r.AmbientConfigDir, r.AmbientSource)
		}
		if r.Transcript != "" {
			fmt.Printf("  exact source: %s\n", r.Transcript)
		}
		for _, loc := range r.FoundUnder {
			fmt.Printf("  transcript found under %s\n", loc)
		}
		if r.Detail != "" {
			fmt.Printf("  detail: %s\n", r.Detail)
		}
		if pa := r.ProcessAccount; pa != nil && pa.Reason != session.ProcessAccountNotRunning {
			fmt.Printf("  process: %s\n", pa.Summary())
		}
	}
}

// processAccountLogLine is one --log line: what one session's running Claude
// process really got, as the audit saw it.
type processAccountLogLine struct {
	Time               string `json:"time"`
	SessionID          string `json:"session_id"`
	Account            string `json:"account"`
	ExpectedConfigDir  string `json:"expected_config_dir"`
	EffectiveConfigDir string `json:"effective_config_dir"`
	EffectiveSource    string `json:"effective_source"`
	Verdict            string `json:"verdict"`
	Reason             string `json:"reason"`
}

// appendProcessAccountLog appends one JSON line per audited session to path:
// verdict match, mismatch or unknown (with the reason). Each line is one write
// to a file opened for appending, so runs never interleave inside a line.
//
// The lines name each session's account and config dirs, so the file is kept
// private: a missing one is created with mode 0600, and an existing regular
// file whose mode is broader than 0600 is made 0600 before anything is
// appended, with a note on stderr. If that fails, nothing is appended. A path
// that is not a regular file (a pipe, a terminal) keeps its mode. /dev/stdout
// counts as what it points to: redirected to a regular file, that file is made
// 0600 too.
func appendProcessAccountLog(path string, rows []session.AccountAuditRow, now time.Time) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open --log file: %w", err)
	}
	// The open file is checked and changed, not whatever path names by now.
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("check --log file: %w", err)
	}
	if perm := fi.Mode().Perm(); fi.Mode().IsRegular() && perm&^0o600 != 0 {
		if err := f.Chmod(0o600); err != nil {
			_ = f.Close()
			return fmt.Errorf("--log file has mode %04o and could not be made 0600: %w", perm, err)
		}
		fmt.Fprintf(os.Stderr, "Note: --log file %s had mode %04o; it is now 0600\n", path, perm)
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	for _, r := range rows {
		line := processAccountLogLine{Time: stamp, SessionID: r.ID, Account: r.Account, Verdict: "unknown"}
		if v := r.ProcessAccount; v != nil {
			line.ExpectedConfigDir, line.EffectiveConfigDir, line.EffectiveSource = v.ExpectedConfigDir, v.EffectiveConfigDir, v.EffectiveSource
			line.Reason = v.Reason
			switch {
			case v.Mismatch():
				line.Verdict = "mismatch"
			case v.Known:
				line.Verdict = "match"
			}
		}
		data, err := json.Marshal(line)
		if err != nil {
			_ = f.Close()
			return err
		}
		if _, err := f.Write(append(data, '\n')); err != nil {
			_ = f.Close()
			return fmt.Errorf("write --log file: %w", err)
		}
	}
	return f.Close()
}

// loadInstancesReadOnly reads the profile's registry through the read-only
// statedb API (no Storage: opening Storage can migrate and checkpoint).
func loadInstancesReadOnly(profile string) ([]*session.Instance, string, error) {
	effective, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, "", err
	}
	dir, err := session.GetProfileDir(effective)
	if err != nil {
		return nil, "", err
	}
	db, err := statedb.OpenReadOnlyLive(filepath.Join(dir, "state.db"))
	if err != nil {
		return nil, "", fmt.Errorf("open %s read-only: %w", filepath.Join(dir, "state.db"), err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.LoadInstances()
	if err != nil {
		return nil, "", fmt.Errorf("read sessions: %w", err)
	}
	instances := make([]*session.Instance, 0, len(rows))
	for _, r := range rows {
		instances = append(instances, session.AuditInstanceFromRow(r))
	}
	return instances, effective, nil
}
