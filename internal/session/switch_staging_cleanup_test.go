package session

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every failed switch kept its staged copy, a full copy of the conversation,
// for good. Once the failed journal is archived, nothing reads that copy again,
// so it is removed. That must never lose a conversation: only a copy this build
// made, and whose every byte the source still has, is removed.

// stagingSwitch is a session whose switch can fail after it staged its copy.
type stagingSwitch struct {
	f      *switchLeftoverFixture
	inst   *Instance
	target string
	source string                   // the transcript or rollout that is staged
	line   func(text string) string // a line the session can add to it
}

var stagingSwitches = map[string]func(*testing.T, string) stagingSwitch{
	"claude": func(t *testing.T, id string) stagingSwitch {
		f := newSwitchLeftoverFixture(t)
		source := f.transcript(t, "work", f.project)
		sidecar := filepath.Join(filepath.Dir(source), leftoverSID, "subagents", "agent-1.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(sidecar), 0o700))
		require.NoError(t, os.WriteFile(sidecar, []byte("subagent\n"), 0o600))
		return stagingSwitch{f: f, inst: f.claude(id, "work"), target: "personal", source: source,
			line: func(text string) string {
				return `{"sessionId":"` + leftoverSID + `","type":"assistant","message":"` + text + `"}` + "\n"
			}}
	},
	"codex": func(t *testing.T, id string) stagingSwitch {
		f := newSwitchLeftoverFixture(t)
		inst := f.codex(t, id)
		source := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "12", "01", "rollout-20261201-"+inst.CodexSessionID+".jsonl")
		return stagingSwitch{f: f, inst: inst, target: "work", source: source,
			line: func(text string) string {
				return `{"type":"event_msg","payload":{"type":"agent_message","message":"` + text + `"}}` + "\n"
			}}
	},
}

func (s stagingSwitch) run() error {
	_, err := SwitchAccount(s.f.cfg, s.inst, s.target, AccountSwitchOptions{NoRestart: true})
	return err
}

// write adds to the source, as its running session does.
func (s stagingSwitch) write(t *testing.T, text string) {
	t.Helper()
	file, err := os.OpenFile(s.source, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.WriteString(text)
	require.NoError(t, errors.Join(err, file.Close()))
}

// pad makes the source exactly size bytes long.
func (s stagingSwitch) pad(t *testing.T, size int) {
	t.Helper()
	info, err := os.Stat(s.source)
	require.NoError(t, err)
	s.write(t, s.line(strings.Repeat("p", size-int(info.Size())-len(s.line("")))))
}

// failAfterStaging runs a switch whose source never goes idle. It returns that
// switch's journal and its staged copy.
func (s stagingSwitch) failAfterStaging(t *testing.T) (path string, journal *switchJournal) {
	t.Helper()
	stop, running := nativeSwitchStop, s.f.running
	nativeSwitchStop = func(*Instance) error { return errors.New("switch source did not become idle") }
	s.f.running = true
	defer func() { nativeSwitchStop, s.f.running = stop, running }()

	require.ErrorContains(t, s.run(), "did not become idle")
	path = activeSwitchJournal(t, s.inst.ID)
	journal = loadedSwitchJournal(t, path)
	require.Equal(t, switchFailed, journal.State)
	require.FileExists(t, filepath.Join(journal.StageDir, filepath.Base(s.source)), "a failed switch keeps its copy until its journal is archived")
	return path, journal
}

// seedFailed saves the failed journal of the switch s.run would retry. Its copy
// in stage holds exactly what the source holds. edit changes the saved JSON.
func (s stagingSwitch) seedFailed(t *testing.T, stage string, edit func(map[string]any)) string {
	t.Helper()
	data, err := os.ReadFile(s.source)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(stage, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stage, filepath.Base(s.source)), data, 0o600))
	path := seedSwitchJournal(t, s.inst, s.target, func(j *switchJournal) {
		j.State, j.Failure, j.SourcePath, j.StageDir = switchFailed, "seeded failure", s.source, stage
	})
	editSwitchJournal(t, path, edit)
	return path
}

