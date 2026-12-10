package backup

import (
	"fmt"
	"time"
)

// Keep says which backups a plan keeps. times are when the backups were
// made, newest first. A backup is kept when it is the newest of one of the
// last daily days that have a backup, of one of the last weekly ISO weeks,
// or of one of the last monthly months, in location. The newest backup is
// always kept.
func Keep(times []time.Time, daily, weekly, monthly int, location *time.Location) []bool {
	kept := make([]bool, len(times))

	days := periods{limit: daily, seen: map[string]bool{}}
	weeks := periods{limit: weekly, seen: map[string]bool{}}
	months := periods{limit: monthly, seen: map[string]bool{}}

	for i, at := range times {
		local := at.In(location)
		year, week := local.ISOWeek()

		// Each rule looks at every backup, so one backup may count for a
		// day, a week and a month at once.
		byDay := days.take(local.Format(time.DateOnly))
		byWeek := weeks.take(fmt.Sprintf("%d-W%02d", year, week))
		byMonth := months.take(local.Format("2006-01"))

		kept[i] = i == 0 || byDay || byWeek || byMonth
	}

	return kept
}

// periods counts the periods that have had their newest backup kept.
type periods struct {
	limit int
	seen  map[string]bool
}

// take reports whether the backup is the newest of its period and the
// period is one of the last limit periods.
func (p *periods) take(period string) bool {
	if p.seen[period] || len(p.seen) >= p.limit {
		return false
	}

	p.seen[period] = true

	return true
}
