package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// buildDistributedRepo creates n commits one hour apart starting Monday 09:00.
func buildDistributedRepo(t *testing.T, n int) (dir string, hashes []string, head string) {
	t.Helper()
	dir = initGitRepo(t)
	base := time.Date(2024, 3, 4, 9, 0, 0, 0, time.UTC) // Monday
	for i := 0; i < n; i++ {
		date := base.Add(time.Duration(i) * time.Hour).Format(time.RFC3339)
		commitFileDated(t, dir, "file.txt", strings.Repeat("x", i+1)+"\n", fmt.Sprintf("commit %d", i), date)
		hashes = append(hashes, strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")))
	}
	return dir, hashes, hashes[len(hashes)-1]
}

func TestValidateDistributePlanSchedulesMonotonically(t *testing.T) {
	dir, hashes, head := buildDistributedRepo(t, 5)
	reversed := make([]string, len(hashes))
	for i, hash := range hashes {
		reversed[len(hashes)-1-i] = hash
	}
	days := 2
	totalHours := 8.0
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "distribute", Hashes: reversed, Days: &days, TotalHours: &totalHours},
		},
	})

	response := runValidateResponse(t, dir, planPath)
	if !response.OK {
		t.Fatalf("response not ok: %+v", response.Errors)
	}
	if len(response.Warnings) != 0 {
		t.Fatalf("monotonic distribute plan produced warnings: %+v", response.Warnings)
	}
	if response.Summary == nil || response.Summary.DatesChanged != len(reversed) {
		t.Fatalf("summary = %+v, want %d dates changed", response.Summary, len(reversed))
	}
}

func TestValidateDistributeRejectsCapacityOverflow(t *testing.T) {
	dir, hashes, head := buildDistributedRepo(t, 3)
	days := 1
	totalHours := 20.0
	perDay := 6.0
	planPath := writePlan(t, dir, Plan{
		Version:      1,
		Ref:          "refs/heads/main",
		ExpectedHead: head,
		Operations: []PlanOperation{
			{Op: "distribute", Hashes: hashes, Days: &days, PerDayHours: &perDay, TotalHours: &totalHours},
		},
	})

	var stdout bytes.Buffer
	status := Run([]string{"validate", "--path", dir, "--plan", planPath, "--json"}, &stdout, &bytes.Buffer{})
	if status == 0 {
		t.Fatalf("status = 0, want nonzero for capacity overflow")
	}
	var response ValidateResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	found := false
	for _, e := range response.Errors {
		if e.Code == "schedule_capacity_exceeded" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing schedule_capacity_exceeded error: %+v", response.Errors)
	}
}

func TestValidateDistributeValidatesInputs(t *testing.T) {
	dir, hashes, head := buildDistributedRepo(t, 2)

	cases := []struct {
		name     string
		mutate   func(*PlanOperation)
		wantCode string
	}{
		{"zero total hours", func(op *PlanOperation) { zero := 0.0; op.TotalHours = &zero }, "invalid_total_hours"},
		{"missing days", func(op *PlanOperation) { op.Days = nil; zero := 0; op.Days = &zero }, "invalid_days"},
		{"bad per day hours", func(op *PlanOperation) { bad := 30.0; op.PerDayHours = &bad }, "invalid_per_day_hours"},
		{"bad start date", func(op *PlanOperation) { op.StartDate = stringPtr("not-a-date") }, "invalid_start_date"},
		{"no hashes", func(op *PlanOperation) { op.Hashes = nil }, "missing_hash"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := PlanOperation{Op: "distribute", Hashes: hashes, Days: intPtr(2), TotalHours: floatPtr(8)}
			tc.mutate(&op)
			planPath := writePlan(t, dir, Plan{Version: 1, Ref: "refs/heads/main", ExpectedHead: head, Operations: []PlanOperation{op}})

			var stdout bytes.Buffer
			status := Run([]string{"validate", "--path", dir, "--plan", planPath, "--json"}, &stdout, &bytes.Buffer{})
			if status == 0 {
				t.Fatalf("status = 0, want nonzero")
			}
			var response ValidateResponse
			if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			found := false
			for _, e := range response.Errors {
				if e.Code == tc.wantCode {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %s error: %+v", tc.wantCode, response.Errors)
			}
		})
	}
}

func intPtr(value int) *int           { return &value }
func floatPtr(value float64) *float64 { return &value }
