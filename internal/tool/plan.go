package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

const planVersion = 1

type Plan struct {
	Version      int             `json:"version"`
	Ref          string          `json:"ref"`
	ExpectedHead string          `json:"expected_head"`
	Operations   []PlanOperation `json:"operations"`
}

type PlanOperation struct {
	Op            string   `json:"op"`
	Hash          string   `json:"hash,omitempty"`
	Hashes        []string `json:"hashes,omitempty"`
	Anchor        string   `json:"anchor,omitempty"`
	AuthorName    *string  `json:"author_name,omitempty"`
	AuthorEmail   *string  `json:"author_email,omitempty"`
	AuthorDate    *string  `json:"author_date,omitempty"`
	Message       *string  `json:"message,omitempty"`
	Adjustment    *string  `json:"adjustment,omitempty"`
	CommitterDate *string  `json:"committer_date,omitempty"`
	Days          *int     `json:"days,omitempty"`
	PerDayHours   *float64 `json:"per_day_hours,omitempty"`
	TotalHours    *float64 `json:"total_hours,omitempty"`
	StartDate     *string  `json:"start_date,omitempty"`
}

type validationResult struct {
	plan     Plan
	ref      string
	head     string
	commits  []gitops.CommitInfo
	resolved []PlanOperation
	changes  []gitops.ForgeChange
	rewrite  *gitops.RewritePlan
	summary  *PlanSummary
	warnings []Warning
	errors   []Error
}

func planErrorObject(err *gitops.PlanError) Error {
	out := Error{Code: err.Code, Message: err.Message}
	if !err.Hash.IsZero() {
		out.Hash = strings.ToLower(err.Hash.String())
	}
	return out
}

func validatePlanFromPath(repoPath string, planPath string) (validationResult, int) {
	var result validationResult
	if planPath == "" {
		result.errors = append(result.errors, errorObject("missing_plan", "--plan is required"))
		return result, 2
	}
	plan, err := readPlan(planPath)
	if err != nil {
		result.errors = append(result.errors, errorObject("read_plan_failed", err.Error()))
		return result, 2
	}
	repo, err := gitops.Open(repoPath)
	if err != nil {
		result.errors = append(result.errors, errorObject("open_repository_failed", err.Error()))
		return result, 1
	}
	result = validatePlan(repo, plan)
	if len(result.errors) > 0 {
		return result, 1
	}
	return result, 0
}

func validatePlan(repo *gitops.Repository, plan Plan) validationResult {
	result := validationResult{plan: plan}
	if plan.Version != planVersion {
		result.errors = append(result.errors, errorObject("unsupported_plan_version", fmt.Sprintf("plan version must be %d", planVersion)))
	}
	if strings.TrimSpace(plan.Ref) == "" {
		result.errors = append(result.errors, errorObject("missing_ref", "plan ref is required"))
	}
	if strings.TrimSpace(plan.ExpectedHead) == "" {
		result.errors = append(result.errors, errorObject("missing_expected_head", "plan expected_head is required"))
	}
	if plan.Operations == nil {
		result.errors = append(result.errors, errorObject("missing_operations", "plan operations is required (an empty array is a no-op plan)"))
	}
	if len(result.errors) > 0 {
		return result
	}

	ref, head, _, err := resolveRef(repo, plan.Ref)
	result.ref = ref
	result.head = head
	if err != nil {
		result.errors = append(result.errors, errorObject("resolve_ref_failed", err.Error()))
		return result
	}
	if !isFullHash(plan.ExpectedHead) || strings.ToLower(plan.ExpectedHead) != head {
		result.errors = append(result.errors, Error{Code: "expected_head_mismatch", Message: "ref moved since plan was created", Hash: plan.ExpectedHead})
	}

	commits, err := repo.ListCommitsTopo(ref, false)
	if err != nil {
		result.errors = append(result.errors, errorObject("list_commits_failed", err.Error()))
		return result
	}
	result.commits = commits
	resolver := newHashResolver(commits)
	loadStats := func(hashes []string) error { return loadSelectedStats(repo, commits, hashes) }

	changes, resolved, warnings, errors := resolveOperations(plan.Operations, resolver, commits, loadStats)
	result.changes = changes
	result.resolved = resolved
	result.warnings = warnings
	result.errors = append(result.errors, errors...)
	if len(result.errors) > 0 {
		return result
	}

	// The engine replays the whole plan without writing commits or moving
	// refs, so structural problems and replay conflicts surface here rather
	// than halfway through apply.
	rewrite, err := gitops.NewHistoryRewriter(repo).PlanBranch(plumbing.ReferenceName(ref), changes)
	if err != nil {
		result.errors = append(result.errors, planErrors(err)...)
		return result
	}
	result.rewrite = rewrite
	result.warnings = append(result.warnings, validateDateOrdering(changes, commits)...)
	result.warnings = append(result.warnings, rewriteWarnings(rewrite)...)
	summary := buildPlanSummary(changes, commits)
	summary.CommitsRewritten = rewrite.Rewritten()
	result.summary = &summary
	return result
}

