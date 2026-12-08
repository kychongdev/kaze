package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// maintenanceInterval is how often Run creates and drops partitions.
const maintenanceInterval = time.Hour

// partitionDay is how a partition's day is written in its name.
const partitionDay = "20060102"

// partitioned lists the tables that are partitioned by day, with how long
// each keeps its data.
func (s *Service) partitioned() map[string]time.Duration {
	return map[string]time.Duration{
		"metric_host":    s.retention.Raw,
		"metric_disk":    s.retention.Raw,
		"metric_net":     s.retention.Raw,
		"metric_host_1m": s.retention.Minutes,
		"metric_disk_1m": s.retention.Minutes,
		"metric_net_1m":  s.retention.Minutes,
	}
}

// partitionName matches the daily partitions this package creates, such as
// metric_host_1m_p20261208, and captures the table and the day.
var partitionName = regexp.MustCompile(`^(metric_(?:host|disk|net)(?:_1m)?)_p(\d{8})$`)

// listPartitions finds the tables attached to the metrics tables as
// partitions.
const listPartitions = `
SELECT child.relname
FROM pg_inherits
JOIN pg_class child ON child.oid = pg_inherits.inhrelid
JOIN pg_class parent ON parent.oid = pg_inherits.inhparent
WHERE parent.relname LIKE 'metric\_%'`

// Maintain makes sure every partitioned table has a partition for
// yesterday, today and tomorrow, drops partitions whose whole day is past
// the retention, and deletes hourly rows past theirs. Yesterday is there
// for the late samples of the first minutes after midnight. It is safe to
// call at any time.
func (s *Service) Maintain(ctx context.Context, now time.Time) error {
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	for table, keep := range s.partitioned() {
		for _, day := range []time.Time{today.AddDate(0, 0, -1), today, today.AddDate(0, 0, 1)} {
			// A day that is already past its retention would be dropped
			// again right below, every hour.
			if isExpired(day, now, keep) {
				continue
			}

			if err := s.createPartition(ctx, table, day); err != nil {
				return err
			}
		}
	}

	if err := s.dropExpiredPartitions(ctx, now); err != nil {
		return err
	}

	return s.deleteExpiredHours(ctx, now.Add(-s.retention.Hours))
}

// isExpired reports whether the whole of a day is past its retention.
func isExpired(day, now time.Time, keep time.Duration) bool {
	return !day.AddDate(0, 0, 1).After(now.Add(-keep))
}

func (s *Service) createPartition(ctx context.Context, table string, day time.Time) error {
	name := fmt.Sprintf("%s_p%s", table, day.Format(partitionDay))

	// security: DDL cannot take bind parameters. Nothing here comes from a
	// user: the table is one of a fixed list, the name is built from it and
	// a date and quoted as an identifier, and the bounds are timestamps
	// this function formats itself.
	statement := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')",
		pgx.Identifier{name}.Sanitize(),
		pgx.Identifier{table}.Sanitize(),
		day.Format(time.RFC3339),
		day.AddDate(0, 0, 1).Format(time.RFC3339),
	)

	if _, err := s.pool.Exec(ctx, statement); err != nil {
		return fmt.Errorf("creating metrics partition: %w", err)
	}

	return nil
}

func (s *Service) dropExpiredPartitions(ctx context.Context, now time.Time) error {
	rows, err := s.pool.Query(ctx, listPartitions)
	if err != nil {
		return fmt.Errorf("listing metrics partitions: %w", err)
	}

	// CollectRows closes rows and reports any iteration error.
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("reading metrics partitions: %w", err)
	}

	retention := s.partitioned()

	for _, name := range names {
		match := partitionName.FindStringSubmatch(name)
		if match == nil {
			continue
		}

		keep, isOurs := retention[match[1]]

		day, err := time.Parse(partitionDay, match[2])
		if !isOurs || err != nil {
			continue
		}

		if !isExpired(day, now, keep) {
			continue
		}

		// security: the name comes from the system catalog, matched the
		// pattern above, and is quoted as an identifier.
		if _, err := s.pool.Exec(ctx, "DROP TABLE "+pgx.Identifier{name}.Sanitize()); err != nil {
			return fmt.Errorf("dropping metrics partition: %w", err)
		}

		s.logger.InfoContext(ctx, "dropped expired metrics partition", slog.String("partition", name))
	}

	return nil
}

func (s *Service) deleteExpiredHours(ctx context.Context, before time.Time) error {
	if _, err := s.queries.DeleteHostHoursBefore(ctx, before); err != nil {
		return fmt.Errorf("deleting old host hours: %w", err)
	}

	if _, err := s.queries.DeleteDiskHoursBefore(ctx, before); err != nil {
		return fmt.Errorf("deleting old disk hours: %w", err)
	}

	if _, err := s.queries.DeleteNetHoursBefore(ctx, before); err != nil {
		return fmt.Errorf("deleting old network hours: %w", err)
	}

	return nil
}
