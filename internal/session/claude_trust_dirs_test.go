package session

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// windowsMounts is a mount table as WSL writes it in mountinfo. In a name or a
// source, a backslash is \134, and a space is \040.
const windowsMounts = `80 65 8:48 / / rw,relatime - ext4 /dev/sdd rw
131 80 0:69 / /mnt/c rw,noatime - 9p C:\134 rw,aname=drvfs;path=C:\;uid=1000,trans=fd
132 80 0:70 / /mnt/d rw,noatime shared:1 - 9p D:\134 rw,aname=drvfs;path=D:\;uid=1000,trans=fd
133 80 0:71 / /mnt/e rw,noatime shared:2 master:1 - drvfs e: rw
134 80 8:80 / /mnt/f rw,relatime - ext4 /dev/sdf rw
135 80 0:72 / /mnt/s rw,noatime - drvfs \134\134server\134share rw
136 80 0:73 / /mnt/my\040drive rw,noatime - 9p G:\134 rw,aname=drvfs;path=G:\;uid=1000
137 132 8:112 / /mnt/d/linux rw,relatime - ext4 /dev/sdh rw
138 80 0:74 / /mnt/h rw,relatime - tmpfs H: rw
`

// Trust is a permission for one folder. If the Windows path were another
// folder's, or a whole drive, that permission would go to something else.
func TestClaudeWindowsDir(t *testing.T) {
	for _, c := range []struct{ dir, mount, want string }{
		{"/mnt/d/work", "132", "D:/work"},
		{"/mnt/d/work/", "132", "D:/work"},
		{"/mnt/d/linuxes", "132", "D:/linuxes"},
		{"/mnt/d/.a/b.c/..d", "132", "D:/.a/b.c/..d"},
		{"/mnt/d/a b/über", "132", "D:/a b/über"},
		{"/mnt/e/work", "133", "E:/work"},
		{"/mnt/my drive/work", "136", "G:/work"},
		{"/mnt/d", "132", ""}, // a whole drive
		{"/mnt/d/", "132", ""},
		{"/mnt/d/work/..", "132", ""},
		{"/mnt/d/linux", "137", ""}, // a Linux disk inside a Windows one
		{"/mnt/d/linux/work", "137", ""},
		{"/mnt/f/work", "134", ""}, // a Linux disk
		{"/mnt/s/work", "135", ""}, // a network share
		{"/mnt/h/work", "138", ""}, // no Windows file system
		{"/mnt/data/work", "80", ""},
		{"/home/me/work", "80", ""},
		{"D:/work", "80", ""},
		{"work", "80", ""},
		{"", "", ""},
	} {
		on := folderMount{filepath.Clean(c.dir), c.mount, windowsMounts}
		require.Equal(t, c.want, claudeWindowsDir(c.dir, on), "%q", c.dir)
	}
	for _, table := range []string{"", "132", "132 80 0:70 / /mnt/d", "132 80 0:70 / /mnt/d rw - 9p", `132 80 0:70 / /mnt/d rw - drvfs D:\134`, `132 80 0:70 / - drvfs D:\134 rw`} {
		require.Empty(t, claudeWindowsDir("/mnt/d/work", folderMount{"/mnt/d/work", "132", table}), "an incomplete table proves nothing: %q", table)
	}
	for escaped, point := range map[string]string{`/mnt/a\040b`: "/mnt/a b", `/mnt/a\011b`: "/mnt/a\tb", `/mnt/a\012b`: "/mnt/a\nb", `/mnt/a\134b`: `/mnt/a\b`} {
		line := "139 80 0:76 / " + escaped + ` rw - 9p J:\134 rw,aname=drvfs;path=J:\;uid=1000`
		require.Equal(t, "J:/work", claudeWindowsDir(point+"/work", folderMount{point + "/work", "139", line}), "%q", point)
	}
}

// A part of a drive can be mounted by itself: here, D:/part. For a folder in
// it, "D:/work" would be another folder. /proc/mounts doesn't show the
// difference, but mountinfo does.
func TestClaudeWindowsDir_PartOfADrive(t *testing.T) {
	mounts := windowsMounts + `139 80 0:70 /part /home/me/part rw,noatime - 9p D:\134 rw,aname=drvfs;path=D:\;uid=1000` + "\n"
	require.Empty(t, claudeWindowsDir("/home/me/part/work", folderMount{"/home/me/part/work", "139", mounts}))
	require.Equal(t, "D:/work", claudeWindowsDir("/mnt/d/work", folderMount{"/mnt/d/work", "132", mounts}))
}

