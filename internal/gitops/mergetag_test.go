package gitops

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// A merge of a signed tag records the tag in a mergetag header. It stays
// while the tagged commit is still a parent and goes once that is rewritten.
func TestMergeTagFollowsTheTaggedParent(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "base.txt", "base\n", "base")
	gitOutput(t, dir, "checkout", "-q", "-b", "side")
	commitFile(t, dir, "s.txt", "s\n", "side work")
	tagged := rev(t, dir, "HEAD")
	gitOutput(t, dir, "checkout", "-q", "main")
	commitFile(t, dir, "m.txt", "m\n", "main work")
	gitOutput(t, dir, "merge", "-q", "--no-ff", "side", "-m", "merge v1")

	raw := gitOutput(t, dir, "cat-file", "commit", "HEAD")
	header, message, _ := strings.Cut(raw, "\n\n")
	mergeTag := "mergetag object " + tagged + "\n type commit\n tag v1\n tagger T <t@example.com> 1700000000 +0000\n \n v1\n" +
		" -----BEGIN PGP SIGNATURE-----\n placeholder\n -----END PGP SIGNATURE-----"
	cmd := exec.Command("git", "-C", dir, "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Stdin = strings.NewReader(header + "\n" + mergeTag + "\n\n" + message)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("write merge with mergetag: %v", err)
	}
	gitOutput(t, dir, "update-ref", "refs/heads/main", strings.TrimSpace(string(out)))

	apply(t, dir, ForgeChange{OriginalHash: plumbing.NewHash(rev(t, dir, "main^1")), Operation: ForgeEdit, NewMessage: "main work, reworded"})
	if got := gitOutput(t, dir, "cat-file", "commit", "main"); !strings.Contains(got, "mergetag object "+tagged) {
		t.Fatalf("rewording the other parent dropped the mergetag:\n%s", got)
	}

	apply(t, dir, ForgeChange{OriginalHash: plumbing.NewHash(tagged), Operation: ForgeEdit, NewMessage: "side work, reworded"})
	if got := gitOutput(t, dir, "cat-file", "commit", "main"); strings.Contains(got, "mergetag") {
		t.Fatalf("mergetag kept after its tagged commit was rewritten:\n%s", got)
	}
}

func TestKeepsMergeTagNeedsEveryTaggedCommit(t *testing.T) {
	a := plumbing.NewHash("1111111111111111111111111111111111111111")
	b := plumbing.NewHash("2222222222222222222222222222222222222222")
	two := "object " + a.String() + "\ntype commit\ntag v1\n\nv1\nobject " + b.String() + "\ntype commit\ntag v2\n"
	for _, tc := range []struct {
		mergeTag string
		parents  []plumbing.Hash
		want     bool
	}{
		{"", []plumbing.Hash{a, b}, false},
		{two, []plumbing.Hash{a, b}, true},
		{two, []plumbing.Hash{a}, false},
		{"object " + b.String() + "\ntype commit\n", []plumbing.Hash{a, b}, true},
	} {
		if got := keepsMergeTag(tc.mergeTag, tc.parents); got != tc.want {
			t.Errorf("keepsMergeTag(%q, %v) = %v, want %v", tc.mergeTag, tc.parents, got, tc.want)
		}
	}
}
