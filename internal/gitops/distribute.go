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
		// The oldest selected commit's zone: the commits keep their offset
		// and the plan comes out the same on every machine.
		loc = ordered[0].AuthorDate.Location()
	}
	windowLen := time.Duration(perDay * float64(time.Hour))
	// Working days start at 09:00, or early enough to end by midnight, so no
	// window spills into the next day.
	dayStart := min(distributeDayStartHour*time.Hour, 24*time.Hour-windowLen)
	durations := allocateDurations(ordered, schedule.TotalHours)

	// Wall-clock times, so a daylight saving change does not shift a day.
	onDay := func(day time.Time, sinceMidnight time.Duration) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, int(sinceMidnight/time.Second), 0, loc)
	}

	result := make(map[string]time.Time, len(ordered))
	day := businessDayOnOrAfter(scheduleStartDay(ordered[0], schedule.StartDate, loc))
	cursor := onDay(day, dayStart)
	windowEnd := cursor.Add(windowLen)

	// Sequential fill with carry-over: effort crossing a window boundary
	// resumes at the next working window, so realized effort sums to
	// total_hours exactly and timestamps stay monotonic.
	for i, commit := range ordered {
		remaining := durations[i]
		for remaining > 0 {
			if !cursor.Before(windowEnd) {
				day = businessDayOnOrAfter(day.AddDate(0, 0, 1))
				cursor = onDay(day, dayStart)
				windowEnd = cursor.Add(windowLen)
				continue
			}
			take := min(windowEnd.Sub(cursor), remaining)
			cursor = cursor.Add(take)
			remaining -= take
		}
		// Work that fills a day up to midnight is stamped on that day.
		stamp := cursor
		if lastSecond := onDay(day, 24*time.Hour-time.Second); stamp.After(lastSecond) {
			stamp = lastSecond
		}
		result[commit.Hash.String()] = stamp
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

// scheduleStartDay is midnight, in loc, of the day the schedule starts: the
// requested start date, else the oldest commit's day.
func scheduleStartDay(oldest CommitInfo, startDate *time.Time, loc *time.Location) time.Time {
	if startDate != nil {
		// YYYY-MM-DD strings are nominal calendar dates: take components in
		// UTC so the requested day is stable regardless of machine timezone.
		utc := startDate.UTC()
		return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, loc)
	}
	local := oldest.AuthorDate.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
}

// businessDayOnOrAfter returns day, a midnight, or the Monday after it when
// it falls on a weekend.
func businessDayOnOrAfter(day time.Time) time.Time {
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, 1)
	}
	return day
}
