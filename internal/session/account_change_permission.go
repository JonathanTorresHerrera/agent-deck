package session

import (
	"fmt"
	"strings"
	"sync"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// A full save (Storage.SaveWithGroups) writes every field of every instance
// it is given, the account included. For a Claude or Codex session that is
// how an account moved without its conversation: set in memory, then saved.
// So a full save refuses to change such a row's account, unless the caller
// was granted a one-shot permission for that account first. The switch
// executor never needs one: it commits through Storage.CommitNativeHarnessSwitch.

// accountChangePermission is a one-shot permission for the next full save of
// an instance to write account as its account.
type accountChangePermission struct {
	account string
	proof   AccountChangeProof
}

// accountChangePermissions holds the permissions AllowAccountChangeOnNextSave
// granted and no save has used yet, by instance.
var accountChangePermissions = struct {
	sync.Mutex
	byInstance map[*Instance]accountChangePermission
}{byInstance: map[*Instance]accountChangePermission{}}

// AllowAccountChangeOnNextSave lets the next full save of inst
// (Storage.SaveWithGroups) write account as inst's account, which a full save
// refuses for a Claude or Codex session otherwise (ErrAccountChangeUnproven).
//
// proof says why the change loses no conversation. Only the record-only
// proofs are accepted (ProofSameConfigDir, ProofBlankRecord,
// ProofVerifiedSuperset), and storage trusts the caller to have verified it,
// holding the switch source lock (AcquireSwitchSourceLock) so no switch runs
// meanwhile. The first save that writes that account uses the permission up;
// a later call replaces it. A caller that gives up must call
// ForgetAccountChangePermission. Storage.CommitRecordOnlyAccountChange does
// the same change as a scoped compare-and-swap and needs no permission.
//
//	func AllowAccountChangeOnNextSave(inst *Instance, account string, proof AccountChangeProof) error
func AllowAccountChangeOnNextSave(inst *Instance, account string, proof AccountChangeProof) error {
	if inst == nil {
		return fmt.Errorf("allow account change: session is nil")
	}
	if !isRecordOnlyProof(proof) {
		return fmt.Errorf("allow account change for %s: %w: %q is not a record-only proof", inst.ID, ErrAccountChangeUnproven, proof)
	}
	accountChangePermissions.Lock()
	defer accountChangePermissions.Unlock()
	accountChangePermissions.byInstance[inst] = accountChangePermission{account: strings.TrimSpace(account), proof: proof}
	return nil
}

// ForgetAccountChangePermission drops the permission AllowAccountChangeOnNextSave
// granted for inst, if no save has used it yet.
//
//	func ForgetAccountChangePermission(inst *Instance)
func ForgetAccountChangePermission(inst *Instance) {
	accountChangePermissions.Lock()
	defer accountChangePermissions.Unlock()
	delete(accountChangePermissions.byInstance, inst)
}

// accountChangePermitted reports whether inst holds a permission for account.
func accountChangePermitted(inst *Instance, account string) bool {
	accountChangePermissions.Lock()
	defer accountChangePermissions.Unlock()
	permission, ok := accountChangePermissions.byInstance[inst]
	return ok && permission.account == strings.TrimSpace(account)
}

// useAccountChangePermission uses up inst's permission for account, once a
// save wrote it.
func useAccountChangePermission(inst *Instance, account string) {
	accountChangePermissions.Lock()
	defer accountChangePermissions.Unlock()
	if permission, ok := accountChangePermissions.byInstance[inst]; ok && permission.account == strings.TrimSpace(account) {
		delete(accountChangePermissions.byInstance, inst)
	}
}

// savedAccountChange checks update, inst's part of a full save. A Claude or
// Codex row this storage loaded or saved before, whose account the caller
// changed since to one storage did not hold, would move its account without
// its conversation: that is refused with ErrAccountChangeUnproven, unless inst
// holds a permission for that account (permitted is then true, and the caller
// uses it up once the save succeeded). New rows, and other tools, pass.
func savedAccountChange(inst *Instance, update statedb.InstanceSnapshot) (permitted bool, err error) {
	original, stored, desired := update.Original, update.Stored, update.Desired
	if original == nil || desired == nil {
		return false, nil
	}
	if !accountNamesConversation(original.Tool) && !accountNamesConversation(desired.Tool) {
		return false, nil
	}
	if original.Account == desired.Account || (stored != nil && stored.Account == desired.Account) {
		return false, nil
	}
	if accountChangePermitted(inst, desired.Account) {
		return true, nil
	}
	return false, fmt.Errorf("refusing to save session %s: %w: its account would change from %q to %q, but account changes must go through the switch executor (agent-deck session switch-account %s %s), which moves the conversation with it",
		desired.ID, ErrAccountChangeUnproven, original.Account, desired.Account, desired.ID, desired.Account)
}

// accountNamesConversation reports whether a tool's account decides where its
// conversation is resumed from.
func accountNamesConversation(tool string) bool {
	return IsClaudeCompatible(tool) || IsCodexCompatible(tool)
}

// AcquireSwitchSourceLock takes the lock a switch of session id holds from its
// first check to its last write, and waits for it while a switch runs.
// Release the returned lock when done. A caller that changes the account
// record by itself (CommitRecordOnlyAccountChange) verifies its proof and
// commits under it.
//
//	func AcquireSwitchSourceLock(id string) (*ConfigFileLock, error)
func AcquireSwitchSourceLock(id string) (*ConfigFileLock, error) {
	if !validSwitchIdentity(id) {
		return nil, fmt.Errorf("session id is not a safe switch identity: %q", id)
	}
	return acquireHarnessSwitchSourceLock(id)
}

// CommitRecordOnlyAccountChange moves inst's account in storage without
// copying a conversation, through the scoped compare-and-swap a native switch
// commits with: it binds inst's current identity (another writer's change to
// it refuses the commit) and writes only the account and, for a Claude session
// when transcriptPath is not empty, transcriptPath as its recorded transcript
// path; "" leaves that path as it is. With ProofVerifiedSuperset, a Claude
// session must pass the new account's copy, so the record does not name the
// old one (see claudeTranscriptElsewhere); without it the change is refused.
//
// proof says why nothing is lost; only ProofSameConfigDir, ProofBlankRecord
// and ProofVerifiedSuperset are accepted, and storage trusts the caller to
// have verified it under AcquireSwitchSourceLock. On success inst names the
// new account, and the result reports RecordOnly and AccountCommitted. It
// writes no switch receipt.
//
//	func (s *Storage) CommitRecordOnlyAccountChange(inst *Instance, account string, proof AccountChangeProof, transcriptPath string) (*HarnessSwitchResult, error)
func (s *Storage) CommitRecordOnlyAccountChange(inst *Instance, account string, proof AccountChangeProof, transcriptPath string) (*HarnessSwitchResult, error) {
	if inst == nil {
		return nil, fmt.Errorf("record-only account change: session is nil")
	}
	if !isRecordOnlyProof(proof) {
		return nil, fmt.Errorf("record-only account change for %s: %w: %q is not a record-only proof", inst.ID, ErrAccountChangeUnproven, proof)
	}
	if !accountNamesConversation(inst.Tool) {
		return nil, fmt.Errorf("record-only account change for %s: a %s session's account names no conversation; set it as any other field", inst.ID, inst.Tool)
	}
	if proof == ProofVerifiedSuperset && IsClaudeCompatible(inst.Tool) && cleanJournalTranscript(transcriptPath) == "" {
		return nil, fmt.Errorf("record-only account change for %s: %w: %q needs the target account's transcript path", inst.ID, ErrAccountChangeUnproven, proof)
	}
	source := identityForInstance(inst)
	target := source
	target.Account = strings.TrimSpace(account)
	result := nativeHarnessSwitchResult(&HarnessSwitchResult{OldTool: inst.Tool, NewTool: inst.Tool, OldAccount: inst.Account, NewAccount: target.Account,
		Continuity: "native", Conversation: "record repaired, nothing copied", Committed: true, RecordOnly: true}, source, target)
	result.transcriptProof = proof
	if path := cleanJournalTranscript(transcriptPath); path != "" && IsClaudeCompatible(inst.Tool) {
		result.transcriptPath, result.transcriptPathSet = path, true
	}
	if err := s.CommitNativeHarnessSwitch(inst, result); err != nil {
		return nil, fmt.Errorf("record-only account change for %s: %w", inst.ID, err)
	}
	if IsCodexCompatible(inst.Tool) {
		// The home this process pinned belongs to the old account.
		inst.runtimeCodexHome = ""
	}
	return result, nil
}
