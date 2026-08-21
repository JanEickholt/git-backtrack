package tool

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func runListRaw(t *testing.T, dir string, args ...string) (int, []byte) {
	t.Helper()
	var stdout bytes.Buffer
	status := Run(append([]string{"list", "--path", dir, "--json"}, args...), &stdout, &bytes.Buffer{})
	return status, stdout.Bytes()
}

// --fields must project commit objects down to exactly the requested keys so
// agents can pull hash/date/numstat without multi-KB message bodies.
func TestRunListProjectsRequestedFields(t *testing.T) {
	dir, _, _ := buildDatedRepo(t)

	status, output := runListRaw(t, dir, "--fields", "hash,author_date,additions")
	if status != 0 {
		t.Fatalf("status = %d, output = %s", status, string(output))
	}
	var response struct {
		OK      bool             `json:"ok"`
		Commits []map[string]any `json:"commits"`
		Total   int              `json:"total"`
	}
	if err := json.Unmarshal(output, &response); err != nil {
		t.Fatalf("unmarshal response: %v (%s)", err, string(output))
	}
	if !response.OK || response.Total != 3 || len(response.Commits) != 3 {
		t.Fatalf("response = %s", string(output))
	}
	for _, commit := range response.Commits {
		if len(commit) != 3 {
			t.Fatalf("commit keys = %v, want exactly hash/author_date/additions", keysOf(commit))
		}
		for _, key := range []string{"hash", "author_date", "additions"} {
			if _, ok := commit[key]; !ok {
				t.Fatalf("missing projected key %q in %v", key, keysOf(commit))
			}
		}
		if _, hasMessage := commit["message"]; hasMessage {
			t.Fatalf("message body leaked into projection: %v", keysOf(commit))
		}
	}
}

// Requesting additions/deletions implies --stats: numbers must be real, not
// silent zeros.
func TestRunListFieldsImpliesStats(t *testing.T) {
	dir, _, _ := buildDatedRepo(t)

	status, output := runListRaw(t, dir, "--fields", "hash,additions,deletions")
	if status != 0 {
		t.Fatalf("status = %d, output = %s", status, string(output))
	}
	var response struct {
		Commits []map[string]any `json:"commits"`
	}
	if err := json.Unmarshal(output, &response); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	var sawNonzero bool
	for _, commit := range response.Commits {
		additions, ok := commit["additions"].(float64)
		if !ok {
			t.Fatalf("additions missing from projection: %v", keysOf(commit))
		}
		if additions > 0 {
			sawNonzero = true
		}
	}
	if !sawNonzero {
		t.Fatalf("additions all zero despite implied --stats: %v", response.Commits)
	}
}

func TestRunListRejectsUnknownField(t *testing.T) {
	dir, _, _ := buildDatedRepo(t)

	status, output := runListRaw(t, dir, "--fields", "hash,bogus")
	if status == 0 {
		t.Fatalf("status = 0, want nonzero for unknown field, output = %s", string(output))
	}
	if !strings.Contains(string(output), `"invalid_field"`) {
		t.Fatalf("missing invalid_field error code: %s", string(output))
	}
	if !strings.Contains(string(output), "bogus") {
		t.Fatalf("error should name the offending field: %s", string(output))
	}
}

// Projection must stay consistent with the default response shape: same
// subject derivation, same RFC3339 author_date formatting.
func TestRunListFieldsMatchDefaultShape(t *testing.T) {
	dir, _, _ := buildDatedRepo(t)

	defaultResponse := runListResponse(t, dir, "--all")
	projectedStatus, projectedOutput := runListRaw(t, dir, "--all", "--fields", "hash,author_date,subject")
	if projectedStatus != 0 {
		t.Fatalf("projected status = %d, output = %s", projectedStatus, string(projectedOutput))
	}
	var projected struct {
		Commits []map[string]any `json:"commits"`
	}
	if err := json.Unmarshal(projectedOutput, &projected); err != nil {
		t.Fatalf("unmarshal projected response: %v", err)
	}
	if len(projected.Commits) != len(defaultResponse.Commits) {
		t.Fatalf("commit count mismatch: projected %d vs default %d", len(projected.Commits), len(defaultResponse.Commits))
	}
	for i := range projected.Commits {
		wantHash := strings.ToLower(defaultResponse.Commits[i].Hash)
		if projected.Commits[i]["hash"] != wantHash {
			t.Fatalf("commit %d hash = %v, want %s", i, projected.Commits[i]["hash"], wantHash)
		}
		if projected.Commits[i]["author_date"] != defaultResponse.Commits[i].AuthorDate {
			t.Fatalf("commit %d author_date = %v, want %q", i, projected.Commits[i]["author_date"], defaultResponse.Commits[i].AuthorDate)
		}
		if projected.Commits[i]["subject"] != defaultResponse.Commits[i].Subject {
			t.Fatalf("commit %d subject = %v, want %q", i, projected.Commits[i]["subject"], defaultResponse.Commits[i].Subject)
		}
	}
}

func TestRunListFieldsCaseInsensitiveWithDuplicates(t *testing.T) {
	dir, _, _ := buildDatedRepo(t)

	status, output := runListRaw(t, dir, "--fields", "HASH, hash, Author_Date")
	if status != 0 {
		t.Fatalf("status = %d, output = %s", status, string(output))
	}
	var response struct {
		Commits []map[string]any `json:"commits"`
	}
	if err := json.Unmarshal(output, &response); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	for _, commit := range response.Commits {
		keys := keysOf(commit)
		if len(keys) != 2 {
			t.Fatalf("duplicate/case-variant fields produced keys %v, want exactly hash+author_date", keys)
		}
	}
}

func TestRunListFieldsEmptyValueRejected(t *testing.T) {
	dir, _, _ := buildDatedRepo(t)

	status, output := runListRaw(t, dir, "--fields", ", ,")
	if status == 0 {
		t.Fatalf("status = 0, want nonzero for empty projection, output = %s", string(output))
	}
	if !strings.Contains(string(output), `"invalid_field"`) {
		t.Fatalf("missing invalid_field error code: %s", string(output))
	}
}

func keysOf(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}
