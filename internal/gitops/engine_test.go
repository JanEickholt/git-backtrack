package gitops

import (
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// mergeHistory builds base -> pre -> fork; side: s1 -> s2; main: m1; merge;
// tail. Every commit adds its own file, so expected trees are easy to state.
func mergeHistory(t *testing.T) (dir string, c map[string]string) {
	t.Helper()
	dir = initGitRepo(t)
	c = map[string]string{}
	add := func(name string) {
		commitFileAt(t, dir, name+".txt", name+"\n", name, "2024-01-01T00:00:00Z")
		c[name] = rev(t, dir, "HEAD")
	}
	add("base")
	add("pre")
	gitOutput(t, dir, "checkout", "-q", "-b", "side")
	add("s1")
	add("s2")
	gitOutput(t, dir, "checkout", "-q", "main")
	add("m1")
	gitOutput(t, dir, "merge", "-q", "--no-ff", "side", "-m", "merge side")
	c["merge"] = rev(t, dir, "HEAD")
	add("tail")
	return dir, c
}

func rev(t *testing.T, dir, name string) string {
	t.Helper()
	return strings.TrimSpace(gitOutput(t, dir, "rev-parse", name))
}

func headFiles(t *testing.T, dir, ref string) string {
	t.Helper()
	return strings.Join(strings.Fields(gitOutput(t, dir, "ls-tree", "--name-only", ref)), " ")
}

func apply(t *testing.T, dir string, changes ...ForgeChange) *RewriteResult {
	t.Helper()
	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	result, err := NewHistoryRewriter(repo).ApplyChanges(changes)
	if err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	return result
}

// applyPlan applies changes like apply and returns the plan it carried out.
func applyPlan(t *testing.T, dir string, changes ...ForgeChange) *RewritePlan {
	t.Helper()
	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	rewriter := NewHistoryRewriter(repo)
	plan, err := rewriter.Plan(changes)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if _, err := rewriter.Apply(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return plan
}

func planErr(t *testing.T, dir string, changes ...ForgeChange) *PlanError {
	t.Helper()
	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	_, err = NewHistoryRewriter(repo).Plan(changes)
	var planErrs PlanErrors
	if !errors.As(err, &planErrs) || len(planErrs) == 0 {
		t.Fatalf("expected plan errors, got %v", err)
	}
	return planErrs[0]
}

func drop(hash string) ForgeChange {
	return ForgeChange{OriginalHash: plumbing.NewHash(hash), Operation: ForgeDrop}
}

func fold(anchor string, hashes ...string) []ForgeChange {
	group := make([]plumbing.Hash, len(hashes))
	for i, hash := range hashes {
		group[i] = plumbing.NewHash(hash)
	}
	changes := make([]ForgeChange, len(group))
	for i, hash := range group {
		changes[i] = ForgeChange{OriginalHash: hash, Operation: ForgeCombine, CombineGroup: group, CombineAnchor: plumbing.NewHash(anchor)}
	}
	return changes
}

func TestDropBeforeMergeReplaysBothSides(t *testing.T) {
	dir, c := mergeHistory(t)
	apply(t, dir, drop(c["pre"]))

	if got := headFiles(t, dir, "HEAD"); got != "base.txt m1.txt s1.txt s2.txt tail.txt" {
		t.Fatalf("HEAD files = %q", got)
	}
	if parents := strings.Fields(gitOutput(t, dir, "log", "-1", "--format=%P", "HEAD~1")); len(parents) != 2 {
		t.Fatalf("merge lost its shape, parents = %v", parents)
	}
	if got := headFiles(t, dir, "HEAD~1^2"); got != "base.txt s1.txt s2.txt" {
		t.Fatalf("side tip files = %q", got)
	}
	if got := strings.TrimSpace(gitOutput(t, dir, "rev-list", "--count", "HEAD")); got != "6" {
		t.Fatalf("commit count = %s, want 6", got)
	}
}

func TestDropOnMergedSideKeepsMerge(t *testing.T) {
	dir, c := mergeHistory(t)
	apply(t, dir, drop(c["s1"]))
	if got := headFiles(t, dir, "HEAD"); got != "base.txt m1.txt pre.txt s2.txt tail.txt" {
		t.Fatalf("HEAD files = %q", got)
	}
	if subjects := strings.TrimSpace(gitOutput(t, dir, "log", "--format=%s", "HEAD~1^2", "--not", "HEAD~1^1")); subjects != "s2" {
		t.Fatalf("merged side = %q, want s2 only", subjects)
	}
}

func TestDroppingEveryMergedCommitRemovesTheMerge(t *testing.T) {
	dir, c := mergeHistory(t)
	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewHistoryRewriter(repo).Plan([]ForgeChange{drop(c["s1"]), drop(c["s2"])})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.EmptiedMerges) != 1 || plan.EmptiedMerges[0] != plumbing.NewHash(c["merge"]) {
		t.Fatalf("emptied merges = %v, want the merge", plan.EmptiedMerges)
	}
	if _, err := NewHistoryRewriter(repo).Apply(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if subjects := strings.Join(strings.Fields(gitOutput(t, dir, "log", "--format=%s")), " "); subjects != "tail m1 pre base" {
		t.Fatalf("log = %q, want linear tail m1 pre base", subjects)
	}
}

// noFFHistory builds root -> one; side: side1 -> side2; a --no-ff merge of
// side that could have fast-forwarded; after.
func noFFHistory(t *testing.T) (dir string, c map[string]string) {
	t.Helper()
	dir = initGitRepo(t)
	c = map[string]string{}
	add := func(name string) {
		commitFileAt(t, dir, name+".txt", name+"\n", name, "2024-01-01T00:00:00Z")
		c[name] = rev(t, dir, "HEAD")
	}
	add("root")
	add("one")
	gitOutput(t, dir, "checkout", "-q", "-b", "side")
	add("side1")
	add("side2")
	gitOutput(t, dir, "checkout", "-q", "main")
	gitOutput(t, dir, "merge", "-q", "--no-ff", "side", "-m", "merge side")
	c["merge"] = rev(t, dir, "HEAD")
	add("after")
	return dir, c
}

func TestNoFFMergeSurvivesWhileItMergesSomething(t *testing.T) {
	for name, tc := range map[string]struct {
		changes func(c map[string]string) []ForgeChange
		files   string
	}{
		"fold side":      {func(c map[string]string) []ForgeChange { return fold(c["side1"], c["side1"], c["side2"]) }, "after.txt one.txt root.txt side1.txt side2.txt"},
		"drop side tip":  {func(c map[string]string) []ForgeChange { return []ForgeChange{drop(c["side2"])} }, "after.txt one.txt root.txt side1.txt"},
		"drop side base": {func(c map[string]string) []ForgeChange { return []ForgeChange{drop(c["side1"])} }, "after.txt one.txt root.txt side2.txt"},
		"drop fork":      {func(c map[string]string) []ForgeChange { return []ForgeChange{drop(c["one"])} }, "after.txt root.txt side1.txt side2.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, c := noFFHistory(t)
			if plan := applyPlan(t, dir, tc.changes(c)...); len(plan.EmptiedMerges) != 0 {
				t.Fatalf("emptied merges = %v, want none", plan.EmptiedMerges)
			}
			if got := headFiles(t, dir, "HEAD"); got != tc.files {
				t.Fatalf("HEAD files = %q, want %q", got, tc.files)
			}
			if subject := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%s", "HEAD~1")); subject != "merge side" {
				t.Fatalf("HEAD~1 = %q, want the merge", subject)
			}
			if parents := strings.Fields(gitOutput(t, dir, "log", "-1", "--format=%P", "HEAD~1")); len(parents) != 2 {
				t.Fatalf("merge parents = %v, want 2", parents)
			}
		})
	}

	dir, c := noFFHistory(t)
	if plan := applyPlan(t, dir, drop(c["side1"]), drop(c["side2"])); len(plan.EmptiedMerges) != 1 || plan.EmptiedMerges[0] != plumbing.NewHash(c["merge"]) {
		t.Fatalf("emptied merges = %v, want the merge once nothing is left to merge", plan.EmptiedMerges)
	}
	if subjects := strings.Join(strings.Fields(gitOutput(t, dir, "log", "--format=%s")), " "); subjects != "after one root" {
		t.Fatalf("log = %q, want linear after one root", subjects)
	}
}

