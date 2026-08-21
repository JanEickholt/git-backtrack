package gitops

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrScheduleCapacityExceeded is returned when total_hours exceeds the
// schedule's day x per-day-hour capacity.
var ErrScheduleCapacityExceeded = errors.New("schedule capacity exceeded")

const distributeDayStartHour = 9

// DistributeSchedule constrains how selected commits are spread over
// business days: total effort hours are allocated across commits by weight
// and placed sequentially inside per-day working windows, skipping weekends.
type DistributeSchedule struct {
	Days        int
	PerDayHours float64
	TotalHours  float64
	StartDate   *time.Time
	Location    *time.Location
}

// DistributeCommitDates assigns each selected commit an author date by filling
// business-day working windows sequentially. Commits are processed oldest to
// newest (the commits slice is newest-first), so resulting dates are monotonic
// by construction. Returns an error when requested hours exceed capacity.
func DistributeCommitDates(
	commits []CommitInfo,
	selectedHashes []string,
	schedule DistributeSchedule,
) (map[string]time.Time, error) {
	if len(selectedHashes) == 0 {
		return nil, fmt.Errorf("distribute requires at least one commit")
	}
	if schedule.Days < 1 {
		return nil, fmt.Errorf("distribute requires at least one day")
	}
	if schedule.TotalHours <= 0 {
		return nil, fmt.Errorf("total_hours must be positive")
	}
	perDay := schedule.PerDayHours
	if perDay <= 0 {
		perDay = defaultDistributePerDayHours
	}
	if perDay > MaxDistributePerDayHours {
		return nil, fmt.Errorf("per_day_hours cannot exceed %v", MaxDistributePerDayHours)
	}
	capacity := float64(schedule.Days) * perDay
	if schedule.TotalHours > capacity+1e-9 {
		return nil, fmt.Errorf("%w: total_hours %v exceeds %.2f (%d days x %g h/day)", ErrScheduleCapacityExceeded, schedule.TotalHours, capacity, schedule.Days, perDay)
	}

	selected := make(map[string]bool, len(selectedHashes))
	for _, hash := range selectedHashes {
		selected[strings.ToLower(hash)] = true
	}
	var ordered []CommitInfo // oldest first
	for i := len(commits) - 1; i >= 0; i-- {
		if selected[commits[i].Hash.String()] {
			ordered = append(ordered, commits[i])
		}
	}
	if len(ordered) != len(selectedHashes) {
		return nil, fmt.Errorf("some selected hashes were not found in the commit list")
	}

	loc := schedule.Location
	if loc == nil {
		loc = time.Local
	}
	windowLen := time.Duration(perDay * float64(time.Hour))
	durations := allocateDurations(ordered, schedule.TotalHours)

	result := make(map[string]time.Time, len(ordered))
	cursor := firstBusinessWindow(scheduleStart(ordered[0], schedule.StartDate, loc), loc)
	windowEnd := cursor.Add(windowLen)

	// Sequential fill with carry-over: effort crossing a window boundary
	// resumes at the next working window, so realized effort sums to
	// total_hours exactly and timestamps stay monotonic.
	for i, commit := range ordered {
		remaining := durations[i]
		for remaining > 0 {
			if !cursor.Before(windowEnd) {
				cursor = nextBusinessWindow(windowEnd, loc)
				windowEnd = cursor.Add(windowLen)
				continue
			}
			available := windowEnd.Sub(cursor)
			take := available
			if remaining < take {
				take = remaining
			}
			cursor = cursor.Add(take)
			remaining -= take
		}
		result[commit.Hash.String()] = cursor
	}
	return result, nil
}

const (
	defaultDistributePerDayHours = 8.0
	// MaxDistributePerDayHours bounds per-day windows; the tool layer
	// validates against it before constructing a schedule.
	MaxDistributePerDayHours = 24.0
)

// allocateDurations splits totalHours across commits proportionally to
// SmartCommitWeight, assigning the numeric residue to the last commit so the
// sum matches exactly.
func allocateDurations(ordered []CommitInfo, totalHours float64) []time.Duration {
	durations := make([]time.Duration, len(ordered))
	if len(ordered) == 0 {
		return durations
	}
	totalWeight := 0.0
	weights := make([]float64, len(ordered))
	for i, commit := range ordered {
		weights[i] = SmartCommitWeight(commit)
		totalWeight += weights[i]
	}
	target := time.Duration(totalHours * float64(time.Hour))
	if totalWeight <= 0 {
		even := target / time.Duration(len(ordered))
		for i := range durations {
			durations[i] = even
		}
		return durations
	}
	var assigned time.Duration
	for i, weight := range weights {
		durations[i] = time.Duration(float64(target) * weight / totalWeight)
		assigned += durations[i]
	}
	if residue := target - assigned; residue != 0 {
		durations[len(durations)-1] += residue
	}
	return durations
}

func scheduleStart(oldest CommitInfo, startDate *time.Time, loc *time.Location) time.Time {
	if startDate != nil {
		// YYYY-MM-DD strings are nominal calendar dates: take components in
		// UTC so the requested day is stable regardless of machine timezone.
		utc := startDate.UTC()
		return time.Date(utc.Year(), utc.Month(), utc.Day(), distributeDayStartHour, 0, 0, 0, loc)
	}
	local := oldest.AuthorDate.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), distributeDayStartHour, 0, 0, 0, loc)
}

// firstBusinessWindow returns 09:00 on the first non-weekend day on or after
// the given instant's local date.
func firstBusinessWindow(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	for local.Weekday() == time.Saturday || local.Weekday() == time.Sunday {
		local = time.Date(local.Year(), local.Month(), local.Day()+1, distributeDayStartHour, 0, 0, 0, loc)
	}
	return time.Date(local.Year(), local.Month(), local.Day(), distributeDayStartHour, 0, 0, 0, loc)
}

// nextBusinessWindow returns 09:00 on the first non-weekend day strictly after
// the given instant's local date.
func nextBusinessWindow(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc).AddDate(0, 0, 1)
	return firstBusinessWindow(local, loc)
}
