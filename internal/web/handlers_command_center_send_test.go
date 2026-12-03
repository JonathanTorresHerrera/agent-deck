package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Helper-process settings. When fakeSendEnv is set, TestMain makes this test
// binary act as the `agent-deck session send` the ask handler runs: it records
// its argv, prints the configured output and exits with the configured code.
const (
	fakeSendEnv     = "AGENT_DECK_WEB_TEST_FAKE_SEND"
	fakeSendArgsEnv = "AGENT_DECK_WEB_TEST_FAKE_SEND_ARGS_FILE"
	fakeSendOutEnv  = "AGENT_DECK_WEB_TEST_FAKE_SEND_OUTPUT"
	fakeSendExitEnv = "AGENT_DECK_WEB_TEST_FAKE_SEND_EXIT"
)

// runFakeSend never returns.
func runFakeSend() {
	if path := os.Getenv(fakeSendArgsEnv); path != "" {
		data, _ := json.Marshal(os.Args[1:])
		_ = os.WriteFile(path, data, 0o600)
	}
	os.Stdout.WriteString(os.Getenv(fakeSendOutEnv))
	code, _ := strconv.Atoi(os.Getenv(fakeSendExitEnv))
	os.Exit(code)
}

// A `session send` that refuses (folder-trust prompt open, or the session's
// Claude pane not confirmed) exits 1. The ask handler must report that to the
// caller as 502 SEND_FAILED, not as an accepted message, and a send that
// succeeds must still be 202 routed to the target.
func TestCommandCenterAskReportsARefusedSend(t *testing.T) {
	const target = "conductor-agent-deck"
	const text = "ship it\nsecond line"

	tests := []struct {
		name       string
		output     string
		exit       string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "trust prompt refusal",
			output:     "Error: message not delivered to 'conductor-agent-deck': the session is waiting at Claude's folder-trust prompt: a person has to answer it, and nothing was sent\n",
			exit:       "1",
			wantStatus: http.StatusBadGateway,
			wantCode:   "SEND_FAILED",
		},
		{
			name:       "unconfirmed pane refusal",
			output:     "Error: message not delivered to 'conductor-agent-deck': can't confirm the session's Claude pane\n",
			exit:       "1",
			wantStatus: http.StatusBadGateway,
			wantCode:   "SEND_FAILED",
		},
		{
			name:       "accepted send",
			output:     "",
			exit:       "0",
			wantStatus: http.StatusAccepted,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			argsFile := filepath.Join(t.TempDir(), "argv.json")
			t.Setenv(fakeSendEnv, "1")
			t.Setenv(fakeSendArgsEnv, argsFile)
			t.Setenv(fakeSendOutEnv, tc.output)
			t.Setenv(fakeSendExitEnv, tc.exit)

			srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "cc-test", WebMutations: true})
			srv.menuData = &fakeMenuDataLoader{snapshot: ccTestMenu()}

			body, err := json.Marshal(map[string]string{"target": target, "text": text})
			if err != nil {
				t.Fatal(err)
			}
			req := newLocalRequest(http.MethodPost, "/api/command-center/ask", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://"+req.Host)
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, req)

			if rr.Code != tc.wantStatus {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rr.Body.String(), tc.wantCode) {
				t.Errorf("body %s does not carry code %s", rr.Body.String(), tc.wantCode)
			}
			if tc.wantStatus == http.StatusAccepted {
				var got map[string]string
				if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode body %s: %v", rr.Body.String(), err)
				}
				if got["routedTo"] != target || got["correlationId"] == "" {
					t.Errorf("accepted body %v, want routedTo %q and a correlationId", got, target)
				}
			}

			raw, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("the handler never ran the send command: %v", err)
			}
			var argv []string
			if err := json.Unmarshal(raw, &argv); err != nil {
				t.Fatal(err)
			}
			want := []string{"-p", "cc-test", "session", "send", target, "[command-center] " + text, "--no-wait"}
			if !reflect.DeepEqual(argv, want) {
				t.Errorf("argv %q, want %q", argv, want)
			}
		})
	}
}
