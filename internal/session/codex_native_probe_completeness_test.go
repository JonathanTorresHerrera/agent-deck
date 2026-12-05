package session

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// No process is started: all platform adapters receive the same synthetic
// per-PID observations, including a positive path accompanied by a read error.
func TestCodexPlatformProbesRequireEveryOwnPID(t *testing.T) {
	const thread = "22222222-2222-4222-8222-222222222222"
	home := t.TempDir()
	other := filepath.Join(home, "sessions", "2026", "11", "29", "rollout-2026-11-29T00-00-00-33333333-3333-4333-8333-333333333333.jsonl")
	rollout := filepath.Join(home, "sessions", "2026", "11", "29", "rollout-2026-11-29T00-00-00-"+thread+".jsonl")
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
						return codexLsofFixtureOutput(pid, paths), err
					}
					inst := &Instance{runtimeCodexHome: home}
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
			home := t.TempDir()
			rollout := filepath.Join(home, "sessions", "2026", "11", "29", "rollout-2026-11-29T00-00-00-22222222-2222-4222-8222-222222222222.jsonl")
			nativeCalls, fallbackCalls := 0, 0
			var sequence []string
			procfdOpenVnodePaths = func(pid int) ([]string, error) {
				if pid != 101 {
					t.Fatalf("unexpected native PID %d", pid)
				}
				nativeCalls++
				sequence = append(sequence, "native")
				return nil, nativeFailure
			}
			codexLsofLookPath = func(string) (string, error) { return "/synthetic/lsof", nil }
			codexLsofOutput = func(pid int) ([]byte, error) {
				if pid != 101 {
					t.Fatalf("unexpected fallback PID %d", pid)
				}
				fallbackCalls++
				sequence = append(sequence, "lsof")
				if mode == "both_incomplete" {
					return codexLsofFixtureOutput(pid, []string{rollout}), fallbackFailure
				}
				return codexLsofFixtureOutput(pid, []string{rollout}), nil
			}
			id, missing, err := (&Instance{runtimeCodexHome: home}).queryCodexSessionFromHostNativeOrLsof()
			if nativeCalls != 1 || fallbackCalls != 1 || missing != "" {
				t.Fatalf("unexpected probe sequence: native=%d fallback=%d missing=%q", nativeCalls, fallbackCalls, missing)
			}
			if !reflect.DeepEqual(sequence, []string{"native", "lsof"}) {
				t.Fatalf("fallback must follow the native scan, got %v", sequence)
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

func TestCodexNativeConflictStopsFallback(t *testing.T) {
	const thread = "22222222-2222-4222-8222-222222222222"
	home := t.TempDir()
	rollout := filepath.Join(home, "sessions", "2026", "11", "29", "rollout-2026-11-29T00-00-00-"+thread+".jsonl")
	other := filepath.Join(home, "sessions", "2026", "11", "29", "rollout-2026-11-29T00-00-00-33333333-3333-4333-8333-333333333333.jsonl")
	if extractCodexSessionIDFromPath(rollout) != thread || extractCodexSessionIDFromPath(other) != "33333333-3333-4333-8333-333333333333" {
		t.Fatal("synthetic rollout paths must identify both distinct conversations")
	}
	failure := errors.New("synthetic later native failure")
	for _, tc := range []struct {
		name      string
		paths     [3][]string
		lastError error
		wantID    string
		ambiguous bool
	}{
		{"within_pid", [3][]string{{rollout, other}, nil, nil}, nil, "", true},
		{"across_pids", [3][]string{{rollout}, {other}, nil}, nil, "", true},
		{"conflict_and_error", [3][]string{{rollout}, {other}, nil}, failure, "", true},
		{"same_id", [3][]string{{rollout, rollout}, {rollout}, nil}, nil, thread, false},
		{"complete_absence", [3][]string{{"/dev/null"}, nil, nil}, nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldNative, oldLookPath, oldOutput := procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput
			oldProcesses := codexPaneProcesses
			t.Cleanup(func() {
				procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput = oldNative, oldLookPath, oldOutput
				codexPaneProcesses = oldProcesses
			})
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				return []codexPaneProcess{{pid: 101}, {pid: 202}, {pid: 303}}, nil
			}
			var calls []int
			procfdOpenVnodePaths = func(pid int) ([]string, error) {
				calls = append(calls, pid)
				switch pid {
				case 101:
					return tc.paths[0], nil
				case 202:
					return tc.paths[1], nil
				case 303:
					return tc.paths[2], tc.lastError
				default:
					t.Fatalf("unexpected native PID: %d", pid)
					return nil, errors.New("unexpected synthetic PID")
				}
			}
			lookups, fallbacks := 0, 0
			codexLsofLookPath = func(string) (string, error) {
				lookups++
				return "/synthetic/lsof", nil
			}
			codexLsofOutput = func(pid int) ([]byte, error) {
				fallbacks++
				// A later scan sees only A after B's descriptor has closed.
				return codexLsofFixtureOutput(pid, []string{rollout}), nil
			}
			inst := &Instance{CodexSessionID: thread, runtimeCodexHome: home}
			got, missing, err := inst.queryCodexSessionFromHostNativeOrLsof()
			if got != tc.wantID || missing != "" || errors.Is(err, errCodexProbeAmbiguous) != tc.ambiguous {
				t.Fatalf("probe = (%q, %q, %v), want ID=%q ambiguity=%v", got, missing, err, tc.wantID, tc.ambiguous)
			}
			if !tc.ambiguous && err != nil {
				t.Fatalf("complete native control failed: %v", err)
			}
			if tc.lastError != nil && !errors.Is(err, failure) {
				t.Fatalf("lost the accompanying native refusal: %v", err)
			}
			if !reflect.DeepEqual(calls, []int{101, 202, 303}) || lookups != 0 || fallbacks != 0 {
				t.Fatalf("unexpected scans: native=%v lsof lookup=%d output=%d", calls, lookups, fallbacks)
			}
			if inst.CodexSessionID != thread || inst.runtimeCodexHome != home {
				t.Fatal("probe changed the persisted identity or home")
			}
		})
	}
}
