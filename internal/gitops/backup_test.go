package gitops

import (
	"strings"
	"testing"
)

// Two backups in the same second must not overwrite each other, and
// restoring the first must not pick up refs of the suffixed second one.
func TestCreateFullBackupIsUniqueAndRestoreMatchesExactPrefix(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	first := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	backupA, err := rewriter.CreateFullBackup()
	if err != nil {
		t.Fatalf("backup A: %v", err)
	}
	commitFile(t, dir, "b.txt", "b\n", "b")
	second := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	backupB, err := rewriter.CreateFullBackup()
	if err != nil {
		t.Fatalf("backup B: %v", err)
	}
	if backupA == backupB {
		t.Fatalf("backups share name %s", backupA)
	}
	if got := strings.TrimSpace(gitOutput(t, dir, "rev-parse", backupA+"/main")); got != first {
		t.Fatalf("backup A points at %s, want %s", got, first)
	}
	if got := strings.TrimSpace(gitOutput(t, dir, "rev-parse", backupB+"/main")); got != second {
		t.Fatalf("backup B points at %s, want %s", got, second)
	}

	restored, err := rewriter.RestoreFromBackup(backupA)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored.Restored) != 1 || restored.Restored[0] != "refs/heads/main" {
		t.Fatalf("restored = %v, want only refs/heads/main", restored.Restored)
	}
	if got := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "refs/heads/main")); got != first {
		t.Fatalf("main = %s after restore, want %s", got, first)
	}
}
