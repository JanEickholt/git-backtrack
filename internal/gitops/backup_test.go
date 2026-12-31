package gitops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

func dropCommit(t *testing.T, rewriter *HistoryRewriter, hash string) *RewriteResult {
	t.Helper()
	result, err := rewriter.ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(hash), Operation: ForgeDrop}})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return result
}

// A backup records exactly the branches the rewrite moved, with their old and
// new tips, and restoring it takes an undo backup that the default restore
// target skips.
func TestBackupRecordsMovedBranchesAndRestoreCanBeUndone(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	gitOutput(t, dir, "branch", "other")
	commitFile(t, dir, "b.txt", "b\n", "b")
	drop := rev(t, dir, "HEAD")
	commitFile(t, dir, "c.txt", "c\n", "c")
	before := rev(t, dir, "HEAD")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	result := dropCommit(t, rewriter, drop)
	after := rev(t, dir, "HEAD")
	name := strings.TrimPrefix(result.BackupRef, backupRefRoot)

	if got := rev(t, dir, result.BackupRef+"/main"); got != before {
		t.Fatalf("backup main = %s, want %s", got, before)
	}
	if got := rev(t, dir, rewrittenRefRoot+name+"/main"); got != after {
		t.Fatalf("rewritten main = %s, want %s", got, after)
	}
	if refs := strings.TrimSpace(gitOutput(t, dir, "for-each-ref", "--format=%(refname)", result.BackupRef+"/")); refs != result.BackupRef+"/main" {
		t.Fatalf("backup holds %q, want only main (other did not move)", refs)
	}

	restored, err := rewriter.RestoreFromBackup(result.BackupRef, false)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := rev(t, dir, "main"); got != before {
		t.Fatalf("main = %s after restore, want %s", got, before)
	}
	if !IsRestoreBackup(restored.UndoBackup) {
		t.Fatalf("undo backup %q is not marked as a restore backup", restored.UndoBackup)
	}
	if latest, err := rewriter.LatestBackup(); err != nil || latest != result.BackupRef {
		t.Fatalf("latest backup = %q (%v), want the rewrite backup %q", latest, err, result.BackupRef)
	}

	if _, err := rewriter.RestoreFromBackup(restored.UndoBackup, false); err != nil {
		t.Fatalf("undo restore: %v", err)
	}
	if got := rev(t, dir, "main"); got != after {
		t.Fatalf("main = %s after undoing the restore, want %s", got, after)
	}
}

// Commits made after a rewrite must not be thrown away by a plain restore;
// force resets the branch and the undo backup still holds the new work.
func TestRestoreSkipsBranchesThatMovedSinceTheRewrite(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	drop := rev(t, dir, "HEAD")
	commitFile(t, dir, "c.txt", "c\n", "c")
	before := rev(t, dir, "HEAD")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	result := dropCommit(t, rewriter, drop)
	commitFile(t, dir, "work.txt", "work\n", "work after rewrite")
	work := rev(t, dir, "HEAD")

	plan, err := rewriter.PlanRestore(result.BackupRef, false)
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}
	if len(plan.Moves) != 0 || len(plan.Skipped) != 1 || plan.Skipped[0].Ref != "refs/heads/main" || !strings.Contains(plan.Skipped[0].Reason, "after the backup") {
		t.Fatalf("plan = moves %+v skipped %+v, want main skipped as moved", plan.Moves, plan.Skipped)
	}
	if restored, err := rewriter.Restore(plan); err != nil || restored.UndoBackup != "" {
		t.Fatalf("restore without moves = %+v, %v; want no undo backup", restored, err)
	}
	if got := rev(t, dir, "main"); got != work {
		t.Fatalf("main = %s, want the new work %s kept", got, work)
	}

	forced, err := rewriter.PlanRestore(result.BackupRef, true)
	if err != nil {
		t.Fatalf("plan forced restore: %v", err)
	}
	restored, err := rewriter.Restore(forced)
	if err != nil {
		t.Fatalf("forced restore: %v", err)
	}
	if got := rev(t, dir, "main"); got != before {
		t.Fatalf("main = %s after forced restore, want %s", got, before)
	}
	if got := rev(t, dir, restored.UndoBackup+"/main"); got != work {
		t.Fatalf("undo backup main = %s, want the overwritten work %s", got, work)
	}
}

