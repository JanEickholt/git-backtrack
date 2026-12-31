// Package gitops reads repositories and rewrites their history: the replay
// engine, atomic ref moves with backups and restore, commit signing, and
// pushes of rewritten branches.
package gitops

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

var ErrNotAGitRepository = errors.New("not a git repository")

type Repository struct {
	repo *git.Repository
	// path is where git commands run: the worktree root, or the git dir of
	// a bare repository.
	path   string
	layout repoLayout
}

type LogFilter struct {
	// Author is a git regular expression matched against "Name <email>".
	Author string
	// Email is a regular expression matched case-insensitively against the
	// author email alone. It narrows Author rather than widening it, which
	// is why it runs here instead of as a second git --author (git ORs
	// those).
	Email string
	// FromDay and ToDay bound the author date's calendar day, YYYY-MM-DD and
	// inclusive, read in each commit's own time zone; empty is unbounded.
	FromDay, ToDay string
	// After and Before bound the author date as instants, inclusive; zero is
	// unbounded. Dates are filtered here because git's --since and --before
	// read the committer date and stop early on out-of-order dates.
	After, Before time.Time
}

// GitArgs returns the git log arguments for the filters git applies.
func (f LogFilter) GitArgs() []string {
	if f.Author == "" {
		return nil
	}
	return []string{"--author=" + f.Author}
}

// filtersHere reports whether a filter runs here rather than in git, so git
// can neither page nor count on its own.
func (f LogFilter) filtersHere() bool {
	return f.Email != "" || f.FromDay != "" || f.ToDay != "" || !f.After.IsZero() || !f.Before.IsZero()
}

// EmailPattern compiles Email, or returns nil when there is none.
func (f LogFilter) EmailPattern() (*regexp.Regexp, error) {
	if f.Email == "" {
		return nil, nil
	}
	pattern, err := regexp.Compile("(?i)" + f.Email)
	if err != nil {
		return nil, fmt.Errorf("invalid email pattern %q: %w", f.Email, err)
	}
	return pattern, nil
}

// keep reports whether commit passes the email and author date filters.
func (f LogFilter) keep(commit CommitInfo, email *regexp.Regexp) bool {
	day := commit.AuthorDate.Format("2006-01-02")
	switch {
	case email != nil && !email.MatchString(commit.AuthorEmail):
		return false
	case f.FromDay != "" && day < f.FromDay, f.ToDay != "" && day > f.ToDay:
		return false
	case !f.After.IsZero() && commit.AuthorDate.Before(f.After), !f.Before.IsZero() && commit.AuthorDate.After(f.Before):
		return false
	}
	return true
}

// Open opens the repository containing path: any directory of a working
// tree (linked worktrees included) or a bare repository.
func Open(path string) (*Repository, error) {
	layout, err := locateRepository(path)
	if err != nil {
		return nil, err
	}
	repo, err := layout.open()
	if err != nil {
		return nil, err
	}
	root := layout.worktree
	if root == "" {
		root = layout.gitDir
	}
	return &Repository{repo: repo, path: root, layout: layout}, nil
}

// Reload drops go-git's caches after git itself changed refs or objects.
func (r *Repository) Reload() error {
	repo, err := r.layout.open()
	if err != nil {
		return fmt.Errorf("failed to reopen repository: %w", err)
	}
	r.repo = repo
	return nil
}

// allBranchesArgs selects every ref except the backup namespaces, whose old
// and rewritten tips would otherwise show up as stray histories.
var allBranchesArgs = []string{"--exclude=" + backupRefRoot + "*", "--exclude=" + rewrittenRefRoot + "*", "--all"}

// ListAllCommitsWithStats lists the commits of every branch in order.
func (r *Repository) ListAllCommitsWithStats(order GraphOrder, includeStats bool) ([]CommitInfo, error) {
	return r.listCommitInfo(includeStats, append(order.GitLogArgs(), allBranchesArgs...)...)
}

// ListCommitsFromRefWithStats lists the commits reachable from refName in
// order, marking those not on the branch's upstream yet.
func (r *Repository) ListCommitsFromRefWithStats(refName string, order GraphOrder, includeStats bool) ([]CommitInfo, error) {
	commits, err := r.listCommitInfo(includeStats, append(order.GitLogArgs(), refName)...)
	if err != nil {
		return nil, err
	}

	branchName := ""
	if strings.HasPrefix(refName, "refs/heads/") {
		branchName = strings.TrimPrefix(refName, "refs/heads/")
	}
	r.markUnpushedCommits(commits, branchName)

	return commits, nil
}

