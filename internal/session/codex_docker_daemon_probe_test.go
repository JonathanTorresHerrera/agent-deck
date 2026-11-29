package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexDockerProcProbeExcludesSharedDaemonFiles(t *testing.T) {
	const rider = "/home/u/.codex/sessions/rollout-2026-11-29T00-00-00-11111111-1111-4111-8111-111111111111.jsonl"
	const own = "/home/u/.codex/sessions/rollout-2026-11-29T00-00-00-22222222-2222-4222-8222-222222222222.jsonl"
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"package binary", []string{"/srv/Agent Home/packages/app-server-daemon/bin/server"}},
		{"launcher with spaced script", []string{"node", "/srv/First Middle Last/packages/app-server-daemon/bin/server.js"}},
		{"codex app-server", []string{"/opt/bin/codex", "app-server"}},
		{"managed flag", []string{"codex", "serve", "--managed-daemon"}},
		{"managed flag value", []string{"node", "/opt/bin/codex", "--managed-daemon=1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeProc := func(pid string, argv []string, rollout string) {
				t.Helper()
				dir := filepath.Join(root, pid)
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
			writeProc("100", tc.argv, rider)
			probe := func() string {
				t.Helper()
				out, err := exec.Command("/bin/sh", "-c", codexProcFDProbeScript(root)).CombinedOutput()
				if err != nil {
					t.Fatalf("synthetic proc probe: %v", err)
				}
				return strings.TrimSpace(string(out))
			}
			if got := probe(); got != "" {
				t.Fatalf("daemon-only probe must exclude its rider, got %q", got)
			}
			writeProc("200", []string{"/opt/bin/codex", "resume", "--yolo"}, own)
			if got := probe(); got != own {
				t.Fatalf("probe = %q, want only pane-owned rollout %q", got, own)
			}
		})
	}
}

func TestCodexDockerProcProbeRejectsUnreadableClassification(t *testing.T) {
	for _, empty := range []bool{false, true} {
		root := t.TempDir()
		dir := filepath.Join(root, "100")
		if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o700); err != nil {
			t.Fatal(err)
		}
		if empty {
			if err := os.WriteFile(filepath.Join(dir, "cmdline"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("/home/u/.codex/sessions/rollout-unknown.jsonl", filepath.Join(dir, "fd", "3")); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("/bin/sh", "-c", codexProcFDProbeScript(root)).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != codexProbeIncompleteSentinel {
			t.Fatalf("missing/empty argv must be incomplete without rollout evidence: err=%v output=%q", err, out)
		}
	}
}

func TestCodexDockerProcProbeRefusesUnresolvedDaemonMarkers(t *testing.T) {
	const rider = "/home/u/.codex/sessions/rollout-2026-11-29T00-00-00-11111111-1111-4111-8111-111111111111.jsonl"
	const own = "/home/u/.codex/sessions/rollout-2026-11-29T00-00-00-22222222-2222-4222-8222-222222222222.jsonl"
	readlink, err := exec.LookPath("readlink")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"app-server", "--managed-daemon", "--managed-daemon=1"} {
		t.Run(marker, func(t *testing.T) {
			root := t.TempDir()
			bin := t.TempDir()
			calls := filepath.Join(bin, "readlink-calls")
			spy := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$PROBE_READLINK_CALLS\"\nexec \"$PROBE_REAL_READLINK\" \"$@\"\n"
			if err := os.WriteFile(filepath.Join(bin, "readlink"), []byte(spy), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("PROBE_READLINK_CALLS", calls)
			t.Setenv("PROBE_REAL_READLINK", readlink)
			writeProc := func(pid string, argv []string, rollout string) {
				t.Helper()
				dir := filepath.Join(root, pid)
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
			probe := func() string {
				t.Helper()
				out, err := exec.Command("/bin/sh", "-c", codexProcFDProbeScript(root)).CombinedOutput()
				if err != nil {
					t.Fatalf("synthetic proc probe: %v", err)
				}
				return strings.TrimSpace(string(out))
			}
			writeProc("100", []string{"node", "--require", "/tmp/preload.js", "/opt/bin/codex", marker}, rider)
			if got := probe(); got != codexProbeIncompleteSentinel {
				t.Fatalf("unresolved daemon must be incomplete without rider evidence, got %q", got)
			}
			if _, err := os.Stat(calls); !os.IsNotExist(err) {
				t.Fatalf("unresolved daemon must not read any FD: %v", err)
			}
			writeProc("200", []string{"/opt/bin/codex", "resume", "--yolo"}, own)
			if got := probe(); got != own+"\n"+codexProbeIncompleteSentinel {
				t.Fatalf("mixed probe must retain only own rollout plus incomplete status, got %q", got)
			}
			gotCalls, err := os.ReadFile(calls)
			if err != nil || string(gotCalls) != filepath.Join(root, "200", "fd", "3")+"\n" {
				t.Fatalf("mixed probe must read only the ordinary process FD: err=%v calls=%q", err, gotCalls)
			}
		})
	}
}

func TestCodexDockerProcProbePreservesUnresolvedOrdinaryLauncher(t *testing.T) {
	const own = "/home/u/.codex/sessions/rollout-2026-11-29T00-00-00-22222222-2222-4222-8222-222222222222.jsonl"
	root := t.TempDir()
	dir := filepath.Join(root, "100")
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o700); err != nil {
		t.Fatal(err)
	}
	argv := []string{"node", "--require", "/tmp/preload.js", "/opt/bin/codex", "resume", "--yolo"}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(argv, "\x00")+"\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(own, filepath.Join(dir, "fd", "3")); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", codexProcFDProbeScript(root)).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != own {
		t.Fatalf("ordinary unresolved launcher must retain its own rollout: err=%v output=%q", err, out)
	}
}
