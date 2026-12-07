package audit

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// maintenanceInterval is how often Run checks the partitions.
const maintenanceInterval = time.Hour

// partitionName matches the monthly partitions this package creates, such as
// audit_log_y2026m12, and captures the year and month.
var partitionName = regexp.MustCompile(`^audit_log_y(\d{4})m(\d{2})$`)

// listPartitions finds the tables attached to audit_log as partitions.
const listPartitions = `
SELECT child.relname
FROM pg_inherits
JOIN pg_class child ON child.oid = pg_inherits.inhrelid
JOIN pg_class parent ON parent.oid = pg_inherits.inhparent
WHERE parent.relname = 'audit_log'`

// EnsurePartitions makes sure the audit table has a partition for the current
// and the next month, and drops partitions whose whole month is older than
// the retention time. It is safe to call at any time and from several
// processes.
func (l *Log) EnsurePartitions(ctx context.Context, now time.Time) error {
	now = now.UTC()
	thisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	for _, start := range []time.Time{thisMonth, thisMonth.AddDate(0, 1, 0)} {
		if err := l.createPartition(ctx, start); err != nil {
			return err
		}
	}

	return l.dropExpiredPartitions(ctx, now.Add(-l.retention))
}

func (l *Log) createPartition(ctx context.Context, start time.Time) error {
	end := start.AddDate(0, 1, 0)
	name := fmt.Sprintf("audit_log_y%04dm%02d", start.Year(), int(start.Month()))

	// security: DDL cannot take bind parameters. Nothing here comes from a
	// user: the name is built from a date and quoted as an identifier, and
	// the bounds are timestamps this function formats itself.
	statement := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s PARTITION OF audit_log FOR VALUES FROM ('%s') TO ('%s')",
		pgx.Identifier{name}.Sanitize(),
		start.Format(time.RFC3339),
		end.Format(time.RFC3339),
	)

	if _, err := l.pool.Exec(ctx, statement); err != nil {
		return fmt.Errorf("creating audit partition: %w", err)
	}

	return nil
}

func (l *Log) dropExpiredPartitions(ctx context.Context, cutoff time.Time) error {
	rows, err := l.pool.Query(ctx, listPartitions)
	if err != nil {
		return fmt.Errorf("listing audit partitions: %w", err)
	}

	// CollectRows closes rows and reports any iteration error.
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("reading audit partitions: %w", err)
	}

	for _, name := range names {
		end, isMonthly := partitionEnd(name)
		if !isMonthly || end.After(cutoff) {
			continue
		}

		// security: the name comes from the system catalog, matched the
		// audit_log_yYYYYmMM pattern above, and is quoted as an identifier.
		if _, err := l.pool.Exec(ctx, "DROP TABLE "+pgx.Identifier{name}.Sanitize()); err != nil {
			return fmt.Errorf("dropping audit partition: %w", err)
		}

		l.logger.InfoContext(ctx, "dropped expired audit partition", "partition", name)
	}

	return nil
}

// partitionEnd returns the first moment after the month a partition covers.
// isMonthly is false for tables this package did not create.
func partitionEnd(name string) (end time.Time, isMonthly bool) {
	match := partitionName.FindStringSubmatch(name)
	if match == nil {
		return time.Time{}, false
	}

	year, err := strconv.Atoi(match[1])
	if err != nil {
		return time.Time{}, false
	}

	month, err := strconv.Atoi(match[2])
	if err != nil || month < 1 || month > 12 {
		return time.Time{}, false
	}

	return time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0), true
}

// Run keeps the partitions in order until ctx is cancelled: it checks once
// an hour. A failed check is logged and tried again on the next round.
func (l *Log) Run(ctx context.Context) {
	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := l.EnsurePartitions(ctx, now); err != nil {
				l.logger.ErrorContext(ctx, "audit partition maintenance failed", "error", err)
			}
		}
	}
}
