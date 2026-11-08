package tool

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

// A commit may be changed by one operation only. Every later claim on it is
// reported with that commit's hash, whichever operation makes it.
func TestResolveOperationsReportsEveryCommitChangedTwice(t *testing.T) {
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	var commits []gitops.CommitInfo
	for i, hash := range []string{c, b, a} {
		commits = append(commits, gitops.CommitInfo{Hash: plumbing.NewHash(hash), AuthorDate: time.Date(2024, 1, 3-i, 12, 0, 0, 0, time.UTC), StatsLoaded: true})
	}
	operations := []PlanOperation{
		{Op: "edit", Hash: a, Message: stringPtr("x")},
		{Op: "drop", Hash: a[:7]},
		{Op: "fold", Hashes: []string{b, a}},
		{Op: "distribute", Hashes: []string{c, b}, Days: intPtr(1), TotalHours: floatPtr(2)},
		{Op: "distribute", Hashes: []string{c, c}, Days: intPtr(1), TotalHours: floatPtr(2)},
	}
	_, resolved, _, errs := resolveOperations(operations, newHashResolver(commits), commits, func([]string) error { return nil })

	var got []string
	for _, err := range errs {
		got = append(got, fmt.Sprintf("%s %.1s %s", err.Code, err.Hash, err.Message))
	}
	want := []string{
		"duplicate_operation a commit already has edit operation",
		"duplicate_operation a commit already has edit operation",
		"duplicate_operation b commit already has fold operation",
		"duplicate_operation  distribute hashes must be unique within the operation",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("errors:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(resolved) != 1 || resolved[0].Op != "edit" {
		t.Fatalf("resolved = %+v, want only the edit", resolved)
	}
}
