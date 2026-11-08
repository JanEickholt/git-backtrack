package gitops

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// mergeTreesInProcess three-way merges theirs into ours over base without
// running git, as long as every path changed on at most one side: each path
// comes from the side that changed it, recursing into directories both sides
// changed. ok is false as soon as some path changed on both sides, and git
// merge-tree then merges the whole commit. That gives git's result: rename and
// directory-rename detection only change a merge when the other side touched
// the renamed path too, so paths deleted or added on both sides, even
// identically, go to git as well. A file both sides changed the same way
// cannot be a rename source or target and is taken as is.
func (hr *HistoryRewriter) mergeTreesInProcess(base, ours, theirs plumbing.Hash) (merged plumbing.Hash, ok bool, err error) {
	if ours == theirs {
		// Identical sides pair renames identically. Identical subtrees need
		// not: a rename can pair a deletion there with an addition elsewhere
		// that only one side made.
		return theirs, true, nil
	}
	return hr.mergeDirs(base, ours, theirs)
}

func (hr *HistoryRewriter) mergeDirs(base, ours, theirs plumbing.Hash) (merged plumbing.Hash, ok bool, err error) {
	switch {
	case base == ours:
		return theirs, true, nil
	case base == theirs:
		return ours, true, nil
	}
	var sides [3]map[string]object.TreeEntry
	for i, hash := range [3]plumbing.Hash{base, ours, theirs} {
		if sides[i], err = hr.treeEntries(hash); err != nil {
			return plumbing.ZeroHash, false, err
		}
	}
	names := make(map[string]struct{}, len(sides[1])+len(sides[2]))
	for _, side := range sides {
		for name := range side {
			names[name] = struct{}{}
		}
	}
	entries := make([]object.TreeEntry, 0, len(names))
	for name := range names {
		b, inBase := sides[0][name]
		o, inOurs := sides[1][name]
		t, inTheirs := sides[2][name]
		entry, present := o, inOurs
		switch {
		case sameEntry(b, inBase, t, inTheirs):
		case sameEntry(b, inBase, o, inOurs):
			entry, present = t, inTheirs
		case inBase && inOurs && inTheirs && sameEntry(o, true, t, true) && b.Mode != filemode.Dir && o.Mode != filemode.Dir:
		case inBase && inOurs && inTheirs && b.Mode == filemode.Dir && o.Mode == filemode.Dir && t.Mode == filemode.Dir:
			sub, ok, err := hr.mergeDirs(b.Hash, o.Hash, t.Hash)
			if err != nil || !ok {
				return plumbing.ZeroHash, false, err
			}
			entry, present = object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: sub}, sub != emptyTreeHash
		default:
			return plumbing.ZeroHash, false, nil
		}
		if present {
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, gitTreeOrder)
	merged, err = hr.writeTree(entries)
	return merged, err == nil, err
}

func sameEntry(a object.TreeEntry, aPresent bool, b object.TreeEntry, bPresent bool) bool {
	return aPresent == bPresent && (!aPresent || a.Mode == b.Mode && a.Hash == b.Hash)
}

// gitTreeOrder sorts tree entries like git: by name, reading a directory's
// name as if it ended in '/'.
func gitTreeOrder(a, b object.TreeEntry) int {
	n := min(len(a.Name), len(b.Name))
	if c := strings.Compare(a.Name[:n], b.Name[:n]); c != 0 {
		return c
	}
	return cmp.Compare(byteAfterPrefix(a, n), byteAfterPrefix(b, n))
}

func byteAfterPrefix(entry object.TreeEntry, n int) int {
	switch {
	case n < len(entry.Name):
		return int(entry.Name[n])
	case entry.Mode == filemode.Dir:
		return '/'
	default:
		return 0
	}
}

func (hr *HistoryRewriter) treeEntries(hash plumbing.Hash) (map[string]object.TreeEntry, error) {
	tree, err := object.GetTree(hr.repo.repo.Storer, hash)
	if err != nil {
		return nil, fmt.Errorf("read tree %s: %w", shortHash(hash), err)
	}
	entries := make(map[string]object.TreeEntry, len(tree.Entries))
	for _, entry := range tree.Entries {
		entries[entry.Name] = entry
	}
	return entries, nil
}

// writeTree stores a tree from entries already in git order, unless the
// repository has it.
func (hr *HistoryRewriter) writeTree(entries []object.TreeEntry) (plumbing.Hash, error) {
	storer := hr.repo.repo.Storer
	obj := storer.NewEncodedObject()
	if err := (&object.Tree{Entries: entries}).Encode(obj); err != nil {
		return plumbing.ZeroHash, fmt.Errorf("encode tree: %w", err)
	}
	if storer.HasEncodedObject(obj.Hash()) == nil {
		return obj.Hash(), nil
	}
	hash, err := storer.SetEncodedObject(obj)
	if err != nil {
		return plumbing.ZeroHash, fmt.Errorf("store tree: %w", err)
	}
	return hash, nil
}