// Dropping everything the mainline added since the fork leaves its first
// parent an ancestor of the side; the merge still merges the side in.
func TestDropMainlineSideOfMergeKeepsMerge(t *testing.T) {
	dir, c := mergeHistory(t)
	apply(t, dir, drop(c["m1"]))
	if got := headFiles(t, dir, "HEAD"); got != "base.txt pre.txt s1.txt s2.txt tail.txt" {
		t.Fatalf("HEAD files = %q", got)
	}
	if parents := strings.Fields(gitOutput(t, dir, "log", "-1", "--format=%P", "HEAD~1")); len(parents) != 2 {
		t.Fatalf("merge parents = %v, want 2", parents)
	}
	if got := rev(t, dir, "HEAD~1^1"); got != c["pre"] {
		t.Fatalf("merge first parent = %s, want pre", got)
	}
}

func TestDropMergeCommitUnmergesSide(t *testing.T) {
	dir, c := mergeHistory(t)
	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewHistoryRewriter(repo).Plan([]ForgeChange{drop(c["merge"])})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if got := plan.DroppedMerges[plumbing.NewHash(c["merge"])]; got != 2 {
		t.Fatalf("dropped merge brought in %d commits, want 2", got)
	}
	if _, err := NewHistoryRewriter(repo).Apply(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := headFiles(t, dir, "HEAD"); got != "base.txt m1.txt pre.txt tail.txt" {
		t.Fatalf("HEAD files = %q", got)
	}
	if subjects := strings.Join(strings.Fields(gitOutput(t, dir, "log", "--format=%s")), " "); subjects != "tail m1 pre base" {
		t.Fatalf("log = %q", subjects)
	}
	// The side branch itself keeps its own history.
	if got := rev(t, dir, "side"); got != c["s2"] {
		t.Fatalf("side moved to %s", got)
	}
}

func TestFoldAcrossMerge(t *testing.T) {
	dir, c := mergeHistory(t)
	apply(t, dir, fold(c["pre"], c["pre"], c["tail"])...)
	if got := headFiles(t, dir, "HEAD"); got != "base.txt m1.txt pre.txt s1.txt s2.txt tail.txt" {
		t.Fatalf("HEAD files = %q", got)
	}
	// tail moved into pre, before the fork, so both sides now carry it.
	if got := headFiles(t, dir, "side"); got != "base.txt pre.txt s1.txt s2.txt tail.txt" {
		t.Fatalf("side files = %q", got)
	}
	if subject := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%s", "HEAD")); subject != "merge side" {
		t.Fatalf("HEAD subject = %q, want the merge as new tip", subject)
	}
}

