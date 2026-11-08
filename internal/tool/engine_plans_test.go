package tool

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func validateRaw(t *testing.T, dir string, plan Plan) (int, ValidateResponse) {
	t.Helper()
	var stdout bytes.Buffer
	status := Run([]string{"validate", "--path", dir, "--plan", writePlan(t, dir, plan), "--json"}, &stdout, &bytes.Buffer{})
	var response ValidateResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal %s: %v", stdout.String(), err)
	}
	return status, response
}

func warningCodes(warnings []Warning) string {
	codes := make([]string, len(warnings))
	for i, warning := range warnings {
		codes[i] = warning.Code
	}
	return strings.Join(codes, ",")
}

func head(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
}

func TestValidateReportsReplayConflictBeforeApply(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "f.txt", "1\n", "one")
	commitFile(t, dir, "f.txt", "2\n", "two")
	two := head(t, dir)
	commitFile(t, dir, "f.txt", "3\n", "three")

	status, response := validateRaw(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: head(t, dir), Operations: []PlanOperation{{Op: "drop", Hash: two}}})
	if status == 0 || len(response.Errors) != 1 || response.Errors[0].Code != "replay_conflict" || response.Errors[0].Hash != head(t, dir) {
		t.Fatalf("status %d errors %+v, want one replay_conflict on HEAD", status, response.Errors)
	}
	if !strings.Contains(response.Errors[0].Message, "f.txt") {
		t.Fatalf("conflict message %q does not name the file", response.Errors[0].Message)
	}
}

func TestValidateWarnsAboutMergeTagAndBranchSideEffects(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "base.txt", "base\n", "base")
	gitOutput(t, dir, "checkout", "-q", "-b", "side")
	commitFile(t, dir, "s1.txt", "s1\n", "s1")
	commitFile(t, dir, "s2.txt", "s2\n", "s2")
	gitOutput(t, dir, "tag", "v-side")
	gitOutput(t, dir, "checkout", "-q", "main")
	commitFile(t, dir, "m.txt", "m\n", "m")
	gitOutput(t, dir, "merge", "-q", "--no-ff", "side", "-m", "merge side")
	merge := head(t, dir)
	commitFile(t, dir, "tail.txt", "tail\n", "tail")

	_, response := validateRaw(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: head(t, dir), Operations: []PlanOperation{{Op: "drop", Hash: merge}}})
	if !response.OK || warningCodes(response.Warnings) != "merge_dropped" {
		t.Fatalf("ok %v warnings %+v errors %+v, want one merge_dropped", response.OK, response.Warnings, response.Errors)
	}
	if !strings.Contains(response.Warnings[0].Message, "2 commit") {
		t.Fatalf("merge_dropped message %q should count the 2 merged commits", response.Warnings[0].Message)
	}
	if response.Summary.CommitsRewritten != 2 {
		t.Fatalf("commits_rewritten = %d, want 2 (merge and tail)", response.Summary.CommitsRewritten)
	}

	s2 := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "side"))
	s1 := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "side~1"))
	gitOutput(t, dir, "branch", "keep", s2)
	gitOutput(t, dir, "worktree", "add", "-q", t.TempDir()+"/wt", "side")
	_, response = validateRaw(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: head(t, dir), Operations: []PlanOperation{{Op: "drop", Hash: s1}}})
	if got := warningCodes(response.Warnings); got != "tag_not_moved,branch_not_moved" {
		t.Fatalf("warnings = %+v, want tag_not_moved then branch_not_moved", response.Warnings)
	}
}

func TestApplyRewritesBranchThatIsNotCheckedOut(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	gitOutput(t, dir, "checkout", "-q", "-b", "topic")
	commitFile(t, dir, "x.txt", "x\n", "dropme")
	dropme := head(t, dir)
	commitFile(t, dir, "t.txt", "t\n", "topic")
	topic := head(t, dir)
	gitOutput(t, dir, "checkout", "-q", "main")

	plan := writePlan(t, dir, Plan{Version: 1, Ref: "topic", ExpectedHead: topic, Operations: []PlanOperation{{Op: "drop", Hash: dropme}}})
	var stdout bytes.Buffer
	if status := Run([]string{"apply", "--path", dir, "--plan", plan, "--json", "--yes"}, &stdout, &bytes.Buffer{}); status != 0 {
		t.Fatalf("status %d: %s", status, stdout.String())
	}
	var response ApplyResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if strings.Join(response.UpdatedRefs, ",") != "refs/heads/topic" {
		t.Fatalf("updated_refs = %v", response.UpdatedRefs)
	}
	if subjects := strings.Join(strings.Fields(gitOutput(t, dir, "log", "--format=%s", "topic")), " "); subjects != "topic a" {
		t.Fatalf("topic log = %q", subjects)
	}
	if current := strings.TrimSpace(gitOutput(t, dir, "branch", "--show-current")); current != "main" {
		t.Fatalf("checkout switched to %q", current)
	}
}

