package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// writeTrustSkipConfig writes content to a new config file and backdates it, so
// that a rewrite shows up as a newer modification time.
func writeTrustSkipConfig(t *testing.T, content string) (path string, old time.Time) {
	t.Helper()
	path = filepath.Join(t.TempDir(), ".claude.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	old = time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	require.NoError(t, os.Chtimes(path, old, old))
	return path, old
}

// requireTrustSkipUntouched checks that the file has the same bytes, is the
// same file, and was not modified since writeTrustSkipConfig backdated it.
func requireTrustSkipUntouched(t *testing.T, path, content string, before os.FileInfo, old time.Time) {
	t.Helper()
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, content, string(got), "the file was rewritten")
	after, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after), "the file was replaced")
	require.True(t, after.ModTime().Equal(old), "the file was modified")
}

// readTrustSkipConfig parses the config file at path.
func readTrustSkipConfig(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg map[string]any
	require.NoError(t, json.Unmarshal(data, &cfg))
	return cfg
}

// Claude programs write this file too. If every folder is already trusted,
// nothing may be written: a rewrite re-sorts the keys, escapes characters such
// as "<", and can lose a write that a running Claude made in the meantime.
func TestPreAcceptClaudeTrustSkip_AlreadyTrustedIsNotWritten(t *testing.T) {
	content := `{"zeta":"a<b>&c","projects":{"/work":{"hasTrustDialogAccepted":true,"b":1,"a":2}},"alpha":[3,1,2]}`
	path, old := writeTrustSkipConfig(t, content)
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, preAcceptClaudeTrust(path, "/work"))

	requireTrustSkipUntouched(t, path, content, before, old)
}

func TestPreAcceptClaudeTrustSkip_ReindentedFileIsNotWritten(t *testing.T) {
	content := "{\n    \"projects\": {\n        \"/work\": {\"hasTrustDialogAccepted\": true}\n    },\n    \"a\": \"<\"\n}\n"
	path, old := writeTrustSkipConfig(t, content)
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, preAcceptClaudeTrust(path, "/work"))

	requireTrustSkipUntouched(t, path, content, before, old)
}

func TestPreAcceptClaudeTrustSkip_SeveralAlreadyTrustedAreNotWritten(t *testing.T) {
	content := `{"z":"<>","projects":{"/b":{"hasTrustDialogAccepted":true},"/a":{"hasTrustDialogAccepted":true},"D:/a":{"hasTrustDialogAccepted":true}}}`
	path, old := writeTrustSkipConfig(t, content)
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, preAcceptClaudeTrust(path, "/a", "D:/a", "/b", "/a"))

	requireTrustSkipUntouched(t, path, content, before, old)
}

func TestPreAcceptClaudeTrustSkip_OneUntrustedIsWritten(t *testing.T) {
	content := `{"theme":"dark","projects":{"/done":{"hasTrustDialogAccepted":true,"x":1},"/other":{"hasTrustDialogAccepted":false,"y":2}}}`
	path, _ := writeTrustSkipConfig(t, content)

	require.NoError(t, preAcceptClaudeTrust(path, "/done", "/new"))

	cfg := readTrustSkipConfig(t, path)
	require.Equal(t, "dark", cfg["theme"])
	projects := cfg["projects"].(map[string]any)
	require.Equal(t, map[string]any{"hasTrustDialogAccepted": true, "x": float64(1)}, projects["/done"])
	require.Equal(t, map[string]any{"hasTrustDialogAccepted": true}, projects["/new"])
	require.Equal(t, map[string]any{"hasTrustDialogAccepted": false, "y": float64(2)}, projects["/other"])
}

func TestPreAcceptClaudeTrustSkip_FalseFlagIsWritten(t *testing.T) {
	path, _ := writeTrustSkipConfig(t, `{"projects":{"/work":{"hasTrustDialogAccepted":false,"keep":"me"}}}`)

	require.NoError(t, preAcceptClaudeTrust(path, "/work"))

	require.Equal(t,
		map[string]any{"hasTrustDialogAccepted": true, "keep": "me"},
		readTrustSkipConfig(t, path)["projects"].(map[string]any)["/work"])
}

func TestPreAcceptClaudeTrustSkip_MissingFileIsCreated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", ".claude.json")

	require.NoError(t, preAcceptClaudeTrust(path, "/work"))

	require.Equal(t,
		map[string]any{"hasTrustDialogAccepted": true},
		readTrustSkipConfig(t, path)["projects"].(map[string]any)["/work"])
}

// An entry that is not an object, or a flag that is not the boolean true, is
// not trusted yet, so the skip must not apply to it.
func TestPreAcceptClaudeTrustSkip_NonObjectEntryIsWritten(t *testing.T) {
	path, _ := writeTrustSkipConfig(t, `{"projects":{"/work":true}}`)

	require.NoError(t, preAcceptClaudeTrust(path, "/work"))

	require.Equal(t,
		map[string]any{"hasTrustDialogAccepted": true},
		readTrustSkipConfig(t, path)["projects"].(map[string]any)["/work"])
}

func TestPreAcceptClaudeTrustSkip_NonBoolFlagIsWritten(t *testing.T) {
	for _, flag := range []string{`"true"`, `1`, `null`} {
		path, _ := writeTrustSkipConfig(t, `{"projects":{"/work":{"hasTrustDialogAccepted":`+flag+`,"keep":"me"}}}`)

		require.NoError(t, preAcceptClaudeTrust(path, "/work"), flag)

		require.Equal(t,
			map[string]any{"hasTrustDialogAccepted": true, "keep": "me"},
			readTrustSkipConfig(t, path)["projects"].(map[string]any)["/work"], flag)
	}
}

func TestPreAcceptClaudeTrustSkip_DuplicateUntrustedFolderIsWritten(t *testing.T) {
	path, _ := writeTrustSkipConfig(t, `{"projects":{}}`)

	require.NoError(t, preAcceptClaudeTrust(path, "/work", "/work"))

	require.Equal(t,
		map[string]any{"hasTrustDialogAccepted": true},
		readTrustSkipConfig(t, path)["projects"].(map[string]any)["/work"])
}
