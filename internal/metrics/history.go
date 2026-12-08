package metrics

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

// Limits of a history request. Each keeps the answer to a few thousand
// points per series: 2 hours of 5-second samples, 3 days of minutes, and
// 400 days of hours.
const (
	maxRawSpan    = 2 * time.Hour
	maxMinuteSpan = 3 * 24 * time.Hour
	maxSpan       = 400 * 24 * time.Hour
)

// ErrBadRange is returned by History for a range that ends before it
// starts or is longer than 400 days.
var ErrBadRange = errors.New("metrics: bad time range")

// Resolution says which table a history was read from.
type Resolution string

// The resolutions.
const (
	// ResolutionRaw is every sample, 5 seconds apart.
	ResolutionRaw Resolution = "raw"
	// ResolutionMinute is the average and maximum of each minute.
	ResolutionMinute Resolution = "minute"
	// ResolutionHour is the average and maximum of each hour.
	ResolutionHour Resolution = "hour"
)

// History is a server's metrics over a time range. For raw samples the
// maximum of a point is the point itself.
type History struct {
	Resolution Resolution
	From       time.Time
	To         time.Time
	Host       []HostPoint
	// Disks has one series per mount point, by mount point.
	Disks []DiskSeries
	// Nets has one series per network interface, by name.
	Nets []NetSeries
}

// HostPoint is the host's state at one point of a history. At is the
// sample's time, or the start of its minute or hour.
type HostPoint struct {
	At          time.Time
	CPUPercent  float64
	CPUMax      float64
	Load1       float64
	Load1Max    float64
	Load5       float64
	Load15      float64
	MemUsed     int64
	MemUsedMax  int64
	MemTotal    int64
	SwapUsed    int64
	SwapUsedMax int64
	SwapTotal   int64
}

// DiskSeries is the use of one mounted file system over time.
type DiskSeries struct {
	Mount  string
	Points []DiskPoint
}

// DiskPoint is the use of a file system at one point of a history.
type DiskPoint struct {
	At      time.Time
	Used    int64
	UsedMax int64
	Total   int64
}

// NetSeries is the traffic of one network interface over time.
type NetSeries struct {
	Iface  string
	Points []NetPoint
}

// NetPoint is the traffic of an interface at one point of a history, in
// bytes per second.
type NetPoint struct {
	At       time.Time
	RxBps    int64
	RxBpsMax int64
	TxBps    int64
	TxBpsMax int64
}

// pickResolution chooses the finest table that holds the whole range and
// still answers with a few thousand points.
func (s *Service) pickResolution(from, to, now time.Time) Resolution {
	span := to.Sub(from)
	age := now.Sub(from)

	switch {
	case span <= maxRawSpan && age <= s.retention.Raw:
		return ResolutionRaw
	case span <= maxMinuteSpan && age <= s.retention.Minutes:
		return ResolutionMinute
	default:
		return ResolutionHour
	}
}

// History returns a server's metrics in [from, to), oldest first. The
// resolution is picked from the length of the range and how far back it
// starts.
func (s *Service) History(ctx context.Context, serverID uuid.UUID, from, to time.Time) (History, error) {
	if !from.Before(to) || to.Sub(from) > maxSpan {
		return History{}, ErrBadRange
	}

	history := History{Resolution: s.pickResolution(from, to, s.now()), From: from, To: to}

	var err error

	switch history.Resolution {
	case ResolutionRaw:
		err = s.readRaw(ctx, serverID, &history)
	case ResolutionMinute:
		err = s.readMinutes(ctx, serverID, &history)
	case ResolutionHour:
		err = s.readHours(ctx, serverID, &history)
	}

	if err != nil {
		return History{}, err
	}

	return history, nil
}

func (s *Service) readRaw(ctx context.Context, serverID uuid.UUID, history *History) error {
	params := store.ListHostSamplesParams{ServerID: serverID, FromAt: history.From, ToAt: history.To}

	host, err := s.queries.ListHostSamples(ctx, params)
	if err != nil {
		return fmt.Errorf("reading host samples: %w", err)
	}

	history.Host = make([]HostPoint, 0, len(host))
	for _, row := range host {
		history.Host = append(history.Host, HostPoint{
			At:         row.At,
			CPUPercent: float64(row.CpuPct), CPUMax: float64(row.CpuPct),
			Load1: float64(row.Load1), Load1Max: float64(row.Load1),
			Load5: float64(row.Load5), Load15: float64(row.Load15),
			MemUsed: row.MemUsed, MemUsedMax: row.MemUsed, MemTotal: row.MemTotal,
			SwapUsed: row.SwapUsed, SwapUsedMax: row.SwapUsed, SwapTotal: row.SwapTotal,
		})
	}

	disks, err := s.queries.ListDiskSamples(ctx, store.ListDiskSamplesParams(params))
	if err != nil {
		return fmt.Errorf("reading disk samples: %w", err)
	}

	history.Disks = groupDisks(disks, func(row store.MetricDisk) (string, DiskPoint) {
		return row.Mount, DiskPoint{At: row.At, Used: row.Used, UsedMax: row.Used, Total: row.Total}
	})

	nets, err := s.queries.ListNetSamples(ctx, store.ListNetSamplesParams(params))
	if err != nil {
		return fmt.Errorf("reading network samples: %w", err)
	}

	history.Nets = groupNets(nets, func(row store.MetricNet) (string, NetPoint) {
		return row.Iface, NetPoint{At: row.At, RxBps: row.RxBps, RxBpsMax: row.RxBps, TxBps: row.TxBps, TxBpsMax: row.TxBps}
	})

	return nil
}

