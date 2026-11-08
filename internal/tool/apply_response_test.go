package tool

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestApplyDropsRootCommit(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	root := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "b.txt", "b\n", "b")
	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	planPath := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: head, Operations: []PlanOperation{{Op: "drop", Hash: root}}})

	var stdout bytes.Buffer
	if status := Run([]string{"apply", "--path", dir, "--plan", planPath, "--json", "--yes"}, &stdout, &bytes.Buffer{}); status != 0 {
		t.Fatalf("status = %d, output = %s", status, stdout.String())
	}
	var response ApplyResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got, ok := response.ChangedRefs[root]; !ok || got != "" {
		t.Fatalf("changed_refs[root] = %q (present %v), want empty string", got, ok)
	}
	if parents := strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%P", "HEAD")); parents != "" {
		t.Fatalf("new root has parents %q", parents)
	}
	if subjects := strings.TrimSpace(gitOutput(t, dir, "log", "--format=%s")); subjects != "b" {
		t.Fatalf("log = %q, want only b", subjects)
	}
}

func TestApplyReportsNewHead(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	target := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD~1"))
	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	planPath := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: head, Operations: []PlanOperation{{Op: "edit", Hash: target, Message: stringPtr("a2")}}})

	var stdout bytes.Buffer
	if status := Run([]string{"apply", "--path", dir, "--plan", planPath, "--json", "--yes"}, &stdout, &bytes.Buffer{}); status != 0 {
		t.Fatalf("status = %d, output = %s", status, stdout.String())
	}
	var response ApplyResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	current := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	if response.Head != head || response.NewHead != current || response.NewHead == head {
		t.Fatalf("head=%s new_head=%s, want head=%s new_head=%s", response.Head, response.NewHead, head, current)
	}
}

func TestRestoreWithUnknownRefRestoresNothing(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	commitFile(t, dir, "b.txt", "b\n", "b")
	target := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD~1"))
	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	planPath := writePlan(t, dir, Plan{Version: 1, Ref: "main", ExpectedHead: head, Operations: []PlanOperation{{Op: "edit", Hash: target, Message: stringPtr("a2")}}})
	if status := Run([]string{"apply", "--path", dir, "--plan", planPath, "--json", "--yes"}, &bytes.Buffer{}, &bytes.Buffer{}); status != 0 {
		t.Fatalf("apply failed")
	}
	rewritten := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	var stdout bytes.Buffer
	if status := Run([]string{"restore", "--path", dir, "--json", "--yes", "--ref", "nosuch"}, &stdout, &bytes.Buffer{}); status == 0 {
		t.Fatalf("restore with unknown ref succeeded: %s", stdout.String())
	}
	if now := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")); now != rewritten {
		t.Fatalf("restore with unknown ref still moved HEAD to %s", now)
	}
}
