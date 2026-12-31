package tool

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runRaw runs a command and decodes whatever JSON it printed.
func runRaw(t *testing.T, args ...string) (int, map[string]any, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := Run(args, &stdout, &stderr)
	var decoded map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("%v: stdout is not JSON (%v): %q", args, err, stdout.String())
	}
	return status, decoded, stderr.String()
}

func firstErrorCode(response map[string]any) string {
	errs, _ := response["errors"].([]any)
	if len(errs) == 0 {
		return ""
	}
	first, _ := errs[0].(map[string]any)
	code, _ := first["code"].(string)
	return code
}

// Invocation errors are JSON on stdout with exit status 2, never Go usage text
// and never a silently different command.
func TestInvocationErrorsAreJSONWithStatus2(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	for _, tc := range []struct {
		args []string
		code string
	}{
		{[]string{"lsit", "--json"}, "unknown_command"},
		{[]string{"list", "--path", dir, "--limit", "abc"}, "invalid_flag"},
		{[]string{"list", "--path", dir, "--bogus"}, "invalid_flag"},
		{[]string{"list", "--path", dir, "abc"}, "invalid_flag"},
		{[]string{"list", "--path", dir, "2", "3"}, "invalid_flag"},
		{[]string{"validate", "--path", dir, "plan.json"}, "invalid_flag"},
		{[]string{"validate", "--path", dir}, "missing_plan"},
		{[]string{"validate", "--path", dir, "--plan", filepath.Join(dir, "missing.json")}, "read_plan_failed"},
		{[]string{"list", "--path", dir, "--email", "("}, "invalid_email_filter"},
	} {
		status, response, stderr := runRaw(t, tc.args...)
		if status != 2 || firstErrorCode(response) != tc.code || stderr != "" {
			t.Errorf("%v: status %d code %q stderr %q, want status 2 code %s and no stderr", tc.args, status, firstErrorCode(response), stderr, tc.code)
		}
	}
}

// A bare number is a limit only when it is not some flag's value.
func TestListPositionalLimitNeverTakesFlagValues(t *testing.T) {
	dir := initGitRepo(t)
	for _, name := range []string{"a", "b", "c"} {
		commitFile(t, dir, name+".txt", name+"\n", name)
	}
	if response := runListResponse(t, dir, "--offset", "1"); response.Offset != 1 || len(response.Commits) != 2 {
		t.Fatalf("--offset 1: offset %d with %d commits, want offset 1 and 2 commits", response.Offset, len(response.Commits))
	}
	if response := runListResponse(t, dir, "--author", "42"); !response.OK || response.Total != 0 {
		t.Fatalf("--author 42: ok %v total %d, want no matching commits", response.OK, response.Total)
	}
	if response := runListResponse(t, dir, "2", "--limit", "1"); response.Limit != 1 || len(response.Commits) != 1 {
		t.Fatalf("explicit --limit must win over a bare number, got limit %d", response.Limit)
	}
}

// --author and --email narrow each other; --email only looks at the email.
func TestListAuthorAndEmailFiltersCombine(t *testing.T) {
	dir := initGitRepo(t)
	commitFileWithIdentityDate(t, dir, "a.txt", "a\n", "alice", "Alice", "alice@example.com", "2024-01-01T12:00:00Z")
	commitFileWithIdentityDate(t, dir, "b.txt", "b\n", "bob", "Bob", "bob@example.org", "2024-01-02T12:00:00Z")
	commitFileWithIdentityDate(t, dir, "c.txt", "c\n", "bob at alice", "Bob", "bob@example.com", "2024-01-03T12:00:00Z")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--author", "Alice", "--email", "bob"}, ""},
		{[]string{"--author", "Bob", "--email", `example\.com$`}, "bob at alice"},
		{[]string{"--email", "BOB@EXAMPLE.ORG"}, "bob"},
		{[]string{"--email", "alice"}, "alice"},
	} {
		response := runListResponse(t, dir, append(tc.args, "--all")...)
		subjects := make([]string, len(response.Commits))
		for i, commit := range response.Commits {
			subjects[i] = commit.Subject
		}
		if got := strings.Join(subjects, ","); got != tc.want || response.Total != len(subjects) {
			t.Errorf("%v: subjects %q total %d, want %q", tc.args, got, response.Total, tc.want)
		}
	}

	paged := runListResponse(t, dir, "--email", "bob", "--stats", "--limit", "1", "--offset", "1")
	if len(paged.Commits) != 1 || paged.Commits[0].Subject != "bob" || paged.Commits[0].Additions == nil || *paged.Commits[0].Additions != 1 {
		t.Fatalf("--email page with --stats = %+v, want commit bob with one addition", paged.Commits)
	}
}