func (s *Service) readMinutes(ctx context.Context, serverID uuid.UUID, history *History) error {
	params := store.ListHostMinutesParams{ServerID: serverID, FromAt: history.From, ToAt: history.To}

	host, err := s.queries.ListHostMinutes(ctx, params)
	if err != nil {
		return fmt.Errorf("reading host minutes: %w", err)
	}

	history.Host = make([]HostPoint, 0, len(host))
	for _, row := range host {
		history.Host = append(history.Host, hostRollup(store.MetricHost1h(row)))
	}

	disks, err := s.queries.ListDiskMinutes(ctx, store.ListDiskMinutesParams(params))
	if err != nil {
		return fmt.Errorf("reading disk minutes: %w", err)
	}

	history.Disks = groupDisks(disks, func(row store.MetricDisk1m) (string, DiskPoint) {
		return row.Mount, DiskPoint{At: row.At, Used: row.UsedAvg, UsedMax: row.UsedMax, Total: row.Total}
	})

	nets, err := s.queries.ListNetMinutes(ctx, store.ListNetMinutesParams(params))
	if err != nil {
		return fmt.Errorf("reading network minutes: %w", err)
	}

	history.Nets = groupNets(nets, func(row store.MetricNet1m) (string, NetPoint) {
		return netRollup(store.MetricNet1h(row))
	})

	return nil
}

func (s *Service) readHours(ctx context.Context, serverID uuid.UUID, history *History) error {
	params := store.ListHostHoursParams{ServerID: serverID, FromAt: history.From, ToAt: history.To}

	host, err := s.queries.ListHostHours(ctx, params)
	if err != nil {
		return fmt.Errorf("reading host hours: %w", err)
	}

	history.Host = make([]HostPoint, 0, len(host))
	for _, row := range host {
		history.Host = append(history.Host, hostRollup(row))
	}

	disks, err := s.queries.ListDiskHours(ctx, store.ListDiskHoursParams(params))
	if err != nil {
		return fmt.Errorf("reading disk hours: %w", err)
	}

	history.Disks = groupDisks(disks, func(row store.MetricDisk1h) (string, DiskPoint) {
		return row.Mount, DiskPoint{At: row.At, Used: row.UsedAvg, UsedMax: row.UsedMax, Total: row.Total}
	})

	nets, err := s.queries.ListNetHours(ctx, store.ListNetHoursParams(params))
	if err != nil {
		return fmt.Errorf("reading network hours: %w", err)
	}

	history.Nets = groupNets(nets, netRollup)

	return nil
}

// hostRollup reads a minute or hour row; both have the same columns.
func hostRollup(row store.MetricHost1h) HostPoint {
	return HostPoint{
		At:         row.At,
		CPUPercent: float64(row.CpuPctAvg), CPUMax: float64(row.CpuPctMax),
		Load1: float64(row.Load1Avg), Load1Max: float64(row.Load1Max),
		Load5: float64(row.Load5Avg), Load15: float64(row.Load15Avg),
		MemUsed: row.MemUsedAvg, MemUsedMax: row.MemUsedMax, MemTotal: row.MemTotal,
		SwapUsed: row.SwapUsedAvg, SwapUsedMax: row.SwapUsedMax, SwapTotal: row.SwapTotal,
	}
}

func netRollup(row store.MetricNet1h) (string, NetPoint) {
	return row.Iface, NetPoint{
		At:    row.At,
		RxBps: row.RxBpsAvg, RxBpsMax: row.RxBpsMax,
		TxBps: row.TxBpsAvg, TxBpsMax: row.TxBpsMax,
	}
}

// groupDisks turns rows ordered by mount and time into one series per
// mount.
func groupDisks[Row any](rows []Row, read func(Row) (string, DiskPoint)) []DiskSeries {
	series := []DiskSeries{}

	for _, row := range rows {
		mount, point := read(row)

		if len(series) == 0 || series[len(series)-1].Mount != mount {
			series = append(series, DiskSeries{Mount: mount})
		}

		last := &series[len(series)-1]
		last.Points = append(last.Points, point)
	}

	return series
}

// groupNets turns rows ordered by interface and time into one series per
// interface.
func groupNets[Row any](rows []Row, read func(Row) (string, NetPoint)) []NetSeries {
	series := []NetSeries{}

	for _, row := range rows {
		iface, point := read(row)

		if len(series) == 0 || series[len(series)-1].Iface != iface {
			series = append(series, NetSeries{Iface: iface})
		}

		last := &series[len(series)-1]
		last.Points = append(last.Points, point)
	}

	return series
}
