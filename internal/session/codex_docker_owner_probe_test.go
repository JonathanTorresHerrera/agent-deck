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
		name     string
		argv     []string
		excluded bool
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
		{"unrelated script package data", []string{"node", "/opt/reader.js", daemon}, true},
		{"unsupported launcher package data", []string{"node", "--require", "/opt/preload.js", daemon}, false},
		{"package data before daemon flag", []string{"codex", daemon, "app-server"}, false},
		{"package data after daemon flag", []string{"codex", "app-server", daemon}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "100"), tc.argv[0])
			want := codexProbeIncompleteSentinel
			if tc.excluded {
				want = ""
			}
			expectedExcludedRead := ""
			if tc.excluded {
				expectedExcludedRead = filepath.Join(f.root, "100", "exe") + "\n"
			}
			out, calls := f.probe(t)
			if out != want || calls != expectedExcludedRead {
				t.Fatalf("launcher-only package exclusion: output=%q want=%q calls=%q", out, want, calls)
			}
			f.writeProcess(t, "200", []string{"codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls = f.probe(t)
			wantMixed := containerProbeOwn
			if !tc.excluded {
				wantMixed += "\n" + codexProbeIncompleteSentinel
			}
			if out != wantMixed || calls != expectedExcludedRead+expectedExcludedRead+filepath.Join(f.root, "200", "exe")+"\n"+filepath.Join(f.root, "200", "fd", "3")+"\n" {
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

func TestCodexDockerProcProbeRequiresSharedExecutableEvidence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		argv       []string
		executable string
		complete   bool
		readFails  bool
	}{
		{"native daemon", []string{"codex", "app-server"}, "/opt/bin/codex", true, false},
		{"Node daemon", []string{"node", "/opt/codex.js", "app-server"}, "/usr/bin/node", true, false},
		{"package executable", []string{"/srv/app-server-daemon/bin/server"}, "/srv/app-server-daemon/bin/server", true, false},
		{"package Node script", []string{"node", "/srv/app-server-daemon/server.js"}, "/usr/bin/node", true, false},
		{"missing image", []string{"codex", "app-server"}, "", false, false},
		{"native argv on shell", []string{"codex", "app-server"}, "/bin/sh", false, false},
		{"Node argv on native", []string{"node", "/opt/codex.js", "app-server"}, "/opt/bin/codex", false, false},
		{"package argv on shell", []string{"/srv/app-server-daemon/bin/server"}, "/bin/sh", false, false},
		{"deleted native image", []string{"codex", "app-server"}, "/opt/bin/codex (deleted)", false, false},
		{"relative Node image", []string{"node", "/opt/codex.js", "app-server"}, "node", false, false},
		{"unreadable Node image", []string{"node", "/opt/codex.js", "app-server"}, "/usr/bin/node", false, true},
		{"package image behind native argv", []string{"codex", "app-server"}, "/srv/app-server-daemon/bin/codex", false, false},
		{"package image behind Node argv", []string{"node", "/opt/codex.js", "app-server"}, "/srv/app-server-daemon/bin/node", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			exe := filepath.Join(f.root, "100", "exe")
			if tc.executable != "" {
				if err := os.Symlink(tc.executable, exe); err != nil {
					t.Fatal(err)
				}
			}
			if tc.readFails {
				t.Setenv("PROBE_REAL_READLINK", filepath.Join(t.TempDir(), "unavailable-readlink"))
			}
			out, calls := f.probe(t)
			want, expectedReads := codexProbeIncompleteSentinel, ""
			if tc.complete {
				want = ""
			}
			if tc.executable != "" {
				expectedReads = exe + "\n"
			}
			if out != want || calls != expectedReads {
				t.Fatalf("shared exclusion must verify its image without any FD reads: output=%q want=%q calls=%q", out, want, calls)
			}
			if tc.readFails {
				return // The failing transport also covers the separate owner's image.
			}
			f.writeProcess(t, "200", []string{"codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls = f.probe(t)
			want = containerProbeOwn
			if !tc.complete {
				want += "\n" + codexProbeIncompleteSentinel
			}
			if out != want || calls != expectedReads+expectedReads+filepath.Join(f.root, "200", "exe")+"\n"+filepath.Join(f.root, "200", "fd", "3")+"\n" {
				t.Fatalf("mixed scan must retain uncertainty and never shared descriptors: output=%q want=%q calls=%q", out, want, calls)
			}
		})
	}
}

func TestCodexDockerProcProbeUnrelatedNodeRequiresRuntimeEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, executable string
	}{
		{"missing image", ""},
		{"native image", "/opt/bin/codex"},
		{"shell image", "/bin/sh"},
		{"deleted image", "/usr/bin/node (deleted)"},
		{"relative image", "node"},
		{"package image", "/srv/app-server-daemon/bin/node"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", []string{"node", "/opt/helper.js", containerProbeRider}, containerProbeRider)
			exe := filepath.Join(f.root, "100", "exe")
			if tc.executable != "" {
				if err := os.Symlink(tc.executable, exe); err != nil {
					t.Fatal(err)
				}
			}
			out, calls := f.probe(t)
			wantCalls := ""
			if tc.executable != "" {
				wantCalls = exe + "\n"
			}
			if out != codexProbeIncompleteSentinel || calls != wantCalls {
				t.Fatalf("unverified Node identity must remain incomplete without FD reads: output=%q calls=%q", out, calls)
			}
		})
	}
}

