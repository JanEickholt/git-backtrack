package gitops

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// emptyTreeHash is git's well-known empty tree. Commits that lose their only
// parent (a dropped root) are replayed against it.
var emptyTreeHash = plumbing.NewHash("4b825dc642cb6eb9a060e54bf8d69288fbee4904")

// historyGraph is the commit DAG reachable from a tip, oldest first, so every
// commit comes after all of its parents.
type historyGraph struct {
	order   []plumbing.Hash
	index   map[plumbing.Hash]int
	parents map[plumbing.Hash][]plumbing.Hash
}

// Deliberate shortcut: the whole history reachable from HEAD is listed even
// when only recent commits change. A full `rev-list --parents` walk is cheap
// next to listing commits with messages (which validation already does); bound
// the walk if repositories beyond ~1M commits become a target.
func (hr *HistoryRewriter) loadHistoryGraph(tip plumbing.Hash) (*historyGraph, error) {
	out, err := hr.gitOutput(hr.repo.path, "rev-list", "--topo-order", "--reverse", "--parents", tip.String())
	if err != nil {
		return nil, fmt.Errorf("walk history: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	graph := &historyGraph{
		order:   make([]plumbing.Hash, 0, len(lines)),
		index:   make(map[plumbing.Hash]int, len(lines)),
		parents: make(map[plumbing.Hash][]plumbing.Hash, len(lines)),
	}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		hash := plumbing.NewHash(fields[0])
		parents := make([]plumbing.Hash, 0, len(fields)-1)
		for _, parent := range fields[1:] {
			parents = append(parents, plumbing.NewHash(parent))
		}
		graph.index[hash] = len(graph.order)
		graph.order = append(graph.order, hash)
		graph.parents[hash] = parents
	}
	return graph, nil
}

// commitRef names a commit of the rewritten history: one produced by the
// rewrite (node), an existing commit kept as is (hash), or no commit at all
// (both zero), which is what a dropped root leaves behind.
type commitRef struct {
	node *plannedCommit
	hash plumbing.Hash
}

func (r commitRef) isNone() bool { return r.node == nil && r.hash.IsZero() }

// keeps reports whether r is the existing commit hash itself.
func (r commitRef) keeps(hash plumbing.Hash) bool { return r.node == nil && r.hash == hash }

// inPlace reports whether r is hash itself or its rewrite, rather than a
// commit hash collapsed onto because it was dropped or folded away.
func (r commitRef) inPlace(hash plumbing.Hash) bool {
	return r.keeps(hash) || r.node != nil && r.node.original.Hash == hash
}

// finalHash is the commit id after materialization (zero for no commit).
func (r commitRef) finalHash() plumbing.Hash {
	if r.node != nil {
		return r.node.newHash
	}
	return r.hash
}

// plannedCommit is a commit the rewrite will write.
type plannedCommit struct {
	// original is the commit whose place this one takes (the oldest member
	// for a fold); meta supplies its metadata (the anchor for a fold).
	original *object.Commit
	meta     *object.Commit
	index    int
	parents  []commitRef
	tree     plumbing.Hash

	author    object.Signature
	committer object.Signature
	message   string
	encoding  object.MessageEncoding
	mergeTag  string
	extra     []object.ExtraHeader

	newHash plumbing.Hash
}

type foldGroup struct {
	members []plumbing.Hash // oldest first; members[0] is where the fold lands
	anchor  plumbing.Hash
	node    *plannedCommit
}

// RewritePlan is a fully computed rewrite: every new tree is known (so replay
// conflicts surface here), but no commit object is written and no ref moves.
type RewritePlan struct {
	// Branch is the rewritten branch and Tip its commit when planned.
	Branch plumbing.ReferenceName
	Tip    plumbing.Hash

	// EmptiedMerges lists merge commits removed because every commit they
	// merged in was dropped or folded away, leaving nothing to merge.
	EmptiedMerges []plumbing.Hash
	// TagsOnRewritten maps tag refs to the rewritten commit they keep
	// pointing at (tags never move).
	TagsOnRewritten map[string]plumbing.Hash
	// DroppedMerges maps each dropped merge commit to how many commits it had
	// merged in that leave the branch with it.
	DroppedMerges map[plumbing.Hash]int
	// SkippedRefs lists other branches whose tip is rewritten but which stay
	// on the old history.
	SkippedRefs []SkippedRef
	// SignaturesRemoved lists rewritten commits that are signed although
	// their rewrite will not be: signing is off (commit.gpgsign) and the
	// author has no per-email key.
	SignaturesRemoved []plumbing.Hash

	updates    []refUpdate
	headBranch plumbing.ReferenceName // this checkout's branch, if any

	graph    *historyGraph
	changes  map[plumbing.Hash]ForgeChange
	groups   map[plumbing.Hash]*foldGroup // by member
	affected map[plumbing.Hash]bool
	repl     map[plumbing.Hash]commitRef // where each affected commit's place went
	report   map[plumbing.Hash]commitRef // what each affected commit became, for ChangedRefs
	nodes    []*plannedCommit            // oldest first
	trees    map[plumbing.Hash]plumbing.Hash
	commits  map[plumbing.Hash]*object.Commit
}

