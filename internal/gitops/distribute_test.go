package gitops

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

// distributeCommits returns `count` commits ordered newest-first (the same
// ordering ListCommitsFromRefWithGraph produces), one hour apart.
func distributeCommits(t *testing.T, count int, start time.Time) []CommitInfo {
	t.Helper()
	commits := make([]CommitInfo, count)
	for i := 0; i < count; i++ {
		index := count - 1 - i // newest first
		suffix := fmt.Sprintf("%02d", index)
		hash := plumbing.NewHash(strings.Repeat("a", 40-len(suffix)) + suffix)
		commits[i] = CommitInfo{
			Hash:       hash,
			AuthorDate: start.Add(time.Duration(index) * time.Hour),
			Message:    "feat: thing",
			Additions:  100,
		}
	}
	return commits
}

func oldestFirstHashes(commits []CommitInfo) []string {
	hashes := make([]string, 0, len(commits))
	for i := len(commits) - 1; i >= 0; i-- {
		hashes = append(hashes, commits[i].Hash.String())
	}
	return hashes
}

func TestDistributeSpreadsAcrossBusinessDays(t *testing.T) {
	start := time.Date(2024, 3, 4, 10, 0, 0, 0, time.UTC) // Monday
	commits := distributeCommits(t, 6, start)
	hashes := oldestFirstHashes(commits)

	dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:        2,
		PerDayHours: 6,
		TotalHours:  12,
	})
	if err != nil {
		t.Fatalf("distribute: %v", err)
	}
	if len(dates) != 6 {
		t.Fatalf("dates = %d entries, want 6", len(dates))
	}

	var previous time.Time
	for i, hash := range hashes {
		date := dates[hash]
		if date.Weekday() == time.Saturday || date.Weekday() == time.Sunday {
			t.Fatalf("commit %d landed on weekend %s", i, date)
		}
		hour := float64(date.Hour()) + float64(date.Minute())/60
		if hour < 9 || hour > 15.01 {
			t.Fatalf("commit %d at %s outside the two 6h windows (09-15)", i, date)
		}
		if i > 0 && date.Before(previous) {
			t.Fatalf("commit %d broke monotonicity: %s before %s", i, date, previous)
		}
		previous = date
	}

	first := dates[hashes[0]]
	last := dates[hashes[len(hashes)-1]]
	if first.Day() == last.Day() && first.Month() == last.Month() {
		t.Fatalf("expected spread across days, all near %s", first)
	}
}

func TestDistributeSkipsWeekend(t *testing.T) {
	est := time.FixedZone("EST", -5*60*60)
	friday := time.Date(2024, 3, 8, 9, 0, 0, 0, est)
	commits := distributeCommits(t, 4, friday)
	hashes := oldestFirstHashes(commits)

	dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:        2,
		PerDayHours: 2,
		TotalHours:  4,
		Location:    est,
	})
	if err != nil {
		t.Fatalf("distribute: %v", err)
	}
	for hash, date := range dates {
		local := date.In(est)
		if local.Weekday() == time.Saturday || local.Weekday() == time.Sunday {
			t.Fatalf("commit %s scheduled on weekend %s local", hash[:7], local)
		}
	}
	secondDay := dates[hashes[2]].In(est)
	if secondDay.Weekday() != time.Monday {
		t.Fatalf("third commit should land Monday after Friday's window, got %s local", secondDay)
	}
}

func TestDistributeRejectsCapacityOverflow(t *testing.T) {
	start := time.Date(2024, 3, 4, 10, 0, 0, 0, time.UTC)
	commits := distributeCommits(t, 3, start)
	hashes := oldestFirstHashes(commits)

	_, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:        1,
		PerDayHours: 6,
		TotalHours:  10,
	})
	if err == nil {
		t.Fatalf("expected capacity error for 10h in a 6h day")
	}
	if !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("error should mention capacity: %v", err)
	}
}

// Effort crossing a window boundary must carry into the next working window
// rather than be silently dropped: 5h across three equal-weight commits in
// 2h windows means ~100m each, so the middle commit finishes Monday morning.
func TestDistributeCarriesEffortAcrossWindows(t *testing.T) {
	est := time.FixedZone("EST", -5*60*60)
	friday := time.Date(2024, 3, 8, 9, 0, 0, 0, est)
	commits := distributeCommits(t, 3, friday)
	hashes := oldestFirstHashes(commits)

	dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:        3,
		PerDayHours: 2,
		TotalHours:  5,
		Location:    est,
	})
	if err != nil {
		t.Fatalf("distribute: %v", err)
	}
	first := dates[hashes[0]]  // Fri ~09:00-10:40
	second := dates[hashes[1]] // carries past Fri 11:00 into Monday
	third := dates[hashes[2]]

	if first.In(est).Weekday() != time.Friday {
		t.Fatalf("first commit = %s local, want Friday", first.In(est))
	}
	secondLocal := second.In(est)
	if secondLocal.Weekday() != time.Monday || secondLocal.Hour() < 9 || secondLocal.Hour() > 11 {
		t.Fatalf("second commit = %s local, want Monday inside working window (carry-over)", secondLocal)
	}
	if third.Before(second) {
		t.Fatalf("third commit %s broke monotonicity vs %s", third, second)
	}
}