func editSwitchJournal(t *testing.T, path string, edit func(map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	edit(raw)
	data, err = json.MarshalIndent(raw, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

// createdHere is what a build that removes staged copies saves with one it made.
func createdHere(raw map[string]any) { raw["stage_created"] = true }

// activeSwitchJournal returns the session's one journal that is not archived.
func activeSwitchJournal(t *testing.T, id string) string {
	t.Helper()
	root, err := runtimeDataPath("harness-switch")
	require.NoError(t, err)
	var active []string
	for name := range switchJournalsOf(t, id) {
		if !strings.Contains(name, ".failed-") {
			active = append(active, filepath.Join(root, name))
		}
	}
	require.Len(t, active, 1)
	return active[0]
}

func requireArchived(t *testing.T, id string, want int) {
	t.Helper()
	archived := 0
	for name := range switchJournalsOf(t, id) {
		if strings.Contains(name, ".failed-") {
			archived++
		}
	}
	require.Equal(t, want, archived, "archived journals")
}

// folder lists everything in a staged copy: file contents, and link targets.
func folder(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			found[rel], err = os.Readlink(path)
			return err
		}
		data, err := os.ReadFile(path)
		found[rel] = string(data)
		return err
	}))
	return found
}

func TestSwitchStaging_ARetryRemovesTheFailedCopy(t *testing.T) {
	for harness, setup := range stagingSwitches {
		t.Run(harness, func(t *testing.T) {
			s := setup(t, harness+"-retry")
			s.pad(t, 128<<10) // exactly two of the 64 KiB chunks that are compared
			source := folder(t, filepath.Dir(s.source))
			root, err := switchStageRoot(s.inst.ID)
			require.NoError(t, err)
			other := filepath.Join(root, "native-other") // another copy of the same session
			require.NoError(t, os.MkdirAll(other, 0o700))
			require.NoError(t, copyFileVerified(s.source, filepath.Join(other, filepath.Base(s.source))))
			kept := folder(t, other)
			path, first := s.failAfterStaging(t)

			// The session is still running, so it keeps writing.
			s.write(t, s.line("more"))
			source[filepath.Base(s.source)] += s.line("more")

			retried, second := s.failAfterStaging(t)
			require.Equal(t, path, retried, "the same request")
			requireArchived(t, s.inst.ID, 1)
			require.NoDirExists(t, first.StageDir, "its journal is archived, so nothing reads it again")
			require.NotEqual(t, first.StageDir, second.StageDir)
			require.Equal(t, kept, folder(t, other), "only its own copy is removed")

			require.NoError(t, s.run())
			require.Equal(t, s.target, s.inst.Account)
			requireArchived(t, s.inst.ID, 2)
			require.NoDirExists(t, second.StageDir)
			require.Equal(t, kept, folder(t, other), "only its own copy is removed")
			require.Equal(t, source, folder(t, filepath.Dir(s.source)), "the source is never touched")
		})
	}
}

