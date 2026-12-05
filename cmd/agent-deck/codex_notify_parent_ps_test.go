package main

import (
	"errors"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestCodexNotifyPSParentObservation(t *testing.T) {
	for _, kind := range []string{"parent", "init", "read_error", "malformed", "zero", "negative"} {
		t.Run(kind, func(t *testing.T) {
			cause := errors.New("synthetic parent read refused")
			text, want := "321\n", 321
			var readErr error
			switch kind {
			case "init":
				text, want = "1\n", 1
			case "read_error":
				text, want, readErr = "", 0, cause
			case "malformed":
				text, want = "not-a-pid", 0
			case "zero":
				text, want = "0", 0
			case "negative":
				text, want = "-1", 0
			}
			reads := 0
			got, err := codexNotifyParentFromPS(func() ([]byte, error) {
				reads++
				return []byte(text), readErr
			})
			if reads != 1 || got != want {
				t.Fatalf("parent=%d reads=%d, want parent=%d and one observation", got, reads, want)
			}
			if want == 0 {
				if !errors.Is(err, session.ErrCodexPSArgvUncertain) || (readErr != nil && !errors.Is(err, cause)) {
					t.Fatalf("failed parent observation lost provenance or cause: %v", err)
				}
			} else if err != nil {
				t.Fatalf("complete parent observation refused: %v", err)
			}
		})
	}
}

func TestCodexNotifyPSParentFailureRequiresBinding(t *testing.T) {
	for _, kind := range []string{"read_error", "malformed", "zero", "negative"} {
		t.Run(kind, func(t *testing.T) {
			testCodexNotifyRequiresStoredBindingWithParent(t, func() ([]string, error) {
				return []string{"sh", "notify-wrapper"}, nil
			}, func() (int, error) {
				return codexNotifyParentFromPS(func() ([]byte, error) {
					switch kind {
					case "read_error":
						return nil, errors.New("synthetic parent read refused")
					case "malformed":
						return []byte("not-a-pid"), nil
					case "zero":
						return []byte("0"), nil
					default:
						return []byte("-1"), nil
					}
				})
			})
		})
	}
}

func TestCodexNotifyPSParentCompleteKeepsPane(t *testing.T) {
	previous := codexNotifyProcs
	t.Cleanup(func() { codexNotifyProcs = previous })
	codexNotifyProcs.parent = func() int { return 100 }
	codexNotifyProcs.argv = func(pid int) ([]string, error) {
		switch pid {
		case 100:
			return []string{"sh", "notify-wrapper"}, nil
		case 321:
			return []string{"/opt/bin/codex", "resume", "thread"}, nil
		default:
			t.Fatalf("unexpected ancestor: %d", pid)
			return nil, errors.New("unexpected ancestor")
		}
	}
	reads := 0
	codexNotifyProcs.ppid = func(pid int) (int, error) {
		if pid != 100 {
			t.Fatalf("unexpected parent lookup: %d", pid)
		}
		return codexNotifyParentFromPS(func() ([]byte, error) {
			reads++
			return []byte("321\n"), nil
		})
	}
	if got := classifyCodexNotifySource(); got != codexNotifyFromPane || reads != 1 {
		t.Fatalf("supported parent chain lost: source=%v reads=%d", got, reads)
	}
}
