package session

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexHostZombie(t *testing.T) {
	for _, tc := range []struct {
		name       string
		raw        string
		status     string
		statusErr  bool
		wantCodex  bool
		wantErr    bool
		statusRead bool
	}{
		{"confirmed", "", "Name:\tfixture\nState:\tZ (zombie)\n", false, false, false, true},
		{"nul_only", "\x00\x00", "State:\tZ (zombie)\n", false, false, false, true},
		{"live", "", "State:\tR (running)\n", false, false, true, true},
		{"missing", "", "", false, false, true, true},
		{"unreadable", "", "", true, false, true, true},
		{"name_not_state", "", "Name:\tZ (zombie)\n", false, false, true, true},
		{"duplicate", "", "State:\tZ (zombie)\nState:\tZ (zombie)\n", false, false, true, true},
		{"truncated", "", "State:\tZ", false, false, true, true},
		{"oversized", "", strings.Repeat("Name:\tfixture\n", 129) + "State:\tZ (zombie)\n", false, false, true, true},
		{"nonempty_unknown", "unknown\x00", "State:\tZ (zombie)\n", false, false, true, false},
		{"native_owner", "codex\x00resume\x00", "", false, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statusReads, executableReads := 0, 0
			codex, shared, err := codexProcessProcProbe([]byte(tc.raw), func() (string, error) {
				executableReads++
				return "/opt/bin/codex", nil
			}, func() ([]byte, error) {
				statusReads++
				if tc.statusErr {
					return nil, errors.New("synthetic private status failure")
				}
				return []byte(tc.status), nil
			})
			if codex != tc.wantCodex || shared || (err != nil) != tc.wantErr {
				t.Fatalf("probe = (%v, %v, %v)", codex, shared, err)
			}
			wantStatus, wantExecutable := 0, 1
			if tc.statusRead {
				wantStatus, wantExecutable = 1, 0
			}
			if statusReads != wantStatus || executableReads != wantExecutable {
				t.Fatalf("status/executable reads = %d/%d, want %d/%d", statusReads, executableReads, wantStatus, wantExecutable)
			}
			if err != nil && strings.Contains(err.Error(), "synthetic private") {
				t.Fatal("status error payload leaked")
			}
		})
	}
}

// CI only: the actual fixed shell probe sees synthetic proc files and a
// verified owner beside the Node process. No Docker daemon is contacted.
func TestCodexDockerEval(t *testing.T) {
	for _, tc := range []struct {
		name      string
		argv      []string
		image     string
		complete  bool
		imageRead bool
	}{
		{"eval", []string{"node", "-e", "setInterval(() => {}, 1000)"}, "/usr/bin/node", true, true},
		{"print", []string{"nodejs", "--print", "1 + 1"}, "/usr/bin/nodejs", true, true},
		{"maps_eval", []string{"node", "--enable-source-maps", "--eval", "1 + 1"}, "/usr/bin/node", true, true},
		{"codex_marker", []string{"node", "-e", "require('codex')"}, "/usr/bin/node", false, false},
		{"package_marker", []string{"node", "-e", "require('/srv/app-server-daemon/server')"}, "/usr/bin/node", false, false},
		{"unknown_option", []string{"node", "--require", "/opt/preload.js", "-e", "1 + 1"}, "/usr/bin/node", true, true},
		{"codex_preload", []string{"node", "--require", "/opt/codex.js", "-e", "1 + 1"}, "/usr/bin/node", false, false},
		{"wrong_image", []string{"node", "-e", "1 + 1"}, "/bin/sh", false, true},
		{"missing_image", []string{"node", "-e", "1 + 1"}, "", false, false},
		{"deleted_image", []string{"node", "-e", "1 + 1"}, "/usr/bin/node (deleted)", false, true},
		{"missing_code", []string{"node", "-e"}, "/usr/bin/node", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			if tc.image != "" {
				writeContainerProbeExecutable(t, filepath.Join(f.root, "100"), tc.image)
			}
			f.writeProcess(t, "200", []string{"/opt/bin/codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls := f.probe(t)
			want := containerProbeOwn
			if !tc.complete {
				want += "\n" + codexProbeIncompleteSentinel
			}
			wantCalls := ""
			if tc.imageRead {
				wantCalls = filepath.Join(f.root, "100", "exe") + "\n"
			}
			wantCalls += filepath.Join(f.root, "200", "exe") + "\n" + filepath.Join(f.root, "200", "fd", "3") + "\n"
			if out != want || calls != wantCalls {
				t.Fatalf("mixed probe = %q, calls = %q; want %q, %q", out, calls, want, wantCalls)
			}
			if strings.Contains(out, containerProbeRider) {
				t.Fatal("Node exclusion read a foreign descriptor")
			}
		})
	}
}