func TestListPagesAfterFiltering(t *testing.T) {
	dir := initGitRepo(t)
	commitFileWithIdentityDate(t, dir, "a.txt", "a\n", "oldest", "Alice", "alice@example.com", "2024-01-01T10:00:00Z")
	commitFileWithIdentityDate(t, dir, "b.txt", "b\nb\n", "middle", "Alice", "alice@example.com", "2024-01-01T11:00:00Z")
	commitFileWithIdentityDate(t, dir, "c.txt", "c\n", "other email", "Bob", "bob@example.org", "2024-01-01T12:00:00Z")
	commitFileWithIdentityDate(t, dir, "d.txt", "d\n", "newest", "Alice", "alice@example.com", "2024-01-01T13:00:00Z")
	commitFileWithIdentityDate(t, dir, "e.txt", "e\n", "other day", "Alice", "alice@example.com", "2024-01-02T10:00:00Z")

	args := []string{"--email", "alice", "--date", "2024-01-01", "--fields", "subject,additions", "--limit", "1"}
	page := runListResponse(t, dir, append(args, "--offset", "1")...)
	if page.Total != 3 || page.Offset != 1 || page.Limit != 1 || page.Remaining != 1 || !page.Truncated || len(page.Commits) != 1 {
		t.Fatalf("expected the middle of 3 matches, got %+v", page)
	}
	if c := page.Commits[0]; c.Subject != "middle" || c.Additions == nil || *c.Additions != 2 {
		t.Fatalf("expected middle with 2 additions, got %+v", c)
	}
	end := runListResponse(t, dir, append(args, "--offset", "10")...)
	if end.Total != 3 || end.Offset != 3 || end.Limit != 0 || end.Remaining != 0 || end.Truncated || len(end.Commits) != 0 {
		t.Fatalf("expected an empty page after 3 matches, got %+v", end)
	}
}