// Rewritten reports how many existing commits the plan replaces or removes.
func (p *RewritePlan) Rewritten() int {
	count := 0
	for hash, ref := range p.report {
		if !ref.keeps(hash) {
			count++
		}
	}
	return count
}

// PlanError is a rewrite request the engine refuses before touching anything.
type PlanError struct {
	Code    string
	Hash    plumbing.Hash
	Message string
}

func (e *PlanError) Error() string {
	if e.Hash.IsZero() {
		return e.Message
	}
	return fmt.Sprintf("%s: %s", shortHash(e.Hash), e.Message)
}

// PlanErrors collects every structural problem found in one request.
type PlanErrors []*PlanError

func (e PlanErrors) Error() string {
	parts := make([]string, len(e))
	for i, err := range e {
		parts[i] = err.Error()
	}
	return strings.Join(parts, "; ")
}

// ConflictError reports that replaying a commit onto the rewritten history
// does not merge cleanly.
type ConflictError struct {
	Commit plumbing.Hash
	Paths  []string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("failed to replay commit %s onto the rewritten history: conflict in %s", shortHash(e.Commit), strings.Join(e.Paths, ", "))
}

// Plan validates changes against the history of the checked-out branch and
// computes the rewritten history without writing commits or moving refs.
func (hr *HistoryRewriter) Plan(changes []ForgeChange) (*RewritePlan, error) {
	if err := hr.repo.Reload(); err != nil {
		return nil, err
	}
	head, err := hr.repo.repo.Head()
	if err != nil {
		return nil, fmt.Errorf("failed to get HEAD: %w", err)
	}
	// A detached HEAD is named HEAD, which PlanBranch refuses.
	return hr.PlanBranch(head.Name(), changes)
}

// PlanBranch is Plan for any local branch. A branch that is not checked out
// is rewritten without touching the working tree; one checked out in another
// worktree is refused, since moving it would desync that worktree.
func (hr *HistoryRewriter) PlanBranch(branch plumbing.ReferenceName, changes []ForgeChange) (*RewritePlan, error) {
	if err := hr.repo.Reload(); err != nil {
		return nil, err
	}
	if branch == plumbing.HEAD {
		return nil, PlanErrors{{Code: "detached_head", Message: "HEAD is detached; check out the branch to rewrite first"}}
	}
	if !branch.IsBranch() {
		return nil, PlanErrors{{Code: "ref_not_branch", Message: branch.String() + " is not a local branch; only refs/heads/* can be rewritten"}}
	}
	ref, err := hr.repo.repo.Reference(branch, true)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", branch.Short(), err)
	}
	elsewhere, err := hr.branchesCheckedOutElsewhere()
	if err != nil {
		return nil, err
	}
	if path, ok := elsewhere[branch]; ok {
		return nil, PlanErrors{{Code: "branch_checked_out_elsewhere", Message: branch.Short() + " is checked out in worktree " + path + "; rewrite it from there"}}
	}
	plan := &RewritePlan{
		Branch:  branch,
		Tip:     ref.Hash(),
		repl:    map[plumbing.Hash]commitRef{},
		report:  map[plumbing.Hash]commitRef{},
		trees:   map[plumbing.Hash]plumbing.Hash{},
		commits: map[plumbing.Hash]*object.Commit{},
	}
	if head, err := hr.repo.repo.Head(); err == nil && head.Name().IsBranch() && !hr.repo.isBare() {
		plan.headBranch = head.Name()
	}
	if operation, worktree := hr.operationInProgress(branch, plan.headBranch); operation != "" {
		return nil, PlanErrors{{Code: "operation_in_progress", Message: "a " + operation + " is in progress in " + worktree + "; finish or abort it before rewriting " + branch.Short()}}
	}
	if plan.changes, plan.groups, err = normalizeChanges(changes); err != nil {
		return nil, err
	}
	if len(plan.changes) == 0 {
		return plan, nil
	}
	if plan.graph, err = hr.loadHistoryGraph(plan.Tip); err != nil {
		return nil, err
	}
	if err := plan.validateStructure(); err != nil {
		return nil, err
	}
	shallow, err := hr.repo.shallowCommits()
	if err != nil {
		return nil, err
	}
	if err := plan.refuseShallowBoundary(shallow); err != nil {
		return nil, err
	}
	if err := hr.refuseUnconvertibleText(plan); err != nil {
		return nil, err
	}

	plan.affected = affectedCommits(plan.graph, plan.changes)
	for _, hash := range plan.graph.order {
		if !plan.affected[hash] {
			continue
		}
		if err := hr.planCommit(plan, hash); err != nil {
			return nil, err
		}
	}
	if plan.resolve(plan.Tip).isNone() {
		return nil, PlanErrors{{Code: "empty_history", Message: "the rewrite would leave " + branch.Short() + " without any commit"}}
	}
	plan.countDroppedMerges()
	if err := hr.findTagsOnRewritten(plan); err != nil {
		return nil, err
	}
	if err := hr.findRemovedSignatures(plan); err != nil {
		return nil, err
	}
	if plan.updates, plan.SkippedRefs, err = hr.branchUpdates(plan, elsewhere); err != nil {
		return nil, err
	}
	return plan, nil
}

