package backup

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestKeep(t *testing.T) {
	t.Parallel()

	// One backup a day at 02:00 for 70 days, newest first, from Thursday
	// 2026-12-10.
	newest := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)

	var times []time.Time
	for day := range 70 {
		times = append(times, newest.AddDate(0, 0, -day))
	}

	keptDays := func(kept []bool) []string {
		var days []string

		for i, isKept := range kept {
			if isKept {
				days = append(days, times[i].Format("01-02"))
			}
		}

		return days
	}

	t.Run("daily only", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, []string{"12-10", "12-09", "12-08"}, keptDays(Keep(times, 3, 0, 0, time.UTC)))
	})

	t.Run("weekly keeps the newest of each week", func(t *testing.T) {
		t.Parallel()

		// Weeks start on Monday: 12-07, 11-30, 11-23.
		assert.Equal(t, []string{"12-10", "12-06", "11-29"}, keptDays(Keep(times, 0, 3, 0, time.UTC)))
	})

	t.Run("monthly", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, []string{"12-10", "11-30", "10-31"}, keptDays(Keep(times, 0, 0, 3, time.UTC)))
	})

	t.Run("together", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t,
			[]string{"12-10", "12-09", "12-06", "11-30", "11-29", "10-31"},
			keptDays(Keep(times, 2, 3, 3, time.UTC)))
	})

	t.Run("two backups on one day keep the newer", func(t *testing.T) {
		t.Parallel()

		twice := []time.Time{newest.Add(time.Hour), newest, newest.AddDate(0, 0, -1)}
		assert.Equal(t, []bool{true, false, true}, Keep(twice, 2, 0, 0, time.UTC))
	})

	t.Run("the newest is always kept", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, []bool{true}, Keep(times[:1], 0, 0, 0, time.UTC))
	})
}
