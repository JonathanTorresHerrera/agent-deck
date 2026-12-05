package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// CI only: execute the fixed probe against synthetic files, never a live
// process table. A zombie exclusion must not inspect its executable or FDs.
func TestCodexDockerEmptyCmdlineRequiresConfirmedZombie(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   string
		cmdline  string
		complete bool
	}{
		{"confirmed_zombie", "Name:\tfixture\nState:\tZ (zombie)\n", "", true},
		{"nul_only_zombie", "State:\tZ (zombie)\n", "\x00", true},
		{"live_empty_cmdline", "State:\tR (running)\n", "", false},
		{"missing_status", "", "", false},
		{"name_is_not_state", "Name:\tZ (zombie)\n", "", false},
		{"duplicate_state", "State:\tZ (zombie)\nState:\tZ (zombie)\n", "", false},
		{"truncated_state", "State:\tZ", "", false},
		{"unknown_nonempty_cmdline", "State:\tZ (zombie)\n", "unknown\x00", false},
		{"oversized_status", strings.Repeat("Name:\tfixture\n", 129) + "State:\tZ (zombie)\n", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			containerProbeEmptyXargs(t)
			f.writeProcess(t, "100", nil, containerProbeRider)
			if err := os.WriteFile(filepath.Join(f.root, "100", "cmdline"), []byte(tc.cmdline), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.status != "" {
				if err := os.WriteFile(filepath.Join(f.root, "100", "status"), []byte(tc.status), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f.writeProcess(t, "200", []string{"/opt/bin/codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls := f.probe(t)
			want := containerProbeOwn
			if !tc.complete {
				want += "\n" + codexProbeIncompleteSentinel
			}
			if out != want {
				t.Fatalf("probe = %q, want %q", out, want)
			}
			if calls != filepath.Join(f.root, "200", "exe")+"\n"+filepath.Join(f.root, "200", "fd", "3")+"\n" {
				t.Fatalf("empty or unverified process reached executable/FD read: %q", calls)
			}
		})
	}
}

// GNU xargs invokes its command for empty input; BSD xargs can also discard
// empty NUL records. Model both cases explicitly, preserving the empty argv
// elements. Records with nonempty text still pass through the real decoder.
// Bash's NUL-aware read does not interpret argument text on either CI platform.
func containerProbeEmptyXargs(t *testing.T) {
	t.Helper()
	realXargs, err := exec.LookPath("xargs")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	const script = `#!/bin/bash
[ "$1" = -0 ] || exit 1
shift
values=()
while IFS= read -r -d '' value; do values+=("$value"); done
if [ -n "$value" ]; then values+=("$value"); fi
nonempty=0
for value in "${values[@]}"; do
	if [ -n "$value" ]; then nonempty=1; fi
done
if [ "$nonempty" -eq 0 ]; then
	exec "$@" "${values[@]}"
fi
printf '%s\0' "${values[@]}" | "$PROBE_REAL_XARGS" -0 "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "xargs"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROBE_REAL_XARGS", realXargs)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The real Docker probe entry point receives only a fixed synthetic command's
// output in CI. No Docker daemon or real process table is contacted.
func TestCodexDockerOutputRequiresSingleConversation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		output  string
		wantErr bool
	}{
		{"one_conversation", containerProbeOwn + "\n", false},
		{"duplicate_conversation", containerProbeOwn + "\n" + containerProbeOwn + "\n", false},
		{"distinct_conversations", containerProbeOwn + "\n" + containerProbeRider + "\n", true},
		{"positive_before_oversized_line", containerProbeOwn + "\n" + strings.Repeat("x", 128*1024) + "\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			outputPath := filepath.Join(dir, "synthetic-output")
			if err := os.WriteFile(outputPath, []byte(tc.output), 0o600); err != nil {
				t.Fatal(err)
			}
			// Use shell builtins only; the fixture's PATH contains no real docker.
			script := "#!/bin/sh\nwhile IFS= read -r line; do printf '%s\\n' \"$line\"; done < \"$CODEX_SYNTHETIC_PROBE_OUTPUT\"\n"
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("CODEX_SYNTHETIC_PROBE_OUTPUT", outputPath)
			inst := &Instance{SandboxContainer: "synthetic-container", runtimeCodexHome: t.TempDir()}
			id, missing, err := inst.queryCodexSessionFromDockerProcFD()
			if missing != "" || (err != nil) != tc.wantErr {
				t.Fatalf("probe = (%q, %q, %v), want error=%v", id, missing, err, tc.wantErr)
			}
			if tc.wantErr {
				if id != "" {
					t.Fatalf("inconclusive probe returned a conversation: %q", id)
				}
			} else if id != "22222222-2222-4222-8222-222222222222" {
				t.Fatalf("complete unique positive = %q", id)
			}
			if inst.CodexSessionID != "" {
				t.Fatal("read-only probe changed the binding")
			}
		})
	}
}
