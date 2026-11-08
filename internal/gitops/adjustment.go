package gitops

import (
	"strconv"
	"strings"
	"time"
)

// ParseAdjustment reads a signed duration the way plans and the TUI accept
// it: one or more terms such as +2h, -30m or 1d, each an optional sign, a
// whole number and a unit (s, m, h, d or w, or their long forms), summed, as
// in "1h - 30m + 15sec".
func ParseAdjustment(adjustment string) (time.Duration, bool) {
	adj := strings.TrimSpace(adjustment)
	if adj == "" {
		return 0, false
	}

	var total time.Duration
	i := 0
	for i < len(adj) {
		for i < len(adj) && adj[i] == ' ' {
			i++
		}
		if i >= len(adj) {
			break
		}

		sign := int64(1)
		if adj[i] == '-' {
			sign = -1
			i++
		} else if adj[i] == '+' {
			i++
		}
		for i < len(adj) && adj[i] == ' ' {
			i++
		}

		amountStart := i
		for i < len(adj) && adj[i] >= '0' && adj[i] <= '9' {
			i++
		}
		if amountStart == i {
			return 0, false
		}
		amount, err := strconv.ParseInt(adj[amountStart:i], 10, 64)
		if err != nil {
			return 0, false
		}

		unitStart := i
		for i < len(adj) && ((adj[i] >= 'a' && adj[i] <= 'z') || (adj[i] >= 'A' && adj[i] <= 'Z')) {
			i++
		}
		if unitStart == i {
			return 0, false
		}
		unit := strings.ToLower(adj[unitStart:i])
		unitDuration, ok := adjustmentUnit(unit)
		if !ok {
			return 0, false
		}
		total += time.Duration(sign*amount) * unitDuration

		for i < len(adj) && adj[i] == ' ' {
			i++
		}
		if i < len(adj) && adj[i] != '+' && adj[i] != '-' && (adj[i] < '0' || adj[i] > '9') {
			return 0, false
		}
	}
	return total, true
}

func adjustmentUnit(unit string) (time.Duration, bool) {
	switch unit {
	case "s", "sec", "second", "seconds":
		return time.Second, true
	case "m", "min", "minute", "minutes":
		return time.Minute, true
	case "h", "hour", "hours":
		return time.Hour, true
	case "d", "day", "days":
		return 24 * time.Hour, true
	case "w", "week", "weeks":
		return 7 * 24 * time.Hour, true
	default:
		return 0, false
	}
}
