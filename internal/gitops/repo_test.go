package gitops

import (
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

func TestParseCommitInfoLogKeepsEveryMessageByte(t *testing.T) {
	output := "1111111111111111111111111111111111111111\x00Test User\x00test@example.com\x002024-01-02T03:04:05+02:00\x00" +
		"2222222222222222222222222222222222222222 3333333333333333333333333333333333333333\x00" +
		"subject\n\nbody \x1e with \x1f separators\n\x00" +
		"4444444444444444444444444444444444444444\x00Root\x00root@example.com\x002024-01-01T00:00:00Z\x00\x00root\n\x00"

	commits := parseCommitInfoLog(output)
	if len(commits) != 2 {
		t.Fatalf("len(commits) = %d, want 2", len(commits))
	}
	commit := commits[0]
	if commit.Hash != plumbing.NewHash("1111111111111111111111111111111111111111") || commit.ShortHash != "1111111" {
		t.Fatalf("hash = %s short %q", commit.Hash, commit.ShortHash)
	}
	if commit.AuthorName != "Test User" || commit.AuthorEmail != "test@example.com" {
		t.Fatalf("author = %q <%q>", commit.AuthorName, commit.AuthorEmail)
	}
	wantDate := time.Date(2024, 1, 2, 3, 4, 5, 0, time.FixedZone("", 2*60*60))
	if !commit.AuthorDate.Equal(wantDate) {
		t.Fatalf("date = %s, want %s", commit.AuthorDate, wantDate)
	}
	if commit.Message != "subject\n\nbody \x1e with \x1f separators" {
		t.Fatalf("message = %q", commit.Message)
	}
	if len(commit.Parents) != 2 {
		t.Fatalf("parents = %d, want 2", len(commit.Parents))
	}
	if root := commits[1]; root.AuthorName != "Root" || len(root.Parents) != 0 || root.Message != "root" {
		t.Fatalf("root commit = %+v", root)
	}
}

// Commit messages may hold the bytes older parsers used as separators; such
// commits must still be listed and resolvable.
func TestListCommitsKeepsMessagesWithSeparatorBytes(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "weird\x1esep\x1fhere")
	commitFile(t, dir, "b.txt", "b\n", "b")
	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	commits, err := repo.ListCommitsTopo("refs/heads/main", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 || commits[1].Message != "weird\x1esep\x1fhere" || !commits[1].StatsLoaded || commits[1].Additions != 1 {
		t.Fatalf("commits = %+v, want both, the odd message intact with stats", commits)
	}
}

func TestParseCommitStatsLog(t *testing.T) {
	output := commitRecordMarker + "1111111111111111111111111111111111111111\x1f\x1f\n" +
		"3\t1\tfile.go\n" +
		"-\t-\tbinary.dat\n" +
		"7\t2\tdir/file.go\n" +
		commitRecordMarker + "2222222222222222222222222222222222222222\x1f\x1f\n" +
		"1\t4\tother.go\n"

	stats := parseCommitStatsLog(output)
	first := plumbing.NewHash("1111111111111111111111111111111111111111")
	second := plumbing.NewHash("2222222222222222222222222222222222222222")
	if stats[first].Additions != 10 || stats[first].Deletions != 3 {
		t.Fatalf("first stats = +%d -%d, want +10 -3", stats[first].Additions, stats[first].Deletions)
	}
	if stats[second].Additions != 1 || stats[second].Deletions != 4 {
		t.Fatalf("second stats = +%d -%d, want +1 -4", stats[second].Additions, stats[second].Deletions)
	}
}