// Names and the order of the mount table prove nothing: links lead elsewhere,
// and one mount can hide another. Only the kernel knows where a folder is.
func TestClaudeWindowsDir_OnlyWhereTheKernelSaysItIs(t *testing.T) {
	const overMnt = "139 80 0:75 / /mnt rw,relatime - tmpfs tmpfs rw\n"
	const onlyD = `132 80 0:70 / /mnt/d rw,noatime - 9p D:\134 rw,aname=drvfs;path=D:\;uid=1000`
	for name, c := range map[string]struct {
		dir  string
		on   folderMount
		want string
	}{
		"a link":                       {"/mnt/d/link", folderMount{"/mnt/d/other", "132", windowsMounts}, ""},
		"a link to another drive":      {"/mnt/d/link/work", folderMount{"/mnt/c/work", "131", windowsMounts}, ""},
		"a folder above a link":        {"/mnt/d/link/../work", folderMount{"/mnt/d/other/work", "132", windowsMounts}, ""},
		"hidden, and listed later":     {"/mnt/d/work", folderMount{"/mnt/d/work", "139", overMnt + windowsMounts}, ""},
		"hidden, and listed first":     {"/mnt/d/work", folderMount{"/mnt/d/work", "139", windowsMounts + overMnt}, ""},
		"not hidden, and listed first": {"/mnt/d/work", folderMount{"/mnt/d/work", "132", windowsMounts + overMnt}, "D:/work"},
		"not hidden, and listed later": {"/mnt/d/work", folderMount{"/mnt/d/work", "132", overMnt + windowsMounts}, "D:/work"},
		"another mount's ID":           {"/mnt/d/work", folderMount{"/mnt/d/work", "131", windowsMounts}, ""},
		"part of a mount's ID":         {"/mnt/d/work", folderMount{"/mnt/d/work", "13", onlyD}, ""},
		"a longer ID":                  {"/mnt/d/work", folderMount{"/mnt/d/work", "1320", windowsMounts}, ""},
		"no path":                      {"/mnt/d/work", folderMount{"", "132", windowsMounts}, ""},
		"no mount ID":                  {"/mnt/d/work", folderMount{"/mnt/d/work", "", onlyD}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, c.want, claudeWindowsDir(c.dir, c.on))
		})
	}
}

// Only WSL's own mount of that same drive counts, not one that just looks like
// it. No folder has the path that a drive mounted at "/" would give. The table
// separates its fields with plain spaces, and doesn't escape any other kind.
func TestClaudeWindowsDir_OnlyWSLsOwnMount(t *testing.T) {
	for name, line := range map[string]string{
		"in another option":             `140 80 0:76 / /mnt/j rw - 9p J:\134 rw,uname=aname=drvfs;path=J:\;uid=1000`,
		"a folder":                      `140 80 0:76 / /mnt/j rw - drvfs J:\134part rw`,
		"more before the drive":         `140 80 0:76 / /mnt/j rw - drvfs xJ:\134 rw`,
		"a wide space in the source":    "140 80 0:76 / /mnt/j rw - drvfs J:\\134\u3000part rw",
		"a no-break space in its root":  "140 80 0:76 /\u00a0/mnt /mnt/j rw - drvfs J:\\134 rw",
		"a carriage return in its root": "140 80 0:76 /\r/mnt /mnt/j rw - drvfs J:\\134 rw",
		"not WSL's":                     `140 80 0:76 / /mnt/j rw - 9p J:\134 rw,trans=virtio`,
		"for another drive":             `140 80 0:76 / /mnt/j rw - 9p J:\134 rw,aname=drvfs;path=K:\;uid=1000`,
		"for a folder":                  `140 80 0:76 / /mnt/j rw - 9p J:\134 rw,aname=drvfs;path=J:\part;uid=1000`,
		"at the root":                   `140 80 0:76 / / rw - 9p J:\134 rw,aname=drvfs;path=J:\;uid=1000`,
		"FUSE named drvfs":              `140 80 0:76 / /mnt/j rw - fuse.drvfs J:\134 rw`,
	} {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, claudeWindowsDir("/mnt/j/work", folderMount{"/mnt/j/work", "140", windowsMounts + line + "\n"}))
		})
	}
}

// Linux allows names that Windows reads as another folder, or as no folder:
// `a\b` is b in a, "work." and "work " are "work", and "a:b" isn't a folder.
// JSON can't hold invalid UTF-8 either. It saves the character U+FFFD instead,
// which can be another folder's name.
func TestClaudeWindowsDir_NamesWindowsReadsDifferently(t *testing.T) {
	for _, name := range []string{`a\b`, "a:b", "a*", "a?", `a"`, "a<b", "a>b", "a|b", "a\tb", "a\nb", "work.", "work ", "work./sub", "work /sub", "a\xff", "a\xff/sub", "a\uFFFD"} {
		t.Run(name, func(t *testing.T) {
			dir := "/mnt/d/" + name
			require.Empty(t, claudeWindowsDir(dir, folderMount{dir, "132", windowsMounts}))
		})
	}
}

