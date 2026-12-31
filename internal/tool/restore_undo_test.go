package tool

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestRestoreUndoCoverage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		legacy   bool
		moveMain bool
		recreate []string
	}{
		{name: "forced recreation", recreate: []string{"topic"}},
		{name: "forced mixed", moveMain: true, recreate: []string{"feature/a", "topic"}},
		{name: "legacy recreation", legacy: true, recreate: []string{"topic"}},
		{name: "legacy mixed", legacy: true, moveMain: true, recreate: []string{"topic"}},
		{name: "existing branch", moveMain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := initGitRepo(t)
			commitFile(t, dir, "a", "a", "first")
			saved := head(t, dir)
			commitFile(t, dir, "b", "b", "second")
			tip := head(t, dir)
			branches := slices.Clone(tc.recreate)
			if tc.moveMain {
				branches = append(branches, "main")
			}
			for _, branch := range branches {
				gitOutput(t, dir, "update-ref", "refs/backtrack-backup/20261210-111111/"+branch, saved)
				if !tc.legacy {
					gitOutput(t, dir, "update-ref", "refs/backtrack-rewritten/20261210-111111/"+branch, tip)
				}
			}
			args := []string{"restore", "--path", dir, "--yes"}
			if !tc.legacy && len(tc.recreate) > 0 {
				args = append(args, "--force")
			}
			status, response, _ := runRaw(t, args...)
			if status != 0 || response["ok"] != true {
				t.Fatalf("restore returned %d: %v", status, response)
			}
			var result RestoreResponse
			if err := json.Unmarshal(mustJSON(t, response), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Warnings) != len(tc.recreate) {
				t.Errorf("want one warning per recreated branch %v, got %v", tc.recreate, result.Warnings)
			}
			for i, warning := range result.Warnings {
				if i >= len(tc.recreate) || warning.Code != "branch_recreated_without_undo" || !strings.HasPrefix(warning.Message, "refs/heads/"+tc.recreate[i]+" ") {
					t.Errorf("unexpected undo warning for recreated branches %v: %+v", tc.recreate, warning)
				}
			}
			for _, branch := range branches {
				ref := "refs/heads/" + branch
				if !slices.Contains(result.RestoredRefs, ref) || strings.TrimSpace(gitOutput(t, dir, "rev-parse", ref)) != saved {
					t.Fatalf("%s was not restored to %s: %v", ref, saved, response)
				}
			}
			if !tc.moveMain {
				if _, present := response["undo_backup_ref"]; present {
					t.Fatalf("recreation alone reported an undo backup: %v", response)
				}
				return
			}
			if result.UndoBackupRef == "" {
				t.Fatalf("missing undo backup for main: %v", response)
			}
			status, undo, _ := runRaw(t, "restore", "--path", dir, "--yes", "--backup", result.UndoBackupRef)
			if status != 0 || head(t, dir) != tip {
				t.Fatalf("undo did not restore main to %s: %v", tip, undo)
			}
			for _, branch := range tc.recreate {
				if got := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "refs/heads/"+branch)); got != saved {
					t.Errorf("undo moved %s to %s, want %s", branch, got, saved)
				}
			}
		})
	}
}
