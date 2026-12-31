package tool

import "testing"

func TestListCountsRootLinesWhenGitHidesRootDiffs(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "sample", "a\nb\nc\n", "root")
	gitOutput(t, dir, "config", "log.showRoot", "false")

	for _, args := range [][]string{{"--stats"}, {"--fields", "additions,deletions", "--email", "test@example.com"}} {
		response := runListResponse(t, dir, args...)
		if len(response.Commits) != 1 {
			t.Fatalf("list %v returned %d commits, want 1", args, len(response.Commits))
		}
		root := response.Commits[0]
		if root.Additions == nil || root.Deletions == nil {
			t.Fatalf("list %v omitted line counts", args)
		}
		if *root.Additions != 3 || *root.Deletions != 0 {
			t.Errorf("list %v returned +%d -%d, want +3 -0", args, *root.Additions, *root.Deletions)
		}
	}
}
