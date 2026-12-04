package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `session audit-accounts` asks each live Claude session's running process
// which config dir it really got, and --log appends one JSON line per checked
// session. The probe is stubbed: no process or tmux server is involved.
func TestSessionAuditAccountsChecksTheRunningProcessAndLogsIt(t *testing.T) {
	const profile = "process_audit_test"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("AGENTDECK_PROFILE", profile)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	work := filepath.Join(home, "accounts", "work")
	personal := filepath.Join(home, "accounts", "personal")
	configDir := filepath.Join(home, ".config", "agent-deck")
	for _, dir := range []string{work, personal, configDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config := fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n", work, personal)
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	seed := []*session.Instance{
		{ID: "moved-1", Title: "moved account", Tool: "claude", ProjectPath: home, GroupPath: "team", Account: "work", Status: session.StatusWaiting, CreatedAt: now},
		{ID: "lost-1", Title: "no claude", Tool: "claude", ProjectPath: home, GroupPath: "team", Account: "work", Status: session.StatusWaiting, CreatedAt: now},
		{ID: "ok-1", Title: "right account", Tool: "claude", ProjectPath: home, GroupPath: "team", Account: "work", Status: session.StatusWaiting, CreatedAt: now},
		{ID: "wslenv-1", Title: "untranslated dir", Tool: "claude", ProjectPath: home, GroupPath: "team", Account: "work", Status: session.StatusWaiting, CreatedAt: now},
		{ID: "remote-1", Title: "remote", Tool: "claude", ProjectPath: home, GroupPath: "team", Account: "work", Status: session.StatusWaiting, CreatedAt: now},
	}
	if err := storage.SaveWithGroups(seed, nil); err != nil {
		t.Fatal(err)
	}
	_ = storage.Close()

	restore := session.SetProcessAccountProbeForTest(func(inst *session.Instance, wait time.Duration) session.ProcessAccountVerdict {
		if wait != 0 {
			t.Errorf("audit probed %s with wait %v; it must not wait", inst.ID, wait)
		}
		switch inst.ID {
		case "moved-1":
			return session.ProcessAccountVerdict{Known: true, PID: 41, ExpectedConfigDir: work, ExpectedSource: "account",
				EffectiveConfigDir: personal, EffectiveSource: session.ProcessAccountEffectiveFromEnv}
		case "lost-1":
			return session.ProcessAccountVerdict{Reason: session.ProcessAccountNoClaudeProcess, ExpectedConfigDir: work, ExpectedSource: "account"}
		case "wslenv-1":
			// Unverified: the process got a dir it cannot be held to from here.
			return session.ProcessAccountVerdict{Reason: session.ProcessAccountWSLENVUntranslated, PID: 44, ExpectedConfigDir: work, ExpectedSource: "account"}
		case "remote-1":
			// By design: there is no way to look from here, so no issue.
			return session.ProcessAccountVerdict{Reason: session.ProcessAccountRemote, ExpectedConfigDir: work, ExpectedSource: "account"}
		default:
			return session.ProcessAccountVerdict{Known: true, Match: true, PID: 43, ExpectedConfigDir: work, ExpectedSource: "account",
				EffectiveConfigDir: work, EffectiveSource: session.ProcessAccountEffectiveFromEnv}
		}
	})
	t.Cleanup(restore)

	// --log appends: an earlier line stays.
	logPath := filepath.Join(home, "process-accounts.jsonl")
	if err := os.WriteFile(logPath, []byte(`{"earlier":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout := captureStdout(t, func() {
		handleSessionAuditAccounts(profile, []string{"--json", "--log", logPath})
	})
	var got struct {
		Checked  int                       `json:"checked"`
		Flagged  int                       `json:"flagged"`
		Sessions []session.AccountAuditRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("audit JSON: %v\n%s", err, stdout)
	}
	if got.Checked != 5 || got.Flagged != 3 || len(got.Sessions) != 3 {
		t.Fatalf("audit = checked %d flagged %d listed %d; want 5/3/3\n%s", got.Checked, got.Flagged, len(got.Sessions), stdout)
	}
	for _, row := range got.Sessions {
		switch row.ID {
		case "moved-1":
			if len(row.Issues) != 1 || row.Issues[0] != session.AuditProcessAccountMismatch || row.ProcessAccount == nil || row.ProcessAccount.EffectiveConfigDir != personal {
				t.Errorf("moved row = %+v", row)
			}
		case "lost-1":
			if len(row.Issues) != 1 || row.Issues[0] != session.AuditProcessAccountUnknown || row.ProcessAccount == nil || row.ProcessAccount.Reason != session.ProcessAccountNoClaudeProcess {
				t.Errorf("lost row = %+v", row)
			}
		case "wslenv-1":
			if len(row.Issues) != 1 || row.Issues[0] != session.AuditProcessAccountUnknown || row.ProcessAccount == nil || row.ProcessAccount.Reason != session.ProcessAccountWSLENVUntranslated {
				t.Errorf("wslenv row = %+v", row)
			}
		default:
			t.Errorf("unexpected flagged row %+v", row)
		}
	}

	f, err := os.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	type logLine struct {
		Time               string `json:"time"`
		SessionID          string `json:"session_id"`
		Account            string `json:"account"`
		ExpectedConfigDir  string `json:"expected_config_dir"`
		EffectiveConfigDir string `json:"effective_config_dir"`
		Verdict            string `json:"verdict"`
		Reason             string `json:"reason"`
	}
	var lines []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if len(lines) != 6 || lines[0] != `{"earlier":true}` {
		t.Fatalf("log lines = %q; want the earlier line and one line per checked session", lines)
	}
	bySession := map[string]logLine{}
	for _, raw := range lines[1:] {
		var l logLine
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatalf("log line %q: %v", raw, err)
		}
		if _, err := time.Parse(time.RFC3339Nano, l.Time); err != nil {
			t.Fatalf("log line %q: time: %v", raw, err)
		}
		bySession[l.SessionID] = l
	}
	if l := bySession["moved-1"]; l.Verdict != "mismatch" || l.Account != "work" || l.ExpectedConfigDir != work || l.EffectiveConfigDir != personal {
		t.Errorf("moved-1 log line = %+v", l)
	}
	if l := bySession["lost-1"]; l.Verdict != "unknown" || l.Reason != session.ProcessAccountNoClaudeProcess {
		t.Errorf("lost-1 log line = %+v", l)
	}
	if l := bySession["ok-1"]; l.Verdict != "match" || l.EffectiveConfigDir != work {
		t.Errorf("ok-1 log line = %+v", l)
	}
	// A session the audit does not flag still has its verdict logged.
	if l := bySession["remote-1"]; l.Verdict != "unknown" || l.Reason != session.ProcessAccountRemote || l.ExpectedConfigDir != work {
		t.Errorf("remote-1 log line = %+v", l)
	}
	if strings.Contains(strings.Join(lines, "\n"), "WSLENV") {
		t.Error("the log carries an environment value other than the config dirs")
	}
}
