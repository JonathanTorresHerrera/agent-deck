//go:build linux

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	native "github.com/asheshgoplani/agent-deck/internal/nativeprovider"
)

func TestChainMetadataCloseFailure(t *testing.T) {
	for _, kind := range []string{"success", "invalid", "close_error", "invalid_and_close_error"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			body := []byte(`{"protocol":"synthetic"}`)
			if kind == "invalid" || kind == "invalid_and_close_error" {
				body = []byte(`{"unknown":true}`)
			}
			path := filepath.Join(root, "admission.json")
			if os.WriteFile(path, body, 0600) != nil {
				t.Fatal("metadata fixture")
			}
			closes := 0
			var held *os.File
			var value admission
			err := readMetadataAt(root, "admission.json", &value, func(file *os.File) error {
				closes++
				held = file
				if err := file.Close(); err != nil {
					t.Fatal("real metadata close")
				}
				if kind == "close_error" || kind == "invalid_and_close_error" {
					return errors.New("synthetic close error")
				}
				return nil
			})
			if closes != 1 || held == nil {
				t.Fatal("metadata descriptor was not closed exactly once")
			}
			if _, err := held.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatal("metadata descriptor remained open")
			}
			if (err == nil) != (kind == "success") {
				t.Fatal("metadata acceptance ignored decode or close failure")
			}
			if kind == "success" && value.Protocol != "synthetic" {
				t.Fatal("successful metadata decode changed")
			}
		})
	}
}

func TestChainPublicationCloseFailure(t *testing.T) {
	for _, kind := range []string{"success", "file_close_error", "directory_close_error"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			name := "proxy-result.json"
			pending := filepath.Join(root, "."+name+".pending")
			fileCloses, directoryCloses := 0, 0
			err := publishAt(root, name, map[string]any{"passed": true}, func(file *os.File) error {
				info, err := file.Stat()
				if err != nil {
					t.Fatal("close fixture descriptor")
				}
				if info.IsDir() {
					directoryCloses++
					if _, err := os.Stat(pending); err != nil {
						t.Error("pending fence removed before directory close settled")
					}
				} else {
					fileCloses++
				}
				if err := file.Close(); err != nil {
					t.Fatal("real publication close")
				}
				if (info.IsDir() && kind == "directory_close_error") || (!info.IsDir() && kind == "file_close_error") {
					return errors.New("synthetic publication close error")
				}
				return nil
			})
			wantDirectoryCloses := 1
			if kind == "file_close_error" {
				wantDirectoryCloses = 0
			}
			if fileCloses != 1 || directoryCloses != wantDirectoryCloses || (err == nil) != (kind == "success") {
				t.Fatal("publication ignored a close failure or retried cleanup")
			}
			_, pendingErr := os.Lstat(pending)
			if kind == "success" {
				if !errors.Is(pendingErr, os.ErrNotExist) {
					t.Fatal("successful publication retained pending")
				}
				body, err := os.ReadFile(filepath.Join(root, name))
				info, statErr := os.Stat(filepath.Join(root, name))
				if err != nil || statErr != nil || string(body) != `{"passed":true}` || info.Mode().Perm() != 0600 {
					t.Fatal("settled publication did not persist exact private bytes")
				}
			} else if pendingErr != nil {
				t.Fatal("failed publication removed its pending fence")
			}
			if kind == "file_close_error" {
				if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed file close published a final record")
				}
			}
		})
	}
}

func TestChainClosesBeforePublication(t *testing.T) {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: t.TempDir() + "/proxy.sock", Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := listener.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	called := false
	err = closeThenPublish(listener.Close, func() error {
		called = true
		if conn, err := listener.AcceptUnix(); !errors.Is(err, net.ErrClosed) {
			if conn != nil {
				_ = conn.Close()
			}
			t.Fatal("publication reached a listener that was not closed")
		}
		return nil
	})
	if err != nil || !called {
		t.Fatal("successful listener cleanup must allow publication")
	}
}

func TestChainCloseFailureRefusesPublication(t *testing.T) {
	called := false
	err := closeThenPublish(func() error { return closed }, func() error {
		called = true
		return nil
	})
	if err == nil || called {
		t.Fatal("listener close failure published success")
	}
}

func TestChainPreservesPublicationFailure(t *testing.T) {
	closedListener := false
	cause := errors.New("publication failed")
	err := closeThenPublish(func() error { closedListener = true; return nil }, func() error { return cause })
	if !closedListener || !errors.Is(err, cause) {
		t.Fatal("publication failure or listener cleanup was lost")
	}
}

