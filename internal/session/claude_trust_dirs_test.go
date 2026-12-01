package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// windowsMounts is a mount table as WSL writes it: a backslash is \134, and a
// space is \040.
const windowsMounts = `/dev/sdd / ext4 rw,relatime 0 0
C:\134 /mnt/c 9p rw,noatime,aname=drvfs;path=C:\;uid=1000,trans=fd 0 0
D:\134 /mnt/d 9p rw,noatime,aname=drvfs;path=D:\;uid=1000,trans=fd 0 0
e: /mnt/e drvfs rw,noatime 0 0
/dev/sdf /mnt/f ext4 rw,relatime 0 0
\134\134server\134share /mnt/s drvfs rw,noatime 0 0
G:\134 /mnt/my\040drive 9p rw,noatime 0 0
/dev/sdh /mnt/d/linux ext4 rw,relatime 0 0
H: /mnt/h tmpfs rw,relatime 0 0
`

// Trust is a permission for one folder. If the Windows path were another
// folder's, or a whole drive, that permission would go to something else.
func TestClaudeWindowsDir(t *testing.T) {
	for dir, want := range map[string]string{
		"/mnt/d/work":        "D:/work",
		"/mnt/d/work/":       "D:/work",
		"/mnt/d/a b/über":    "D:/a b/über",
		"/mnt/e/work":        "E:/work",
		"/mnt/my drive/work": "G:/work",
		"/mnt/d":             "", // a whole drive
		"/mnt/d/":            "",
		"/mnt/d/work/..":     "",
		"/mnt/d/linux":       "", // a Linux disk inside a Windows one
		"/mnt/d/linux/work":  "",
		"/mnt/f/work":        "", // a Linux disk
		"/mnt/s/work":        "", // a network share
		"/mnt/h/work":        "", // no Windows file system
		"/mnt/data/work":     "",
		"/home/me/work":      "",
		"D:/work":            "",
		"work":               "",
		"":                   "",
	} {
		require.Equal(t, want, claudeWindowsDir(dir, windowsMounts), "%q", dir)
	}
	require.Equal(t, "D:/linuxes", claudeWindowsDir("/mnt/d/linuxes", windowsMounts), "only whole path parts count")
	require.Equal(t, "D:/work", claudeWindowsDir("/mnt/d/work", windowsMounts+"/dev/sdz / ext4 rw 0 0\n"), "the deepest mount counts, wherever it is listed")
	require.Empty(t, claudeWindowsDir("/mnt/d/work", ""), "without a mount table, nothing is a Windows folder")
	require.Empty(t, claudeWindowsDir("/mnt/d/work", windowsMounts+"/dev/sdi /mnt/d ext4 rw 0 0\n"), "a later mount replaces an earlier one")
	require.Equal(t, "D:/work", claudeWindowsDir("/mnt/d/work", "/dev/sdi /mnt/d ext4 rw 0 0\n"+windowsMounts))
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