// Copies made before this change stay, whatever happens to their journals.
func TestSwitchStaging_ACopyAnOlderBuildMadeIsNeverRemoved(t *testing.T) {
	for harness, setup := range stagingSwitches {
		t.Run(harness+" failed", func(t *testing.T) {
			s := setup(t, harness+"-old-failed")
			root, err := switchStageRoot(s.inst.ID)
			require.NoError(t, err)
			stage := filepath.Join(root, "native-old")
			s.seedFailed(t, stage, func(map[string]any) {})
			unowned := filepath.Join(root, "native-no-journal")
			require.NoError(t, os.MkdirAll(unowned, 0o700))
			before := folder(t, root)

			require.NoError(t, s.run())
			requireArchived(t, s.inst.ID, 1)
			after := folder(t, root)
			for name, content := range before {
				require.Equal(t, content, after[name], name)
			}
			require.DirExists(t, unowned)
		})
		t.Run(harness+" resumed here, then failed", func(t *testing.T) {
			s := setup(t, harness+"-old-resumed")
			root, err := switchStageRoot(s.inst.ID)
			require.NoError(t, err)
			stage := filepath.Join(root, "native-old")
			s.seedFailed(t, stage, func(raw map[string]any) { raw["state"], raw["failure"] = switchStaged, "" })

			_, resumed := s.failAfterStaging(t)
			require.Equal(t, stage, resumed.StageDir, "the older build's copy is reused")
			before := folder(t, stage) // Claude adds its missing sidecar when it resumes
			require.NoError(t, s.run())
			requireArchived(t, s.inst.ID, 1)
			require.Equal(t, before, folder(t, stage))
		})
	}
}

// The copy can be all that is left of a conversation: a source can go missing,
// or change, after its switch failed. The journal is archived before the retry
// reads the source, so this check can't be left to the retry.
func TestSwitchStaging_ACopyTheSourceNoLongerHasIsKept(t *testing.T) {
	write := func(t *testing.T, path, content string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	for name, change := range map[string]func(t *testing.T, source, sidecar, stage string){
		"source gone": func(t *testing.T, source, _, _ string) { require.NoError(t, os.Remove(source)) },
		"source replaced, same size": func(t *testing.T, source, _, _ string) {
			info, err := os.Stat(source)
			require.NoError(t, err)
			write(t, source, strings.Repeat("x", int(info.Size())))
		},
		"source replaced, longer": func(t *testing.T, source, _, _ string) { write(t, source, strings.Repeat("x", 4096)) },
		"source shortened":        func(t *testing.T, source, _, _ string) { require.NoError(t, os.Truncate(source, 10)) },
		"source is now a link": func(t *testing.T, source, _, _ string) {
			require.NoError(t, os.Rename(source, source+".moved"))
			require.NoError(t, os.Symlink(source+".moved", source))
		},
		"source folder is a link to the copy": func(t *testing.T, source, _, stage string) {
			require.NoError(t, os.RemoveAll(filepath.Dir(source)))
			require.NoError(t, os.Symlink(stage, filepath.Dir(source)))
		},
		"source folder is now a link": func(t *testing.T, source, _, _ string) {
			dir := filepath.Dir(source)
			require.NoError(t, os.Rename(dir, dir+"-moved"))
			require.NoError(t, os.Symlink(dir+"-moved", dir))
		},
		"source is the copy under another name": func(t *testing.T, source, _, stage string) {
			require.NoError(t, os.Remove(source))
			require.NoError(t, os.Link(filepath.Join(stage, filepath.Base(source)), source))
		},
		"sidecar folder is now a link": func(t *testing.T, _, sidecar, _ string) {
			dir := filepath.Dir(sidecar)
			require.NoError(t, os.Rename(dir, dir+"-moved"))
			require.NoError(t, os.Symlink(dir+"-moved", dir))
		},
		"sidecar file gone":    func(t *testing.T, _, sidecar, _ string) { require.NoError(t, os.Remove(sidecar)) },
		"sidecar file changed": func(t *testing.T, _, sidecar, _ string) { write(t, sidecar, "a different subagent\n") },
		"extra file in copy":   func(t *testing.T, _, _, stage string) { write(t, filepath.Join(stage, "only-here.jsonl"), "kept\n") },
		"transcript in copy is now a link": func(t *testing.T, source, _, stage string) {
			staged := filepath.Join(stage, filepath.Base(source))
			require.NoError(t, os.Remove(staged))
			require.NoError(t, os.Symlink(source, staged))
		},
		"link in copy": func(t *testing.T, source, _, stage string) {
			require.NoError(t, os.Symlink(source, filepath.Join(stage, "link")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "kept")
			sidecar := filepath.Join(filepath.Dir(s.source), leftoverSID, "subagents", "agent-1.jsonl")
			_, failed := s.failAfterStaging(t)
			change(t, s.source, sidecar, failed.StageDir)
			before := folder(t, failed.StageDir)

			_ = s.run() // whether or not the retry works, the journal is archived first
			requireArchived(t, s.inst.ID, 1)
			require.Equal(t, before, folder(t, failed.StageDir))
		})
	}
}

// The comparison reads 64 KiB at a time, and must reach the end of the copy.
func TestSwitchStaging_ADifferenceAtTheVeryEndKeepsTheCopy(t *testing.T) {
	for name, size := range map[string]int{"after two whole chunks": 128<<10 + 1000, "last byte of the second chunk": 128 << 10} {
		t.Run(name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "large")
			s.pad(t, size)
			_, failed := s.failAfterStaging(t)
			before := folder(t, failed.StageDir)
			data, err := os.ReadFile(s.source)
			require.NoError(t, err)
			require.Len(t, data, size)
			data[size-1] = ' '
			require.NoError(t, os.WriteFile(s.source, data, 0o600))

			_ = s.run()
			requireArchived(t, s.inst.ID, 1)
			require.Equal(t, before, folder(t, failed.StageDir))
		})
	}
}