// affectedCommits marks every changed commit and every descendant of one:
// exactly the commits that need a new object.
func affectedCommits(graph *historyGraph, changes map[plumbing.Hash]ForgeChange) map[plumbing.Hash]bool {
	affected := make(map[plumbing.Hash]bool)
	for _, hash := range graph.order {
		if _, changed := changes[hash]; changed {
			affected[hash] = true
			continue
		}
		for _, parent := range graph.parents[hash] {
			if affected[parent] {
				affected[hash] = true
				break
			}
		}
	}
	return affected
}

// countDroppedMerges counts, for every dropped merge, the commits only it
// brought into the branch: ancestors of its other parents that are not
// ancestors of its first parent.
func (p *RewritePlan) countDroppedMerges() {
	for hash, change := range p.changes {
		parents := p.graph.parents[hash]
		if change.Operation != ForgeDrop || len(parents) < 2 {
			continue
		}
		mainline := p.ancestors(parents[:1])
		merged := 0
		for side := range p.ancestors(parents[1:]) {
			if !mainline[side] {
				merged++
			}
		}
		if p.DroppedMerges == nil {
			p.DroppedMerges = map[plumbing.Hash]int{}
		}
		p.DroppedMerges[hash] = merged
	}
}

func (p *RewritePlan) ancestors(start []plumbing.Hash) map[plumbing.Hash]bool {
	seen := make(map[plumbing.Hash]bool)
	stack := append([]plumbing.Hash(nil), start...)
	for len(stack) > 0 {
		hash := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[hash] {
			continue
		}
		seen[hash] = true
		stack = append(stack, p.graph.parents[hash]...)
	}
	return seen
}

// normalizeChanges indexes effective changes by commit and checks that fold
// groups are consistent: every member carries the same group and anchor.
func normalizeChanges(changes []ForgeChange) (map[plumbing.Hash]ForgeChange, map[plumbing.Hash]*foldGroup, error) {
	byHash := make(map[plumbing.Hash]ForgeChange, len(changes))
	var errs PlanErrors
	for _, change := range changes {
		if !change.HasChanges() {
			continue
		}
		if _, dup := byHash[change.OriginalHash]; dup {
			errs = append(errs, &PlanError{Code: "duplicate_operation", Hash: change.OriginalHash, Message: "commit has more than one change"})
			continue
		}
		if change.NewAuthor != nil {
			if err := change.NewAuthor.Validate(); err != nil {
				errs = append(errs, &PlanError{Code: "invalid_author_identity", Hash: change.OriginalHash, Message: err.Error()})
				continue
			}
		}
		if change.NewMessage != "" {
			if err := ValidateMessage(change.NewMessage); err != nil {
				errs = append(errs, &PlanError{Code: "invalid_message", Hash: change.OriginalHash, Message: err.Error()})
				continue
			}
		}
		if change.NewDate != nil {
			if err := ValidateCommitDate(*change.NewDate); err != nil {
				errs = append(errs, &PlanError{Code: "invalid_author_date", Hash: change.OriginalHash, Message: "author date " + err.Error()})
				continue
			}
		}
		if change.NewCommitterDate != nil {
			if err := ValidateCommitDate(*change.NewCommitterDate); err != nil {
				errs = append(errs, &PlanError{Code: "invalid_committer_date", Hash: change.OriginalHash, Message: "committer date " + err.Error()})
				continue
			}
		}
		byHash[change.OriginalHash] = change
	}

	groups := make(map[plumbing.Hash]*foldGroup)
	for hash, change := range byHash {
		if change.Operation != ForgeCombine || groups[hash] != nil {
			continue
		}
		members := uniqueSortedHashes(append(append([]plumbing.Hash(nil), change.CombineGroup...), hash))
		anchor := change.CombineAnchor
		if anchor.IsZero() {
			anchor = hash
		}
		group := &foldGroup{members: members, anchor: anchor}
		switch {
		case len(members) < 2:
			errs = append(errs, &PlanError{Code: "fold_requires_multiple_commits", Hash: hash, Message: "a fold needs at least two commits"})
			continue
		case !containsHash(members, anchor):
			errs = append(errs, &PlanError{Code: "fold_anchor_not_in_group", Hash: anchor, Message: "fold anchor is not part of its fold"})
			continue
		}
		for _, member := range members {
			other, ok := byHash[member]
			if !ok || other.Operation != ForgeCombine || !sameHashSet(append(append([]plumbing.Hash(nil), other.CombineGroup...), member), members) || effectiveAnchor(other) != anchor {
				errs = append(errs, &PlanError{Code: "fold_group_inconsistent", Hash: member, Message: "every fold member must carry the same fold group and anchor"})
				continue
			}
			if groups[member] != nil {
				errs = append(errs, &PlanError{Code: "duplicate_operation", Hash: member, Message: "commit is part of more than one fold"})
				continue
			}
			groups[member] = group
		}
	}
	if len(errs) > 0 {
		return nil, nil, errs
	}
	return byHash, groups, nil
}

