package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const exactSourceSID = "a32e4c58-e70d-4bac-8c5f-9a7a168b8f5c"

// exactSourceFixture mirrors the live deck behind WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01:
// Claude runs as claude.exe, so transcripts are keyed by the Windows spelling of
// the cwd (D--Dev-Projects-...), the global default home is claude-2, and two
// other accounts exist.
func exactSourceFixture(t *testing.T) (aida2, claude2, claude5 string) {
	t.Helper()
	home := withTempHome(t)
	aida2 = filepath.Join(home, "accounts", "Aida2")
	claude2 = filepath.Join(home, "accounts", "claude-2")
	claude5 = filepath.Join(home, "accounts", "claude-5")
	writeConfig(t, home, fmt.Sprintf(`[claude]
config_dir = %q

[profiles.Aida2.claude]
config_dir = %q

[profiles.claude-2.claude]
config_dir = %q

[profiles.claude-5.claude]
config_dir = %q
`, claude2, aida2, claude2, claude5))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	prev := hostSpellingsEnabled
	hostSpellingsEnabled = func() bool { return true }
	t.Cleanup(func() { hostSpellingsEnabled = prev })
	return aida2, claude2, claude5
}

func writeExactTranscript(t *testing.T, configDir, projectDir string) string {
	t.Helper()
	path := filepath.Join(configDir, "projects", projectDir, exactSourceSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"sessionId":"`+exactSourceSID+`","type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exactSourceInstance(account string) *Instance {
	return &Instance{ID: "c5aa9b4d-1795891693", Title: "dashboard rework", Tool: "claude",
		ProjectPath: "/mnt/d/Dev_Projects/hub", GroupPath: "Aida", Account: account, ClaudeSessionID: exactSourceSID}
}

// A blank account must never be resolved by whichever ambient config dir the
// reading process happens to have. The incident: the rotator's process resolved
// claude-2 (JT's exhausted default seat) while the transcript lived under Aida2.
func TestLocateExactClaudeSource_BlankAccountIsLoud(t *testing.T) {
	aida2, claude2, _ := exactSourceFixture(t)
	writeExactTranscript(t, aida2, "D--Dev-Projects-hub")
	inst := exactSourceInstance("")

	path, err := locateExactClaudeSource(inst)
	if err == nil || path != "" {
		t.Fatalf("blank account: got path %q, err %v; want a loud refusal", path, err)
	}
	if !errors.Is(err, ErrClaudeSourceAccountBlank) {
		t.Fatalf("error %v does not wrap ErrClaudeSourceAccountBlank", err)
	}
	for _, want := range []string{"no recorded account", claude2, "global", "Aida2", "D--Dev-Projects-hub", "session set", inst.ID} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}

	// Still loud when the ambient guess happens to be right: the answer must not
	// depend on the reading process's environment.
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)
	ClearUserConfigCache()
	if _, err := locateExactClaudeSource(inst); !errors.Is(err, ErrClaudeSourceAccountBlank) {
		t.Fatalf("blank account with a matching ambient dir: got %v, want ErrClaudeSourceAccountBlank", err)
	}
	if _, err := ExportClaudeContext(inst, 0); !errors.Is(err, ErrClaudeSourceAccountBlank) {
		t.Fatalf("ExportClaudeContext on a blank account: got %v, want ErrClaudeSourceAccountBlank", err)
	}
}

// CodeRabbit on #31 (Minor): an unreadable project dir hid its copy of the
// exact transcript, so the scan returned the readable copy as the unambiguous
// source. An inspection failure other than "does not exist" must refuse.
func TestLocateExactClaudeSource_UnreadableProjectDirIsNotAbsence(t *testing.T) {
	aida2, _, _ := exactSourceFixture(t)
	writeExactTranscript(t, aida2, "D--Dev-Projects-hub-wt-a")
	locked := filepath.Dir(writeExactTranscript(t, aida2, "D--Dev-Projects-hub-wt-b"))
	lockDirForTest(t, locked)

	path, err := locateExactClaudeSource(exactSourceInstance("Aida2"))
	if err == nil {
		t.Fatalf("got %q although %s could not be inspected; want a refusal", path, locked)
	}
	if !strings.Contains(err.Error(), locked) || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("error %v should name %s and the permission error", err, locked)
	}
}