// Here the second, third and fourth chunks are the same, and the source lost the
// last two. Bytes left over from its second chunk must not stand in for them.
func TestSwitchStaging_ARepeatingSourceCutShortKeepsTheCopy(t *testing.T) {
	s := stagingSwitches["claude"](t, "repeating")
	s.pad(t, 1024)
	line := s.line(strings.Repeat("r", 1024-len(s.line(""))))
	s.write(t, strings.Repeat(line, 255)) // 256 KiB in all
	_, failed := s.failAfterStaging(t)
	before := folder(t, failed.StageDir)
	require.NoError(t, os.Truncate(s.source, 128<<10))

	_ = s.run()
	requireArchived(t, s.inst.ID, 1)
	require.Equal(t, before, folder(t, failed.StageDir))
}

// A journal's path alone never decides what is removed.
func TestSwitchStaging_OnlyItsOwnFolderIsRemoved(t *testing.T) {
	for name, place := range map[string]func(t *testing.T, root string) (stage, holds string){
		"the session's staging root": func(_ *testing.T, root string) (string, string) { return root, root },
		"every session's copies, through ..": func(t *testing.T, root string) (string, string) {
			require.NoError(t, os.MkdirAll(root, 0o700))
			return root + "/..", filepath.Dir(root)
		},
		"the session's staging root, through .": func(_ *testing.T, root string) (string, string) {
			return root + "/.", root
		},
		"a trailing slash": func(_ *testing.T, root string) (string, string) {
			return root + "/native-1/", filepath.Join(root, "native-1")
		},
		"another session's copy": func(_ *testing.T, root string) (string, string) {
			other := filepath.Join(filepath.Dir(root), "another-session", "native-1")
			return other, other
		},
		"another session's copy, through ..": func(_ *testing.T, root string) (string, string) {
			return root + "/../another-session/native-1", filepath.Join(filepath.Dir(root), "another-session", "native-1")
		},
		"a folder inside a copy": func(_ *testing.T, root string) (string, string) {
			inner := filepath.Join(root, "native-1", "inner")
			return inner, inner
		},
		"outside the staging folder": func(t *testing.T, _ string) (string, string) {
			outside := t.TempDir()
			return outside, outside
		},
		"a link to another folder": func(t *testing.T, root string) (string, string) {
			outside := t.TempDir()
			require.NoError(t, os.MkdirAll(root, 0o700))
			link := filepath.Join(root, "native-link")
			require.NoError(t, os.Symlink(outside, link))
			return link, outside
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "own-folder")
			root, err := switchStageRoot(s.inst.ID)
			require.NoError(t, err)
			stage, holds := place(t, root)
			s.seedFailed(t, stage, createdHere)

			require.NoError(t, s.run())
			requireArchived(t, s.inst.ID, 1)
			require.FileExists(t, filepath.Join(holds, filepath.Base(s.source)))
			_, err = os.Lstat(stage)
			require.NoError(t, err)
		})
	}

	// A link above the copy could lead the removal somewhere else. A switch
	// never stages through one, so the retry itself fails.
	t.Run("through a linked staging root", func(t *testing.T) {
		s := stagingSwitches["claude"](t, "own-folder")
		root, err := switchStageRoot(s.inst.ID)
		require.NoError(t, err)
		outside := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Dir(root), 0o700))
		require.NoError(t, os.Symlink(outside, root))
		s.seedFailed(t, filepath.Join(root, "native-1"), createdHere)

		require.ErrorContains(t, s.run(), "path component is a symlink")
		requireArchived(t, s.inst.ID, 1)
		require.FileExists(t, filepath.Join(outside, "native-1", filepath.Base(s.source)))
	})

	// The same seeded journal with its own folder is removed, so the cases
	// above fail only on where their folder is.
	s := stagingSwitches["claude"](t, "own-folder")
	root, err := switchStageRoot(s.inst.ID)
	require.NoError(t, err)
	stage := filepath.Join(root, "native-own")
	s.seedFailed(t, stage, createdHere)
	require.NoError(t, s.run())
	requireArchived(t, s.inst.ID, 1)
	require.NoDirExists(t, stage)
}

