package session

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// No process is started: all platform adapters receive the same synthetic
// per-PID observations, including a positive path accompanied by a read error.
func TestCodexPlatformProbesRequireEveryOwnPID(t *testing.T) {
	const thread = "22222222-2222-4222-8222-222222222222"
	const other = "/home/u/.codex/sessions/2026/11/29/rollout-2026-11-29T00-00-00-33333333-3333-4333-8333-333333333333.jsonl"
	const rollout = "/home/u/.codex/sessions/2026/11/29/rollout-2026-11-29T00-00-00-" + thread + ".jsonl"
	failure := errors.New("synthetic incomplete descriptor scan")
	for _, adapter := range []string{"native", "lsof", "procfd"} {
		t.Run(adapter, func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				paths   [2][]string
				errors  [2]error
				wantID  string
				wantErr bool
			}{
				{"complete_positive", [2][]string{{rollout}, {"/dev/null"}}, [2]error{}, thread, false},
				{"same_id_repeated", [2][]string{{rollout, rollout}, {rollout}}, [2]error{}, thread, false},
				{"distinct_ids_across_pids", [2][]string{{rollout}, {other}}, [2]error{}, "", true},
				{"distinct_ids_within_pid", [2][]string{{rollout, other}, {"/dev/null"}}, [2]error{}, "", true},
				{"complete_absence", [2][]string{{"/dev/null"}, {"/dev/null"}}, [2]error{}, "", false},
				{"positive_before_later_failure", [2][]string{{rollout}, nil}, [2]error{nil, failure}, "", true},
				{"earlier_failure_before_positive", [2][]string{nil, {rollout}}, [2]error{failure, nil}, "", true},
				{"same_pid_positive_with_error", [2][]string{{rollout}, {"/dev/null"}}, [2]error{failure, nil}, "", true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					oldNative, oldLookPath, oldOutput := procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput
					oldProcesses, oldFDs := codexPaneProcesses, codexRotationFDTargets
					t.Cleanup(func() {
						codexPaneProcesses, codexRotationFDTargets = oldProcesses, oldFDs
						procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput = oldNative, oldLookPath, oldOutput
					})
					var calls []int
					probe := func(pid int) ([]string, error) {
						calls = append(calls, pid)
						index := 0
						if pid == 202 {
							index = 1
						} else if pid != 101 {
							t.Fatalf("unexpected PID: %d", pid)
						}
						return tc.paths[index], tc.errors[index]
					}
					codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
						return []codexPaneProcess{{pid: 101}, {pid: 202}}, nil
					}
					codexRotationFDTargets = probe
					procfdOpenVnodePaths = probe
					codexLsofLookPath = func(name string) (string, error) {
						if name != "lsof" {
							t.Fatalf("unexpected executable lookup: %q", name)
						}
						return "/synthetic/lsof", nil
					}
					codexLsofOutput = func(pid int) ([]byte, error) {
						paths, err := probe(pid)
						return []byte(strings.Join(paths, "\n")), err
					}
					inst := &Instance{runtimeCodexHome: t.TempDir()}
					var got string
					var err error
					if adapter == "native" {
						got, err = inst.queryCodexSessionFromHostNative([]int{101, 202})
					} else if adapter == "procfd" {
						got, err = inst.queryCodexSessionFromHostProcFD()
					} else {
						var missing string
						got, missing, err = inst.queryCodexSessionFromHostLsof([]int{101, 202})
						if missing != "" {
							t.Fatalf("unexpected missing dependency: %q", missing)
						}
					}
					if got != tc.wantID || (err != nil) != tc.wantErr || ((tc.errors[0] != nil || tc.errors[1] != nil) && !errors.Is(err, failure)) {
						t.Fatalf("probe = (%q, %v), want ID=%q error=%v", got, err, tc.wantID, tc.wantErr)
					}
					if tc.wantErr && tc.errors[0] == nil && tc.errors[1] == nil && !strings.Contains(err.Error(), "multiple own conversations") {
						t.Fatalf("distinct conversations failed for an unrelated reason: %v", err)
					}
					if inst.CodexSessionID != "" {
						t.Fatal("probe changed the binding")
					}
					if !reflect.DeepEqual(calls, []int{101, 202}) {
						t.Fatalf("every own PID must be scanned exactly once, got %v", calls)
					}
				})
			}
		})
	}
}

func TestCodexNativeFallbackRetainsFailureProvenance(t *testing.T) {
	for _, mode := range []string{"complete_fallback", "both_incomplete"} {
		t.Run(mode, func(t *testing.T) {
			oldNative, oldLookPath, oldOutput := procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput
			oldProcesses := codexPaneProcesses
			t.Cleanup(func() {
				procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput = oldNative, oldLookPath, oldOutput
				codexPaneProcesses = oldProcesses
			})
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				return []codexPaneProcess{{pid: 101}}, nil
			}
			nativeFailure := errors.New("synthetic native refusal")
			fallbackFailure := errors.New("synthetic fallback refusal")
			nativeCalls, fallbackCalls := 0, 0
			procfdOpenVnodePaths = func(pid int) ([]string, error) {
				if pid != 101 {
					t.Fatalf("unexpected native PID %d", pid)
				}
				nativeCalls++
				return nil, nativeFailure
			}
			codexLsofLookPath = func(string) (string, error) { return "/synthetic/lsof", nil }
			codexLsofOutput = func(pid int) ([]byte, error) {
				if pid != 101 {
					t.Fatalf("unexpected fallback PID %d", pid)
				}
				fallbackCalls++
				if mode == "both_incomplete" {
					return []byte(containerProbeOwn), fallbackFailure
				}
				return []byte(containerProbeOwn), nil
			}
			id, missing, err := (&Instance{runtimeCodexHome: t.TempDir()}).queryCodexSessionFromHostNativeOrLsof()
			if nativeCalls != 1 || fallbackCalls != 1 || missing != "" {
				t.Fatalf("unexpected probe sequence: native=%d fallback=%d missing=%q", nativeCalls, fallbackCalls, missing)
			}
			if mode == "both_incomplete" {
				if id != "" || !errors.Is(err, nativeFailure) || !errors.Is(err, fallbackFailure) {
					t.Fatalf("lost either refusal cause: (%q, %v)", id, err)
				}
			} else if err != nil || id != "22222222-2222-4222-8222-222222222222" {
				t.Fatalf("complete fallback failed: (%q, %v)", id, err)
			}
		})
	}
}
