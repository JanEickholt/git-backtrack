package gitops

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// Git stores commit dates as seconds since 1970; earlier dates must be
// refused instead of written as negative timestamps.
func TestPlanRejectsDatesBefore1970(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	head := plumbing.NewHash(rev(t, dir, "HEAD"))
	early := time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC)
	if codes := planBranchCodes(t, dir, "refs/heads/main", ForgeChange{OriginalHash: head, Operation: ForgeEdit, NewDate: &early}); codes != "invalid_author_date" {
		t.Fatalf("author date 1969: codes = %q, want invalid_author_date", codes)
	}
	if codes := planBranchCodes(t, dir, "refs/heads/main", ForgeChange{OriginalHash: head, Operation: ForgeEdit, NewCommitterDate: &early}); codes != "invalid_committer_date" {
		t.Fatalf("committer date 1969: codes = %q, want invalid_committer_date", codes)
	}
	epoch := time.Unix(0, 0)
	if codes := planBranchCodes(t, dir, "refs/heads/main", ForgeChange{OriginalHash: head, Operation: ForgeEdit, NewDate: &epoch}); codes != "" {
		t.Fatalf("the epoch itself: codes = %q, want none", codes)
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

// Rebases and bisects run on a detached HEAD in whichever worktree started
// them; the branch they return to must not move underneath them.
func TestPlanRefusesBranchBusyInAnotherWorktree(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	gitOutput(t, dir, "checkout", "-q", "-b", "feature")
	commitFile(t, dir, "b.txt", "b\n", "b")
	commitFile(t, dir, "c.txt", "c\n", "c")
	commitFile(t, dir, "d.txt", "d\n", "d")
	gitOutput(t, dir, "checkout", "-q", "main")
	gitOutput(t, dir, "branch", "bisected", "feature")

	rebasing := filepath.Join(t.TempDir(), "rebasing")
	gitOutput(t, dir, "worktree", "add", "-q", rebasing, "feature")
	if _, err := gitOutputErr(rebasing, "rebase", "-q", "--force-rebase", "--exec", "false", "HEAD~1"); err == nil {
		t.Fatal("rebase with a failing exec unexpectedly finished")
	}
	bisecting := filepath.Join(t.TempDir(), "bisecting")
	gitOutput(t, dir, "worktree", "add", "-q", bisecting, "bisected")
	gitOutput(t, bisecting, "bisect", "start", "HEAD", "HEAD~3")

	for _, branch := range []string{"feature", "bisected"} {
		edit := ForgeChange{OriginalHash: plumbing.NewHash(rev(t, dir, branch)), Operation: ForgeEdit, NewMessage: "x"}
		if codes := planBranchCodes(t, dir, plumbing.NewBranchReferenceName(branch), edit); codes != "operation_in_progress" {
			t.Fatalf("%s: codes = %q, want operation_in_progress", branch, codes)
		}
	}
	edit := ForgeChange{OriginalHash: plumbing.NewHash(rev(t, dir, "main")), Operation: ForgeEdit, NewMessage: "x"}
	if codes := planBranchCodes(t, dir, "refs/heads/main", edit); codes != "" {
		t.Fatalf("main is not involved: codes = %q, want none", codes)
	}
}

// A shallow clone lacks the parents of its boundary commits, so those cannot
// be rewritten; the commits above the boundary still can.
func TestPlanRefusesShallowBoundaryCommits(t *testing.T) {
	origin := initGitRepo(t)
	commitFile(t, origin, "a.txt", "a\n", "a")
	commitFile(t, origin, "b.txt", "b\n", "b")
	commitFile(t, origin, "c.txt", "c\n", "c")
	dir := t.TempDir()
	gitOutput(t, dir, "clone", "-q", "--depth", "2", "file://"+origin, ".")

	boundary := plumbing.NewHash(rev(t, dir, "HEAD~1"))
	for _, op := range []ForgeOperation{ForgeEdit, ForgeDrop} {
		change := ForgeChange{OriginalHash: boundary, Operation: op, NewMessage: "x"}
		if codes := planBranchCodes(t, dir, "refs/heads/main", change); codes != "shallow_boundary" {
			t.Fatalf("operation %v on the boundary: codes = %q, want shallow_boundary", op, codes)
		}
	}
	apply(t, dir, ForgeChange{OriginalHash: plumbing.NewHash(rev(t, dir, "HEAD")), Operation: ForgeEdit, NewMessage: "c2"})
	if out, err := gitOutputErr(dir, "fsck", "--no-progress"); err != nil {
		t.Fatalf("fsck after rewriting above the boundary: %s: %v", out, err)
	}
	if subjects := strings.Join(strings.Fields(gitOutput(t, dir, "log", "--format=%s")), " "); subjects != "c2 b" {
		t.Fatalf("log = %q, want c2 b", subjects)
	}
}

func TestPlanRejectsMessagesGitCannotStore(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	head := plumbing.NewHash(rev(t, dir, "HEAD"))
	for _, message := range []string{"nul\x00byte", " \n\t\n"} {
		if codes := planBranchCodes(t, dir, "refs/heads/main", ForgeChange{OriginalHash: head, NewMessage: message}); codes != "invalid_message" {
			t.Errorf("message %q: codes = %q, want invalid_message", message, codes)
		}
	}
}

// commitLatin1 commits a file with message and identities stored as
// ISO-8859-1 bytes under an encoding header, like git with
// i18n.commitEncoding set.
func commitLatin1(t *testing.T, dir, encodingName string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "l.txt"), []byte("l\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", "l.txt")
	cmd := exec.Command("git", "-C", dir, "-c", "i18n.commitEncoding="+encodingName, "commit", "-q", "-m", "caf\xe9")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Jos\xe9", "GIT_COMMITTER_NAME=Ren\xe9")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %s: %v", strings.TrimSpace(string(output)), err)
	}
}

// Editing the author of a commit stored as ISO-8859-1 converts its other text
// to UTF-8 instead of mixing two encodings under one header.
func TestEditConvertsLegacyEncodedCommitToUTF8(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitLatin1(t, dir, "ISO-8859-1")
	head := plumbing.NewHash(rev(t, dir, "HEAD"))

	apply(t, dir, ForgeChange{OriginalHash: head, NewAuthor: &AuthorInfo{Name: "Jos\u00e9 New", Email: "new@example.com"}})
	raw := gitOutput(t, dir, "cat-file", "commit", "HEAD")
	if strings.Contains(raw, "\nencoding ") {
		t.Fatalf("encoding header kept:\n%s", raw)
	}
	for _, want := range []string{"author Jos\u00e9 New <new@example.com>", "committer Ren\u00e9 <", "\n\ncaf\u00e9\n"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("commit lacks %q:\n%q", want, raw)
		}
	}
}

func TestPlanRefusesTextChangesInUnknownEncoding(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitLatin1(t, dir, "x-unknown-charset")
	head := plumbing.NewHash(rev(t, dir, "HEAD"))
	if codes := planBranchCodes(t, dir, "refs/heads/main", ForgeChange{OriginalHash: head, NewMessage: "new"}); codes != "unsupported_encoding" {
		t.Fatalf("codes = %q, want unsupported_encoding", codes)
	}
	date := time.Date(2024, 3, 1, 9, 0, 0, 0, time.UTC)
	if codes := planBranchCodes(t, dir, "refs/heads/main", ForgeChange{OriginalHash: head, NewDate: &date}); codes != "" {
		t.Fatalf("date-only change refused: %q", codes)
	}
}