func effectiveAnchor(change ForgeChange) plumbing.Hash {
	if change.CombineAnchor.IsZero() {
		return change.OriginalHash
	}
	return change.CombineAnchor
}

// validateStructure rejects changes the engine cannot express: commits outside
// the branch history, folds containing merges, and folds whose members are not
// one line of history (each an ancestor of the next).
func (p *RewritePlan) validateStructure() error {
	var errs PlanErrors
	for hash := range p.changes {
		if _, ok := p.graph.index[hash]; !ok {
			errs = append(errs, &PlanError{Code: "hash_not_reachable", Hash: hash, Message: "commit is not reachable from " + p.Branch.Short()})
		}
	}
	if len(errs) > 0 {
		return sortPlanErrors(errs)
	}

	seen := make(map[*foldGroup]bool)
	for _, group := range p.groups {
		if seen[group] {
			continue
		}
		seen[group] = true
		sort.Slice(group.members, func(i, j int) bool {
			return p.graph.index[group.members[i]] < p.graph.index[group.members[j]]
		})
		valid := true
		for _, member := range group.members {
			if len(p.graph.parents[member]) > 1 {
				errs = append(errs, &PlanError{Code: "fold_contains_merge", Hash: member, Message: "merge commits cannot be folded"})
				valid = false
			}
		}
		if !valid {
			continue
		}
		for i := 1; i < len(group.members); i++ {
			if !p.isOriginalAncestor(group.members[i-1], group.members[i]) {
				errs = append(errs, &PlanError{Code: "fold_not_linear", Hash: group.members[i], Message: fmt.Sprintf("fold members must lie on one line of history, but %s does not descend from %s", shortHash(group.members[i]), shortHash(group.members[i-1]))})
				break
			}
		}
	}
	if len(errs) > 0 {
		return sortPlanErrors(errs)
	}
	return nil
}

// refuseShallowBoundary rejects changes to the commits a shallow clone was
// cut off below. Their parents are not in the repository, so a rewritten
// boundary commit, or a child moved onto a dropped one, would point at
// missing objects.
func (p *RewritePlan) refuseShallowBoundary(shallow map[plumbing.Hash]bool) error {
	var errs PlanErrors
	for hash := range p.changes {
		if shallow[hash] {
			errs = append(errs, &PlanError{Code: "shallow_boundary", Hash: hash, Message: "commit sits at the shallow clone boundary and its parents are missing; deepen the clone first (git fetch --deepen=<n> or --unshallow)"})
		}
	}
	if len(errs) > 0 {
		return sortPlanErrors(errs)
	}
	return nil
}

func sortPlanErrors(errs PlanErrors) PlanErrors {
	sort.SliceStable(errs, func(i, j int) bool {
		if errs[i].Code != errs[j].Code {
			return errs[i].Code < errs[j].Code
		}
		return errs[i].Hash.String() < errs[j].Hash.String()
	})
	return errs
}

// isOriginalAncestor reports whether ancestor is reachable from descendant in
// the original history. The walk never descends below the ancestor's
// topological position, so it stays proportional to the commits in between.
func (p *RewritePlan) isOriginalAncestor(ancestor, descendant plumbing.Hash) bool {
	floor := p.graph.index[ancestor]
	stack := []plumbing.Hash{descendant}
	seen := map[plumbing.Hash]bool{}
	for len(stack) > 0 {
		hash := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if hash == ancestor {
			return true
		}
		if seen[hash] {
			continue
		}
		seen[hash] = true
		for _, parent := range p.graph.parents[hash] {
			if index, ok := p.graph.index[parent]; ok && index >= floor {
				stack = append(stack, parent)
			}
		}
	}
	return false
}

// resolve maps an original commit to its place in the rewritten history.
func (p *RewritePlan) resolve(hash plumbing.Hash) commitRef {
	if ref, ok := p.repl[hash]; ok {
		return ref
	}
	return commitRef{hash: hash}
}

func (hr *HistoryRewriter) commitObject(plan *RewritePlan, hash plumbing.Hash) (*object.Commit, error) {
	if commit, ok := plan.commits[hash]; ok {
		return commit, nil
	}
	commit, err := hr.repo.repo.CommitObject(hash)
	if err != nil {
		return nil, fmt.Errorf("read commit %s: %w", shortHash(hash), err)
	}
	plan.commits[hash] = commit
	return commit, nil
}

