package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A switch accepts the folder-trust prompt in advance on the new account. It
// saved only the WSL path, such as /mnt/d/work. Windows Claude looks for
// D:/work, so it still stopped at the prompt, and a message typed there can
// close it. Trust is a permission, so both paths are only ever the session's
// own folder: never a parent, a worktree's main repo, or another session's.

// trustedBySwitch switches a session in f.project to the "personal" account and
// returns every folder that account's .claude.json now trusts. The Windows
// drive Z: is mounted at point, from its own folder root on.
func trustedBySwitch(t *testing.T, f *switchLeftoverFixture, root, point string) []string {
	t.Helper()
	table := readMountTable
	t.Cleanup(func() { readMountTable = table })
	readMountTable = func() string {
		return "80 65 8:48 / / rw - ext4 /dev/sdd rw\n131 80 0:69 " + root + " " + point + ` rw - 9p Z:\134 rw` + "\n"
	}
	f.transcript(t, "work", f.project)
	inst := f.claude("own-folder", "work")

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
	require.NoFileExists(t, filepath.Join(f.home, ".claude-work", ".claude.json"), "the old account is not changed")
	data, err := os.ReadFile(filepath.Join(f.home, ".claude-personal", ".claude.json"))
	require.NoError(t, err)
	var config struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	require.NoError(t, json.Unmarshal(data, &config))
	var trusted []string
	for dir, project := range config.Projects {
		if project.Trusted {
			trusted = append(trusted, dir)
		}
	}
	return trusted
}

func TestSwitchTrust_SavesOnlyTheSessionsOwnFolder(t *testing.T) {
	f := newSwitchLeftoverFixture(t) // its home is the Windows drive Z: here
	// The session's folder is a worktree, whose main repo is beside it.
	require.NoError(t, os.MkdirAll(f.project, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(f.project, ".git"), []byte("gitdir: "+filepath.Join(f.home, "repo", ".git", "worktrees", "project")+"\n"), 0o600))
	config := filepath.Join(f.home, ".claude-personal", ".claude.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(config), 0o700))
	require.NoError(t, os.WriteFile(config, []byte(`{"projects":{"Z:/":{},"Z:/repo":{"hasTrustDialogAccepted":false},"Z:/project/sub":{},"Z:/project":{"allowedTools":["x"]}}}`), 0o600))

	trusted := trustedBySwitch(t, f, "/", f.home)
	require.ElementsMatch(t, []string{f.project, "Z:/project"}, trusted)
	data, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Contains(t, string(data), "allowedTools", "the rest of the entry stays")
}

func TestSwitchTrust_AFolderOnLinuxGetsNoWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	trusted := trustedBySwitch(t, f, "/", "/mnt/z")
	require.Equal(t, []string{f.project}, trusted)
}

// A session can run in a whole drive. Its own path is still saved, as before,
// but never the Windows one: it would be the parent of every folder there.
func TestSwitchTrust_AWholeDriveIsNeverSavedAsAWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	trusted := trustedBySwitch(t, f, "/", f.project)
	require.Equal(t, []string{f.project}, trusted)
}

// If only a part of a drive is mounted, the same path on the whole drive is
// another folder, so it must not be trusted.
func TestSwitchTrust_PartOfADriveGetsNoWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	trusted := trustedBySwitch(t, f, "/part", f.home)
	require.Equal(t, []string{f.project}, trusted)
}
