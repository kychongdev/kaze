package uptime

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

const (
	day   = 24 * time.Hour
	month = 30 * day
	// maxOutages and maxFailures are how many of each a check's page shows.
	maxOutages  = 50
	maxFailures = 20
)

// The periods of a check's history.
const (
	PeriodDay   = "day"
	PeriodMonth = "month"
)

// Summary is how a check did lately. A nil figure has nothing to go by.
type Summary struct {
	// Uptime24h and Uptime30d are the share of calls that succeeded, in
	// percent, over about the last day and the last 30 days.
	Uptime24h *float64
	Uptime30d *float64
	// Calls24h and Calls30d are how many calls those shares are of. A check
	// that was off, or made, during the time made fewer.
	Calls24h int
	Calls30d int
	// ResponseTime24h is the average time to answer over a day.
	ResponseTime24h *time.Duration
	// Last is the newest call.
	Last *Result
	// FailuresInRow counts the newest calls that failed, up to the first
	// success. Of a check without a state, only the calls since it was
	// changed count.
	FailuresInRow int
}

// figures adds up calls.
type figures struct {
	calls, ups, answered int64
	responseMsSum        int64
}

func (f figures) add(calls, ups, answered int32, responseMsSum int64) figures {
	return figures{
		calls:         f.calls + int64(calls),
		ups:           f.ups + int64(ups),
		answered:      f.answered + int64(answered),
		responseMsSum: f.responseMsSum + responseMsSum,
	}
}

// Result is one call.
type Result struct {
	At           time.Time
	IsUp         bool
	ResponseTime *time.Duration
	StatusCode   *int
	Error        *string
}

// Point is one step of a check's history: a call, or an hour of them.
type Point struct {
	At time.Time
	// UptimePct is 100 or 0 for one call.
	UptimePct float64
	// ResponseTime is the time to answer, or the average of the hour; nil
	// when nothing answered.
	ResponseTime *time.Duration
	// SlowestResponse is the slowest of the hour; nil for one call.
	SlowestResponse *time.Duration
}

// Outage is a time a check was down.
type Outage struct {
	StartedAt time.Time
	// EndedAt is nil while the check is down.
	EndedAt *time.Time
	Error   string
}

// Summaries returns how the checks did lately, by check: every check, or
// only checkID when it is given.
//
// The figures come from the hourly sums of the hours that are over and
// summed whole, and from the calls themselves since the start of the hour
// before this one: the sums are brought up to date every few minutes only.
// The day is the last 24 to 25 hours, as whole hours.
func (s *Service) Summaries(ctx context.Context, checkID *uuid.UUID) (map[uuid.UUID]Summary, error) {
	now := s.now()
	// cut is where the hourly sums may still be behind.
	cut := now.UTC().Truncate(time.Hour).Add(-time.Hour)

	recent, err := s.queries.ListUptimeRecentStats(ctx, store.ListUptimeRecentStatsParams{Since: cut, CheckID: checkID})
	if err != nil {
		return nil, fmt.Errorf("summing the latest uptime results: %w", err)
	}

	days, err := s.queries.ListUptimeHourStats(ctx, store.ListUptimeHourStatsParams{
		Since: cut.Add(-23 * time.Hour), Before: cut, CheckID: checkID,
	})
	if err != nil {
		return nil, fmt.Errorf("summing a day of uptime: %w", err)
	}

	months, err := s.queries.ListUptimeHourStats(ctx, store.ListUptimeHourStatsParams{
		Since: now.Add(-month), Before: cut, CheckID: checkID,
	})
	if err != nil {
		return nil, fmt.Errorf("summing a month of uptime: %w", err)
	}

	lasts, err := s.queries.ListLatestUptimeResults(ctx, checkID)
	if err != nil {
		return nil, fmt.Errorf("listing the last uptime results: %w", err)
	}

	day, monthly := map[uuid.UUID]figures{}, map[uuid.UUID]figures{}

	for _, row := range recent {
		day[row.CheckID] = day[row.CheckID].add(row.Calls, row.Ups, row.Answered, row.ResponseMsSum)
		monthly[row.CheckID] = monthly[row.CheckID].add(row.Calls, row.Ups, row.Answered, row.ResponseMsSum)
	}

	for _, row := range days {
		day[row.CheckID] = day[row.CheckID].add(row.Calls, row.Ups, row.Answered, row.ResponseMsSum)
	}

	for _, row := range months {
		monthly[row.CheckID] = monthly[row.CheckID].add(row.Calls, row.Ups, row.Answered, row.ResponseMsSum)
	}

	summaries := map[uuid.UUID]Summary{}

	for id, sum := range day {
		summary := summaries[id]
		summary.Uptime24h = share(sum.ups, sum.calls)
		summary.Calls24h = int(sum.calls)

		if sum.answered > 0 {
			summary.ResponseTime24h = new(time.Duration(sum.responseMsSum/sum.answered) * time.Millisecond)
		}

		summaries[id] = summary
	}

	for id, sum := range monthly {
		summary := summaries[id]
		summary.Uptime30d = share(sum.ups, sum.calls)
		summary.Calls30d = int(sum.calls)
		summaries[id] = summary
	}

	addLatest(summaries, lasts)

	return summaries, nil
}