// CodeRabbit on #31 (Minor): for a blank-account session where several seats
// exist, the preview only warned while the switch itself refuses
// (ErrClaudeSourceAccountBlank). An account change must show the refusal up
// front; the same-account no-op stays a warning.
func TestPreviewSwitch_BlankAccountRefusesAnAccountChange(t *testing.T) {
	aida2, _, _ := exactSourceFixture(t)
	writeExactTranscript(t, aida2, "D--Dev-Projects-hub")
	inst := exactSourceInstance("")
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	preview := PreviewSwitch(cfg, inst, SwitchPreviewTarget{Account: "claude-5"})
	if preview.Refusal == nil || !strings.Contains(preview.Refusal.Message, "no recorded account") {
		t.Fatalf("account change for a blank-account session: refusal %+v, warnings %v; want a refusal", preview.Refusal, preview.Warnings)
	}
	if same := PreviewSwitch(cfg, inst, SwitchPreviewTarget{}); same.Refusal != nil {
		t.Fatalf("the same-account no-op was refused: %+v", same.Refusal)
	}
}

// An install with NO configured Claude accounts has exactly one Claude home:
// a blank account is not ambiguous there, so the only home is the source (the
// pre-change behavior every account-less install relies on, e.g. handoff).
func TestLocateExactClaudeSource_NoConfiguredAccountsUsesTheOnlyHome(t *testing.T) {
	home := withTempHome(t)
	only := filepath.Join(home, "only-claude-home")
	t.Setenv("CLAUDE_CONFIG_DIR", only)
	ClearUserConfigCache()
	prev := hostSpellingsEnabled
	hostSpellingsEnabled = func() bool { return true }
	t.Cleanup(func() { hostSpellingsEnabled = prev })
	want := writeExactTranscript(t, only, "D--Dev-Projects-hub")

	got, err := locateExactClaudeSource(exactSourceInstance(""))
	if err != nil || got != want {
		t.Fatalf("no accounts configured: got %q, %v; want the only home's transcript %q", got, err, want)
	}
}

// Review finding: a blank account resolved by [groups.*] (or [conductors.*])
// config_dir is TOML-scoped and outranks CLAUDE_CONFIG_DIR, so every reader
// lands on the same home. That is not the ambiguity the loud refusal is for.
func TestLocateExactClaudeSource_BlankAccountResolvedByGroupConfigIsDeterministic(t *testing.T) {
	home := withTempHome(t)
	aida2 := filepath.Join(home, "accounts", "Aida2")
	groupHome := filepath.Join(home, "group-claude-home")
	writeConfig(t, home, fmt.Sprintf("[profiles.Aida2.claude]\nconfig_dir = %q\n\n[groups.\"Aida\".claude]\nconfig_dir = %q\n", aida2, groupHome))
	// A reader whose environment points elsewhere must still get the group's home.
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)
	ClearUserConfigCache()
	prev := hostSpellingsEnabled
	hostSpellingsEnabled = func() bool { return true }
	t.Cleanup(func() { hostSpellingsEnabled = prev })
	want := writeExactTranscript(t, groupHome, "D--Dev-Projects-hub")

	got, err := locateExactClaudeSource(exactSourceInstance(""))
	if err != nil || got != want {
		t.Fatalf("group-resolved blank account: got %q, %v; want %q", got, err, want)
	}
}

// The session moved into a worktree and Claude re-keyed its transcript there
// (D--Dev-Projects-hub-wt-feature) while the deck still records the main
// checkout. The exact ID, inside the recorded account, is the evidence.
func TestLocateExactClaudeSource_FindsTheWorktreeKeyedTranscriptInTheRecordedAccount(t *testing.T) {
	aida2, _, _ := exactSourceFixture(t)
	want := writeExactTranscript(t, aida2, "D--Dev-Projects-hub-wt-feature")
	inst := exactSourceInstance("Aida2")

	got, err := locateExactClaudeSource(inst)
	if err != nil || got != want {
		t.Fatalf("worktree-keyed transcript: got %q, %v; want %q", got, err, want)
	}
	export, err := ExportClaudeContext(inst, 0)
	if err != nil {
		t.Fatalf("ExportClaudeContext: %v", err)
	}
	if export.Manifest.Artifact.Path != want || export.Manifest.Source.Account != "Aida2" {
		t.Fatalf("export manifest = %+v, want artifact %s under Aida2", export.Manifest, want)
	}
}

