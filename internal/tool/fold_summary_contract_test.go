package tool

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestFoldDateSummaryMatchesAppliedHistory(t *testing.T) {
	dir, hashes, tip := buildDatedRepo(t)
	original := runListResponse(t, dir, "--all").Commits
	path := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: tip, Operations: []PlanOperation{
		{Op: "fold", Hashes: []string{tip, hashes[0]}},
	}})
	preview := runValidateResponse(t, dir, path)
	if warningCodes(preview.Warnings) != "date_after_child" || preview.Warnings[0].Hash != hashes[0] {
		t.Fatalf("expected the folded root to be later than its child, got %+v", preview.Warnings)
	}

	var out bytes.Buffer
	if status := Run([]string{"apply", "--path", dir, "--plan", path, "--yes"}, &out, &bytes.Buffer{}); status != 0 {
		t.Fatalf("apply returned %d: %s", status, out.String())
	}
	var applied ApplyResponse
	if err := json.Unmarshal(out.Bytes(), &applied); err != nil {
		t.Fatal(err)
	}
	rewritten := runListResponse(t, dir, "--all").Commits
	if len(rewritten) != 2 || rewritten[1].AuthorDate != original[0].AuthorDate {
		t.Fatalf("expected the folded root to take the tip's date, got %+v", rewritten)
	}
	before, after := original[2].AuthorDate, rewritten[1].AuthorDate
	want := PlanSummary{
		CommitsAffected: 2, CommitsRewritten: 3, DatesChanged: 1,
		Before: DateSpan{Min: before, Max: before},
		After:  DateSpan{Min: after, Max: after},
	}
	if preview.Summary == nil || *preview.Summary != want || applied.Summary == nil || *applied.Summary != want {
		t.Fatalf("validate %+v, apply %+v, want %+v", preview.Summary, applied.Summary, want)
	}
}

func TestFoldDateSummaryKeepsOldestAnchorOutOfEditSpan(t *testing.T) {
	dir, hashes, tip := buildDatedRepo(t)
	date := "2024-01-04T09:00:00Z"
	path := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: tip, Operations: []PlanOperation{
		{Op: "fold", Hashes: []string{hashes[1], hashes[0]}, Anchor: hashes[0]},
		{Op: "edit", Hash: tip, AuthorDate: &date},
	}})
	got := runValidateResponse(t, dir, path).Summary
	want := PlanSummary{
		CommitsAffected: 3, CommitsRewritten: 3, DatesChanged: 1,
		Before: DateSpan{Min: "2024-01-03T09:00:00Z", Max: "2024-01-03T09:00:00Z"},
		After:  DateSpan{Min: date, Max: date},
	}
	if got == nil || *got != want {
		t.Fatalf("only the tip's edit should change dates, got %+v, want %+v", got, want)
	}
}

func TestFoldDateSummaryIncludesOffsetChange(t *testing.T) {
	dir := initGitRepo(t)
	before, after := "2024-01-01T23:30:00Z", "2024-01-02T00:30:00+01:00"
	commitFileDated(t, dir, "one", "one\n", "first", before)
	root := head(t, dir)
	commitFileDated(t, dir, "two", "two\n", "second", after)
	tip := head(t, dir)
	commitFileDated(t, dir, "three", "three\n", "older child", "2024-01-01T22:00:00Z")
	path := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: head(t, dir), Operations: []PlanOperation{
		{Op: "fold", Hashes: []string{root, tip}, Anchor: tip},
	}})
	preview := runValidateResponse(t, dir, path)
	if len(preview.Warnings) != 0 {
		t.Fatalf("offset-only fold warned about an existing inversion: %+v", preview.Warnings)
	}
	got := preview.Summary
	want := PlanSummary{
		CommitsAffected: 2, CommitsRewritten: 3, DatesChanged: 1,
		Before: DateSpan{Min: before, Max: before},
		After:  DateSpan{Min: after, Max: after},
	}
	if got == nil || *got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