func TestFoldRejectsMergesAndParallelMembers(t *testing.T) {
	dir, c := mergeHistory(t)
	if err := planErr(t, dir, fold(c["m1"], c["m1"], c["merge"])...); err.Code != "fold_contains_merge" {
		t.Fatalf("code = %s, want fold_contains_merge", err.Code)
	}
	if err := planErr(t, dir, fold(c["m1"], c["m1"], c["s1"])...); err.Code != "fold_not_linear" {
		t.Fatalf("code = %s, want fold_not_linear", err.Code)
	}
	inconsistent := fold(c["pre"], c["pre"], c["m1"])[:1]
	if err := planErr(t, dir, inconsistent...); err.Code != "fold_group_inconsistent" {
		t.Fatalf("code = %s, want fold_group_inconsistent", err.Code)
	}
}

// A merge whose conflict was resolved by hand keeps that resolution when an
// unrelated commit below it is dropped.
func TestReplayKeepsMergeConflictResolution(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "shared.txt", "one\n", "base")
	commitFile(t, dir, "junk.txt", "junk\n", "junk")
	junk := rev(t, dir, "HEAD")
	gitOutput(t, dir, "checkout", "-q", "-b", "side")
	commitFile(t, dir, "shared.txt", "side\n", "side edit")
	gitOutput(t, dir, "checkout", "-q", "main")
	commitFile(t, dir, "shared.txt", "main\n", "main edit")
	if _, err := gitOutputErr(dir, "merge", "-q", "side", "-m", "merge side"); err == nil {
		t.Fatal("expected a merge conflict in the fixture")
	}
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("resolved\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", "shared.txt")
	gitOutput(t, dir, "commit", "-q", "--no-edit")

	apply(t, dir, drop(junk))
	if got := gitOutput(t, dir, "show", "HEAD:shared.txt"); got != "resolved\n" {
		t.Fatalf("shared.txt = %q, want the hand resolution", got)
	}
	if got := headFiles(t, dir, "HEAD"); got != "shared.txt" {
		t.Fatalf("HEAD files = %q", got)
	}
}

