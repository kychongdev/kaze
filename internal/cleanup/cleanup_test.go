package cleanup

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNextRun(t *testing.T) {
	t.Parallel()

	location, err := time.LoadLocation("Asia/Kuala_Lumpur")
	if err != nil {
		t.Skip("no time zone data:", err)
	}

	// Thursday 10 December 2026, 10:00 in Kuala Lumpur.
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, location)
	weekday := func(day int) *int { return &day }

	tests := []struct {
		name string
		plan PlanParams
		want time.Time
	}{
		{"later today", PlanParams{Frequency: FrequencyDaily, Minute: 3 * 60}, time.Date(2026, 12, 11, 3, 0, 0, 0, location)},
		{"tonight", PlanParams{Frequency: FrequencyDaily, Minute: 23*60 + 30}, time.Date(2026, 12, 10, 23, 30, 0, 0, location)},
		{"not the same minute again", PlanParams{Frequency: FrequencyDaily, Minute: 10 * 60}, time.Date(2026, 12, 11, 10, 0, 0, 0, location)},
		{"on Sunday", PlanParams{Frequency: FrequencyWeekly, Weekday: weekday(0), Minute: 2 * 60}, time.Date(2026, 12, 13, 2, 0, 0, 0, location)},
		{"today, later", PlanParams{Frequency: FrequencyWeekly, Weekday: weekday(4), Minute: 11 * 60}, time.Date(2026, 12, 10, 11, 0, 0, 0, location)},
		{"a week on", PlanParams{Frequency: FrequencyWeekly, Weekday: weekday(4), Minute: 9 * 60}, time.Date(2026, 12, 17, 9, 0, 0, 0, location)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assert.True(t, test.want.Equal(NextRun(test.plan, now, location)), "got %s", NextRun(test.plan, now, location))
		})
	}
}

func TestCheckPlan(t *testing.T) {
	t.Parallel()

	days := 7
	valid := PlanParams{Name: " weekly ", Frequency: FrequencyDaily, Minute: 60, ImageDays: &days, AllImages: true}

	checked, err := checkPlan(valid)
	require.NoError(t, err)
	assert.Equal(t, "weekly", checked.Name)

	nothing := valid
	nothing.ImageDays = nil
	_, err = checkPlan(nothing)
	require.ErrorIs(t, err, ErrInvalid)

	weekly := valid
	weekly.Frequency = FrequencyWeekly
	_, err = checkPlan(weekly)
	require.ErrorIs(t, err, ErrInvalid)

	late := valid
	late.Minute = 24 * 60
	_, err = checkPlan(late)
	require.ErrorIs(t, err, ErrInvalid)
}

func TestZoneName(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	singapore := time.FixedZone("SGT", 8*60*60)

	assert.Equal(t, "UTC", zoneName(time.UTC, now))
	assert.Equal(t, "SGT", zoneName(singapore, now))

	// Kaze's own zone has no name worth showing.
	assert.Regexp(t, `^UTC[+-]\d\d:\d\d$`, zoneName(time.Local, now))
}