// No cross-account borrowing: the record says claude-5, the only copy is in
// Aida2. The error names the account, its config dir and every project dir
// searched, and says where the ID exists without using it.
func TestLocateExactClaudeSource_NeverBorrowsAnotherAccount(t *testing.T) {
	aida2, _, claude5 := exactSourceFixture(t)
	writeExactTranscript(t, aida2, "D--Dev-Projects-hub")
	if err := os.MkdirAll(filepath.Join(claude5, "projects", "D--Dev-Projects-other"), 0o700); err != nil {
		t.Fatal(err)
	}
	inst := exactSourceInstance("claude-5")

	path, err := locateExactClaudeSource(inst)
	if err == nil || path != "" {
		t.Fatalf("got path %q, err %v; want not found in claude-5", path, err)
	}
	if !errors.Is(err, errNoExactContextArtifact) {
		t.Fatalf("error %v does not wrap errNoExactContextArtifact", err)
	}
	for _, want := range []string{`account "claude-5"`, claude5, "-mnt-d-Dev-Projects-hub", "D--Dev-Projects-hub", "scanned 1 project dir", "not used", "Aida2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestLocateExactClaudeSource_AmbiguousExactIDIsRefused(t *testing.T) {
	aida2, _, _ := exactSourceFixture(t)
	writeExactTranscript(t, aida2, "D--Dev-Projects-hub-wt-one")
	writeExactTranscript(t, aida2, "D--Dev-Projects-hub-wt-two")
	inst := exactSourceInstance("Aida2")

	path, err := locateExactClaudeSource(inst)
	if err == nil || path != "" {
		t.Fatalf("two exact matches: got %q, %v; want an ambiguity refusal", path, err)
	}
	for _, want := range []string{"ambiguous", "D--Dev-Projects-hub-wt-one", "D--Dev-Projects-hub-wt-two"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// The account sync bridges spellings with junctions/symlinks. A symlinked
// project dir is never evidence and never a second match.
func TestLocateExactClaudeSource_SymlinkedProjectDirIsNeverEvidence(t *testing.T) {
	aida2, _, _ := exactSourceFixture(t)
	real := writeExactTranscript(t, aida2, "D--Dev-Projects-hub-wt-feature")
	if err := os.Symlink(filepath.Dir(real), filepath.Join(aida2, "projects", "-mnt-d-Dev-Projects-hub-wt-feature")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	inst := exactSourceInstance("Aida2")
	if got, err := locateExactClaudeSource(inst); err != nil || got != real {
		t.Fatalf("real dir plus bridge: got %q, %v; want %q", got, err, real)
	}

	// Only the bridge holds the transcript (its target is outside the account).
	elsewhere := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, exactSourceSID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(real)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(aida2, "projects", "-mnt-d-Dev-Projects-hub-wt-feature")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(aida2, "projects", "-mnt-d-Dev-Projects-hub-wt-feature")); err != nil {
		t.Fatal(err)
	}
	path, err := locateExactClaudeSource(inst)
	if err == nil || path != "" {
		t.Fatalf("bridge only: got %q, %v; want a refusal", path, err)
	}
	if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("bridge only: error %q should say the symlinked dir was skipped", err)
	}
}

// Claude's own hook report of where it writes the transcript beats a stale
// copy at the recorded path; a recorded path outside the account is ignored.
func TestLocateExactClaudeSource_RecordedTranscriptPathWinsInsideTheAccount(t *testing.T) {
	aida2, _, claude5 := exactSourceFixture(t)
	canonical := writeExactTranscript(t, aida2, "D--Dev-Projects-hub")
	live := writeExactTranscript(t, aida2, "D--Dev-Projects-hub-wt-feature")
	inst := exactSourceInstance("Aida2")

	// Without a record the canonical spelling stays the exact answer (unchanged behavior).
	if got, err := locateExactClaudeSource(inst); err != nil || got != canonical {
		t.Fatalf("no record: got %q, %v; want canonical %q", got, err, canonical)
	}
	inst.ClaudeTranscriptPath = live
	if got, err := locateExactClaudeSource(inst); err != nil || got != live {
		t.Fatalf("recorded: got %q, %v; want recorded %q", got, err, live)
	}
	inst.ClaudeTranscriptPath = writeExactTranscript(t, claude5, "D--Dev-Projects-hub-wt-feature")
	if got, err := locateExactClaudeSource(inst); err != nil || got != canonical {
		t.Fatalf("recorded path in another account: got %q, %v; want canonical %q (never borrowed)", got, err, canonical)
	}
}
