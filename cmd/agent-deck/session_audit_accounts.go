package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// handleSessionAuditAccounts lists every live Claude session whose record
// cannot name its seat (blank account) or whose exact transcript is not under
// its recorded account (WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 item 6).
//
// Strictly read-only: the registry is opened with SQLite mode=ro and
// query_only (no migrations, no WAL checkpoint), config is only parsed, and
// transcript homes are only listed — transcript contents are never read.
func handleSessionAuditAccounts(profile string, args []string) {
	fs := flag.NewFlagSet("session audit-accounts", flag.ExitOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	all := fs.Bool("all", false, "Also list sessions with no finding")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session audit-accounts [--json] [--all]")
		fmt.Println()
		fmt.Println("Read-only audit of live (non-archived) Claude sessions. Flags:")
		fmt.Println("  blank_account                 the record names no account; every reader resolves the seat itself")
		fmt.Println("  transcript_in_other_account   the exact transcript is under another account, not the recorded one")
		fmt.Println("  transcript_keyed_elsewhere    found in the recorded account, keyed to another dir (moved session)")
		fmt.Println("  transcript_ambiguous          two real exact-ID copies in the recorded account")
		fmt.Println("  account_unconfigured          the recorded account has no Claude config_dir")
		fmt.Println("  transcript_missing            no configured account holds the exact transcript")
		fmt.Println()
		fmt.Println("Nothing is written: the registry is opened read-only and transcripts are only listed.")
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
	}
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
