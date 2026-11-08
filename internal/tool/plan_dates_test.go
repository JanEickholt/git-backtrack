package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Jan/git-backtrack/internal/gitops"
	"github.com/go-git/go-git/v5/plumbing"
)

// runValidateResponse validates a plan file and decodes the response.
func runValidateResponse(t *testing.T, dir string, planPath string) ValidateResponse {
	t.Helper()
	var stdout bytes.Buffer
	status := Run([]string{"validate", "--path", dir, "--plan", planPath, "--json"}, &stdout, &bytes.Buffer{})
	if status != 0 {
		t.Fatalf("status = %d, output = %s", status, stdout.String())
	}
	var response ValidateResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return response
}

func buildDatedRepo(t *testing.T) (dir string, hashes []string, head string) {
	t.Helper()
	dir = initGitRepo(t)
	dates := []string{
		"2024-01-01T09:00:00Z",
		"2024-01-02T09:00:00Z",
		"2024-01-03T09:00:00Z",
	}
	// One file per commit, so dropping any commit replays cleanly.
	for i, date := range dates {
		commitFileDated(t, dir, fmt.Sprintf("file%d.txt", i), strings.Repeat("x", i+1)+"\n", "commit "+date, date)
		hashes = append(hashes, strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")))
	}
	head = hashes[len(hashes)-1]
	return dir, hashes, head
}

// A batch plan that rewrites every commit while preserving relative order is
// the tool's core use case; it must not produce date-ordering warnings.
func TestValidateBatchDateRewriteHasNoDateWarnings(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "edit", Hash: hashes[0][:7], AuthorDate: stringPtr("2024-02-03T09:00:00Z")},
			{Op: "edit", Hash: hashes[1][:7], AuthorDate: stringPtr("2024-02-04T09:00:00Z")},
			{Op: "edit", Hash: hashes[2][:7], AuthorDate: stringPtr("2024-02-05T09:00:00Z")},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response)
	}
	for _, warning := range response.Warnings {
		if warning.Code == "date_before_parent" || warning.Code == "date_after_child" {
			t.Fatalf("unexpected date warning on clean monotonic plan: %+v", warning)
		}
	}
}

// Moving one commit before its unedited parent is a genuine anomaly and must
// still be flagged.
func TestValidateStillWarnsOnGenuineInversion(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "edit", Hash: hashes[1][:7], AuthorDate: stringPtr("2023-12-31T09:00:00Z")},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response)
	}
	found := false
	for _, warning := range response.Warnings {
		if warning.Code == "date_before_parent" && warning.Hash == hashes[1] {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing date_before_parent warning for %s: %+v", hashes[1], response.Warnings)
	}
}

// A parent edited past an UNEDITED child must warn against the child even
// though the child itself has no operation.
func TestValidateComparesEditedParentAgainstUneditedChild(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "edit", Hash: hashes[0][:7], AuthorDate: stringPtr("2024-06-01T09:00:00Z")},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response)
	}
	// hashes[0] is the OLDEST commit (buildDatedRepo commits oldest-first);
	// editing it past its unedited children must flag date_after_child.
	found := false
	for _, warning := range response.Warnings {
		if warning.Code == "date_after_child" && warning.Hash == hashes[0] {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing date_after_child warning for %s: %+v", hashes[0], response.Warnings)
	}
}

func TestValidateReportsBeforeAfterSummary(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "edit", Hash: hashes[0][:7], AuthorDate: stringPtr("2024-02-05T09:00:00Z")},
			{Op: "edit", Hash: hashes[2][:7], Message: stringPtr("message only, no date")},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response)
	}
	if response.Summary == nil {
		t.Fatalf("missing summary in response: %+v", response)
	}
	if response.Summary.CommitsAffected != 2 {
		t.Fatalf("commits_affected = %d, want 2", response.Summary.CommitsAffected)
	}
	if response.Summary.DatesChanged != 1 {
		t.Fatalf("dates_changed = %d, want 1 (message-only edit changes no dates)", response.Summary.DatesChanged)
	}
	if response.Summary.Before.Min != "2024-01-01T09:00:00Z" || response.Summary.Before.Max != "2024-01-01T09:00:00Z" {
		t.Fatalf("before span = %+v, want single 2024-01-01 span", response.Summary.Before)
	}
	if response.Summary.After.Min != "2024-02-05T09:00:00Z" || response.Summary.After.Max != "2024-02-05T09:00:00Z" {
		t.Fatalf("after span = %+v, want single 2024-02-05 span", response.Summary.After)
	}
}

// A drop between two surviving commits must not compare the edited commit
// against the REMOVED commit's old date: post-rewrite, C's parent is A.
func TestValidateIgnoresDroppedParentOldDate(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	// hashes[0]=A Jan01, hashes[1]=B Jan02, hashes[2]=C Jan03 (oldest first)
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "drop", Hash: hashes[1][:7]},
			{Op: "edit", Hash: hashes[2][:7], AuthorDate: stringPtr("2024-01-01T12:00:00Z")},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response.Errors)
	}
	for _, warning := range response.Warnings {
		if warning.Code == "date_before_parent" {
			t.Fatalf("false positive against dropped commit's old date: %+v", warning)
		}
	}
}

