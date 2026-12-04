package session

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const containerProbeRider = "/home/u/.codex/sessions/2026/11/29/rollout-2026-11-29T00-00-00-11111111-1111-4111-8111-111111111111.jsonl"
const containerProbeOwn = "/home/u/.codex/sessions/2026/11/29/rollout-2026-11-29T00-00-00-22222222-2222-4222-8222-222222222222.jsonl"

// These CI-only controls run the actual fixed shell probe against owned
// synthetic proc files. They never inspect a real process or invoke Docker.
type containerOwnerProbeFixture struct {
	root  string
	calls string
}

func newContainerOwnerProbeFixture(t *testing.T) containerOwnerProbeFixture {
	t.Helper()
	readlink, err := exec.LookPath("readlink")
	if err != nil {
		t.Fatal(err)
	}
	f := containerOwnerProbeFixture{root: t.TempDir()}
	bin := t.TempDir()
	f.calls = filepath.Join(bin, "readlink-calls")
	spy := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$PROBE_READLINK_CALLS\"\nexec \"$PROBE_REAL_READLINK\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "readlink"), []byte(spy), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PROBE_READLINK_CALLS", f.calls)
	t.Setenv("PROBE_REAL_READLINK", readlink)
	return f
}

func (f containerOwnerProbeFixture) writeProcess(t *testing.T, pid string, argv []string, rollout string) {
	t.Helper()
	dir := filepath.Join(f.root, pid)
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(argv, "\x00")+"\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rollout, filepath.Join(dir, "fd", "3")); err != nil {
		t.Fatal(err)
	}
}

func writeContainerProbeExecutable(t *testing.T, dir, executable string) {
	t.Helper()
	if !filepath.IsAbs(executable) {
		executable = filepath.Join("/synthetic/bin", executable)
	}
	if err := os.Symlink(executable, filepath.Join(dir, "exe")); err != nil {
		t.Fatal(err)
	}
}

func (f containerOwnerProbeFixture) probe(t *testing.T) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", codexProcFDProbeScript(f.root))
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("synthetic owner probe: %v", err)
	}
	calls, err := os.ReadFile(f.calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out)), string(calls)
}

func TestCodexDockerProcProbeRequiresExecutableOwner(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"tail rollout reader", []string{"tail", "-f", containerProbeRider}},
		{"shell Codex data", []string{"sh", "/opt/bin/codex", "resume"}},
		{"Codex substring executable", []string{"/opt/bin/not-codex", "resume"}},
		{"Codex directory unrelated executable", []string{"/opt/codex/reader", "resume"}},
		{"unrelated Node script", []string{"node", "/opt/reader.js", "/opt/codex.js"}},
		{"unrelated Node script with maps", []string{"node", "--enable-source-maps", "/opt/reader.js", "/opt/codex.js"}},
		{"unsupported Node preload", []string{"node", "--require", "/tmp/preload.js", "/opt/codex.js"}},
		{"unsupported Node eval", []string{"node", "-e", "codex"}},
		{"unsupported Node script basename", []string{"node", "/opt/bin/codex", "resume"}},
		{"Node missing script", []string{"node", "--enable-source-maps"}},
		{"daemon flag after Node options", []string{"node", "--enable-source-maps", "/opt/codex.js", "app-server"}},
		{"managed flag after Node options", []string{"node", "--enable-source-maps", "/opt/codex.js", "--managed-daemon=1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			out, calls := f.probe(t)
			if out != codexProbeIncompleteSentinel || calls != "" {
				t.Fatalf("unverified owner must refuse before descriptors: output=%q calls=%q", out, calls)
			}
			// A lower-PID reader must never supply the first accepted rollout.
			f.writeProcess(t, "200", []string{"/opt/bin/codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls = f.probe(t)
			if out != containerProbeOwn+"\n"+codexProbeIncompleteSentinel {
				t.Fatalf("mixed scan must retain only the verified owner's rollout and uncertainty: %q", out)
			}
			if calls != filepath.Join(f.root, "200", "exe")+"\n"+filepath.Join(f.root, "200", "fd", "3")+"\n" {
				t.Fatalf("mixed scan inspected a non-owner descriptor: %q", calls)
			}
			if got := extractCodexSessionIDFromLsofOutput([]byte(out)); got != "22222222-2222-4222-8222-222222222222" {
				t.Fatalf("first emitted rollout ID = %q, want the verified owner's ID", got)
			}
		})
	}
}

