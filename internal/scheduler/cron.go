package scheduler

import (
	"strconv"
	"strings"
	"time"
)

// Matches reports whether a 5-field cron expression (min hour dom mon dow) matches t.
// Supports *, N, N-M, */N, N-M/N, N/N, comma lists, and JAN-DEC / SUN-SAT names.
// Dow: 0=Sunday … 6=Saturday (also 7=Sunday).
//
// Day-of-month/day-of-week follow standard cron: when both fields are
// restricted (neither is "*"), the job runs when EITHER matches. An invalid
// field anywhere makes the whole expression never match, so a typo cannot
// silently turn into a different schedule.
func Matches(expr string, t time.Time) bool {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false
	}
	minOK, minValid := matchField(fields[0], t.Minute(), 0, 59, nil)
	hourOK, hourValid := matchField(fields[1], t.Hour(), 0, 23, nil)
	domOK, domValid := matchField(fields[2], t.Day(), 1, 31, nil)
	monOK, monValid := matchField(fields[3], int(t.Month()), 1, 12, monthNames)
	dowOK, dowValid := matchField(fields[4], int(t.Weekday()), 0, 7, dowNames)
	if !minValid || !hourValid || !domValid || !monValid || !dowValid {
		return false
	}
	if !minOK || !hourOK || !monOK {
		return false
	}
	domRestricted := fields[2] != "*"
	dowRestricted := fields[4] != "*"
	if domRestricted && dowRestricted {
		return domOK || dowOK
	}
	return domOK && dowOK
}

var monthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// matchField returns (matched, valid). max is the largest accepted value;
// for day-of-week max is 7 and 7 is normalised to Sunday (0).
func matchField(field string, value, min, max int, names map[string]int) (bool, bool) {
	if field == "*" {
		return true, true
	}
	matched := false
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return false, false
		}
		ok, valid := matchPart(part, value, min, max, names)
		if !valid {
			return false, false
		}
		if ok {
			matched = true
		}
	}
	return matched, true
}

func matchPart(part string, value, min, max int, names map[string]int) (bool, bool) {
	base, step := part, 1
	hasStep := false
	if i := strings.Index(part, "/"); i >= 0 {
		base = part[:i]
		n, err := strconv.Atoi(part[i+1:])
		if err != nil || n <= 0 || base == "" {
			return false, false
		}
		step, hasStep = n, true
	}
	var lo, hi int
	switch {
	case base == "*":
		lo, hi = min, max
	case strings.Contains(base, "-"):
		ab := strings.SplitN(base, "-", 2)
		a, okA := parseCronValue(ab[0], names)
		b, okB := parseCronValue(ab[1], names)
		if !okA || !okB || a < min || b > max || a > b {
			return false, false
		}
		lo, hi = a, b
	default:
		n, ok := parseCronValue(base, names)
		if !ok || n < min || n > max {
			return false, false
		}
		lo = n
		if hasStep {
			hi = max // N/step means N-max/step
		} else {
			hi = n
		}
	}
	for v := lo; v <= hi; v += step {
		// Day-of-week 7 is Sunday. Only the dow field is called with
		// max == 7, so normalising there cannot affect other fields.
		norm := v
		if max == 7 && norm == 7 {
			norm = 0
		}
		if norm == value {
			return true, true
		}
	}
	return false, true
}

func parseCronValue(s string, names map[string]int) (int, bool) {
	if names != nil {
		if n, ok := names[strings.ToLower(s)]; ok {
			return n, true
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}