// Remapping must not lose genuine inversions: moving C before surviving
// grandparent A still warns.
func TestValidateStillWarnsPastDroppedParent(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "drop", Hash: hashes[1][:7]},
			{Op: "edit", Hash: hashes[2][:7], AuthorDate: stringPtr("2023-12-15T12:00:00Z")},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response.Errors)
	}
	found := false
	for _, warning := range response.Warnings {
		if warning.Code == "date_before_parent" && warning.Hash == hashes[2] {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing date_before_parent via remapped parent: %+v", response.Warnings)
	}
}

// Explicitly setting committer_date equal to author_date recreates the
// uniform-equality fingerprint; it must surface as an informational warning.
func TestValidateWarnsOnExplicitDateFusion(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)

	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "edit", Hash: hashes[0][:7], AuthorDate: stringPtr("2024-06-01T10:00:00Z"), CommitterDate: stringPtr("2024-06-01T10:00:00Z")},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response.Errors)
	}
	found := false
	for _, warning := range response.Warnings {
		if warning.Code == "committer_matches_author" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing committer_matches_author warning: %+v", response.Warnings)
	}
}

// apply without --yes must still surface the summary so a human can check the
// planned delta before confirming.
func TestApplyWithoutYesReportsSummary(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "edit", Hash: hashes[2][:7], AuthorDate: stringPtr("2024-02-05T09:00:00Z")},
		},
	})

	var stdout bytes.Buffer
	status := Run([]string{"apply", "--path", dir, "--plan", planPath, "--json"}, &stdout, &bytes.Buffer{})
	if status != 1 {
		t.Fatalf("status = %d, want 1 (confirmation_required), output = %s", status, stdout.String())
	}
	var response ApplyResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if response.Summary == nil || response.Summary.DatesChanged != 1 {
		t.Fatalf("summary missing or wrong on confirmation path: %+v", response.Summary)
	}
}

func TestEffectiveAuthorDatesPreferPlanDates(t *testing.T) {
	old := parseTimeUTC(t, "2024-01-01T09:00:00Z")
	new := parseTimeUTC(t, "2024-03-01T09:00:00Z")
	untouched := parseTimeUTC(t, "2024-01-02T09:00:00Z")
	commits := []gitops.CommitInfo{
		{Hash: gitopsTestHash("aaaa"), AuthorDate: old},
		{Hash: gitopsTestHash("bbbb"), AuthorDate: untouched},
	}
	changes := []gitops.ForgeChange{
		{OriginalHash: gitopsTestHash("aaaa"), NewDate: &new},
	}

	dates := effectiveAuthorDates(changes, commits)
	keyEdited := gitopsTestHash("aaaa").String()
	keyUntouched := gitopsTestHash("bbbb").String()
	if !dates[keyEdited].Equal(new) {
		t.Fatalf("edited commit kept old date: %+v", dates)
	}
	if !dates[keyUntouched].Equal(untouched) {
		t.Fatalf("unedited commit lost its date: %+v", dates)
	}
}

func parseTimeUTC(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed
}

func gitopsTestHash(prefix string) plumbing.Hash {
	return plumbing.NewHash(prefix + strings.Repeat("0", 40-len(prefix)))
}

func TestEditChangeParsesCommitterDate(t *testing.T) {
	change, _, err := editChange("abc", PlanOperation{
		AuthorDate:    stringPtr("2024-05-01T10:00:00Z"),
		CommitterDate: stringPtr("2024-05-01T10:03:00Z"),
	})
	if err != nil {
		t.Fatalf("editChange: %v", err)
	}
	if change.NewDate == nil || change.NewCommitterDate == nil {
		t.Fatalf("dates not parsed: %+v", change)
	}
	if !change.NewCommitterDate.After(*change.NewDate) {
		t.Fatalf("committer %s should be after author %s", change.NewCommitterDate, change.NewDate)
	}

	_, _, err = editChange("abc", PlanOperation{CommitterDate: stringPtr("nope")})
	if err == nil || err.Code != "invalid_committer_date" {
		t.Fatalf("err = %v, want invalid_committer_date", err)
	}
}

// An edit that sets fields to the values they already have changes nothing:
// it gets empty_edit and leaves the commit, committer date included, alone.
func TestEditToCurrentValuesIsEmpty(t *testing.T) {
	dir, hashes, head := buildDatedRepo(t)
	date, name, email := "2024-01-02T09:00:00Z", "Test User", "test@example.com"
	path := writePlan(t, dir, Plan{Version: 1, Ref: "refs/heads/main", ExpectedHead: head, Operations: []PlanOperation{
		{Op: "edit", Hash: hashes[1], AuthorDate: &date, AuthorName: &name, AuthorEmail: &email},
	}})
	response := runValidateResponse(t, dir, path)
	if len(response.Warnings) != 1 || response.Warnings[0].Code != "empty_edit" {
		t.Fatalf("warnings = %+v, want empty_edit", response.Warnings)
	}
	if response.Summary == nil || response.Summary.CommitsRewritten != 0 || response.Summary.DatesChanged != 0 {
		t.Fatalf("summary = %+v, want nothing rewritten and no date changed", response.Summary)
	}
}
