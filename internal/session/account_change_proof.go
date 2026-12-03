package session

import (
	"errors"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// AccountChangeProof says how a caller knows that a session's conversation is
// already where its new account will look for it. A Claude or Codex row's
// account names the config dir (or CODEX_HOME) its conversation is resumed
// from, so storage refuses to move that account without one: an account that
// moves while the conversation stays behind restarts the session with an
// empty or stale conversation.
//
// The zero value proves nothing. The name is private, so code outside this
// package can only pass one of the exported record-only proofs below; the
// switch executor declares its own proofs for the work it did.
type AccountChangeProof struct{ name string }

// String returns the proof's name as receipts and logs spell it.
func (p AccountChangeProof) String() string { return p.name }

// IsZero reports whether p is the zero value, which proves nothing.
func (p AccountChangeProof) IsZero() bool { return p.name == "" }

// Record-only proofs. Each one lets the record name another account without
// copying a conversation. Storage trusts the caller's claim: the caller must
// verify it before passing the proof (see CommitRecordOnlyAccountChange).
var (
	// ProofSameConfigDir: the old and the new account resolve to the same
	// config dir, so the conversation is already where the new one looks.
	ProofSameConfigDir = AccountChangeProof{"same_config_dir"}
	// ProofBlankRecord: the record named no account, so it never pointed at a
	// conversation of its own. The new account records where the session
	// already runs.
	ProofBlankRecord = AccountChangeProof{"blank_record"}
	// ProofVerifiedSuperset: the new account's copy of the conversation holds
	// every byte of the old account's copy (the same bytes, or the old copy is
	// a strict prefix of it).
	ProofVerifiedSuperset = AccountChangeProof{"verified_superset"}
)

// Proofs the switch executor declares for itself.
var (
	// proofInstalled: this operation installed the exact source conversation
	// in the target account before the commit.
	proofInstalled = AccountChangeProof{"installed"}
	// proofFresh: the session had no conversation to carry over.
	proofFresh = AccountChangeProof{"fresh"}
	// proofRecordRepairVerified: a completed switch's record update was lost,
	// and recordRepairAllowed proved that its installed copy still holds the
	// whole conversation, so only the record is repaired.
	proofRecordRepairVerified = AccountChangeProof{"record_repair_verified"}
	// proofRollback: a failed start puts back the account the conversation
	// was copied from, which still holds it.
	proofRollback = AccountChangeProof{"rollback"}
	// proofAck: storage already holds this exact target; nothing moves.
	proofAck = AccountChangeProof{"ack"}
	// proofIDRepair: a scoped native-ID repair that never moves the account.
	proofIDRepair = AccountChangeProof{"id_repair"}
)

// ErrAccountChangeUnproven is returned when a storage commit would move a
// Claude or Codex session's account without saying how the conversation got
// there.
var ErrAccountChangeUnproven = errors.New("account change without a transcript proof")

// isRecordOnlyProof reports whether p is one of the exported record-only
// proofs, the only ones a caller outside the switch executor may pass.
func isRecordOnlyProof(p AccountChangeProof) bool {
	switch p {
	case ProofSameConfigDir, ProofBlankRecord, ProofVerifiedSuperset:
		return true
	}
	return false
}

// nativeSwitchMovesAccount reports whether a native-switch CAS from source to
// target changes the account or the tool, which both decide where the
// conversation is resumed from.
func nativeSwitchMovesAccount(source, target statedb.NativeHarnessSwitchIdentity) bool {
	return source.Account != target.Account || source.Tool != target.Tool
}
