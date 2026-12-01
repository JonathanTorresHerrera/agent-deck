package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A switch accepts the folder-trust prompt in advance on the new account. It
// saved only the WSL path, such as /mnt/d/work. Windows Claude looks for
// D:/work, so it still stopped at the prompt, and a message typed there can
// close it. Trust is a permission, so both paths are only ever the session's
// own folder: never a parent, a worktree's main repo, or another session's.

// zDrive is a mount table in which the folder root of the Windows drive Z: is
// mounted at point. That mount's ID is 131, and the Linux disk's is 80.
func zDrive(root, point string) string {
	point = strings.ReplaceAll(point, " ", `\040`) // a temp folder's path can have spaces
	return "80 65 8:48 / / rw - ext4 /dev/sdd rw\n131 80 0:69 " + root + " " + point + ` rw - 9p Z:\134 rw,aname=drvfs;path=Z:\;uid=1000` + "\n"
}

// trustWorld is what the switch in trustedBySwitch finds.
type trustWorld struct {
	on            folderMount   // what the kernel says about f.project
	slow          time.Duration // how long it takes to say that
	tmuxElsewhere bool          // tmux is in another mount namespace
	severalRepos  bool          // the session runs in f.project, but shows another folder
	notWSL        bool
}

// trustedBySwitch switches a session in f.project to the "personal" account and
// returns every folder that account's .claude.json now trusts.
func trustedBySwitch(t *testing.T, f *switchLeftoverFixture, world trustWorld) []string {
	t.Helper()
	read, sees, wsl, limit := readFolderMount, tmuxSeesSameMounts, hostSpellingsEnabled, folderMountLimit
	t.Cleanup(func() {
		readFolderMount, tmuxSeesSameMounts, hostSpellingsEnabled, folderMountLimit = read, sees, wsl, limit
	})
	hostSpellingsEnabled = func() bool { return !world.notWSL }
	tmuxSeesSameMounts = func(socketName string) bool {
		require.Equal(t, "own-socket", socketName, "only the session's own tmux server counts")
		return !world.tmuxElsewhere
	}
	folderMountLimit = time.Minute
	if world.slow > 0 {
		folderMountLimit = world.slow / 100
	}
	readFolderMount = func(dir string) folderMount { // may run in its own goroutine
		assert.Equal(t, f.project, dir, "only the session's own folder is looked up")
		assert.False(t, world.notWSL, "only WSL has Windows drives")
		time.Sleep(world.slow)
		return world.on
	}
	f.transcript(t, "work", f.project)
	inst := f.claude("own-folder", "work")
	inst.TmuxSocketName = "own-socket"
	if world.severalRepos {
		inst.MultiRepoEnabled, inst.MultiRepoTempDir = true, f.project
		inst.ProjectPath = filepath.Join(f.home, "repo")
	}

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

	trusted := trustedBySwitch(t, f, trustWorld{on: folderMount{f.project, "131", zDrive("/", f.home)}})
	require.ElementsMatch(t, []string{f.project, "Z:/project"}, trusted)
	data, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Contains(t, string(data), "allowedTools", "the rest of the entry stays")
}

// A session with several repos runs in a folder of its own. The folder it shows
// is only one of those repos, so it must not become trusted.
func TestSwitchTrust_OnlyTheFolderTheSessionRunsIn(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	world := trustWorld{on: folderMount{f.project, "131", zDrive("/", f.home)}, severalRepos: true}
	require.ElementsMatch(t, []string{f.project, "Z:/project"}, trustedBySwitch(t, f, world))
}

func TestSwitchTrust_AFolderOnLinuxGetsNoWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	trusted := trustedBySwitch(t, f, trustWorld{on: folderMount{f.project, "80", zDrive("/", "/mnt/z")}})
	require.Equal(t, []string{f.project}, trusted)
}

// A session can run in a whole drive. Its own path is still saved, as before,
// but never the Windows one: it would be the parent of every folder there.
func TestSwitchTrust_AWholeDriveIsNeverSavedAsAWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	trusted := trustedBySwitch(t, f, trustWorld{on: folderMount{f.project, "131", zDrive("/", f.project)}})
	require.Equal(t, []string{f.project}, trusted)
}

// If only a part of a drive is mounted, the same path on the whole drive is
// another folder, so it must not be trusted.
func TestSwitchTrust_PartOfADriveGetsNoWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	trusted := trustedBySwitch(t, f, trustWorld{on: folderMount{f.project, "131", zDrive("/part", f.home)}})
	require.Equal(t, []string{f.project}, trusted)
}

// A link can lead anywhere, so the folder's name says nothing about where it
// is on the drive.
func TestSwitchTrust_AFolderBehindALinkGetsNoWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	trusted := trustedBySwitch(t, f, trustWorld{on: folderMount{filepath.Join(f.home, "other"), "131", zDrive("/", f.home)}})
	require.Equal(t, []string{f.project}, trusted)
}

// In another mount namespace, the same path can be another folder. The session
// runs where tmux is, not where the switch runs.
func TestSwitchTrust_TmuxInAnotherNamespaceGetsNoWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	on := folderMount{f.project, "131", zDrive("/", f.home)}
	require.Equal(t, []string{f.project}, trustedBySwitch(t, f, trustWorld{on: on, tmuxElsewhere: true}))
}

// A drive that doesn't answer must not block the switch, which has already
// stopped its session by then.
func TestSwitchTrust_ASlowDriveGetsNoWindowsPath(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	on := folderMount{f.project, "131", zDrive("/", f.home)}
	require.Equal(t, []string{f.project}, trustedBySwitch(t, f, trustWorld{on: on, slow: 3 * time.Second}))
}

// Only WSL has Windows drives. Elsewhere, opening the folder could block too,
// or wake a drive, for nothing.
func TestSwitchTrust_OutsideWSLTheFolderIsNotOpened(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	on := folderMount{f.project, "131", zDrive("/", f.home)}
	require.Equal(t, []string{f.project}, trustedBySwitch(t, f, trustWorld{on: on, notWSL: true}))
}