// ListCommitsTopo lists every commit reachable from refName newest first in
// topological order (children before parents), which date-based sorting
// cannot guarantee once dates were rewritten out of order.
func (r *Repository) ListCommitsTopo(refName string, includeStats bool) ([]CommitInfo, error) {
	return r.ListCommitsFromRefWithStats(refName, GraphOrderTopo, includeStats)
}

type CommitList struct {
	Total   int
	repo    *Repository
	refName string
	filter  LogFilter
	matches []CommitInfo
}

func (r *Repository) PrepareCommitList(refName string, filter LogFilter) (*CommitList, error) {
	list := &CommitList{repo: r, refName: refName, filter: filter}
	if filter.filtersHere() {
		email, err := filter.EmailPattern()
		if err != nil {
			return nil, err
		}
		args := append([]string{"--topo-order"}, filter.GitArgs()...)
		commits, err := r.listCommitInfo(false, append(args, refName)...)
		if err != nil {
			return nil, err
		}
		list.matches = commits[:0]
		for _, commit := range commits {
			if filter.keep(commit, email) {
				list.matches = append(list.matches, commit)
			}
		}
		list.Total = len(list.matches)
		return list, nil
	}

	args := []string{"rev-list", "--count"}
	args = append(args, filter.GitArgs()...)
	args = append(args, refName)
	output, err := r.gitOutput(args...)
	if err != nil {
		return nil, err
	}
	list.Total, err = strconv.Atoi(strings.TrimSpace(output))
	if err != nil {
		return nil, fmt.Errorf("parse commit count: %w", err)
	}
	return list, nil
}

func (list *CommitList) Window(includeStats bool, limit, offset int) ([]CommitInfo, error) {
	var commits []CommitInfo
	if list.filter.filtersHere() {
		commits = list.matches[min(max(offset, 0), len(list.matches)):]
		if limit > 0 && len(commits) > limit {
			commits = commits[:limit]
		}
		if includeStats {
			hashes := make([]plumbing.Hash, len(commits))
			for i := range commits {
				hashes[i] = commits[i].Hash
			}
			stats, err := list.repo.LoadCommitStats(hashes)
			if err != nil {
				return nil, err
			}
			attachStats(commits, stats)
		}
	} else {
		args := append([]string{"--topo-order"}, list.filter.GitArgs()...)
		if offset > 0 {
			args = append(args, "--skip="+strconv.Itoa(offset))
		}
		if limit > 0 {
			args = append(args, "--max-count="+strconv.Itoa(limit))
		}
		var err error
		commits, err = list.repo.listCommitInfo(includeStats, append(args, list.refName)...)
		if err != nil {
			return nil, err
		}
	}

	if branchName, ok := strings.CutPrefix(list.refName, "refs/heads/"); ok {
		list.repo.markUnpushedCommits(commits, branchName)
	}
	return commits, nil
}

// CheckAuthorPattern reports whether git can compile pattern as an --author
// filter, with the repository's own regex settings.
func (r *Repository) CheckAuthorPattern(pattern string) error {
	_, err := r.gitOutput("rev-list", "--max-count=0", "--all", "--author="+pattern)
	return err
}

func (r *Repository) ListAllCommitsWithGraphOrderAndStats(order GraphOrder, includeStats bool) ([]CommitInfo, *Graph, error) {
	return r.listCommitsWithGraphAndStats(order, includeStats, "", allBranchesArgs...)
}

func (r *Repository) ListCommitsFromRefWithGraphOrderAndStats(refName string, order GraphOrder, includeStats bool) ([]CommitInfo, *Graph, error) {
	branchName := ""
	if strings.HasPrefix(refName, "refs/heads/") {
		branchName = strings.TrimPrefix(refName, "refs/heads/")
	}
	return r.listCommitsWithGraphAndStats(order, includeStats, branchName, refName)
}

func (r *Repository) listCommitsWithGraphAndStats(order GraphOrder, includeStats bool, branchName string, refArgs ...string) ([]CommitInfo, *Graph, error) {
	args := []string{"log", "--no-color", "--graph"}
	args = append(args, order.GitLogArgs()...)
	args = append(args, "--format="+graphCommitMarker+"%H")
	args = append(args, refArgs...)
	output, err := r.gitOutput(args...)
	if err != nil {
		return nil, nil, err
	}

	graph := ParseGraphRows(output)
	infoArgs := append([]string{}, order.GitLogArgs()...)
	infoArgs = append(infoArgs, refArgs...)
	commitInfos, err := r.listCommitInfo(includeStats, infoArgs...)
	if err != nil {
		return nil, nil, err
	}
	infoByHash := make(map[plumbing.Hash]CommitInfo, len(commitInfos))
	for _, commit := range commitInfos {
		infoByHash[commit.Hash] = commit
	}

	commits := make([]CommitInfo, 0, len(graph.CommitRows))
	seen := make(map[plumbing.Hash]bool)
	for _, rowIndex := range graph.CommitRows {
		row := graph.Rows[rowIndex]
		if seen[row.CommitHash] {
			continue
		}
		seen[row.CommitHash] = true

		commit, ok := infoByHash[row.CommitHash]
		if !ok {
			continue
		}
		commits = append(commits, commit)
	}
	graph.AttachCommitIndexes(commits)

	if branchName != "" {
		r.markUnpushedCommits(commits, branchName)
	}

	return commits, graph, nil
}