func (hr *HistoryRewriter) treeOf(plan *RewritePlan, hash plumbing.Hash) (plumbing.Hash, error) {
	if tree, ok := plan.trees[hash]; ok {
		return tree, nil
	}
	commit, err := hr.commitObject(plan, hash)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	plan.trees[hash] = commit.TreeHash
	return commit.TreeHash, nil
}

func (hr *HistoryRewriter) treeOfRef(plan *RewritePlan, ref commitRef) (plumbing.Hash, error) {
	switch {
	case ref.node != nil:
		return ref.node.tree, nil
	case ref.isNone():
		return emptyTreeHash, nil
	default:
		return hr.treeOf(plan, ref.hash)
	}
}

// parentTree is the tree a commit's own change is measured against: its first
// parent's tree, or the empty tree for a root.
func (hr *HistoryRewriter) parentTree(plan *RewritePlan, commit *object.Commit) (plumbing.Hash, error) {
	if len(commit.ParentHashes) == 0 {
		return emptyTreeHash, nil
	}
	return hr.treeOf(plan, commit.ParentHashes[0])
}

func (hr *HistoryRewriter) planCommit(plan *RewritePlan, hash plumbing.Hash) error {
	commit, err := hr.commitObject(plan, hash)
	if err != nil {
		return err
	}
	parents := make([]commitRef, len(commit.ParentHashes))
	for i, parent := range commit.ParentHashes {
		parents[i] = plan.resolve(parent)
	}
	change, hasChange := plan.changes[hash]

	if hasChange && change.Operation == ForgeDrop {
		plan.settle(hash, firstOrNone(parents), firstOrNone(parents))
		return nil
	}
	if group := plan.groups[hash]; group != nil {
		if group.members[0] != hash {
			// The member's change already moved into the fold, so its place
			// collapses onto its parent like a drop.
			plan.settle(hash, firstOrNone(parents), commitRef{node: group.node})
			return nil
		}
		node, err := hr.planFold(plan, commit, parents, group)
		if err != nil {
			return err
		}
		group.node = node
		plan.settle(hash, commitRef{node: node}, commitRef{node: node})
		return nil
	}

	tree, err := hr.replayTree(plan, commit, parents)
	if err != nil {
		return err
	}
	newParents := nonEmptyRefs(parents)
	if len(commit.ParentHashes) > 1 && !allRewrittenInPlace(parents, commit.ParentHashes) {
		newParents = plan.mergeParents(parents, commit.ParentHashes)
		if len(newParents) <= 1 {
			only := firstOrNone(newParents)
			onlyTree, err := hr.treeOfRef(plan, only)
			if err != nil {
				return err
			}
			if onlyTree == tree {
				// Nothing is left to merge and the merge adds no content.
				plan.EmptiedMerges = append(plan.EmptiedMerges, hash)
				plan.settle(hash, only, only)
				return nil
			}
		}
	}

	node := newPlannedCommit(commit, commit, change, hasChange, plan.graph.index[hash], newParents, tree)
	if node.unchanged(commit) {
		plan.settle(hash, commitRef{hash: hash}, commitRef{hash: hash})
		return nil
	}
	plan.nodes = append(plan.nodes, node)
	plan.settle(hash, commitRef{node: node}, commitRef{node: node})
	return nil
}

// settle records where hash's place in history went (descendants rewire to
// it) and what hash became (reported in ChangedRefs).
func (p *RewritePlan) settle(hash plumbing.Hash, place, became commitRef) {
	p.repl[hash] = place
	p.report[hash] = became
}

func allRewrittenInPlace(refs []commitRef, parents []plumbing.Hash) bool {
	for i, parent := range parents {
		if !refs[i].inPlace(parent) {
			return false
		}
	}
	return true
}

// replayTree computes the tree of commit on top of its rewritten parents by
// carrying each parent's rewrite delta (old parent tree -> new parent tree)
// into the commit's tree with a three-way merge. For a single parent this is a
// cherry-pick; for a merge it keeps the original resolution and only replays
// what changed underneath each side. Unchanged parents cost nothing.
func (hr *HistoryRewriter) replayTree(plan *RewritePlan, commit *object.Commit, parents []commitRef) (plumbing.Hash, error) {
	tree := commit.TreeHash
	if len(commit.ParentHashes) == 0 {
		return tree, nil
	}
	for i, parent := range commit.ParentHashes {
		if parents[i].keeps(parent) {
			continue
		}
		base, err := hr.treeOf(plan, parent)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		ours, err := hr.treeOfRef(plan, parents[i])
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if tree, err = hr.mergeTrees(commit.Hash, base, ours, tree); err != nil {
			return plumbing.ZeroHash, err
		}
	}
	return tree, nil
}

