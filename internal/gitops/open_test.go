package gitops

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// git sparse-checkout turns on extensions.worktreeConfig, which go-git alone
// refuses; such repositories must still open and rewrite.
func TestSparseCheckoutRepositoryOpensAndRewrites(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "d/a.txt", "a\n", "a")
	commitFile(t, dir, "e/b.txt", "b\n", "b")
	gitOutput(t, dir, "sparse-checkout", "set", "d")
	if got := strings.TrimSpace(gitOutput(t, dir, "config", "extensions.worktreeConfig")); got != "true" {
		t.Fatalf("extensions.worktreeConfig = %q, want sparse-checkout to enable it", got)
	}

	apply(t, dir, ForgeChange{OriginalHash: plumbing.NewHash(rev(t, dir, "HEAD")), Operation: ForgeEdit, NewMessage: "b2"})
	if got := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%s")); got != "b2" {
		t.Fatalf("subject = %q, want b2", got)
	}
	if got := strings.TrimSpace(gitOutput(t, dir, "config", "extensions.worktreeConfig")); got != "true" {
		t.Fatalf("rewrite dropped extensions.worktreeConfig (now %q)", got)
	}
}

// A bare repository has no working tree to sync, but its branches can be
// rewritten all the same.
func TestBareRepositoryOpensAndRewrites(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "drop me")
	commitFile(t, dir, "c.txt", "c\n", "c")
	bare := t.TempDir()
	gitOutput(t, bare, "clone", "-q", "--bare", dir, ".")

	repo, err := Open(bare)
	if err != nil {
		t.Fatalf("open bare repository: %v", err)
	}
	if !repo.isBare() {
		t.Fatal("bare repository not detected as bare")
	}
	if _, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(rev(t, bare, "main~1")), Operation: ForgeDrop}}); err != nil {
		t.Fatalf("rewrite in bare repository: %v", err)
	}
	if subjects := strings.Join(strings.Fields(gitOutput(t, bare, "log", "--format=%s", "main")), " "); subjects != "c a" {
		t.Fatalf("bare main log = %q, want c a", subjects)
	}
}

func TestOpenExplainsUnsupportedLayouts(t *testing.T) {
	if _, err := Open(t.TempDir()); !errors.Is(err, ErrNotAGitRepository) {
		t.Fatalf("open of a plain directory = %v, want ErrNotAGitRepository", err)
	}
	reftable := t.TempDir()
	if _, err := gitOutputErr(reftable, "init", "-q", "--ref-format=reftable"); err != nil {
		t.Skip("git cannot create reftable repositories")
	}
	if _, err := Open(reftable); err == nil || !strings.Contains(err.Error(), "reftable") {
		t.Fatalf("open of a reftable repository = %v, want an explanation naming reftable", err)
	}
}
