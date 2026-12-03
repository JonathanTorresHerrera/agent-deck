package fleet

import (
	"fmt"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// observeCounter is an AuthGate that always allows and counts Observe calls.
type observeCounter struct{ observed int }

func (g *observeCounter) Allow() (bool, string) { return true, "" }

func (g *observeCounter) Observe(*session.Instance, VerifyReport, error) { g.observed++ }

// B6. A restart refused because an account switch holds the session did
// nothing: no boot, so no failure. It must neither trip the consecutive-failure
// brake (even at MaxFailures 1) nor reach the auth gate, and it is reported as
// skipped with the reason, never as failed.
func TestRecoverSkipsASessionWhoseSwitchIsInProgress(t *testing.T) {
	r := &recorder{}
	rec := newTestRecoverer(r, func(*session.Instance) VerifyReport { return bootedReport() })
	rec.Restart = func(inst *session.Instance) error {
		r.restarts = append(r.restarts, inst.Title)
		return fmt.Errorf("restart session %s: %w", inst.ID, session.ErrSwitchInProgress)
	}
	rec.MaxFailures = 1
	gate := &observeCounter{}
	rec.AuthGate = gate

	sum := rec.Recover(downAssessment("a", "b", "c"))

	if len(r.restarts) != 3 {
		t.Fatalf("restarts = %v, want every session tried", r.restarts)
	}
	if sum.Halted {
		t.Fatalf("Halted = true (%s), want a switch in progress never to trip the failure brake", sum.HaltReason)
	}
	if sum.Failed != 0 || sum.Skipped != 3 || sum.Attempted != 0 {
		t.Errorf("summary = %+v, want 0 failed / 3 skipped / 0 attempted", sum)
	}
	if gate.observed != 0 {
		t.Errorf("AuthGate.Observe called %d times, want 0: no boot happened", gate.observed)
	}
	if len(r.verified) != 0 || len(r.persists) != 0 {
		t.Errorf("verified=%v persists=%v, want nothing verified or persisted", r.verified, r.persists)
	}
	for _, res := range sum.Results {
		if res.Outcome != OutcomeSkipped {
			t.Errorf("result %q outcome = %q, want skipped", res.Title, res.Outcome)
		}
		if !strings.Contains(res.Reason, "switch") {
			t.Errorf("result %q reason = %q, want it to name the switch", res.Title, res.Reason)
		}
	}
}

// A restart refused because an account switch committed after the assessment
// loaded the session did nothing either: it is skipped with the reason, never
// failed, and neither trips the brake nor reaches the auth gate.
func TestRecoverSkipsASessionWhoseRecordChangedSinceTheAssessment(t *testing.T) {
	r := &recorder{}
	rec := newTestRecoverer(r, func(*session.Instance) VerifyReport { return bootedReport() })
	rec.Restart = func(inst *session.Instance) error {
		r.restarts = append(r.restarts, inst.Title)
		return fmt.Errorf("restart session %s: %w", inst.ID, session.ErrStaleSessionRecord)
	}
	rec.MaxFailures = 1
	gate := &observeCounter{}
	rec.AuthGate = gate

	sum := rec.Recover(downAssessment("a", "b", "c"))

	if len(r.restarts) != 3 {
		t.Fatalf("restarts = %v, want every session tried", r.restarts)
	}
	if sum.Halted {
		t.Fatalf("Halted = true (%s), want a stale record never to trip the failure brake", sum.HaltReason)
	}
	if sum.Failed != 0 || sum.Skipped != 3 || sum.Attempted != 0 {
		t.Errorf("summary = %+v, want 0 failed / 3 skipped / 0 attempted", sum)
	}
	if gate.observed != 0 {
		t.Errorf("AuthGate.Observe called %d times, want 0: no boot happened", gate.observed)
	}
	for _, res := range sum.Results {
		if res.Outcome != OutcomeSkipped || !strings.Contains(res.Reason, "changed since the assessment") {
			t.Errorf("result %q = %q (%q), want skipped as changed since the assessment", res.Title, res.Outcome, res.Reason)
		}
	}
}
