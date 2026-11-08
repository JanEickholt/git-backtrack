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

func TestApplyChangesDropsMiddleCommit(t *testing.T) {
	dir := initGitRepo(t)

	commitFile(t, dir, "base.txt", "base\n", "base")
	commitFile(t, dir, "drop.txt", "drop\n", "bad")
	badHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "keep.txt", "keep\n", "good")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)

	result, err := rewriter.ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(badHash),
		Operation:    ForgeDrop,
	}})
	if err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	if len(result.ChangedRefs) != 2 {
		t.Fatalf("changed refs = %d, want 2", len(result.ChangedRefs))
	}

	log := gitOutput(t, dir, "log", "--format=%s")
	if strings.Contains(log, "bad") {
		t.Fatalf("dropped commit still appears in log:\n%s", log)
	}
	if !strings.Contains(log, "good") {
		t.Fatalf("descendant commit missing from log:\n%s", log)
	}

	if _, err := gitOutputErr(dir, "cat-file", "-e", "HEAD:drop.txt"); err == nil {
		t.Fatalf("dropped file is still present in HEAD")
	}
	if _, err := gitOutputErr(dir, "cat-file", "-e", "HEAD:keep.txt"); err != nil {
		t.Fatalf("kept descendant file missing from HEAD: %v", err)
	}
}

func TestApplyChangesDropConflictLeavesBranchUnchanged(t *testing.T) {
	dir := initGitRepo(t)

	commitFile(t, dir, "file.txt", "one\ntwo\nthree\n", "base")
	commitFile(t, dir, "file.txt", "ONE\ntwo\nthree\n", "first")
	commitFile(t, dir, "file.txt", "ONE\nTWO\nthree\n", "bad")
	badHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "file.txt", "ONE\nTWO\nTHREE\n", "good")
	originalHead := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)

	_, err = rewriter.ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(badHash),
		Operation:    ForgeDrop,
	}})
	if err == nil || !strings.Contains(err.Error(), "failed to replay commit") {
		t.Fatalf("expected replay conflict, got %v", err)
	}

	currentHead := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	if currentHead != originalHead {
		t.Fatalf("HEAD changed after failed rewrite: got %s want %s", currentHead, originalHead)
	}
}

func TestApplyChangesDropsRootCommit(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "root.txt", "root\n", "root")
	rootHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "second.txt", "second\n", "second")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	result, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(rootHash),
		Operation:    ForgeDrop,
	}})
	if err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	if got := strings.TrimSpace(gitOutput(t, dir, "log", "--format=%s")); got != "second" {
		t.Fatalf("log = %q, want only the second commit", got)
	}
	if parents := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%P")); parents != "" {
		t.Fatalf("new root has parents %q", parents)
	}
	if files := strings.TrimSpace(gitOutput(t, dir, "ls-tree", "--name-only", "HEAD")); files != "second.txt" {
		t.Fatalf("tree = %q, want only second.txt", files)
	}
	if got, ok := result.ChangedRefs[plumbing.NewHash(rootHash)]; !ok || !got.IsZero() {
		t.Fatalf("dropped root maps to %v (present %v), want zero hash", got, ok)
	}
}

func TestApplyChangesRefusesToDropEveryCommit(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "root.txt", "root\n", "root")
	rootHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	_, err = NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(rootHash), Operation: ForgeDrop}})
	var planErrs PlanErrors
	if !errors.As(err, &planErrs) || planErrs[0].Code != "empty_history" {
		t.Fatalf("expected empty_history plan error, got %v", err)
	}
	if head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")); head != rootHash {
		t.Fatalf("HEAD moved to %s", head)
	}
}

// With commit.gpgsign on, a commit by an author that has neither a per-email
// key nor a UID on the default key must fail the rewrite loudly (the default
// key is never attached to someone else's commit) and leave the branch alone.
func TestApplyChangesOtherAuthorWithoutKeyFailsLoudly(t *testing.T) {
	dir := initGitRepo(t)
	commitFileAt(t, dir, "file.txt", "content\n", "other author", "2024-01-01T00:00:00Z")
	targetHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	gitOutput(t, dir, "config", "user.email", "me@example.com")
	gitOutput(t, dir, "config", "user.signingkey", "DEFAULT")
	gitOutput(t, dir, "config", "commit.gpgsign", "true")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	newDate := mustParseTime(t, "2024-02-03T04:05:06Z")
	_, err = NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(targetHash),
		Operation:    ForgeEdit,
		NewDate:      &newDate,
	}})
	var sigErr *SigningError
	if !errors.As(err, &sigErr) {
		t.Fatalf("expected SigningError, got %v", err)
	}
	if head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")); head != targetHash {
		t.Fatalf("HEAD moved to %s after failed signing", head)
	}
}

