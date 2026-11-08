package gitops

import (
	"fmt"
	"maps"
	"math/rand"
	"os/exec"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func writeBlob(t *testing.T, hr *HistoryRewriter, content string) plumbing.Hash {
	t.Helper()
	obj := hr.repo.repo.Storer.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	w, err := obj.Writer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	hash, err := hr.repo.repo.Storer.SetEncodedObject(obj)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func newTestRewriter(t *testing.T) (string, *HistoryRewriter) {
	t.Helper()
	dir := initGitRepo(t)
	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	return dir, NewHistoryRewriter(repo)
}

func TestWriteTreeMatchesGitMktree(t *testing.T) {
	dir, hr := newTestRewriter(t)
	blob := writeBlob(t, hr, "x\n")
	sub, err := hr.writeTree([]object.TreeEntry{{Name: "f", Mode: filemode.Regular, Hash: blob}})
	if err != nil {
		t.Fatal(err)
	}
	entries := []object.TreeEntry{
		{Name: "a0", Mode: filemode.Regular, Hash: blob},
		{Name: "a", Mode: filemode.Dir, Hash: sub},
		{Name: "a.b", Mode: filemode.Regular, Hash: blob},
		{Name: "a-b", Mode: filemode.Executable, Hash: blob},
		{Name: "ab", Mode: filemode.Dir, Hash: sub},
		{Name: "b", Mode: filemode.Symlink, Hash: blob},
	}
	slices.SortFunc(entries, gitTreeOrder)
	got, err := hr.writeTree(entries)
	if err != nil {
		t.Fatal(err)
	}
	var input strings.Builder
	for _, entry := range entries {
		kind := "blob"
		if entry.Mode == filemode.Dir {
			kind = "tree"
		}
		fmt.Fprintf(&input, "%06o %s %s\t%s\n", uint32(entry.Mode), kind, entry.Hash, entry.Name)
	}
	cmd := exec.Command("git", "-C", dir, "mktree")
	cmd.Stdin = strings.NewReader(input.String())
	want, err := cmd.Output()
	if err != nil {
		t.Fatalf("git mktree: %v", err)
	}
	if got.String() != strings.TrimSpace(string(want)) {
		t.Fatalf("tree = %s, git mktree = %s", got, want)
	}
}

// TestInProcessMergeMatchesGitMergeTree merges random trees built from a few
// paths and contents, so renames, deletions and additions on both sides,
// file/directory swaps and mode changes all occur, and checks that every
// merge resolved in process is one git merge-tree resolves cleanly to the
// same tree.
func TestInProcessMergeMatchesGitMergeTree(t *testing.T) {
	dir, hr := newTestRewriter(t)
	if err := hr.requireReplayGit(); err != nil {
		t.Skip(err)
	}
	rng := rand.New(rand.NewSource(1))
	paths := []string{"a", "b", "c", "a/x", "a/y", "d/a", "d/b", "d/e/a", "d/e/b", "e"}
	var blobs []plumbing.Hash
	for _, content := range []string{"1\n", "2\n", "3\n"} {
		blobs = append(blobs, writeBlob(t, hr, content))
	}
	modes := []filemode.FileMode{filemode.Regular, filemode.Regular, filemode.Regular, filemode.Executable, filemode.Symlink}
	type file struct {
		mode filemode.FileMode
		blob plumbing.Hash
	}
	randomFile := func() file { return file{modes[rng.Intn(len(modes))], blobs[rng.Intn(len(blobs))]} }
	set := func(tree map[string]file, name string, f file) {
		for other := range tree {
			if strings.HasPrefix(other, name+"/") || strings.HasPrefix(name, other+"/") {
				delete(tree, other) // a path cannot be a file and a directory at once
			}
		}
		tree[name] = f
	}
	mutate := func(tree map[string]file) map[string]file {
		out := maps.Clone(tree)
		for n := 1 + rng.Intn(3); n > 0; n-- {
			name := paths[rng.Intn(len(paths))]
			switch rng.Intn(3) {
			case 0:
				set(out, name, randomFile())
			case 1:
				delete(out, name)
			default: // rename an existing file onto name
				if existing := slices.Sorted(maps.Keys(out)); len(existing) > 0 {
					from := existing[rng.Intn(len(existing))]
					f := out[from]
					delete(out, from)
					set(out, name, f)
				}
			}
		}
		return out
	}
	var build func(tree map[string]file, dir string) plumbing.Hash
	build = func(tree map[string]file, dir string) plumbing.Hash {
		var entries []object.TreeEntry
		subdirs := map[string]bool{}
		for _, name := range slices.Sorted(maps.Keys(tree)) {
			rel, ok := strings.CutPrefix(name, dir)
			if !ok {
				continue
			}
			if first, _, nested := strings.Cut(rel, "/"); nested {
				subdirs[first] = true
				continue
			}
			entries = append(entries, object.TreeEntry{Name: rel, Mode: tree[name].mode, Hash: tree[name].blob})
		}
		for sub := range subdirs {
			entries = append(entries, object.TreeEntry{Name: sub, Mode: filemode.Dir, Hash: build(tree, path.Join(dir, sub)+"/")})
		}
		slices.SortFunc(entries, gitTreeOrder)
		hash, err := hr.writeTree(entries)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}

	const cases = 400
	inProcess := 0
	for i := range cases {
		base := map[string]file{}
		for _, name := range paths {
			if rng.Intn(2) == 0 {
				set(base, name, randomFile())
			}
		}
		ours, theirs := mutate(base), mutate(base)
		b, o, th := build(base, ""), build(ours, ""), build(theirs, "")
		merged, ok, err := hr.mergeTreesInProcess(b, o, th)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if !ok {
			continue
		}
		inProcess++
		out, err := gitOutputErr(dir, "merge-tree", "--write-tree", "--no-messages", "--merge-base="+b.String(), o.String(), th.String())
		if err != nil || strings.TrimSpace(out) != merged.String() {
			t.Fatalf("case %d: in process %s, git merge-tree %q (%v)\nbase   %v\nours   %v\ntheirs %v", i, merged, out, err, base, ours, theirs)
		}
	}
	if inProcess < cases/4 {
		t.Fatalf("only %d of %d merges resolved in process; the test needs more of them", inProcess, cases)
	}
	t.Logf("%d of %d merges resolved in process", inProcess, cases)
}