// Backups written by older versions carry no rewritten tips; restoring them
// keeps resetting every branch they hold.
func TestRestoreLegacyBackupResetsEveryBranch(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	first := rev(t, dir, "HEAD")
	commitFile(t, dir, "b.txt", "b\n", "b")
	gitOutput(t, dir, "update-ref", backupRefRoot+"20200101-000000/main", first)

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	restored, err := NewHistoryRewriter(repo).RestoreFromBackup(backupRefRoot+"20200101-000000", false)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored.Restored) != 1 || restored.Restored[0] != "refs/heads/main" {
		t.Fatalf("restored = %v, want refs/heads/main", restored.Restored)
	}
	if got := rev(t, dir, "main"); got != first {
		t.Fatalf("main = %s after restore, want %s", got, first)
	}
}

// Two backups in the same second must get distinct names.
func TestUniqueBackupPrefixNeverReusesAName(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	first, err := rewriter.uniqueBackupPrefix("")
	if err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "update-ref", first+"/main", "HEAD")
	second, err := rewriter.uniqueBackupPrefix("")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("second backup reuses %s", first)
	}
}

// Like apply, restore leaves a branch alone while a rebase of it waits for
// the user, even with force: moving it would break the rebase.
func TestRestoreSkipsBranchWithRebaseInProgress(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	drop := rev(t, dir, "HEAD")
	commitFile(t, dir, "c.txt", "c\n", "c")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	result := dropCommit(t, rewriter, drop)
	rewritten := rev(t, dir, "main")
	gitOutput(t, dir, "checkout", "-q", "--detach")
	if err := os.MkdirAll(filepath.Join(dir, ".git", "rebase-merge"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "rebase-merge", "head-name"), []byte("refs/heads/main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	plan, err := rewriter.PlanRestore(result.BackupRef, true)
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}
	if len(plan.Moves) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "rebase is in progress") {
		t.Fatalf("plan = moves %+v skipped %+v, want main skipped for the rebase", plan.Moves, plan.Skipped)
	}
	if got := rev(t, dir, "main"); got != rewritten {
		t.Fatalf("main moved to %s", got)
	}
}

func TestRestoreRejectsStalePreview(t *testing.T) {
	for _, change := range []string{"switch checkout", "linked worktree", "start merge", "remove backup"} {
		t.Run(change, func(t *testing.T) {
			dir := initGitRepo(t)
			commitFile(t, dir, "base", "base\n", "base")
			commitFile(t, dir, "extra", "extra\n", "extra")
			gitOutput(t, dir, "branch", "-m", "topic/recovery")
			repo, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			rewriter := NewHistoryRewriter(repo)
			backup := dropCommit(t, rewriter, rev(t, dir, "HEAD")).BackupRef
			if change == "linked worktree" {
				gitOutput(t, dir, "switch", "-c", "other")
			}
			plan, err := rewriter.PlanRestore(backup, change == "start merge")
			if err != nil || len(plan.Moves) != 1 {
				t.Fatalf("plan = %+v, %v", plan, err)
			}

			trees := []string{dir}
			switch change {
			case "switch checkout":
				gitOutput(t, dir, "switch", "-c", "other")
			case "linked worktree":
				linked := filepath.Join(t.TempDir(), "linked")
				gitOutput(t, dir, "worktree", "add", linked, "topic/recovery")
				trees = append(trees, linked)
			case "start merge":
				gitOutput(t, dir, "merge", "--no-ff", "--no-commit", "-s", "ours", backup+"/topic/recovery")
			case "remove backup":
				gitOutput(t, dir, "update-ref", "-d", backup+"/topic/recovery")
			}
			before := gitOutput(t, dir, "show-ref")
			if result, err := rewriter.Restore(plan); err == nil {
				t.Errorf("stale restore succeeded: %+v", result)
			}
			if after := gitOutput(t, dir, "show-ref"); after != before {
				t.Errorf("refs changed from %s to %s", before, after)
			}
			for _, tree := range trees {
				if status := gitOutput(t, tree, "status", "--porcelain"); status != "" {
					t.Errorf("checkout no longer clean: %s", status)
				}
			}
		})
	}
}
