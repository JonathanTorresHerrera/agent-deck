package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const transcriptRecordSID = "a32e4c58-e70d-4bac-8c5f-9a7a168b8f5c"

// transcriptRecordFixture: an isolated profile, one Claude account (Aida2), and
// the distro spelling only (the host-spelling cases live in the exact-source tests).
func transcriptRecordFixture(t *testing.T) (*Storage, string) {
	t.Helper()
	_, storage := bootstrapDaemonProfile(t, "_test_transcript_record")
	home := os.Getenv("HOME")
	acct := filepath.Join(home, "accounts", "Aida2")
	if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"),
		[]byte(fmt.Sprintf("[profiles.Aida2.claude]\nconfig_dir = %q\n", acct)), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	prev := hostSpellingsEnabled
	hostSpellingsEnabled = func() bool { return false }
	t.Cleanup(func() { hostSpellingsEnabled = prev })
	return storage, acct
}

// fakeGitMain makes dir look like a main checkout (a real .git directory).
func fakeGitMain(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".git", "worktrees"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// fakeGitWorktree makes wt a linked worktree of main, the way `git worktree add`
// lays it out: wt/.git is a file naming main/.git/worktrees/<name>, whose
// commondir points back at main/.git.
func fakeGitWorktree(t *testing.T, main, wt, name, gitdirSpelling string) {
	t.Helper()
	admin := filepath.Join(main, ".git", "worktrees", name)
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if gitdirSpelling == "" {
		gitdirSpelling = admin
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gitdirSpelling+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeRecordTranscript(t *testing.T, acct, keyedCwd string) string {
	t.Helper()
	path := filepath.Join(acct, "projects", ConvertToClaudeDirName(keyedCwd), transcriptRecordSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"sessionId":"`+transcriptRecordSID+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func seedTranscriptRecordInstance(t *testing.T, storage *Storage, projectPath string) *Instance {
	t.Helper()
	inst := &Instance{ID: "inst-transcript-record", Title: "dashboard rework", ProjectPath: projectPath, GroupPath: DefaultGroupPath,
		Tool: "claude", Status: StatusWaiting, CreatedAt: time.Now(), Account: "Aida2", ClaudeSessionID: transcriptRecordSID}
	if err := storage.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return inst
}

func reloadTranscriptRecordInstance(t *testing.T, storage *Storage) *Instance {
	t.Helper()
	loaded, err := storage.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	for _, inst := range loaded {
		if inst.ID == "inst-transcript-record" {
			return inst
		}
	}
	t.Fatal("seeded instance disappeared")
	return nil
}

// The c5aa9b4d case: launched in the main checkout, moved into a sibling
// worktree, and Claude re-keyed its transcript there. Claude's own hook report
// is recorded, and the record keeps the worktree path so a restart resumes —
// and a switch finds the source — where the transcript actually is.
func TestRecordClaudeTranscriptLocation_KeepsTheWorktreePathClaudeKeyedTo(t *testing.T) {
	storage, acct := transcriptRecordFixture(t)
	home := os.Getenv("HOME")
	main := filepath.Join(home, "Dev_Projects", "hub")
	wt := filepath.Join(home, "Dev_Projects", "hub-wt-feature")
	fakeGitMain(t, main)
	fakeGitWorktree(t, main, wt, "hub-wt-feature", "")
	seedTranscriptRecordInstance(t, storage, main)
	transcript := writeRecordTranscript(t, acct, wt)

	res, err := storage.RecordClaudeTranscriptLocation("inst-transcript-record", transcriptRecordSID, transcript, wt)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if !res.Recorded || res.MovedFrom != main {
		t.Fatalf("result = %+v, want recorded and moved from %s", res, main)
	}
	got := reloadTranscriptRecordInstance(t, storage)
	if got.ProjectPath != wt || got.ClaudeTranscriptPath != transcript || got.ClaudeTranscriptCwd != wt {
		t.Fatalf("record = path %q transcript %q cwd %q; want path %s, transcript %s, cwd %s",
			got.ProjectPath, got.ClaudeTranscriptPath, got.ClaudeTranscriptCwd, wt, transcript, wt)
	}
	if src, err := locateExactClaudeSource(got); err != nil || src != transcript {
		t.Fatalf("exact source after the record = %q, %v; want %s", src, err, transcript)
	}

	// The same report again changes nothing and writes nothing.
	again, err := storage.RecordClaudeTranscriptLocation("inst-transcript-record", transcriptRecordSID, transcript, wt)
	if err != nil || again.Recorded || again.MovedFrom != "" {
		t.Fatalf("repeat report = %+v, %v; want no-op", again, err)
	}
}

// A worktree of ANOTHER repository is not "this session in a worktree": the
// transcript location is recorded (it is Claude's report) but the path stays.
func TestRecordClaudeTranscriptLocation_NeverMovesIntoAnotherRepository(t *testing.T) {
	storage, acct := transcriptRecordFixture(t)
	home := os.Getenv("HOME")
	main := filepath.Join(home, "Dev_Projects", "hub")
	otherMain := filepath.Join(home, "Dev_Projects", "other")
	wt := filepath.Join(home, "Dev_Projects", "other-wt")
	fakeGitMain(t, main)
	fakeGitMain(t, otherMain)
	fakeGitWorktree(t, otherMain, wt, "other-wt", "")
	seedTranscriptRecordInstance(t, storage, main)
	transcript := writeRecordTranscript(t, acct, wt)

	res, err := storage.RecordClaudeTranscriptLocation("inst-transcript-record", transcriptRecordSID, transcript, wt)
	if err != nil || !res.Recorded || res.MovedFrom != "" {
		t.Fatalf("result = %+v, %v; want recorded without a move", res, err)
	}
	got := reloadTranscriptRecordInstance(t, storage)
	if got.ProjectPath != main || got.ClaudeTranscriptPath != transcript || got.ClaudeTranscriptCwd != wt {
		t.Fatalf("record = path %q transcript %q cwd %q", got.ProjectPath, got.ClaudeTranscriptPath, got.ClaudeTranscriptCwd)
	}
}

// The 9a79a6dc case: the session cd'd into .worktrees/x but Claude kept the
// transcript keyed to the main checkout. The path is recorded; the cwd is not
// the key, so it is neither recorded as one nor followed (#1729 stays intact).
func TestRecordClaudeTranscriptLocation_CwdThatIsNotTheKeyIsNotFollowed(t *testing.T) {
	storage, acct := transcriptRecordFixture(t)
	home := os.Getenv("HOME")
	main := filepath.Join(home, "Dev_Projects", "hub")
	sub := filepath.Join(main, ".worktrees", "flap-history")
	fakeGitMain(t, main)
	fakeGitWorktree(t, main, sub, "flap-history", "")
	seedTranscriptRecordInstance(t, storage, main)
	transcript := writeRecordTranscript(t, acct, main)

	res, err := storage.RecordClaudeTranscriptLocation("inst-transcript-record", transcriptRecordSID, transcript, sub)
	if err != nil || !res.Recorded || res.MovedFrom != "" {
		t.Fatalf("result = %+v, %v; want recorded without a move", res, err)
	}
	got := reloadTranscriptRecordInstance(t, storage)
	if got.ProjectPath != main || got.ClaudeTranscriptPath != transcript || got.ClaudeTranscriptCwd != "" {
		t.Fatalf("record = path %q transcript %q cwd %q; want main, the transcript, no keyed cwd", got.ProjectPath, got.ClaudeTranscriptPath, got.ClaudeTranscriptCwd)
	}
}

// Reports that are not this session's own transcript are ignored outright.
func TestRecordClaudeTranscriptLocation_IgnoresAnythingButThisConversation(t *testing.T) {
	storage, acct := transcriptRecordFixture(t)
	home := os.Getenv("HOME")
	main := filepath.Join(home, "Dev_Projects", "hub")
	fakeGitMain(t, main)
	seedTranscriptRecordInstance(t, storage, main)
	transcript := writeRecordTranscript(t, acct, main)
	otherSID := "11111111-2222-3333-4444-555555555555"
	otherFile := filepath.Join(filepath.Dir(transcript), otherSID+".jsonl")
	if err := os.WriteFile(otherFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ name, sid, path string }{
		{"another conversation (headless worker, subagent)", otherSID, otherFile},
		{"a file that is not this conversation", transcriptRecordSID, otherFile},
		{"a transcript that does not exist", transcriptRecordSID, filepath.Join(acct, "projects", "-nowhere", transcriptRecordSID+".jsonl")},
		{"a relative path", transcriptRecordSID, filepath.Join("projects", "x", transcriptRecordSID+".jsonl")},
	}
	for _, c := range cases {
		res, err := storage.RecordClaudeTranscriptLocation("inst-transcript-record", c.sid, c.path, main)
		if err != nil || res.Recorded {
			t.Errorf("%s: result %+v, %v; want ignored", c.name, res, err)
		}
	}
	if got := reloadTranscriptRecordInstance(t, storage); got.ClaudeTranscriptPath != "" || got.ProjectPath != main {
		t.Fatalf("ignored reports changed the record: transcript %q path %q", got.ClaudeTranscriptPath, got.ProjectPath)
	}
}

// claude.exe creates worktrees with Windows git, so the .git file names a
// D:/... gitdir; the WSL deck must read it as /mnt/d/....
func TestDistroPathFromHost(t *testing.T) {
	for in, want := range map[string]string{
		"D:/Dev_Projects/hub/.git/worktrees/x": "/mnt/d/Dev_Projects/hub/.git/worktrees/x",
		`D:\Dev_Projects\hub\.git`:             "/mnt/d/Dev_Projects/hub/.git",
		"c:/Users/x":                           "/mnt/c/Users/x",
		"/home/user/repo/.git":                 "/home/user/repo/.git",
		"../relative":                          "../relative",
	} {
		if got := distroPathFromHost(in); got != want {
			t.Errorf("distroPathFromHost(%q) = %q, want %q", in, got, want)
		}
	}
}