func TestApplyChangesAllowUnsignedReportsUnsignedCommits(t *testing.T) {
	dir := initGitRepo(t)
	commitFileAt(t, dir, "file.txt", "content\n", "other author", "2024-01-01T00:00:00Z")
	targetHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	gitOutput(t, dir, "config", "user.email", "me@example.com")
	gitOutput(t, dir, "config", "user.signingkey", "DEFAULT")
	gitOutput(t, dir, "config", "commit.gpgsign", "true")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	newDate := mustParseTime(t, "2024-02-03T04:05:06Z")
	rewriter := NewHistoryRewriter(repo)
	rewriter.AllowUnsigned = true
	result, err := rewriter.ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(targetHash),
		Operation:    ForgeEdit,
		NewDate:      &newDate,
	}})
	if err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	newHash := result.ChangedRefs[plumbing.NewHash(targetHash)]
	if len(result.Unsigned) != 1 || result.Unsigned[0] != plumbing.NewHash(targetHash) {
		t.Fatalf("unsigned = %v, want the original commit [%s]", result.Unsigned, targetHash)
	}
	if result.NewHead != newHash {
		t.Fatalf("new head = %s, want %s", result.NewHead, newHash)
	}
	if sig := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%G?", newHash.String())); sig != "N" {
		t.Fatalf("signature status = %q, want unsigned", sig)
	}
}

// A repository-local commit.gpgsign=false must override a global true.
func TestApplyChangesLocalGPGSignFalseOverridesGlobal(t *testing.T) {
	dir := initGitRepo(t)
	commitFileAt(t, dir, "file.txt", "content\n", "one", "2024-01-01T00:00:00Z")
	targetHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	gitOutput(t, dir, "config", "--global", "commit.gpgsign", "true")
	gitOutput(t, dir, "config", "--global", "user.signingkey", "DEFAULT")
	gitOutput(t, dir, "config", "commit.gpgsign", "false")
	t.Cleanup(func() {
		gitOutputErr(dir, "config", "--global", "--unset", "commit.gpgsign")
		gitOutputErr(dir, "config", "--global", "--unset", "user.signingkey")
	})

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	newDate := mustParseTime(t, "2024-02-03T04:05:06Z")
	if _, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(targetHash),
		Operation:    ForgeEdit,
		NewDate:      &newDate,
	}}); err != nil {
		t.Fatalf("apply changes: %v", err)
	}
}

func TestApplyChangesEditAllCommitsPreservesMergeShape(t *testing.T) {
	dir := initGitRepo(t)

	commitFileAt(t, dir, "base.txt", "base\n", "base", "2024-01-01T00:00:00Z")
	commitFileAt(t, dir, "shared.txt", "shared\n", "shared", "2024-01-01T01:00:00Z")
	gitOutput(t, dir, "checkout", "-b", "feature")
	commitFileAt(t, dir, "feature.txt", "feature\n", "feature", "2024-01-01T02:00:00Z")
	gitOutput(t, dir, "checkout", "main")
	commitFileAt(t, dir, "main-one.txt", "main one\n", "main one", "2024-01-01T03:00:00Z")
	commitFileAt(t, dir, "main-two.txt", "main two\n", "main two", "2024-01-01T04:00:00Z")
	gitOutput(t, dir, "merge", "--no-ff", "feature", "-m", "merge feature")
	commitFileAt(t, dir, "tail.txt", "tail\n", "tail", "2024-01-01T05:00:00Z")

	originalCount := strings.TrimSpace(gitOutput(t, dir, "rev-list", "--count", "HEAD"))
	originalSideCount := strings.TrimSpace(gitOutput(t, dir, "rev-list", "--count", "HEAD~1^2", "--not", "HEAD~1^1"))
	if originalCount != "7" || originalSideCount != "1" {
		t.Fatalf("test setup produced count=%s side=%s, want 7 and 1", originalCount, originalSideCount)
	}

	hashes := strings.Fields(gitOutput(t, dir, "log", "--format=%H"))
	newDate := mustParseTime(t, "2024-02-03T04:05:06Z")
	changes := make([]ForgeChange, 0, len(hashes))
	for _, hash := range hashes {
		changes = append(changes, ForgeChange{
			OriginalHash: plumbing.NewHash(hash),
			Operation:    ForgeEdit,
			NewDate:      &newDate,
		})
	}

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if _, err := NewHistoryRewriter(repo).ApplyChanges(changes); err != nil {
		t.Fatalf("apply changes: %v", err)
	}

	count := strings.TrimSpace(gitOutput(t, dir, "rev-list", "--count", "HEAD"))
	if count != originalCount {
		t.Fatalf("commit count = %s, want %s", count, originalCount)
	}
	sideCount := strings.TrimSpace(gitOutput(t, dir, "rev-list", "--count", "HEAD~1^2", "--not", "HEAD~1^1"))
	if sideCount != originalSideCount {
		t.Fatalf("merge side count = %s, want %s", sideCount, originalSideCount)
	}
	if subjects := gitOutput(t, dir, "log", "--format=%s", "HEAD~1^2", "--not", "HEAD~1^1"); strings.TrimSpace(subjects) != "feature" {
		t.Fatalf("merge side subjects = %q, want feature only", strings.TrimSpace(subjects))
	}
}