// planFold builds the commit that replaces a fold group: every member's own
// change, oldest first, replayed onto the rewritten parent of the oldest
// member, carrying the anchor's metadata.
func (hr *HistoryRewriter) planFold(plan *RewritePlan, leader *object.Commit, parents []commitRef, group *foldGroup) (*plannedCommit, error) {
	onto := firstOrNone(parents)
	tree, err := hr.treeOfRef(plan, onto)
	if err != nil {
		return nil, err
	}
	for _, member := range group.members {
		memberCommit, err := hr.commitObject(plan, member)
		if err != nil {
			return nil, err
		}
		base, err := hr.parentTree(plan, memberCommit)
		if err != nil {
			return nil, err
		}
		if tree, err = hr.mergeTrees(member, base, tree, memberCommit.TreeHash); err != nil {
			return nil, err
		}
	}
	anchor, err := hr.commitObject(plan, group.anchor)
	if err != nil {
		return nil, err
	}
	change, hasChange := plan.changes[group.anchor]
	node := newPlannedCommit(leader, anchor, change, hasChange, plan.graph.index[leader.Hash], nonEmptyRefs([]commitRef{onto}), tree)
	plan.nodes = append(plan.nodes, node)
	return node, nil
}

// mergeTrees three-way merges theirs into ours over base and returns the
// result tree. commit names the commit being replayed, for conflict reports.
func (hr *HistoryRewriter) mergeTrees(commit, base, ours, theirs plumbing.Hash) (plumbing.Hash, error) {
	// An in-process failure, such as a tree a partial clone has yet to
	// fetch, falls through to git, which can fetch it.
	if merged, ok, err := hr.mergeTreesInProcess(base, ours, theirs); ok && err == nil {
		return merged, nil
	}
	if err := hr.requireReplayGit(); err != nil {
		return plumbing.ZeroHash, err
	}
	out, err := hr.gitOutput(hr.repo.path, "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages",
		"--merge-base="+base.String(), ours.String(), theirs.String())
	fields := strings.Split(out, "\x00")
	if err != nil {
		if exitCode(err) == 1 && len(fields) > 0 {
			paths := uniqueStrings(fields[1:])
			if len(paths) == 0 {
				paths = []string{"(unknown paths)"}
			}
			return plumbing.ZeroHash, &ConflictError{Commit: commit, Paths: paths}
		}
		return plumbing.ZeroHash, fmt.Errorf("replay commit %s: %w", shortHash(commit), err)
	}
	if len(fields) == 0 || !plumbing.IsHash(fields[0]) {
		return plumbing.ZeroHash, fmt.Errorf("replay commit %s: unexpected merge-tree output %q", shortHash(commit), out)
	}
	return plumbing.NewHash(fields[0]), nil
}

// minReplayGit is the first git whose merge-tree takes plain trees for all
// three sides of a merge (2.45, April 2024).
var minReplayGit = [2]int{2, 45}

// requireReplayGit fails early with a clear message on a git too old to
// replay commits; edit-only rewrites never get here.
func (hr *HistoryRewriter) requireReplayGit() error {
	if hr.replayGitChecked {
		return hr.replayGitErr
	}
	hr.replayGitChecked = true
	out, err := hr.gitOutput(hr.repo.path, "version")
	if err != nil {
		hr.replayGitErr = err
		return err
	}
	version, ok := parseGitVersion(out)
	if !ok {
		return nil // unknown format, e.g. a vendor build: let merge-tree decide
	}
	if version[0] < minReplayGit[0] || version[0] == minReplayGit[0] && version[1] < minReplayGit[1] {
		hr.replayGitErr = fmt.Errorf("dropping or folding commits replays history with git merge-tree, which needs git %d.%d or newer (found %d.%d)", minReplayGit[0], minReplayGit[1], version[0], version[1])
	}
	return hr.replayGitErr
}

// parseGitVersion reads major and minor from `git version` output such as
// "git version 2.39.3 (Apple Git-146)" or "git version 2.47.1.windows.1".
func parseGitVersion(out string) ([2]int, bool) {
	fields := strings.Fields(out)
	if len(fields) < 3 || fields[0] != "git" || fields[1] != "version" {
		return [2]int{}, false
	}
	parts := strings.SplitN(fields[2], ".", 3)
	if len(parts) < 2 {
		return [2]int{}, false
	}
	var version [2]int
	for i := range version {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return [2]int{}, false
		}
		version[i] = n
	}
	return version, true
}

// mergeParents returns the parents a rewritten merge keeps: the first parent
// always, and each other parent unless every commit it merged in was dropped
// or folded away. Dropped roots and duplicates are removed.
func (p *RewritePlan) mergeParents(refs []commitRef, original []plumbing.Hash) []commitRef {
	kept := make([]commitRef, 0, len(refs))
	for i, ref := range refs {
		duplicate := slices.ContainsFunc(kept, func(k commitRef) bool { return sameRef(k, ref) })
		if ref.isNone() || duplicate || i > 0 && p.lostMergedCommits(i, refs, original) {
			continue
		}
		kept = append(kept, ref)
	}
	return kept
}