// planErrors converts an engine refusal into tool errors, one per problem.
func planErrors(err error) []Error {
	var planErrs gitops.PlanErrors
	if errors.As(err, &planErrs) {
		out := make([]Error, 0, len(planErrs))
		for _, planErr := range planErrs {
			out = append(out, planErrorObject(planErr))
		}
		return out
	}
	var conflict *gitops.ConflictError
	if errors.As(err, &conflict) {
		return []Error{{Code: "replay_conflict", Message: err.Error(), Hash: strings.ToLower(conflict.Commit.String())}}
	}
	return []Error{errorObject("plan_failed", err.Error())}
}

// rewriteWarnings reports side effects of a valid plan that are easy to miss.
func rewriteWarnings(plan *gitops.RewritePlan) []Warning {
	var warnings []Warning
	for _, hash := range sortedHashes(mapKeys(plan.DroppedMerges)) {
		warnings = append(warnings, Warning{Code: "merge_dropped", Message: fmt.Sprintf("dropping this merge also removes the %d commit(s) it merged in from %s", plan.DroppedMerges[hash], plan.Branch.Short()), Hash: strings.ToLower(hash.String())})
	}
	for _, hash := range sortedHashes(plan.EmptiedMerges) {
		warnings = append(warnings, Warning{Code: "merge_emptied", Message: "every commit this merge brought in is dropped or folded away, so there is nothing left to merge and the merge commit is removed", Hash: strings.ToLower(hash.String())})
	}
	tags := make([]string, 0, len(plan.TagsOnRewritten))
	for tag := range plan.TagsOnRewritten {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	for _, tag := range tags {
		warnings = append(warnings, Warning{Code: "tag_not_moved", Message: tag + " points at a rewritten commit and keeps pointing at the old history", Hash: strings.ToLower(plan.TagsOnRewritten[tag].String())})
	}
	for _, hash := range sortedHashes(plan.SignaturesRemoved) {
		warnings = append(warnings, Warning{Code: "signature_removed", Message: "this commit is signed, but signing is off (commit.gpgsign) and its author has no per-email key, so its rewrite will be unsigned", Hash: strings.ToLower(hash.String())})
	}
	warnings = append(warnings, skippedRefWarnings(plan.SkippedRefs)...)
	return warnings
}

func skippedRefWarnings(skipped []gitops.SkippedRef) []Warning {
	warnings := make([]Warning, 0, len(skipped))
	for _, ref := range skipped {
		warnings = append(warnings, Warning{Code: "branch_not_moved", Message: ref.Ref + " was left on the old history: " + ref.Reason})
	}
	return warnings
}

func mapKeys(values map[plumbing.Hash]int) []plumbing.Hash {
	keys := make([]plumbing.Hash, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func sortedHashes(hashes []plumbing.Hash) []plumbing.Hash {
	sorted := append([]plumbing.Hash(nil), hashes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].String() < sorted[j].String() })
	return sorted
}

// loadSelectedStats fills in additions/deletions for the given commits only;
// smart_adjust and distribute weigh commits by size, nothing else needs it.
func loadSelectedStats(repo *gitops.Repository, commits []gitops.CommitInfo, hashes []string) error {
	wanted := make(map[string]bool, len(hashes))
	for _, hash := range hashes {
		wanted[strings.ToLower(hash)] = true
	}
	var load []plumbing.Hash
	for _, commit := range commits {
		if wanted[commit.Hash.String()] && !commit.StatsLoaded {
			load = append(load, commit.Hash)
		}
	}
	if len(load) == 0 {
		return nil
	}
	stats, err := repo.LoadCommitStats(load)
	if err != nil {
		return err
	}
	for i := range commits {
		if stat, ok := stats[commits[i].Hash]; ok {
			commits[i].Additions = stat.Additions
			commits[i].Deletions = stat.Deletions
			commits[i].StatsLoaded = true
		}
	}
	return nil
}

func readPlan(path string) (Plan, error) {
	var plan Plan
	data, err := os.ReadFile(path)
	if err != nil {
		return plan, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return plan, err
	}
	if decoder.Decode(&struct{}{}) == nil {
		return plan, errors.New("plan contains multiple JSON values")
	}
	return plan, nil
}
