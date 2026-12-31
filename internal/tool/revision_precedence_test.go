package tool

import "testing"

func TestListPrefersLocalBranchInRevisionExpressions(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "f", "a", "root")
	root := head(t, dir)
	commitFile(t, dir, "f", "b", "branch tip")
	branch := head(t, dir)
	gitOutput(t, dir, "branch", "topic")
	commitFile(t, dir, "f", "c", "tag target")
	tag := head(t, dir)
	gitOutput(t, dir, "tag", "-a", "topic", "-m", "release")
	gitOutput(t, dir, "update-ref", "ORIG_HEAD", branch)
	for _, name := range []string{"@", "ORIG_HEAD", branch} {
		gitOutput(t, dir, "update-ref", "refs/heads/"+name, root)
		gitOutput(t, dir, "update-ref", "refs/tags/"+name, root)
	}

	for _, tc := range []struct {
		revision, ref, head string
		total               int
	}{
		{"topic", "refs/heads/topic", branch, 2},
		{"topic^0", branch, branch, 2},
		{"topic~1", root, root, 1},
		{"topic^{commit}", branch, branch, 2},
		{"refs/heads/topic^", root, root, 1},
		{"refs/tags/topic^0", tag, tag, 3},
		{"HEAD~1", branch, branch, 2},
		{"@^0", tag, tag, 3},
		{"ORIG_HEAD^0", branch, branch, 2},
		{branch + "^0", branch, branch, 2},
		{":/tag target", tag, tag, 3},
	} {
		t.Run(tc.revision, func(t *testing.T) {
			got := runListResponse(t, dir, "--ref", tc.revision)
			if got.Ref != tc.ref || got.Head != tc.head || got.Total != tc.total || len(got.Commits) != tc.total || got.Commits[0].Hash != tc.head {
				t.Fatalf("got ref %q head %s total %d commits %v, want ref %q head %s total %d", got.Ref, got.Head, got.Total, got.Commits, tc.ref, tc.head, tc.total)
			}
		})
	}
}