// lostMergedCommits reports whether merge parent i now resolves to, or is an
// ancestor of, another parent although it was not in the original history.
// Redundancy the original merge already had, as in a --no-ff merge of a branch
// that could have fast-forwarded, does not count: that merge keeps its shape.
func (p *RewritePlan) lostMergedCommits(i int, refs []commitRef, original []plumbing.Hash) bool {
	if refs[i].inPlace(original[i]) {
		// Every commit reachable from a rewritten parent rewrites one of that
		// parent's original ancestors, so no other parent reaches this one
		// unless the original did.
		return false
	}
	reachable := false
	for k, other := range refs {
		if k != i && !other.isNone() && !sameRef(other, refs[i]) && p.isRewrittenAncestor(refs[i], other) {
			reachable = true
			break
		}
	}
	if !reachable {
		return false
	}
	for k, other := range original {
		if k != i && (other == original[i] || p.isOriginalAncestor(original[i], other)) {
			return false
		}
	}
	return true
}

func sameRef(a, b commitRef) bool { return a.node == b.node && a.hash == b.hash }

func (p *RewritePlan) refIndex(ref commitRef) int {
	if ref.node != nil {
		return ref.node.index
	}
	if index, ok := p.graph.index[ref.hash]; ok {
		return index
	}
	return -1
}

