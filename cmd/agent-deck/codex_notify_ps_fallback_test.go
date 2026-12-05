package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Exercise the production fallback, not the synthetic PS layout parser.
func TestCodexNotifyPSFallbackRequiresBinding(t *testing.T) {
	testCodexNotifyRequiresStoredBinding(t, func() ([]string, error) {
		reads := 0
		argv, err := codexNotifyPSFallback(func(field string) ([]byte, error) {
			reads++
			if field == "comm=" {
				return []byte("/opt/bin/codex"), nil
			}
			return []byte("/opt/bin/codex resume thread"), nil
		})
		if reads != 0 || argv != nil || !errors.Is(err, session.ErrCodexPSArgvUncertain) {
			t.Fatalf("unsupported fallback read PS or lost uncertainty: reads=%d argv=%v err=%v", reads, argv, err)
		}
		return argv, err
	})
}

func TestCodexNotifyPSFallbackPreservesTranscript(t *testing.T) {
	for _, mode := range []string{"unbound_environment", "stored_owner"} {
		t.Run(mode, func(t *testing.T) {
			f := newCodexRouteFixture(t, codexNotifyFromUnknown)
			thread := routeThread()
			envDir := f.project("env")
			const envID, ownerID = "ps-env", "ps-owner"
			f.session(envID, envDir, "")
			targetDir := envDir
			if mode == "stored_owner" {
				targetDir = f.project("owner")
				f.session(ownerID, targetDir, thread)
			}
			f.rollout(thread, targetDir, "cli")
			path := filepath.Join(f.codexHome, "sessions", "2026", "11", "23", "rollout-2026-11-23T10-00-00-"+thread+".jsonl")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			beforeInfo, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			previous := codexNotifyProcs
			t.Cleanup(func() { codexNotifyProcs = previous })
			codexNotifyProcs.parent = func() int { return 100 }
			reads := 0
			codexNotifyProcs.argv = func(int) ([]string, error) {
				return codexNotifyPSFallback(func(field string) ([]byte, error) {
					reads++
					if field == "comm=" {
						return []byte("/opt/bin/codex"), nil
					}
					return []byte("/opt/bin/codex resume thread"), nil
				})
			}
			codexNotifyProcs.ppid = func(int) (int, error) {
				t.Fatal("unconfirmed fallback must not acquire ancestor authority")
				return 0, os.ErrInvalid
			}
			codexNotifySourceOf = classifyCodexNotifySource
			f.notify(envID, turnComplete(thread, targetDir))
			if reads != 0 || f.record(envID) != nil || session.ReadHookSessionAnchor(envID) != "" {
				t.Fatal("PS fallback read columns or granted inherited environment authority")
			}
			if mode == "stored_owner" {
				record := f.record(ownerID)
				if record == nil || record.SessionID != thread || record.CodexThreadEvidence != session.CodexThreadEvidenceBinding {
					t.Fatalf("exact stored-owner delivery lost: %+v", record)
				}
			} else if f.record(ownerID) != nil {
				t.Fatal("unbound environment created an owner record")
			}
			if err := f.storage.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := session.NewStorageWithProfile("codex_route")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			f.storage = reopened
			if f.reload(envID).CodexSessionID != "" {
				t.Fatal("inherited binding changed across storage reopen")
			}
			if mode == "stored_owner" && f.reload(ownerID).CodexSessionID != thread {
				t.Fatal("stored owner binding changed across storage reopen")
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			afterInfo, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) || !os.SameFile(beforeInfo, afterInfo) {
				t.Fatal("notification changed transcript bytes or inode")
			}
		})
	}
}