func TestChainConnectionClose(t *testing.T) {
	for _, kind := range []string{"complete", "incomplete", "close_error", "exchange_error", "both_errors"} {
		t.Run(kind, func(t *testing.T) {
			primary := errors.New("synthetic exchange failure")
			closeFailure := errors.New("synthetic close failure")
			wantPrimary := kind == "exchange_error" || kind == "both_errors"
			wantClose := kind == "close_error" || kind == "both_errors"
			exchanges, closes, publications := 0, 0, 0
			done, err := exchangeThenClose(func() error {
				closes++
				if exchanges != 1 || publications != 0 {
					t.Fatal("connection closed outside the exchange-publication boundary")
				}
				if wantClose {
					return closeFailure
				}
				return nil
			}, func() (bool, error) {
				exchanges++
				if wantPrimary {
					return false, primary
				}
				return kind != "incomplete", nil
			})
			if err == nil && done {
				publications++
			}
			if exchanges != 1 || closes != 1 || errors.Is(err, primary) != wantPrimary || errors.Is(err, closeFailure) != wantClose {
				t.Fatal("exchange or close error was lost, or operation retried")
			}
			if wantClose && (!errors.Is(err, closed) || done) {
				t.Fatal("late connection close failure admitted completion")
			}
			if (publications == 1) != (kind == "complete") {
				t.Fatal("publication escaped connection settlement")
			}
		})
	}
}

func TestChainActionThread(t *testing.T) {
	for _, operation := range []string{"answer", "stop"} {
		t.Run(operation, func(t *testing.T) {
			for _, kind := range []string{"ready", "other", "missing"} {
				t.Run(kind, func(t *testing.T) {
					counts := map[string]int{"observe": 2, "answer": 0, "receipt": 0, "stop": 0}
					originals := map[string]native.Request{}
					request := native.Request{Operation: operation, CommandID: "synthetic-command", Expected: &native.Expected{NativeThreadID: "ready-thread"}}
					if kind == "other" {
						request.Expected.NativeThreadID = "other-thread"
					} else if kind == "missing" {
						request.Expected = nil
					}
					forwards := 0
					original, err := admitRequest(request, "ready-thread", counts, originals)
					if err == nil {
						forwards++
					}
					if kind == "ready" {
						if err != nil || original != nil || forwards != 1 || counts[operation] != 1 || len(originals) != 1 || originals[request.CommandID].Expected.NativeThreadID != "ready-thread" {
							t.Fatal("ready-thread action was not admitted exactly once")
						}
					} else if !errors.Is(err, closed) || original != nil || forwards != 0 || counts["answer"] != 0 || counts["stop"] != 0 || len(originals) != 0 {
						t.Fatal("unbound action counted or forwarded")
					}
					if counts["observe"] != 2 || counts["receipt"] != 0 {
						t.Fatal("unrelated evidence changed")
					}
				})
			}
		})
	}
}

func TestAcceptedConnectionKeepsOriginalCutoff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spent time.Duration
	}{
		{"fresh", 0},
		{"late", 4 * time.Second},
		{"expired", 6 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accepted := time.Now().Add(-tc.spent)
			var socketCutoff time.Time
			active, cancel, err := acceptedConnectionContext(context.Background(), accepted, func(cutoff time.Time) error {
				socketCutoff = cutoff
				return nil
			})
			if err != nil {
				t.Fatal("connection deadline")
			}
			defer cancel()
			forwardCutoff, ok := active.Deadline()
			if !ok || !forwardCutoff.Equal(accepted.Add(5*time.Second)) || !socketCutoff.Equal(forwardCutoff) {
				t.Fatal("forwarding reset the accepted connection cutoff")
			}
			if tc.spent > 5*time.Second && !errors.Is(active.Err(), context.DeadlineExceeded) {
				t.Fatal("expired connection gained forwarding time")
			}
		})
	}
}

func TestAcceptedConnectionPreservesParentCancellation(t *testing.T) {
	parentCutoff := time.Now().Add(time.Second)
	parent, stop := context.WithDeadline(context.Background(), parentCutoff)
	defer stop()
	var socketCutoff time.Time
	active, cancel, err := acceptedConnectionContext(parent, time.Now(), func(cutoff time.Time) error {
		socketCutoff = cutoff
		return nil
	})
	if err != nil {
		t.Fatal("connection deadline")
	}
	defer cancel()
	forwardCutoff, ok := active.Deadline()
	if !ok || !forwardCutoff.Equal(parentCutoff) || !socketCutoff.Equal(parentCutoff) {
		t.Fatal("connection widened its parent cutoff")
	}
	stop()
	if !errors.Is(active.Err(), context.Canceled) {
		t.Fatal("forwarding ignored parent cancellation")
	}
}

func TestAcceptedConnectionDeadlineFailureRefusesContext(t *testing.T) {
	active, cancel, err := acceptedConnectionContext(context.Background(), time.Now(), func(time.Time) error { return closed })
	if err == nil || active != nil || cancel != nil {
		t.Fatal("failed socket deadline admitted forwarding")
	}
}

func TestChainRequiresAppliedAnswerRecovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		request  native.Request
		response native.Response
		passed   bool
		finished bool
	}{
		{"applied recovery", native.Request{Operation: "receipt"}, native.Response{Status: "receipt", Receipt: &native.Receipt{Operation: "answer", Outcome: "applied"}}, true, false},
		{"receipt conflict", native.Request{Operation: "receipt"}, native.Response{Status: "refused", Code: "receipt_conflict"}, false, false},
		{"refused answer", native.Request{Operation: "receipt"}, native.Response{Status: "receipt", Receipt: &native.Receipt{Operation: "answer", Outcome: "refused"}}, false, false},
		{"indeterminate answer", native.Request{Operation: "receipt"}, native.Response{Status: "receipt", Receipt: &native.Receipt{Operation: "answer", Outcome: "indeterminate"}}, false, false},
		{"missing receipt", native.Request{Operation: "receipt"}, native.Response{Status: "receipt"}, false, false},
		{"direct answer is not recovery", native.Request{Operation: "answer"}, native.Response{Status: "receipt", Receipt: &native.Receipt{Operation: "answer", Outcome: "applied"}}, false, false},
		{"stop receipt is not answer recovery", native.Request{Operation: "receipt"}, native.Response{Status: "receipt", Receipt: &native.Receipt{Operation: "stop", Outcome: "applied"}}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := chainEvidence{lostAnswerAck: true, observed: 2}
			counts := map[string]int{"answer": 1, "stop": 1, "receipt": 2, "observe": 2}
			if done := evidence.receipt(tc.request, tc.response); done != tc.finished {
				t.Fatalf("receipt finished = %v, want %v", done, tc.finished)
			}
			// Reproduce the original false-pass sequence: an applied Stop
			// follows the Answer lookup, with every original count satisfied.
			stop := native.Response{Status: "receipt", Receipt: &native.Receipt{Operation: "stop", Outcome: "applied"}}
			if !evidence.receipt(native.Request{Operation: "receipt"}, stop) {
				t.Fatal("applied Stop receipt did not finish the sequence")
			}
			if got := evidence.passed(counts); got != tc.passed {
				t.Fatalf("chain passed = %v, want %v", got, tc.passed)
			}
		})
	}
}

func TestChainStillRequiresLostAckAndExactCounts(t *testing.T) {
	counts := map[string]int{"answer": 1, "stop": 1, "receipt": 2, "observe": 2}
	if (chainEvidence{answerApplied: true, observed: 2}).passed(counts) {
		t.Fatal("accepted a chain without the lost Answer acknowledgment")
	}
	for operation, expected := range counts {
		for _, delta := range []int{-1, 1} {
			counts[operation] = expected + delta
			if (chainEvidence{lostAnswerAck: true, answerApplied: true, observed: 2}).passed(counts) {
				t.Fatalf("accepted %s count %d", operation, counts[operation])
			}
			counts[operation] = expected
		}
	}
}

func TestChainDoesNotFinishOnUnappliedStop(t *testing.T) {
	for _, outcome := range []string{"refused", "indeterminate"} {
		evidence := chainEvidence{lostAnswerAck: true, answerApplied: true, observed: 2}
		response := native.Response{Status: "receipt", Receipt: &native.Receipt{Operation: "stop", Outcome: outcome}}
		if evidence.receipt(native.Request{Operation: "receipt"}, response) {
			t.Fatalf("%s Stop receipt finished the chain", outcome)
		}
	}
}

// Preserve the exact request census while varying successfully delivered
// observations: two refused observe exchanges must never yield a passing chain.
func TestChainRequiresTwoDeliveredObservations(t *testing.T) {
	counts := map[string]int{"answer": 1, "stop": 1, "receipt": 2, "observe": 2}
	for _, observed := range []int{0, 1, 2, 3} {
		evidence := chainEvidence{lostAnswerAck: true, answerApplied: true, observed: observed}
		if got := evidence.passed(counts); got != (observed == 2) {
			t.Fatalf("chain passed = %v with %d delivered observations", got, observed)
		}
	}
}

func TestChainAccountsOnlyDeliveredObservations(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses [2]string
		passed   bool
	}{
		{"both-delivered", [2]string{"observed", "observed"}, true},
		{"first-refused", [2]string{"refused", "observed"}, false},
		{"second-refused", [2]string{"observed", "refused"}, false},
		{"both-refused", [2]string{"refused", "refused"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := chainEvidence{lostAnswerAck: true, answerApplied: true}
			counts := map[string]int{"answer": 1, "stop": 1, "receipt": 2, "observe": 2}
			for _, status := range tc.statuses {
				if evidence.delivered(native.Request{Operation: "observe"}, native.Response{Status: status}) {
					t.Fatal("observation exchange finished the chain")
				}
			}
			if got := evidence.passed(counts); got != tc.passed {
				t.Fatalf("chain passed = %v for delivered statuses %v, want %v", got, tc.statuses, tc.passed)
			}
		})
	}
}