func TestValidateRefusesDetachedHead(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	gitOutput(t, dir, "checkout", "-q", "--detach")
	_, response := validateRaw(t, dir, Plan{Version: 1, Ref: "HEAD", ExpectedHead: head(t, dir), Operations: []PlanOperation{{Op: "edit", Hash: head(t, dir), Message: stringPtr("x")}}})
	if len(response.Errors) != 1 || response.Errors[0].Code != "detached_head" {
		t.Fatalf("errors = %+v, want detached_head", response.Errors)
	}
}

// A fold lands at its oldest member with the anchor's date, so anchoring on
// the newest member puts a late date in front of older commits.
func TestValidateWarnsWhenFoldDateOvertakesChildren(t *testing.T) {
	dir := initGitRepo(t)
	commitFileDated(t, dir, "a.txt", "a\n", "a", "2024-01-01T09:00:00Z")
	commitFileDated(t, dir, "b.txt", "b\n", "b", "2024-01-02T09:00:00Z")
	first := head(t, dir)
	commitFileDated(t, dir, "c.txt", "c\n", "c", "2024-01-03T09:00:00Z")
	commitFileDated(t, dir, "d.txt", "d\n", "d", "2024-01-04T09:00:00Z")
	last := head(t, dir)

	_, response := validateRaw(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: last, Operations: []PlanOperation{{Op: "fold", Hashes: []string{first, last}, Anchor: last}}})
	if !response.OK || len(response.Warnings) != 1 || response.Warnings[0].Code != "date_after_child" || response.Warnings[0].Hash != first {
		t.Fatalf("warnings = %+v errors = %+v, want date_after_child on the fold", response.Warnings, response.Errors)
	}
	_, response = validateRaw(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: last, Operations: []PlanOperation{{Op: "fold", Hashes: []string{first, last}, Anchor: first}}})
	if len(response.Warnings) != 0 {
		t.Fatalf("anchoring on the oldest member keeps dates ordered, got %+v", response.Warnings)
	}
}

// A fold may carry its own message, and anchors on the first hash listed
// when no anchor is given.
func TestApplyFoldWithMessage(t *testing.T) {
	dir := initGitRepo(t)
	commitFileDated(t, dir, "a.txt", "a\n", "a", "2024-01-01T09:00:00Z")
	commitFileDated(t, dir, "b.txt", "b\n", "part one", "2024-01-02T09:00:00Z")
	first := head(t, dir)
	commitFileDated(t, dir, "c.txt", "c\n", "part two", "2024-01-03T09:00:00Z")
	last := head(t, dir)

	plan := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: last, Operations: []PlanOperation{{Op: "fold", Hashes: []string{last[:7], first}, Message: stringPtr("parts one and two\n\n- part one\n- part two")}}})
	if status, response, _ := runRaw(t, "apply", "--path", dir, "--plan", plan, "--yes"); status != 0 {
		t.Fatalf("apply: %v", response)
	}
	if got := gitOutput(t, dir, "log", "-1", "--format=%B%n%ad", "--date=iso-strict"); got != "parts one and two\n\n- part one\n- part two\n\n2024-01-03T09:00:00Z\n" {
		t.Fatalf("folded commit = %q, want the given message with the anchor's (first listed) date", got)
	}
	if subjects := strings.Join(strings.Fields(gitOutput(t, dir, "log", "--format=%s")), " "); subjects != "parts one and two a" {
		t.Fatalf("log = %q", subjects)
	}
}

// list must return topological order even when author dates were rewritten
// out of order, with or without a limit.
func TestListIsTopologicalWithOutOfOrderDates(t *testing.T) {
	dir := initGitRepo(t)
	commitFileDated(t, dir, "a.txt", "a\n", "a", "2024-01-05T09:00:00Z")
	commitFileDated(t, dir, "b.txt", "b\n", "b", "2024-01-01T09:00:00Z")
	commitFileDated(t, dir, "c.txt", "c\n", "c", "2024-01-03T09:00:00Z")
	for _, args := range [][]string{{"--all"}, {"--limit", "3"}} {
		response := runListResponse(t, dir, args...)
		subjects := make([]string, len(response.Commits))
		for i, commit := range response.Commits {
			subjects[i] = commit.Subject
		}
		if strings.Join(subjects, " ") != "c b a" {
			t.Fatalf("list %v = %v, want c b a", args, subjects)
		}
	}
}
