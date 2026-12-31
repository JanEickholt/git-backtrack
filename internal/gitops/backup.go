package gitops

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

const (
	// backupRefRoot holds, per backup, every branch a rewrite (or restore)
	// moved, at the commit it pointed to before.
	backupRefRoot = "refs/backtrack-backup/"
	// rewrittenRefRoot mirrors each backup with the commits those branches
	// were moved to, so a restore can tell a branch still sitting where the
	// rewrite left it from one that got new commits since. It is a separate
	// namespace because any path below a backup could also be a branch name.
	rewrittenRefRoot = "refs/backtrack-rewritten/"
	// restoreBackupSuffix marks the backup a restore takes of the branches it
	// is about to move; restoring that backup undoes the restore.
	restoreBackupSuffix = "-restore"
)

// IsRestoreBackup reports whether backup was taken by a restore rather than
// by a rewrite.
func IsRestoreBackup(backup string) bool {
	name := strings.TrimPrefix(backup, backupRefRoot)
	return strings.Contains(name, restoreBackupSuffix)
}

// uniqueBackupPrefix returns refs/backtrack-backup/<timestamp><suffix>,
// adding a -NN suffix when a backup with that name already exists, so two
// backups in the same second never overwrite each other.
func (hr *HistoryRewriter) uniqueBackupPrefix(suffix string) (string, error) {
	base := backupRefRoot + time.Now().Format("20060102-150405") + suffix
	existing, err := hr.ListBackups()
	if err != nil {
		return "", err
	}
	taken := make(map[string]bool, len(existing))
	for _, backup := range existing {
		taken[backup] = true
	}
	if !taken[base] {
		return base, nil
	}
	for i := 2; i < 100; i++ {
		candidate := fmt.Sprintf("%s-%02d", base, i)
		if !taken[candidate] {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("too many backups created at %s", base)
}

// backupUpdates returns the ref creations that record moves under
// backupPrefix: each branch's old commit below the backup and its new commit
// below the matching rewritten prefix. Callers put them in the same
// transaction as the moves, so a backup exists exactly when the moves happened.
func backupUpdates(backupPrefix string, moves []refUpdate) []refUpdate {
	name := strings.TrimPrefix(backupPrefix, backupRefRoot)
	updates := make([]refUpdate, 0, 2*len(moves))
	for _, move := range moves {
		branch := move.Name.Short()
		if !move.Old.IsZero() {
			updates = append(updates, refUpdate{Name: plumbing.ReferenceName(backupPrefix + "/" + branch), New: move.Old})
		}
		if !move.New.IsZero() {
			updates = append(updates, refUpdate{Name: plumbing.ReferenceName(rewrittenRefRoot + name + "/" + branch), New: move.New})
		}
	}
	return updates
}

// moveRefs applies moves together with their backup under backupPrefix in
// one transaction. The index and working tree of headBranch (the branch
// checked out here, if any) move first, so conflicting local changes abort
// before any ref moves, and move back if the transaction fails.
func (hr *HistoryRewriter) moveRefs(moves []refUpdate, headBranch plumbing.ReferenceName, backupPrefix, message string) error {
	var from, to plumbing.Hash
	for _, move := range moves {
		if move.Name == headBranch {
			from, to = move.Old, move.New
		}
	}
	if err := hr.syncWorktree(from, to); err != nil {
		return err
	}
	if err := hr.updateRefs(append(backupUpdates(backupPrefix, moves), moves...), message); err != nil {
		if syncErr := hr.syncWorktree(to, from); syncErr != nil {
			return fmt.Errorf("%w (restoring the working tree also failed: %v)", err, syncErr)
		}
		return err
	}
	return nil
}

// refsBelow maps every ref below prefix to its commit, keyed by the part of
// the name after prefix.
func (hr *HistoryRewriter) refsBelow(prefix string) (map[string]plumbing.Hash, error) {
	out, err := hr.gitOutput(hr.repo.path, "for-each-ref", "--format=%(refname) %(objectname)", prefix+"/")
	if err != nil {
		return nil, fmt.Errorf("list refs below %s: %w", prefix, err)
	}
	refs := make(map[string]plumbing.Hash)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.HasPrefix(fields[0], prefix+"/") {
			refs[strings.TrimPrefix(fields[0], prefix+"/")] = plumbing.NewHash(fields[1])
		}
	}
	return refs, nil
}

// RefMove is one branch a restore sets back. From is zero when the branch no
// longer exists and the restore recreates it.
type RefMove struct {
	Ref  plumbing.ReferenceName
	From plumbing.Hash
	To   plumbing.Hash
}

// RestorePlan lists what restoring a backup would do. Apply it with Restore.
type RestorePlan struct {
	Backup string
	Moves  []RefMove
	// Current lists backed-up branches that already point at their backed-up
	// commit.
	Current []string
	// Skipped lists backed-up branches the restore leaves alone, and why.
	Skipped []SkippedRef

	headBranch plumbing.ReferenceName
	force      bool
}

type RestoreResult struct {
	// Restored lists the branch refs (refs/heads/<branch>) that point at
	// their backed-up commit after the restore, sorted.
	Restored []string
	// Skipped lists backed-up branches left as they are.
	Skipped    []SkippedRef
	Recreated  []string
	UndoBackup string
}

// PlanRestore works out which branches restoring backupPrefix moves. A branch
// is only set back while it still points where the rewrite left it; one that
// moved since (new commits, a reset, a later rewrite) or was deleted is
// skipped unless force is set. Backups written before rewritten tips were
// recorded restore every branch they hold. Branches checked out in another
// worktree are always skipped.
func (hr *HistoryRewriter) PlanRestore(backupPrefix string, force bool) (*RestorePlan, error) {
	if err := hr.repo.Reload(); err != nil {
		return nil, err
	}
	saved, err := hr.refsBelow(backupPrefix)
	if err != nil {
		return nil, err
	}
	if len(saved) == 0 {
		return nil, fmt.Errorf("backup %s holds no branches", backupPrefix)
	}
	rewritten, err := hr.refsBelow(rewrittenRefRoot + strings.TrimPrefix(backupPrefix, backupRefRoot))
	if err != nil {
		return nil, err
	}
	tips, err := hr.branchTips()
	if err != nil {
		return nil, err
	}
	elsewhere, err := hr.branchesCheckedOutElsewhere()
	if err != nil {
		return nil, err
	}

	plan := &RestorePlan{Backup: backupPrefix, force: force}
	if head, err := hr.repo.repo.Head(); err == nil && head.Name().IsBranch() && !hr.repo.isBare() {
		plan.headBranch = head.Name()
	}
	for _, short := range sortedKeys(saved) {
		target := saved[short]
		branch := plumbing.ReferenceName("refs/heads/" + short)
		current := tips[branch]
		left, recorded := rewritten[short]
		operation, worktree := hr.operationInProgress(branch, plan.headBranch)
		switch {
		case current == target:
			plan.Current = append(plan.Current, branch.String())
		case elsewhere[branch] != "":
			plan.Skipped = append(plan.Skipped, SkippedRef{Ref: branch.String(), Reason: "checked out in worktree " + elsewhere[branch]})
		case operation != "":
			plan.Skipped = append(plan.Skipped, SkippedRef{Ref: branch.String(), Reason: "a " + operation + " is in progress in " + worktree + "; finish or abort it first"})
		case len(rewritten) > 0 && !force && current.IsZero():
			plan.Skipped = append(plan.Skipped, SkippedRef{Ref: branch.String(), Reason: "was deleted after the backup; restore with force to recreate it"})
		case len(rewritten) > 0 && !force && (!recorded || current != left):
			plan.Skipped = append(plan.Skipped, SkippedRef{Ref: branch.String(), Reason: fmt.Sprintf("moved to %s after the backup; restore with force to reset it anyway", shortHash(current))})
		default:
			plan.Moves = append(plan.Moves, RefMove{Ref: branch, From: current, To: target})
		}
	}
	return plan, nil
}

// Restore applies a restore plan in one atomic transaction that also records
// an undo backup of the moved branches.
func (hr *HistoryRewriter) Restore(plan *RestorePlan) (*RestoreResult, error) {
	current, err := hr.PlanRestore(plan.Backup, plan.force)
	if err != nil {
		return nil, err
	}
	if current.headBranch != plan.headBranch || !slices.Equal(current.Moves, plan.Moves) ||
		!slices.Equal(current.Current, plan.Current) || !slices.Equal(current.Skipped, plan.Skipped) {
		return nil, fmt.Errorf("repository changed since the restore preview; review the backup again")
	}
	return hr.applyRestore(current)
}

func (hr *HistoryRewriter) applyRestore(plan *RestorePlan) (*RestoreResult, error) {
	result := &RestoreResult{Skipped: plan.Skipped, Restored: append([]string(nil), plan.Current...)}
	for _, move := range plan.Moves {
		result.Restored = append(result.Restored, move.Ref.String())
		if move.From.IsZero() {
			result.Recreated = append(result.Recreated, move.Ref.String())
		}
	}
	sort.Strings(result.Restored)
	if len(plan.Moves) == 0 {
		return result, nil
	}

	undo, err := hr.uniqueBackupPrefix(restoreBackupSuffix)
	if err != nil {
		return nil, fmt.Errorf("failed to choose backup name: %w", err)
	}
	moves := make([]refUpdate, len(plan.Moves))
	for i, move := range plan.Moves {
		moves[i] = refUpdate{Name: move.Ref, New: move.To, Old: move.From}
	}
	message := "git-backtrack: restore " + plan.Backup
	if len(result.Recreated) < len(plan.Moves) {
		result.UndoBackup = undo
		message += " (backup " + undo + ")"
	}
	if err := hr.moveRefs(moves, plan.headBranch, undo, message); err != nil {
		return nil, err
	}
	return result, nil
}

// RestoreFromBackup plans and applies a restore of backupPrefix.
func (hr *HistoryRewriter) RestoreFromBackup(backupPrefix string, force bool) (*RestoreResult, error) {
	plan, err := hr.PlanRestore(backupPrefix, force)
	if err != nil {
		return nil, err
	}
	return hr.applyRestore(plan)
}

// ListBackups returns every backup prefix, oldest first.
func (hr *HistoryRewriter) ListBackups() ([]string, error) {
	out, err := hr.gitOutput(hr.repo.path, "for-each-ref", "--format=%(refname)", backupRefRoot)
	if err != nil {
		return nil, fmt.Errorf("failed to list references: %w", err)
	}
	backupSet := map[string]bool{}
	for _, name := range strings.Split(strings.TrimSpace(out), "\n") {
		// refs/backtrack-backup/<name>[/<branch>]; very old versions stored a
		// single ref without the branch suffix, keep listing those.
		parts := strings.Split(name, "/")
		if len(parts) >= 3 && parts[2] != "" {
			backupSet[strings.Join(parts[:3], "/")] = true
		}
	}
	backups := make([]string, 0, len(backupSet))
	for backup := range backupSet {
		backups = append(backups, backup)
	}
	sort.Strings(backups)
	return backups, nil
}

// LatestBackup returns the newest backup taken by a rewrite, so restoring it
// undoes the latest rewrite; backups taken by restores are skipped.
func (hr *HistoryRewriter) LatestBackup() (string, error) {
	backups, err := hr.ListBackups()
	if err != nil {
		return "", err
	}
	for i := len(backups) - 1; i >= 0; i-- {
		if !IsRestoreBackup(backups[i]) {
			return backups[i], nil
		}
	}
	return "", fmt.Errorf("no backups found")
}

func sortedKeys(values map[string]plumbing.Hash) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
