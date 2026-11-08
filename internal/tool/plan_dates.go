package tool

import (
	"strings"
	"time"

	"github.com/Jan/git-backtrack/internal/gitops"
)

// effectiveAuthorDates resolves the post-plan author date for every commit:
// a plan's explicit NewDate wins; commits the plan does not date-edit keep
// their existing date. Date-ordering validation compares child vs parent
// POST-PLAN dates so a single batch plan that rewrites both sides of an edge
// does not produce false positives. Drop/fold do not carry dates; the anchor
// semantics leave this approximation exact for linear date rewrites, which is
// the dominant case.
func effectiveAuthorDates(changes []gitops.ForgeChange, commits []gitops.CommitInfo) map[string]time.Time {
	dates := make(map[string]time.Time, len(commits))
	for _, commit := range commits {
		dates[strings.ToLower(commit.Hash.String())] = commit.AuthorDate
	}
	for _, change := range changes {
		if change.NewDate == nil {
			continue
		}
		dates[strings.ToLower(change.OriginalHash.String())] = *change.NewDate
	}
	return dates
}

// validateDateOrdering inspects edited commits whose author_date was changed
// and emits informational warnings when the resolved post-plan date is earlier
// than a parent commit's post-plan date, or later than a child commit's
// post-plan date. The commits slice is ordered newest-first per
// ListCommitsFromRefWithGraph.
func validateDateOrdering(changes []gitops.ForgeChange, commits []gitops.CommitInfo) []Warning {
	edits := make(map[string]time.Time)
	for _, change := range changes {
		if change.NewDate == nil {
			continue
		}
		edits[strings.ToLower(change.OriginalHash.String())] = *change.NewDate
	}
	if len(edits) == 0 {
		return nil
	}

	effective := effectiveAuthorDates(changes, commits)

	// Commits the plan drops or folds disappear from post-rewrite topology;
	// comparisons must run against the nearest surviving neighbor, not the
	// removed commit's old date. Fold members resolve to their anchor.
	removed := make(map[string]bool)
	foldAnchorOf := make(map[string]string)
	for _, change := range changes {
		key := strings.ToLower(change.OriginalHash.String())
		switch change.Operation {
		case gitops.ForgeDrop:
			removed[key] = true
		case gitops.ForgeCombine:
			anchor := strings.ToLower(change.CombineAnchor.String())
			for _, member := range change.CombineGroup {
				memberKey := strings.ToLower(member.String())
				if memberKey != anchor {
					foldAnchorOf[memberKey] = anchor
				}
			}
		}
	}

	commitParents := make(map[string][]string)
	for _, commit := range commits {
		hash := strings.ToLower(commit.Hash.String())
		for _, parentHash := range commit.Parents {
			commitParents[hash] = append(commitParents[hash], strings.ToLower(parentHash.String()))
		}
	}

	// effectiveTopology maps every commit to its POST-rewrite parents: chains
	// walk through dropped commits, fold members resolve to their anchor.
	effectiveParent := func(parentKey string) string {
		for hops := 0; hops <= len(commits); hops++ {
			if anchor, ok := foldAnchorOf[parentKey]; ok {
				parentKey = anchor
				continue
			}
			if !removed[parentKey] {
				return parentKey
			}
			parents := commitParents[parentKey]
			if len(parents) == 0 {
				return parentKey // dropped root: nothing survives to compare against
			}
			parentKey = parents[len(parents)-1]
		}
		return parentKey
	}

	effectiveParents := make(map[string][]string)
	effectiveChildren := make(map[string][]string)
	for _, commit := range commits {
		hash := strings.ToLower(commit.Hash.String())
		for _, parentKey := range commitParents[hash] {
			resolved := effectiveParent(parentKey)
			if resolved == hash {
				continue // dropped-root edge collapsing onto itself
			}
			effectiveParents[hash] = append(effectiveParents[hash], resolved)
			effectiveChildren[resolved] = append(effectiveChildren[resolved], hash)
		}
	}

	seen := make(map[string]bool)
	var warnings []Warning
	addWarning := func(code string, message string, hash string) {
		key := code + ":" + hash
		if seen[key] {
			return
		}
		seen[key] = true
		warnings = append(warnings, Warning{Code: code, Message: message, Hash: hash})
	}

	for hash := range edits {
		newDate := effective[hash]
		for _, parentKey := range dedupe(effectiveParents[hash]) {
			if newDate.Before(effective[parentKey]) {
				addWarning("date_before_parent", "edited author_date is earlier than parent commit's post-plan author_date", hash)
			}
		}
		for _, childKey := range dedupe(effectiveChildren[hash]) {
			if newDate.After(effective[childKey]) {
				addWarning("date_after_child", "edited author_date is later than child commit's post-plan author_date", hash)
			}
		}
	}
	return warnings
}

func dedupe(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

type PlanSummary struct {
	// CommitsAffected counts the commits the plan's operations name;
	// CommitsRewritten also counts descendants that get new hashes.
	CommitsAffected  int      `json:"commits_affected"`
	CommitsRewritten int      `json:"commits_rewritten"`
	DatesChanged     int      `json:"dates_changed"`
	Before           DateSpan `json:"before"`
	After            DateSpan `json:"after"`
}

type DateSpan struct {
	Min string `json:"min,omitempty"`
	Max string `json:"max,omitempty"`
}

// buildPlanSummary summarizes what a validated plan will change: how many
// commits are affected, how many get new dates, and the before→after date span
// across exactly those date-changed commits. Spans stay empty when no dates
// change.
func buildPlanSummary(changes []gitops.ForgeChange, commits []gitops.CommitInfo) PlanSummary {
	oldDates := make(map[string]time.Time, len(commits))
	for _, commit := range commits {
		oldDates[strings.ToLower(commit.Hash.String())] = commit.AuthorDate
	}

	summary := PlanSummary{CommitsAffected: len(changes)}
	var minBefore, maxBefore, minAfter, maxAfter time.Time
	for _, change := range changes {
		if change.NewDate == nil {
			continue
		}
		key := strings.ToLower(change.OriginalHash.String())
		before, ok := oldDates[key]
		if !ok {
			continue
		}
		summary.DatesChanged++
		minBefore, maxBefore = spanExtend(minBefore, maxBefore, before)
		minAfter, maxAfter = spanExtend(minAfter, maxAfter, *change.NewDate)
	}
	summary.Before = formatDateSpan(minBefore, maxBefore, summary.DatesChanged)
	summary.After = formatDateSpan(minAfter, maxAfter, summary.DatesChanged)
	return summary
}

func spanExtend(minValue, maxValue time.Time, candidate time.Time) (time.Time, time.Time) {
	if minValue.IsZero() || candidate.Before(minValue) {
		minValue = candidate
	}
	if maxValue.IsZero() || candidate.After(maxValue) {
		maxValue = candidate
	}
	return minValue, maxValue
}

func formatDateSpan(minValue, maxValue time.Time, count int) DateSpan {
	if count == 0 || minValue.IsZero() || maxValue.IsZero() {
		return DateSpan{}
	}
	return DateSpan{
		Min: minValue.Format(time.RFC3339),
		Max: maxValue.Format(time.RFC3339),
	}
}