func TestSwitchStaging_TheCopyStaysUntilItsJournalIsArchived(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	s := stagingSwitches["claude"](t, "not-archived")
	path, failed := s.failAfterStaging(t)
	before := folder(t, failed.StageDir)
	require.NoError(t, os.Chmod(filepath.Dir(path), 0o500))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })

	require.ErrorContains(t, s.run(), "preserving that failure as history also failed")
	require.FileExists(t, path)
	require.Equal(t, before, folder(t, failed.StageDir))
}

func TestSwitchStaging_ACopyThatCannotBeRemovedDoesNotStopTheRetry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	s := stagingSwitches["claude"](t, "not-removable")
	_, failed := s.failAfterStaging(t)
	require.NoError(t, os.Chmod(failed.StageDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(failed.StageDir, 0o700) })

	require.NoError(t, s.run())
	require.Equal(t, s.target, s.inst.Account)
	requireArchived(t, s.inst.ID, 1)
}

// With no source path, the copy would be compared with whatever folder the
// process happens to be in.
func TestSwitchStaging_ABlankSourcePathKeepsTheCopy(t *testing.T) {
	s := stagingSwitches["claude"](t, "blank-source")
	root, err := switchStageRoot(s.inst.ID)
	require.NoError(t, err)
	stage := filepath.Join(root, "native-1")
	s.seedFailed(t, stage, func(raw map[string]any) {
		createdHere(raw)
		raw["source_path"] = ""
	})
	t.Chdir(filepath.Dir(s.source)) // the source folder, so every file would match

	require.NoError(t, s.run())
	requireArchived(t, s.inst.ID, 1)
	require.FileExists(t, filepath.Join(stage, filepath.Base(s.source)))
}

// A folder that can't be read can't be compared, so nothing in the copy is
// removed.
func TestSwitchStaging_AnUnreadableFolderInTheCopyKeepsIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	s := stagingSwitches["claude"](t, "unreadable")
	_, failed := s.failAfterStaging(t)
	before := folder(t, failed.StageDir)
	locked := filepath.Join(failed.StageDir, leftoverSID, "subagents")
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	_ = s.run()
	requireArchived(t, s.inst.ID, 1)
	require.NoError(t, os.Chmod(locked, 0o700))
	require.Equal(t, before, folder(t, failed.StageDir))
}
