package gitops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// After a drop rewrites the checked-out branch, index and working tree must
// match the new HEAD (no phantom staged files from the dropped commit), and
// restoring the backup must bring them back.
func TestDropAndRestoreKeepWorktreeInSync(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "base.txt", "base\n", "base")
	commitFile(t, dir, "drop.txt", "drop\n", "drop")
	dropHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "keep.txt", "keep\n", "keep")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	result, err := rewriter.ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(dropHash), Operation: ForgeDrop}})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	backup := result.BackupRef
	if backup == "" {
		t.Fatalf("apply did not report a backup ref")
	}
	if status := strings.TrimSpace(gitOutput(t, dir, "status", "--porcelain")); status != "" {
		t.Fatalf("status after drop not clean:\n%s", status)
	}
	if _, err := os.Stat(filepath.Join(dir, "drop.txt")); !os.IsNotExist(err) {
		t.Fatalf("drop.txt still in working tree: %v", err)
	}

	if _, err := rewriter.RestoreFromBackup(backup, false); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if status := strings.TrimSpace(gitOutput(t, dir, "status", "--porcelain")); status != "" {
		t.Fatalf("status after restore not clean:\n%s", status)
	}
	if _, err := os.Stat(filepath.Join(dir, "drop.txt")); err != nil {
		t.Fatalf("drop.txt missing after restore: %v", err)
	}
}

// Uncommitted edits to a file the rewrite changes must abort the rewrite
// before the branch moves, keeping the edit.
func TestDropWithConflictingLocalChangeAbortsUntouched(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "base.txt", "base\n", "base")
	commitFile(t, dir, "drop.txt", "drop\n", "drop")
	dropHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "keep.txt", "keep\n", "keep")
	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(dir, "drop.txt"), []byte("local edit\n"), 0644); err != nil {
		t.Fatal(err)
	}

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if _, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(dropHash), Operation: ForgeDrop}}); err == nil {
		t.Fatalf("expected error for conflicting local change")
	}
	if now := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")); now != head {
		t.Fatalf("HEAD moved to %s", now)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "drop.txt")); string(data) != "local edit\n" {
		t.Fatalf("local edit lost: %q", data)
	}
}