func TestCodexDockerProcProbePackageMarkersRequireLauncherPosition(t *testing.T) {
	const daemon = "/srv/First Last/packages/app-server-daemon/bin/server.js"
	for _, tc := range []struct {
		name   string
		argv   []string
		shared bool
	}{
		{"package executable", []string{daemon}, true},
		{"package Node script", []string{"node", daemon}, true},
		{"package NodeJS script", []string{"nodejs", daemon}, true},
		{"package script after maps", []string{"node", "--enable-source-maps", daemon}, true},
		{"package script after repeated maps", []string{"node", "--enable-source-maps", "--enable-source-maps", daemon}, true},
		{"Codex prompt package data", []string{"codex", "explain " + daemon}, false},
		{"Codex exact package data", []string{"codex", daemon}, false},
		{"Node Codex package data", []string{"node", "/opt/codex.js", daemon}, false},
		{"Node maps Codex package data", []string{"node", "--enable-source-maps", "/opt/codex.js", daemon}, false},
		{"unrelated script package data", []string{"node", "/opt/reader.js", daemon}, false},
		{"unsupported launcher package data", []string{"node", "--require", "/opt/preload.js", daemon}, false},
		{"package data before daemon flag", []string{"codex", daemon, "app-server"}, false},
		{"package data after daemon flag", []string{"codex", "app-server", daemon}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			want := codexProbeIncompleteSentinel
			if tc.shared {
				want = ""
			}
			out, calls := f.probe(t)
			if out != want || calls != "" {
				t.Fatalf("launcher-only package exclusion: output=%q want=%q calls=%q", out, want, calls)
			}
			f.writeProcess(t, "200", []string{"codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls = f.probe(t)
			wantMixed := containerProbeOwn
			if !tc.shared {
				wantMixed += "\n" + codexProbeIncompleteSentinel
			}
			if out != wantMixed || calls != filepath.Join(f.root, "200", "exe")+"\n"+filepath.Join(f.root, "200", "fd", "3")+"\n" {
				t.Fatalf("mixed scan must exclude marked descriptors: output=%q want=%q calls=%q", out, wantMixed, calls)
			}
		})
	}
}

func TestCodexDockerProcProbeRetainsSupportedOwners(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"Codex executable", []string{"/opt/bin/codex", "resume"}},
		{"Codex exe case", []string{"/opt/bin/CODEX.EXE", "resume"}},
		{"spaced Codex executable", []string{"/opt/First Last/codex", "resume"}},
		{"Node Codex script", []string{"/usr/bin/node", "/opt/codex.js", "resume"}},
		{"spaced Node script", []string{"node", "/opt/First Last/codex.js", "resume"}},
		{"NodeJS Codex script case", []string{"NODEJS", "/opt/CODEX.JS", "resume"}},
		{"Node maps Codex script", []string{"node", "--enable-source-maps", "/opt/codex.js", "resume"}},
		{"Node repeated maps", []string{"node", "--enable-source-maps", "--enable-source-maps", "/opt/codex.js", "resume"}},
		{"Node prompt with newlines", []string{"node", "/opt/codex.js", "explain\napp-server\n--managed-daemon"}},
		{"resume app-server prompt", []string{"codex", "resume", "thread", "app-server"}},
		{"resume managed prompt", []string{"codex", "resume", "thread", "--managed-daemon"}},
		{"resume valued managed prompt", []string{"codex", "resume", "thread", "--managed-daemon=1"}},
		{"Node resume daemon prompt", []string{"node", "/opt/codex.js", "resume", "thread", "app-server"}},
		{"config value is data", []string{"codex", "--config", "app-server", "resume", "thread"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "100"), tc.argv[0])
			out, calls := f.probe(t)
			if out != containerProbeOwn || calls != filepath.Join(f.root, "100", "exe")+"\n"+filepath.Join(f.root, "100", "fd", "3")+"\n" {
				t.Fatalf("verified owner must retain its exact descriptor: output=%q calls=%q", out, calls)
			}
		})
	}
}

func TestCodexDockerProcProbeRefusesExecutableMismatch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		argv       []string
		executable string
	}{
		{"native argv on shell", []string{"codex", "resume"}, "/bin/sh"},
		{"native argv on Node", []string{"codex", "resume"}, "/usr/bin/node"},
		{"Node argv on shell", []string{"node", "/opt/codex.js", "resume"}, "/bin/sh"},
		{"Node argv on native", []string{"node", "/opt/codex.js", "resume"}, "/opt/bin/codex"},
		{"missing executable", []string{"codex", "resume"}, ""},
		{"relative executable", []string{"codex", "resume"}, "codex"},
		{"deleted executable", []string{"codex", "resume"}, "/opt/bin/codex (deleted)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			if tc.executable != "" {
				if err := os.Symlink(tc.executable, filepath.Join(f.root, "100", "exe")); err != nil {
					t.Fatal(err)
				}
			}
			expectedImageRead := ""
			if tc.executable != "" {
				expectedImageRead = filepath.Join(f.root, "100", "exe") + "\n"
			}
			out, calls := f.probe(t)
			if out != codexProbeIncompleteSentinel || calls != expectedImageRead {
				t.Fatalf("mismatched executable must refuse before descriptor reads: output=%q calls=%q", out, calls)
			}
			f.writeProcess(t, "200", []string{"codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls = f.probe(t)
			if out != containerProbeOwn+"\n"+codexProbeIncompleteSentinel || calls != expectedImageRead+expectedImageRead+filepath.Join(f.root, "200", "exe")+"\n"+filepath.Join(f.root, "200", "fd", "3")+"\n" {
				t.Fatalf("mixed evidence must retain only verified owner and uncertainty: output=%q calls=%q", out, calls)
			}
		})
	}
}