func TestApplyChangesDropWithOtherAuthorFailsLoudlyAndKeepsBranch(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "base.txt", "base\n", "base")
	commitFile(t, dir, "drop.txt", "drop\n", "drop")
	dropHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "keep.txt", "keep\n", "keep")
	originalHead := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	gitOutput(t, dir, "config", "user.email", "me@example.com")
	gitOutput(t, dir, "config", "user.signingkey", "DEFAULT")
	gitOutput(t, dir, "config", "commit.gpgsign", "true")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	_, err = NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(dropHash),
		Operation:    ForgeDrop,
	}})
	var sigErr *SigningError
	if !errors.As(err, &sigErr) {
		t.Fatalf("expected SigningError, got %v", err)
	}
	if head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")); head != originalHead {
		t.Fatalf("HEAD moved to %s after failed signing", head)
	}
}

func TestApplyChangesCombinesCommits(t *testing.T) {
	dir := initGitRepo(t)

	commitFile(t, dir, "base.txt", "base\n", "base")
	commitFileAt(t, dir, "one.txt", "one\n", "one", "2024-01-01T01:00:00Z")
	firstHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFileAt(t, dir, "two.txt", "two\n", "two", "2024-01-01T02:00:00Z")
	secondHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "three.txt", "three\n", "three")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	group := []plumbing.Hash{plumbing.NewHash(firstHash), plumbing.NewHash(secondHash)}

	result, err := rewriter.ApplyChanges([]ForgeChange{
		{OriginalHash: group[0], Operation: ForgeCombine, CombineGroup: group, CombineAnchor: group[1]},
		{OriginalHash: group[1], Operation: ForgeCombine, CombineGroup: group, CombineAnchor: group[1]},
	})
	if err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	if len(result.ChangedRefs) != 3 {
		t.Fatalf("changed refs = %d, want 3", len(result.ChangedRefs))
	}
	if result.ChangedRefs[group[0]] != result.ChangedRefs[group[1]] {
		t.Fatalf("combined commits mapped to different replacements")
	}

	count := strings.TrimSpace(gitOutput(t, dir, "rev-list", "--count", "HEAD"))
	if count != "3" {
		t.Fatalf("commit count = %s, want 3", count)
	}
	logSubjects := gitOutput(t, dir, "log", "--format=%s")
	if !strings.Contains(logSubjects, "three") || !strings.Contains(logSubjects, "two") || !strings.Contains(logSubjects, "base") {
		t.Fatalf("combined log missing expected subjects:\n%s", logSubjects)
	}
	if strings.Contains(logSubjects, "one") {
		t.Fatalf("combined log should use anchor message, got:\n%s", logSubjects)
	}
	combinedMessage := gitOutput(t, dir, "log", "-1", "--format=%B", "HEAD~1")
	if strings.TrimSpace(combinedMessage) != "two" {
		t.Fatalf("combined message = %q, want %q", strings.TrimSpace(combinedMessage), "two")
	}
	combinedDate := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%aI", "HEAD~1"))
	if combinedDate != "2024-01-01T02:00:00Z" {
		t.Fatalf("combined date = %q, want anchor date", combinedDate)
	}
	for _, name := range []string{"one.txt", "two.txt", "three.txt"} {
		if _, err := gitOutputErr(dir, "cat-file", "-e", "HEAD:"+name); err != nil {
			t.Fatalf("%s missing from HEAD: %v", name, err)
		}
	}
}

// ApplyChanges plans and applies changes to the checked-out branch in one
// step, as the TUI and tool do with Plan and Apply.
func (hr *HistoryRewriter) ApplyChanges(changes []ForgeChange) (*RewriteResult, error) {
	plan, err := hr.Plan(changes)
	if err != nil {
		return nil, err
	}
	return hr.Apply(plan)
}

func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := gitOutputErr(dir, "init", "-b", "main"); err != nil {
		gitOutput(t, dir, "init")
		gitOutput(t, dir, "checkout", "-b", "main")
	}
	return dir
}

func commitFile(t *testing.T, dir, name, content, message string) {
	commitFileAt(t, dir, name, content, message, "2024-01-01T00:00:00Z")
}

func commitFileAt(t *testing.T, dir, name, content, message, date string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("create dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	gitOutput(t, dir, "add", name)
	cmd := exec.Command("git", "-C", dir, "commit", "-m", message)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_AUTHOR_DATE="+date,
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_COMMITTER_DATE="+date,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %s: %v", strings.TrimSpace(string(output)), err)
	}
}

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse time: %v", err)
	}
	return parsed
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, err := gitOutputErr(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return output
}

func gitOutputErr(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), err
	}
	return string(output), nil
}