func TestReplayIgnoresHooksAndKeepsMessagesVerbatim(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "base")
	commitFile(t, dir, "b.txt", "b\n", "drop me")
	dropHash := rev(t, dir, "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("c\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", "c.txt")
	gitOutput(t, dir, "commit", "-q", "--cleanup=verbatim", "-m", "keep\n\n#123 issue ref\n\n\ntrailing  ")
	message := gitOutput(t, dir, "cat-file", "commit", "HEAD")
	message = message[strings.Index(message, "\n\n")+2:]

	hooks := filepath.Join(dir, ".git", "hooks")
	for _, hook := range []string{"pre-commit", "commit-msg", "prepare-commit-msg"} {
		if err := os.WriteFile(filepath.Join(hooks, hook), []byte("#!/bin/sh\necho HOOKED >> \"$1\"\nexit 1\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	gitOutput(t, dir, "config", "commit.cleanup", "strip")

	apply(t, dir, drop(dropHash))
	got := gitOutput(t, dir, "cat-file", "commit", "HEAD")
	if got = got[strings.Index(got, "\n\n")+2:]; got != message {
		t.Fatalf("message changed:\n got %q\nwant %q", got, message)
	}
}

func TestRewriteMovesOtherBranchesAndSkipsOtherWorktrees(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "x.txt", "x\n", "dropme")
	dropHash := rev(t, dir, "HEAD")
	commitFile(t, dir, "b.txt", "b\n", "b")
	gitOutput(t, dir, "branch", "follows")
	gitOutput(t, dir, "branch", "busy")
	commitFile(t, dir, "c.txt", "c\n", "c")
	worktree := filepath.Join(t.TempDir(), "busy")
	gitOutput(t, dir, "worktree", "add", "-q", worktree, "busy")
	busyBefore := rev(t, dir, "busy")

	result := apply(t, dir, drop(dropHash))
	if strings.Contains(gitOutput(t, dir, "log", "--format=%s", "follows"), "dropme") {
		t.Fatal("follows still contains the dropped commit")
	}
	if got := rev(t, dir, "busy"); got != busyBefore {
		t.Fatalf("branch checked out in another worktree moved to %s", got)
	}
	if len(result.SkippedRefs) != 1 || result.SkippedRefs[0].Ref != "refs/heads/busy" {
		t.Fatalf("skipped = %+v, want refs/heads/busy", result.SkippedRefs)
	}
	sort.Strings(result.UpdatedRefs)
	if strings.Join(result.UpdatedRefs, " ") != "refs/heads/follows refs/heads/main" {
		t.Fatalf("updated = %v", result.UpdatedRefs)
	}
	if reflog := gitOutput(t, dir, "reflog", "-1", "--format=%gs", "main"); !strings.Contains(reflog, "git-backtrack: rewrite main") {
		t.Fatalf("reflog = %q, want a git-backtrack entry", reflog)
	}
}

func TestRewriteBranchThatIsNotCheckedOut(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	gitOutput(t, dir, "checkout", "-q", "-b", "topic")
	commitFile(t, dir, "x.txt", "x\n", "dropme")
	dropHash := rev(t, dir, "HEAD")
	commitFile(t, dir, "t.txt", "t\n", "topic work")
	gitOutput(t, dir, "checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("local edit\n"), 0644); err != nil {
		t.Fatal(err)
	}

	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rewriter := NewHistoryRewriter(repo)
	plan, err := rewriter.PlanBranch("refs/heads/topic", []ForgeChange{drop(dropHash)})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if _, err := rewriter.Apply(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := headFiles(t, dir, "topic"); got != "a.txt t.txt" {
		t.Fatalf("topic files = %q", got)
	}
	if status := strings.TrimSpace(gitOutput(t, dir, "status", "--porcelain")); status != "M a.txt" {
		t.Fatalf("working tree touched: %q", status)
	}
}

func TestPlanRefusesDetachedHeadAndUnreachableCommits(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	gitOutput(t, dir, "checkout", "-q", "-b", "other")
	commitFile(t, dir, "o.txt", "o\n", "other only")
	other := rev(t, dir, "HEAD")
	gitOutput(t, dir, "checkout", "-q", "main")
	if err := planErr(t, dir, drop(other)); err.Code != "hash_not_reachable" {
		t.Fatalf("code = %s, want hash_not_reachable", err.Code)
	}
	gitOutput(t, dir, "checkout", "-q", "--detach")
	if err := planErr(t, dir, drop(other)); err.Code != "detached_head" {
		t.Fatalf("code = %s, want detached_head", err.Code)
	}
}

func TestConflictLeavesEverythingUntouched(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "f.txt", "1\n", "one")
	commitFile(t, dir, "f.txt", "2\n", "two")
	two := rev(t, dir, "HEAD")
	commitFile(t, dir, "f.txt", "3\n", "three")
	head := rev(t, dir, "HEAD")

	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{drop(two)})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Commit != plumbing.NewHash(head) || strings.Join(conflict.Paths, ",") != "f.txt" {
		t.Fatalf("expected conflict on f.txt replaying %s, got %v", head[:7], err)
	}
	if got := rev(t, dir, "HEAD"); got != head {
		t.Fatalf("HEAD moved to %s", got)
	}
	if backups := strings.TrimSpace(gitOutput(t, dir, "for-each-ref", "refs/backtrack-backup")); backups != "" {
		t.Fatalf("failed rewrite left backups: %s", backups)
	}
}

func TestTagsOnRewrittenCommitsAreReported(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	gitOutput(t, dir, "tag", "-a", "v1", "-m", "release")
	tagged := rev(t, dir, "HEAD")
	commitFile(t, dir, "c.txt", "c\n", "c")

	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewHistoryRewriter(repo).Plan([]ForgeChange{{OriginalHash: plumbing.NewHash(tagged), NewMessage: "b2"}})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if got := plan.TagsOnRewritten["refs/tags/v1"]; got != plumbing.NewHash(tagged) {
		t.Fatalf("tags on rewritten = %v", plan.TagsOnRewritten)
	}
}

func TestNoOpEditKeepsHistoryAndMakesNoBackup(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "same")
	head := rev(t, dir, "HEAD")
	result := apply(t, dir, ForgeChange{OriginalHash: plumbing.NewHash(head), NewMessage: "same\n"})
	if got := rev(t, dir, "HEAD"); got != head || result.BackupRef != "" || len(result.ChangedRefs) != 0 {
		t.Fatalf("no-op edit rewrote history: head %s backup %q changed %v", got, result.BackupRef, result.ChangedRefs)
	}
}

