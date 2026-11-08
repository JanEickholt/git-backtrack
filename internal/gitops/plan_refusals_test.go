package gitops

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

func planBranchCodes(t *testing.T, dir string, branch plumbing.ReferenceName, changes ...ForgeChange) string {
	t.Helper()
	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	_, err = NewHistoryRewriter(repo).PlanBranch(branch, changes)
	if err == nil {
		return ""
	}
	var planErrs PlanErrors
	if !errors.As(err, &planErrs) {
		t.Fatalf("plan error = %v, want PlanErrors", err)
	}
	codes := make([]string, len(planErrs))
	for i, planErr := range planErrs {
		codes[i] = planErr.Code
	}
	return strings.Join(codes, ",")
}

func commitWithCommitter(t *testing.T, dir, name, message, committerName, committerEmail string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", name)
	cmd := exec.Command("git", "-C", dir, "commit", "-q", "-m", message)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_AUTHOR_DATE=2024-01-02T00:00:00Z",
		"GIT_COMMITTER_NAME="+committerName, "GIT_COMMITTER_EMAIL="+committerEmail, "GIT_COMMITTER_DATE=2024-01-02T00:00:00Z")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %s: %v", strings.TrimSpace(string(output)), err)
	}
}

// Identities that would corrupt the commit header must never reach an object.
func TestPlanRejectsMalformedAuthorIdentity(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	head := plumbing.NewHash(rev(t, dir, "HEAD"))
	for _, author := range []AuthorInfo{
		{Name: "Evil\ncommitter Mallory <m@x> 1 +0000", Email: "e@x"},
		{Name: "Bad <Name>", Email: "t@example.com"},
		{Name: "Name", Email: " "},
		{Name: " ", Email: "t@example.com"},
		{Name: "Name", Email: "a\x00b@example.com"},
	} {
		change := ForgeChange{OriginalHash: head, Operation: ForgeEdit, NewAuthor: &author}
		if codes := planBranchCodes(t, dir, "refs/heads/main", change); codes != "invalid_author_identity" {
			t.Fatalf("author %+v: codes = %q, want invalid_author_identity", author, codes)
		}
	}
}

// An author edit renames the committer only when the author committed the
// change themselves, like a mailmap entry.
func TestAuthorEditRenamesCommitterOnlyWhenSelfCommitted(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "self")
	self := rev(t, dir, "HEAD")
	commitWithCommitter(t, dir, "b.txt", "applied", "Maintainer", "maint@example.com")
	applied := rev(t, dir, "HEAD")

	author := &AuthorInfo{Name: "New Name", Email: "new@example.com"}
	apply(t, dir,
		ForgeChange{OriginalHash: plumbing.NewHash(self), Operation: ForgeEdit, NewAuthor: author},
		ForgeChange{OriginalHash: plumbing.NewHash(applied), Operation: ForgeEdit, NewAuthor: author},
	)
	got := strings.TrimSpace(gitOutput(t, dir, "log", "--format=%an <%ae> / %cn <%ce>", "main"))
	want := "New Name <new@example.com> / Maintainer <maint@example.com>\nNew Name <new@example.com> / New Name <new@example.com>"
	if got != want {
		t.Fatalf("identities:\n%s\nwant:\n%s", got, want)
	}
}

// A conflicted merge in this worktree blocks rewriting the checked-out
// branch, but not a branch the merge does not involve.
func TestPlanRefusesRewriteDuringMerge(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "f.txt", "base\n", "base")
	gitOutput(t, dir, "branch", "other")
	gitOutput(t, dir, "checkout", "-q", "-b", "side")
	commitFile(t, dir, "f.txt", "side\n", "side")
	gitOutput(t, dir, "checkout", "-q", "main")
	commitFile(t, dir, "f.txt", "main\n", "main")
	head := plumbing.NewHash(rev(t, dir, "HEAD"))
	if _, err := gitOutputErr(dir, "merge", "-q", "side"); err == nil {
		t.Fatal("merge unexpectedly succeeded")
	}

	edit := ForgeChange{OriginalHash: head, Operation: ForgeEdit, NewMessage: "x"}
	if codes := planBranchCodes(t, dir, "refs/heads/main", edit); codes != "operation_in_progress" {
		t.Fatalf("codes = %q, want operation_in_progress", codes)
	}
	base := ForgeChange{OriginalHash: plumbing.NewHash(rev(t, dir, "other")), Operation: ForgeEdit, NewMessage: "x"}
	if codes := planBranchCodes(t, dir, "refs/heads/other", base); codes != "" {
		t.Fatalf("rewriting an uninvolved branch: codes = %q, want none", codes)
	}
}

// A rebase runs on a detached HEAD and moves its branch when it finishes, so
// that branch must not be rewritten underneath it.
func TestPlanRefusesBranchBeingRebased(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	gitOutput(t, dir, "branch", "feature")
	gitOutput(t, dir, "branch", "other")
	gitOutput(t, dir, "checkout", "-q", "--detach")
	state := filepath.Join(dir, ".git", "rebase-merge")
	if err := os.MkdirAll(state, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "head-name"), []byte("refs/heads/feature\n"), 0644); err != nil {
		t.Fatal(err)
	}

	edit := ForgeChange{OriginalHash: plumbing.NewHash(rev(t, dir, "feature")), Operation: ForgeEdit, NewMessage: "x"}
	if codes := planBranchCodes(t, dir, "refs/heads/feature", edit); codes != "operation_in_progress" {
		t.Fatalf("codes = %q, want operation_in_progress", codes)
	}
	if codes := planBranchCodes(t, dir, "refs/heads/other", edit); codes != "" {
		t.Fatalf("rewriting a branch the rebase does not touch: codes = %q, want none", codes)
	}
}