// isRewrittenAncestor reports whether ancestor is reachable from descendant in
// the rewritten history. Rewritten parents always sit at a lower topological
// index than their child, so the walk stops below the ancestor's index.
func (p *RewritePlan) isRewrittenAncestor(ancestor, descendant commitRef) bool {
	floor := p.refIndex(ancestor)
	stack := []commitRef{descendant}
	seen := map[commitRef]bool{}
	for len(stack) > 0 {
		ref := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if sameRef(ref, ancestor) {
			return true
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		var parents []commitRef
		if ref.node != nil {
			parents = ref.node.parents
		} else {
			for _, parent := range p.graph.parents[ref.hash] {
				parents = append(parents, p.resolve(parent))
			}
		}
		for _, parent := range parents {
			if !parent.isNone() && p.refIndex(parent) >= floor {
				stack = append(stack, parent)
			}
		}
	}
	return false
}

func firstOrNone(refs []commitRef) commitRef {
	for _, ref := range refs {
		if !ref.isNone() {
			return ref
		}
	}
	return commitRef{}
}

func nonEmptyRefs(refs []commitRef) []commitRef {
	out := make([]commitRef, 0, len(refs))
	for _, ref := range refs {
		if !ref.isNone() {
			out = append(out, ref)
		}
	}
	return out
}

func newPlannedCommit(original, meta *object.Commit, change ForgeChange, hasChange bool, index int, parents []commitRef, tree plumbing.Hash) *plannedCommit {
	node := &plannedCommit{
		original:  original,
		meta:      meta,
		index:     index,
		parents:   parents,
		tree:      tree,
		author:    meta.Author,
		committer: meta.Committer,
		message:   meta.Message,
		encoding:  meta.Encoding,
		mergeTag:  meta.MergeTag,
	}
	for _, header := range meta.ExtraHeaders {
		// Old signatures (including gpgsig-sha256) never survive a rewrite.
		if !strings.HasPrefix(header.Key, "gpgsig") {
			node.extra = append(node.extra, header)
		}
	}
	if hasChange {
		if change.NewAuthor != nil || change.NewMessage != "" {
			// The new text is UTF-8, so the text it joins becomes UTF-8 too,
			// as in git rebase.
			node.convertTextToUTF8()
		}
		if change.NewAuthor != nil {
			// Like a mailmap entry: the committer is renamed too when the
			// author committed the change themselves, and kept when someone
			// else (a maintainer, a forge's web UI) committed it.
			selfCommitted := meta.Committer.Name == meta.Author.Name && strings.EqualFold(meta.Committer.Email, meta.Author.Email)
			node.author.Name = change.NewAuthor.Name
			node.author.Email = change.NewAuthor.Email
			if selfCommitted {
				node.committer.Name = change.NewAuthor.Name
				node.committer.Email = change.NewAuthor.Email
			}
		}
		if change.NewDate != nil {
			node.author.When = *change.NewDate
		}
		node.committer.When = ResolveCommitterWhen(meta, change)
		if change.NewMessage != "" {
			node.message = normalizeMessage(change.NewMessage)
		}
	}
	return node
}

// keepsMergeTag reports whether a merge's mergetag header still holds for the
// new parents. The header embeds the signed tags that were merged, so it stays
// true while every tagged commit is still a parent, even when another parent
// was rewritten, and turns false once a tagged commit was replaced.
func keepsMergeTag(mergeTag string, parents []plumbing.Hash) bool {
	tagged := false
	lines := strings.Split(mergeTag, "\n")
	for i := 0; i+1 < len(lines); i++ {
		// Every embedded tag starts with its object line, then its type.
		if !strings.HasPrefix(lines[i], "object ") || !strings.HasPrefix(lines[i+1], "type ") {
			continue
		}
		if !slices.Contains(parents, plumbing.NewHash(strings.TrimPrefix(lines[i], "object "))) {
			return false
		}
		tagged = true
	}
	return tagged
}

// normalizeMessage gives a replacement message git's trailing newline, so the
// same plan yields the same bytes whatever produced the message.
func normalizeMessage(message string) string {
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	return message
}

// unchanged reports whether the planned commit would be identical to commit,
// so the original object (and any signature it carries) can be kept.
func (n *plannedCommit) unchanged(commit *object.Commit) bool {
	if n.tree != commit.TreeHash || len(n.parents) != len(commit.ParentHashes) {
		return false
	}
	for i, parent := range commit.ParentHashes {
		if !n.parents[i].keeps(parent) {
			return false
		}
	}
	return sameSignature(n.author, commit.Author) && sameSignature(n.committer, commit.Committer) && n.message == commit.Message
}

func sameSignature(a, b object.Signature) bool {
	return a.Name == b.Name && a.Email == b.Email && a.When.Equal(b.When) && a.When.Format("-0700") == b.When.Format("-0700")
}

// materialize writes the planned commits oldest first, signing each before
// its children reference it.
func (hr *HistoryRewriter) materialize(plan *RewritePlan, signer *commitSigner, result *RewriteResult) error {
	for _, node := range plan.nodes {
		parents := make([]plumbing.Hash, len(node.parents))
		sameParents := len(node.parents) == len(node.meta.ParentHashes)
		for i, parent := range node.parents {
			parents[i] = parent.finalHash()
			if sameParents && parents[i] != node.meta.ParentHashes[i] {
				sameParents = false
			}
		}
		commit := &object.Commit{
			Author:       node.author,
			Committer:    node.committer,
			Message:      node.message,
			TreeHash:     node.tree,
			ParentHashes: parents,
			Encoding:     node.encoding,
			ExtraHeaders: node.extra,
		}
		if sameParents || keepsMergeTag(node.mergeTag, parents) {
			commit.MergeTag = node.mergeTag
		}
		if node.tree == emptyTreeHash {
			if err := hr.ensureEmptyTree(); err != nil {
				return err
			}
		}
		obj := hr.repo.repo.Storer.NewEncodedObject()
		if err := commit.Encode(obj); err != nil {
			return fmt.Errorf("encode commit %s: %w", shortHash(node.original.Hash), err)
		}
		hash, err := hr.repo.repo.Storer.SetEncodedObject(obj)
		if err != nil {
			return fmt.Errorf("store commit %s: %w", shortHash(node.original.Hash), err)
		}
		if node.newHash, err = hr.signRewritten(signer, result, hash, node.author.Email, node.meta.Hash); err != nil {
			return err
		}
	}
	return nil
}

func (hr *HistoryRewriter) ensureEmptyTree() error {
	if _, err := hr.repo.repo.Storer.EncodedObject(plumbing.TreeObject, emptyTreeHash); err == nil {
		return nil
	}
	obj := hr.repo.repo.Storer.NewEncodedObject()
	if err := (&object.Tree{}).Encode(obj); err != nil {
		return err
	}
	_, err := hr.repo.repo.Storer.SetEncodedObject(obj)
	return err
}

// findTagsOnRewritten records tags that point at commits the plan replaces;
// tags are never moved, so they keep the pre-rewrite history reachable.
func (hr *HistoryRewriter) findTagsOnRewritten(plan *RewritePlan) error {
	out, err := hr.gitOutput(hr.repo.path, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(*objectname)", "refs/tags")
	if err != nil {
		return fmt.Errorf("list tags: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Split(line, "\x00")
		if len(fields) != 3 {
			continue
		}
		target := fields[1]
		if fields[2] != "" {
			target = fields[2]
		}
		hash := plumbing.NewHash(target)
		if ref, ok := plan.report[hash]; ok && !ref.keeps(hash) {
			if plan.TagsOnRewritten == nil {
				plan.TagsOnRewritten = map[string]plumbing.Hash{}
			}
			plan.TagsOnRewritten[fields[0]] = hash
		}
	}
	return nil
}

func containsHash(hashes []plumbing.Hash, target plumbing.Hash) bool {
	for _, hash := range hashes {
		if hash == target {
			return true
		}
	}
	return false
}

func uniqueSortedHashes(hashes []plumbing.Hash) []plumbing.Hash {
	sort.Slice(hashes, func(i, j int) bool { return hashes[i].String() < hashes[j].String() })
	out := hashes[:0]
	for i, hash := range hashes {
		if i == 0 || hash != hashes[i-1] {
			out = append(out, hash)
		}
	}
	return out
}

func sameHashSet(a, b []plumbing.Hash) bool {
	a = uniqueSortedHashes(append([]plumbing.Hash(nil), a...))
	b = uniqueSortedHashes(append([]plumbing.Hash(nil), b...))
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