func TestOpenWorksFromSubdirectoryAndLinkedWorktree(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "sub/a.txt", "a\n", "a")
	commitFile(t, dir, "x.txt", "x\n", "dropme")
	dropHash := rev(t, dir, "HEAD")
	commitFile(t, dir, "b.txt", "b\n", "b")
	gitOutput(t, dir, "checkout", "-q", "-b", "elsewhere")
	gitOutput(t, dir, "checkout", "-q", "main")
	linked := filepath.Join(t.TempDir(), "linked")
	gitOutput(t, dir, "worktree", "add", "-q", linked, "elsewhere")

	apply(t, filepath.Join(linked, "sub"), drop(dropHash))
	if got := headFiles(t, linked, "HEAD"); got != "b.txt sub" {
		t.Fatalf("linked worktree HEAD files = %q", got)
	}
	if status := strings.TrimSpace(gitOutput(t, linked, "status", "--porcelain")); status != "" {
		t.Fatalf("linked worktree not clean: %q", status)
	}
	if got := rev(t, dir, "main"); got == rev(t, linked, "HEAD") {
		t.Fatal("main should keep the old history (it is checked out in the main worktree)")
	}
}

// TestRandomHistoriesProperty drops and folds random commits of random
// merge-heavy histories in which every commit adds its own file, so the
// expected result is exact: the new tip holds the files of every commit not
// dropped, every surviving commit keeps its subject and author, and a merge
// survives, with both parents, exactly when a commit it merged in survives as
// a commit of its own.
func TestRandomHistoriesProperty(t *testing.T) {
	merges := 0
	t.Cleanup(func() {
		if merges < 6 {
			t.Errorf("only %d merges across all seeds; the property needs merge-heavy histories", merges)
		}
	})
	for seed := int64(1); seed <= 12; seed++ {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			dir := randomMergeHistory(t, rng)

			type commit struct {
				hash, subject string
				parents       []string
			}
			var commits []commit
			byHash := map[string]commit{}
			for _, line := range strings.Split(strings.TrimSpace(gitOutput(t, dir, "log", "--format=%H|%s|%P")), "\n") {
				parts := strings.SplitN(line, "|", 3)
				c := commit{parts[0], parts[1], strings.Fields(parts[2])}
				commits = append(commits, c)
				byHash[c.hash] = c
				if len(c.parents) > 1 {
					merges++
				}
			}
			isMerge := func(c commit) bool { return len(c.parents) > 1 }

			var changes []ForgeChange
			dropped := map[string]bool{}
			for _, c := range commits {
				if !isMerge(c) && rng.Intn(4) == 0 && len(dropped) < 4 {
					changes = append(changes, drop(c.hash))
					dropped[c.subject] = true
				}
			}
			// Fold a random commit into an older one on its first-parent line,
			// often across a merge.
			vanished := maps.Clone(dropped)
			if b := commits[rng.Intn(len(commits))]; !isMerge(b) && !dropped[b.subject] && len(b.parents) == 1 {
				var older []commit
				for c := byHash[b.parents[0]]; ; c = byHash[c.parents[0]] {
					if !isMerge(c) && !dropped[c.subject] {
						older = append(older, c)
					}
					if len(c.parents) == 0 {
						break
					}
				}
				if len(older) > 0 {
					a := older[rng.Intn(len(older))]
					changes = append(changes, fold(a.hash, a.hash, b.hash)...)
					vanished[b.subject] = true
				}
			}
			for i := len(commits) / 2; len(changes) == 0; i++ {
				if c := commits[i%len(commits)]; !isMerge(c) {
					changes = append(changes, drop(c.hash))
					dropped[c.subject] = true
					vanished[c.subject] = true
				}
			}

			wantMerges := map[string]bool{}
			for _, c := range commits {
				if !isMerge(c) {
					continue
				}
				for _, merged := range strings.Fields(gitOutput(t, dir, "log", "--no-merges", "--format=%s", c.parents[0]+".."+c.parents[1])) {
					if !vanished[merged] {
						wantMerges[c.subject] = true
					}
				}
			}

			apply(t, dir, changes...)

			var want []string
			for _, c := range commits {
				if !isMerge(c) && !dropped[c.subject] {
					want = append(want, c.subject+".txt")
				}
			}
			sort.Strings(want)
			got := strings.Fields(gitOutput(t, dir, "ls-tree", "--name-only", "HEAD"))
			sort.Strings(got)
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("tip files = %v, want %v", got, want)
			}
			gotMerges := map[string]bool{}
			for _, line := range strings.Split(strings.TrimSpace(gitOutput(t, dir, "log", "--format=%s|%an|%P")), "\n") {
				parts := strings.SplitN(line, "|", 3)
				subject, parents := parts[0], strings.Fields(parts[2])
				if vanished[subject] {
					t.Fatalf("commit %s survived although it was dropped or folded away", subject)
				}
				if parts[1] != "Test User" {
					t.Fatalf("%s lost its author: %q", subject, parts[1])
				}
				if strings.HasPrefix(subject, "merge") {
					gotMerges[subject] = true
					if len(parents) != 2 {
						t.Fatalf("%s has %d parents, want 2", subject, len(parents))
					}
				}
			}
			if !maps.Equal(gotMerges, wantMerges) {
				t.Fatalf("surviving merges = %v, want %v", slices.Sorted(maps.Keys(gotMerges)), slices.Sorted(maps.Keys(wantMerges)))
			}
			if out, err := gitOutputErr(dir, "fsck", "--no-progress", "--connectivity-only"); err != nil {
				t.Fatalf("fsck: %v\n%s", err, out)
			}
		})
	}
}

