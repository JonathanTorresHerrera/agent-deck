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