func TestCodexDockerNodeExclusion(t *testing.T) {
	for _, tc := range []struct {
		name, executable string
		argv             []string
		complete, read   bool
	}{
		{"known_extensionless", "/usr/bin/node", []string{"node", "/opt/worker"}, true, true},
		{"known_extensionless_maps", "/usr/bin/node", []string{"node", "--enable-source-maps", "/opt/worker"}, true, true},
		{"known_extensionless_nodejs", "/usr/bin/nodejs", []string{"nodejs", "/opt/First Last/worker"}, true, true},
		{"repl", "/usr/bin/node", []string{"node"}, true, true},
		{"repl_nodejs", "/usr/bin/nodejs", []string{"nodejs"}, true, true},
		{"repl_maps", "/usr/bin/node", []string{"node", "--enable-source-maps"}, true, true},
		{"repl_empty_script", "/usr/bin/node", []string{"node", ""}, false, false},
		{"repl_missing_image", "", []string{"node"}, false, false},
		{"repl_shell_image", "/bin/sh", []string{"node"}, false, true},
		{"repl_native_image", "/opt/bin/codex", []string{"node"}, false, true},
		{"repl_deleted_image", "/usr/bin/node (deleted)", []string{"node"}, false, true},
		{"repl_relative_image", "node", []string{"node"}, false, true},
		{"repl_package_image", "/srv/app-server-daemon/bin/node", []string{"node"}, false, true},
		{"unsupported_option", "/usr/bin/node", []string{"node", "--no-warnings", "/opt/worker"}, true, true},
		{"unrelated_option_script", "/usr/bin/node", []string{"node", "--no-warnings", "/opt/worker.js"}, true, true},
		{"unrelated_preload", "/usr/bin/node", []string{"node", "--require", "/opt/preload.js", "/opt/worker.js"}, true, true},
		{"option_codex_script", "/usr/bin/node", []string{"node", "--no-warnings", "/opt/codex.js"}, false, false},
		{"option_package_script", "/usr/bin/node", []string{"node", "--no-warnings", "/srv/app-server-daemon/bin/server"}, false, false},
		{"option_codex_data", "/usr/bin/node", []string{"node", "--no-warnings", "/opt/worker.js", "codex"}, false, false},
		{"option_missing_image", "", []string{"node", "--no-warnings", "/opt/worker.js"}, false, false},
		{"option_shell_image", "/bin/sh", []string{"node", "--no-warnings", "/opt/worker.js"}, false, true},
		{"option_deleted_image", "/usr/bin/node (deleted)", []string{"node", "--no-warnings", "/opt/worker.js"}, false, true},
		{"option_package_image", "/srv/app-server-daemon/bin/node", []string{"node", "--no-warnings", "/opt/worker.js"}, false, true},
		{"unsupported_codex_basename", "/usr/bin/node", []string{"node", "/opt/bin/codex", "app-server"}, false, false},
		{"missing_image", "", []string{"node", "/opt/worker"}, false, false},
		{"shell_image", "/bin/sh", []string{"node", "/opt/worker"}, false, true},
		{"native_image", "/opt/bin/codex", []string{"node", "/opt/worker"}, false, true},
		{"deleted_image", "/usr/bin/node (deleted)", []string{"node", "/opt/worker"}, false, true},
		{"relative_image", "node", []string{"node", "/opt/worker"}, false, true},
		{"package_image", "/srv/app-server-daemon/bin/node", []string{"node", "/opt/worker"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			exe := filepath.Join(f.root, "100", "exe")
			if tc.executable != "" {
				if err := os.Symlink(tc.executable, exe); err != nil {
					t.Fatal(err)
				}
			}
			f.writeProcess(t, "200", []string{"codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls := f.probe(t)
			want := containerProbeOwn
			if !tc.complete {
				want += "\n" + codexProbeIncompleteSentinel
			}
			wantCalls := ""
			if tc.read {
				wantCalls = exe + "\n"
			}
			wantCalls += filepath.Join(f.root, "200", "exe") + "\n" + filepath.Join(f.root, "200", "fd", "3") + "\n"
			if out != want || calls != wantCalls {
				t.Fatalf("only the verified native owner may supply a rollout: output=%q want=%q calls=%q want=%q", out, want, calls, wantCalls)
			}
		})
	}
}
