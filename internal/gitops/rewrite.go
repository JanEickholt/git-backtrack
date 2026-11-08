package gitops

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
)

type HistoryRewriter struct {
	repo *Repository
	// AllowUnsigned lets a rewrite proceed when commit.gpgsign is on but no
	// key is available for some author; those commits are reported in
	// RewriteResult.Unsigned instead of failing the rewrite.
	AllowUnsigned bool

	replayGitChecked bool
	replayGitErr     error
}

func NewHistoryRewriter(repo *Repository) *HistoryRewriter {
	return &HistoryRewriter{repo: repo}
}

// ApplyChanges plans and applies changes to the checked-out branch.
func (hr *HistoryRewriter) ApplyChanges(changes []ForgeChange) (*RewriteResult, error) {
	plan, err := hr.Plan(changes)
	if err != nil {
		return nil, err
	}
	return hr.Apply(plan)
}

// Apply writes and signs the planned commits, backs up every local branch,
// syncs the working tree and moves the branch refs in one atomic transaction.
// Nothing outside the object database changes unless every step before the
// ref move succeeded.
func (hr *HistoryRewriter) Apply(plan *RewritePlan) (*RewriteResult, error) {
	result := &RewriteResult{ChangedRefs: make(map[plumbing.Hash]plumbing.Hash)}
	if plan.Rewritten() == 0 {
		return result, nil
	}

	signer, err := newCommitSigner(hr.repo, hr.AllowUnsigned)
	if err != nil {
		return nil, err
	}
	defer signer.close()
	if err := hr.materialize(plan, signer, result); err != nil {
		return nil, err
	}
	for hash, ref := range plan.report {
		if !ref.keeps(hash) {
			result.ChangedRefs[hash] = ref.finalHash()
		}
	}
	result.SkippedRefs = plan.SkippedRefs

	// Plan recorded the expected old values; resolve the new ones now that
	// the commits exist.
	updates := make([]refUpdate, len(plan.updates))
	for i, update := range plan.updates {
		updates[i] = refUpdate{Name: update.Name, New: plan.resolve(update.Old).finalHash(), Old: update.Old}
	}
	if len(updates) == 0 {
		return result, nil
	}

	backupRef, err := hr.CreateFullBackup()
	if err != nil {
		return nil, fmt.Errorf("failed to create backup: %w", err)
	}
	result.BackupRef = backupRef

	// The checked-out branch may be the rewritten one or another branch that
	// moves along; either way its index and working tree move first, so
	// conflicting local changes abort before any ref moves.
	var worktreeFrom, worktreeTo plumbing.Hash
	for _, update := range updates {
		if update.Name == plan.headBranch {
			worktreeFrom, worktreeTo = update.Old, update.New
		}
	}
	if err := hr.syncWorktree(worktreeFrom, worktreeTo); err != nil {
		hr.deleteBackup(backupRef)
		return nil, err
	}
	if err := hr.updateRefs(updates, "git-backtrack: rewrite "+plan.Branch.Short()+" (backup "+backupRef+")"); err != nil {
		if syncErr := hr.syncWorktree(worktreeTo, worktreeFrom); syncErr != nil {
			return nil, fmt.Errorf("%w (restoring the working tree also failed: %v)", err, syncErr)
		}
		hr.deleteBackup(backupRef)
		return nil, err
	}
	if newTip := plan.resolve(plan.Tip).finalHash(); newTip != plan.Tip {
		result.NewHead = newTip
	}
	for _, update := range updates {
		result.UpdatedRefs = append(result.UpdatedRefs, update.Name.String())
	}
	return result, nil
}

// branchUpdates moves the rewritten branch and every other local branch
// whose tip was rewritten (like `git rebase --update-refs`). Other branches
// checked out in a worktree are left alone, because moving them would desync
// that worktree's index. New values are filled in by Apply.
func (hr *HistoryRewriter) branchUpdates(plan *RewritePlan, elsewhere map[plumbing.ReferenceName]string) ([]refUpdate, []SkippedRef, error) {
	tips, err := hr.branchTips()
	if err != nil {
		return nil, nil, err
	}
	var updates []refUpdate
	var skipped []SkippedRef
	names := make([]string, 0, len(tips))
	for name := range tips {
		names = append(names, name.String())
	}
	sort.Strings(names)
	for _, rawName := range names {
		name := plumbing.ReferenceName(rawName)
		tip := tips[name]
		ref, rewritten := plan.report[tip]
		if !rewritten || ref.keeps(tip) {
			continue
		}
		if name != plan.Branch {
			if path, ok := elsewhere[name]; ok {
				skipped = append(skipped, SkippedRef{Ref: rawName, Reason: "checked out in worktree " + path})
				continue
			}
			if plan.resolve(tip).isNone() {
				skipped = append(skipped, SkippedRef{Ref: rawName, Reason: "its commits were all dropped"})
				continue
			}
		}
		updates = append(updates, refUpdate{Name: name, Old: tip})
	}
	return updates, skipped, nil
}

func (hr *HistoryRewriter) branchTips() (map[plumbing.ReferenceName]plumbing.Hash, error) {
	out, err := hr.gitOutput(hr.repo.path, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("list branches: %w", err)
	}
	tips := make(map[plumbing.ReferenceName]plumbing.Hash)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 {
			tips[plumbing.ReferenceName(fields[0])] = plumbing.NewHash(fields[1])
		}
	}
	return tips, nil
}

// branchesCheckedOutElsewhere maps branches checked out in linked worktrees
// (other than this repository's own checkout) to their worktree path.
func (hr *HistoryRewriter) branchesCheckedOutElsewhere() (map[plumbing.ReferenceName]string, error) {
	out, err := hr.gitOutput(hr.repo.path, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	self := ""
	if top, err := hr.gitOutput(hr.repo.path, "rev-parse", "--show-toplevel"); err == nil {
		self = filepath.Clean(strings.TrimSpace(top))
	}
	elsewhere := make(map[plumbing.ReferenceName]string)
	path := ""
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = filepath.Clean(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "branch ") && path != self:
			elsewhere[plumbing.ReferenceName(strings.TrimPrefix(line, "branch "))] = path
		}
	}
	return elsewhere, nil
}

// signRewritten signs a freshly written commit according to the signer's
// policy and records commits left unsigned under AllowUnsigned.
func (hr *HistoryRewriter) signRewritten(signer *commitSigner, result *RewriteResult, hash plumbing.Hash, authorEmail string, original plumbing.Hash) (plumbing.Hash, error) {
	signedHash, signed, err := signer.sign(hash, authorEmail, original)
	if err != nil {
		return hash, err
	}
	if !signed && signer.base.SignCommits {
		result.Unsigned = append(result.Unsigned, signedHash)
	}
	return signedHash, nil
}
