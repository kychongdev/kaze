// Package schedule works out when a daily or weekly plan runs next.
// Cleanup and backup plans use it.
package schedule

import "time"

// How often a plan runs.
const (
	Daily  = "daily"
	Weekly = "weekly"
)

const minutesInDay = 24 * 60

// Schedule is daily, or weekly on Weekday (0 is Sunday), at Minute: the
// time of day in minutes after midnight.
type Schedule struct {
	Frequency string
	Weekday   *int
	Minute    int
}

// Check returns the schedule with Weekday cleared for a daily one, and
// says in words what is wrong with it; the words are "" when nothing is.
func Check(s Schedule) (Schedule, string) {
	switch s.Frequency {
	case Daily:
		s.Weekday = nil
	case Weekly:
		if s.Weekday == nil || *s.Weekday < 0 || *s.Weekday > 6 {
			return s, "A weekly plan needs its day of the week."
		}
	default:
		return s, "A plan runs daily or weekly."
	}

	if s.Minute < 0 || s.Minute >= minutesInDay {
		return s, "The time of day is between 00:00 and 23:59."
	}

	return s, ""
}

// Next returns when the schedule next asks for a run after now: the next
// time its time of day comes in location, on its weekday for a weekly one.
func Next(s Schedule, now time.Time, location *time.Location) time.Time {
	local := now.In(location)
	hour, minute := s.Minute/60, s.Minute%60

	for offset := range 8 {
		date := local.AddDate(0, 0, offset)
		candidate := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, location)

		if !candidate.After(now) {
			continue
		}

		if s.Frequency == Weekly && s.Weekday != nil && int(candidate.Weekday()) != *s.Weekday {
			continue
		}

		return candidate
	}

	// Not reached: within 8 days every weekday comes after now.
	return now.Add(24 * time.Hour)
}
