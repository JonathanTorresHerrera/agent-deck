package session

import (
	"strings"
	"testing"
	"time"
)

// The launch idempotency key travels with the row it created, survives a full
// save by a writer that never saw it, and finds that one live row again.
func TestLaunchIdempotencyKeyPersistsWithTheRow(t *testing.T) {
	withTempHome(t)
	storage, err := NewStorageWithProfile("idem_test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storage.Close() }()

	inst := NewInstanceWithGroupAndTool("keyed", t.TempDir(), "Aida", "claude")
	inst.Account = "Aida2"
	inst.LaunchIdempotencyKey = "wo-x-1"
	if err := storage.InsertSessionAndVerify(inst, NewGroupTree([]*Instance{inst})); err != nil {
		t.Fatal(err)
	}

	loaded, err := storage.Load()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("load: %v (%d rows)", err, len(loaded))
	}
	if loaded[0].LaunchIdempotencyKey != "wo-x-1" {
		t.Fatalf("key after reload = %q, want wo-x-1", loaded[0].LaunchIdempotencyKey)
	}

	// A writer whose snapshot predates the key must not erase it.
	stale := loaded[0]
	stale.LaunchIdempotencyKey = ""
	if err := storage.InsertSessionAndVerify(stale, NewGroupTree([]*Instance{stale})); err != nil {
		t.Fatal(err)
	}
	again, err := storage.Load()
	if err != nil || len(again) != 1 || again[0].LaunchIdempotencyKey != "wo-x-1" {
		t.Fatalf("key after a stale full save = %q (err %v)", firstLaunchKey(again), err)
	}

	if got := FindLaunchByIdempotencyKey(again, "wo-x-1"); got == nil || got.ID != inst.ID {
		t.Fatalf("FindLaunchByIdempotencyKey = %v, want %s", got, inst.ID)
	}
	if got := FindLaunchByIdempotencyKey(again, "wo-x-2"); got != nil {
		t.Fatalf("unknown key found %s", got.ID)
	}
	again[0].Status = StatusStopped
	again[0].ArchivedAt = time.Now()
	if got := FindLaunchByIdempotencyKey(again, "wo-x-1"); got != nil {
		t.Fatalf("an archived row must not answer a launch retry, got %s", got.ID)
	}
}

// A keyed launch that Claude's folder-trust prompt refused records that its
// message was not sent, so that a retry with the same key fails as it did.
// Other processes save whole rows from snapshots loaded before that record,
// and those saves must not drop it.
func TestPersistence_LaunchMessageNotSentSurvivesSavesFromOlderSnapshots(t *testing.T) {
	withTempHome(t)
	storage, err := NewStorageWithProfile("message_status_test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storage.Close() }()
	inst := NewInstanceWithGroupAndTool("keyed", t.TempDir(), "work", "claude")
	inst.LaunchIdempotencyKey = "launch-1"
	if err := storage.InsertSessionAndVerify(inst, NewGroupTree([]*Instance{inst})); err != nil {
		t.Fatal(err)
	}
	older, err := storage.Load()
	if err != nil || len(older) != 1 {
		t.Fatalf("load: %v (%d rows)", err, len(older))
	}
	if got := older[0].LaunchMessageStatus; got != "" {
		t.Fatalf("status before one is recorded = %q, want none", got)
	}
	// A load gives each row the snapshot that a later full save merges
	// against, so the full save below goes through that merge.
	if snapshot := older[0].storageSnapshot; snapshot == nil || snapshot.dbPath != storage.dbPath {
		t.Fatal("the load carries no snapshot of this database, so the full save below would not merge against one")
	}

	requireNotSent := func(when string) {
		t.Helper()
		rows, err := storage.Load()
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: load: %v (%d rows)", when, err, len(rows))
		}
		if got := rows[0].LaunchMessageStatus; got != LaunchMessageNotSent {
			t.Errorf("%s: status = %q, want %q", when, got, LaunchMessageNotSent)
		}
		if got := rows[0].LaunchIdempotencyKey; got != "launch-1" {
			t.Errorf("%s: key = %q, want launch-1", when, got)
		}
		lite, _, err := storage.LoadLite()
		if err != nil || len(lite) != 1 {
			t.Fatalf("%s: light load: %v (%d rows)", when, err, len(lite))
		}
		if got := lite[0].LaunchMessageStatus; got != LaunchMessageNotSent {
			t.Errorf("%s: status from a light load = %q, want %q", when, got, LaunchMessageNotSent)
		}
	}
	if err := storage.SaveLaunchMessageStatus(inst.ID, LaunchMessageNotSent); err != nil {
		t.Fatal(err)
	}
	requireNotSent("once recorded")

	// older was loaded before the record, so its row has no status.
	if err := storage.SaveWithGroups(older, NewGroupTree(older)); err != nil {
		t.Fatal(err)
	}
	requireNotSent("after a full save from an older snapshot")
	if err := storage.InsertSessionAndVerify(older[0], NewGroupTree(older)); err != nil {
		t.Fatal(err)
	}
	requireNotSent("after a one-row save from an older snapshot")
}

// Review finding (MCP #61, scenario B): agent-deck-mcp frees a key after 24 h
// (IDEMPOTENCY_TTL_MS). A deck that matched keys forever answered that freed
// key with the old session, so the MCP typed a new brief into it.
func TestFindLaunchByIdempotencyKeyIgnoresKeysOlderThanTheTTL(t *testing.T) {
	now := time.Now()
	old := &Instance{ID: "old", LaunchIdempotencyKey: "k1", CreatedAt: now.Add(-25 * time.Hour)}
	if got := FindLaunchByIdempotencyKey([]*Instance{old}, "k1"); got != nil {
		t.Fatalf("a key used 25 h ago replayed session %s; the MCP frees keys after 24 h", got.ID)
	}
	fresh := &Instance{ID: "fresh", LaunchIdempotencyKey: "k1", CreatedAt: now.Add(-time.Hour)}
	if got := FindLaunchByIdempotencyKey([]*Instance{old, fresh}, "k1"); got == nil || got.ID != "fresh" {
		t.Fatalf("got %v, want the session created an hour ago", got)
	}
}

func TestValidateLaunchIdempotencyKey(t *testing.T) {
	for _, ok := range []string{"a", "wo-ops-dashboard-operations-rework-01-20261128", "k.1:2_3", strings.Repeat("x", 128)} {
		if err := ValidateLaunchIdempotencyKey(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-leading-dash", "has space", "slash/inside", strings.Repeat("x", 129), "new\nline"} {
		if err := ValidateLaunchIdempotencyKey(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func firstLaunchKey(rows []*Instance) string {
	if len(rows) == 0 {
		return ""
	}
	return rows[0].LaunchIdempotencyKey
}