// randomMergeHistory commits c1..c14 across up to three stacked branches and
// merges each branch back with --no-ff. Some commits land on the branch below
// the current one, so merges are a mix of real ones and merges of branches
// that could have fast-forwarded.
func randomMergeHistory(t *testing.T, rng *rand.Rand) string {
	t.Helper()
	dir := initGitRepo(t)
	commitFile(t, dir, "c0.txt", "0\n", "c0")
	branches := []string{"main"}
	mergeTop := func() {
		from := branches[len(branches)-1]
		branches = branches[:len(branches)-1]
		gitOutput(t, dir, "checkout", "-q", branches[len(branches)-1])
		gitOutput(t, dir, "merge", "-q", "--no-ff", from, "-m", "merge "+from)
		gitOutput(t, dir, "branch", "-q", "-D", from)
	}
	for i := 1; i <= 14; i++ {
		name := fmt.Sprintf("c%d", i)
		switch roll := rng.Intn(10); {
		case roll < 2 && len(branches) < 3:
			branch := fmt.Sprintf("b%d", i)
			gitOutput(t, dir, "checkout", "-q", "-b", branch)
			branches = append(branches, branch)
		case roll < 4 && len(branches) > 1:
			mergeTop()
			continue
		case roll == 4 && len(branches) > 1:
			gitOutput(t, dir, "checkout", "-q", branches[len(branches)-2])
			commitFile(t, dir, name+".txt", fmt.Sprintf("%d\n", i), name)
			gitOutput(t, dir, "checkout", "-q", branches[len(branches)-1])
			continue
		}
		commitFile(t, dir, name+".txt", fmt.Sprintf("%d\n", i), name)
	}
	for len(branches) > 1 {
		mergeTop()
	}
	return dir
}

func TestParseGitVersion(t *testing.T) {
	for out, want := range map[string][2]int{
		"git version 2.56.0\n":                 {2, 56},
		"git version 2.39.3 (Apple Git-146)\n": {2, 39},
		"git version 2.47.1.windows.1\n":       {2, 47},
		"git version 3.0.0.rc1\n":              {3, 0},
	} {
		if got, ok := parseGitVersion(out); !ok || got != want {
			t.Errorf("parseGitVersion(%q) = %v, %v; want %v", out, got, ok, want)
		}
	}
	if _, ok := parseGitVersion("hub version 2.14"); ok {
		t.Error("parsed a version out of unrelated output")
	}
}
