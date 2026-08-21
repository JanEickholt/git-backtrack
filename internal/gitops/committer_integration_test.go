package gitops

import (
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

// Forge-path integration: an author-date-only edit must produce a committer
// date 60-150s after the author date, not a fused identical value.
func TestApplyChangesDateEditAutoDivergesCommitter(t *testing.T) {
	dir := initGitRepo(t)
	commitFileAt(t, dir, "file.txt", "content\n", "one", "2024-01-01T00:00:00Z")
	targetHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	newDate := mustParseTime(t, "2024-06-01T10:00:00Z")
	result, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{
		OriginalHash: plumbing.NewHash(targetHash),
		Operation:    ForgeEdit,
		NewDate:      &newDate,
	}})
	if err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	newHash := result.ChangedRefs[plumbing.NewHash(targetHash)]
	if newHash == plumbing.ZeroHash {
		t.Fatalf("missing changed ref for edited commit")
	}

	author := gitOutput(t, dir, "log", "-1", "--format=%aI", newHash.String())
	committer := gitOutput(t, dir, "log", "-1", "--format=%cI", newHash.String())
	if strings.TrimSpace(author) != "2024-06-01T10:00:00Z" {
		t.Fatalf("author date = %q", author)
	}
	parsedAuthor := mustParseTime(t, strings.TrimSpace(author))
	parsedCommitter := mustParseTime(t, strings.TrimSpace(committer))
	diff := parsedCommitter.Sub(parsedAuthor)
	if diff < 60*time.Second || diff > 150*time.Second {
		t.Fatalf("committer offset = %s, want within [60s,150s] (author %q committer %q)", diff, author, committer)
	}
}

// Replay-path integration: drop + author-date edit must keep the replayed
// commit's committer date diverged from its author date.
func TestReplayAfterDropDivergesCommitter(t *testing.T) {
	dir := initGitRepo(t)
	commitFileAt(t, dir, "a.txt", "a\n", "one", "2024-01-01T09:00:00Z")
	commitFileAt(t, dir, "b.txt", "b\n", "two", "2024-01-02T09:00:00Z")
	commitFileAt(t, dir, "c.txt", "c\n", "three", "2024-01-03T09:00:00Z")
	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	dropHash := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD~1"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	newDate := mustParseTime(t, "2024-06-01T10:00:00Z")
	result, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{
		{OriginalHash: plumbing.NewHash(head), Operation: ForgeEdit, NewDate: &newDate},
		{OriginalHash: plumbing.NewHash(dropHash), Operation: ForgeDrop},
	})
	if err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	replayed := result.ChangedRefs[plumbing.NewHash(head)]
	if replayed == plumbing.ZeroHash {
		t.Fatalf("missing changed ref for replayed commit")
	}

	author := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%aI", replayed.String()))
	committer := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%cI", replayed.String()))
	if author != "2024-06-01T10:00:00Z" {
		t.Fatalf("replayed author date = %q", author)
	}
	if committer == author {
		t.Fatalf("replay path fused dates: author %q == committer %q", author, committer)
	}
	offset := mustParseTime(t, committer).Sub(mustParseTime(t, author))
	if offset < 60*time.Second || offset > 150*time.Second {
		t.Fatalf("replayed committer offset = %s (%s vs %s)", offset, author, committer)
	}
}
