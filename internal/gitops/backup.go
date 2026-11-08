package gitops

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

const backupRefRoot = "refs/backtrack-backup/"

// uniqueBackupPrefix returns refs/backtrack-backup/<timestamp>, adding a
// -NN suffix when a backup with that name already exists, so two rewrites in
// the same second never overwrite each other's backup.
func (hr *HistoryRewriter) uniqueBackupPrefix() (string, error) {
	base := backupRefRoot + time.Now().Format("20060102-150405")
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

// CreateFullBackup stores every local branch under a new
// refs/backtrack-backup/<timestamp>/<branch> prefix and returns the prefix.
func (hr *HistoryRewriter) CreateFullBackup() (string, error) {
	backupPrefix, err := hr.uniqueBackupPrefix()
	if err != nil {
		return "", fmt.Errorf("failed to choose backup name: %w", err)
	}
	tips, err := hr.branchTips()
	if err != nil {
		return "", err
	}
	updates := make([]refUpdate, 0, len(tips))
	for name, hash := range tips {
		updates = append(updates, refUpdate{
			Name: plumbing.ReferenceName(backupPrefix + "/" + name.Short()),
			New:  hash,
			Old:  plumbing.ZeroHash,
		})
	}
	if err := hr.updateRefs(updates, "git-backtrack: backup"); err != nil {
		return "", fmt.Errorf("failed to create backup: %w", err)
	}
	return backupPrefix, nil
}

// deleteBackup removes a backup created by an apply that ended up moving
// nothing. Failures are ignored: a leftover backup is harmless.
func (hr *HistoryRewriter) deleteBackup(backupPrefix string) {
	refs, err := hr.backupRefs(backupPrefix)
	if err != nil {
		return
	}
	updates := make([]refUpdate, 0, len(refs))
	for name, hash := range refs {
		updates = append(updates, refUpdate{Name: name, New: plumbing.ZeroHash, Old: hash})
	}
	_ = hr.updateRefs(updates, "git-backtrack: drop unused backup")
}

// backupRefs maps every ref below backupPrefix to its commit.
func (hr *HistoryRewriter) backupRefs(backupPrefix string) (map[plumbing.ReferenceName]plumbing.Hash, error) {
	out, err := hr.gitOutput(hr.repo.path, "for-each-ref", "--format=%(refname) %(objectname)", backupPrefix+"/")
	if err != nil {
		return nil, fmt.Errorf("list backup refs: %w", err)
	}
	refs := make(map[plumbing.ReferenceName]plumbing.Hash)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.HasPrefix(fields[0], backupPrefix+"/") {
			refs[plumbing.ReferenceName(fields[0])] = plumbing.NewHash(fields[1])
		}
	}
	return refs, nil
}

type RestoreResult struct {
	// Restored lists the branch refs (refs/heads/<branch>) set back to their
	// backed-up commit, sorted.
	Restored []string
	// Skipped lists backed-up branches left as they are.
	Skipped []SkippedRef
}

// RestoreFromBackup points every branch saved under backupPrefix back at its
// backed-up commit in one atomic transaction, keeping the checked-out branch's
// index and working tree in sync. Branches created after the backup stay.
func (hr *HistoryRewriter) RestoreFromBackup(backupPrefix string) (*RestoreResult, error) {
	saved, err := hr.backupRefs(backupPrefix)
	if err != nil {
		return nil, err
	}
	if len(saved) == 0 {
		return nil, fmt.Errorf("backup %s holds no branches", backupPrefix)
	}
	tips, err := hr.branchTips()
	if err != nil {
		return nil, err
	}
	elsewhere, err := hr.branchesCheckedOutElsewhere()
	if err != nil {
		return nil, err
	}

	result := &RestoreResult{}
	var updates []refUpdate
	for backupName, hash := range saved {
		branch := plumbing.ReferenceName("refs/heads/" + strings.TrimPrefix(backupName.String(), backupPrefix+"/"))
		if path, ok := elsewhere[branch]; ok {
			result.Skipped = append(result.Skipped, SkippedRef{Ref: branch.String(), Reason: "checked out in worktree " + path})
			continue
		}
		result.Restored = append(result.Restored, branch.String())
		if current := tips[branch]; current != hash {
			updates = append(updates, refUpdate{Name: branch, New: hash, Old: current})
		}
	}
	sort.Strings(result.Restored)
	sort.Slice(result.Skipped, func(i, j int) bool { return result.Skipped[i].Ref < result.Skipped[j].Ref })

	// Bring the checked-out branch's index and working tree along before any
	// ref moves, so a conflict with local changes leaves everything intact.
	head, headErr := hr.repo.repo.Head()
	var headFrom, headTo plumbing.Hash
	if headErr == nil && head.Name().IsBranch() {
		for _, update := range updates {
			if update.Name == head.Name() {
				headFrom, headTo = update.Old, update.New
			}
		}
	}
	if err := hr.syncWorktree(headFrom, headTo); err != nil {
		return nil, err
	}
	if err := hr.updateRefs(updates, "git-backtrack: restore "+backupPrefix); err != nil {
		_ = hr.syncWorktree(headTo, headFrom)
		return nil, err
	}
	return result, nil
}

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

func (hr *HistoryRewriter) LatestBackup() (string, error) {
	backups, err := hr.ListBackups()
	if err != nil {
		return "", err
	}
	if len(backups) == 0 {
		return "", fmt.Errorf("no backups found")
	}
	return backups[len(backups)-1], nil
}