// addLatest puts the last call of each check in its summary, with how many
// of its latest calls failed in a row. The rows come newest first for each
// check.
func addLatest(summaries map[uuid.UUID]Summary, lasts []store.UptimeResult) {
	isCounting := map[uuid.UUID]bool{}

	for _, row := range lasts {
		summary := summaries[row.CheckID]

		if summary.Last == nil {
			summary.Last = new(toResult(row))
			isCounting[row.CheckID] = true
		}

		if isCounting[row.CheckID] {
			if row.IsUp {
				isCounting[row.CheckID] = false
			} else {
				summary.FailuresInRow++
			}
		}

		summaries[row.CheckID] = summary
	}
}

// History returns a check's calls over a day, or its hours over 30 days.
func (s *Service) History(ctx context.Context, checkID uuid.UUID, period string) ([]Point, error) {
	now := s.now()

	if period == PeriodMonth {
		rows, err := s.queries.ListUptimeHours(ctx, store.ListUptimeHoursParams{CheckID: checkID, Since: now.Add(-month)})
		if err != nil {
			return nil, fmt.Errorf("listing uptime hours: %w", err)
		}

		points := make([]Point, 0, len(rows))
		for _, row := range rows {
			points = append(points, Point{
				At:              row.At,
				UptimePct:       *share(int64(row.Ups), int64(row.Calls)),
				ResponseTime:    millis(row.ResponseMsAvg),
				SlowestResponse: millis(row.ResponseMsMax),
			})
		}

		return points, nil
	}

	rows, err := s.queries.ListUptimeResults(ctx, store.ListUptimeResultsParams{CheckID: checkID, Since: now.Add(-day)})
	if err != nil {
		return nil, fmt.Errorf("listing uptime results: %w", err)
	}

	points := make([]Point, 0, len(rows))
	for _, row := range rows {
		point := Point{At: row.At, ResponseTime: millis(row.ResponseMs)}
		if row.IsUp {
			point.UptimePct = 100
		}

		points = append(points, point)
	}

	return points, nil
}

// Outages returns the latest times a check was down, newest first.
func (s *Service) Outages(ctx context.Context, checkID uuid.UUID) ([]Outage, error) {
	rows, err := s.queries.ListUptimeOutages(ctx, store.ListUptimeOutagesParams{CheckID: checkID, MaxRows: maxOutages})
	if err != nil {
		return nil, fmt.Errorf("listing uptime outages: %w", err)
	}

	outages := make([]Outage, 0, len(rows))
	for _, row := range rows {
		outages = append(outages, Outage{StartedAt: row.StartedAt, EndedAt: row.EndedAt, Error: row.Error})
	}

	return outages, nil
}

// Failures returns the latest calls that failed, newest first.
func (s *Service) Failures(ctx context.Context, checkID uuid.UUID) ([]Result, error) {
	rows, err := s.queries.ListUptimeFailures(ctx, store.ListUptimeFailuresParams{CheckID: checkID, MaxRows: maxFailures})
	if err != nil {
		return nil, fmt.Errorf("listing uptime failures: %w", err)
	}

	results := make([]Result, 0, len(rows))
	for _, row := range rows {
		results = append(results, toResult(row))
	}

	return results, nil
}

func toResult(row store.UptimeResult) Result {
	result := Result{
		At:           row.At,
		IsUp:         row.IsUp,
		ResponseTime: millis(row.ResponseMs),
		Error:        row.Error,
	}

	if row.StatusCode != nil {
		result.StatusCode = new(int(*row.StatusCode))
	}

	return result
}

func share(part, whole int64) *float64 {
	if whole <= 0 {
		return nil
	}

	return new(float64(part) / float64(whole) * 100)
}

func millis(value *int32) *time.Duration {
	if value == nil {
		return nil
	}

	return new(time.Duration(*value) * time.Millisecond)
}
