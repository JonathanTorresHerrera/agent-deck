package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// launchIdempotencyKeyPattern matches agent-deck-mcp's IDEMPOTENCY_KEY, so a
// key the MCP accepts is always a key the CLI accepts.
var launchIdempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

const toolDataLaunchIdempotencyKey = "launch_idempotency_key"

// ValidateLaunchIdempotencyKey accepts 1-128 characters of letters, digits and
// . _ : - (no leading punctuation).
func ValidateLaunchIdempotencyKey(key string) error {
	if !launchIdempotencyKeyPattern.MatchString(key) {
		return fmt.Errorf("idempotency key must be 1-128 characters: letters, digits, . _ : - (no leading punctuation); got %q", key)
	}
	return nil
}

// LaunchIdempotencyTTL is how long a launch key answers with its session. It
// matches agent-deck-mcp's IDEMPOTENCY_TTL_MS (24 h): after that the MCP treats
// the key as unused, so the deck must not hand back the old session either.
const LaunchIdempotencyTTL = 24 * time.Hour

// FindLaunchByIdempotencyKey returns the non-archived session a launch with
// this key created within LaunchIdempotencyTTL (the newest, if several), or
// nil. WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01: a launch that timed out on the
// caller's side can still have created its row; the retry with the same key
// must answer with that one session, not a twin.
func FindLaunchByIdempotencyKey(instances []*Instance, key string) *Instance {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	var found *Instance
	for _, inst := range instances {
		if inst == nil || inst.IsArchived() || inst.LaunchIdempotencyKey != key {
			continue
		}
		if !inst.CreatedAt.IsZero() && time.Since(inst.CreatedAt) > LaunchIdempotencyTTL {
			continue
		}
		if found == nil || inst.CreatedAt.After(found.CreatedAt) {
			found = inst
		}
	}
	return found
}

const toolDataLaunchIdempotencyRequest = "launch_idempotency_request"

// LaunchRequestFingerprint identifies what a keyed launch asked for. A retry
// with the same key and the same request is the same launch; the same key
// with a different request is a caller error. Computed from the request, not
// from the row, because rows legitimately change after creation (a multi-repo
// path rewrite, a branch prefix, the transcript record following the session
// into a worktree).
func LaunchRequestFingerprint(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// WriteLaunchIdempotencyKeyToToolData merges the key and request fingerprint
// into a tool_data blob. Empty values are OMITTED, so
// statedb.MergeToolDataExtras carries stored values forward through a full
// save by a writer that never saw them.
func WriteLaunchIdempotencyKeyToToolData(td json.RawMessage, key, request string) json.RawMessage {
	if strings.TrimSpace(key) == "" && strings.TrimSpace(request) == "" {
		return td
	}
	m := map[string]json.RawMessage{}
	if len(td) > 0 {
		_ = json.Unmarshal(td, &m)
	}
	if strings.TrimSpace(key) != "" {
		raw, _ := json.Marshal(key)
		m[toolDataLaunchIdempotencyKey] = raw
	}
	if strings.TrimSpace(request) != "" {
		raw, _ := json.Marshal(request)
		m[toolDataLaunchIdempotencyRequest] = raw
	}
	out, _ := json.Marshal(m)
	return out
}

// LaunchMessageNotSent is what a keyed launch records when its initial message
// was stopped (Claude's folder-trust prompt, or a Claude pane that could not be
// confirmed), so that a retry with the same key fails as that launch did. Nothing else is recorded: a row without
// it (a message that was sent, no message, or a launch made before this
// record existed) replays as a success.
const LaunchMessageNotSent = "not_sent"

const toolDataLaunchMessageStatus = "launch_message_status"

// SaveLaunchMessageStatus records what became of a keyed launch's initial
// message. It changes nothing else in the row. Full saves never write this
// value, and statedb.MergeToolDataExtras carries it through them, so a save
// from an older snapshot can't drop it.
func (s *Storage) SaveLaunchMessageStatus(id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("storage database not initialized")
	}
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	return s.db.WriteToolDataExtra(id, toolDataLaunchMessageStatus, raw)
}

// ReadLaunchMessageStatusFromToolData extracts that status ("" when none was
// recorded).
func ReadLaunchMessageStatusFromToolData(td json.RawMessage) string {
	return readToolDataString(td, toolDataLaunchMessageStatus)
}

// ReadLaunchIdempotencyRequestFromToolData extracts the request fingerprint.
func ReadLaunchIdempotencyRequestFromToolData(td json.RawMessage) string {
	return readToolDataString(td, toolDataLaunchIdempotencyRequest)
}

// ReadLaunchIdempotencyKeyFromToolData extracts the key ("" when absent).
func ReadLaunchIdempotencyKeyFromToolData(td json.RawMessage) string {
	if len(td) == 0 {
		return ""
	}
	var blob struct {
		Key string `json:"launch_idempotency_key"`
	}
	_ = json.Unmarshal(td, &blob)
	return blob.Key
}
