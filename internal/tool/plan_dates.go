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

func buildPlanSummary(changes []gitops.ForgeChange, commits []gitops.CommitInfo) (PlanSummary, []Warning) {
	summary := PlanSummary{CommitsAffected: len(changes)}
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
	var checked []string
	var minBefore, maxBefore, minAfter, maxAfter time.Time
	for _, change := range changes {
		key := strings.ToLower(change.OriginalHash.String())
		switch {
		case change.Operation == gitops.ForgeDrop:
			removed[key] = true
			continue
		case change.Operation == gitops.ForgeCombine:
			if change.OriginalHash != change.CombineAnchor {
				continue
			}
			leader := key
			for _, member := range change.CombineGroup {
				memberKey := member.String()
				removed[memberKey] = true
				if position[memberKey] > position[leader] {
					leader = memberKey
				}
			}
			delete(removed, leader)
			if effective[key].Format(time.RFC3339) == effective[leader].Format(time.RFC3339) {
				continue
			}
			effective[leader] = effective[key]
			key = leader
		case change.NewDate == nil:
			continue
		}
		before, after := commits[position[key]].AuthorDate, effective[key]
		summary.DatesChanged++
		minBefore, maxBefore = spanExtend(minBefore, maxBefore, before)
		minAfter, maxAfter = spanExtend(minAfter, maxAfter, after)
		if change.Operation != gitops.ForgeCombine || !before.Equal(after) {
			checked = append(checked, key)
		}
	}
	summary.Before = formatDateSpan(minBefore, maxBefore, summary.DatesChanged)
	summary.After = formatDateSpan(minAfter, maxAfter, summary.DatesChanged)
	if len(checked) == 0 {
		return summary, nil
	}
	return summary, validateDateOrdering(checked, effective, parents, removed)
}

func validateDateOrdering(changed []string, effective map[string]time.Time, parents map[string][]string, removed map[string]bool) []Warning {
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
	for hash, originalParents := range parents {
		if removed[hash] {
			continue
		}
		for _, parent := range originalParents {
			if resolved := survivor(parent); resolved != "" {
				effectiveParents[hash] = append(effectiveParents[hash], resolved)
				effectiveChildren[resolved] = append(effectiveChildren[resolved], hash)
			}
		}
	}

	var warnings []Warning
	sort.Strings(changed)
	for _, hash := range changed {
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
