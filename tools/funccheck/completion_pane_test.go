package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The CLI transport is a private shell fixture, as in review_regression_test.
// It deliberately offers matching parsed transcripts even when the actual
// primary pane has no response. No real tmux server or agent is involved.
func completionPaneFixture(t *testing.T, launchPane, forkPane bool) *suite {
	t.Helper()
	s := assertionFixture(t, "", 0)
	s.sessionID = "parent-id"
	for _, dir := range []string{"bin", "hooks"} {
		if err := os.MkdirAll(filepath.Join(s.root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.root, "hooks", "child-id.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeReviewFixture(t, filepath.Join(s.root, "bin", "tmux"), `
[ "$*" = 'list-panes -a -F #{session_name}' ] || exit 99
printf 'unrelated-pane\n'
`)
	writeReviewFixture(t, s.bin, fmt.Sprintf(`
printf '%%s\n' "$*" >> "$HOME/calls"
pane() {
  if [ "$2" = true ]; then printf 'fixture received: %%s\n' "$3"; return; fi
  # One empty successful read must not satisfy the observation. A controlled
  # second-read transport error ends this negative case without shortening
  # the production fifteen-second poll budget.
  if [ -f "$HOME/probed-$1" ]; then printf 'synthetic pane probe stop\n' >&2; exit 41; fi
  touch "$HOME/probed-$1"
  printf 'Claude Code synthetic fixture\n❯ \n'
}
case "$*" in
  'launch --json --no-wait --parent parent-id -t funccheck-child -c claude -m FUNCHECK_BUSY '*)
    printf '%%s\n' '{"id":"child-id"}';;
  'session output child-id') printf 'fixture received: FUNCHECK_BUSY\n';;
  'session output fork-id') printf 'fixture received: FUNCHECK_FORK_PING\n';;
  'session output --pane --primary child-id') pane child %t FUNCHECK_BUSY;;
  'session output --pane --primary fork-id') pane fork %t FUNCHECK_FORK_PING;;
  'session send --no-wait child-id FUNCHECK_COMPLETE') touch "$HOME/completed";;
  'session send --no-wait fork-id FUNCHECK_FORK_PING') :;;
  'session fork --json -t funccheck-fork child-id') printf '%%s\n' '{"new_id":"fork-id"}';;
  'session show --json child-id'|'session show --json fork-id')
    id=$4
    if [ -f "$HOME/removed-$id" ]; then printf '%%s\n' '{"success":false,"code":"NOT_FOUND"}'; exit 2; fi
    status=running
    if [ -f "$HOME/completed" ]; then status=waiting; fi
    printf '{"id":"%%s","tmux_session":"pane-%%s","status":"%%s"}\n' "$id" "$id" "$status";;
  'notify-daemon --once') :;;
  'session children --json parent-id')
    printf '%%s\n' '{"children":[{"id":"child-id","done_status":"ok","done_summary":"synthetic prompt completed"}]}';;
  'inbox drain --json parent-id')
    if [ -f "$HOME/drained" ]; then printf '[]\n'
    else touch "$HOME/drained"; printf '%%s\n' '[{"child_session_id":"child-id","done_status":"ok","done_summary":"synthetic prompt completed"}]'; fi;;
  'remove --json child-id'|'remove --json fork-id')
    touch "$HOME/removed-$3"
    if [ "$3" = child-id ]; then mv "$HOME/hooks/child-id.json" "$HOME/retained-child-hook.json"; fi;;
  'list --json') printf '[]\n';;
  *) printf 'unexpected controlled command\n' >&2; exit 99;;
esac
`, launchPane, forkPane))
	return s
}

func TestCompletionLivePaneObservationsUseExactManagedTargets(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		launchPane, forkPane bool
	}{
		{"live primary panes", true, true},
		{"parsed launch marker only", false, true},
		{"parsed fork marker only", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := completionPaneFixture(t, tc.launchPane, tc.forkPane)
			// Establish that the misleading parsed responses really contain
			// both expected markers before exercising the actual completion flow.
			for id, marker := range map[string]string{
				"child-id": "fixture received: FUNCHECK_BUSY",
				"fork-id":  "fixture received: FUNCHECK_FORK_PING",
			} {
				out, err := s.cmd("session", "output", id)
				if err != nil || !strings.Contains(out, marker) {
					t.Fatalf("parsed-response fixture %s: %q, %v", id, out, err)
				}
			}
			s.completion()
			if len(s.results) != 9 {
				t.Fatalf("completion checks=%d, want all nine", len(s.results))
			}
			for _, result := range s.results {
				want := "PASS"
				if result.Name == "Launch prompt" && !tc.launchPane || result.Name == "Fork" && !tc.forkPane {
					want = "FAIL"
					if !strings.Contains(result.Reason, "synthetic pane probe stop") {
						t.Fatalf("missing pane marker did not reach the controlled refusal: %+v", result)
					}
				}
				if result.Status != want {
					t.Fatalf("%s: got %s, want %s: %+v", result.Name, result.Status, want, result)
				}
			}
			data, err := os.ReadFile(filepath.Join(s.root, "calls"))
			if err != nil {
				t.Fatal(err)
			}
			calls := map[string]int{}
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				if strings.HasPrefix(line, "session output ") {
					calls[line]++
				}
			}
			for id, hasPaneMarker := range map[string]bool{"child-id": tc.launchPane, "fork-id": tc.forkPane} {
				want := 1
				if !hasPaneMarker {
					want = 2
				}
				if calls["session output --pane --primary "+id] != want || calls["session output "+id] != 1 {
					t.Fatalf("wrong pane flags/target or parsed fallback for %s: %v", id, calls)
				}
			}
			if len(calls) != 4 {
				t.Fatalf("unexpected output target or flags: %v", calls)
			}
		})
	}
}