// commitFormat prints the CommitInfo fields separated by NUL bytes, and git
// log -z ends every commit with one too. No field can contain a NUL, so every
// message parses, control bytes included.
const (
	commitFormat = "--format=%H%x00%an%x00%ae%x00%aI%x00%P%x00%B"
	commitFields = 6
)

// listCommitInfo runs git log with args and returns the commits in the order
// git prints them, with line stats when includeStats is set.
func (r *Repository) listCommitInfo(includeStats bool, args ...string) ([]CommitInfo, error) {
	output, err := r.gitOutput(append([]string{"log", "--no-color", "-z", commitFormat}, args...)...)
	if err != nil {
		return nil, err
	}
	commits := parseCommitInfoLog(output)
	if !includeStats {
		return commits, nil
	}
	stats, err := r.loadStats(nil, args...)
	if err != nil {
		return nil, err
	}
	attachStats(commits, stats)
	return commits, nil
}

func attachStats(commits []CommitInfo, stats map[plumbing.Hash]CommitStats) {
	for i := range commits {
		stat := stats[commits[i].Hash]
		commits[i].Additions = stat.Additions
		commits[i].Deletions = stat.Deletions
		commits[i].StatsLoaded = true
	}
}

func parseCommitInfoLog(output string) []CommitInfo {
	fields := strings.Split(output, "\x00")
	commits := make([]CommitInfo, 0, len(fields)/commitFields)
	for i := 0; i+commitFields <= len(fields); i += commitFields {
		record := fields[i : i+commitFields]
		hash := plumbing.NewHash(strings.TrimSpace(record[0]))
		if hash.IsZero() {
			continue
		}
		date, err := time.Parse(time.RFC3339, record[3])
		if err != nil {
			date = time.Time{}
		}
		commits = append(commits, CommitInfo{
			Hash:        hash,
			ShortHash:   hash.String()[:7],
			AuthorName:  record[1],
			AuthorEmail: record[2],
			AuthorDate:  date,
			Message:     strings.TrimRight(record[5], "\n"),
			Parents:     parseParentHashes(record[4]),
		})
	}
	return commits
}

func parseParentHashes(value string) []plumbing.Hash {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Fields(value)
	parents := make([]plumbing.Hash, 0, len(parts))
	for _, part := range parts {
		parents = append(parents, plumbing.NewHash(part))
	}
	return parents
}

func parseNumstatTotals(value string) (int, int) {
	additions := 0
	deletions := 0
	for _, line := range strings.Split(value, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if add, err := strconv.Atoi(fields[0]); err == nil {
			additions += add
		}
		if del, err := strconv.Atoi(fields[1]); err == nil {
			deletions += del
		}
	}
	return additions, deletions
}

func (r *Repository) LoadCommitStats(hashes []plumbing.Hash) (map[plumbing.Hash]CommitStats, error) {
	if len(hashes) == 0 {
		return map[plumbing.Hash]CommitStats{}, nil
	}
	// Over stdin, since a whole history overflows the argument list.
	var revs strings.Builder
	for _, hash := range hashes {
		revs.WriteString(hash.String() + "\n")
	}
	return r.loadStats(strings.NewReader(revs.String()), "--no-walk", "--stdin")
}

// commitRecordMarker starts every commit in loadStats output. The format
// holds only the hash and numstat quotes paths with control bytes, so the
// marker cannot appear elsewhere.
const commitRecordMarker = "\x1e"

// loadStats returns the line stats of the commits git log selects with args
// (and stdin, if any); merges count against their first parent.
func (r *Repository) loadStats(stdin io.Reader, args ...string) (map[plumbing.Hash]CommitStats, error) {
	output, err := execGit(r.path, stdin, nil, append([]string{"log", "--no-color", "--numstat", "--root", "--diff-merges=first-parent", "--format=" + commitRecordMarker + "%H%x1f%x1f"}, args...)...)
	if err != nil {
		return nil, err
	}
	return parseCommitStatsLog(output), nil
}

