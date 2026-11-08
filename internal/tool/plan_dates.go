package tool

import (
	"sort"
	"strings"
	"time"

	"github.com/Jan/git-backtrack/internal/gitops"
)

// effectiveAuthorDates resolves the post-plan author date for every commit:
// a plan's explicit NewDate wins; commits the plan does not date-edit keep
// their existing date. Comparing post-plan dates on both sides of an edge
// keeps a batch plan that shifts a whole range free of false positives.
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

// validateDateOrdering compares post-plan author dates along post-plan
// parent edges and warns when a commit whose date the plan changes ends up
// earlier than a parent or later than a child. It mirrors the engine's
// topology: a dropped commit (merge or not) and a non-oldest fold member give
// their place to their first parent, and a fold lands at its oldest member
// carrying the anchor's date. The commits slice is newest-first.
func validateDateOrdering(changes []gitops.ForgeChange, commits []gitops.CommitInfo) []Warning {
	effective := effectiveAuthorDates(changes, commits)
	position := make(map[string]int, len(commits))
	parents := make(map[string][]string, len(commits))
	for i, commit := range commits {
		hash := strings.ToLower(commit.Hash.String())
		position[hash] = i
		for _, parent := range commit.Parents {
			parents[hash] = append(parents[hash], strings.ToLower(parent.String()))
		}
	}

	removed := make(map[string]bool)
	checked := make(map[string]bool)
	for _, change := range changes {
		key := strings.ToLower(change.OriginalHash.String())
		switch {
		case change.Operation == gitops.ForgeDrop:
			removed[key] = true
		case change.Operation == gitops.ForgeCombine:
			leader := key
			for _, member := range change.CombineGroup {
				if memberKey := strings.ToLower(member.String()); position[memberKey] > position[leader] {
					leader = memberKey
				}
			}
			if key != leader {
				removed[key] = true
				continue
			}
			anchor := strings.ToLower(change.CombineAnchor.String())
			if anchorDate, ok := effective[anchor]; ok && !anchorDate.Equal(effective[leader]) {
				effective[leader] = anchorDate
				checked[leader] = true
			}
		case change.NewDate != nil:
			checked[key] = true
		}
	}
	if len(checked) == 0 {
		return nil
	}

	survivor := func(hash string) string {
		for removed[hash] {
			if len(parents[hash]) == 0 {
				return ""
			}
			hash = parents[hash][0]
		}
		return hash
	}
	effectiveParents := make(map[string][]string)
	effectiveChildren := make(map[string][]string)
	for _, commit := range commits {
		hash := strings.ToLower(commit.Hash.String())
		if removed[hash] {
			continue
		}
		for _, parent := range parents[hash] {
			if resolved := survivor(parent); resolved != "" {
				effectiveParents[hash] = append(effectiveParents[hash], resolved)
				effectiveChildren[resolved] = append(effectiveChildren[resolved], hash)
			}
		}
	}

	var warnings []Warning
	hashes := make([]string, 0, len(checked))
	for hash := range checked {
		hashes = append(hashes, hash)
	}
	sort.Strings(hashes)
	for _, hash := range hashes {
		date := effective[hash]
		for _, parent := range dedupe(effectiveParents[hash]) {
			if date.Before(effective[parent]) {
				warnings = append(warnings, Warning{Code: "date_before_parent", Message: "post-plan author_date is earlier than the parent commit's post-plan author_date", Hash: hash})
				break
			}
		}
		for _, child := range dedupe(effectiveChildren[hash]) {
			if date.After(effective[child]) {
				warnings = append(warnings, Warning{Code: "date_after_child", Message: "post-plan author_date is later than a child commit's post-plan author_date", Hash: hash})
				break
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