func TestValidateRejectsPlanWithoutOperationsAndBrokenIdentities(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	headHash := head(t, dir)

	planPath := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(planPath, []byte(`{"version":1,"ref":"main","expected_head":"`+headHash+`"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if status, response, _ := runRaw(t, "validate", "--path", dir, "--plan", planPath); status != 1 || firstErrorCode(response) != "missing_operations" {
		t.Fatalf("plan without operations: status %d code %q, want 1 missing_operations", status, firstErrorCode(response))
	}

	for _, name := range []string{"Evil\ncommitter Mallory <m@x> 1 +0000", "Bad <Name>", "  "} {
		status, response := validateRaw(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: headHash, Operations: []PlanOperation{{Op: "edit", Hash: headHash, AuthorName: stringPtr(name), AuthorEmail: stringPtr("e@example.com")}}})
		if status != 1 || len(response.Errors) != 1 || response.Errors[0].Code != "invalid_author_identity" {
			t.Fatalf("author %q: status %d errors %+v, want invalid_author_identity", name, status, response.Errors)
		}
	}

	early := "1969-07-20T20:17:00Z"
	for code, op := range map[string]PlanOperation{
		"invalid_author_date":    {Op: "edit", Hash: headHash, AuthorDate: &early},
		"invalid_committer_date": {Op: "edit", Hash: headHash, CommitterDate: &early},
	} {
		status, response := validateRaw(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: headHash, Operations: []PlanOperation{op}})
		if status != 1 || len(response.Errors) != 1 || response.Errors[0].Code != code {
			t.Fatalf("date before 1970: status %d errors %+v, want %s", status, response.Errors, code)
		}
	}
}

// restore keeps commits made after the rewrite unless forced, and reports an
// undo backup whenever it moves a branch.
func TestRestoreProtectsNewWorkAndReportsUndoBackup(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	original := head(t, dir)
	planPath := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: original, Operations: []PlanOperation{{Op: "edit", Hash: original, Message: stringPtr("b2")}}})
	if status, response, _ := runRaw(t, "apply", "--path", dir, "--plan", planPath, "--yes"); status != 0 {
		t.Fatalf("apply: %v", response)
	}
	commitFile(t, dir, "work.txt", "work\n", "work")
	work := head(t, dir)

	status, response, _ := runRaw(t, "restore", "--path", dir, "--yes")
	if status != 1 || firstErrorCode(response) != "nothing_restored" || !strings.Contains(string(mustJSON(t, response["warnings"])), "branch_not_restored") {
		t.Fatalf("restore over new work: status %d response %v, want nothing_restored with branch_not_restored", status, response)
	}
	if now := head(t, dir); now != work {
		t.Fatalf("HEAD moved to %s, want the new work %s kept", now, work)
	}

	status, response, _ = runRaw(t, "restore", "--path", dir, "--yes", "--force")
	undo, _ := response["undo_backup_ref"].(string)
	if status != 0 || undo == "" || head(t, dir) != original {
		t.Fatalf("forced restore: status %d response %v head %s, want HEAD %s and an undo backup", status, response, head(t, dir), original)
	}

	var backups BackupsResponse
	var stdout bytes.Buffer
	Run([]string{"backups", "--path", dir}, &stdout, &bytes.Buffer{})
	if err := json.Unmarshal(stdout.Bytes(), &backups); err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, len(backups.Backups))
	for i, backup := range backups.Backups {
		kinds[i] = backup.Kind
	}
	if strings.Join(kinds, ",") != "rewrite,restore" || backups.Backups[1].Ref != undo {
		t.Fatalf("backups = %+v, want the rewrite backup then the undo backup %s", backups.Backups, undo)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// --ref takes what git takes: branches (preferred over a tag of the same
// name), annotated tags, which are peeled, and revisions like HEAD~1. A
// failed list prints only ok and errors.
func TestListResolvesRefsLikeGit(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	first := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD~1"))
	gitOutput(t, dir, "tag", "-a", "v1", "-m", "release", "HEAD~1")
	gitOutput(t, dir, "tag", "main", "HEAD~1")
	for _, tc := range []struct {
		ref, wantRef, wantHead string
		wantTotal              int
	}{
		{"v1", "refs/tags/v1", first, 1},
		{"HEAD~1", first, first, 1},
		{"main", "refs/heads/main", head(t, dir), 2},
	} {
		response := runListResponse(t, dir, "--ref", tc.ref)
		if response.Ref != tc.wantRef || response.Head != tc.wantHead || response.Total != tc.wantTotal {
			t.Errorf("--ref %s: ref %q head %s total %d, want %q %s %d", tc.ref, response.Ref, response.Head, response.Total, tc.wantRef, tc.wantHead, tc.wantTotal)
		}
	}

	status, response, _ := runRaw(t, "list", "--path", dir, "--ref", "nope")
	if status != 1 || firstErrorCode(response) != "resolve_ref_failed" {
		t.Fatalf("--ref nope: status %d response %v, want 1 resolve_ref_failed", status, response)
	}
	for _, key := range []string{"ref", "head", "total", "commits"} {
		if _, ok := response[key]; ok {
			t.Errorf("failed list prints %q: %v", key, response)
		}
	}

	if status, response := validateRaw(t, dir, Plan{Version: 1, Ref: "v1", ExpectedHead: first, Operations: []PlanOperation{{Op: "edit", Hash: first, Message: stringPtr("x")}}}); status != 1 || len(response.Errors) == 0 || response.Errors[0].Code != "ref_not_branch" {
		t.Fatalf("plan on a tag: status %d errors %+v, want ref_not_branch", status, response.Errors)
	}
}

// Date filters read the author date in the commit's own time zone, not git's
// committer-date --since/--before in UTC.
func TestListDateFiltersUseAuthorDayInCommitZone(t *testing.T) {
	dir := initGitRepo(t)
	commit := func(message, authorDate, committerDate string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, message+".txt"), []byte(message), 0644); err != nil {
			t.Fatal(err)
		}
		gitOutput(t, dir, "add", message+".txt")
		cmd := exec.Command("git", "-C", dir, "commit", "-q", "-m", message)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+authorDate, "GIT_COMMITTER_DATE="+committerDate)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit: %s: %v", out, err)
		}
	}
	commit("late-commit", "2026-07-01T12:00:00Z", "2026-07-10T12:00:00Z")
	commit("east", "2026-07-03T01:00:00+02:00", "2026-07-03T01:00:00+02:00")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--date", "2026-07-01"}, "late-commit"},
		{[]string{"--date", "2026-07-10"}, ""},
		{[]string{"--date", "2026-07-03"}, "east"},
		{[]string{"--date-range", "2026-07-02..2026-07-04"}, "east"},
		{[]string{"--since", "2026-07-02T22:30:00Z"}, "east"},
		{[]string{"--until", "2026-07-02"}, "late-commit"},
	} {
		response := runListResponse(t, dir, append(tc.args, "--all")...)
		var subjects []string
		for _, c := range response.Commits {
			subjects = append(subjects, c.Subject)
		}
		if got := strings.Join(subjects, ","); got != tc.want || response.Total != len(subjects) {
			t.Errorf("%v: subjects = %q (total %d), want %q", tc.args, got, response.Total, tc.want)
		}
	}

	for _, tc := range []struct {
		args []string
		code string
	}{
		{[]string{"--date-range", "2026-07-05..2026-07-01"}, "invalid_date_range"},
		{[]string{"--since", "2 weeks ago"}, "invalid_date_filter"},
		{[]string{"--since", "2026-07-05", "--until", "2026-07-01"}, "invalid_date_filter"},
		{[]string{"--author", "["}, "invalid_author_filter"},
	} {
		var stdout bytes.Buffer
		status := Run(append([]string{"list", "--path", dir, "--json"}, tc.args...), &stdout, &bytes.Buffer{})
		if status != 2 || !strings.Contains(stdout.String(), `"code": "`+tc.code+`"`) {
			t.Errorf("%v: status %d, output %s; want exit 2 with %s", tc.args, status, stdout.String(), tc.code)
		}
	}
}

// A field an operation does not take is refused instead of ignored.
func TestPlanRejectsFieldsTheOperationDoesNotTake(t *testing.T) {
	dir := initGitRepo(t)
	commitFileDated(t, dir, "a.txt", "a\n", "a", "2024-01-01T00:00:00Z")
	commitFileDated(t, dir, "b.txt", "b\n", "b", "2024-01-02T00:00:00Z")
	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	message := "x"
	path := writePlan(t, dir, Plan{Version: 1, Ref: "refs/heads/main", ExpectedHead: head, Operations: []PlanOperation{{Op: "drop", Hash: head, Message: &message}}})
	var stdout bytes.Buffer
	status := Run([]string{"validate", "--path", dir, "--plan", path, "--json"}, &stdout, &bytes.Buffer{})
	var response ValidateResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal: %v: %s", err, stdout.String())
	}
	if status != 1 || len(response.Errors) != 1 || response.Errors[0].Code != "unexpected_field" || !strings.Contains(response.Errors[0].Message, `"message"`) {
		t.Fatalf("status %d, errors %+v; want unexpected_field for message", status, response.Errors)
	}
}
