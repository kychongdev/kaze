package api

import (
	"context"
	"time"

	"github.com/kychongdev/kaze/internal/clamp"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/metrics"
)

const (
	// defaultMetricsRange is the history sent when the request names no
	// range.
	defaultMetricsRange = time.Hour
	// overviewMaxAge leaves servers out of the overview whose newest sample
	// is older than this: their agent is gone.
	overviewMaxAge = 10 * time.Minute

	eventSample = "sample"
)

// GetServerMetrics returns a server's metrics over a time range.
func (s *Server) GetServerMetrics(
	ctx context.Context,
	request openapi.GetServerMetricsRequestObject,
) (openapi.GetServerMetricsResponseObject, error) {
	to := s.now()
	if request.Params.To != nil {
		to = *request.Params.To
	}

	from := to.Add(-defaultMetricsRange)
	if request.Params.From != nil {
		from = *request.Params.From
	}

	history, err := s.metrics.History(ctx, serverFrom(ctx).ID, from, to)
	if err != nil {
		return nil, err
	}

	return openapi.GetServerMetrics200JSONResponse(toAPIHistory(history)), nil
}

// StreamServerMetrics sends a server's samples as they arrive, after the
// ones Kaze holds from the last minutes.
func (s *Server) StreamServerMetrics(
	ctx context.Context,
	_ openapi.StreamServerMetricsRequestObject,
) (openapi.StreamServerMetricsResponseObject, error) {
	serverID := serverFrom(ctx).ID

	return s.stream(ctx, func(send sendFunc) error {
		recent, samples, stop := s.metrics.Watch(serverID)
		defer stop()

		for _, sample := range recent {
			if err := send(eventSample, toAPISample(sample)); err != nil {
				return err
			}
		}

		for {
			select {
			case <-ctx.Done():
				return nil
			case sample := <-samples:
				if err := send(eventSample, toAPISample(sample)); err != nil {
					return err
				}
			}
		}
	}), nil
}

// GetMetricsOverview returns the newest sample of every server the user may
// see metrics of.
func (s *Server) GetMetricsOverview(
	ctx context.Context,
	_ openapi.GetMetricsOverviewRequestObject,
) (openapi.GetMetricsOverviewResponseObject, error) {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.MetricsView)
	if err != nil {
		return nil, err
	}

	servers, err := s.fleet.ListServers(ctx, scope)
	if err != nil {
		return nil, err
	}

	response := openapi.GetMetricsOverview200JSONResponse{Servers: make([]openapi.ServerSample, 0, len(servers))}

	oldest := s.now().Add(-overviewMaxAge)

	for _, server := range servers {
		sample, hasSample := s.metrics.Latest(server.ID)
		if !hasSample || sample.At.Before(oldest) {
			continue
		}

		response.Servers = append(response.Servers, openapi.ServerSample{Sample: toAPISample(sample), ServerId: server.ID})
	}

	return response, nil
}

func toAPISample(sample metrics.Sample) openapi.MetricsSample {
	disks := make([]openapi.DiskUse, 0, len(sample.Disks))
	for _, disk := range sample.Disks {
		disks = append(disks, openapi.DiskUse{Mount: disk.Mount, Used: clampInt64(disk.Used), Total: clampInt64(disk.Total)})
	}

	nets := make([]openapi.NetRate, 0, len(sample.Nets))
	for _, iface := range sample.Nets {
		nets = append(nets, openapi.NetRate{Iface: iface.Iface, RxBps: clampInt64(iface.RxBps), TxBps: clampInt64(iface.TxBps)})
	}

	return openapi.MetricsSample{
		At:         sample.At,
		CpuPercent: float32(sample.CPUPercent),
		Load1:      float32(sample.Load1),
		Load5:      float32(sample.Load5),
		Load15:     float32(sample.Load15),
		MemUsed:    clampInt64(sample.MemUsed),
		MemTotal:   clampInt64(sample.MemTotal),
		SwapUsed:   clampInt64(sample.SwapUsed),
		SwapTotal:  clampInt64(sample.SwapTotal),
		Disks:      disks,
		Nets:       nets,
	}
}

func toAPIHistory(history metrics.History) openapi.MetricsHistory {
	response := openapi.MetricsHistory{
		Resolution: openapi.MetricsHistoryResolution(history.Resolution),
		From:       history.From,
		To:         history.To,
		Host:       make([]openapi.HostPoint, 0, len(history.Host)),
	}

	for _, point := range history.Host {
		response.Host = append(response.Host, openapi.HostPoint{
			At:            point.At,
			CpuPercent:    float32(point.CPUPercent),
			CpuPercentMax: float32(point.CPUMax),
			Load1:         float32(point.Load1),
			Load1Max:      float32(point.Load1Max),
			Load5:         float32(point.Load5),
			Load15:        float32(point.Load15),
			MemUsed:       point.MemUsed,
			MemUsedMax:    point.MemUsedMax,
			MemTotal:      point.MemTotal,
			SwapUsed:      point.SwapUsed,
			SwapUsedMax:   point.SwapUsedMax,
			SwapTotal:     point.SwapTotal,
		})
	}

	response.Disks = make([]openapi.DiskSeries, 0, len(history.Disks))

	for _, series := range history.Disks {
		points := make([]openapi.DiskPoint, 0, len(series.Points))
		for _, point := range series.Points {
			points = append(points, openapi.DiskPoint{
				At: point.At, Used: point.Used, UsedMax: point.UsedMax, Total: point.Total,
			})
		}

		response.Disks = append(response.Disks, openapi.DiskSeries{Mount: series.Mount, Points: points})
	}

	response.Nets = make([]openapi.NetSeries, 0, len(history.Nets))

	for _, series := range history.Nets {
		points := make([]openapi.NetPoint, 0, len(series.Points))
		for _, point := range series.Points {
			points = append(points, openapi.NetPoint{
				At: point.At, RxBps: point.RxBps, RxBpsMax: point.RxBpsMax, TxBps: point.TxBps, TxBpsMax: point.TxBpsMax,
			})
		}

		response.Nets = append(response.Nets, openapi.NetSeries{Iface: series.Iface, Points: points})
	}

	return response
}

// clampInt64 converts a count the protocol already capped at the largest
// int64.
func clampInt64(value uint64) int64 {
	return clamp.Int64FromUint(value)
}