// YYYY-MM-DD start_date is a nominal calendar date: it must not shift a day
// earlier on machines west of UTC.
func TestDistributeStartDateStableAcrossTimezones(t *testing.T) {
	est := time.FixedZone("EST", -5*60*60)
	wednesday := time.Date(2024, 7, 10, 0, 0, 0, 0, time.UTC) // nominal 2024-07-10

	commits := distributeCommits(t, 2, wednesday)
	hashes := oldestFirstHashes(commits)

	dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:       1,
		TotalHours: 2,
		StartDate:  &wednesday,
		Location:   est,
	})
	if err != nil {
		t.Fatalf("distribute: %v", err)
	}
	local := dates[hashes[0]].In(est)
	if local.Weekday() != time.Wednesday || local.Day() != 10 {
		t.Fatalf("first commit = %s local, want Wednesday Jul 10 in EST", local)
	}
	if local.Hour() < 9 || local.Hour() >= 17 {
		t.Fatalf("first commit = %s local, want it inside the EST working window", local)
	}
}

// Windows are anchored to local wall-clock 09:00; a DST transition inside the
// schedule must not break monotonicity or window bounds.
func TestDistributeAcrossDSTTransition(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	// Sat Mar 9 → Mon Mar 11 crosses the US spring-forward on 2024-03-10.
	saturday := time.Date(2024, 3, 9, 9, 0, 0, 0, loc)
	commits := distributeCommits(t, 3, saturday)
	hashes := oldestFirstHashes(commits)

	dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:        2,
		PerDayHours: 4,
		TotalHours:  6,
		Location:    loc,
	})
	if err != nil {
		t.Fatalf("distribute: %v", err)
	}

	var previous time.Time
	for i, hash := range hashes {
		date := dates[hash].In(loc)
		if date.Weekday() == time.Sunday {
			t.Fatalf("commit %d scheduled on Sunday %s", i, date)
		}
		hour := float64(date.Hour()) + float64(date.Minute())/60
		if hour < 9 || hour > 13.01 {
			t.Fatalf("commit %d at %s outside 09:00-13:00 window", i, date)
		}
		if i > 0 && date.Before(previous) {
			t.Fatalf("commit %d broke monotonicity across DST", i)
		}
		previous = date
	}
}

func TestDistributeHonorsStartDate(t *testing.T) {
	old := time.Date(2023, 12, 1, 9, 0, 0, 0, time.UTC)
	commits := distributeCommits(t, 2, old)
	hashes := oldestFirstHashes(commits)
	startDate := time.Date(2024, 7, 1, 0, 0, 0, 0, time.UTC) // Monday

	dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:       1,
		TotalHours: 4,
		StartDate:  &startDate,
	})
	if err != nil {
		t.Fatalf("distribute: %v", err)
	}
	first := dates[hashes[0]]
	second := dates[hashes[1]]
	if first.Month() != time.July || first.Year() != 2024 {
		t.Fatalf("first commit = %s, want July 2024", first)
	}
	// Equal weights split 4h into 2h+2h; timestamps mark finished effort.
	if first.Hour() != 11 || second.Hour() != 13 {
		t.Fatalf("dates = %s, %s; want 11:00 and 13:00 inside the 09:00 window", first, second)
	}
}

func TestDistributeSpanMatchesTotalHours(t *testing.T) {
	start := time.Date(2024, 3, 4, 10, 0, 0, 0, time.UTC)
	commits := distributeCommits(t, 5, start)
	hashes := oldestFirstHashes(commits)

	dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{
		Days:        1,
		PerDayHours: 8,
		TotalHours:  7,
	})
	if err != nil {
		t.Fatalf("distribute: %v", err)
	}
	windowStart := time.Date(
		dates[hashes[0]].Year(), dates[hashes[0]].Month(), dates[hashes[0]].Day(),
		9, 0, 0, 0, dates[hashes[0]].Location(),
	)
	spent := dates[hashes[len(hashes)-1]].Sub(windowStart)
	want := 7 * time.Hour
	if spent < want-time.Minute || spent > want+time.Minute {
		t.Fatalf("total span = %s, want ~%s", spent, want)
	}
}

// Long working days end by midnight instead of spilling into the next day,
// which used to skip that day and stamp Saturdays for Friday's work.
func TestDistributeLongDaysStayOnTheirDay(t *testing.T) {
	friday := time.Date(2024, 3, 8, 10, 0, 0, 0, time.FixedZone("", 2*60*60))
	for _, perDay := range []float64{16, 20, 24} {
		commits := distributeCommits(t, 6, friday)
		hashes := oldestFirstHashes(commits)
		dates, err := DistributeCommitDates(commits, hashes, DistributeSchedule{Days: 3, PerDayHours: perDay, TotalHours: 3 * perDay})
		if err != nil {
			t.Fatalf("per_day %v: %v", perDay, err)
		}
		days := map[string]bool{}
		for i, hash := range hashes {
			date := dates[hash]
			if date.Weekday() == time.Saturday || date.Weekday() == time.Sunday {
				t.Fatalf("per_day %v: commit %d on %s", perDay, i, date.Format(time.RFC3339))
			}
			if _, offset := date.Zone(); offset != 2*60*60 {
				t.Fatalf("per_day %v: commit %d moved to zone offset %d, want the commits' +0200", perDay, i, offset)
			}
			days[date.Format("2006-01-02")] = true
		}
		if !days["2024-03-08"] || !days["2024-03-11"] || !days["2024-03-12"] || len(days) != 3 {
			t.Fatalf("per_day %v: days used = %v, want Fri 8, Mon 11 and Tue 12", perDay, days)
		}
	}
}