func parseCommitStatsLog(output string) map[plumbing.Hash]CommitStats {
	records := strings.Split(output, commitRecordMarker)
	stats := make(map[plumbing.Hash]CommitStats, len(records))
	for _, record := range records {
		record = strings.TrimLeft(record, "\n")
		if strings.TrimSpace(record) == "" {
			continue
		}
		fields := strings.SplitN(record, "\x1f", 3)
		if len(fields) != 3 {
			continue
		}
		hash := plumbing.NewHash(fields[0])
		if hash.IsZero() {
			continue
		}
		additions, deletions := parseNumstatTotals(fields[2])
		stats[hash] = CommitStats{Additions: additions, Deletions: deletions}
	}
	return stats
}

func (r *Repository) gitOutput(args ...string) (string, error) {
	return execGit(r.path, nil, nil, args...)
}

// SwitchBranch checks out a local branch with git itself, so filters,
// sparse checkouts and local changes behave exactly like `git switch`.
func (r *Repository) SwitchBranch(branchName string) error {
	if _, err := r.gitOutput("switch", "--no-guess", "--quiet", branchName); err != nil {
		return fmt.Errorf("failed to checkout branch %s: %w", branchName, err)
	}
	return r.Reload()
}

func (r *Repository) GetHead() (*plumbing.Reference, error) {
	return r.repo.Head()
}

// ResolveRevision resolves what git accepts as a revision (a branch, tag,
// remote branch, hash, or an expression like HEAD~2) to a commit, peeling
// annotated tags. Unlike git, a local branch wins over a tag of the same
// name, since branches are what gets rewritten. refName is the full name of
// the ref the revision names ("HEAD" while detached), or "" when it names
// none.
func (r *Repository) ResolveRevision(revision string) (refName string, commit plumbing.Hash, err error) {
	if revision == "" {
		revision = "HEAD"
	}
	if strings.HasPrefix(revision, "-") {
		return "", plumbing.ZeroHash, fmt.Errorf("%q is not a revision", revision)
	}
	if r.preferLocalBranch(revision) {
		revision = "refs/heads/" + revision
	}
	// Peeled in a second step: a suffix would change what :/<text> searches.
	object, err := r.gitOutput("rev-parse", "--verify", "--quiet", revision)
	if err == nil {
		object, err = r.gitOutput("rev-parse", "--verify", "--quiet", strings.TrimSpace(object)+"^{commit}")
	}
	if err != nil {
		return "", plumbing.ZeroHash, fmt.Errorf("%q does not name a commit", revision)
	}
	name, _ := r.gitOutput("rev-parse", "--symbolic-full-name", revision)
	return strings.TrimSpace(name), plumbing.NewHash(strings.TrimSpace(object)), nil
}

func (r *Repository) preferLocalBranch(revision string) bool {
	if strings.HasPrefix(revision, "refs/") || revision == "HEAD" {
		return false
	}
	i := strings.IndexAny(revision, "^~")
	if i < 0 {
		_, err := r.gitOutput("show-ref", "--verify", "--quiet", "refs/heads/"+revision)
		return err == nil
	}
	base := revision[:i]
	if base == "" || base == "HEAD" || plumbing.IsHash(base) {
		return false
	}
	tag := "refs/tags/" + base
	if _, err := r.gitOutput("show-ref", "--verify", "--quiet", "refs/heads/"+base, tag); err != nil {
		return false
	}
	name, err := r.gitOutput("-c", "core.warnAmbiguousRefs=false", "rev-parse", "--verify", "--quiet", "--symbolic-full-name", base)
	return err == nil && strings.TrimSpace(name) == tag
}

func (r *Repository) ListBranches() ([]string, error) {
	branches, err := r.repo.Branches()
	if err != nil {
		return nil, fmt.Errorf("failed to list branches: %w", err)
	}

	var names []string
	if err := branches.ForEach(func(ref *plumbing.Reference) error {
		names = append(names, ref.Name().Short())
		return nil
	}); err != nil {
		return nil, err
	}

	return names, nil
}

// markUnpushedCommits flags the commits of branchName its upstream does not
// have yet. Without an upstream nothing is flagged.
func (r *Repository) markUnpushedCommits(commits []CommitInfo, branchName string) {
	if branchName == "" {
		return
	}
	upstream, err := r.gitOutput("rev-parse", "--abbrev-ref", branchName+"@{upstream}")
	upstream = strings.TrimSpace(upstream)
	if err != nil || upstream == "" {
		return
	}
	output, err := r.gitOutput("rev-list", "--no-color", "refs/heads/"+branchName, "--not", upstream)
	if err != nil {
		return
	}
	unpushed := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		unpushed[line] = true
	}
	for i := range commits {
		if unpushed[commits[i].Hash.String()] {
			commits[i].IsUnpushed = true
		}
	}
}