// The kernel knows a folder's real path and its mount, whatever its name says.
func TestReadFolderMount(t *testing.T) {
	table, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil || !regexp.MustCompile(`(?m)^\d+ \d+ \S+ \S+ / `).Match(table) {
		t.Skip("this system shows no mount at /")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	deep := filepath.Join(home, "other", "deep")
	require.NoError(t, os.MkdirAll(deep, 0o700))
	require.NoError(t, os.Symlink(deep, filepath.Join(home, "link")))

	got := readFolderMount(home)
	require.Equal(t, home, got.path)
	require.Regexp(t, `(?m)^`+got.id+` \d+ `, got.mounts, "its mount is in the table")
	proc := readFolderMount("/proc") // it always has a mount of its own
	require.Regexp(t, `(?m)^`+proc.id+` \d+ \S+ / /proc `, proc.mounts, "the folder's own mount")
	require.Equal(t, deep, readFolderMount(home+"/link").path)
	require.Equal(t, filepath.Dir(deep), readFolderMount(home+"/link/..").path, "not home")

	pipe, file := filepath.Join(home, "pipe"), filepath.Join(home, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	paths := []string{file, filepath.Join(home, "missing"), ""}
	if syscall.Mkfifo(pipe, 0o600) == nil { // not every disk can hold a pipe
		paths = append(paths, pipe)
	}
	for _, path := range paths {
		require.Equal(t, folderMount{}, readFolderMount(path), "%q isn't a folder", path)
	}
}

// startMountTestServer starts a private tmux server, through wrap if given, and
// returns its socket and PID. The server is stopped when the test ends.
func startMountTestServer(t *testing.T, name string, wrap ...string) (socket, pid string) {
	t.Helper()
	socket = "adk-mounts-" + name + "-" + strconv.Itoa(os.Getpid())
	t.Cleanup(func() { _ = tmux.Exec(socket, "kill-server").Run() })
	cmd := tmux.Exec(socket, "-f", "/dev/null", "new-session", "-d", "sleep 300")
	if len(wrap) > 0 {
		path, err := exec.LookPath(wrap[0])
		require.NoError(t, err)
		cmd.Path, cmd.Args = path, append(wrap, cmd.Args...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil && len(wrap) > 0 {
		t.Skipf("tmux can't start in that namespace here: %v: %s", err, out)
	}
	require.NoError(t, err, "%s", out)
	require.Eventually(t, func() bool {
		raw, err := tmux.OutputBounded(socket, "display-message", "-p", "#{pid}")
		pid = strings.TrimSpace(string(raw))
		return err == nil && pid != ""
	}, 5*time.Second, 20*time.Millisecond, "the private tmux server did not start")
	return socket, pid
}

// GitHub's Linux machines don't allow a real second namespace, so fake links
// test the comparison there too. After chroot, a process has another root: it's
// in the same namespace, but the same path can be another folder.
func TestSameMountNamespace(t *testing.T) {
	proc, here, jail := t.TempDir(), t.TempDir(), t.TempDir()
	link := func(process, namespace, root string) {
		require.NoError(t, os.MkdirAll(filepath.Join(proc, process, "ns"), 0o700))
		if namespace != "" {
			require.NoError(t, os.Symlink(namespace, filepath.Join(proc, process, "ns", "mnt")))
		}
		if root != "" {
			require.NoError(t, os.Symlink(root, filepath.Join(proc, process, "root")))
		}
	}
	require.False(t, sameMountNamespace(proc, 1), "neither can be read")
	link("1", "mnt:[1]", here)
	link("self", "", here)
	require.False(t, sameMountNamespace(proc, 1), "this process's own can't be read, though its root can")
	link("self", "mnt:[1]", "")
	link("2", "mnt:[2]", here)
	link("4", "mnt:[1]", jail)
	link("5", "mnt:[1]", "")
	link("6", "mnt:[1]", here+"/.") // the same folder by another path
	require.True(t, sameMountNamespace(proc, 1))
	require.True(t, sameMountNamespace(proc, 6), "only the folder itself counts, not its path")
	for name, pid := range map[string]int{
		"another namespace":             2,
		"tmux's can't be read":          3,
		"another root, as after chroot": 4,
		"tmux's root can't be read":     5,
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, sameMountNamespace(proc, pid))
		})
	}
	t.Run("this process's root can't be read", func(t *testing.T) {
		require.NoError(t, os.Remove(filepath.Join(proc, "self", "root")))
		require.False(t, sameMountNamespace(proc, 1))
	})
}

// If tmux is in another mount namespace, a session's folder can be another one
// there than it is for this process.
func TestTmuxSeesSameMounts(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	if _, err := os.Stat("/proc/self/ns/mnt"); err != nil {
		t.Skip("this system has no mount namespaces")
	}
	require.False(t, tmuxSeesSameMounts("adk-mounts-none-"+strconv.Itoa(os.Getpid())), "without a server")
	socket, pid := startMountTestServer(t, "same")
	require.Equal(t, pid, tmuxServerPID(socket), "the server, not a pane, which can be in another namespace")
	require.True(t, tmuxSeesSameMounts(socket))
}

// Without a socket name, tmux follows $TMUX. From a pane of another server,
// that isn't the default one, where such a session runs. A fake stands in for
// tmux here, because tests may not follow $TMUX to any real server.
func TestTmuxSeesSameMounts_NotThroughAnotherServer(t *testing.T) {
	if _, err := os.Stat("/proc/self/ns/mnt"); err != nil {
		t.Skip("this system has no mount namespaces")
	}
	ask := tmuxServerPID
	t.Cleanup(func() { tmuxServerPID = ask })
	here, other := strconv.Itoa(os.Getpid()), strconv.Itoa(os.Getppid()) // both run where this test does
	for name, c := range map[string]struct {
		pids   map[string]string
		socket string
		want   bool
	}{
		"the default server":                {map[string]string{"": here, "default": here}, "", true},
		"another server":                    {map[string]string{"": other, "default": here}, "", false},
		"no default server":                 {map[string]string{"": here}, "", false},
		"no server at all":                  {map[string]string{}, "", false},
		"a named one is asked directly":     {map[string]string{"own": here, "": other, "default": other}, "own", true},
		"a named one that gives no number":  {map[string]string{"own": "x"}, "own", false},
		"a named one that doesn't answer":   {map[string]string{"": here, "default": here}, "own", false},
		"an answer that isn't a process ID": {map[string]string{"": "self", "default": "self"}, "", false},
		"a process that doesn't exist":      {map[string]string{"own": "999999999"}, "own", false}, // Linux IDs stay far lower
	} {
		t.Run(name, func(t *testing.T) {
			tmuxServerPID = func(socketName string) string { return c.pids[socketName] }
			require.Equal(t, c.want, tmuxSeesSameMounts(c.socket))
		})
	}
}

func TestTmuxSeesSameMounts_NotInAnotherNamespace(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	// The same user, so the server uses the same socket folder.
	wrap := []string{"unshare", "--user", "--map-current-user", "--mount"}
	if out, err := exec.Command(wrap[0], append(wrap[1:], "true")...).CombinedOutput(); err != nil {
		t.Skipf("this system doesn't allow that namespace: %v: %s", err, out)
	}
	socket, pid := startMountTestServer(t, "other", wrap...)
	if theirs, err := os.Readlink("/proc/" + pid + "/ns/mnt"); err == nil {
		ours, err := os.Readlink("/proc/self/ns/mnt")
		require.NoError(t, err)
		require.NotEqual(t, ours, theirs, "the server didn't get its own namespace")
	}
	require.False(t, tmuxSeesSameMounts(socket))
}

// A switch saves both paths of a folder in one write. Each new grant is logged
// once, and everything else in the file stays.
func TestPreAcceptClaudeTrust_SeveralFoldersInOneWrite(t *testing.T) {
	buf := captureSessionLogJSON(t)
	cfg := filepath.Join(t.TempDir(), ".claude.json")
	require.NoError(t, os.WriteFile(cfg, []byte(`{"theme":"dark","projects":{"D:/work":{"allowedTools":["x"]},"/old":{"hasTrustDialogAccepted":true},"/no":{"hasTrustDialogAccepted":false}}}`), 0o600))

	require.NoError(t, preAcceptClaudeTrust(cfg, "/mnt/d/work", "D:/work", "/old"))
	var dirs []any
	for _, record := range trustGrantRecords(t, buf) {
		dirs = append(dirs, record["dir"])
	}
	require.Equal(t, []any{"/mnt/d/work", "D:/work"}, dirs)

	data, err := os.ReadFile(cfg)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, map[string]any{"theme": "dark", "projects": map[string]any{
		"/mnt/d/work": map[string]any{"hasTrustDialogAccepted": true},
		"D:/work":     map[string]any{"allowedTools": []any{"x"}, "hasTrustDialogAccepted": true},
		"/old":        map[string]any{"hasTrustDialogAccepted": true},
		"/no":         map[string]any{"hasTrustDialogAccepted": false},
	}}, got)

	require.ErrorContains(t, preAcceptClaudeTrust(cfg, "/mnt/d/other", ""), "empty")
	after, err := os.ReadFile(cfg)
	require.NoError(t, err)
	require.Equal(t, string(data), string(after), "a refused write changes nothing")
}
