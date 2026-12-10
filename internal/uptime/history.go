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
	// percent.
	Uptime24h *float64
	Uptime30d *float64
	// ResponseTime24h is the average time to answer over a day.
	ResponseTime24h *time.Duration
	// Last is the newest call.
	Last *Result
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

// Summaries returns how every check did lately, by check.
func (s *Service) Summaries(ctx context.Context) (map[uuid.UUID]Summary, error) {
	now := s.now()

	days, err := s.queries.ListUptimeDayStats(ctx, now.Add(-day))
	if err != nil {
		return nil, fmt.Errorf("summing a day of uptime: %w", err)
	}

	months, err := s.queries.ListUptimeMonthStats(ctx, now.Add(-month))
	if err != nil {
		return nil, fmt.Errorf("summing a month of uptime: %w", err)
	}

	lasts, err := s.queries.ListLastUptimeResults(ctx, now.Add(-day))
	if err != nil {
		return nil, fmt.Errorf("listing the last uptime results: %w", err)
	}

	summaries := map[uuid.UUID]Summary{}

	for _, row := range days {
		summary := summaries[row.CheckID]
		summary.Uptime24h = share(row.Ups, row.Calls)

		if row.Answered > 0 {
			summary.ResponseTime24h = new(time.Duration(row.ResponseMsSum/int64(row.Answered)) * time.Millisecond)
		}

		summaries[row.CheckID] = summary
	}

	for _, row := range months {
		summary := summaries[row.CheckID]
		summary.Uptime30d = share(row.Ups, row.Calls)
		summaries[row.CheckID] = summary
	}

	for _, row := range lasts {
		summary := summaries[row.CheckID]
		summary.Last = new(toResult(row))
		summaries[row.CheckID] = summary
	}

	return summaries, nil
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
				UptimePct:       *share(row.Ups, row.Calls),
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

func share(part, whole int32) *float64 {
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
